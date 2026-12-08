package services

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/drewbitt/meridian/internal/engine"
	"github.com/pocketbase/pocketbase/core"
)

// RunMorningJob refreshes the energy schedule and sends the daily summary when ready.
func RunMorningJob(app core.App, userID string) error {
	records, settings, now, err := loadUserRecords(app, userID)
	if err != nil {
		return err
	}
	if settings == nil {
		return nil
	}
	loc := now.Location()
	engineRecords, periods := ConvertSleepRecords(records, loc)
	schedule, debt := computeSchedule(engineRecords, periods, settings, now)

	schedRec, err := storeSchedule(app, userID, schedule, now)
	if err != nil {
		return fmt.Errorf("store schedule: %w", err)
	}
	if !settings.GetBool("notifications_enabled") || settings.GetString("ntfy_topic") == "" {
		return nil
	}

	summaryTitle, summaryReady := scheduleSummaryNotification(schedule, now, loc)
	if !summaryReady {
		// Keep the schedule/data-status cache current, but do not consume the
		// daily summary key before today's completed main sleep is available.
		return nil
	}

	sent := loadSentKeys(schedRec)
	if sent["morning_summary"] {
		return nil
	}

	siteURL := settings.GetString("site_url")

	morningMsg := fmt.Sprintf("Sleep debt: %.1fh (%s).", debt.Hours, debt.Category)
	if debt.IsLowerBound {
		morningMsg = fmt.Sprintf("Observed sleep debt lower bound: %.1fh from %d night(s).", debt.Hours, debt.ObservedNights)
	}
	if reliableModelTiming(schedule.Confidence) && !schedule.BestFocusStart.IsZero() {
		morningMsg += fmt.Sprintf(" Modeled high energy: %s-%s.",
			schedule.BestFocusStart.In(loc).Format("3:04pm"),
			schedule.BestFocusEnd.In(loc).Format("3:04pm"),
		)
	} else if schedule.Confidence == engine.ConfidencePreliminary || schedule.Confidence == engine.ConfidenceLow {
		morningMsg += " Timing is a rough planning estimate; precise model-timed alerts are paused."
	}
	if debt.IsEstimate {
		morningMsg += fmt.Sprintf(" %d of 14 sleep days were estimated from stable recent sleep.", debt.EstimatedNights)
	}
	if err := SendNotification(buildNotif(settings, siteURL,
		summaryTitle,
		morningMsg,
		3,
		time.Time{},
		[]string{"sunny", "battery"},
	)); err != nil {
		slog.Error("failed morning notification", "user_id", userID, "error", err)
		return nil
	}
	sent["morning_summary"] = true
	if err := saveSentKeys(app, schedRec, sent); err != nil {
		return fmt.Errorf("save morning notification state: %w", err)
	}
	return nil
}

func scheduleSummaryNotification(schedule engine.Schedule, now time.Time, loc *time.Location) (string, bool) {
	if len(schedule.Points) == 0 || schedule.MorningWake.IsZero() {
		return "", false
	}
	localNow := now.In(loc)
	localWake := schedule.MorningWake.In(loc)
	nowY, nowM, nowD := localNow.Date()
	wakeY, wakeM, wakeD := localWake.Date()
	if nowY != wakeY || nowM != wakeM || nowD != wakeD {
		return "", false
	}
	age := localNow.Sub(localWake)
	if age < 0 || age > maxForecastWakeAge {
		return "", false
	}
	if age <= 4*time.Hour {
		return "Good morning!", true
	}
	return "Today's sleep synced", true
}

func storeSchedule(app core.App, userID string, schedule engine.Schedule, now time.Time) (*core.Record, error) {
	today := PocketBaseDate(now)
	var record *core.Record
	err := app.RunInTransaction(func(txApp core.App) error {
		var err error
		record, err = txApp.FindFirstRecordByFilter("energy_schedules",
			"user = {:user} && date = {:date}",
			map[string]any{"user": userID, "date": today},
		)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			collection, err := txApp.FindCollectionByNameOrId("energy_schedules")
			if err != nil {
				return err
			}
			record = core.NewRecord(collection)
			record.Set("user", userID)
			record.Set("date", today)
		}

		record.Set("wake_time", schedule.MorningWake)
		record.Set("schedule_json", schedule.Points)
		record.Set("confidence", string(schedule.Confidence))
		record.Set("confidence_reason", schedule.ConfidenceReason)
		record.Set("observed_nights", schedule.ObservedNights)
		record.Set("is_estimate", schedule.IsEstimate)
		return txApp.Save(record)
	})
	return record, err
}

// buildNotif constructs a Notification from settings fields.
func buildNotif(settings *core.Record, siteURL, title, message string, priority int, at time.Time, tags []string) Notification {
	return Notification{
		Server:      settings.GetString("ntfy_server"),
		Topic:       settings.GetString("ntfy_topic"),
		AccessToken: settings.GetString("ntfy_access_token"),
		Title:       title,
		Message:     message,
		Priority:    priority,
		At:          at,
		Tags:        tags,
		Click:       dashboardURL(siteURL),
		Actions:     dashboardAction(siteURL),
	}
}

// DispatchUpcomingNotifications checks for notification events due within the
// given horizon and sends them immediately. It uses a notifications_sent JSON
// field on the energy_schedules record for deduplication, so it is safe to call
// every few minutes.
func DispatchUpcomingNotifications(app core.App, userID string, horizon time.Duration) error {
	settings, err := app.FindFirstRecordByFilter("settings", "user = {:user}", map[string]any{"user": userID})
	if err != nil {
		return nil // no settings → nothing to send
	}
	if !settings.GetBool("notifications_enabled") || settings.GetString("ntfy_topic") == "" {
		return nil
	}

	loc := LocationFromSettings(settings)
	now := time.Now().In(loc)
	schedRec, err := app.FindFirstRecordByFilter("energy_schedules",
		"user = {:user} && date = {:date}",
		map[string]any{"user": userID, "date": PocketBaseDate(now)},
	)
	if err != nil || schedRec == nil {
		return nil // no schedule computed yet today
	}

	schedule, err := DecodeCachedSchedule(schedRec, settings, now)
	if err != nil {
		return err
	}
	if schedule.MorningWake.IsZero() {
		return nil
	}
	siteURL := settings.GetString("site_url")
	windowEnd := now.Add(horizon)

	type candidate struct {
		key   string
		notif Notification
		at    time.Time
	}
	var candidates []candidate

	// Only turn model-derived estimates into proactive alerts when recent sleep
	// supports at least a moderate-confidence personalized schedule.
	reliableTiming := reliableModelTiming(schedule.Confidence)

	// Caffeine cutoff: 30 min before cutoff time.
	if reliableTiming && !schedule.CaffeineCutoff.IsZero() {
		candidates = append(candidates, candidate{
			key: "caffeine_cutoff",
			at:  schedule.CaffeineCutoff.Add(-30 * time.Minute),
			notif: buildNotif(settings, siteURL,
				"Caffeine Cutoff Soon",
				fmt.Sprintf("Conservative caffeine cutoff at %s (about 10 hours before target sleep)", schedule.CaffeineCutoff.In(loc).Format("3:04pm")),
				3, time.Time{}, []string{"coffee", "warning"},
			),
		})
	}

	// Estimated wind-down: 30 min before the planning window starts.
	if reliableTiming && !schedule.MelatoninWindow.IsZero() {
		candidates = append(candidates, candidate{
			key: "melatonin_window",
			at:  schedule.MelatoninWindow.Add(-30 * time.Minute),
			notif: buildNotif(settings, siteURL,
				"Wind-Down in 30 Minutes",
				"Your estimated wind-down starts in 30 minutes. This is a planning cue, not a melatonin measurement.",
				4, time.Time{}, []string{"crescent_moon", "zzz"},
			),
		})
	}

	// Optimal nap window.
	if reliableTiming && !schedule.OptimalNapStart.IsZero() {
		candidates = append(candidates, candidate{
			key: "nap_window",
			at:  schedule.OptimalNapStart,
			notif: buildNotif(settings, siteURL,
				"Optional Short-Nap Window",
				fmt.Sprintf("A clear modeled dip runs until %s. Nap only if it fits your sleep plan.", schedule.OptimalNapEnd.In(loc).Format("3:04pm")),
				2, time.Time{}, []string{"bed", "battery"},
			),
		})
	}

	// Add habit notifications.
	habits, _ := GetUserHabits(app, userID)
	for _, h := range habits {
		if !h.Notify {
			continue
		}
		if isModelDerivedAnchor(h.Anchor) && !reliableTiming {
			continue
		}
		habitTime := ResolveHabitTime(h, schedule, loc)
		if habitTime.IsZero() {
			continue
		}
		candidates = append(candidates, candidate{
			key: "habit_" + h.ID,
			at:  habitTime,
			notif: buildNotif(settings, siteURL,
				h.Name,
				fmt.Sprintf("Time for: %s", h.Name),
				2, time.Time{}, []string{"bell"},
			),
		})
	}

	// Load already-sent keys for dedup.
	sent := loadSentKeys(schedRec)
	previousCount := len(sent)

	for _, c := range candidates {
		if sent[c.key] {
			continue
		}
		// Send if event falls within [now, now+horizon).
		if c.at.Before(now) || !c.at.Before(windowEnd) {
			continue
		}
		if err := SendNotification(c.notif); err != nil {
			slog.Error("failed dispatching notification", "key", c.key, "error", err)
			continue
		}
		sent[c.key] = true
	}

	if len(sent) > previousCount {
		if err := saveSentKeys(app, schedRec, sent); err != nil {
			return fmt.Errorf("save notification state: %w", err)
		}
	}

	return nil
}

func sendPostNapNotification(settings *core.Record, userID string) {
	if settings == nil || !settings.GetBool("notifications_enabled") || settings.GetString("ntfy_topic") == "" {
		return
	}

	siteURL := settings.GetString("site_url")

	msg := "Nap logged. Today's curve was updated; brief sleep inertia can follow a nap, so compare the forecast with how you feel."
	if err := SendNotification(buildNotif(settings, siteURL,
		"Nap Detected",
		msg,
		2, time.Time{}, []string{"bed", "battery"},
	)); err != nil {
		slog.Error("failed post-nap notification", "user_id", userID, "error", err)
	}
}

func reliableModelTiming(confidence engine.ForecastConfidence) bool {
	return confidence == engine.ConfidenceModerate || confidence == engine.ConfidenceHigh
}

func isModelDerivedAnchor(anchor string) bool {
	switch anchor {
	case "best_focus", "morning_peak", "afternoon_dip", "nap_window",
		"evening_peak", "caffeine_cutoff", "melatonin_window":
		return true
	default:
		return false
	}
}

func loadSentKeys(schedRec *core.Record) map[string]bool {
	sent := make(map[string]bool)
	var keys []string
	if err := schedRec.UnmarshalJSONField("notifications_sent", &keys); err == nil {
		for _, k := range keys {
			sent[k] = true
		}
	}
	return sent
}

func saveSentKeys(app core.App, schedRec *core.Record, sent map[string]bool) error {
	schedRec.Set("notifications_sent", slices.Sorted(maps.Keys(sent)))
	return app.Save(schedRec)
}

func dashboardURL(siteURL string) string {
	if siteURL == "" {
		return ""
	}
	return strings.TrimRight(siteURL, "/") + "/"
}

func dashboardAction(siteURL string) []Action {
	url := dashboardURL(siteURL)
	if url == "" {
		return nil
	}
	return []Action{{Type: "view", Label: "Dashboard", URL: url}}
}

package services

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/drewbitt/meridian/internal/engine"
	"github.com/pocketbase/pocketbase/core"
)

// RunMorningJob refreshes the energy schedule and sends the daily summary when ready.
func RunMorningJob(app core.App, userID string) error {
	return refreshSchedule(app, userID, false)
}

// RefreshSchedule reconciles the forecast and notifications after new sleep data arrives.
func RefreshSchedule(app core.App, userID string) error {
	return refreshSchedule(app, userID, true)
}

// Lock the per-user read, send and save sequence without holding a database
// transaction open while the notification provider responds.
func lockSchedule(app core.App, userID string) func() {
	mu := app.Store().GetOrSet("meridian.schedule."+userID, func() any { return &sync.Mutex{} }).(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func refreshSchedule(app core.App, userID string, checkNap bool) error {
	defer lockSchedule(app, userID)()
	forecast, err := rebuildSchedule(app, userID, !checkNap)
	if err != nil {
		return err
	}
	return reconcileSleepNotifications(app, userID, forecast, checkNap)
}

type rebuiltSchedule struct {
	record   *core.Record
	settings *core.Record
	schedule engine.Schedule
	debt     engine.SleepDebt
	periods  []engine.SleepPeriod
	now      time.Time
}

func rebuildSchedule(app core.App, userID string, requireSettings bool) (rebuiltSchedule, error) {
	records, settings, now, err := loadUserRecords(app, userID)
	if err != nil {
		return rebuiltSchedule{}, err
	}
	if settings == nil && requireSettings {
		return rebuiltSchedule{}, nil
	}
	engineRecords, periods := ConvertSleepRecords(records, now.Location())
	schedule, debt := computeSchedule(engineRecords, periods, settings, now)

	schedRec, err := storeSchedule(app, userID, schedule, now)
	if err != nil {
		return rebuiltSchedule{}, fmt.Errorf("store schedule: %w", err)
	}
	return rebuiltSchedule{record: schedRec, settings: settings, schedule: schedule, debt: debt, periods: periods, now: now}, nil
}

func reconcileSleepNotifications(app core.App, userID string, forecast rebuiltSchedule, checkNap bool) error {
	settings, now := forecast.settings, forecast.now
	if forecast.record == nil || !notificationsEnabled(settings) {
		return nil
	}

	sent := loadSentKeys(forecast.record)
	previousCount := len(sent)
	if checkNap {
		for _, p := range slices.Backward(forecast.periods) {
			if p.IsNap && now.After(p.End) && now.Sub(p.End) < 5*time.Minute {
				key := "nap_" + p.End.UTC().Format(time.RFC3339Nano)
				sendOnce(sent, userID, key, buildNotif(settings, "Nap Detected",
					"Nap logged. Today's curve was updated; brief sleep inertia can follow a nap, so compare the forecast with how you feel.",
					2, "bed", "battery"))
				break
			}
		}
	}
	if title, ready := scheduleSummaryNotification(forecast.schedule, now, now.Location()); ready && !sent["morning_summary"] {
		sendOnce(sent, userID, "morning_summary", morningSummary(settings, title, forecast.schedule, forecast.debt, now.Location()))
	}
	return saveSentKeys(app, forecast.record, sent, previousCount)
}

func morningSummary(settings *core.Record, title string, schedule engine.Schedule, debt engine.SleepDebt, loc *time.Location) Notification {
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
	return buildNotif(settings, title, morningMsg, 3, "sunny", "battery")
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
func buildNotif(settings *core.Record, title, message string, priority int, tags ...string) Notification {
	siteURL := settings.GetString("site_url")
	return Notification{
		Server:      settings.GetString("ntfy_server"),
		Topic:       settings.GetString("ntfy_topic"),
		AccessToken: settings.GetString("ntfy_access_token"),
		Title:       title,
		Message:     message,
		Priority:    priority,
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
	defer lockSchedule(app, userID)()

	settings, err := app.FindFirstRecordByFilter("settings", "user = {:user}", map[string]any{"user": userID})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || !notificationsEnabled(settings) {
		return err
	}

	loc := LocationFromSettings(settings)
	now := time.Now().In(loc)
	schedRec, err := app.FindFirstRecordByFilter("energy_schedules",
		"user = {:user} && date = {:date}",
		map[string]any{"user": userID, "date": PocketBaseDate(now)},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // no schedule computed yet today
	}
	if err != nil {
		return err
	}

	schedule, err := DecodeCachedSchedule(schedRec, settings, now)
	if err != nil {
		return err
	}
	if schedule.MorningWake.IsZero() {
		return nil
	}
	windowEnd := now.Add(horizon)
	sent := loadSentKeys(schedRec)
	previousCount := len(sent)
	sendDue := func(key string, at time.Time, notification Notification) {
		if !at.Before(now) && at.Before(windowEnd) {
			sendOnce(sent, userID, key, notification)
		}
	}
	habits, _ := GetUserHabits(app, userID)

	// Only turn model-derived estimates into proactive alerts when recent sleep
	// supports at least a moderate-confidence personalized schedule.
	reliableTiming := reliableModelTiming(schedule.Confidence)

	// Caffeine cutoff: 30 min before cutoff time.
	if reliableTiming && !schedule.CaffeineCutoff.IsZero() {
		sendDue("caffeine_cutoff", schedule.CaffeineCutoff.Add(-30*time.Minute),
			buildNotif(settings,
				"Caffeine Cutoff Soon",
				fmt.Sprintf("Conservative caffeine cutoff at %s (about 10 hours before target sleep)", schedule.CaffeineCutoff.In(loc).Format("3:04pm")),
				3, "coffee", "warning",
			))
	}

	// Estimated wind-down: 30 min before the planning window starts.
	if reliableTiming && !schedule.MelatoninWindow.IsZero() {
		sendDue("melatonin_window", schedule.MelatoninWindow.Add(-30*time.Minute),
			buildNotif(settings,
				"Wind-Down in 30 Minutes",
				"Your estimated wind-down starts in 30 minutes. This is a planning cue, not a melatonin measurement.",
				4, "crescent_moon", "zzz",
			))
	}

	// Optimal nap window.
	if reliableTiming && !schedule.OptimalNapStart.IsZero() {
		sendDue("nap_window", schedule.OptimalNapStart,
			buildNotif(settings,
				"Optional Short-Nap Window",
				fmt.Sprintf("A clear modeled dip runs until %s. Nap only if it fits your sleep plan.", schedule.OptimalNapEnd.In(loc).Format("3:04pm")),
				2, "bed", "battery",
			))
	}

	for _, h := range habits {
		if !h.Notify {
			continue
		}
		if isModelDerivedAnchor(h.Anchor) && !reliableTiming {
			continue
		}
		sendDue("habit_"+h.ID, ResolveHabitTime(h, schedule, loc),
			buildNotif(settings, h.Name, "Time for: "+h.Name, 2, "bell"))
	}
	return saveSentKeys(app, schedRec, sent, previousCount)
}

func notificationsEnabled(settings *core.Record) bool {
	return settings != nil && settings.GetBool("notifications_enabled") && settings.GetString("ntfy_topic") != ""
}

func sendOnce(sent map[string]bool, userID, key string, notification Notification) {
	if sent[key] {
		return
	}
	if err := SendNotification(notification); err != nil {
		slog.Error("failed to send notification", "user_id", userID, "key", key, "error", err)
		return
	}
	sent[key] = true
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

func saveSentKeys(app core.App, schedRec *core.Record, sent map[string]bool, previousCount int) error {
	if len(sent) == previousCount {
		return nil
	}
	schedRec.Set("notifications_sent", slices.Sorted(maps.Keys(sent)))
	if err := app.Save(schedRec); err != nil {
		return fmt.Errorf("save notification state: %w", err)
	}
	return nil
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

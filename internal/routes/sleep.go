package routes

import (
	"database/sql"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/drewbitt/meridian/internal/ingest"
	"github.com/drewbitt/meridian/internal/services"
	"github.com/drewbitt/meridian/internal/templates"
	"github.com/pocketbase/pocketbase/core"
)

const sleepHistoryPageSize = 30

func registerSleepRoutes(se *core.ServeEvent, app core.App) {
	// Manual sleep entry and recent records.
	se.Router.GET("/sleep", func(re *core.RequestEvent) error {
		userID, err := authedUserID(re)
		if err != nil {
			return re.Redirect(http.StatusTemporaryRedirect, "/login?redirect=/sleep")
		}

		query := re.Request.URL.Query()
		return renderSleepPage(re, app, userID, sleepHistoryPage(query.Get("page")), query.Get("updated"), templates.SleepEntryForm{}, http.StatusOK)
	})

	// Submit manual sleep entry.
	se.Router.POST("/sleep", func(re *core.RequestEvent) error {
		userID, err := authedUserID(re)
		if err != nil {
			return re.Redirect(http.StatusSeeOther, "/login?redirect=/sleep")
		}
		if err := new(http.CrossOriginProtection).Check(re.Request); err != nil {
			return re.ForbiddenError("Cross-origin request denied", err)
		}

		data := struct {
			SleepStart string `json:"sleep_start" form:"sleep_start"`
			SleepEnd   string `json:"sleep_end" form:"sleep_end"`
			IsNap      bool   `json:"is_nap" form:"is_nap"`
			Excluded   string `json:"excluded" form:"excluded"`
		}{}
		if err := re.BindBody(&data); err != nil {
			return re.BadRequestError("Invalid data", err)
		}
		var exclusion *bool
		if data.Excluded != "" {
			excluded, err := strconv.ParseBool(data.Excluded)
			if err != nil {
				return re.BadRequestError("Invalid forecast preference", err)
			}
			exclusion = &excluded
		}

		loc := userLocationFromForm(app, re)
		sleepStart, err := time.ParseInLocation("2006-01-02T15:04", data.SleepStart, loc)
		if err != nil {
			return re.BadRequestError("Invalid sleep start time", err)
		}
		sleepEnd, err := time.ParseInLocation("2006-01-02T15:04", data.SleepEnd, loc)
		if err != nil {
			return re.BadRequestError("Invalid sleep end time", err)
		}

		if !sleepEnd.After(sleepStart) {
			return re.BadRequestError("Wake time must be after sleep time", nil)
		}

		duration := int(sleepEnd.Sub(sleepStart).Minutes())
		if duration > 24*60 {
			return re.BadRequestError("Sleep duration cannot exceed 24 hours", nil)
		}

		// Reject entries in the future (sleep_start can't be after right now).
		if sleepStart.After(time.Now().Add(1 * time.Hour)) {
			return re.BadRequestError("Sleep time cannot be in the future", nil)
		}
		if sleepEnd.After(time.Now().Add(1 * time.Hour)) {
			return re.BadRequestError("Wake time cannot be in the future", nil)
		}

		sleepDate := ingest.SleepNightDate(sleepStart)

		rec := ingest.SleepRecord{
			Date:            sleepDate,
			SleepStart:      sleepStart,
			SleepEnd:        sleepEnd,
			DurationMinutes: duration,
			Source:          ingest.SourceManual,
			IsNap:           data.IsNap,
			NapExplicit:     true,
		}
		err = services.SaveManualSleep(app, userID, rec, exclusion)
		if errors.Is(err, services.ErrManualSleepExcluded) {
			form := templates.SleepEntryForm{
				Start: data.SleepStart, End: data.SleepEnd, IsNap: data.IsNap, TimeZone: loc.String(), ConfirmExclusion: true,
			}
			return renderSleepPage(re, app, userID, 1, "", form, http.StatusConflict)
		}
		if err != nil {
			return re.InternalServerError("Could not save sleep and update the forecast", err)
		}

		return re.Redirect(http.StatusSeeOther, "/")
	})

	se.Router.POST("/sleep/{id}/forecast", func(re *core.RequestEvent) error {
		userID, err := authedUserID(re)
		if err != nil {
			return re.Redirect(http.StatusSeeOther, "/login?redirect=/sleep")
		}
		if err := new(http.CrossOriginProtection).Check(re.Request); err != nil {
			return re.ForbiddenError("Cross-origin request denied", err)
		}
		excluded, err := strconv.ParseBool(re.Request.PostFormValue("excluded"))
		if err != nil {
			return re.BadRequestError("Invalid forecast preference", err)
		}
		recordID := re.Request.PathValue("id")
		err = services.SetSleepForecastExclusion(app, userID, recordID, excluded)
		if errors.Is(err, sql.ErrNoRows) {
			return re.NotFoundError("Sleep record not found", err)
		}
		if err != nil {
			return re.InternalServerError("Could not save forecast preference", err)
		}
		page := sleepHistoryPage(re.Request.PostFormValue("page"))
		return re.Redirect(http.StatusSeeOther, sleepHistoryURL(page, recordID))
	})
}

func renderSleepPage(re *core.RequestEvent, app core.App, userID string, page int, updated string, form templates.SleepEntryForm, status int) error {
	records, err := app.FindRecordsByFilter("sleep_records", "user = {:user}", "-sleep_start,-id", sleepHistoryPageSize+1, (page-1)*sleepHistoryPageSize,
		map[string]any{"user": userID})
	if err != nil {
		return re.InternalServerError("Could not load sleep history", err)
	}
	history := templates.SleepHistory{Page: page}
	if page > 1 {
		history.Newer = sleepHistoryURL(page-1, "")
	}
	if len(records) > sleepHistoryPageSize {
		history.Older = sleepHistoryURL(page+1, "")
		records = records[:sleepHistoryPageSize]
	}
	loc := resolveUserLocation(app, re)
	entries := make([]templates.SleepHistoryEntry, 0, len(records))
	for _, record := range records {
		entries = append(entries, templates.SleepHistoryEntry{
			ID: record.Id, Start: record.GetDateTime("sleep_start").Time().In(loc), End: record.GetDateTime("sleep_end").Time().In(loc),
			Source: sleepSourceName(record.GetString("source")), Minutes: record.GetInt("duration_minutes"), IsNap: record.GetBool("is_nap"),
			NapExplicit: record.GetBool("nap_explicit"), Excluded: record.GetBool("exclude_from_forecast"),
			NeedsReview: record.GetBool("needs_forecast_review"), Updated: record.Id == updated,
		})
	}
	history.Groups = groupOverlappingSleep(entries)
	return renderWithStatus(re, status, templates.SleepEntry(form, history))
}

func sleepHistoryPage(value string) int {
	page, err := strconv.Atoi(value)
	if err != nil || page < 1 || page > math.MaxInt/sleepHistoryPageSize {
		return 1
	}
	return page
}

func sleepHistoryURL(page int, updated string) string {
	query := url.Values{}
	fragment := "recent-sleep"
	if page > 1 {
		query.Set("page", strconv.Itoa(page))
	}
	if updated != "" {
		query.Set("updated", updated)
		fragment = "sleep-" + updated
	}
	return (&url.URL{Path: "/sleep", RawQuery: query.Encode(), Fragment: fragment}).String()
}

func groupOverlappingSleep(entries []templates.SleepHistoryEntry) [][]templates.SleepHistoryEntry {
	var groups [][]templates.SleepHistoryEntry
	var groupEnd time.Time
	for i, entry := range slices.Backward(entries) {
		if len(groups) == 0 || !entry.Start.Before(groupEnd) {
			// Each group is a contiguous range in the newest-first list.
			groups = append(groups, entries[i:i+1])
			groupEnd = entry.End
			continue
		}
		last := len(groups) - 1
		groups[last] = entries[i : i+len(groups[last])+1]
		if entry.End.After(groupEnd) {
			groupEnd = entry.End
		}
	}
	slices.Reverse(groups)
	return groups
}

func sleepSourceName(source string) string {
	switch source {
	case ingest.SourceManual:
		return "Manual"
	case ingest.SourceAppleHealth:
		return "Apple Health"
	case ingest.SourceGoogleHealth:
		return "Google Health"
	case ingest.SourceHealthConnect:
		return "Health Connect"
	case ingest.SourceGadgetbridge:
		return "Gadgetbridge"
	case "fitbit":
		return "Fitbit"
	default:
		return source
	}
}

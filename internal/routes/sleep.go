package routes

import (
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/drewbitt/meridian/internal/ingest"
	"github.com/drewbitt/meridian/internal/services"
	"github.com/drewbitt/meridian/internal/templates"
	"github.com/pocketbase/pocketbase/core"
)

func registerSleepRoutes(se *core.ServeEvent, app core.App) {
	// Manual sleep entry and recent records.
	se.Router.GET("/sleep", func(re *core.RequestEvent) error {
		userID, err := authedUserID(re)
		if err != nil {
			return re.Redirect(http.StatusTemporaryRedirect, "/login?redirect=/sleep")
		}

		records, err := app.FindRecordsByFilter("sleep_records", "user = {:user}", "-sleep_start", 30, 0,
			map[string]any{"user": userID})
		if err != nil {
			return re.InternalServerError("Could not load sleep history", err)
		}
		loc := resolveUserLocation(app, re)
		history := make([]templates.SleepHistoryEntry, 0, len(records))
		for _, record := range records {
			history = append(history, templates.SleepHistoryEntry{
				ID:       record.Id,
				Start:    record.GetDateTime("sleep_start").Time().In(loc),
				End:      record.GetDateTime("sleep_end").Time().In(loc),
				Source:   sleepSourceName(record.GetString("source")),
				Minutes:  record.GetInt("duration_minutes"),
				IsNap:    record.GetBool("is_nap"),
				Excluded: record.GetBool("exclude_from_forecast"),
			})
		}
		return render(re, templates.SleepEntry(history))
	})

	// Submit manual sleep entry.
	se.Router.POST("/sleep", func(re *core.RequestEvent) error {
		userID, err := authedUserID(re)
		if err != nil {
			return re.Redirect(http.StatusTemporaryRedirect, "/login?redirect=/sleep")
		}

		data := struct {
			SleepStart string `json:"sleep_start" form:"sleep_start"`
			SleepEnd   string `json:"sleep_end" form:"sleep_end"`
			IsNap      bool   `json:"is_nap" form:"is_nap"`
		}{}
		if err := re.BindBody(&data); err != nil {
			return re.BadRequestError("Invalid data", err)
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
		if err := app.RunInTransaction(func(txApp core.App) error {
			_, err := services.UpsertSleepRecord(txApp, userID, rec)
			return err
		}); err != nil {
			return re.InternalServerError("Failed to save", err)
		}

		// Recompute schedule with the new sleep data.
		if err := services.RefreshSchedule(app, userID); err != nil {
			slog.Error("failed to refresh schedule after manual entry", "user_id", userID, "error", err)
		}

		return re.Redirect(http.StatusSeeOther, "/")
	})

	se.Router.POST("/sleep/{id}/forecast", func(re *core.RequestEvent) error {
		userID, err := authedUserID(re)
		if err != nil {
			return re.Redirect(http.StatusTemporaryRedirect, "/login?redirect=/sleep")
		}
		if err := new(http.CrossOriginProtection).Check(re.Request); err != nil {
			return re.ForbiddenError("Cross-origin request denied", err)
		}
		excluded, err := strconv.ParseBool(re.Request.PostFormValue("excluded"))
		if err != nil {
			return re.BadRequestError("Invalid forecast preference", err)
		}
		err = app.RunInTransaction(func(txApp core.App) error {
			record, err := txApp.FindFirstRecordByFilter("sleep_records", "id = {:id} && user = {:user}",
				map[string]any{"id": re.Request.PathValue("id"), "user": userID})
			if err != nil {
				return err
			}
			record.Set("exclude_from_forecast", excluded)
			return txApp.Save(record)
		})
		if errors.Is(err, sql.ErrNoRows) {
			return re.NotFoundError("Sleep record not found", err)
		}
		if err != nil {
			return re.InternalServerError("Could not save forecast preference", err)
		}
		if err := services.RefreshForecast(app, userID); err != nil {
			return re.InternalServerError("Saved sleep preference but could not refresh the forecast", err)
		}
		return re.Redirect(http.StatusSeeOther, "/sleep#recent-sleep")
	})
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

package routes

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/drewbitt/meridian/internal/engine"
	"github.com/drewbitt/meridian/internal/services"
	"github.com/drewbitt/meridian/internal/templates"
	"github.com/pocketbase/pocketbase/core"
)

func registerDashboardRoutes(se *core.ServeEvent, app core.App) {
	// Full page dashboard.
	se.Router.GET("/", func(re *core.RequestEvent) error {
		userID, err := authedUserID(re)
		if err != nil {
			return re.Redirect(http.StatusTemporaryRedirect, "/login?redirect=/")
		}

		schedule, debt, err := loadTodayData(app, userID)
		if err != nil {
			schedule = engine.Schedule{}
			debt = engine.SleepDebt{}
		}

		loc := services.UserLocation(app, userID)
		var hasWithheldSleep bool
		if err == nil && len(schedule.Points) == 0 && schedule.Confidence != engine.ConfidenceLow {
			requireRecentMain := schedule.AwaitingSleepData || debt.ObservedNights > 0
			hasWithheldSleep, err = services.HasWithheldSleep(app, userID, time.Now().In(loc), requireRecentMain)
			if err != nil {
				slog.Error("could not check sleep to review", "user_id", userID, "error", err)
			}
		}
		resolvedHabits := services.ResolveAllHabits(app, userID, schedule, loc)
		return render(re, templates.Dashboard(schedule, debt, resolvedHabits, hasWithheldSleep))
	})
}

func loadTodayData(app core.App, userID string) (engine.Schedule, engine.SleepDebt, error) {
	settings, _ := app.FindFirstRecordByFilter("settings", "user = {:user}", map[string]any{"user": userID})
	now := time.Now().In(services.LocationFromSettings(settings))

	// Try loading cached schedule.
	scheduleRec, err := app.FindFirstRecordByFilter("energy_schedules",
		"user = {:user} && date = {:date}",
		map[string]any{"user": userID, "date": services.PocketBaseDate(now)},
	)
	if err == nil {
		schedule, err := services.DecodeCachedSchedule(scheduleRec, settings, now)
		if err == nil && len(schedule.Points) > 0 {
			return schedule, services.ComputeUserDebt(app, userID), nil
		}
	}

	return services.ComputeUserSchedule(app, userID)
}

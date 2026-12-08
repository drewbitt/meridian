package services

import (
	"errors"
	"log/slog"

	"github.com/drewbitt/meridian/internal/ingest"
	"github.com/pocketbase/pocketbase/core"
)

// ErrManualSleepExcluded means replacing the record requires a forecast choice.
var ErrManualSleepExcluded = errors.New("the manual sleep record is excluded")

// SaveManualSleep stores the entry and forecast together, then reconciles alerts.
func SaveManualSleep(app core.App, userID string, sleep ingest.SleepRecord, excluded *bool) error {
	defer lockSchedule(app, userID)()
	forecast, err := updateSleepAndForecast(app, userID, func(txApp core.App) error {
		record, err := UpsertSleepRecord(txApp, userID, sleep)
		if err != nil {
			return err
		}
		wasExcluded := record.GetBool("exclude_from_forecast")
		if excluded == nil {
			if wasExcluded {
				return ErrManualSleepExcluded
			}
			return nil
		}
		if wasExcluded != *excluded {
			record.Set("exclude_from_forecast", *excluded)
			return txApp.Save(record)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := reconcileSleepNotifications(app, userID, forecast, true); err != nil {
		slog.Error("failed to reconcile notifications after manual sleep entry", "user_id", userID, "error", err)
	}
	return nil
}

// SetSleepForecastExclusion applies an owner's choice and refreshes the forecast without alerts.
func SetSleepForecastExclusion(app core.App, userID, recordID string, excluded bool) error {
	defer lockSchedule(app, userID)()
	_, err := updateSleepAndForecast(app, userID, func(txApp core.App) error {
		record, err := txApp.FindFirstRecordByFilter("sleep_records", "id = {:id} && user = {:user}",
			map[string]any{"id": recordID, "user": userID})
		if err != nil {
			return err
		}
		record.Set("exclude_from_forecast", excluded)
		record.Set("needs_forecast_review", false)
		return txApp.Save(record)
	})
	return err
}

func updateSleepAndForecast(app core.App, userID string, updateSleep func(core.App) error) (rebuiltSchedule, error) {
	var forecast rebuiltSchedule
	err := app.RunInTransaction(func(txApp core.App) error {
		if err := updateSleep(txApp); err != nil {
			return err
		}
		var err error
		forecast, err = rebuildSchedule(txApp, userID, false)
		return err
	})
	return forecast, err
}

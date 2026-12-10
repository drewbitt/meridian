package services

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/drewbitt/meridian/internal/ingest"
	"github.com/pocketbase/pocketbase/core"
)

// UpsertSleepRecord finds or creates a sleep record, then updates all fields
// from the ingest record. Manual main sleep is keyed by night, and manual naps
// by start time. Imports use the provider's session ID when available.
func UpsertSleepRecord(app core.App, userID string, rec ingest.SleepRecord) (*core.Record, error) {
	dateStr := PocketBaseDate(rec.Date)
	params := map[string]any{"user": userID, "source": rec.Source, "start": PocketBaseDateTime(rec.SleepStart)}
	if rec.SourceSessionID != "" {
		params["session"] = rec.SourceSessionID
	}
	record, err := findSleepRecordForImport(app, rec, dateStr, params)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		collection, err := app.FindCollectionByNameOrId("sleep_records")
		if err != nil {
			return nil, err
		}
		record = core.NewRecord(collection)
		record.Set("user", userID)
		if rec.Source != ingest.SourceManual {
			params["end"] = PocketBaseDateTime(rec.SleepEnd)
			_, err := app.FindFirstRecordByFilter("sleep_records",
				"user = {:user} && source = {:source} && sleep_start < {:end} && sleep_end > {:start} && (exclude_from_forecast = true || needs_forecast_review = true)", params)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("check overlapping sleep record: %w", err)
			}
			// A changed interval can represent a revision or a separate session.
			// Keep the measurements and ask the user before counting it again.
			record.Set("needs_forecast_review", err == nil)
		}
	}

	record.Set("date", dateStr)
	record.Set("sleep_start", rec.SleepStart)
	record.Set("sleep_end", rec.SleepEnd)
	record.Set("source", rec.Source)
	if rec.SourceSessionID != "" {
		record.Set("source_session_id", rec.SourceSessionID)
	}
	record.Set("duration_minutes", rec.DurationMinutes)
	record.Set("deep_minutes", rec.DeepMinutes)
	record.Set("rem_minutes", rec.REMMinutes)
	record.Set("light_minutes", rec.LightMinutes)
	record.Set("awake_minutes", rec.AwakeMinutes)
	record.Set("is_nap", rec.IsNap)
	record.Set("nap_explicit", rec.NapExplicit)

	if err := app.Save(record); err != nil {
		return nil, err
	}
	return record, nil
}

func findSleepRecordForImport(app core.App, rec ingest.SleepRecord, dateStr string, params map[string]any) (*core.Record, error) {
	filter := "user = {:user} && source = {:source} && sleep_start = {:start}"
	switch {
	case rec.Source == ingest.SourceManual && !rec.IsNap:
		filter = "user = {:user} && source = {:source} && date = {:date} && is_nap = false"
		params["date"] = dateStr
	case rec.Source == ingest.SourceManual:
		filter += " && is_nap = true"
	case rec.SourceSessionID != "":
		record, err := app.FindFirstRecordByFilter("sleep_records", "user = {:user} && source = {:source} && source_session_id = {:session}", params)
		if !errors.Is(err, sql.ErrNoRows) {
			return record, err
		}
		// Adopt an existing row created before the importer stored session IDs.
		filter += " && source_session_id = ''"
	}
	record, err := app.FindFirstRecordByFilter("sleep_records", filter, params)
	if errors.Is(err, sql.ErrNoRows) && rec.Source == ingest.SourceGoogleHealth {
		// Absorb an overlapping legacy Fitbit row during the first Google
		// Health backfill instead of retaining two copies of the same sleep.
		params["end"] = PocketBaseDateTime(rec.SleepEnd)
		return app.FindFirstRecordByFilter(
			"sleep_records",
			"user = {:user} && source = 'fitbit' && sleep_start < {:end} && sleep_end > {:start}",
			params,
		)
	}
	return record, err
}

package services

import (
	"database/sql"
	"errors"

	"github.com/drewbitt/meridian/internal/ingest"
	"github.com/pocketbase/pocketbase/core"
)

// UpsertSleepRecord finds or creates a sleep record, then updates all fields
// from the ingest record. Manual main sleep is keyed by night. Manual naps
// and imported sessions are keyed by start time.
func UpsertSleepRecord(app core.App, userID string, rec ingest.SleepRecord) (*core.Record, error) {
	dateStr := PocketBaseDate(rec.Date)
	filter := "user = {:user} && source = {:source} && sleep_start = {:start}"
	params := map[string]any{"user": userID, "source": rec.Source, "start": PocketBaseDateTime(rec.SleepStart)}
	switch {
	case rec.Source == ingest.SourceManual && !rec.IsNap:
		filter = "user = {:user} && source = {:source} && date = {:date} && is_nap = false"
		params["date"] = dateStr
	case rec.Source == ingest.SourceManual:
		filter += " && is_nap = true"
	}
	record, err := app.FindFirstRecordByFilter("sleep_records", filter, params)
	if errors.Is(err, sql.ErrNoRows) && rec.Source == ingest.SourceGoogleHealth {
		// Absorb an overlapping legacy Fitbit row during the first Google
		// Health backfill instead of retaining two copies of the same sleep.
		record, err = app.FindFirstRecordByFilter(
			"sleep_records",
			"user = {:user} && source = 'fitbit' && sleep_start < {:end} && sleep_end > {:start}",
			map[string]any{
				"user":  userID,
				"start": PocketBaseDateTime(rec.SleepStart),
				"end":   PocketBaseDateTime(rec.SleepEnd),
			},
		)
	}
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
	}

	record.Set("date", dateStr)
	record.Set("sleep_start", rec.SleepStart)
	record.Set("sleep_end", rec.SleepEnd)
	record.Set("source", rec.Source)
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

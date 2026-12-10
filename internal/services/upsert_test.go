package services

import (
	"testing"
	"time"

	"github.com/drewbitt/meridian/internal/ingest"
	"github.com/drewbitt/meridian/internal/schema"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
)

func TestUpsertSleepRecord_GoogleHealthAbsorbsOverlappingLegacyFitbitRow(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Cleanup() })
	if err := schema.EnsureCollections(app); err != nil {
		t.Fatal(err)
	}
	user, err := app.FindAuthRecordByEmail("users", "test@example.com")
	if err != nil {
		t.Fatal(err)
	}

	start := time.Date(2026, 7, 24, 3, 0, 0, 0, time.UTC)
	end := start.Add(8 * time.Hour)
	collection, err := app.FindCollectionByNameOrId("sleep_records")
	if err != nil {
		t.Fatal(err)
	}
	legacy := core.NewRecord(collection)
	legacy.Set("user", user.Id)
	legacy.Set("date", "2026-07-23")
	legacy.Set("sleep_start", start.Add(-5*time.Minute))
	legacy.Set("sleep_end", end.Add(5*time.Minute))
	legacy.Set("source", "fitbit")
	legacy.Set("duration_minutes", 400)
	if err := app.Save(legacy); err != nil {
		t.Fatal(err)
	}

	got, err := UpsertSleepRecord(app, user.Id, ingest.SleepRecord{
		Date:            time.Date(2026, 7, 23, 0, 0, 0, 0, time.UTC),
		SleepStart:      start,
		SleepEnd:        end,
		Source:          ingest.SourceGoogleHealth,
		DurationMinutes: 430,
		DeepMinutes:     100,
		REMMinutes:      90,
		LightMinutes:    240,
		AwakeMinutes:    50,
		NapExplicit:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Id != legacy.Id {
		t.Errorf("record id = %q, want legacy id %q", got.Id, legacy.Id)
	}
	if got.GetString("source") != ingest.SourceGoogleHealth {
		t.Errorf("source = %q", got.GetString("source"))
	}
	if got.GetInt("duration_minutes") != 430 ||
		got.GetInt("deep_minutes") != 100 ||
		!got.GetBool("nap_explicit") {
		t.Errorf("updated record = %+v", got)
	}

	count, err := app.CountRecords("sleep_records")
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("sleep record count = %d, want 1", count)
	}
}

func TestUpsertSleepRecord_PreservesChoiceWhenIdentifiedSessionMoves(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Cleanup() })
	if err := schema.EnsureCollections(app); err != nil {
		t.Fatal(err)
	}
	user, err := app.FindAuthRecordByEmail("users", "test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 7, 24, 3, 0, 0, 0, time.UTC)
	sleep := ingest.SleepRecord{
		Date: ingest.SleepNightDate(start), SleepStart: start, SleepEnd: start.Add(8 * time.Hour),
		Source: ingest.SourceGoogleHealth, DurationMinutes: 480,
	}
	legacy, err := UpsertSleepRecord(app, user.Id, sleep)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Set("exclude_from_forecast", true)
	if err := app.Save(legacy); err != nil {
		t.Fatal(err)
	}

	sleep.SourceSessionID = "source-session"
	if _, err := UpsertSleepRecord(app, user.Id, sleep); err != nil {
		t.Fatal(err)
	}
	sleep.SleepStart = start.Add(time.Minute)
	sleep.DurationMinutes--
	updated, err := UpsertSleepRecord(app, user.Id, sleep)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Id != legacy.Id || !updated.GetBool("exclude_from_forecast") || updated.GetBool("needs_forecast_review") {
		t.Fatal("identified revision should update the excluded record in place")
	}
	if updated.GetInt("duration_minutes") != sleep.DurationMinutes || !updated.GetDateTime("sleep_start").Time().Equal(sleep.SleepStart) {
		t.Fatal("identified revision should update the measured time and duration")
	}

	sleep.SourceSessionID = "another-source-session"
	separate, err := UpsertSleepRecord(app, user.Id, sleep)
	if err != nil {
		t.Fatal(err)
	}
	if separate.Id == updated.Id || !separate.GetBool("needs_forecast_review") {
		t.Fatal("a distinct identified session should be retained for review")
	}
	if err := schema.EnsureCollections(app); err != nil {
		t.Fatal(err)
	}
	if _, err := app.FindRecordById("sleep_records", separate.Id); err != nil {
		t.Fatalf("distinct sessions with the same start must survive a schema refresh: %v", err)
	}
}

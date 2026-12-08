// Package schema creates or updates PocketBase collections used by the application.
package schema

import (
	"time"

	"github.com/drewbitt/meridian/internal/ingest"
	"github.com/pocketbase/pocketbase/core"
)

// EnsureCollections creates or updates all application collections.
func EnsureCollections(app core.App) error {
	for _, step := range []func(core.App) error{
		restrictNativeRegistration, ensureSleepRecords, ensureEnergySchedules, ensureSettings, ensureHabits,
		deduplicateEnergySchedules, deduplicateExactSleepRecords,
	} {
		if err := step(app); err != nil {
			return err
		}
	}
	return nil
}

func restrictNativeRegistration(app core.App) error {
	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		return err
	}
	// Meridian applies its registration policy in the registration form.
	// PocketBase administrators can still create users through PocketBase.
	if users.CreateRule != nil {
		users.CreateRule = nil
		return app.Save(users)
	}
	return nil
}

// upsertCollection finds an existing collection by name or creates a new one.
func upsertCollection(app core.App, name string) *core.Collection {
	if c, err := app.FindCollectionByNameOrId(name); err == nil {
		return c
	}
	return core.NewBaseCollection(name, "")
}

func ensureSleepRecords(app core.App) error {
	c := upsertCollection(app, "sleep_records")
	authRule := "@request.auth.id != '' && user = @request.auth.id"
	c.ListRule = &authRule
	c.ViewRule = &authRule
	c.CreateRule = &authRule
	c.UpdateRule = &authRule
	c.DeleteRule = &authRule
	c.Fields.Add(
		&core.RelationField{Name: "user", Required: true, CollectionId: "_pb_users_auth_", MaxSelect: 1},
		&core.DateField{Name: "date", Required: true},
		&core.DateField{Name: "sleep_start", Required: true},
		&core.DateField{Name: "sleep_end", Required: true},
		&core.TextField{Name: "source", Required: true},
		&core.TextField{Name: "source_session_id", Hidden: true},
		&core.NumberField{Name: "duration_minutes", Required: true},
		&core.NumberField{Name: "deep_minutes"},
		&core.NumberField{Name: "rem_minutes"},
		&core.NumberField{Name: "light_minutes"},
		&core.NumberField{Name: "awake_minutes"},
		&core.BoolField{Name: "is_nap"},
		&core.BoolField{Name: "nap_explicit"},
		&core.BoolField{Name: "exclude_from_forecast"},
		&core.BoolField{Name: "needs_forecast_review"},
	)
	return app.Save(c)
}

func ensureEnergySchedules(app core.App) error {
	c := upsertCollection(app, "energy_schedules")
	authRule := "@request.auth.id != '' && user = @request.auth.id"
	c.ListRule = &authRule
	c.ViewRule = &authRule
	c.Fields.Add(
		&core.RelationField{Name: "user", Required: true, CollectionId: "_pb_users_auth_", MaxSelect: 1},
		&core.DateField{Name: "date", Required: true},
		&core.DateField{Name: "wake_time", Required: true},
		&core.DateField{Name: "morning_wake_time"},
		&core.JSONField{Name: "schedule_json", MaxSize: 1000000},
		&core.JSONField{Name: "notifications_sent", MaxSize: 10000},
		&core.TextField{Name: "confidence"},
		&core.TextField{Name: "confidence_reason"},
		&core.NumberField{Name: "observed_nights"},
		&core.BoolField{Name: "is_estimate"},
	)
	return app.Save(c)
}

func ensureSettings(app core.App) error {
	c := upsertCollection(app, "settings")
	for _, legacyField := range []string{
		"fitbit_client_id",
		"fitbit_client_secret",
		"fitbit_access_token",
		"fitbit_refresh_token",
		"fitbit_token_expiry",
		"fitbit_last_sync",
		"fitbit_last_attempt",
		"fitbit_sleep_pending",
	} {
		c.Fields.RemoveByName(legacyField)
	}
	authRule := "@request.auth.id != '' && user = @request.auth.id"
	c.ListRule = &authRule
	c.ViewRule = &authRule
	c.CreateRule = &authRule
	c.UpdateRule = &authRule
	c.Fields.Add(
		&core.RelationField{Name: "user", Required: true, CollectionId: "_pb_users_auth_", MaxSelect: 1},
		&core.NumberField{Name: "sleep_need_hours"},
		&core.NumberField{Name: "chronotype_shift"},
		&core.TextField{Name: "ntfy_topic"},
		&core.TextField{Name: "ntfy_server"},
		&core.TextField{Name: "ntfy_access_token"},
		&core.TextField{Name: "site_url"},
		&core.TextField{Name: "timezone"},
		&core.TextField{Name: "google_health_client_id"},
		&core.TextField{Name: "google_health_client_secret", Hidden: true},
		&core.TextField{Name: "google_health_access_token", Hidden: true},
		&core.TextField{Name: "google_health_refresh_token", Hidden: true},
		&core.DateField{Name: "google_health_token_expiry"},
		&core.DateField{Name: "google_health_last_sync"},
		&core.DateField{Name: "google_health_last_attempt"},
		&core.BoolField{Name: "google_health_sleep_pending"},
		&core.BoolField{Name: "notifications_enabled"},
		&core.TextField{Name: "location_name"},
		&core.NumberField{Name: "latitude"},
		&core.NumberField{Name: "longitude"},
	)
	return app.Save(c)
}

func ensureHabits(app core.App) error {
	c := upsertCollection(app, "habits")
	authRule := "@request.auth.id != '' && user = @request.auth.id"
	c.ListRule = &authRule
	c.ViewRule = &authRule
	c.CreateRule = &authRule
	c.UpdateRule = &authRule
	c.DeleteRule = &authRule
	c.Fields.Add(
		&core.RelationField{Name: "user", Required: true, CollectionId: "_pb_users_auth_", MaxSelect: 1},
		&core.TextField{Name: "name", Required: true},
		&core.SelectField{Name: "anchor", Required: true, Values: []string{
			"morning_wake", "best_focus", "morning_peak", "afternoon_dip",
			"nap_window", "evening_peak", "caffeine_cutoff",
			"sunset", "sunrise", "melatonin_window", "custom",
		}, MaxSelect: 1},
		&core.NumberField{Name: "offset_minutes"},
		&core.TextField{Name: "custom_time"},
		&core.BoolField{Name: "notify"},
		&core.BoolField{Name: "enabled"},
	)
	return app.Save(c)
}

func deduplicateEnergySchedules(app core.App) error {
	records, err := app.FindAllRecords("energy_schedules")
	if err != nil {
		return err
	}
	kept := make(map[string]*core.Record)
	for _, record := range records {
		key := record.GetString("user") + "\x00" + record.GetDateTime("date").Time().UTC().Format(time.DateOnly)
		existing := kept[key]
		if existing == nil {
			kept[key] = record
			continue
		}
		// Preserve the row with the most cached/deduplication state.
		if recordStateScore(record) > recordStateScore(existing) {
			if err := app.Delete(existing); err != nil {
				return err
			}
			kept[key] = record
		} else if err := app.Delete(record); err != nil {
			return err
		}
	}
	return nil
}

func recordStateScore(record *core.Record) int {
	return len(record.GetString("schedule_json")) + 10*len(record.GetString("notifications_sent"))
}

func deduplicateExactSleepRecords(app core.App) error {
	records, err := app.FindAllRecords("sleep_records")
	if err != nil {
		return err
	}
	seen := make(map[string]struct{})
	for _, record := range records {
		source := record.GetString("source")
		key := record.GetString("user") + "\x00" + source
		if sessionID := record.GetString("source_session_id"); sessionID != "" {
			key += "\x00session\x00" + sessionID
		} else {
			key += "\x00start\x00" + record.GetDateTime("sleep_start").Time().UTC().Format(time.RFC3339Nano)
			if source == ingest.SourceManual && record.GetBool("is_nap") {
				key += "\x00nap"
			}
		}
		if _, duplicate := seen[key]; !duplicate {
			seen[key] = struct{}{}
			continue
		}
		if err := app.Delete(record); err != nil {
			return err
		}
	}
	return nil
}

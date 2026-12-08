package routes

import (
	"testing"
	"time"

	"github.com/drewbitt/meridian/internal/engine"
	"github.com/drewbitt/meridian/internal/services"
	"github.com/pocketbase/pocketbase/core"
)

func TestLoadTodayDataRestoresCachedMorningWake(t *testing.T) {
	app := setupApp(t)
	t.Cleanup(func() { app.Cleanup() })
	user, err := app.FindAuthRecordByEmail("users", testUserEmail)
	if err != nil {
		t.Fatal(err)
	}
	collection, err := app.FindCollectionByNameOrId("energy_schedules")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	wake := now.Add(-time.Hour).Truncate(time.Millisecond)
	cached := core.NewRecord(collection)
	cached.Set("user", user.Id)
	cached.Set("date", services.PocketBaseDate(now))
	cached.Set("wake_time", wake)
	cached.Set("schedule_json", []engine.EnergyPoint{{Time: now, Alertness: 10, KSS: 5}})
	if err := app.Save(cached); err != nil {
		t.Fatal(err)
	}

	schedule, _, err := loadTodayData(app, user.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got := services.ResolveHabitTime(services.Habit{Anchor: "morning_wake"}, schedule, now.Location()); !got.Equal(wake) {
		t.Errorf("cached morning-wake habit = %v, want %v", got, wake)
	}
}

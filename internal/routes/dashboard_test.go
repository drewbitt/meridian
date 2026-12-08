package routes

import (
	"testing"
	"time"

	"github.com/drewbitt/meridian/internal/engine"
	"github.com/drewbitt/meridian/internal/services"
	"github.com/pocketbase/pocketbase/core"
)

func TestLoadTodayDataUsesLocalDateForCachedHabits(t *testing.T) {
	app := setupApp(t)
	t.Cleanup(func() { app.Cleanup() })
	user, err := app.FindAuthRecordByEmail("users", testUserEmail)
	if err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Pacific/Kiritimati")
	if err != nil {
		t.Fatal(err)
	}
	settingsCollection, err := app.FindCollectionByNameOrId("settings")
	if err != nil {
		t.Fatal(err)
	}
	settings := core.NewRecord(settingsCollection)
	settings.Set("user", user.Id)
	settings.Set("timezone", loc.String())
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	collection, err := app.FindCollectionByNameOrId("energy_schedules")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	year, month, day := now.Date()
	wake := time.Date(year, month, day, 7, 0, 0, 0, loc)
	cached := core.NewRecord(collection)
	cached.Set("user", user.Id)
	cached.Set("date", services.PocketBaseDate(now))
	cached.Set("wake_time", wake)
	cached.Set("schedule_json", []engine.EnergyPoint{{Time: wake, Alertness: 10, KSS: 5}})
	if err := app.Save(cached); err != nil {
		t.Fatal(err)
	}

	schedule, _, err := loadTodayData(app, user.Id)
	if err != nil {
		t.Fatal(err)
	}
	if len(schedule.Points) != 1 {
		t.Fatalf("cached forecast has %d points, want 1", len(schedule.Points))
	}
	want := time.Date(year, month, day, 9, 30, 0, 0, loc)
	if got := services.ResolveHabitTime(services.Habit{Anchor: "custom", CustomTime: "09:30"}, schedule, loc); !got.Equal(want) {
		t.Errorf("cached habit time = %v, want %v", got, want)
	}
}

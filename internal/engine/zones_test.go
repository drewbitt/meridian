package engine

import (
	"slices"
	"testing"
	"time"
)

func TestClassifyZones_DoesNotCountNapRecoveryAsDailyDip(t *testing.T) {
	wake := time.Date(2026, time.June, 15, 7, 0, 0, 0, time.UTC)
	napStart := wake.Add(7 * time.Hour)
	napEnd := napStart.Add(40 * time.Minute)
	periods := []SleepPeriod{
		{Start: wake.Add(-8 * time.Hour), End: wake},
		{Start: napStart, End: napEnd, IsNap: true},
	}
	points := PredictEnergy(DefaultParams(), periods, wake, wake.Add(24*time.Hour))
	fresh := ClassifyZones(points, wake, periods...)
	cached := ClassifyZones(fresh.Points, wake)
	for _, schedule := range []Schedule{fresh, cached} {
		if schedule.EnergyPattern != PatternOnePeak || !schedule.AfternoonDip.IsZero() || !schedule.OptimalNapStart.IsZero() {
			t.Fatalf("nap recovery created a daily dip or nap recommendation: pattern=%q, dip=%v, nap=%v",
				schedule.EnergyPattern, schedule.AfternoonDip, schedule.OptimalNapStart)
		}
	}
	for _, point := range fresh.Points {
		if point.Time.Equal(napStart) && point.Zone != ZoneSleep {
			t.Errorf("nap start zone = %q, want %q", point.Zone, ZoneSleep)
		}
		if point.Time.Equal(napEnd) && point.Zone != ZoneNapRecovery {
			t.Errorf("nap end zone = %q, want %q", point.Zone, ZoneNapRecovery)
		}
	}
	if !slices.Equal(cached.Points, fresh.Points) || !cached.BestFocusStart.Equal(fresh.BestFocusStart) {
		t.Fatal("cached reclassification changed nap segments or the focus window")
	}
}

func TestClassifyZones_BasicSchedule(t *testing.T) {
	// Generate a typical day's energy curve.
	loc := time.UTC
	sleepStart := time.Date(2024, 1, 15, 23, 0, 0, 0, loc)
	sleepEnd := time.Date(2024, 1, 16, 7, 0, 0, 0, loc)

	periods := []SleepPeriod{{Start: sleepStart, End: sleepEnd}}
	predStart := sleepEnd.Add(-1 * time.Hour) // Start from 6am to include pre-wake
	predEnd := time.Date(2024, 1, 16, 23, 0, 0, 0, loc)

	points := PredictEnergy(DefaultParams(), periods, predStart, predEnd)
	schedule := ClassifyZones(points, sleepEnd)

	// Should have points.
	if len(schedule.Points) == 0 {
		t.Fatal("Expected classified points")
	}

	// Check that zones were assigned.
	zoneCounts := make(map[string]int)
	for _, p := range schedule.Points {
		zoneCounts[p.Zone]++
	}

	if zoneCounts[ZoneSleepInertia] == 0 {
		t.Error("Expected sleep inertia zone")
	}

	// With an 8h need, estimated wind-down begins 14h after wake and target
	// sleep is 16h after wake.
	expectedWindDown := sleepEnd.Add(14 * time.Hour)
	if schedule.MelatoninWindow.Hour() != expectedWindDown.Hour() {
		t.Errorf("Expected wind-down at %dh, got %dh",
			expectedWindDown.Hour(), schedule.MelatoninWindow.Hour())
	}

	// Caffeine cutoff is 10h before target sleep, or 8h before wind-down.
	expectedCaffeine := schedule.MelatoninWindow.Add(-8 * time.Hour)
	if schedule.CaffeineCutoff.Hour() != expectedCaffeine.Hour() {
		t.Errorf("Expected caffeine cutoff at %dh, got %dh",
			expectedCaffeine.Hour(), schedule.CaffeineCutoff.Hour())
	}
}

func TestClassifyZonesForSleepNeed_AdjustsPlanningAnchors(t *testing.T) {
	t.Parallel()
	wake := time.Date(2026, 7, 27, 7, 0, 0, 0, time.UTC)
	points := make([]EnergyPoint, 0, 24)
	for hour := range 24 {
		points = append(points, EnergyPoint{
			Time:      wake.Add(time.Duration(hour) * time.Hour),
			Alertness: 10,
			KSS:       4.6,
		})
	}

	eightHour := ClassifyZonesForSleepNeed(points, wake, 8)
	nineHour := ClassifyZonesForSleepNeed(points, wake, 9)
	if got := eightHour.MelatoninWindow.Sub(wake); got != 14*time.Hour {
		t.Errorf("8h need wind-down offset = %s, want 14h", got)
	}
	if got := nineHour.MelatoninWindow.Sub(wake); got != 13*time.Hour {
		t.Errorf("9h need wind-down offset = %s, want 13h", got)
	}
	if got := nineHour.CaffeineCutoff.Sub(wake); got != 5*time.Hour {
		t.Errorf("9h need caffeine offset = %s, want 5h", got)
	}
}

// TestClassifyZones_BestFocusNeverZero is a regression test for the bug where
// BestFocusStart/End were left as zero values (rendering as "12:00am - 12:00am")
// when no morning alertness peak was detected. With one night of data the FIPS
// model produces a monotonically-rising curve, so we now use the global daily
// peak instead of a local morning peak.
func TestClassifyZones_BestFocusNeverZero(t *testing.T) {
	loc := time.UTC
	// Mirror the real user's data: short sleep, wake at 08:04.
	sleepStart := time.Date(2026, 3, 29, 3, 4, 0, 0, loc)
	wakeTime := time.Date(2026, 3, 29, 8, 4, 0, 0, loc)

	periods := []SleepPeriod{{Start: sleepStart, End: wakeTime}}
	points := PredictEnergy(DefaultParams(), periods, wakeTime, wakeTime.Add(24*time.Hour))
	schedule := ClassifyZones(points, wakeTime)

	if schedule.BestFocusStart.IsZero() {
		t.Fatal("BestFocusStart must never be zero")
	}
	if schedule.BestFocusEnd.IsZero() {
		t.Fatal("BestFocusEnd must never be zero")
	}
	if !schedule.BestFocusStart.After(wakeTime) {
		t.Errorf("BestFocusStart %v should be after wakeTime %v", schedule.BestFocusStart, wakeTime)
	}
	if !schedule.BestFocusEnd.After(schedule.BestFocusStart) {
		t.Errorf("BestFocusEnd %v should be after BestFocusStart %v", schedule.BestFocusEnd, schedule.BestFocusStart)
	}
}

func TestClassifyZones_EmptyPoints(t *testing.T) {
	schedule := ClassifyZones(nil, time.Now())
	if len(schedule.Points) != 0 {
		t.Error("Expected empty schedule for nil points")
	}
}

func TestClassifyZones_DerivedTimes(t *testing.T) {
	loc := time.UTC
	wakeTime := time.Date(2024, 1, 16, 7, 0, 0, 0, loc)

	sleepStart := time.Date(2024, 1, 15, 23, 0, 0, 0, loc)
	periods := []SleepPeriod{{Start: sleepStart, End: wakeTime}}
	points := PredictEnergy(DefaultParams(), periods, wakeTime, wakeTime.Add(20*time.Hour))
	schedule := ClassifyZones(points, wakeTime)

	// BestFocusStart is derived from the model's actual alertness peak and
	// must always be set and after wake time.
	if schedule.BestFocusStart.IsZero() {
		t.Error("BestFocusStart should always be set")
	}
	if schedule.BestFocusStart.Before(wakeTime) {
		t.Error("BestFocusStart should be after wake time")
	}

	// Wind-down (legacy field name) and caffeine cutoff should be derived.
	if schedule.MelatoninWindow.IsZero() {
		t.Error("Expected MelatoninWindow to be set")
	}
	if schedule.CaffeineCutoff.IsZero() {
		t.Error("Expected CaffeineCutoff to be set")
	}
}

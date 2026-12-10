package engine

import (
	"math"
	"time"
)

// Zone names for the energy schedule.
const (
	ZoneSleepInertia    = "sleep_inertia"
	ZoneMorningPeak     = "morning_peak"
	ZoneAfternoonDip    = "afternoon_dip"
	ZoneEveningPeak     = "evening_peak"
	ZoneWindDown        = "wind_down"
	ZoneMelatoninWindow = "melatonin_window"
	ZoneNapRecovery     = "nap_recovery"
	ZoneNormal          = "normal"
	ZoneSleep           = "sleep"
)

// ForecastConfidence describes how personalized a daily schedule is.
type ForecastConfidence string

// Forecast-confidence values describe how much recent personal sleep supports
// the timing forecast.
const (
	ConfidenceNone        ForecastConfidence = "none"
	ConfidenceLow         ForecastConfidence = "low"
	ConfidencePreliminary ForecastConfidence = "preliminary"
	ConfidenceModerate    ForecastConfidence = "moderate"
	ConfidenceHigh        ForecastConfidence = "high"
)

// Energy-pattern values describe only displayable curve shape, not a measured
// biological rhythm.
const (
	PatternUnclear = "unclear"
	PatternOnePeak = "one_peak"
	PatternTwoPeak = "two_peak"
)

// A 0.5-point KSS change is a conservative product-display policy, not a
// claim about a biological detection limit. The FIPS transform is
// KSS = 10.6 - 0.6*alertness, so this is 0.83 alertness units. Keeping this
// explicit prevents sub-tenth-KSS plateaus from being marketed as a real dip.
const minimumDisplayedKSSProminence = 0.5

// Schedule holds the classified energy zones and derived times for a day.
type Schedule struct {
	Points            []EnergyPoint      `json:"points"`
	WakeTime          time.Time          `json:"wake_time"`
	MorningWake       time.Time          `json:"morning_wake"`
	CaffeineCutoff    time.Time          `json:"caffeine_cutoff"`
	OptimalNapStart   time.Time          `json:"optimal_nap_start"`
	OptimalNapEnd     time.Time          `json:"optimal_nap_end"`
	MelatoninWindow   time.Time          `json:"melatonin_window"`
	BestFocusStart    time.Time          `json:"best_focus_start"`
	BestFocusEnd      time.Time          `json:"best_focus_end"`
	MorningPeak       time.Time          `json:"morning_peak"`
	AfternoonDip      time.Time          `json:"afternoon_dip"`
	EveningPeak       time.Time          `json:"evening_peak"`
	Sunrise           time.Time          `json:"sunrise"`
	Sunset            time.Time          `json:"sunset"`
	Confidence        ForecastConfidence `json:"confidence"`
	ConfidenceReason  string             `json:"confidence_reason"`
	ObservedNights    int                `json:"observed_nights"`
	IsEstimate        bool               `json:"is_estimate"`
	EnergyPattern     string             `json:"energy_pattern"`
	DipProminence     float64            `json:"dip_prominence"`
	AwaitingSleepData bool               `json:"awaiting_sleep_data"`
	LastSync          time.Time          `json:"last_sync"`
}

// ClassifyZones assigns energy zone labels to each point and derives key times.
// wakeTime is when the user woke up today (morning wake, not nap wake).
// Optional sleepPeriods are used to detect nap recovery zones.
func ClassifyZones(points []EnergyPoint, wakeTime time.Time, sleepPeriods ...SleepPeriod) Schedule {
	return ClassifyZonesForSleepNeed(points, wakeTime, 8, sleepPeriods...)
}

// ClassifyZonesForSleepNeed classifies the curve and derives planning anchors
// using the user's stated daily sleep need. The legacy MelatoninWindow field
// stores the start of a two-hour estimated wind-down period; it is not a DLMO
// or other measured melatonin phase marker.
func ClassifyZonesForSleepNeed(points []EnergyPoint, wakeTime time.Time, sleepNeedHours float64, sleepPeriods ...SleepPeriod) Schedule {
	if len(points) == 0 {
		return Schedule{}
	}

	classified := make([]EnergyPoint, len(points))
	copy(classified, points)
	for i := range classified {
		// Cached sleep and recovery labels preserve the measured nap interval
		// when the caller only has the saved curve.
		if classified[i].Zone != ZoneSleep && classified[i].Zone != ZoneNapRecovery {
			classified[i].Zone = ""
		}
	}

	inertiaEnd := wakeTime.Add(90 * time.Minute)
	sleepNeedHours = math.Max(4, math.Min(12, sleepNeedHours))
	targetSleep := wakeTime.Add(time.Duration((24 - sleepNeedHours) * float64(time.Hour)))
	windDownStart := targetSleep.Add(-2 * time.Hour)

	for _, sp := range sleepPeriods {
		if !sp.IsNap {
			continue
		}
		recoveryEnd := sp.End.Add(30 * time.Minute)
		for i := range classified {
			p := &classified[i]
			if p.Zone != ZoneSleep && !p.Time.Before(sp.End) && p.Time.Before(recoveryEnd) {
				p.Zone = ZoneNapRecovery
			}
		}
	}

	// Split awake samples at sleep and recovery, so smoothing and extrema
	// never bridge a nap or turn its inertia into a daily dip.
	var eligible []int
	for i := range classified {
		point := &classified[i]
		if point.Time.Before(wakeTime) || inAnySleep(point.Time, sleepPeriods) {
			point.Zone = ZoneSleep
			continue
		}
		if point.Zone == ZoneSleep || point.Zone == ZoneNapRecovery {
			continue
		}
		if point.Time.Before(inertiaEnd) {
			if point.KSS > 5 || point.Time.Sub(wakeTime) < 30*time.Minute {
				point.Zone = ZoneSleepInertia
			}
			continue
		}
		if point.Time.Before(windDownStart) {
			eligible = append(eligible, i)
		}
	}

	type extremum struct {
		idx   int
		value float64
		time  time.Time
	}
	var morningPeak, afternoonDip, eveningPeak, solePeak *extremum
	bestProminence := 0.0
	for start := 0; start < len(eligible); {
		end := start + 1
		for end < len(eligible) && eligible[end] == eligible[end-1]+1 {
			end++
		}
		run := eligible[start:end]
		start = end
		smoothed := smoothAlertness(classified, run, 3)
		var maxima []int
		for i, idx := range run {
			// Twelve consecutive five-minute samples provide an hour of context.
			if len(run) >= 12 && (solePeak == nil || smoothed[i] > solePeak.value) {
				solePeak = &extremum{idx, smoothed[i], classified[idx].Time}
			}
			if i > 0 && i < len(run)-1 && smoothed[i] > smoothed[i-1] && smoothed[i] >= smoothed[i+1] {
				maxima = append(maxima, i)
			}
		}
		for i, first := range maxima {
			for _, second := range maxima[i+1:] {
				firstPoint, secondPoint := classified[run[first]], classified[run[second]]
				if secondPoint.Time.Sub(firstPoint.Time) < 2*time.Hour || second-first < 2 {
					continue
				}
				dip := first + 1
				for k := dip + 1; k < second; k++ {
					if smoothed[k] < smoothed[dip] {
						dip = k
					}
				}
				prominence := math.Min(smoothed[first], smoothed[second]) - smoothed[dip]
				if prominence*0.6 >= minimumDisplayedKSSProminence && prominence > bestProminence {
					morningPeak = &extremum{run[first], smoothed[first], firstPoint.Time}
					afternoonDip = &extremum{run[dip], smoothed[dip], classified[run[dip]].Time}
					eveningPeak = &extremum{run[second], smoothed[second], secondPoint.Time}
					bestProminence = prominence
				}
			}
		}
	}

	pattern := PatternTwoPeak
	if morningPeak == nil {
		pattern = PatternUnclear
		if solePeak != nil {
			pattern = PatternOnePeak
			if solePeak.time.Before(wakeTime.Add(8 * time.Hour)) {
				morningPeak = solePeak
			} else {
				eveningPeak = solePeak
			}
		}
	}

	for i := range classified {
		p := &classified[i]
		if p.Zone != "" {
			continue
		}
		switch {
		case morningPeak != nil && isNearExtremum(p.Time, morningPeak.time, 60*time.Minute):
			p.Zone = ZoneMorningPeak
		case afternoonDip != nil && isNearExtremum(p.Time, afternoonDip.time, 45*time.Minute):
			p.Zone = ZoneAfternoonDip
		case eveningPeak != nil && isNearExtremum(p.Time, eveningPeak.time, 60*time.Minute):
			p.Zone = ZoneEveningPeak
		default:
			p.Zone = ZoneNormal
		}
	}

	for i := range classified {
		p := &classified[i]
		if p.Zone != ZoneSleep && p.Zone != ZoneNapRecovery && !p.Time.Before(windDownStart) && p.Time.Before(targetSleep) {
			p.Zone = ZoneMelatoninWindow
		}
	}

	peakForWindDown := eveningPeak
	if peakForWindDown == nil && morningPeak != nil {
		peakForWindDown = morningPeak
	}
	if peakForWindDown != nil && peakForWindDown.value > 0 {
		windDownThreshold := peakForWindDown.value * 0.7
		for i := range classified {
			p := &classified[i]
			if p.Time.After(peakForWindDown.time) && p.Alertness < windDownThreshold && p.Zone == ZoneNormal {
				if p.Time.Before(windDownStart) {
					p.Zone = ZoneWindDown
				}
			}
		}
	}

	sched := Schedule{
		Points:      classified,
		WakeTime:    wakeTime,
		MorningWake: wakeTime,
		// The persisted JSON names predate the distinction between a planning
		// cue and a biological marker. Keep them for compatibility, while the
		// product labels this as estimated wind-down.
		MelatoninWindow: windDownStart,
		// Conservative planning cutoff: about ten hours before the target
		// sleep time, not a claim that caffeine has a ten-hour half-life.
		CaffeineCutoff: targetSleep.Add(-10 * time.Hour),
		EnergyPattern:  pattern,
		DipProminence:  math.Round(bestProminence*100) / 100,
	}

	// Populate peak/dip times from detected extrema.
	if morningPeak != nil {
		sched.MorningPeak = morningPeak.time
	}
	if afternoonDip != nil {
		sched.AfternoonDip = afternoonDip.time
	}
	if eveningPeak != nil {
		sched.EveningPeak = eveningPeak.time
	}

	// Optimal nap window: centered on afternoon dip.
	if afternoonDip != nil {
		sched.OptimalNapStart = afternoonDip.time.Add(-30 * time.Minute)
		sched.OptimalNapEnd = afternoonDip.time.Add(30 * time.Minute)
	}

	// Use the first clear peak for a two-peak day and the sole modeled maximum
	// for a one-peak day. Do not invent a morning maximum for actionability.
	var peakPoint *EnergyPoint
	if pattern == PatternTwoPeak && morningPeak != nil {
		peakPoint = &classified[morningPeak.idx]
	} else if solePeak != nil {
		peakPoint = &classified[solePeak.idx]
	}
	if peakPoint != nil {
		sched.BestFocusStart = peakPoint.Time.Add(-60 * time.Minute)
		// Don't let BestFocusStart fall within the inertia period.
		if sched.BestFocusStart.Before(inertiaEnd) {
			sched.BestFocusStart = inertiaEnd
		}
		sched.BestFocusEnd = peakPoint.Time.Add(60 * time.Minute)
	}

	return sched
}

func smoothAlertness(points []EnergyPoint, indexes []int, radius int) []float64 {
	smoothed := make([]float64, len(indexes))
	for i := range indexes {
		start := max(0, i-radius)
		end := min(len(indexes)-1, i+radius)
		var total float64
		for j := start; j <= end; j++ {
			total += points[indexes[j]].Alertness
		}
		smoothed[i] = total / float64(end-start+1)
	}
	return smoothed
}

func inAnySleep(t time.Time, periods []SleepPeriod) bool {
	for _, period := range periods {
		if !t.Before(period.Start) && t.Before(period.End) {
			return true
		}
	}
	return false
}

func isNearExtremum(t, extremumTime time.Time, window time.Duration) bool {
	diff := math.Abs(t.Sub(extremumTime).Minutes())
	return diff <= window.Minutes()
}

package ingest

import (
	"archive/zip"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func openTestdata(t *testing.T, name string) io.Reader {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name)) //nolint:gosec // testdata path is controlled
	if err != nil {
		t.Fatalf("open testdata/%s: %v", name, err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func createTestDBConn(t *testing.T, setup func(db *sql.DB)) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	setup(db)
	return db
}

func createTestDBPath(t *testing.T, setup func(db *sql.DB)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gb.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	setup(db)
	return path
}

// ===== Health Connect =====

func TestParseHealthConnect(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		input       string
		wantRecords int
		wantErr     error
	}{
		{
			name: "valid single session",
			input: `{
				"sleepSessions": [{
					"startTime": "2024-01-15T23:00:00.000Z",
					"endTime": "2024-01-16T07:00:00.000Z",
					"stages": [
						{"startTime": "2024-01-15T23:00:00.000Z", "endTime": "2024-01-16T01:00:00.000Z", "stage": 5},
						{"startTime": "2024-01-16T01:00:00.000Z", "endTime": "2024-01-16T03:00:00.000Z", "stage": 4},
						{"startTime": "2024-01-16T03:00:00.000Z", "endTime": "2024-01-16T05:00:00.000Z", "stage": 6},
						{"startTime": "2024-01-16T05:00:00.000Z", "endTime": "2024-01-16T07:00:00.000Z", "stage": 2}
					]
				}]
			}`,
			wantRecords: 1,
		},
		{
			name:        "empty sessions",
			input:       `{"sleepSessions": []}`,
			wantRecords: 0,
		},
		{
			name:        "invalid JSON",
			input:       `not json`,
			wantErr:     ErrParseFailed,
			wantRecords: 0,
		},
		{
			name: "multiple sessions",
			input: `{
				"sleepSessions": [
					{"startTime": "2024-01-14T23:00:00.000Z", "endTime": "2024-01-15T07:00:00.000Z", "stages": []},
					{"startTime": "2024-01-15T23:00:00.000Z", "endTime": "2024-01-16T07:00:00.000Z", "stages": []}
				]
			}`,
			wantRecords: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			records, err := ParseHealthConnect(strings.NewReader(tt.input))
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("expected error %v, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(records) != tt.wantRecords {
				t.Errorf("got %d records, want %d", len(records), tt.wantRecords)
			}
		})
	}
}

func TestParseHealthConnect_AllStageTypes(t *testing.T) {
	t.Parallel()
	r := openTestdata(t, "healthconnect_all_stages.json")
	records, err := ParseHealthConnect(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(records))
	}

	rec := records[0]
	if rec.Source != SourceHealthConnect {
		t.Errorf("expected source %s, got %s", SourceHealthConnect, rec.Source)
	}
	if rec.DurationMinutes != 435 {
		t.Errorf("expected 435 asleep minutes, got %d", rec.DurationMinutes)
	}

	// Session 1 stages:
	//   Awake(1):     15 + 15 = 30min
	//   Light(4):     75 + 90 = 165min
	//   Deep(5):      90 + 45 = 135min
	//   Sleeping(2):  45min -> light
	//   REM(6):       90min
	//   OutOfBed(3):  15min -> awake
	if rec.DeepMinutes != 135 {
		t.Errorf("session 1 deep: got %d, want 135", rec.DeepMinutes)
	}
	if rec.REMMinutes != 90 {
		t.Errorf("session 1 rem: got %d, want 90", rec.REMMinutes)
	}
	if rec.LightMinutes != 210 {
		t.Errorf("session 1 light: got %d, want 210", rec.LightMinutes)
	}
	if rec.AwakeMinutes != 45 {
		t.Errorf("session 1 awake: got %d, want 45", rec.AwakeMinutes)
	}

	rec2 := records[1]
	// Session 2 stages:
	//   Deep(5):  120min
	//   Light(4): 90 + 150 = 240min
	//   REM(6):   120min
	if rec2.DeepMinutes != 120 {
		t.Errorf("session 2 deep: got %d, want 120", rec2.DeepMinutes)
	}
	if rec2.REMMinutes != 120 {
		t.Errorf("session 2 rem: got %d, want 120", rec2.REMMinutes)
	}
	if rec2.LightMinutes != 240 {
		t.Errorf("session 2 light: got %d, want 240", rec2.LightMinutes)
	}
}

func TestParseHealthConnect_SkipsInvalidTimes(t *testing.T) {
	t.Parallel()
	input := `{
		"sleepSessions": [
			{"startTime": "not-a-date", "endTime": "2024-01-16T07:00:00.000Z", "stages": []},
			{"startTime": "2024-01-15T23:00:00.000Z", "endTime": "2024-01-16T07:00:00.000Z", "stages": []}
		]
	}`

	records, err := ParseHealthConnect(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Errorf("expected 1 valid record, got %d", len(records))
	}
}

func TestParseHealthConnect_SleepNightDate(t *testing.T) {
	t.Parallel()
	input := `{
		"sleepSessions": [{
			"startTime": "2024-03-11T01:30:00+01:00",
			"endTime": "2024-03-11T08:00:00+01:00",
			"stages": []
		}]
	}`

	records, err := ParseHealthConnect(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}

	loc := records[0].Date.Location()
	wantDate := time.Date(2024, 3, 10, 0, 0, 0, 0, loc)
	if !records[0].Date.Equal(wantDate) {
		t.Errorf("date: got %v, want %v", records[0].Date, wantDate)
	}
}

func TestParseHealthConnect_AwakeInBedAndMalformedStages(t *testing.T) {
	t.Parallel()
	input := `{
		"sleepSessions": [{
			"startTime": "2024-03-11T00:00:00-05:00",
			"endTime": "2024-03-11T08:00:00-05:00",
			"stages": [
				{"startTime": "2024-03-11T00:00:00-05:00", "endTime": "2024-03-11T00:15:00-05:00", "stage": 7},
				{"startTime": "2024-03-11T00:15:00-05:00", "endTime": "2024-03-11T01:00:00-05:00", "stage": 4},
				{"startTime": "2024-03-11T00:30:00-05:00", "endTime": "2024-03-11T02:00:00-05:00", "stage": 5},
				{"startTime": "2024-03-11T03:00:00-05:00", "endTime": "2024-03-11T02:00:00-05:00", "stage": 6},
				{"startTime": "2024-03-10T23:00:00-05:00", "endTime": "2024-03-11T00:00:00-05:00", "stage": 1}
			]
		}]
	}`

	records, err := ParseHealthConnect(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	rec := records[0]
	if rec.AwakeMinutes != 15 {
		t.Errorf("awake: got %d, want 15", rec.AwakeMinutes)
	}
	if rec.LightMinutes != 45 {
		t.Errorf("light: got %d, want 45", rec.LightMinutes)
	}
	if rec.DeepMinutes != 0 || rec.REMMinutes != 0 {
		t.Errorf("malformed stages were counted: deep=%d rem=%d", rec.DeepMinutes, rec.REMMinutes)
	}
}

// ===== Apple Health =====

func TestParseAppleHealthXML_iOS16(t *testing.T) {
	t.Parallel()
	r := openTestdata(t, "applehealth_realistic.xml")
	records, err := ParseAppleHealthXML(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 night, got %d", len(records))
	}

	rec := records[0]
	if rec.Source != SourceAppleHealth {
		t.Errorf("expected source %s, got %s", SourceAppleHealth, rec.Source)
	}

	// Stages from testdata (all on dateKey 2024-03-11 in -0500):
	//   InBed:  00:30-08:00 = not counted
	//   Awake:  00:30-00:45 = 15min
	//   Deep:   00:45-02:45 = 120min
	//   REM:    03:00-04:30 = 90min
	//   Core:   04:45-06:15 = 90min
	//   Awake:  06:15-06:30 = 15min
	//   Core:   06:30-07:30 = 60min
	if rec.DeepMinutes != 120 {
		t.Errorf("deep: got %d, want 120", rec.DeepMinutes)
	}
	if rec.REMMinutes != 90 {
		t.Errorf("rem: got %d, want 90", rec.REMMinutes)
	}
	if rec.LightMinutes != 150 {
		t.Errorf("light: got %d, want 150", rec.LightMinutes)
	}
	if rec.AwakeMinutes != 30 {
		t.Errorf("awake: got %d, want 30", rec.AwakeMinutes)
	}

	wantStart, _ := time.Parse("2006-01-02 15:04:05 -0700", "2024-03-11 00:30:00 -0500")
	wantEnd, _ := time.Parse("2006-01-02 15:04:05 -0700", "2024-03-11 08:00:00 -0500")
	if !rec.SleepStart.Equal(wantStart) {
		t.Errorf("sleep start: got %v, want %v", rec.SleepStart, wantStart)
	}
	if !rec.SleepEnd.Equal(wantEnd) {
		t.Errorf("sleep end: got %v, want %v", rec.SleepEnd, wantEnd)
	}
}

func TestParseAppleHealthXML_iOS15Legacy(t *testing.T) {
	t.Parallel()
	input := `<?xml version="1.0" encoding="UTF-8"?>
<HealthData locale="en_US">
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Clock" value="HKCategoryValueSleepAnalysisInBed" startDate="2024-03-11 00:15:00 -0500" endDate="2024-03-11 07:30:00 -0500"/>
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Clock" value="HKCategoryValueSleepAnalysisAsleep" startDate="2024-03-11 00:30:00 -0500" endDate="2024-03-11 07:15:00 -0500"/>
</HealthData>`

	records, err := ParseAppleHealthXML(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}

	rec := records[0]
	// Asleep (pre-iOS 16) maps to light: 00:30-07:15 = 405min
	if rec.LightMinutes != 405 {
		t.Errorf("light: got %d, want 405", rec.LightMinutes)
	}
	if rec.Source != SourceAppleHealth {
		t.Errorf("expected source %s, got %s", SourceAppleHealth, rec.Source)
	}
}

func TestParseAppleHealthXML_AsleepUnspecified(t *testing.T) {
	input := `<?xml version="1.0" encoding="UTF-8"?>
<HealthData locale="en_US">
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisInBed" startDate="2024-03-11 00:00:00 -0500" endDate="2024-03-11 07:00:00 -0500"/>
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisAsleepUnspecified" startDate="2024-03-11 00:15:00 -0500" endDate="2024-03-11 06:45:00 -0500"/>
</HealthData>`

	records, err := ParseAppleHealthXML(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}

	rec := records[0]
	// AsleepUnspecified maps to light: 00:15-06:45 = 390min
	if rec.LightMinutes != 390 {
		t.Errorf("light: got %d, want 390", rec.LightMinutes)
	}
}

func TestParseAppleHealthXML_CrossMidnight(t *testing.T) {
	input := `<?xml version="1.0" encoding="UTF-8"?>
<HealthData locale="en_US">
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisInBed" startDate="2024-03-10 23:00:00 -0500" endDate="2024-03-11 07:00:00 -0500"/>
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisAsleepDeep" startDate="2024-03-10 23:15:00 -0500" endDate="2024-03-11 01:00:00 -0500"/>
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisAsleepREM" startDate="2024-03-11 01:15:00 -0500" endDate="2024-03-11 03:00:00 -0500"/>
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisAsleepCore" startDate="2024-03-11 03:15:00 -0500" endDate="2024-03-11 06:45:00 -0500"/>
</HealthData>`

	records, err := ParseAppleHealthXML(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 night (cross-midnight grouped), got %d", len(records))
	}

	rec := records[0]
	// Deep: 23:15-01:00 = 105min
	if rec.DeepMinutes != 105 {
		t.Errorf("deep: got %d, want 105", rec.DeepMinutes)
	}
	// REM: 01:15-03:00 = 105min
	if rec.REMMinutes != 105 {
		t.Errorf("rem: got %d, want 105", rec.REMMinutes)
	}
	// Core: 03:15-06:45 = 210min
	if rec.LightMinutes != 210 {
		t.Errorf("light: got %d, want 210", rec.LightMinutes)
	}

	wantStart, _ := time.Parse("2006-01-02 15:04:05 -0700", "2024-03-10 23:00:00 -0500")
	wantEnd, _ := time.Parse("2006-01-02 15:04:05 -0700", "2024-03-11 07:00:00 -0500")
	if !rec.SleepStart.Equal(wantStart) {
		t.Errorf("sleep start: got %v, want %v", rec.SleepStart, wantStart)
	}
	if !rec.SleepEnd.Equal(wantEnd) {
		t.Errorf("sleep end: got %v, want %v", rec.SleepEnd, wantEnd)
	}

	wantDate := time.Date(2024, 3, 10, 0, 0, 0, 0, wantStart.Location())
	if !rec.Date.Equal(wantDate) {
		t.Errorf("date: got %v, want %v", rec.Date, wantDate)
	}
}

func TestParseAppleHealthXML_NoSleepRecords(t *testing.T) {
	input := `<?xml version="1.0" encoding="UTF-8"?>
<HealthData locale="en_US">
  <Record type="HKQuantityTypeIdentifierStepCount" sourceName="iPhone" unit="count" value="5000" startDate="2024-03-11 08:00:00 -0500" endDate="2024-03-11 09:00:00 -0500"/>
  <Record type="HKQuantityTypeIdentifierHeartRate" sourceName="Apple Watch" unit="count/min" value="62" startDate="2024-03-11 06:00:00 -0500" endDate="2024-03-11 06:00:00 -0500"/>
</HealthData>`

	records, err := ParseAppleHealthXML(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 0 {
		t.Errorf("expected 0 records, got %d", len(records))
	}
}

func TestParseAppleHealthXML_InvalidXML(t *testing.T) {
	records, err := ParseAppleHealthXML(strings.NewReader("not xml"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 0 {
		t.Errorf("expected 0 records, got %d", len(records))
	}
}

func TestParseAppleHealthXML_TruncatedXML(t *testing.T) {
	input := `<?xml version="1.0" encoding="UTF-8"?>
<HealthData locale="en_US">
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisAsleepDeep" startDate="2024-03-11 00:00:00 -0500" endDate="`
	_, err := ParseAppleHealthXML(strings.NewReader(input))
	if err == nil {
		t.Error("expected error from truncated XML")
	}
}

func TestParseAppleHealthXML_DeduplicatesIdenticalRecords(t *testing.T) {
	t.Parallel()
	input := `<HealthData>
		<Record type="HKCategoryTypeIdentifierSleepAnalysis" value="HKCategoryValueSleepAnalysisAsleepCore" startDate="2024-03-10 23:00:00 -0500" endDate="2024-03-11 01:00:00 -0500"/>
		<Record type="HKCategoryTypeIdentifierSleepAnalysis" value="HKCategoryValueSleepAnalysisAsleepCore" startDate="2024-03-10 23:00:00 -0500" endDate="2024-03-11 01:00:00 -0500"/>
	</HealthData>`
	records, err := ParseAppleHealthXML(strings.NewReader(input))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 night, got %d", len(records))
	}
	if records[0].LightMinutes != 120 || records[0].DurationMinutes != 120 {
		t.Errorf("duplicate interval was counted: %+v", records[0])
	}
}

func TestParseAppleHealthXML_SeparatesSleepSessions(t *testing.T) {
	t.Parallel()
	input := `<HealthData>
		<Record type="HKCategoryTypeIdentifierSleepAnalysis" value="HKCategoryValueSleepAnalysisAsleepDeep" startDate="2024-03-10T23:00:00-05:00" endDate="2024-03-11T07:00:00-05:00"/>
		<Record type="HKCategoryTypeIdentifierSleepAnalysis" value="HKCategoryValueSleepAnalysisAsleepCore" startDate="2024-03-10T14:00:00-05:00" endDate="2024-03-10T14:30:00-05:00"/>
		<Record type="HKCategoryTypeIdentifierSleepAnalysis" value="HKCategoryValueSleepAnalysisAwake" startDate="2024-03-10T20:00:00-05:00" endDate="2024-03-10T20:15:00-05:00"/>
	</HealthData>`
	records, err := ParseAppleHealthXML(strings.NewReader(input))
	if err != nil || len(records) != 2 {
		t.Fatalf("sleep records = %+v, err = %v, want two sessions", records, err)
	}
	if nap, night := records[0], records[1]; !nap.IsNap || nap.DurationMinutes != 30 || night.IsNap || night.DurationMinutes != 480 {
		t.Errorf("want a 30-minute nap and 480-minute night, got %+v", records)
	}
}

func createAppleHealthZip(t *testing.T, xmlContent string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "apple_health_export.zip")
	f, err := os.Create(path) //nolint:gosec // temp dir path is safe
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	wf, err := w.Create("apple_health_export/export.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wf.Write([]byte(xmlContent)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseAppleHealthZip(t *testing.T) {
	xmlContent := `<?xml version="1.0" encoding="UTF-8"?>
<HealthData locale="en_US">
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisInBed" startDate="2024-03-11 00:30:00 -0500" endDate="2024-03-11 07:00:00 -0500"/>
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" sourceName="Apple Watch" value="HKCategoryValueSleepAnalysisAsleepCore" startDate="2024-03-11 01:00:00 -0500" endDate="2024-03-11 06:30:00 -0500"/>
</HealthData>`

	zipPath := createAppleHealthZip(t, xmlContent)
	records, err := ParseAppleHealthZip(zipPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	if records[0].LightMinutes != 330 {
		t.Errorf("light: got %d, want 330", records[0].LightMinutes)
	}
}

func TestParseAppleHealthZip_NoExportXML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.zip")
	f, err := os.Create(path) //nolint:gosec // temp dir path is safe
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	wf, err := w.Create("other_file.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wf.Write([]byte("not export.xml")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()

	_, err = ParseAppleHealthZip(path)
	if !errors.Is(err, ErrInvalidFile) {
		t.Fatalf("expected ErrInvalidFile, got %v", err)
	}
}

func TestParseAppleHealthFile(t *testing.T) {
	xmlContent := `<?xml version="1.0" encoding="UTF-8"?>
<HealthData>
  <Record type="HKCategoryTypeIdentifierSleepAnalysis" value="HKCategoryValueSleepAnalysisAsleepCore" startDate="2024-03-11 01:00:00 -0500" endDate="2024-03-11 06:00:00 -0500"/>
</HealthData>`

	t.Run("xml file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "export.xml")
		if err := os.WriteFile(path, []byte(xmlContent), 0o644); err != nil { //nolint:gosec // test temp dir
			t.Fatal(err)
		}
		records, err := ParseAppleHealthFile(path)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(records) != 1 {
			t.Fatalf("expected 1 record, got %d", len(records))
		}
	})

	t.Run("zip file", func(t *testing.T) {
		zipPath := createAppleHealthZip(t, xmlContent)
		records, err := ParseAppleHealthFile(zipPath)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(records) != 1 {
			t.Fatalf("expected 1 record, got %d", len(records))
		}
	})
}

// ===== Gadgetbridge =====

func TestParseGadgetbridge_XiaomiSleepTimes(t *testing.T) {
	dbPath := createTestDBPath(t, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE XIAOMI_SLEEP_TIME_SAMPLE (
			TIMESTAMP INTEGER,
			WAKEUP_TIME INTEGER,
			TOTAL_DURATION INTEGER,
			DEEP_SLEEP_DURATION INTEGER,
			REM_SLEEP_DURATION INTEGER,
			LIGHT_SLEEP_DURATION INTEGER,
			AWAKE_DURATION INTEGER
		)`)
		start := time.Date(2024, 3, 11, 0, 30, 0, 0, time.UTC)
		end := start.Add(7*time.Hour + 30*time.Minute)
		mustExec(t, db, `INSERT INTO XIAOMI_SLEEP_TIME_SAMPLE VALUES (?, ?, 420, 90, 75, 255, 30)`,
			start.UnixMilli(), end.UnixMilli())
	})

	records, err := ParseGadgetbridge(dbPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	rec := records[0]
	if rec.DurationMinutes != 420 || rec.DeepMinutes != 90 ||
		rec.REMMinutes != 75 || rec.LightMinutes != 255 || rec.AwakeMinutes != 30 {
		t.Errorf("unexpected Xiaomi summary: %+v", rec)
	}
	if got := rec.Date.Format("2006-01-02"); got != "2024-03-10" {
		t.Errorf("night date: got %s, want 2024-03-10", got)
	}
}

func TestParseGadgetbridge_SleepSessions(t *testing.T) {
	db := createTestDBConn(t, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE SLEEP_SESSION (
			TIMESTAMP_START INTEGER,
			TIMESTAMP_END INTEGER,
			DEEP_SLEEP_MINUTES INTEGER,
			REM_SLEEP_MINUTES INTEGER,
			LIGHT_SLEEP_MINUTES INTEGER,
			AWAKE_MINUTES INTEGER
		)`)
		mustExec(t, db, `INSERT INTO SLEEP_SESSION VALUES (1710108000, 1710136800, 95, 72, 210, 35)`)
		mustExec(t, db, `INSERT INTO SLEEP_SESSION VALUES (1710194400, 1710223200, 80, 60, 240, 20)`)
	})

	records, err := parseGBSleepSessions(db)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records, got %d", len(records))
	}

	rec := records[0]
	if rec.Source != SourceGadgetbridge {
		t.Errorf("expected source %s, got %s", SourceGadgetbridge, rec.Source)
	}
	if rec.DeepMinutes != 95 {
		t.Errorf("deep: got %d, want 95", rec.DeepMinutes)
	}
	if rec.REMMinutes != 72 {
		t.Errorf("rem: got %d, want 72", rec.REMMinutes)
	}
	if rec.LightMinutes != 210 {
		t.Errorf("light: got %d, want 210", rec.LightMinutes)
	}
	if rec.AwakeMinutes != 35 {
		t.Errorf("awake: got %d, want 35", rec.AwakeMinutes)
	}
}

func TestParseGadgetbridge_SleepSessionsSkipInvalidIntervals(t *testing.T) {
	db := createTestDBConn(t, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE SLEEP_SESSION (
			TIMESTAMP_START INTEGER,
			TIMESTAMP_END INTEGER,
			DEEP_SLEEP_MINUTES INTEGER,
			REM_SLEEP_MINUTES INTEGER,
			LIGHT_SLEEP_MINUTES INTEGER,
			AWAKE_MINUTES INTEGER
		)`)
		mustExec(t, db, `INSERT INTO SLEEP_SESSION VALUES (1710108000, 1710107000, 0, 0, 0, 0)`)
		mustExec(t, db, `INSERT INTO SLEEP_SESSION VALUES (1710108000, 1710284401, 0, 0, 0, 0)`)
	})
	records, err := parseGBSleepSessions(db)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 0 {
		t.Errorf("expected invalid sessions to be skipped, got %d", len(records))
	}
}

func TestParseGadgetbridge_DoesNotInferLowIntensityAsSleep(t *testing.T) {
	db := createTestDBConn(t, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE MI_BAND_ACTIVITY_SAMPLE (
			TIMESTAMP INTEGER,
			RAW_INTENSITY INTEGER,
			RAW_KIND INTEGER
		)`)
		baseTS := int64(1710108000)
		for i := range 120 {
			mustExec(t, db, `INSERT INTO MI_BAND_ACTIVITY_SAMPLE VALUES (?, 5, 1)`, baseTS+int64(i*60))
		}
	})
	records, err := parseGBActivitySamples(db)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 0 {
		t.Errorf("expected no sleep from low-intensity activity, got %d records", len(records))
	}
}

func TestParseGadgetbridge_ActivitySamples(t *testing.T) {
	// 40 samples at 1-min intervals: 20 deep + 20 light
	db := createTestDBConn(t, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE MI_BAND_ACTIVITY_SAMPLE (
			TIMESTAMP INTEGER,
			RAW_INTENSITY INTEGER,
			RAW_KIND INTEGER
		)`)
		baseTS := int64(1710108000)
		for i := range 20 {
			mustExec(t, db, `INSERT INTO MI_BAND_ACTIVITY_SAMPLE VALUES (?, 10, 4)`, baseTS+int64(i*60))
		}
		for i := range 20 {
			mustExec(t, db, `INSERT INTO MI_BAND_ACTIVITY_SAMPLE VALUES (?, 20, 5)`, baseTS+int64((20+i)*60))
		}
	})

	records, err := parseGBActivitySamples(db)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}

	rec := records[0]
	if rec.DeepMinutes != 20 {
		t.Errorf("deep: got %d, want 20", rec.DeepMinutes)
	}
	if rec.LightMinutes != 20 {
		t.Errorf("light: got %d, want 20", rec.LightMinutes)
	}
	if rec.Source != SourceGadgetbridge {
		t.Errorf("expected source %s, got %s", SourceGadgetbridge, rec.Source)
	}
}

func TestParseGadgetbridge_GapSplitting(t *testing.T) {
	// Period 1: 35 deep samples (35 min, kept)
	// Gap: 45 min (> 30 min threshold)
	// Period 2: 35 light samples (35 min, kept)
	db := createTestDBConn(t, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE MI_BAND_ACTIVITY_SAMPLE (
			TIMESTAMP INTEGER,
			RAW_INTENSITY INTEGER,
			RAW_KIND INTEGER
		)`)
		baseTS := int64(1710108000)
		for i := range 35 {
			mustExec(t, db, `INSERT INTO MI_BAND_ACTIVITY_SAMPLE VALUES (?, 10, 4)`, baseTS+int64(i*60))
		}
		period2Start := baseTS + int64(35*60) + int64(45*60)
		for i := range 35 {
			mustExec(t, db, `INSERT INTO MI_BAND_ACTIVITY_SAMPLE VALUES (?, 15, 5)`, period2Start+int64(i*60))
		}
	})

	records, err := parseGBActivitySamples(db)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 records (split by gap), got %d", len(records))
	}
	// Period 1: 35 deep samples (all counted)
	// Gap: 45 min (> 30 min threshold)
	// Period 2: 35 light samples (all counted)
	if records[0].DeepMinutes != 35 {
		t.Errorf("period 1 deep: got %d, want 35", records[0].DeepMinutes)
	}
	if records[1].LightMinutes != 35 {
		t.Errorf("period 2 light: got %d, want 35", records[1].LightMinutes)
	}
}

func TestParseGadgetbridge_ShortPeriodsFiltered(t *testing.T) {
	// 15 samples (15 min) < 30 min threshold, should be ignored
	db := createTestDBConn(t, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE MI_BAND_ACTIVITY_SAMPLE (
			TIMESTAMP INTEGER,
			RAW_INTENSITY INTEGER,
			RAW_KIND INTEGER
		)`)
		baseTS := int64(1710108000)
		for i := range 15 {
			mustExec(t, db, `INSERT INTO MI_BAND_ACTIVITY_SAMPLE VALUES (?, 10, 4)`, baseTS+int64(i*60))
		}
	})

	records, err := parseGBActivitySamples(db)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 0 {
		t.Errorf("expected 0 records (period < 30 min), got %d", len(records))
	}
}

func TestParseGadgetbridge_SleepSessionsPreferred(t *testing.T) {
	// When SLEEP_SESSION table exists with data, ParseGadgetbridge uses it
	// and ignores MI_BAND_ACTIVITY_SAMPLE
	dbPath := createTestDBPath(t, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE SLEEP_SESSION (
			TIMESTAMP_START INTEGER,
			TIMESTAMP_END INTEGER,
			DEEP_SLEEP_MINUTES INTEGER,
			REM_SLEEP_MINUTES INTEGER,
			LIGHT_SLEEP_MINUTES INTEGER,
			AWAKE_MINUTES INTEGER
		)`)
		mustExec(t, db, `INSERT INTO SLEEP_SESSION VALUES (1710108000, 1710136800, 90, 60, 200, 30)`)
		mustExec(t, db, `CREATE TABLE MI_BAND_ACTIVITY_SAMPLE (
			TIMESTAMP INTEGER,
			RAW_INTENSITY INTEGER,
			RAW_KIND INTEGER
		)`)
		for i := range 40 {
			mustExec(t, db, `INSERT INTO MI_BAND_ACTIVITY_SAMPLE VALUES (?, 10, 4)`, 1710108000+int64(i*60))
		}
	})

	records, err := ParseGadgetbridge(dbPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("expected 1 record, got %d", len(records))
	}
	if records[0].DeepMinutes != 90 {
		t.Errorf("deep from SLEEP_SESSION: got %d, want 90", records[0].DeepMinutes)
	}
}

func TestParseGadgetbridge_InvalidPath(t *testing.T) {
	_, err := ParseGadgetbridge("/nonexistent/path.db")
	if err == nil {
		t.Error("expected error for nonexistent path")
	}
}

// ===== Time Parsers =====

func TestParseHCTime(t *testing.T) {
	tests := []struct {
		input   string
		wantErr bool
	}{
		{"2024-01-15T23:00:00Z", false},
		{"2024-01-15T23:00:00.000Z", false},
		{"2024-01-15T23:00:00", false},
		{"2024-01-15T23:00:00+01:00", false},
		{"not-a-date", true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			_, err := parseHCTime(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseHCTime(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
		})
	}
}

func TestParseAHTime(t *testing.T) {
	tests := []struct {
		input   string
		wantErr bool
	}{
		{"2024-01-15 23:00:00 -0500", false},
		{"2024-01-15T23:00:00Z", false},
		{"2024-01-15T23:00:00", false},
		{"not-a-date", true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			_, err := parseAHTime(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseAHTime(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
		})
	}
}

func TestSleepNightDate(t *testing.T) {
	est, _ := time.LoadLocation("America/New_York")
	tests := []struct {
		name     string
		input    time.Time
		wantDate string // YYYY-MM-DD in the input's location
	}{
		{
			name:     "4am sleep attributed to previous night",
			input:    time.Date(2026, 3, 30, 4, 0, 0, 0, est),
			wantDate: "2026-03-29",
		},
		{
			name:     "2am sleep attributed to previous night",
			input:    time.Date(2026, 3, 30, 2, 0, 0, 0, est),
			wantDate: "2026-03-29",
		},
		{
			name:     "11:59am still attributed to previous night",
			input:    time.Date(2026, 3, 30, 11, 59, 0, 0, est),
			wantDate: "2026-03-29",
		},
		{
			name:     "noon sleep attributed to same day",
			input:    time.Date(2026, 3, 30, 12, 0, 0, 0, est),
			wantDate: "2026-03-30",
		},
		{
			name:     "11pm bedtime attributed to same day",
			input:    time.Date(2026, 3, 29, 23, 0, 0, 0, est),
			wantDate: "2026-03-29",
		},
		{
			name:     "midnight exactly attributed to previous night",
			input:    time.Date(2026, 3, 30, 0, 0, 0, 0, est),
			wantDate: "2026-03-29",
		},
		{
			name:     "UTC timezone works too",
			input:    time.Date(2026, 3, 30, 3, 0, 0, 0, time.UTC),
			wantDate: "2026-03-29",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SleepNightDate(tt.input)
			gotStr := got.Format("2006-01-02")
			if gotStr != tt.wantDate {
				t.Errorf("SleepNightDate(%s) = %s, want %s",
					tt.input.Format("2006-01-02 15:04 MST"), gotStr, tt.wantDate)
			}
		})
	}
}

package routes

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/drewbitt/meridian/internal/engine"
	"github.com/drewbitt/meridian/internal/ingest"
	"github.com/drewbitt/meridian/internal/services"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
)

func TestRecentSleepExclusion(t *testing.T) {
	app := setupApp(t)
	t.Cleanup(func() { app.Cleanup() })
	user, err := app.FindAuthRecordByEmail("users", testUserEmail)
	if err != nil {
		t.Fatal(err)
	}
	other, err := app.FindFirstRecordByFilter("users", "id != {:id}", map[string]any{"id": user.Id})
	if err != nil {
		t.Fatal(err)
	}
	wake := time.Now().UTC().Add(-time.Hour)
	sleep := ingest.SleepRecord{
		Date: ingest.SleepNightDate(wake.Add(-8 * time.Hour)), SleepStart: wake.Add(-8 * time.Hour), SleepEnd: wake,
		Source: ingest.SourceAppleHealth, DurationMinutes: 480, NapExplicit: true,
	}
	record, err := services.UpsertSleepRecord(app, user.Id, sleep)
	if err != nil {
		t.Fatal(err)
	}
	otherSleep := sleep
	otherSleep.Source = ingest.SourceGadgetbridge
	privateRecord, err := services.UpsertSleepRecord(app, other.Id, otherSleep)
	if err != nil {
		t.Fatal(err)
	}
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	registerSleepRoutes(&core.ServeEvent{Router: router}, app)
	registerDashboardRoutes(&core.ServeEvent{Router: router}, app)
	handler, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	token := tokenFor(t, app, testUserEmail)
	request := func(method, path, body, site string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", token)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", site)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s %s: status = %d, want %d", method, path, response.Code, status)
		}
		return response.Body.String()
	}
	history := request(http.MethodGet, "/sleep", "", "same-origin", http.StatusOK)
	if !strings.Contains(history, "Apple Health") || strings.Contains(history, "Gadgetbridge") {
		t.Fatal("sleep history must display only the signed-in user's records")
	}
	path := "/sleep/" + record.Id + "/forecast"
	request(http.MethodPost, "/sleep/"+privateRecord.Id+"/forecast", "excluded=true", "same-origin", http.StatusNotFound)
	request(http.MethodPost, path, "excluded=true", "cross-site", http.StatusForbidden)
	if err := services.RefreshSchedule(app, user.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB().NewQuery(`CREATE TRIGGER block_schedule_update BEFORE UPDATE ON energy_schedules
		BEGIN SELECT RAISE(ABORT, 'simulated cache write failure'); END`).Execute(); err != nil {
		t.Fatal(err)
	}
	request(http.MethodPost, path, "excluded=true", "same-origin", http.StatusInternalServerError)
	if _, err := app.DB().NewQuery("DROP TRIGGER block_schedule_update").Execute(); err != nil {
		t.Fatal(err)
	}
	record, err = app.FindRecordById("sleep_records", record.Id)
	if err != nil {
		t.Fatal(err)
	}
	if record.GetBool("exclude_from_forecast") {
		t.Fatal("cache write failure must roll back the exclusion")
	}

	for _, excluded := range []bool{true, false} {
		form := url.Values{"excluded": {strconv.FormatBool(excluded)}}
		request(http.MethodPost, path, form.Encode(), "same-origin", http.StatusSeeOther)
		// Source sync updates measured values while keeping the user's choice.
		sleep.DurationMinutes--
		record, err = services.UpsertSleepRecord(app, user.Id, sleep)
		if err != nil {
			t.Fatal(err)
		}
		if got := record.GetBool("exclude_from_forecast"); got != excluded {
			t.Errorf("exclusion after import = %t, want %t", got, excluded)
		}
		if got := record.GetInt("duration_minutes"); got != sleep.DurationMinutes {
			t.Errorf("reimport duration = %d, want %d", got, sleep.DurationMinutes)
		}
		if debt := services.ComputeUserDebt(app, user.Id); (debt.ObservedNights == 0) != excluded {
			t.Errorf("sleep debt with exclusion=%t counts %d observed nights", excluded, debt.ObservedNights)
		}
		cached, err := app.FindFirstRecordByFilter("energy_schedules", "user = {:user}", map[string]any{"user": user.Id})
		if err != nil {
			t.Fatal(err)
		}
		var points []engine.EnergyPoint
		if err := cached.UnmarshalJSONField("schedule_json", &points); err != nil || (len(points) == 0) != excluded {
			t.Errorf("cached forecast with exclusion=%t has %d points, err=%v", excluded, len(points), err)
		}
		if excluded {
			dashboard := request(http.MethodGet, "/", "", "same-origin", http.StatusOK)
			if !strings.Contains(dashboard, "Some recent sleep is excluded") {
				t.Error("dashboard should point to the excluded record when it has no forecast")
			}
		}
	}

	request(http.MethodPost, path, "excluded=true", "same-origin", http.StatusSeeOther)
	revision := sleep
	revision.SleepStart = revision.SleepStart.Add(time.Minute)
	candidate, err := services.UpsertSleepRecord(app, user.Id, revision)
	if err != nil {
		t.Fatal(err)
	}
	if candidate.Id == record.Id || !candidate.GetBool("needs_forecast_review") {
		t.Fatal("the revised interval should be retained separately for review")
	}
	if debt := services.ComputeUserDebt(app, user.Id); debt.ObservedNights != 0 {
		t.Fatal("unreviewed overlap should be withheld from debt")
	}
	request(http.MethodPost, "/sleep/"+candidate.Id+"/forecast", "excluded=false", "same-origin", http.StatusSeeOther)
	if debt := services.ComputeUserDebt(app, user.Id); debt.ObservedNights != 1 {
		t.Fatal("including the revised interval should restore its contribution")
	}

	manual := sleep
	manual.Source = ingest.SourceManual
	manual.SleepStart = manual.SleepStart.Add(-time.Hour)
	manual.Date = ingest.SleepNightDate(manual.SleepStart)
	manualRecord, err := services.UpsertSleepRecord(app, user.Id, manual)
	if err != nil {
		t.Fatal(err)
	}
	manualPath := "/sleep/" + manualRecord.Id + "/forecast"
	form := url.Values{
		"sleep_start": {manual.SleepStart.Format("2006-01-02T15:04")},
		"sleep_end":   {manual.SleepEnd.Add(-time.Minute).Format("2006-01-02T15:04")},
		"tz":          {"UTC"},
	}
	for _, excluded := range []bool{true, false} {
		request(http.MethodPost, manualPath, "excluded=true", "same-origin", http.StatusSeeOther)
		form.Del("excluded")
		prompt := request(http.MethodPost, "/sleep", form.Encode(), "same-origin", http.StatusConflict)
		if !strings.Contains(prompt, "Save and include") || !strings.Contains(prompt, "Save and keep excluded") {
			t.Fatal("replacing excluded manual sleep should offer a forecast choice")
		}
		form.Set("excluded", strconv.FormatBool(excluded))
		request(http.MethodPost, "/sleep", form.Encode(), "same-origin", http.StatusSeeOther)
		updated, err := app.FindRecordById("sleep_records", manualRecord.Id)
		if err != nil {
			t.Fatal(err)
		}
		if updated.GetBool("exclude_from_forecast") != excluded || !updated.GetDateTime("sleep_end").Time().Equal(manual.SleepEnd.Add(-time.Minute).Truncate(time.Minute)) {
			t.Errorf("manual correction did not save the new wake time and exclusion=%t", excluded)
		}
	}

	for i := range sleepHistoryPageSize {
		newer := ingest.SleepRecord{
			Date: sleep.Date, SleepStart: wake.Add(time.Duration(i) * time.Minute), SleepEnd: wake.Add(time.Duration(i+1) * time.Minute),
			Source: ingest.SourceHealthConnect, DurationMinutes: 1,
		}
		if _, err := services.UpsertSleepRecord(app, user.Id, newer); err != nil {
			t.Fatal(err)
		}
	}
	firstPage := request(http.MethodGet, "/sleep", "", "same-origin", http.StatusOK)
	secondPage := request(http.MethodGet, "/sleep?page=2", "", "same-origin", http.StatusOK)
	if !strings.Contains(firstPage, "Older records") || strings.Contains(firstPage, path) || !strings.Contains(secondPage, path) {
		t.Error("the older model input should be reachable on the second page")
	}
}

func TestSleepEntryRejectsFutureWakeTime(t *testing.T) {
	start := time.Now().Add(-8 * time.Hour).Format("2006-01-02T15:04")
	end := time.Now().Add(2 * time.Hour).Format("2006-01-02T15:04")
	form := url.Values{
		"sleep_start": {start},
		"sleep_end":   {end},
		"tz":          {"America/New_York"},
	}
	headers := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}

	(&tests.ApiScenario{
		Name:            "future wake time",
		Method:          http.MethodPost,
		URL:             "/sleep",
		Body:            strings.NewReader(form.Encode()),
		Headers:         headers,
		ExpectedStatus:  http.StatusBadRequest,
		ExpectedContent: []string{"Wake time cannot be in the future"},
		TestAppFactory:  setupApp,
		BeforeTestFunc: func(t testing.TB, app *tests.TestApp, e *core.ServeEvent) {
			registerSleepRoutes(e, app)
			headers["Authorization"] = tokenFor(t, app, testUserEmail)
		},
	}).Test(t)
}

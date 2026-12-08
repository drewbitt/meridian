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
	wake := time.Now().Add(-time.Hour)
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

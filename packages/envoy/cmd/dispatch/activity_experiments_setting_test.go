package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_ACTIVITY_EXPERIMENTS":    activityExperimentsSettingReachesTheRoute,
	"DISPATCH_MLFLOW_URL":              mlflowSettingsMakeTheGradeClient,
	"DISPATCH_MLFLOW_GRADE_EXPERIMENT": mlflowSettingsMakeTheGradeClient,
})

// mlflowSettingsMakeTheGradeClient gives the reader a grade client only when both settings are set
// and valid, and refuses startup for one without the other or a URL or experiment it cannot use.
func mlflowSettingsMakeTheGradeClient(t *testing.T) {
	if boot := resolveWith(t, nil); boot.ExperimentGrades != nil {
		t.Error("with neither setting the boot config has a grade client")
	}
	both := map[string]string{"DISPATCH_MLFLOW_URL": "http://mlflow.example:5000", "DISPATCH_MLFLOW_GRADE_EXPERIMENT": "7"}
	if boot := resolveWith(t, both); boot.ExperimentGrades == nil {
		t.Error("with both settings the boot config has no grade client")
	}
	refusedWith(t, map[string]string{"DISPATCH_MLFLOW_URL": "http://mlflow.example:5000"}, "DISPATCH_MLFLOW_GRADE_EXPERIMENT is unset")
	refusedWith(t, map[string]string{"DISPATCH_MLFLOW_GRADE_EXPERIMENT": "7"}, "DISPATCH_MLFLOW_URL is unset")
	refusedWith(t, map[string]string{"DISPATCH_MLFLOW_URL": "http://mlflow.example:5000/api", "DISPATCH_MLFLOW_GRADE_EXPERIMENT": "7"},
		"is not an http or https URL with a host alone")
	refusedWith(t, map[string]string{"DISPATCH_MLFLOW_URL": "http://mlflow.example:5000", "DISPATCH_MLFLOW_GRADE_EXPERIMENT": "grades"},
		"is not an MLflow experiment ID")
}

// activityExperimentsSettingReachesTheRoute reads by=experiment for a project that does not exist:
// with the reader off the route finds no reader and answers NOT_FOUND before it looks at the
// project, and with it on the reader is there and the project is what is missing.
func activityExperimentsSettingReachesTheRoute(t *testing.T) {
	for _, row := range []struct {
		name      string
		overrides map[string]string
		code      string
	}{
		{name: "unset", code: "NOT_FOUND"},
		{name: "empty", overrides: map[string]string{"DISPATCH_ACTIVITY_EXPERIMENTS": ""}, code: "NOT_FOUND"},
		{name: "off", overrides: map[string]string{"DISPATCH_ACTIVITY_EXPERIMENTS": "off"}, code: "NOT_FOUND"},
		{name: "on", overrides: map[string]string{"DISPATCH_ACTIVITY_EXPERIMENTS": "on"}, code: "PROJECT_NOT_FOUND"},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler := routerFor(t, resolveWith(t, row.overrides), routes.AppContextOptions{Store: storetest.Open(t)})
			response := httptest.NewRecorder()
			path := "http://dispatch.test/api/v2/activity?project=NOWHERE&by=experiment&from=2027-01-01T00:00:00Z&to=2027-01-01T04:00:00Z"
			handler.ServeHTTP(response, signedIn(t, httptest.NewRequest(http.MethodGet, path, nil), "alice@example.com"))
			var body struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusNotFound || body.Code != row.code {
				t.Errorf("GET %s = %d %s, want 404 %s", path, response.Code, response.Body.String(), row.code)
			}
		})
	}
	for _, value := range []string{"ON", "On", " on", "1", "true", "yes"} {
		refusedWith(t, map[string]string{"DISPATCH_ACTIVITY_EXPERIMENTS": value}, `DISPATCH_ACTIVITY_EXPERIMENTS="`+value+`" (expected on or off)`)
	}
}

package main

import (
	"encoding/json"
	"maps"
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
	"DISPATCH_MLFLOW_ACCOUNT":          mlflowSettingsMakeTheGradeClient,
	"DISPATCH_MLFLOW_AUDIENCE":         mlflowSettingsMakeTheGradeClient,
})

func mlflowSettingsMakeTheGradeClient(t *testing.T) {
	if boot := resolveWith(t, nil); boot.ExperimentGrades != nil {
		t.Error("with no MLflow setting the boot config has a grade client")
	}
	all := map[string]string{"DISPATCH_MLFLOW_URL": "https://mlflow.example", "DISPATCH_MLFLOW_GRADE_EXPERIMENT": "7",
		"DISPATCH_MLFLOW_ACCOUNT": "reader@example-project.iam.gserviceaccount.com", "DISPATCH_MLFLOW_AUDIENCE": "000000000000-example.apps.googleusercontent.com"}
	if boot := resolveWith(t, all); boot.ExperimentGrades == nil {
		t.Error("with all four settings the boot config has no grade client")
	}
	with := func(name, value string) map[string]string {
		changed := maps.Clone(all)
		changed[name] = value
		return changed
	}
	const together = "DISPATCH_MLFLOW_URL, DISPATCH_MLFLOW_GRADE_EXPERIMENT, DISPATCH_MLFLOW_ACCOUNT, DISPATCH_MLFLOW_AUDIENCE set together, or none of them: "
	refusedWith(t, with("DISPATCH_MLFLOW_GRADE_EXPERIMENT", ""), together+
		"DISPATCH_MLFLOW_URL and DISPATCH_MLFLOW_ACCOUNT and DISPATCH_MLFLOW_AUDIENCE set, DISPATCH_MLFLOW_GRADE_EXPERIMENT unset")
	refusedWith(t, map[string]string{"DISPATCH_MLFLOW_AUDIENCE": all["DISPATCH_MLFLOW_AUDIENCE"]}, together+
		"DISPATCH_MLFLOW_AUDIENCE set, DISPATCH_MLFLOW_URL and DISPATCH_MLFLOW_GRADE_EXPERIMENT and DISPATCH_MLFLOW_ACCOUNT unset")
	for _, name := range []string{"DISPATCH_MLFLOW_URL", "DISPATCH_MLFLOW_GRADE_EXPERIMENT", "DISPATCH_MLFLOW_ACCOUNT", "DISPATCH_MLFLOW_AUDIENCE"} {
		refusedWith(t, with(name, ""), name+" unset")
		refusedWith(t, map[string]string{name: all[name]}, ": "+name+" set, ")
	}
	refusedWith(t, with("DISPATCH_MLFLOW_ACCOUNT", "reader@example.com"), "is not the email of a Google service account")
	refusedWith(t, with("DISPATCH_MLFLOW_AUDIENCE", "https://mlflow.example"), "DISPATCH_MLFLOW_AUDIENCE is not the client ID of an OAuth client")
	refusedWith(t, with("DISPATCH_MLFLOW_AUDIENCE", "example.apps.googleusercontent.com"), "DISPATCH_MLFLOW_AUDIENCE is not the client ID of an OAuth client")
	t.Run("config check names each of the four", func(t *testing.T) {
		requireConfigCheck(t, map[string]string{"DISPATCH_MLFLOW_AUDIENCE": all["DISPATCH_MLFLOW_AUDIENCE"]}, 1,
			"DISPATCH_MLFLOW_URL: invalid", "DISPATCH_MLFLOW_GRADE_EXPERIMENT: invalid", "DISPATCH_MLFLOW_ACCOUNT: invalid",
			"DISPATCH_MLFLOW_AUDIENCE: invalid")
	})
	refusedWith(t, with("DISPATCH_MLFLOW_URL", "https://mlflow.example/api"), "is not an https URL, or http on this machine, with a host alone")
	refusedWith(t, with("DISPATCH_MLFLOW_URL", "http://mlflow.example:5000"), "is not an https URL, or http on this machine, with a host alone")
	refusedWith(t, with("DISPATCH_MLFLOW_URL", "mlflow.example"), "DISPATCH_MLFLOW_URL is not an https URL")
	refusedWith(t, with("DISPATCH_MLFLOW_GRADE_EXPERIMENT", "grades"), "is not an MLflow experiment ID")
}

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

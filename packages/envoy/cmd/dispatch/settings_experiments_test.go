package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

const testMLflowAccount = "dispatch-mlflow@example-project.iam.gserviceaccount.com"

var mlflowAccess = map[string]string{
	"DISPATCH_MLFLOW_URL":             "https://mlflow.example/base/",
	"DISPATCH_MLFLOW_AUDIENCE":        "123456789012-example.apps.googleusercontent.com",
	"DISPATCH_MLFLOW_ACCOUNT":         testMLflowAccount,
	"DISPATCH_MLFLOW_EXPERIMENT_NAME": "Fixture Larkspur + Counters",
}

func withMLflowAccess(overrides map[string]string) map[string]string {
	values := maps.Clone(mlflowAccess)
	for name, value := range overrides {
		if value == "" {
			delete(values, name)
			continue
		}
		values[name] = value
	}
	return values
}

// Each experiment setting reaches the router's options (appContextOptions) as the API reads it, a
// partial MLflow access refuses startup naming each setting it leaves unset, and a value of no
// form refuses startup naming its setting; with none set, the API reads no MLflow run.
var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MLFLOW_URL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.Experiments != (api.ExperimentSettings{}) {
			t.Errorf("no experiment setting: Experiments = %+v, want none", boot.Experiments)
		}
		boot := resolveWith(t, withMLflowAccess(nil))
		want := api.ExperimentSettings{
			MLflowURL:            "https://mlflow.example/base",
			MLflowAudience:       "123456789012-example.apps.googleusercontent.com",
			MLflowAccount:        "dispatch-mlflow@example-project.iam.gserviceaccount.com",
			MLflowExperimentName: "Fixture Larkspur + Counters",
		}
		if boot.Experiments != want {
			t.Errorf("MLflow settings: Experiments = %+v, want %+v", boot.Experiments, want)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.Experiments != want {
			t.Errorf("MLflow settings: the router was handed %+v, want %+v", options.Experiments, want)
		}
		for _, value := range []string{"http://mlflow.example", "mlflow.example", "https://user:secret@mlflow.example", "https://mlflow.example/?tenant=a"} {
			refusedWith(t, withMLflowAccess(map[string]string{"DISPATCH_MLFLOW_URL": value}), "DISPATCH_MLFLOW_URL")
		}
		refusedWith(t, map[string]string{"DISPATCH_MLFLOW_URL": "https://mlflow.example"},
			"DISPATCH_MLFLOW_URL, DISPATCH_MLFLOW_AUDIENCE and DISPATCH_MLFLOW_ACCOUNT are set together or not at all: DISPATCH_MLFLOW_AUDIENCE and DISPATCH_MLFLOW_ACCOUNT are unset")
	},
	"DISPATCH_MLFLOW_AUDIENCE": func(t *testing.T) {
		if boot := resolveWith(t, withMLflowAccess(map[string]string{"DISPATCH_MLFLOW_AUDIENCE": " mlflow-audience "})); boot.Experiments.MLflowAudience != "mlflow-audience" {
			t.Errorf("DISPATCH_MLFLOW_AUDIENCE: audience = %q, want mlflow-audience", boot.Experiments.MLflowAudience)
		}
		refusedWith(t, withMLflowAccess(map[string]string{"DISPATCH_MLFLOW_AUDIENCE": ""}), "set together or not at all: DISPATCH_MLFLOW_AUDIENCE is unset")
		refusedWith(t, map[string]string{"DISPATCH_MLFLOW_AUDIENCE": "mlflow-audience"}, "DISPATCH_MLFLOW_URL and DISPATCH_MLFLOW_ACCOUNT are unset")
	},
	"DISPATCH_MLFLOW_ACCOUNT": func(t *testing.T) {
		if boot := resolveWith(t, withMLflowAccess(nil)); boot.Experiments.MLflowAccount != "dispatch-mlflow@example-project.iam.gserviceaccount.com" {
			t.Errorf("DISPATCH_MLFLOW_ACCOUNT: account = %q, want the service account's email", boot.Experiments.MLflowAccount)
		}
		for _, value := range []string{"123456789012345678901", "person@example.com", "dispatch-mlflow"} {
			refusedWith(t, withMLflowAccess(map[string]string{"DISPATCH_MLFLOW_ACCOUNT": value}), "DISPATCH_MLFLOW_ACCOUNT is not a service account's email")
		}
		refusedWith(t, withMLflowAccess(map[string]string{"DISPATCH_MLFLOW_ACCOUNT": ""}), "set together or not at all: DISPATCH_MLFLOW_ACCOUNT is unset")
	},
	"DISPATCH_MLFLOW_EXPERIMENT_NAME": func(t *testing.T) {
		const name = "DISPATCH_MLFLOW_EXPERIMENT_NAME"
		boot := resolveWith(t, withMLflowAccess(map[string]string{name: " \t Fixture Larkspur + Counters \n"}))
		if got := boot.Experiments.MLflowExperimentName; got != "Fixture Larkspur + Counters" {
			t.Errorf("%s = %q, want the trimmed experiment name", name, got)
		}
		want := boot.Experiments
		want.MLflowExperimentName = ""
		for _, blank := range []string{"", " \t\n "} {
			boot := resolveWith(t, withMLflowAccess(map[string]string{name: blank}))
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.Experiments != want {
				t.Errorf("the router was handed %+v with an unset or blank experiment name, want %+v", options.Experiments, want)
			}
		}
	},
	"DISPATCH_EXPERIMENT_RESULT_CACHE_PUBLIC_ONLY": func(t *testing.T) {
		const name = "DISPATCH_EXPERIMENT_RESULT_CACHE_PUBLIC_ONLY"
		for _, value := range []string{"", "off", "on"} {
			boot := resolveWith(t, map[string]string{name: value})
			options := appContextOptions(boot, routes.AppContextOptions{})
			if want := value == "on"; options.Experiments.ResultCachePublicOnly != want {
				t.Errorf("%s=%q: router received ResultCachePublicOnly=%t, want %t",
					name, value, options.Experiments.ResultCachePublicOnly, want)
			}
		}
		refusedWith(t, map[string]string{name: "true"}, "expected on, off or unset")
	},
})

func TestConfigCheckAcceptsMLflowWithOrWithoutAnExperimentName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "Fixture Larkspur + Counters"} {
		env := withMLflowAccess(map[string]string{"DISPATCH_MLFLOW_EXPERIMENT_NAME": name})
		out, errOut := requireConfigCheck(t, env, 0, "config check: OK")
		if name != "" && (strings.Contains(out, name) || strings.Contains(errOut, name)) {
			t.Error("config check printed the experiment name")
		}
	}
}

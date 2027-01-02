package main

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mlflowgrades"
)

var _ = declareSettingGroup(settingGroup{
	Order: 114,
	Settings: []setting{
		{Name: "DISPATCH_ACTIVITY_EXPERIMENTS", Default: "`off`", Required: "no",
			Description: "`on` serves `GET /api/v2/activity` with `by=experiment`: the experiments of a project, each marked on its issues by the label `experiment:<id>`, and with `include=numbers` what each delivered, what it cost and how its agent time splits. Unset, empty or `off` leaves that reader out, and the route answers 404 for `by=experiment` with nothing read. Any other value refuses startup."},
		{Name: "DISPATCH_MLFLOW_URL", Default: "unset", Required: "no",
			Description: "The MLflow tracking server that holds the grader's counts of the experiments, as `http://<host>:<port>` or `https://<host>` with no path. Set with `DISPATCH_MLFLOW_GRADE_EXPERIMENT`, the experiment's numbers carry the grader's counts from its one run there, the experiment's own record: Dispatch sends only `runs/search` for the run's tag `experiment.id` and `metrics/get-history` for its `checked.score`, `checked.points`, `total.points`, `ci.not_graded`, `functions.judged`, `functions.proved`, `functions.linked`, `functions.unmeasured` and `total.functions`, at most a few seconds for each experiment and page, and keeps each record five minutes, with the time it read it. MLflow has no sign-in, so a caller it admits could also write; Dispatch sends these two reads only. Unset, the counts are null beside `no_grader_data`. One of the two set without the other, or a value that is no such URL, refuses startup."},
		{Name: "DISPATCH_MLFLOW_GRADE_EXPERIMENT", Default: "unset", Required: "with `DISPATCH_MLFLOW_URL`",
			Description: "The ID of the MLflow experiment that holds one run for each experiment, the run whose tag `experiment.id` is the experiment's ID. Digits only."},
	},
})

func experimentGrades(env settingValues, problems *settingProblems) *mlflowgrades.Client {
	base := strings.TrimSpace(env.get("DISPATCH_MLFLOW_URL"))
	experiment := strings.TrimSpace(env.get("DISPATCH_MLFLOW_GRADE_EXPERIMENT"))
	if base == "" && experiment == "" {
		return nil
	}
	valid := true
	switch {
	case base == "":
		problems.invalid("DISPATCH_MLFLOW_URL", errors.New("DISPATCH_MLFLOW_URL is unset, and DISPATCH_MLFLOW_GRADE_EXPERIMENT goes with it: set both or neither"))
		valid = false
	case mlflowgrades.CheckURL(base) != nil:
		problems.invalid("DISPATCH_MLFLOW_URL", errors.New("DISPATCH_MLFLOW_URL is not an http or https URL with a host alone"))
		valid = false
	}
	switch {
	case experiment == "":
		problems.invalid("DISPATCH_MLFLOW_GRADE_EXPERIMENT", errors.New("DISPATCH_MLFLOW_GRADE_EXPERIMENT is unset, and DISPATCH_MLFLOW_URL goes with it: set both or neither"))
		valid = false
	case mlflowgrades.CheckExperiment(experiment) != nil:
		problems.invalid("DISPATCH_MLFLOW_GRADE_EXPERIMENT", errors.New("DISPATCH_MLFLOW_GRADE_EXPERIMENT is not an MLflow experiment ID"))
		valid = false
	}
	if !valid {
		return nil
	}
	client, err := mlflowgrades.New(base, experiment)
	if err != nil {
		problems.invalid("DISPATCH_MLFLOW_URL", errors.New("DISPATCH_MLFLOW_URL and DISPATCH_MLFLOW_GRADE_EXPERIMENT do not make an MLflow client"))
		return nil
	}
	return client
}

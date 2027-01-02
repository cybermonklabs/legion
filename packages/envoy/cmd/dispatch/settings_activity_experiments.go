package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/mlflowgrades"
)

var _ = declareSettingGroup(settingGroup{
	Order: 117,
	Settings: []setting{
		{Name: "DISPATCH_ACTIVITY_EXPERIMENTS", Default: "`off`", Required: "no",
			Description: "`on` serves `GET /api/v2/activity` with `by=experiment`: the experiments of a project, each marked on its issues by the label `experiment:<id>`, and with `include=numbers` what each delivered, what it cost and how its agent time splits. Unset, empty or `off` leaves that reader out, and the route answers 404 for `by=experiment` with nothing read. Any other value refuses startup."},
		{Name: "DISPATCH_MLFLOW_URL", Default: "unset", Required: "no",
			Description: "The MLflow tracking server that holds the grader's counts of the experiments, as `https://<host>` with no path (or `http://<host>:<port>` on this machine). Set with `DISPATCH_MLFLOW_GRADE_EXPERIMENT`, `DISPATCH_MLFLOW_ACCOUNT` and `DISPATCH_MLFLOW_AUDIENCE`, the experiment's numbers carry the grader's counts from its one run there, the experiment's own record: Dispatch sends only `runs/search` for the run's tag `experiment.id` and `metrics/get-history` for its `checked.score`, `checked.points`, `total.points`, `ci.not_graded`, `functions.judged`, `functions.proved`, `functions.linked`, `functions.unmeasured` and `total.functions`, each with an ID token of `DISPATCH_MLFLOW_ACCOUNT`, at most a few seconds for each experiment and page, and keeps each record five minutes, with the time it read it. A caller that MLflow's Identity-Aware Proxy admits could also write; Dispatch sends these two reads only. Unset with the other three, the counts are null beside `no_grader_data`. One of the four set without the others, a value that is no such URL or an account that is no Google service account's email refuses startup."},
		{Name: "DISPATCH_MLFLOW_GRADE_EXPERIMENT", Default: "unset", Required: "with `DISPATCH_MLFLOW_URL`",
			Description: "The ID of the MLflow experiment that holds one run for each experiment, the run whose tag `experiment.id` is the experiment's ID. Digits only."},
		{Name: "DISPATCH_MLFLOW_ACCOUNT", Default: "unset", Required: "with `DISPATCH_MLFLOW_URL`",
			Description: "The Google service account whose ID token each request to `DISPATCH_MLFLOW_URL` carries, the account MLflow's Identity-Aware Proxy admits. Dispatch's own Google identity mints the token with IAM Credentials' `generateIdToken`, as for `DISPATCH_BROKER_SERVICE_ACCOUNT`, and keeps it until five minutes before it ends."},
		{Name: "DISPATCH_MLFLOW_AUDIENCE", Default: "unset", Required: "with `DISPATCH_MLFLOW_URL`",
			Description: "The audience of the ID token of `DISPATCH_MLFLOW_ACCOUNT`: the OAuth client ID of MLflow's Identity-Aware Proxy, as `<number>-<id>.apps.googleusercontent.com`."},
	},
})

var serviceAccount = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*@[a-z0-9][a-z0-9.-]*\.gserviceaccount\.com$`)

var oauthClientID = regexp.MustCompile(`^[0-9]+-[a-z0-9]+\.apps\.googleusercontent\.com$`)

var mlflowSettings = []string{"DISPATCH_MLFLOW_URL", "DISPATCH_MLFLOW_GRADE_EXPERIMENT", "DISPATCH_MLFLOW_ACCOUNT", "DISPATCH_MLFLOW_AUDIENCE"}

func experimentGrades(env settingValues, problems *settingProblems) *mlflowgrades.Client {
	values := map[string]string{}
	var set, unset []string
	for _, name := range mlflowSettings {
		if values[name] = strings.TrimSpace(env.get(name)); values[name] != "" {
			set = append(set, name)
		} else {
			unset = append(unset, name)
		}
	}
	if len(set) == 0 {
		mlflowIAMURL(env, false, problems)
		return nil
	}
	iam, iamTaken := mlflowIAMURL(env, true, problems)
	valid := len(unset) == 0 && iamTaken
	if !valid {
		together := fmt.Errorf("%s set together, or none of them: %s set, %s unset", strings.Join(mlflowSettings, ", "),
			strings.Join(set, " and "), strings.Join(unset, " and "))
		for _, name := range mlflowSettings {
			problems.invalid(name, together)
		}
	}
	if account := values["DISPATCH_MLFLOW_ACCOUNT"]; account != "" && !serviceAccount.MatchString(account) {
		problems.invalid("DISPATCH_MLFLOW_ACCOUNT", errors.New("DISPATCH_MLFLOW_ACCOUNT is not the email of a Google service account"))
		valid = false
	}
	if audience := values["DISPATCH_MLFLOW_AUDIENCE"]; audience != "" && !oauthClientID.MatchString(audience) {
		problems.invalid("DISPATCH_MLFLOW_AUDIENCE", errors.New("DISPATCH_MLFLOW_AUDIENCE is not the client ID of an OAuth client"))
		valid = false
	}
	if values["DISPATCH_MLFLOW_URL"] != "" && mlflowgrades.CheckURL(values["DISPATCH_MLFLOW_URL"]) != nil {
		problems.invalid("DISPATCH_MLFLOW_URL", errors.New("DISPATCH_MLFLOW_URL is not an https URL, or http on this machine, with a host alone"))
		valid = false
	}
	if values["DISPATCH_MLFLOW_GRADE_EXPERIMENT"] != "" && mlflowgrades.CheckExperiment(values["DISPATCH_MLFLOW_GRADE_EXPERIMENT"]) != nil {
		problems.invalid("DISPATCH_MLFLOW_GRADE_EXPERIMENT", errors.New("DISPATCH_MLFLOW_GRADE_EXPERIMENT is not an MLflow experiment ID"))
		valid = false
	}
	if !valid {
		return nil
	}
	tokens, err := cipherclient.NewAccountIDTokens(cipherclient.AccountIDTokensConfig{Account: values["DISPATCH_MLFLOW_ACCOUNT"],
		Audience: values["DISPATCH_MLFLOW_AUDIENCE"], IAMCredentialsURL: iam})
	if err != nil {
		problems.invalid("DISPATCH_MLFLOW_ACCOUNT", errors.New("DISPATCH_MLFLOW_ACCOUNT and DISPATCH_MLFLOW_AUDIENCE do not make an identity token source"))
		return nil
	}
	client, err := mlflowgrades.New(values["DISPATCH_MLFLOW_URL"], values["DISPATCH_MLFLOW_GRADE_EXPERIMENT"], tokens)
	if err != nil {
		problems.invalid("DISPATCH_MLFLOW_URL", errors.New("DISPATCH_MLFLOW_URL and DISPATCH_MLFLOW_GRADE_EXPERIMENT do not make an MLflow client"))
		return nil
	}
	return client
}

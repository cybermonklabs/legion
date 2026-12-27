package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	mlflowURLSetting      = "DISPATCH_MLFLOW_URL"
	mlflowAudienceSetting = "DISPATCH_MLFLOW_AUDIENCE"
	mlflowAccountSetting  = "DISPATCH_MLFLOW_ACCOUNT"
)

var _ = declareSettingGroup(settingGroup{
	Order: 101,
	Settings: []setting{
		{Name: mlflowURLSetting, Default: "none: Dispatch reads no experiment's MLflow run", Required: "when `DISPATCH_MLFLOW_AUDIENCE` or `DISPATCH_MLFLOW_ACCOUNT` is set",
			Description: "The https base URL of the MLflow that holds each Legion experiment's own run in its MLflow experiment `linux-proof-experiments`, such as `https://mlflow.example`. " +
				"Set with `DISPATCH_MLFLOW_AUDIENCE` and `DISPATCH_MLFLOW_ACCOUNT` or not at all; a partial set refuses startup. " +
				"Set, `GET /api/v2/projects/{key}/activity/experiments/{label}` answers `record`: the one active run whose tag `experiment.id` is the label's id, and its readings of the six progress metrics in the window, read from MLflow at each request with `DISPATCH_MLFLOW_ACCOUNT`'s identity token as its bearer. " +
				"Unset, `record` is null and its source says Dispatch's MLflow access is not configured. A URL that is not https, or that holds a user name, a password, a query or a fragment, refuses startup."},
		{Name: mlflowAudienceSetting, Required: "when `DISPATCH_MLFLOW_URL` is set",
			Description: "The audience of the Google identity token that MLflow's identity-aware proxy admits, its OAuth client id, such as `<number>-<id>.apps.googleusercontent.com`."},
		{Name: mlflowAccountSetting, Required: "when `DISPATCH_MLFLOW_URL` is set",
			Description: "The email of the service account whose identity token Dispatch sends MLflow. Dispatch mints it at each read with IAM Credentials' `generateIdToken` for `DISPATCH_MLFLOW_AUDIENCE`, with `includeEmail`, paid for with its own principal's access token from the metadata server (on GKE, its Workload Identity principal), " +
				"which needs `roles/iam.serviceAccountOpenIdTokenCreator` on the account; the account needs access through MLflow's proxy. A value that is not a service account's email refuses startup."},
	},
})

var mlflowSettings = []string{mlflowURLSetting, mlflowAudienceSetting, mlflowAccountSetting}

func experimentSettings(env settingValues, problems *settingProblems) api.ExperimentSettings {
	var experiments api.ExperimentSettings
	values := make([]string, len(mlflowSettings))
	var unset []string
	for index, name := range mlflowSettings {
		if values[index] = strings.TrimSpace(env.get(name)); values[index] == "" {
			unset = append(unset, name)
		}
	}
	if len(unset) == len(mlflowSettings) {
		return experiments
	}
	if len(unset) > 0 {
		err := fmt.Errorf("%s, %s and %s are set together or not at all: %s %s unset",
			mlflowURLSetting, mlflowAudienceSetting, mlflowAccountSetting, strings.Join(unset, " and "), pluralIs(len(unset)))
		problems.group("required", err, unset...)
	}
	var address string
	var addressErr, accountErr error
	if values[0] != "" {
		address, addressErr = mlflowURL(values[0])
		problems.invalid(mlflowURLSetting, addressErr)
	}
	if values[2] != "" && (!strings.Contains(values[2], "@") || !cipherclient.ServiceAccountShaped(values[2])) {
		accountErr = fmt.Errorf("%s is not a service account's email, such as name@project.iam.gserviceaccount.com", mlflowAccountSetting)
		problems.invalid(mlflowAccountSetting, accountErr)
	}
	if len(unset) > 0 || addressErr != nil || accountErr != nil {
		return experiments
	}
	experiments.MLflowURL, experiments.MLflowAudience, experiments.MLflowAccount = address, values[1], values[2]
	return experiments
}

func mlflowURL(raw string) (string, error) {
	address, err := httpURLSetting(mlflowURLSetting, "MLflow's base URL", raw)
	if err != nil {
		return "", err
	}
	if parsed, err := url.Parse(address); err != nil || parsed.Scheme != "https" {
		return "", fmt.Errorf("%s=%q (expected an https URL: Dispatch sends its MLflow identity token there)", mlflowURLSetting, redact.URL(address))
	}
	return address, nil
}

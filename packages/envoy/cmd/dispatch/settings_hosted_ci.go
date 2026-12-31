package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	hostedCIIssuerSetting   = "DISPATCH_HOSTED_CI_ISSUER"
	hostedCIAudienceSetting = "DISPATCH_HOSTED_CI_AUDIENCE"
	hostedCIGrantsSetting   = "DISPATCH_HOSTED_CI_GRANTS"
)

var hostedCISettingNames = []string{hostedCIIssuerSetting, hostedCIAudienceSetting, hostedCIGrantsSetting}

const hostedCIUnset = "none: the hosted CI routes answer `403 HOSTED_CI_CALLER_REFUSED` (rule `configured`) and the worker job `hosted-ci-intake` is idle"

const hostedCITogether = " Optional: set all three `DISPATCH_HOSTED_CI_*` settings or none; a start with one or two of them refuses, naming the missing ones." +
	" With none set, each hosted CI route (`/api/v2/hosted-ci/...`) answers `403 HOSTED_CI_CALLER_REFUSED` naming the rule `configured`, and the worker job `hosted-ci-intake` is idle."

var _ = declareSettingGroup(settingGroup{
	Order: 87,
	Settings: []setting{
		{Name: hostedCIIssuerSetting, Default: hostedCIUnset, Required: "when `DISPATCH_HOSTED_CI_AUDIENCE` or `DISPATCH_HOSTED_CI_GRANTS` is set",
			Description: "The OIDC issuer of the tokens GitHub-hosted jobs send to the hosted CI evidence routes as `Authorization: Bearer <jwt>`: an absolute https URL with no user, query or fragment, equal to the tokens' `iss`; GitHub Actions' is `https://token.actions.githubusercontent.com`." +
				" Dispatch reads the issuer's discovery document and keys when the first token comes, and answers `503 OIDC_ISSUER_UNAVAILABLE` while it cannot; a token the keys, issuer, audience or times refuse is `401 OIDC_TOKEN_INVALID`." +
				" It is not `DISPATCH_OIDC_ISSUER`: the service-token verifier never takes these tokens, and these routes never take a service token." + hostedCITogether},
		{Name: hostedCIAudienceSetting, Default: hostedCIUnset, Required: "when `DISPATCH_HOSTED_CI_ISSUER` or `DISPATCH_HOSTED_CI_GRANTS` is set",
			Description: "The audience a hosted job requests for its token to Dispatch, which every hosted CI token must carry, such as `https://dispatch.example/hosted-ci`." +
				" A Google Workload Identity audience (`//iam.googleapis.com/...`, `https://iam.googleapis.com/...` or Google STS) refuses startup, so that a token a job sends to Dispatch cannot be exchanged at Google." + hostedCITogether},
		{Name: hostedCIGrantsSetting, Default: hostedCIUnset, Required: "when `DISPATCH_HOSTED_CI_ISSUER` or `DISPATCH_HOSTED_CI_AUDIENCE` is set",
			Description: "A JSON array of the grants that admit a hosted job's token, each " +
				"`{\"name\", \"principal\", \"repository_owner_id\", \"repository_id\", \"ref\", \"job_workflow_ref\", \"environment\", \"events\", \"read\", \"census\"}`." +
				" A token is admitted only when it matches exactly one grant on its repository owner and repository ids, `ref`, a protected ref, a GitHub-hosted runner, a `workflow_ref` of that ref, `job_workflow_ref`, `environment` (absent is empty) and an event in `events`; anything else is `403 HOSTED_CI_CALLER_REFUSED`, naming the rule it failed and no claim's value." +
				" `read` lists the lower-case `owner/name` repositories whose run and job facts the grant reads (`POST /api/v2/hosted-ci/facts`); `census` lists the `{\"repository\", \"workflow\"}` scopes it may register a census of; `principal` is a label Dispatch records, naming the Workload Identity principal set the grant mirrors, and Dispatch never calls Google." +
				" The worker job `hosted-ci-intake` copies the workflow runs and jobs of every repository a grant names from the CI copy stream `ENVOY_CI_COPIES` into Postgres." +
				" Startup refuses malformed JSON, an empty array, a member no grant has, an empty name, id, ref, job workflow ref or event list, an id that is not digits, a `job_workflow_ref` whose `@` suffix is not `ref`, an event other than `push`, `schedule` and `workflow_dispatch`, a grant with neither `read` nor `census`, a repository that is not lower-case `owner/name`, a census workflow outside `.github/workflows/` and a name used twice, naming the setting and the grant's index and no value." + hostedCITogether},
	},
})

func collectHostedCISettings(env settingValues, problems *settingProblems) hostedci.Settings {
	issuer := strings.TrimSpace(env.get(hostedCIIssuerSetting))
	audience := strings.TrimSpace(env.get(hostedCIAudienceSetting))
	raw := env.get(hostedCIGrantsSetting)
	given := map[string]bool{hostedCIIssuerSetting: issuer != "", hostedCIAudienceSetting: audience != "", hostedCIGrantsSetting: strings.TrimSpace(raw) != ""}
	var set, missing []string
	for _, name := range hostedCISettingNames {
		if given[name] {
			set = append(set, name)
		} else {
			missing = append(missing, name)
		}
	}
	if len(set) == 0 {
		return hostedci.Settings{}
	}
	before := len(problems.found)
	if len(missing) > 0 {
		problems.group("required", fmt.Errorf("%s: required beside %s: hosted CI takes all three DISPATCH_HOSTED_CI_* settings or none",
			strings.Join(missing, " and "), strings.Join(set, " and ")), missing...)
	}
	if issuer != "" {
		problems.invalid(hostedCIIssuerSetting, hostedCIIssuerRefusal(issuer))
	}
	if audience != "" {
		if err := hostedci.AudienceRefusal(audience); err != nil {
			problems.invalid(hostedCIAudienceSetting, fmt.Errorf("%s: %w", hostedCIAudienceSetting, err))
		}
	}
	grants, err := hostedci.ParseGrants(raw)
	if err != nil {
		problems.invalid(hostedCIGrantsSetting, fmt.Errorf("%s: %w", hostedCIGrantsSetting, err))
	}
	if len(problems.found) > before {
		return hostedci.Settings{}
	}
	return hostedci.Settings{Issuer: issuer, Audience: audience, Grants: grants}
}

func hostedCIIssuerRefusal(issuer string) error {
	parsed, err := url.Parse(issuer)
	switch {
	case err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Opaque != "":
		return errors.New(hostedCIIssuerSetting + ": not an absolute https URL with a host")
	case parsed.User != nil:
		return errors.New(hostedCIIssuerSetting + ": the URL names a user, which no token's iss holds")
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return errors.New(hostedCIIssuerSetting + ": the URL has a query, which no token's iss holds")
	case parsed.Fragment != "" || strings.Contains(issuer, "#"):
		return errors.New(hostedCIIssuerSetting + ": the URL has a fragment, which no token's iss holds")
	}
	return nil
}

func hostedCIAdmission(settings hostedci.Settings) *hostedci.Admission {
	if !settings.Configured() {
		return hostedci.NewAdmission(nil, nil)
	}
	return hostedci.NewAdmission(oidc.NewLazyVerifier(settings.Issuer, settings.Audience), settings.Grants)
}

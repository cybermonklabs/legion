package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

const hostedCIGrantsExample = `[{"name":"envoy",` +
	`"principal":"principalSet://iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/example-pool/attribute.main_job_workflow/example-org/example-repo/.github/workflows/envoy.yaml@refs/heads/main.",` +
	`"repository_owner_id":"1000001","repository_id":"2000001","ref":"refs/heads/main",` +
	`"job_workflow_ref":"example-org/example-repo/.github/workflows/envoy.yaml@refs/heads/main","environment":"",` +
	`"events":["push","schedule","workflow_dispatch"],"read":["example-org/example-repo"],` +
	`"census":[{"repository":"example-org/example-repo","workflow":".github/workflows/envoy.yaml"}]}]`

var hostedCISettings = map[string]string{
	"DISPATCH_HOSTED_CI_ISSUER":   "https://token.actions.githubusercontent.com",
	"DISPATCH_HOSTED_CI_AUDIENCE": "https://dispatch.example/hosted-ci",
	"DISPATCH_HOSTED_CI_GRANTS":   hostedCIGrantsExample,
}

func withHostedCI(overrides map[string]string) map[string]string {
	values := maps.Clone(hostedCISettings)
	for name, value := range overrides {
		if value == "" {
			delete(values, name)
			continue
		}
		values[name] = value
	}
	return values
}

func refusedWithout(t *testing.T, overrides map[string]string, value string, naming ...string) {
	t.Helper()
	_, err := resolveBootConfig(bootEnvironment(overrides))
	if err == nil {
		t.Errorf("resolveBootConfig(%v) started, want a refusal naming %s", overrides, strings.Join(naming, " and "))
		return
	}
	for _, name := range naming {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("resolveBootConfig(%v): err = %v, want a refusal naming %s", overrides, err, name)
		}
	}
	if value != "" && strings.Contains(err.Error(), value) {
		t.Errorf("resolveBootConfig(%v): err = %v names the setting's value %q", overrides, err, value)
	}
}

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_HOSTED_CI_ISSUER": func(t *testing.T) {
		boot := resolveWith(t, nil)
		if boot.HostedCI.Configured() || boot.HostedCI.Issuer != "" {
			t.Errorf("no DISPATCH_HOSTED_CI_* setting: HostedCI = %+v, want none", boot.HostedCI)
		}
		if admission := hostedCIAdmission(boot.HostedCI); admission == nil || admission.Configured() {
			t.Errorf("no DISPATCH_HOSTED_CI_* setting: admission = %+v, want one that admits no token", admission)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.HostedCI == nil || options.HostedCI.Configured() {
			t.Errorf("no DISPATCH_HOSTED_CI_* setting: the router was handed %+v, want an admission that admits no token", options.HostedCI)
		}
		boot = resolveWith(t, withHostedCI(map[string]string{"DISPATCH_HOSTED_CI_ISSUER": " https://token.actions.githubusercontent.com\n"}))
		if boot.HostedCI.Issuer != "https://token.actions.githubusercontent.com" || !boot.HostedCI.Configured() {
			t.Errorf("DISPATCH_HOSTED_CI_ISSUER: HostedCI = %+v, want the issuer trimmed and hosted CI configured", boot.HostedCI)
		}
		if admission := hostedCIAdmission(boot.HostedCI); !admission.Configured() {
			t.Error("DISPATCH_HOSTED_CI_ISSUER: the admission admits no token, want one over the issuer's keys and the grants")
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.HostedCI == nil || !options.HostedCI.Configured() {
			t.Error("DISPATCH_HOSTED_CI_ISSUER: the router was handed no admission that admits a token")
		}
		if len(boot.OIDCIssuers) != 0 || boot.OIDCAudience != "" {
			t.Errorf("DISPATCH_HOSTED_CI_ISSUER: OIDCIssuers = %v, OIDCAudience = %q, want none: the service-token verifier never takes hosted CI tokens", boot.OIDCIssuers, boot.OIDCAudience)
		}
		boot = resolveWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": "https://token.actions.githubusercontent.com", "DISPATCH_OIDC_AUDIENCE": "agents"})
		if boot.HostedCI.Configured() || boot.HostedCI.Issuer != "" {
			t.Errorf("DISPATCH_OIDC_ISSUER alone: HostedCI = %+v, want none: only DISPATCH_HOSTED_CI_ISSUER configures hosted CI", boot.HostedCI)
		}
		for _, value := range []string{
			"http://token.example", "token.actions.githubusercontent.com", "https://", "https://user:hidden-secret@token.example",
			"https://token.example/?hidden-secret=1", "https://token.example/#hidden-secret",
		} {
			refusedWithout(t, withHostedCI(map[string]string{"DISPATCH_HOSTED_CI_ISSUER": value}), "hidden-secret", "DISPATCH_HOSTED_CI_ISSUER")
		}
		refusedWithout(t, map[string]string{"DISPATCH_HOSTED_CI_ISSUER": hostedCISettings["DISPATCH_HOSTED_CI_ISSUER"]}, "",
			"DISPATCH_HOSTED_CI_AUDIENCE", "DISPATCH_HOSTED_CI_GRANTS")
	},
	"DISPATCH_HOSTED_CI_AUDIENCE": func(t *testing.T) {
		boot := resolveWith(t, withHostedCI(map[string]string{"DISPATCH_HOSTED_CI_AUDIENCE": " dispatch-hosted-ci "}))
		if boot.HostedCI.Audience != "dispatch-hosted-ci" || !boot.HostedCI.Configured() {
			t.Errorf("DISPATCH_HOSTED_CI_AUDIENCE: HostedCI = %+v, want the audience trimmed and hosted CI configured", boot.HostedCI)
		}
		for _, value := range []string{
			"//iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/example-pool/providers/example-provider",
			"https://iam.googleapis.com/projects/123456/locations/global/workloadIdentityPools/example-pool/providers/example-provider",
			"https://sts.googleapis.com",
		} {
			refusedWithout(t, withHostedCI(map[string]string{"DISPATCH_HOSTED_CI_AUDIENCE": value}), value, "DISPATCH_HOSTED_CI_AUDIENCE")
		}
		refusedWithout(t, map[string]string{"DISPATCH_HOSTED_CI_AUDIENCE": "dispatch-hosted-ci"}, "",
			"DISPATCH_HOSTED_CI_ISSUER", "DISPATCH_HOSTED_CI_GRANTS")
	},
	"DISPATCH_HOSTED_CI_GRANTS": func(t *testing.T) {
		boot := resolveWith(t, withHostedCI(nil))
		if grants := boot.HostedCI.Grants; len(grants) != 1 || grants[0].Name != "envoy" || !grants[0].ReadsRepository("example-org/example-repo") {
			t.Errorf("DISPATCH_HOSTED_CI_GRANTS: grants = %+v, want the one grant envoy, which reads example-org/example-repo", grants)
		}
		if grants := hostedCIAdmission(boot.HostedCI).Grants(); len(grants) != 1 || grants[0].Name != "envoy" {
			t.Errorf("DISPATCH_HOSTED_CI_GRANTS: the admission's grants = %+v, want the grant envoy", grants)
		}
		const hidden = "hidden-grant-value-0123"
		for _, value := range []string{
			"not a JSON array " + hidden,
			"[]",
			strings.Replace(hostedCIGrantsExample, `"ref":"refs/heads/main"`, `"ref":"refs/heads/`+hidden+`"`, 1),
			strings.Replace(hostedCIGrantsExample, `"events":["push"`, `"events":["pull_request"`, 1),
			strings.Replace(hostedCIGrantsExample, `"name":"envoy"`, `"name":"envoy","`+hidden+`":true`, 1),
		} {
			refusedWithout(t, withHostedCI(map[string]string{"DISPATCH_HOSTED_CI_GRANTS": value}), hidden, "DISPATCH_HOSTED_CI_GRANTS")
		}
		refusedWithout(t, map[string]string{"DISPATCH_HOSTED_CI_GRANTS": hostedCIGrantsExample}, "",
			"DISPATCH_HOSTED_CI_ISSUER", "DISPATCH_HOSTED_CI_AUDIENCE")
	},
})

func TestConfigCheckTakesTheHostedCISettingsTogetherAndNamesTheMissingOnes(t *testing.T) {
	t.Parallel()
	requireConfigCheck(t, maps.Clone(hostedCISettings), 0, "config check: OK")
	for _, row := range []struct {
		set     string
		missing []string
	}{
		{"DISPATCH_HOSTED_CI_ISSUER", []string{"DISPATCH_HOSTED_CI_AUDIENCE", "DISPATCH_HOSTED_CI_GRANTS"}},
		{"DISPATCH_HOSTED_CI_AUDIENCE", []string{"DISPATCH_HOSTED_CI_ISSUER", "DISPATCH_HOSTED_CI_GRANTS"}},
		{"DISPATCH_HOSTED_CI_GRANTS", []string{"DISPATCH_HOSTED_CI_ISSUER", "DISPATCH_HOSTED_CI_AUDIENCE"}},
	} {
		t.Run(row.set+" alone", func(t *testing.T) {
			t.Parallel()
			want := make([]string, 0, len(row.missing))
			for _, name := range row.missing {
				want = append(want, name+": required")
			}
			_, errOut := requireConfigCheck(t, map[string]string{row.set: hostedCISettings[row.set]}, 1, want...)
			if strings.Contains(errOut, row.set+":") {
				t.Errorf("config check named %s, the one setting set, want only the missing ones:\n%s", row.set, errOut)
			}
		})
	}
}

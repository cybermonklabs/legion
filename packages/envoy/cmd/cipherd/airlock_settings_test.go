package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const githubReadProfile = `{"name": "EXAMPLE_APP_READ", "source": "EXAMPLE_APP",
	"github": {"accounts": ["acme-org"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`

const deelKind = `{"name": "deel", "hosts": ["api.deel.com"], "ways": ["swap"]}`

const deelKindFile = `{"kinds": [` + deelKind + `], "profiles": []}`

func TestMainServesAGitHubProfileWithoutTheAirlock(t *testing.T) {
	t.Parallel()
	const (
		podAudience  = "example-broker-pod"
		service      = "example-service"
		loginAccount = "system:serviceaccount:example-system:example-service-login"
		podAccount   = "system:serviceaccount:example:example-worker"
	)
	stand, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(stand.Close)
	stand.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{"acme-org": 7}}).Answer)
	value, err := json.Marshal(policytest.TypeValue(policy.TypeGitHubApp))
	if err != nil {
		t.Fatal(err)
	}
	memorySecretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeWhole(t, memorySecretsFile, `{"secrets": [
		{"name": "`+testSecretsPrefix+`example-app",
		 "tags": {"owner": "`+service+`", "tier": "agent", "`+policy.TagType+`": "`+policy.TypeGitHubApp+`", "`+policy.TagGitHubOwners+`": "acme-org"},
		 "value": `+string(value)+`}
	]}`)
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	binary, giveUp := brokerGivingUpInCluster(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		giveUp,
		"BROKER_DATABASE_URL=" + storetest.URL(t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + memorySecretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + podAudience,
		"BROKER_SERVICE_LOGINS=" + service + "=" + loginAccount,
		"BROKER_SERVICES=" + service + "=" + podAccount,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + stand.URL(),
		"BROKER_PROFILES_FILE=" + profilesFile(t, `{"profiles": [`+githubReadProfile+`]}`),
		"KUBERNETES_SERVICE_HOST=" + clusterServiceHost,
	}})
	requireHealthy(t, broker.Addr)
	broker.MetricsAddr(t)
	if strings.Contains(broker.Log(), airlockProxyLine) {
		t.Fatalf("a broker whose profiles file declares no kind bound a proxy port:\n%s", broker.Log())
	}

	api := podBroker{t: t, base: "http://" + broker.Addr, issuer: issuer, key: podKey, audience: podAudience}
	p := api.enroll(api.logIn(service, loginAccount), "app-pod", podAccount, "")
	granted := api.ask(p, "EXAMPLE_APP_READ")
	if granted.GrantID == nil {
		t.Fatalf("the pod's request for EXAMPLE_APP_READ = %+v, want a grant at once", granted)
	}
	if token := api.values(p, *granted.GrantID)["EXAMPLE_APP_READ"]; !strings.HasPrefix(token, "ghs_standin_acme-org") {
		t.Fatalf("the release of EXAMPLE_APP_READ = %q; want the installation token the stand-in GitHub minted for acme-org", token)
	}
}

func TestMainRefusesAKindWithoutTheAirlocksSettings(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, missing := range airlockProxySettingNames {
		t.Run(missing, func(t *testing.T) {
			var env []string
			for _, setting := range airlockEnv(t) {
				if !strings.HasPrefix(setting, missing+"=") {
					env = append(env, setting)
				}
			}
			out := runRefusedBroker(t, binary, append(env,
				"BROKER_DATABASE_URL=postgres://nonexistent-host-this-test-must-never-reach/db",
				"BROKER_PUBLIC_URL=https://secrets.internal.example",
				"BROKER_PROFILES_FILE="+profilesFile(t, `{"kinds": [`+deelKind+`], "profiles": [`+githubReadProfile+`]}`),
			)...)
			for _, want := range []string{"BROKER_PROFILES_FILE declares kind deel", "missing " + missing} {
				if !strings.Contains(out, want) {
					t.Fatalf("broker refused, but its output does not say %q: %s", want, out)
				}
			}
			if strings.Contains(out, "EXAMPLE_APP_READ") {
				t.Fatalf("the refusal names EXAMPLE_APP_READ, a profile behind no kind: %s", out)
			}
		})
	}
}

var airlockProxySettingNames = []string{"BROKER_AIRLOCK_PROXY_URL", "BROKER_AIRLOCK_CA_CERT_FILE", "BROKER_AIRLOCK_CA_KEY_FILE"}

package boot_test

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

// The values the rows below build on: a cluster issuer and its audiences, a GitHub issuer and
// its audience, and the accounts, workflows and fleets of the settings this broker reads. They
// are the shapes today's config tests use, so a refusal here is the refusal an operator reads.
const (
	varIssuer        = "https://kubernetes.default.svc"
	varAudience      = "agent-secrets"
	varExchangeAud   = "broker-exchange"
	varAccount       = "system:serviceaccount:example-ns:example-worker"
	varReadAccount   = "system:serviceaccount:example-ns:example-reader"
	varJobAccount    = "system:serviceaccount:example-ns:example-job"
	varPerson        = "ada@example.com"
	varProject       = "EXAMPLE"
	varGitHubIssuer  = "https://token.actions.githubusercontent.com"
	varGitHubAud     = "example-broker"
	varRepository    = "example-org/example-repo"
	varWorkflow      = ".github/workflows/release.yaml"
	varRef           = "refs/heads/main"
	varFleetAccount  = "example-fleet@example-project.iam.gserviceaccount.com"
	varFleet         = "example-fleet"
	varGoogleIssuer  = "https://accounts.google.com"
	varGoogleAud     = "example-vm-audience"
	varDeviceAud     = "example-device-audience"
	varNATSK8sAud    = "envoy-nats"
	varNATSGoogleAud = "envoy-nats-google"
	varRegisterAud   = "example-registration"
)

// baseEnv is the broker's own settings, which every row needs and none of which an identity
// provider reads: config's own validEnv, the complete minimal environment its tests start from.
func baseEnv(t *testing.T) map[string]string {
	t.Helper()
	secret := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(secret, []byte("example-secret"), 0o600); err != nil {
		t.Fatalf("write the sign-in client secret: %v", err)
	}
	return map[string]string{
		"BROKER_DATABASE_URL":              "postgres://x",
		"BROKER_PUBLIC_URL":                "https://secrets.internal.example",
		"BROKER_MACHINE_LOGIN_URL":         "https://dispatch.internal.example/credentials/machine",
		"BROKER_SECRETS_PREFIX":            "example/agent-secrets/",
		"BROKER_SECRETS_KMS_KEY_ARN":       "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
		"BROKER_SIGNIN_ISSUER":             "https://accounts.example.com",
		"BROKER_SIGNIN_CLIENT_ID":          "broker-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": secret,
		"BROKER_SIGNIN_DOMAIN":             "example.com",
	}
}

// cluster is the two settings a Kubernetes provider needs before it reads any other: the
// issuer and one audience.
func cluster(env map[string]string) map[string]string {
	env["BROKER_K8S_OIDC_ISSUER"] = varIssuer
	if env["BROKER_K8S_OIDC_AUDIENCE"] == "" {
		env["BROKER_K8S_OIDC_AUDIENCE"] = varAudience
	}
	return env
}

// withGitHubIssuer is the pair a GitHub setting needs before it reads any other.
func withGitHubIssuer(env map[string]string) map[string]string {
	env["BROKER_EXCHANGE_GITHUB_ISSUER"] = varGitHubIssuer
	env["BROKER_EXCHANGE_GITHUB_AUDIENCE"] = varGitHubAud
	return env
}

// withFleet is the Google settings a VM setting needs: the audience its tokens carry and one
// listed fleet.
func withFleet(env map[string]string) map[string]string {
	env["BROKER_GOOGLE_OIDC_AUDIENCE"] = varGoogleAud
	env["BROKER_VM_SERVICES"] = varFleet + "=" + varFleetAccount
	env["BROKER_API_ACCOUNTS"] = "listener=google:" + varFleetAccount
	// An account is pinned to a Compute Engine project and an instance-name pattern together or
	// to neither, so a row that sets one sets both.
	if env["BROKER_VM_PROJECTS"] != "" || env["BROKER_VM_INSTANCES"] != "" {
		if env["BROKER_VM_PROJECTS"] == "" {
			env["BROKER_VM_PROJECTS"] = varFleetAccount + "=example-project"
		}
		if env["BROKER_VM_INSTANCES"] == "" {
			env["BROKER_VM_INSTANCES"] = varFleetAccount + "=example-vm-*"
		}
	}
	return env
}

// withNATS is the hub settings a BROKER_NATS_* variable needs: the auth service answers a hub,
// so the broker refuses one of its audiences without the URLs and the seeds.
func withNATS(t *testing.T, env map[string]string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	for name, create := range map[string]func() (nkeys.KeyPair, error){
		"BROKER_NATS_SEED_FILE":        nkeys.CreateUser,
		"BROKER_NATS_ISSUER_SEED_FILE": nkeys.CreateAccount,
		"BROKER_NATS_XKEY_SEED_FILE":   nkeys.CreateCurveKeys,
	} {
		pair, err := create()
		if err != nil {
			t.Fatalf("create the %s key: %v", name, err)
		}
		seed, err := pair.Seed()
		if err != nil {
			t.Fatalf("read the %s seed: %v", name, err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, seed, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		env[name] = path
	}
	env["BROKER_NATS_URLS"] = "nats://hub-a:4222"
	return env
}

// loadWith reads a configuration of baseEnv with each entry of env over it, as the broker reads
// its environment at start.
func loadWith(t *testing.T, env map[string]string) (config.Config, error) {
	t.Helper()
	all := baseEnv(t)
	for name, value := range env {
		all[name] = value
	}
	return config.Load(func(name string) string { return all[name] })
}

// TestEachProviderLoadsItsVariablesAsConfigDid holds every variable the three providers'
// LoadConfig reads to what config.Load did before the move: one value it takes, which lands in
// that provider's own Config (boot.ConfigOf), and one it refuses, whose words are the words
// today's broker refuses it with. An operator greps those words, so a changed sentence is a
// changed interface even where the setting still works.
func TestEachProviderLoadsItsVariablesAsConfigDid(t *testing.T) {
	for _, c := range []struct {
		// variable is the setting the row holds; good is an environment that sets it to a value
		// the broker takes, and reads what it parsed to; bad is one it refuses, with the words
		// of the refusal.
		variable string
		// nats is a row whose variable is a NATS audience, which needs the hub the auth service
		// answers (withNATS) before the broker reads it at all.
		nats bool
		// badWithoutNATS keeps the hub settings off the refused environment, for a row whose
		// refusal is the missing hub itself.
		badWithoutNATS bool
		good           map[string]string
		read           func(*testing.T, config.Config)
		bad            map[string]string
		// refusal is the whole sentence today's broker refuses that value with, taken from
		// main's own config.Load at the branch's base and compared byte for byte: a sentence
		// that still holds the words but reads differently is a changed operator interface.
		refusal string
	}{
		{
			variable: "BROKER_K8S_OIDC_ISSUER",
			good:     cluster(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				if pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind); pods.Issuer != varIssuer {
					t.Errorf("the pod provider's issuer = %q, want %q", pods.Issuer, varIssuer)
				}
			},
			bad:     map[string]string{"BROKER_K8S_OIDC_ISSUER": varIssuer},
			refusal: "BROKER_K8S_OIDC_AUDIENCE is required when BROKER_K8S_OIDC_ISSUER is set",
		},
		{
			variable: "BROKER_K8S_OIDC_AUDIENCE",
			good:     cluster(map[string]string{"BROKER_K8S_OIDC_AUDIENCE": varAudience + " second-audience"}),
			read: func(t *testing.T, cfg config.Config) {
				pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
				if want := []string{varAudience, "second-audience"}; !reflect.DeepEqual(pods.Audiences, want) {
					t.Errorf("the pod provider's audiences = %#v, want %#v", pods.Audiences, want)
				}
			},
			bad:     cluster(map[string]string{"BROKER_K8S_OIDC_AUDIENCE": varAudience + " " + varAudience}),
			refusal: "BROKER_K8S_OIDC_AUDIENCE lists the audience \"agent-secrets\" twice; list each audience once",
		},
		{
			variable: "BROKER_EXCHANGE_K8S_AUDIENCE",
			good:     cluster(map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud}),
			read: func(t *testing.T, cfg config.Config) {
				if pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind); pods.ExchangeAudience != varExchangeAud {
					t.Errorf("the pod provider's exchange audience = %q, want %q", pods.ExchangeAudience, varExchangeAud)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud},
			refusal: "BROKER_EXCHANGE_K8S_AUDIENCE needs BROKER_K8S_OIDC_ISSUER, the cluster whose pods carry it",
		},
		{
			variable: "BROKER_EXCHANGE_ACCOUNTS",
			good: cluster(map[string]string{
				"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud,
				"BROKER_EXCHANGE_ACCOUNTS":     varAccount + "=" + varProject + "=" + varPerson,
			}),
			read: func(t *testing.T, cfg config.Config) {
				pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
				if len(pods.Accounts) != 1 || pods.Accounts[0].Account != varAccount || pods.Accounts[0].Person != varPerson {
					t.Errorf("the pod provider's accounts = %+v, want the one entry of %s", pods.Accounts, varAccount)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_ACCOUNTS": varAccount + "=" + varProject + "=" + varPerson},
			refusal: "BROKER_EXCHANGE_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present",
		},
		{
			variable: "BROKER_EXCHANGE_READ_ACCOUNTS",
			good: cluster(map[string]string{
				"BROKER_EXCHANGE_K8S_AUDIENCE":  varExchangeAud,
				"BROKER_EXCHANGE_READ_ACCOUNTS": varReadAccount + "=example-reader=read-session",
			}),
			read: func(t *testing.T, cfg config.Config) {
				pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
				if len(pods.Reads) != 1 || pods.Reads[0].Account != varReadAccount || pods.Reads[0].Session != "read-session" {
					t.Errorf("the pod provider's read entries = %+v, want the one entry of %s", pods.Reads, varReadAccount)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": varReadAccount + "=example-reader=read-session"},
			refusal: "BROKER_EXCHANGE_READ_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present",
		},
		{
			variable: "BROKER_EXCHANGE_JOB_ACCOUNTS",
			good: cluster(map[string]string{
				"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud,
				"BROKER_EXCHANGE_JOB_ACCOUNTS": varJobAccount + "=" + varProject,
			}),
			read: func(t *testing.T, cfg config.Config) {
				pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
				if len(pods.Accounts) != 1 || pods.Accounts[0].Account != varJobAccount || !pods.Accounts[0].Job.Listed() {
					t.Errorf("the pod provider's accounts = %+v, want the one job entry of %s", pods.Accounts, varJobAccount)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": varJobAccount + "=" + varProject},
			refusal: "BROKER_EXCHANGE_JOB_ACCOUNTS needs BROKER_K8S_OIDC_ISSUER and BROKER_EXCHANGE_K8S_AUDIENCE, whose tokens its pods present",
		},
		{
			variable: "BROKER_NATS_K8S_AUDIENCE",
			good:     cluster(map[string]string{"BROKER_NATS_K8S_AUDIENCE": varNATSK8sAud}),
			nats:     true,
			read: func(t *testing.T, cfg config.Config) {
				if pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind); pods.NATSAudience != varNATSK8sAud {
					t.Errorf("the pod provider's NATS audience = %q, want %q", pods.NATSAudience, varNATSK8sAud)
				}
			},
			bad:     map[string]string{"BROKER_NATS_K8S_AUDIENCE": varNATSK8sAud},
			refusal: "BROKER_NATS_K8S_AUDIENCE needs BROKER_K8S_OIDC_ISSUER, whose projected tokens a service presents to the NATS auth service",
		},
		{
			variable: "BROKER_POD_REGISTRATION_AUDIENCE",
			good:     cluster(map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": varRegisterAud}),
			read: func(t *testing.T, cfg config.Config) {
				if pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind); pods.PodRegistrationAudience != varRegisterAud {
					t.Errorf("the pod provider's registration audience = %q, want %q", pods.PodRegistrationAudience, varRegisterAud)
				}
			},
			bad:     cluster(map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": varAudience}),
			refusal: "BROKER_POD_REGISTRATION_AUDIENCE is \"agent-secrets\", which BROKER_K8S_OIDC_AUDIENCE lists too: a token of the registration audience is accepted at POST /v1/oauth/exchange/pod-sessions alone, so give it an audience no other setting names",
		},
		{
			variable: "BROKER_EXCHANGE_GITHUB_ISSUER",
			good:     withGitHubIssuer(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				if runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind); runs.Issuer != varGitHubIssuer {
					t.Errorf("the github provider's issuer = %q, want %q", runs.Issuer, varGitHubIssuer)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_GITHUB_ISSUER": varGitHubIssuer},
			refusal: "BROKER_EXCHANGE_GITHUB_AUDIENCE is required when BROKER_EXCHANGE_GITHUB_ISSUER is set",
		},
		{
			variable: "BROKER_EXCHANGE_GITHUB_AUDIENCE",
			good:     withGitHubIssuer(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				if runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind); runs.Audience != varGitHubAud {
					t.Errorf("the github provider's audience = %q, want %q", runs.Audience, varGitHubAud)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_GITHUB_AUDIENCE": varGitHubAud},
			refusal: "BROKER_EXCHANGE_GITHUB_ISSUER is required when BROKER_EXCHANGE_GITHUB_AUDIENCE is set",
		},
		{
			variable: "BROKER_EXCHANGE_WORKFLOWS",
			good: withGitHubIssuer(map[string]string{
				"BROKER_EXCHANGE_WORKFLOWS": varRepository + "=" + varWorkflow + "=" + varRef + "=" + varProject + "=" + varPerson,
			}),
			read: func(t *testing.T, cfg config.Config) {
				runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind)
				if len(runs.Workflows) != 1 || runs.Workflows[0].Repository != varRepository || runs.Workflows[0].Ref != varRef {
					t.Errorf("the github provider's workflows = %+v, want the one entry of %s", runs.Workflows, varRepository)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_WORKFLOWS": varRepository + "=" + varWorkflow + "=" + varRef + "=" + varProject + "=" + varPerson},
			refusal: "BROKER_EXCHANGE_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present",
		},
		{
			variable: "BROKER_EXCHANGE_JOB_WORKFLOWS",
			good: withGitHubIssuer(map[string]string{
				"BROKER_EXCHANGE_JOB_WORKFLOWS": varRepository + "=" + varWorkflow + "=" + varRef + "=" + varProject,
			}),
			read: func(t *testing.T, cfg config.Config) {
				runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind)
				if len(runs.Workflows) != 1 || !runs.Workflows[0].Job.Listed() {
					t.Errorf("the github provider's workflows = %+v, want the one job entry of %s", runs.Workflows, varRepository)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_JOB_WORKFLOWS": varRepository + "=" + varWorkflow + "=" + varRef + "=" + varProject},
			refusal: "BROKER_EXCHANGE_JOB_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present",
		},
		{
			variable: "BROKER_EXCHANGE_RESULT_WORKFLOWS",
			good: withGitHubIssuer(map[string]string{
				"BROKER_EXCHANGE_RESULT_WORKFLOWS": varRepository + "=" + varWorkflow + "=refs/heads/*=" + varProject + "=" + varPerson,
				"BROKER_PROFILES_FILE":             "/etc/broker/profiles.json",
			}),
			read: func(t *testing.T, cfg config.Config) {
				runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind)
				if len(runs.Results) != 1 || runs.Results[0].RefPattern != "refs/heads/*" {
					t.Errorf("the github provider's result entries = %+v, want the one entry of %s", runs.Results, varRepository)
				}
			},
			bad:     map[string]string{"BROKER_EXCHANGE_RESULT_WORKFLOWS": varRepository + "=" + varWorkflow + "=refs/heads/*=" + varProject + "=" + varPerson},
			refusal: "BROKER_EXCHANGE_RESULT_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present",
		},
		{
			variable: "BROKER_GOOGLE_OIDC_ISSUER",
			good:     withFleet(map[string]string{"BROKER_GOOGLE_OIDC_ISSUER": varGoogleIssuer}),
			read: func(t *testing.T, cfg config.Config) {
				if machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind); machines.Issuer != varGoogleIssuer {
					t.Errorf("the google provider's issuer = %q, want %q", machines.Issuer, varGoogleIssuer)
				}
			},
			bad:     withFleet(map[string]string{"BROKER_GOOGLE_OIDC_ISSUER": "https://user:secret@accounts.example"}),
			refusal: "BROKER_GOOGLE_OIDC_ISSUER cannot be read: it holds a user name or a password, which no issuer URL has",
		},
		{
			variable: "BROKER_GOOGLE_OIDC_AUDIENCE",
			good:     withFleet(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				if machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind); machines.Audience != varGoogleAud {
					t.Errorf("the google provider's audience = %q, want %q", machines.Audience, varGoogleAud)
				}
			},
			bad:     map[string]string{"BROKER_GOOGLE_OIDC_AUDIENCE": varGoogleAud},
			refusal: "BROKER_GOOGLE_OIDC_AUDIENCE needs a Google caller: a google: entry in BROKER_API_ACCOUNTS, a VM service in BROKER_VM_SERVICES or a google: edge-listener entry in BROKER_NATS_SERVICES; with none, no Google identity token for that audience could ever be accepted",
		},
		{
			variable: "BROKER_VM_SERVICES",
			good:     withFleet(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
				if len(machines.Machines) != 1 || machines.Machines[0].Account != varFleetAccount {
					t.Errorf("the google provider's fleets = %+v, want the one entry of %s", machines.Machines, varFleetAccount)
				}
			},
			bad:     map[string]string{"BROKER_GOOGLE_OIDC_AUDIENCE": varGoogleAud, "BROKER_VM_SERVICES": varFleet + "=123456789-compute@developer.gserviceaccount.com"},
			refusal: "BROKER_VM_SERVICES names a project's default service account, got \"example-fleet=123456789-compute@developer.gserviceaccount.com\": the project's workloads run as it by default, so it proves nothing about which VMs are a service's; name a dedicated account",
		},
		{
			variable: "BROKER_VM_PROJECTS",
			good:     withFleet(map[string]string{"BROKER_VM_PROJECTS": varFleetAccount + "=example-project"}),
			read: func(t *testing.T, cfg config.Config) {
				machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
				if len(machines.Machines) != 1 || machines.Machines[0].CloudProject != "example-project" {
					t.Errorf("the google provider's fleets = %+v, want the project example-project", machines.Machines)
				}
			},
			bad:     withFleet(map[string]string{"BROKER_VM_PROJECTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-project", "BROKER_VM_INSTANCES": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-vm-*"}),
			refusal: "BROKER_VM_PROJECTS names unlisted-fleet@example-project.iam.gserviceaccount.com, got \"unlisted-fleet@example-project.iam.gserviceaccount.com=example-project\", but BROKER_VM_SERVICES does not list it; a project or instance entry must name a listed VM account",
		},
		{
			variable: "BROKER_VM_INSTANCES",
			good:     withFleet(map[string]string{"BROKER_VM_INSTANCES": varFleetAccount + "=example-vm-*"}),
			read: func(t *testing.T, cfg config.Config) {
				machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
				if len(machines.Machines) != 1 || machines.Machines[0].Instance != "example-vm-*" {
					t.Errorf("the google provider's fleets = %+v, want the instances example-vm-*", machines.Machines)
				}
			},
			bad:     withFleet(map[string]string{"BROKER_VM_INSTANCES": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-vm-*", "BROKER_VM_PROJECTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-project"}),
			refusal: "BROKER_VM_PROJECTS names unlisted-fleet@example-project.iam.gserviceaccount.com, got \"unlisted-fleet@example-project.iam.gserviceaccount.com=example-project\", but BROKER_VM_SERVICES does not list it; a project or instance entry must name a listed VM account",
		},
		{
			variable: "BROKER_VM_EXCHANGE_ACCOUNTS",
			good:     withFleet(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": varFleetAccount + "=" + varProject + "=" + varPerson}),
			read: func(t *testing.T, cfg config.Config) {
				machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
				if len(machines.Machines) != 1 || machines.Machines[0].Person != varPerson {
					t.Errorf("the google provider's fleets = %+v, want the person %s", machines.Machines, varPerson)
				}
			},
			bad:     withFleet(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=" + varProject + "=" + varPerson}),
			refusal: "BROKER_VM_EXCHANGE_ACCOUNTS names unlisted-fleet@example-project.iam.gserviceaccount.com, got \"unlisted-fleet@example-project.iam.gserviceaccount.com=EXAMPLE=ada@example.com\", but BROKER_VM_SERVICES does not list it; a person and a project are given to a listed VM account",
		},
		{
			variable: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS",
			good:     withFleet(map[string]string{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS": varFleetAccount + "=" + varProject}),
			read: func(t *testing.T, cfg config.Config) {
				machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
				if len(machines.Machines) != 1 || !machines.Machines[0].Job.Listed() {
					t.Errorf("the google provider's fleets = %+v, want the job list of %s", machines.Machines, varProject)
				}
			},
			bad:     withFleet(map[string]string{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=" + varProject}),
			refusal: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS names unlisted-fleet@example-project.iam.gserviceaccount.com, got \"unlisted-fleet@example-project.iam.gserviceaccount.com=EXAMPLE\", but BROKER_VM_SERVICES does not list it; a job's projects are given to a listed VM account",
		},
		{
			variable: "BROKER_SIGNIN_DEVICE_AUDIENCE",
			good:     withFleet(map[string]string{"BROKER_SIGNIN_DEVICE_AUDIENCE": varDeviceAud}),
			read: func(t *testing.T, cfg config.Config) {
				if machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind); machines.PersonAudience != varDeviceAud {
					t.Errorf("the google provider's device audience = %q, want %q", machines.PersonAudience, varDeviceAud)
				}
			},
			bad:     map[string]string{"BROKER_SIGNIN_DEVICE_AUDIENCE": varDeviceAud, "BROKER_GOOGLE_OIDC_AUDIENCE": varGoogleAud, "BROKER_API_ACCOUNTS": "listener=google:" + varFleetAccount},
			refusal: "BROKER_SIGNIN_DEVICE_AUDIENCE needs BROKER_VM_SERVICES: a person's device sign-in requires a listed machine's Google identity token as its actor",
		},
		{
			variable: "BROKER_NATS_GOOGLE_AUDIENCE",
			good:     withFleet(map[string]string{"BROKER_NATS_GOOGLE_AUDIENCE": varNATSGoogleAud}),
			nats:     true,
			read: func(t *testing.T, cfg config.Config) {
				if machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind); machines.NATSAudience != varNATSGoogleAud {
					t.Errorf("the google provider's NATS audience = %q, want %q", machines.NATSAudience, varNATSGoogleAud)
				}
			},
			// Load refuses the audience without the hub the auth service answers, as it does
			// every BROKER_NATS_* setting; that a Google service needs this audience is the
			// registry's refusal at boot (boot.Open), where the verifiers are built, as it was
			// natscallout.RequireAudiences' at boot before the move.
			badWithoutNATS: true,
			bad:            map[string]string{"BROKER_NATS_GOOGLE_AUDIENCE": varNATSGoogleAud},
			refusal:        "a BROKER_NATS_* setting is set, and BROKER_NATS_URLS is not: the NATS auth service needs the hub it answers",
		},
	} {
		t.Run(c.variable, func(t *testing.T) {
			good, bad := c.good, c.bad
			if c.nats {
				good = withNATS(t, good)
				if !c.badWithoutNATS {
					bad = withNATS(t, bad)
				}
			}
			cfg, err := loadWith(t, good)
			if err != nil {
				t.Fatalf("Load with %s set: %v", c.variable, err)
			}
			c.read(t, cfg)
			_, err = loadWith(t, bad)
			if err == nil {
				t.Fatalf("Load with %s refused nothing, want %q", c.variable, c.refusal)
			}
			if err.Error() != c.refusal {
				t.Errorf("Load refused with\n  %q\nwant the sentence this broker gave before the move\n  %q", err.Error(), c.refusal)
			}
		})
	}
}

// TestEveryAccountRefusalPathReadsAsConfigDid holds each distinct input a setting that names an
// account refuses — a namespace's default account, and a form that is no account at all — to the
// whole sentence this broker gave before the identity code moved into the providers. The table of
// variables beside it carries one refused value per variable, which cannot see a variable's second
// or third refusal path; these rows are those paths.
//
// The broker has two sentences for a default account, and which one a setting gives is part of
// its operator interface: a setting the broker reads a service by (BROKER_SERVICES,
// BROKER_SERVICE_LOGINS, BROKER_POD_REGISTRARS) says such a token proves nothing, and a setting
// that reads a pod (BROKER_EXCHANGE_ACCOUNTS and the rest) says it cannot tell which pod is
// asking. The last three rows are the pod-exchange control: they must keep their own sentence
// while the others are repaired.
func TestEveryAccountRefusalPathReadsAsConfigDid(t *testing.T) {
	for _, c := range []struct {
		// path names the setting and the input class, as the recording did.
		path string
		env  map[string]string
		// refusal is the whole sentence main's own config.Load gave that input, recorded at the
		// branch's base and compared byte for byte.
		refusal string
	}{
		{
			path:    "BROKER_SERVICES/default",
			env:     map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:example-ns:default"},
			refusal: "BROKER_SERVICES names a namespace's default service account, got \"worker=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_SERVICES/form",
			env:     map[string]string{"BROKER_SERVICES": "worker=not-a-service-account"},
			refusal: "BROKER_SERVICES must be <service>=system:serviceaccount:<namespace>:<name> entries, each service lowercase letters, digits and hyphens, at most 64, not shared, got \"worker=not-a-service-account\"",
		},
		{
			path:    "BROKER_SERVICE_LOGINS/default",
			env:     cluster(map[string]string{"BROKER_SERVICE_LOGINS": "worker=system:serviceaccount:example-ns:default"}),
			refusal: "BROKER_SERVICE_LOGINS names a namespace's default service account, got \"worker=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_SERVICE_LOGINS/form",
			env:     cluster(map[string]string{"BROKER_SERVICE_LOGINS": "worker=not-a-service-account"}),
			refusal: "BROKER_SERVICE_LOGINS must be <service>=system:serviceaccount:<namespace>:<name> entries, each service lowercase letters, digits and hyphens, at most 64, not shared, got \"worker=not-a-service-account\"",
		},
		{
			path:    "BROKER_POD_REGISTRARS/registrar-default",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:default=" + varAccount}),
			refusal: "BROKER_POD_REGISTRARS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=system:serviceaccount:example-ns:example-worker\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_POD_REGISTRARS/pod-default",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:default"}),
			refusal: "BROKER_POD_REGISTRARS names a namespace's default service account, got \"system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_POD_REGISTRARS/registrar-form",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "not-a-service-account=" + varAccount}),
			refusal: "BROKER_POD_REGISTRARS must be <registrar account>=<pod account> entries, each account system:serviceaccount:<namespace>:<name>, got \"not-a-service-account=system:serviceaccount:example-ns:example-worker\"",
		},
		{
			path:    "BROKER_POD_REGISTRARS/pod-form",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar=not-a-service-account"}),
			refusal: "BROKER_POD_REGISTRARS must be <registrar account>=<pod account> entries, each account system:serviceaccount:<namespace>:<name>, got \"system:serviceaccount:example-ns:registrar=not-a-service-account\"",
		},
		{
			path:    "BROKER_SESSION_ACCOUNT_PAIRS/default",
			env:     cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:default=" + varAccount}),
			refusal: "BROKER_SESSION_ACCOUNT_PAIRS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=system:serviceaccount:example-ns:example-worker\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
		{
			path:    "BROKER_API_ACCOUNTS/default",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:default"}),
			refusal: "BROKER_API_ACCOUNTS names a namespace's default service account, got \"listener=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			// The control of this set: a pod-exchange setting keeps its own sentence.
			path:    "BROKER_EXCHANGE_ACCOUNTS/default",
			env:     cluster(map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud, "BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:default=" + varProject + "=" + varPerson}),
			refusal: "BROKER_EXCHANGE_ACCOUNTS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=EXAMPLE=ada@example.com\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
		{
			// The control of this set: a pod-exchange setting keeps its own sentence.
			path:    "BROKER_EXCHANGE_ACCOUNTS/form",
			env:     cluster(map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud, "BROKER_EXCHANGE_ACCOUNTS": "not-a-service-account=" + varProject + "=" + varPerson}),
			refusal: "BROKER_EXCHANGE_ACCOUNTS must name system:serviceaccount:<namespace>:<name> accounts, got \"not-a-service-account=EXAMPLE=ada@example.com\"",
		},
		{
			// The control of this set: a pod-exchange setting keeps its own sentence.
			path:    "BROKER_EXCHANGE_READ_ACCOUNTS/default",
			env:     cluster(map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud, "BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:default=example-reader=read-session"}),
			refusal: "BROKER_EXCHANGE_READ_ACCOUNTS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=example-reader=read-session\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
	} {
		t.Run(c.path, func(t *testing.T) {
			_, err := loadWith(t, c.env)
			if err == nil {
				t.Fatalf("Load took this input, want %q", c.refusal)
			}
			if err.Error() != c.refusal {
				t.Errorf("Load refused with\n  %q\nwant the sentence this broker gave before the move\n  %q", err.Error(), c.refusal)
			}
		})
	}
}

// TestTheExchangeBootLineCountsEveryKindOfWorkflow: the one "token exchange" line an operator
// watches at boot counts the workflow entries, the job entries and the result entries apart, as
// this broker has always counted them. A deployment watching result_workflows to see its result
// entries read would lose the field silently on upgrade, with the entries themselves still
// working, so the count is read off the line and not only its presence.
func TestTheExchangeBootLineCountsEveryKindOfWorkflow(t *testing.T) {
	logged := &bytes.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	settings := settingsOf(t, map[string]string{
		"BROKER_EXCHANGE_GITHUB_ISSUER":    varGitHubIssuer,
		"BROKER_EXCHANGE_GITHUB_AUDIENCE":  varGitHubAud,
		"BROKER_EXCHANGE_WORKFLOWS":        varRepository + "=" + varWorkflow + "=" + varRef + "=" + varProject + "=" + varPerson,
		"BROKER_EXCHANGE_JOB_WORKFLOWS":    varRepository + "=.github/workflows/job.yaml=" + varRef + "=" + varProject,
		"BROKER_EXCHANGE_RESULT_WORKFLOWS": varRepository + "=.github/workflows/ci-results.yaml=refs/heads/*=" + varProject + "=" + varPerson,
	})
	if _, err := boot.Open(context.Background(), settings, func(context.Context, string) (*oidc.Keys, error) {
		return oidc.NewKeysAt(varGitHubIssuer), nil
	}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	var line map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var read map[string]any
		if err := json.Unmarshal([]byte(raw), &read); err == nil && read["msg"] == "token exchange" {
			line = read
		}
	}
	if line == nil {
		t.Fatalf("the boot wrote no token exchange line; it wrote %q", logged)
	}
	for field, want := range map[string]float64{"workflows": 1, "job_workflows": 1, "result_workflows": 1} {
		got, held := line[field]
		if !held {
			t.Errorf("the token exchange line holds no %s field: %v", field, line)
			continue
		}
		if got != want {
			t.Errorf("the token exchange line counts %s = %v, want %v", field, got, want)
		}
	}
}

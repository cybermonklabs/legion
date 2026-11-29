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

// The groups of settings a refusal row needs before the broker reads the setting it is about:
// the cluster's issuer and audience, those and the exchange audience, the Google audience with a
// caller of that kind, those and one listed fleet, and the hub the NATS auth service answers.
// natsHub adds the hub the auth service answers, which a BROKER_NATS_SERVICES row needs before
// the broker reads the entry at all.
func natsHub(t *testing.T, env map[string]string) map[string]string {
	t.Helper()
	return withNATS(t, env)
}

func cluster2(env map[string]string) map[string]string {
	fill(env, "BROKER_K8S_OIDC_ISSUER", varIssuer)
	if env["BROKER_K8S_OIDC_AUDIENCE"] == "" {
		env["BROKER_K8S_OIDC_AUDIENCE"] = varAudience
	}
	return env
}

func clusterExchange(env map[string]string) map[string]string {
	env = cluster2(env)
	fill(env, "BROKER_EXCHANGE_K8S_AUDIENCE", varExchangeAud)
	return env
}

func googleAudience(env map[string]string) map[string]string {
	// A row's own value wins: a group adds what the row needs before the broker reads its
	// setting, and never changes the setting the row is about.
	fill(env, "BROKER_GOOGLE_OIDC_AUDIENCE", varGoogleAud)
	fill(env, "BROKER_API_ACCOUNTS", "listener=google:"+varFleetAccount)
	return env
}

// fill writes value where env holds nothing for name.
func fill(env map[string]string, name, value string) {
	if env[name] == "" {
		env[name] = value
	}
}

func fleetListed(env map[string]string) map[string]string {
	env = googleAudience(env)
	fill(env, "BROKER_VM_SERVICES", varFleet+"="+varFleetAccount)
	return env
}

// TestEveryRefusalPathOfAnAccountSettingReadsAsConfigDid walks every refusal a setting that names
// an account can reach — the entry grammar of each, an account of no form, a namespace's default
// account, a Google address in capitals, a project's default account, a Google-managed service
// agent, an account that is not user-managed, an account or a pair named twice, a pair of one
// account with itself, an account no BROKER_VM_SERVICES entry lists — and holds each to the whole
// sentence this broker gave before the identity code moved into the providers.
//
// A row per path, not per setting: a setting refuses several classes of input, and the six
// sentences a side-by-side run of the two binaries caught all sat on a path no per-setting row
// reached. The sentences are recorded by running main's own config.Load at the branch's base
// with each input (internal/cipher/config's refusal_paths_record_test.go there), so what is
// pinned is what the broker said, not what this test's author read.
func TestEveryRefusalPathOfAnAccountSettingReadsAsConfigDid(t *testing.T) {
	for _, c := range []struct {
		// path names the setting and the class of input; site is the line of main's config whose
		// format string produced the sentence, which the recorder required this input to reach:
		// an input refused earlier than the site it was written for would pin another path's
		// words and leave its own unheld.
		path string
		site string
		env  map[string]string
		// nats is a row whose setting the broker reads only with the hub the auth service answers.
		nats bool
		// refusal is the whole sentence main's config.Load gave that input.
		refusal string
	}{
		{
			path:    "BROKER_API_ACCOUNTS/account-twice",
			site:    "config.go:1705",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:worker listener=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS names the account system:serviceaccount:example-ns:worker twice for \"listener\"; each account calls as one caller, so name it once",
		},
		{
			path:    "BROKER_API_ACCOUNTS/default",
			site:    "config.go:1468",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:default"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS names a namespace's default service account, got \"listener=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_API_ACCOUNTS/google-default-project",
			site:    "config.go:1654",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:123456789-compute@developer.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS names a project's default service account, got \"listener=google:123456789-compute@developer.gserviceaccount.com\": the project's workloads run as it by default, so it proves nothing about which VMs are a service's; name a dedicated account",
		},
		{
			path:    "BROKER_API_ACCOUNTS/google-not-user-managed",
			site:    "config.go:1658",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:someone@example.com"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS must name user-managed service accounts, <account id>@<project id>.iam.gserviceaccount.com, got \"listener=google:someone@example.com\"",
		},
		{
			path:    "BROKER_API_ACCOUNTS/google-service-agent",
			site:    "config.go:1656",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS names a Google-managed service agent, got \"listener=google:service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com\": Google's own services run as it, never a VM; name a dedicated account",
		},
		{
			path:    "BROKER_API_ACCOUNTS/google-uppercase",
			site:    "config.go:1652",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:Example-Fleet@example-project.iam.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS names a service account with capital letters, got \"listener=google:Example-Fleet@example-project.iam.gserviceaccount.com\": a Google identity token carries the address in lowercase, so write it in lowercase",
		},
		{
			path:    "BROKER_API_ACCOUNTS/grammar",
			site:    "config.go:1756",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS must be <caller>=system:serviceaccount:<namespace>:<name> or <caller>=google:<service account email> entries, each caller lowercase letters, digits and hyphens, at most 64, got \"listener\"",
		},
		{
			path:    "BROKER_API_ACCOUNTS/two-callers",
			site:    "config.go:1707",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:worker other=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS names the account system:serviceaccount:example-ns:worker for both \"listener\" and \"other\"; each account calls as one caller, so name it once",
		},
		{
			path:    "BROKER_API_ACCOUNTS/unknown-form",
			site:    "config.go:1756",
			env:     cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=arn:aws:iam::111122223333:role/example"}),
			nats:    false,
			refusal: "BROKER_API_ACCOUNTS must be <caller>=system:serviceaccount:<namespace>:<name> or <caller>=google:<service account email> entries, each caller lowercase letters, digits and hyphens, at most 64, got \"listener=arn:aws:iam::111122223333:role/example\"",
		},
		{
			path:    "BROKER_EXCHANGE_ACCOUNTS/account-form",
			site:    "config.go:1863",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "not-a-service-account=EXAMPLE=ada@example.com"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_ACCOUNTS must name system:serviceaccount:<namespace>:<name> accounts, got \"not-a-service-account=EXAMPLE=ada@example.com\"",
		},
		{
			path:    "BROKER_EXCHANGE_ACCOUNTS/account-twice",
			site:    "config.go:2172",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker=EXAMPLE=ada@example.com system:serviceaccount:example-ns:worker=OTHER=bob@example.com"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_ACCOUNTS names the service account system:serviceaccount:example-ns:worker twice; one account writes as one identity, so name it once",
		},
		{
			path:    "BROKER_EXCHANGE_ACCOUNTS/default",
			site:    "config.go:1865",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:default=EXAMPLE=ada@example.com"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_ACCOUNTS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=EXAMPLE=ada@example.com\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
		{
			path:    "BROKER_EXCHANGE_ACCOUNTS/grammar",
			site:    "config.go:2163",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_ACCOUNTS must be <service account>=<project>=<person>[=<session>] entries, the project empty for an entry naming none, the person empty only beside it, and the session everything after the third =, got \"system:serviceaccount:example-ns:worker\"",
		},
		{
			path:    "BROKER_EXCHANGE_ACCOUNTS/project-no-person",
			site:    "config.go:2166",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker=EXAMPLE="}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_ACCOUNTS names a project and no person in \"system:serviceaccount:example-ns:worker=EXAMPLE=\"; an entry names no person only when it names no project either (<service account>==): an entry that names a project names its person, so no account entry's token that names a project is personless",
		},
		{
			path:    "BROKER_EXCHANGE_JOB_ACCOUNTS/account-form",
			site:    "config.go:1863",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "not-a-service-account=EXAMPLE"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_JOB_ACCOUNTS must name system:serviceaccount:<namespace>:<name> accounts, got \"not-a-service-account=EXAMPLE\"",
		},
		{
			path:    "BROKER_EXCHANGE_JOB_ACCOUNTS/account-twice",
			site:    "config.go:2265",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:job=EXAMPLE system:serviceaccount:example-ns:job=OTHER"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_JOB_ACCOUNTS names the service account system:serviceaccount:example-ns:job twice, got \"system:serviceaccount:example-ns:job=OTHER\" again; one account writes as one identity, so name it once",
		},
		{
			path:    "BROKER_EXCHANGE_JOB_ACCOUNTS/default",
			site:    "config.go:1865",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:default=EXAMPLE"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_JOB_ACCOUNTS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=EXAMPLE\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
		{
			path:    "BROKER_EXCHANGE_JOB_ACCOUNTS/grammar",
			site:    "config.go:2254",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:job"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_JOB_ACCOUNTS must be <service account>=<projects>[=<session>] entries, the session everything after the second =, got \"system:serviceaccount:example-ns:job\"",
		},
		{
			path:    "BROKER_EXCHANGE_JOB_ACCOUNTS/job-projects",
			site:    "config.go:2279",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:job=example"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_JOB_ACCOUNTS names projects no job entry may name, got \"system:serviceaccount:example-ns:job=example\": \"example\" is not a project key: an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE",
		},
		{
			path:    "BROKER_EXCHANGE_READ_ACCOUNTS/account-form",
			site:    "config.go:1863",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "not-a-service-account=example-reader=read-session"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_READ_ACCOUNTS must name system:serviceaccount:<namespace>:<name> accounts, got \"not-a-service-account=example-reader=read-session\"",
		},
		{
			path:    "BROKER_EXCHANGE_READ_ACCOUNTS/account-twice",
			site:    "config.go:2208",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:reader=example-reader=read-session system:serviceaccount:example-ns:reader=other-reader=other-session"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_READ_ACCOUNTS names the service account system:serviceaccount:example-ns:reader twice, got \"system:serviceaccount:example-ns:reader=other-reader=other-session\" again; one account reads as one identity, so name it once",
		},
		{
			path:    "BROKER_EXCHANGE_READ_ACCOUNTS/default",
			site:    "config.go:1865",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:default=example-reader=read-session"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_READ_ACCOUNTS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=example-reader=read-session\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
		{
			path:    "BROKER_EXCHANGE_READ_ACCOUNTS/grammar",
			site:    "config.go:2198",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:reader=example-reader"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_READ_ACCOUNTS must be <service account>=<service>=<session> entries, every field required and the session everything after the second =, got \"system:serviceaccount:example-ns:reader=example-reader\"",
		},
		{
			path:    "BROKER_EXCHANGE_READ_ACCOUNTS/service-name",
			site:    "config.go:2205",
			env:     clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:reader=Example-Reader=read-session"}),
			nats:    false,
			refusal: "BROKER_EXCHANGE_READ_ACCOUNTS must name services of lowercase letters, digits and hyphens, at most 64, not shared, got \"system:serviceaccount:example-ns:reader=Example-Reader=read-session\"",
		},
		{
			path:    "BROKER_NATS_SERVICES/account-form",
			site:    "nats_services.go:137",
			env:     map[string]string{"BROKER_NATS_SERVICES": "daemon/-/*=not-a-service-account"},
			nats:    true,
			refusal: "BROKER_NATS_SERVICES must be <kind>/<machine id or ->/<* or ->=<account> entries, an edge-listener entry's projects <KEY>[,<KEY>\u2026] in place of * or -, the kind one of dispatch, listener, webhook-listener, edge-listener, daemon, measure, jsread, operator or probe and the account system:serviceaccount:<namespace>:<name> or google:<service account email>, got \"daemon/-/*=not-a-service-account\"",
		},
		{
			path:    "BROKER_NATS_SERVICES/default",
			site:    "config.go:1468",
			env:     map[string]string{"BROKER_NATS_SERVICES": "daemon/-/*=system:serviceaccount:example-ns:default"},
			nats:    true,
			refusal: "BROKER_NATS_SERVICES names a namespace's default service account, got \"daemon/-/*=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_NATS_SERVICES/google-not-user-managed",
			site:    "config.go:1658",
			env:     map[string]string{"BROKER_NATS_SERVICES": "measure/-/*=google:someone@example.com"},
			nats:    true,
			refusal: "BROKER_NATS_SERVICES must name user-managed service accounts, <account id>@<project id>.iam.gserviceaccount.com, got \"measure/-/*=google:someone@example.com\"",
		},
		{
			path:    "BROKER_NATS_SERVICES/google-uppercase",
			site:    "config.go:1652",
			env:     map[string]string{"BROKER_NATS_SERVICES": "measure/-/*=google:Example-Fleet@example-project.iam.gserviceaccount.com"},
			nats:    true,
			refusal: "BROKER_NATS_SERVICES names a service account with capital letters, got \"measure/-/*=google:Example-Fleet@example-project.iam.gserviceaccount.com\": a Google identity token carries the address in lowercase, so write it in lowercase",
		},
		{
			path:    "BROKER_POD_OPERATORS/account-form",
			site:    "config.go:1863",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=not-a-service-account"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS must name system:serviceaccount:<namespace>:<name> accounts, got \"ada@example.com=not-a-service-account\"",
		},
		{
			path:    "BROKER_POD_OPERATORS/account-twice",
			site:    "config.go:1894",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker bob@example.com=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS names the service account system:serviceaccount:example-ns:worker twice, got \"bob@example.com=system:serviceaccount:example-ns:worker\" again; one account acts for one person, so name it once",
		},
		{
			path:    "BROKER_POD_OPERATORS/default",
			site:    "config.go:1865",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:default"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS names a namespace's default service account, got \"ada@example.com=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
		{
			path:    "BROKER_POD_OPERATORS/email-case",
			site:    "config.go:1888",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "Ada@example.com=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS must name each person by their email in lower case, as they sign in, such as ada@example.com, got \"Ada@example.com=system:serviceaccount:example-ns:worker\"",
		},
		{
			path:    "BROKER_POD_OPERATORS/grammar",
			site:    "config.go:1885",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS must be <email>=system:serviceaccount:<namespace>:<name> entries, such as ada@example.com=system:serviceaccount:example-ns:ada, got \"ada@example.com\"",
		},
		{
			path:    "BROKER_POD_REGISTRARS/grammar",
			site:    "config.go:1500",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar"}),
			nats:    false,
			refusal: "BROKER_POD_REGISTRARS must be <registrar account>=<pod account> entries, each account system:serviceaccount:<namespace>:<name>, got \"system:serviceaccount:example-ns:registrar\"",
		},
		{
			path:    "BROKER_POD_REGISTRARS/pair-twice",
			site:    "config.go:1506",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:worker system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_POD_REGISTRARS names the pair \"system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:worker\" twice; name each pair once",
		},
		{
			path:    "BROKER_POD_REGISTRARS/pod-default",
			site:    "config.go:1468",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:default"}),
			nats:    false,
			refusal: "BROKER_POD_REGISTRARS names a namespace's default service account, got \"system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_POD_REGISTRARS/pod-form",
			site:    "config.go:1500",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar=not-a-service-account"}),
			nats:    false,
			refusal: "BROKER_POD_REGISTRARS must be <registrar account>=<pod account> entries, each account system:serviceaccount:<namespace>:<name>, got \"system:serviceaccount:example-ns:registrar=not-a-service-account\"",
		},
		{
			path:    "BROKER_POD_REGISTRARS/registrar-default",
			site:    "config.go:1468",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:default=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_POD_REGISTRARS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=system:serviceaccount:example-ns:worker\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_POD_REGISTRARS/registrar-form",
			site:    "config.go:1500",
			env:     cluster(map[string]string{"BROKER_POD_REGISTRARS": "not-a-service-account=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_POD_REGISTRARS must be <registrar account>=<pod account> entries, each account system:serviceaccount:<namespace>:<name>, got \"not-a-service-account=system:serviceaccount:example-ns:worker\"",
		},
		{
			path:    "BROKER_SERVICES/account-form",
			site:    "config.go:1428",
			env:     map[string]string{"BROKER_SERVICES": "worker=not-a-service-account"},
			nats:    false,
			refusal: "BROKER_SERVICES must be <service>=system:serviceaccount:<namespace>:<name> entries, each service lowercase letters, digits and hyphens, at most 64, not shared, got \"worker=not-a-service-account\"",
		},
		{
			path:    "BROKER_SERVICES/account-twice",
			site:    "config.go:1480",
			env:     map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:example-ns:worker other=system:serviceaccount:example-ns:worker"},
			nats:    false,
			refusal: "BROKER_SERVICES names the service account system:serviceaccount:example-ns:worker for both \"worker\" and \"other\"; each account proves one service, so name it once",
		},
		{
			path:    "BROKER_SERVICES/default",
			site:    "config.go:1468",
			env:     map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:example-ns:default"},
			nats:    false,
			refusal: "BROKER_SERVICES names a namespace's default service account, got \"worker=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_SERVICES/grammar",
			site:    "config.go:1428",
			env:     map[string]string{"BROKER_SERVICES": "Worker=system:serviceaccount:example-ns:worker"},
			nats:    false,
			refusal: "BROKER_SERVICES must be <service>=system:serviceaccount:<namespace>:<name> entries, each service lowercase letters, digits and hyphens, at most 64, not shared, got \"Worker=system:serviceaccount:example-ns:worker\"",
		},
		{
			path:    "BROKER_SERVICES/same-service-twice",
			site:    "config.go:1478",
			env:     map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:example-ns:one worker=system:serviceaccount:example-ns:one"},
			nats:    false,
			refusal: "BROKER_SERVICES names the service account system:serviceaccount:example-ns:one twice for \"worker\"; each account proves one service, so name it once",
		},
		{
			path:    "BROKER_SERVICE_ACCOUNT_SECRETS/grammar",
			site:    "config.go:1592",
			env:     map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_ADMIN"},
			nats:    false,
			refusal: "BROKER_SERVICE_ACCOUNT_SECRETS must be <SECRET NAME>=<account email> entries, such as GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com, got \"GCP_ADMIN\"",
		},
		{
			path:    "BROKER_SERVICE_ACCOUNT_SECRETS/not-user-managed",
			site:    "config.go:1598",
			env:     map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_ADMIN=someone@example.com"},
			nats:    false,
			refusal: "BROKER_SERVICE_ACCOUNT_SECRETS must bind each secret to a user-managed Google service account, <account id>@<project id>.iam.gserviceaccount.com in lowercase, which is the only address the minter impersonates, got \"GCP_ADMIN=someone@example.com\"",
		},
		{
			path:    "BROKER_SERVICE_ACCOUNT_SECRETS/secret-name",
			site:    "config.go:1595",
			env:     map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "gcp-admin=gcp-admin@example-project.iam.gserviceaccount.com"},
			nats:    false,
			refusal: "BROKER_SERVICE_ACCOUNT_SECRETS names the secret \"gcp-admin\", which is not an agent secret name: uppercase letters, digits and single underscores, starting with a letter, got \"gcp-admin=gcp-admin@example-project.iam.gserviceaccount.com\": write the uppercase name a session asks for, such as GCP_ADMIN, not the secret's store id or its slug",
		},
		{
			path:    "BROKER_SERVICE_ACCOUNT_SECRETS/secret-twice",
			site:    "config.go:1604",
			env:     map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com GCP_ADMIN=other-admin@example-project.iam.gserviceaccount.com"},
			nats:    false,
			refusal: "BROKER_SERVICE_ACCOUNT_SECRETS names the secret GCP_ADMIN twice, bound already to gcp-admin@example-project.iam.gserviceaccount.com, got \"GCP_ADMIN=other-admin@example-project.iam.gserviceaccount.com\"; each secret is bound to one account, so name it once",
		},
		{
			path:    "BROKER_SERVICE_ACCOUNT_SECRETS/service-agent",
			site:    "config.go:1601",
			env:     map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_ADMIN=service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com"},
			nats:    false,
			refusal: "BROKER_SERVICE_ACCOUNT_SECRETS names a Google-managed service agent, got \"GCP_ADMIN=service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com\": Google's own services run as it and the broker must not be able to impersonate one; bind the secret to a user-managed account of your own",
		},
		{
			path:    "BROKER_SERVICE_LOGINS/account-form",
			site:    "config.go:1428",
			env:     cluster(map[string]string{"BROKER_SERVICE_LOGINS": "worker=not-a-service-account"}),
			nats:    false,
			refusal: "BROKER_SERVICE_LOGINS must be <service>=system:serviceaccount:<namespace>:<name> entries, each service lowercase letters, digits and hyphens, at most 64, not shared, got \"worker=not-a-service-account\"",
		},
		{
			path:    "BROKER_SERVICE_LOGINS/account-twice",
			site:    "config.go:1480",
			env:     cluster(map[string]string{"BROKER_SERVICE_LOGINS": "worker=system:serviceaccount:example-ns:worker other=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_SERVICE_LOGINS names the service account system:serviceaccount:example-ns:worker for both \"worker\" and \"other\"; each account proves one service, so name it once",
		},
		{
			path:    "BROKER_SERVICE_LOGINS/default",
			site:    "config.go:1468",
			env:     cluster(map[string]string{"BROKER_SERVICE_LOGINS": "worker=system:serviceaccount:example-ns:default"}),
			nats:    false,
			refusal: "BROKER_SERVICE_LOGINS names a namespace's default service account, got \"worker=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it and can get a token for the broker's audience, so it proves nothing; name a dedicated account",
		},
		{
			path:    "BROKER_SERVICE_LOGINS/grammar",
			site:    "config.go:1428",
			env:     cluster(map[string]string{"BROKER_SERVICE_LOGINS": "Worker=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_SERVICE_LOGINS must be <service>=system:serviceaccount:<namespace>:<name> entries, each service lowercase letters, digits and hyphens, at most 64, not shared, got \"Worker=system:serviceaccount:example-ns:worker\"",
		},
		{
			path:    "BROKER_SESSION_ACCOUNT_PAIRS/first-default",
			site:    "config.go:1865",
			env:     cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:default=system:serviceaccount:example-ns:two"}),
			nats:    false,
			refusal: "BROKER_SESSION_ACCOUNT_PAIRS names a namespace's default service account, got \"system:serviceaccount:example-ns:default=system:serviceaccount:example-ns:two\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
		{
			path:    "BROKER_SESSION_ACCOUNT_PAIRS/first-form",
			site:    "config.go:1863",
			env:     cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "not-a-service-account=system:serviceaccount:example-ns:two"}),
			nats:    false,
			refusal: "BROKER_SESSION_ACCOUNT_PAIRS must name system:serviceaccount:<namespace>:<name> accounts, got \"not-a-service-account=system:serviceaccount:example-ns:two\"",
		},
		{
			path:    "BROKER_SESSION_ACCOUNT_PAIRS/grammar",
			site:    "config.go:1548",
			env:     cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one"}),
			nats:    false,
			refusal: "BROKER_SESSION_ACCOUNT_PAIRS must be <account>=<account> entries, two system:serviceaccount:<namespace>:<name> accounts joined by one =, got \"system:serviceaccount:example-ns:one\"",
		},
		{
			path:    "BROKER_SESSION_ACCOUNT_PAIRS/pair-twice",
			site:    "config.go:1560",
			env:     cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:two system:serviceaccount:example-ns:two=system:serviceaccount:example-ns:one"}),
			nats:    false,
			refusal: "BROKER_SESSION_ACCOUNT_PAIRS gives the pair \"system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:two\" again as \"system:serviceaccount:example-ns:two=system:serviceaccount:example-ns:one\": a pair works both ways, so give it once",
		},
		{
			path:    "BROKER_SESSION_ACCOUNT_PAIRS/second-default",
			site:    "config.go:1865",
			env:     cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:default"}),
			nats:    false,
			refusal: "BROKER_SESSION_ACCOUNT_PAIRS names a namespace's default service account, got \"system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:default\": every pod in that namespace whose spec names no account runs as it, so its token says nothing about which pod is asking; name a dedicated account",
		},
		{
			path:    "BROKER_SESSION_ACCOUNT_PAIRS/second-form",
			site:    "config.go:1863",
			env:     cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one=not-a-service-account"}),
			nats:    false,
			refusal: "BROKER_SESSION_ACCOUNT_PAIRS must name system:serviceaccount:<namespace>:<name> accounts, got \"system:serviceaccount:example-ns:one=not-a-service-account\"",
		},
		{
			path:    "BROKER_SESSION_ACCOUNT_PAIRS/self-pair",
			site:    "config.go:1556",
			env:     cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:one"}),
			nats:    false,
			refusal: "BROKER_SESSION_ACCOUNT_PAIRS pairs an account with itself, got \"system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:one\": a pair is two accounts, each taking the session names the other holds, so name two",
		},
		{
			path:    "BROKER_VM_EXCHANGE_ACCOUNTS/account-twice",
			site:    "config.go:2308",
			env:     fleetListed(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": "example-fleet@example-project.iam.gserviceaccount.com=EXAMPLE=ada@example.com example-fleet@example-project.iam.gserviceaccount.com=OTHER=bob@example.com"}),
			nats:    false,
			refusal: "BROKER_VM_EXCHANGE_ACCOUNTS names the service account example-fleet@example-project.iam.gserviceaccount.com twice; one account writes as one identity, so name it once",
		},
		{
			path:    "BROKER_VM_EXCHANGE_ACCOUNTS/grammar",
			site:    "config.go:2302",
			env:     fleetListed(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": "example-fleet@example-project.iam.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_VM_EXCHANGE_ACCOUNTS must be <service account email>=<project>=<person>[=<session>] entries, the session everything after the third =, got \"example-fleet@example-project.iam.gserviceaccount.com\"",
		},
		{
			path:    "BROKER_VM_EXCHANGE_ACCOUNTS/unlisted",
			site:    "config.go:3550",
			env:     fleetListed(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=EXAMPLE=ada@example.com"}),
			nats:    false,
			refusal: "BROKER_VM_EXCHANGE_ACCOUNTS names unlisted-fleet@example-project.iam.gserviceaccount.com, got \"unlisted-fleet@example-project.iam.gserviceaccount.com=EXAMPLE=ada@example.com\", but BROKER_VM_SERVICES does not list it; a person and a project are given to a listed VM account",
		},
		{
			path:    "BROKER_VM_EXCHANGE_JOB_ACCOUNTS/unlisted",
			site:    "config.go:3564",
			env:     fleetListed(map[string]string{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=EXAMPLE"}),
			nats:    false,
			refusal: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS names unlisted-fleet@example-project.iam.gserviceaccount.com, got \"unlisted-fleet@example-project.iam.gserviceaccount.com=EXAMPLE\", but BROKER_VM_SERVICES does not list it; a job's projects are given to a listed VM account",
		},
		{
			path:    "BROKER_VM_INSTANCES/grammar",
			site:    "config.go:1801",
			env:     fleetListed(map[string]string{"BROKER_VM_INSTANCES": "example-fleet@example-project.iam.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_VM_INSTANCES must be <service account email>=<instance-name glob> entries, got \"example-fleet@example-project.iam.gserviceaccount.com\"",
		},
		{
			path:    "BROKER_VM_INSTANCES/unlisted",
			site:    "config.go:1830",
			env:     fleetListed(map[string]string{"BROKER_VM_INSTANCES": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-vm-*", "BROKER_VM_PROJECTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-project"}),
			nats:    false,
			refusal: "BROKER_VM_PROJECTS names unlisted-fleet@example-project.iam.gserviceaccount.com, got \"unlisted-fleet@example-project.iam.gserviceaccount.com=example-project\", but BROKER_VM_SERVICES does not list it; a project or instance entry must name a listed VM account",
		},
		{
			path:    "BROKER_VM_PROJECTS/account-form",
			site:    "config.go:1658",
			env:     fleetListed(map[string]string{"BROKER_VM_PROJECTS": "someone@example.com=example-project", "BROKER_VM_INSTANCES": "someone@example.com=example-vm-*"}),
			nats:    false,
			refusal: "BROKER_VM_PROJECTS must name user-managed service accounts, <account id>@<project id>.iam.gserviceaccount.com, got \"someone@example.com=example-project\"",
		},
		{
			path:    "BROKER_VM_PROJECTS/account-twice",
			site:    "config.go:1807",
			env:     fleetListed(map[string]string{"BROKER_VM_PROJECTS": "example-fleet@example-project.iam.gserviceaccount.com=example-project example-fleet@example-project.iam.gserviceaccount.com=other-project", "BROKER_VM_INSTANCES": "example-fleet@example-project.iam.gserviceaccount.com=example-vm-*"}),
			nats:    false,
			refusal: "BROKER_VM_PROJECTS names the service account example-fleet@example-project.iam.gserviceaccount.com twice; each account has one project id, so name it once",
		},
		{
			path:    "BROKER_VM_PROJECTS/grammar",
			site:    "config.go:1801",
			env:     fleetListed(map[string]string{"BROKER_VM_PROJECTS": "example-fleet@example-project.iam.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_VM_PROJECTS must be <service account email>=<project id> entries, got \"example-fleet@example-project.iam.gserviceaccount.com\"",
		},
		{
			path:    "BROKER_VM_PROJECTS/unlisted",
			site:    "config.go:1830",
			env:     fleetListed(map[string]string{"BROKER_VM_PROJECTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-project", "BROKER_VM_INSTANCES": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-vm-*"}),
			nats:    false,
			refusal: "BROKER_VM_PROJECTS names unlisted-fleet@example-project.iam.gserviceaccount.com, got \"unlisted-fleet@example-project.iam.gserviceaccount.com=example-project\", but BROKER_VM_SERVICES does not list it; a project or instance entry must name a listed VM account",
		},
		{
			path:    "BROKER_VM_SERVICES/default-project",
			site:    "config.go:1654",
			env:     googleAudience(map[string]string{"BROKER_VM_SERVICES": "fleet=123456789-compute@developer.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_VM_SERVICES names a project's default service account, got \"fleet=123456789-compute@developer.gserviceaccount.com\": the project's workloads run as it by default, so it proves nothing about which VMs are a service's; name a dedicated account",
		},
		{
			path:    "BROKER_VM_SERVICES/grammar",
			site:    "config.go:1774",
			env:     googleAudience(map[string]string{"BROKER_VM_SERVICES": "Fleet=example-fleet@example-project.iam.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_VM_SERVICES must be <service>=<service account email> entries, each service lowercase letters, digits and hyphens, at most 64, not shared, got \"Fleet=example-fleet@example-project.iam.gserviceaccount.com\"",
		},
		{
			path:    "BROKER_VM_SERVICES/not-user-managed",
			site:    "config.go:1658",
			env:     googleAudience(map[string]string{"BROKER_VM_SERVICES": "fleet=someone@example.com"}),
			nats:    false,
			refusal: "BROKER_VM_SERVICES must name user-managed service accounts, <account id>@<project id>.iam.gserviceaccount.com, got \"fleet=someone@example.com\"",
		},
		{
			path:    "BROKER_VM_SERVICES/service-agent",
			site:    "config.go:1656",
			env:     googleAudience(map[string]string{"BROKER_VM_SERVICES": "fleet=service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_VM_SERVICES names a Google-managed service agent, got \"fleet=service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com\": Google's own services run as it, never a VM; name a dedicated account",
		},
		{
			path:    "BROKER_VM_SERVICES/uppercase",
			site:    "config.go:1652",
			env:     googleAudience(map[string]string{"BROKER_VM_SERVICES": "fleet=Example-Fleet@example-project.iam.gserviceaccount.com"}),
			nats:    false,
			refusal: "BROKER_VM_SERVICES names a service account with capital letters, got \"fleet=Example-Fleet@example-project.iam.gserviceaccount.com\": a Google identity token carries the address in lowercase, so write it in lowercase",
		},
		{
			path:    "mapped/account-in-services",
			site:    "config.go:2019",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_SERVICES": "builder=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_SERVICES binds it to the service \"builder\"; a launcher logged in as that service would enrol the person's pods as its own workers, with that service's secrets, so take the account out of BROKER_SERVICES or out of BROKER_POD_OPERATORS",
		},
		{
			path:    "mapped/api-caller",
			site:    "config.go:2040",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_API_ACCOUNTS names it as the caller \"listener\"; that caller's routes act on the caller's word, and the approval relays take the deciding person's name from it, so take the account out of BROKER_API_ACCOUNTS or out of BROKER_POD_OPERATORS",
		},
		{
			path:    "mapped/exchange-no-person",
			site:    "config.go:2026",
			env:     clusterExchange(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker=="}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_EXCHANGE_ACCOUNTS lists it with no person, so its tokens act as the account itself; one account acts for one person or for none, so name the person in BROKER_EXCHANGE_ACCOUNTS or take the account out of one of them",
		},
		{
			path:    "mapped/exchange-other-person",
			site:    "config.go:2028",
			env:     clusterExchange(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker=EXAMPLE=bob@example.com"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_EXCHANGE_ACCOUNTS maps it to bob@example.com; one account acts for one person, so map it to the same person in both settings or take it out of one of them",
		},
		{
			path:    "mapped/job-entry",
			site:    "config.go:2037",
			env:     clusterExchange(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:worker=EXAMPLE"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_EXCHANGE_JOB_ACCOUNTS names it as a job's account for the projects EXAMPLE; the exchange would mint the person's pod a job's token that names the account as its service and no person, so take the account out of BROKER_EXCHANGE_JOB_ACCOUNTS or out of BROKER_POD_OPERATORS",
		},
		{
			path:    "mapped/login-service-in-services",
			site:    "config.go:2016",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_SERVICES": "person-ada=system:serviceaccount:example-ns:other"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_SERVICES names its login service \"person-ada\" (BROKER_SERVICE_LOGINS); a secret could then name that service as its owner, and a person's login service must grant nothing by itself, so log the account in under a service BROKER_SERVICES does not name",
		},
		{
			path:    "mapped/login-service-in-vm-services",
			site:    "config.go:2022",
			env:     cluster(fleetListed(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_VM_SERVICES": "person-ada=example-fleet@example-project.iam.gserviceaccount.com"})),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_VM_SERVICES names its login service \"person-ada\" (BROKER_SERVICE_LOGINS); the broker registers that setting's services as owners a secret may name, as it does BROKER_SERVICES', and a person's login service must grant nothing by itself, so log the account in under a service BROKER_VM_SERVICES does not name",
		},
		{
			path:    "mapped/nats-entry",
			site:    "config.go:2043",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_NATS_SERVICES": "daemon/-/*=system:serviceaccount:example-ns:worker"}),
			nats:    true,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and the BROKER_NATS_SERVICES entry \"daemon/-/*=system:serviceaccount:example-ns:worker\" names it; the person's pod would be answered as that service, by the NATS auth service with its NATS grant and, for an edge-listener entry, also by GET /v1/project-repositories, so take the account out of BROKER_NATS_SERVICES or out of BROKER_POD_OPERATORS",
		},
		{
			path:    "mapped/no-login",
			site:    "config.go:2013",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_SERVICE_LOGINS does not name it; a mapped account logs in with its own token under a login service of the person's own, so add <service>=system:serviceaccount:example-ns:worker to BROKER_SERVICE_LOGINS",
		},
		{
			path:    "mapped/read-entry",
			site:    "config.go:2034",
			env:     clusterExchange(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:worker=example-reader=read-session"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and BROKER_EXCHANGE_READ_ACCOUNTS names it as a reader of the service \"example-reader\"; the exchange would mint the person's pod a read-only token that names that service and no person, so take the account out of BROKER_EXCHANGE_READ_ACCOUNTS or out of BROKER_POD_OPERATORS",
		},
		{
			path:    "mapped/registrar",
			site:    "config.go:2031",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:worker=system:serviceaccount:example-ns:pod"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and the BROKER_POD_REGISTRARS entry \"system:serviceaccount:example-ns:worker=system:serviceaccount:example-ns:pod\" names it as a registrar; a registrar chooses the session names that the pods it registers exchange under, and each name stays bound to the registrar's account for good, so take the account out of BROKER_POD_REGISTRARS as a registrar or out of BROKER_POD_OPERATORS",
		},
		{
			path:    "mapped/session-pair",
			site:    "config.go:2046",
			env:     cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:worker=system:serviceaccount:example-ns:other"}),
			nats:    false,
			refusal: "BROKER_POD_OPERATORS maps the service account system:serviceaccount:example-ns:worker to ada@example.com, and the BROKER_SESSION_ACCOUNT_PAIRS pair \"system:serviceaccount:example-ns:worker=system:serviceaccount:example-ns:other\" names it; a pair lets either account take the session names the other holds, so the session names the token exchange binds for the person's account and for the other account would cross, and a person's account shares no session name with another account, so take the account out of the pair or out of BROKER_POD_OPERATORS",
		},
	} {
		t.Run(c.path, func(t *testing.T) {
			env := c.env
			if c.nats {
				env = withNATS(t, env)
			}
			_, err := loadWith(t, env)
			if err == nil {
				t.Fatalf("Load took this input, want the refusal of %s: %q", c.site, c.refusal)
			}
			if err.Error() != c.refusal {
				t.Errorf("Load refused with\n  %q\nwant the sentence %s gave before the move\n  %q", err.Error(), c.site, c.refusal)
			}
		})
	}
}

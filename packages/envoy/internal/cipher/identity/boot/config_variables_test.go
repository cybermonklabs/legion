package boot_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/identity/oidcissuer"
)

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
	varRepoID        = "1234"
	varRecorder      = ".github/workflows/dispatch-record.yaml"
	varDeploySession = "example-deploys"
	varFleetAccount  = "example-fleet@example-project.iam.gserviceaccount.com"
	varFleet         = "example-fleet"
	varGoogleIssuer  = "https://accounts.google.com"
	varGoogleAud     = "example-vm-audience"
	varDeviceAud     = "example-device-audience"
	varNATSK8sAud    = "envoy-nats"
	varNATSGoogleAud = "envoy-nats-google"
	varAWSIssuer     = "https://00000000-0000-0000-0000-000000000000.tokens.sts.global.api.aws"
	varNATSAWSAud    = "envoy-nats-aws"
	varRegisterAud   = "example-registration"
	varOIDCIssuer    = "https://actors.example"
	varOIDCAudience  = "https://cipher.example"
	varOIDCIssuers   = "actors=" + varOIDCIssuer + "=" + varOIDCAudience + "=/actor.example/space=/actor.example/uid"
	varOIDCAccount   = "oidc:actors:team-a"
)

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

func cluster(env map[string]string) map[string]string {
	env["BROKER_K8S_OIDC_ISSUER"] = varIssuer
	if env["BROKER_K8S_OIDC_AUDIENCE"] == "" {
		env["BROKER_K8S_OIDC_AUDIENCE"] = varAudience
	}
	return env
}

func withGitHubIssuer(env map[string]string) map[string]string {
	env["BROKER_EXCHANGE_GITHUB_ISSUER"] = varGitHubIssuer
	env["BROKER_EXCHANGE_GITHUB_AUDIENCE"] = varGitHubAud
	return env
}

func withFleet(env map[string]string) map[string]string {
	env["BROKER_GOOGLE_OIDC_AUDIENCE"] = varGoogleAud
	env["BROKER_VM_SERVICES"] = varFleet + "=" + varFleetAccount
	env["BROKER_API_ACCOUNTS"] = "listener=google:" + varFleetAccount
	if env["BROKER_VM_PROJECTS"] != "" || env["BROKER_VM_INSTANCES"] != "" {
		if env["BROKER_VM_PROJECTS"] == "" {
			env["BROKER_VM_PROJECTS"] = varFleetAccount + "=example-project"
		}
		if env["BROKER_VM_INSTANCES"] == "" {
			env["BROKER_VM_INSTANCES"] = varFleetAccount + "=1234567890"
		}
	}
	return env
}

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
	env["BROKER_NATS_LEGION_PROJECTS"], env["BROKER_NATS_LISTENER_MACHINE_IDS"] = "FIXTURE", "fixture-listener"
	return env
}

func loadWith(t *testing.T, env map[string]string) (config.Config, error) {
	t.Helper()
	all := baseEnv(t)
	for name, value := range env {
		all[name] = value
	}
	return config.Load(func(name string) string { return all[name] })
}

func TestEachProviderLoadsItsVariables(t *testing.T) {
	for _, c := range []struct {
		variable       string
		nats           bool
		badWithoutNATS bool
		good           map[string]string
		read           func(*testing.T, config.Config)
		bad            map[string]string
		names          []string
	}{
		{
			variable: "BROKER_K8S_OIDC_ISSUER",
			good:     cluster(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				if pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind); !reflect.DeepEqual(pods.Issuers, []oidc.NamedIssuer{{URL: varIssuer}}) {
					t.Errorf("the pod provider's issuers = %+v, want the one bare URL %q", pods.Issuers, varIssuer)
				}
			},
			bad:   map[string]string{"BROKER_K8S_OIDC_ISSUER": varIssuer},
			names: []string{"BROKER_K8S_OIDC_AUDIENCE", "BROKER_K8S_OIDC_ISSUER"},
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
			bad:   cluster(map[string]string{"BROKER_K8S_OIDC_AUDIENCE": varAudience + " " + varAudience}),
			names: []string{"BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			variable: "BROKER_EXCHANGE_K8S_AUDIENCE",
			good:     cluster(map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud}),
			read: func(t *testing.T, cfg config.Config) {
				if pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind); pods.ExchangeAudience != varExchangeAud {
					t.Errorf("the pod provider's exchange audience = %q, want %q", pods.ExchangeAudience, varExchangeAud)
				}
			},
			bad:   map[string]string{"BROKER_EXCHANGE_K8S_AUDIENCE": varExchangeAud},
			names: []string{"BROKER_EXCHANGE_K8S_AUDIENCE", "BROKER_K8S_OIDC_ISSUER"},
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
			bad:   map[string]string{"BROKER_EXCHANGE_ACCOUNTS": varAccount + "=" + varProject + "=" + varPerson},
			names: []string{"BROKER_EXCHANGE_ACCOUNTS", "BROKER_K8S_OIDC_ISSUER", "BROKER_EXCHANGE_K8S_AUDIENCE"},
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
			bad:   map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": varReadAccount + "=example-reader=read-session"},
			names: []string{"BROKER_EXCHANGE_READ_ACCOUNTS", "BROKER_K8S_OIDC_ISSUER", "BROKER_EXCHANGE_K8S_AUDIENCE"},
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
			bad:   map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": varJobAccount + "=" + varProject},
			names: []string{"BROKER_EXCHANGE_JOB_ACCOUNTS", "BROKER_K8S_OIDC_ISSUER", "BROKER_EXCHANGE_K8S_AUDIENCE"},
		},
		{
			variable: "BROKER_EXCHANGE_ISSUE_CREATE_PODS",
			good: cluster(map[string]string{
				"BROKER_EXCHANGE_K8S_AUDIENCE":      varExchangeAud,
				"BROKER_EXCHANGE_ACCOUNTS":          varAccount + "=" + varProject + "=" + varPerson,
				"BROKER_EXCHANGE_ISSUE_CREATE_PODS": varAccount + "=example-project-controller",
			}),
			read: func(t *testing.T, cfg config.Config) {
				pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind)
				if len(pods.Accounts) != 1 || pods.Accounts[0].Account != varAccount || pods.Accounts[0].IssueCreatePod != "example-project-controller" {
					t.Errorf("the pod provider's accounts = %+v, want %s naming the issue-create pod example-project-controller", pods.Accounts, varAccount)
				}
			},
			bad:   map[string]string{"BROKER_EXCHANGE_ISSUE_CREATE_PODS": varAccount + "=example-project-controller"},
			names: []string{"BROKER_EXCHANGE_ISSUE_CREATE_PODS", "BROKER_K8S_OIDC_ISSUER", "BROKER_EXCHANGE_K8S_AUDIENCE"},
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
			bad:   map[string]string{"BROKER_NATS_K8S_AUDIENCE": varNATSK8sAud},
			names: []string{"BROKER_NATS_K8S_AUDIENCE", "BROKER_K8S_OIDC_ISSUER"},
		},
		{
			variable: "BROKER_POD_REGISTRATION_AUDIENCE",
			good:     cluster(map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": varRegisterAud}),
			read: func(t *testing.T, cfg config.Config) {
				if pods, _ := boot.ConfigOf[kubernetes.Config](cfg.Identity, kubernetes.Kind); pods.PodRegistrationAudience != varRegisterAud {
					t.Errorf("the pod provider's registration audience = %q, want %q", pods.PodRegistrationAudience, varRegisterAud)
				}
			},
			bad:   cluster(map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": varAudience}),
			names: []string{"BROKER_POD_REGISTRATION_AUDIENCE", "BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			variable: "BROKER_EXCHANGE_GITHUB_ISSUER",
			good:     withGitHubIssuer(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				if runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind); runs.Issuer != varGitHubIssuer {
					t.Errorf("the github provider's issuer = %q, want %q", runs.Issuer, varGitHubIssuer)
				}
			},
			bad:   map[string]string{"BROKER_EXCHANGE_GITHUB_ISSUER": varGitHubIssuer},
			names: []string{"BROKER_EXCHANGE_GITHUB_AUDIENCE", "BROKER_EXCHANGE_GITHUB_ISSUER"},
		},
		{
			variable: "BROKER_EXCHANGE_GITHUB_AUDIENCE",
			good:     withGitHubIssuer(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				if runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind); runs.Audience != varGitHubAud {
					t.Errorf("the github provider's audience = %q, want %q", runs.Audience, varGitHubAud)
				}
			},
			bad:   map[string]string{"BROKER_EXCHANGE_GITHUB_AUDIENCE": varGitHubAud},
			names: []string{"BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_GITHUB_AUDIENCE"},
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
			bad:   map[string]string{"BROKER_EXCHANGE_WORKFLOWS": varRepository + "=" + varWorkflow + "=" + varRef + "=" + varProject + "=" + varPerson},
			names: []string{"BROKER_EXCHANGE_WORKFLOWS", "BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_GITHUB_AUDIENCE"},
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
			bad:   map[string]string{"BROKER_EXCHANGE_JOB_WORKFLOWS": varRepository + "=" + varWorkflow + "=" + varRef + "=" + varProject},
			names: []string{"BROKER_EXCHANGE_JOB_WORKFLOWS", "BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_GITHUB_AUDIENCE"},
		},
		{
			variable: "BROKER_EXCHANGE_RESULT_WORKFLOWS",
			good: withGitHubIssuer(map[string]string{
				"BROKER_EXCHANGE_RESULT_WORKFLOWS": varRepository + "=" + varWorkflow + "=refs/heads/main=refs/heads/*=" + varProject + "=" + varPerson,
				"BROKER_PROFILES_FILE":             "/etc/broker/profiles.json",
			}),
			read: func(t *testing.T, cfg config.Config) {
				runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind)
				if len(runs.Results) != 1 || runs.Results[0].WorkflowRef != "refs/heads/main" || runs.Results[0].RefPattern != "refs/heads/*" {
					t.Errorf("the github provider's result entries = %+v, want the one entry of %s", runs.Results, varRepository)
				}
			},
			bad:   map[string]string{"BROKER_EXCHANGE_RESULT_WORKFLOWS": varRepository + "=" + varWorkflow + "=refs/heads/main=refs/heads/*=" + varProject + "=" + varPerson},
			names: []string{"BROKER_EXCHANGE_RESULT_WORKFLOWS", "BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_GITHUB_AUDIENCE"},
		},
		{
			variable: "BROKER_EXCHANGE_DEPLOY_WORKFLOWS",
			good: withGitHubIssuer(map[string]string{
				"BROKER_EXCHANGE_DEPLOY_WORKFLOWS": varRepository + "=" + varRepoID + "=" + varWorkflow + "=" + varRef + "=" + varRecorder + "=" + varDeploySession,
			}),
			read: func(t *testing.T, cfg config.Config) {
				runs, _ := boot.ConfigOf[github.Config](cfg.Identity, github.Kind)
				want := github.DeployEntry{Repository: varRepository, RepositoryID: varRepoID, Workflow: varWorkflow, Ref: varRef, Recorder: varRecorder, Session: varDeploySession}
				if len(runs.Deploys) != 1 || !reflect.DeepEqual(runs.Deploys[0], want) {
					t.Errorf("the github provider's deploy entries = %+v, want [%+v]", runs.Deploys, want)
				}
			},
			bad:   map[string]string{"BROKER_EXCHANGE_DEPLOY_WORKFLOWS": varRepository + "=" + varRepoID + "=" + varWorkflow + "=" + varRef + "=" + varRecorder + "=" + varDeploySession},
			names: []string{"BROKER_EXCHANGE_DEPLOY_WORKFLOWS", "BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_GITHUB_AUDIENCE"},
		},
		{
			variable: "BROKER_GOOGLE_OIDC_ISSUER",
			good:     withFleet(map[string]string{"BROKER_GOOGLE_OIDC_ISSUER": varGoogleIssuer}),
			read: func(t *testing.T, cfg config.Config) {
				if machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind); machines.Issuer != varGoogleIssuer {
					t.Errorf("the google provider's issuer = %q, want %q", machines.Issuer, varGoogleIssuer)
				}
			},
			bad:   withFleet(map[string]string{"BROKER_GOOGLE_OIDC_ISSUER": "https://user:secret@accounts.example"}),
			names: []string{"BROKER_GOOGLE_OIDC_ISSUER"},
		},
		{
			variable: "BROKER_GOOGLE_OIDC_AUDIENCE",
			good:     withFleet(map[string]string{}),
			read: func(t *testing.T, cfg config.Config) {
				if machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind); machines.Audience != varGoogleAud {
					t.Errorf("the google provider's audience = %q, want %q", machines.Audience, varGoogleAud)
				}
			},
			bad:   map[string]string{"BROKER_GOOGLE_OIDC_AUDIENCE": varGoogleAud},
			names: []string{"BROKER_GOOGLE_OIDC_AUDIENCE", "BROKER_API_ACCOUNTS", "BROKER_VM_SERVICES", "BROKER_NATS_SERVICES"},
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
			bad:   map[string]string{"BROKER_GOOGLE_OIDC_AUDIENCE": varGoogleAud, "BROKER_VM_SERVICES": varFleet + "=123456789-compute@developer.gserviceaccount.com"},
			names: []string{"BROKER_VM_SERVICES"},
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
			bad:   withFleet(map[string]string{"BROKER_VM_PROJECTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-project", "BROKER_VM_INSTANCES": "unlisted-fleet@example-project.iam.gserviceaccount.com=1234567890"}),
			names: []string{"BROKER_VM_PROJECTS", "BROKER_VM_SERVICES"},
		},
		{
			variable: "BROKER_VM_INSTANCES",
			good:     withFleet(map[string]string{"BROKER_VM_INSTANCES": varFleetAccount + "=1234567890"}),
			read: func(t *testing.T, cfg config.Config) {
				machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
				if len(machines.Machines) != 1 || machines.Machines[0].InstanceID != "1234567890" {
					t.Errorf("the google provider's fleets = %+v, want instance ID 1234567890", machines.Machines)
				}
			},
			bad:   withFleet(map[string]string{"BROKER_VM_INSTANCES": "unlisted-fleet@example-project.iam.gserviceaccount.com=1234567890", "BROKER_VM_PROJECTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-project"}),
			names: []string{"BROKER_VM_PROJECTS", "BROKER_VM_SERVICES"},
		},
		{
			variable: "BROKER_VM_UNIQUE_IDS",
			good:     withFleet(map[string]string{"BROKER_VM_UNIQUE_IDS": varFleetAccount + "=100000000000000000001"}),
			read: func(t *testing.T, cfg config.Config) {
				machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind)
				if len(machines.Machines) != 1 || machines.Machines[0].UniqueID != "100000000000000000001" {
					t.Errorf("the google provider's fleets = %+v, want unique ID 100000000000000000001", machines.Machines)
				}
			},
			bad:   withFleet(map[string]string{"BROKER_VM_UNIQUE_IDS": "unlisted-fleet@example-project.iam.gserviceaccount.com=100000000000000000001"}),
			names: []string{"BROKER_VM_UNIQUE_IDS", "BROKER_VM_SERVICES"},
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
			bad:   withFleet(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=" + varProject + "=" + varPerson}),
			names: []string{"BROKER_VM_EXCHANGE_ACCOUNTS", "BROKER_VM_SERVICES"},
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
			bad:   withFleet(map[string]string{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=" + varProject}),
			names: []string{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS", "BROKER_VM_SERVICES"},
		},
		{
			variable: "BROKER_SIGNIN_DEVICE_AUDIENCE",
			good:     withFleet(map[string]string{"BROKER_SIGNIN_DEVICE_AUDIENCE": varDeviceAud}),
			read: func(t *testing.T, cfg config.Config) {
				if machines, _ := boot.ConfigOf[google.Config](cfg.Identity, google.Kind); machines.PersonAudience != varDeviceAud {
					t.Errorf("the google provider's device audience = %q, want %q", machines.PersonAudience, varDeviceAud)
				}
			},
			bad:   map[string]string{"BROKER_SIGNIN_DEVICE_AUDIENCE": varDeviceAud, "BROKER_GOOGLE_OIDC_AUDIENCE": varGoogleAud, "BROKER_API_ACCOUNTS": "listener=google:" + varFleetAccount},
			names: []string{"BROKER_SIGNIN_DEVICE_AUDIENCE", "BROKER_VM_SERVICES"},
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
			badWithoutNATS: true,
			bad:            map[string]string{"BROKER_NATS_GOOGLE_AUDIENCE": varNATSGoogleAud},
			names:          []string{"BROKER_NATS", "BROKER_NATS_URLS"},
		},
		{
			variable: "BROKER_AWS_OIDC_ISSUER",
			good:     map[string]string{"BROKER_AWS_OIDC_ISSUER": varAWSIssuer, "BROKER_NATS_AWS_AUDIENCE": varNATSAWSAud},
			nats:     true,
			read: func(t *testing.T, cfg config.Config) {
				if roles, _ := boot.ConfigOf[aws.Config](cfg.Identity, aws.Kind); roles.Issuer != varAWSIssuer {
					t.Errorf("the aws provider's issuer = %q, want %q", roles.Issuer, varAWSIssuer)
				}
			},
			bad:   map[string]string{"BROKER_AWS_OIDC_ISSUER": varAWSIssuer},
			names: []string{"BROKER_AWS_OIDC_ISSUER", "BROKER_NATS_AWS_AUDIENCE"},
		},
		{
			variable: "BROKER_NATS_AWS_AUDIENCE",
			good:     map[string]string{"BROKER_AWS_OIDC_ISSUER": varAWSIssuer, "BROKER_NATS_AWS_AUDIENCE": varNATSAWSAud},
			nats:     true,
			read: func(t *testing.T, cfg config.Config) {
				if roles, _ := boot.ConfigOf[aws.Config](cfg.Identity, aws.Kind); roles.NATSAudience != varNATSAWSAud {
					t.Errorf("the aws provider's NATS audience = %q, want %q", roles.NATSAudience, varNATSAWSAud)
				}
			},
			badWithoutNATS: true,
			bad:            map[string]string{"BROKER_AWS_OIDC_ISSUER": varAWSIssuer, "BROKER_NATS_AWS_AUDIENCE": varNATSAWSAud},
			names:          []string{"BROKER_NATS", "BROKER_NATS_URLS"},
		},
		{
			variable: "BROKER_OIDC_ISSUERS",
			good:     map[string]string{"BROKER_OIDC_ISSUERS": varOIDCIssuers},
			read: func(t *testing.T, cfg config.Config) {
				issuers, _ := boot.ConfigOf[oidcissuer.Config](cfg.Identity, oidcissuer.Kind)
				if len(issuers.Issuers) != 1 || issuers.Issuers[0].Name != "actors" || issuers.Issuers[0].URL != varOIDCIssuer || issuers.Issuers[0].Audience != varOIDCAudience {
					t.Errorf("the oidc provider's issuers = %+v, want the one issuer actors", issuers.Issuers)
				}
			},
			bad:   map[string]string{"BROKER_OIDC_ISSUERS": "actors=" + varOIDCIssuer},
			names: []string{"BROKER_OIDC_ISSUERS"},
		},
		{
			variable: "BROKER_OIDC_ACCOUNTS",
			good:     map[string]string{"BROKER_OIDC_ISSUERS": varOIDCIssuers, "BROKER_OIDC_ACCOUNTS": varOIDCAccount + "=" + varProject + "=" + varPerson},
			read: func(t *testing.T, cfg config.Config) {
				issuers, _ := boot.ConfigOf[oidcissuer.Config](cfg.Identity, oidcissuer.Kind)
				if len(issuers.Accounts) != 1 || issuers.Accounts[0].Account != varOIDCAccount || issuers.Accounts[0].Person != varPerson || issuers.Accounts[0].Project != varProject {
					t.Errorf("the oidc provider's accounts = %+v, want the one entry of %s", issuers.Accounts, varOIDCAccount)
				}
			},
			bad:   map[string]string{"BROKER_OIDC_ACCOUNTS": varOIDCAccount + "=" + varProject + "=" + varPerson},
			names: []string{"BROKER_OIDC_ACCOUNTS", "BROKER_OIDC_ISSUERS"},
		},
		{
			variable: "BROKER_POD_REGISTRARS",
			good: cluster(map[string]string{
				"BROKER_OIDC_ISSUERS": varOIDCIssuers, "BROKER_OIDC_ACCOUNTS": varOIDCAccount + "=" + varProject + "=" + varPerson,
				"BROKER_POD_REGISTRARS": varAccount + "=" + varOIDCAccount + " " + varAccount + "=" + varJobAccount,
			}),
			read: func(t *testing.T, cfg config.Config) {
				if !cfg.PodRegistrars.Lists(varAccount, varOIDCAccount) || !cfg.PodRegistrars.Lists(varAccount, varJobAccount) {
					t.Errorf("the registrars = %v, want %s listed for the oidc account %s and the pod account %s", cfg.PodRegistrars, varAccount, varOIDCAccount, varJobAccount)
				}
			},
			bad: cluster(map[string]string{
				"BROKER_OIDC_ISSUERS": varOIDCIssuers, "BROKER_POD_REGISTRARS": varOIDCAccount + "=" + varOIDCAccount,
			}),
			names: []string{"BROKER_POD_REGISTRARS"},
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
			requireRefusal(t, err, c.names...)
		})
	}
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
	fill(env, "BROKER_GOOGLE_OIDC_AUDIENCE", varGoogleAud)
	fill(env, "BROKER_API_ACCOUNTS", "listener=google:"+varFleetAccount)
	return env
}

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

func TestLoadRefusesAMalformedNATSServiceAccount(t *testing.T) {
	env := withNATS(t, cluster(map[string]string{
		"BROKER_NATS_K8S_AUDIENCE": varNATSK8sAud,
		"BROKER_NATS_SERVICES":     "daemon/-/*=" + varAccount,
	}))
	if _, err := loadWith(t, env); err != nil {
		t.Fatalf("valid service configuration was refused: %v", err)
	}
	env["BROKER_NATS_SERVICES"] = "daemon/-/*=not-a-service-account"
	if _, err := loadWith(t, env); err == nil {
		t.Fatal("broker accepted a NATS service configuration with a malformed account")
	}
}

func TestEveryRefusalPathOfAnAccountSettingNamesItsSettings(t *testing.T) {
	for _, c := range []struct {
		path  string
		env   map[string]string
		nats  bool
		names []string
	}{
		{
			path:  "BROKER_GOOGLE_OIDC_AUDIENCE/no-caller-before-the-lease",
			env:   map[string]string{"BROKER_GOOGLE_OIDC_AUDIENCE": "example-aud", "BROKER_LEASE_SECONDS": "0"},
			nats:  false,
			names: []string{"BROKER_GOOGLE_OIDC_AUDIENCE", "BROKER_API_ACCOUNTS", "BROKER_VM_SERVICES", "BROKER_NATS_SERVICES"},
		},
		{
			path:  "BROKER_GOOGLE_OIDC_AUDIENCE/no-caller-before-the-pod-operators",
			env:   map[string]string{"BROKER_GOOGLE_OIDC_AUDIENCE": "example-aud", "BROKER_POD_OPERATORS": "not-an-entry"},
			nats:  false,
			names: []string{"BROKER_GOOGLE_OIDC_AUDIENCE", "BROKER_API_ACCOUNTS", "BROKER_VM_SERVICES", "BROKER_NATS_SERVICES"},
		},
		{
			path: "BROKER_GOOGLE_OIDC_AUDIENCE/a-nats-service-is-no-caller",
			env: map[string]string{
				"BROKER_GOOGLE_OIDC_AUDIENCE": "example-aud",
				"BROKER_NATS_GOOGLE_AUDIENCE": "envoy-nats-google",
				"BROKER_NATS_SERVICES":        "jsread/-/*=google:example-fleet@example-project.iam.gserviceaccount.com",
			},
			nats:  true,
			names: []string{"BROKER_GOOGLE_OIDC_AUDIENCE", "BROKER_API_ACCOUNTS", "BROKER_VM_SERVICES", "BROKER_NATS_SERVICES"},
		},
		{
			path:  "BROKER_VM_SERVICES/no-google-audience",
			env:   map[string]string{"BROKER_VM_SERVICES": varFleet + "=" + varFleetAccount},
			nats:  false,
			names: []string{"BROKER_VM_SERVICES", "BROKER_GOOGLE_OIDC_AUDIENCE"},
		},
		{
			path:  "BROKER_SERVICE_LOGINS/no-cluster",
			env:   map[string]string{"BROKER_SERVICE_LOGINS": "example-service=" + varAccount},
			nats:  false,
			names: []string{"BROKER_SERVICE_LOGINS", "BROKER_K8S_OIDC_ISSUER", "BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/kubernetes-no-cluster",
			env:   map[string]string{"BROKER_API_ACCOUNTS": "listener=" + varAccount},
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS", "BROKER_K8S_OIDC_ISSUER", "BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/google-no-audience",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:" + varFleetAccount}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS", "BROKER_GOOGLE_OIDC_AUDIENCE"},
		},
		{
			path: "BROKER_EXCHANGE_RESULT_WORKFLOWS/no-profiles-file",
			env: withGitHubIssuer(map[string]string{
				"BROKER_EXCHANGE_RESULT_WORKFLOWS": varRepository + "=" + varWorkflow + "=refs/heads/main=refs/heads/*=" + varProject + "=" + varPerson,
			}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_RESULT_WORKFLOWS", "BROKER_PROFILES_FILE"},
		},
		{
			path:  "BROKER_POD_REGISTRARS/no-cluster",
			env:   map[string]string{"BROKER_POD_REGISTRARS": varAccount + "=" + varJobAccount},
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS", "BROKER_K8S_OIDC_ISSUER", "BROKER_K8S_OIDC_AUDIENCE"},
		},
		{
			path:  "BROKER_POD_REGISTRATION_AUDIENCE/no-cluster",
			env:   map[string]string{"BROKER_POD_REGISTRATION_AUDIENCE": varRegisterAud},
			nats:  false,
			names: []string{"BROKER_POD_REGISTRATION_AUDIENCE", "BROKER_K8S_OIDC_ISSUER"},
		},
		{
			path:  "BROKER_SESSION_ACCOUNT_PAIRS/default",
			env:   cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:default=" + varAccount}),
			nats:  false,
			names: []string{"BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/account-twice",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:worker listener=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/default",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:default"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/google-default-project",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:123456789-compute@developer.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/google-not-user-managed",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:someone@example.com"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/google-service-agent",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/google-uppercase",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=google:Example-Fleet@example-project.iam.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/grammar",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/two-callers",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:worker other=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_API_ACCOUNTS/unknown-form",
			env:   cluster(map[string]string{"BROKER_API_ACCOUNTS": "listener=arn:aws:iam::111122223333:role/example"}),
			nats:  false,
			names: []string{"BROKER_API_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_ACCOUNTS/account-form",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "not-a-service-account=EXAMPLE=ada@example.com"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_ACCOUNTS/account-twice",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker=EXAMPLE=ada@example.com system:serviceaccount:example-ns:worker=OTHER=bob@example.com"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_ACCOUNTS/default",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:default=EXAMPLE=ada@example.com"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_ACCOUNTS/grammar",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_ACCOUNTS/project-no-person",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker=EXAMPLE="}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_JOB_ACCOUNTS/account-form",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "not-a-service-account=EXAMPLE"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_JOB_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_JOB_ACCOUNTS/account-twice",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:job=EXAMPLE system:serviceaccount:example-ns:job=OTHER"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_JOB_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_JOB_ACCOUNTS/default",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:default=EXAMPLE"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_JOB_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_JOB_ACCOUNTS/grammar",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:job"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_JOB_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_JOB_ACCOUNTS/job-projects",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:job=example"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_JOB_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_READ_ACCOUNTS/account-form",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "not-a-service-account=example-reader=read-session"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_READ_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_READ_ACCOUNTS/account-twice",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:reader=example-reader=read-session system:serviceaccount:example-ns:reader=other-reader=other-session"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_READ_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_READ_ACCOUNTS/default",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:default=example-reader=read-session"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_READ_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_READ_ACCOUNTS/grammar",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:reader=example-reader"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_READ_ACCOUNTS"},
		},
		{
			path:  "BROKER_EXCHANGE_READ_ACCOUNTS/service-name",
			env:   clusterExchange(map[string]string{"BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:reader=Example-Reader=read-session"}),
			nats:  false,
			names: []string{"BROKER_EXCHANGE_READ_ACCOUNTS"},
		},
		{
			path:  "BROKER_NATS_SERVICES/default",
			env:   map[string]string{"BROKER_NATS_SERVICES": "daemon/-/*=system:serviceaccount:example-ns:default"},
			nats:  true,
			names: []string{"BROKER_NATS_SERVICES"},
		},
		{
			path:  "BROKER_NATS_SERVICES/google-not-user-managed",
			env:   map[string]string{"BROKER_NATS_SERVICES": "measure/-/*=google:someone@example.com"},
			nats:  true,
			names: []string{"BROKER_NATS_SERVICES"},
		},
		{
			path:  "BROKER_NATS_SERVICES/google-uppercase",
			env:   map[string]string{"BROKER_NATS_SERVICES": "measure/-/*=google:Example-Fleet@example-project.iam.gserviceaccount.com"},
			nats:  true,
			names: []string{"BROKER_NATS_SERVICES"},
		},
		{
			path:  "BROKER_POD_OPERATORS/account-form",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=not-a-service-account"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS"},
		},
		{
			path:  "BROKER_POD_OPERATORS/account-twice",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker bob@example.com=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS"},
		},
		{
			path:  "BROKER_POD_OPERATORS/default",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:default"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS"},
		},
		{
			path:  "BROKER_POD_OPERATORS/email-case",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "Ada@example.com=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS"},
		},
		{
			path:  "BROKER_POD_OPERATORS/grammar",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS"},
		},
		{
			path:  "BROKER_POD_REGISTRARS/grammar",
			env:   cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar"}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS"},
		},
		{
			path:  "BROKER_POD_REGISTRARS/pair-twice",
			env:   cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:worker system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS"},
		},
		{
			path:  "BROKER_POD_REGISTRARS/pod-default",
			env:   cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar=system:serviceaccount:example-ns:default"}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS"},
		},
		{
			path:  "BROKER_POD_REGISTRARS/pod-form",
			env:   cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:registrar=not-a-service-account"}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS"},
		},
		{
			path:  "BROKER_POD_REGISTRARS/registrar-default",
			env:   cluster(map[string]string{"BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:default=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS"},
		},
		{
			path:  "BROKER_POD_REGISTRARS/registrar-form",
			env:   cluster(map[string]string{"BROKER_POD_REGISTRARS": "not-a-service-account=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS"},
		},
		{
			path:  "BROKER_SERVICES/account-form",
			env:   map[string]string{"BROKER_SERVICES": "worker=not-a-service-account"},
			nats:  false,
			names: []string{"BROKER_SERVICES"},
		},
		{
			path:  "BROKER_SERVICES/account-twice",
			env:   map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:example-ns:worker other=system:serviceaccount:example-ns:worker"},
			nats:  false,
			names: []string{"BROKER_SERVICES"},
		},
		{
			path:  "BROKER_SERVICES/default",
			env:   map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:example-ns:default"},
			nats:  false,
			names: []string{"BROKER_SERVICES"},
		},
		{
			path:  "BROKER_SERVICES/grammar",
			env:   map[string]string{"BROKER_SERVICES": "Worker=system:serviceaccount:example-ns:worker"},
			nats:  false,
			names: []string{"BROKER_SERVICES"},
		},
		{
			path:  "BROKER_SERVICES/same-service-twice",
			env:   map[string]string{"BROKER_SERVICES": "worker=system:serviceaccount:example-ns:one worker=system:serviceaccount:example-ns:one"},
			nats:  false,
			names: []string{"BROKER_SERVICES"},
		},
		{
			path:  "BROKER_SERVICE_ACCOUNT_SECRETS/grammar",
			env:   map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_ADMIN"},
			nats:  false,
			names: []string{"BROKER_SERVICE_ACCOUNT_SECRETS"},
		},
		{
			path:  "BROKER_SERVICE_ACCOUNT_SECRETS/not-user-managed",
			env:   map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_ADMIN=someone@example.com"},
			nats:  false,
			names: []string{"BROKER_SERVICE_ACCOUNT_SECRETS"},
		},
		{
			path:  "BROKER_SERVICE_ACCOUNT_SECRETS/secret-twice",
			env:   map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com GCP_ADMIN=other-admin@example-project.iam.gserviceaccount.com"},
			nats:  false,
			names: []string{"BROKER_SERVICE_ACCOUNT_SECRETS"},
		},
		{
			path:  "BROKER_SERVICE_ACCOUNT_SECRETS/service-agent",
			env:   map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_ADMIN=service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com"},
			nats:  false,
			names: []string{"BROKER_SERVICE_ACCOUNT_SECRETS"},
		},
		{
			path:  "BROKER_SERVICE_LOGINS/account-form",
			env:   cluster(map[string]string{"BROKER_SERVICE_LOGINS": "worker=not-a-service-account"}),
			nats:  false,
			names: []string{"BROKER_SERVICE_LOGINS"},
		},
		{
			path:  "BROKER_SERVICE_LOGINS/account-twice",
			env:   cluster(map[string]string{"BROKER_SERVICE_LOGINS": "worker=system:serviceaccount:example-ns:worker other=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_SERVICE_LOGINS"},
		},
		{
			path:  "BROKER_SERVICE_LOGINS/default",
			env:   cluster(map[string]string{"BROKER_SERVICE_LOGINS": "worker=system:serviceaccount:example-ns:default"}),
			nats:  false,
			names: []string{"BROKER_SERVICE_LOGINS"},
		},
		{
			path:  "BROKER_SERVICE_LOGINS/grammar",
			env:   cluster(map[string]string{"BROKER_SERVICE_LOGINS": "Worker=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_SERVICE_LOGINS"},
		},
		{
			path:  "BROKER_SESSION_ACCOUNT_PAIRS/first-default",
			env:   cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:default=system:serviceaccount:example-ns:two"}),
			nats:  false,
			names: []string{"BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path:  "BROKER_SESSION_ACCOUNT_PAIRS/first-form",
			env:   cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "not-a-service-account=system:serviceaccount:example-ns:two"}),
			nats:  false,
			names: []string{"BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path:  "BROKER_SESSION_ACCOUNT_PAIRS/grammar",
			env:   cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one"}),
			nats:  false,
			names: []string{"BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path:  "BROKER_SESSION_ACCOUNT_PAIRS/pair-twice",
			env:   cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:two system:serviceaccount:example-ns:two=system:serviceaccount:example-ns:one"}),
			nats:  false,
			names: []string{"BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path:  "BROKER_SESSION_ACCOUNT_PAIRS/second-default",
			env:   cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:default"}),
			nats:  false,
			names: []string{"BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path:  "BROKER_SESSION_ACCOUNT_PAIRS/second-form",
			env:   cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one=not-a-service-account"}),
			nats:  false,
			names: []string{"BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path:  "BROKER_SESSION_ACCOUNT_PAIRS/self-pair",
			env:   cluster(map[string]string{"BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:one=system:serviceaccount:example-ns:one"}),
			nats:  false,
			names: []string{"BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path:  "BROKER_VM_EXCHANGE_ACCOUNTS/account-twice",
			env:   fleetListed(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": "example-fleet@example-project.iam.gserviceaccount.com=EXAMPLE=ada@example.com example-fleet@example-project.iam.gserviceaccount.com=OTHER=bob@example.com"}),
			nats:  false,
			names: []string{"BROKER_VM_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "BROKER_VM_EXCHANGE_ACCOUNTS/grammar",
			env:   fleetListed(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": "example-fleet@example-project.iam.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_VM_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "BROKER_VM_EXCHANGE_ACCOUNTS/unlisted",
			env:   fleetListed(map[string]string{"BROKER_VM_EXCHANGE_ACCOUNTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=EXAMPLE=ada@example.com"}),
			nats:  false,
			names: []string{"BROKER_VM_EXCHANGE_ACCOUNTS", "BROKER_VM_SERVICES"},
		},
		{
			path:  "BROKER_VM_EXCHANGE_JOB_ACCOUNTS/unlisted",
			env:   fleetListed(map[string]string{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=EXAMPLE"}),
			nats:  false,
			names: []string{"BROKER_VM_EXCHANGE_JOB_ACCOUNTS", "BROKER_VM_SERVICES"},
		},
		{
			path:  "BROKER_VM_INSTANCES/grammar",
			env:   fleetListed(map[string]string{"BROKER_VM_INSTANCES": "example-fleet@example-project.iam.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_VM_INSTANCES"},
		},
		{
			path:  "BROKER_VM_INSTANCES/unlisted",
			env:   fleetListed(map[string]string{"BROKER_VM_INSTANCES": "unlisted-fleet@example-project.iam.gserviceaccount.com=1234567890", "BROKER_VM_PROJECTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-project"}),
			nats:  false,
			names: []string{"BROKER_VM_PROJECTS", "BROKER_VM_SERVICES"},
		},
		{
			path:  "BROKER_VM_PROJECTS/account-form",
			env:   fleetListed(map[string]string{"BROKER_VM_PROJECTS": "someone@example.com=example-project", "BROKER_VM_INSTANCES": "someone@example.com=1234567890"}),
			nats:  false,
			names: []string{"BROKER_VM_PROJECTS"},
		},
		{
			path:  "BROKER_VM_PROJECTS/account-twice",
			env:   fleetListed(map[string]string{"BROKER_VM_PROJECTS": "example-fleet@example-project.iam.gserviceaccount.com=example-project example-fleet@example-project.iam.gserviceaccount.com=other-project", "BROKER_VM_INSTANCES": "example-fleet@example-project.iam.gserviceaccount.com=1234567890"}),
			nats:  false,
			names: []string{"BROKER_VM_PROJECTS"},
		},
		{
			path:  "BROKER_VM_PROJECTS/grammar",
			env:   fleetListed(map[string]string{"BROKER_VM_PROJECTS": "example-fleet@example-project.iam.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_VM_PROJECTS"},
		},
		{
			path:  "BROKER_VM_PROJECTS/unlisted",
			env:   fleetListed(map[string]string{"BROKER_VM_PROJECTS": "unlisted-fleet@example-project.iam.gserviceaccount.com=example-project", "BROKER_VM_INSTANCES": "unlisted-fleet@example-project.iam.gserviceaccount.com=1234567890"}),
			nats:  false,
			names: []string{"BROKER_VM_PROJECTS", "BROKER_VM_SERVICES"},
		},
		{
			path:  "BROKER_VM_SERVICES/default-project",
			env:   googleAudience(map[string]string{"BROKER_VM_SERVICES": "fleet=123456789-compute@developer.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_VM_SERVICES"},
		},
		{
			path:  "BROKER_VM_SERVICES/grammar",
			env:   googleAudience(map[string]string{"BROKER_VM_SERVICES": "Fleet=example-fleet@example-project.iam.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_VM_SERVICES"},
		},
		{
			path:  "BROKER_VM_SERVICES/not-user-managed",
			env:   googleAudience(map[string]string{"BROKER_VM_SERVICES": "fleet=someone@example.com"}),
			nats:  false,
			names: []string{"BROKER_VM_SERVICES"},
		},
		{
			path:  "BROKER_VM_SERVICES/service-agent",
			env:   googleAudience(map[string]string{"BROKER_VM_SERVICES": "fleet=service-123456789@gcp-sa-pubsub.iam.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_VM_SERVICES"},
		},
		{
			path:  "BROKER_VM_SERVICES/uppercase",
			env:   googleAudience(map[string]string{"BROKER_VM_SERVICES": "fleet=Example-Fleet@example-project.iam.gserviceaccount.com"}),
			nats:  false,
			names: []string{"BROKER_VM_SERVICES"},
		},
		{
			path:  "mapped/account-in-services",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_SERVICES": "builder=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_SERVICES"},
		},
		{
			path:  "mapped/api-caller",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_API_ACCOUNTS": "listener=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_API_ACCOUNTS"},
		},
		{
			path:  "mapped/exchange-no-person",
			env:   clusterExchange(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker=="}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "mapped/exchange-other-person",
			env:   clusterExchange(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_EXCHANGE_ACCOUNTS": "system:serviceaccount:example-ns:worker=EXAMPLE=bob@example.com"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_EXCHANGE_ACCOUNTS"},
		},
		{
			path:  "mapped/job-entry",
			env:   clusterExchange(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_EXCHANGE_JOB_ACCOUNTS": "system:serviceaccount:example-ns:worker=EXAMPLE"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_EXCHANGE_JOB_ACCOUNTS"},
		},
		{
			path:  "mapped/login-service-in-services",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_SERVICES": "person-ada=system:serviceaccount:example-ns:other"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_SERVICES", "BROKER_SERVICE_LOGINS"},
		},
		{
			path:  "mapped/login-service-in-vm-services",
			env:   cluster(fleetListed(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_VM_SERVICES": "person-ada=example-fleet@example-project.iam.gserviceaccount.com"})),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_VM_SERVICES", "BROKER_SERVICE_LOGINS", "BROKER_SERVICES"},
		},
		{
			path:  "mapped/nats-entry",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_NATS_SERVICES": "daemon/-/*=system:serviceaccount:example-ns:worker"}),
			nats:  true,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_NATS_SERVICES"},
		},
		{
			path:  "mapped/no-login",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_SERVICE_LOGINS"},
		},
		{
			path:  "mapped/read-entry",
			env:   clusterExchange(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_EXCHANGE_READ_ACCOUNTS": "system:serviceaccount:example-ns:worker=example-reader=read-session"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_EXCHANGE_READ_ACCOUNTS"},
		},
		{
			path:  "mapped/registrar",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_POD_REGISTRARS": "system:serviceaccount:example-ns:worker=system:serviceaccount:example-ns:pod"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_POD_REGISTRARS"},
		},
		{
			path:  "mapped/session-pair",
			env:   cluster(map[string]string{"BROKER_POD_OPERATORS": "ada@example.com=system:serviceaccount:example-ns:worker", "BROKER_SERVICE_LOGINS": "person-ada=system:serviceaccount:example-ns:worker", "BROKER_SESSION_ACCOUNT_PAIRS": "system:serviceaccount:example-ns:worker=system:serviceaccount:example-ns:other"}),
			nats:  false,
			names: []string{"BROKER_POD_OPERATORS", "BROKER_SESSION_ACCOUNT_PAIRS"},
		},
		{
			path: "BROKER_POD_REGISTRARS/oidc-account-no-entry",
			env: cluster(map[string]string{
				"BROKER_OIDC_ISSUERS": varOIDCIssuers, "BROKER_OIDC_ACCOUNTS": varOIDCAccount + "=" + varProject + "=" + varPerson,
				"BROKER_POD_REGISTRARS": varAccount + "=oidc:actors:team-z",
			}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS", "BROKER_OIDC_ACCOUNTS"},
		},
		{
			path: "BROKER_POD_REGISTRARS/oidc-issuer-not-listed",
			env: cluster(map[string]string{
				"BROKER_OIDC_ISSUERS": varOIDCIssuers, "BROKER_OIDC_ACCOUNTS": varOIDCAccount + "=" + varProject + "=" + varPerson,
				"BROKER_POD_REGISTRARS": varAccount + "=oidc:workers:team-a",
			}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS", "BROKER_OIDC_ISSUERS"},
		},
		{
			path: "BROKER_POD_REGISTRARS/oidc-account-of-no-form",
			env: cluster(map[string]string{
				"BROKER_OIDC_ISSUERS": varOIDCIssuers, "BROKER_OIDC_ACCOUNTS": varOIDCAccount + "=" + varProject + "=" + varPerson,
				"BROKER_POD_REGISTRARS": varAccount + "=oidc:actors",
			}),
			nats:  false,
			names: []string{"BROKER_POD_REGISTRARS"},
		},
	} {
		t.Run(c.path, func(t *testing.T) {
			env := c.env
			if c.nats {
				env = withNATS(t, env)
			}
			_, err := loadWith(t, env)
			requireRefusal(t, err, c.names...)
		})
	}
}

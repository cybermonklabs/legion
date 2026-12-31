package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const admissionBudgetInstallation int64 = 123

type admissionBudgetRoundTrip func(*http.Request) (*http.Response, error)

func (f admissionBudgetRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// admissionBudgetBroker serves POST /v1/linux/ordinary/installs as the configured broker does, to
// the configured installer's pod session. Its GitHub fixture confirms every admission in full and
// answers GET /rate_limit with 9,000 calls left. It counts GitHub's requests by kind: "token" for an
// installation token request, "rate" for the rate reading, and "read" for a read of the
// repository, the one kind that spends the installation's allowance.
type admissionBudgetBroker struct {
	st    *store.Store
	admit func(t *testing.T, run int) (status int, code string)
	mu    sync.Mutex
	calls map[string]int
}

// take returns the GitHub requests by kind since the last take.
func (b *admissionBudgetBroker) take() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.calls
	b.calls = map[string]int{}
	return calls
}

// budget reads the installation's durable budget row: the allowance left, the reads that spent it
// without the writer's forward limit, the writer's forwards, and the leases outstanding.
func (b *admissionBudgetBroker) budget(t *testing.T) (remaining, reads, forwards, leases int) {
	t.Helper()
	if err := b.st.Pool.QueryRow(t.Context(), `select remaining, roster_reads, forwards,
		(select count(*) from ordinary_grade_budget_leases where installation_id = $1)
		from ordinary_grade_budgets where installation_id = $1`, admissionBudgetInstallation).Scan(&remaining, &reads, &forwards, &leases); err != nil {
		t.Errorf("read the durable budget: %v", err)
	}
	return remaining, reads, forwards, leases
}

func newAdmissionBudgetBroker(t *testing.T) *admissionBudgetBroker {
	t.Helper()
	const (
		installs     = "/v1/linux/ordinary/installs"
		issuer       = "https://issuer.example.invalid"
		service      = "example-writer"
		account      = "system:serviceaccount:example:writer"
		installer    = "system:serviceaccount:example:installer"
		operator     = "operator@example.com"
		work         = "example/grader/.github/workflows/grade.yml"
		tag          = "refs/tags/reviewed"
		secretPrefix = "example/agent-secrets/"
		appSecret    = "EXAMPLE_ORDINARY_APP"
		appSlug      = "example-ordinary-app"
	)
	st := storetest.Open(t)
	b := &admissionBudgetBroker{st: st, calls: map[string]int{}}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	zero, before, after, caller := strings.Repeat("0", 40), strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	pushedAt := now.Add(-time.Minute).Format(time.RFC3339)
	path := filepath.Join(t.TempDir(), "ordinary-grade.json")
	deployment := fmt.Sprintf(`{
		"writer": {"service": %q, "issuer": %q, "subject": %q},
		"github_installation_id": %d,
		"github_owner": "example",
		"github_app_secret": %q,
		"protected_workflow": %q,
		"protected_workflow_ref": %q,
		"publication_bucket": "example-copies",
		"shared_layout_repository": "example/shared-grades",
		"installers": [{"operator": %q}]
	}`, service, issuer, account, admissionBudgetInstallation, appSecret, work, tag, operator)
	if err := os.WriteFile(path, []byte(deployment), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"BROKER_DATABASE_URL":               st.Pool.Config().ConnString(),
		"BROKER_PUBLIC_URL":                 "https://broker.example.invalid",
		"BROKER_MACHINE_LOGIN_URL":          "https://dispatch.example.invalid/credentials/machine",
		"BROKER_SECRETS_STORE":              "memory",
		"BROKER_SECRETS_PREFIX":             secretPrefix,
		"BROKER_MEMORY_SECRETS_FILE":        emptyMemoryFile(t),
		"BROKER_SIGNIN":                     "off",
		"BROKER_K8S_OIDC_ISSUER":            issuer,
		"BROKER_K8S_OIDC_AUDIENCE":          "example-broker",
		"BROKER_SERVICES":                   service + "=" + account,
		"BROKER_ORDINARY_GRADE_CONFIG_FILE": path,
	}
	cfg, err := config.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatal(err)
	}
	transport := admissionBudgetRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected provider %s://%s", r.URL.Scheme, r.URL.Host)
		}
		status, header, kind := http.StatusOK, make(http.Header), "read"
		var answer any
		switch r.Method + " " + r.URL.Path {
		case fmt.Sprintf("POST /app/installations/%d/access_tokens", admissionBudgetInstallation):
			kind = "token"
			var scope struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&scope); err != nil || len(scope.RepositoryIDs) != 1 || scope.RepositoryIDs[0] != 42 {
				return nil, fmt.Errorf("unscoped GitHub installation token request")
			}
			status = http.StatusCreated
			answer = map[string]any{"token": "fixture-app-token", "expires_at": now.Add(time.Hour),
				"repository_selection": "selected", "permissions": scope.Permissions,
				"repositories": []any{map[string]any{"id": 42, "full_name": "example/grades"}}}
		case "GET /rate_limit":
			kind = "rate"
			observed := time.Now().UTC()
			header.Set("Date", observed.Format(http.TimeFormat))
			answer = map[string]any{"resources": map[string]any{"core": map[string]any{
				"limit": 15000, "remaining": 9000, "reset": observed.Add(30 * time.Minute).Unix()}}}
		case "GET /repos/example/grades/activity":
			ref := r.URL.Query().Get("ref")
			var run int64
			if _, err := fmt.Sscanf(ref, "refs/heads/run-%d", &run); err != nil {
				return nil, fmt.Errorf("activity read for an unexpected ref %q", ref)
			}
			answer = []any{map[string]any{"id": 1000 + run, "ref": ref, "before": zero, "after": after,
				"activity_type": "branch_creation", "timestamp": pushedAt}}
		case "GET /repos/example/grades/contents/.github/workflows/caller.yml":
			answer = map[string]any{"type": "file", "path": ".github/workflows/caller.yml", "sha": caller}
		case "GET /repos/example/grades/actions/workflows/caller.yml":
			answer = map[string]any{"id": 11, "path": ".github/workflows/caller.yml"}
		default:
			return nil, fmt.Errorf("unexpected GitHub provider request %s %s", r.Method, r.URL.RequestURI())
		}
		b.mu.Lock()
		b.calls[kind]++
		b.mu.Unlock()
		body, err := json.Marshal(answer)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(string(body))), ContentLength: int64(len(body))}, nil
	})
	appStore := memory.New(memory.Secret{Name: secretPrefix + appSlug, Tags: map[string]string{policy.TagType: policy.TypeGitHubApp},
		Value: policytest.TypeValue(policy.TypeGitHubApp)})
	grades := newOrdinaryGradeService(cfg.OrdinaryGrades, st, appStore, cfg.Secrets.Prefix(), secrets.GitHubApp{}, &http.Client{Transport: transport})
	if grades == nil || grades.Installer == nil {
		t.Fatal("deployment file did not configure the ordinary grade service")
	}
	enroller := &enroll.Service{Store: st}
	mux := http.NewServeMux()
	broker := httptest.NewServer(mux)
	t.Cleanup(broker.Close)
	api.Register(mux, api.Deps{PublicURL: broker.URL, OrdinaryGrades: grades,
		Proof: &proof.Verifier{Skew: time.Minute, Lookup: enroller.Lookup, Replay: enroller.Replay},
		// BROKER_POD_OPERATORS maps the installer's account to the installer, so its pod acts for
		// the installer while its enrollment records them.
		Machine: &requests.Machine{ServicesByAccount: map[string]string{account: service},
			Persons: &enroll.Service{PodOperators: map[string]string{installer: operator}}},
	})
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var launcher, enrollment string
	if err := st.Pool.QueryRow(ctx, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(),$1,'person-operator','installer-pod',$2,'{}',now() + interval '1 hour') returning id::text`, operator, thumbprint).Scan(&launcher); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer, operator)
		values (gen_random_uuid(),'pod','installer-pod',$1,$2,now() + interval '1 hour',$3,$4,$5) returning id::text`, thumbprint, launcher, installer, issuer, operator).Scan(&enrollment); err != nil {
		t.Fatal(err)
	}
	installerPod := podclient.Pod{RuntimeID: "installer-pod", Key: key, EnrollmentID: enrollment}
	b.admit = func(t *testing.T, run int) (int, string) {
		t.Helper()
		req := ordinarygrade.InstallRequest{
			Mode: ordinarygrade.InstallDedicatedLaunch,
			InstallIdentity: ordinarygrade.InstallIdentity{ExperimentID: "sample", MLflowExperimentID: 18,
				RunUUID: fmt.Sprintf("%032x", run), Repository: "example/grades", RepositoryID: 42,
				Ref: fmt.Sprintf("refs/heads/run-%d", run), Start: before},
			InstallPins: ordinarygrade.InstallPins{Release: "v1", ReleaseWrapper: before, ReleaseCommit: after,
				GradingImage: "example.invalid/grader@sha256:" + strings.Repeat("d", 64), WorkflowSHA: before,
				CallerPath: ".github/workflows/caller.yml", CallerBlob: caller},
			Push:           ordinarygrade.InstallPush{Before: zero, After: after, EventID: int64(1000 + run), Timestamp: pushedAt},
			MakerRunID:     int64(100 + run),
			MakerRequestID: fmt.Sprintf("01234567-89ab-4cde-8fab-%012x", run),
		}
		pods := podclient.Pods{T: t, Base: broker.URL, Context: t.Context(), HTTP: broker.Client()}
		status, raw := pods.Signed(installerPod, http.MethodPost, installs, req)
		var decoded struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(raw, &decoded)
		return status, decoded.Code
	}
	return b
}

// An admission's GitHub reads take leases of the durable budget. With no rate window yet, the
// admission first reads GitHub's rate, with an installation token and GET /rate_limit, which spend
// none of the installation's allowance, and opens the window. Its three reads (the activity, the
// caller file and the workflow) then each spend one call of the allowance, as a roster read does,
// and none of the writer's hourly forwards, and each lease is settled.
func TestOrdinaryGradeAdmissionSpendsTheDurableBudget(t *testing.T) {
	t.Parallel()
	b := newAdmissionBudgetBroker(t)
	if status, code := b.admit(t, 1); status != http.StatusOK {
		t.Fatalf("admission = %d %q, want 200", status, code)
	}
	if got, want := b.take(), map[string]int{"token": 3, "rate": 1, "read": 3}; !maps.Equal(got, want) {
		t.Errorf("GitHub requests of the admission = %v, want %v", got, want)
	}
	remaining, writerRemaining, err := b.st.ReadOrdinaryGradeBudget(t.Context(), admissionBudgetInstallation)
	if err != nil || remaining != 8997 || writerRemaining != 2000 {
		t.Errorf("budget after the admission: remaining, writer remaining = %d, %d, %v; want 8997, 2000, nil", remaining, writerRemaining, err)
	}
	if remaining, reads, forwards, leases := b.budget(t); remaining != 8997 || reads != 3 || forwards != 0 || leases != 0 {
		t.Errorf("budget row after the admission: remaining %d, reads %d, forwards %d, leases %d; want 8997, 3, 0, 0", remaining, reads, forwards, leases)
	}
}

// An admission that the durable budget refuses reads nothing of the repository from GitHub and
// answers 503 install_unverified, which the installer retries, never a 403 refusal, and stores
// nothing. Here the window holds 5,000 calls, the reserve floor, so the first read's lease is
// refused after the installation token request, which spends none of the allowance.
func TestOrdinaryGradeAdmissionRefusedByTheBudgetReadsNothing(t *testing.T) {
	t.Parallel()
	b := newAdmissionBudgetBroker(t)
	var now time.Time
	if err := b.st.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	if err := b.st.SeedOrdinaryGradeBudget(t.Context(), store.OrdinaryGradeRateReading{InstallationID: admissionBudgetInstallation,
		Remaining: 5000, ObservedAt: now, ResetAt: now.Add(30 * time.Minute).Truncate(time.Second)}); err != nil {
		t.Fatalf("seed a rate window at the reserve floor: %v", err)
	}
	if status, code := b.admit(t, 1); status != http.StatusServiceUnavailable || code != "install_unverified" {
		t.Errorf("admission refused by the budget = %d %q, want 503 \"install_unverified\"", status, code)
	}
	if got, want := b.take(), map[string]int{"token": 1}; !maps.Equal(got, want) {
		t.Errorf("GitHub requests of the admission refused by the budget = %v, want %v", got, want)
	}
	var stored int
	if err := b.st.Pool.QueryRow(t.Context(), `select count(*) from ordinary_grade_installs`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("stored admissions = %d, %v; want 0", stored, err)
	}
	if remaining, reads, forwards, leases := b.budget(t); remaining != 5000 || reads != 0 || forwards != 0 || leases != 0 {
		t.Errorf("budget row after the refused admission: remaining %d, reads %d, forwards %d, leases %d; want 5000, 0, 0, 0", remaining, reads, forwards, leases)
	}
}

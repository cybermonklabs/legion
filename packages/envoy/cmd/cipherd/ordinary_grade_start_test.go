package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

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
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

type ordinaryGradeRoundTrip func(*http.Request) (*http.Response, error)

func (f ordinaryGradeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOrdinaryGradeConfiguredObservation(t *testing.T) {
	const (
		installs     = "/v1/linux/ordinary/installs"
		issuer       = "https://issuer.example.invalid"
		service      = "example-writer"
		account      = "system:serviceaccount:example:writer"
		installer    = "system:serviceaccount:example:installer"
		run          = "0123456789abcdef0123456789abcdef"
		makerRequest = "01234567-89ab-4cde-8fab-0123456789ab"
		work         = "example/grader/.github/workflows/grade.yml"
		tag          = "refs/tags/reviewed"
		controller   = "example-controller"
		secretPrefix = "example/agent-secrets/"
		appSecret    = "example-ordinary-app"
		googleToken  = "fixture-google-token"
	)
	st := storetest.Open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	before, after := strings.Repeat("a", 40), strings.Repeat("b", 40)
	caller := strings.Repeat("c", 40)
	install := ordinarygrade.InstallRequest{
		Mode: ordinarygrade.InstallDedicatedLaunch, MakerRunID: 102, MakerRequestID: makerRequest,
		InstallIdentity: ordinarygrade.InstallIdentity{ExperimentID: "sample", MLflowExperimentID: 18,
			RunUUID: run, Repository: "example/grades", RepositoryID: 42, Ref: "refs/heads/sample", Start: before},
		InstallPins: ordinarygrade.InstallPins{Release: "v1", ReleaseWrapper: before, ReleaseCommit: after,
			GradingImage: "example.invalid/grader@sha256:" + strings.Repeat("d", 64), WorkflowSHA: before,
			CallerPath: ".github/workflows/caller.yml", CallerBlob: caller},
		Push: ordinarygrade.InstallPush{Before: strings.Repeat("0", 40), After: after, EventID: 100, Timestamp: now.Add(-time.Minute).Format(time.RFC3339)},
	}
	actor := ordinarygrade.InstallActor{Kind: "pod", Issuer: issuer, Subject: installer, SessionID: "fixture-session"}
	var admission ordinarygrade.InstallAdmission
	path := filepath.Join(t.TempDir(), "ordinary-grade.json")
	deployment := fmt.Sprintf(`{
		"writer": {"service": %q, "issuer": %q, "subject": %q},
		"github_installation_id": 123,
		"github_owner": "example",
		"github_app_secret": %q,
		"protected_workflow": %q,
		"protected_workflow_ref": %q,
		"maker_repository_id": 100,
		"maker_workflow_id": 101,
		"evidence_bucket": "example-evidence",
		"clearance_bucket": "example-clearance",
		"clearance_issuers": [%q],
		"download_hosts": ["fixture.actions.githubusercontent.com"]
	}`, service, issuer, account, appSecret, work, tag, controller)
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
	var excluded, expiredScope, crossedToken atomic.Bool
	var disclosePending, futurePending, checkedEmpty atomic.Bool
	expectedPending := ordinarygrade.PendingGrade{RunID: 302, JobID: 932, ProducerAttempt: 3,
		Push: after, CompletedAt: now.Add(-2 * time.Second)}
	encodeKey := base64.RawURLEncoding.EncodeToString
	callerKey := fmt.Sprintf("/storage/v1/b/example-evidence/o/callers/v1/42/cmVmcy9oZWFkcy9zYW1wbGU/%s/%s.json",
		after, encodeKey([]byte(".github/workflows/caller.yml")))
	transport := ordinaryGradeRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" {
			return nil, fmt.Errorf("unexpected provider scheme %s", r.URL.Scheme)
		}
		status, header := http.StatusOK, make(http.Header)
		var answer any
		switch r.URL.Host {
		case "api.github.com":
			switch r.Method + " " + r.URL.RequestURI() {
			case "POST /app/installations/123/access_tokens":
				var scope struct {
					RepositoryIDs []int64           `json:"repository_ids"`
					Permissions   map[string]string `json:"permissions"`
				}
				if err := json.NewDecoder(r.Body).Decode(&scope); err != nil || len(scope.RepositoryIDs) != 1 || scope.RepositoryIDs[0] != 42 ||
					len(scope.Permissions) != 3 || scope.Permissions["actions"] != "read" || scope.Permissions["contents"] != "read" || scope.Permissions["metadata"] != "read" ||
					!strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
					return nil, fmt.Errorf("unscoped GitHub installation token request")
				}
				status = http.StatusCreated
				repository := 42
				if crossedToken.Load() {
					repository++
				}
				answer = map[string]any{"token": "fixture-app-token", "expires_at": now.Add(time.Hour),
					"repository_selection": "selected", "permissions": scope.Permissions,
					"repositories": []any{map[string]any{"id": repository, "full_name": "example/grades"}}}
			case "DELETE /installation/token":
				if !crossedToken.Load() || r.Header.Get("Authorization") != "Bearer fixture-app-token" {
					return nil, fmt.Errorf("unexpected revocation credential")
				}
				status = http.StatusNoContent
			case "GET /rate_limit":
				if r.Header.Get("Authorization") != "Bearer fixture-app-token" {
					return nil, fmt.Errorf("quota GET did not carry the scoped installation token")
				}
				seen := time.Now().UTC().Truncate(time.Second)
				header.Set("Date", seen.Format(http.TimeFormat))
				answer = map[string]any{"resources": map[string]any{"core": map[string]any{
					"limit": 15000, "remaining": 6000, "reset": seen.Add(30 * time.Minute).Unix(),
				}}}
			default:
				return nil, fmt.Errorf("unexpected GitHub provider request %s %s", r.Method, r.URL.RequestURI())
			}
		case "storage.googleapis.com":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+googleToken || !strings.Contains(r.URL.EscapedPath(), "%2F") {
				return nil, fmt.Errorf("storage request is not an authenticated exact-object GET")
			}
			switch r.URL.Path {
			case "/storage/v1/b/example-evidence/o/scopes/v1/" + run + ".json":
				expires := now.Add(5 * time.Minute)
				if expiredScope.Load() {
					expires = now.Add(-time.Second)
				}
				answer = map[string]any{"identity": install.InstallIdentity, "producers": []ordinarygrade.InstallActor{actor},
					"expires_at": expires, "excluded": excluded.Load()}
			case "/storage/v1/b/example-evidence/o/maker-runs/v1/100/101/102.json":
				answer = ordinarygrade.InstallMakerRun{
					RunID: 102, RepositoryID: 100, WorkflowID: 101, Attempt: 1, RequestID: makerRequest, Operation: "make",
					Event: "workflow_dispatch", Ref: "refs/heads/main", Status: "completed", Conclusion: "success",
					TargetRepository: "example/grades", TargetRepositoryID: 42, DeployKeyID: 87, FinishedAt: now.Add(-2 * time.Minute),
				}
			case "/storage/v1/b/example-evidence/o/launches/v1/" + makerRequest + ".json":
				answer = map[string]any{"expires_at": now.Add(5 * time.Minute), "record": ordinarygrade.InstallLaunch{
					MakerRequestID: makerRequest, Identity: install.InstallIdentity, Pins: install.InstallPins, Actor: actor, After: after, Held: true,
				}}
			case "/storage/v1/b/example-evidence/o/events/v1/42/100.json":
				answer = ordinarygrade.InstallEvent{InstallationID: 123, RepositoryID: 42, Repository: "example/grades",
					Ref: "refs/heads/sample", Push: install.Push, Type: "branch_creation", DeployKeyID: 87}
			case callerKey:
				answer = ordinarygrade.InstallCaller{RepositoryID: 42, WorkflowID: 11, Repository: "example/grades",
					Ref: "refs/heads/sample", Revision: after, ExperimentID: "sample", Start: before, Pins: install.InstallPins,
					ProtectedWorkflow: work, ProtectedWorkflowRef: tag}
			case "/storage/v1/b/example-evidence/o/observations/v1/" + admission.AdmissionID + ".json":
				observation := map[string]any{"admission_id": admission.AdmissionID, "install": admission.Install, "cutoff": now.Add(-time.Second),
					"inventory": []byte("p1\n"), "caller_blobs": map[string]string{after: caller}}
				if disclosePending.Load() {
					pending := expectedPending
					if futurePending.Load() {
						pending.CompletedAt = now.Add(time.Second)
					}
					observation["pending_grade"] = pending
				}
				if checkedEmpty.Load() {
					observation["pending_grade_checked"] = true
				}
				answer = observation
			default:
				return nil, fmt.Errorf("unexpected storage provider object %q", r.URL.Path)
			}
			if r.URL.Query().Get("alt") != "media" {
				return nil, fmt.Errorf("expected the exact object's media")
			}
		default:
			return nil, fmt.Errorf("unexpected provider host %q", r.URL.Host)
		}
		body, err := json.Marshal(answer)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})
	httpClient := &http.Client{Transport: transport}
	appStore := memory.New(memory.Secret{Name: secretPrefix + appSecret, Tags: map[string]string{policy.TagType: policy.TypeGitHubApp},
		Value: policytest.TypeValue(policy.TypeGitHubApp)})
	grades := newOrdinaryGradeService(cfg.OrdinaryGrades, st, appStore, cfg.Secrets.Prefix(), secrets.GitHubApp{},
		oauth2.StaticTokenSource(&oauth2.Token{AccessToken: googleToken}), httpClient)
	if grades == nil || grades.Installer == nil {
		t.Fatal("deployment file did not configure the ordinary grade service")
	}
	changed := install
	changed.CallerBlob = strings.Repeat("e", 40)
	if _, err := grades.Installer.Admit(ctx, actor, changed); err == nil {
		t.Fatal("admitted caller blob that disagreed with the independent launch evidence")
	}
	admission, err = grades.Installer.Admit(ctx, actor, install)
	if err != nil || admission.Install.WorkflowID != 11 || admission.EventType != "branch_creation" {
		t.Fatalf("independently evidenced dedicated install = %+v, %v", admission, err)
	}
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var launcher, enrollment string
	if err := st.Pool.QueryRow(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(),$1,'fixture',$2,'{}',now() + interval '1 hour') returning id::text`, service, thumbprint).Scan(&launcher); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer)
		values (gen_random_uuid(),'pod','fixture',$1,$2,now() + interval '1 hour',$3,$4) returning id::text`, thumbprint, launcher, account, issuer).Scan(&enrollment); err != nil {
		t.Fatal(err)
	}
	enroller := &enroll.Service{Store: st}
	mux := http.NewServeMux()
	broker := httptest.NewServer(mux)
	defer broker.Close()
	api.Register(mux, api.Deps{PublicURL: broker.URL, OrdinaryGrades: grades,
		Proof:   &proof.Verifier{Skew: time.Minute, Lookup: enroller.Lookup, Replay: enroller.Replay},
		Machine: &requests.Machine{ServicesByAccount: map[string]string{account: service}},
	})
	pods := podclient.Pods{T: t, Base: broker.URL, Context: ctx, HTTP: broker.Client()}
	writer := podclient.Pod{RuntimeID: "fixture", Key: key, EnrollmentID: enrollment}
	crossedToken.Store(true)
	if status, body := pods.Signed(writer, http.MethodGet, installs, nil); status != http.StatusServiceUnavailable {
		t.Fatalf("roster with a token for a different numeric repository = %d %s", status, body)
	}
	crossedToken.Store(false)
	disclosePending.Store(true)
	status, body := pods.Signed(writer, http.MethodGet, installs, nil)
	var roster api.OrdinaryGradeRoster
	if err := json.Unmarshal(body, &roster); status != http.StatusOK || err != nil || len(roster.Rows) != 1 ||
		roster.Rows[0].AdmissionID != admission.AdmissionID || roster.Rows[0].ReadID == "" ||
		string(roster.Rows[0].Inventory.Bytes) != "p1\n" || roster.Remaining != 6000 || roster.WriterRemaining != 2000 ||
		roster.PendingEvidenceUnavailable || roster.Rows[0].PendingGrade == nil || *roster.Rows[0].PendingGrade != expectedPending {
		t.Fatalf("configured roster = %d %s (%v)", status, body, err)
	}
	var count int
	if err := st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_observations where observation_id = $1 and admission_id = $2`,
		roster.Rows[0].ReadID, admission.AdmissionID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("persisted observation count = %d, %v", count, err)
	}
	futurePending.Store(true)
	if status, body := pods.Signed(writer, http.MethodGet, installs, nil); status != http.StatusServiceUnavailable {
		t.Fatalf("completion after the authenticated observation cutoff = %d %s", status, body)
	}
	futurePending.Store(false)
	disclosePending.Store(false)
	for _, checked := range []bool{false, true} {
		checkedEmpty.Store(checked)
		status, body := pods.Signed(writer, http.MethodGet, installs, nil)
		var roster api.OrdinaryGradeRoster
		if err := json.Unmarshal(body, &roster); err != nil || status != http.StatusOK || len(roster.Rows) != 1 ||
			roster.Rows[0].PendingGrade != nil || roster.PendingEvidenceUnavailable == checked {
			t.Fatalf("pending coverage with checked=%v = %d %s (%v)", checked, status, body, err)
		}
	}
	expiredScope.Store(true)
	stale, err := grades.Reads.Installs(ctx)
	if err != nil || !stale.PendingEvidenceUnavailable || len(stale.Rows) != 0 {
		t.Fatalf("expired scope = %+v, %v", stale, err)
	}
	excluded.Store(true)
	retired, err := grades.Reads.Installs(ctx)
	if err != nil || retired.PendingEvidenceUnavailable || len(retired.Rows) != 0 {
		t.Fatalf("excluded expired scope = %+v, %v", retired, err)
	}
	status, body = pods.Signed(writer, http.MethodGet, installs, nil)
	if code, _ := brokerRefusal(body); status != http.StatusServiceUnavailable || code != "population_unknown" {
		t.Fatalf("roster after scope exclusion = %d %s, want 503 population_unknown", status, body)
	}
}

func TestOrdinaryGradeClearancePinsAuthenticatedVersion(t *testing.T) {
	const (
		bucket = "example-clearance"
		key    = "clearance/v1/0123456789abcdef0123456789abcdef/reviewed.json"
		issuer = "example-clearance-controller"
	)
	var replaced bool
	bodyIssuer := issuer
	transport := ordinaryGradeRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Host != "storage.googleapis.com" ||
			r.URL.Path != "/storage/v1/b/"+bucket+"/o/"+key || r.Header.Get("Authorization") != "Bearer storage-fixture" {
			return nil, errors.New("unexpected clearance request")
		}
		status := http.StatusOK
		var payload string
		switch r.URL.RawQuery {
		case "fields=bucket,name,generation,metageneration,metadata":
			payload = fmt.Sprintf(`{"bucket":%q,"name":%q,"generation":"17","metageneration":"2","metadata":{"issuer":%q}}`, bucket, key, issuer)
		case "alt=media&ifGenerationMatch=17&ifMetagenerationMatch=2":
			if replaced {
				status = http.StatusPreconditionFailed
			}
			payload = fmt.Sprintf(`{"Issuer":%q}`, bodyIssuer)
		default:
			return nil, errors.New("unconditional clearance read")
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(payload))}, nil
	})
	sources := ordinaryGradeSources{
		settings: &config.OrdinaryGrades{ClearanceBucket: bucket, ClearanceIssuers: []string{issuer}},
		storage: ordinaryGradeStorage{adc: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "storage-fixture"}),
			http: &http.Client{Transport: transport}},
	}
	bodyIssuer = "wrong-clearance-controller"
	if _, _, err := sources.ReadInstallClearance(t.Context(), key); !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		t.Fatalf("clearance with a body issuer different from the object metadata = %v", err)
	}
	bodyIssuer, replaced = issuer, true
	if _, _, err := sources.ReadInstallClearance(t.Context(), key); !errors.Is(err, ordinarygrade.ErrInstallUnverified) {
		t.Fatalf("clearance replaced between metadata and media reads = %v", err)
	}
	replaced = false
	clearance, generation, err := sources.ReadInstallClearance(t.Context(), key)
	if err != nil || clearance.Issuer != issuer || generation != 17 {
		t.Fatalf("verified clearance = %+v, generation %d, %v", clearance, generation, err)
	}
}

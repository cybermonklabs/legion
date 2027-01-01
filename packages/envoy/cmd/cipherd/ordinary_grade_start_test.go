package main

import (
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest/podclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

type ordinaryGradeRoundTrip func(*http.Request) (*http.Response, error)

func (f ordinaryGradeRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The configured broker admits an installation from GitHub facts read through its own App, reads
// the roster's tip under the budget, takes the pending grade from its own producer records and
// the publication bucket from its configuration, ignores stored admissions of sessions that did
// not act for a configured installer, and drops a retired admission. Every name and address here
// is invented.
func TestOrdinaryGradeConfiguredObservation(t *testing.T) {
	t.Parallel()
	const (
		installs     = "/v1/linux/ordinary/installs"
		issuer       = "https://issuer.example.invalid"
		service      = "example-writer"
		account      = "system:serviceaccount:example:writer"
		installer    = "system:serviceaccount:example:installer"
		operator     = "operator@example.com"
		run          = "0123456789abcdef0123456789abcdef"
		makerRequest = "01234567-89ab-4cde-8fab-0123456789ab"
		work         = "example/grader/.github/workflows/grade.yml"
		tag          = "refs/tags/reviewed"
		secretPrefix = "example/agent-secrets/"
		appSecret    = "EXAMPLE_ORDINARY_APP"
		appSlug      = "example-ordinary-app"
		cursor       = "fixture-cursor"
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
	actor := ordinarygrade.InstallActor{Kind: "pod", Issuer: issuer, Subject: installer, SessionID: "fixture-session", Operator: operator}
	path := filepath.Join(t.TempDir(), "ordinary-grade.json")
	deployment := fmt.Sprintf(`{
		"writer": {"service": %q, "issuer": %q, "subject": %q},
		"github_installation_id": 123,
		"github_owner": "example",
		"github_app_secret": %q,
		"protected_workflow": %q,
		"protected_workflow_ref": %q,
		"publication_bucket": "example-copies",
		"shared_layout_repository": "example/shared-grades",
		"installers": [{"operator": %q}]
	}`, service, issuer, account, appSecret, work, tag, operator)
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
	var crossedToken atomic.Bool
	var githubReads atomic.Int64
	// mintStatus, when set, is GitHub's status for the installation token request.
	var mintStatus atomic.Int64
	// rawAnswers, when it names a route ("GET /repos/..."), holds GitHub's 200 body for that route
	// in place of the fixture's answer.
	var rawAnswers atomic.Pointer[map[string]string]
	// notFound, when set, names the one route that GitHub answers 404.
	var notFound atomic.Pointer[string]
	activityRow := map[string]any{"id": 100, "ref": "refs/heads/sample", "before": install.Push.Before, "after": after,
		"activity_type": "branch_creation", "timestamp": install.Push.Timestamp}
	transport := ordinaryGradeRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected provider %s://%s", r.URL.Scheme, r.URL.Host)
		}
		status, header := http.StatusOK, make(http.Header)
		var answer any
		if r.Method == http.MethodGet && r.URL.Path != "/rate_limit" {
			githubReads.Add(1)
			if r.Header.Get("Authorization") != "Bearer fixture-app-token" {
				return nil, fmt.Errorf("GitHub read %s did not carry the scoped installation token", r.URL.RequestURI())
			}
		}
		// The fixture serves a second, public repository of the owner with the same facts. The
		// token is minted for repository 42, example/grades, so a request that names the public
		// one with ID 42 must be refused, though GitHub would answer its reads.
		route := strings.Replace(r.URL.Path, "/repos/example/public-grades/", "/repos/example/grades/", 1)
		if raws := rawAnswers.Load(); raws != nil {
			if raw, ok := (*raws)[r.Method+" "+route]; ok {
				return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(raw)), ContentLength: int64(len(raw))}, nil
			}
		}
		if missing := notFound.Load(); missing != nil && *missing == r.Method+" "+route {
			const body = `{"message":"Not Found"}`
			return &http.Response{StatusCode: http.StatusNotFound, Header: header, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
		}
		switch r.Method + " " + route {
		case "POST /app/installations/123/access_tokens":
			if refused := mintStatus.Load(); refused != 0 {
				status, answer = int(refused), map[string]any{"message": "fixture mint answer"}
				break
			}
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
			seen := time.Now().UTC().Truncate(time.Second)
			header.Set("Date", seen.Format(http.TimeFormat))
			answer = map[string]any{"resources": map[string]any{"core": map[string]any{
				"limit": 15000, "remaining": 6000, "reset": seen.Add(30 * time.Minute).Unix(),
			}}}
		case "GET /repos/example/grades/activity":
			query := r.URL.Query()
			if query.Get("ref") != "refs/heads/sample" || query.Get("per_page") != "100" {
				return nil, fmt.Errorf("activity read for another ref: %s", r.URL.RawQuery)
			}
			if query.Get("after") != cursor {
				header.Set("Link", `<https://api.github.com/repositories/42/activity?ref=refs%2Fheads%2Fsample&per_page=100&after=`+cursor+`>; rel="next"`)
				answer = []any{map[string]any{"id": 101, "ref": "refs/heads/sample", "before": after, "after": before,
					"activity_type": "push", "timestamp": now.Format(time.RFC3339)}}
				break
			}
			answer = []any{activityRow}
		case "GET /repos/example/grades/contents/.github/workflows/caller.yml":
			if r.URL.Query().Get("ref") != after {
				return nil, fmt.Errorf("caller read at another revision: %s", r.URL.RawQuery)
			}
			answer = map[string]any{"type": "file", "path": ".github/workflows/caller.yml", "sha": caller}
		case "GET /repos/example/grades/actions/workflows/caller.yml":
			answer = map[string]any{"id": 11, "path": ".github/workflows/caller.yml"}
		case "GET /repos/example/grades/git/ref/heads/sample":
			answer = map[string]any{"ref": "refs/heads/sample", "object": map[string]any{"type": "commit", "sha": after}}
		default:
			return nil, fmt.Errorf("unexpected GitHub provider request %s %s", r.Method, r.URL.RequestURI())
		}
		body, err := json.Marshal(answer)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(string(body))), ContentLength: int64(len(body))}, nil
	})
	httpClient := &http.Client{Transport: transport}
	appStore := memory.New(memory.Secret{Name: secretPrefix + appSlug, Tags: map[string]string{policy.TagType: policy.TypeGitHubApp},
		Value: policytest.TypeValue(policy.TypeGitHubApp)})
	grades := newOrdinaryGradeService(cfg.OrdinaryGrades, st, appStore, cfg.Secrets.Prefix(), secrets.GitHubApp{}, httpClient)
	if grades == nil || grades.Installer == nil {
		t.Fatal("deployment file did not configure the ordinary grade service")
	}
	// A request that GitHub's facts contradict is refused (403), not unknown (503).
	isRefusal := func(err error) bool {
		return errors.Is(err, ordinarygrade.ErrInstallUnverified) && !errors.Is(err, ordinarygrade.ErrForwardUnknown)
	}
	changed := install
	changed.CallerBlob = strings.Repeat("e", 40)
	if _, err := grades.Installer.Admit(ctx, actor, changed); !isRefusal(err) {
		t.Fatalf("admission of a caller blob that disagrees with the caller GitHub reports = %v; want install_unverified", err)
	}
	moved := install
	moved.Push.EventID = 102
	if _, err := grades.Installer.Admit(ctx, actor, moved); !isRefusal(err) {
		t.Fatalf("admission of an activity ID that GitHub does not report for the ref = %v; want install_unverified", err)
	}
	renamed := install
	renamed.Repository = "example/public-grades"
	if got, err := grades.Installer.Admit(ctx, actor, renamed); !isRefusal(err) {
		t.Fatalf("admission of repository %s for repository ID 42, which GitHub names example/grades = %+v, %v; want install_unverified", renamed.Repository, got, err)
	}
	// GitHub answers 422 to the token request when the repository ID is not in the installation:
	// a refusal, which a retry does not change. It answers 404 when the configured installation is
	// not one the App can see, a deployment fault: unknown, as any other failed mint is.
	for _, tc := range []struct {
		status    int
		want, not error
	}{
		{http.StatusUnprocessableEntity, ordinarygrade.ErrInstallUnverified, ordinarygrade.ErrForwardUnknown},
		{http.StatusNotFound, ordinarygrade.ErrForwardUnknown, ordinarygrade.ErrInstallUnverified},
		{http.StatusForbidden, ordinarygrade.ErrForwardUnknown, ordinarygrade.ErrInstallUnverified},
	} {
		mintStatus.Store(int64(tc.status))
		if _, err := grades.Installer.Admit(ctx, actor, install); !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
			t.Errorf("admission when the token request answers %d = %v; want %q and not %q", tc.status, err, tc.want, tc.not)
		}
	}
	mintStatus.Store(0)
	// An answer the broker cannot decode is unavailable evidence, which the installer retries.
	// Only a decoded GitHub fact that contradicts the request is a refusal: a directory or another
	// kind of entry at the caller path, or a workflow at another path.
	const (
		activityRoute = "GET /repos/example/grades/activity"
		contentsRoute = "GET /repos/example/grades/contents/.github/workflows/caller.yml"
		workflowRoute = "GET /repos/example/grades/actions/workflows/caller.yml"
	)
	for _, tc := range []struct {
		name, route, body string
		want, not         error
	}{
		{"undecodable activity", activityRoute, `[{"id":`, ordinarygrade.ErrForwardUnknown, ordinarygrade.ErrInstallUnverified},
		{"undecodable caller file", contentsRoute, `{"type":"file","path":`, ordinarygrade.ErrForwardUnknown, ordinarygrade.ErrInstallUnverified},
		{"undecodable workflow", workflowRoute, `<html>unicorn</html>`, ordinarygrade.ErrForwardUnknown, ordinarygrade.ErrInstallUnverified},
		{"a directory at the caller path", contentsRoute, `[{"type":"file","path":".github/workflows/caller.yml/inner.yml","sha":"` + caller + `"}]`,
			ordinarygrade.ErrInstallUnverified, ordinarygrade.ErrForwardUnknown},
		{"a symlink at the caller path", contentsRoute, `{"type":"symlink","path":".github/workflows/caller.yml","sha":"` + caller + `"}`,
			ordinarygrade.ErrInstallUnverified, ordinarygrade.ErrForwardUnknown},
		{"the workflow at another path", workflowRoute, `{"id":11,"path":".github/workflows/other.yml"}`,
			ordinarygrade.ErrInstallUnverified, ordinarygrade.ErrForwardUnknown},
	} {
		rawAnswers.Store(&map[string]string{tc.route: tc.body})
		if _, err := grades.Installer.Admit(ctx, actor, install); !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
			t.Errorf("admission when GitHub answers %s = %v; want %q and not %q", tc.name, err, tc.want, tc.not)
		}
	}
	rawAnswers.Store(nil)
	// GitHub's 404 for the activity or the caller file is a refusal. A 404 for the workflow comes
	// after the contents read found the caller file at the pushed commit, so GitHub has not yet
	// registered the workflow: unknown, which the installer retries.
	for _, tc := range []struct {
		route     string
		want, not error
	}{
		{activityRoute, ordinarygrade.ErrInstallUnverified, ordinarygrade.ErrForwardUnknown},
		{contentsRoute, ordinarygrade.ErrInstallUnverified, ordinarygrade.ErrForwardUnknown},
		{workflowRoute, ordinarygrade.ErrForwardUnknown, ordinarygrade.ErrInstallUnverified},
	} {
		notFound.Store(&tc.route)
		if _, err := grades.Installer.Admit(ctx, actor, install); !errors.Is(err, tc.want) || errors.Is(err, tc.not) {
			t.Errorf("admission when GitHub answers 404 to %s = %v; want %q and not %q", tc.route, err, tc.want, tc.not)
		}
	}
	notFound.Store(nil)
	admission, err := grades.Installer.Admit(ctx, actor, install)
	if err != nil || admission.Install.WorkflowID != 11 || admission.EventType != "branch_creation" {
		t.Fatalf("dedicated install from GitHub facts = %+v, %v", admission, err)
	}
	// Admissions stored for sessions that did not act for a configured installer are not read: a
	// pod that acted for another person, a pod of the installer's account that acted for no person,
	// and a machine's session, as an experiment pod's is, though it carries the installer pod's
	// account and issuer. The rosters below have the installer's row alone and read no tip for the
	// others.
	for i, other := range []ordinarygrade.InstallActor{
		{Kind: "pod", Issuer: issuer, Subject: "system:serviceaccount:example:another", SessionID: "another-session", Operator: "another@example.com"},
		{Kind: "pod", Issuer: issuer, Subject: installer, SessionID: "ownerless-session"},
		{Kind: "session", Issuer: issuer, Subject: installer, SessionID: "machine-session"},
	} {
		foreign := install
		foreign.RunUUID = fmt.Sprintf("%032x", i+1)
		foreign.Ref = fmt.Sprintf("refs/heads/foreign-%d", i+1)
		foreign.MakerRequestID = fmt.Sprintf("01234567-89ab-4cde-8fab-%012x", i+1)
		foreign.Push.EventID = int64(200 + i)
		if _, err := st.ClaimOrdinaryGradeInstall(ctx, ordinarygrade.InstallClaim{
			Install: ordinarygrade.AdmittedInstall{InstallRequest: foreign, WorkflowID: 11}, Actor: other,
			InstallationID: 123, ProtectedWorkflow: work, ProtectedWorkflowRef: tag, EventType: "branch_creation",
		}); err != nil {
			t.Fatalf("store the admission of %+v: %v", other, err)
		}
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
	// The admissions above opened the budget's rate window. Drop it, so that the roster reads the
	// rate itself, through the token for a different numeric repository.
	if _, err := st.Pool.Exec(ctx, `delete from ordinary_grade_budgets where installation_id = 123`); err != nil {
		t.Fatal(err)
	}
	crossedToken.Store(true)
	if status, body := pods.Signed(writer, http.MethodGet, installs, nil); status != http.StatusServiceUnavailable {
		t.Fatalf("roster with a token for a different numeric repository = %d %s", status, body)
	}
	crossedToken.Store(false)
	readsBefore := githubReads.Load()
	status, body := pods.Signed(writer, http.MethodGet, installs, nil)
	var roster api.OrdinaryGradeRoster
	if err := json.Unmarshal(body, &roster); status != http.StatusOK || err != nil || len(roster.Rows) != 1 ||
		roster.Rows[0].AdmissionID != admission.AdmissionID || roster.Rows[0].ReadID == "" || roster.Rows[0].PendingGrade != nil ||
		roster.Rows[0].PublicationBucket != "example-copies" || roster.Rows[0].PublicationLayout != "ordinary-v1" ||
		roster.Remaining != 5999 || roster.WriterRemaining != 2000 || roster.PendingEvidenceUnavailable ||
		githubReads.Load() != readsBefore+1 {
		t.Fatalf("configured roster = %d %s (%v), GitHub reads %d", status, body, err, githubReads.Load()-readsBefore)
	}
	pending := ordinarygrade.PendingGrade{RunID: 302, JobID: 932, ProducerAttempt: 3, Push: after, CompletedAt: now.Add(-2 * time.Second)}
	record := func(grade ordinarygrade.PendingGrade) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, `insert into ordinary_grade_producers (admission_id, run_id, job_id, producer_attempt, push, completed_at)
			values ($1, $2, $3, $4, $5, $6)`, admission.AdmissionID, grade.RunID, grade.JobID, grade.ProducerAttempt, grade.Push, grade.CompletedAt); err != nil {
			t.Fatal(err)
		}
	}
	record(pending)
	status, body = pods.Signed(writer, http.MethodGet, installs, nil)
	roster = api.OrdinaryGradeRoster{}
	if err := json.Unmarshal(body, &roster); status != http.StatusOK || err != nil || len(roster.Rows) != 1 ||
		roster.Rows[0].PendingGrade == nil || !roster.Rows[0].PendingGrade.SameJob(pending) || roster.PendingEvidenceUnavailable {
		t.Fatalf("roster with a recorded producer = %d %s (%v)", status, body, err)
	}
	future := pending
	future.JobID, future.CompletedAt = 933, time.Now().UTC().Add(time.Hour)
	record(future)
	status, body = pods.Signed(writer, http.MethodGet, installs, nil)
	roster = api.OrdinaryGradeRoster{}
	if err := json.Unmarshal(body, &roster); status != http.StatusOK || err != nil || len(roster.Rows) != 0 || !roster.PendingEvidenceUnavailable {
		t.Fatalf("producer completed after the roster's cutoff = %d %s (%v); want no row and the unavailable-evidence signal", status, body, err)
	}
	if status, body := pods.Signed(writer, http.MethodPost, installs+"/"+admission.AdmissionID+"/retire", nil); status != http.StatusNoContent {
		t.Fatalf("retire = %d %s", status, body)
	}
	status, body = pods.Signed(writer, http.MethodGet, installs, nil)
	roster = api.OrdinaryGradeRoster{}
	if err := json.Unmarshal(body, &roster); status != http.StatusOK || err != nil || len(roster.Rows) != 0 || roster.PendingEvidenceUnavailable {
		t.Fatalf("roster after retirement = %d %s (%v); want 200 with no row and no signal", status, body, err)
	}
}

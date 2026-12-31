package main

import (
	"encoding/json"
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

// POST /v1/linux/ordinary/installs answers over HTTP, through the configured broker's own GitHub
// adapter, from the configured installer's pod session and from other sessions: 400 for a
// malformed request, 403 for a refusal, and 503 for evidence the broker could not read. Only the
// configured installer admits: the writer, a pod session that the installers do not name, and a
// session that is not a pod session, as an experiment pod's is, are refused before any GitHub
// read, whatever GitHub would confirm. Only the writer retires a real admission. The GitHub
// fixture answers only the activity, caller file, workflow and token requests: any other read
// fails the request.
func TestOrdinaryGradeAdmissionStatusesOverHTTP(t *testing.T) {
	const (
		installs     = "/v1/linux/ordinary/installs"
		issuer       = "https://issuer.example.invalid"
		service      = "example-writer"
		account      = "system:serviceaccount:example:writer"
		installer    = "system:serviceaccount:example:installer"
		work         = "example/grader/.github/workflows/grade.yml"
		tag          = "refs/tags/reviewed"
		secretPrefix = "example/agent-secrets/"
		appSecret    = "EXAMPLE_ORDINARY_APP"
		appSlug      = "example-ordinary-app"
	)
	st := storetest.Open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	zero, before, after, caller := strings.Repeat("0", 40), strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	pushedAt := now.Add(-time.Minute).Format(time.RFC3339)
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
		"installers": [{"issuer": %q, "subject": %q}]
	}`, service, issuer, account, appSecret, work, tag, issuer, installer)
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
	// The activity GitHub reports for each ref. refs/heads/outage answers 502.
	activity := map[string]map[string]any{
		"refs/heads/launch":       {"id": 100, "activity_type": "branch_creation", "before": zero},
		"refs/heads/renamed":      {"id": 300, "activity_type": "branch_creation", "before": zero},
		"refs/heads/writer":       {"id": 400, "activity_type": "branch_creation", "before": zero},
		"refs/heads/outage":       {"id": 500, "activity_type": "branch_creation", "before": zero},
		"refs/heads/mint":         {"id": 600, "activity_type": "branch_creation", "before": zero},
		"refs/heads/unregistered": {"id": 800, "activity_type": "branch_creation", "before": zero},
		"refs/heads/stranger":     {"id": 900, "activity_type": "branch_creation", "before": zero},
		"refs/heads/machine":      {"id": 910, "activity_type": "branch_creation", "before": zero},
	}
	var providerCalls atomic.Int64
	// mintStatus, when set, is GitHub's status for the installation token request.
	var mintStatus atomic.Int64
	// workflowMissing makes GitHub answer 404 for the caller's workflow.
	var workflowMissing atomic.Bool
	transport := ordinaryGradeRoundTrip(func(r *http.Request) (*http.Response, error) {
		providerCalls.Add(1)
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected provider %s://%s", r.URL.Scheme, r.URL.Host)
		}
		status, header := http.StatusOK, make(http.Header)
		var answer any
		// GitHub would answer a public repository's reads with the same facts. The token names
		// repository 42 example/grades, so a request naming example/public-grades must be refused.
		route := strings.Replace(r.URL.Path, "/repos/example/public-grades/", "/repos/example/grades/", 1)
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
			if err := json.NewDecoder(r.Body).Decode(&scope); err != nil || len(scope.RepositoryIDs) != 1 || scope.RepositoryIDs[0] != 42 {
				return nil, fmt.Errorf("unscoped GitHub installation token request")
			}
			status = http.StatusCreated
			answer = map[string]any{"token": "fixture-app-token", "expires_at": now.Add(time.Hour),
				"repository_selection": "selected", "permissions": scope.Permissions,
				"repositories": []any{map[string]any{"id": 42, "full_name": "example/grades"}}}
		case "GET /repos/example/grades/activity":
			ref := r.URL.Query().Get("ref")
			row, ok := activity[ref]
			if !ok {
				return nil, fmt.Errorf("activity read for an unexpected ref %q", ref)
			}
			if ref == "refs/heads/outage" {
				status, answer = http.StatusBadGateway, map[string]any{"message": "fixture outage"}
				break
			}
			answer = []any{map[string]any{"id": row["id"], "ref": ref, "before": row["before"], "after": after,
				"activity_type": row["activity_type"], "timestamp": pushedAt}}
		case "GET /repos/example/grades/contents/.github/workflows/caller.yml":
			if r.URL.Query().Get("ref") != after {
				return nil, fmt.Errorf("caller read at another revision: %s", r.URL.RawQuery)
			}
			answer = map[string]any{"type": "file", "path": ".github/workflows/caller.yml", "sha": caller}
		case "GET /repos/example/grades/actions/workflows/caller.yml":
			if workflowMissing.Load() {
				status, answer = http.StatusNotFound, map[string]any{"message": "Not Found"}
				break
			}
			answer = map[string]any{"id": 11, "path": ".github/workflows/caller.yml"}
		default:
			return nil, fmt.Errorf("unexpected GitHub provider request %s %s", r.Method, r.URL.RequestURI())
		}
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
	defer broker.Close()
	api.Register(mux, api.Deps{PublicURL: broker.URL, OrdinaryGrades: grades,
		Proof:   &proof.Verifier{Skew: time.Minute, Lookup: enroller.Lookup, Replay: enroller.Replay},
		Machine: &requests.Machine{ServicesByAccount: map[string]string{account: service}},
	})
	enroll := func(kind, runtime, launcherService, subject string) podclient.Pod {
		t.Helper()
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
			values (gen_random_uuid(),$1,$2,$3,'{}',now() + interval '1 hour') returning id::text`, launcherService, runtime, thumbprint).Scan(&launcher); err != nil {
			t.Fatal(err)
		}
		if err := st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer)
			values (gen_random_uuid(),$1,$2,$3,$4,now() + interval '1 hour',$5,$6) returning id::text`, kind, runtime, thumbprint, launcher, subject, issuer).Scan(&enrollment); err != nil {
			t.Fatal(err)
		}
		return podclient.Pod{RuntimeID: runtime, Key: key, EnrollmentID: enrollment}
	}
	pods := podclient.Pods{T: t, Base: broker.URL, Context: ctx, HTTP: broker.Client()}
	writer := enroll("pod", "writer-pod", service, account)
	installerPod := enroll("pod", "installer-pod", "example-installer", installer)
	// A pod session of a service account that the installers do not name.
	strangerPod := enroll("pod", "stranger-pod", "example-stranger", "system:serviceaccount:example:stranger")
	// A session that is not a pod session, as an experiment pod's session is, which enrolls with a
	// machine identity. It carries the installer's issuer and subject, and is still refused.
	machineSession := enroll("session", "machine-session", "example-machine", installer)

	request := func(mode ordinarygrade.InstallMode, run int, ref string, event int64) ordinarygrade.InstallRequest {
		req := ordinarygrade.InstallRequest{
			Mode: mode,
			InstallIdentity: ordinarygrade.InstallIdentity{ExperimentID: "sample", MLflowExperimentID: 18,
				RunUUID: fmt.Sprintf("%032x", run), Repository: "example/grades", RepositoryID: 42, Ref: ref, Start: before},
			InstallPins: ordinarygrade.InstallPins{Release: "v1", ReleaseWrapper: before, ReleaseCommit: after,
				GradingImage: "example.invalid/grader@sha256:" + strings.Repeat("d", 64), WorkflowSHA: before,
				CallerPath: ".github/workflows/caller.yml", CallerBlob: caller},
			Push: ordinarygrade.InstallPush{Before: zero, After: after, EventID: event, Timestamp: pushedAt},
		}
		if mode == ordinarygrade.InstallDedicatedLaunch {
			req.MakerRunID = int64(100 + run)
			req.MakerRequestID = fmt.Sprintf("01234567-89ab-4cde-8fab-%012x", run)
		} else {
			req.OperationID = fmt.Sprintf("migration-%d", run)
			req.Push.Before = before
		}
		return req
	}
	type answer struct {
		status    int
		code      string
		admission string
	}
	post := func(p podclient.Pod, body any) answer {
		t.Helper()
		status, raw := pods.Signed(p, http.MethodPost, installs, body)
		var decoded struct {
			Code        string `json:"code"`
			AdmissionID string `json:"admission_id"`
		}
		_ = json.Unmarshal(raw, &decoded)
		return answer{status, decoded.Code, decoded.AdmissionID}
	}
	expect := func(name string, got answer, status int, code string) {
		t.Helper()
		if got.status != status || got.code != code {
			t.Errorf("%s = %d %q, want %d %q", name, got.status, got.code, status, code)
		}
	}

	// A dedicated launch from an authenticated non-writer pod is admitted.
	admitted := post(installerPod, request(ordinarygrade.InstallDedicatedLaunch, 1, "refs/heads/launch", 100))
	if admitted.status != http.StatusOK || admitted.admission == "" {
		t.Fatalf("dedicated launch from the installer pod = %+v, want 200 with an admission", admitted)
	}
	// The writer session is refused before any GitHub read.
	calls := providerCalls.Load()
	expect("dedicated launch from the writer pod", post(writer, request(ordinarygrade.InstallDedicatedLaunch, 4, "refs/heads/writer", 400)), http.StatusForbidden, "install_unverified")
	if providerCalls.Load() != calls {
		t.Errorf("the writer's refused admission made %d GitHub requests, want none", providerCalls.Load()-calls)
	}
	// A session that the installers do not name is refused before any GitHub read, though GitHub
	// would confirm its request in full, and stores nothing.
	for _, tc := range []struct {
		name    string
		session podclient.Pod
		run     int
		ref     string
		event   int64
	}{
		{"a pod session that the installers do not name", strangerPod, 9, "refs/heads/stranger", 900},
		{"a session that is not a pod session, with the installer's subject", machineSession, 10, "refs/heads/machine", 910},
	} {
		calls := providerCalls.Load()
		expect("dedicated launch from "+tc.name, post(tc.session, request(ordinarygrade.InstallDedicatedLaunch, tc.run, tc.ref, tc.event)), http.StatusForbidden, "install_unverified")
		if providerCalls.Load() != calls {
			t.Errorf("the refused admission of %s made %d GitHub requests, want none", tc.name, providerCalls.Load()-calls)
		}
	}
	// A migration without operation_id is 400.
	var withoutOperation map[string]any
	wire, err := json.Marshal(request(ordinarygrade.InstallPodMigration, 7, "refs/heads/migrate", 700))
	if err != nil || json.Unmarshal(wire, &withoutOperation) != nil {
		t.Fatal("encode the migration", err)
	}
	delete(withoutOperation, "operation_id")
	expect("migration without operation_id", post(installerPod, withoutOperation), http.StatusBadRequest, "invalid_install_request")
	// A repository name that is not the name GitHub reports for the repository ID is 403.
	renamed := request(ordinarygrade.InstallDedicatedLaunch, 3, "refs/heads/renamed", 300)
	renamed.Repository = "example/public-grades"
	expect("launch naming example/public-grades for repository ID 42", post(installerPod, renamed), http.StatusForbidden, "install_unverified")
	// GitHub failing during admission is 503.
	expect("launch while GitHub answers 502", post(installerPod, request(ordinarygrade.InstallDedicatedLaunch, 5, "refs/heads/outage", 500)), http.StatusServiceUnavailable, "install_unverified")
	// A token request that GitHub answers 422 (the repository ID is not in the installation) is
	// a refusal, 403. A 404 (an installation the App cannot see) and any other failed token
	// request are 503.
	for _, tc := range []struct {
		mint, status int
	}{{http.StatusUnprocessableEntity, http.StatusForbidden}, {http.StatusNotFound, http.StatusServiceUnavailable}, {http.StatusForbidden, http.StatusServiceUnavailable}} {
		mintStatus.Store(int64(tc.mint))
		expect(fmt.Sprintf("launch when the token request answers %d", tc.mint),
			post(installerPod, request(ordinarygrade.InstallDedicatedLaunch, 6, "refs/heads/mint", 600)), tc.status, "install_unverified")
	}
	mintStatus.Store(0)
	// A 404 for the workflow comes after GitHub showed the caller file at the pushed commit, so
	// GitHub has not registered the workflow yet: 503, which the installer retries.
	workflowMissing.Store(true)
	expect("launch while GitHub answers 404 for the workflow", post(installerPod, request(ordinarygrade.InstallDedicatedLaunch, 8, "refs/heads/unregistered", 800)),
		http.StatusServiceUnavailable, "install_unverified")
	workflowMissing.Store(false)
	var stored int
	if err := st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_installs`).Scan(&stored); err != nil || stored != 1 {
		t.Errorf("stored admissions = %d, %v; want the launch alone", stored, err)
	}
	// Only the writer retires. The installer's retirement of a real admission is refused and
	// changes nothing.
	retire := installs + "/" + admitted.admission + "/retire"
	if status, body := pods.Signed(installerPod, http.MethodPost, retire, nil); status != http.StatusForbidden {
		t.Errorf("retire from the installer pod = %d %s, want 403", status, body)
	}
	if _, found, err := st.GetOrdinaryGradeInstall(ctx, admitted.admission); err != nil || !found {
		t.Errorf("after the installer's retirement the launch admission is current = %v, %v; want current", found, err)
	}
	if status, body := pods.Signed(writer, http.MethodPost, retire, nil); status != http.StatusNoContent {
		t.Errorf("retire from the writer pod = %d %s, want 204", status, body)
	}
	if _, found, err := st.GetOrdinaryGradeInstall(ctx, admitted.admission); err != nil || found {
		t.Errorf("after the writer's retirement the launch admission is current = %v, %v; want not current", found, err)
	}
}

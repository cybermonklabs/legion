package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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
	"github.com/sjawhar/envoy/roundtrip"
)

// A shared launch over HTTP, through the configured broker's own GitHub adapter: the installer's
// shared launch is admitted when GitHub's activity names the configured launcher's account as the
// creator of the experiment's progress branch and GitHub's run attempt that the request names is
// the caller's run of that push. An activity that names another account or none, a run attempt
// that GitHub answers 404 or reports at another commit is 403, and a run read that fails is 503.
// A broker whose configuration names no launcher account refuses every shared launch before any
// GitHub read. A stored shared admission is read only while the configuration names its account.
// The retire request of a shared admission names its creation commit: the push before it is all
// zeros and names no admission. Every name and address here is invented.
func TestOrdinaryGradeSharedLaunchOverHTTP(t *testing.T) {
	t.Parallel()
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
		launcher     = 555
	)
	st := storetest.Open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	zero, creation, caller := strings.Repeat("0", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	pushedAt := now.Add(-time.Minute).Format(time.RFC3339)
	load := func(launcherMember string) *config.Config {
		t.Helper()
		path := filepath.Join(t.TempDir(), "ordinary-grade.json")
		deployment := fmt.Sprintf(`{
			"writer": {"service": %q, "issuer": %q, "subject": %q},
			"github_installation_id": 123,
			"github_owner": "example",
			"github_app_secret": %q,
			"protected_workflow": %q,
			"protected_workflow_ref": %q,
			"publication_bucket": "example-copies",
			"shared_layout_repository": "Example/Grades",%s
			"installers": [{"operator": %q}]
		}`, service, issuer, account, appSecret, work, tag, launcherMember, operator)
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
		return cfg
	}
	cfg := load(fmt.Sprintf(`
			"shared_launcher_actor_id": %d,`, launcher))
	// Each case has its own experiment, so its own progress ref, run UUID and activity ID. actor is
	// the account GitHub names for the branch creation (0: GitHub names no actor), run the caller
	// run's ID the request names, and GitHub answers runStatus for it at the commit runHead.
	type sharedCase struct {
		actor     int64
		run       int64
		runStatus int
		runHead   string
	}
	cases := map[string]sharedCase{
		"shared-admitted":    {launcher, 700, http.StatusOK, creation},
		"shared-stranger":    {launcher + 1, 701, http.StatusOK, creation},
		"shared-no-actor":    {0, 702, http.StatusOK, creation},
		"shared-no-run":      {launcher, 703, http.StatusNotFound, creation},
		"shared-run-outage":  {launcher, 704, http.StatusBadGateway, creation},
		"shared-run-elsewhe": {launcher, 705, http.StatusOK, strings.Repeat("e", 40)},
		"shared-unconfigure": {launcher, 706, http.StatusOK, creation},
	}
	experiments := make(map[string]string, len(cases))
	for experiment := range cases {
		experiments["refs/heads/runs/"+experiment+"/progress"] = experiment
	}
	event := func(experiment string) int64 { return 2000 + cases[experiment].run }
	var providerCalls atomic.Int64
	transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		providerCalls.Add(1)
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
			return nil, fmt.Errorf("unexpected provider %s://%s", r.URL.Scheme, r.URL.Host)
		}
		status, header := http.StatusOK, make(http.Header)
		var answer any
		route := r.Method + " " + r.URL.Path
		if attempt, ok := strings.CutPrefix(route, "GET /repos/example/grades/actions/runs/"); ok {
			run, attemptNumber, _ := strings.Cut(attempt, "/attempts/")
			id, err := strconv.ParseInt(run, 10, 64)
			if err != nil || attemptNumber != "1" {
				return nil, fmt.Errorf("run read for an unexpected run %s", attempt)
			}
			for experiment, tc := range cases {
				if tc.run != id {
					continue
				}
				status = tc.runStatus
				if status != http.StatusOK {
					answer = map[string]any{"message": "fixture run answer"}
					break
				}
				answer = map[string]any{"id": id, "run_attempt": 1, "workflow_id": 11, "event": "push",
					"head_branch": "runs/" + experiment + "/progress", "head_sha": tc.runHead,
					"repository": map[string]any{"id": 42}, "head_repository": map[string]any{"id": 42}}
			}
			if answer == nil {
				return nil, fmt.Errorf("run read for an unknown run %d", id)
			}
			route = ""
		}
		switch route {
		case "":
		case "POST /app/installations/123/access_tokens":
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
			seen := time.Now().UTC().Truncate(time.Second)
			header.Set("Date", seen.Format(http.TimeFormat))
			answer = map[string]any{"resources": map[string]any{"core": map[string]any{
				"limit": 15000, "remaining": 9000, "reset": seen.Add(30 * time.Minute).Unix(),
			}}}
		case "GET /repos/example/grades/activity":
			ref := r.URL.Query().Get("ref")
			experiment, ok := experiments[ref]
			if !ok {
				return nil, fmt.Errorf("activity read for an unexpected ref %q", ref)
			}
			row := map[string]any{"id": event(experiment), "ref": ref, "before": zero, "after": creation,
				"activity_type": "branch_creation", "timestamp": pushedAt, "actor": nil}
			if actor := cases[experiment].actor; actor != 0 {
				row["actor"] = map[string]any{"id": actor, "login": "example-launcher[bot]", "type": "Bot"}
			}
			answer = []any{row}
		case "GET /repos/example/grades/contents/.github/workflows/caller.yml":
			if r.URL.Query().Get("ref") != creation {
				return nil, fmt.Errorf("caller read at another revision: %s", r.URL.RawQuery)
			}
			answer = map[string]any{"type": "file", "path": ".github/workflows/caller.yml", "sha": caller}
		case "GET /repos/example/grades/actions/workflows/caller.yml":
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
	serve := func(cfg *config.Config) (*httptest.Server, podclient.Pods) {
		t.Helper()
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
			Machine: &requests.Machine{ServicesByAccount: map[string]string{account: service},
				Persons: &enroll.Service{PodOperators: map[string]string{installer: operator}}},
		})
		return broker, podclient.Pods{T: t, Base: broker.URL, Context: ctx, HTTP: broker.Client()}
	}
	_, pods := serve(cfg)
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var launcherCredential, enrollment string
	if err := st.Pool.QueryRow(ctx, `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(),$1,'person-operator','installer-pod',$2,'{}',now() + interval '1 hour') returning id::text`,
		operator, thumbprint).Scan(&launcherCredential); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer, operator)
		values (gen_random_uuid(),'pod','installer-pod',$1,$2,now() + interval '1 hour',$3,$4,$5) returning id::text`,
		thumbprint, launcherCredential, installer, issuer, operator).Scan(&enrollment); err != nil {
		t.Fatal(err)
	}
	installerPod := podclient.Pod{RuntimeID: "installer-pod", Key: key, EnrollmentID: enrollment}
	request := func(experiment string, uuid int) ordinarygrade.InstallRequest {
		return ordinarygrade.InstallRequest{
			Mode: ordinarygrade.InstallSharedLaunch,
			InstallIdentity: ordinarygrade.InstallIdentity{ExperimentID: experiment, MLflowExperimentID: 18,
				RunUUID: fmt.Sprintf("%032x", uuid), Repository: "example/grades", RepositoryID: 42,
				Ref: "refs/heads/runs/" + experiment + "/progress", Start: creation},
			InstallPins: ordinarygrade.InstallPins{Release: "v1", ReleaseWrapper: caller, ReleaseCommit: caller,
				GradingImage: "example.invalid/grader@sha256:" + strings.Repeat("d", 64), WorkflowSHA: caller,
				CallerPath: ".github/workflows/caller.yml", CallerBlob: caller},
			Push:          ordinarygrade.InstallPush{Before: zero, After: creation, EventID: event(experiment), Timestamp: pushedAt},
			CreationRunID: cases[experiment].run, CreationRunAttempt: 1,
		}
	}
	post := func(pods podclient.Pods, experiment string, uuid int) (int, string, string) {
		t.Helper()
		status, raw := pods.Signed(installerPod, http.MethodPost, installs, request(experiment, uuid))
		var decoded struct {
			Code        string `json:"code"`
			AdmissionID string `json:"admission_id"`
		}
		_ = json.Unmarshal(raw, &decoded)
		return status, decoded.Code, decoded.AdmissionID
	}

	status, code, admission := post(pods, "shared-admitted", 1)
	if status != http.StatusOK || admission == "" {
		t.Fatalf("shared launch from the installer pod = %d %q, want 200 with an admission", status, code)
	}
	stored, found, err := st.GetOrdinaryGradeInstall(ctx, admission)
	if err != nil || !found || stored.Install.LauncherActorID != launcher || stored.EventType != "branch_creation" ||
		stored.Install.Mode != ordinarygrade.InstallSharedLaunch || stored.Install.CreationRunID != 700 {
		t.Fatalf("stored shared admission = %+v, %v, %v; want the launcher %d, branch_creation and run 700", stored, found, err, launcher)
	}
	if !(ordinaryGradeSources{settings: cfg.OrdinaryGrades}).allowsRead(stored) {
		t.Errorf("the read scope refuses the shared admission while the configuration names its launcher")
	}
	for name, settings := range map[string]config.OrdinaryGrades{
		"names another launcher": func() config.OrdinaryGrades {
			s := *cfg.OrdinaryGrades
			s.SharedLauncherActorID = launcher + 1
			return s
		}(),
		"names no launcher": func() config.OrdinaryGrades { s := *cfg.OrdinaryGrades; s.SharedLauncherActorID = 0; return s }(),
		"names another shared repository": func() config.OrdinaryGrades {
			s := *cfg.OrdinaryGrades
			s.SharedLayoutRepository = "example/other"
			return s
		}(),
	} {
		if (ordinaryGradeSources{settings: &settings}).allowsRead(stored) {
			t.Errorf("the read scope takes the shared admission when the configuration %s", name)
		}
	}
	for _, tc := range []struct {
		experiment   string
		uuid, status int
	}{
		{"shared-stranger", 2, http.StatusForbidden},
		{"shared-no-actor", 3, http.StatusForbidden},
		{"shared-no-run", 4, http.StatusForbidden},
		{"shared-run-outage", 5, http.StatusServiceUnavailable},
		{"shared-run-elsewhe", 6, http.StatusForbidden},
	} {
		if status, code, _ := post(pods, tc.experiment, tc.uuid); status != tc.status || code != "install_unverified" {
			t.Errorf("shared launch %s = %d %q, want %d install_unverified", tc.experiment, status, code, tc.status)
		}
	}
	// A broker whose configuration names no launcher account refuses before any GitHub read.
	_, unconfigured := serve(load(""))
	calls := providerCalls.Load()
	if status, code, _ := post(unconfigured, "shared-unconfigure", 7); status != http.StatusForbidden || code != "install_unverified" {
		t.Errorf("shared launch on a broker with no launcher account = %d %q, want 403 install_unverified", status, code)
	}
	if providerCalls.Load() != calls {
		t.Errorf("the refused shared launch made %d GitHub requests, want none", providerCalls.Load()-calls)
	}
	var count int
	if err := st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_installs`).Scan(&count); err != nil || count != 1 {
		t.Errorf("stored admissions = %d, %v; want the admitted shared launch alone", count, err)
	}

	retireRequest := installs + "/retire-request"
	if status, raw := pods.Signed(installerPod, http.MethodPost, retireRequest,
		map[string]string{"run_uuid": fmt.Sprintf("%032x", 1), "push": zero}); status != http.StatusNotFound || !strings.Contains(string(raw), `"install_unknown"`) {
		t.Errorf("retire request naming the all-zero push before the branch = %d %s, want 404 install_unknown", status, raw)
	}
	var retire struct {
		AdmissionID     string `json:"admission_id"`
		RetireRequested struct {
			Push string `json:"push"`
		} `json:"retire_requested"`
	}
	status, raw := pods.Signed(installerPod, http.MethodPost, retireRequest, map[string]string{"run_uuid": fmt.Sprintf("%032x", 1), "push": creation})
	if status != http.StatusOK || json.Unmarshal(raw, &retire) != nil || retire.AdmissionID != admission || retire.RetireRequested.Push != creation {
		t.Errorf("retire request naming the creation commit = %d %s, want 200 naming admission %s and push %s", status, raw, admission, creation)
	}
}

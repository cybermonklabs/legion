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
// the caller's run of that push, created in its second or after it. An activity that names another
// account or none, a run attempt that GitHub answers 404, or reports with another ID, attempt,
// source repository or commit, or created before the push, a run that a later creation of the
// branch at the same commit holds, a row of another ref, an activity ID that two pages list, and a
// branch creation that is the last row of the three pages the broker reads while GitHub links an
// older page, is 403. A run read that fails is 503, and so is a next link that holds no cursor or
// whose rel is not quoted, as GitHub quotes it. The adapter follows GitHub's next link to the page
// that holds the branch creation, and when the branch creation ends its page, it reads the next
// page too, so a run created in the creation's second is placed. A row's actor is read for the
// branch creation alone, and a later run attempt is read at its own address. A broker whose
// configuration names no launcher account refuses every shared launch before any GitHub read. The
// installer's retry from a fresh session returns the stored admission with its first actor. A
// stored shared admission is read only while the configuration names its account, and a dedicated
// launch in the shared repository is not read. The retire request of a shared admission names its
// creation commit: the push before it is all zeros and names no admission. Every name and address
// here is invented.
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
	load := func(launcherMember string) config.Config {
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
	type sharedCase struct {
		actor     int64
		run       int64
		runStatus int
		runAnswer map[string]any
		newer     []map[string]any
	}
	at := func(seconds int) string {
		return now.Add(-time.Minute + time.Duration(seconds)*time.Second).Format(time.RFC3339)
	}
	cases := map[string]sharedCase{
		"shared-admitted":    {launcher, 700, http.StatusOK, nil, nil},
		"shared-stranger":    {launcher + 1, 701, http.StatusOK, nil, nil},
		"shared-no-actor":    {0, 702, http.StatusOK, nil, nil},
		"shared-no-run":      {launcher, 703, http.StatusNotFound, nil, nil},
		"shared-run-outage":  {launcher, 704, http.StatusBadGateway, nil, nil},
		"shared-run-elsewhe": {launcher, 705, http.StatusOK, map[string]any{"head_sha": strings.Repeat("e", 40)}, nil},
		"shared-unconfigure": {launcher, 706, http.StatusOK, nil, nil},
		"shared-run-id":      {launcher, 707, http.StatusOK, map[string]any{"id": 799}, nil},
		"shared-run-try":     {launcher, 708, http.StatusOK, map[string]any{"run_attempt": 2}, nil},
		"shared-run-fork":    {launcher, 709, http.StatusOK, map[string]any{"head_repository": map[string]any{"id": 43}}, nil},
		"shared-run-early":   {launcher, 710, http.StatusOK, map[string]any{"created_at": at(-1)}, nil},
		"shared-recreated": {launcher, 711, http.StatusOK, map[string]any{"created_at": at(12)}, []map[string]any{
			{"id": 9711, "before": zero, "after": creation, "activity_type": "branch_creation", "timestamp": at(10)},
			{"id": 9710, "before": creation, "after": zero, "activity_type": "branch_deletion", "timestamp": at(8)},
		}},
		"shared-instant":    {launcher, 712, http.StatusOK, map[string]any{"created_at": at(0)}, nil},
		"shared-page-end":   {launcher, 713, http.StatusOK, map[string]any{"created_at": at(0)}, nil},
		"shared-run-repo":   {launcher, 714, http.StatusOK, map[string]any{"repository": map[string]any{"id": 43}}, nil},
		"shared-cursorless": {launcher, 715, http.StatusOK, map[string]any{"created_at": at(0)}, nil},
		"shared-odd-actor": {launcher, 716, http.StatusOK, nil, []map[string]any{
			{"id": 9716, "before": creation, "after": strings.Repeat("c", 40), "activity_type": "push", "timestamp": at(30),
				"actor": map[string]any{"id": "42", "login": "example-other[bot]", "type": "Bot"}},
		}},
		"shared-retry2":   {launcher, 717, http.StatusOK, nil, nil},
		"shared-unquoted": {launcher, 718, http.StatusOK, nil, nil},
		"shared-twice":    {launcher, 719, http.StatusOK, nil, nil},
		"shared-other-ref": {launcher, 720, http.StatusOK, nil, []map[string]any{
			{"id": 9720, "ref": "refs/heads/runs/shared-other/progress", "before": creation, "after": strings.Repeat("c", 40),
				"activity_type": "push", "timestamp": at(30)},
		}},
		"shared-next-page": {launcher, 721, http.StatusOK, nil, nil},
		"shared-pages-out": {launcher, 722, http.StatusOK, nil, nil},
	}
	type activityPage struct {
		rows     []map[string]any
		creation bool
		link     string
	}
	next := func(page int) string {
		return fmt.Sprintf(`<https://api.github.com/repositories/42/activity?ref=x&after=page-%d>; rel="next"`, page)
	}
	push := func(id int64, before, after string, seconds int) map[string]any {
		return map[string]any{"id": id, "before": before, "after": after, "activity_type": "push", "timestamp": at(seconds)}
	}
	pages := map[string][]activityPage{
		"shared-next-page": {{rows: []map[string]any{push(9821, creation, strings.Repeat("c", 40), 30)}, link: next(1)}, {creation: true}},
		"shared-unquoted": {{rows: []map[string]any{push(9818, creation, strings.Repeat("c", 40), 30)},
			link: `<https://api.github.com/repositories/42/activity?ref=x&after=page-1>; rel=next`}, {creation: true}},
		"shared-cursorless": {{creation: true, link: `<https://api.github.com/repositories/42/activity?ref=x>; rel="next"`}},
		"shared-page-end": {{creation: true, link: next(1)}, {rows: []map[string]any{
			{"id": 9813, "before": strings.Repeat("e", 40), "after": zero, "activity_type": "branch_deletion", "timestamp": at(-30)},
		}}},
		"shared-pages-out": {
			{rows: []map[string]any{push(9823, strings.Repeat("c", 40), strings.Repeat("e", 40), 30)}, link: next(1)},
			{rows: []map[string]any{push(9822, creation, strings.Repeat("c", 40), 20)}, link: next(2)},
			{creation: true, link: next(3)},
		},
		"shared-twice": {
			{rows: []map[string]any{push(9719, strings.Repeat("c", 40), strings.Repeat("e", 40), 40)}, link: next(1)},
			{rows: []map[string]any{push(9719, creation, strings.Repeat("c", 40), 30)}, creation: true},
		},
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
			try, tryErr := strconv.ParseInt(attemptNumber, 10, 64)
			if err != nil || tryErr != nil || try < 1 {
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
				run := map[string]any{"id": id, "run_attempt": try, "workflow_id": 11, "event": "push",
					"head_branch": "runs/" + experiment + "/progress", "head_sha": creation, "created_at": at(5),
					"repository": map[string]any{"id": 42}, "head_repository": map[string]any{"id": 42}}
				maps.Copy(run, tc.runAnswer)
				answer = run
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
			ref, cursor := r.URL.Query().Get("ref"), r.URL.Query().Get("after")
			experiment, ok := experiments[ref]
			if !ok {
				return nil, fmt.Errorf("activity read for an unexpected ref %q", ref)
			}
			listed := func(newer map[string]any) map[string]any {
				newer = maps.Clone(newer)
				if _, ok := newer["ref"]; !ok {
					newer["ref"] = ref
				}
				if _, ok := newer["actor"]; !ok {
					newer["actor"] = map[string]any{"id": launcher + 2, "login": "example-other[bot]", "type": "Bot"}
				}
				return newer
			}
			row := map[string]any{"id": event(experiment), "ref": ref, "before": zero, "after": creation,
				"activity_type": "branch_creation", "timestamp": pushedAt, "actor": nil}
			if actor := cases[experiment].actor; actor != 0 {
				row["actor"] = map[string]any{"id": actor, "login": "example-launcher[bot]", "type": "Bot"}
			}
			var rows []any
			if paged, ok := pages[experiment]; ok {
				index := 0
				if cursor != "" {
					number, found := strings.CutPrefix(cursor, "page-")
					parsed, err := strconv.Atoi(number)
					if !found || err != nil || parsed < 1 || parsed >= len(paged) {
						return nil, fmt.Errorf("activity read of %s at an unexpected cursor %q", experiment, cursor)
					}
					index = parsed
				}
				for _, newer := range paged[index].rows {
					rows = append(rows, listed(newer))
				}
				if paged[index].creation {
					rows = append(rows, row)
				}
				if paged[index].link != "" {
					header.Set("Link", paged[index].link)
				}
				answer = rows
				break
			}
			if cursor != "" {
				return nil, fmt.Errorf("activity read of %s at an unexpected cursor %q", experiment, cursor)
			}
			for _, newer := range cases[experiment].newer {
				rows = append(rows, listed(newer))
			}
			answer = append(rows, row)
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
	serve := func(cfg config.Config) (*httptest.Server, podclient.Pods) {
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
	enrollPod := func(runtime string) podclient.Pod {
		t.Helper()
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
			values (gen_random_uuid(),$1,'person-operator',$2,$3,'{}',now() + interval '1 hour') returning id::text`,
			operator, runtime, thumbprint).Scan(&launcherCredential); err != nil {
			t.Fatal(err)
		}
		if err := st.Pool.QueryRow(ctx, `insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at, subject, issuer, operator)
			values (gen_random_uuid(),'pod',$1,$2,$3,now() + interval '1 hour',$4,$5,$6) returning id::text`,
			runtime, thumbprint, launcherCredential, installer, issuer, operator).Scan(&enrollment); err != nil {
			t.Fatal(err)
		}
		return podclient.Pod{RuntimeID: runtime, Key: key, EnrollmentID: enrollment}
	}
	installerPod := enrollPod("installer-pod")
	attempts := map[string]int64{"shared-retry2": 2}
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
			CreationRunID: cases[experiment].run, CreationRunAttempt: max(1, attempts[experiment]),
		}
	}
	postFrom := func(pod podclient.Pod, pods podclient.Pods, experiment string, uuid int) (int, string, string) {
		t.Helper()
		status, raw := pods.Signed(pod, http.MethodPost, installs, request(experiment, uuid))
		var decoded struct {
			Code        string `json:"code"`
			AdmissionID string `json:"admission_id"`
		}
		_ = json.Unmarshal(raw, &decoded)
		return status, decoded.Code, decoded.AdmissionID
	}
	post := func(pods podclient.Pods, experiment string, uuid int) (int, string, string) {
		t.Helper()
		return postFrom(installerPod, pods, experiment, uuid)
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
	if status, code, retried := postFrom(enrollPod("installer-pod-again"), pods, "shared-admitted", 1); status != http.StatusOK || retried != admission {
		t.Errorf("the installer's retry from a fresh session = %d %q %q, want 200 naming admission %s", status, code, retried, admission)
	}
	if again, _, err := st.GetOrdinaryGradeInstall(ctx, admission); err != nil || again.Actor != stored.Actor {
		t.Errorf("stored actor after the retry = %+v, %v; want the first actor %+v", again.Actor, err, stored.Actor)
	}
	dedicated := stored
	dedicated.Install.Mode, dedicated.Install.MakerRequestID, dedicated.Install.MakerRunID = ordinarygrade.InstallDedicatedLaunch, "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", 13
	dedicated.Install.CreationRunID, dedicated.Install.CreationRunAttempt, dedicated.Install.LauncherActorID = 0, 0, 0
	elsewhere := *cfg.OrdinaryGrades
	elsewhere.SharedLayoutRepository = "example/other"
	if (ordinaryGradeSources{settings: cfg.OrdinaryGrades}).allowsRead(dedicated) || !(ordinaryGradeSources{settings: &elsewhere}).allowsRead(dedicated) {
		t.Errorf("the read scope takes a dedicated launch in the shared repository, or refuses it in another repository")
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
		{"shared-run-id", 8, http.StatusForbidden},
		{"shared-run-try", 9, http.StatusForbidden},
		{"shared-run-fork", 10, http.StatusForbidden},
		{"shared-run-early", 11, http.StatusForbidden},
		{"shared-recreated", 12, http.StatusForbidden},
		{"shared-run-repo", 15, http.StatusForbidden},
		{"shared-cursorless", 16, http.StatusServiceUnavailable},
		{"shared-unquoted", 19, http.StatusServiceUnavailable},
		{"shared-twice", 20, http.StatusForbidden},
		{"shared-other-ref", 21, http.StatusForbidden},
		{"shared-pages-out", 23, http.StatusForbidden},
	} {
		if status, code, _ := post(pods, tc.experiment, tc.uuid); status != tc.status || code != "install_unverified" {
			t.Errorf("shared launch %s = %d %q, want %d install_unverified", tc.experiment, status, code, tc.status)
		}
	}
	if status, code, instant := post(pods, "shared-instant", 14); status != http.StatusOK || instant == "" {
		t.Errorf("shared launch whose run GitHub created in the push's second = %d %q, want 200 with an admission", status, code)
	}
	if status, code, odd := post(pods, "shared-odd-actor", 17); status != http.StatusOK || odd == "" {
		t.Errorf("shared launch beside a later row whose actor does not decode = %d %q, want 200 with an admission", status, code)
	}
	if status, code, second := post(pods, "shared-retry2", 18); status != http.StatusOK || second == "" {
		t.Errorf("shared launch naming the run's second attempt = %d %q, want 200 with an admission", status, code)
	}
	if status, code, nextPage := post(pods, "shared-next-page", 22); status != http.StatusOK || nextPage == "" {
		t.Errorf("shared launch whose branch creation is on the page GitHub's next link leads to = %d %q, want 200 with an admission", status, code)
	}
	if status, code, pageEnd := post(pods, "shared-page-end", 13); status != http.StatusOK || pageEnd == "" {
		t.Errorf("shared launch whose branch creation ends its page, with an older row on the next page and the run created in the creation's second = %d %q, want 200 with an admission", status, code)
	}
	_, unconfigured := serve(load(""))
	calls := providerCalls.Load()
	if status, code, _ := post(unconfigured, "shared-unconfigure", 7); status != http.StatusForbidden || code != "install_unverified" {
		t.Errorf("shared launch on a broker with no launcher account = %d %q, want 403 install_unverified", status, code)
	}
	if providerCalls.Load() != calls {
		t.Errorf("the refused shared launch made %d GitHub requests, want none", providerCalls.Load()-calls)
	}
	var count int
	if err := st.Pool.QueryRow(ctx, `select count(*) from ordinary_grade_installs`).Scan(&count); err != nil || count != 6 {
		t.Errorf("stored admissions = %d, %v; want the six admitted shared launches alone", count, err)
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

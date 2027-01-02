//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CloseRig struct {
	*RouteTour
	Project string
	Issue   string
	Daemon  TourCaller
}

func NewCloseRig(t *testing.T, project string) CloseRig {
	t.Helper()
	return newCloseRig(t, project, closeRigOptions(t, nil, nil))
}

func NewCloseRigWithComparison(t *testing.T, project string, compare func(base, head string) (int, string)) CloseRig {
	t.Helper()
	options := ResultsGitHubOptions(t, map[string]bool{apitest.CloseRepo: true}, nil, "main", compare)
	return newCloseRig(t, project, options)
}

// NewRuledCloseRig is NewCloseRig with the parent-status rule on in the rig's project.
func NewRuledCloseRig(t *testing.T, project string) CloseRig {
	t.Helper()
	options := closeRigOptions(t, nil, nil)
	options.ParentStatusRuleProjects = []string{project}
	return newCloseRig(t, project, options)
}

// NewParkingCloseRig is NewCloseRig on the document service it also returns, whose writes a test can
// park and which settles no document by its timer while the test runs.
func NewParkingCloseRig(t *testing.T, project string) (CloseRig, *docs.Service) {
	t.Helper()
	options := closeRigOptions(t, nil, nil)
	options.DocumentTestHooks, options.BrowserPeers, options.Settle = true, true, time.Hour
	rig := newCloseRig(t, project, options)
	return rig, rig.Served.Deps.Docs.(ContentWriteRecorder).Service
}

// NewCloseRigServing is NewCloseRig whose GitHub also serves each repository that branches names,
// with the default branch it names, such as the new name of a repository that GitHub renamed.
// apitest.CloseRepo's default branch is main unless branches names another.
func NewCloseRigServing(t *testing.T, project string, branches map[string]string) CloseRig {
	t.Helper()
	return newCloseRig(t, project, closeRigOptions(t, branches, nil))
}

// NewCloseRigServingAs is NewCloseRigServing whose GitHub answers the repository read of each name
// with the full name and GitHub id that identity gives it, such as a GitHub that renamed
// apitest.CloseRepo (RenamedRepository).
func NewCloseRigServingAs(t *testing.T, project string, branches map[string]string, identity RepositoryIdentity) CloseRig {
	t.Helper()
	return newCloseRig(t, project, closeRigOptions(t, branches, identity))
}

func closeRigOptions(t *testing.T, branches map[string]string, identity RepositoryIdentity) TestServerOptions {
	t.Helper()
	defaults := map[string]string{apitest.CloseRepo: "main"}
	for repo, branch := range branches {
		defaults[repo] = branch
	}
	options, _ := ResultsGitHubBranchesOptions(t, defaults, identity, nil, func(base, head string) (int, string) {
		if base == "main" && head == apitest.MergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	return options
}

// NewCloseRigWithNoGitHubReader is NewCloseRig on a server that holds no GitHub reader: neither an
// App key nor a broker-backed repository reader.
func NewCloseRigWithNoGitHubReader(t *testing.T, project string) CloseRig {
	t.Helper()
	return newCloseRig(t, project, TestServerOptions{})
}

// NewAfterMergeCloseRig is a CloseRig whose GitHub stand-in answers for the commits each branch
// carries and the commits that hold each merge, so that a close can follow more than one merge.
func NewAfterMergeCloseRig(t *testing.T, project string) (CloseRig, *apitest.AfterMergeGitHub) {
	t.Helper()
	return NewAfterMergeCloseRigWithSource(t, project, nil)
}

// NewAfterMergeCloseRigWithSource is NewAfterMergeCloseRig on a server that reads GitHub through
// source alone, without the App (AfterMergeGitHubOptions); a nil source is the App.
func NewAfterMergeCloseRigWithSource(t *testing.T, project string, source githubapp.RepositoryTokenSource) (CloseRig, *apitest.AfterMergeGitHub) {
	t.Helper()
	options, github := AfterMergeGitHubOptions(t, source)
	return newCloseRig(t, project, options), github
}

func newCloseRig(t *testing.T, project string, options TestServerOptions) CloseRig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	options.BrokerTokens = apitest.StubBrokerTokens(t, broker)
	handler, database, _, served := NewRegisteredTestServer(t, options)
	tour := &RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
	issue := IssueInRepository(t, handler, project, apitest.CloseRepo, "A verified close")
	apitest.SeedExec(t, database, "the default branch of "+apitest.CloseRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.CloseRepo)
	caller := NewBrokerCaller(t)
	token := "a-close-daemon-token-" + project
	tour.BrokerSays(token, LiveDaemonTokenOf(caller.Jkt, project))
	return CloseRig{RouteTour: tour, Project: project, Issue: issue.Key, Daemon: TourCaller{Token: token, Broker: caller}}
}

func (rig CloseRig) Close(t *testing.T, caller TourCaller, request string, revision int) *httptest.ResponseRecorder {
	t.Helper()
	return rig.CloseWith(t, caller, map[string]any{"request_id": request, "expected_revision": revision})
}

// RequireVerifiedCloseOnce closes the issue, repeats the same request, and requires one transition and one answer.
func (rig CloseRig) RequireVerifiedCloseOnce(t *testing.T) {
	t.Helper()
	request, revision := uuid.NewString(), rig.Revision(t)
	first := rig.Close(t, rig.Daemon, request, revision)
	WantClosed(t, first, core.CloseOutcomeClosedForTest)
	again := rig.Close(t, rig.Daemon, request, revision)
	if again.Code != first.Code || again.Body.String() != first.Body.String() || rig.Events(t, "issue.closed") != 1 {
		t.Fatalf("the close did not replay its single transition: first %d %s, replay %d %s", first.Code, first.Body, again.Code, again.Body)
	}
}

func (rig CloseRig) CloseWith(t *testing.T, caller TourCaller, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}})
	return rig.Serve(rig.Request(t, route, TourRequest{As: caller, Body: body}, ""))
}

// CloseAcrossGatedStepsWrite sends a close while a write of the project's gated steps holds the
// project's owner lock, as the gated-steps route takes it. The write commits steps once the close
// waits for that lock: after the close compared its check inputs under the issue's lock and before
// it writes.
func (rig CloseRig) CloseAcrossGatedStepsWrite(t *testing.T, caller TourCaller, request string, revision int, steps []string) *httptest.ResponseRecorder {
	t.Helper()
	hold, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the write of the gated steps of %s: %v", rig.Project, err)
	}
	defer func() { _ = hold.Rollback(t.Context()) }()
	if err := store.LockOwner(t.Context(), hold, store.ProjectOwner(rig.Project)); err != nil {
		t.Fatalf("take the owner lock of %s: %v", rig.Project, err)
	}
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}})
	sent := rig.Request(t, route, TourRequest{As: caller, Body: map[string]any{"request_id": request, "expected_revision": revision}}, "")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Serve(sent) }()
	testwait.UntilBeforeAnswer(t, "the close waits for the owner lock of "+rig.Project, "the close", answered, func() (bool, bool) {
		var waits bool
		err := hold.QueryRow(t.Context(), `select exists (select from pg_locks
			where locktype = 'advisory' and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waits)
		return waits, err == nil && waits
	})
	if _, err := hold.Exec(t.Context(), `update projects set gated_steps = $2 where key = $1`, rig.Project, steps); err != nil {
		t.Fatalf("write the gated steps %v of %s: %v", steps, rig.Project, err)
	}
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatalf("commit the gated steps %v of %s: %v", steps, rig.Project, err)
	}
	return testwait.Receive(t, "the close's answer", answered)
}

func (rig CloseRig) Revision(t *testing.T) int {
	t.Helper()
	return apitest.ReadMarkedIssueState(t, rig.Database, rig.Issue).LastSeq
}

func (rig CloseRig) ProtectedMerge(t *testing.T, number int) {
	t.Helper()
	rig.ProtectedMergeAt(t, number, apitest.HeadCommit, apitest.MergeCommit)
}

func (rig CloseRig) ProtectedMergeAt(t *testing.T, number int, head, merge string) {
	t.Helper()
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, number, head, rig.Issue, "main", merge)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, number)
}

func (rig CloseRig) Verification(t *testing.T, content string) string {
	t.Helper()
	return apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "verification.md", content).Artifact.ID
}

func (rig CloseRig) ApproveVerification(t *testing.T, content string) {
	t.Helper()
	apitest.ApproveVersion(t, rig.Handler, rig.Verification(t, content), "alice", 1)
}

func (rig CloseRig) Record(t *testing.T, check, verdict, commit string) {
	t.Helper()
	if response := RecordResult(t, rig.Handler, rig.Issue, apitest.ResultBody(check, verdict, commit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record a %s of %s at %s: %d %s", verdict, check, commit, response.Code, response.Body.String())
	}
}

func (rig CloseRig) PassStands(t *testing.T, check, answer string) {
	t.Helper()
	if got := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue), check).PassStands; got.Answer != answer {
		t.Fatalf("before the close %s answers pass_stands %+v, want %s", check, got, answer)
	}
}

func (rig CloseRig) Events(t *testing.T, eventType string) int {
	t.Helper()
	return rig.EventCount(t, rig.Issue, eventType)
}

func (rig CloseRig) CloseRecords(t *testing.T) int {
	t.Helper()
	var count int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from issue_close_requests where issue_key = $1`, rig.Issue).Scan(&count); err != nil {
		t.Fatalf("count the close answers of %s: %v", rig.Issue, err)
	}
	return count
}

func WantClosed(t *testing.T, response *httptest.ResponseRecorder, outcome string) core.IssueCloseRecordForTest {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the close answered %d %s, want 200", response.Code, response.Body.String())
	}
	record := apitest.DecodeBody[core.IssueCloseRecordForTest](t, response)
	if record.Outcome != outcome || record.Code != nil || record.RequestID == "" || record.AnsweredAt.IsZero() {
		t.Fatalf("the close answered %+v, want outcome %s, no code, its request_id and when it answered", record, outcome)
	}
	return record
}

func WantCloseRefused(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code, names ...string) issues.IssueCloseRefusalBodyForTest {
	t.Helper()
	body := apitest.DecodeBody[issues.IssueCloseRefusalBodyForTest](t, response)
	if response.Code != code.Status() || body.Code != code.Name() || body.Outcome != core.CloseOutcomeRefusedForTest ||
		body.Reason == "" || body.Error != body.Reason {
		t.Fatalf("the close answered %d %s, want %d %s, outcome refused, with a reason", response.Code, response.Body.String(), code.Status(), code.Name())
	}
	for _, name := range names {
		if !strings.Contains(body.Reason, name) {
			t.Fatalf("the refusal's reason %q names no %q", body.Reason, name)
		}
	}
	return body
}

func WantCloseError(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	body := apitest.DecodeBody[apirefusal.ErrorBody](t, response)
	if response.Code != code.Status() || body.Code != code.Name() {
		t.Fatalf("the close answered %d %s, want %d %s", response.Code, response.Body.String(), code.Status(), code.Name())
	}
}

func (rig CloseRig) Status(t *testing.T) string {
	t.Helper()
	return apitest.ReadMarkedIssueState(t, rig.Database, rig.Issue).Status
}

func (rig CloseRig) CloseState(t *testing.T, caller TourCaller) issues.IssueCloseStateForTest {
	t.Helper()
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.Issue + "/close"}})
	return apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the close state", rig.Serve(rig.Request(t, route, TourRequest{As: caller}, "")), http.StatusOK))
}

func (rig CloseRig) ClosedMark(t *testing.T) *model.IssueCloseMark {
	t.Helper()
	var mark *model.IssueCloseMark
	if err := rig.Database.Pool.QueryRow(t.Context(), `select payload->'close' from events where issue_key = $1 and type = 'issue.closed'
		order by seq desc limit 1`, rig.Issue).Scan(&mark); err != nil {
		t.Fatalf("read the issue.closed of %s: %v", rig.Issue, err)
	}
	return mark
}

func (rig CloseRig) PatchDone(t *testing.T, key string) {
	t.Helper()
	apitest.ChangeIssue(t, rig.Handler, key, map[string]any{"status": "done"}, "alice")
}

func (rig CloseRig) RecordPositionalPass(t *testing.T, task, role string, place, number int, head string) {
	t.Helper()
	path := "/api/v2/issues/" + rig.Issue + "/steps/" + uuid.NewString()
	put := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(rig.Daemon.Broker.Presenting(t, http.MethodPut, path, rig.Daemon.Token, body))
	}
	apitest.WantStatus(t, "record the passing step", put(path, map[string]any{
		"task": task, "step": place, "kind": "step", "role": role, "generation": 1,
		"started_at": apitest.At(5 * place), "ended_at": apitest.At(5*place + 1), "result": "passed", "repo": apitest.CloseRepo, "pull_request": number,
	}), http.StatusOK)
	apitest.WantStatus(t, "record the passing step's commit", put(path+"/commit-set", map[string]any{"end_commit": head}), http.StatusOK)
}

func (rig CloseRig) PutPlan(t *testing.T, id string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["source"], body["generation"] = "default", 1
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/issues/" + rig.Issue + "/plans/" + id}})
	return rig.Serve(rig.Request(t, route, TourRequest{As: rig.Daemon, Body: body}, ""))
}

func (rig CloseRig) SeedAttempt(t *testing.T, task, attempt, receipt, pullRequest string) {
	t.Helper()
	rig.SeedAttemptAt(t, task, attempt, receipt, pullRequest, apitest.HeadCommit)
}

// SeedAttemptAt seeds a reported attempt of task whose report names pullRequest at commit.
func (rig CloseRig) SeedAttemptAt(t *testing.T, task, attempt, receipt, pullRequest, commit string) {
	t.Helper()
	var pull report.ResultPullRequest
	if err := json.Unmarshal([]byte(pullRequest), &pull); err != nil {
		t.Fatal(err)
	}
	repositoryID, pullID := apitest.TestPullIDs(pull.Repository, pull.Number)
	key := "default/" + task
	for _, step := range []struct {
		what, query string
		args        []any
	}{
		{"the task's slot", `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $3) on conflict do nothing`,
			[]any{rig.Issue, key, task}},
		{"the attempt", `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, $4, gen_random_uuid(), $5, 'plan', 1, jsonb_build_object('id', $4::text, 'role', 'implementer'))`,
			[]any{rig.Issue, attempt, key, task, rig.Project}},
		{"its launch", `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2, 1, $2::uuid::text, 'task', 0, 1, 'session-' || $2::uuid::text, gen_random_uuid())`, []any{rig.Issue, attempt}},
		{"its report", `insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			values ($3, $1, $2, 1, 'The work.', 'pass', $4, '{}', $5::jsonb, $6, $7)`,
			[]any{rig.Issue, attempt, receipt, commit, pullRequest, repositoryID, pullID}},
		{"the slot's attempt", `update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2`, []any{rig.Issue, key, attempt}},
	} {
		apitest.SeedExec(t, rig.Database, step.what, step.query, step.args...)
	}
}

func (rig CloseRig) SeedDefect(t *testing.T) string {
	t.Helper()
	apitest.WantStatus(t, "register a task plan", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("work", nil)}}), http.StatusOK)
	attempt, receipt := uuid.NewString(), uuid.NewString()
	rig.SeedAttempt(t, "work", attempt, receipt, `{"repository":"`+apitest.CloseRepo+`","number":70}`)
	apitest.SeedExec(t, rig.Database, "the defect", `insert into workflow_task_defects (issue_key, attempt, receipt) values ($1, $2, $3)`, rig.Issue, attempt, receipt)
	return receipt
}

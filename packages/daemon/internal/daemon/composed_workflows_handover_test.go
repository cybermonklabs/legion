//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	handoverStartFailure = "the reviewer process could not start"
	handoverTakingRepo   = "acme/coordinator"
	handoverDueDate      = "2030-01-01"
	handoverDefectText   = "The text report drops empty index entries."
)

type composedHandoverRig struct {
	*composedTakeover
	repo    *githubtest.GitRepo
	hub     *httptest.Server
	pods    *handoverRuntime
	board   *store.Pool
	notices *noticeListener
}

type handoverRuntime struct {
	*fake.Runtime
	mu sync.Mutex
}

func (r *handoverRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case spec.Role == claim.RoleReviewer:
		r.ScriptSpawn(fake.SpawnResult{Err: errors.New(handoverStartFailure)})
	case spec.Issue != "":
		pod := "sandbox-" + strings.ToLower(spec.Issue)
		r.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
			Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation(pod, spec.Generation),
			Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: pod, PodUID: pod, Container: runtime.IssuePodContainer, Generation: spec.Generation},
		}})
	}
	return r.Runtime.Spawn(ctx, spec)
}

func composedHandover(t *testing.T) {
	base, upgrade := newComposedTakeover(t)
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	// Admission reads the receiving repository's default branch before it starts the architect.
	receivingRepo := githubtest.GitRepository(t, "acme", "coordinator", "main")
	upstream, err := url.Parse(base.github)
	if err != nil {
		t.Fatal(err)
	}
	otherGitHubCalls := httputil.NewSingleHostReverseProxy(upstream)
	hub := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/repos/acme/widgets/pulls/") && strings.HasSuffix(req.URL.Path, "/reviews") {
			_, _ = fmt.Fprint(w, "[]")
			return
		}
		if repo.Handler(w, req) || receivingRepo.Handler(w, req) {
			return
		}
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/repos/"+handoverTakingRepo+"/contents/.legion/roles/") {
			http.NotFound(w, req)
			return
		}
		otherGitHubCalls.ServeHTTP(w, req)
	}})
	base.github = hub.URL
	notices := newNoticeListener()
	listener := httptest.NewServer(notices)
	t.Cleanup(listener.Close)
	base.cfg.EnvoyURL = listener.URL
	board, err := store.Open(t.Context(), base.scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(board.Close)
	pods := &handoverRuntime{Runtime: fake.NewRuntime()}
	pods.InPod = true
	tune := base.tune
	base.tune = func(o *overrides) {
		tune(o)
		// Restart the daemon, not the worker processes it supervises.
		o.runtime = fakeRuntime(pods, &built{}).runtime
	}
	base.cfg.LaunchFailureLimit = 1
	base.restart()
	r := &composedHandoverRig{composedTakeover: base, repo: repo, hub: hub, pods: pods, board: board.Pool(), notices: notices}
	taker := r.admitCLI("Coordinator", "--repo", handoverTakingRepo)
	r.openTakeoverGate(taker)
	takingRepo := r.dispatchIssueSnapshot(taker)["resolved_repo"]
	if takingRepo != handoverTakingRepo {
		t.Fatalf("taking tree %s resolves to %v, want %s", taker, takingRepo, handoverTakingRepo)
	}
	parked := r.handoverIndependent(taker)
	live := r.handoverLive(taker)
	composedCapture(t, "handover-complete.json", map[string]any{
		"case": "handover", "complete": true, "upgraded": upgrade, "taking_tree": taker, "taking_repo": takingRepo,
		"rows": map[string]any{"independent": parked, "live-manager": live},
	})
}

func (r *composedHandoverRig) admitCLI(title string, issueArgs ...string) string {
	r.t.Helper()
	// The shared admission helper looks up the architect's launch in the runtime used at boot.
	r.rt = r.pods.Runtime
	key := r.composedTakeover.admitCLI(title, issueArgs...)
	r.notices.holds(string(r.architectToken(key)), r.architects[key].session)
	return key
}

func handoverTask(key, task, steps string, needs ...string) string {
	var refs []string
	for _, need := range needs {
		refs = append(refs, "dispatch://"+key+"/artifact/plan-md#b-"+need)
	}
	attributes := "#" + task
	if len(refs) != 0 {
		attributes += fmt.Sprintf(` needs=%q`, strings.Join(refs, " "))
	}
	return fmt.Sprintf(":::plan_task{%s steps=%q}\nDeliver the %s task.\n:::\n", attributes, steps, task)
}

func (r *composedHandoverRig) register(grant, key, artifact string, version int) (int, []byte) {
	r.t.Helper()
	return r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant, Issue: key, ArtifactID: artifact, Version: version,
	}, false)
}

func (r *composedHandoverRig) initialPlan(key string, tasks ...string) string {
	r.t.Helper()
	artifact := r.writeTakeoverPlan(key, key, strings.Join(tasks, "\n"))
	status, body := r.register(r.grant(key), key, artifact, 1)
	var answer api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Plan.Version != 1 || len(answer.Plan.Tasks) != len(tasks) {
		r.t.Fatalf("register the independent plan of %s = %d %s, want version 1 with %d tasks", key, status, body, len(tasks))
	}
	r.openTakeoverGate(key)
	return artifact
}

func (r *composedHandoverRig) handoverIndependent(taker string) map[string]any {
	t := r.t
	t.Helper()
	key := r.admitCLI("Indexer", "--due-date", handoverDueDate)
	artifact := r.initialPlan(key, handoverTask(key, "retained", "implementer tester reviewer"),
		handoverTask(key, "unclaimed", "implementer tester", "retained"),
		handoverTask(key, "publish", "implementer tester", "unclaimed"))
	implementer := r.workerFor(key, "retained", 1)
	implementation := r.takeStep(implementer, "retained", 1)
	commit := r.pushWork(key, implementation)
	r.completeStep(implementer, implementation, commit, "implement", "")
	tester := r.workerFor(key, "retained", 2)
	tested := r.takeStep(tester, "retained", 2)
	r.completeStep(tester, tested, commit, "test", "pass")
	failed := r.roleToken(key, claim.RoleReviewer)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the next step's reviewer launch to fail", func() bool {
		return r.count(`select count(*) from claims where token = $1 and state = 'failed'`, failed) == 1 &&
			r.count(`select count(*) from plan_tasks where issue = $1 and task = 'retained' and position = 3 and state = 'held'`, key) == 1
	})
	if f := r.d.claim(failed); f.Locator != nil || !strings.Contains(f.LastStartFailure, handoverStartFailure) {
		t.Fatalf("the held reviewer did not fail to start: %+v", f)
	}
	verdict := r.awaitStep(key, "retained", 2, tester.session, "passed")
	failedStep := r.attempt(key, "retained", 3)
	if failedStep.ID == "" || failedStep.Starts != 1 || failedStep.Claim != failed {
		t.Fatalf("the failed reviewer has no original step attempt: %+v", failedStep)
	}
	old := r.architects[key].session
	writer := cliShell{t: t, dir: t.TempDir(), base: r.baseURL, session: old, token: r.scratch.token}
	r.cli(writer, "ask", "--issue", key, "--question", "Which report format should the indexer publish?",
		"--option", "Text: Publish a text report.", "--option", "JSON: Publish a structured report.")
	r.quiet(key)
	asks := r.asks(key)
	if len(asks) != 1 || asks[0].ID == "" || asks[0].Kind != "question" || asks[0].State != "open" {
		t.Fatalf("the independent workflow has no pending question: %+v", asks)
	}
	if issue := r.record(key); issue.Tree != key || intake.ParentKey(issue.Parent) != "" || issue.Generation == 0 {
		t.Fatalf("the source did not run as a root of its own: %+v", issue)
	}
	r.moveByPerson(key, "backlog")
	r.cleaned(key)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the old architect's claim to end in Dispatch and the daemon", func() bool {
		return len(r.holders(key)) == 0 && r.count(`select count(*) from claims where issue = $1 and not retired`, key) == 0
	})
	r.notices.mu.Lock()
	delete(r.notices.holders, string(r.architectToken(key)))
	r.notices.mu.Unlock()
	r.quiet(key)
	generation := r.record(key).Generation
	if r.count(`select count(*) from plan_tasks where issue = $1 and generation = $2 and plan_version = 1`, key, generation) != 3 ||
		r.count(`select count(*) from plan_tasks where issue = $1 and generation = $2 and task = 'retained' and position = 3`, key, generation) != 1 ||
		r.count(`select count(*) from plan_tasks where issue = $1 and generation = $2 and task = 'unclaimed' and position = 0`, key, generation) != 1 ||
		r.count(`select count(*) from step_starts where issue = $1 and task = 'unclaimed'`, key) != 0 ||
		r.repo.Head(t, implementation.branch) != commit || !reflect.DeepEqual(asks, r.asks(key)) {
		t.Fatal("the retained plan, failed position, unclaimed task, branch and pending question must all exist before handover")
	}
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().PutDefect(ctx, tx, record.Defect{
			Issue: key, Generation: generation, Kind: record.DefectKindDefect, Text: handoverDefectText,
			Role: claim.RoleTester, Head: commit, ReportedAt: time.Now(),
		})
		return err
	}); err != nil {
		t.Fatalf("seed a defect on %s: %v", key, err)
	}
	before := r.savedWork(key)
	if before.issue["repo"] != nil || before.issue["resolved_repo"] != liveRepo {
		t.Fatalf("independent issue %s must inherit %s from its project: repo=%v resolved_repo=%v", key, liveRepo, before.issue["repo"], before.issue["resolved_repo"])
	}
	rankRevision, ok := before.issue["rank_revision"].(float64)
	if !ok {
		t.Fatalf("independent issue %s has no numeric rank revision: %v", key, before.issue["rank_revision"])
	}
	if before.issue["due_date"] != handoverDueDate || len(before.defects) != 1 || before.defects[0].ID == 0 ||
		before.defects[0].Text != handoverDefectText || before.defects[0].Head != commit || !before.defects[0].Open() {
		t.Fatalf("independent issue %s has no due date or open defect: %+v", key, before)
	}
	op := uuid.NewString()
	r.reserve(key, taker, taker, op)
	r.settledHandover(key, op)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the independent workflow's environment to join its new parent", func() bool {
		current := r.record(key)
		return current.Tree == taker || current.Generation != before.generation
	})
	r.dispatchRowsDone(key)
	after := r.savedWork(key)
	if got := after.issue["resolved_repo"]; got != liveRepo {
		t.Fatalf("handover inherited repository: %s resolved to %v after reparenting, want %s", key, got, liveRepo)
	}
	want := before
	want.issue = maps.Clone(before.issue)
	// Dispatch pins the inherited repository when the new parent resolves elsewhere.
	want.issue["repo"] = liveRepo
	// Reparenting changes a delivery-rank input, not the issue's rank.
	want.issue["rank_revision"] = rankRevision + 1
	// The source's documents stay attached, but none holds the receiving tree's gate.
	gates, ok := before.issue["design_gates"].([]any)
	if !ok || len(gates) != 1 {
		t.Fatalf("the independent issue has no single registered design gate: %v", before.issue["design_gates"])
	}
	spec, ok := gates[0].(map[string]any)
	if !ok || spec["step"] != "spec" || spec["holds"] != true {
		t.Fatalf("the independent issue's spec did not hold its own tree's gate: %v", gates[0])
	}
	published := maps.Clone(spec)
	published["holds"] = false
	want.issue["design_gates"] = []any{published}
	r.expectSavedWork(key, want, after, taker)
	receipt := r.expectManager(key, taker, taker, op, before.generation, false)
	if after := r.awaitStep(key, "retained", 2, tester.session, "passed"); after.ID != verdict.ID || after.EndCommit != verdict.EndCommit {
		t.Fatalf("handover preservation: saved position, branch, attempt or verdict changed on %s: before %+v, after %+v", key, verdict, after)
	}
	return map[string]any{"issue": key, "operation": op, "receipt_event": receipt.ID, "generation": generation,
		"old_manager_session": old, "parent": taker, "plan": artifact, "plan_version": 1, "unclaimed_task": "unclaimed",
		"failed_task": "retained", "failed_place": 3, "failed_step": failedStep.ID, "branch": implementation.branch, "commit": commit,
		"tester_verdict_step": verdict.ID, "question": asks[0].ID, "defect": after.defects[0],
		"dispatch_issue_before": before.issue, "dispatch_issue_after": after.issue}
}

func (r *composedHandoverRig) handoverLive(taker string) map[string]any {
	t := r.t
	t.Helper()
	parent := r.createCLI("Distribution")
	key := r.admitCLI("Compressor", "--parent", parent)
	artifact := r.initialPlan(key, handoverTask(key, "reviewable", "implementer tester acceptance:owner"),
		handoverTask(key, "continuing", "implementer:continuing tester:verifycontinuing"),
		handoverTask(key, "integration", "implementer tester", "reviewable", "continuing"))
	first := r.workerFor(key, "reviewable", 1)
	implemented := r.takeStep(first, "reviewable", 1)
	reviewableCommit := r.pushWork(key, implemented)
	r.completeStep(first, implemented, reviewableCommit, "implement", "")
	reviewableTester := r.workerFor(key, "reviewable", 2)
	r.completeStep(reviewableTester, r.takeStep(reviewableTester, "reviewable", 2), reviewableCommit, "test", "pass")
	worker := r.workerFor(key, "continuing", 1)
	working := r.takeStep(worker, "continuing", 1)
	attempt := r.attempt(key, "continuing", 1)
	if attempt.ID == "" || attempt.Claim != worker.launch.Claim || attempt.Starts != 1 || attempt.Run != "open" ||
		r.count(`select count(*) from plan_tasks where issue = $1 and task = 'reviewable' and state = 'running' and position = 3`, key) != 1 {
		t.Fatalf("the live source must have a first running attempt and an acceptance ready for sign-off: %+v", attempt)
	}
	pod := r.d.claim(worker.launch.Claim).Locator
	if pod == nil || pod.Sandbox == nil || pod.Sandbox.PodUID == "" {
		t.Fatal("the continuing worker has no pod before handover")
	}
	old := r.architects[key].session
	oldTopic := notify.RoleTopicPrefix + string(r.architectToken(key))
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the acceptance to reach the original architect before handover", func() bool {
		return r.count(`select count(*) from step_starts where issue = $1 and task = 'reviewable' and place = 3 and owner_told_session = $2`, key, old) == 1
	})
	writer := cliShell{t: t, dir: t.TempDir(), base: r.baseURL, session: old, token: r.scratch.token}
	ref := "dispatch://" + key + "/artifact/plan-md#b-"
	ops, err := json.Marshal([]map[string]any{
		{"op": "insert", "after": "end", "markdown": handoverTask(key, "added", "implementer:added tester:verifyadded acceptance:owner", "continuing")},
		{"op": "retype", "block": "integration", "type": "plan_task", "attributes": map[string]any{
			"needs": []string{ref + "reviewable", ref + "continuing", ref + "added"}, "steps": "implementer tester",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := r.cli(writer, "doc-edit", "--issue", key, "--artifact", artifact, "--ops-json", string(ops)); !strings.Contains(out, "(version 2)") {
		t.Fatalf("the later plan document did not reach version 2: %s", out)
	}
	r.quiet(key)
	before := r.savedWork(key)
	issue, events, holders, recorded := r.issue(key), r.issueEvents(key), r.holders(key), r.record(key)
	claimsBefore := r.refusedClaims(key)
	if issue.Parent == nil || *issue.Parent != parent || recorded.Tree != key || !hasTakeoverArchitect(holders, old) ||
		before.version != 1 || before.generation != attempt.Generation ||
		r.count(`select count(*) from take_ins where issue = $1`, key) != 0 {
		t.Fatal("the live row did not reach a live manager, selected plan and unchanged root parent")
	}
	op := uuid.NewString()
	r.receipts.hold(key, record.OutboxKindTakeIn)
	status, body := r.requestHandover(key, taker, "", op)
	if reservations := r.count(`select count(*) from take_ins where issue = $1`, key); reservations != 0 {
		if status == http.StatusOK && reservations == 1 &&
			r.count(`select count(*) from take_ins where issue = $1 and tree = $2 and operation = $3 and kind = 'takeover' and state = 'pending'`,
				key, taker, op) == 1 {
			t.Fatalf("handover acknowledgement: a live manager without acknowledgement did not prevent reservation: %d %s", status, body)
		}
		t.Fatalf("unacknowledged takeover left %d unexpected reservation rows: %d %s", reservations, status, body)
	}
	if status != http.StatusConflict || !strings.Contains(string(body), "TAKE_IN_HELD") || !strings.Contains(string(body), old) {
		t.Fatalf("unacknowledged takeover did not name its live holder with 409 TAKE_IN_HELD: %d %s", status, body)
	}
	if !reflect.DeepEqual(issue, r.issue(key)) || !reflect.DeepEqual(events, r.issueEvents(key)) ||
		!reflect.DeepEqual(holders, r.holders(key)) || !reflect.DeepEqual(recorded, r.record(key)) ||
		r.refusedClaims(key) != claimsBefore {
		t.Fatal("refusing the unacknowledged handover changed the issue, events, claims or daemon record")
	}
	r.expectSavedWork(key, before, r.savedWork(key), key)

	firstRevision := uint64(0)
	status, body = r.d.request(http.MethodPost, "/legion/v1/children/acknowledge-takeover", api.AcknowledgeTakeoverRequest{
		GrantID: r.grant(key), Issue: key, Tree: taker, Operation: op, Revision: &firstRevision,
	}, false)
	var ack api.AcknowledgeTakeoverResponse
	if status != http.StatusOK || json.Unmarshal(body, &ack) != nil || ack.Operation != op || ack.State != "acknowledged" {
		t.Fatalf("acknowledge-takeover of %s = %d %s", key, status, body)
	}
	r.reserve(key, taker, "", op)
	var row int64
	if err := r.pool.QueryRow(t.Context(), `select id from outbox where issue = $1 and kind = 'take_in' and payload->>'operation' = $2 and lease_token = ''`, key, op).Scan(&row); err != nil {
		t.Fatalf("the pre-commit restart has no held takeover row: %v", err)
	}
	r.restart()
	if r.count(`select count(*) from outbox where id = $1 and lease_token = ''`, row) != 1 ||
		r.count(`select count(*) from take_ins where operation = $1 and state = 'pending'`, op) != 1 ||
		r.count(`select count(*) from issue_managers where issue = $1`, key) != 0 || len(r.takeInEvents(key)) != 0 {
		t.Fatal("the first restart did not leave the takeover pending before the ownership commit")
	}
	r.expectSavedWork(key, before, r.savedWork(key), key)
	oldNotices := len(r.notices.acceptedOn(oldTopic))
	r.notices.mu.Lock()
	noticeMark := len(r.notices.accepted)
	r.notices.mu.Unlock()
	if oldNotices == 0 {
		t.Fatal("the notice listener recorded no delivery to the original architect before handover")
	}
	r.loseFinish.Store(true)
	r.receipts.release(key)
	r.settledHandover(key, op)
	testwait.Eventually(t, "the takeover to commit and lose the outbox finish", func() bool { return r.lostRow.Load() == row })
	after := r.savedWork(key)
	r.expectSavedWork(key, before, after, key)
	receipt := r.expectManager(key, taker, parent, op, before.generation, true)
	r.replay(key)
	r.waitOutboxGone(row)
	if replay := r.expectManager(key, taker, parent, op, before.generation, true); !reflect.DeepEqual(receipt, replay) {
		t.Fatalf("replay replaced handover receipt %d with %d", receipt.ID, replay.ID)
	}
	status, body = r.register(r.grant(key), key, artifact, 2)
	oldPlanCode := oldManagerRefusal(status, body)
	if oldPlanCode == "" {
		t.Fatalf("handover management fence: the old manager's late register_plan was not refused: %d %s", status, body)
	}
	oldPlanStatus := status
	status, body = r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{
		GrantID: r.grant(key), Issue: key, Task: "reviewable",
	}, false)
	oldSignOffCode := oldManagerRefusal(status, body)
	if oldSignOffCode == "" {
		t.Fatalf("the old manager's late sign_off was not refused: %d %s", status, body)
	}
	oldSignOffStatus := status
	r.expectSavedWork(key, before, r.savedWork(key), key)
	if got := len(r.notices.acceptedOn(oldTopic)); got != oldNotices {
		t.Fatalf("the old architect received %d notices after the held handover was released", got-oldNotices)
	}
	if c := r.d.claim(worker.launch.Claim); c.State != string(supervise.StateWorking) || c.Session != worker.session || !reflect.DeepEqual(c.Locator, pod) {
		t.Fatalf("handover stopped or replaced the continuing worker before completion: %+v", c)
	}

	r.connectWorker(worker, true)
	commit := r.pushWork(key, working)
	r.completeStep(worker, working, commit, "implement", "")
	finished := r.awaitStep(key, "continuing", 1, worker.session, "passed")
	if got := r.attempt(key, "continuing", 1); finished.ID != attempt.ID || got.ID != attempt.ID || got.Claim != attempt.Claim ||
		got.Generation != attempt.Generation || got.Starts != attempt.Starts || got.Entry != attempt.Entry || got.Run != "ended" || got.EndCommit != commit {
		t.Fatalf("the original worker did not complete its original attempt: before %+v, after %+v, Dispatch %+v", attempt, got, finished)
	}
	if r.record(key).Tree != key {
		t.Fatal("the environment moved with the reviewable task's acceptance still open")
	}
	continuingTester := r.workerFor(key, "continuing", 2)
	r.completeStep(continuingTester, r.takeStep(continuingTester, "continuing", 2), commit, "test", "pass")
	status, body = r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
		GrantID: r.grant(taker), Issue: key, Task: "reviewable",
	}, false)
	if status != http.StatusOK {
		t.Fatalf("the new manager could not stop the pending acceptance: %d %s", status, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the environment to follow management after the last worker finishes", func() bool {
		return r.record(key).Tree == taker && r.count(`select count(*) from issue_managers where issue = $1`, key) == 0
	})
	r.expectManager(key, taker, parent, op, before.generation, false)
	if current := r.record(key); current.Generation != before.generation {
		t.Fatalf("the environment move changed generation %d to %d", before.generation, current.Generation)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the former architect's process to stop", func() bool {
		state := r.d.claim(r.architectToken(key)).State
		return state == string(supervise.StateSuspended) || state == string(supervise.StateRetired)
	})
	status, body = r.workerGrant(r.architects[key].launch, old, r.architects[key].secret)
	if status != http.StatusForbidden || !strings.Contains(string(body), "INVALID_SESSION_SECRET") {
		t.Fatalf("the old manager could mint a grant after its claim ended: %d %s", status, body)
	}
	r.notices.mu.Lock()
	delete(r.notices.holders, string(r.architectToken(key)))
	r.notices.mu.Unlock()

	if r.count(`select coalesce(max(version), 0) from issue_plans where issue = $1 and generation = $2`, key, before.generation) != 1 {
		t.Fatal("the original plan was not in force until the new manager registered version 2")
	}
	status, body = r.register(r.grant(taker), key, artifact, 2)
	var plan api.PlanRegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &plan) != nil || plan.Plan.Version != 2 ||
		plan.Plan.Added == nil || !slices.Equal(*plan.Plan.Added, []string{"added"}) {
		t.Fatalf("the new manager did not register a later version with its added task: %d %s", status, body)
	}
	addedWorker := r.workerFor(key, "added", 1)
	addedStep := r.takeStep(addedWorker, "added", 1)
	added := r.attempt(key, "added", 1)
	if added.ID == "" || added.Generation != before.generation || added.Version != 2 || added.Starts != 1 {
		t.Fatalf("the added task started outside version 2 of the original generation: %+v", added)
	}
	// Hold the notice at the listener until the daemon brings its role's new holder up.
	r.notices.refuseFirstOf(oldTopic, noticeSummary(record.OwnerStepNotice, key), 100)
	addedCommit := r.pushWork(key, addedStep)
	r.completeStep(addedWorker, addedStep, addedCommit, "implement", "")
	addedTester := r.workerFor(key, "added", 2)
	r.completeStep(addedTester, r.takeStep(addedTester, "added", 2), addedCommit, "test", "pass")
	fresh := r.freshArchitect(key, taker, old)
	r.notices.mu.Lock()
	direct := slices.Clone(r.notices.accepted[noticeMark:])
	r.notices.mu.Unlock()
	for _, n := range direct {
		if strings.HasPrefix(n.Topic, "notifications.agent.") && strings.HasSuffix(n.Topic, "."+old) {
			t.Fatalf("a notice after handover was addressed to the old architect session %s: %s", old, n.Message)
		}
	}
	return map[string]any{"issue": key, "operation": op, "receipt_event": receipt.ID, "generation": before.generation, "parent": parent,
		"old_manager_session": old, "worker_session": worker.session, "worker_claim": worker.launch.Claim, "pod": pod.Sandbox.PodUID,
		"continuing_step": attempt.ID, "attempt": attempt.Starts, "commit": commit, "plan": artifact, "added_step": added.ID,
		"new_architect_session": fresh,
		"dispatch_issue_before": before.issue, "dispatch_issue_after": after.issue,
		"outbox_replayed": row, "ownership_revision": 1,
		"old_plan_status": oldPlanStatus, "old_plan_code": oldPlanCode,
		"old_sign_off_status": oldSignOffStatus, "old_sign_off_code": oldSignOffCode}
}

// oldManagerRefusal returns the ownership refusal code while the former architect's grant is valid.
func oldManagerRefusal(status int, body []byte) string {
	var failure api.Failure
	if status != http.StatusForbidden || json.Unmarshal(body, &failure) != nil {
		return ""
	}
	switch failure.Code {
	case "ISSUE_OUTSIDE_TREE", "ISSUE_NOT_OWNED":
		return failure.Code
	default:
		return ""
	}
}

func (r *composedHandoverRig) freshArchitect(key, tree, old string) string {
	t := r.t
	t.Helper()
	token := r.architectToken(key)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the added task to reach its own architect's acceptance", func() bool {
		return r.count(`select count(*) from step_starts where issue = $1 and task = 'added' and place = 3 and claim = $2 and run = 'open'`, key, token) == 1
	})
	var launch runtime.SpawnSpec
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the taken issue to start its architect for acceptance", func() bool {
		for _, c := range slices.Backward(r.pods.Calls()) {
			if c.Spec.Claim == token && c.Spec.BootToken != r.architects[key].launch.BootToken && (c.Method == "Spawn" || c.Method == "Resume") {
				launch = c.Spec
				return true
			}
		}
		return false
	})
	if launch.ResumeSession != "" || launch.ResumeSessionID != "" || launch.ResumeSessionFile != "" {
		t.Fatalf("handover fresh architect: the taken issue's next architect start resumed the old session %s", old)
	}
	fresh := "ses_" + string(token) + "_next"
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: fresh, OmpSessionFile: sessionFile(fresh), AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	var registration claim.RegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &registration) != nil {
		t.Fatalf("register the taken issue's next architect = %d %s", status, body)
	}
	r.architects[key] = rigArchitect{launch: launch, session: fresh, secret: registration.Secret}
	r.notices.holds(string(token), fresh)
	r.notices.refuseFirstOf(notify.RoleTopicPrefix+string(token), noticeSummary(record.OwnerStepNotice, key), 0)
	r.ready(key)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "acceptance of the added task to reach the fresh architect", func() bool {
		return r.count(`select count(*) from step_starts where issue = $1 and task = 'added' and place = 3 and owner_told_session = $2`, key, fresh) == 1
	})
	if c := r.d.claim(token); c.Session != fresh || c.Session == old || c.Tree != tree {
		t.Fatalf("the new architect belongs to the wrong session or environment: %s, %+v", tree, c)
	}
	if r.count(`select count(*) from step_starts where issue = $1 and task = 'added' and owner_told_session = $2`, key, old) != 0 {
		t.Fatal("the old architect received the added task's acceptance")
	}
	return fresh
}

func (r *composedHandoverRig) requestHandover(key, taker, parent, op string) (int, []byte) {
	r.t.Helper()
	return r.d.request(http.MethodPost, takeInPath, api.TakeInRequest{
		GrantID: r.grant(taker), Issue: key, Parent: parent, Operation: op,
	}, false)
}

func (r *composedHandoverRig) reserve(key, taker, parent, op string) {
	r.t.Helper()
	status, body := r.requestHandover(key, taker, parent, op)
	var answer api.TakeInResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Operation != op || answer.Kind != record.TakeInKindTakeover {
		r.t.Fatalf("take_in of planned workflow %s = %d %s, want takeover %s", key, status, body, op)
	}
}

func (r *composedHandoverRig) settledHandover(key, op string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the takeover receipt to settle for "+key, func() bool {
		var state, refusal string
		if err := r.pool.QueryRow(r.t.Context(), `select state, refusal_message from take_ins where operation = $1`, op).Scan(&state, &refusal); err != nil {
			r.t.Fatal(err)
		}
		if state == "refused" {
			r.t.Fatalf("Dispatch refused planned handover of %s: %s", key, refusal)
		}
		return state == "taken" && len(r.takeInEvents(key)) == 1
	})
	r.quiet(key)
}

func (r *composedHandoverRig) expectManager(key, tree, parent, op string, gen uint64, workerRunning bool) scratchEvent {
	r.t.Helper()
	receipts := r.takeInEvents(key)
	overlay := 0
	if workerRunning {
		overlay = 1
	}
	if len(receipts) != 1 || r.count(`select count(*) from issue_managers where issue = $1`, key) != overlay ||
		r.count(`select count(*) from issue_managers where issue = $1 and tree = $2 and operation = $3`, key, tree, op) != overlay ||
		r.count(`select count(*) from take_ins where issue = $1`, key) != 1 ||
		r.count(`select count(*) from take_ins
			where issue = $1 and tree = $2 and operation = $3 and kind = 'takeover' and state = 'taken' and (moved->>issue)::bigint = $4`, key, tree, op, gen) != 1 ||
		r.dispatchCount(`select count(*) from issue_managers where issue_key = $1 and tree = $2 and authority_parent = $2 and revision = 1 and operation = $3`, key, tree, op) != 1 {
		r.t.Fatalf("%s does not have one settled managing owner %s at the original generation %d", key, tree, gen)
	}
	var event struct {
		Receipt struct {
			Operation string `json:"operation"`
			Tree      string `json:"tree"`
			Kind      string `json:"kind"`
			Revision  uint64 `json:"revision"`
		} `json:"taken_in"`
	}
	if err := json.Unmarshal(receipts[0].Payload, &event); err != nil || event.Receipt.Operation != op ||
		event.Receipt.Tree != tree || event.Receipt.Kind != "takeover" || event.Receipt.Revision != 1 {
		r.t.Fatalf("%s's only receipt is not for its managing owner: %s", key, receipts[0].Payload)
	}
	shown := r.issue(key)
	if shown.Parent == nil && parent != "" || shown.Parent != nil && *shown.Parent != parent || intake.ParentKey(r.record(key).Parent) != parent {
		r.t.Fatalf("%s's Dispatch and daemon parents do not match %q: Dispatch %+v, daemon %+v", key, parent, shown, r.record(key).Parent)
	}
	return receipts[0]
}

type handoverSavedWork struct {
	generation uint64
	version    int
	tree       string
	tasks      string
	attempts   string
	branches   string
	verdicts   string
	asks       []scratchAsk
	claims     string
	launches   int
	checkPass  int
	issue      map[string]any
	defects    []record.Defect
}

func (r *composedHandoverRig) savedWork(key string) handoverSavedWork {
	r.t.Helper()
	i := r.record(key)
	read := func(query string) string {
		r.t.Helper()
		var data string
		if err := r.pool.QueryRow(r.t.Context(), query, key).Scan(&data); err != nil {
			r.t.Fatal(err)
		}
		return data
	}
	refs := (fixturegit.Runner{TB: r.t, Env: fixtureenv.Isolated(r.t.TempDir())}).Run(r.repo.Dir(), "git", "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/")
	if refs == "" {
		r.t.Fatal("read no branches of the fixture repository")
	}
	launches := 0
	for _, call := range r.pods.Calls() {
		switch call.Method {
		case "Spawn", "Resume", "ReplacePod", "ReplaceIssuePod", "ReplaceRoundPodAtLaunch":
			launches++
		}
	}
	defects, err := store.ReadOnly(r.t.Context(), r.pool, "read the defects of "+key, func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
		return record.NewStore().Defects(ctx, tx, key)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return handoverSavedWork{
		generation: i.Generation, tree: i.Tree, branches: refs, launches: launches, asks: r.asks(key),
		issue: r.dispatchIssueSnapshot(key), defects: defects,
		version: r.count(`select coalesce(max(version), 0) from issue_plans where issue = $1 and generation = $2`, key, i.Generation),
		tasks: read(`select coalesce(jsonb_agg(jsonb_build_array(generation, task, block_id, state, position, running_kind, branch, passed_head, hold_reason, needs, plan_version)
			order by generation, task), '[]')::text from plan_tasks where issue = $1`),
		attempts: read(`select coalesce(jsonb_agg(jsonb_build_array(generation, task, kind, place, starts, claim, entry, run, record->>'id', start_commit, end_commit)
			order by generation, task, kind, place, starts), '[]')::text from step_starts where issue = $1`),
		verdicts: read(`select coalesce(jsonb_agg(jsonb_build_array(role, step_task, step_place, verdict, handoff_commit, handoff_session)
			order by step_task, step_place, role), '[]')::text from phases where issue = $1 and verdict <> ''`),
		claims:    read(`select coalesce(jsonb_agg(token order by token), '[]')::text from claims where issue = $1`),
		checkPass: r.dispatchCount(`select count(*) from check_results where verdict = 'pass'`),
	}
}

func (r *composedHandoverRig) dispatchIssueSnapshot(key string) map[string]any {
	r.t.Helper()
	var issue map[string]any
	dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key, nil, &issue, asPerson)
	if issue["key"] != key {
		r.t.Fatalf("Dispatch issue snapshot read %v, want %s", issue["key"], key)
	}
	delete(issue, "parent")
	delete(issue, "last_seq")
	delete(issue, "updated_at")
	// The issue detail labels approvals by their place in the current tree's gate.
	// Losing that label on reparenting does not change the document or approval.
	if gate, ok := issue["approval_gate"].([]any); ok {
		for _, entry := range gate {
			if approval, ok := entry.(map[string]any); ok {
				delete(approval, "step")
			}
		}
	}
	return issue
}

func (r *composedHandoverRig) expectSavedWork(key string, want, got handoverSavedWork, tree string) {
	r.t.Helper()
	if want.generation != got.generation || got.tree != tree || want.version != got.version ||
		want.tasks != got.tasks || want.attempts != got.attempts || want.branches != got.branches || want.verdicts != got.verdicts {
		r.t.Fatalf("handover preservation: saved position, branch, attempt or verdict changed on %s\nwant %+v\ngot  %+v", key, want, got)
	}
	if !reflect.DeepEqual(want.asks, got.asks) || want.claims != got.claims || want.launches != got.launches || want.checkPass != got.checkPass {
		r.t.Fatalf("handover changed the questions or claims, launched a process or pod, or created a check pass on %s\nwant %+v\ngot  %+v", key, want, got)
	}
	if !reflect.DeepEqual(want.issue, got.issue) {
		r.t.Fatalf("handover changed preserved Dispatch fields on %s\nwant %+v\ngot  %+v", key, want.issue, got.issue)
	}
	if !reflect.DeepEqual(want.defects, got.defects) {
		r.t.Fatalf("handover changed the recorded defects on %s\nwant %+v\ngot  %+v", key, want.defects, got.defects)
	}
}

func (r *composedHandoverRig) dispatchCount(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.board.QueryRow(r.t.Context(), query, args...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

type handoverAttempt struct {
	ID             string
	Claim          claim.Token
	Generation     uint64
	Starts, Entry  int64
	Version        int
	Run, EndCommit string
}

func (r *composedHandoverRig) attempt(key, task string, place int) handoverAttempt {
	r.t.Helper()
	var a handoverAttempt
	if err := r.pool.QueryRow(r.t.Context(), `select record->>'id', claim, generation, starts, entry, plan_version, run, end_commit
		from step_starts where issue = $1 and task = $2 and kind = 'step' and place = $3 order by generation desc, starts desc limit 1`,
		key, task, place).Scan(&a.ID, &a.Claim, &a.Generation, &a.Starts, &a.Entry, &a.Version, &a.Run, &a.EndCommit); err != nil {
		r.t.Fatalf("read %s/%s step %d: %v", key, task, place, err)
	}
	return a
}

type handoverDispatchStep struct {
	ID        string `json:"id"`
	Task      string `json:"task"`
	Step      int    `json:"step"`
	Session   string `json:"session"`
	Result    string `json:"result"`
	EndCommit string `json:"end_commit"`
}

func (r *composedHandoverRig) awaitStep(key, task string, place int, session, result string) handoverDispatchStep {
	r.t.Helper()
	var got handoverDispatchStep
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "Dispatch to show "+key+"/"+task+"'s "+result+" step", func() bool {
		var answer struct {
			Tasks []struct{ Steps []handoverDispatchStep } `json:"tasks"`
		}
		dispatchCallAs(r.t, r.baseURL, http.MethodGet, "/api/v1/issues/"+key+"/steps", nil, &answer, asPerson)
		for _, t := range answer.Tasks {
			for _, step := range t.Steps {
				if step.Task == task && step.Step == place && step.Session == session && step.Result == result {
					got = step
					return true
				}
			}
		}
		return false
	})
	return got
}

type handoverWorker struct {
	launch          runtime.SpawnSpec
	session, secret string
	shim            *shim
	prompts         <-chan shimwire.Prompt
	prompt          shimwire.Prompt
}

func (r *composedHandoverRig) workerFor(key, task string, place int) *handoverWorker {
	r.t.Helper()
	var launch runtime.SpawnSpec
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the launch of "+key+"/"+task, func() bool {
		var token claim.Token
		err := r.pool.QueryRow(r.t.Context(), `select coalesce((select claim from step_starts where issue = $1 and task = $2
			and place = $3 and kind = 'step' and run = 'open' limit 1), '')`, key, task, place).Scan(&token)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, call := range r.pods.CallsOf("Spawn") {
			if call.Spec.Claim == token && call.Spec.Issue == key {
				launch = call.Spec
				return true
			}
		}
		return false
	})
	w := &handoverWorker{launch: launch}
	w.session, w.secret = registerLaunch(r.t, r.d, launch)
	r.connectWorker(w, false)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: w.session, Secret: w.secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		r.t.Fatalf("ready of %s = %d %s", launch.Claim, status, body)
	}
	return w
}

func (r *composedHandoverRig) connectWorker(w *handoverWorker, streaming bool) {
	r.t.Helper()
	sh := dialShim(r.t, filepath.Join(r.cfg.StateDir, streamSocket), w.launch.BootToken)
	sh.inTurn.Store(streaming)
	prompts := make(chan shimwire.Prompt, 8)
	w.shim, w.prompts = sh, prompts
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				r.t.Errorf("decode the worker's frame: %v", err)
				return
			}
			var answer shimwire.Frame
			switch f := frame.(type) {
			case shimwire.NegotiateProtocol:
				answer = shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}
			case shimwire.GetState:
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: new(sh.inTurn.Load())})
				answer = shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data}
			case shimwire.Prompt:
				answer = shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}
			default:
				continue
			}
			if err := sh.writer.WriteFrame(answer); err != nil {
				return
			}
			if p, ok := frame.(shimwire.Prompt); ok {
				select {
				case prompts <- p:
				case <-sh.stopping:
					return
				}
			}
		}
	})
}

func (r *composedHandoverRig) takeStep(w *handoverWorker, task string, place int) taskStep {
	r.t.Helper()
	for {
		p := testwait.Receive(r.t, "the worker's step for "+task, w.prompts)
		step, ok := taskStepOf(p)
		if !ok {
			w.shim.send(shimwire.AgentStart{DeliveryID: p.DeliveryID})
			w.shim.send(shimwire.AgentEnd{})
			w.shim.send(shimwire.PromptResult{ID: p.ID, AgentInvoked: true, Status: "completed"})
			continue
		}
		if step.task != task || step.place != place || p.DeliveryID == "" {
			r.t.Fatalf("%s took %s step %d, want %s step %d with a delivery ID", w.launch.Claim, step.task, step.place, task, place)
		}
		w.prompt = p
		w.shim.send(shimwire.AgentStart{DeliveryID: p.DeliveryID})
		id := fmt.Sprintf("task-confirmed:%s:%s", w.launch.Claim, p.DeliveryID)
		testwait.Eventually(r.t, "the worker to confirm its step delivery", func() bool { return r.processed("supervise", id) })
		return step
	}
}

func (r *composedHandoverRig) pushWork(key string, step taskStep) string {
	r.t.Helper()
	if r.repo.Head(r.t, step.branch) == "" {
		r.t.Fatalf("the daemon did not create %s's branch %s", key, step.branch)
	}
	commit := r.repo.Commit(r.t, step.branch, map[string]string{step.task + ".txt": "Work of " + key + "\n"}, key+": implement "+step.task)
	base := "main"
	if named := pullBasePattern.FindStringSubmatch(step.text); named != nil {
		base = named[1]
	}
	payload, err := json.Marshal(map[string]string{"title": key + ": " + step.task, "head": step.branch, "base": base, "body": "Dispatch: " + key})
	if err != nil {
		r.t.Fatal(err)
	}
	resp, err := r.hub.Client().Post(r.hub.URL+"/repos/acme/widgets/pulls", "application/json", strings.NewReader(string(payload)))
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		r.t.Fatalf("open %s's pull request on %s against %s: %s", step.task, step.branch, base, resp.Status)
	}
	var pull struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pull); err != nil || pull.Number == 0 {
		r.t.Fatalf("read the opened pull request for %s: %v", step.task, err)
	}
	opened, err := json.Marshal(map[string]string{
		"action": "opened", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(pull.Number),
		"head_sha": commit, "base_ref": base, "head_ref": step.branch, "head_repo": liveRepo,
		"title": pull.Title, "body": pull.Body, "url": pull.HTMLURL, "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	event := fmt.Sprintf("handover-pull-%d-opened", pull.Number)
	js := workflowJetStream(r.t, os.Getenv(liveNATSURLEnv))
	publishEnvelopeOn(r.t, js, fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(ghrepo.MustParse(liveRepo)), pull.Number), "github", event, string(opened))
	testwait.Eventually(r.t, "the opened pull request to reach the daemon", func() bool { return r.processed("github", event) })
	return commit
}

func (r *composedHandoverRig) refusedClaims(key string) string {
	r.t.Helper()
	var data string
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce(jsonb_agg(to_jsonb(c) order by token), '[]')::text from claims c where issue = $1`, key).Scan(&data); err != nil {
		r.t.Fatal(err)
	}
	return data
}

func (r *composedHandoverRig) workerGrant(launch runtime.SpawnSpec, session, secret string) (int, []byte) {
	r.t.Helper()
	return r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
		SessionID: session, Secret: secret, Tree: launch.Tree, Issue: launch.Issue,
	}, false)
}

func (r *composedHandoverRig) completeStep(w *handoverWorker, step taskStep, commit, phase, verdict string) {
	r.t.Helper()
	key := w.launch.Issue
	status, body := r.workerGrant(w.launch, w.session, w.secret)
	var grant api.GrantResponse
	if status != http.StatusOK || json.Unmarshal(body, &grant) != nil || grant.GrantID == "" {
		r.t.Fatalf("the worker's grant for %s/%s = %d %s", key, step.task, status, body)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: grant.GrantID, Summary: "Completed " + step.task, Commit: commit, Verdict: verdict,
		Report: handoffReport(key, w.session, phase),
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("handoff_complete of %s step %d in %s = %d %s", step.task, step.place, w.session, status, body)
	}
	w.shim.send(shimwire.AgentEnd{})
	w.shim.send(shimwire.PromptResult{ID: w.prompt.ID, AgentInvoked: true, Status: "completed"})
}

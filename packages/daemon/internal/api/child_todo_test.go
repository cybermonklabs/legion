package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// todoRoot is the live tree every set_child_todo of these tests belongs to.
const todoRoot = "LEGION-208"

// recordViews is the state source of these tests: the record route's view of an issue is its
// record's key and phase, with the answer why names for it. The projection that renders the
// real answer is the daemon's, which internal/daemon's tests read.
type recordViews struct {
	why map[string]*WhyView
}

func (v recordViews) Record(ctx context.Context, tx pgx.Tx, key string, _ *runtime.CallerPod) (State, []supervise.Claim, error) {
	recorded, err := record.NewStore().Issue(ctx, tx, key)
	if err != nil || recorded == nil {
		return State{Issues: map[string]Issue{}}, nil, err
	}
	return State{Issues: map[string]Issue{key: {Key: key, Phase: recorded.Phase, Why: v.why[key]}}}, nil, nil
}

func (recordViews) State(context.Context, pgx.Tx) (State, []supervise.Claim, error) {
	return State{}, nil, errors.New("the record views answer one issue's record alone")
}

func (recordViews) ObservedState(context.Context, pgx.Tx) (State, []supervise.Claim, error) {
	return State{}, nil, errors.New("the record views answer one issue's record alone")
}

func (recordViews) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

// childTodoHarness is set_child_todo over the daemon's handler chain: the mirror, the engine and
// admission, over a live tree whose design gate is approved, so a child the route records takes
// its first phase from the waiting line.
func childTodoHarness(t *testing.T, views recordViews) (*harness, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	statuses := &statusRecorder{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log)
	h.serveWith(Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken,
		Controller:    h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{blockers.NewMirror(records, testDispatchProject), engine, admit.New(records, engine, 8, testDispatchProject, log)},
		Dispatch: statuses, State: views, StateTransactions: h.store.Pool(),
	})
	h.recordIssue(record.Issue{Key: todoRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: todoRoot,
		Project: testDispatchProject, Title: todoRoot, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true})
	approved := 1
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: todoRoot, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)}); err != nil {
			return err
		}
		return records.PutGate(ctx, tx, record.DesignGate{Issue: todoRoot, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the live tree: %v", err)
	}
	h.openTree(t, testDispatchProject, todoRoot)
	statuses.issues = map[string]dispatch.Issue{todoRoot: {Key: todoRoot, ResolvedRepo: "acme/widgets", Status: "in_progress"}}
	return h, statuses
}

// childOf is key as Dispatch shows it under parent, at status and sequence 7.
func childOf(key, parent, status string) dispatch.Issue {
	return dispatch.Issue{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: status, Parent: &parent, LastSeq: 7}
}

// setChildTodo posts set_child_todo of issue with architect's grant.
func setChildTodo(t *testing.T, h *harness, architect liveClaim, issue string) *httptest.ResponseRecorder {
	t.Helper()
	return h.request(http.MethodPost, "/legion/v1/children/todo", map[string]any{"grantId": architect.grant(t), "issue": issue}, nil)
}

// answeredTodo is set_child_todo's 200 answer.
func answeredTodo(t *testing.T, recorder *httptest.ResponseRecorder) ChildTodoResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("set_child_todo = %d: %s", recorder.Code, recorder.Body)
	}
	var answer ChildTodoResponse
	decodeInto(t, recorder, &answer)
	return answer
}

// recordedChild is the daemon's record of key, nil where it holds none.
func recordedChild(t *testing.T, h *harness, key string) *record.Issue {
	t.Helper()
	var got *record.Issue
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().Issue(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return got
}

// outboxRows is every outbox row queued on issue, by kind: what the workflow started or told for it.
func outboxRows(t *testing.T, h *harness, issue string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		found, err := tx.Query(ctx, `select kind, count(*) from outbox where issue = $1 group by kind`, issue)
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var kind string
			var count int
			if err := found.Scan(&kind, &count); err != nil {
				return err
			}
			rows[kind] = count
		}
		return found.Err()
	}); err != nil {
		t.Fatalf("read the outbox rows of %s: %v", issue, err)
	}
	return rows
}

// A child Dispatch already shows todo that the daemon never recorded — set todo before its parent
// was recorded, so no todo event of it reached a recorded parent — is recorded from Dispatch's view
// of it with no write, and starts. The same call again changes nothing.
func TestSetChildTodoRecordsAChildDispatchAlreadyShowsTodo(t *testing.T) {
	h, statuses := childTodoHarness(t, recordViews{})
	const child = "LEGION-209"
	statuses.issues[child] = childOf(child, todoRoot, "todo")
	architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)

	if answer := answeredTodo(t, setChildTodo(t, h, architect, child)); answer.Status != "todo" {
		t.Fatalf("set_child_todo answered %+v, want the child at todo", answer)
	}
	recorded := recordedChild(t, h, child)
	if recorded == nil || recorded.Tree != todoRoot || recorded.Phase != phase.Planning || recorded.Generation != 1 || recorded.LastDispatchSeq != 7 {
		t.Fatalf("the child = %#v, want it planning in %s's tree at generation 1, at Dispatch's sequence 7", recorded, todoRoot)
	}
	answeredTodo(t, setChildTodo(t, h, architect, child))
	if again := recordedChild(t, h, child); again.Generation != 1 || again.Phase != phase.Planning {
		t.Fatalf("the child after the second call = %#v, want its one run unchanged", again)
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none: the child is todo already", statuses.writes)
	}
}

// A labelled root that queued in admission before a person made it a child of the tree is adopted
// into the tree under the Dispatch parent the request read, and nothing is written to Dispatch.
func TestSetChildTodoAdoptsARootQueuedBeforeItWasMadeAChild(t *testing.T) {
	h, statuses := childTodoHarness(t, recordViews{})
	const queued = "LEGION-214"
	h.recordIssue(record.Issue{Key: queued, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: queued,
		Project: testDispatchProject, Title: queued, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo",
		HandedOver: true, Rank: "B", LastDispatchSeq: 1})
	shown := childOf(queued, todoRoot, "todo")
	shown.HandedOver, shown.LastSeq = true, 2
	statuses.issues[queued] = shown
	architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)

	answeredTodo(t, setChildTodo(t, h, architect, queued))
	got := recordedChild(t, h, queued)
	if got == nil || got.Tree != todoRoot || got.Parent == nil || *got.Parent != todoRoot || got.Generation != 2 {
		t.Fatalf("%s = %#v, want it adopted into %s's tree under %s at its next generation", queued, got, todoRoot, todoRoot)
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none", statuses.writes)
	}
}

// Each refusal writes nothing and records nothing.
func TestSetChildTodoRefusesAndWritesNothing(t *testing.T) {
	const sub, sibling, parent, child = "LEGION-209", "LEGION-210", "LEGION-211", "LEGION-212"
	for _, tc := range []struct {
		name, issue, code string
		status            int
		bySub, foreign    bool
	}{
		{name: "a sub-architect's sibling", issue: sibling, code: "ISSUE_NOT_OWNED", status: http.StatusForbidden, bySub: true},
		{name: "an unrelated architect", issue: sibling, code: "ISSUE_OUTSIDE_TREE", status: http.StatusForbidden, foreign: true},
		{name: "the tree root", issue: todoRoot, code: "CHILD_REQUIRED", status: http.StatusForbidden},
		{name: "a done child", issue: sibling, code: "CHILD_DONE", status: http.StatusConflict},
		{name: "a child whose parent is not recorded", issue: child, code: "PARENT_NOT_RECORDED", status: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, statuses := childTodoHarness(t, recordViews{})
			h.recordIssue(record.Issue{Key: sub, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: todoRoot, Parent: new(todoRoot),
				Project: testDispatchProject, Title: sub, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress"})
			statuses.issues[sub] = childOf(sub, todoRoot, "in_progress")
			statuses.issues[sibling] = childOf(sibling, todoRoot, "backlog")
			if tc.code == "CHILD_DONE" {
				statuses.issues[sibling] = childOf(sibling, todoRoot, "done")
			}
			statuses.issues[parent] = childOf(parent, todoRoot, "backlog")
			statuses.issues[child] = childOf(child, parent, "backlog")
			architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)
			if tc.bySub {
				architect = newLiveClaimIn(t, h, todoRoot, sub, claim.RoleArchitect)
			}
			if tc.foreign {
				architect = newLiveClaim(t, h, "LEGION-999", claim.RoleArchitect)
			}
			refused(t, setChildTodo(t, h, architect, tc.issue), tc.status, tc.code)
			if len(statuses.writes) != 0 {
				t.Fatalf("Dispatch writes = %#v, want none", statuses.writes)
			}
			if tc.issue != todoRoot {
				if recorded := recordedChild(t, h, tc.issue); recorded != nil {
					t.Fatalf("%s after the refusal = %#v, want no record", tc.issue, recorded)
				}
			}
		})
	}
}

// An architect sets a backlog child of its tree todo: the daemon writes todo in Dispatch at the
// reading the request made, records the child from that write in the same request, and the child
// takes its first phase from the waiting line, with no other call. The same call again writes
// nothing, starts no second run, and answers the child running.
func TestSetChildTodoWritesABacklogChildTodoAndItStartsOnce(t *testing.T) {
	h, statuses := childTodoHarness(t, recordViews{})
	const child = "LEGION-209"
	statuses.issues[child] = childOf(child, todoRoot, "backlog")
	architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)

	first := answeredTodo(t, setChildTodo(t, h, architect, child))
	if first.Issue != child || first.Status != "todo" {
		t.Fatalf("set_child_todo answered %+v, want %s at todo", first, child)
	}
	if want := []statusWrite{{child, "todo", 7}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %#v, want %#v", statuses.writes, want)
	}
	started := recordedChild(t, h, child)
	if started == nil || started.Tree != todoRoot || started.Phase != phase.Planning || started.Generation != 1 {
		t.Fatalf("the child after set_child_todo = %#v, want it in %s's tree, planning, generation 1", started, todoRoot)
	}
	supervised := outboxRows(t, h, child)[string(record.OutboxKindSupervise)]
	if supervised == 0 {
		t.Fatalf("outbox of %s = %v, want its planner's start queued", child, outboxRows(t, h, child))
	}

	again := answeredTodo(t, setChildTodo(t, h, architect, child))
	if !again.Running || again.Why != nil || again.Status != "todo" {
		t.Fatalf("set_child_todo of the started child answered %+v, want it running at todo with no why", again)
	}
	if len(statuses.writes) != 1 {
		t.Fatalf("Dispatch writes after the second call = %#v, want the first alone", statuses.writes)
	}
	if after := recordedChild(t, h, child); after.Generation != started.Generation || after.Phase != started.Phase {
		t.Fatalf("the child after the second call = generation %d, phase %s, want generation %d at %s unchanged",
			after.Generation, after.Phase, started.Generation, started.Phase)
	}
	if rows := outboxRows(t, h, child)[string(record.OutboxKindSupervise)]; rows != supervised {
		t.Fatalf("supervise rows of %s after the second call = %d, want %d: no second start", child, rows, supervised)
	}
}

func TestSetChildTodoRefusesParkedRootsWithoutWriting(t *testing.T) {
	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run(status, func(t *testing.T) {
			h, statuses := childTodoHarness(t, recordViews{})
			const child = "LEGION-209"
			if _, err := h.store.Pool().Exec(context.Background(),
				`update issues set phase = 'done', status = $1, dispatch_status = $1 where key = $2`, status, todoRoot); err != nil {
				t.Fatal(err)
			}
			statuses.issues[todoRoot] = dispatch.Issue{Key: todoRoot, ResolvedRepo: "acme/widgets", Status: status}
			statuses.issues[child] = childOf(child, todoRoot, "backlog")
			architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)

			refused(t, setChildTodo(t, h, architect, child), http.StatusConflict, "TREE_LEFT_WORKFLOW")
			if len(statuses.writes) != 0 || statuses.issues[child].Status != "backlog" {
				t.Fatalf("Dispatch writes = %#v, child status = %q, want no write and backlog", statuses.writes, statuses.issues[child].Status)
			}
			if got := recordedChild(t, h, child); got != nil {
				t.Fatalf("child = %#v, want no record", got)
			}
		})
	}
}

func TestSetChildTodoUnderAcceptedAncestor(t *testing.T) {
	for _, at := range []phase.Phase{phase.Retro, phase.Merging} {
		t.Run(string(at), func(t *testing.T) {
			h, statuses := childTodoHarness(t, recordViews{})
			const parent, child = "LEGION-209", "LEGION-210"
			h.recordIssue(record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: todoRoot, Parent: new(todoRoot), Project: testDispatchProject, Title: parent,
				Phase: at, Generation: 1, Status: "retro", DispatchStatus: "retro"})
			statuses.issues[parent] = childOf(parent, todoRoot, "retro")
			statuses.issues[child] = childOf(child, parent, "backlog")
			architect := newLiveClaimIn(t, h, todoRoot, parent, claim.RoleArchitect)

			answer := answeredTodo(t, setChildTodo(t, h, architect, child))
			if answer.Status != "todo" || statuses.issues[child].Status != "todo" || len(statuses.writes) != 1 {
				t.Fatalf("answer = %+v, child = %+v, writes = %#v; want one todo write", answer, statuses.issues[child], statuses.writes)
			}
			if got := recordedChild(t, h, child); got == nil || got.Tree != todoRoot {
				t.Fatalf("child = %#v, want it recorded in %s", got, todoRoot)
			}
		})
	}
}

func TestRerunChildRefusesOldManagerAfterTransfer(t *testing.T) {
	h, statuses := childTodoHarness(t, recordViews{})
	const child, newParent = "LEGION-209", "LEGION-999"
	h.recordIssue(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: todoRoot, Parent: new(todoRoot), Project: testDispatchProject, Title: child,
		Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})
	statuses.issues[child] = childOf(child, newParent, "backlog")
	statuses.issues[newParent] = dispatch.Issue{Key: newParent, ResolvedRepo: "acme/widgets", Status: "in_progress"}
	architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)

	response := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": child}, nil)
	if response.Code != http.StatusForbidden && response.Code != http.StatusConflict {
		t.Errorf("old manager's rerun = %d: %s, want a refusal", response.Code, response.Body)
	}
	if len(statuses.writes) != 0 || statuses.issues[child].Status != "backlog" {
		t.Errorf("Dispatch writes = %#v, child status = %q, want no write and backlog", statuses.writes, statuses.issues[child].Status)
	}
}

func TestSetChildTodoRefusesAChildInAnotherLiveTree(t *testing.T) {
	h, statuses := childTodoHarness(t, recordViews{})
	const child, foreign = "LEGION-209", "LEGION-999"
	h.recordIssue(record.Issue{Key: foreign, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: foreign, Project: testDispatchProject, Title: foreign, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	h.recordIssue(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: foreign, Parent: new(foreign), Project: testDispatchProject, Title: child,
		Phase: phase.Implementing, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})
	statuses.issues[child] = childOf(child, todoRoot, "backlog")
	architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)

	refused(t, setChildTodo(t, h, architect, child), http.StatusConflict, "CHILD_IN_OTHER_TREE")
	if len(statuses.writes) != 0 || statuses.issues[child].Status != "backlog" {
		t.Fatalf("Dispatch writes = %#v, child status = %q, want no write and backlog", statuses.writes, statuses.issues[child].Status)
	}
}

// The answer for a child that does not run says why, from the record route's own view of it, so
// read_record and set_child_todo say the same.
func TestSetChildTodoAnswersWhyTheChildCannotStart(t *testing.T) {
	const child, blocker = "LEGION-209", "LEGION-300"
	why := &WhyView{State: WhyBlocked, Reason: "It waits on " + blocker + ", which is not done."}
	h, statuses := childTodoHarness(t, recordViews{why: map[string]*WhyView{child: why}})
	issue := childOf(child, todoRoot, "backlog")
	issue.BlockedBy = []string{blocker}
	statuses.issues[child] = issue
	architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)

	answer := answeredTodo(t, setChildTodo(t, h, architect, child))
	if answer.Running || !reflect.DeepEqual(answer.Why, why) {
		t.Fatalf("set_child_todo answered %+v, want it not running and the record's why %+v", answer, why)
	}
}

// release_children's route answers every call 410 ROUTE_REMOVED and writes nothing, with a reason
// that names set_child_todo, whatever body an older plugin sends.
func TestTheWaveReleaseRouteIsRemoved(t *testing.T) {
	h, statuses := childTodoHarness(t, recordViews{})
	const child = "LEGION-209"
	statuses.issues[child] = childOf(child, todoRoot, "backlog")
	architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)
	for _, body := range []any{nil, map[string]any{"grantId": architect.grant(t), "issues": []string{child}}, "not an object"} {
		reason := refused(t, h.request(http.MethodPost, "/legion/v1/waves/release", body, nil), http.StatusGone, "ROUTE_REMOVED")
		if !strings.Contains(reason, "set_child_todo") {
			t.Fatalf("the removed route says %q, want it to name set_child_todo", reason)
		}
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none", statuses.writes)
	}
}

// rerun_child is refused for a child under a closed parent, naming that parent and who reopens it,
// and writes nothing.
func TestRerunChildUnderAClosedParentIsRefused(t *testing.T) {
	h, statuses := childTodoHarness(t, recordViews{})
	const parent, child = "LEGION-209", "LEGION-210"
	h.recordIssue(record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: todoRoot, Parent: new(todoRoot),
		Project: testDispatchProject, Title: parent, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done"})
	h.recordIssue(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: todoRoot, Parent: new(parent),
		Project: testDispatchProject, Title: child, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog"})
	statuses.issues[child] = childOf(child, parent, "backlog")
	architect := newLiveClaim(t, h, todoRoot, claim.RoleArchitect)

	reason := refused(t, h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": child}, nil),
		http.StatusConflict, "PARENT_CLOSED")
	for _, name := range []string{parent, "person", "controller"} {
		if !strings.Contains(reason, name) {
			t.Fatalf("the refusal says %q, want it to name %s", reason, name)
		}
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none", statuses.writes)
	}
}

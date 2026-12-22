package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// adoptionTree is the live tree each release here releases into, and adoptionChild the issue that
// queued in admission as a root of its own before a person made it a child of that tree.
// adoptionFiller is the root of another live tree, at work and holding an admission slot of its
// own (newAdoptionHarness says why).
const adoptionTree, adoptionChild, adoptionFiller = "LEGION-168", "LEGION-214", "LEGION-160"

// adoptionHarness is the API wired to the daemon's two handlers, the workflow's and admission's,
// with adoptionTree holding an admission slot and its design gate approved, so a todo child that
// enters the tree starts planning at once.
type adoptionHarness struct {
	*harness
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	statuses  *statusRecorder
	architect liveClaim
}

func newAdoptionHarness(t *testing.T, cap int) *adoptionHarness {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, log, workflowtest.Core)
	admission := admit.New(records, engine, cap, testDispatchProject, log)
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{
		adoptionTree: {Key: adoptionTree, ResolvedRepo: "acme/widgets", Status: "in_progress"},
	}}
	// The engine and admission file this harness's issues, and so their mirror rows, under
	// testDispatchProject; the release reads what its children wait on from the same rows. The
	// handlers are the daemon's own, in its order (daemon/workflow.go): the mirror writes what each
	// observation says an issue waits on before the engine behind it judges that issue.
	h.serveWith(Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{blockers.NewMirror(records, testDispatchProject), engine, admission}, Dispatch: statuses,
	})
	approved := 1
	h.recordIssue(record.Issue{Key: adoptionTree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptionTree, Project: testDispatchProject, Title: adoptionTree, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "A"})
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: adoptionTree, Index: 0, AdmittedAt: time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)}); err != nil {
			return err
		}
		return records.PutGate(context.Background(), tx, record.DesignGate{Issue: adoptionTree, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the live tree: %v", err)
	}
	h.openTree(t, testDispatchProject, adoptionTree)
	// Where the cap is the root's one slot, another tree's issue at work holds a slot too. The root
	// an adopted child joins under now waits on that open child in awaiting_children and holds no
	// slot (dispatch://INFRA-3320 R11), so its own row would go to the child; this issue keeps the
	// cap full for what those tests check, which is the adoption and the wait in the line. A harness
	// of a larger cap seeds none, for the tests that read one of its slots standing free. The
	// slot's index is one no test seeds a slot of its own at.
	if cap == 1 {
		h.recordIssue(record.Issue{Key: adoptionFiller, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: adoptionFiller, Project: testDispatchProject, Title: adoptionFiller, Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "0"})
		if err := store.Transact(context.Background(), h.store.Pool(), func(_ context.Context, tx pgx.Tx) error {
			return records.PutSlot(context.Background(), tx, record.Slot{Issue: adoptionFiller, Index: 9, AdmittedAt: time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)})
		}); err != nil {
			t.Fatalf("seed the slot of %s: %v", adoptionFiller, err)
		}
		h.openTree(t, testDispatchProject, adoptionFiller)
	}
	return &adoptionHarness{harness: h, records: records, engine: engine, admission: admission, statuses: statuses,
		architect: newLiveClaim(t, h, adoptionTree, claim.RoleArchitect)}
}

// apply applies fact through both handlers, as the daemon's intake does.
func (a *adoptionHarness) apply(id string, fact intake.Fact) {
	a.t.Helper()
	if _, err := intake.ApplyFact(context.Background(), a.store.Pool(), "test", id, fact, a.rankHandlers...); err != nil {
		a.t.Fatalf("apply %s: %v", id, err)
	}
	settleOwedPasses(a.t, a.store.Pool(), a.rankHandlers...)
	testrank.Drain(a.t, a.store.Pool(), a.rankHandlers...)
}

// observe applies one Dispatch event of key under no parent or parent.
func (a *adoptionHarness) observe(key string, seq int64, status, parent string, handed bool) {
	a.t.Helper()
	a.apply(fmt.Sprintf("%s-%d-%s", key, seq, status), intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated",
		Status: status, Title: key, Parent: parent, Rank: "B", HandedOver: handed})
}

// shows makes Dispatch show key at status under parent, at sequence seq.
func (a *adoptionHarness) shows(key, status, parent string, seq int64, handed bool) {
	a.statuses.issues[key] = dispatch.Issue{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: status, Parent: &parent, Rank: "B", HandedOver: handed, LastSeq: seq}
}

// release is the architect's wave release of keys, answered, with the owed passes and rank asks it
// leaves settled after it, as harness.request settles them: a caller holds a refusal to its code
// with refused.
func (a *adoptionHarness) release(keys ...string) *httptest.ResponseRecorder {
	a.t.Helper()
	recorder := a.releaseUnsettled(keys...)
	settleOwedPasses(a.t, a.store.Pool(), a.rankHandlers...)
	testrank.Drain(a.t, a.store.Pool(), a.rankHandlers...)
	return recorder
}

// releaseUnsettled is release with nothing settled after it (harness.requestUnsettled), so a caller
// reads what the request alone did.
func (a *adoptionHarness) releaseUnsettled(keys ...string) *httptest.ResponseRecorder {
	a.t.Helper()
	return a.requestUnsettled(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": a.architect.grant(a.t), "issues": keys}, nil)
}

// assertTheArchitectsBacklogStands is the architect of adoptionTree writing backlog on key in
// Dispatch (ownersBacklog). The daemon takes that write as a person's move because that architect
// owns key in its tree: key leaves the workflow as a child of adoptionTree, at phase done with no
// linger of its own.
func (a *adoptionHarness) assertTheArchitectsBacklogStands(key string) {
	a.t.Helper()
	ownersBacklog(a.t, a.harness, []intake.Handler{blockers.NewMirror(a.records, testDispatchProject), a.engine, a.admission}, a.statuses, a.architect, key)
	if got := a.record(key); got.Tree != adoptionTree || got.Lingers() {
		a.t.Fatalf("%s after the backlog of the architect of %s = %#v, want it out of the workflow as a child of that tree, with no linger of its own", key, adoptionTree, got)
	}
}

func (a *adoptionHarness) record(key string) record.Issue {
	a.t.Helper()
	got := recordedChild(a.t, a.harness, key)
	if got == nil {
		a.t.Fatalf("%s is not recorded", key)
	}
	return *got
}

// count is the number of rows query counts.
func (a *adoptionHarness) count(query string, args ...any) int {
	a.t.Helper()
	var n int
	if err := a.store.Pool().QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		a.t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// plannerStarts is the number of planner starts queued for key in tree at generation that carry
// a task. A phase worker's start is one such row (workflow.StartOrOwe); a start with no task is
// a role admission brings back beside it, which asks that role nothing.
func (a *adoptionHarness) plannerStarts(key, tree string, generation uint64) int {
	a.t.Helper()
	return a.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = $2 and payload->>'tree' = $3 and (payload->>'generation')::bigint = $4
		and coalesce(payload->>'task', '') <> ''`, key, string(claim.RolePlanner), tree, int64(generation))
}

func (a *adoptionHarness) slotted(key string) bool {
	a.t.Helper()
	return a.count(`select count(*) from slots where issue = $1`, key) > 0
}

// waiting is the keys of admission's waiting line, judged by blockers.JudgeLine from the stored
// state: the held set (record.LineFacts.Held), the children-first waits
// (record.LineFacts.ChildWaits) and the waits of started issues (record.LineFacts.Waits). It
// runs none of the releases a pass runs before it judges the line.
func (a *adoptionHarness) waiting() []string {
	a.t.Helper()
	var keys []string
	if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issues, err := a.records.Issues(context.Background(), tx)
		if err != nil {
			return err
		}
		slots, err := a.records.Slots(context.Background(), tx)
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(context.Background(), tx, a.records, testDispatchProject, issues, nil)
		if err != nil {
			return err
		}
		_, _, line, _, err := blockers.JudgeLine(context.Background(), tx, a.records, testDispatchProject, issues, slots, facts, nil, time.Now())
		if err != nil {
			return err
		}
		for _, entry := range line {
			keys = append(keys, entry.Issue.Key)
		}
		return nil
	}); err != nil {
		a.t.Fatalf("read the waiting line: %v", err)
	}
	return keys
}

// assertJoinedAndWaiting asserts key has joined adoptionTree at generation and stands where the
// adoption left it: at admitted, with no planner start, waiting in the line for a slot of its
// own. A child is an issue the admission cap counts now, so a tree whose one slot its root holds
// starts nothing more until a slot frees; the adoption's job is to put the issue in the tree,
// and the line's is to start it.
func (a *adoptionHarness) assertJoinedAndWaiting(key string, generation uint64) {
	a.t.Helper()
	got := a.record(key)
	if got.Tree != adoptionTree || got.Phase != phase.Admitted || got.Generation != generation {
		a.t.Fatalf("%s = %#v, want it admitted in the tree of %s at generation %d", key, got, adoptionTree, generation)
	}
	if starts := a.plannerStarts(key, adoptionTree, generation); starts != 0 {
		a.t.Fatalf("%s has %d planner starts queued in %s at generation %d, want none until it holds a slot", key, starts, adoptionTree, generation)
	}
	if a.slotted(key) || !slices.Contains(a.waiting(), key) {
		a.t.Fatalf("%s holds a slot or is not in the line (waiting %q), want it waiting for one in the tree of %s", key, a.waiting(), adoptionTree)
	}
}

// assertJoinedAndPlanning asserts key runs in adoptionTree, planning at generation under its open
// gate with its planner's start queued, and holds a slot of its own, out of the waiting line:
// planning keeps a slot (record.SlotRule.PhaseKeepsSlot).
func (a *adoptionHarness) assertJoinedAndPlanning(key string, generation uint64) {
	a.t.Helper()
	got := a.record(key)
	if got.Tree != adoptionTree || got.Phase != phase.Planning || got.Generation != generation {
		a.t.Fatalf("%s = %#v, want it planning in the tree of %s at generation %d", key, got, adoptionTree, generation)
	}
	if starts := a.plannerStarts(key, adoptionTree, generation); starts != 1 {
		a.t.Fatalf("%s has %d planner starts queued in %s at generation %d, want one", key, starts, adoptionTree, generation)
	}
	// A child at work holds a slot of its own now, since the cap counts the issues at work
	// rather than the trees, and an issue that holds one is never in the line.
	if !a.slotted(key) || slices.Contains(a.waiting(), key) {
		a.t.Fatalf("%s holds no slot or is in the line (waiting %q), want it holding one and out of the line: it runs in the tree of %s", key, a.waiting(), adoptionTree)
	}
}

// A labelled root that queued in admission and was then made a child of a live tree in Dispatch,
// whose re-parent event has not reached the daemon, is adopted by one release: Dispatch already
// shows it todo, so the release writes nothing, and the answer comes once the record runs it in the
// tree, planning under the open gate. Before, the release counted the record as released whatever
// its tree, and park_child answered ISSUE_OUTSIDE_TREE (INFRA-214).
func TestReleaseAdoptsAQueuedRootDispatchShowsTodo(t *testing.T) {
	a := newAdoptionHarness(t, 1)
	a.observe(adoptionChild, 1, "todo", "", true)
	if got := a.record(adoptionChild); got.Tree != adoptionChild || got.Parent != nil || !reflect.DeepEqual(a.waiting(), []string{adoptionChild}) {
		t.Fatalf("%s = %#v, waiting %q; want it queued as a root of its own with no parent recorded", adoptionChild, got, a.waiting())
	}
	a.shows(adoptionChild, "todo", adoptionTree, 2, true)

	if recorder := a.release(adoptionChild); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d %s, want released", adoptionChild, recorder.Code, recorder.Body)
	}
	a.assertJoinedAndWaiting(adoptionChild, 2)
	if got := a.record(adoptionChild); got.Parent == nil || *got.Parent != adoptionTree {
		t.Fatalf("%s's parent = %v, want %s, the parent the release read", adoptionChild, got.Parent, adoptionTree)
	}
	if len(a.statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none: the child is already todo", a.statuses.writes)
	}
	a.assertTheArchitectsBacklogStands(adoptionChild)
}

// A queued root the release adopts that waits on an unfinished Dispatch issue joins the tree and
// is held there by its blocker, never started: the release answers it released and held, naming
// the issue it waits on, and started names it only for a child the adoption actually started.
func TestReleaseAdoptsAQueuedRootThatWaitsOnAnUnfinishedIssueAndAnswersItHeld(t *testing.T) {
	a := newAdoptionHarness(t, 1)
	const blocker = "LEGION-400"
	a.observe(adoptionChild, 1, "todo", "", true)
	if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, reading := range []record.DispatchReading{
			{Key: adoptionChild, Project: testDispatchProject, Seq: 1,
				Status: record.Carry("todo"), Parent: record.Carry(""), Blockers: record.Carry([]string{blocker})},
			{Key: blocker, Project: testDispatchProject, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)},
		} {
			if err := a.records.PutDispatchIssue(context.Background(), tx, reading); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the mirror: %v", err)
	}
	a.shows(adoptionChild, "todo", adoptionTree, 2, true)
	shown := a.statuses.issues[adoptionChild]
	shown.BlockedBy = []string{blocker}
	a.statuses.issues[adoptionChild] = shown

	recorder := a.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": a.architect.grant(t), "issues": []string{adoptionChild}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d: %s", adoptionChild, recorder.Code, recorder.Body)
	}
	var response WaveReleaseResponse
	decodeInto(t, recorder, &response)
	want := WaveReleaseResponse{Released: []string{adoptionChild}, Started: []string{}, Held: []HeldChild{{Issue: adoptionChild, BlockedBy: []string{blocker}}}}
	if !reflect.DeepEqual(response, want) {
		t.Fatalf("release answer = %#v, want %#v", response, want)
	}
	if got := a.record(adoptionChild); got.Tree != adoptionTree || got.Phase != phase.Admitted || got.Generation != 2 {
		t.Fatalf("%s = %#v, want it held admitted in the tree of %s at generation 2", adoptionChild, got, adoptionTree)
	}
	if starts := a.plannerStarts(adoptionChild, adoptionTree, 2); starts != 0 {
		t.Fatalf("%s has %d planner starts queued, want none while %s is unfinished", adoptionChild, starts, blocker)
	}
	if a.slotted(adoptionChild) || slices.Contains(a.waiting(), adoptionChild) {
		t.Fatalf("%s holds or waits for a slot (waiting %q), want neither: it is held in the tree of %s", adoptionChild, a.waiting(), adoptionTree)
	}
}

// A queued root that left the line for backlog, lingering as a root of its own, and was then made
// a child of a live tree is in the tree when its release answers, and runs there from the release's
// own todo write, which the record takes in the request (recordOwnStatusWrite), as it takes any
// parked child's todo; that write's event, once delivered, changes nothing.
func TestReleaseAdoptsAQueuedRootFromBacklog(t *testing.T) {
	a := newAdoptionHarness(t, 1)
	a.observe(adoptionChild, 1, "todo", "", true)
	a.observe(adoptionChild, 2, "backlog", "", true)
	if got := a.record(adoptionChild); got.Tree != adoptionChild || got.Phase != phase.Done || !got.Lingers() {
		t.Fatalf("%s = %#v, want its own tree lingering at done", adoptionChild, got)
	}
	a.shows(adoptionChild, "backlog", adoptionTree, 3, true)

	if recorder := a.release(adoptionChild); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d %s, want released", adoptionChild, recorder.Code, recorder.Body)
	}
	if got := a.record(adoptionChild); got.Tree != adoptionTree || got.Generation != 3 || got.Phase != phase.Admitted || got.LastDispatchSeq != 4 || got.Lingers() {
		t.Fatalf("%s when the release answered = %#v, want it admitted in the tree of %s at generation 3, at its write's sequence 4, no linger of its own", adoptionChild, got, adoptionTree)
	}
	if want := []statusWrite{{issue: adoptionChild, status: "todo", seq: 3}}; !reflect.DeepEqual(a.statuses.writes, want) {
		t.Fatalf("Dispatch writes = %#v, want %#v", a.statuses.writes, want)
	}

	// The daemon's own todo write reaches the daemon as Dispatch's event.
	a.apply("todo-echo", intake.DispatchIssue{Key: adoptionChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
		Status: "todo", Title: adoptionChild, Parent: adoptionTree, Rank: "B", HandedOver: true, DaemonActor: true})
	got := a.record(adoptionChild)
	a.assertJoinedAndWaiting(adoptionChild, got.Generation)
	a.assertTheArchitectsBacklogStands(adoptionChild)
}

// The state INFRA-214 reached: queued with the label, moved to backlog (its own tree lingers), the
// label taken off, then todo again, which re-admits nothing without the label and leaves the record
// todo at done, its linger's close and suspend still queued. One release runs it in the live tree,
// and that old linger's expiry closes nothing of it.
func TestReleaseAdoptsTheStateInfra214Reached(t *testing.T) {
	a := newAdoptionHarness(t, 1)
	a.observe(adoptionChild, 1, "todo", "", true)
	a.observe(adoptionChild, 2, "backlog", "", true)
	a.observe(adoptionChild, 3, "backlog", "", false)
	a.observe(adoptionChild, 4, "todo", "", false)
	queued := a.record(adoptionChild)
	g := queued.Generation
	if queued.Tree != adoptionChild || queued.Status != "todo" || queued.HandedOver || queued.Phase != phase.Done || !queued.Lingers() {
		t.Fatalf("%s = %#v, want its own tree, todo without the label, done and lingering", adoptionChild, queued)
	}
	if closes := a.count(`select count(*) from outbox where issue = $1 and kind = 'linger_close' and (payload->>'generation')::bigint = $2`, adoptionChild, int64(g)); closes != 1 {
		t.Fatalf("%s has %d linger closes at generation %d queued, want one", adoptionChild, closes, g)
	}
	if suspends := a.count(`select count(*) from outbox where issue = $1 and kind = 'issue_suspend' and payload->>'tree' = $1 and (payload->>'generation')::bigint = $2`, adoptionChild, int64(g)); suspends != 1 {
		t.Fatalf("%s has %d issue suspends of its own tree at generation %d queued, want one", adoptionChild, suspends, g)
	}
	a.shows(adoptionChild, "todo", adoptionTree, 5, false)

	if recorder := a.release(adoptionChild); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d %s, want released", adoptionChild, recorder.Code, recorder.Body)
	}
	a.assertJoinedAndWaiting(adoptionChild, g+1)
	if len(a.statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none: the child is already todo", a.statuses.writes)
	}
	adopted := a.record(adoptionChild)

	a.apply("old-linger-expired", intake.LingerExpired{Issue: adoptionChild, Generation: g})
	if closes := a.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'tree_close'`, adoptionChild); closes != 0 {
		t.Fatalf("%s has %d tree closes queued after its old linger expired, want none", adoptionChild, closes)
	}
	if removals := a.count(`select count(*) from outbox where issue = $1 and kind = 'workspace_remove'`, adoptionChild); removals != 0 {
		t.Fatalf("%s has %d workspace removals queued after its old linger expired, want none", adoptionChild, removals)
	}
	if got := a.record(adoptionChild); !reflect.DeepEqual(got, adopted) {
		t.Fatalf("%s after its old linger expired = %#v, want it unchanged from %#v", adoptionChild, got, adopted)
	}
	a.assertTheArchitectsBacklogStands(adoptionChild)
}

// A labelled todo issue under a backlog child of the live tree, which the tree's architect has not
// released, is recorded as a root of its own that waits for no slot (its preparation read the tree
// above its unrecorded parent). One release of it runs it in the tree, planning under the open
// gate, its parent recorded as the backlog child it sits under.
func TestReleaseAdoptsAHeldRootUnderAnUnreleasedChild(t *testing.T) {
	const parent = "LEGION-169"
	a := newAdoptionHarness(t, 2)
	a.apply("queued", intake.DispatchIssue{Key: adoptionChild, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: adoptionChild, Parent: parent, Rank: "B", HandedOver: true, Ancestry: []string{parent, adoptionTree}})
	if got := a.record(adoptionChild); got.Tree != adoptionChild || a.slotted(adoptionChild) || len(a.waiting()) != 0 {
		t.Fatalf("%s = %#v, waiting %q; want it recorded as a root of its own that waits for no slot", adoptionChild, got, a.waiting())
	}
	a.shows(adoptionChild, "todo", parent, 1, true)
	a.shows(parent, "backlog", adoptionTree, 1, false)

	if recorder := a.release(adoptionChild); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d %s, want released", adoptionChild, recorder.Code, recorder.Body)
	}
	a.assertJoinedAndPlanning(adoptionChild, 2)
	if got := a.record(adoptionChild); got.Parent == nil || *got.Parent != parent {
		t.Fatalf("%s's parent = %v, want %s", adoptionChild, got.Parent, parent)
	}
	if len(a.statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none: the child is already todo", a.statuses.writes)
	}
	a.assertTheArchitectsBacklogStands(adoptionChild)
}

// A child the release cannot adopt is refused with the reason, naming the child, and nothing is
// written: a root that ran as a tree of its own, one the operator runs a tree under, one carrying
// a run handed over to it, a child of another live tree, in backlog or past admitted, and a member
// of a parked tree still in its linger. A child at work in another live tree that Dispatch shows
// in progress is refused as already released. In a wave, one such child refuses the whole wave:
// an adoptable child beside it stays queued where it was, takes no slot that stands free, and no
// Dispatch write is made.
func TestReleaseRefusesAChildItCannotAdopt(t *testing.T) {
	const other, otherChild = "LEGION-300", "LEGION-301"
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	queuedRoot := func(key, rank string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testDispatchProject, Title: key, Tree: key,
			Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: rank, HandedOver: true, LastDispatchSeq: 1}
	}
	seed := func(a *adoptionHarness, write func(tx pgx.Tx) error) {
		a.t.Helper()
		if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return write(tx)
		}); err != nil {
			a.t.Fatalf("seed: %v", err)
		}
	}
	for _, tc := range []struct {
		name, child, code, reason string
		seed                      func(*adoptionHarness)
	}{
		{name: "a root that ran as a tree of its own", child: adoptionChild, code: "CHILD_NOT_ADOPTABLE", reason: "it ran as a tree of its own",
			seed: func(a *adoptionHarness) {
				a.recordIssue(queuedRoot(adoptionChild, "B"))
				seed(a, func(tx pgx.Tx) error {
					_, err := a.records.OpenTreeLifecycle(testpg.Held(a.t, context.Background()), tx, project, adoptionChild, treelifecycle.AuthorityWorkflow)
					return err
				})
				a.shows(adoptionChild, "todo", adoptionTree, 2, true)
			}},
		{name: "a root the operator runs a tree under", child: adoptionChild, code: "CHILD_NOT_ADOPTABLE", reason: "the operator runs a tree under its key",
			seed: func(a *adoptionHarness) {
				a.recordIssue(queuedRoot(adoptionChild, "B"))
				seed(a, func(tx pgx.Tx) error {
					_, err := a.records.OpenTreeLifecycle(testpg.Held(a.t, context.Background()), tx, project, adoptionChild, treelifecycle.AuthorityOperator)
					return err
				})
				a.shows(adoptionChild, "todo", adoptionTree, 2, true)
			}},
		{name: "a root carrying a handed-over run", child: adoptionChild, code: "CHILD_NOT_ADOPTABLE", reason: "it carries a run handed over to it as a root of its own",
			seed: func(a *adoptionHarness) {
				// A hand-over carries a run only from a phase, whose start marked the run
				// (record.Issue.TakenBack); re-admission keeps the mark with the carried run.
				handed := queuedRoot(adoptionChild, "B")
				handed.TakenBack = true
				a.recordIssue(handed)
				seed(a, func(tx pgx.Tx) error {
					return a.records.PutHandedOverRoot(context.Background(), tx, record.HandedOverRoot{Issue: adoptionChild, Generation: 1})
				})
				a.shows(adoptionChild, "todo", adoptionTree, 2, true)
			}},
		{name: "a root handed over without a run", child: adoptionChild, code: "CHILD_NOT_ADOPTABLE",
			reason: adoptionChild + " cannot join the tree of " + adoptionTree + ": it was handed over as a root of its own",
			seed: func(a *adoptionHarness) {
				// A child its finished tree handed over carrying no run: it stands admitted with no
				// mark and took no slot, but re-admission recorded the tree it left.
				handed := queuedRoot(adoptionChild, "B")
				handed.Generation, handed.HandedOverFrom = 2, "LEGION-100"
				a.recordIssue(handed)
				a.shows(adoptionChild, "todo", adoptionTree, 2, true)
			}},
		{name: "a child running in another live tree", child: otherChild, code: "CHILD_IN_OTHER_TREE", reason: "runs in the tree of " + other + ", not " + adoptionTree,
			seed: func(a *adoptionHarness) {
				parent := other
				a.recordIssue(record.Issue{Key: other, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: testDispatchProject, Title: other,
					Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "C"})
				a.recordIssue(record.Issue{Key: otherChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: testDispatchProject, Title: otherChild,
					Parent: &parent, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "D", LastDispatchSeq: 1})
				seed(a, func(tx pgx.Tx) error {
					return a.records.PutSlot(context.Background(), tx, record.Slot{Issue: other, Index: 1, AdmittedAt: time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)})
				})
				a.shows(otherChild, "backlog", adoptionTree, 2, false)
			}},
		{name: "a child that ran in another live tree", child: otherChild, code: "CHILD_IN_OTHER_TREE", reason: "runs in the tree of " + other + ", not " + adoptionTree,
			seed: func(a *adoptionHarness) {
				parent := other
				a.recordIssue(record.Issue{Key: other, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: testDispatchProject, Title: other,
					Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "C"})
				a.recordIssue(record.Issue{Key: otherChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: testDispatchProject, Title: otherChild,
					Parent: &parent, Phase: phase.Implementing, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "D", LastDispatchSeq: 1})
				seed(a, func(tx pgx.Tx) error {
					return a.records.PutSlot(context.Background(), tx, record.Slot{Issue: other, Index: 1, AdmittedAt: time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)})
				})
				// A person's backlog that the daemon has not taken yet.
				a.shows(otherChild, "backlog", adoptionTree, 2, false)
			}},
		{name: "a child at work in another live tree", child: otherChild, code: "ISSUE_ALREADY_RELEASED", reason: otherChild + " is in_progress; release_children releases only",
			seed: func(a *adoptionHarness) {
				parent := other
				a.recordIssue(record.Issue{Key: other, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: testDispatchProject, Title: other,
					Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "C"})
				a.recordIssue(record.Issue{Key: otherChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: testDispatchProject, Title: otherChild,
					Parent: &parent, Phase: phase.Implementing, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "D", LastDispatchSeq: 1})
				seed(a, func(tx pgx.Tx) error {
					return a.records.PutSlot(context.Background(), tx, record.Slot{Issue: other, Index: 1, AdmittedAt: time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)})
				})
				a.shows(otherChild, "in_progress", adoptionTree, 2, false)
			}},
		{name: "a member of a parked tree still in its linger", child: otherChild, code: "CHILD_IN_OTHER_TREE", reason: "runs in the tree of " + other + ", not " + adoptionTree,
			seed: func(a *adoptionHarness) {
				parent, until := other, time.Now().Add(time.Hour)
				a.recordIssue(record.Issue{Key: other, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: testDispatchProject, Title: other,
					Phase: phase.Done, Generation: 2, Status: "backlog", DispatchStatus: "backlog", HandedOver: true, Rank: "C", LastDispatchSeq: 1, LingerUntil: &until})
				a.recordIssue(record.Issue{Key: otherChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: other, Project: testDispatchProject, Title: otherChild,
					Parent: &parent, Phase: phase.Implementing, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "D", LastDispatchSeq: 1})
				a.shows(otherChild, "backlog", adoptionTree, 2, false)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdoptionHarness(t, 1)
			tc.seed(a)
			before := a.record(tc.child)

			if message := refused(t, a.release(tc.child), http.StatusConflict, tc.code); !strings.Contains(message, tc.child) || !strings.Contains(message, tc.reason) {
				t.Fatalf("release of %s says %q, want it to name %s and %q", tc.child, message, tc.child, tc.reason)
			}
			if got := a.record(tc.child); !reflect.DeepEqual(got, before) {
				t.Fatalf("%s after the refusal = %#v, want it unchanged from %#v", tc.child, got, before)
			}
			if len(a.statuses.writes) != 0 {
				t.Fatalf("Dispatch writes = %#v, want none", a.statuses.writes)
			}
		})
	}

	t.Run("a wave with one refused child writes nothing", func(t *testing.T) {
		const adoptable, fresh, unadoptable = "LEGION-215", "LEGION-216", "LEGION-217"
		a := newAdoptionHarness(t, 2)
		a.recordIssue(queuedRoot(adoptable, "B"))
		a.recordIssue(queuedRoot(unadoptable, "C"))
		seed(a, func(tx pgx.Tx) error {
			_, err := a.records.OpenTreeLifecycle(testpg.Held(a.t, context.Background()), tx, project, unadoptable, treelifecycle.AuthorityWorkflow)
			return err
		})
		a.shows(adoptable, "todo", adoptionTree, 2, true)
		a.shows(fresh, "backlog", adoptionTree, 1, false)
		a.shows(unadoptable, "todo", adoptionTree, 2, true)
		before := a.record(adoptable)
		if a.count(`select count(*) from slots`) != 1 {
			t.Fatalf("slots before the release = %d, want only %s's, leaving one of two free", a.count(`select count(*) from slots`), adoptionTree)
		}

		// Only the request is under test: an independent owed pass may promote this root later.
		answer := a.releaseUnsettled(adoptable, fresh, unadoptable)
		if message := refused(t, answer, http.StatusConflict, "CHILD_NOT_ADOPTABLE"); !strings.Contains(message, unadoptable) {
			t.Fatalf("release of the wave says %q, want it to name %s", message, unadoptable)
		}
		if got := a.record(adoptable); !reflect.DeepEqual(got, before) {
			t.Fatalf("%s after the refused wave = %#v, want it as it was, %#v", adoptable, got, before)
		}
		if a.slotted(adoptable) {
			t.Fatalf("%s took the free slot, want no promotion on a refused wave", adoptable)
		}
		if len(a.statuses.writes) != 0 {
			t.Fatalf("Dispatch writes = %#v, want none", a.statuses.writes)
		}
		if got := recordedChild(t, a.harness, fresh); got != nil {
			t.Fatalf("%s = %#v, want it unrecorded", fresh, got)
		}
	})
}

// One release_children wave that names a member of a closed tree is accepted whole: the member's
// record stands in the closed tree when the request starts, so the wave's own read of it after
// the adoption fact (enterTodoChild) would answer CHILD_IN_OTHER_TREE had the adoption not
// already moved it. That is what this proves — the adoption's write lands before that read — and
// with it the rest of C4 of dispatch://INFRA-3107 end to end: the member joins the live tree at
// the generation it had raised by one, on the repository it was recorded with, a root of none,
// and the open gate starts it planning at the slot that stands free.
func TestReleaseOfAClosedTreesMemberIsAcceptedWhole(t *testing.T) {
	const closed, member = "LEGION-500", "LEGION-501"
	a := newAdoptionHarness(t, 2)
	// A tree whose root is finished with no linger left to run, holding one member that never
	// started a phase, recorded on a repository of its own.
	a.recordIssue(record.Issue{Key: closed, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: closed, Project: testDispatchProject, Title: closed, Phase: phase.Done, Generation: 3,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "C", HandedOver: true, LastDispatchSeq: 1})
	a.recordIssue(record.Issue{Key: member, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: closed, Project: testDispatchProject, Title: member, Parent: record.ParentOf(closed), Phase: phase.Admitted,
		Generation: 3, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1})
	a.shows(member, "todo", adoptionTree, 2, true)

	recorder := a.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": a.architect.grant(t), "issues": []string{member}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d: %s", member, recorder.Code, recorder.Body)
	}
	var response WaveReleaseResponse
	decodeInto(t, recorder, &response)
	// The release accepts the whole wave. The new line needs a rank decision before
	// its member starts, which the harness supplies after the response is written.
	want := WaveReleaseResponse{Released: []string{member}, Started: []string{}, Held: []HeldChild{}}
	if !reflect.DeepEqual(response, want) {
		t.Fatalf("release answer = %#v, want %#v: the whole wave is accepted", response, want)
	}
	a.assertJoinedAndPlanning(member, 4)
	got := a.record(member)
	if got.Repo != "sjawhar/legion" || got.DefaultBranch != "main" || got.GitHubRepo != "sjawhar/legion" {
		t.Fatalf("%s = %#v, want it on the repository it was recorded with", member, got)
	}
	if got.Parent == nil || *got.Parent != adoptionTree {
		t.Fatalf("%s's parent = %v, want %s, the parent the release read", member, got.Parent, adoptionTree)
	}
	if lifecycles := a.count(`select count(*) from tree_lifecycles where tree = $1`, member); lifecycles != 0 {
		t.Fatalf("%s has %d tree lifecycles, want none: the release made a root of it", member, lifecycles)
	}
	if len(a.statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none: the member is already todo", a.statuses.writes)
	}
	// The member is the taking tree's now: its architect's backlog of it stands, as on any child of it.
	a.assertTheArchitectsBacklogStands(member)
}

// A closed tree's member whose only blocker is the one the release's own Dispatch read showed —
// the mirror's row of it names none, because the edit that linked it has not reached the daemon —
// is held on that blocker once it joins the live tree, as a released root is: the read travels
// with the adoption (intake.AdoptedChild.BlockedBy), the mirror takes it before the adoption
// judges the member, and the member waits at admitted out of the line, with no planner started,
// until the blocker closes. This is where #2539's union of the release's read and the mirror meets
// C4's adoption of a member (workflow's AdoptMember), so a member no read held would start.
func TestReleaseHoldsAClosedTreesMemberOnTheBlockersItsOwnReadShowed(t *testing.T) {
	const closed, member, blocker = "LEGION-500", "LEGION-501", "LEGION-402"
	a := newAdoptionHarness(t, 2)
	a.recordIssue(record.Issue{Key: closed, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: closed, Project: testDispatchProject, Title: closed, Phase: phase.Done, Generation: 3,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "C", HandedOver: true, LastDispatchSeq: 1})
	a.recordIssue(record.Issue{Key: member, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: closed, Project: testDispatchProject, Title: member, Parent: record.ParentOf(closed), Phase: phase.Admitted,
		Generation: 3, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1})
	// The mirror knows the blocker is unfinished and nothing of the link to it.
	if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return a.records.PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: blocker, Project: testDispatchProject, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatalf("seed the blocker's mirror row: %v", err)
	}
	if waits := a.mirroredBlockers(member); len(waits) != 0 {
		t.Fatalf("the mirror of %s waits on %q, want nothing: the link's event has not reached the daemon", member, waits)
	}
	a.shows(member, "todo", adoptionTree, 2, true)
	shown := a.statuses.issues[member]
	shown.BlockedBy = []string{blocker}
	a.statuses.issues[member] = shown

	recorder := a.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": a.architect.grant(t), "issues": []string{member}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d: %s", member, recorder.Code, recorder.Body)
	}
	var response WaveReleaseResponse
	decodeInto(t, recorder, &response)
	want := WaveReleaseResponse{Released: []string{member}, Started: []string{}, Held: []HeldChild{{Issue: member, BlockedBy: []string{blocker}}}}
	if !reflect.DeepEqual(response, want) {
		t.Fatalf("release answer = %#v, want %#v", response, want)
	}
	if got := a.record(member); got.Tree != adoptionTree || got.Phase != phase.Admitted || got.Generation != 4 {
		t.Fatalf("%s = %#v, want it held admitted in the tree of %s at generation 4", member, got, adoptionTree)
	}
	if starts := a.plannerStarts(member, adoptionTree, 4); starts != 0 {
		t.Fatalf("%s has %d planner starts queued, want none while %s is unfinished", member, starts, blocker)
	}
	if waits := a.mirroredBlockers(member); !reflect.DeepEqual(waits, []string{blocker}) {
		t.Fatalf("the mirror of %s waits on %q after the release, want %s: the release's own read is mirrored", member, waits, blocker)
	}
	if slices.Contains(a.waiting(), member) {
		t.Fatalf("%s is in the waiting line (%q) while %s is unfinished, want it held out of it", member, a.waiting(), blocker)
	}

	a.apply("blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed",
		Status: "done", Title: blocker, Rank: "C"})

	// The close lets it into the line or onto its slot.
	if got := a.record(member); got.Tree != adoptionTree || got.Generation != 4 {
		t.Fatalf("%s = %#v after %s closed, want it still in the tree of %s at generation 4", member, got, blocker, adoptionTree)
	}
	if !slices.Contains(a.waiting(), member) && a.plannerStarts(member, adoptionTree, 4) == 0 {
		t.Fatalf("%s is neither in the waiting line (%q) nor started after %s closed", member, a.waiting(), blocker)
	}
}

// The three roots dispatch://INFRA-714 found started with their work blocked: a person re-parented
// each under a running tree and linked it to an open issue in one edit of Dispatch, and the
// daemon, judging by its own mirror of those links, which that edit's event had not reached,
// answered them released and ran them. The release carries the blockers its own Dispatch read
// showed into the adoption, so the root is held at admitted on them whatever the mirror holds; the
// read is mirrored in the same request, so the passes that follow hold it too, and its blocker's
// close starts it (dispatch://INFRA-714/spec R3).
func TestReleaseHoldsAnAdoptedRootOnTheBlockersItsOwnReadShowed(t *testing.T) {
	a := newAdoptionHarness(t, 1)
	const blocker = "LEGION-401"
	a.observe(adoptionChild, 1, "todo", "", true)
	// The mirror knows the blocker is unfinished and nothing of the link to it: the child's own
	// row is the one its event wrote, under no parent and waiting on nothing.
	if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return a.records.PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: blocker, Project: testDispatchProject, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}); err != nil {
		t.Fatalf("seed the blocker's mirror row: %v", err)
	}
	if waits := a.mirroredBlockers(adoptionChild); len(waits) != 0 {
		t.Fatalf("the mirror of %s waits on %q, want nothing: the re-parent's event has not reached the daemon", adoptionChild, waits)
	}
	a.shows(adoptionChild, "todo", adoptionTree, 2, true)
	shown := a.statuses.issues[adoptionChild]
	shown.BlockedBy = []string{blocker}
	a.statuses.issues[adoptionChild] = shown

	recorder := a.request(http.MethodPost, "/legion/v1/waves/release", map[string]any{"grantId": a.architect.grant(t), "issues": []string{adoptionChild}}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d: %s", adoptionChild, recorder.Code, recorder.Body)
	}
	var response WaveReleaseResponse
	decodeInto(t, recorder, &response)
	want := WaveReleaseResponse{Released: []string{adoptionChild}, Started: []string{}, Held: []HeldChild{{Issue: adoptionChild, BlockedBy: []string{blocker}}}}
	if !reflect.DeepEqual(response, want) {
		t.Fatalf("release answer = %#v, want %#v", response, want)
	}
	if got := a.record(adoptionChild); got.Tree != adoptionTree || got.Phase != phase.Admitted || got.Generation != 2 {
		t.Fatalf("%s = %#v, want it held admitted in the tree of %s at generation 2", adoptionChild, got, adoptionTree)
	}
	if starts := a.plannerStarts(adoptionChild, adoptionTree, 2); starts != 0 {
		t.Fatalf("%s has %d planner starts queued, want none while %s is unfinished", adoptionChild, starts, blocker)
	}
	if waits := a.mirroredBlockers(adoptionChild); !reflect.DeepEqual(waits, []string{blocker}) {
		t.Fatalf("the mirror of %s waits on %q after the release, want %s: the release's own read is mirrored", adoptionChild, waits, blocker)
	}

	// Out of the line altogether, not merely behind the cap: the line is what starts a child's
	// first phase now (record.Waiting), so a blocker that left it there would start it.
	if slices.Contains(a.waiting(), adoptionChild) {
		t.Fatalf("%s is in the waiting line (%q) while %s is unfinished, want it held out of it", adoptionChild, a.waiting(), blocker)
	}

	a.apply("blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed",
		Status: "done", Title: blocker, Rank: "C"})

	// The close puts it in the line, where its own slot starts its first phase.
	a.assertJoinedAndWaiting(adoptionChild, 2)
}

// mirroredBlockers is what the daemon's mirror says key waits on.
func (a *adoptionHarness) mirroredBlockers(key string) []string {
	a.t.Helper()
	var waits []string
	if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := a.records.DispatchIssuesOf(context.Background(), tx, []string{key})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Key == key {
				waits = row.Blockers
			}
		}
		return nil
	}); err != nil {
		a.t.Fatalf("read the mirror of %s: %v", key, err)
	}
	return waits
}

// A member of a parked tree that ran, in progress when a person parked its root and then made a
// child of a live tree in Dispatch, is taken by one release of that tree's architect: the release
// reads the record in the parked tree, adopts it with the records of that tree beneath it, and
// writes it todo, which runs it again in the live tree at its next generation, waiting for a slot
// of its own. The parked tree keeps the rest of its records. Before the release the architect's
// register_plan of it is taken at generation 0, where it waits for the first step of the run the
// release starts in the live tree; after the release, the same plan is taken at that run's
// generation. The records beneath it that were at work or in retro
// when the tree was parked stand parked at done in the live tree, still open in Dispatch, and the
// same architect's release of each runs it again there.
func TestReleaseAdoptsAParkedTreesMemberWithTheRecordsBeneathIt(t *testing.T) {
	const parked, member, beneath, working, accepted, sibling = "LEGION-700", "LEGION-701", "LEGION-702", "LEGION-704", "LEGION-705", "LEGION-703"
	const memberDoc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d02"
	a := newAdoptionHarness(t, 1)
	lingered := time.Now().Add(-time.Hour)
	a.recordIssue(record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: parked,
		Phase: phase.Done, Generation: 3, Status: "backlog", DispatchStatus: "backlog", HandedOver: true, Rank: "C", LastDispatchSeq: 1, LingerUntil: &lingered})
	a.recordIssue(record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: member,
		Parent: record.ParentOf(parked), Phase: phase.Implementing, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1})
	a.recordIssue(record.Issue{Key: beneath, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: beneath,
		Parent: record.ParentOf(member), Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "B1", LastDispatchSeq: 1})
	a.recordIssue(record.Issue{Key: working, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: working,
		Parent: record.ParentOf(member), Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B2", LastDispatchSeq: 1})
	a.recordIssue(record.Issue{Key: accepted, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: accepted,
		Parent: record.ParentOf(member), Phase: phase.Retro, Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "B3", LastDispatchSeq: 1})
	a.recordIssue(record.Issue{Key: sibling, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: sibling,
		Parent: record.ParentOf(parked), Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "D", LastDispatchSeq: 1})
	a.shows(member, "in_progress", adoptionTree, 2, false)
	a.statuses.documents = map[string]string{memberDoc: member}
	a.statuses.approvals = map[string]dispatch.Approval{memberDoc: {State: "none", LatestVersion: 1}}
	a.statuses.plans = map[string]dispatch.DocumentVersion{}
	a.statuses.givePlan(memberDoc, 1, taskBlock(plan.DefaultTask, "implementer reviewer"))
	siblingBefore := a.record(sibling)

	if recorder := registerPlan(a.harness, a.architect.grant(t), member, memberDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("register_plan of %s before the release = %d %s, want it taken at generation 0", member, recorder.Code, recorder.Body)
	}
	if waiting := a.planAt(member, 0); waiting == nil || waiting.Version.Version != 1 {
		t.Fatalf("the plan of %s at generation 0 before the release = %+v, want version 1 waiting there", member, waiting)
	}

	if recorder := a.release(member); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d %s, want released", member, recorder.Code, recorder.Body)
	}
	// The adoption parks it at done at generation 3, and the release's todo runs it again at 4.
	a.assertJoinedAndWaiting(member, 4)
	if got := a.record(member); got.Parent == nil || *got.Parent != adoptionTree || got.LastDispatchSeq != 3 {
		t.Fatalf("%s = %#v, want it under %s, the parent the release read, at its write's sequence 3", member, got, adoptionTree)
	}
	if want := []statusWrite{{issue: member, status: "todo", seq: 2}}; !reflect.DeepEqual(a.statuses.writes, want) {
		t.Fatalf("Dispatch writes = %#v, want %#v", a.statuses.writes, want)
	}
	for _, key := range []string{beneath, working, accepted} {
		if got := a.record(key); got.Tree != adoptionTree || got.Phase != phase.Done || got.Generation != 2 || got.Parent == nil || *got.Parent != member {
			t.Fatalf("%s = %#v, want it parked at done under %s in the tree of %s at generation 2", key, got, member, adoptionTree)
		}
	}
	if got := a.record(sibling); !reflect.DeepEqual(got, siblingBefore) {
		t.Fatalf("%s after the release = %#v, want it as it stood in the parked tree, %#v", sibling, got, siblingBefore)
	}

	if recorder := registerPlan(a.harness, a.architect.grant(t), member, memberDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("register_plan of %s after the release = %d %s, want 200", member, recorder.Code, recorder.Body)
	}

	for i, child := range []struct{ key, status string }{{working, "in_progress"}, {accepted, "retro"}} {
		a.shows(child.key, child.status, member, 2, false)
		if recorder := a.release(child.key); recorder.Code != http.StatusOK {
			t.Fatalf("release of %s, %s in Dispatch = %d %s, want released", child.key, child.status, recorder.Code, recorder.Body)
		}
		a.assertJoinedAndWaiting(child.key, 3)
		if got := a.statuses.writes[1+i]; got != (statusWrite{issue: child.key, status: "todo", seq: 2}) {
			t.Fatalf("Dispatch write of the release of %s = %#v, want todo at sequence 2", child.key, got)
		}
	}
	if len(a.statuses.writes) != 3 {
		t.Fatalf("Dispatch writes = %#v, want the three releases' todo", a.statuses.writes)
	}
}

func TestReleaseUsesATakenOverMembersGoverningTree(t *testing.T) {
	const source, other, member = "LEGION-710", "LEGION-720", "LEGION-721"
	const inGoverningTree, inFormerTree = "LEGION-722", "LEGION-723"
	const movedFormerRoot = "LEGION-724"
	for _, tc := range []struct {
		name, old, governing, parent, status string
		oldParked, governingParked           bool
		code                                 string
		adopt                                bool
	}{
		{"live manager", source, other, adoptionTree, "in_progress", true, false, "CHILD_IN_OTHER_TREE", false},
		{"parked manager", source, other, adoptionTree, "in_progress", false, true, "", true},
		{"former tree releasing", adoptionTree, other, adoptionTree, "todo", false, false, "CHILD_IN_OTHER_TREE", false},
		{"already governed here", source, adoptionTree, adoptionTree, "todo", false, false, "", false},
		{"outside the callers Dispatch tree", source, other, other, "in_progress", true, false, "ISSUE_OUTSIDE_TREE", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdoptionHarness(t, 1)
			for _, root := range []struct {
				key    string
				parked bool
			}{{tc.old, tc.oldParked}, {tc.governing, tc.governingParked}} {
				if root.key == adoptionTree {
					continue
				}
				issue := record.Issue{Key: root.key, Tree: root.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: testDispatchProject, Title: root.key, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "C"}
				if root.parked {
					issue.Phase, issue.Status = phase.Done, "backlog"
					issue.LingerUntil = new(time.Now().Add(-time.Hour))
				}
				a.recordIssue(issue)
				a.statuses.issues[root.key] = dispatch.Issue{Key: root.key, ResolvedRepo: issue.Repo, Status: issue.Status}
				if !root.parked {
					a.openTree(t, testDispatchProject, root.key)
				}
			}
			a.recordIssue(record.Issue{Key: member, Tree: tc.old, Parent: record.ParentOf(tc.governing),
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testDispatchProject,
				Title: member, Phase: phase.Implementing, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "D", LastDispatchSeq: 1})
			if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return a.records.PutIssueManager(ctx, tx, member, record.Manager{Tree: tc.governing, ManagedAway: true,
					Operation: "d8666232-9127-4912-8d08-97b53ca0d960"})
			}); err != nil {
				t.Fatal(err)
			}
			if tc.adopt {
				// A child opened after takeover uses the governing environment. A finished child
				// that was not taken over still belongs to the former lifecycle.
				for _, child := range []struct{ key, tree string }{{inGoverningTree, tc.governing}, {inFormerTree, tc.old}} {
					a.recordIssue(record.Issue{Key: child.key, Tree: child.tree, Parent: record.ParentOf(member),
						Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testDispatchProject,
						Title: child.key, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "E"})
				}
				a.recordIssue(record.Issue{Key: movedFormerRoot, Tree: movedFormerRoot, Parent: record.ParentOf(member),
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testDispatchProject,
					Title: movedFormerRoot, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "F"})
				if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					return a.records.PutIssueManager(ctx, tx, movedFormerRoot, record.Manager{Tree: tc.governing, ManagedAway: true,
						Operation: "e98a5b33-bf47-4f70-b02f-0f022fef35a5"})
				}); err != nil {
					t.Fatal(err)
				}
			}
			a.shows(member, tc.status, tc.parent, 2, false)
			before := a.record(member)

			response := a.releaseUnsettled(member)
			switch tc.code {
			case "CHILD_IN_OTHER_TREE":
				message := refused(t, response, http.StatusConflict, tc.code)
				if want := member + " runs in the tree of " + tc.governing + ", not " + adoptionTree; message != want {
					t.Errorf("release refusal = %q, want %q", message, want)
				}
			case "ISSUE_OUTSIDE_TREE":
				refused(t, response, http.StatusForbidden, tc.code)
			default:
				if response.Code != http.StatusOK {
					t.Errorf("release = %d %s, want 200", response.Code, response.Body)
				}
			}
			got := a.record(member)
			if tc.adopt {
				want := []statusWrite{{issue: member, status: "todo", seq: 2}}
				if got.Tree != adoptionTree || got.ManagedAway || got.Generation <= before.Generation || !reflect.DeepEqual(a.statuses.writes, want) {
					t.Errorf("release left %+v and Dispatch writes %+v; want a new generation in %s and writes %+v", got, a.statuses.writes, adoptionTree, want)
				}
				if descendant := a.record(inGoverningTree); descendant.Tree != adoptionTree || descendant.Generation != 2 {
					t.Errorf("governed descendant = %+v, want it to move with %s", descendant, member)
				}
				if descendant := a.record(inFormerTree); descendant.Tree != tc.old || descendant.Generation != 1 {
					t.Errorf("untransferred descendant = %+v, want it to stay in %s", descendant, tc.old)
				}
				if descendant := a.record(movedFormerRoot); descendant.Tree != adoptionTree || descendant.Generation != 2 ||
					descendant.ManagingTree() != adoptionTree {
					t.Errorf("transferred former root = %+v, want it to move as a descendant of %s", descendant, member)
				}
			} else if !reflect.DeepEqual(got, before) || len(a.statuses.writes) != 0 {
				t.Errorf("release changed the member from %+v to %+v and wrote %+v to Dispatch", before, got, a.statuses.writes)
			}
		})
	}
}

// A member of a parked tree whose work merged, standing in verifying when its root was parked,
// is released into a live tree in one wave with two other members of that parked tree: a sibling
// that has no pull request of its own (its approved work rode in the merged member's pull
// request) and a member whose pull request is still open. The adoption parks each at done
// (workflow's moveIntoTree), and the release's todo is a request for new work on each (D17):
//
//   - The adoption deletes the merged pull request's row with the generation it leaves
//     (moveIntoTree's ClearGeneration, which keeps the merge as the issue's snapshot), so from
//     then on the record holds no pull request row of the issue: the snapshot is the record of
//     the merge. The merged member then starts its next change (workflow's RouteRequest reads
//     that snapshot, then StartRequestedChange), carrying the architect's request, and the change
//     keeps the merge and follows it (Issue.NextChangeFollows).
//   - The sibling never merged, so its todo reruns it as today (workflow's ReenterChild): no next
//     change, no merge and no pull request row, since none was ever its own.
//   - The open pull request stays, open, across both generations the release gives its issue.
//
// The architect then stops the merged member's first task and withdraws the request, which is
// the change's one reason, since the merged pull request already holds the whole change. At the
// next read of the checks the change ends with no pull request (workflow's endChange): the member
// stands in verifying again at the same generation with its merge kept, and nothing queues a new
// branch or an implementer's start for it.
func TestReleaseOfAMergedParkedMemberStartsANextChangeThatFollowsItsMerge(t *testing.T) {
	const parked, member, sibling, open = "LEGION-700", "LEGION-701", "LEGION-703", "LEGION-704"
	const mergedPR, openPR = 42, 43
	merge := record.Merge{Repo: "acme/widgets", Number: mergedPR, Base: "main", Head: strings.Repeat("8", 40), SHA: strings.Repeat("6", 40),
		MergedAt: time.Date(2026, 12, 16, 5, 16, 50, 0, time.UTC)}
	a := newAdoptionHarness(t, 4)
	ctx := context.Background()
	lingered := time.Now().Add(-time.Hour)
	a.recordIssue(record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: parked,
		Phase: phase.Done, Generation: 3, Status: "backlog", DispatchStatus: "backlog", HandedOver: true, Rank: "C", LastDispatchSeq: 1, LingerUntil: &lingered})
	a.recordIssue(record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: member,
		Parent: record.ParentOf(parked), Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "B", LastDispatchSeq: 1})
	a.recordIssue(record.Issue{Key: sibling, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: sibling,
		Parent: record.ParentOf(parked), Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B1", LastDispatchSeq: 1})
	a.recordIssue(record.Issue{Key: open, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: open,
		Parent: record.ParentOf(parked), Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B2", LastDispatchSeq: 1})
	if err := store.Transact(ctx, a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := a.records.PutMergeSnapshot(ctx, tx, member, merge); err != nil {
			return err
		}
		if err := a.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: member, Repo: merge.Repo, Number: mergedPR,
			Branch: claim.IssueBranch(member), Base: merge.Base, HeadSHA: merge.Head, MergeSHA: merge.SHA, MergedAt: merge.MergedAt, Failing: []string{}}); err != nil {
			return err
		}
		return a.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: open, Repo: "acme/widgets", Number: openPR,
			Branch: claim.IssueBranch(open), Base: "main", HeadSHA: strings.Repeat("4", 40), Failing: []string{}})
	}); err != nil {
		t.Fatalf("seed the merged and the open pull request: %v", err)
	}
	pullRows := func(key string) int {
		t.Helper()
		return a.count(`select count(*) from pull_requests where issue = $1`, key)
	}
	defects := func(key string) []record.Defect {
		t.Helper()
		var got []record.Defect
		if err := store.Transact(ctx, a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got, err = a.records.Defects(ctx, tx, key)
			return err
		}); err != nil {
			t.Fatalf("read the defects of %s: %v", key, err)
		}
		return got
	}
	keepsMerge := func(when string, got record.Issue) {
		t.Helper()
		if got.Merge.Number != merge.Number || got.Merge.Repo != merge.Repo || got.Merge.SHA != merge.SHA || got.Merge.Head != merge.Head || got.Merge.Base != merge.Base {
			t.Fatalf("%s's merge %s = %+v, want the merge of #%d kept, %+v", member, when, got.Merge, mergedPR, merge)
		}
	}
	if pullRows(member) != 1 {
		t.Fatalf("%s holds %d pull request rows before the release, want its merged #%d", member, pullRows(member), mergedPR)
	}
	for _, key := range []string{member, sibling, open} {
		status := "in_progress"
		if key == member {
			status = "testing"
		}
		a.shows(key, status, adoptionTree, 2, false)
	}

	if recorder := a.release(member, sibling, open); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s, %s and %s = %d %s, want released", member, sibling, open, recorder.Code, recorder.Body)
	}

	// The adoption gives each its generation 2, parked at done, and the release's todo its
	// generation 3, which starts planning at a free slot of the live tree.
	got := a.record(member)
	if got.Tree != adoptionTree || got.Generation != 3 || got.NextChange != 3 || got.Phase != phase.Planning {
		t.Fatalf("%s after the release = %#v, want its next change 3 planning in the tree of %s", member, got, adoptionTree)
	}
	keepsMerge("after the release", got)
	if got.NextChangeFollows != mergedPR || got.NextChangeFollowsRepo != merge.Repo {
		t.Fatalf("%s's next change follows %s#%d, want %s#%d", member, got.NextChangeFollowsRepo, got.NextChangeFollows, merge.Repo, mergedPR)
	}
	if n := pullRows(member); n != 0 {
		t.Fatalf("%s holds %d pull request rows after the release, want none: the adoption's clear deletes the merged row, and the snapshot keeps the merge", member, n)
	}
	var request record.Defect
	for _, defect := range defects(member) {
		if defect.Open() && defect.Kind == record.DefectKindRequest {
			if request.ID != 0 {
				t.Fatalf("%s carries a second open request %+v beside %+v, want the release's one", member, defect, request)
			}
			request = defect
		}
	}
	if request.ID == 0 || request.Role != claim.RoleArchitect || request.CarriedBy != 3 {
		t.Fatalf("%s's open request = %+v, want the architect's release request, carried by change 3", member, request)
	}

	if got := a.record(sibling); got.Tree != adoptionTree || got.Generation != 3 || got.NextChange != 0 || got.Merge.Number != 0 || got.Phase != phase.Planning {
		t.Fatalf("%s after the release = %#v, want it rerun as today at generation 3, planning, with no next change and no merge", sibling, got)
	}
	if n := pullRows(sibling); n != 0 {
		t.Fatalf("%s holds %d pull request rows after the release, want none: no pull request was ever its own", sibling, n)
	}
	if got := defects(sibling); len(got) != 0 {
		t.Fatalf("%s carries %+v after the release, want no request: its rerun carries none", sibling, got)
	}

	if got := a.record(open); got.Tree != adoptionTree || got.Generation != 3 || got.NextChange != 0 {
		t.Fatalf("%s after the release = %#v, want it rerun as today at generation 3", open, got)
	}
	if n := a.count(`select count(*) from pull_requests where issue = $1 and number = $2 and state = 'open'`, open, openPR); n != 1 || pullRows(open) != 1 {
		t.Fatalf("%s holds %d open rows of #%d among %d rows after the release, want its open pull request kept, alone", open, n, openPR, pullRows(open))
	}

	// The architect stops the change's first task before it acts, and withdraws the request.
	if stopped := stopTask(a.harness, a.architect.grant(t), member, plan.DefaultTask); stopped.Code != http.StatusOK {
		t.Fatalf("stop the first task of %s = %d %s, want 200", member, stopped.Code, stopped.Body)
	}
	if got := a.record(member); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Planning {
		t.Fatalf("%s after its task's stop = %#v, want it held from planning", member, got)
	}
	branchRows := a.count(`select count(*) from outbox where issue = $1 and kind = $2`, member, string(record.OutboxKindIssueBranch))
	withdrawn := withdrawDefectAs(a.harness, a.architect.grant(t), member, strconv.FormatInt(request.ID, 10),
		fmt.Sprintf("The release asked for no new work: #%d, merged, holds the whole change.", mergedPR))
	if withdrawn.Code != http.StatusOK || !strings.Contains(withdrawn.Body.String(), `"withdrawn"`) {
		t.Fatalf("withdraw request %d of %s = %d %s, want withdrawn", request.ID, member, withdrawn.Code, withdrawn.Body)
	}
	a.apply("read-after-withdrawal", intake.CloseChecksRead{Issue: member, Generation: 3, ReadAt: time.Now().Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: member}}})

	got = a.record(member)
	if got.Phase != phase.Verifying || got.Generation != 3 || got.NextChange != 0 || got.Tree != adoptionTree {
		t.Fatalf("%s after the withdrawal and a read = %#v, want it in verifying at generation 3 with its change ended", member, got)
	}
	keepsMerge("after its change ended", got)
	if n := pullRows(member); n != 0 {
		t.Fatalf("%s holds %d pull request rows after its change ended, want none: the change opened none", member, n)
	}
	if n := a.count(`select count(*) from outbox where issue = $1 and kind = $2`, member, string(record.OutboxKindIssueBranch)); n != branchRows {
		t.Fatalf("%s has %d branch rows after the withdrawal, want the %d it had: the end of the change makes no branch", member, n, branchRows)
	}
	if n := a.count(`select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2`,
		member, string(claim.RoleImplementer)); n != 0 {
		t.Fatalf("%s has %d implementer starts queued, want none: no step of the change ran", member, n)
	}
}

// A member of a parked tree that a person made a child of a live tree in Dispatch takes the plan
// the live tree's architect gives before it releases the member. register_plan takes that plan at
// generation 0, where it waits for the member's first step, and the first step the release starts
// in the live tree runs it. The member's own architect gave an earlier version in the parked tree,
// which stays an owner's version after the move, as INFRA-8632's and INFRA-8633's did. Before,
// the live tree's architect was refused ISSUE_OUTSIDE_TREE until the release. That release started
// the member's first step at once on the member's own last version, so the architect's version
// could only change the text of the task already running, or was refused for that running task.
// The controls are four gives the release would not run at a first step of the issue's run: one
// by an architect of a tree that the member's Dispatch parent chain does not reach, one for a
// member of a live tree that a person moved under the architect's tree, which no release takes,
// one for a member of the parked tree whose pull request merged while its set held it in merging,
// whose release starts a next change, and one for a root handed over as a root of its own, which
// no release takes back. Each is still refused ISSUE_OUTSIDE_TREE and writes nothing.
func TestAPlanGivenBeforeAParkedTreesMembersReleaseIsTheOneItsFirstStepRuns(t *testing.T) {
	const parked, member, mergedMember, otherTree, liveRoot, liveMember, handedRoot = "LEGION-700", "LEGION-701", "LEGION-702", "LEGION-720", "LEGION-730", "LEGION-731", "LEGION-740"
	const memberDoc, liveMemberDoc, mergedMemberDoc, handedRootDoc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d03", "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d04",
		"8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d05", "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d06"
	a := newAdoptionHarness(t, 2)
	lingered := time.Now().Add(-time.Hour)
	a.recordIssue(record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: parked,
		Phase: phase.Done, Generation: 3, Status: "backlog", DispatchStatus: "backlog", HandedOver: true, Rank: "C", LastDispatchSeq: 1, LingerUntil: &lingered})
	a.recordIssue(record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: member,
		Parent: record.ParentOf(parked), Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1})
	project, err := claim.ProjectToken(testDispatchProject)
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken(project, member, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	// The member's own architect gave version 1 in the parked tree. The record stands at its planner step.
	if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: member, Generation: 2, Version: 1, ArtifactID: memberDoc, Source: record.PlanSourceOwner,
			GivenBy: own, GivenAt: time.Now().Add(-2 * time.Hour)}
		task := record.PlanTask{Issue: member, Generation: 2, Task: "a", PlanVersion: 1, BlockText: "Version one.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: member, Generation: 2, Task: "a", Position: 1, Role: "planner", Type: "planning", Agent: claim.Agent(claim.RolePlanner)},
			{Issue: member, Generation: 2, Task: "a", Position: 2, Role: "implementer", Type: "implementation", Agent: claim.Agent(claim.RoleImplementer)},
		}
		if err := a.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		stored, err := a.records.Plan(ctx, tx, member, 2)
		if err != nil {
			return err
		}
		running, _ := stored.TaskOf("a")
		return a.records.MoveTask(ctx, tx, running.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan the member's own architect gave in the parked tree: %v", err)
	}
	block := func(text string) dispatch.DocumentBlock {
		return dispatch.DocumentBlock{ID: "a", Type: plan.TaskBlockType, Attributes: map[string]string{"steps": "planner implementer reviewer"}, Text: text}
	}
	a.shows(member, "in_progress", adoptionTree, 2, false)
	a.statuses.documents = map[string]string{memberDoc: member, liveMemberDoc: liveMember, mergedMemberDoc: mergedMember, handedRootDoc: handedRoot}
	a.statuses.approvals = map[string]dispatch.Approval{memberDoc: {State: "none", LatestVersion: 2}, liveMemberDoc: {State: "none", LatestVersion: 1},
		mergedMemberDoc: {State: "none", LatestVersion: 1}, handedRootDoc: {State: "none", LatestVersion: 1}}
	a.statuses.plans = map[string]dispatch.DocumentVersion{}
	a.statuses.givePlan(memberDoc, 1, block("Version one."))
	a.statuses.givePlan(memberDoc, 2, block("Version two."))
	a.statuses.givePlan(liveMemberDoc, 1, block("Version one."))
	a.statuses.givePlan(mergedMemberDoc, 1, block("Version one."))
	a.statuses.givePlan(handedRootDoc, 1, block("Version one."))

	t.Run("an architect of a tree the member's Dispatch parent chain does not reach is refused", func(t *testing.T) {
		other := newLiveClaim(t, a.harness, otherTree, claim.RoleArchitect)
		a.recordIssue(record.Issue{Key: otherTree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: otherTree, Project: testDispatchProject, Title: otherTree,
			Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "E"})
		refused(t, registerPlan(a.harness, other.grant(t), member, memberDoc, 2), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
		if got := a.planAt(member, 0); got != nil {
			t.Fatalf("the refused plan wrote %+v at generation 0, want nothing", got.Version)
		}
	})

	t.Run("a member of a live tree that a person moved under the architect's tree is refused", func(t *testing.T) {
		a.recordIssue(record.Issue{Key: liveRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: liveRoot, Project: testDispatchProject, Title: liveRoot,
			Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "F"})
		a.recordIssue(record.Issue{Key: liveMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: liveRoot, Project: testDispatchProject, Title: liveMember,
			Parent: record.ParentOf(liveRoot), Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "F1", LastDispatchSeq: 1})
		a.shows(liveMember, "in_progress", adoptionTree, 2, false)
		refused(t, registerPlan(a.harness, a.architect.grant(t), liveMember, liveMemberDoc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
		if got := a.planAt(liveMember, 0); got != nil {
			t.Fatalf("the refused plan wrote %+v at generation 0, want nothing", got.Version)
		}
	})

	t.Run("a member of the parked tree whose pull request merged is refused", func(t *testing.T) {
		// Its own pull request merged while the other pull requests of its set held it in merging, so
		// its merge history is answered and its release starts a next change, whose first step takes
		// no earlier generation's plan.
		a.recordIssue(record.Issue{Key: mergedMember, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: mergedMember,
			Parent: record.ParentOf(parked), Phase: phase.Merging, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B4", LastDispatchSeq: 1})
		if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return a.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: mergedMember, Repo: "acme/widgets",
				Number: 77, Branch: claim.IssueBranch(mergedMember), HeadSHA: strings.Repeat("7", 40), MergeSHA: strings.Repeat("e", 40), Failing: []string{}, Generation: 1})
		}); err != nil {
			t.Fatalf("merge the pull request of %s: %v", mergedMember, err)
		}
		a.shows(mergedMember, "in_progress", adoptionTree, 2, false)
		refused(t, registerPlan(a.harness, a.architect.grant(t), mergedMember, mergedMemberDoc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
		if got := a.planAt(mergedMember, 0); got != nil {
			t.Fatalf("the refused plan wrote %+v at generation 0, want nothing", got.Version)
		}
	})

	t.Run("a root handed over as a root of its own is refused", func(t *testing.T) {
		// It left its tree as a root of its own, so no release takes it back (RanAsRoot).
		a.recordIssue(record.Issue{Key: handedRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: handedRoot, Project: testDispatchProject, Title: handedRoot,
			Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", HandedOver: true, HandedOverFrom: adoptionTree, Rank: "G", LastDispatchSeq: 1})
		a.shows(handedRoot, "todo", adoptionTree, 2, true)
		refused(t, registerPlan(a.harness, a.architect.grant(t), handedRoot, handedRootDoc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
		if got := a.planAt(handedRoot, 0); got != nil {
			t.Fatalf("the refused plan wrote %+v at generation 0, want nothing", got.Version)
		}
	})

	recorder := registerPlan(a.harness, a.architect.grant(t), member, memberDoc, 2)
	if recorder.Code != http.StatusOK {
		t.Fatalf("register_plan of %s before its release = %d %s, want version 2 taken", member, recorder.Code, recorder.Body)
	}
	var answer PlanRegisterResponse
	decodeInto(t, recorder, &answer)
	if answer.Plan.Version != 2 || len(answer.Plan.Tasks) != 1 || len(answer.Plan.Tasks[0].Running) != 0 {
		t.Fatalf("register_plan answered %+v, want version 2 with task a running nowhere yet", answer.Plan)
	}

	if recorder := a.release(member); recorder.Code != http.StatusOK {
		t.Fatalf("release of %s = %d %s, want released", member, recorder.Code, recorder.Body)
	}
	// The adoption parks it at done at generation 3, and the release's todo runs it again at 4,
	// where a slot stands free and the gate is open, so its first step starts in the release.
	a.assertJoinedAndPlanning(member, 4)
	stored := a.planAt(member, 4)
	if stored == nil || stored.Version.ArtifactID != memberDoc || stored.Version.Version != 2 || stored.Version.GivenBy != a.architect.token {
		t.Fatalf("the plan of %s's first step in the tree of %s = %+v, want version 2, given by %s before the release", member, adoptionTree, stored, a.architect.token)
	}
	if task, ok := stored.TaskOf("a"); !ok || task.BlockText != "Version two." || task.State != record.TaskRunning ||
		task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("task a of %s's first step = %+v, want version two's text running at its planner step", member, task)
	}
}

// A plan given before a release waits for it where that release runs the issue at a first step,
// and register_plan decides that as the release does. Each case runs on a harness of its own:
//   - A parked tree's member at done whose work never merged, as a person's move to the backlog
//     leaves one, is run again at a first step by its release, so the plan is taken at generation 0
//     and that first step runs it.
//   - A member Dispatch shows done is one no release takes, so the plan is refused
//     ISSUE_ALREADY_RELEASED and nothing waits.
//   - A queued root given version 2 and then version 1: the lower version is refused
//     PLAN_VERSION_OLD, and version 2 still waits. The releasing architect's own version is no
//     earlier owner's: its givers are judged in the tree the release takes the root into.
//   - A parked member whose generation 0 holds a version of another document that the parked
//     tree's architect gave: that architect is an earlier owner in the releasing tree, so the
//     version is set aside, and the first step runs the releasing architect's plan.
//   - A parked member in retro holding a live slot binding: a plan waiting at generation 0 changes
//     no task of the binding's generation, so the binding stands.
func TestAPlanGivenBeforeAReleaseWaitsWhereTheReleaseRunsAFirstStep(t *testing.T) {
	const parked, member = "LEGION-800", "LEGION-801"
	const doc, otherDoc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d81", "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d82"
	project, err := claim.ProjectToken(testDispatchProject)
	if err != nil {
		t.Fatal(err)
	}
	// parkedTree seeds the parked tree holding member at at, with Dispatch showing member at
	// dispatchStatus under adoptionTree; doc holds version 1 (implementer reviewer) and 2 (planner
	// implementer reviewer), and otherDoc version 1 (implementer reviewer). Each plan's reviewer
	// attests its implementer's work, which the workflow asks of a plan.
	parkedTree := func(t *testing.T, a *adoptionHarness, at phase.Phase, generation uint64, status, dispatchStatus string) {
		t.Helper()
		lingered := time.Now().Add(-time.Hour)
		a.recordIssue(record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: parked,
			Phase: phase.Done, Generation: 3, Status: "backlog", DispatchStatus: "backlog", HandedOver: true, Rank: "C", LastDispatchSeq: 1, LingerUntil: &lingered})
		a.recordIssue(record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parked, Project: testDispatchProject, Title: member,
			Parent: record.ParentOf(parked), Phase: at, Generation: generation, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: 1})
		a.shows(member, dispatchStatus, adoptionTree, 2, false)
		a.statuses.documents = map[string]string{doc: member, otherDoc: member}
		a.statuses.approvals = map[string]dispatch.Approval{doc: {State: "none", LatestVersion: 2}, otherDoc: {State: "none", LatestVersion: 1}}
		a.statuses.plans = map[string]dispatch.DocumentVersion{}
		a.statuses.givePlan(doc, 1, taskBlock("a", "implementer reviewer"))
		a.statuses.givePlan(doc, 2, taskBlock("a", "planner implementer reviewer"))
		a.statuses.givePlan(otherDoc, 1, taskBlock("a", "implementer reviewer"))
	}
	// putPlan writes version 1 of artifact for member at generation, task a waiting on implementer
	// and reviewer, given by giver an hour ago.
	putPlan := func(t *testing.T, a *adoptionHarness, generation uint64, artifact string, giver claim.Token) {
		t.Helper()
		if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			v := record.PlanVersion{Issue: member, Generation: generation, Version: 1, ArtifactID: artifact, Source: record.PlanSourceOwner,
				GivenBy: giver, GivenAt: time.Now().Add(-time.Hour)}
			task := record.PlanTask{Issue: member, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Do the change.", State: record.TaskWaiting}
			steps := []record.PlanStep{
				{Issue: member, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent(claim.RoleImplementer)},
				{Issue: member, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: claim.Agent(claim.RoleReviewer)},
			}
			return a.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
		}); err != nil {
			t.Fatalf("seed version 1 of %s at generation %d: %v", artifact, generation, err)
		}
	}
	// runs asserts member planning at generation in adoptionTree on version of artifact, given by
	// the releasing architect.
	runs := func(t *testing.T, a *adoptionHarness, generation uint64, artifact string, version int) {
		t.Helper()
		a.assertJoinedAndPlanning(member, generation)
		stored := a.planAt(member, generation)
		if stored == nil || stored.Version.ArtifactID != artifact || stored.Version.Version != version || stored.Version.GivenBy != a.architect.token {
			t.Fatalf("the plan of %s's first step = %+v, want version %d of %s given by %s", member, stored, version, artifact, a.architect.token)
		}
	}

	t.Run("a parked member at done that never merged takes the plan, and its first step runs it", func(t *testing.T) {
		a := newAdoptionHarness(t, 2)
		parkedTree(t, a, phase.Done, 1, "backlog", "backlog")
		if recorder := registerPlan(a.harness, a.architect.grant(t), member, doc, 2); recorder.Code != http.StatusOK {
			t.Fatalf("register_plan before the release = %d %s, want version 2 taken", recorder.Code, recorder.Body)
		}
		if release := a.release(member); release.Code != http.StatusOK {
			t.Fatalf("release of %s = %d %s, want released", member, release.Code, release.Body)
		}
		runs(t, a, 3, doc, 2)
	})

	t.Run("a member Dispatch shows done is refused", func(t *testing.T) {
		a := newAdoptionHarness(t, 2)
		parkedTree(t, a, phase.Planning, 2, "in_progress", "done")
		refused(t, registerPlan(a.harness, a.architect.grant(t), member, doc, 1), http.StatusConflict, "ISSUE_ALREADY_RELEASED")
		if got := a.planAt(member, 0); got != nil {
			t.Fatalf("the refused plan wrote %+v at generation 0, want nothing", got.Version)
		}
	})

	t.Run("a lower version given after a higher one is refused, and the higher one waits", func(t *testing.T) {
		a := newAdoptionHarness(t, 1)
		a.observe(adoptionChild, 1, "todo", "", true)
		if got := a.record(adoptionChild); got.Tree != adoptionChild {
			t.Fatalf("%s = %#v, want a queued root of its own", adoptionChild, got)
		}
		a.shows(adoptionChild, "todo", adoptionTree, 2, true)
		a.statuses.documents = map[string]string{doc: adoptionChild}
		a.statuses.approvals = map[string]dispatch.Approval{doc: {State: "none", LatestVersion: 2}}
		a.statuses.plans = map[string]dispatch.DocumentVersion{}
		a.statuses.givePlan(doc, 1, taskBlock("a", "implementer reviewer"))
		a.statuses.givePlan(doc, 2, taskBlock("a", "planner implementer reviewer"))
		if recorder := registerPlan(a.harness, a.architect.grant(t), adoptionChild, doc, 2); recorder.Code != http.StatusOK {
			t.Fatalf("register_plan of version 2 = %d %s, want it taken", recorder.Code, recorder.Body)
		}
		refused(t, registerPlan(a.harness, a.architect.grant(t), adoptionChild, doc, 1), http.StatusConflict, "PLAN_VERSION_OLD")
		if stored := a.planAt(adoptionChild, 0); stored == nil || stored.Version.Version != 2 {
			t.Fatalf("the plan waiting at generation 0 = %+v, want version 2", stored)
		}
	})

	t.Run("an earlier owner's version at generation 0 is set aside, and the first step runs the release's plan", func(t *testing.T) {
		a := newAdoptionHarness(t, 2)
		parkedTree(t, a, phase.Planning, 2, "in_progress", "in_progress")
		a.statuses.givePlan(doc, 2, taskBlock(plan.DefaultTask, "planner implementer reviewer"))
		parkedArchitect, err := claim.NewToken(project, parked, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		putPlan(t, a, 0, otherDoc, parkedArchitect)
		if recorder := registerPlan(a.harness, a.architect.grant(t), member, doc, 2); recorder.Code != http.StatusOK {
			t.Fatalf("register_plan of another document over the parked tree's architect's = %d %s, want it taken", recorder.Code, recorder.Body)
		}
		if release := a.release(member); release.Code != http.StatusOK {
			t.Fatalf("release of %s = %d %s, want released", member, release.Code, release.Body)
		}
		runs(t, a, 4, doc, 2)
	})

	t.Run("a plan waiting at generation 0 leaves the member's live slot binding", func(t *testing.T) {
		a := newAdoptionHarness(t, 2)
		own, err := claim.NewToken(project, member, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		putPlan(t, a, 2, doc, own)
		parkedTree(t, a, phase.Retro, 2, "retro", "retro")
		if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return a.records.BindSlot(ctx, tx, member, record.SlotBinding{Tree: parked, Generation: 2, Task: "a", PullRequest: 7, ReviewEntry: 1, Head: "abc", ApprovedAt: time.Now()})
		}); err != nil {
			t.Fatalf("bind the slot of %s: %v", member, err)
		}
		for version := 1; version <= 2; version++ {
			if recorder := registerPlan(a.harness, a.architect.grant(t), member, doc, version); recorder.Code != http.StatusOK {
				t.Fatalf("register_plan of version %d = %d %s, want it taken at generation 0", version, recorder.Code, recorder.Body)
			}
		}
		if got := a.record(member); got.LiveSlotBinding() == nil {
			t.Fatalf("%s after version 2 at generation 0 holds binding %+v, want its live binding of generation 2", member, got.SlotBinding)
		}
	})
}

// planAt is the plan of key at generation, nil where the generation holds none.
func (a *adoptionHarness) planAt(key string, generation uint64) *record.StoredPlan {
	a.t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(context.Background(), a.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = a.records.Plan(ctx, tx, key, generation)
		return err
	}); err != nil {
		a.t.Fatalf("read the plan of %s at generation %d: %v", key, generation, err)
	}
	return stored
}

// A queued root the release adopts and starts, waiting on nothing, is named started: the records
// the answer compares are read before the adoption writes anything.

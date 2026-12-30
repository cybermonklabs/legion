package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// These cases ask the daemon that RECEIVES a stop one question (R36: a stop holds the open
// descendants of the stopped issue at every depth, across projects): does a running grandchild in
// this project end stopped and released, attributed to the stopping issue, when the issue between
// them is closed, is recorded here but stands outside the workflow (icebox, backlog or triage, with
// or without an earlier stop of its own), or is missing from this daemon's records? And does the
// intermediate keep its state and any earlier stop (Main's ruling: a stop passing through a parked
// intermediate takes no new mark on it, since a mark changes how it can resume)?
//
// The tree, all in this project (LEGION) unless named otherwise:
//
//	gcParent ─┬─ <the stopped issue> ── gcMiddle ─┬─ gcGrandchild  running, a tree of its own
//	          │                                    ├─ gcHeld        running, held by gcEarlier's stop
//	          │                                    └─ gcNewChild    created only after the stop
//	          └─ gcSibling
//	gcUnrelated, a tree of its own
//
// In the shape with an unrecorded parent of the grandchild, gcLink, an open issue this daemon does
// not record, stands between gcMiddle and gcGrandchild, so the grandchild's own parent is unrecorded
// while the intermediate above it is recorded.
//
// On the notice route the stopped issue is another project's (gcSource, or gcParkedChild for its
// managing parent's park), so this daemon learns of the stop only from issue.stopped notices.
// TREE's producer (Main 23:53Z, fix (a)) sends one to every open row below the stopped issue, so
// the grandchild gets its own. The receiver does not walk beneath a recipient outside the workflow
// or one it does not record: workflow/linger.go:1095 returns for an unrecorded recipient and
// linger.go:1100 for one stopReaches (linger.go:924-926) refuses. The positive notice cases
// therefore depend on the producer's direct notices, and the intermediate-only control shows it.
//
// On the local route the stopped issue is gcStopped, a child of gcParent, and the daemon learns of
// the stop from its own Dispatch move: the custody write marks what lifecycleIssues finds by walking
// Dispatch's children (task_reconcile.go), and in the same fact the workflow engine ends the work of
// the trees beneath (ApplyStop, RootsBeneath). The producer also sends this project's rows their own
// notices for that stop, in no fixed order with the move. Where the move lands first, its custody
// mark makes the notice's stopReached return at linger.go:1100, so the move's own walk must stop
// and release the grandchild; the move-only cases measure that walk by itself.
//
// Each case goes through the issue worker as production feeds it (taskIssueQueue.offer, then
// reconcile), with the workflow engine as its lifecycle handler under taskSynchronize. The worker's
// own wakes run live and every step waits for them to settle. Only the snapshot apply (task custody)
// is left out, so a grandchild's stop is read from its record: its stop mark, its leave, and the
// release of its working claim.
const (
	gcParent        = "LEGION-520"
	gcSibling       = "LEGION-521"
	gcStopped       = "LEGION-522"
	gcMiddle        = "LEGION-523"
	gcGrandchild    = "LEGION-524"
	gcHeld          = "LEGION-525"
	gcUnrelated     = "LEGION-526"
	gcNewChild      = "LEGION-527"
	gcLink          = "LEGION-528"
	gcSource        = "OTHER-41"
	gcParkedChild   = "OTHER-42"
	gcEarlierMiddle = "OTHER-98"
	gcEarlier       = "OTHER-99"
	gcRepo          = "acme/widgets"

	gcBySeq int64 = 14
)

var (
	gcPerson  = dispatch.Actor{Kind: "user", ID: "smoke"}
	gcManager = dispatch.Actor{Kind: "session", ID: "ses-gc-managing-architect"}
)

type gcRoute string

const (
	gcNotice gcRoute = "notice"
	gcLocal  gcRoute = "local"
)

type gcShape struct {
	name        string
	status      string // the intermediate's Dispatch status
	recorded    bool   // whether this daemon records the intermediate
	earlierStop string // the source of a stop that already holds the intermediate
	link        bool   // gcLink, open and unrecorded here, is the grandchild's parent below gcMiddle
}

func (s gcShape) closed() bool { return s.status == record.DoneStatus }

var gcShapes = []gcShape{
	{name: "closed intermediate", status: record.DoneStatus, recorded: true},
	{name: "icebox intermediate", status: "icebox", recorded: true},
	{name: "backlog intermediate", status: "backlog", recorded: true},
	{name: "triage intermediate", status: "triage", recorded: true},
	{name: "icebox intermediate held by an earlier stop", status: "icebox", recorded: true, earlierStop: gcEarlierMiddle},
	{name: "unrecorded intermediate", status: "todo"},
	{name: "closed intermediate above an unrecorded parent", status: record.DoneStatus, recorded: true, link: true},
}

// grandchildParent names the grandchild's parent: gcLink where the shape has it, else gcMiddle.
func (s gcShape) grandchildParent() string {
	if s.link {
		return gcLink
	}
	return gcMiddle
}

// gcNoticeCause is a stop of another project's issue as the receiving daemon sees it. Dispatch sends
// `backlog` for a move into backlog, icebox or triage, and for the managing parent's park, which is a
// move to backlog; it sends `cancelled` for a reasoned cancellation (issue_stop_fanout.go
// stopCauseOf). On the wire these differ only in the source issue and the cause.
type gcNoticeCause struct {
	name   string
	by     string
	status string // the source's Dispatch status after its stop
	wire   string
	actor  dispatch.Actor
}

var (
	gcNoticeBacklog      = gcNoticeCause{name: "backlog", by: gcSource, status: "backlog", wire: "backlog", actor: gcPerson}
	gcNoticeCancellation = gcNoticeCause{name: "reasoned cancellation", by: gcSource, status: record.DoneStatus, wire: "cancelled", actor: gcPerson}
	gcNoticeCauses       = []gcNoticeCause{
		{name: "icebox", by: gcSource, status: "icebox", wire: "backlog", actor: gcPerson},
		gcNoticeBacklog,
		{name: "triage", by: gcSource, status: "triage", wire: "backlog", actor: gcPerson},
		gcNoticeCancellation,
		{name: "managing parent's park", by: gcParkedChild, status: "backlog", wire: "backlog", actor: gcManager},
	}
)

// gcLocalCause is a stop of this project's gcStopped by its own Dispatch move. A person's move marks
// gcStopped itself (F1/F3: a person's own backlog still marks the child); the managing parent's park
// does not (R35: that parent may resume the child it parked, which a mark refuses with
// CHILD_STOPPED). A reasoned cancellation is a close, not a lifecycle move, so it does not arrive on
// this route.
type gcLocalCause struct {
	name       string
	status     string
	actor      dispatch.Actor
	statusRole string
	marksSelf  bool
}

var (
	gcLocalBacklog = gcLocalCause{name: "person's backlog", status: "backlog", actor: gcPerson, marksSelf: true}
	gcLocalPark    = gcLocalCause{name: "managing parent's park", status: "backlog", actor: gcManager, statusRole: "managing_parent"}
	gcLocalCauses  = []gcLocalCause{
		{name: "person's icebox", status: "icebox", actor: gcPerson, marksSelf: true},
		gcLocalBacklog,
		{name: "person's triage", status: "triage", actor: gcPerson, marksSelf: true},
		gcLocalPark,
	}
)

// requireSourceMark holds gcStopped stopped by itself after a person's move and unmarked after the
// managing parent's park.
func (c gcLocalCause) requireSourceMark(r *gcRig) func(stage string) {
	return func(stage string) {
		r.t.Helper()
		want := ""
		if c.marksSelf {
			want = gcStopped
		}
		if got := readIssue(r.t, r.pool, gcStopped); got == nil || got.StoppedBy != want {
			r.t.Errorf("%s: %s after the %s is %+v, want it stopped by %q", stage, gcStopped, c.name, got, want)
		}
	}
}

// TestAStopNoticeOnTheIntermediateAndOnItsGrandchildActsOnce delivers, for each cause and each
// intermediate, the issue.stopped notices TREE's producer sends: one on every open row below the
// stopped issue, so the intermediate (where it is open), the grandchild and the held issue each get
// their own. The running grandchild must end stopped by the source, out of the workflow, with one
// release of its working claim. The intermediate keeps its state and any earlier stop. The parent,
// the sibling, an unrelated tree and the held issue (with its earlier stop) stay as they were. The
// same notices again with the daemon's walk change nothing, and after the grandchild runs again on
// its own move and a new issue opens under the intermediate, neither the replayed notices (the same
// events, and the same source sequence under new events) nor the walk stops either of them.
func TestAStopNoticeOnTheIntermediateAndOnItsGrandchildActsOnce(t *testing.T) {
	t.Parallel()
	for _, cause := range gcNoticeCauses {
		for _, shape := range gcShapes {
			t.Run(cause.name+"/"+shape.name, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcNotice, shape, cause.by, cause.status)
				recipients := r.openBelow()
				r.runGrandchildStop(r.notices(cause.actor, cause.wire, gcBySeq, recipients...), func() []intake.IssueHint {
					return r.notices(cause.actor, cause.wire, gcBySeq, recipients...)
				}, nil)
			})
		}
	}
}

// TestAStopNoticeOnTheIntermediateAloneDoesNotReachItsGrandchild is the control the positive notice
// cases need to be able to fail: the shape the fan-out sent at 783c2d3b, a notice on the
// intermediate alone. The receiver does not walk beneath a recipient outside the workflow or one it
// does not record (linger.go:1095, :1100), so the grandchild stays running and unmarked and nothing
// else moves. The grandchild's stop in the positive cases comes from its own notice.
func TestAStopNoticeOnTheIntermediateAloneDoesNotReachItsGrandchild(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcNoticeCause{gcNoticeBacklog, gcNoticeCancellation} {
		for _, shape := range gcShapes {
			t.Run(cause.name+"/"+shape.name, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcNotice, shape, cause.by, cause.status)
				for _, hint := range r.notices(cause.actor, cause.wire, gcBySeq, gcMiddle) {
					r.read(hint)
				}
				r.walk()
				const stage = "after a notice on the intermediate alone and the daemon's walk"
				r.requireUntouched(stage, gcGrandchild, "")
				r.requireIntermediateUnchanged(stage)
				r.requireBystandersUntouched(stage)
			})
		}
	}
}

// TestEachLocalStopCauseStopsTheRunningGrandchildPastEachIntermediate is the local route with
// gcStopped's own move alone, before any notice: the move's own walk must reach the grandchild. The
// grandchild must end stopped by gcStopped, out of the workflow, with one release; the intermediate
// keeps its state and any earlier stop; a person's move marks gcStopped itself and the managing
// parent's park leaves it unmarked.
func TestEachLocalStopCauseStopsTheRunningGrandchildPastEachIntermediate(t *testing.T) {
	t.Parallel()
	for _, cause := range gcLocalCauses {
		for _, shape := range gcShapes {
			t.Run(cause.name+"/"+shape.name, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, shape, gcStopped, "")
				move := r.localMove(cause.status, cause.actor, cause.statusRole)
				r.runGrandchildStop([]intake.IssueHint{move}, nil, cause.requireSourceMark(r))
			})
		}
	}
}

// TestALocalStopAndItsOwnNoticesActOnceInEitherOrder delivers gcStopped's move together with the
// notices the producer sends this project's open rows below it for that stop (by gcStopped at the
// move's sequence), in both orders. Either the notice or the move's walk stops the grandchild, never
// both: one stop mark, one release. The replays are the same events only: the producer commits one
// notice per recipient with the stop or not at all (issue_stop_fanout.go:99-101).
func TestALocalStopAndItsOwnNoticesActOnceInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcLocalCause{gcLocalBacklog, gcLocalPark} {
		for _, shape := range gcShapes {
			for _, noticesFirst := range []bool{false, true} {
				order := "move first"
				if noticesFirst {
					order = "notices first"
				}
				t.Run(cause.name+"/"+shape.name+"/"+order, func(t *testing.T) {
					t.Parallel()
					r := newGCRig(t, gcLocal, shape, gcStopped, "")
					move := r.localMove(cause.status, cause.actor, cause.statusRole)
					notices := r.notices(cause.actor, "backlog", move.Revision, r.openBelow()...)
					first := slices.Concat([]intake.IssueHint{move}, notices)
					if noticesFirst {
						first = slices.Concat(notices, []intake.IssueHint{move})
					}
					r.runGrandchildStop(first, nil, cause.requireSourceMark(r))
				})
			}
		}
	}
}

// TestAGrandchildStopNeedsAStop holds the controls: what reaches the grandchild must be a stop.
func TestAGrandchildStopNeedsAStop(t *testing.T) {
	t.Parallel()
	// A refused cancellation commits nothing, so Dispatch sends no notification and the stopped
	// issue's record and Dispatch row stay as they were. The daemon's own walk, alone, must stop
	// nothing: the intermediate's status is no stop of what lies beneath it.
	for _, route := range []gcRoute{gcNotice, gcLocal} {
		for _, shape := range gcShapes {
			t.Run("refused cancellation/"+string(route)+"/"+shape.name, func(t *testing.T) {
				t.Parallel()
				by := gcStopped
				if route == gcNotice {
					by = gcSource
				}
				r := newGCRig(t, route, shape, by, "in_progress")
				r.walk()
				const stage = "after the daemon's walk with no stop"
				r.requireUntouched(stage, gcGrandchild, "")
				r.requireIntermediateUnchanged(stage)
				r.requireBystandersUntouched(stage)
				if route == gcLocal {
					r.requireUntouched(stage, gcStopped, "")
				}
			})
		}
	}
	// A session's backlog that Dispatch does not attribute to the managing parent (no status_role)
	// carries no person's and no managing parent's authority, so it marks nothing at any depth.
	for _, shape := range gcShapes {
		t.Run("session backlog without status_role/"+shape.name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, shape, gcStopped, "")
			r.read(r.localMove("backlog", gcManager, ""))
			const stage = "after a session's backlog with no status_role"
			if got := readIssue(t, r.pool, gcStopped); got == nil || got.StoppedBy != "" {
				t.Errorf("%s: %s is %+v, want no stop mark", stage, gcStopped, got)
			}
			r.requireIntermediateUnchanged(stage)
			r.requireUntouched(stage, gcGrandchild, "")
			r.requireBystandersUntouched(stage)
		})
	}
}

// runGrandchildStop drives one case. first are the deliveries of the stop; again, where set,
// answers further notices for the same stop under new events (the same source sequence), which the
// recipient's stop fence must refuse; afterStop, where set, adds checks right after the stop.
func (r *gcRig) runGrandchildStop(first []intake.IssueHint, again func() []intake.IssueHint, afterStop func(stage string)) {
	t := r.t
	t.Helper()
	for _, hint := range first {
		r.read(hint)
	}
	const stopped = "after the stop"
	r.requireBystandersUntouched(stopped)
	r.requireIntermediateUnchanged(stopped)
	if afterStop != nil {
		afterStop(stopped)
	}
	action := r.requireGrandchildStopped(stopped)

	for _, hint := range first {
		r.read(hint)
	}
	r.walk()
	const duplicate = "after the same deliveries again and the daemon's walk"
	if got := readIssue(t, r.pool, gcGrandchild); got.StoppedBy != r.by {
		t.Errorf("%s: %s is stopped by %q, want %s kept", duplicate, gcGrandchild, got.StoppedBy, r.by)
	}
	if got := r.outbox(gcGrandchild); !maps.Equal(got, action) {
		t.Errorf("%s: the outbox of %s holds %v, want %v from the stop alone: the stop's action was repeated", duplicate, gcGrandchild, got, action)
	}
	if releases := releasesOf(t, r.pool, gcGrandchild, claim.RoleImplementer); len(releases) != 1 {
		t.Errorf("%s: the working implementer of %s has release rows %+v, want exactly one", duplicate, gcGrandchild, releases)
	}
	if ends := r.sessionEnds(gcGrandchild, 0); ends != 1 {
		t.Errorf("%s: %d requests end the session of %s's working implementer, want exactly one", duplicate, ends, gcGrandchild)
	}
	r.requireIntermediateUnchanged(duplicate)
	r.requireBystandersUntouched(duplicate)

	r.resumeGrandchild()
	r.addNewChild()
	replays := slices.Clone(first)
	if again != nil {
		replays = append(replays, again()...)
	}
	for _, hint := range replays {
		r.read(hint)
	}
	r.walk()
	const replayed = "after new work, the replayed deliveries and the daemon's walk"
	if got := readIssue(t, r.pool, gcGrandchild); got.StoppedBy != "" {
		t.Errorf("%s: %s, which runs again on its own authorized move, is stopped by %q; want no stop: a replay stopped new work",
			replayed, gcGrandchild, got.StoppedBy)
	}
	if got := r.outbox(gcGrandchild); !maps.Equal(got, action) {
		t.Errorf("%s: the outbox of %s holds %v, want %v from the stop alone: a replay repeated the stop's action", replayed, gcGrandchild, got, action)
	}
	r.requireUntouched(replayed, gcNewChild, "")
	r.requireIntermediateUnchanged(replayed)
	r.requireBystandersUntouched(replayed)
}

type gcRig struct {
	t       *testing.T
	route   gcRoute
	shape   gcShape
	by      string // the issue whose stop is under test
	pool    *store.Pool
	records record.Store
	board   *gcBoard
	queue   *taskIssueQueue
	halt    context.CancelFunc // ends the running daemon's issue worker
	// admitted are the running daemon's lifecycle handlers as production composes them
	// (admit.Handlers: the blockers mirror, the workflow engine, admission and the wait and goal
	// reconcilers). The rig reads with its workflow engine alone; readWithAdmission reads with these.
	admitted []intake.Handler
	// readmitted is the grandchild as admission re-admitted it on its own todo (resumeOnItsOwnTodo).
	readmitted *record.Issue
}

func newGCRig(t *testing.T, route gcRoute, shape gcShape, by, byStatus string) *gcRig {
	t.Helper()
	r := &gcRig{t: t, route: route, shape: shape, by: by, pool: isolatedOutboxPool(t), records: record.NewStore(),
		board: &gcBoard{issues: map[string]*gcBoardIssue{}, events: map[gcEventKey]json.RawMessage{}, nextID: 7000}}
	r.seed(byStatus)
	r.start()
	return r
}

// start runs a daemon's issue worker, with its own workflow engine, over the rig's records and
// board. A restart runs a new one that keeps nothing in memory from the one before.
func (r *gcRig) start() {
	t := r.t
	t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: r.pool, dispatch: r.board, dispatchProject: "LEGION", projectID: "legion", records: r.records,
		engine: engine, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, r.board, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.lifecycleHandlers = life, []intake.Handler{engine}
	w.taskIssues = queue
	r.queue, r.halt = queue, cancel
	r.admitted = admit.Handlers(r.records, "LEGION", engine, admit.New(r.records, engine, 1, "LEGION", quietLogger()))
}

// readWithAdmission reads hint as read does, but with every lifecycle handler production's issue
// worker runs (r.admitted) instead of the workflow engine alone, and then goes back to the engine
// alone. The queue is settled on both sides of the swap: read waits for every read it woke.
func (r *gcRig) readWithAdmission(hint intake.IssueHint) {
	r.t.Helper()
	engineAlone := r.queue.lifecycleHandlers
	r.queue.lifecycleHandlers = r.admitted
	defer func() { r.queue.lifecycleHandlers = engineAlone }()
	r.read(hint)
}

func (r *gcRig) running(key, tree, parent, rank string) record.Issue {
	issue := record.Issue{Key: key, Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo, Project: "LEGION", Tree: tree,
		Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: rank,
		LastDispatchSeq: 1, HandedOver: key == tree}
	if parent != "" {
		issue.Parent = &parent
	}
	return issue
}

func (r *gcRig) seed(byStatus string) {
	t := r.t
	put := func(issue record.Issue) { putOutboxIssue(t, r.pool, r.records, issue) }
	put(r.running(gcParent, gcParent, "", "T"))
	put(r.running(gcSibling, gcParent, gcParent, "W"))
	put(r.running(gcUnrelated, gcUnrelated, "", "Z"))
	r.board.put(gcParent, "in_progress", "", true)
	r.board.put(gcSibling, "in_progress", gcParent, false)
	r.board.put(gcUnrelated, "in_progress", "", true)
	middleTree := gcMiddle
	if r.route == gcLocal {
		put(r.running(gcStopped, gcParent, gcParent, "V"))
		r.board.put(gcStopped, "in_progress", gcParent, false)
		r.board.issues[gcStopped].taskParent = true
		middleTree = gcParent
	} else {
		r.board.put(r.by, byStatus, gcParent, true)
	}
	if r.shape.recorded {
		middle := r.running(gcMiddle, middleTree, r.by, "X")
		middle.Phase, middle.Status, middle.DispatchStatus = phase.Done, r.shape.status, r.shape.status
		put(middle)
	}
	r.board.put(gcMiddle, r.shape.status, r.by, r.shape.recorded && r.route == gcNotice)
	parent := r.shape.grandchildParent()
	if r.shape.link {
		r.board.put(gcLink, "todo", gcMiddle, false)
	}
	put(r.running(gcGrandchild, gcGrandchild, parent, "Y"))
	put(r.running(gcHeld, gcHeld, gcMiddle, "Y1"))
	r.board.put(gcGrandchild, "in_progress", parent, true)
	r.board.put(gcHeld, "in_progress", gcMiddle, true)
	seedCatchUp(t, r.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := records.MarkStopped(ctx, tx, []string{gcHeld}, gcEarlier); err != nil || r.shape.earlierStop == "" {
			return err
		}
		_, err := records.MarkStopped(ctx, tx, []string{gcMiddle}, r.shape.earlierStop)
		return err
	})
	if got := readIssue(t, r.pool, gcMiddle); r.shape.recorded && (got == nil || got.StoppedBy != r.shape.earlierStop) || !r.shape.recorded && got != nil {
		t.Fatalf("premise: the %s %s is seeded as %+v, want it recorded=%t and stopped by %q", r.shape.name, gcMiddle, got, r.shape.recorded, r.shape.earlierStop)
	}
	for _, key := range []string{gcParent, gcSibling, gcUnrelated, gcGrandchild, gcHeld} {
		tree := key
		if key == gcSibling {
			tree = gcParent
		}
		gcClaim(t, r.pool, key, tree)
	}
}

func gcClaim(t *testing.T, pool *store.Pool, issue, tree string) {
	t.Helper()
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, $4, 1, $5, $6, 'working', 0, 0, 0, 0)`,
		string(token), tree, issue, string(claim.RoleImplementer), "ses-"+issue, "/sessions/"+issue+".jsonl"); err != nil {
		t.Fatalf("seed the working implementer of %s: %v", issue, err)
	}
}

// notices stores the issue.stopped event Dispatch writes on each recipient for the stop of r.by at
// the source sequence bySeq, and answers the notifications for them.
func (r *gcRig) notices(actor dispatch.Actor, cause string, bySeq int64, recipients ...string) []intake.IssueHint {
	hints := make([]intake.IssueHint, 0, len(recipients))
	for _, recipient := range recipients {
		hints = append(hints, r.board.store(recipient, intake.StopReachedEventType, actor,
			map[string]any{"by": r.by, "by_seq": bySeq, "cause": cause}))
	}
	return hints
}

// openBelow names the rows of this project below the stopped issue that TREE's producer notifies:
// each open one, so the intermediate where it is open (an unrecorded or parked one included, since
// Dispatch cannot see what this daemon records), gcLink where the shape has it, the grandchild and
// the held issue.
func (r *gcRig) openBelow() []string {
	var open []string
	if !r.shape.closed() {
		open = append(open, gcMiddle)
	}
	if r.shape.link {
		open = append(open, gcLink)
	}
	return append(open, gcGrandchild, gcHeld)
}

// localMove stores gcStopped's own status move as Dispatch commits it, with status_role where
// Dispatch names the permission used, and answers its notification.
func (r *gcRig) localMove(status string, actor dispatch.Actor, statusRole string) intake.IssueHint {
	r.board.setStatus(gcStopped, status)
	payload := map[string]any{"key": gcStopped, "title": gcStopped, "status": status, "rank": "V", "labels": []string{},
		"resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcParent}
	if statusRole != "" {
		payload["status_role"] = statusRole
	}
	return r.board.store(gcStopped, "issue.updated", actor, payload)
}

// read hands the notification to the issue worker as the consumer does, waits for its reconcile,
// and then for every read that reconcile woke.
func (r *gcRig) read(hint intake.IssueHint) {
	r.t.Helper()
	for attempt := 1; ; attempt++ {
		done := make(chan error, 1)
		if r.queue.offer(r.t.Context(), hint, func(err error) { done <- err }) {
			select {
			case err := <-done:
				if err != nil {
					r.t.Fatalf("the issue worker's read of %s (kind %q, event %d, revision %d): %v", hint.Issue, hint.Kind, hint.Event, hint.Revision, err)
				}
			case <-time.After(time.Minute):
				r.t.Fatalf("the issue worker did not finish its read of %s (kind %q, event %d) within a minute", hint.Issue, hint.Kind, hint.Event)
			}
			r.settle()
			return
		}
		if attempt == 3 {
			r.t.Fatalf("the issue worker refused the read of %s three times", hint.Issue)
		}
		r.settle()
	}
}

func (r *gcRig) settle() {
	r.t.Helper()
	testwait.WithinPolling(r.t, time.Minute, testwait.Poll, "the issue worker to finish every read it was given or woke", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

// walk is the daemon's own pass over the tree: the roster read, which reads again each listed
// issue that is handed over, open and not parked, and then a reload of every open issue of this
// project on the board, the parked and unrecorded ones included.
func (r *gcRig) walk() {
	r.t.Helper()
	if err := r.queue.readRoster(r.t.Context()); err != nil {
		r.t.Fatalf("the daemon's roster read: %v", err)
	}
	r.settle()
	for _, key := range r.board.openKeys("LEGION") {
		r.read(intake.IssueHint{Issue: key, Reload: true, Revision: r.board.revision(key)})
	}
}

// resumeGrandchild is the grandchild's own authorized move back to work after the stop, which
// clears its mark: new work that no replay of the stop may stop again.
func (r *gcRig) resumeGrandchild() {
	t := r.t
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update issues set stopped_by = '', status = 'in_progress', phase = $2 where key = $1`,
		gcGrandchild, string(phase.Implementing)); err != nil {
		t.Fatalf("resume %s on its own move: %v", gcGrandchild, err)
	}
	if got := readIssue(t, r.pool, gcGrandchild); got == nil || got.StoppedBy != "" || got.Status != "in_progress" {
		t.Fatalf("premise: %s after its own move stands as %+v, want it running with no stop", gcGrandchild, got)
	}
}

// addNewChild opens a new running issue under the intermediate after the stop: new work that no
// replay of the stop may reach.
func (r *gcRig) addNewChild() {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, r.running(gcNewChild, gcNewChild, gcMiddle, "Y2"))
	gcClaim(r.t, r.pool, gcNewChild, gcNewChild)
	r.board.put(gcNewChild, "in_progress", gcMiddle, true)
}

func (r *gcRig) outbox(key string) map[string]int {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select kind, count(*) from outbox where issue = $1 group by kind`, key)
	if err != nil {
		r.t.Fatalf("read the outbox of %s: %v", key, err)
	}
	defer rows.Close()
	kinds := map[string]int{}
	for rows.Next() {
		var kind string
		var count int64
		if err := rows.Scan(&kind, &count); err != nil {
			r.t.Fatalf("read the outbox of %s: %v", key, err)
		}
		kinds[kind] = int(count)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the outbox of %s: %v", key, err)
	}
	return kinds
}

// requireUntouched fails where the stop reached key: a stop mark other than heldBy, a move off the
// work it was seeded at, a release of its working claim or a suspend of its pod.
func (r *gcRig) requireUntouched(stage, key, heldBy string) {
	r.t.Helper()
	got := readIssue(r.t, r.pool, key)
	if got == nil {
		r.t.Errorf("%s: %s is not recorded", stage, key)
		return
	}
	if got.StoppedBy != heldBy {
		r.t.Errorf("%s: %s is stopped by %q, want %q", stage, key, got.StoppedBy, heldBy)
	}
	if got.Phase != phase.Implementing || got.Status != "in_progress" {
		r.t.Errorf("%s: %s stands at %s/%s, want implementing/in_progress as it was seeded", stage, key, got.Phase, got.Status)
	}
	if releases := releasesOf(r.t, r.pool, key, claim.RoleImplementer); len(releases) != 0 {
		r.t.Errorf("%s: the working implementer of %s has release rows %+v, want none", stage, key, releases)
	}
	if suspends := r.outbox(key)[string(record.OutboxKindIssueSuspend)]; suspends != 0 {
		r.t.Errorf("%s: %s has %d issue_suspend rows, want none", stage, key, suspends)
	}
}

// requireBystandersUntouched holds the parent and the sibling of the stopped issue, the unrelated
// tree, and the issue beneath the intermediate that an earlier stop holds, with that stop's mark.
func (r *gcRig) requireBystandersUntouched(stage string) {
	r.t.Helper()
	for _, key := range []string{gcParent, gcSibling, gcUnrelated} {
		r.requireUntouched(stage, key, "")
	}
	r.requireUntouched(stage, gcHeld, gcEarlier)
}

// requireIntermediateUnchanged holds the intermediate as it was seeded. An unrecorded one stays
// unrecorded. A recorded one stays at done in its own status with only the stop that held it before:
// a closed one unmarked, since a mark refuses its architect's rerun_child with CHILD_STOPPED, and a
// parked one with its earlier stop kept and no new one, since a mark changes how it can resume.
// gcLink, where the shape has it, stays unrecorded.
func (r *gcRig) requireIntermediateUnchanged(stage string) {
	r.t.Helper()
	if link := readIssue(r.t, r.pool, gcLink); link != nil {
		r.t.Errorf("%s: the stop recorded %s, which this daemon never listed: %+v; want no record made for it", stage, gcLink, link)
	}
	got := readIssue(r.t, r.pool, gcMiddle)
	if !r.shape.recorded {
		if got != nil {
			r.t.Errorf("%s: the stop recorded %s, which this daemon never listed: %+v; want no record made for it", stage, gcMiddle, got)
		}
		return
	}
	if got == nil || got.StoppedBy != r.shape.earlierStop || got.Phase != phase.Done || got.Status != r.shape.status {
		r.t.Errorf("%s: the %s %s stands as %+v, want it unchanged at done/%s, stopped by %q",
			stage, r.shape.name, gcMiddle, got, r.shape.status, r.shape.earlierStop)
	}
}

// requireGrandchildStopped holds the grandchild stopped by r.by, out of the workflow, with one
// release of its working claim and one request to end its session, and answers its outbox as the
// stop left it.
func (r *gcRig) requireGrandchildStopped(stage string) map[string]int {
	r.t.Helper()
	got := readIssue(r.t, r.pool, gcGrandchild)
	if got == nil || got.StoppedBy != r.by {
		stoppedBy := "(not recorded)"
		if got != nil {
			stoppedBy = fmt.Sprintf("%q", got.StoppedBy)
		}
		r.t.Fatalf("%s: the running %s beneath the %s is stopped by %s, want %s: the stop of %s did not reach it. "+
			"The duplicate, walk and new-work claims of this case are UNMEASURED", stage, gcGrandchild, r.shape.name, stoppedBy, r.by, r.by)
	}
	if record.InWorkflow(*got) {
		r.t.Errorf("%s: %s, stopped by %s, still stands in the workflow at %s/%s; want it to have left, as a directly notified recipient does",
			stage, gcGrandchild, r.by, got.Phase, got.Status)
	}
	if releases := releasesOf(r.t, r.pool, gcGrandchild, claim.RoleImplementer); len(releases) != 1 {
		r.t.Errorf("%s: the working implementer of %s has release rows %+v, want exactly one", stage, gcGrandchild, releases)
	}
	if ends := r.sessionEnds(gcGrandchild, 0); ends != 1 {
		r.t.Errorf("%s: %d requests end the session of %s's working implementer, want exactly one", stage, ends, gcGrandchild)
	}
	return r.outbox(gcGrandchild)
}

// gcBoard is the Dispatch these cases read: each issue's status, parent, label and sequence, and
// the events stored on each issue by id. ListChildren answers closed children too, as Dispatch does
// without a filter. A method this board does not implement panics on its nil embedded client.
type gcBoard struct {
	dispatch.Client
	dispatch.TaskIssueClient
	mu     sync.Mutex
	issues map[string]*gcBoardIssue
	events map[gcEventKey]json.RawMessage
	nextID int64
}

type gcBoardIssue struct {
	status, parent string
	labeled        bool
	taskParent     bool // the snapshot names the parent's task that binds this child
	seq            int64
}

type gcEventKey struct {
	issue string
	id    int64
}

func (b *gcBoard) put(key, status, parent string, labeled bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.issues[key] = &gcBoardIssue{status: status, parent: parent, labeled: labeled, seq: 1}
}

func (b *gcBoard) setStatus(key, status string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.issues[key].status = status
}

func (b *gcBoard) revision(key string) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.issues[key].seq
}

func (b *gcBoard) openKeys(project string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var keys []string
	for _, key := range slices.Sorted(maps.Keys(b.issues)) {
		if strings.HasPrefix(key, project+"-") && b.issues[key].status != record.DoneStatus {
			keys = append(keys, key)
		}
	}
	return keys
}

// store writes an event on key at its next sequence, as Dispatch stores it, and answers the
// notification Envoy publishes for it.
func (b *gcBoard) store(key, eventType string, actor dispatch.Actor, payload map[string]any) intake.IssueHint {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue := b.issues[key]
	issue.seq++
	b.nextID++
	raw, err := json.Marshal(map[string]any{
		"id": b.nextID, "issue_key": key, "seq": issue.seq, "type": eventType, "notify": true,
		"actor": map[string]any{"kind": actor.Kind, "id": actor.ID}, "created_at": time.Date(2026, 12, 27, 12, 0, int(issue.seq), 0, time.UTC),
		"payload": payload,
	})
	if err != nil {
		panic(err)
	}
	b.events[gcEventKey{issue: key, id: b.nextID}] = raw
	return intake.IssueHint{Issue: key, Kind: eventType, Event: b.nextID, Revision: issue.seq, Lifecycle: eventType == "issue.updated"}
}

func (b *gcBoard) summaryLocked(key string) dispatch.IssueSummary {
	issue := b.issues[key]
	var parent *string
	if issue.parent != "" {
		parent = &issue.parent
	}
	var labels []string
	if issue.labeled {
		labels = []string{dispatch.LegionLabel}
	}
	return dispatch.IssueSummary{Key: key, Title: key, Status: issue.status, Parent: parent, Rank: "A", HandedOver: issue.labeled,
		Labels: labels, LastSeq: issue.seq, ResolvedRepo: gcRepo}
}

func (b *gcBoard) missing(key string) error {
	return &dispatch.Error{Status: http.StatusNotFound, Message: "the board holds no issue " + key}
}

func (b *gcBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw, found := b.events[gcEventKey{issue: key, id: id}]
	return raw, found, nil
}

// EventsPage serves the events stored on key after `after` in sequence order, as Dispatch does, so
// the issue worker's read of a history it missed runs here as in production.
func (b *gcBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var stored []json.RawMessage
	for at, raw := range b.events {
		if at.issue == key {
			stored = append(stored, raw)
		}
	}
	return storedEventsPage(key, after, stored)
}

func (b *gcBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var children []dispatch.IssueSummary
	for _, key := range slices.Sorted(maps.Keys(b.issues)) {
		if b.issues[key].parent == parent {
			children = append(children, b.summaryLocked(key))
		}
	}
	return children, nil
}

func (b *gcBoard) ListIssues(_ context.Context, project string, statuses []string) ([]dispatch.IssueSummary, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var listed []dispatch.IssueSummary
	for _, key := range slices.Sorted(maps.Keys(b.issues)) {
		if strings.HasPrefix(key, project+"-") && (statuses == nil || slices.Contains(statuses, b.issues[key].status)) {
			listed = append(listed, b.summaryLocked(key))
		}
	}
	return listed, nil
}

func (b *gcBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, found := b.issues[key]; !found {
		return dispatch.Issue{}, b.missing(key)
	}
	return b.summaryLocked(key).Issue(), nil
}

func (b *gcBoard) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, found := b.issues[key]
	if !found {
		return dispatch.WorkflowSnapshot{}, b.missing(key)
	}
	project, _, _ := strings.Cut(key, "-")
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: project, Revision: issue.seq, Open: issue.status != record.DoneStatus,
		Status: issue.status, Labeled: issue.labeled, People: &dispatch.WorkflowPeople{Status: b.statusLocked(key)}}
	if issue.taskParent {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: issue.parent, TaskKey: "default/child"}
	}
	return snapshot, nil
}

// statusLocked names key's current status as Dispatch's workflow does (envoy workflowstore
// workflowStatusOf): the newest stored event that set a status, with its actor and status_role, where
// it set the status key stands at now. A status the board was seeded with names no event.
func (b *gcBoard) statusLocked(key string) dispatch.WorkflowStatus {
	issue := b.issues[key]
	status := dispatch.WorkflowStatus{Value: issue.status, IssueRevision: issue.seq}
	var newest int64
	for at, raw := range b.events {
		if at.issue != key {
			continue
		}
		var event struct {
			ID        int64          `json:"id"`
			Seq       int64          `json:"seq"`
			Type      string         `json:"type"`
			CreatedAt time.Time      `json:"created_at"`
			Actor     dispatch.Actor `json:"actor"`
			Payload   struct {
				Status     string   `json:"status"`
				Changed    []string `json:"changed"`
				StatusRole *string  `json:"status_role"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			panic(err)
		}
		sets := event.Type == "issue.created" || event.Type == "issue.closed" || event.Type == "issue.reopened" ||
			event.Type == "issue.updated" && slices.Contains(event.Payload.Changed, "status")
		if !sets || event.Seq <= newest {
			continue
		}
		newest, status.Changed, status.WriterRole = event.Seq, nil, nil
		if event.Payload.Status == issue.status {
			status.Changed = &dispatch.WorkflowPeopleSource{EventID: event.ID, Sequence: event.Seq, At: event.CreatedAt, Actor: event.Actor}
			status.WriterRole = event.Payload.StatusRole
		}
	}
	return status
}

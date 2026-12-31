package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	doorRoot       = "LEGION-1"
	doorChild      = "LEGION-2"
	doorGrandchild = "LEGION-3"
	doorBlocker    = "LEGION-9"
)

// doorRootArchitect is the actor Dispatch names on a status move the root's architect makes on a
// child it manages: the architect's own session ("ses-root-architect", the claim the rig seeds),
// proven by its broker token once the daemon's status-write routes are retired, where those
// routes made the move a daemon write. The daemon's decode carries no proof of its own: it reads
// the session's ID as the event's ActorSession.
var doorRootArchitect = dispatch.Actor{Kind: "session", ID: "ses-root-architect"}

type childArchitectRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	handlers  []intake.Handler
	admission *admit.Admission
	// views holds the Dispatch workflow of each issue the rig records, taken by admissionCtx just
	// before the read it gives the pass, and served from there by workflowSnapshot.
	views     map[string]dispatch.WorkflowSnapshot
	sup       *supervisor
	rt        *fake.Runtime
	runner    *outbox
	published *outboxPublisher
	dispatch  *outboxDispatch
	// board and queue are the task workflow's door, as configureTaskWorkflow builds it: each status
	// move Dispatch commits with its actor reaches the workflow through the queue (see apply).
	board      *childArchitectBoard
	queue      *taskIssueQueue
	taskNative bool
	// work is the task workflow's runtime, whose owed admission pass (applyOwedAdmissionPass) the
	// task-native rig pays as the daemon's owed-pass loop does.
	work *workflowRuntime
	// failed holds the errors of the notifications the task-native rig delivered through the task
	// issue queue, whose workers answer them off the test's goroutine (deliver), and outstanding
	// counts the notifications whose worker has not yet reported its outcome to the rig.
	failedMu    sync.Mutex
	failed      []error
	outstanding atomic.Int64
}

func newChildArchitectRig(t *testing.T) *childArchitectRig {
	t.Helper()
	return newChildArchitectRigWithWire(t, false)
}

func newTaskNativeChildArchitectRig(t *testing.T) *childArchitectRig {
	t.Helper()
	return newChildArchitectRigWithWire(t, true)
}

func newChildArchitectRigWithWire(t *testing.T, taskNative bool) *childArchitectRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	// work is the task workflow's runtime. The task-native rig's records are the daemon's own
	// (projectRecords, as workflow.go builds them): a stop of an issue waits while its architect's
	// process start is open (architectStarts, which orderArchitectStart registers).
	work := &workflowRuntime{}
	var records record.Store = record.NewStore()
	if taskNative {
		records = projectRecords{Store: record.NewStore(), project: "LEGION", starts: &work.architectStarts}
	}
	root := record.Issue{Key: doorRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: doorRoot,
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true, LastDispatchSeq: 1}
	if taskNative {
		root.Phase = phase.Admitted
	}
	putOutboxIssue(t, pool, records, root)
	approved := 1
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: doorRoot, ArtifactID: "artifact-1", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("open the root's design gate: %v", err)
	}
	holdSlot(t, pool, doorRoot)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", doorRoot, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree of %s: %v", doorRoot, err)
	}
	rootClaims := []supervise.Claim{
		{Token: mustClaimToken(t, doorRoot, claim.RoleArchitect), Project: "legion", Tree: doorRoot, TreeEpoch: 1, Issue: doorRoot, Role: claim.RoleArchitect,
			State: supervise.StateWorking, Generation: 1, Session: "ses-root-architect", SessionFile: "/sessions/root-architect.jsonl"},
	}
	if !taskNative {
		rootClaims = append(rootClaims, supervise.Claim{
			Token: mustClaimToken(t, doorRoot, claim.RoleImplementer), Project: "legion", Tree: doorRoot, TreeEpoch: 1, Issue: doorRoot, Role: claim.RoleImplementer,
			State: supervise.StateWorking, Generation: 1, Session: "ses-root-implementer", SessionFile: "/sessions/root-implementer.jsonl",
			Pending: &supervise.Delivery{ID: "outbox:1", Task: "Continue root. Issue: LEGION-1. Phase: implementing.", Generation: 1,
				Phase: phase.Implementing, QueuedAt: time.Now(), DeliveredAt: time.Now(), ConfirmedAt: time.Now()}})
	}
	for _, c := range rootClaims {
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("seed the claim %s: %v", c.Token, err)
		}
	}
	answers := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", log: quietLogger()}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), answers.workflowCore)
	admission := admit.New(records, engine, 3, "LEGION", quietLogger())
	handlers := []intake.Handler{blockers.NewMirror(records, "LEGION"), engine, admission}
	answers.engine, answers.handlers = engine, handlers
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.deps.StepStands = answers.stepStands
	sup.deps.RootHears = answers.rootHears
	sup.deps.RootTask = answers.rootTask
	sup.OnDurableState(answers.claimDurableState)
	published := &outboxPublisher{}
	client := &outboxDispatch{issue: dispatch.Issue{Key: doorChild, Status: "todo"}, statusApplied: true}
	rig := &childArchitectRig{
		t: t, ctx: ctx, pool: pool, records: records, handlers: handlers, admission: admission, taskNative: taskNative,
		sup: sup, rt: rt, published: published, dispatch: client,
		runner: &outbox{
			log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st, tokens: outboxTokens{},
			project: "legion", stateDir: t.TempDir(), githubAPI: newBranchGitHub(t, nil, branchExists).url,
			dispatch: client, notices: published, handlers: handlers, now: time.Now, owedDelivered: answers.owedTaskDelivered,
			acts: outboxActs{
				provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
				},
			},
			corePoint: refuseCorePoint, coreNow: time.Now,
		},
	}
	admission.UseTaskAdmission(rig.workflowSnapshot, func(string) {})
	rig.board = &childArchitectBoard{rig: rig, event: 5000, events: map[string][]json.RawMessage{}, delivered: map[string]bool{}}
	if taskNative {
		// Dispatch holds the root, and the child the root's architect authored under it in the
		// backlog, before the test begins. The root's plan then binds the child, as a task
		// workflow's architect makes a child.
		rig.board.seedRecord(root)
		rig.board.seed(intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "backlog",
			Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, ActorSession: doorRootArchitect.ID})
		rig.board.bind(doorRoot, doorChild)
	}
	client.issueRow, client.statusWritten = rig.board.IssueRow, rig.board.daemonWrite
	rig.runner.dispatch = boardOutboxDispatch{outboxDispatch: client, board: rig.board}
	work.pool, work.records, work.engine, work.admission, work.dispatch, work.dispatchProject = pool, records, engine, admission, rig.board, "LEGION"
	work.projectID, work.bootStore, work.outbox, work.handlers, work.log, work.now = "legion", st, rig.runner, handlers, quietLogger(), time.Now
	rig.work = work
	queue, err := newTaskIssueQueue(work, rig.board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return work.applyTaskSnapshot(ctx, snapshot, rig.board, nil)
	})
	if err != nil {
		t.Fatalf("build the task issue queue: %v", err)
	}
	// A read the earlier wire's queue wakes for another issue waits until the test ends, as
	// nativeStopQueue's do, so only the move the test delivers applies. The task-native queue is
	// ready from the start, as configureTaskWorkflow's is once the daemon serves (taskReady), so each
	// notification the rig delivers and each read the daemon wakes runs on the queue's workers.
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan struct{})
	if taskNative {
		close(ready)
		work.life = life
	}
	queue.life, queue.ready, queue.lifecycleHandlers = life, ready, admit.Handlers(records, "LEGION", engine, admission)
	work.taskIssues, rig.queue = queue, queue
	if taskNative {
		// The reads configureTaskWorkflow wires: admission asks the task issue queue to read an
		// issue again (readAdmittedTask) and wakes an architect launch that waits on the issue's
		// admission (wakeAdmittedArchitect), and wakes the issue reconcile for an issue a pass could
		// not read (wakeIssueReconcile), which the rig runs at its next settle.
		admission.UseTaskReader(func(issue string) {
			work.readAdmittedTask(issue)
			work.wakeAdmittedArchitect(issue)
		})
		admission.UseTaskAdmission(rig.workflowSnapshot, work.wakeIssueReconcile)
		// The supervisor checks an architect's admission again before it spawns or resumes the
		// architect's process (checkArchitectProcessStart), and orders the process's start against a
		// stop of the issue (orderArchitectStart), as daemon.go wires both for the task workflow. The
		// runtime calls both at the process's creation, as a real runtime does (orderedStartRuntime).
		sup.deps.CheckProcessStart = work.checkArchitectProcessStart
		sup.deps.OrderProcessStart = work.orderArchitectStart
		sup.deps.Runtime = orderedStartRuntime{Runtime: rt}
		// The checked admission configureTaskWorkflow wires (workflow_configuration.go): admission
		// reserves the slot, then checks it with Dispatch before it grants it, and Dispatch moves a
		// todo issue to in_progress at the reserved revision under the reservation's key.
		admission.UseTaskGrantFence(func(ctx context.Context, r record.SlotReservation) (int64, error) {
			check := func() (int64, error) {
				return rig.board.CheckIssueAdmission(ctx, r.Issue, r.Revision, r.ID, r.MoveToActive)
			}
			if !r.MoveToActive || r.LocalRevision > r.Revision {
				return check()
			}
			var revision int64
			var cleanupErr error
			err := intake.WriteOwnStatus(ctx, pool, records, intake.OwnWrite{
				Asker: record.OwnWriteAsker{Issue: r.Issue, ReadingSeq: r.Revision, Status: "in_progress",
					Operation: "legion:admission:" + r.ID},
				RetakesSameWrite: true,
				Send: func(_ record.OwnWriteAsker, _ bool) (bool, error) {
					var err error
					revision, err = check()
					return revision == 0 && err == nil, err
				},
				DropFailed: func(_ record.OwnWriteAsker, err error) { cleanupErr = err },
			})
			return revision, errors.Join(err, cleanupErr)
		})
		t.Cleanup(func() {
			var plans, runs int
			if err := pool.QueryRow(ctx, `select (select count(*) from plan_tasks), (select count(*) from step_starts)`).Scan(&plans, &runs); err != nil {
				t.Errorf("read positional workflow rows: %v", err)
			} else if plans != 0 || runs != 0 {
				t.Errorf("the task-native rig has %d positional plan tasks and %d step starts, want none", plans, runs)
			}
		})
	}
	return rig
}

// childArchitectBoard is the Dispatch the rig's task issue queue reads. It holds the events Dispatch
// commits for the status moves the rig delivers, numbered as Dispatch numbers events: one event ID
// sequence shared by every project (Dispatch takes IDs from one database sequence) and one revision
// sequence for each issue. An issue's revision starts from the one its record holds, which the
// fixture seeded, and counts every event the board commits on the issue's own log: its status moves,
// the stop notices Dispatch writes on it, and the child.status event Dispatch writes on a parent's
// log when a child's status changes (queueChildStatusEvent in Dispatch's issue_event_fields.go). The
// daemon decodes nothing from a child.status event, but its intake turns it, as any issue event, into
// a notification of the parent (taskIssueHint in intake/task_issue.go), which the rig delivers.
//
// It models Dispatch approximately, and these are the ways:
//   - An issue's status, labels and parent are those of the newest move the board holds of it. The
//     earlier wire's board answers an issue it holds no move of from the issue's record, which counts
//     as handed over. The task-native board holds each issue the rig records from the moment the
//     rig records it (seed, seedRecord), and answers every read, revision and rank from its own
//     events, so a change of the daemon's records alone leaves its answers as they were.
//   - It writes a stop notice only for a move into the backlog (stopCause). Dispatch also writes one
//     for a cancelled close and for the removal of the Legion label; neither is modelled.
//   - It models one of Dispatch's refusals of a status move (refuses), and the rig asks it only
//     where a test does.
//   - The daemon's own status writes commit on the board (daemonWrite). The task-native board
//     queues their notifications, the parent's child.status among them, and the rig delivers them
//     at its next settle; the board of the earlier wire delivers none.
//   - A checked admission (CheckIssueAdmission) refuses an issue that moved past the reserved
//     revision or that Dispatch would not admit, and otherwise moves a todo issue to in_progress as
//     the daemon's write.
//   - The board accepts a move at any later revision, where Dispatch numbers each event next.
//   - A move at a revision the board holds already counts as that event delivered again when its
//     type, status and actor match; its parent, labels and status role are not compared.
//   - A move with no parent leaves the issue under the parent its record holds, where Dispatch
//     would detach it, because the rig's moves do not tell an omitted parent from a removed one. On
//     the task-native board, a move that omits the issue's parent, rank or title keeps the issue's,
//     as Dispatch's patch keeps a field it does not name.
//   - The workflow of an issue the rig has no record of takes no blocker from the move that names it.
//   - On the earlier wire's board, a move's child.status event takes its event ID before the move's
//     stop notices; the task-native board writes the notices first, as Dispatch does
//     (issue_patch.go).
//   - The earlier wire's ListChildren and stop walk read the rig's records; the task-native board's
//     read its own issues.
//   - On the task-native board a child is bound only by its parent's plan (bind), which Dispatch
//     accepts only for an issue already its child: the parent's plan carries a task, with an id
//     Dispatch accepts (boardTaskID), whose child_issue names the child; the child's workflow names
//     that task as its parent task while the child's issue parent is that parent, and the parent's
//     workflow lists the child, as Dispatch's readWorkflowChildren does. The board of the earlier
//     wire binds each child to a task of its parent. Neither board models task slots.
//   - A close or reopen of a blocker commits issue.eligibility_changed on each open issue that waits
//     on it, as Dispatch's IssueEligibilityNotices does: its payload names the waiting issue only,
//     and the daemon reads the issue's eligibility from its workflow. The board does not model the
//     eligibility change of an issue whose own blockers change.
//   - DeliveryRank answers from the board's ranks and revisions, in priority-first order with no
//     priority set, which orders the line by rank.
type childArchitectBoard struct {
	dispatch.Client
	dispatch.TaskIssueClient
	rig    *childArchitectRig
	mu     sync.Mutex
	event  int64
	events map[string][]json.RawMessage
	// notified holds the notifications of the daemon's own writes on the task-native board, which
	// the rig delivers at its next settle (see daemonWrite).
	notified []intake.IssueHint
	// admitted holds the revision each checked admission moved its issue to, by its reservation's
	// key, which Dispatch answers again for a repeat of the same key (CheckIssueAdmission).
	admitted map[string]int64
	// bound names, by child, the parent whose selected plan binds the child on the task-native
	// board: a task of the parent's plan whose child_issue names the child (bind).
	bound map[string]string
	// delivered names the issues whose log holds an event committed during the test, which a seed
	// no longer replaces (seed).
	delivered map[string]bool
	// refusedReads holds, by issue, the error Dispatch answers a workflow read of the issue with, for
	// the rig's own control (TestTheChildArchitectRigReportsAWorkerErrorFromItsDelivery).
	refusedReads map[string]error
}

type childArchitectBoardEvent struct {
	ID    int64  `json:"id"`
	Seq   int64  `json:"seq"`
	Type  string `json:"type"`
	Actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
	Payload struct {
		Status   string   `json:"status"`
		Title    string   `json:"title"`
		Rank     string   `json:"rank"`
		Parent   *string  `json:"parent"`
		Blockers []string `json:"blocked_by"`
		Labels   []string `json:"labels"`
		By       string   `json:"by"`
		BySeq    int64    `json:"by_seq"`
	} `json:"payload"`
}

// boardMoveTypes are the types of the events of an issue's own status moves.
var boardMoveTypes = []string{"issue.created", "issue.updated", "issue.closed"}

// commit stores move as the event Dispatch commits for it, with the events Dispatch commits in the
// same transaction, and answers the notification of each, the move's own first: the notice of the
// stop move makes (cause) on each of recipients, the child.status event Dispatch writes on the
// parent's log when the move changes a child's status, and the eligibility events of the issues that
// wait on the issue when the move closes or reopens it (task-native). A move at a revision the board
// holds already is that event delivered again, with its own event ID. Any other event at that
// revision fails the test.
func (b *childArchitectBoard) commit(move intake.DispatchIssue, cause string, recipients []string) []intake.IssueHint {
	b.rig.t.Helper()
	hint := intake.IssueHint{Issue: move.Key, Kind: move.Type, Revision: move.Seq, Lifecycle: lifecycleMove(move)}
	actor := boardActor(move)
	for _, stored := range b.decoded(move.Key) {
		if stored.Seq != move.Seq {
			continue
		}
		if stored.Type != move.Type || stored.Payload.Status != move.Status || stored.Actor.Kind != actor["kind"] || stored.Actor.ID != actor["id"] {
			b.rig.t.Fatalf("the rig moved %s to %s at revision %d by %v, where Dispatch holds its %s to %q by %s %s",
				move.Key, move.Status, move.Seq, actor, stored.Type, stored.Payload.Status, stored.Actor.Kind, stored.Actor.ID)
		}
		hint.Event = stored.ID
		return []intake.IssueHint{hint}
	}
	before := b.statusOf(move.Key)
	var parentSeq int64
	if move.Parent != "" && move.Status != before {
		parentSeq = b.revision(move.Parent) + 1
	}
	var waiting []boardEligibility
	if b.rig.taskNative && (before == record.DoneStatus) != (move.Status == record.DoneStatus) {
		waiting = b.eligibilityAfter(move)
	}
	now := time.Now().UTC()
	hint.Event = b.append(move.Key, map[string]any{"issue_key": move.Key, "seq": move.Seq, "type": move.Type, "notify": true,
		"created_at": now, "actor": actor, "payload": b.payload(move, before, now)})
	hints := []intake.IssueHint{hint}
	notices := func() {
		for _, recipient := range recipients {
			hints = append(hints, b.notice(recipient, move, cause))
		}
	}
	if b.rig.taskNative {
		notices()
	}
	if parentSeq != 0 {
		id := b.append(move.Parent, map[string]any{"issue_key": move.Parent, "seq": parentSeq, "type": "child.status", "notify": true,
			"created_at": time.Now().UTC(), "actor": actor, "payload": map[string]any{"child_key": move.Key, "from": before, "to": move.Status}})
		hints = append(hints, intake.IssueHint{Issue: move.Parent, Kind: "child.status", Event: id, Revision: parentSeq})
	}
	if !b.rig.taskNative {
		notices()
	}
	for _, notice := range waiting {
		id := b.append(notice.issue, map[string]any{"issue_key": notice.issue, "seq": notice.seq, "type": boardEligibilityChanged,
			"notify": true, "created_at": now, "actor": map[string]any{"kind": "system", "id": "issue-eligibility"},
			"payload": map[string]any{"key": notice.issue}})
		hints = append(hints, intake.IssueHint{Issue: notice.issue, Kind: boardEligibilityChanged, Event: id, Revision: notice.seq})
	}
	return hints
}

// payload answers the payload of the event Dispatch commits for move, where the issue stood at before.
// A status-only write keeps the issue's labels and blockers, as Dispatch's patch does, and on the
// task-native board its parent, rank and title too.
func (b *childArchitectBoard) payload(move intake.DispatchIssue, before string, now time.Time) map[string]any {
	b.rig.t.Helper()
	prior, _, err := b.latest(move.Key)
	if err != nil {
		b.rig.t.Fatal(err)
	}
	labels := move.Labels
	if labels == nil {
		labels = []string{}
		if prior != nil && !move.HandedOver {
			labels = prior.Payload.Labels
		}
		if move.HandedOver {
			labels = []string{dispatch.LegionLabel}
		}
	}
	var parent *string
	if move.Parent != "" {
		parent = &move.Parent
	}
	rank, title := move.Rank, move.Title
	if b.rig.taskNative && prior != nil {
		parent = cmp.Or(parent, prior.Payload.Parent)
		rank, title = cmp.Or(rank, prior.Payload.Rank), cmp.Or(title, prior.Payload.Title)
	}
	changed := []string{"status"}
	var closedAt *time.Time
	if b.rig.taskNative && (before == record.DoneStatus) != (move.Status == record.DoneStatus) {
		changed = append(changed, "closed_at")
	}
	if move.Status == record.DoneStatus {
		closedAt = &now
	}
	blockedBy := move.Blockers
	if blockedBy == nil && prior != nil {
		blockedBy = prior.Payload.Blockers
	}
	payload := map[string]any{"key": move.Key, "title": title, "status": move.Status, "rank": rank, "parent": parent,
		"resolved_repo": move.ResolvedRepo, "labels": labels, "changed": changed, "blocked_by": blockedBy, "closed_at": closedAt}
	switch {
	case move.ManagingParentPark:
		payload["status_role"] = "managing_parent"
	case move.ControllerStatusMove:
		payload["status_role"] = string(claim.RoleController)
	}
	return payload
}

// append stores event on key's log under the next event ID, which it answers, and marks the log as
// holding an event committed during the test.
func (b *childArchitectBoard) append(key string, event map[string]any) int64 {
	b.rig.t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.event++
	event["id"] = b.event
	raw, err := json.Marshal(event)
	if err != nil {
		b.rig.t.Fatalf("encode the %v event on %s: %v", event["type"], key, err)
	}
	b.events[key] = append(b.events[key], raw)
	b.delivered[key] = true
	return b.event
}

// boardEligibilityChanged is the type of the event Dispatch commits on an issue whose admission
// eligibility a blocker's close or reopen changed (model.IssueEligibilityChangedEventType).
const boardEligibilityChanged = "issue.eligibility_changed"

// boardEligibility is one issue.eligibility_changed event the board commits.
type boardEligibility struct {
	issue string
	seq   int64
}

// eligibilityAfter answers the eligibility event Dispatch commits on each open issue that waits on
// move's issue, when move closes or reopens it (IssueEligibilityNotices in Dispatch's events
// package): at the waiting issue's next revision. The event names the waiting issue only; its
// eligibility is the workflow's to answer (workflowSnapshot).
func (b *childArchitectBoard) eligibilityAfter(move intake.DispatchIssue) []boardEligibility {
	b.rig.t.Helper()
	var waiting []boardEligibility
	for _, key := range b.issues() {
		latest, _, err := b.latest(key)
		if err != nil {
			b.rig.t.Fatal(err)
		}
		if key == move.Key || latest == nil || latest.Payload.Status == record.DoneStatus || !slices.Contains(latest.Payload.Blockers, move.Key) {
			continue
		}
		waiting = append(waiting, boardEligibility{issue: key, seq: b.revision(key) + 1})
	}
	return waiting
}

// issues answers the keys of the issues whose logs the board holds, in key order.
func (b *childArchitectBoard) issues() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.events))
}

// decoded answers the events the board holds on key's own log.
func (b *childArchitectBoard) decoded(key string) []childArchitectBoardEvent {
	b.rig.t.Helper()
	var events []childArchitectBoardEvent
	for _, raw := range b.stored(key) {
		var stored childArchitectBoardEvent
		if err := json.Unmarshal(raw, &stored); err != nil {
			b.rig.t.Fatalf("decode a stored event of %s: %v", key, err)
		}
		events = append(events, stored)
	}
	return events
}

// statusOf answers key's status in Dispatch: that of the newest move the board holds of it, or else
// that of its record on the earlier wire's board (recorded).
func (b *childArchitectBoard) statusOf(key string) string {
	b.rig.t.Helper()
	move, _, err := b.latest(key)
	if err != nil {
		b.rig.t.Fatal(err)
	}
	if move != nil {
		return move.Payload.Status
	}
	if recorded := b.recorded(key); recorded != nil {
		return cmp.Or(recorded.DispatchStatus, recorded.Status)
	}
	return ""
}

// revision answers key's last revision in Dispatch: that of the last event the board holds on its
// log, or, on the earlier wire's board, the revision its record holds where that is later.
func (b *childArchitectBoard) revision(key string) int64 {
	b.rig.t.Helper()
	last := b.lastSeq(key)
	if recorded := b.recorded(key); recorded != nil {
		last = max(last, recorded.LastDispatchSeq)
	}
	return last
}

// recorded answers key's record, from which the earlier wire's board answers an issue it holds no
// move of. The task-native board holds each issue it answers for (seed) and reads no record: it
// answers nil.
func (b *childArchitectBoard) recorded(key string) *record.Issue {
	b.rig.t.Helper()
	if b.rig.taskNative {
		return nil
	}
	return readIssue(b.rig.t, b.rig.pool, key)
}

// refuses answers whether Dispatch refuses move, for the one refusal the board models: a session's
// move of an issue to todo while the issue's own log holds a stop notice no older than the last todo
// a person made (requireClearChildStop in Dispatch's issue_status_rights.go, which reads
// legion.UnclearedChildStop). Dispatch commits no event for a refused move. Dispatch also reads a
// controller's todo as clearing the stop, and lets the managing session that parked the issue move
// it again; neither is modelled.
func (b *childArchitectBoard) refuses(move intake.DispatchIssue) bool {
	b.rig.t.Helper()
	if move.ActorSession == "" || move.Status != "todo" {
		return false
	}
	var resumed, stopped int64
	for _, stored := range b.decoded(move.Key) {
		switch {
		case stored.Type == "issue.updated" && stored.Payload.Status == "todo" && stored.Actor.Kind == "user":
			resumed = max(resumed, stored.Seq)
		case stored.Type == intake.StopReachedEventType:
			stopped = max(stopped, stored.Seq)
		}
	}
	return stopped != 0 && stopped >= resumed
}

// lifecycleMove answers whether the daemon's intake reads move's notification as a potential lifecycle
// change, as taskIssueHint in intake/task_issue.go reads it (taskLifecyclePayload.canChangeWork): an
// issue.updated whose status changed, into a parked status, triage or todo. A close is none, and
// the board's payload names the status as changed and removes no Legion label.
func lifecycleMove(move intake.DispatchIssue) bool {
	return move.Type == "issue.updated" && (dispatch.Parked(move.Status) || move.Status == "triage" || move.Status == "todo")
}

func boardActor(move intake.DispatchIssue) map[string]any {
	if move.ActorSession != "" {
		return map[string]any{"kind": "session", "id": move.ActorSession}
	}
	return map[string]any{"kind": "user", "id": move.PersonActor}
}

// latest answers the newest status move the board holds for key, and the last revision of the events
// it holds on the issue's own log, which also counts stop notices and child.status events.
func (b *childArchitectBoard) latest(key string) (*childArchitectBoardEvent, int64, error) {
	var move *childArchitectBoardEvent
	var last int64
	for _, raw := range b.stored(key) {
		var stored childArchitectBoardEvent
		if err := json.Unmarshal(raw, &stored); err != nil {
			return nil, 0, fmt.Errorf("decode a stored event of %s: %w", key, err)
		}
		last = max(last, stored.Seq)
		if slices.Contains(boardMoveTypes, stored.Type) && (move == nil || stored.Seq > move.Seq) {
			move = &stored
		}
	}
	return move, last, nil
}

// stopCause names the stop Dispatch reads in move, as stopCauseOf in Dispatch's
// issue_stop_fanout.go reads a status move: a move into the backlog from a status outside it. The
// rig's moves cancel no close and remove no label, so it names no other cause. A move the board
// holds already is a redelivery, whose notices Dispatch wrote with the first delivery.
func (b *childArchitectBoard) stopCause(move intake.DispatchIssue) string {
	b.rig.t.Helper()
	prior, _, err := b.latest(move.Key)
	if err != nil {
		b.rig.t.Fatal(err)
	}
	before := ""
	switch {
	case prior != nil && prior.Seq >= move.Seq:
		return ""
	case prior != nil:
		before = prior.Payload.Status
	default:
		if recorded := b.recorded(move.Key); recorded != nil {
			before = cmp.Or(recorded.DispatchStatus, recorded.Status)
		}
	}
	backlog := func(status string) bool { return status == "backlog" || status == "icebox" || status == "triage" }
	if move.Status != before && backlog(move.Status) && !backlog(before) {
		return "backlog"
	}
	return ""
}

// notice commits Dispatch's notice of the stop that move makes on recipient's own log, at the
// recipient's next revision, and answers the notification the daemon receives for it. Dispatch
// commits the notice with the stop (queueDescendantStops) and fills by_seq from the stopped issue's
// row, so the notice names the stop's own revision.
func (b *childArchitectBoard) notice(recipient string, move intake.DispatchIssue, cause string) intake.IssueHint {
	b.rig.t.Helper()
	last := b.revision(recipient)
	id := b.append(recipient, map[string]any{"issue_key": recipient, "seq": last + 1, "type": intake.StopReachedEventType,
		"notify": true, "created_at": time.Now().UTC(), "actor": boardActor(move),
		"payload": map[string]any{"by": move.Key, "cause": cause, "by_seq": move.Seq}})
	return intake.IssueHint{Issue: recipient, Kind: intake.StopReachedEventType, Event: id, Revision: last + 1}
}

// lastSeq answers key's last revision in Dispatch, its stop notices counted.
func (b *childArchitectBoard) lastSeq(key string) int64 {
	b.rig.t.Helper()
	_, last, err := b.latest(key)
	if err != nil {
		b.rig.t.Fatal(err)
	}
	return last
}

func (b *childArchitectBoard) stored(key string) []json.RawMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.events[key])
}

func (b *childArchitectBoard) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	for _, raw := range b.stored(key) {
		var stored childArchitectBoardEvent
		if err := json.Unmarshal(raw, &stored); err != nil {
			return nil, false, err
		}
		if stored.ID == id {
			return raw, true, nil
		}
	}
	return nil, false, nil
}

func (b *childArchitectBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(key, after, b.stored(key))
}

func (b *childArchitectBoard) EventsAfter(_ context.Context, key string, after int64) ([]json.RawMessage, error) {
	page, err := storedEventsPage(key, after, b.stored(key))
	return page.Events, err
}

// IssueRow answers the issue as its newest status move shows it, or, where the earlier wire's board
// holds no move of it, as its record shows it, at its last revision in Dispatch.
func (b *childArchitectBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	move, _, err := b.latest(key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	if move != nil {
		issue := dispatch.Issue{Key: key, Project: "LEGION", Status: move.Payload.Status, Title: move.Payload.Title, Rank: move.Payload.Rank,
			Parent: move.Payload.Parent, Labels: move.Payload.Labels, HandedOver: dispatch.CarriesLegionLabel(move.Payload.Labels),
			ResolvedRepo: "acme/widgets", LastSeq: b.revision(key)}
		if b.rig.taskNative {
			issue.BlockedBy = move.Payload.Blockers
		}
		return issue, nil
	}
	recorded := b.recorded(key)
	if recorded == nil {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound,
			Message: fmt.Sprintf("the rig's Dispatch holds no issue %s", key)}
	}
	return dispatch.Issue{Key: key, Project: "LEGION", Status: cmp.Or(recorded.DispatchStatus, recorded.Status), Title: recorded.Title,
		Rank: recorded.Rank, Parent: recorded.Parent, Labels: []string{dispatch.LegionLabel}, HandedOver: true, ResolvedRepo: "acme/widgets",
		LastSeq: b.revision(key)}, nil
}

// daemonWrite commits the daemon's own status write of issue as Dispatch commits it: an issue.updated
// by the daemon's session (dispatch.DaemonSession) at the issue's next revision, with the child.status
// event on its parent's log. It answers the issue as written. As Dispatch does for the daemon's
// expected_sequence, it refuses with ISSUE_CHANGED a write whose read revision is no longer the
// issue's last. Dispatch notifies the daemon of the write as of any event, and the task-native board
// queues the notifications for the rig's next settle.
func (b *childArchitectBoard) daemonWrite(issue dispatch.Issue, status string) (dispatch.Issue, error) {
	b.rig.t.Helper()
	row, err := b.IssueRow(context.Background(), issue.Key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	if issue.LastSeq != row.LastSeq {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED",
			Message: fmt.Sprintf("the issue changed since the sequence you read: read %d, now %d", issue.LastSeq, row.LastSeq)}
	}
	b.notify(b.commit(intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: row.LastSeq + 1, Type: "issue.updated", Status: status,
		Title: row.Title, Parent: intake.ParentKey(row.Parent), Rank: row.Rank, Labels: issue.Labels, ActorSession: dispatch.DaemonSession(issue.Key),
		StatusChanged: true}, "", nil))
	return b.IssueRow(context.Background(), issue.Key)
}

// notify queues the notifications of a write the daemon made, on the task-native board.
func (b *childArchitectBoard) notify(hints []intake.IssueHint) {
	if !b.rig.taskNative {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notified = append(b.notified, hints...)
}

// takeNotified answers the queued notifications of the daemon's writes, and empties the queue.
func (b *childArchitectBoard) takeNotified() []intake.IssueHint {
	b.mu.Lock()
	defer b.mu.Unlock()
	hints := b.notified
	b.notified = nil
	return hints
}

// seed stores move as the issue's state in Dispatch before the test began: the one event of its log,
// at the move's revision, whose notification the daemon took then, so the board delivers nothing for
// it and writes nothing on another issue's log. A later seed of the issue replaces it, until the
// board commits an event on the issue's log during the test.
func (b *childArchitectBoard) seed(move intake.DispatchIssue) {
	b.rig.t.Helper()
	b.mu.Lock()
	refused := b.delivered[move.Key]
	if !refused {
		delete(b.events, move.Key)
	}
	b.mu.Unlock()
	if refused {
		b.rig.t.Fatalf("the rig seeded %s after Dispatch committed an event of it during the test", move.Key)
	}
	now := time.Now().UTC()
	event := map[string]any{"issue_key": move.Key, "seq": move.Seq, "type": move.Type, "notify": true, "created_at": now,
		"actor": boardActor(move), "payload": b.payload(move, "", now)}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.event++
	event["id"] = b.event
	raw, err := json.Marshal(event)
	if err != nil {
		b.rig.t.Fatalf("encode the seed of %s: %v", move.Key, err)
	}
	b.events[move.Key] = []json.RawMessage{raw}
}

// seedRecord seeds issue as its record shows it, at the revision the record holds: handed over, with
// its status, parent, title and rank, as a person created it.
func (b *childArchitectBoard) seedRecord(issue record.Issue) {
	b.rig.t.Helper()
	b.seed(intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: issue.LastDispatchSeq, Type: "issue.created",
		Status: cmp.Or(issue.DispatchStatus, issue.Status), Title: issue.Title, Parent: intake.ParentKey(issue.Parent), Rank: issue.Rank,
		HandedOver: true, PersonActor: "a-person"})
}

// boardTaskID answers the id of the task of a parent's plan that binds child: lowercase letters,
// digits and hyphens, as Dispatch accepts a task id (contracts.StepTaskPattern).
func boardTaskID(child string) string { return "delegate-" + strings.ToLower(child) }

// bind makes parent's selected plan bind child: the plan gets a task whose child_issue names child,
// in place of any binding of child by another parent's plan. Dispatch takes the plan only while child
// is already parent's child (plan_dependencies.go), and the test fails otherwise.
func (b *childArchitectBoard) bind(parent, child string) {
	b.rig.t.Helper()
	if under := b.parentOf(child); under != parent {
		b.rig.t.Fatalf("Dispatch refuses the plan of %s that binds %s, whose parent in Dispatch is %q", parent, child, under)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bound == nil {
		b.bound = map[string]string{}
	}
	b.bound[child] = parent
}

// unbind removes the task of child from the plan that binds it.
func (b *childArchitectBoard) unbind(child string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.bound, child)
}

// boundBy answers the parent whose plan binds child, or "".
func (b *childArchitectBoard) boundBy(child string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bound[child]
}

// boundChildren answers the children parent's plan binds, in key order.
func (b *childArchitectBoard) boundChildren(parent string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var children []string
	for child, by := range b.bound {
		if by == parent {
			children = append(children, child)
		}
	}
	slices.Sort(children)
	return children
}

// parentOf answers key's issue parent in Dispatch: that of the newest move the board holds of it, or
// else that of its record on the earlier wire's board (recorded).
func (b *childArchitectBoard) parentOf(key string) string {
	b.rig.t.Helper()
	move, _, err := b.latest(key)
	if err != nil {
		b.rig.t.Fatal(err)
	}
	if move != nil {
		return intake.ParentKey(move.Payload.Parent)
	}
	if recorded := b.recorded(key); recorded != nil {
		return intake.ParentKey(recorded.Parent)
	}
	return ""
}

// parentTask answers the parent task Dispatch names in key's workflow: the task of the plan of key's
// issue parent that binds key, as Dispatch's readWorkflowChildren finds it, under its task key
// (taskKey). The earlier wire binds every child to a task of its parent.
func (b *childArchitectBoard) parentTask(key, parent string) *dispatch.WorkflowTaskReference {
	if parent == "" || b.rig.taskNative && b.boundBy(key) != parent {
		return nil
	}
	return &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: b.taskKey(key)}
}

// taskKey answers the key of the task that binds child: Dispatch's key of a plan task without a
// block or slot of its own, "default/" and the task's id (PlanTask.TaskKey in workflowstore). The
// earlier wire's task carries the child's key as its id.
func (b *childArchitectBoard) taskKey(child string) string {
	if b.rig.taskNative {
		return "default/" + boardTaskID(child)
	}
	return "default/" + child
}

// childrenOf answers the children parent's workflow lists: those its plan binds whose issue parent is
// parent, at their status in Dispatch, with the task that binds each.
func (b *childArchitectBoard) childrenOf(parent string) []dispatch.WorkflowChild {
	b.rig.t.Helper()
	var children []dispatch.WorkflowChild
	for _, child := range b.boundChildren(parent) {
		if b.parentOf(child) != parent {
			continue
		}
		labeled := true
		if move, _, err := b.latest(child); err != nil {
			b.rig.t.Fatal(err)
		} else if move != nil {
			labeled = dispatch.CarriesLegionLabel(move.Payload.Labels)
		}
		status := b.statusOf(child)
		children = append(children, dispatch.WorkflowChild{WorkflowIssueState: dispatch.WorkflowIssueState{Issue: child, Status: status,
			Open: status != record.DoneStatus}, TaskKey: b.taskKey(child), Labeled: labeled})
	}
	return children
}

// DeliveryRank answers Dispatch's delivery rank of the asked issues from the board: each issue's rank
// from its newest move, or, where the earlier wire's board holds no move of it, from its record, and
// its revision in Dispatch as the revision the decision read. The board sets no priority, so the
// priority-first order ranks every issue in the band without a priority, by rank.
func (b *childArchitectBoard) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	b.rig.t.Helper()
	ask := intake.RankAsk{Project: project, Returned: returned, Starting: starting, Holding: holding, Waiting: waiting}
	decided := testrank.PriorityDecision(ask, func(key string) testrank.Issue {
		rank := ""
		if move, _, err := b.latest(key); err != nil {
			b.rig.t.Fatal(err)
		} else if move != nil {
			rank = move.Payload.Rank
		}
		if recorded := b.recorded(key); rank == "" && recorded != nil {
			rank = recorded.Rank
		}
		return testrank.Issue{Rank: rank, Priority: record.NoPriority, Seq: b.revision(key)}
	})
	answer := &dispatch.RankDecision{Project: decided.Project, Setting: string(decided.Setting), First: decided.First,
		ReadSet: dispatch.RankReadSet(decided.ReadSet), ReadAt: decided.ReadAt}
	for _, band := range decided.Bands {
		answer.Bands = append(answer.Bands, dispatch.RankBand(band))
	}
	for _, holder := range decided.Holders {
		answer.Holders = append(answer.Holders, dispatch.RankHolder(holder))
	}
	if answer.Bands == nil {
		answer.Bands = []dispatch.RankBand{}
	}
	if answer.Holders == nil {
		answer.Holders = []dispatch.RankHolder{}
	}
	return dispatch.DeliveryRankAnswer{Decision: answer}, nil
}

// CheckIssueAdmission is Dispatch's checked admission (PATCH with check_admission, which
// dispatch.HTTPClient.CheckIssueAdmission sends). It answers 0, a refusal, where the issue moved
// past the reserved revision or Dispatch would not admit it (workflowSnapshot's eligibility). Asked
// to move the issue to in_progress, it commits that move as the daemon's write at the next revision
// and answers that revision; a repeat of the same reservation key answers the same revision.
// Otherwise it answers the reserved revision.
func (b *childArchitectBoard) CheckIssueAdmission(ctx context.Context, key string, revision int64, reservation string, moveToActive bool) (int64, error) {
	b.rig.t.Helper()
	b.mu.Lock()
	moved, repeated := b.admitted[reservation]
	b.mu.Unlock()
	if moveToActive && repeated {
		return moved, nil
	}
	snapshot, err := b.rig.workflowSnapshot(ctx, key)
	if err != nil {
		return 0, err
	}
	if snapshot.Revision != revision || !snapshot.Admission.Eligible || moveToActive && snapshot.Status != "todo" {
		return 0, nil
	}
	if !moveToActive {
		return revision, nil
	}
	row, err := b.IssueRow(ctx, key)
	if err != nil {
		return 0, err
	}
	written, err := b.daemonWrite(row, "in_progress")
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	if b.admitted == nil {
		b.admitted = map[string]int64{}
	}
	b.admitted[reservation] = written.LastSeq
	b.mu.Unlock()
	return written.LastSeq, nil
}

// boardOutboxDispatch is the outbox's Dispatch client in the rig: the outbox fake, whose issue reads
// and status writes the board answers, with the board's workflow read. The production client offers
// that read too, and the outbox takes it before a first architect start
// (firstArchitectAdmissionStopped), so the start waits while Dispatch does not yet hold the child's
// admission.
type boardOutboxDispatch struct {
	*outboxDispatch
	board *childArchitectBoard
}

func (d boardOutboxDispatch) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	return d.board.WorkflowSnapshot(ctx, key)
}

func (d boardOutboxDispatch) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if !d.board.rig.taskNative {
		return d.outboxDispatch.EventsAfter(ctx, key, after)
	}
	return d.board.EventsAfter(ctx, key, after)
}

func (d boardOutboxDispatch) HandOver(ctx context.Context, issue dispatch.Issue, status string) error {
	if err := d.outboxDispatch.HandOver(ctx, issue, status); err != nil || !d.board.rig.taskNative {
		return err
	}
	if !dispatch.CarriesLegionLabel(issue.Labels) {
		issue.Labels = append(slices.Clone(issue.Labels), dispatch.LegionLabel)
	}
	_, err := d.board.daemonWrite(issue, status)
	return err
}

// ListChildren answers the children of parent: on the task-native board, those whose parent in
// Dispatch is parent, at their status in Dispatch; on the earlier wire's, those the rig records under
// parent, at their recorded status.
func (b *childArchitectBoard) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	if b.rig.taskNative {
		var children []dispatch.IssueSummary
		for _, key := range b.issues() {
			if b.parentOf(key) == parent {
				children = append(children, dispatch.IssueSummary{Key: key, Parent: &parent, Status: b.statusOf(key)})
			}
		}
		return children, nil
	}
	rows, err := b.rig.pool.Query(ctx, `select key, status from issues where project = $1 and parent = $2 order by key`, "LEGION", parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var children []dispatch.IssueSummary
	for rows.Next() {
		child := dispatch.IssueSummary{Parent: &parent}
		if err := rows.Scan(&child.Key, &child.Status); err != nil {
			return nil, err
		}
		children = append(children, child)
	}
	return children, rows.Err()
}

func (b *childArchitectBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	refused := b.refusedReads[key]
	b.mu.Unlock()
	if refused != nil {
		return dispatch.WorkflowSnapshot{}, refused
	}
	return b.rig.workflowSnapshot(ctx, key)
}

func (b *childArchitectBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (b *childArchitectBoard) PutTaskPlan(_ context.Context, issue, id string, _ dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, fmt.Errorf("the rig's Dispatch takes no task plan, here %s of %s", id, issue)
}

// lifecycle delivers a status move as Dispatch and the daemon's task workflow take it. The board
// commits the move with every stop notice Dispatch commits in the same transaction
// (queueDescendantStops) before the daemon reads any of them. The daemon then takes the move's
// notification, and each notice's, through the task issue queue's worker (reconcile): the worker
// reads the issue's Dispatch workflow, refuses one older than the notification, and applies it. The
// task-native rig offers each notification to the ready queue, as the daemon's intake does, and
// waits until the queue's workers have taken them and every read they woke (deliver).
func (r *childArchitectRig) lifecycle(move intake.DispatchIssue) {
	r.t.Helper()
	cause := r.board.stopCause(move)
	var recipients []string
	if cause != "" {
		recipients = r.openDescendants(move.Key)
	}
	hints := r.board.commit(move, cause, recipients)
	if r.taskNative {
		r.deliver(fmt.Sprintf("the move of %s to %s", move.Key, move.Status), hints)
		return
	}
	for _, hint := range hints {
		if err := r.queue.reconcile(r.admissionCtx(r.ctx), hint); err != nil {
			r.t.Fatalf("the task issue queue's worker on the %s of %s at revision %d, from the move of %s to %s: %v",
				hint.Kind, hint.Issue, hint.Revision, move.Key, move.Status, err)
		}
	}
}

// deliver offers each of hints to the task issue queue and waits until the queue's workers have
// taken them and every read they woke (offer, waitQueue).
func (r *childArchitectRig) deliver(what string, hints []intake.IssueHint) {
	r.t.Helper()
	r.offer(what, hints)
	r.waitQueue()
}

// offer offers each of hints to the task issue queue, as the daemon's intake offers each issue
// event of the project (enqueue). Each notification the queue takes stays outstanding until its
// worker reports its outcome, and an error is kept, from what, for the next wait (queueErr).
func (r *childArchitectRig) offer(what string, hints []intake.IssueHint) {
	r.t.Helper()
	for _, hint := range hints {
		r.outstanding.Add(1)
		err := r.queue.enqueue(r.ctx, hint, func(err error) {
			defer r.outstanding.Add(-1)
			if err != nil {
				r.failedMu.Lock()
				defer r.failedMu.Unlock()
				r.failed = append(r.failed, fmt.Errorf("the task issue queue's worker on the %s of %s at revision %d (reload %t), from %s: %w",
					hint.Kind, hint.Issue, hint.Revision, hint.Reload, what, err))
			}
		})
		if err != nil {
			r.outstanding.Add(-1)
			r.t.Fatalf("offer the %s of %s at revision %d, from %s, to the task issue queue: %v", hint.Kind, hint.Issue, hint.Revision, what, err)
		}
	}
}

// waitQueue waits as queueErr does and fails the test on any notification offer gave the queue that
// its worker could not take.
func (r *childArchitectRig) waitQueue() {
	r.t.Helper()
	if err := r.queueErr(); err != nil {
		r.t.Fatal(err)
	}
}

// queueErr waits until the task issue queue holds no read and the worker of every notification offer
// gave it has reported its outcome, and answers the errors kept since the last wait. The queue drops
// an issue's pending reads before it runs their callbacks (taskIssueQueue.offer), so an empty queue
// alone does not show that each outcome has reached the rig.
func (r *childArchitectRig) queueErr() error {
	r.t.Helper()
	testwait.Eventually(r.t, "the task issue queue's workers to take every read offered to them and report each outcome", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0 && r.outstanding.Load() == 0
	})
	r.failedMu.Lock()
	failed := r.failed
	r.failed = nil
	r.failedMu.Unlock()
	return errors.Join(failed...)
}

// openDescendants answers the open descendants of key at every depth, as Dispatch's stop fan-out
// walks them (stopFanoutWalkStatement): by each issue's parent and status in Dispatch (statusOf), it
// passes through a done issue and names it not. Dispatch reads an issue as open while its closed_at
// is null; the rig's only closing status is done. The task-native board walks the issues it holds;
// the earlier wire's walks the issues the rig records.
func (r *childArchitectRig) openDescendants(key string) []string {
	r.t.Helper()
	if r.taskNative {
		var open []string
		for walk := []string{key}; len(walk) > 0; walk = walk[1:] {
			for _, issue := range r.board.issues() {
				if r.board.parentOf(issue) != walk[0] {
					continue
				}
				walk = append(walk, issue)
				if r.board.statusOf(issue) != record.DoneStatus {
					open = append(open, issue)
				}
			}
		}
		slices.Sort(open)
		return open
	}
	rows, err := r.pool.Query(r.ctx, `select key, coalesce(parent, '') from issues where project = $1`, "LEGION")
	if err != nil {
		r.t.Fatalf("read the rig's issues: %v", err)
	}
	parents := map[string]string{}
	for rows.Next() {
		var issue, parent string
		if err := rows.Scan(&issue, &parent); err != nil {
			rows.Close()
			r.t.Fatalf("read the rig's issues: %v", err)
		}
		parents[issue] = parent
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the rig's issues: %v", err)
	}
	for issue := range parents {
		move, _, err := r.board.latest(issue)
		if err != nil {
			r.t.Fatal(err)
		}
		if move != nil && move.Payload.Parent != nil {
			parents[issue] = *move.Payload.Parent
		}
	}
	var open []string
	for walk := []string{key}; len(walk) > 0; walk = walk[1:] {
		for issue, parent := range parents {
			if parent != walk[0] {
				continue
			}
			walk = append(walk, issue)
			if r.board.statusOf(issue) != record.DoneStatus {
				open = append(open, issue)
			}
		}
	}
	slices.Sort(open)
	return open
}

// dispatchStatusesInFlight are Dispatch's in-flight statuses (model.IssueStatusesInFlight in
// packages/envoy/internal/dispatch/model/priorities_model.go).
var dispatchStatusesInFlight = []string{"in_progress", "testing", "needs_review", "retro"}

// workflowSnapshot answers the Dispatch workflow read of one issue. Its revision, status, labels and
// parent are the board's (revision and statusOf), and its admission eligibility follows Dispatch's
// rule (workflowAdmissionEligible in workflow_snapshot_facts.go): open, handed over, no unmet
// blocker, and todo or in flight. On the task-native board everything else is the board's too: its
// blockers, its plan and the children the plan binds. On the earlier wire's, its blockers and plan
// are those of the views admissionCtx took from the rig's records.
func (r *childArchitectRig) workflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if r.taskNative {
		return r.boardSnapshot(key)
	}
	view, recorded := r.views[key]
	move, _, err := r.board.latest(key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	switch {
	case !recorded && move == nil:
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("the rig records no issue %s", key)
	case !recorded:
		view = dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Labeled: true,
			Plan: r.boardPlan(key, 1)}
	}
	view.Revision = r.board.revision(key)
	if move != nil {
		view.Status, view.Labeled = move.Payload.Status, dispatch.CarriesLegionLabel(move.Payload.Labels)
		view.Parent = r.board.parentTask(key, intake.ParentKey(move.Payload.Parent))
	}
	return eligibleView(view), nil
}

// boardSnapshot answers the task-native board's workflow of key, from the board's events alone:
// Dispatch answers an issue it does not hold as missing.
func (r *childArchitectRig) boardSnapshot(key string) (dispatch.WorkflowSnapshot, error) {
	move, _, err := r.board.latest(key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	if move == nil {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound,
			Message: fmt.Sprintf("the rig's Dispatch holds no issue %s", key)}
	}
	view := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Revision: r.board.revision(key), Status: move.Payload.Status,
		Labeled: dispatch.CarriesLegionLabel(move.Payload.Labels), Parent: r.board.parentTask(key, intake.ParentKey(move.Payload.Parent)),
		Plan: r.boardPlan(key, 1), Children: r.board.childrenOf(key)}
	for _, blocker := range move.Payload.Blockers {
		if r.board.statusOf(blocker) != record.DoneStatus {
			view.Admission.BlockedBy = append(view.Admission.BlockedBy, blocker)
		}
	}
	return eligibleView(view), nil
}

// eligibleView answers view with its openness and its admission eligibility by Dispatch's rule
// (workflowAdmissionEligible): open, handed over, no unmet blocker, and todo or in flight.
func eligibleView(view dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	view.Open = view.Status != record.DoneStatus
	view.Admission.Eligible = view.Open && view.Labeled && len(view.Admission.BlockedBy) == 0 &&
		(view.Status == "todo" || slices.Contains(dispatchStatusesInFlight, view.Status))
	return view
}

// boardPlan answers key's selected plan: one default task, with the implementer role on the
// task-native board, which also gives the plan a task for each child it binds (bind). The
// task-native board selects each issue's plan at generation 1: the daemon compares a plan's
// generation with its own only for a positional plan (admit.go's entryPlan).
func (r *childArchitectRig) boardPlan(key string, generation uint64) *dispatch.WorkflowPlan {
	task := dispatch.WorkflowTask{ID: "default"}
	if r.taskNative {
		task.Role = string(claim.RoleImplementer)
	}
	tasks := []dispatch.WorkflowTask{task}
	if r.taskNative {
		for _, child := range r.board.boundChildren(key) {
			tasks = append(tasks, dispatch.WorkflowTask{ID: boardTaskID(child), Role: string(claim.RoleImplementer), ChildIssue: child})
		}
	}
	return &dispatch.WorkflowPlan{ID: workflow.PlanID(key, generation), Generation: int64(generation),
		Source: record.PlanSourceDefault, Tasks: tasks}
}

// admissionCtx carries into ctx the Dispatch workflow read that the daemon makes before every
// admission pass: workflow.go calls configureTaskWorkflow for every daemon, which gives admission
// client.WorkflowSnapshot, and task_admission.go and owed_pass.go read it into the pass's context.
// Without the read, admission holds a todo child that is not handed over at its first phase until a
// read names its parent (promoteHolds in internal/admit), so the child takes no admission slot and
// its architect is never started.
//
// The views come from the rig's own issue records and its blocker mirror, and each carries the default
// plan of the earlier wire, which keeps the mirror deciding what an issue waits on. workflowSnapshot
// takes each issue's revision, status, labels and parent from the board over them. The task-native
// rig preloads no read: each of the daemon's paths makes its own (boardSnapshot answers them).
func (r *childArchitectRig) admissionCtx(ctx context.Context) context.Context {
	r.t.Helper()
	mirror := map[string]blockers.Row{}
	mirrored, err := r.pool.Query(ctx, `select key, status, blockers, cancelled_close_seq from dispatch_issues where project = $1`, "LEGION")
	if err != nil {
		r.t.Fatalf("read the Dispatch mirror of the rig's issues: %v", err)
	}
	for mirrored.Next() {
		var key string
		var row blockers.Row
		if err := mirrored.Scan(&key, &row.Status, &row.Blockers, &row.CancelledCloseSeq); err != nil {
			mirrored.Close()
			r.t.Fatalf("read the Dispatch mirror of the rig's issues: %v", err)
		}
		mirror[key] = row
	}
	mirrored.Close()
	if err := mirrored.Err(); err != nil {
		r.t.Fatalf("read the Dispatch mirror of the rig's issues: %v", err)
	}
	recorded, err := r.pool.Query(ctx, `select key, coalesce(parent, ''), status, generation, last_dispatch_seq
		from issues where project = $1 order by key`, "LEGION")
	if err != nil {
		r.t.Fatalf("read the rig's issues: %v", err)
	}
	views, keys := map[string]dispatch.WorkflowSnapshot{}, []string{}
	for recorded.Next() {
		var key, parent, status string
		var generation uint64
		var seq int64
		if err := recorded.Scan(&key, &parent, &status, &generation, &seq); err != nil {
			recorded.Close()
			r.t.Fatalf("read the rig's issues: %v", err)
		}
		waits := blockers.Unfinished(mirror, key)
		if r.taskNative {
			waits = nil
		}
		view := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Revision: seq, Open: status != record.DoneStatus,
			Status: status, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: len(waits) == 0, BlockedBy: waits},
			Plan: r.boardPlan(key, generation)}
		view.Parent = r.board.parentTask(key, parent)
		views[key], keys = view, append(keys, key)
	}
	recorded.Close()
	if err := recorded.Err(); err != nil {
		r.t.Fatalf("read the rig's issues: %v", err)
	}
	r.views = views
	return r.admission.ReadTaskAdmission(ctx, keys)
}

// settle pays the admission's owed passes and answers its rank asks, each under the Dispatch
// workflow read of its own moment, as the daemon's owed-pass and rank loops do. The task-native rig
// pays each owed pass as the daemon's owed-pass loop does (applyOwedAdmissionPass, which reads the
// workflow of the issues it selects and checks each reserved slot with Dispatch before admission
// grants it), and answers each rank ask as the daemon's rank loop does (answerRanks). It then
// delivers the notifications of the daemon's own writes through the task issue queue, runs the issue
// reconcile admission woke (reconcileOwed) and the reads the queue deferred (retry), as the daemon's
// issue reconcile loop does, and settles again until none of them, no read on the queue and no owed
// pass is left: an answered rank ask can owe the pass that checks a reserved slot. The daemon's
// owed-pass loop pays an owed pass once its rest since the last pass has passed (owedPassRest); the
// rig pays it at once, without that wait.
func (r *childArchitectRig) settle() {
	r.t.Helper()
	ctx := pg.Worker(r.ctx, pg.ClassSupervise)
	if !r.taskNative {
		if err := payOwedPasses(r.admissionCtx(ctx), r.pool, r.handlers...); err != nil {
			r.t.Fatal(err)
		}
		if err := testrank.DrainAdmission(r.admissionCtx(ctx), r.pool, r.admission, r.handlers...); err != nil {
			r.t.Fatal(err)
		}
		return
	}
	for range 8 {
		r.payOwedPasses(ctx)
		r.answerRanks(ctx)
		hints := r.board.takeNotified()
		owed, paid, _ := r.admission.OwedPasses()
		reconcile, retry := r.work.owesIssueReconcile(), r.queue.owesRetry()
		r.queue.mu.Lock()
		reading := len(r.queue.issues) != 0
		r.queue.mu.Unlock()
		if len(hints) == 0 && !reconcile && !retry && !reading && owed <= paid {
			return
		}
		if reconcile {
			r.work.reconcileOwed(ctx)
		}
		if retry {
			r.queue.retry(ctx)
		}
		r.deliver("the daemon's own write", hints)
	}
	r.t.Fatal("the notifications, reads and owed passes of the daemon's own work did not settle")
}

// answerRanks answers each rank ask as the daemon's rank loop does (readDeliveryRank): it reads
// Dispatch's delivery rank (fetchDeliveryRank, which the board answers) and applies it through
// admission (applyRankFact), under no workflow read, as that loop applies it.
func (r *childArchitectRig) answerRanks(ctx context.Context) {
	r.t.Helper()
	for {
		ask, ok := r.admission.TakeRankAsk()
		if !ok {
			return
		}
		r.work.applyRankFact(ctx, fmt.Sprintf("delivery-rank:%s:test:%d", ask.Project, ask.ID), r.work.fetchDeliveryRank(ctx, ask))
		if taken, _ := r.admission.RankDecision(); taken != ask.ID {
			r.t.Fatalf("admission did not take Dispatch's delivery rank for its ask %d, took %d", ask.ID, taken)
		}
	}
}

// payOwedPasses pays the admission's owed passes as the daemon's owed-pass loop does
// (applyOwedAdmissionPass), each of which selects the issues whose Dispatch workflow it reads.
func (r *childArchitectRig) payOwedPasses(ctx context.Context) {
	r.t.Helper()
	for applied := 0; ; applied++ {
		owed, paid, last := r.admission.OwedPasses()
		if owed <= paid {
			return
		}
		if applied == 8 {
			r.t.Fatalf("owed passes did not settle: owed %d, paid %d", owed, paid)
		}
		id := fmt.Sprintf("owed-pass:test:%d", owedPassDelivery.Add(1))
		if _, err := r.work.applyOwedAdmissionPass(ctx, id, intake.OwedPass{Since: last.Began}); err != nil {
			r.t.Fatalf("apply %s: %v", id, err)
		}
	}
}

// put records issues, and the task-native rig's Dispatch holds each as its record shows it from then
// on (seedRecord).
func (r *childArchitectRig) put(issues ...record.Issue) {
	r.t.Helper()
	for _, issue := range issues {
		putOutboxIssue(r.t, r.pool, r.records, issue)
		if r.taskNative {
			r.board.seedRecord(issue)
		}
	}
}

func (r *childArchitectRig) member(key, parent string, at phase.Phase, status, rank string) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: doorRoot,
		Parent: &parent, Title: key, Phase: at, Generation: 1, Status: status, Rank: rank, LastDispatchSeq: 1}
}

// apply delivers fact as the daemon delivers it. A status move or close Dispatch commits with its
// actor (a person or a session) reaches the workflow through the task issue queue, as consume's
// handoffIssue offers every issue event of the project; every other fact applies through the rig's
// handlers, on the task-native rig with no workflow read preloaded, as the outbox applies a linger's
// end (outbox.linger).
func (r *childArchitectRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	if move, ok := fact.(intake.DispatchIssue); ok && (move.Type == "issue.updated" || move.Type == "issue.closed") &&
		move.StatusChanged && (move.PersonActor != "" || move.ActorSession != "") {
		r.lifecycle(move)
		r.settle()
		return
	}
	ctx := r.ctx
	if !r.taskNative {
		ctx = r.admissionCtx(ctx)
	}
	result, err := intake.ApplyFact(ctx, r.pool, "test", id, fact, r.handlers...)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s = %+v, %v; want it accepted", id, result.Refusal, err)
	}
	r.settle()
}

func (r *childArchitectRig) complete(id string, fact intake.HandoffComplete) {
	r.t.Helper()
	ctx := r.ctx
	if !r.taskNative {
		ctx = r.admissionCtx(ctx)
	}
	result, err := complete(r.t, ctx, r.pool, id, fact, r.handlers...)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("complete %s = %+v, %v; want it accepted", id, result.Refusal, err)
	}
	r.settle()
}

// personMoves applies the event Dispatch sends when by moves issue to issue.Status: an
// issue.updated whose payload names the status as changed, with by as its actor, read as the
// daemon's decode reads an event's actor (a session's ID as ActorSession, a user's as PersonActor).
func (r *childArchitectRig) personMoves(id string, issue dispatch.Issue, by dispatch.Actor) {
	r.t.Helper()
	r.dispatch.issue = issue
	fact := intake.DispatchIssue{
		Key: issue.Key, Status: issue.Status, Title: issue.Title, Parent: intake.ParentKey(issue.Parent),
		Seq: issue.LastSeq, ResolvedRepo: issue.ResolvedRepo, Rank: issue.Rank, HandedOver: issue.HandedOver, Labels: issue.Labels,
		Type: "issue.updated", StatusChanged: true,
	}
	switch by.Kind {
	case "session":
		fact.ActorSession = by.ID
	case "user":
		fact.PersonActor = by.ID
	default:
		r.t.Fatalf("a status move of %s by %+v, want a session or a user as its actor", issue.Key, by)
	}
	r.apply(id, fact)
}

func (r *childArchitectRig) drain() {
	r.t.Helper()
	began := time.Now().UTC()
	for range 8 {
		r.settle()
		due, err := r.runner.listDue(r.ctx, "", nil, time.Now().UTC())
		if err != nil {
			r.t.Fatalf("list the due outbox rows: %v", err)
		}
		due = slices.DeleteFunc(due, func(row record.OutboxRow) bool {
			if row.Attempts > 0 && row.NextAt.After(began) {
				return true
			}
			return (row.Kind == record.OutboxKindProjectControllerPublish && r.runner.putProjectController == nil) ||
				!r.runner.runsLane(record.LaneOf(row.Kind))
		})
		if len(due) == 0 {
			break
		}
		for _, row := range due {
			_ = r.runner.runRow(r.ctx, row)
		}
		for _, m := range r.sup.supervised() {
			testwait.Returns(r.t, "the decisions in flight of "+string(m.Published().Token)+"'s machine to end", m.Wait)
		}
	}
}

func (r *childArchitectRig) machine(issue string, role claim.Role) *supervise.Machine {
	r.t.Helper()
	machine, found := r.sup.Machine(mustClaimToken(r.t, issue, role))
	if !found {
		r.t.Fatalf("the supervisor holds no %s claim of %s", role, issue)
	}
	return machine
}

func (r *childArchitectRig) architectStarts(issue string) int {
	r.t.Helper()
	var starts int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, issue).Scan(&starts); err != nil {
		r.t.Fatalf("count the architect starts of %s: %v", issue, err)
	}
	return starts
}

func (r *childArchitectRig) boot(issue string, role claim.Role, session string) *supervise.Machine {
	r.t.Helper()
	machine := r.machine(issue, role)
	token, launch := machine.Claim().Token, machine.Claim().Generation
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	handleAll(r.t, machine,
		supervise.StreamHello{Claim: token, Generation: launch},
		supervise.RequestRegister{Claim: token, Generation: launch, Session: session, SessionFile: doorSessionFile(session)},
		supervise.RequestReady{Claim: token, Generation: launch, Session: session})
	return machine
}

func (r *childArchitectRig) noticesTo(issue string) []record.Notice {
	r.t.Helper()
	topic := architectTopic(r.t, issue)
	var notices []record.Notice
	for _, published := range r.published.publishes() {
		if published.topic != topic {
			continue
		}
		notice, ok := published.payload.(record.Notice)
		if !ok {
			r.t.Fatalf("published to %s a %T, want a notice", topic, published.payload)
		}
		notices = append(notices, notice)
	}
	return notices
}

func catchUpKeys(notice record.Notice) []string {
	if notice.CatchUp == nil {
		return nil
	}
	keys := make([]string, 0, len(notice.CatchUp.Issues))
	for _, listed := range notice.CatchUp.Issues {
		keys = append(keys, listed.Key)
	}
	return keys
}

func (r *childArchitectRig) wantChildsArchitectToldItsIssues(want []string) {
	r.t.Helper()
	r.drain()
	if got := r.machine(doorChild, claim.RoleArchitect).Claim(); got.Issue != doorChild || got.Tree != doorRoot || got.Role != claim.RoleArchitect {
		r.t.Fatalf("the child's architect claim = %+v, want the architect of %s in the tree of %s", got, doorChild, doorRoot)
	}
	if told := r.noticesTo(doorChild); len(told) != 0 {
		r.t.Fatalf("before its ready the child's architect was published %+v, want nothing", told)
	}
	r.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	r.drain()
	told := r.noticesTo(doorChild)
	if len(told) == 0 || told[0].Kind != "catch-up" {
		r.t.Fatalf("the child's architect was published %+v, want its catch-up first", told)
	}
	child := readIssue(r.t, r.pool, doorChild)
	if got := catchUpKeys(told[0]); !slices.Equal(got, want) || told[0].CatchUp.Generation != child.Generation {
		r.t.Fatalf("the child's catch-up lists %v at generation %d, want %v at the child's generation %d", got, told[0].CatchUp.Generation, want, child.Generation)
	}
}

// Each door admits the child through the task workflow, and since #13801 admission leaves a
// first-phase child at the admitted phase, in_progress, and starts only its own architect
// (StartAdmittedChildArchitect).
func TestEveryDoorStartsTheChildsArchitect(t *testing.T) {
	t.Parallel()
	t.Run("release_children", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})

	t.Run("rerun_child", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		rig.put(rig.member(doorChild, doorRoot, phase.Done, "done", "V"), rig.member(doorGrandchild, doorChild, phase.Done, "done", "W"))
		confirmOutboxNeverMerged(t, rig.pool, doorChild)
		// Dispatch lets only a person or the project's controller reopen a closed child
		// (RequireChildReopenAuthority), not the managing architect's session.
		rig.personMoves("rerun", childAt("todo", rig.board.revision(doorChild)+1), dispatch.Actor{Kind: "user", ID: "a-person"})
		rig.wantChildsArchitectToldItsIssues([]string{doorChild, doorGrandchild})
	})

	t.Run("a person's todo under a live tree", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		rig.personMoves("person-todo", childAt("todo", 2), dispatch.Actor{Kind: "user", ID: "a-person"})
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
		wantAdmittedChild(rig)
	})

	t.Run("a blocker's close", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		rig.board.seed(intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "todo",
			Title: doorBlocker, Rank: "Z", PersonActor: "a-person"})
		rig.apply("blocker-works", intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress",
			Title: doorBlocker, Rank: "Z", PersonActor: "a-person", StatusChanged: true})
		rig.apply("held-child-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
			Title: doorChild, Parent: doorRoot, Rank: "V", HandedOver: true, PersonActor: "a-person", StatusChanged: true, Blockers: []string{doorBlocker}})
		if starts := rig.architectStarts(doorChild); starts != 0 {
			t.Fatalf("the held child's entry queued %d architect starts, want none while its blocker is open", starts)
		}
		rig.drain()
		if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted || got.Status != "todo" {
			t.Fatalf("the held child stands at %s/%s while %s works, want admitted/todo", got.Phase, got.Status, doorBlocker)
		}
		if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
			t.Fatal("the held child has an architect claim while its blocker is open")
		}
		waited := rig.board.revision(doorChild)
		rig.apply("blocker-done", intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: rig.board.revision(doorBlocker) + 1,
			Type: "issue.closed", Status: "done", Title: doorBlocker, Rank: "Z", PersonActor: "a-person", StatusChanged: true})
		if events := rig.board.decoded(doorChild); !slices.ContainsFunc(events, func(event childArchitectBoardEvent) bool {
			return event.Type == boardEligibilityChanged && event.Seq == waited+1
		}) {
			t.Fatalf("the child's log after %s's close = %+v, want Dispatch's issue.eligibility_changed at revision %d", doorBlocker, events, waited+1)
		}
		if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted || got.Status != "in_progress" {
			t.Fatalf("the child stands at %s in %s once %s is done, want it admitted and in_progress", got.Phase, got.Status, doorBlocker)
		}
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})
}

// The architect above a child hears once of the child's admission (ChildAdmittedNotice, which #13801
// put in place of the first phase start's ChildStartedNotice), and neither the other architect nor
// the child's own architect does.
func TestAChildsStartTellsTheArchitectAboveItOnce(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-5"
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
		above string
	}{
		{name: "the parent's architect works", state: supervise.StateWorking, above: parent},
		{name: "the parent's architect failed", state: supervise.StateFailed, above: doorRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskNativeChildArchitectRig(t)
			rig.put(rig.member(parent, doorRoot, phase.Admitted, "in_progress", "T"))
			// The parent's architect authored the child under the parent, whose plan then binds it.
			rig.board.seed(intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "backlog",
				Title: doorChild, Parent: parent, Rank: "V", HandedOver: true, ActorSession: "ses-parent-architect"})
			rig.board.bind(parent, doorChild)
			holdSlot(t, rig.pool, parent)
			held, _, err := createPinnedForTest(t, rig.sup, rig.ctx, supervise.Claim{Token: mustClaimToken(t, parent, claim.RoleArchitect), Project: "legion",
				Tree: doorRoot, Issue: parent, Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1,
				State: tc.state, Session: "ses-parent-architect", SessionFile: doorSessionFile("ses-parent-architect")})
			if err != nil {
				t.Fatalf("create the architect of %s: %v", parent, err)
			}
			if got := held.Claim(); got.State != tc.state {
				t.Fatalf("the architect of %s is %s, want %s", parent, got.State, tc.state)
			}

			rig.personMoves("release", dispatch.Issue{Key: doorChild, Status: "todo", Title: doorChild, Parent: new(parent), Rank: "V",
				ResolvedRepo: "acme/widgets", LastSeq: 2, HandedOver: true, Labels: []string{dispatch.LegionLabel}},
				dispatch.Actor{Kind: "session", ID: "ses-parent-architect"})
			rig.drain()
			rig.wantChildsArchitectToldItsIssues([]string{doorChild})

			// The notices come due on the outbox's own schedule: a notice that cannot yet go out
			// is retried after fault.Backoff, so the test drains the outbox until the notice of the
			// child's admission reaches the architect above it and no notice of the child or its
			// parent is left.
			want := workflow.ChildAdmittedNotice(doorChild, doorRoot, nil)
			testwait.Eventually(t, "the notices of "+doorChild+" and "+parent+" to go out", func() bool {
				rig.drain()
				var left int
				if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where kind = 'notice' and issue in ($1, $2)`, doorChild, parent).Scan(&left); err != nil {
					t.Fatalf("read the notices of %s and %s left in the outbox: %v", doorChild, parent, err)
				}
				return left == 0 && slices.ContainsFunc(rig.noticesTo(tc.above), func(n record.Notice) bool { return n.Kind == want.Kind })
			})
			if got := rig.noticesTo(tc.above); !reflect.DeepEqual(got, []record.Notice{want}) {
				t.Fatalf("the architect of %s was published %+v, want only the notice %+v of %s's admission", tc.above, got, want, doorChild)
			}
			other := parent
			if tc.above == parent {
				other = doorRoot
			}
			for _, notice := range rig.noticesTo(other) {
				if notice.Kind == want.Kind || notice.Kind == workflow.AwaitingChildrenNoticeKind {
					t.Fatalf("the non-owning architect of %s was published %+v, want no notice of the child's admission and no phase wait", other, notice)
				}
			}
			for _, notice := range rig.noticesTo(doorChild)[1:] {
				if notice.Kind == "child-status" || notice.Phase == phase.Admitted {
					t.Fatalf("the child's own architect was published %+v after its catch-up, want no notice of its own start", notice)
				}
			}
		})
	}
}

// The rig's Dispatch binds a child to its parent only through the parent's selected plan, as
// Dispatch's readWorkflowChildren does: bound, the parent's plan has a task, with an id Dispatch
// accepts, whose child_issue names the child, the child's workflow names that task as its parent
// task, and the parent's workflow lists the child under it; unbound, none of them does.
func TestTheChildArchitectRigBindsAChildOnlyThroughItsParentsPlan(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	snapshots := func() (child, root dispatch.WorkflowSnapshot) {
		t.Helper()
		child, err := rig.workflowSnapshot(rig.ctx, doorChild)
		if err != nil {
			t.Fatalf("read the workflow of %s: %v", doorChild, err)
		}
		root, err = rig.workflowSnapshot(rig.ctx, doorRoot)
		if err != nil {
			t.Fatalf("read the workflow of %s: %v", doorRoot, err)
		}
		return child, root
	}
	// Dispatch's plan write and the daemon refuse a task id outside contracts.StepTaskPattern
	// (steprecord.TaskIDHolds), as they refuse the issue key itself.
	id := boardTaskID(doorChild)
	if !steprecord.TaskIDHolds(id) || steprecord.TaskIDHolds(doorChild) {
		t.Fatalf("Dispatch takes the task id %q = %t and %q = %t, want the binding task's id taken and the issue key refused",
			id, steprecord.TaskIDHolds(id), doorChild, steprecord.TaskIDHolds(doorChild))
	}
	planBinds := func(plan *dispatch.WorkflowPlan) bool {
		return plan != nil && slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == id && task.ChildIssue == doorChild
		})
	}
	child, root := snapshots()
	task := "default/" + id
	if child.Parent == nil || *child.Parent != (dispatch.WorkflowTaskReference{Issue: doorRoot, TaskKey: task}) || !planBinds(root.Plan) ||
		len(root.Children) != 1 || root.Children[0].Issue != doorChild || root.Children[0].TaskKey != task {
		t.Fatalf("the bound child's parent task = %+v, its parent's plan %+v and children %+v; want the task %s of %s's plan binding %s",
			child.Parent, root.Plan, root.Children, task, doorRoot, doorChild)
	}
	rig.board.unbind(doorChild)
	child, root = snapshots()
	if child.Parent != nil || planBinds(root.Plan) || len(root.Children) != 0 {
		t.Fatalf("the unbound child's parent task = %+v, its parent's plan %+v and children %+v; want none of them to name %s",
			child.Parent, root.Plan, root.Children, doorChild)
	}
}

func childAt(status string, seq int64) dispatch.Issue {
	return dispatch.Issue{Key: doorChild, Status: status, Title: doorChild, Parent: new(doorRoot), Rank: "V", ResolvedRepo: "acme/widgets", LastSeq: seq,
		HandedOver: true, Labels: []string{dispatch.LegionLabel}}
}

// orderedStartRuntime is the fake runtime with the two calls a real runtime makes when it creates an
// architect's process (tmux's spawn and createPane, sandbox's relaunch): the second admission check
// (spec.CheckProcessStart), then the order of the process's start against a stop of the issue
// (spec.OrderProcessStart), whose finish it reports once the fake has created the process. A revoke
// that comes before the creation stops it, as tmux's revoke of the pane's start permit does.
type orderedStartRuntime struct{ *fake.Runtime }

func (r orderedStartRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return orderedStart(ctx, spec, func() (runtime.Locator, error) { return r.Runtime.Spawn(ctx, spec) })
}

func (r orderedStartRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return orderedStart(ctx, spec, func() (runtime.Locator, error) { return r.Runtime.Resume(ctx, prev, spec) })
}

func orderedStart(ctx context.Context, spec runtime.SpawnSpec, create func() (runtime.Locator, error)) (runtime.Locator, error) {
	if spec.CheckProcessStart != nil {
		if err := spec.CheckProcessStart(ctx); err != nil {
			return runtime.Locator{}, err
		}
	}
	if spec.OrderProcessStart == nil {
		return create()
	}
	var mu sync.Mutex
	created, revoked := false, false
	finish, err := spec.OrderProcessStart(ctx, spec.Issue, func(context.Context) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		revoked = revoked || !created
		return revoked, nil
	})
	if err != nil {
		return runtime.Locator{}, err
	}
	defer finish(nil)
	mu.Lock()
	stopped := revoked
	created = !stopped
	mu.Unlock()
	if stopped {
		return runtime.Locator{}, runtime.ErrProcessStartStopped
	}
	return create()
}

// The rig fails a test on a notification the task issue queue's worker could not take, from the
// delivery that offered it, also when the worker reports after the queue dropped the issue
// (queueErr). As the control, Dispatch refuses the workflow read of the root, and the rig must report
// that refusal from that delivery; once Dispatch answers the read again, the next wait reports none.
func TestTheChildArchitectRigReportsAWorkerErrorFromItsDelivery(t *testing.T) {
	t.Parallel()
	rig := newTaskNativeChildArchitectRig(t)
	refused := errors.New("Dispatch refuses this workflow read for the rig's control")
	rig.board.mu.Lock()
	rig.board.refusedReads = map[string]error{doorRoot: refused}
	rig.board.mu.Unlock()
	rig.offer("the control's delivery", []intake.IssueHint{{Issue: doorRoot, Kind: "issue.updated", Revision: rig.board.revision(doorRoot), Reload: true}})
	if err := rig.queueErr(); !errors.Is(err, refused) || !strings.Contains(err.Error(), "from the control's delivery") {
		t.Fatalf("the rig's wait after a refused workflow read = %v, want the refusal from the control's delivery", err)
	}

	rig.board.mu.Lock()
	rig.board.refusedReads = nil
	rig.board.mu.Unlock()
	rig.offer("the next delivery", []intake.IssueHint{{Issue: doorRoot, Kind: "issue.updated", Revision: rig.board.revision(doorRoot), Reload: true}})
	if err := rig.queueErr(); err != nil {
		t.Fatalf("the rig's wait after an answered workflow read = %v, want no error", err)
	}
}

func wantAdmittedChild(rig *childArchitectRig) {
	rig.t.Helper()
	if got := readIssue(rig.t, rig.pool, doorChild); got == nil || got.Phase != phase.Admitted || got.Status != "in_progress" ||
		got.Tree != doorRoot || got.StoppedBy != "" {
		rig.t.Fatalf("the child = %+v, want admitted/in_progress in the tree of %s without a stop", got, doorRoot)
	}
}

func doorSessionFile(session string) string { return fmt.Sprintf("/sessions/%s.jsonl", session) }

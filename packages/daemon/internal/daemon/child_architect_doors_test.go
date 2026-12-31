package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	st        *store.Store
	records   record.Store
	handlers  []intake.Handler
	admission *admit.Admission
	// views holds the Dispatch workflow of each issue the rig records, taken by admissionCtx just
	// before the read it gives the pass, and served from there by workflowSnapshot.
	views map[string]dispatch.WorkflowSnapshot
	// people holds the person asks and waits Dispatch answers in an issue's workflow read.
	people    map[string]*dispatch.WorkflowPeople
	sup       *supervisor
	rt        *fake.Runtime
	runner    *outbox
	published *outboxPublisher
	dispatch  *outboxDispatch
	// board and queue are the task workflow's door, as configureTaskWorkflow builds it: each status
	// move Dispatch commits with its actor reaches the workflow through the queue (see apply).
	board      *childArchitectBoard
	queue      *taskIssueQueue
	work       *workflowRuntime
	taskNative bool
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
	records := record.NewStore()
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
		t: t, ctx: ctx, pool: pool, st: st, records: records, handlers: handlers, admission: admission, taskNative: taskNative,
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
	rig.board = &childArchitectBoard{rig: rig, event: 5000, events: map[string][]json.RawMessage{}}
	client.issueRow, client.statusWritten = rig.board.IssueRow, rig.board.daemonWrite
	rig.runner.dispatch = boardOutboxDispatch{outboxDispatch: client, board: rig.board}
	work := &workflowRuntime{pool: pool, records: records, engine: engine, admission: admission, dispatch: rig.board, dispatchProject: "LEGION",
		projectID: "legion", bootStore: st, outbox: rig.runner, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, rig.board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return work.applyTaskSnapshot(ctx, snapshot, rig.board, nil)
	})
	if err != nil {
		t.Fatalf("build the task issue queue: %v", err)
	}
	// A read the queue wakes for another issue waits until the test ends, as nativeStopQueue's do, so
	// only the move the test delivers applies.
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready, queue.lifecycleHandlers = life, make(chan struct{}), admit.Handlers(records, "LEGION", engine, admission)
	work.taskIssues, rig.queue, rig.work = queue, queue, work
	if taskNative {
		sup.deps.CheckProcessStart = work.checkArchitectProcessStart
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
//   - An issue's status, labels and parent are those of the newest move the board holds of it, or,
//     for an issue it holds no move of, those of the issue's record, which counts as handed over.
//   - It writes a stop notice only for a move into the backlog (stopCause). Dispatch also writes one
//     for a cancelled close and for the removal of the Legion label; neither is modelled.
//   - It models two of Dispatch's refusals of a status move. It refuses every close of an issue
//     with an open child that the rig delivers (closeRefused). It answers the other (refuses) only
//     where a test asks it.
//   - The daemon's own status writes commit on the board (daemonWrite), and the rig delivers no
//     notification of them, as the daemon takes its own write as applied.
//   - The board accepts a move at any later revision, where Dispatch numbers each event next.
//   - A move at a revision the board holds already counts as that event delivered again when its
//     type, status and actor match; its parent, labels and status role are not compared.
//   - A move with no parent leaves the issue under the parent its record holds, where Dispatch
//     would detach it, because the rig's moves do not tell an omitted parent from a removed one.
//   - The workflow of an issue the rig has no record of takes no blocker from the move that names it.
//   - A move's child.status event takes its event ID before the move's stop notices; Dispatch writes
//     the notices first.
//   - ListChildren reads the rig's records, not the board.
//   - Each child is bound to its parent's one default task. Dispatch binds a child only through the
//     parent's selected plan.
type childArchitectBoard struct {
	dispatch.Client
	dispatch.TaskIssueClient
	rig    *childArchitectRig
	mu     sync.Mutex
	event  int64
	events map[string][]json.RawMessage
	// refusedCloses are the closes the board refused (closeRefused), in the order the rig sent them.
	refusedCloses []intake.DispatchIssue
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

// commit stores move as the event Dispatch commits for it, with the child.status event Dispatch
// writes on the parent's log when the move changes a child's status, and answers the notification of
// each: the move's lifecycle hint first. A move at a revision the board holds already is that event delivered again, with its own
// event ID. Any other event at that revision fails the test.
func (b *childArchitectBoard) commit(move intake.DispatchIssue) []intake.IssueHint {
	b.rig.t.Helper()
	hint := intake.IssueHint{Issue: move.Key, Kind: move.Type, Revision: move.Seq, Lifecycle: move.Type == "issue.updated"}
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
	prior, _, err := b.latest(move.Key)
	if err != nil {
		b.rig.t.Fatal(err)
	}
	before := b.statusOf(move.Key)
	var parentSeq int64
	if move.Parent != "" && move.Status != before {
		parentSeq = b.revision(move.Parent) + 1
	}
	// A status-only write keeps the issue's labels, as Dispatch's patch does.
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
	changed := []string{"status"}
	now := time.Now().UTC()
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
	payload := map[string]any{"key": move.Key, "title": move.Title, "status": move.Status, "rank": move.Rank, "parent": parent,
		"resolved_repo": move.ResolvedRepo, "labels": labels, "changed": changed, "blocked_by": blockedBy, "closed_at": closedAt}
	switch {
	case move.ManagingParentPark:
		payload["status_role"] = "managing_parent"
	case move.ControllerStatusMove:
		payload["status_role"] = string(claim.RoleController)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.event++
	raw, err := json.Marshal(map[string]any{"id": b.event, "issue_key": move.Key, "seq": move.Seq, "type": move.Type, "notify": true,
		"created_at": now, "actor": actor, "payload": payload})
	if err != nil {
		b.rig.t.Fatalf("encode the move of %s to %s: %v", move.Key, move.Status, err)
	}
	b.events[move.Key] = append(b.events[move.Key], raw)
	hint.Event = b.event
	hints := []intake.IssueHint{hint}
	if parentSeq != 0 {
		b.event++
		raw, err := json.Marshal(map[string]any{"id": b.event, "issue_key": move.Parent, "seq": parentSeq, "type": "child.status", "notify": true,
			"created_at": time.Now().UTC(), "actor": actor, "payload": map[string]any{"child_key": move.Key, "from": before, "to": move.Status}})
		if err != nil {
			b.rig.t.Fatalf("encode the child.status of %s on %s: %v", move.Key, move.Parent, err)
		}
		b.events[move.Parent] = append(b.events[move.Parent], raw)
		hints = append(hints, intake.IssueHint{Issue: move.Parent, Kind: "child.status", Event: b.event, Revision: parentSeq})
	}
	return hints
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
// that of its record.
func (b *childArchitectBoard) statusOf(key string) string {
	b.rig.t.Helper()
	move, _, err := b.latest(key)
	if err != nil {
		b.rig.t.Fatal(err)
	}
	if move != nil {
		return move.Payload.Status
	}
	if recorded := readIssue(b.rig.t, b.rig.pool, key); recorded != nil {
		return cmp.Or(recorded.DispatchStatus, recorded.Status)
	}
	return ""
}

// revision answers key's last revision in Dispatch: that of the last event the board holds on its
// log, or the revision its record holds where that is later.
func (b *childArchitectBoard) revision(key string) int64 {
	b.rig.t.Helper()
	last := b.lastSeq(key)
	if recorded := readIssue(b.rig.t, b.rig.pool, key); recorded != nil {
		last = max(last, recorded.LastDispatchSeq)
	}
	return last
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

// closeRefused answers whether Dispatch refuses move as the close of an issue with an open child
// (R41; closeBlockers in Dispatch's api/core/issue_close.go names CLOSE_CHILD_OPEN, and
// judgeVerifiedClose refuses it even for a close with a cancel reason). Dispatch reads the
// children by parent and takes a child as open while its status is not done (openChildren). The
// board takes each child's parent and status as openDescendants does. Dispatch commits no event for
// a refused close.
func (b *childArchitectBoard) closeRefused(move intake.DispatchIssue) bool {
	b.rig.t.Helper()
	if move.Type != "issue.closed" && move.Status != record.DoneStatus {
		return false
	}
	return len(b.rig.openChildren(move.Key)) > 0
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
		if recorded := readIssue(b.rig.t, b.rig.pool, move.Key); recorded != nil {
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
	b.mu.Lock()
	defer b.mu.Unlock()
	b.event++
	raw, err := json.Marshal(map[string]any{"id": b.event, "issue_key": recipient, "seq": last + 1, "type": intake.StopReachedEventType,
		"notify": true, "created_at": time.Now().UTC(), "actor": boardActor(move),
		"payload": map[string]any{"by": move.Key, "cause": cause, "by_seq": move.Seq}})
	if err != nil {
		b.rig.t.Fatalf("encode the notice on %s of the stop of %s: %v", recipient, move.Key, err)
	}
	b.events[recipient] = append(b.events[recipient], raw)
	return intake.IssueHint{Issue: recipient, Kind: intake.StopReachedEventType, Event: b.event, Revision: last + 1}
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

// IssueRow answers the issue as its newest status move shows it, or, where the board holds no move of
// it, as its record shows it, at its last revision in Dispatch.
func (b *childArchitectBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	move, _, err := b.latest(key)
	if err != nil {
		return dispatch.Issue{}, err
	}
	if move != nil {
		return dispatch.Issue{Key: key, Project: "LEGION", Status: move.Payload.Status, Title: move.Payload.Title, Rank: move.Payload.Rank,
			Parent: move.Payload.Parent, Labels: move.Payload.Labels, HandedOver: dispatch.CarriesLegionLabel(move.Payload.Labels),
			ResolvedRepo: "acme/widgets", LastSeq: b.revision(key)}, nil
	}
	recorded := readIssue(b.rig.t, b.rig.pool, key)
	if recorded == nil {
		return dispatch.Issue{}, fmt.Errorf("the rig's Dispatch holds no issue %s", key)
	}
	return dispatch.Issue{Key: key, Project: "LEGION", Status: cmp.Or(recorded.DispatchStatus, recorded.Status), Title: recorded.Title,
		Rank: recorded.Rank, Parent: recorded.Parent, Labels: []string{dispatch.LegionLabel}, HandedOver: true, ResolvedRepo: "acme/widgets",
		LastSeq: b.revision(key)}, nil
}

// daemonWrite commits the daemon's own status write of issue as Dispatch commits it: an issue.updated
// by the daemon's session (dispatch.DaemonSession) at the issue's next revision, with the child.status
// event on its parent's log. It answers the issue as written. As Dispatch does for the daemon's
// expected_sequence, it refuses with ISSUE_CHANGED a write whose read revision is no longer the
// issue's last. The daemon takes its own write as applied, so the rig delivers no notification of it.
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
	b.commit(intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: row.LastSeq + 1, Type: "issue.updated", Status: status,
		Title: row.Title, Parent: intake.ParentKey(row.Parent), Rank: row.Rank, Labels: issue.Labels, ActorSession: dispatch.DaemonSession(issue.Key),
		StatusChanged: true})
	return b.IssueRow(context.Background(), issue.Key)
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

// ListIssues answers each issue the rig records, at the status and revision the board holds of it.
func (b *childArchitectBoard) ListIssues(ctx context.Context, project string, _ []string) ([]dispatch.IssueSummary, error) {
	rows, err := b.rig.pool.Query(ctx, `select key, title, parent, rank from issues where project = $1 order by key`, project)
	if err != nil {
		return nil, err
	}
	var listed []dispatch.IssueSummary
	for rows.Next() {
		summary := dispatch.IssueSummary{ResolvedRepo: "acme/widgets", HandedOver: true, Labels: []string{dispatch.LegionLabel}}
		if err := rows.Scan(&summary.Key, &summary.Title, &summary.Parent, &summary.Rank); err != nil {
			rows.Close()
			return nil, err
		}
		listed = append(listed, summary)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range listed {
		listed[i].Status, listed[i].LastSeq = b.statusOf(listed[i].Key), b.revision(listed[i].Key)
	}
	return listed, nil
}

// ListChildren answers the children of parent the rig records, at their recorded status.
func (b *childArchitectBoard) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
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
	return b.rig.workflowSnapshot(ctx, key)
}

func (b *childArchitectBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (b *childArchitectBoard) PutTaskPlan(_ context.Context, issue, id string, _ dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, fmt.Errorf("the rig's Dispatch takes no task plan, here %s of %s", id, issue)
}

// lifecycle delivers a status move as Dispatch and the daemon's task workflow take it: the board
// commits it (commitMove) before the daemon reads any of its events, and the daemon then takes them
// (deliver).
func (r *childArchitectRig) lifecycle(move intake.DispatchIssue) {
	r.t.Helper()
	r.deliver(move, r.commitMove(move))
}

// commitMove commits move on the board with every stop notice Dispatch commits in the same
// transaction (queueDescendantStops), and answers their notifications. For a close the board refuses
// (closeRefused) it commits nothing and answers none.
func (r *childArchitectRig) commitMove(move intake.DispatchIssue) []intake.IssueHint {
	r.t.Helper()
	if r.board.closeRefused(move) {
		r.board.mu.Lock()
		r.board.refusedCloses = append(r.board.refusedCloses, move)
		r.board.mu.Unlock()
		return nil
	}
	cause := r.board.stopCause(move)
	var recipients []string
	if cause != "" {
		recipients = r.openDescendants(move.Key)
	}
	hints := r.board.commit(move)
	for _, recipient := range recipients {
		hints = append(hints, r.board.notice(recipient, move, cause))
	}
	return hints
}

// deliver has the daemon take the notifications of move's events through the task issue queue's
// worker (reconcile): the worker reads the issue's Dispatch workflow, refuses one older than the
// notification, and applies it.
func (r *childArchitectRig) deliver(move intake.DispatchIssue, hints []intake.IssueHint) {
	r.t.Helper()
	for _, hint := range hints {
		if err := r.queue.reconcile(r.admissionCtx(r.ctx), hint); err != nil {
			r.t.Fatalf("the task issue queue's worker on the %s of %s at revision %d, from the move of %s to %s: %v",
				hint.Kind, hint.Issue, hint.Revision, move.Key, move.Status, err)
		}
	}
}

// openDescendants answers the open descendants of key at every depth, as Dispatch's stop fan-out
// walks them (stopFanoutWalkStatement): by each issue's parent and status in Dispatch (statusOf), it
// passes through a done issue and names it not. Dispatch reads an issue as open while its closed_at
// is null; the rig's only closing status is done.
func (r *childArchitectRig) openDescendants(key string) []string {
	r.t.Helper()
	return r.openBeneath(key, false)
}

// openChildren answers the open children of key, one level down, by the same parents and statuses.
func (r *childArchitectRig) openChildren(key string) []string {
	r.t.Helper()
	return r.openBeneath(key, true)
}

func (r *childArchitectRig) openBeneath(key string, childrenOnly bool) []string {
	r.t.Helper()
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
			if !childrenOnly {
				walk = append(walk, issue)
			}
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
// parent are the board's (revision and statusOf), its blockers and plan those of the views
// admissionCtx took from the rig's records, and its admission eligibility follows Dispatch's rule
// (workflowAdmissionEligible in workflow_snapshot_facts.go): open, handed over, no unmet blocker, and
// todo or in flight.
func (r *childArchitectRig) workflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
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
		view.Status, view.Labeled, view.Parent = move.Payload.Status, dispatch.CarriesLegionLabel(move.Payload.Labels), nil
		if move.Payload.Parent != nil {
			view.Parent = &dispatch.WorkflowTaskReference{Issue: *move.Payload.Parent, TaskKey: "default/" + key}
		}
		if r.taskNative {
			view.Admission.BlockedBy = nil
			for _, blocker := range move.Payload.Blockers {
				if r.board.statusOf(blocker) != record.DoneStatus {
					view.Admission.BlockedBy = append(view.Admission.BlockedBy, blocker)
				}
			}
		}
	}
	view.Open = view.Status != record.DoneStatus
	view.People = r.people[key]
	view.Admission.Eligible = view.Open && view.Labeled && len(view.Admission.BlockedBy) == 0 &&
		(view.Status == "todo" || slices.Contains(dispatchStatusesInFlight, view.Status))
	return view, nil
}

func (r *childArchitectRig) boardPlan(key string, generation uint64) *dispatch.WorkflowPlan {
	task := dispatch.WorkflowTask{ID: "default"}
	if r.taskNative {
		task.Role = string(claim.RoleImplementer)
	}
	return &dispatch.WorkflowPlan{ID: workflow.PlanID(key, generation), Generation: int64(generation),
		Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{task}}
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
// takes each issue's revision, status, labels and parent from the board over them.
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
		if parent != "" {
			view.Parent = &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/" + key}
		}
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
// workflow read of its own moment, as the daemon's owed-pass and rank loops do.
func (r *childArchitectRig) settle() {
	r.t.Helper()
	ctx := pg.Worker(r.ctx, pg.ClassSupervise)
	if err := payOwedPasses(r.admissionCtx(ctx), r.pool, r.handlers...); err != nil {
		r.t.Fatal(err)
	}
	if err := testrank.DrainAdmission(r.admissionCtx(ctx), r.pool, r.admission, r.handlers...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *childArchitectRig) put(issues ...record.Issue) {
	r.t.Helper()
	for _, issue := range issues {
		putOutboxIssue(r.t, r.pool, r.records, issue)
	}
}

func (r *childArchitectRig) member(key, parent string, at phase.Phase, status, rank string) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: doorRoot,
		Parent: &parent, Title: key, Phase: at, Generation: 1, Status: status, Rank: rank, LastDispatchSeq: 1}
}

// apply delivers fact as the daemon delivers it. A status move Dispatch commits with its actor (a
// person or a session) reaches the workflow through the task issue queue, as consume's handoffIssue
// offers every issue event of the project; every other fact applies through the rig's handlers.
func (r *childArchitectRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	if move, ok := fact.(intake.DispatchIssue); ok && (move.Type == "issue.updated" || r.taskNative && move.Type == "issue.closed") &&
		move.StatusChanged && (move.PersonActor != "" || move.ActorSession != "") {
		r.lifecycle(move)
		r.settle()
		return
	}
	result, err := intake.ApplyFact(r.admissionCtx(r.ctx), r.pool, "test", id, fact, r.handlers...)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s = %+v, %v; want it accepted", id, result.Refusal, err)
	}
	r.settle()
}

func (r *childArchitectRig) complete(id string, fact intake.HandoffComplete) {
	r.t.Helper()
	result, err := complete(r.t, r.admissionCtx(r.ctx), r.pool, id, fact, r.handlers...)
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

// This test fails on main and is kept failing on purpose.
// It fails at "the child stands at admitted once LEGION-9 is done, want planning": in the subtest
// "a blocker's close", the test expects the child to enter its planning phase when its blocker closes.
// Since dispatch://INFRA-3570, admission marks a first-phase child in_progress and leaves it in
// the admitted phase; nothing moves it to planning. Do not make this test pass by seeding plan rows
// that move the child to planning: it would then test the old admission path, not a child that the
// task workflow runs. dispatch://INFRA-10356 holds the open product question; INFRA-9179 the rig.
func TestEveryDoorStartsTheChildsArchitect(t *testing.T) {
	t.Parallel()
	t.Run("release_children", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})

	t.Run("rerun_child", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.put(rig.member(doorChild, doorRoot, phase.Done, "done", "V"), rig.member(doorGrandchild, doorChild, phase.Done, "done", "W"))
		confirmOutboxNeverMerged(t, rig.pool, doorChild)
		rig.personMoves("rerun", childAt("todo", 2), doorRootArchitect)
		rig.wantChildsArchitectToldItsIssues([]string{doorChild, doorGrandchild})
	})

	t.Run("a person's todo under a live tree", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.apply("person-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
			Title: doorChild, Parent: doorRoot, Rank: "V"})
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})

	t.Run("a blocker's close", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		rig.apply("blocker-works", intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "in_progress",
			Title: doorBlocker, Rank: "Z"})
		rig.apply("held-child-todo", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
			Title: doorChild, Parent: doorRoot, Rank: "V", Blockers: []string{doorBlocker}})
		if starts := rig.architectStarts(doorChild); starts != 0 {
			t.Fatalf("the held child's entry queued %d architect starts, want none until its first phase starts", starts)
		}
		rig.drain()
		if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted {
			t.Fatalf("the held child stands at %s while %s works, want admitted", got.Phase, doorBlocker)
		}
		if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
			t.Fatal("the held child has an architect claim while it waits, want none until its first phase starts")
		}
		rig.apply("blocker-done", intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done",
			Title: doorBlocker, Rank: "Z"})
		if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Planning {
			t.Fatalf("the child stands at %s once %s is done, want planning", got.Phase, doorBlocker)
		}
		rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	})
}

func TestAHeldChildStartsOnceAcrossARepeatedTodoAndARestart(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	blockerWorks := intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "in_progress",
		Title: doorBlocker, Rank: "Z"}
	heldTodo := intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: doorChild, Parent: doorRoot, Rank: "V", Blockers: []string{doorBlocker}}
	blockerDone := intake.DispatchIssue{Key: doorBlocker, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done",
		Title: doorBlocker, Rank: "Z"}
	rig.apply("blocker-works", blockerWorks)
	rig.apply("held-child-todo", heldTodo)
	rig.apply("held-child-todo-repeated", heldTodo)
	if starts := rig.architectStarts(doorChild); starts != 0 {
		t.Fatalf("the held child's entry queued %d architect starts, want none until its first phase starts", starts)
	}
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Admitted {
		t.Fatalf("the held child stands at %s while %s works, want admitted", got.Phase, doorBlocker)
	}
	if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
		t.Fatal("the held child has an architect claim while it waits, want none until its first phase starts")
	}
	root := readIssue(t, rig.pool, doorRoot)
	rig.apply("blocker-done", blockerDone)
	if got := readIssue(t, rig.pool, doorChild); got.Status != "in_progress" {
		t.Fatalf("the child stands in %s once %s is done, want in_progress", got.Status, doorBlocker)
	}
	rig.wantChildsArchitectToldItsIssues([]string{doorChild})
	started := readIssue(t, rig.pool, doorChild)
	queued := rig.architectStarts(doorChild)
	if err := rig.work.reconcileTaskAdmissionAtBoot(rig.admissionCtx(rig.ctx)); err != nil {
		t.Fatalf("the restarted daemon's admission read: %v", err)
	}
	rig.settle()
	for _, redelivered := range []struct {
		id   string
		fact intake.DispatchIssue
	}{{"blocker-works-after-restart", blockerWorks}, {"held-child-todo-after-restart", heldTodo}, {"blocker-done-after-restart", blockerDone}} {
		rig.apply(redelivered.id, redelivered.fact)
	}
	if starts := rig.architectStarts(doorChild); starts != queued {
		t.Fatalf("the child's events coming again queued %d architect starts, want none beside the %d already there", starts-queued, queued)
	}
	rig.drain()
	spawns := slices.DeleteFunc(rig.rt.CallsOf("Spawn"), func(call fake.Call) bool {
		return call.Spec.Issue != doorChild || call.Spec.Role != claim.RoleArchitect
	})
	if len(spawns) != 1 {
		t.Fatalf("the child's architect was spawned %d times, want once", len(spawns))
	}
	if got := readIssue(t, rig.pool, doorChild); got.Tree != doorRoot || got.Generation != started.Generation || got.Status != "in_progress" {
		t.Fatalf("the child after its events came again = tree %s, generation %d, %s, want tree %s, generation %d, in_progress",
			got.Tree, got.Generation, got.Status, doorRoot, started.Generation)
	}
	if got := readIssue(t, rig.pool, doorRoot); got.Phase != root.Phase || got.Generation != root.Generation || got.Status != root.Status || got.StoppedBy != root.StoppedBy {
		t.Fatalf("the root after its child's start = %s, generation %d, %s, stopped by %q, want it as it stood: %s, generation %d, %s, stopped by %q",
			got.Phase, got.Generation, got.Status, got.StoppedBy, root.Phase, root.Generation, root.Status, root.StoppedBy)
	}
}

// This test fails on main and is kept failing on purpose.
// It fails at "the architect of … was published [child-status …]": the test expects the
// architect above the child to be told once that the child started its planning phase.
// Since dispatch://INFRA-3570, admission marks a first-phase child in_progress and leaves it in
// the admitted phase; nothing moves it to planning. Do not make this test pass by seeding plan rows
// that move the child to planning: it would then test the old admission path, not a child that the
// task workflow runs. dispatch://INFRA-10356 holds the open product question; INFRA-9179 the rig.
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
			rig := newChildArchitectRig(t)
			rig.put(rig.member(parent, doorRoot, phase.Implementing, "in_progress", "T"))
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
			if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where kind = 'notice' and issue in ($1, $2)`, doorChild, parent); err != nil {
				t.Fatalf("bring the notices of %s and %s due: %v", doorChild, parent, err)
			}
			rig.wantChildsArchitectToldItsIssues([]string{doorChild})

			want := workflow.ChildStartedNotice(doorChild, doorRoot, phase.Planning, nil)
			var started, waiting []record.Notice
			for _, notice := range rig.noticesTo(tc.above) {
				if notice.Kind == want.Kind {
					started = append(started, notice)
				} else {
					waiting = append(waiting, notice)
				}
			}
			if len(started) != 1 || !reflect.DeepEqual(started[0], want) {
				t.Fatalf("the architect of %s was published %+v of the child-status kind, want the one notice %+v of %s's start", tc.above, started, want, doorChild)
			}
			if len(waiting) != 1 || waiting[0].Kind != workflow.AwaitingChildrenNoticeKind {
				t.Fatalf("the architect of %s was published %+v beside the child's start, want the one awaiting-children notice of %s", tc.above, waiting, parent)
			}
			for _, notice := range rig.noticesTo(doorChild)[1:] {
				if notice.Kind == "child-status" || notice.Phase == phase.Admitted {
					t.Fatalf("the child's own architect was published %+v after its catch-up, want no notice of its own start", notice)
				}
			}
		})
	}
}

func childAt(status string, seq int64) dispatch.Issue {
	return dispatch.Issue{Key: doorChild, Status: status, Title: doorChild, Parent: new(doorRoot), Rank: "V", ResolvedRepo: "acme/widgets", LastSeq: seq,
		HandedOver: true, Labels: []string{dispatch.LegionLabel}}
}

func doorSessionFile(session string) string { return fmt.Sprintf("/sessions/%s.jsonl", session) }

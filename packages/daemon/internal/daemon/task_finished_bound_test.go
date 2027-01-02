package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// unresponsiveHolderPublisher answers a publish the way the listener answers one to a role whose
// holder stopped its heartbeat and keeps its claim: the supervisor goes on recording the architect
// as running, and the daemon reads the answer as a wait. Setting live makes it deliver again.
// Setting down makes it fail the way a publish fails when the listener cannot be reached at all:
// a plain error that names no holder. Setting unconfirmed makes it fail the way a publish fails
// when the holder took the message and did not confirm its receipt in time. Setting answers
// (answerWith) answers each publish it does not deliver with that answer instead. When queued is
// set, each publish it does not deliver records what queued reads of the outbox as the publish is
// made. Each publish it does not deliver is recorded as offered, as the listener would carry it:
// unmarked for reading, and as the bytes published, which a report of the listener carries back.
type unresponsiveHolderPublisher struct {
	holderPublisher
	live        atomic.Bool
	down        atomic.Bool
	unconfirmed atomic.Bool
	queued      func() int
	atLapse     []int
	answers     func() (notify.Published, error)
	offered     []outboxPublish
	carried     []any
}

func (p *unresponsiveHolderPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	if p.live.Load() {
		return p.holderPublisher.Publish(ctx, topic, message, payload, key)
	}
	return p.lapsed(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)}, payload)
}

func (p *unresponsiveHolderPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	if p.live.Load() {
		return p.holderPublisher.PublishKept(ctx, topic, message, payload, key)
	}
	return p.lapsed(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true}, payload)
}

func (p *unresponsiveHolderPublisher) lapsed(offered outboxPublish, carried any) (notify.Published, error) {
	queued := -1
	if p.queued != nil {
		queued = p.queued()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts++
	p.atLapse = append(p.atLapse, queued)
	p.offered = append(p.offered, offered)
	p.carried = append(p.carried, carried)
	topic := offered.topic
	if p.answers != nil {
		return p.answers()
	}
	if p.down.Load() {
		return notify.Published{}, fmt.Errorf("publish notice to %s: dial tcp 127.0.0.1:4222: connect: connection refused", topic)
	}
	if p.unconfirmed.Load() {
		return notify.Published{}, notify.ErrNotDelivered{Reason: fault.EnvoyReceiptTimeout, Holder: "ses-architect", EventID: "evt-unconfirmed"}
	}
	return notify.Published{}, fmt.Errorf("publish notice to %s: listener returned 404 Not Found: "+
		`{"error":"role holder ses-architect lapsed; claim retained","reason":"holder_lapsed","holder":"ses-architect",`+
		`"holder_state":"unresponsive","last_seen":1,"claim_released":false}: %w`, topic, notify.ErrHolderUnresponsive)
}

// answerWith makes each publish the publisher does not deliver answer with answer.
func (p *unresponsiveHolderPublisher) answerWith(answer func() (notify.Published, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers = answer
}

// lastOffered is the last publish the publisher did not deliver, unmarked for reading.
func (p *unresponsiveHolderPublisher) lastOffered(t *testing.T) outboxPublish {
	t.Helper()
	offered, _ := p.lastCarried(t)
	return offered
}

// lastCarried is lastOffered with the payload exactly as it was published.
func (p *unresponsiveHolderPublisher) lastCarried(t *testing.T) (outboxPublish, any) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.offered) == 0 {
		t.Fatal("the publisher was offered nothing it did not deliver")
	}
	return p.offered[len(p.offered)-1], p.carried[len(p.carried)-1]
}

// queuedAtLapses gives, for each publish it did not deliver, what queued read as it was made.
func (p *unresponsiveHolderPublisher) queuedAtLapses() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.atLapse)
}

const taskFinishedBoundIssue = "LEGION-1"

// taskFinishedBoundMark is the mark the daemon spends when it queues the notice of the rig's done
// task: the task's slot is "work" and its standing result attempt "run-work" (settledEndMark).
const taskFinishedBoundMark = taskFinishedBoundIssue + "/done/work/run-work"

type taskFinishedBoundRig struct {
	t          *testing.T
	pool       *store.Pool
	trees      *store.Store
	records    *record.Postgres
	runner     *outbox
	sup        *supervisor
	architect  claim.Token
	publisher  *unresponsiveHolderPublisher
	logs       *syncBuffer
	clock      time.Time
	notice     int64
	closing    int64
	suspending int64
	ending     int64
	// board is the rig's issue on a real Dispatch (newTaskFinishedBoundRigOnDispatch), where the
	// comments the outbox queues are posted (postComments) and read back as Dispatch recorded them.
	// It is nil where the comments stay in the outbox.
	board *scratchDispatch
	// earlier is a notice row a test queued ahead of the rig's notice (newTaskFinishedRig's before),
	// 0 where there is none.
	earlier int64
}

// newTaskFinishedBoundRig queues the task-finished notice of a done task and, behind it, the
// linger close of its issue. The close is the teardown the notice holds (taskFinishedHoldsClose in
// record/store.go). Only the notice lane runs, so the close stands as the outbox reads it. The
// outbox reads a pause from the store, as the daemon's does.
func newTaskFinishedBoundRig(t *testing.T) *taskFinishedBoundRig {
	t.Helper()
	return newTaskFinishedRig(t, false)
}

// newTaskFinishedBoundRigOnDispatch is newTaskFinishedBoundRig with its issue on a real scratch
// Dispatch. The comment the bound queues is posted there by the outbox's own Dispatch message lane
// (postComments), and the test reads the text Dispatch recorded on the issue, not only the text the
// outbox queued.
func newTaskFinishedBoundRigOnDispatch(t *testing.T) *taskFinishedBoundRig {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	if issue := createScratchDispatchIssue(t, board.base); issue != taskFinishedBoundIssue {
		t.Fatalf("the scratch Dispatch created the issue %s, want %s: every row of the rig names that issue", issue, taskFinishedBoundIssue)
	}
	rig := newTaskFinishedRig(t, false)
	rig.board = board
	return rig
}

// newTaskFinishedTeardownRig is newTaskFinishedBoundRig's rig in the world the task's end leaves
// when it finishes its tree: the root is done and its tree lingers, the architect is a launched
// session that the end of its session stops, and the outbox closes the tree at the linger's end
// through the workflow engine, as the daemon's does. Only the notice lane runs until a test runs
// the teardowns (runTeardownLanes).
func newTaskFinishedTeardownRig(t *testing.T) *taskFinishedBoundRig {
	t.Helper()
	return newTaskFinishedRig(t, true)
}

// newTaskFinishedRig builds the rig. Each of before runs once the rig's store and clock are set and
// before its notice is queued, so a row it queues is older than the notice.
func newTaskFinishedRig(t *testing.T, treeDone bool, before ...func(*taskFinishedBoundRig)) *taskFinishedBoundRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, treeDone)
	stateDir := t.TempDir()
	sup, _ := newOutboxSupervisor(t, "legion", stateDir)
	rig := &taskFinishedBoundRig{t: t, pool: pool, trees: outboxTreeStore(t, pool), records: records, sup: sup,
		publisher: &unresponsiveHolderPublisher{}, logs: &syncBuffer{}, clock: time.Now().UTC().Truncate(time.Microsecond)}
	if treeDone {
		rig.architect = launchedClaim(t, sup, taskFinishedBoundIssue, taskFinishedBoundIssue, claim.RoleArchitect)
	} else {
		rig.architect = architectClaim(t, sup, taskFinishedBoundIssue, supervise.StateWorking)
	}
	rig.runner = &outbox{
		log:  slog.New(slog.NewJSONHandler(rig.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		pool: pool, dispatchProject: "LEGION", records: records, notices: rig.publisher, supervisor: sup, project: "legion",
		trees: rig.trees, now: rig.now, coreNow: rig.now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
		runs: noticeLaneOnly, stateDir: stateDir,
		// The daemon never runs an outbox without workspace acts: the Kubernetes runtime gets
		// ownActs and the tmux runtime newPaneActs, which falls back to ownActs. The linger close
		// queues a workspace removal for each issue of the tree, and that removal runs them.
		acts: ownActs{},
	}
	if treeDone {
		rig.runner.handlers = []intake.Handler{workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps()}, rig.runner.log, workflowtest.Core)}
	}
	for _, queue := range before {
		queue(rig)
	}
	rig.notice = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue, record.Notice{
		Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task work of " + taskFinishedBoundIssue + " is done.",
		TaskFinished: &record.NoticeTaskFinished{Task: "work", Generation: 1, Ended: "done", Mark: taskFinishedBoundMark}}, rig.clock))
	// The daemon spends this mark in the commit that queues the notice (task_finished.go). It is
	// spent here too, so a delivery that read it would be refused here as it would be there.
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.MarkProcessed(ctx, tx, "dispatch-task-finished", taskFinishedBoundMark)
		return err
	}); err != nil {
		t.Fatalf("spend the mark of the notice of %s: %v", taskFinishedBoundIssue, err)
	}
	// The notice holds three teardowns, and one predicate holds all three
	// (taskFinishedClose in record/store.go): the issue's suspension, its linger close and the end
	// of its architect's session. All three are queued, so a repair that frees one and leaves
	// another held cannot read as a pass.
	rig.closing = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue, record.LingerClose{Generation: 1}, rig.clock))
	rig.suspending = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue,
		record.IssueSuspend{Tree: taskFinishedBoundIssue, Generation: 1, TreeGeneration: 1}, rig.clock))
	rig.ending = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue,
		record.SuperviseRequest{Op: "end_session", Tree: taskFinishedBoundIssue, Role: claim.RoleArchitect,
			Generation: 1, Reason: taskFinishedBoundIssue + " is done"}, rig.clock))
	// Each publish the holder does not take reads whether the notice's own row is in the outbox.
	rig.publisher.queued = func() int {
		var rows int
		if err := pool.QueryRow(context.Background(), "select count(*) from outbox where id = $1", rig.notice).Scan(&rows); err != nil {
			return -1
		}
		return rows
	}
	return rig
}

func noticeLaneOnly(lane record.OutboxLane) bool {
	return lane == record.LaneOf(record.OutboxKindNotice)
}

func (r *taskFinishedBoundRig) now() time.Time { return r.clock }

func (r *taskFinishedBoundRig) queue(row record.OutboxRow) int64 {
	r.t.Helper()
	row.CreatedAt = r.clock
	var id int64
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("queue the %s row of %s: %v", row.Kind, row.Issue, err)
	}
	return id
}

func (r *taskFinishedBoundRig) run(stage string) {
	r.t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("%s: run the outbox: %v", stage, err)
	}
}

// teardownsDue counts, of the three teardowns the notice holds — the issue's suspension, its
// linger close and the end of its architect's session — the ones the outbox would now run. One
// predicate holds all three (taskFinishedClose in record/store.go).
func (r *taskFinishedBoundRig) teardownsDue() int {
	r.t.Helper()
	rows, err := r.runner.listDue(context.Background(), taskFinishedBoundIssue, nil, r.clock)
	if err != nil {
		r.t.Fatalf("list the due rows of %s: %v", taskFinishedBoundIssue, err)
	}
	due := 0
	for _, row := range rows {
		if row.ID == r.closing || row.ID == r.suspending || row.ID == r.ending {
			due++
		}
	}
	return due
}

// closeIsDue reports whether the teardown the notice holds goes on. A run where some of the three
// rows are due and others are held answers that question neither way, so it fails the test rather
// than reading as one of them.
func (r *taskFinishedBoundRig) closeIsDue() bool {
	r.t.Helper()
	switch due := r.teardownsDue(); due {
	case 0:
		return false
	case 3:
		return true
	default:
		r.t.Fatalf("%d of the three teardowns of %s are due and the rest are held, want all three or none: one predicate holds them",
			due, taskFinishedBoundIssue)
		return false
	}
}

func (r *taskFinishedBoundRig) noticeRows() int {
	r.t.Helper()
	return outboxRowsOfKind(r.t, r.pool, taskFinishedBoundIssue, record.OutboxKindNotice)
}

// comments reads the bodies of the comments of the issue: those the outbox still holds and, where
// the rig has a Dispatch, those Dispatch recorded from the daemon. A comment the outbox posted is
// counted once, as the text Dispatch recorded.
func (r *taskFinishedBoundRig) comments() []string {
	r.t.Helper()
	bodies := r.queuedComments()
	if r.board != nil {
		bodies = append(bodies, r.recordedComments()...)
	}
	return bodies
}

// queuedComments reads the bodies of the comments the outbox holds for the issue.
func (r *taskFinishedBoundRig) queuedComments() []string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select payload->>'body' from outbox where issue = $1 and kind = $2 order by id`,
		taskFinishedBoundIssue, string(record.OutboxKindDispatchMessage))
	if err != nil {
		r.t.Fatalf("read the queued comments of %s: %v", taskFinishedBoundIssue, err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			r.t.Fatalf("read a queued comment of %s: %v", taskFinishedBoundIssue, err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the queued comments of %s: %v", taskFinishedBoundIssue, err)
	}
	return bodies
}

// recordedComments reads the bodies of the comments Dispatch recorded on the issue from the daemon's
// session, in the order Dispatch recorded them.
func (r *taskFinishedBoundRig) recordedComments() []string {
	r.t.Helper()
	var bodies []string
	for _, event := range postEvents(r.t, r.board.base, r.board.token, taskFinishedBoundIssue) {
		if event.Type == "comment.created" && event.Actor.Kind == "session" && event.Actor.ID == dispatch.DaemonSession(taskFinishedBoundIssue) {
			bodies = append(bodies, event.Payload.Body)
		}
	}
	return bodies
}

// postComments runs the outbox's Dispatch message lane through the daemon's own executor and a
// Dispatch client that signs as the daemon, so each comment the outbox holds for the issue is
// posted to the rig's Dispatch and finished. The notice runs in the same lane, so the run is made
// only while the notice's retry is not yet due, and it fails the test if the notice was published.
func (r *taskFinishedBoundRig) postComments(stage string) {
	r.t.Helper()
	if r.board == nil {
		r.t.Fatalf("%s: the rig has no Dispatch to post its comments to", stage)
	}
	if next := r.noticeNextAt(); !next.After(r.clock) {
		r.t.Fatalf("%s: the notice's retry is due at %s, not after %s, so posting the comments would publish it too", stage, next, r.clock)
	}
	attempts, _ := r.publisher.snapshot()
	lane := record.LaneOf(record.OutboxKindDispatchMessage)
	r.runner.dispatch = dispatch.New(r.board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(r.t, "LEGION", nil))
	r.runner.runs = func(running record.OutboxLane) bool { return running == lane }
	defer func() { r.runner.dispatch, r.runner.runs = nil, noticeLaneOnly }()
	r.run(stage + ", posting the queued comments to Dispatch")
	if left := r.queuedComments(); len(left) != 0 {
		r.t.Fatalf("%s: after the Dispatch message lane ran the outbox still holds the comments %q, want each posted and finished:\n%s",
			stage, left, r.logs.String())
	}
	if now, _ := r.publisher.snapshot(); now != attempts {
		r.t.Fatalf("%s: posting the comments published the notice %d times, want none: only the comments were due", stage, now-attempts)
	}
}

// pause opens a pause of the project at the rig's clock. While it stands it holds every notice row
// (pauseHolds in record/outbox.go), so the outbox claims none of them.
func (r *taskFinishedBoundRig) pause() int64 {
	r.t.Helper()
	return openLegionPause(r.t, r.pool, r.clock)
}

// resume ends the pause at the rig's clock the way the daemon's resume does (pause.Service.Resume):
// the transaction that ends it marks each row it held with it (record's MarkPauseHeldRows). The
// bound reads that mark, so the resume fails the test unless the notice's row carries it.
func (r *taskFinishedBoundRig) resume(pause int64) {
	r.t.Helper()
	ctx := context.Background()
	var held []record.PauseHeldRow
	resumed, err := r.trees.Resume(ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: r.clock,
		MarkHeld: func(ctx context.Context, tx pgx.Tx, ended store.Pause) error {
			var err error
			held, err = r.records.MarkPauseHeldRows(ctx, tx, "LEGION", ended.ID, r.clock)
			return err
		}})
	if err != nil {
		r.t.Fatalf("resume LEGION: %v", err)
	}
	if resumed.Pause.ID != pause || !resumed.Pause.EndedAt.Equal(r.clock) {
		r.t.Fatalf("the resume ended pause %d at %s, want pause %d ended at %s", resumed.Pause.ID, resumed.Pause.EndedAt, pause, r.clock)
	}
	var marked int64
	if err := r.pool.QueryRow(ctx, `select coalesce(held_by_pause, 0) from outbox where id = $1`, r.notice).Scan(&marked); err != nil {
		r.t.Fatalf("read the pause that held the notice %d: %v", r.notice, err)
	}
	if marked != pause || !slices.ContainsFunc(held, func(row record.PauseHeldRow) bool { return row.ID == r.notice }) {
		r.t.Fatalf("after the resume the notice %d is marked held by pause %d among %d held rows, want it marked with pause %d",
			r.notice, marked, len(held), pause)
	}
}

// forgetFirstAttempt makes the notice's row read as one queued and attempted before the
// first-attempt column existed: the column is null while the row's attempts stand. The claim does
// not stamp such a row, so the null survives into the bound, which is what lets a reader see the
// fallback at all.
func (r *taskFinishedBoundRig) forgetFirstAttempt() {
	r.t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update outbox set first_attempt_at = null where id = $1 and attempts >= 1`, r.notice)
		if err == nil && tag.RowsAffected() != 1 {
			return fmt.Errorf("%d rows, want the notice with its attempts standing", tag.RowsAffected())
		}
		return err
	}); err != nil {
		r.t.Fatalf("make the notice %d read as a row from before the first-attempt column: %v", r.notice, err)
	}
	var stamped *time.Time
	if err := r.pool.QueryRow(ctx, `select first_attempt_at from outbox where id = $1`, r.notice).Scan(&stamped); err != nil || stamped != nil {
		r.t.Fatalf("the notice %d records its first attempt as %v (%v), want none", r.notice, stamped, err)
	}
}

// wantNoFirstAttemptRecorded fails the test unless the notice's row still records no first attempt.
// It separates the fallback being read from the claim quietly stamping a time, which would make
// the fallback unreachable while every assertion above it still passed.
func (r *taskFinishedBoundRig) wantNoFirstAttemptRecorded(stage string) {
	r.t.Helper()
	var stamped *time.Time
	if err := r.pool.QueryRow(context.Background(), `select first_attempt_at from outbox where id = $1`, r.notice).Scan(&stamped); err != nil {
		r.t.Fatalf("%s read the first attempt of the notice %d: %v", stage, r.notice, err)
	}
	if stamped != nil {
		r.t.Fatalf("%s the notice %d records its first attempt as %s, want none: the claim must not stamp a row that already has attempts",
			stage, r.notice, stamped.UTC())
	}
}

// wantAttempts fails the test unless the notice has been published n times in all and delivered
// none of them.
func (r *taskFinishedBoundRig) wantAttempts(stage string, n int) {
	r.t.Helper()
	if attempts, delivered := r.publisher.snapshot(); attempts != n || len(delivered) != 0 {
		r.t.Fatalf("%s the notice was published %d times in all and delivered %+v, want %d attempts and no delivery", stage, attempts, delivered, n)
	}
}

// wantKept fails the test unless the notice is still queued, the close it holds is not due, and
// the bound has freed nothing and posted nothing. An earlier notice the rig queued to the same issue
// (earlier) is not counted: the notice waits behind it, and that it is queued too is the case.
func (r *taskFinishedBoundRig) wantKept(stage string) {
	r.t.Helper()
	if rows, due := r.noticeRows()-r.earlierQueuedOfIssue(), r.closeIsDue(); rows != 1 || due {
		r.t.Fatalf("%s: %d notice rows, the rig's earlier notice aside, with the close due=%t, want the notice kept and the close held", stage, rows, due)
	}
	if freed := linesOf(r.t, r.logs, taskFinishedUndeliveredLine); len(freed) != 0 {
		r.t.Fatalf("%s the notice logged %v, want no freed close: the bound is not spent", stage, freed)
	}
	if got := r.comments(); len(got) != 0 {
		r.t.Fatalf("%s the outbox holds the comments %q, want none while the notice can still be delivered", stage, got)
	}
}

// earlierQueuedOfIssue is 1 while the rig's earlier notice is a queued row of the rig's issue, and
// 0 otherwise: where there is none, it is gone, or it is queued to another issue.
func (r *taskFinishedBoundRig) earlierQueuedOfIssue() int {
	r.t.Helper()
	if r.earlier == 0 {
		return 0
	}
	var queued int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where id = $1 and issue = $2 and kind = $3`,
		r.earlier, taskFinishedBoundIssue, string(record.OutboxKindNotice)).Scan(&queued); err != nil {
		r.t.Fatalf("read whether the earlier notice %d is queued: %v", r.earlier, err)
	}
	return queued
}

// wantFreed fails the test unless the bound freed the teardowns the notice held and kept the
// notice: its row is still queued and marked as holding nothing, all three teardowns are due, one
// error line names the age counted from the row's first attempt, and one comment names the task's
// end and that first attempt. Where the rig has a Dispatch, the outbox then posts that comment, and
// the text Dispatch recorded on the issue must be the comment the outbox queued, saying that no
// delivery has succeeded and that the notice stays queued.
func (r *taskFinishedBoundRig) wantFreed(stage string, age time.Duration, firstAttempt time.Time) {
	r.t.Helper()
	if rows := r.noticeRows(); rows != 1 {
		r.t.Fatalf("%s the outbox holds %d notice rows, want the notice still queued for delivery once the bound frees its close", stage, rows)
	}
	var freed string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(payload->'taskFinished'->>'closeFreed', '') from outbox where id = $1`,
		r.notice).Scan(&freed); err != nil || freed != "true" {
		r.t.Fatalf("%s the notice %d is marked closeFreed=%q (%v), want true", stage, r.notice, freed, err)
	}
	if !r.closeIsDue() {
		r.t.Fatalf("%s the teardowns of %s are not due, want them going on once the bound is spent", stage, taskFinishedBoundIssue)
	}
	freedLines := linesOf(r.t, r.logs, taskFinishedUndeliveredLine)
	if len(freedLines) != 1 || freedLines[0]["level"] != "ERROR" || freedLines[0]["age"] != age.Round(time.Second).String() ||
		freedLines[0]["bound"] != taskFinishedUndeliveredAge.String() ||
		freedLines[0]["issue"] != taskFinishedBoundIssue || freedLines[0]["task"] != "work" {
		r.t.Fatalf("%s the notice logged %v, want one error naming the issue, its task, an age of %s and the bound %s:\n%s",
			stage, freedLines, age.Round(time.Second), taskFinishedUndeliveredAge, r.logs.String())
	}
	if text, _ := freedLines[0]["first_attempt_at"].(string); !parsesAs(text, firstAttempt) {
		r.t.Fatalf("%s the bound counts from the first attempt %q, want %s", stage, text, firstAttempt)
	}
	posted := r.comments()
	if len(posted) != 1 || !strings.Contains(posted[0], "Task work of "+taskFinishedBoundIssue+" is done.") ||
		!strings.Contains(posted[0], "Legion has not given this to the architect") ||
		!strings.Contains(posted[0], "could not deliver, since "+firstAttempt.Format(time.RFC3339)) ||
		!strings.Contains(posted[0], ": for "+age.Round(time.Second).String()+", which is more than its bound") ||
		!strings.Contains(posted[0], "The notice stays queued") {
		r.t.Fatalf("%s the outbox holds the comments %q, want one naming the task's end, %s of asking since the first attempt at %s, and the notice still queued",
			stage, posted, age.Round(time.Second), firstAttempt.Format(time.RFC3339))
	}
	if r.board == nil {
		return
	}
	var id int64
	var queued string
	if err := r.pool.QueryRow(context.Background(), `select id, payload->>'body' from outbox where issue = $1 and kind = $2`,
		taskFinishedBoundIssue, string(record.OutboxKindDispatchMessage)).Scan(&id, &queued); err != nil {
		r.t.Fatalf("%s read the comment the outbox queued for %s: %v", stage, taskFinishedBoundIssue, err)
	}
	r.postComments(stage)
	sent := strings.TrimRight((record.MessagePost{Body: queued}).RawPost(id), "\r\n")
	recorded := r.recordedComments()
	if len(recorded) != 1 || strings.TrimRight(recorded[0], "\r\n") != sent ||
		!strings.Contains(recorded[0], "Task work of "+taskFinishedBoundIssue+" is done.") ||
		!strings.Contains(recorded[0], "no delivery has succeeded") || !strings.Contains(recorded[0], "The notice stays queued") {
		r.t.Fatalf("%s Dispatch recorded the daemon's comments %q on %s, want the one comment the outbox queued, %q, saying that no delivery of the task's end has succeeded and that the notice stays queued",
			stage, recorded, taskFinishedBoundIssue, sent)
	}
	if rows := r.noticeRows(); rows != 1 {
		r.t.Fatalf("%s after its comment was posted the outbox holds %d notice rows, want the notice still queued, as the comment says", stage, rows)
	}
}

// noticeNextAt reads when the notice's retry falls due.
func (r *taskFinishedBoundRig) noticeNextAt() time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(context.Background(), `select next_at from outbox where id = $1`, r.notice).Scan(&at); err != nil {
		r.t.Fatalf("read when the notice %d is due: %v", r.notice, err)
	}
	return at.UTC()
}

// wantDeliveredAfterFree drives the notice whose close the bound freed: one more failed attempt
// keeps it queued and posts and logs nothing more, and a holder that answers then takes it. The
// mark the daemon spent when it queued the notice stays spent all along.
func (r *taskFinishedBoundRig) wantDeliveredAfterFree() {
	r.t.Helper()
	attempts, _ := r.publisher.snapshot()
	r.clock = r.noticeNextAt()
	r.run("at the retry after the close is freed")
	r.wantAttempts("at the retry after the close is freed", attempts+1)
	if rows, due := r.noticeRows(), r.closeIsDue(); rows != 1 || !due {
		r.t.Fatalf("at the retry after the close is freed: %d notice rows with the close due=%t, want the notice queued and the close free", rows, due)
	}
	if lines, posted := linesOf(r.t, r.logs, taskFinishedUndeliveredLine), r.comments(); len(lines) != 1 || len(posted) != 1 {
		r.t.Fatalf("at the retry after the close is freed the notice logged %d errors and posted %d comments in all, want one of each: a close is freed once",
			len(lines), len(posted))
	}

	r.publisher.live.Store(true)
	r.clock = r.noticeNextAt()
	r.run("once the architect's session answers")
	_, delivered := r.publisher.snapshot()
	topic := architectTopic(r.t, taskFinishedBoundIssue)
	if len(delivered) != 1 || delivered[0].topic != topic || delivered[0].payload.(record.Notice).Kind != record.TaskFinishedNotice {
		r.t.Fatalf("once the architect's session answers the publisher delivered %+v, want the task-finished notice taken on %s", delivered, topic)
	}
	if rows := r.noticeRows(); rows != 0 {
		r.t.Fatalf("after the delivery the outbox holds %d notice rows, want the delivered one finished", rows)
	}
	if posted := r.comments(); len(posted) != 1 {
		r.t.Fatalf("after the delivery the outbox holds %d comments, want the one the bound posted", len(posted))
	}
	spent, err := store.ReadOnly(context.Background(), r.pool, "read whether the notice's mark is spent", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.Processed(ctx, tx, "dispatch-task-finished", taskFinishedBoundMark)
	})
	if err != nil || !spent {
		r.t.Fatalf("after the delivery the notice's mark is spent=%t (%v), want it spent all along, so the delivery did not need it", spent, err)
	}
}

func parsesAs(text string, want time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, text)
	return err == nil && at.Equal(want)
}

// taskEndStoppedCause begins the cause of the line that puts a task end to sleep (taskEndOwedLine)
// when deliverNotice finds its architect stopped with its finished tree. A task end reaches that
// branch like any notice, and the outbox keeps it (keepTaskEnd); a test that asserts the end kept
// also asserts this line, so a pass shows the branch was reached and did not lose the end.
const taskEndStoppedCause = "its architect stopped with its finished tree"

// wantEndKept fails the test unless the attempt kept the rig's task end: its own row is still
// queued, and the outbox logged that it kept it.
func (r *taskFinishedBoundRig) wantEndKept(stage string) {
	r.t.Helper()
	if rows := r.noticeRows(); rows != 1 {
		r.t.Fatalf("%s the outbox holds %d notice rows, want the task's end kept for the next holder of the role:\n%s", stage, rows, r.logs.String())
	}
	if kept := linesOf(r.t, r.logs, taskEndKeptLine); len(kept) == 0 {
		r.t.Fatalf("%s the outbox logged no line %q, want the attempt's end kept by the outbox:\n%s", stage, taskEndKeptLine, r.logs.String())
	}
}

// runTeardownLanes runs the teardowns the notice held the way the daemon runs them: the lifecycle
// lane alone, through the outbox's own executors. The linger close goes through the workflow
// engine, which closes the tree and queues, for each issue of the tree, a tree close of its claims
// and the removal of its workspace; the end of the architect's session stops the architect's claim
// through its machine; the suspension asks the runtime. It runs until the lane holds no row of the
// tree, and fails the test if it still does after a bounded count of passes. The notice lane does
// not run meanwhile, and runs alone again afterwards.
func (r *taskFinishedBoundRig) runTeardownLanes() {
	r.t.Helper()
	lifecycle := record.LaneOf(record.OutboxKindLingerClose)
	for _, kind := range []record.OutboxKind{record.OutboxKindIssueSuspend, record.OutboxKindSupervise} {
		if record.LaneOf(kind) != lifecycle {
			r.t.Fatalf("the %s rows run in lane %q and the linger close in %q: runTeardownLanes runs one lane", kind, record.LaneOf(kind), lifecycle)
		}
	}
	if lifecycle == record.LaneOf(record.OutboxKindNotice) {
		r.t.Fatalf("the notice runs in the teardowns' lane %q, so the teardowns cannot run without it", lifecycle)
	}
	r.runner.runs = func(lane record.OutboxLane) bool { return lane == lifecycle }
	defer func() { r.runner.runs = noticeLaneOnly }()
	const passes = 8
	for pass := 1; pass <= passes; pass++ {
		r.run(fmt.Sprintf("teardown pass %d", pass))
		if machine, ok := r.sup.Machine(r.architect); ok {
			testwait.Returns(r.t, fmt.Sprintf("the architect's claim to settle after teardown pass %d", pass), machine.Wait)
		}
		if r.teardownsLeft() == 0 {
			return
		}
	}
	r.t.Fatalf("after %d passes of the lifecycle lane %d teardown rows of %s are left:\n%s\nlogs:\n%s",
		passes, r.teardownsLeft(), taskFinishedBoundIssue, r.outboxRows(), r.logs.String())
}

// teardownsLeft counts the rows of the lifecycle lane still in the outbox: the three teardowns the
// notice held and every row the linger close queued.
func (r *taskFinishedBoundRig) teardownsLeft() int {
	r.t.Helper()
	var kinds []string
	for _, kind := range record.LaneKinds(record.LaneOf(record.OutboxKindLingerClose)) {
		kinds = append(kinds, string(kind))
	}
	var left int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where kind = any($1::text[])`, kinds).Scan(&left); err != nil {
		r.t.Fatalf("count the teardown rows of %s left: %v", taskFinishedBoundIssue, err)
	}
	return left
}

// outboxRows prints every row in the outbox, for a failure to show what was left.
func (r *taskFinishedBoundRig) outboxRows() string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select id, issue, kind, payload::text, next_at from outbox order by id`)
	if err != nil {
		return fmt.Sprintf("read the outbox: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id int64
		var issue, kind, payload string
		var next time.Time
		if err := rows.Scan(&id, &issue, &kind, &payload, &next); err != nil {
			return fmt.Sprintf("read an outbox row: %v", err)
		}
		lines = append(lines, fmt.Sprintf("%d %s %s next=%s %s", id, issue, kind, next.UTC().Format(time.RFC3339), payload))
	}
	return strings.Join(lines, "\n")
}

// architectView reads the architect's claim as the notice's delivery reads it (heldClaim).
func (r *taskFinishedBoundRig) architectView() supervise.ClaimView {
	r.t.Helper()
	held, err := r.runner.heldClaim(context.Background(), nil, r.architect)
	if err != nil {
		r.t.Fatalf("read the architect's claim %s: %v", r.architect, err)
	}
	return held
}

// rootLingers reads whether the tree's root is lingering in the issue records.
func (r *taskFinishedBoundRig) rootLingers() bool {
	r.t.Helper()
	root, err := store.ReadOnly(context.Background(), r.pool, "read the root", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return r.records.Issue(ctx, tx, taskFinishedBoundIssue)
	})
	if err != nil || root == nil {
		r.t.Fatalf("read the root %s: %+v, %v", taskFinishedBoundIssue, root, err)
	}
	return root.Lingers()
}

// wantArchitectStoppedWithTree fails the test unless the notice's delivery would read its
// architect as stopped with its finished tree: the branch of deliverNotice where an end could be
// spent on a session that is gone.
func (r *taskFinishedBoundRig) wantArchitectStoppedWithTree(stage string) {
	r.t.Helper()
	held, lingers := r.architectView(), r.rootLingers()
	if !stoppedWithTree(lingers, held) {
		r.t.Fatalf("%s the root lingers=%t and the architect's claim is %+v, want the architect stopped with its finished tree",
			stage, lingers, held.Claim)
	}
}

// stopArchitect ends the architect's session the way the end of a session does, outside the
// teardowns the notice holds.
func (r *taskFinishedBoundRig) stopArchitect() {
	r.t.Helper()
	machine, ok := r.sup.Machine(r.architect)
	if !ok {
		r.t.Fatalf("no machine for the architect %s", r.architect)
	}
	if err := machine.Handle(context.Background(), supervise.RequestEnd{Claim: r.architect, Reason: "the session ended"}); err != nil {
		r.t.Fatalf("end the architect's session: %v", err)
	}
	testwait.Returns(r.t, "the architect's claim to settle after its end", machine.Wait)
	r.wantArchitectStoppedWithTree("after the architect's session ended")
}

// relaunchArchitect gives the role a new session, as the next launch of the architect does.
func (r *taskFinishedBoundRig) relaunchArchitect(session string) {
	r.t.Helper()
	machine, ok := r.sup.Machine(r.architect)
	if !ok {
		launchedClaimAs(r.t, r.sup, taskFinishedBoundIssue, taskFinishedBoundIssue, claim.RoleArchitect, session, r.architect)
		return
	}
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: r.architect}); err != nil {
		r.t.Fatalf("spawn the architect again: %v", err)
	}
	readyClaimAs(r.t, r.sup, r.architect, claim.RoleArchitect, session)
	testwait.Returns(r.t, "the architect's claim to settle after its relaunch", machine.Wait)
}

// TestATaskFinishedNoticeOutlivesTheTeardownItsBoundFreed holds the world the bound leaves behind
// and then runs it. The notice's holder does not answer, the bound frees the close the notice
// held, and the lifecycle lane runs the three teardowns for real: the end of the architect's
// session stops its claim, the linger close closes the tree through the workflow engine, and the
// suspension asks the runtime. The architect has then stopped with its finished tree, which is a
// branch of the delivery that ends a notice on a session that is gone. The task's end must not be
// ended there: the branch runs and says so, the outbox keeps the end queued, and the session that
// next holds the role takes it once.
func TestATaskFinishedNoticeOutlivesTheTeardownItsBoundFreed(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedTeardownRig(t)
	first := rig.clock
	rig.run("while the architect's holder is unresponsive")
	rig.wantKept("at the first attempt")

	rig.clock = first.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound")
	rig.wantFreed("at the bound", taskFinishedUndeliveredAge, first)

	rig.runTeardownLanes()
	rig.wantArchitectStoppedWithTree("after the teardowns ran")
	if closed := linesOf(t, rig.logs, "workflow: linger closed the tree"); len(closed) != 1 {
		t.Fatalf("the teardowns logged %d linger closes, want the tree closed once by the engine:\n%s", len(closed), rig.logs.String())
	}

	attempts, _ := rig.publisher.snapshot()
	rig.clock = rig.noticeNextAt()
	rig.run("at the retry after the teardowns ran")
	if lost := sleepLines(t, rig.logs, taskEndStoppedCause); len(lost) != 1 {
		t.Fatalf("after the teardowns ran the outbox logged %d lines %q for %q, want the stopped architect's branch reached once:\n%s",
			len(lost), taskEndOwedLine, taskEndStoppedCause, rig.logs.String())
	}
	rig.wantEndKept("after the teardowns ran")
	rig.wantAttempts("at the retry after the teardowns ran", attempts)
	if posted := rig.comments(); len(posted) != 1 {
		t.Fatalf("after the teardowns ran the outbox holds the comments %q, want only the one the bound posted", posted)
	}
	if freed := linesOf(t, rig.logs, taskEndFreedLine); len(freed) != 0 {
		t.Fatalf("after the teardowns ran the notice logged %v, want nothing more: its close was freed once, at the bound", freed)
	}
	// While no session holds the role the end waits on its retry schedule. Each retry keeps it
	// and says nothing more; the intervals are logged, as they show how long a waiting end is
	// offered again.
	var waited []string
	for retry := 1; retry <= 12; retry++ {
		next := rig.noticeNextAt()
		waited = append(waited, next.Sub(rig.clock).String())
		rig.clock = next
		rig.run(fmt.Sprintf("at retry %d while no session holds the role", retry))
		if rig.noticeRows() != 1 || len(rig.comments()) != 1 {
			t.Fatalf("at retry %d while no session holds the role the outbox holds %d notice rows and %d comments, want the end kept and nothing more said:\n%s",
				retry, rig.noticeRows(), len(rig.comments()), rig.logs.String())
		}
	}
	retry := rig.noticeNextAt()
	t.Logf("with its architect stopped the notice is retried after %v, then %s", waited, retry.Sub(rig.clock))

	// A respawn of the role resumes its agent session (supervise refuses any other), so the next
	// holder registers as the session that stopped.
	rig.relaunchArchitect("ses-architect")
	rig.publisher.live.Store(true)
	rig.clock = retry
	rig.run("once the next session holds the role")
	_, delivered := rig.publisher.snapshot()
	topic := architectTopic(t, taskFinishedBoundIssue)
	if len(delivered) != 1 || delivered[0].topic != topic || delivered[0].payload.(record.Notice).Kind != record.TaskFinishedNotice {
		t.Fatalf("once the next session holds the role the publisher delivered %+v, want the task-finished notice taken once on %s:\n%s",
			delivered, topic, rig.logs.String())
	}
	if rows := rig.noticeRows(); rows != 0 {
		t.Fatalf("after the delivery the outbox holds %d notice rows, want the delivered one finished", rows)
	}
	if posted := rig.comments(); len(posted) != 1 {
		t.Fatalf("after the delivery the outbox holds %d comments, want only the one the bound posted", len(posted))
	}
	spent, err := store.ReadOnly(context.Background(), rig.pool, "read whether the notice's mark is spent", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return rig.records.Processed(ctx, tx, "dispatch-task-finished", taskFinishedBoundMark)
	})
	if err != nil || !spent {
		t.Fatalf("after the delivery the notice's mark is spent=%t (%v), want it spent all along, so the delivery did not need it", spent, err)
	}
}

// TestATaskFinishedNoticeWhoseArchitectStoppedFreesItsCloseAndStaysQueued holds a task end whose
// architect's session ends before the bound. The retry that finds the architect stopped with its
// finished tree reaches the branch that ends a notice there; the outbox keeps the end queued,
// frees the close once, and says so on the issue and in one line. The teardowns then run, and a
// later retry adds nothing.
func TestATaskFinishedNoticeWhoseArchitectStoppedFreesItsCloseAndStaysQueued(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedTeardownRig(t)
	rig.run("while the architect's holder is unresponsive")
	rig.wantKept("at the first attempt")

	rig.stopArchitect()
	attempts, _ := rig.publisher.snapshot()
	rig.clock = rig.noticeNextAt()
	rig.run("at the retry after the architect stopped")
	if lost := sleepLines(t, rig.logs, taskEndStoppedCause); len(lost) != 1 {
		t.Fatalf("after the architect stopped the outbox logged %d lines %q for %q, want the stopped architect's branch reached once:\n%s",
			len(lost), taskEndOwedLine, taskEndStoppedCause, rig.logs.String())
	}
	rig.wantEndKept("after the architect stopped")
	if !rig.closeIsDue() {
		t.Fatalf("after the architect stopped the teardowns of %s are held, want the close freed:\n%s", taskFinishedBoundIssue, rig.logs.String())
	}
	var freed string
	if err := rig.pool.QueryRow(context.Background(), `select coalesce(payload->'taskFinished'->>'closeFreed', '') from outbox where id = $1`,
		rig.notice).Scan(&freed); err != nil || freed != "true" {
		t.Fatalf("after the architect stopped the notice %d is marked closeFreed=%q (%v), want true", rig.notice, freed, err)
	}
	rig.wantAttempts("at the retry after the architect stopped", attempts)
	posted := rig.comments()
	if len(posted) != 1 || !strings.Contains(posted[0], "Task work of "+taskFinishedBoundIssue+" is done.") ||
		!strings.Contains(posted[0], "no session that holds the role takes it now") ||
		!strings.Contains(posted[0], "The notice itself stays queued") {
		t.Fatalf("after the architect stopped the outbox holds the comments %q, want one naming the task's end and that no holder takes it", posted)
	}
	given := linesOf(t, rig.logs, taskEndFreedLine)
	if len(given) != 1 || given[0]["level"] != "ERROR" || given[0]["task"] != "work" || given[0]["ended"] != "done" {
		t.Fatalf("after the architect stopped the notice logged %v, want one error naming the task and its end", given)
	}
	if lines := linesOf(t, rig.logs, taskFinishedUndeliveredLine); len(lines) != 0 {
		t.Fatalf("after the architect stopped the notice logged %v, want no bound: the bound was not reached", lines)
	}

	rig.runTeardownLanes()
	rig.clock = rig.noticeNextAt()
	rig.run("at the retry after the teardowns ran")
	if rows := rig.noticeRows(); rows != 1 {
		t.Fatalf("after the teardowns ran the outbox holds %d notice rows, want the end still queued:\n%s", rows, rig.logs.String())
	}
	if again := rig.comments(); len(again) != 1 {
		t.Fatalf("after the teardowns ran the outbox holds the comments %q, want only the first: a close is freed once", again)
	}
	if again := linesOf(t, rig.logs, taskEndFreedLine); len(again) != 1 {
		t.Fatalf("after the teardowns ran the notice logged %d lines %q, want the first alone", len(again), taskEndFreedLine)
	}
}

// TestAnUnconfirmedReceiptOfATaskFinishedNoticeKeepsTheCloseItsBoundFreed holds a notice whose
// bound freed its close and whose next publish the holder does not confirm. The daemon queues no
// copy of a notice on an unconfirmed receipt: the row itself is tried again, and it keeps the freed
// close, so the teardowns do not wait a second bound.
func TestAnUnconfirmedReceiptOfATaskFinishedNoticeKeepsTheCloseItsBoundFreed(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	first := rig.clock
	rig.run("while the architect's holder is unresponsive")
	rig.wantKept("at the first attempt")
	rig.clock = first.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound")
	rig.wantFreed("at the bound", taskFinishedUndeliveredAge, first)

	rig.publisher.unconfirmed.Store(true)
	rig.clock = rig.noticeNextAt()
	rig.run("when the holder does not confirm the receipt")
	if rows := rig.noticeRows(); rows != 1 {
		t.Fatalf("after the unconfirmed receipt the outbox holds %d notice rows, want the end still queued:\n%s", rows, rig.logs.String())
	}
	if !rig.closeIsDue() {
		t.Fatalf("after the unconfirmed receipt the teardowns of %s are held again, want them still free", taskFinishedBoundIssue)
	}
	if !rig.noticePayload().TaskFinished.CloseFreed {
		t.Fatalf("after the unconfirmed receipt the notice %d does not carry its freed close", rig.notice)
	}
}

// noticePayload reads the rig's notice as it is queued.
func (r *taskFinishedBoundRig) noticePayload() record.Notice {
	r.t.Helper()
	row, err := store.ReadOnly(context.Background(), r.pool, "read the notice row", func(ctx context.Context, tx pgx.Tx) (record.OutboxRow, error) {
		var row record.OutboxRow
		var payload []byte
		err := tx.QueryRow(ctx, `select id, issue, kind, payload from outbox where id = $1`, r.notice).Scan(&row.ID, &row.Issue, &row.Kind, &payload)
		row.Payload = payload
		return row, err
	})
	if err != nil {
		r.t.Fatalf("read the notice %d: %v", r.notice, err)
	}
	notice, ok := taskFinishedNoticeOf(row)
	if !ok {
		r.t.Fatalf("the notice %d is not a task end: %+v", r.notice, row)
	}
	return notice
}

// TestATaskFinishedNoticeNoSessionTakesFreesTheCloseAtItsBoundAndStaysQueued drives a task-finished
// notice whose architect's holder does not answer to its bound, taskFinishedUndeliveredAge after
// it was queued. Before the bound the close waits, as it should, also after a delivery that fails
// one retry backoff short of the bound. At the bound the outbox tries the delivery once more, and
// only that failure frees the close: its task's end is queued as a comment on the issue and the
// close the notice held is due, while the notice stays queued. The issue is on a real Dispatch, and
// the outbox posts that comment there: the text Dispatch records on the issue says that no delivery
// has succeeded and that the notice stays queued. A later failure posts nothing more, and a holder
// that answers then takes the notice.
func TestATaskFinishedNoticeNoSessionTakesFreesTheCloseAtItsBoundAndStaysQueued(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRigOnDispatch(t)
	bound := rig.clock.Add(taskFinishedUndeliveredAge)

	rig.run("while the architect's holder is unresponsive")
	attempts, delivered := rig.publisher.snapshot()
	if attempts != 1 || len(delivered) != 0 {
		t.Fatalf("inside the bound the notice was published %d times and delivered %+v, want one attempt and no delivery", attempts, delivered)
	}
	if rig.noticeRows() != 1 || rig.closeIsDue() {
		t.Fatalf("inside the bound: %d notice rows with the close due=%t, want the notice kept and the close held", rig.noticeRows(), rig.closeIsDue())
	}
	if freed := linesOf(t, rig.logs, taskFinishedUndeliveredLine); len(freed) != 0 {
		t.Fatalf("inside the bound the notice logged %d freed closes, want none before the bound is spent", len(freed))
	}
	if got := rig.comments(); len(got) != 0 {
		t.Fatalf("inside the bound the outbox holds the comments %q, want none while the notice can still be delivered", got)
	}

	// The second delivery fails one backoff short of the bound, so its retry falls due at the bound.
	short := fault.Backoff(1)
	rig.clock = bound.Add(-short)
	rig.run("one retry backoff before the bound")
	if attempts, _ = rig.publisher.snapshot(); attempts != 2 {
		t.Fatalf("%s before the bound the notice was published %d times in all, want a second attempt", short, attempts)
	}
	if rows := rig.noticeRows(); rows != 1 || rig.closeIsDue() {
		t.Fatalf("%s before the bound of %s: %d notice rows with the close due=%t, want the notice kept and the close held until the bound",
			short, taskFinishedUndeliveredAge, rows, rig.closeIsDue())
	}
	if freed := linesOf(t, rig.logs, taskFinishedUndeliveredLine); len(freed) != 0 {
		t.Fatalf("%s before the bound of %s the notice logged %v, want no freed close before the bound", short, taskFinishedUndeliveredAge, freed)
	}
	if got := rig.comments(); len(got) != 0 {
		t.Fatalf("%s before the bound the outbox holds the comments %q, want none while the notice can still be delivered", short, got)
	}

	rig.clock = bound
	rig.run("at the bound")
	rig.wantAttempts("at the bound", 3)
	if queued := rig.publisher.queuedAtLapses(); !slices.Equal(queued, []int{1, 1, 1}) {
		t.Fatalf("at the failed publishes the outbox held %v rows of the notice, want [1 1 1]: the attempt at the bound is made while the notice is queued",
			queued)
	}
	rig.wantFreed("at the bound", taskFinishedUndeliveredAge, rig.clock.Add(-taskFinishedUndeliveredAge))
	rig.wantDeliveredAfterFree()
}

// TestATaskFinishedNoticeKeepsItsCloseHeldAtItsBoundUntilItsCommentIsQueued drives the bound of a
// task-finished notice while the outbox refuses the comment that says so on the issue: a trigger on
// the outbox fails that comment's insert inside the commit that frees the close
// (freeTaskFinishedClose). The free and its comment are one commit, so the refusal must roll the free
// back with it: the three teardowns the notice holds stay held, the notice stays queued, no comment
// is queued and the row carries no freed close, so a later attempt tries again. Were the free a
// commit of its own, the teardowns would go on while nothing on the issue says why, and the freed
// close would keep every later attempt from saying it. Once the outbox takes the comment again, the
// next failed attempt frees the close and queues the one comment, and a later failure adds none.
func TestATaskFinishedNoticeKeepsItsCloseHeldAtItsBoundUntilItsCommentIsQueued(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	ctx := context.Background()
	first := rig.clock
	rig.run("while the architect's holder is unresponsive")
	rig.wantKept("at the first attempt")

	// The trigger counts each comment of the issue it refuses in a sequence, which the rollback of
	// the refused commit does not undo, so the test reads that the attempt at the bound met it.
	const refusal = "the test refuses the comment on the end of the task"
	for _, statement := range []string{
		`create sequence refused_end_comments`,
		`create function refuse_end_comment() returns trigger language plpgsql as $$
			begin perform nextval('refused_end_comments'); raise exception '` + refusal + `'; end $$`,
		`create trigger refuse_end_comment before insert on outbox for each row
			when (new.issue = '` + taskFinishedBoundIssue + `' and new.kind = '` + string(record.OutboxKindDispatchMessage) + `')
			execute function refuse_end_comment()`,
	} {
		if _, err := rig.pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the outbox refuse the comments of %s: %v", taskFinishedBoundIssue, err)
		}
	}
	allow := func() {
		t.Helper()
		if _, err := rig.pool.Exec(ctx, `drop trigger if exists refuse_end_comment on outbox;
			drop function if exists refuse_end_comment(); drop sequence if exists refused_end_comments`); err != nil {
			t.Fatalf("let the outbox take the comments of %s again: %v", taskFinishedBoundIssue, err)
		}
	}
	t.Cleanup(allow)
	closeFreed := func(stage string) string {
		t.Helper()
		var freed string
		if err := rig.pool.QueryRow(ctx, `select coalesce(payload->'taskFinished'->>'closeFreed', '') from outbox where id = $1`,
			rig.notice).Scan(&freed); err != nil {
			t.Fatalf("%s read whether the notice %d is marked closeFreed: %v", stage, rig.notice, err)
		}
		return freed
	}

	refused := "at the bound, while the outbox refuses the comment"
	rig.clock = first.Add(taskFinishedUndeliveredAge)
	rig.run(refused)
	rig.wantAttempts(refused, 2)
	var count int64
	var called bool
	if err := rig.pool.QueryRow(ctx, `select last_value, is_called from refused_end_comments`).Scan(&count, &called); err != nil {
		t.Fatalf("%s read how many comments the outbox refused: %v", refused, err)
	}
	if !called || count != 1 {
		t.Fatalf("%s the outbox refused comments=%t, %d of them, want the one the bound queues: the attempt at the bound must meet the refusal:\n%s",
			refused, called, count, rig.logs.String())
	}
	if rows, due, posted := rig.noticeRows(), rig.closeIsDue(), rig.comments(); rows != 1 || due || len(posted) != 0 {
		t.Fatalf("%s: %d notice rows, the close due=%t and the comments %q, want the notice queued, the close held and no comment: the free and the comment that says so commit together or not at all:\n%s",
			refused, rows, due, posted, rig.logs.String())
	}
	if left := rig.teardownsLeft(); left != 3 {
		t.Fatalf("%s the outbox holds %d teardown rows, want the three the notice holds, still queued:\n%s", refused, left, rig.outboxRows())
	}
	if freed := closeFreed(refused); freed != "" {
		t.Fatalf("%s the notice %d is marked closeFreed=%q, want it unmarked: the free rolled back", refused, rig.notice, freed)
	}
	if freed := linesOf(t, rig.logs, taskFinishedUndeliveredLine); len(freed) != 0 {
		t.Fatalf("%s the notice logged %v, want no freed close: the free rolled back", refused, freed)
	}
	held := linesOf(t, rig.logs, "outbox task-finished notice keeps its close held: the end of its hold is not recorded")
	if len(held) != 1 || held[0]["level"] != "ERROR" || !strings.Contains(fmt.Sprint(held[0]["free_error"]), refusal) {
		t.Fatalf("%s the notice logged %v, want one error that keeps the close held on the refused comment:\n%s", refused, held, rig.logs.String())
	}

	allow()
	retried := "at the retry once the outbox takes the comment"
	if next := rig.noticeNextAt(); !next.After(rig.clock) {
		t.Fatalf("%s the notice's retry is due at %s, want it after %s: the refused free retries the notice on its backoff", refused, next, rig.clock)
	}
	rig.clock = rig.noticeNextAt()
	rig.run(retried)
	rig.wantAttempts(retried, 3)
	rig.wantFreed(retried, rig.clock.Sub(first), first)
	rig.wantDeliveredAfterFree()
}

// TestATaskFinishedNoticeTakenInsideItsBoundIsDeliveredAndPostsNothing holds the ordinary path: a
// holder that answers before the bound is spent takes the notice, and the bound frees nothing.
func TestATaskFinishedNoticeTakenInsideItsBoundIsDeliveredAndPostsNothing(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)

	rig.run("while the architect's holder is unresponsive")
	if rig.noticeRows() != 1 || rig.closeIsDue() {
		t.Fatalf("inside the bound: %d notice rows with the close due=%t, want the notice kept and the close held", rig.noticeRows(), rig.closeIsDue())
	}

	rig.clock = rig.clock.Add(taskFinishedUndeliveredAge - time.Minute)
	rig.publisher.live.Store(true)
	rig.run("once the architect's session answers again, a minute inside the bound")

	_, delivered := rig.publisher.snapshot()
	topic := architectTopic(t, taskFinishedBoundIssue)
	if len(delivered) != 1 || delivered[0].topic != topic ||
		delivered[0].payload.(record.Notice).Kind != record.TaskFinishedNotice {
		t.Fatalf("inside the bound the publisher delivered %+v, want the task-finished notice taken on %s", delivered, topic)
	}
	if freed := linesOf(t, rig.logs, taskFinishedUndeliveredLine); len(freed) != 0 {
		t.Fatalf("the delivered notice logged %d freed closes, want none: the bound frees only the close of what no session takes", len(freed))
	}
	if got := rig.comments(); len(got) != 0 {
		t.Fatalf("the delivered notice queued the comments %q, want none: the architect was told", got)
	}
	if rows := rig.noticeRows(); rows != 0 {
		t.Fatalf("the delivered notice left %d rows, want the row finished", rows)
	}
	if !rig.closeIsDue() {
		t.Fatalf("after the delivery the linger close of %s is not due, want the teardown going on", taskFinishedBoundIssue)
	}
}

// TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume holds a task-finished notice in a
// project pause, once for a minute and once past the bound, while its architect's holder is
// unresponsive. The pause holds the notice, so the outbox offers it to no one while the pause
// stands and the close it holds waits. The bound counts from the resume, not from when the notice
// was queued: the attempts after the resume keep the close held, also the one a retry backoff
// short of the bound counted from the resume, when the bound counted from the queueing is spent in
// both arms. Only the failed attempt at the bound counted from the resume frees the close, and the
// notice stays queued.
func TestATaskFinishedNoticeAPauseHeldCountsItsBoundFromTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pause time.Duration
	}{
		{"a one-minute pause", time.Minute},
		{"a pause past the bound", taskFinishedUndeliveredAge + time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskFinishedBoundRig(t)
			queued := rig.clock
			pause := rig.pause()
			rig.run("as the pause begins")
			rig.clock = queued.Add(tc.pause)
			rig.run("at the end of the pause")
			rig.wantAttempts("while paused", 0)
			rig.wantKept("while paused")

			rig.resume(pause)
			resumed := rig.clock
			rig.run("at the resume")
			rig.wantAttempts("at the resume", 1)
			rig.wantKept("at the resume")

			rig.clock = resumed.Add(fault.Backoff(0))
			rig.run("one retry backoff after the resume")
			rig.wantAttempts("one retry backoff after the resume", 2)
			rig.wantKept(fmt.Sprintf("%s after the notice was queued, one retry backoff after the resume", rig.clock.Sub(queued)))

			// The third attempt fails one backoff short of the bound counted from the resume, so its
			// retry falls due at that bound. Counted from the queueing, the bound is spent already.
			rig.clock = resumed.Add(taskFinishedUndeliveredAge - fault.Backoff(2))
			rig.run("one retry backoff before the bound counted from the resume")
			rig.wantAttempts("one retry backoff before the bound counted from the resume", 3)
			rig.wantKept(fmt.Sprintf("%s after the notice was queued, one retry backoff before the bound counted from the resume", rig.clock.Sub(queued)))

			rig.clock = resumed.Add(taskFinishedUndeliveredAge)
			rig.run("at the bound counted from the resume")
			rig.wantAttempts("at the bound counted from the resume", 4)
			if queuedAt := rig.publisher.queuedAtLapses(); !slices.Equal(queuedAt, []int{1, 1, 1, 1}) {
				t.Fatalf("at the failed publishes the outbox held %v rows of the notice, want [1 1 1 1]: each attempt is made while the notice is queued", queuedAt)
			}
			rig.wantFreed("at the bound counted from the first attempt, which the resume made", taskFinishedUndeliveredAge, resumed)
		})
	}
}

// TestATaskFinishedNoticeAReleaseHeldCountsItsBoundFromTheFirstAttemptAfterIt holds a
// task-finished notice through a project release that lasts past the bound, while its architect's
// holder is unresponsive. A release holds the notice only after the outbox claims its row
// (releaseHolds in outbox_lanes.go). A held claim offers the notice to no one, so it is no attempt
// and must not start the bound: only the commit that keeps the first publish before it is sent
// writes the first attempt (record's StampFirstAttempt). After the release the first failed attempt
// keeps the close, and so does the retry one backoff after it, where a bound counted from the
// release's first held claim is spent. Only the failed attempt a bound after the first attempt the
// release let run frees the close, and the notice stays queued.
func TestATaskFinishedNoticeAReleaseHeldCountsItsBoundFromTheFirstAttemptAfterIt(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	queued := rig.clock
	release := releasedMark(t)
	rig.runner.release = release
	rig.run("as the release begins")
	rig.clock = queued.Add(taskFinishedUndeliveredAge + time.Minute)
	rig.run("a bound and a minute into the release")
	rig.wantAttempts("while the release holds the notice", 0)
	rig.wantKept("while the release holds the notice")
	var held int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox where id = $1 and attempts = 0 and last_error = $2`,
		rig.notice, record.ReleaseHoldText(rig.notice, errProjectReleased.Error())).Scan(&held); err != nil || held != 1 {
		t.Fatalf("the notice %d is held by the release in %d rows (%v), want the outbox to have claimed it and held it with no attempt", rig.notice, held, err)
	}

	release.unmark()
	released := rig.noticeNextAt()
	rig.clock = released
	rig.run("at the first attempt after the release")
	rig.wantAttempts("at the first attempt after the release", 1)
	rig.wantKept("at the first attempt after the release")

	// This second failure is the discriminating one. Counted from the release's first held claim
	// its age is more than a bound, and the attempt floor no longer keeps it. Counted from the first
	// attempt after the release it is one retry backoff old.
	rig.clock = rig.noticeNextAt()
	rig.run("one retry backoff after the first attempt after the release")
	rig.wantAttempts("one retry backoff after the first attempt after the release", 2)
	rig.wantKept(fmt.Sprintf("%s after the release first held the notice, %s after the first attempt after the release",
		rig.clock.Sub(queued), rig.clock.Sub(released)))

	rig.clock = released.Add(taskFinishedUndeliveredAge - fault.Backoff(2))
	rig.run("one retry backoff before the bound counted from the first attempt after the release")
	rig.wantAttempts("one retry backoff before the bound counted from the first attempt after the release", 3)
	rig.wantKept("one retry backoff before the bound counted from the first attempt after the release")

	rig.clock = released.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound counted from the first attempt after the release")
	rig.wantAttempts("at the bound counted from the first attempt after the release", 4)
	rig.wantFreed("at the bound counted from the first attempt after the release", taskFinishedUndeliveredAge, released)
}

// TestATaskFinishedNoticeFirstTriedPastItsBoundCountsItsBoundFromThatAttempt holds a notice the
// daemon first offers long after it was queued, as after a daemon that was down for that long with
// no pause to mark the gap. None of that time is time in which a holder failed to answer, so none
// of it counts. The first publish stamps the row with that attempt's own time (record's
// StampFirstAttempt), so its failure reads an age of zero and keeps the close held.
// The attempt floor (row.Attempts < 1) holds there too, but the stamp alone keeps the close, so
// this test does not depend on the floor; the case only the floor keeps is
// TestATaskFinishedNoticeWhoseFirstPublishNeverSettledKeepsItsCloseAtTheFirstAttemptThatDoes. A
// later attempt at a moment where the bound counted from the queueing is long spent keeps the
// close held as well. Only a failure a full bound after that first attempt frees the close, with
// the notice still queued.
func TestATaskFinishedNoticeFirstTriedPastItsBoundCountsItsBoundFromThatAttempt(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	queued := rig.clock

	rig.clock = queued.Add(taskFinishedUndeliveredAge + time.Minute)
	first := rig.clock
	rig.run("at the first attempt, a minute past a bound of standing queued")
	rig.wantAttempts("at the first attempt, a minute past a bound of standing queued", 1)
	rig.wantKept("at the first attempt, a minute past a bound of standing queued")

	// This second failure is the discriminating one. Counted from the queueing its age is more than
	// two bounds and the behaviour this change replaces would free the close here. Counted from the
	// first attempt the bound has a retry backoff still to run, so the close stays held and the
	// retry falls due at the bound.
	rig.clock = first.Add(taskFinishedUndeliveredAge - fault.Backoff(1))
	rig.run("one retry backoff before the bound counted from the first attempt")
	rig.wantAttempts("one retry backoff before the bound counted from the first attempt", 2)
	rig.wantKept(fmt.Sprintf("%s after the notice was queued and %s after its first attempt",
		rig.clock.Sub(queued), rig.clock.Sub(first)))

	rig.clock = first.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound counted from the first attempt")
	rig.wantAttempts("at the bound counted from the first attempt", 3)
	if queuedAt := rig.publisher.queuedAtLapses(); !slices.Equal(queuedAt, []int{1, 1, 1}) {
		t.Fatalf("at the failed publishes the outbox held %v rows of the notice, want [1 1 1]: each attempt is made while the notice is queued", queuedAt)
	}
	rig.wantFreed("at the bound counted from the first attempt", taskFinishedUndeliveredAge, first)
}

// TestATaskFinishedNoticeWhoseFirstPublishNeverSettledKeepsItsCloseAtTheFirstAttemptThatDoes holds
// a notice whose first publish stamped its first attempt and whose attempt never settled, as when
// the daemon stops while it sends: the claim writes no first attempt, the commit that keeps the
// first publish before the send does (record's StampFirstAttempt), and the row keeps no attempts and
// keeps the stamp. The outbox makes the attempt that does settle a bound and a minute after that
// stamp. Counted from the stamp the bound is spent, but no holder has yet failed to answer once, so
// the attempt floor (row.Attempts < 1 in freeUndeliveredTaskFinishedClose) keeps the close held: an
// attempt whose row records no earlier one never frees it. Without the floor the stamp alone would
// free the close at that first failure. The failure after it has a recorded attempt before it, and
// it frees the close, counted from the stamp, with the notice still queued.
func TestATaskFinishedNoticeWhoseFirstPublishNeverSettledKeepsItsCloseAtTheFirstAttemptThatDoes(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	stamped := rig.clock
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, claimed, err := rig.records.ClaimRow(ctx, tx, rig.notice, stamped, time.Minute)
		if err != nil {
			return err
		}
		if !claimed || row.FirstAttemptAt != nil || row.Attempts != 0 {
			return fmt.Errorf("claimed=%t first_attempt_at=%v attempts=%d, want the notice claimed, with no first attempt and no attempts: a claim asks no one",
				claimed, row.FirstAttemptAt, row.Attempts)
		}
		return record.StampFirstAttempt(ctx, tx, rig.notice, row.LeaseToken, stamped)
	}); err != nil {
		t.Fatalf("claim the notice, stamp its first publish and leave its attempt unsettled: %v", err)
	}

	settled := "at the first attempt that settles, a bound and a minute after a claim that never did"
	rig.clock = stamped.Add(taskFinishedUndeliveredAge + time.Minute)
	rig.run(settled)
	rig.wantAttempts(settled, 1)
	rig.wantKept(settled)

	rig.clock = rig.noticeNextAt()
	rig.run("at the retry after the first attempt that settled")
	rig.wantAttempts("at the retry after the first attempt that settled", 2)
	rig.wantFreed("at the retry after the first attempt that settled, counted from the claim that never settled",
		rig.clock.Sub(stamped), stamped)
}

// TestATaskFinishedNoticeFromBeforeTheColumnCountsItsBoundFromWhenItWasQueued holds a row that
// predates the first-attempt column: it carries attempts and a kept first publish but no first
// attempt, and its later attempts send the kept publish again without stamping their own time over a
// moment that was earlier. The bound
// then falls back to the row's created_at, the earliest its first attempt could have been. A retry
// backoff after the row was queued, that fallback reads an age of one backoff and keeps the close
// held, where a null read as the zero time would read an age of centuries and free the close at
// once. The row reads the longest age it could honestly have and frees its close at its first
// failure past that, instead of holding the close for good because the column was added after it.
func TestATaskFinishedNoticeFromBeforeTheColumnCountsItsBoundFromWhenItWasQueued(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	queued := rig.clock

	rig.run("at the attempt that stands for the one made before the column existed")
	rig.wantAttempts("at the attempt that stands for the one made before the column existed", 1)
	rig.wantKept("at the attempt that stands for the one made before the column existed")
	rig.forgetFirstAttempt()

	early := "one retry backoff after the row was queued"
	rig.clock = queued.Add(fault.Backoff(0))
	rig.run(early)
	rig.wantAttempts(early, 2)
	rig.wantNoFirstAttemptRecorded("after the claim of a row that already had attempts, " + early + ",")
	rig.wantKept(early)

	rig.clock = queued.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound counted from when the row was queued")
	rig.wantAttempts("at the bound counted from when the row was queued", 3)
	rig.wantNoFirstAttemptRecorded("after the claim of a row that already had attempts")
	rig.wantFreed("at the bound counted from when the row was queued", taskFinishedUndeliveredAge, queued)
}

// TestATaskFinishedNoticeThatWaitsPastItsBoundBeforeItsFirstPublishCountsItsBoundFromThatPublish
// queues an earlier task end to the same architect ahead of the task-finished notice, due a bound
// and two minutes later, as an earlier notice on its retry backoff is. The notice waits behind it
// (waitForEarlierNotice): its attempt claims the row but publishes nothing and asks no one. Once the
// earlier notice is gone, the first publish of the notice fails, as its architect's holder is
// unresponsive. That failure, a bound after the first claim, keeps the close: the row has no first
// attempt until that publish (record's StampFirstAttempt). So does the retry one backoff later,
// which a bound counted from the first claim would free. Only the first failure a bound after the
// first publish frees the close, with the notice still queued.
func TestATaskFinishedNoticeThatWaitsPastItsBoundBeforeItsFirstPublishCountsItsBoundFromThatPublish(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedRig(t, false, func(rig *taskFinishedBoundRig) {
		earlier := mustOutboxRow(t, taskFinishedBoundIssue, record.Notice{
			Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task first of " + taskFinishedBoundIssue + " is done.",
			TaskFinished: &record.NoticeTaskFinished{Task: "first", Generation: 1, Ended: "done", Mark: taskFinishedBoundIssue + "/done/first/run-first"}}, rig.clock)
		earlier.NextAt = rig.clock.Add(taskFinishedUndeliveredAge + 2*time.Minute)
		rig.earlier = rig.queue(earlier)
	})
	queued := rig.clock
	rig.run("at the first claim, behind the earlier notice")
	rig.wantAttempts("at the first claim, behind the earlier notice", 0)
	rig.wantNoFirstAttemptRecorded("after a claim that waited behind the earlier notice")
	rig.wantKept("at the first claim, behind the earlier notice")

	if _, err := rig.pool.Exec(context.Background(), `delete from outbox where id = $1`, rig.earlier); err != nil {
		t.Fatalf("remove the earlier notice %d, as its delivery would: %v", rig.earlier, err)
	}
	rig.clock = rig.noticeNextAt()
	published := rig.clock
	if waited := published.Sub(queued); waited < taskFinishedUndeliveredAge {
		t.Fatalf("the task end waited %s before it could publish, want more than its bound of %s: the case's premise", waited, taskFinishedUndeliveredAge)
	}
	rig.run("at the first publish, a bound after the first claim")
	rig.wantAttempts("at the first publish, a bound after the first claim", 1)
	rig.wantKept("at the first publish, a bound after the first claim")

	// This retry is the discriminating one. Counted from the first claim its age is more than a
	// bound and it has an attempt before it. Counted from the first publish it is one retry backoff old.
	rig.clock = rig.noticeNextAt()
	rig.run("one retry backoff after the first publish")
	rig.wantAttempts("one retry backoff after the first publish", 2)
	rig.wantKept(fmt.Sprintf("%s after the first claim, %s after the first publish", rig.clock.Sub(queued), rig.clock.Sub(published)))

	bound := published.Add(taskFinishedUndeliveredAge)
	for attempts := 3; rig.noticeNextAt().Before(bound); attempts++ {
		rig.clock = rig.noticeNextAt()
		stage := fmt.Sprintf("%s after the first publish", rig.clock.Sub(published))
		rig.run(stage)
		rig.wantAttempts(stage, attempts)
		rig.wantKept(stage)
	}
	rig.clock = rig.noticeNextAt()
	rig.run("at the first retry a bound after the first publish")
	rig.wantFreed("at the first retry a bound after the first publish", rig.clock.Sub(published), published)
}

// TestATaskFinishedNoticeBehindANoticeThatFailsForGoodFreesItsCloseABoundAfterThatNoticesBound
// queues, ahead of the task-finished notice, a notice of the child LEGION-2 to the same architect
// that is stuck for good from a minute before the task end was queued: another runner holds it, and
// its next retry is due two bounds later. It has failed since then, or, in one case, it was queued
// then and never reached its first publish, as an owner-step that waits for a checkout does not. In
// one case a second notice to that architect, never published, sits between them. The task end
// waits behind the stuck notice, keeps its place and asks no one, so its own bound has not started.
// It is tried again when the stuck notice has been undelivered for a bound, not at that notice's
// next retry, and that attempt writes its first attempt with no publish (stampBehindUndelivered). A
// bound later its own bound frees its close, with the task end still queued and never published.
// A task end that waited behind the stuck notice for good would hold its architect's session end,
// its issue's suspension and its linger close with no bound.
func TestATaskFinishedNoticeBehindANoticeThatFailsForGoodFreesItsCloseABoundAfterThatNoticesBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		tried, between bool
	}{
		{name: "a notice that has failed since", tried: true},
		{name: "a notice that has failed since, with an unpublished notice between them", tried: true, between: true},
		{name: "a notice that never reached its first publish"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stuckFrom time.Time
			rig := newTaskFinishedRig(t, false, func(rig *taskFinishedBoundRig) {
				rig.earlier = rig.queue(mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect,
					Reason: "no pull request"}, rig.clock))
				stuckFrom = rig.clock.Add(-time.Minute)
				stuck := `update outbox set created_at = $2, attempts = 0, first_attempt_at = null, next_at = $3,
					lease_token = 'another-runner', lease_until = $4 where id = $1`
				if tc.tried {
					stuck = `update outbox set attempts = 4, first_attempt_at = $2, next_at = $3,
					lease_token = 'another-runner', lease_until = $4 where id = $1`
				}
				if _, err := rig.pool.Exec(context.Background(), stuck,
					rig.earlier, stuckFrom, stuckFrom.Add(2*taskFinishedUndeliveredAge), rig.clock.Add(24*time.Hour)); err != nil {
					t.Fatalf("make the earlier notice %d one that is stuck since %s: %v", rig.earlier, stuckFrom, err)
				}
				if tc.between {
					rig.queue(mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect,
						Reason: "still no pull request"}, rig.clock))
				}
			})
			rig.run("behind the failing notice, a minute into its failures")
			rig.wantAttempts("behind the failing notice, a minute into its failures", 0)
			rig.wantNoFirstAttemptRecorded("after a claim that waited behind the failing notice")
			rig.wantKept("behind the failing notice, a minute into its failures")

			reached := stuckFrom.Add(taskFinishedUndeliveredAge)
			if next := rig.noticeNextAt(); !next.Equal(reached) {
				t.Fatalf("the task end is next tried at %s, want at %s, when the notice ahead of it has been undelivered for its bound", next, reached)
			}
			rig.clock = reached
			rig.run("once the failing notice has been undelivered for its bound")
			rig.wantAttempts("once the failing notice has been undelivered for its bound", 0)
			rig.wantKept("once the failing notice has been undelivered for its bound")
			var stamped *time.Time
			if err := rig.pool.QueryRow(context.Background(), `select first_attempt_at from outbox where id = $1`, rig.notice).Scan(&stamped); err != nil {
				t.Fatalf("read the first attempt of the task end %d: %v", rig.notice, err)
			}
			if stamped == nil || !stamped.Equal(reached) {
				t.Fatalf("the task end records its first attempt as %v, want %s: the wait that found the notice ahead of it a bound undelivered starts its own bound", stamped, reached)
			}

			for rig.noticeNextAt().Before(reached.Add(taskFinishedUndeliveredAge)) {
				rig.clock = rig.noticeNextAt()
				stage := fmt.Sprintf("%s into the task end's own bound", rig.clock.Sub(reached))
				rig.run(stage)
				rig.wantAttempts(stage, 0)
				rig.wantKept(stage)
			}
			rig.clock = rig.noticeNextAt()
			rig.run("a bound after the task end's own bound started")
			rig.wantAttempts("a bound after the task end's own bound started", 0)
			rig.wantFreed("a bound after the task end's own bound started", rig.clock.Sub(reached), reached)
		})
	}
}

// TestATaskFinishedNoticeWhoseArchitectsClaimRecordsASessionItDoesNotHoldFreesItsCloseABoundLater
// gives the architect's claim a session that another claim holds, as a pod stopped by hand and
// launched again under the same name leaves it. The daemon publishes nothing to that claim
// (heldBack), so the task end is refused before its first publish and asks no one, and the wait
// lasts until a person stops one of the claims. The refusal writes the task end's first attempt
// with no publish (stampRefusedTaskEnd), and a bound later the bound frees its close, with the task
// end still queued and never published.
func TestATaskFinishedNoticeWhoseArchitectsClaimRecordsASessionItDoesNotHoldFreesItsCloseABoundLater(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	const shared = "ses_shared"
	refusing, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	claims := refusing.deps.Store.(*outboxClaimStore)
	holder := mustClaimToken(t, "LEGION-3", claim.RoleImplementer)
	if _, err := claims.HoldSessions(t.Context(), "legion", holder, supervise.RecordedHolds(shared, "")); err != nil {
		t.Fatalf("hold %s for %s, the claim that recorded it first: %v", shared, holder, err)
	}
	architectClaimOn(t, refusing, taskFinishedBoundIssue, supervise.StateWorking, shared)
	rig.sup, rig.runner.supervisor = refusing, refusing

	refused := rig.clock
	rig.run("while another claim holds the session the architect's claim records")
	rig.wantAttempts("while another claim holds the session the architect's claim records", 0)
	rig.wantKept("while another claim holds the session the architect's claim records")
	var stamped *time.Time
	if err := rig.pool.QueryRow(context.Background(), `select first_attempt_at from outbox where id = $1`, rig.notice).Scan(&stamped); err != nil {
		t.Fatalf("read the first attempt of the task end %d: %v", rig.notice, err)
	}
	if stamped == nil || !stamped.Equal(refused) {
		t.Fatalf("the task end records its first attempt as %v, want %s: the refusal to publish to its architect's claim starts its bound", stamped, refused)
	}

	for rig.noticeNextAt().Before(refused.Add(taskFinishedUndeliveredAge)) {
		rig.clock = rig.noticeNextAt()
		stage := fmt.Sprintf("%s after the first refusal", rig.clock.Sub(refused))
		rig.run(stage)
		rig.wantAttempts(stage, 0)
		rig.wantKept(stage)
	}
	rig.clock = rig.noticeNextAt()
	rig.run("at the first refusal a bound after the first")
	rig.wantAttempts("at the first refusal a bound after the first", 0)
	rig.wantFreed("at the first refusal a bound after the first", rig.clock.Sub(refused), refused)
}

// TestATaskFinishedNoticeTheListenerCannotReachOutlivesItsBound holds a notice past its bound while
// the listener cannot be reached at all. The hold on the close is finite and the notice is not:
// that failure names no holder, and the bound frees the close for it as for any failure, while the
// notice stays queued. Once the listener answers again the architect's session takes the notice.
func TestATaskFinishedNoticeTheListenerCannotReachOutlivesItsBound(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	queued := rig.clock
	rig.publisher.down.Store(true)

	rig.run("while the listener is down")
	rig.wantAttempts("while the listener is down", 1)
	rig.wantKept("while the listener is down")

	rig.clock = queued.Add(taskFinishedUndeliveredAge + time.Minute)
	rig.run("a minute past the bound, the listener still down")
	rig.wantAttempts("a minute past the bound, the listener still down", 2)
	rig.wantFreed("a minute past the bound, the listener still down", taskFinishedUndeliveredAge+time.Minute, queued)
	if freed := linesOf(t, rig.logs, taskFinishedUndeliveredLine); len(freed) != 1 ||
		!strings.Contains(fmt.Sprint(freed[0]["error"]), "connection refused") {
		t.Fatalf("the bound logged %v, want one line that names the listener's outage as the last error", freed)
	}
	rig.wantDeliveredAfterFree()
}

// TestATaskEndOnDispatchPastItsBoundFreesTheCloseAndStaysQueued runs a plan task to its end on a
// real Dispatch while the architect's holder does not answer. The task (work) passes, which makes
// the root's verified close due, and the daemon queues the work's done notice before the close's
// teardown of the architect, so that teardown waits for the notice. The listener answers each offer
// of the notice as it answers a publish to a role whose holder has stopped answering, so the daemon
// keeps the notice and offers it again. The outbox's clock then moves past the bound of an
// undelivered task-finished notice, taskFinishedUndeliveredAge after its first offer, and the next
// refused offer frees the close. The outbox row stays: not delivered and not deleted, marked as
// holding the close no more, and still queued. The architect's teardown goes on without it, and
// the issue holds the comment that says no delivery has succeeded and the notice stays queued.
func TestATaskEndOnDispatchPastItsBoundFreesTheCloseAndStaysQueued(t *testing.T) {
	t.Parallel()
	var skew atomic.Int64
	outboxNow := func() time.Time { return time.Now().UTC().Add(time.Duration(skew.Load())) }
	r, client := newTypedPlanRig(t, func(r *tasksRig) {
		r.cfg.Linger = time.Hour
		r.tune = func(o *overrides) { o.outboxNow = outboxNow }
	})
	recordOutboxWrites(t, r.st.Pool())
	architect := r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	refused := func() []listenerPublish { return taskFinishedPublishes(t, r.notices.refusedOn(topic)) }
	accepted := func() []listenerPublish { return taskFinishedPublishes(t, r.notices.acceptedOn(topic)) }
	r.notices.lapseHolderOf(topic, noticeSummary(taskFinishedKind, r.key))
	artifact := r.document("plan.md", ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nDo the work.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the authored task plan: %d %s", status, body)
	}
	approveTypedPlan(r)
	worker, start := takePlanTask(r, client, "work", claim.RoleImplementer)

	// A passing document check leaves the root eligible for its verified close, which the work's
	// pass then makes due.
	const control = "Remove document.md so the check cannot find it on the default branch."
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#document when="default_branch" surface="cli" run="git cat-file -e HEAD:document.md" negative_control=%q}
The default branch contains the published document.
:::
`, control))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	document := r.repo.Commit(t, "main", map[string]string{"document.md": "An independent document check\n"}, "publish the checked document")
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
		"check": "document", "verdict": "pass", "commit": document, "observed": "document.md is on the default branch.",
		"negative_control": control,
	}, http.StatusCreated, nil)
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"work.txt": "the work\n"}, "do the work")
	passing := readTypedPlan(t, client, r.key).Revision
	submitTypedPlanReport(t, client, worker, start, report.Facts{Summary: "Did the work.", Commit: head, Body: `{"summary":"Did the work."}`})
	worker.endTurn()
	replayTaskIssueEvent(t, r, client, passing, report.Event)

	var notice int64
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the work's done notice to be queued", func() bool {
		if ids := writtenTaskEndIDs(t, r.st.Pool(), r.key); len(ids) > 0 {
			notice = ids[0]
		}
		return notice != 0
	})
	closePath := "/api/v2/issues/" + r.key + "/close"
	var closeState dispatch.CloseState
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		r.person(http.MethodGet, closePath, nil, http.StatusOK, &closeState)
		return closeState.State == "closed" && closeState.Disposition == "verified"
	}) {
		t.Fatalf("the work's pass did not lead to the root's verified close: %+v", closeState)
	}
	// Inside the bound the teardown waits for the notice, whose offers the listener refuses.
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the architect's teardown to wait for its refused notice", func() bool {
		if state := storedClaimState(t, r.st.Pool(), architect.token); state == supervise.StateQueued {
			t.Fatalf("the architect stopped while its task's notice was undelivered and inside its bound")
		}
		return closeWaitsForTaskFinishedAt(t, r, notice, outboxNow()) && len(refused()) >= 2
	})
	if got, freed, _ := taskEndRowState(t, r.st.Pool(), notice); !got || freed {
		t.Fatalf("inside the bound the notice %d is queued=%t with its close freed=%t, want it queued and holding the close", notice, got, freed)
	}
	if got := accepted(); len(got) != 0 {
		t.Fatalf("the architect's topic accepted %+v while its holder does not answer, want nothing", got)
	}

	// The outbox's clock moves past the bound, counted from the first offer. The next refused offer
	// frees the close and keeps the notice.
	skew.Store(int64(taskFinishedUndeliveredAge + time.Minute))
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "a refused offer past the bound to free the close", func() bool {
		_, freed, _ := taskEndRowState(t, r.st.Pool(), notice)
		return freed
	})
	if closeWaitsForTaskFinishedAt(t, r, notice, outboxNow()) {
		t.Fatalf("past the bound the architect's teardown still waits for the notice %d, want it due without the notice", notice)
	}
	architect.waitState(supervise.StateQueued)
	queued, freed, attempts := taskEndRowState(t, r.st.Pool(), notice)
	if !queued || !freed || attempts < 3 || pendingTaskEnds(t, r.st.Pool(), r.key) != 1 {
		t.Fatalf("after the teardown went on the notice %d is queued=%t, its close freed=%t, after %d offers, with %d task ends pending; "+
			"want the one notice still queued, not deleted, its close freed, after at least three offers", notice, queued, freed, attempts, pendingTaskEnds(t, r.st.Pool(), r.key))
	}
	if got := accepted(); len(got) != 0 || len(refused()) < 3 {
		t.Fatalf("the architect's topic accepted %+v and refused %d offers of the notice, want none accepted and at least three refused", got, len(refused()))
	}
	if ids := writtenTaskEndIDs(t, r.st.Pool(), r.key); !slices.Equal(ids, []int64{notice}) {
		t.Fatalf("the daemon wrote the task-finished rows %v, want the one notice %d", ids, notice)
	}

	// The comment on the issue names the end and says the delivery has not succeeded and the
	// notice stays queued. Its words are spelled out here.
	ended := "Task work of " + r.key + " is done."
	var comments []string
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the comment that names the undelivered end", func() bool {
		comments = nil
		for _, event := range postEvents(t, r.dispatch.base, r.dispatch.token, r.key) {
			if event.Type == "comment.created" && strings.Contains(event.Payload.Body, ended) {
				comments = append(comments, event.Payload.Body)
			}
		}
		return len(comments) > 0
	})
	if len(comments) != 1 || !strings.HasPrefix(comments[0], ended) || !strings.Contains(comments[0], "no delivery has succeeded") ||
		!strings.Contains(comments[0], "The notice stays queued") {
		t.Fatalf("the issue holds the comments %q, want one that names the end, says no delivery has succeeded and says the notice stays queued", comments)
	}
	if queued, freed, _ := taskEndRowState(t, r.st.Pool(), notice); !queued || !freed || len(accepted()) != 0 {
		t.Fatalf("after the comment the notice %d is queued=%t with its close freed=%t and the topic accepted %+v, want it still queued and undelivered",
			notice, queued, freed, accepted())
	}
}

// taskEndRowState reads the outbox row id of a task-finished notice: whether the outbox still holds
// it, whether its close is freed, and how many offers it has had.
func taskEndRowState(t *testing.T, pool *store.Pool, id int64) (queued, freed bool, attempts int) {
	t.Helper()
	err := pool.QueryRow(t.Context(), `select coalesce(payload->'taskFinished'->>'closeFreed', '') = 'true', attempts from outbox where id = $1`,
		id).Scan(&freed, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, 0
	}
	if err != nil {
		t.Fatalf("read the task-finished row %d: %v", id, err)
	}
	return true, freed, attempts
}

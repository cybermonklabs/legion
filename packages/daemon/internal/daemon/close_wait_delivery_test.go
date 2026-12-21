package daemon

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// leftVerifyingLine is the one line a close-wait notice writes when its delivery finds it no
// longer true of its issue and finishes it unpublished, and publishedLine the one line of a
// notice the listener took (noticePublished).
const (
	leftVerifyingLine = "outbox notice finished without publishing: its issue left verifying"
	publishedLine     = "outbox notice published"
)

// namedNotice is a notice the workflow queues, named by the kind and the place that words it.
type namedNotice struct {
	name   string
	notice record.Notice
}

// standingNotice is the close-wait-standing notice the workflow queues on LEGION-2 while it waits
// in verifying, worded as the workflow words it (workflow's tellEachStanding).
var standingNotice = record.Notice{Kind: record.CloseWaitStandingNotice, Role: claim.RoleArchitect,
	Reason: "LEGION-2 still waits in verifying for its close. Each term that holds it:\n- check c-done has no pass\nRead the whole wait in close-wait.md."}

// noResultForms is each form of the close-wait-no-result notice the workflow queues on LEGION-2,
// worded as the workflow words it: at the first usable read after its production check closed
// (workflow's closeNoResultAtRead, through closeWaitNoResult), and at the first read that counts
// where the project's `production_check` is off (workflow's tellAtOnce).
var noResultForms = []namedNotice{
	{name: "close-wait-no-result after its production check closed", notice: record.Notice{Kind: record.CloseWaitNoResultNotice, Role: claim.RoleArchitect,
		Reason: "The production check of LEGION-2 closed as not_run, at generation 1 and merge commit merge-2. These checks have no pass:\n- c-done (no, no_result)\nLEGION-2 stays open in verifying. Read what its close waits for in close-wait.md."}},
	{name: "close-wait-no-result with no role to run its checks", notice: record.Notice{Kind: record.CloseWaitNoResultNotice, Role: claim.RoleArchitect,
		Reason: "No role of this project runs a check after the merge of LEGION-2. These checks have no pass:\n- c-done (no, no_result)\nHave an eligible agent run each check and record its result."}},
}

// checkSettings is each `production_check` the project of the runner's workflow can hold: the
// tester's role, and off (no role).
var checkSettings = []struct {
	name string
	role claim.Role
}{{name: "production_check tester", role: claim.RoleTester}, {name: "production_check off"}}

// closeWaitChild is LEGION-2's record standing in at with status, at its first generation.
func closeWaitChild(at phase.Phase, status string) record.Issue {
	root := "LEGION-1"
	return record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: root, Parent: &root, Title: "Child", Phase: at, Generation: 1, Status: status}
}

// onNextChange is LEGION-2 taken into its first next change: in implementing at generation 2, the
// change open (record.OnNextChange).
func onNextChange() record.Issue {
	child := closeWaitChild(phase.Implementing, "in_progress")
	child.Generation, child.NextChange, child.NextChanges = 2, 2, 1
	return child
}

// backInVerifying is LEGION-2 back in verifying after its first next change: at generation 2,
// with no change open.
func backInVerifying() record.Issue {
	child := closeWaitChild(phase.Verifying, "testing")
	child.Generation, child.NextChanges = 2, 1
	return child
}

// byHand is a move of LEGION-2 written on its record by hand, each record in turn.
func byHand(moves ...record.Issue) func(*closeWaitRig) {
	return func(r *closeWaitRig) {
		r.t.Helper()
		for _, child := range moves {
			putOutboxIssue(r.t, r.pool, r.records, child)
		}
	}
}

// personMoves applies a person's Dispatch move of the child through the runner's workflow, as the
// daemon applies that event (workflow's dispatchIssue, then leave), and answers the record it
// left.
func personMoves(r *closeWaitRig, id, kind, status string) record.Issue {
	r.t.Helper()
	open := readIssue(r.t, r.pool, "LEGION-2")
	applyFact(r.t, r.pool, "dispatch", id, intake.DispatchIssue{Key: "LEGION-2", ResolvedRepo: "acme/widgets",
		Seq: open.LastDispatchSeq + 1, Type: kind, Status: status, Title: open.Title, Parent: "LEGION-1", Rank: "V"}, r.runner.engine)
	moved := readIssue(r.t, r.pool, "LEGION-2")
	r.t.Logf("after the person's %s LEGION-2 stands in %s with status %s at generation %d, next change %d",
		status, moved.Phase, moved.Status, moved.Generation, moved.NextChange)
	return *moved
}

// closedByAPersonOnANextChange takes LEGION-2 into its first next change, written by hand, and
// has a person close it there: Dispatch's issue.closed with status done and no session behind it.
// A person's close ends the change (workflow's personClosedPast), so the record it leaves is done
// with a status the workflow runs in and no change open, and only its phase takes it out of the
// workflow.
func closedByAPersonOnANextChange(r *closeWaitRig) {
	r.t.Helper()
	byHand(onNextChange())(r)
	closed := personMoves(r, "LEGION-2-closed-by-a-person", "issue.closed", "done")
	if closed.Phase != phase.Done || record.OnNextChange(closed) || record.OutOfWorkflow(closed.Status) {
		r.t.Fatalf("after the person's close LEGION-2 stands in %s with status %s and next change %d, want done with a status of the workflow and its change ended",
			closed.Phase, closed.Status, closed.NextChange)
	}
}

// parkedByAPersonOnANextChange takes the child into its first next change, written by hand, and
// has a person park it there: Dispatch's issue.updated with status backlog. No leave ends a
// change, so the record it leaves is done with that change still open, under a lifecycle status
// the workflow runs in: a delivery that read the open change, or the status, rather than the
// phase the record holds would take the parked issue for one still at work.
func parkedByAPersonOnANextChange(r *closeWaitRig) {
	r.t.Helper()
	byHand(onNextChange())(r)
	parked := personMoves(r, "LEGION-2-parked-by-a-person", "issue.updated", "backlog")
	if parked.Phase != phase.Done || !record.OnNextChange(parked) || record.OutOfWorkflow(parked.Status) {
		r.t.Fatalf("after the person's park LEGION-2 stands in %s with status %s at generation %d and next change %d, want done with a status of the workflow and its change still open",
			parked.Phase, parked.Status, parked.Generation, parked.NextChange)
	}
}

// closeWaitRig is tree LEGION-1 as a notice of its child meets it: the root LEGION-1 in
// implementing, its architect's claim idle over a live process, and the child LEGION-2 in
// verifying with no architect of its own, so the child's notices reach the root's architect
// (record.OwningArchitect). The listener has no session on the root architect's topic yet. The
// runner holds a workflow engine (outbox.engine) whose project names checkRole as the role of its
// production check, none for `production_check: off`, and a person's close of the child is
// applied through that engine. Each attempt runs the one row it is given (attempt) at the time of a
// held clock the test moves, whose timers, the lease renewal's ticks among them, run only when the
// test fires them, and the runner writes JSON lines into logged.
type closeWaitRig struct {
	t         *testing.T
	pool      *store.Pool
	records   record.Store
	trees     *store.Store
	architect *supervise.Machine
	publisher *holderPublisher
	runner    *outbox
	logged    testlog.Buffer
	clock     *heldClock
}

func newCloseWaitRig(t *testing.T, checkRole claim.Role) *closeWaitRig {
	t.Helper()
	ctx := context.Background()
	root := "LEGION-1"
	r := &closeWaitRig{t: t, pool: isolatedOutboxPool(t), records: record.NewStore(), publisher: &holderPublisher{}, clock: microClock()}
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	putOutboxIssue(t, r.pool, r.records, closeWaitChild(phase.Verifying, "testing"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, root, claim.RoleArchitect)
	locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: claim.RoleArchitect})
	if err != nil {
		t.Fatalf("mint the architect's locator: %v", err)
	}
	if r.architect, _, err = sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: root, Issue: root,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateIdle, Locator: &locator,
		Session: "ses-architect", SessionFile: t.TempDir() + "/session.jsonl"}, ""); err != nil {
		t.Fatalf("create the root architect's claim: %v", err)
	}
	r.trees = outboxTreeStore(t, r.pool, root)
	r.publisher.setAbsent(architectTopic(t, root))
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, ProductionCheckRole: checkRole}, quietLogger(), workflowtest.Core)
	r.runner = &outbox{log: slog.New(slog.NewJSONHandler(&r.logged, nil)), pool: r.pool, dispatchProject: "LEGION", records: r.records,
		notices: r.publisher, supervisor: sup, trees: r.trees, engine: engine, project: "legion", now: r.clock.Now, clock: r.clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
	return r
}

// enqueue queues notice on issue, due before the rig's clock, and returns its row with its id.
func (r *closeWaitRig) enqueue(issue string, notice record.Notice) record.OutboxRow {
	r.t.Helper()
	row := mustOutboxRow(r.t, issue, notice, r.clock.Now().Add(-time.Minute))
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		row.ID, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("enqueue %s's notice row: %v", issue, err)
	}
	return row
}

// attempt runs row as a lane runs it (runRow) at the rig's clock and returns that moment, then
// moves the clock two minutes on, past the backoff of a row that waited. It runs no other row, so
// a row a person's close queues beside it, such as the child-closed notice whose delivery wakes a
// released architect, publishes nothing and wakes nobody in its place.
func (r *closeWaitRig) attempt(row record.OutboxRow) time.Time {
	r.t.Helper()
	at := r.clock.Now()
	if err := r.runner.runRow(context.Background(), row); err != nil {
		r.t.Fatalf("run outbox row %d at %s: %v", row.ID, at, err)
	}
	r.clock.advance(2 * time.Minute)
	return at
}

// release suspends the root architect's claim as an idle release's role stop leaves it, its
// session kept and its process gone (supervise.SuspendedByReleased), and records the claim's row
// in the store the runner's delivery wake takes its resume against (recordedReleasedClaim says
// why). Only a wake brings it back.
func (r *closeWaitRig) release() {
	r.t.Helper()
	ctx := context.Background()
	if err := r.architect.Handle(ctx, supervise.RequestSuspend{Claim: r.architect.Claim().Token, Reason: "the issue's pod is released",
		By: supervise.SuspendedByReleased}); err != nil {
		r.t.Fatalf("release the root architect's claim: %v", err)
	}
	r.architect.Wait()
	held := r.architect.Claim()
	if !held.Released() {
		r.t.Fatalf("the root architect after the release = %s by %q, want it released", held.State, held.SuspendedBy)
	}
	if err := r.trees.PutClaim(ctx, held); err != nil {
		r.t.Fatalf("record the released architect's claim: %v", err)
	}
}

// stands is whether outbox row id is still queued.
func (r *closeWaitRig) stands(id int64) bool {
	r.t.Helper()
	var queued bool
	if err := r.pool.QueryRow(context.Background(), "select exists(select 1 from outbox where id = $1)", id).Scan(&queued); err != nil {
		r.t.Fatalf("read outbox row %d: %v", id, err)
	}
	return queued
}

// deliveryRead is LEGION-2 as a close-wait notice's delivery reads it in the read that routes the
// notice: the phase and the lifecycle status the daemon's record holds, and the runner's clock at
// that read.
type deliveryRead struct {
	phase  phase.Phase
	status string
	at     time.Time
}

// childRead is LEGION-2 as the record holds it now, which the next attempt's read finds. It fails
// the test unless LEGION-2 stands at at, and at status where status is not empty.
func (r *closeWaitRig) childRead(at phase.Phase, status string) deliveryRead {
	r.t.Helper()
	child := readIssue(r.t, r.pool, "LEGION-2")
	if child.Phase != at || status != "" && child.Status != status {
		r.t.Fatalf("LEGION-2 stands in %s with status %s, want %s with status %q", child.Phase, child.Status, at, status)
	}
	return deliveryRead{phase: child.Phase, status: child.Status}
}

// rowLines is each line of msg the log holds for row id. Lines of other rows are not counted.
func (r *closeWaitRig) rowLines(msg string, id int64) []map[string]any {
	r.t.Helper()
	return slices.DeleteFunc(loggedMessages(r.t, r.logged.String(), msg), func(line map[string]any) bool { return line["row"] != float64(id) })
}

// wantLine fails the test unless the log holds one Info line of msg for row id, of kind and
// issue, that names read's phase and status and, as phase_read_at, read's moment as a time in
// UTC. A nil read wants a line that names none of phase, status and phase_read_at.
func (r *closeWaitRig) wantLine(msg string, id int64, kind record.NoticeKind, issue string, read *deliveryRead) {
	r.t.Helper()
	lines := r.rowLines(msg, id)
	if len(lines) != 1 {
		r.t.Errorf("%q lines of row %d = %v, want one", msg, id, lines)
		return
	}
	line := lines[0]
	if line["level"] != slog.LevelInfo.String() || line["kind"] != string(kind) || line["issue"] != issue {
		r.t.Errorf("the line %v, want an Info line of kind %s and issue %s", line, kind, issue)
	}
	if read == nil {
		for _, key := range []string{"phase", "status", "phase_read_at"} {
			if _, named := line[key]; named {
				r.t.Errorf("the line %v names %s, want it to name none of phase, status and phase_read_at", line, key)
			}
		}
		return
	}
	if line["phase"] != string(read.phase) {
		r.t.Errorf("the line %v, want phase %s", line, read.phase)
	}
	if line["status"] != read.status {
		r.t.Errorf("the line %v, want status %s, the issue's status in the daemon's record", line, read.status)
	}
	text, isText := line["phase_read_at"].(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if _, offset := at.Zone(); !isText || err != nil || !at.Equal(read.at) || offset != 0 {
		r.t.Errorf("the line %v, want phase_read_at %s, the runner's clock at that attempt, in UTC", line, read.at.UTC().Format(time.RFC3339Nano))
	}
}

// dropped fails the test unless the attempt that read read finished row, a notice of kind, with
// nothing published: no publish tried, nothing delivered, the row gone, no published line of it,
// and its one drop line naming read.
func (r *closeWaitRig) dropped(row record.OutboxRow, kind record.NoticeKind, read deliveryRead) {
	r.t.Helper()
	attempts, delivered := r.publisher.snapshot()
	if queued := r.stands(row.ID); attempts != 0 || len(delivered) != 0 || queued {
		r.t.Errorf("with LEGION-2 in %s at status %s: %d publishes tried, delivered %v, row %d still queued: %t; want no publish and the row finished",
			read.phase, read.status, attempts, deliveredKinds(r.t, delivered), row.ID, queued)
	}
	if published := r.rowLines(publishedLine, row.ID); len(published) != 0 {
		r.t.Errorf("published lines of row %d = %v, want none", row.ID, published)
	}
	r.wantLine(leftVerifyingLine, row.ID, kind, row.Issue, &read)
}

// published fails the test unless the last attempt published row's notice once, as it was queued,
// to LEGION-1's architect, with no drop line of it and one published line naming read (nil:
// naming no read), and the row then waits for Envoy's receipt that the architect's session took
// the notice, which ends it.
func (r *closeWaitRig) published(row record.OutboxRow, notice record.Notice, read *deliveryRead) {
	r.t.Helper()
	if drops := r.rowLines(leftVerifyingLine, row.ID); len(drops) != 0 {
		r.t.Errorf("drop lines of row %d = %v, want none", row.ID, drops)
	}
	_, delivered := r.publisher.snapshot()
	if queued := r.stands(row.ID); len(delivered) != 1 || delivered[0].topic != architectTopic(r.t, "LEGION-1") || !queued {
		r.t.Fatalf("delivered %v, row %d still queued: %t; want the notice published once to LEGION-1's architect and its row waiting for Envoy's receipt",
			deliveredKinds(r.t, delivered), row.ID, queued)
	}
	if got := delivered[0].payload.(record.Notice); got.Kind != notice.Kind || got.Reason != notice.Reason {
		r.t.Errorf("delivered %s %q, want %s %q", got.Kind, got.Reason, notice.Kind, notice.Reason)
	}
	r.wantLine(publishedLine, row.ID, notice.Kind, row.Issue, read)
	sessionsTakeDelivered(r.t, r.runner, delivered, r.clock.Now())
	if r.stands(row.ID) {
		r.t.Fatalf("row %d still queued after Envoy's receipt, want it finished", row.ID)
	}
}

// closeWaitCase is one way LEGION-2 stands at the attempt after the one a close-wait notice waited
// at in verifying: the move that takes it there (nil leaves it in verifying), the phase and the
// status its record then holds ("" for whichever status the move left), and whether the delivery
// drops the notice there rather than publish it.
type closeWaitCase struct {
	name    string
	move    func(*closeWaitRig)
	phase   phase.Phase
	status  string
	dropped bool
}

// runCloseWaitCases judges notice in each case on a rig of its own whose workflow's project names
// checkRole. A case that drops the notice runs twice: once with the root architect's session
// holding its role again at the judged attempt, and once with the architect's pod released
// between the attempts, where the drop also wakes nobody. A case that publishes it runs once, the
// session holding its role.
func runCloseWaitCases(t *testing.T, checkRole claim.Role, notice record.Notice, cases []closeWaitCase) {
	t.Helper()
	for _, tc := range cases {
		if !tc.dropped {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.judge(t, checkRole, notice, false)
			})
			continue
		}
		for _, released := range []bool{false, true} {
			name := tc.name + ", its architect held again"
			if released {
				name = tc.name + ", its architect released"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				tc.judge(t, checkRole, notice, released)
			})
		}
	}
}

// judge queues notice on LEGION-2 in verifying, then releases the root architect where released is
// set and has its session hold its role where it is not, moves LEGION-2 as tc says, and judges the
// attempt that raises the notice against LEGION-2 as its record then stands: a publish, or a drop
// that leaves a released architect's pod down, with no resume recorded and the claim still
// released.
//
// Restated for the notice core: before it, the row's first attempt, LEGION-2 still in verifying,
// waited for a session to hold the architect's topic, and the attempt after the move was judged.
// The core publishes the notice at the attempt that raises it, kept by Envoy for the architect's
// next session where no session holds the topic, and withdraws no notice it raised, so the
// delivery judges a close-wait notice at that attempt, the row's first.
func (tc closeWaitCase) judge(t *testing.T, checkRole claim.Role, notice record.Notice, released bool) {
	r := newCloseWaitRig(t, checkRole)
	row := r.enqueue("LEGION-2", notice)
	if released {
		r.release()
	} else {
		r.publisher.setAbsent()
	}
	if tc.move != nil {
		tc.move(r)
	}
	read := r.childRead(tc.phase, tc.status)
	read.at = r.attempt(row)
	if !tc.dropped {
		r.published(row, notice, &read)
		return
	}
	r.dropped(row, notice.Kind, read)
	if !released {
		return
	}
	if resumes := podResumes(t, r.pool, "LEGION-1"); resumes != 0 {
		t.Errorf("recorded resumes of LEGION-1 = %d, want none: the dropped notice wakes nobody", resumes)
	}
	if held := r.architect.Claim(); !held.Released() {
		t.Errorf("the root architect is %s by %q, want it left released", held.State, held.SuspendedBy)
	}
}

// A close-wait-standing notice tells the owning architect what LEGION-2 still waits for in
// verifying, so it is true only while the issue stands there. Its row can stand while the issue
// leaves verifying, closed or taken into a next change, and the attempt that raises it asks of the
// phase the read that routes it finds. Out of verifying, the row finishes with nothing published
// before anything wakes the architect: not to an architect whose session holds its role again,
// and not by a wake of a released architect's pod (wakeForDelivery), which would bring the pod
// back for a notice it never publishes. In verifying, the notice publishes as it always did. Either
// line names the phase and the status that read found and the runner's clock at that read, so the
// log shows what the notice was judged on.
func TestACloseWaitStandingNoticeIsToldOnlyWhileItsIssueVerifies(t *testing.T) {
	t.Parallel()
	runCloseWaitCases(t, claim.RoleTester, standingNotice, []closeWaitCase{
		{name: "to done", move: byHand(closeWaitChild(phase.Done, "done")), phase: phase.Done, status: "done", dropped: true},
		{name: "to a next change", move: byHand(onNextChange()), phase: phase.Implementing, status: "in_progress", dropped: true},
		{name: "in verifying", phase: phase.Verifying, status: "testing"},
	})
}

func TestARaisedCloseWaitNoticeDoesNotWakeAReleasedArchitectAfterVerifying(t *testing.T) {
	t.Parallel()
	r := newCloseWaitRig(t, claim.RoleTester)
	board := &postingDispatch{t: t}
	alerts := &pubsubStandin{}
	r.runner.dispatch, r.runner.alerts = board, alertRouteTo(t, &r.logged, alerts)
	row := r.enqueue("LEGION-2", standingNotice)
	sent := r.attempt(row)
	if raised, err := r.runner.noticeRaised(t.Context(), row.ID); err != nil || !raised || !r.stands(row.ID) {
		t.Fatalf("notice row %d after a failed publish in verifying: raised=%t, queued=%t, error=%v", row.ID, raised, r.stands(row.ID), err)
	}
	if attempts, delivered := r.publisher.snapshot(); attempts != 1 || len(delivered) != 0 {
		t.Fatalf("in verifying: %d attempts, %d delivered; want one failed publish", attempts, len(delivered))
	}

	r.release()
	byHand(onNextChange())(r)
	r.publisher.setAbsent()
	r.attempt(row)
	_, earlyAlerts := alerts.state()
	if !r.stands(row.ID) || len(earlyAlerts) != 0 || board.postsTo(row.Issue) != 0 {
		t.Fatal("the raised notice must reach its deadline, not disappear or write early")
	}

	// A raised plain notice does not get withdrawn. The core asks for issue and alert effects
	// at the original bound when no session took it; the stale producer must still not wake.
	r.clock.advance(sent.Add(noticeBound + time.Millisecond).Sub(r.clock.Now()))
	r.attempt(row)
	if r.stands(row.ID) {
		r.attempt(row)
	}
	if attempts, delivered := r.publisher.snapshot(); attempts != 1 || len(delivered) != 0 {
		t.Errorf("after verifying: %d total attempts, %d delivered; want only the failed pre-move attempt", attempts, len(delivered))
	}
	if resumes := podResumes(t, r.pool, "LEGION-1"); resumes != 0 || !r.architect.Claim().Released() {
		t.Errorf("after verifying: %d resumes, claim %+v; want no resume and an architect still released", resumes, r.architect.Claim())
	}
	_, accepted := alerts.state()
	if r.stands(row.ID) || board.postsTo(row.Issue) != 1 || len(accepted) != 1 {
		t.Errorf("at the original bound: queued=%t, posts=%d, alerts=%d; want the row ended after one issue post and one alert",
			r.stands(row.ID), board.postsTo(row.Issue), len(accepted))
	}
}

// A close-wait-no-result notice tells the owning architect that a check of LEGION-2 has no
// result. That holds for as long as the issue is in the workflow (record.InWorkflow), on an open
// next change too, where the workflow itself can queue the notice (workflow's tellAtOnce through
// judgeOpenChange, with `production_check` off). So the delivery drops it only where the record
// its read finds holds the issue out of the workflow, by its status or by its phase done, and
// reads neither the project's `production_check`, nor whether a next change is open
// (record.OnNextChange), nor the notice's text: each form of the notice, under either setting,
// meets the same six standings alike. A drop finishes the row before anything wakes the
// architect, as close-wait-standing's does, and a published or drop line names the phase and the
// status the read found and the runner's clock at that read. A person's close during a next
// change is applied through the workflow, which ends that change and leaves the issue done with a
// status the workflow runs in, so the phase half of record.InWorkflow alone drops that notice; a
// person's park during a next change leaves that change open, so a delivery that asked whether a
// change is open would publish there; and a status out of the workflow on an issue still in
// verifying, written by hand, proves the status half.
func TestACloseWaitNoResultNoticeIsDroppedOnlyOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	cases := []closeWaitCase{
		{name: "in verifying", phase: phase.Verifying, status: "testing"},
		{name: "on an open next change", move: byHand(onNextChange()), phase: phase.Implementing, status: "in_progress"},
		{name: "done from verifying", move: byHand(closeWaitChild(phase.Done, "done")), phase: phase.Done, status: "done", dropped: true},
		{name: "closed by a person on a next change", move: closedByAPersonOnANextChange, phase: phase.Done, status: "in_progress", dropped: true},
		{name: "parked by a person on a next change", move: parkedByAPersonOnANextChange, phase: phase.Done, status: "in_progress", dropped: true},
		{name: "in backlog while in verifying", move: byHand(closeWaitChild(phase.Verifying, "backlog")), phase: phase.Verifying, status: "backlog", dropped: true},
	}
	for _, form := range noResultForms {
		for _, setting := range checkSettings {
			t.Run(form.name+", "+setting.name, func(t *testing.T) {
				t.Parallel()
				runCloseWaitCases(t, setting.role, form.notice, cases)
			})
		}
	}
}

// The delivery judges a close-wait notice on the read of the attempt that raises it, not on where
// its issue stood when the row was queued. LEGION-2 that left verifying for a next change and came
// back to verifying before that attempt stands in verifying there, so a notice of either kind
// publishes, and its line names what that read found.
func TestACloseWaitNoticeWhoseIssueCameBackToVerifyingIsPublished(t *testing.T) {
	t.Parallel()
	back := []closeWaitCase{{name: "back in verifying after a next change", move: byHand(onNextChange(), backInVerifying()),
		phase: phase.Verifying, status: "testing"}}
	for _, named := range append([]namedNotice{{name: "close-wait-standing", notice: standingNotice}}, noResultForms...) {
		t.Run(named.name, func(t *testing.T) {
			t.Parallel()
			runCloseWaitCases(t, claim.RoleTester, named.notice, back)
		})
	}
}

// A notice of any other kind is published as it is, and its published line names no phase, no
// status and no phase_read_at: the read of the issue is close-wait-standing's and
// close-wait-no-result's alone. The notice is the close-waits the workflow queues on the
// architect's own issue when it sets back that architect's done on a merged child (workflow's
// architectsDoneSetBack), here on the root in implementing.
func TestANoticeOfAnotherKindPublishesWithNoIssueRead(t *testing.T) {
	t.Parallel()
	r := newCloseWaitRig(t, claim.RoleTester)
	r.publisher.setAbsent()
	notice := record.Notice{Kind: "close-waits", Role: claim.RoleArchitect,
		Reason: "The daemon set your done on LEGION-2 back. Its pull request merged, so its checks or a person close it. Read what its close waits for in close-wait.md."}
	row := r.enqueue("LEGION-1", notice)
	r.attempt(row)
	r.published(row, notice, nil)
}

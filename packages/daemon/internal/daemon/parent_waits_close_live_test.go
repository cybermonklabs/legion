//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The second run seeds the child at merging, then drives the real merge and checks close. Only the
// external close read and status write wait, at the holdOutbox and beforeOutboxStatusWrite hooks;
// no admission handler is replaced. outbox_written retains every committed state transition
// and worker effect, even if a lane executes and deletes its row between the proof's reads.
type parentWaitsCloseLive struct {
	*parentWaitsLive
	holdReads atomic.Bool
	// holdDone, while set, leaves the child's done status write unrun in the outbox (holdOutbox),
	// so a daemon can stop with the close committed and its done write not made yet (restart).
	holdDone atomic.Bool
	// holdChangeWrites leaves phase and close writes unrun after a next change starts, while
	// allowing its actual marked todo request to reach Dispatch.
	holdChangeWrites atomic.Bool
	controllerTicks  chan time.Time
	closeBlocked     chan struct{}
	releaseClose     func()
	apply            func(context.Context, string, string, intake.Fact) (intake.Result, error)
	// tune is the boot's seams, and appliers the channel its supervising seam hands each booted
	// daemon's apply on, kept so a restart boots the next daemon on the same seams.
	tune     func(*overrides)
	appliers chan func(context.Context, string, string, intake.Fact) (intake.Result, error)
	ticks    int
	// test is the parent's tester once the parent first tests, and worker the claimant whose task
	// the parent's work is: the implementer or the tester, whichever works the phase the parent
	// stands in (workNextTask).
	test, worker *liveClaimant
}

func TestParentWaitsCloseEchoLive(t *testing.T) {
	// Not parallel: the script gives this test its own broker and daemon log, separate from
	// TestParentWaitsLive, and no other live proof may create or write that broker's stream.
	r := newParentWaitsCloseLive(t)
	r.step("close-setup-the-childs-merge-reaches-verifying-and-the-parent-takes-its-returned-task", r.mergedChildReturnsTheParent)
	r.step("step5-a-committed-child-close-keeps-the-parents-slot-entry-and-task-before-and-after-echo", r.closeKeepsTheParent)
	r.step("step6-a-newer-mirrored-reopen-holds-before-and-after-the-record-applies-it", r.mirroredReopenHolds)
	r.step("step7-a-filed-never-released-child-still-holds-the-parent", r.unreleasedChildHolds)
}

func newParentWaitsCloseLive(t *testing.T) *parentWaitsCloseLive {
	t.Helper()
	p := &parentWaitsLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/parent-waits.sh", parentWaitsBase, "the parent whose child's close is not echoed yet")}
	p.child, p.childPR, p.seq = p.cfg.Project+"-2", p.number+1, 1
	p.serveGitHub(&liveGitHub{sha: parentWaitsHead, also: map[string]any{}})
	p.seed()
	p.seedRootRunStart()
	// The merge advances the stored task and run, not an issue's phase copy.
	ctx := context.Background()
	var mergeRun record.Run
	var childPull *record.PullRequest
	p.board.place(p.child, "retro", p.key, false)
	p.write("the child merging with its merger row, open pull request and slot", func(tx pgx.Tx) error {
		child, err := seedIssueAt(ctx, tx, p.records, record.Issue{
			Key: p.child, Repo: liveRepo, DefaultBranch: parentWaitsBase, GitHubRepo: liveRepo,
			Tree: p.key, Parent: record.ParentOf(p.key), Project: p.cfg.Project, Title: p.child,
			Phase: phase.Merging, Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "V", LastDispatchSeq: 1,
		}, phase.Merging)
		if err != nil {
			return err
		}
		runs, err := p.records.OpenRuns(ctx, tx, []string{child.Key})
		if err != nil {
			return err
		}
		var found bool
		mergeRun, found = recordtest.RunOfRole(runs, child.Key, claim.RoleMerger)
		if !found || mergeRun.Ref.Generation() != child.Generation || mergeRun.Ref.Kind() != record.PlaceMerge {
			return fmt.Errorf("the merging child has no current merger run: %+v", mergeRun)
		}
		if err := p.records.PutPhase(ctx, tx, record.PhaseRow{
			Issue: child.Key, Role: claim.RoleMerger, Claim: mergeRun.Claim, HandoffCommit: parentWaitsChildHead,
			StepTask: mergeRun.Ref.Task().String(), StepPlace: mergeRun.Ref.Position(),
		}); err != nil {
			return err
		}
		if err := p.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: child.Key, Repo: liveRepo, Number: p.childPR,
			Branch: mergeRun.Branch, HeadSHA: parentWaitsChildHead, Base: parentWaitsBase, Failing: []string{},
		}); err != nil {
			return err
		}
		childPull, err = p.records.PullRequestOfRun(ctx, tx, mergeRun.Ref)
		if err != nil {
			return err
		}
		if childPull == nil || childPull.Number != p.childPR || childPull.Task != mergeRun.Ref.Task().String() {
			return fmt.Errorf("the child's merger run names pull request %+v, want its task's pull request #%d", childPull, p.childPR)
		}
		return p.admit(ctx, tx, child.Key)
	})
	p.github.mu.Lock()
	path := fmt.Sprintf("/pulls/%d", childPull.Number)
	p.github.also[path] = map[string]any{
		"number": childPull.Number, "state": "open", "mergeable": true,
		"base": map[string]string{"ref": childPull.Base, "sha": liveBaseSHA},
		"head": map[string]string{"ref": childPull.Branch, "sha": childPull.HeadSHA},
	}
	p.github.also[path+"/reviews"] = []any{}
	p.github.also["/git/ref/heads/"+childPull.Branch] = map[string]any{
		"ref": "refs/heads/" + childPull.Branch, "object": map[string]string{"sha": childPull.HeadSHA},
	}
	p.github.mu.Unlock()
	writePrompt(t, p.cfg, mergeRun.Claim)
	p.note("seeded: %s merging on open pull request #%d at %s under %s; no close result is seeded",
		p.child, p.childPR, parentWaitsChildHead, p.key)
	r := &parentWaitsCloseLive{parentWaitsLive: p, closeBlocked: make(chan struct{}, 1), controllerTicks: make(chan time.Time)}
	r.holdReads.Store(true)
	release := make(chan struct{})
	r.releaseClose = sync.OnceFunc(func() { close(release) })
	r.appliers = make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	recordOutboxWrites(t, r.st.Pool())
	r.tune = func(o *overrides) {
		// No timer races the deliberately withheld echo or the mirror-only reopen.
		o.controllerTicks = r.controllerTicks
		o.holdOutbox = func(row record.OutboxRow) bool {
			if row.Issue != r.child {
				return false
			}
			if row.Kind == record.OutboxKindCloseRead && r.holdReads.Load() {
				return true
			}
			write, ok := statusWriteOf(row)
			if ok && r.holdChangeWrites.Load() && write.Kind != record.NextChangeStatusRow {
				return true
			}
			return ok && r.holdDone.Load() && write.Status == "done"
		}
		o.beforeOutboxStatusWrite = func(row record.OutboxRow) {
			write, ok := statusWriteOf(row)
			if row.Issue != r.child || !ok || write.Status != "done" {
				return
			}
			select {
			case r.closeBlocked <- struct{}{}:
			default:
			}
			<-release
		}
		o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			r.appliers <- apply
		}
	}
	r.boot(r.tune)
	// Run before the daemon's cleanup, including when an assertion fails with the row held.
	t.Cleanup(r.releaseClose)
	r.apply = <-r.appliers
	return r
}

// seedRootRunStart writes the start of the root's run as its own first phase writes it for a run
// of this release (workflow's markRunStarted), an hour before the fixture's moment. seedGatedRoot
// writes none, and without it the first phase of a child beneath the root writes it mid-run,
// which switches the root's completion rules to task attestations under a task with no passed
// head: the tester's next completion is then refused ATTESTATION_INPUT_RUNNING.
func (p *parentWaitsLive) seedRootRunStart() {
	p.t.Helper()
	p.write("the start of the root's run", func(tx pgx.Tx) error {
		return p.records.MarkRunStarted(context.Background(), tx, p.key, 1, p.key, time.Now().Add(-time.Hour).UTC(), true)
	})
}

// parentWaitsWork is the persisted identity of the parent's current work, not just its API phase:
// the phase, the slot, and the entry run and claim of its worker (parentWaitsCloseLive.worker).
// The phase task and the confirmed delivery must both survive without a replacement start.
type parentWaitsWork struct {
	phase         phase.Phase
	status        string
	generation    uint64
	slot          int
	admitted      int64
	entry         int64
	given         int64
	deliveryEntry int64
	confirmed     int64
	entryTask     string
	deliveryID    string
	task          string
	claimState    supervise.ClaimState
}

func (r *parentWaitsCloseLive) parentWork() parentWaitsWork {
	r.t.Helper()
	ctx := context.Background()
	var work parentWaitsWork
	work.slot = -1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("no record of %s", r.key)
		}
		work.phase, work.status, work.generation = issue.Phase, issue.Status, issue.Generation
		runs, err := r.records.EntryRuns(ctx, tx, []string{r.key})
		if err != nil {
			return err
		}
		worker, _ := record.RoleEntryRun(runs, r.key, r.worker.role)
		work.entry, work.entryTask = worker.Entry.Entry, worker.Entry.Task
		slots, err := r.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		for _, slot := range slots {
			if slot.Issue == r.key {
				work.slot, work.admitted = slot.Index, slot.AdmittedAt.UnixMicro()
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("read the parent's persisted work: %v", err)
	}
	worker, found, err := r.st.ReadClaim(ctx, r.worker.token)
	if err != nil || !found {
		r.t.Fatalf("read the parent's persisted %s: found %t, %v", r.worker.role, found, err)
	}
	work.given, work.claimState = worker.GivenEntry, worker.State
	if worker.Pending != nil {
		work.deliveryID, work.task, work.deliveryEntry = worker.Pending.ID, worker.Pending.Task, worker.Pending.Entry
		if !worker.Pending.ConfirmedAt.IsZero() {
			work.confirmed = worker.Pending.ConfirmedAt.UnixMicro()
		}
	}
	return work
}

func (r *parentWaitsCloseLive) childAndMirror(key string) (*record.Issue, record.DispatchIssueRow) {
	r.t.Helper()
	var issue *record.Issue
	var mirror record.DispatchIssueRow
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, key); err != nil {
			return err
		}
		// The read also returns the rows key waits on, so the loop picks key's own row.
		rows, err := r.records.DispatchIssuesOf(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Key == key {
				mirror = row
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("read %s and its mirror: %v", key, err)
	}
	return issue, mirror
}

// tick runs the real mirror, workflow and admission handlers in their ordinary transaction.
// A controller observation can precede the corresponding issue event in production too.
func (r *parentWaitsCloseLive) tick(observed ...intake.IssueStatus) {
	r.t.Helper()
	r.ticks++
	id := fmt.Sprintf("%s-close-echo-tick-%d", r.cfg.Project, r.ticks)
	result, err := r.apply(context.Background(), "controller", id, intake.ControllerTick{Observed: observed})
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the real controller/admission pass %s: %+v, %v", id, result, err)
	}
	r.note("applied real controller/admission pass %s with %d Dispatch observations", id, len(observed))
}

// mergeChildToVerifying is the merging-child setup shared by mergedChildReturnsTheParent and
// closeBeforeTestingEcho. The child's merge is real; only the child at merging is seeded. Its
// implementer first takes the phase task its ready is given (workflow's readyWorkerTask), so no
// earlier prompt is left unread on its connection for a later read to take as another task. A real
// controller observation then puts the merging child, open, under the parent: admission passes
// leave the implementer at work in its slot, and its completion of implementing has the child hold
// the parent's next start, testing, in awaiting_children with no slot. The wait and the return run
// through admission. It returns once the child is verifying, the parent is back in testing with a
// slot and its tester given the entry the return raised, and Dispatch has accepted the daemon's
// testing write of the child. Each caller orders the echo and has the tester take its task.
func (r *parentWaitsCloseLive) mergeChildToVerifying() {
	r.t.Helper()
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.worker = r.imp
	initial := r.imp.takeTask("")
	r.note("the implementer took the task its ready was given, delivery %s (%s)", initial.DeliveryID, firstLine(initial.Message))
	before, mark := r.parentWork(), r.outboxMark()
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "retro", Seq: 1})
	r.parentKeeps(before, mark, "the open merging child stopped its parent's implementer in the middle of its phase")
	r.nextStartHeld(r.child, "the merging child holds its parent's next start")
	r.imp.endTurn()
	r.publishChildPullRequest("closed")
	r.waitForState("the merged child verifying and the parent back in testing, its tester given the return's entry", func(state api.State) bool {
		root := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Verifying && root.Phase == phase.Testing && root.Slot != nil &&
			root.PhaseEntry > 0 && root.PhaseEntry == root.GivenEntry
	})
	testwait.Eventually(r.t, "the child's testing write to reach Dispatch", func() bool { return r.board.wrote(r.child, "testing") })
}

// mergedChildReturnsTheParent applies the testing echo before the close, then has the parent's
// tester take the task the return started (workNextTask).
func (r *parentWaitsCloseLive) mergedChildReturnsTheParent() {
	r.mergeChildToVerifying()
	r.publishIssue(r.child, "testing", r.key, true)
	testwait.Eventually(r.t, "the testing echo to reach the child's record and mirror", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "testing" && child.LastDispatchSeq == r.seq && mirror.Status == "testing" && mirror.Seq == r.seq
	})
	r.workNextTask()
	r.quoted("the child observed verifying and the parent's tester working its returned task")
}

func (r *parentWaitsCloseLive) closeKeepsTheParent() {
	before := r.parentWork()
	if before.phase != phase.Testing || before.slot < 0 || before.entry == 0 || before.given != before.entry ||
		before.entryTask == "" || before.deliveryID == "" || before.task == "" || before.confirmed == 0 ||
		before.deliveryEntry != before.entry || before.claimState != supervise.StateWorking {
		r.t.Fatalf("the close interval has no working parent task to preserve: %+v", before)
	}
	mark := r.outboxMark()
	r.holdReads.Store(false)
	testwait.Receive(r.t, "the committed close's done write to reach its outbox barrier", r.closeBlocked)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "done" || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "testing" || mirror.Status != "testing" || mirror.Seq != child.LastDispatchSeq {
		r.t.Fatalf("at the close barrier: child %+v, mirror %+v; want a committed checks close with its testing mirror unchanged", child, mirror)
	}
	r.note("committed close before echo: %s phase %s, status %s, DispatchStatus %s, applied sequence %d; mirror %s at %d",
		r.child, child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	r.undisturbed(before, mark, "testing", mirror.Seq)
	r.releaseClose()
	testwait.Eventually(r.t, "the child's committed done write to reach Dispatch", func() bool { return r.board.wrote(r.child, "done") })
	// Dispatch accepted done, but the mirror still cannot change until its envelope is released.
	r.undisturbed(before, mark, "testing", mirror.Seq)
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(r.t, "the close echo to reach the record and mirror", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq && mirror.Status == "done" && mirror.Seq == r.seq
	})
	r.undisturbed(before, mark, "done", r.seq)
	r.quoted("after the close echo, with the same parent task")
	r.note("preserved throughout the close and echo: %+v; no parent phase/slot/wait transition, replacement start or awaiting-children effect was queued", before)
	// The keep checks above read the parent's phase alone, which an admission pass never moves for
	// a running parent; only the parent's worker's completion reads the child. So the tester
	// completes its round here, and the next start must run now that the child is closed: a child a
	// mutation left falsely open would hold it in awaiting_children instead. The implementer then
	// takes the implementing start, so step 6 finds the parent working its slot.
	r.nextStartRuns("the parent's next start, implementing, running after the close echo")
	r.worker.endTurn()
	r.workNextTask()
}

func (r *parentWaitsCloseLive) undisturbed(before parentWaitsWork, mark int64, status string, seq int64) {
	r.t.Helper()
	for range 3 {
		r.tick()
		if got := r.parentWork(); got != before {
			r.t.Fatalf("the committed child close changed the parent's persisted work: got %+v, want %+v", got, before)
		}
		child, mirror := r.childAndMirror(r.child)
		if child == nil || child.Status != "done" || mirror.Status != status || mirror.Seq != seq {
			r.t.Fatalf("during the close interval: child %+v, mirror %+v; want done recorded and mirror %s at %d", child, mirror, status, seq)
		}
		state := r.d.state()
		if !slices.Contains(state.Admission.Active, r.key) || slices.Contains(state.Admission.Waiting, r.key) || len(blockedBy(state, r.key)) != 0 {
			r.t.Fatalf("the close changed the parent's admission: %+v", state.Admission)
		}
		r.noParentEffects(mark)
	}
}

// Read the complete committed history, not just rows still pending or two API samples.
func (r *parentWaitsCloseLive) noParentEffects(mark int64) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select id, kind, payload from outbox_written
		where id > $1 and (issue = $2 or payload->>'issue' = $2) order by id`, mark, r.key)
	if err != nil {
		r.t.Fatalf("read the parent's durable effects: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind record.OutboxKind
		var payload json.RawMessage
		if err := rows.Scan(&id, &kind, &payload); err != nil {
			r.t.Fatalf("read a durable parent effect: %v", err)
		}
		forbidden := false
		switch kind {
		case record.OutboxKindSupervise:
			var request record.SuperviseRequest
			if err := json.Unmarshal(payload, &request); err != nil {
				r.t.Fatal(err)
			}
			forbidden = request.Op == "issue_close" || request.Op == "tree_close" ||
				request.Op == "suspend" || request.Op == "step_stop" || request.Op == "start" && request.Role == r.worker.role
		case record.OutboxKindNotice:
			var notice record.Notice
			if err := json.Unmarshal(payload, &notice); err != nil {
				r.t.Fatal(err)
			}
			forbidden = notice.Kind == workflow.AwaitingChildrenNoticeKind
		case record.OutboxKindStateChange:
			var change record.StateChange
			if err := json.Unmarshal(payload, &change); err != nil {
				r.t.Fatal(err)
			}
			for _, field := range change.Changes {
				if field.Field == record.StateFieldPhase || field.Field == record.StateFieldSlot || field.Field == record.StateFieldWaitingOn {
					forbidden = true
				}
			}
		}
		if forbidden {
			r.t.Fatalf("the close interval queued parent transition or worker effect %d: %s %s", id, kind, payload)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read durable parent effects: %v", err)
	}
}

func (r *parentWaitsCloseLive) heldOn(key, what string) {
	r.t.Helper()
	state := r.waitForState(what, func(state api.State) bool {
		root := state.Issues[r.key]
		return root.Phase == phase.AwaitingChildren && root.Slot == nil && slices.Equal(blockedBy(state, r.key), []string{key})
	})
	if slices.Contains(state.Admission.Active, r.key) || slices.Contains(state.Admission.Waiting, r.key) {
		r.t.Fatalf("the parent held on %s still has an admission place: %+v", key, state.Admission)
	}
}

// outboxMark is the newest row of the durable outbox history now, which a check of the parent's
// effects reads after (noParentEffects).
func (r *parentWaitsCloseLive) outboxMark() int64 {
	r.t.Helper()
	var mark int64
	if err := r.st.Pool().QueryRow(context.Background(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		r.t.Fatalf("mark the durable outbox history: %v", err)
	}
	return mark
}

// finishPhase has the parent's worker complete the phase it works, at the root's head, from the
// turn of its task and naming a handoff record of its own: the implementer completes implementing,
// and the tester fails its round, which takes the parent back to implementing. Either completion
// raises the parent's next start, which an open Dispatch child holds and a closed one does not, so
// a step reads the child's judgement there: admission passes leave a parent's phase under way
// alone, whatever its children. The route applies the completion before it answers. finishPhase
// answers the phase of the start the completion raised.
func (r *parentWaitsCloseLive) finishPhase() phase.Phase {
	r.t.Helper()
	worker, word, summary, verdict, next := r.worker, "implement", "implemented the parent's own part", "", phase.Testing
	if worker.role == claim.RoleTester {
		word, summary, verdict, next = "test", "a criterion of the parent's own part fails", "fail", phase.Implementing
	}
	handoff := worker.handoff(word)
	if status, failure := worker.complete(summary, parentWaitsHead, verdict, handoff); status != http.StatusOK {
		r.t.Fatalf("the %s's completion of its phase at %s naming its own %s record %s = %d %s %s, want 200",
			worker.role, parentWaitsHead, word, handoff, status, failure.Code, failure.Error)
	}
	r.note("drove the %s's POST /legion/v1/handoff/complete at %s naming its own %s record %s, verdict %q: 200",
		worker.role, parentWaitsHead, word, handoff, verdict)
	return next
}

// nextStartHeld has the parent's worker complete its phase (finishPhase) and requires the open
// child key to hold the parent's next start: the parent waits in awaiting_children on key alone
// (heldOn).
func (r *parentWaitsCloseLive) nextStartHeld(key, what string) {
	r.t.Helper()
	r.finishPhase()
	r.heldOn(key, what)
}

// nextStartRuns has the parent's worker complete its phase (finishPhase) and requires no child to
// hold the parent's next start: the parent stands in the next phase in its slot, out of
// admission.blocked, with that phase's worker given the entry the start raised.
func (r *parentWaitsCloseLive) nextStartRuns(what string) {
	r.t.Helper()
	next := r.finishPhase()
	r.waitForState(what, func(state api.State) bool {
		root := state.Issues[r.key]
		return root.Phase == next && root.Slot != nil && blockedBy(state, r.key) == nil &&
			root.PhaseEntry > 0 && root.PhaseEntry == root.GivenEntry
	})
}

// workNextTask makes the worker of the phase the parent stands in the parent's worker, registering
// the tester the first time the parent tests, and has it take the task of that phase's start. The
// task is judged by the store, not by its words: the prompt the turn took must be the confirmed
// delivery of the phase's current entry, in the parent's slot. It answers the parent's work then
// and the durable outbox mark the next checks read after.
func (r *parentWaitsCloseLive) workNextTask() (parentWaitsWork, int64) {
	r.t.Helper()
	at := r.issue(r.key).Phase
	switch at {
	case phase.Implementing:
		r.worker = r.imp
	case phase.Testing:
		if r.test == nil {
			r.test = r.claimant(claim.RoleTester, "ses_tester")
		}
		r.worker = r.test
	default:
		r.t.Fatalf("%s stands in %s, want implementing or testing for its worker to take a task", r.key, at)
	}
	prompt := r.worker.takeTask("")
	work := r.parentWork()
	if work.phase != at || work.slot < 0 || work.entry == 0 || work.deliveryID != prompt.DeliveryID || work.deliveryEntry != work.entry ||
		work.confirmed == 0 || work.claimState != supervise.StateWorking {
		r.t.Fatalf("the %s took delivery %s in %s, want the confirmed delivery of the phase's current entry in the parent's slot; the store holds %+v",
			r.worker.role, prompt.DeliveryID, at, work)
	}
	r.note("the %s took and works delivery %s, the confirmed task of %s's entry %d in %s (%s)",
		r.worker.role, prompt.DeliveryID, r.key, work.entry, at, firstLine(prompt.Message))
	return work, r.outboxMark()
}

// mirroredReopenHolds puts a person's reopen of the closed child in the mirror, through a real
// controller observation, before its issue event reaches the child's record. Admission passes
// leave the parent's worker at work, and its completion then has the reopen hold the parent's next
// start before the event; once the event applies, further passes keep the parent waiting.
func (r *parentWaitsCloseLive) mirroredReopenHolds() {
	before, mark := r.parentWork(), r.outboxMark()
	reopen := r.seq + 1
	r.board.place(r.child, "todo", r.key, false)
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "todo", Seq: reopen})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "done" ||
		!child.Behind(mirror.Seq) || mirror.Status != "todo" || mirror.Seq != reopen {
		r.t.Fatalf("the mirror-before-record control did not establish its ordering: child %+v, mirror %+v", child, mirror)
	}
	r.note("newer reopen in mirror before record: %s todo at %d, record still done at %d", r.child, mirror.Seq, child.LastDispatchSeq)
	r.parentKeeps(before, mark, "the newer mirrored reopen stopped the parent's worker in the middle of its phase")
	r.nextStartHeld(r.child, "the newer mirrored reopen holds the parent before its issue event")
	if work := r.parentWork(); work.phase != phase.AwaitingChildren || work.slot != -1 {
		r.t.Fatalf("the newer mirrored reopen did not hold the parent's persisted work before its issue event: %+v", work)
	}
	r.worker.endTurn()
	// publishIssue advances r.seq to reopen: this envelope is the observation the tick saw.
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(r.t, "the same reopen to reach the child record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	for range 3 {
		r.tick()
		r.heldOn(r.child, "the applied reopen still holds the parent")
	}
}

func (r *parentWaitsCloseLive) unreleasedChildHolds() {
	filed := r.cfg.Project + "-3"
	r.board.place(filed, "backlog", r.key, false)
	r.board.place(r.child, "done", r.key, false)
	closed := r.seq + 1
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "done", Seq: closed},
		intake.IssueStatus{Key: filed, Project: r.cfg.Project, Parent: r.key, Status: "backlog", Seq: 1})
	r.heldOn(filed, "the never-released child alone holds the parent")
	// Apply the other child's close too, without ever releasing the filed child. publishIssue
	// advances r.seq to closed, the sequence the tick observed.
	r.publishIssue(r.child, "done", r.key, false)
	testwait.Eventually(r.t, "the reopened child to finish while the filed child waits", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.Phase == phase.Done && child.Status == "done" && child.LastDispatchSeq == r.seq
	})
	for range 3 {
		r.tick()
		r.heldOn(filed, "the filed child still holds after the other child's close")
		child, mirror := r.childAndMirror(filed)
		if child != nil || mirror.Status != "backlog" || mirror.Seq != 1 || outboxWrites(r.t, r.st.Pool(), filed, record.OutboxKindSupervise) != 0 {
			r.t.Fatalf("the never-released control changed: record %+v, mirror %+v; want no record or worker start", child, mirror)
		}
	}
}

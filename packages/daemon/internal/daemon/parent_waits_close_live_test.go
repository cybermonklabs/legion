//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
}

//nolint:paralleltest // the script gives this test its own broker and daemon log, separate from TestParentWaitsLive, and no other live proof may create or write that broker's stream.
func TestParentWaitsCloseEchoLive(t *testing.T) {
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
	p.write("a saved default-task wait on the merging child", func(tx pgx.Tx) error {
		if err := p.records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: p.child, Project: p.cfg.Project, Seq: 1,
			Status: record.Carry("retro"), Parent: record.Carry(p.key)}); err != nil {
			return err
		}
		return seedSavedParentWait(ctx, tx, p.records, p.key, p.child, phase.Implementing)
	})
	p.github.mu.Lock()
	path := fmt.Sprintf("/pulls/%d", childPull.Number)
	p.github.also[path] = map[string]any{
		"number": childPull.Number, "state": "open", "mergeable": true,
		"base": map[string]string{"ref": childPull.Base, "sha": liveBaseSHA},
		"head": map[string]string{"ref": childPull.Branch, "sha": childPull.HeadSHA},
	}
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

// parentWaitsWork is the persisted identity of the parent's current work, not just its API phase.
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
		worker, _ := record.RoleEntryRun(runs, r.key, claim.RoleImplementer)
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
	worker, found, err := r.st.ReadClaim(ctx, r.imp.token)
	if err != nil || !found {
		r.t.Fatalf("read the parent's persisted implementer: found %t, %v", found, err)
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

// mergeChildToVerifying drives the actual merge while the parent's saved wait is in force.
// The callers order the testing echo and acknowledge the returned task.
func (r *parentWaitsCloseLive) mergeChildToVerifying() {
	r.t.Helper()
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "retro", Seq: 1})
	r.heldOn(r.child, "the merging child keeps the saved wait in force")
	r.publishChildPullRequest("closed")
	r.waitForState("the merged child verifying and the parent working again", func(state api.State) bool {
		root := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Verifying && root.Phase == phase.Implementing && root.Slot != nil &&
			root.PhaseEntry > 0 && root.PhaseEntry == root.GivenEntry
	})
	// Keep the real closing read behind its barrier while the first counted read authorizes testing.
	child, _ := r.childAndMirror(r.child)
	result, err := r.apply(r.t.Context(), "test", "first-counted-child-read", intake.CloseChecksRead{
		Issue: r.child, Generation: child.Generation, ReadAt: time.Now().UTC(),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{
			Issue: r.child, VerificationArtifactID: "verification", Checks: []dispatch.CheckBlock{{
				BlockID: "c-child", ArtifactID: "verification", When: dispatch.CheckAfterMerge,
				ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: child.Merge.Base, MergeCommit: child.Merge.SHA}},
				PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
			}},
		}},
	})
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the first counted child read: %+v, %v", result, err)
	}
	testwait.Eventually(r.t, "the child's testing write to reach Dispatch", func() bool { return r.board.wrote(r.child, "testing") })
}

// mergedChildReturnsTheParent applies the testing echo before the close. The return's task is
// judged by the store, not by its words: the prompt the turn took must be the confirmed delivery
// of the entry the return raised. C is in verifying, not done, so that task names no child as
// merged (workflow's mergedChildren).
func (r *parentWaitsCloseLive) mergedChildReturnsTheParent() {
	r.mergeChildToVerifying()
	r.publishIssue(r.child, "testing", r.key, true)
	testwait.Eventually(r.t, "the testing echo to reach the child's record and mirror", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "testing" && child.LastDispatchSeq == r.seq && mirror.Status == "testing" && mirror.Seq == r.seq
	})
	returned := r.imp.takeTask("")
	if work := r.parentWork(); work.deliveryID != returned.DeliveryID || work.deliveryEntry != work.entry || work.confirmed == 0 {
		r.t.Fatalf("the implementer took delivery %s after the return, want the confirmed delivery of the phase's current entry; the store holds %+v",
			returned.DeliveryID, work)
	}
	r.note("the implementer took and works delivery %s, the confirmed task of the entry the return raised (%s)",
		returned.DeliveryID, firstLine(returned.Message))
	r.quoted("the child observed verifying and the parent working its returned task")
}

func (r *parentWaitsCloseLive) closeKeepsTheParent() {
	before := r.parentWork()
	if before.phase != phase.Implementing || before.slot < 0 || before.entry == 0 || before.given != before.entry ||
		before.entryTask == "" || before.deliveryID == "" || before.task == "" || before.confirmed == 0 ||
		before.deliveryEntry != before.entry || before.claimState != supervise.StateWorking {
		r.t.Fatalf("the close interval has no working parent task to preserve: %+v", before)
	}
	var mark int64
	if err := r.st.Pool().QueryRow(context.Background(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		r.t.Fatalf("mark the durable outbox history: %v", err)
	}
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
	r.note("preserved throughout the close and echo: %+v; no parent phase/slot/wait transition, replacement start, retirement or awaiting-children effect was queued", before)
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
		r.wantOpenChildren()
		r.noParentEffects(mark)
	}
}

// wantOpenChildren checks the inputs the next task boundary would see. A running parent no
// longer changes phase on a stale mirror reading, so its phase alone cannot catch a false reopen.
func (r *parentWaitsCloseLive) wantOpenChildren(want ...string) {
	r.t.Helper()
	ctx := r.t.Context()
	engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project}, quietLogger(), workflowtest.Core)
	var keys []string
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		open, err := engine.ChildrenOpen(ctx, tx, *issue)
		for _, child := range open {
			keys = append(keys, child.Key)
		}
		return err
	}); err != nil {
		r.t.Fatalf("read the open children of %s: %v", r.key, err)
	}
	if !slices.Equal(keys, want) {
		r.t.Fatalf("%s's next boundary sees open children %v, want %v", r.key, keys, want)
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
		var forbidden bool
		switch kind {
		case record.OutboxKindSupervise:
			var request record.SuperviseRequest
			if err := json.Unmarshal(payload, &request); err != nil {
				r.t.Fatal(err)
			}
			forbidden = request.Op == "issue_close" || request.Op == "tree_close" ||
				request.Op == "suspend" || request.Op == "step_stop" || request.Op == "start" && request.Role == claim.RoleImplementer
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
	if r.d.state().Issues[r.key].Phase == phase.Implementing {
		r.completeImplementation()
	}
	state := r.waitForState(what, func(state api.State) bool {
		root := state.Issues[r.key]
		return root.Phase == phase.AwaitingChildren && root.Slot == nil && slices.Equal(blockedBy(state, r.key), []string{key})
	})
	if slices.Contains(state.Admission.Active, r.key) || slices.Contains(state.Admission.Waiting, r.key) {
		r.t.Fatalf("the parent held on %s still has an admission place: %+v", key, state.Admission)
	}
}

func (r *parentWaitsCloseLive) mirroredReopenHolds() {
	reopen := r.seq + 1
	r.board.place(r.child, "todo", r.key, false)
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "todo", Seq: reopen})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "done" ||
		!child.Behind(mirror.Seq) || mirror.Status != "todo" || mirror.Seq != reopen {
		r.t.Fatalf("the mirror-before-record control did not establish its ordering: child %+v, mirror %+v", child, mirror)
	}
	r.note("newer reopen in mirror before record: %s todo at %d, record still done at %d", r.child, mirror.Seq, child.LastDispatchSeq)
	r.heldOn(r.child, "the newer mirrored reopen holds the parent before its issue event")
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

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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type parentWaitsCloseLive struct {
	*parentWaitsLive
	holdReads       atomic.Bool
	holdDone        atomic.Bool
	controllerTicks chan time.Time
	closeBlocked    chan struct{}
	releaseClose    func()
	apply           func(context.Context, string, string, intake.Fact) (intake.Result, error)
	tune            func(*overrides)
	appliers        chan func(context.Context, string, string, intake.Fact) (intake.Result, error)
	ticks           int
}

func newParentWaitsCloseLive(t *testing.T) *parentWaitsCloseLive {
	t.Helper()
	p := &parentWaitsLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/parent-waits.sh", parentWaitsBase, "the parent whose child's close is not echoed yet")}
	p.child, p.childPR, p.seq = p.cfg.Project+"-2", p.number+1, 1
	p.serveGitHub(&liveGitHub{sha: parentWaitsHead, also: map[string]any{}})
	p.seed()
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
		o.controllerTicks = r.controllerTicks
		o.holdOutbox = func(row record.OutboxRow) bool {
			if row.Issue != r.child {
				return false
			}
			write, ok := statusWriteOf(row)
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
	t.Cleanup(r.releaseClose)
	r.apply = <-r.appliers
	return r
}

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

<<<<<<< HEAD
||||||| merged common ancestors
func (r *parentWaitsCloseLive) mergeChildToVerifying() {
	r.t.Helper()
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	initial := r.imp.takeTask("")
	r.note("the implementer took the task its ready was given, delivery %s (%s)", initial.DeliveryID, firstLine(initial.Message))
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "retro", Seq: 1})
	r.heldOn(r.child, "the merging child holds its parent's implementing phase")
	r.imp.endTurn()
	r.publishChildPullRequest("closed")
	r.waitForState("the merged child verifying and the parent working again", func(state api.State) bool {
		root := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Verifying && root.Phase == phase.Implementing && root.Slot != nil &&
			root.PhaseEntry > 0 && root.PhaseEntry == root.GivenEntry
	})
	testwait.Eventually(r.t, "the child's testing write to reach Dispatch", func() bool { return r.board.wrote(r.child, "testing") })
}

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

=======
func (r *parentWaitsCloseLive) mergeChildToVerifying() {
	r.t.Helper()
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	initial := r.imp.takeTask("")
	r.note("the implementer took the task its ready was given, delivery %s (%s)", initial.DeliveryID, firstLine(initial.Message))
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "retro", Seq: 1})
	r.heldOn(r.child, "the merging child holds its parent's implementing phase")
	r.imp.endTurn()
	r.publishChildPullRequest("closed")
	r.waitForState("the merged child verifying and the parent working again", func(state api.State) bool {
		root := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Verifying && root.Phase == phase.Implementing && root.Slot != nil &&
			root.PhaseEntry > 0 && root.PhaseEntry == root.GivenEntry
	})
}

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

>>>>>>> d4c493a1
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
	if child == nil || child.Phase != phase.Done || child.Status == record.DoneStatus || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "testing" || mirror.Status != "testing" || mirror.Seq != child.LastDispatchSeq {
		r.t.Fatalf("at the close barrier: child %+v, mirror %+v; want a checks close committed with its status kept until Dispatch closes it, and its testing mirror unchanged",
			child, mirror)
	}
	r.note("committed close before echo: %s phase %s, status %s, DispatchStatus %s, applied sequence %d; mirror %s at %d",
		r.child, child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	r.undisturbed(before, mark, "testing", mirror.Seq)
	r.releaseClose()
	testwait.Eventually(r.t, "the child's committed close to reach Dispatch", func() bool { return r.board.askedClose(r.child) })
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
		if child == nil || child.Phase != phase.Done || mirror.Status != status || mirror.Seq != seq {
			r.t.Fatalf("during the close interval: child %+v, mirror %+v; want done recorded and mirror %s at %d", child, mirror, status, seq)
		}
		state := r.d.state()
		if !slices.Contains(state.Admission.Active, r.key) || slices.Contains(state.Admission.Waiting, r.key) || len(blockedBy(state, r.key)) != 0 {
			r.t.Fatalf("the close changed the parent's admission: %+v", state.Admission)
		}
		r.noParentEffects(mark)
	}
}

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
		forbidden := kind == record.OutboxKindPhaseEnded
		switch kind {
		case record.OutboxKindSupervise:
			var request record.SuperviseRequest
			if err := json.Unmarshal(payload, &request); err != nil {
				r.t.Fatal(err)
			}
			forbidden = request.Op == "retire_task" || request.Op == "issue_close" || request.Op == "tree_close" ||
				request.Op == "end_session" || request.Op == "step_stop" || request.Op == "start" && request.Role == claim.RoleImplementer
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

func (r *parentWaitsCloseLive) mirroredReopenHolds() {
	reopen := r.seq + 1
	r.board.place(r.child, "todo", r.key, false)
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "todo", Seq: reopen})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "done" ||
		!child.Behind(mirror.Seq) || mirror.Status != "todo" || mirror.Seq != reopen {
		r.t.Fatalf("the mirror-before-record control did not establish its ordering: child %+v, mirror %+v", child, mirror)
	}
	if work := r.parentWork(); work.phase != phase.AwaitingChildren || work.slot != -1 {
		r.t.Fatalf("the newer mirrored reopen did not hold the parent's persisted work before its issue event: %+v", work)
	}
	r.note("newer reopen in mirror before record: %s todo at %d, record still done at %d", r.child, mirror.Seq, child.LastDispatchSeq)
	r.heldOn(r.child, "the newer mirrored reopen holds the parent before its issue event")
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

func statusWriteOf(row record.OutboxRow) (record.StatusWrite, bool) {
	if row.Kind != record.OutboxKindDispatchStatus {
		return record.StatusWrite{}, false
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return record.StatusWrite{}, false
	}
	write, ok := payload.(record.StatusWrite)
	return write, ok
}

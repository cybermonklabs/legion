package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	parkOrderRoot       = "LEGION-208"
	parkOrderChild      = "LEGION-209"
	parkOrderLookID     = "LASTLOOK2ABCDEFGHIJKLMNOPQ"
	parkOrderController = "0196f1d2-3c4b-7a8e-9f00-000000000209"
)

func TestAParkedCheckerResumesItsLastLookAcrossRestarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		order     []string
		resumes   bool
		stoppedBy string
	}{
		{order: []string{"park", "resume"}, resumes: true},
		{order: []string{"park", "person's in_progress"}},
		{order: []string{"park", "result", "resume"}, resumes: true},
		{order: []string{"park", "resume", "result"}, resumes: true},
		{order: []string{"result", "park", "resume"}, resumes: true},
		{order: []string{"park", "result", "person's todo"}, resumes: true},
		{order: []string{"park", "result", "person's in_progress"}},
		{order: []string{"park", "person's done"}, resumes: true, stoppedBy: parkOrderChild},
	} {
		t.Run(fmt.Sprint(tc.order), func(t *testing.T) {
			t.Parallel()
			r := newParkOrderRig(t)
			if got := r.launches(); got != 1 {
				t.Fatalf("launches of the checker of %s on its last look = %d, want 1", parkOrderChild, got)
			}
			parked, resumed, startsAtPark, heldResult := false, false, 0, int64(0)
			for _, step := range tc.order {
				r.restart()
				switch step {
				case "park":
					r.moves("backlog")
					r.drain()
					r.lastLookEnds()
					if got := readIssue(t, r.pool, parkOrderChild).StoppedBy; got != parkOrderChild {
						t.Fatalf("the controller's backlog of %s left it stopped by %q, want its stop recorded by itself", parkOrderChild, got)
					}
					parked, startsAtPark = true, r.startRows()
				case "result":
					held := parked && !resumed
					if before := readProductionCheck(t, r.pool, r.records, parkOrderChild); held && (!before.Open() || !before.Last || before.LookOpen) {
						t.Fatalf("the check of %s while parked = %+v, want it open with its last look ended: the premise of a result its resume owes a look", parkOrderChild, before)
					}
					seq := r.seq()
					r.fact(r.lateResult(seq))
					r.drain()
					if got := readProductionCheck(t, r.pool, r.records, parkOrderChild); held && (got.RelookSeq != seq || got.LastWakeKind != "result" || got.LookOpen) {
						t.Fatalf("the check of %s after Dispatch's result at seq %d while parked = %+v, want the result held for the look its resume starts", parkOrderChild, seq, got)
					}
					if held {
						heldResult = seq
					}
					r.readFailedResult()
					r.drain()
				case "resume":
					r.moves("todo")
					r.drain()
					resumed = true
				case "person's todo", "person's in_progress", "person's done":
					r.personMoves(strings.TrimPrefix(step, "person's "))
					r.drain()
					resumed = tc.resumes
				}
				if parked && !resumed && r.startRows() != startsAtPark {
					t.Fatalf("queued checker starts changed after %s while the stop was held", step)
				}
				if got := r.launches(); parked && !resumed && got != 1 {
					t.Fatalf("launches of the checker of %s after %s, while parked = %d, want 1: a parked issue starts no checker", parkOrderChild, step, got)
				}
				if got := r.launches(); got > 2 {
					t.Fatalf("launches of the checker of %s after %s = %d, want at most 2: one live checker at a time", parkOrderChild, step, got)
				}
			}
			r.restart()
			r.drain()
			check := readProductionCheck(t, r.pool, r.records, parkOrderChild)
			issue := readIssue(t, r.pool, parkOrderChild)
			stoppedBy := issue.StoppedBy
			if !tc.resumes {
				if got := r.launches(); got != 1 || !r.runsNothing() || stoppedBy != parkOrderChild || check.Looks != 2 || r.startRows() != startsAtPark ||
					heldResult != 0 && (check.RelookSeq != heldResult || check.LastWakeKind != "result") {
					t.Fatalf("after %v and a restart between each two: launches = %d, the checker runs nothing = %t, stopped by %q, the check = %+v, start rows %d (at the park %d); "+
						"want the controller's stop held: one launch, nothing running, the stop and the check's looks kept, no start granted, and a result held while parked kept as the next look's cause",
						tc.order, got, r.runsNothing(), stoppedBy, check, r.startRows(), startsAtPark)
				}
				return
			}
			if got := r.launches(); got != 2 || !check.Open() || !check.LookOpen || r.runsNothing() || stoppedBy != tc.stoppedBy ||
				heldResult != 0 && (check.RelookSeq != heldResult || check.LastWakeKind != "result") {
				t.Fatalf("after %v and a restart between each two: launches = %d, check = %+v, the checker runs nothing = %t, stop source = %q. Want two launches, an open look, a running checker, stop source %q, and a result held while parked as the cause if one arrived",
					tc.order, got, check, r.runsNothing(), stoppedBy, tc.stoppedBy)
			}
			if tc.stoppedBy != "" && (issue.Phase != phase.Done || issue.Status != "done" || !check.Last || check.Looks != 3) {
				t.Fatalf("the controller's stopped issue after close and restart is at %s/%s with check %+v. Want the issue closed and the check on its third and final look",
					issue.Phase, issue.Status, check)
			}
			if pending := r.pendingLook(); pending == nil || pending.CheckLook.Look != check.Looks || pending.LookID != check.LookID {
				t.Fatalf("after %v and a restart between each two: the checker of %s holds look %+v, want look %d with look ID %s, the look its check is on",
					tc.order, parkOrderChild, pending, check.Looks, check.LookID)
			}
		})
	}
}

type parkOrderRig struct {
	t       *testing.T
	pool    *store.Pool
	st      *store.Store
	records record.Store
	rt      *fake.Runtime
	sup     *supervisor
	runner  *outbox
	engine  *workflow.Engine
	token   claim.Token
	facts   int
	moved   int64
}

func newParkOrderRig(t *testing.T) *parkOrderRig {
	t.Helper()
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	parent := parkOrderRoot
	root := record.Issue{Key: parkOrderRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: parkOrderRoot,
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	child := record.Issue{Key: parkOrderChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: parkOrderRoot,
		Parent: &parent, Title: parkOrderChild, Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "V", LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, child)
	r := &parkOrderRig{t: t, pool: pool, st: outboxTreeStore(t, pool, root.Key), records: records, rt: fake.NewRuntime(),
		token: mustClaimToken(t, child.Key, claim.RoleImplementer), moved: 1}
	r.boot()

	check := openCheck(child, "merge-209")
	check.Generation, check.OpenedGeneration = child.Generation, child.Generation
	check.BoundAt = time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	check.Looks, check.Last, check.LookID, check.LookIDLook = 2, true, parkOrderLookID, 2
	check.LastWakeKind, check.LastWakeDetail = "bound", "the bound of the check"
	putProductionCheck(t, pool, records, check)
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child.Key, VerificationArtifactID: "verification-209", Checks: []dispatch.CheckBlock{{
		BlockID: "c-after", ArtifactID: "verification-209", When: dispatch.CheckAfterMerge,
		PassStands: dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}}}}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: child.Key, Repo: check.Repo, Number: check.Number,
			Branch: claim.IssueBranch(child.Key), Base: "main", HeadSHA: check.MergeSHA, MergeSHA: check.MergeSHA, MergedAt: check.OpenedAt,
			MergedAsOwn: true, Generation: int64(child.Generation), Failing: []string{}}); err != nil {
			return err
		}
		_, err := records.PutCheckRead(ctx, tx, record.CheckRead{Issue: child.Key, Generation: child.Generation, ReadAt: time.Now().UTC().Truncate(time.Microsecond),
			Answer: encoded, RecordedAt: time.Now().UTC()})
		return err
	}); err != nil {
		t.Fatalf("store the merged pull request and the read of %s's checks: %v", child.Key, err)
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "start", Tree: child.Tree, Role: check.Role, Generation: child.Generation,
		CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.LookID, Task: "Production check of " + child.Key + ". Look 2."}, time.Now()))
	r.drain()
	machine, found := r.sup.Machine(r.token)
	if !found {
		t.Fatalf("the look start of %s stored no claim", child.Key)
	}
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: r.token, Generation: machine.Claim().Generation, Session: "ses-checker", SessionFile: "/tmp/checker.jsonl"}); err != nil {
		t.Fatalf("register the checker of %s: %v", child.Key, err)
	}
	return r
}

func (r *parkOrderRig) boot() {
	r.t.Helper()
	ctx := context.Background()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Runtime = r.rt
	sup.deps.Timeouts.Boot = time.Hour
	sup.deps.LookHolds = (&workflowRuntime{pool: r.pool, records: r.records}).lookHolds
	onTheClaimsStore(sup, r.st, false)
	claims, err := snapshotClaims(ctx, r.st, "legion")
	if err != nil {
		r.t.Fatalf("read the claims the daemon restores: %v", err)
	}
	if _, err := sup.restore(ctx, claims); err != nil {
		r.t.Fatalf("restore the claims: %v", err)
	}
	r.sup = sup
	r.engine = workflow.New(r.records, workflow.Config{Project: "legion", Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleImplementer},
		quietLogger(), workflowtest.Core)
	r.runner = &outbox{pool: r.pool, records: r.records, project: "legion", dispatchProject: "LEGION", supervisor: sup, trees: r.st, tokens: outboxTokens{},
		stateDir: r.t.TempDir(), handlers: []intake.Handler{r.engine}, log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}}}
}

func (r *parkOrderRig) restart() {
	r.t.Helper()
	r.sup.stop()
	r.boot()
}

func (r *parkOrderRig) drain() {
	r.t.Helper()
	for range 6 {
		if err := r.runner.RunOnce(context.Background()); err != nil {
			r.t.Fatalf("run the due outbox rows: %v", err)
		}
		r.sup.wait()
	}
}

func (r *parkOrderRig) seq() int64 {
	r.moved++
	return r.moved
}

func (r *parkOrderRig) fact(fact intake.Fact) {
	r.t.Helper()
	r.facts++
	if _, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", fmt.Sprintf("park-order-%d", r.facts), fact, applyFunc(r.custodyResume), r.engine); err != nil {
		r.t.Fatalf("apply %T: %v", fact, err)
	}
}

func (r *parkOrderRig) custodyResume(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	move, ok := fact.(intake.DispatchIssue)
	if !ok || move.Status != "todo" {
		return intake.Result{}, nil
	}
	issue, err := r.records.Issue(ctx, tx, move.Key)
	if err != nil || issue == nil || issue.StoppedBy == "" || !workflow.TodoMoveClearsStop(*issue, move) || !issue.TodoClearsHold(move.Seq) {
		return intake.Result{}, err
	}
	_, err = r.records.ResumeStopped(ctx, tx, move.Key)
	return intake.Result{}, err
}

func (r *parkOrderRig) lateResult(seq int64) intake.Fact {
	r.t.Helper()
	event, err := json.Marshal(map[string]any{"id": seq, "issue_key": parkOrderChild, "seq": seq, "notify": true, "type": "result.recorded",
		"created_at": time.Now().UTC(), "actor": map[string]string{"kind": "user", "id": "a-checker"},
		"payload": map[string]string{"result_id": "result-late", "check_block_id": "c-after", "verdict": "fail", "check_issue": parkOrderChild, "issue": parkOrderChild}})
	if err != nil {
		r.t.Fatal(err)
	}
	fact, unread, err := intake.DecodeDispatchEvent("LEGION", parkOrderChild, event)
	result, ok := fact.(intake.DispatchResultChanged)
	if err != nil || len(unread) != 0 || !ok || result.Seq != seq || result.Verdict != "fail" || !result.RecordsOwnCheck() {
		r.t.Fatalf("Dispatch's result.recorded of %s at seq %d decodes to %+v (unread %v, error %v), want the fail of check c-after recorded on its own check",
			parkOrderChild, seq, fact, unread, err)
	}
	return result
}

func (r *parkOrderRig) moves(status string) {
	r.t.Helper()
	seq := r.seq()
	event, err := json.Marshal(map[string]any{"id": seq, "issue_key": parkOrderChild, "project": "LEGION", "seq": seq, "type": "issue.updated", "notify": true,
		"created_at": time.Now().UTC(), "actor": map[string]string{"kind": "session", "id": parkOrderController},
		"payload": map[string]any{"key": parkOrderChild, "status": status, "title": parkOrderChild, "rank": "V", "labels": []string{"legion"},
			"parent": parkOrderRoot, "resolved_repo": "acme/widgets", "changed": []string{"status"}, "last_seq": seq,
			"blocked_by": []string{}, "claim": nil, "status_role": "controller"}})
	if err != nil {
		r.t.Fatal(err)
	}
	fact, unread, err := intake.DecodeDispatchEvent("LEGION", parkOrderChild, event)
	move, ok := fact.(intake.DispatchIssue)
	if err != nil || len(unread) != 0 || !ok || move.Status != status || !move.StatusChanged || !move.ControllerMove() {
		r.t.Fatalf("the controller's %s of %s at seq %d decodes to %+v (unread %v, error %v), want the controller's own status move",
			status, parkOrderChild, seq, fact, unread, err)
	}
	r.fact(move)
}

func (r *parkOrderRig) personMoves(status string) {
	r.t.Helper()
	seq, kind := r.seq(), "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	r.fact(intake.DispatchIssue{Key: parkOrderChild, Seq: seq, Type: kind, Status: status, Title: parkOrderChild, Parent: parkOrderRoot, Rank: "V",
		PersonActor: "a-person", StatusChanged: true, StatusMoveSeq: seq})
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, parkOrderChild)
		if err != nil || issue == nil || issue.Outdates(record.EventSeq, seq) {
			return err
		}
		issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = status, status, seq
		return r.engine.WriteIssue(ctx, tx, *issue)
	}); err != nil {
		r.t.Fatalf("record a person's %s of %s as admission does: %v", status, parkOrderChild, err)
	}
}

func (r *parkOrderRig) readFailedResult() {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, parkOrderChild)
	check := readProductionCheck(r.t, r.pool, r.records, parkOrderChild)
	snapshot := deliveredSnapshot(issue.Key, func(s *dispatch.WorkflowSnapshot) {
		s.Revision, s.Status, s.Labeled = r.seq(), issue.DispatchStatus, false
		s.Parent = &dispatch.WorkflowTaskReference{Issue: parkOrderRoot}
		s.PullRequests[0].Repository, s.PullRequests[0].Number, s.PullRequests[0].Merge = check.Repo, check.Number, check.MergeSHA
		s.Checks[0].Repository, s.Checks[0].Head = check.Repo, check.MergeSHA
		s.Checks[0].Checks[0] = dispatch.WorkflowCheck{ID: "c-after", State: "no", Cursor: s.Revision}
	})
	snapshot.Checks[0].Checks[0].State = "yes"
	if !closesDelivered(snapshot) {
		r.t.Fatal("the same snapshot with a passing check does not qualify for a close request")
	}
	snapshot.Checks[0].Checks[0].State = "no"
	work := &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine}
	if err := work.closeDelivered(r.t.Context(), snapshot); err != nil {
		r.t.Fatalf("apply the failed check in Dispatch's snapshot: %v", err)
	}
	if rows := statusRowsOf(r.t, r.pool, issue.Key); rows != 0 {
		r.t.Fatalf("status rows after Dispatch's failed check = %d, want none", rows)
	}
}

func (r *parkOrderRig) lastLookEnds() {
	r.t.Helper()
	check := readProductionCheck(r.t, r.pool, r.records, parkOrderChild)
	r.fact(intake.CheckLookEnded{Issue: parkOrderChild, Look: check.Looks, Cause: "the checker's last look ended without a report", OpenedAt: check.OpenedAt})
	r.drain()
}

func (r *parkOrderRig) launches() int {
	r.t.Helper()
	ofIssue, ofChecker := 0, 0
	for _, method := range []string{"Spawn", "Resume"} {
		for _, call := range r.rt.CallsOf(method) {
			if call.Spec.Issue == parkOrderChild {
				ofIssue++
			}
			if call.Spec.Claim == r.token {
				ofChecker++
			}
		}
	}
	if ofIssue != ofChecker {
		r.t.Fatalf("launches for %s = %d, of its checker's claim %s = %d: a launch under another claim is a second live checker", parkOrderChild, ofIssue, r.token, ofChecker)
	}
	return ofIssue
}

func (r *parkOrderRig) runsNothing() bool {
	machine, found := r.sup.Machine(r.token)
	return !found || machine.Claim().RunsNothing()
}

func (r *parkOrderRig) pendingLook() *supervise.Delivery {
	machine, found := r.sup.Machine(r.token)
	if !found {
		return nil
	}
	return machine.Claim().Pending
}

func (r *parkOrderRig) startRows() int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		parkOrderChild).Scan(&rows); err != nil {
		r.t.Fatalf("count the start rows of %s: %v", parkOrderChild, err)
	}
	return rows
}

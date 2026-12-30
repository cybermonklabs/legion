package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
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
	parkOrderRoot   = "LEGION-208"
	parkOrderChild  = "LEGION-209"
	parkOrderLookID = "LASTLOOK2ABCDEFGHIJKLMNOPQ"
)

func TestAParkedCheckerResumesItsLastLookAcrossRestarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		order   []string
		resumes bool
	}{
		{order: []string{"park", "resume"}, resumes: true},
		{order: []string{"park", "person's in_progress"}},
		{order: []string{"park", "result", "resume"}, resumes: true},
		{order: []string{"park", "resume", "result"}, resumes: true},
		{order: []string{"result", "park", "resume"}, resumes: true},
		{order: []string{"park", "result", "person's todo"}, resumes: true},
		{order: []string{"park", "result", "person's in_progress"}},
		{order: []string{"park", "person's done"}},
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
					r.reportLastLookPending()
					r.drain()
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
			stoppedBy := readIssue(t, r.pool, parkOrderChild).StoppedBy
			if !tc.resumes {
				if got := r.launches(); got != 1 || !r.runsNothing() || stoppedBy != parkOrderChild || check.Looks != 2 || r.startRows() != startsAtPark ||
					heldResult != 0 && (check.RelookSeq != heldResult || check.LastWakeKind != "result") {
					t.Fatalf("after %v and a restart between each two: launches = %d, the checker runs nothing = %t, stopped by %q, the check = %+v, start rows %d (at the park %d); "+
						"want the controller's stop held: one launch, nothing running, the stop and the check's looks kept, no start granted, and a result held while parked kept as the next look's cause",
						tc.order, got, r.runsNothing(), stoppedBy, check, r.startRows(), startsAtPark)
				}
				return
			}
			if got := r.launches(); got != 2 || !check.Open() || !check.LookOpen || r.runsNothing() || stoppedBy != "" ||
				heldResult != 0 && (check.RelookSeq != heldResult || check.LastWakeKind != "result") {
				t.Fatalf("after %v and a restart between each two: launches = %d, the check = %+v, the checker runs nothing = %t, stopped by %q; want 2 launches, the checker on an open look and the stop cleared, a result held while parked the cause of that look: an issue that waits with nothing left to wake it waits for ever",
					tc.order, got, check, r.runsNothing(), stoppedBy)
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
	board   *nativeStopBoard
	queue   *taskIssueQueue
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
		board: &nativeStopBoard{events: make(map[int64]json.RawMessage)},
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
	if err := machine.Handle(ctx, supervise.RequestRegister{Claim: r.token, Generation: machine.Claim().Generation,
		Session: "ses-checker", SessionFile: "/tmp/checker.jsonl", CapabilityHash: []byte("checker-capability")}); err != nil {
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
	r.queue = nativeStopQueue(r.t, r.pool, r.records, r.board, r.engine)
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
	if _, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", fmt.Sprintf("park-order-%d", r.facts), fact, r.engine); err != nil {
		r.t.Fatalf("apply %T: %v", fact, err)
	}
}

func (r *parkOrderRig) lateResult(seq int64) intake.Fact {
	r.t.Helper()
	eventID := 1000 + seq
	event, err := json.Marshal(map[string]any{"id": eventID, "issue_key": parkOrderChild, "seq": seq, "notify": true, "type": "result.recorded",
		"created_at": time.Now().UTC(), "actor": map[string]string{"kind": "user", "id": "a-checker"},
		"payload": map[string]string{"result_id": "result-late", "check_block_id": "c-after", "verdict": "fail", "check_issue": parkOrderChild, "issue": parkOrderChild}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.board.events[eventID] = event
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
	r.move(status, dispatch.Actor{Kind: "session", ID: "ses-controller"}, string(claim.RoleController))
}

func (r *parkOrderRig) personMoves(status string) {
	r.t.Helper()
	r.move(status, dispatch.Actor{Kind: "user", ID: "a-person"}, "")
}

func (r *parkOrderRig) move(status string, actor dispatch.Actor, role string) {
	r.t.Helper()
	seq := r.seq()
	hint := nativeLifecycleHint(parkOrderChild, seq)
	if status == record.DoneStatus {
		hint.Kind = "issue.closed"
	}
	fields := map[string]any{
		"key": parkOrderChild, "title": parkOrderChild, "parent": parkOrderRoot, "rank": "V", "labels": []string{},
		"status": status, "changed": []string{"status"}, "resolved_repo": "acme/widgets",
	}
	if role != "" {
		fields["status_role"] = role
	}
	r.board.events[hint.Event] = issueEvent(parkOrderChild, seq, hint.Kind, actor, fields)
	if status == "backlog" || status == "todo" {
		snapshot := dispatch.WorkflowSnapshot{Issue: parkOrderChild, Project: "LEGION", Open: true, Status: status, Revision: seq,
			Parent: &dispatch.WorkflowTaskReference{Issue: parkOrderRoot, TaskKey: "default/child"}}
		if _, err := r.queue.applyLifecycle(r.t.Context(), snapshot, hint); err != nil {
			r.t.Fatalf("apply %s's move to %s through the issue worker: %v", parkOrderChild, status, err)
		}
		return
	}
	_, fact, err := intake.ReadTaskIssueLifecycle(r.t.Context(), r.board.IssueEvent, hint)
	if err != nil {
		r.t.Fatalf("read %s's move to %s: %v", parkOrderChild, status, err)
	}
	r.fact(fact)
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
		s.Revision, s.Status, s.Labeled = r.moved, issue.DispatchStatus, false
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

func (r *parkOrderRig) reportLastLookPending() {
	r.t.Helper()
	check := readProductionCheck(r.t, r.pool, r.records, parkOrderChild)
	if !check.Open() || !check.Last || !check.LookOpen {
		r.t.Fatalf("the check at the controller's park = %+v, want the last look still open for its pending report", check)
	}
	machine, found := r.sup.Machine(r.token)
	if !found {
		r.t.Fatalf("no checker claim for %s before the queued release runs", parkOrderChild)
	}
	grants := credential.New(nil)
	grant, err := grants.Mint(machine.Claim())
	if err != nil {
		r.t.Fatalf("mint a grant for the checker of %s: %v", parkOrderChild, err)
	}
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Project: "legion", DispatchProject: "LEGION", Pool: r.pool, Record: r.records,
		Supervisor: r.sup, Grants: grants, Handlers: r.runner.handlers, Log: quietLogger(),
	}).Handler
	body, err := json.Marshal(api.HandoffCompleteRequest{
		GrantID: grant.ID, CheckOpenedAt: &check.OpenedAt, LookID: parkOrderLookID,
		Verdict: "pending", Summary: "the production check is still pending",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/legion/v1/handoff/complete", bytes.NewReader(body)).WithContext(r.t.Context())
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		r.t.Fatalf("pending report for look %d of %s = %d %s, want 200", check.Looks, parkOrderChild, response.Code, response.Body)
	}
	if ended := readProductionCheck(r.t, r.pool, r.records, parkOrderChild); !ended.Open() || !ended.Last || ended.LookOpen || ended.Looks != check.Looks {
		r.t.Fatalf("the check after the pending report while parked = %+v, want it open with its last look %d ended", ended, check.Looks)
	}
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

func (r *parkOrderRig) startRows() int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		parkOrderChild).Scan(&rows); err != nil {
		r.t.Fatalf("count the start rows of %s: %v", parkOrderChild, err)
	}
	return rows
}

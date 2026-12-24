package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAChildsMergeWritesTestingAfterACommentOvertakesItsRead(t *testing.T) {
	t.Parallel()
	r := newMergingChildRig(t)
	r.merge()
	client := &interleaving{Client: r.client, act: func() {
		dispatchCall(t, r.baseURL, http.MethodPost, "/api/v1/issues/"+r.key+"/messages", map[string]any{"body": "close-wait.md, version 1"}, nil)
	}}
	runs, _ := r.drain(client, 8)
	ran := 0
	for _, run := range runs {
		if run.row.Kind == record.OutboxKindDispatchStatus {
			ran++
		}
	}
	if ran == 0 {
		t.Fatalf("the merge queued no status write of %s", r.key)
	}
	if !client.done {
		t.Fatal("the comment was never made, so nothing overtook the row's read")
	}
	if got := dispatchStatusOf(t, r.baseURL, r.token, r.key); got != "testing" {
		t.Fatalf("Dispatch shows %s at %q after the daemon's status writes ran, want testing: the record holds it in verifying", r.key, got)
	}
}

func seedMergingChildRecord(t *testing.T, pool *store.Pool, records record.Store, root, child, repo string, number int) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Project: "LEGION",
			Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing); err != nil {
			return err
		}
		issue := record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Project: "LEGION",
			Title: child, Parent: record.ParentOf(root), Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "V"}
		issue, err := seedIssueAt(ctx, tx, records, issue, phase.Merging)
		if err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{child})
		if err != nil {
			return err
		}
		run, found := recordtest.RunOfRole(runs, child, claim.RoleMerger)
		if !found || run.Ref.Kind() != record.PlaceMerge {
			return fmt.Errorf("%s has no current merge run", child)
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleMerger, Claim: run.Claim,
			HandoffCommit: "head-43", StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: child, Repo: repo, Number: number,
			Branch: run.Branch, Base: "main", HeadSHA: "head-43", Failing: []string{}, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatalf("seed the merging child: %v", err)
	}
}

const (
	closingChildRoot  = "LEGION-9000"
	closingChildRepo  = "acme/widgets"
	closingChildMerge = "5555555555555555555555555555555555555555"
)

func TestTheCloseOfAChildAfterATodoLandsOnScratchDispatch(t *testing.T) {
	t.Parallel()
	t.Run("a todo resumes a verifying child the controller parked", func(t *testing.T) {
		t.Parallel()
		r := newClosingChildRig(t)
		byController := func(fact *intake.DispatchIssue) {
			fact.ActorSession, fact.Requester = "session-controller", claim.RoleController
		}
		r.read(1, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
		r.moved("backlog", byController)
		r.stands(phase.Verifying, "backlog", "the controller's backlog")
		r.read(1, dispatch.PassStandsYes, "")
		r.stands(phase.Verifying, "backlog", "a passing read while it is parked")
		r.moved("todo", byController)
		r.stands(phase.Verifying, "testing", "the controller's todo")
		r.read(1, dispatch.PassStandsYes, "")
		r.stands(phase.Done, "done", "the passing read after its resume")
		r.closeLands()
	})
	t.Run("a todo on a child whose next change runs", func(t *testing.T) {
		t.Parallel()
		r := newClosingChildRig(t)
		r.approvedSpec()
		r.read(1, dispatch.PassStandsNo, dispatch.PassStandsReasonFail)
		r.changeRuns()
		r.moved("todo", func(fact *intake.DispatchIssue) { fact.PersonActor = "a-person" })
		r.stands(phase.Implementing, "in_progress", "a person's todo")
		r.read(2, dispatch.PassStandsYes, "")
		r.stands(phase.Verifying, "testing", "the passing read that ends its change")
		r.read(2, dispatch.PassStandsYes, "")
		r.stands(phase.Done, "done", "the passing read after its change")
		r.closeLands()
	})
}

type closingChildRig struct {
	t              *testing.T
	baseURL, token string
	key            string
	pool           *store.Pool
	records        record.Store
	engine         *workflow.Engine
	client         *dispatch.HTTPClient
	facts          int
}

func newMergingChildRig(t *testing.T) *closingChildRig {
	t.Helper()
	baseURL, token := startScratchDispatch(t)
	r := &closingChildRig{t: t, baseURL: baseURL, token: token, key: createScratchDispatchIssue(t, baseURL, dispatch.LegionLabel),
		pool: isolatedOutboxPool(t), records: record.NewStore(), client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))}
	setDispatchStatus(t, baseURL, r.key, "retro")
	seedMergingChildRecord(t, r.pool, r.records, closingChildRoot, r.key, closingChildRepo, 43)
	r.engine = workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, ProductionCheckBound: 48 * time.Hour}, quietLogger(), workflowtest.Core)
	return r
}

func newClosingChildRig(t *testing.T) *closingChildRig {
	t.Helper()
	r := newMergingChildRig(t)
	openTree(t, r.pool, "LEGION", closingChildRoot)
	r.merge()
	return r
}

func (r *closingChildRig) merge() {
	r.t.Helper()
	r.apply("github", "merged-43", intake.PullRequestMerged{Repo: closingChildRepo, Number: 43, MergeSHA: closingChildMerge, HeadSHA: "head-43",
		MergedAt: time.Now()})
	r.stands(phase.Verifying, "testing", "the merge")
}

func (r *closingChildRig) apply(source, name string, fact intake.Fact) {
	r.t.Helper()
	r.facts++
	result, err := intake.ApplyFact(context.Background(), r.pool, source, fmt.Sprintf("%s-%d", name, r.facts), fact, r.engine)
	if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
		r.t.Fatalf("apply %s to %s = %+v, %v; want it applied", name, r.key, result, err)
	}
}

func (r *closingChildRig) read(generation uint64, answer, reason string) {
	r.t.Helper()
	check := dispatch.CheckBlock{BlockID: "c-after", ArtifactID: "verification-" + r.key, When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: closingChildMerge}},
		PassStands:   dispatch.PassStands{Answer: answer, Reason: reason}}
	if reason == dispatch.PassStandsReasonFail {
		check.PassStands.Results, check.PassStands.Commit = []string{"result-c-after"}, closingChildMerge
	}
	r.apply("outbox", "close-read", intake.CloseChecksRead{Issue: r.key, Generation: generation, ReadAt: time.Now(),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: r.key, VerificationArtifactID: "verification-" + r.key,
			Checks: []dispatch.CheckBlock{check}}}})
}

func (r *closingChildRig) moved(status string, by func(*intake.DispatchIssue)) {
	r.t.Helper()
	setDispatchStatus(r.t, r.baseURL, r.key, status)
	shown, err := r.client.IssueRow(context.Background(), r.key)
	if err != nil {
		r.t.Fatalf("read %s from Dispatch: %v", r.key, err)
	}
	fact := intake.DispatchIssue{Key: r.key, ResolvedRepo: closingChildRepo, Seq: shown.LastSeq, Type: "issue.updated", Status: status,
		Title: r.key, Parent: closingChildRoot, Rank: "V", StatusChanged: true}
	by(&fact)
	r.apply("dispatch", status, fact)
}

func (r *closingChildRig) approvedSpec() {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + r.key,
			LatestVersion: 2, ApprovedVersion: new(2)})
	}); err != nil {
		r.t.Fatalf("approve the spec of %s: %v", r.key, err)
	}
}

func (r *closingChildRig) changeRuns() {
	r.t.Helper()
	child := recordOf(r.t, r.pool, r.records, r.key)
	if child.Generation != 2 || child.NextChange != 2 || child.Phase != phase.Admitted {
		r.t.Fatalf("after the failing read %s stands at generation %d in %s on change %d, want its next change 2 at admitted",
			r.key, child.Generation, child.Phase, child.NextChange)
	}
	child.Phase, child.Status, child.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, child, phase.Implementing)
		return err
	}); err != nil {
		r.t.Fatalf("stand %s's next change in implementing: %v", r.key, err)
	}
	setDispatchStatus(r.t, r.baseURL, r.key, "in_progress")
}

func (r *closingChildRig) stands(at phase.Phase, status, after string) {
	r.t.Helper()
	if got := recordOf(r.t, r.pool, r.records, r.key); got.Phase != at || got.Status != status {
		r.t.Fatalf("after %s %s stands in %s with %s, want %s with %s", after, r.key, got.Phase, got.Status, at, status)
	}
}

type outboxRun struct {
	row record.OutboxRow
	err error
}

func (r *closingChildRig) drain(client dispatch.Client, limit int) ([]outboxRun, bool) {
	r.t.Helper()
	ctx := context.Background()
	runner := &outbox{dispatchProject: "LEGION", pool: r.pool, records: r.records, dispatch: client, handlers: []intake.Handler{r.engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	var runs []outboxRun
	for range limit {
		var due []record.OutboxRow
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			due, err = r.records.DueRows(ctx, tx, "LEGION", r.key,
				[]record.OutboxKind{record.OutboxKindDispatchStatus, record.OutboxKindCloseWaitPublish}, time.Now())
			return err
		}); err != nil {
			r.t.Fatalf("read the due rows of %s: %v", r.key, err)
		}
		if len(due) == 0 {
			return runs, true
		}
		row := due[0]
		r.t.Logf("%s row %d: %s", row.Kind, row.ID, row.Payload)
		row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
		err := runner.execute(ctx, row)
		runs = append(runs, outboxRun{row: row, err: err})
		if err != nil {
			r.t.Logf("%s row %d answered %v", row.Kind, row.ID, err)
			if _, err := r.pool.Exec(ctx, "update outbox set lease_token = null, lease_until = null where id = $1", row.ID); err != nil {
				r.t.Fatalf("release row %d: %v", row.ID, err)
			}
			continue
		}
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
		}); err != nil {
			r.t.Fatalf("finish row %d of %s: %v", row.ID, r.key, err)
		}
	}
	return runs, false
}

func (r *closingChildRig) closeLands() {
	r.t.Helper()
	runs, settled := r.drain(r.client, 32)
	for _, run := range runs {
		if run.err != nil {
			r.t.Fatalf("%s row %d of %s (%s): %v", run.row.Kind, run.row.ID, r.key, run.row.Payload, run.err)
		}
	}
	if !settled {
		r.t.Fatalf("%s still holds due status or close-wait rows after 32 runs", r.key)
	}
	if got := dispatchStatusOf(r.t, r.baseURL, r.token, r.key); got != "done" {
		r.t.Fatalf("Dispatch shows %s at %q after the daemon's status writes ran, want done: the daemon closed it on its checks", r.key, got)
	}
}

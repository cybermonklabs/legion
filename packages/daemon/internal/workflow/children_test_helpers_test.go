package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// outboxReader is what reads the outbox (lastOutboxID, queuedSince): the pool, or a transaction,
// which reads the rows it queued itself.
type outboxReader interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func queuedSince(ctx context.Context, q outboxReader, mark int64) ([]heldRow, error) {
	rows, err := q.Query(ctx, `select id, kind, issue, payload from outbox where id > $1 order by id`, mark)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queued []heldRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			return nil, err
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		queued = append(queued, heldRow{issue: row.Issue, payload: payload})
	}
	return queued, rows.Err()
}

const (
	cwParent           = "LEGION-208"
	cwChild            = "LEGION-209"
	heldParentChild    = "LEGION-209"
	neverReleasedChild = "LEGION-211"
)

var cwAt = time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)

func cwSeedParent(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, number int, change ...func(*record.Issue)) record.Issue {
	t.Helper()
	return cwSeedParentOn(t, pool, key, at, number, nil, change...)
}

func cwSeedParentOn(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, number int, ownPlan func(), change ...func(*record.Issue)) record.Issue {
	t.Helper()
	status := PhaseStatus(at)
	if status == "" {
		status = "todo"
	}
	issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "parent", Phase: at, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 1}
	for _, apply := range change {
		apply(&issue)
	}
	if ownPlan != nil {
		bare := issue
		bare.Awaiting = nil
		seedIssue(t, pool, bare)
		ownPlan()
	}
	seedAt(t, pool, issue, at)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: number,
		Branch: "legion/" + key, HeadSHA: "head", Failing: []string{}})
	return issue
}

func cwTransition(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, trigger TriggerKind, target phase.Phase, handoff record.PhaseRow, reason string) {
	t.Helper()
	if err := store.Transact(engine.OpenFact(pg.InClass(t.Context(), pg.ClassFacts)), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		pr, err := engine.store.MergePullRequest(ctx, tx, key)
		if err != nil {
			return err
		}
		s, err := engine.standingScope(ctx, tx, *issue)
		if err != nil {
			return err
		}
		handoff.Issue = key
		place := record.TaskPlace{}
		if target != "" {
			var ok bool
			place, ok = s.walk.PlaceOf(target)
			if !ok {
				return fmt.Errorf("phase %s is not on the walk of %s", target, key)
			}
		}
		if err := engine.transition(ctx, tx, s, trigger, place, handoff, pr, reason); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func approveReview(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	approvesReviewOf(t, pool, engine, "LEGION-208")
}

func startsIn(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, p phase.Phase) []record.SuperviseRequest {
	t.Helper()
	var in []record.SuperviseRequest
	for _, start := range roleStartsOf(t, pool, key, role) {
		if start.Phase == p {
			in = append(in, start)
		}
	}
	return in
}

func retroStarts(t *testing.T, pool *pgxpool.Pool, key string) (starts int64, rows int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select coalesce(max(starts), 0), count(*) from step_starts where issue = $1 and kind = 'retro'`, key).Scan(&starts, &rows); err != nil {
		t.Fatalf("read the retro's starts of %s: %v", key, err)
	}
	return starts, rows
}

func childLeavesDone(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	fact := intake.DispatchIssue{Key: heldParentChild, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "done",
		Title: heldParentChild, Parent: "LEGION-208", Rank: "V"}
	if result := applyFacts(t, pool, engine)("child-done", fact); result.Refusal != nil {
		t.Fatalf("the done of %s was refused: %+v", heldParentChild, result.Refusal)
	}
}

func closeRootNow(t *testing.T, pool *pgxpool.Pool, id, key string) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "api", id, intake.CloseRoot{Issue: key, Reason: "moot"},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{})
	if err != nil {
		t.Fatalf("apply close_root of %s: %v", key, err)
	}
	return result
}

func refusedWith(t *testing.T, result intake.Result, code string, names ...string) {
	t.Helper()
	if result.Refusal == nil || result.Refusal.Code != code {
		t.Fatalf("the refusal = %+v, want code %s", result.Refusal, code)
	}
	for _, name := range names {
		if !strings.Contains(result.Refusal.Message, name) {
			t.Fatalf("the refusal message %q does not name %s", result.Refusal.Message, name)
		}
	}
}

func lastStepEnd(t *testing.T, pool *pgxpool.Pool, key, role string) string {
	t.Helper()
	result := ""
	for _, write := range stepWrites(t, pool, key) {
		if write.Role == role && write.EndedAt != nil && write.Result != nil {
			result = *write.Result
		}
	}
	return result
}

func mirrorChild(t *testing.T, pool *pgxpool.Pool, key, parent, status string, seq int64, blockers ...string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(blockers)})
	})
}

func approvesReviewOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	row := roleRowOf(t, pool, engine, key, claim.RoleReviewer)
	row.HandoffRecord, row.HandoffVersion, row.HandoffCommit, row.Summary = "review-record", 1, "c0ffee", "approved"
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		pr, err := engine.store.PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: pr.HeadSHA}
		if err := engine.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, issue)
		if err != nil {
			return err
		}
		ready, err := engine.approveAttestation(ctx, tx, s, row)
		if err != nil {
			return err
		}
		if !ready {
			t.Fatal("the reviewer could not attest the current PR head")
		}
		if s.plan.TaskAttestations {
			task, _ := s.plan.TaskOf(s.walk.Task)
			if task.JoinedInputs == nil {
				task.JoinedInputs = map[string]string{}
			}
			evidence, err := engine.store.Attestations(ctx, tx, key, issue.Generation)
			if err != nil {
				return err
			}
			inputs, ready := s.plan.ReadInputs(task.Task, evidence)
			if !ready {
				t.Fatal("the task's inputs are not ready for the read the test writes")
			}
			task.JoinedInputs[record.HeadReadKey(task.Task)] = pr.HeadSHA
			task.JoinedInputs[record.ReadInputsKey(task.Task)] = record.ReadInputsDigest(inputs)
			if err := engine.store.SetJoinedHeads(ctx, tx, key, issue.Generation, task.Task, pr.HeadSHA, task.JoinedInputs); err != nil {
				return err
			}
			s, err = firstScope(ctx, tx, engine, issue)
			if err != nil {
				return err
			}
		}
		return engine.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, pr, "")
	})
}

func reviewingWithoutAcceptance(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, key, 1)
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
}

func registerResting(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result) {
	t.Helper()
	seedGatedTree(t, pool)
	apply("register-on-basis", onBasis(restingBasis(), 6))
	standsAgainAt(t, pool, gatedRoot, phase.Implementing, "in_progress")
}

func restingBasis() *record.GateBasis {
	basis := approvedBasis()
	basis.Serves = []string{"dispatch://LEGION-100/spec#b-p2@v3"}
	return basis
}

func standsAgainAt(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, status string) {
	t.Helper()
	issue := issueRecord(t, pool, key)
	issue.Phase, issue.Status = at, status
	seedAt(t, pool, *issue, at)
}

func closeIssue(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, parent, status string, seq int64) {
	t.Helper()
	kind := "issue.updated"
	if status == "done" {
		kind = "issue.closed"
	}
	applyMirrored(t, pool, engine, key+"-"+status, intake.DispatchIssue{Key: key, Seq: seq, Type: kind, Status: status, Title: key, Parent: parent, Rank: "V"})
}

// seedAcceptingAncestor records P as the root of a running tree of its own in accepting (seedAt),
// on its open pull request #41 at head with the reviewer's approval of that head.
func seedAcceptingAncestor(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Accepting, Generation: 1, Status: "needs_review", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1}, phase.Accepting)
	seedTreeLifecycle(t, pool, basisAncestor)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: basisAncestor, Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/" + basisAncestor, HeadSHA: "head", CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: basisAncestor, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "implement-1"})
	seedPhase(t, pool, record.PhaseRow{Issue: basisAncestor, Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1", HandoffVersion: 1,
		Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
}

// stillClock is time that never moves (supervise.Clock): a machine's timers are armed and never
// fire, so a machine does only what the test asked of it.
type stillClock struct{}

func (stillClock) Now() time.Time { return retroOpened }

func (stillClock) AfterFunc(time.Duration, func()) supervise.Cancel { return unarmedTimer{} }

func (stillClock) At(time.Time, func()) supervise.Cancel { return unarmedTimer{} }

func (stillClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// unarmedTimer is the timer stillClock arms: it never fires.
type unarmedTimer struct{}

func (unarmedTimer) Stop() bool { return true }

// relaunchSpecs is a launch the fake runtime accepts (supervise.Specs): the machine fills in whom
// it is for.
type relaunchSpecs struct{}

func (relaunchSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{"/dev/null"}}}, nil
}

package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type passReads struct {
	record.Store
	live int
}

func (s *passReads) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	s.live++
	return s.Store.LiveIssues(ctx, tx, project)
}

func passCounted(t *testing.T, cap int) (*Admission, *passReads) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	reads := &passReads{Store: record.NewStore()}
	admission := New(reads, engine, cap, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission, reads
}

func TestAGitHubFactThatWritesNoRecordRunsNoAdmissionPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.Fact
	}{
		{name: "a push to a branch no issue records", fact: intake.Push{Repo: "acme/widgets", Branch: "legion/LEGION-UNRECORDED",
			Before: "1111111", After: "2222222", Pusher: "someone", Sender: "someone"}},
		{name: "a push to a base no recorded pull request is on", fact: intake.BasePush{Repo: "acme/widgets", Branch: "main",
			After: "3333333"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission, reads := passCounted(t, 1)
			seedWaiting(t, pool, "LEGION-99999049", "A")

			applyAsTheDaemon(t, pool, admission, "github", "push", tc.fact, admission.engine)

			if reads.live != 0 {
				t.Fatalf("the push read the project's live records %d times, want 0: a fact that writes no record runs no pass", reads.live)
			}
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{"LEGION-99999049"})
		})
	}
}

func TestAFactThatWritesAnIssueRecordOwesOnePassThatPromotesTheLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, reads := passCounted(t, 2)
	seedSlottedInPhase(t, pool, testProject, "LEGION-PR", "A", phase.Implementing, nil)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{State: record.PullRequestOpen,
			Issue: "LEGION-PR", Repo: "acme/widgets", Number: 12, Branch: "legion/LEGION-PR", HeadSHA: "1111111", Base: "main",
			Failing: []string{}}); err != nil {
			t.Fatalf("seed the pull request of LEGION-PR: %v", err)
		}
	})
	seedWaiting(t, pool, "LEGION-99999049", "B")
	tick(t, pool, quiet(t, 0), "rank")

	applyUnsettled(t, pool, "github", "push", intake.Push{Repo: "acme/widgets", Branch: "legion/LEGION-PR",
		Before: "1111111", After: "2222222", Pusher: "someone", Sender: "someone"},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...)

	if !pushRecorded(t, pool, "LEGION-PR", "2222222") {
		t.Fatal("the pull request's record holds no push to 2222222, want the push the workflow writes into it")
	}
	if reads.live != 0 {
		t.Fatalf("the push read the project's live records %d times, want none: it owes its pass", reads.live)
	}
	assertWaiting(t, pool, []string{"LEGION-99999049"})

	if applied := settleOwedPasses(t, pool, admission); applied != 1 {
		t.Fatalf("%d owed passes settled the push, want one", applied)
	}
	if reads.live != 2 {
		t.Fatalf("the owed pass read the project's live records %d times, want 2: one pass, which reads them again once it promotes the root", reads.live)
	}
	assertSlots(t, pool, []record.Slot{
		{Issue: "LEGION-PR", Index: 0, AdmittedAt: fixedNow},
		{Issue: "LEGION-99999049", Index: 1, AdmittedAt: fixedNow},
	})
	assertWaiting(t, pool, []string{"LEGION-99999049"})
	drainRank(t, pool, admission)
	if got := issue(t, pool, "LEGION-99999049").Phase; got != phase.Planning {
		t.Fatalf("the promoted root after the rank read of its first phase stands in %s, want planning", got)
	}
	assertWaiting(t, pool, nil)
}

func TestACompletionThatWritesItsPhaseRowAloneOwesThePass(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, reads := passCounted(t, 2)
	seedSlottedInPhase(t, pool, testProject, "LEGION-208", "A", phase.Testing, nil)
	seedWaiting(t, pool, "LEGION-99999049", "B")
	tick(t, pool, quiet(t, 0), "rank")

	applyUnsettled(t, pool, "api", "tester-handoff", intake.HandoffComplete{Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: roleToken(t, "LEGION-208", claim.RoleTester), Generation: 1, HandoffRecord: "handoff-test"},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...)

	if got := issue(t, pool, "LEGION-208"); got.Phase != phase.Testing {
		t.Fatalf("LEGION-208 stands in %s after the tester's handoff, want testing: the completion records its row and moves nothing", got.Phase)
	}
	if reads.live != 0 {
		t.Fatalf("the completion read the project's live records %d times, want none: it owes its pass", reads.live)
	}
	assertWaiting(t, pool, []string{"LEGION-99999049"})

	if applied := settleOwedPasses(t, pool, admission); applied != 1 {
		t.Fatalf("%d owed passes settled the completion, want one", applied)
	}
	if reads.live != 2 {
		t.Fatalf("the owed pass read the project's live records %d times, want 2: one pass, which reads them again once it promotes the root", reads.live)
	}
	assertSlots(t, pool, []record.Slot{
		{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow},
		{Issue: "LEGION-99999049", Index: 1, AdmittedAt: fixedNow},
	})
}

func TestACatchUpReleaseAPauseHeldBackIsOwedThePassAfterTheResume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, "LEGION-99999022", "A")
	admission.HoldForCatchUp("LEGION-99999022")
	pause := pauseTestProject(t, pool, fixedNow)

	admission.ReleaseCatchUp("LEGION-99999022")
	settleAdmission(t, pool, admission)
	assertSlots(t, pool, nil)

	endTestPause(t, pool, pause, fixedNow)
	applyAsTheDaemon(t, pool, admission, "timer", "resumed-linger", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999022", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{"LEGION-99999022"})
}

func pushRecorded(t *testing.T, pool *pgxpool.Pool, issue, sha string) bool {
	t.Helper()
	var recorded bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests,
		jsonb_array_elements(coalesce(pull_requests.pushes::jsonb, '[]')) as push where issue = $1 and push->>'sha' = $2)`,
		issue, sha).Scan(&recorded); err != nil {
		t.Fatalf("read the pushes of %s's pull request: %v", issue, err)
	}
	return recorded
}

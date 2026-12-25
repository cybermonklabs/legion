package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	reads := &passReads{Store: record.NewStore()}
	admission := New(reads, engine, cap, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission, reads
}

func TestACompletionThatWritesItsPhaseRowAloneOwesThePass(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, reads := passCounted(t, 2)
	seedSlottedInPhase(t, pool, testProject, "LEGION-208", "A", phase.Testing, nil)
	seedWaiting(t, pool, "LEGION-ROOT", "B")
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
	assertWaiting(t, pool, []string{"LEGION-ROOT"})

	if applied := settleOwedPasses(t, pool, admission); applied != 1 {
		t.Fatalf("%d owed passes settled the completion, want one", applied)
	}
	if reads.live != 1 {
		t.Fatalf("the owed pass read the project's live records %d times, want 1: one pass", reads.live)
	}
	assertSlots(t, pool, []record.Slot{
		{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow},
		{Issue: "LEGION-ROOT", Index: 1, AdmittedAt: fixedNow},
	})
}

func TestACatchUpReleaseAPauseHeldBackIsOwedThePassAfterTheResume(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, "LEGION-HELD", "A")
	admission.HoldForCatchUp("LEGION-HELD")
	pause := pauseTestProject(t, pool, fixedNow)

	admission.ReleaseCatchUp("LEGION-HELD")
	settleAdmission(t, pool, admission)
	assertSlots(t, pool, nil)

	endTestPause(t, pool, pause, fixedNow)
	applyAsTheDaemon(t, pool, admission, "timer", "resumed-linger", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-HELD", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, nil)
}

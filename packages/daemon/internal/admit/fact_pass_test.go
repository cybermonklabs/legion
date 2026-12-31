package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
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
	timer := timed(admission)
	seedSlottedInPhase(t, pool, testProject, "LEGION-208", "A", phase.Testing, nil)
	seedWaiting(t, pool, "LEGION-ROOT", "B")
	tick(t, pool, quiet(t, 0), "rank")

	applyUnsettled(t, pool, "api", "tester-handoff", intake.HandoffComplete{Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: roleToken(t, "LEGION-208", claim.RoleTester), Generation: 1, HandoffRecord: "handoff-test"},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...)

	if got := issue(t, pool, "LEGION-208"); got.Phase != phase.Testing {
		t.Fatalf("LEGION-208 stands in %s after the tester's handoff, want testing: the completion records its row and moves nothing", got.Phase)
	}
	if row := phaseRow(t, pool, "LEGION-208", claim.RoleTester); row.HandoffRecord != "handoff-test" {
		t.Fatalf("the testing row records %q, want the accepted handoff", row.HandoffRecord)
	}
	if reads.live != 0 {
		t.Fatalf("the completion read the project's live records %d times, want none: it owes its pass", reads.live)
	}
	assertWaiting(t, pool, []string{"LEGION-ROOT"})

	assertOneOwedAdmissionPass(t, pool, admission, reads, timer)
	assertSlots(t, pool, []record.Slot{
		{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow},
		{Issue: "LEGION-ROOT", Index: 1, AdmittedAt: fixedNow},
	})
}

func assertOneOwedAdmissionPass(t *testing.T, pool *pgxpool.Pool, admission *Admission, reads *passReads, timer *owedTimer) {
	t.Helper()
	wakes, passes := timer.told()
	if !slices.Equal(wakes, []uint64{1}) || len(passes) != 0 {
		t.Fatalf("the committed fact woke admission with %v and ran passes %+v, want one wake before any pass", wakes, passes)
	}
	_, _, previous := admission.OwedPasses()
	apply := func() {
		t.Helper()
		if err := store.TransactAdmission(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Apply(ctx, tx, intake.OwedPass{Since: previous.Began})
			return err
		}); err != nil {
			t.Fatalf("apply the timer's admission pass: %v", err)
		}
	}
	apply()
	apply()
	wakes, passes = timer.told()
	if !slices.Equal(wakes, []uint64{1}) || len(passes) != 1 || !passes[0].Owed || passes[0].Paid != 1 {
		t.Fatalf("the wake and its no-work repeat left wakes %v and passes %+v, want one wake and one paid pass", wakes, passes)
	}
	if reads.live != 1 {
		t.Fatalf("the owed pass and its no-work repeat read the project's live records %d times, want 1", reads.live)
	}
	if got := architectStarts(t, pool, "LEGION-ROOT"); got != 1 {
		t.Fatalf("the owed pass queued %d starts for LEGION-ROOT, want one architect start", got)
	}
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

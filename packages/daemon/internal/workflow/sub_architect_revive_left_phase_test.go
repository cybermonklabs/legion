package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAChildsNextPhaseStartRevivesItsFailedArchitectPastAStartOfAPhaseItLeft(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviveTree(t, pool, phase.Implementing)
	seedAt(t, pool, reviveIssue(reviveChild, phase.Planning, PhaseStatus(phase.Planning)), phase.Planning)
	plannerCompletes.seed(t, pool, reviveChild)
	seedIssuesArchitect(t, pool, reviveChild, supervise.StateFailed)
	left := record.SuperviseRequest{Op: "start", Tree: reviveRoot, Role: claim.RoleArchitect, Generation: 1, Phase: phase.Planning}
	row, err := record.NewOutboxRow(reviveChild, left, time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("build the waiting architect start of %s: %v", reviveChild, err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().Enqueue(t.Context(), tx, row) })

	plannerCompletes.moved(t, pool, testEngine(config.DesignGateRootIssues, nil), reviveChild)
	got := architectStartsOf(t, pool, reviveChild)
	if !slices.Contains(got, plainArchitectStart(1)) {
		t.Fatalf("the child's architect starts after the planner's completion = %#v; want the plain start %#v beside the waiting start of planning, which the outbox finishes without acting once the child stands in implementing",
			got, plainArchitectStart(1))
	}
}

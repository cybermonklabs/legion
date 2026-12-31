package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAChildArchitectFailureQueuesItsRetryBesideAnEarlierPhaseStart(t *testing.T) {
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

	engine := testEngine(config.DesignGateRootIssues, nil)
	want := []record.SuperviseRequest{left, childArchitectRetry(1, 1)}
	recordChildArchitectFailure(t, pool, engine, reviveChild)
	if got := architectStartsOf(t, pool, reviveChild); !reflect.DeepEqual(got, want) {
		t.Fatalf("the child's architect starts after failure = %#v, want the original phase start and the separate retry %#v", got, want)
	}
	plannerCompletes.moved(t, pool, engine, reviveChild)
	if got := architectStartsOf(t, pool, reviveChild); !reflect.DeepEqual(got, want) {
		t.Fatalf("the child's architect starts after the planner's completion = %#v, want %#v", got, want)
	}
}

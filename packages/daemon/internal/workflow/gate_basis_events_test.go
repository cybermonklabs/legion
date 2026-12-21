package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func registeredPending(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	seedGatedTree(t, pool)
	seedLiveAncestor(t, pool)
	basis := pendingBasis()
	basis.RegisteredAt = basisEngineNow
	seedGate(t, pool, record.PendOnBasis(record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4}, *basis, "ask-100"))
	engine := testEngine(config.DesignGateRootIssues, nil)
	return pool, engine, applyFacts(t, pool, engine)
}

func TestPendingLegacyBasisNeitherHoldsAncestorNorChangesOnLeave(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	before := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]
	if !before.PendingOnBasis() || before.Basis.Issue != basisAncestor {
		t.Fatalf("legacy gate = %+v, want it pending on %s", before, basisAncestor)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		roots, err := record.RestingRoots(t.Context(), tx, record.NewStore(), basisAncestor)
		if err == nil && len(roots) != 0 {
			t.Errorf("pending-only legacy basis holds %s at %+v", basisAncestor, roots)
		}
		return err
	})
	closeIssue(t, pool, engine, gatedRoot, "", "backlog", 20)
	if after := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; !reflect.DeepEqual(after, before) {
		t.Fatalf("legacy gate changed on leave: before %+v, after %+v", before, after)
	}
	if got := noticesOfKind(t, pool, basisAncestor, "resting-root"); len(got) != 0 {
		t.Fatalf("pending-only basis sent a resting-root notice: %+v", got)
	}
}

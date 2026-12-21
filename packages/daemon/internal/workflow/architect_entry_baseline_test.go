package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An architect's admission does not take the first worker's approval baseline.
// The worker's own entry records the approved version that its work starts from.
func TestARootArchitectsEntryTakesNoBaselineForTheRootsHolder(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	seedGatedTree(t, pool)

	seedRecord(t, pool, func(tx pgx.Tx) error {
		root, err := engine.store.Issue(t.Context(), tx, gatedRoot)
		if err != nil {
			return err
		}
		return engine.StartArchitect(t.Context(), tx, *root)
	})
	if row := phaseRowOf(t, pool, claim.RoleArchitect); row.Entry == 0 {
		t.Fatalf("the architect's row of %s = %+v, want the entry the start raised: the case's own premise", gatedRoot, row)
	}
	if got := toldVersions(t, pool, gatedRoot); len(got) != 0 {
		t.Fatalf("the told rows after the architect's entry = %v, want none: no work of the root has started to take a version", got)
	}

	seedLegacyNewsApproval(t, pool, gatedRoot, gateDoc, 4)
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Admitted {
		t.Fatalf("approval before owner start moved %s to %s, want admitted", gatedRoot, got)
	}
	giveDesign(t, apply, gatedRoot, 1)
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("%s = %s after design completion and admission, want planning", gatedRoot, got)
	}

	want := map[record.DesignStep]int{record.DesignStepSpec: 4}
	if got := toldVersions(t, pool, gatedRoot)[gatedRoot+"/holder"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("holder baseline = %v, want %v: the holder takes the version approved at work start", got, want)
	}
	if news := owedNewsOf(t, pool, engine, gatedRoot); len(news.Members) != 0 {
		t.Fatalf("the worker owes %+v, want nothing for its baseline version", news.Members)
	}
}

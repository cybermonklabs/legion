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

// A root's architect is handed its entry at admission (StartArchitect, EnterArchitect), before its
// design is complete, and that entry is no working phase of the root: the root's holder is the
// worker of its first phase past admitted, whose work starts from what is approved when that phase
// starts (dispatch://INFRA-175 meeting dispatch://INFRA-2614). So the architect's entry writes no
// holder row for its root (enter), and the root's first phase takes its holder's baseline at the
// version approved then, which is news to no holder. Written at the architect's entry instead, the
// row would know no version, the first phase would leave it as it stands, and that phase's worker
// would be owed as news the version its own work started from.
func TestARootArchitectsEntryTakesNoBaselineForTheRootsHolder(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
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

	seedApproval(t, pool, gatedRoot, record.DesignStepSpec, gateDoc, 4)
	seedDefaultPlan(t, pool, gatedRoot, 1)
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("%s = %s after the pass that found its design complete, want planning: its first working phase", gatedRoot, got)
	}

	if got, want := toldVersions(t, pool, gatedRoot)[gatedRoot+"/holder"], map[record.DesignStep]int{record.DesignStepSpec: 4}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the root's holder row once its first phase started = %v, want %v: its holder takes the version approved when its work started", got, want)
	}
	if news := owedNewsOf(t, pool, engine, gatedRoot); len(news.Members) != 0 {
		t.Fatalf("the tree owes its members %+v, want nothing: the version approved when the work started is news to no holder", news.Members)
	}
}

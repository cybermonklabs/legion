package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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

	apply("register-spec", intake.GateRegistered{Issue: gatedRoot, ArtifactID: gateDoc, Version: 4})
	apply("approve-4", stepApproval(gatedRoot, gateDoc, 4, record.EventMark{Seq: 7}))
	admissionPass(t, pool, engine)
	if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
		t.Fatalf("%s = %s after the opening's pass, want planning: its first working phase", gatedRoot, got)
	}

	want := map[string]map[record.DesignStep]int{
		gatedRoot + "/architect": {record.DesignStepSpec: 4},
		gatedRoot + "/holder":    {record.DesignStepSpec: 4},
	}
	if got := toldVersions(t, pool, gatedRoot); !reflect.DeepEqual(got, want) {
		t.Fatalf("the told rows once the root's first phase started = %v, want %v: its holder takes the version approved when its work started", got, want)
	}
	if news := owedNewsOf(t, pool, engine, gatedRoot); len(news.Members) != 0 || len(news.Architect) != 0 {
		t.Fatalf("the tree owes %+v, want nothing: the version approved when the work started is news to nobody", news)
	}
}

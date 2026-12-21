package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Historical decisions rows are ignored by the legacy reader and preserved for rollback.
func TestADecisionsGateRowIsIgnored(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepsEngine(twoSteps(), nil)
	seedGatedTree(t, pool)
	if _, err := pool.Exec(t.Context(), `insert into design_gates (issue, step, artifact_id, latest_version)
		values ($1, 'decisions', 'artifact-decisions', 2)`, gatedRoot); err != nil {
		t.Fatalf("seed the decisions row of %s: %v", gatedRoot, err)
	}
	if _, err := pool.Exec(t.Context(), `update issues set ready_pending_version = 2, ready_pending_step = 'decisions'
		where key = $1`, gatedRoot); err != nil {
		t.Fatalf("seed the pending step of %s: %v", gatedRoot, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into readmitted_approvals (issue, step, approved_version, latest_version)
		values ($1, 'decisions', 1, 2)`, gatedRoot); err != nil {
		t.Fatalf("seed the approval kept of the decisions step of %s: %v", gatedRoot, err)
	}
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, LatestVersion: 2, ApprovedVersion: new(2)})
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4)})
	gates := gatesOf(t, pool, gatedRoot)
	if len(gates) != 2 {
		t.Fatalf("the gates read = %#v, want the criteria and spec rows alone", gates)
	}
	for _, step := range twoSteps() {
		if gate := gates[step]; gate.ApprovedVersion == nil || *gate.ApprovedVersion != gate.LatestVersion {
			t.Fatalf("the %s step = %#v, want it open", step, gate)
		}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		task, kept, err := engine.ParkedDecisionTask(t.Context(), tx, recordedRoot(t, pool))
		if err == nil && (task != "" || kept != nil) {
			t.Errorf("the start task = %q naming %#v, want nothing: the kept approval is of the decisions step", task, kept)
		}
		return err
	})

	var decisionsRows int
	if err := pool.QueryRow(t.Context(), `select count(*) from design_gates where issue = $1 and step = 'decisions'
		and artifact_id = 'artifact-decisions' and latest_version = 2 and approved_version is null`, gatedRoot).Scan(&decisionsRows); err != nil {
		t.Fatalf("count the decisions rows of %s: %v", gatedRoot, err)
	}
	if decisionsRows != 1 {
		t.Fatalf("%s holds %d decisions rows as seeded, want the one: nothing of this release deletes or writes it", gatedRoot, decisionsRows)
	}
	var pendingStep string
	var pendingVersion int
	if err := pool.QueryRow(t.Context(), `select ready_pending_step, ready_pending_version from issues where key = $1`,
		gatedRoot).Scan(&pendingStep, &pendingVersion); err != nil {
		t.Fatalf("read the pending step of %s: %v", gatedRoot, err)
	}
	if pendingStep != "decisions" || pendingVersion != 2 {
		t.Fatalf("the pending step of %s = %q at version %d, want 'decisions' at 2 as seeded", gatedRoot, pendingStep, pendingVersion)
	}
	var keptStep string
	if err := pool.QueryRow(t.Context(), `select step from readmitted_approvals where issue = $1`, gatedRoot).Scan(&keptStep); err != nil {
		t.Fatalf("read the approval kept for %s: %v", gatedRoot, err)
	}
	if keptStep != "decisions" {
		t.Fatalf("the approval kept for %s is of step %q, want 'decisions' as seeded", gatedRoot, keptStep)
	}
}

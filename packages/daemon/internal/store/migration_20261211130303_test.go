package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheWayBackOfPhaseWorkRevision(t *testing.T) {
	t.Parallel()
	const version = 20261211130303
	current := emptyStore(t)
	migrateThrough(t, current, version)
	before := emptyStore(t)
	migrateThrough(t, before, version-1)
	conn := openWayBackConn(t, current)
	if _, err := conn.run(t, wayBackOf(t, version, "phase work revision"), ""); err != nil {
		t.Fatalf("run the phase work revision's way back: %v", err)
	}
	if got, want := schemaShape(t, current), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back changed the previous schema: extra %q; missing %q", extra, missing)
	}
}

// The older release cannot judge work revisions. The way back removes every certificate and
// pending assignment mark before it removes the revision columns. The claim is written as the
// newest release writes it (PutClaim), so the store runs every migration first, and an operator's
// rollback takes off each later migration, newest first, before it reaches this one.
func TestTheWayBackOfPhaseWorkRevisionRemovesUnjudgeableEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	c := tmuxClaim("legion-LEGION-209-tester")
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.WorkRevision = 1
	c.WorkAdvance = supervise.WorkAdvance{Base: 0, IDs: []string{"assignment"}}
	d := supervise.Delivery{ID: "phase-task", Task: "test", Phase: phase.Testing, Generation: 1,
		PhaseAssignment: true, PhaseAssignmentEntry: 4, PhaseAssignmentRevision: 1}
	if err := st.PutClaimAndDelivery(ctx, c, d); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update claims set completed_phase_session=$2,
		completed_phase_generation=1, completed_phase_name='testing', completed_phase_task='task',
		completed_phase_entry=4, completed_phase_revision=1 where token=$1`, string(c.Token), c.Session); err != nil {
		t.Fatal(err)
	}
	runTheWaysBack(t, openWayBackConn(t, st), 20261211130303-1, 0)
	var session, name, task, assignment string
	var generation, entry, assignmentEntry int64
	err := st.Pool().QueryRow(ctx, `select c.completed_phase_session, c.completed_phase_generation,
		c.completed_phase_name, c.completed_phase_task, c.completed_phase_entry,
		d.phase_assignment_id, d.phase_assignment_entry from claims c
		join pending_task_deliveries d on d.claim_token=c.token where c.token=$1`, string(c.Token)).
		Scan(&session, &generation, &name, &task, &entry, &assignment, &assignmentEntry)
	if err != nil || session != "" || generation != 0 || name != "" || task != "" || entry != 0 || assignment != "" || assignmentEntry != 0 {
		t.Fatalf("the rollback left completion %q/%d/%q/%q/%d and assignment %q/%d: %v",
			session, generation, name, task, entry, assignment, assignmentEntry, err)
	}
}

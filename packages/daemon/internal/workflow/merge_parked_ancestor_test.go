package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A pending merger delivery stops while an intermediate ancestor is parked, and is deliverable
// again after that ancestor returns to todo. The issue and tree root remain in the workflow.
func TestMergerDeliveryWaitsForParkedIntermediateAncestor(t *testing.T) {
	t.Parallel()
	m := mergingTasks(t)
	stepChild(t, m.pool, "LEGION-210", phase.Implementing, nil)
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = true where key in ('LEGION-208', 'LEGION-209', 'LEGION-210')`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set parent = 'LEGION-210' where key = 'LEGION-209'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why != "" {
		t.Fatalf("live ancestor prevents delivery: %s", why)
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set status = 'backlog' where key = 'LEGION-210'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why == "" {
		t.Error("merger delivery remains eligible under a backlogged intermediate ancestor")
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set status = 'todo' where key = 'LEGION-210'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why != "" {
		t.Errorf("restored ancestor prevents delivery: %s", why)
	}
}

// The Legion label is read on the tree's root alone (StoppedAncestor): removing an intermediate
// ancestor's label leaves merger delivery as it was, since a member inside the tree needs no label
// of its own, and removing the root's label stops it until the root is labelled again.
func TestMergerDeliveryWaitsForItsUnlabelledRootAlone(t *testing.T) {
	t.Parallel()
	m := mergingTasks(t)
	stepChild(t, m.pool, "LEGION-210", phase.Implementing, nil)
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = true where key in ('LEGION-208', 'LEGION-209', 'LEGION-210')`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set parent = 'LEGION-210' where key = 'LEGION-209'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why != "" {
		t.Fatalf("labelled ancestors prevent delivery: %s", why)
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = false where key = 'LEGION-210'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why != "" {
		t.Errorf("an unlabelled intermediate ancestor prevents delivery: %s", why)
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = false where key = 'LEGION-208'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why == "" {
		t.Error("merger delivery remains eligible under an unlabelled root")
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = true where key = 'LEGION-208'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why != "" {
		t.Errorf("the relabelled root prevents delivery: %s", why)
	}
}

package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestMergerDeliveryWaitsForParkedIntermediateAncestor(t *testing.T) {
	t.Parallel()
	m := mergingTasks(t)
	stepChild(t, m.pool, "LEGION-210", phase.Implementing, nil)
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = true where key = 'LEGION-208'`); err != nil {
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

func TestMergerDeliveryWaitsForUnlabelledIntermediateAncestor(t *testing.T) {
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
		t.Fatalf("labelled ancestor prevents delivery: %s", why)
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = false where key = 'LEGION-210'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why != "" {
		t.Fatalf("unlabelled intermediate ancestor prevents delivery: %s", why)
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = false where key = 'LEGION-208'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why != "ancestor LEGION-208 no longer carries the Legion label" {
		t.Fatalf("delivery after removing the root's label: %q, want it held by the root", why)
	}
	if _, err := m.pool.Exec(t.Context(), `update issues set handed_over = true where key = 'LEGION-208'`); err != nil {
		t.Fatal(err)
	}
	if _, why := mergingAt(t, m); why != "" {
		t.Errorf("relabelled root prevents delivery: %s", why)
	}
}

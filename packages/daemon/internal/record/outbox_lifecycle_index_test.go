package record

import (
	"context"
	"regexp"
	"slices"
	"sort"
	"testing"
)

// TestLifecycleIndexKindsAreTheLifecycleLanesKinds holds HeldRows' IN-list source,
// lifecycleIndexKinds, to the lifecycle lane's kinds: a kind added to or removed from one list and
// not the other would make HeldRows read a different set of rows than the lane runs.
func TestLifecycleIndexKindsAreTheLifecycleLanesKinds(t *testing.T) {
	t.Parallel()
	if !slices.Equal(lifecycleIndexKinds, laneKinds[LaneLifecycle]) {
		t.Fatalf("lifecycleIndexKinds = %v, want the lifecycle lane's kinds %v", lifecycleIndexKinds, laneKinds[LaneLifecycle])
	}
}

// The index predicate must cover every live kind in both lanes.
// It also covers the two retired approval reads so the daemon can remove them from its project's outbox.
// No other extra kinds belong in the predicate.
func TestTheProjectKindDueIndexMatchesTheCodeDefinition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var predicate string
	err := st.Pool().QueryRow(ctx, `select pg_get_expr(i.indpred, i.indrelid)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where c.relname = 'outbox_project_kind_due'`).Scan(&predicate)
	if err != nil {
		t.Fatalf("outbox_project_kind_due index not found: %v", err)
	}
	t.Logf("index predicate: %s", predicate)
	// pg_get_expr returns either '{kind1,kind2}'::text[] or ARRAY['kind1'::text, 'kind2'::text, ...].
	// Extract kind names from both forms.
	re := regexp.MustCompile(`'([a-z_]+)'`)
	matches := re.FindAllStringSubmatch(predicate, -1)
	if len(matches) == 0 {
		t.Fatalf("cannot parse index predicate: %s", predicate)
	}
	indexKinds := make([]string, len(matches))
	for i, m := range matches {
		indexKinds[i] = m[1]
	}
	sort.Strings(indexKinds)

	want := []string{"gate_seed", "pending_basis_seed"}
	for _, kind := range projectKindDueKinds {
		want = append(want, string(kind))
	}
	sort.Strings(want)

	if !slices.Equal(indexKinds, want) {
		t.Fatalf("outbox_project_kind_due predicate kinds = %v, want %v", indexKinds, want)
	}
}

package record

import (
	"context"
	"regexp"
	"slices"
	"sort"
	"testing"
)

// TestLifecycleIndexKindsAndUnindexedKindsAreTheLifecycleLanesKinds holds HeldRows' two branches
// to the lifecycle lane: a kind added to the lane must join exactly one of them.
func TestLifecycleIndexKindsAndUnindexedKindsAreTheLifecycleLanesKinds(t *testing.T) {
	t.Parallel()
	inventory := append(slices.Clone(lifecycleIndexKinds), lifecycleUnindexedKinds...)
	for _, kind := range lifecycleUnindexedKinds {
		if slices.Contains(lifecycleIndexKinds, kind) {
			t.Fatalf("lifecycle kind %q is both indexed and unindexed", kind)
		}
	}
	if !slices.Equal(inventory, laneKinds[LaneLifecycle]) {
		t.Fatalf("indexed %v plus unindexed %v, want the lifecycle lane's kinds %v",
			lifecycleIndexKinds, lifecycleUnindexedKinds, laneKinds[LaneLifecycle])
	}
}

// TestLifecycleKindIndexMatchesTheCodeDefinition reads the partial index predicate of
// outbox_project_kind_due from the database and compares it to the indexed lifecycle kinds.
// Its migration fixes the predicate, so a lifecycle kind added later belongs to
// lifecycleUnindexedKinds.
func TestLifecycleKindIndexMatchesTheCodeDefinition(t *testing.T) {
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

	codeKinds := make([]string, len(lifecycleIndexKinds))
	for i, kind := range lifecycleIndexKinds {
		codeKinds[i] = string(kind)
	}
	sort.Strings(codeKinds)

	if !slices.Equal(indexKinds, codeKinds) {
		t.Fatalf("outbox_project_kind_due predicate kinds differ from lifecycleIndexKinds:\n  index:  %v\n  code:   %v", indexKinds, codeKinds)
	}
}

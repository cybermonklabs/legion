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

// TestTheProjectKindDueIndexMatchesTheCodeDefinition reads the partial index predicate of
// outbox_project_kind_due from the database and compares it to the kinds the code says it names
// (projectKindDueKinds): the lifecycle lane's kinds and the core-point lane's. A kind of either lane
// added to the code but not to a migration, or removed from the code but not from the migration,
// fails this test.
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

	codeKinds := make([]string, len(projectKindDueKinds))
	for i, kind := range projectKindDueKinds {
		codeKinds[i] = string(kind)
	}
	sort.Strings(codeKinds)

	if !slices.Equal(indexKinds, codeKinds) {
		t.Fatalf("outbox_project_kind_due predicate kinds differ from projectKindDueKinds:\n  index:  %v\n  code:   %v", indexKinds, codeKinds)
	}
}

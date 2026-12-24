package record

import (
	"context"
	"regexp"
	"slices"
	"sort"
	"testing"
)

func TestLifecycleIndexKindsAreTheLifecycleLanesKinds(t *testing.T) {
	t.Parallel()
	want := kindNames(LaneKinds(LaneLifecycle))
	got := kindNames(lifecycleIndexKinds)
	sort.Strings(want)
	sort.Strings(got)
	if !slices.Equal(got, want) {
		t.Fatalf("lifecycle index kinds = %v; want all lifecycle lane kinds %v", got, want)
	}
}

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

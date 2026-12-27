package record

import (
	"context"
	"regexp"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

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

func TestTheOverdueGaugeCountsEveryKindOfTheLifecycleLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	due := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	counted := func(kind OutboxKind) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			var id int64
			must(t, tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, next_at, attempts, last_error)
				values ($1, $2, '{}'::jsonb, $3, 0, '') returning id`,
				string(kind), testpg.Project+"-1", due).Scan(&id))
			seconds, err := records.OldestOverdueLifecycle(ctx, tx, testpg.Project, due.Add(30*time.Second))
			must(t, err)
			if seconds != 30 {
				t.Errorf("a %s row due 30 s ago gives the gauge %g seconds, want 30: the lane holds the kind and the gauge counts it", kind, seconds)
			}
			if _, err := tx.Exec(ctx, `delete from outbox where id = $1`, id); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, kind := range LaneKinds(LaneLifecycle) {
		counted(kind)
	}
	// The loop above takes its kinds from the list the overdue query is built from, so a kind
	// dropped from that list is hidden from both. These kinds are named independently of it.
	for _, kind := range []OutboxKind{OutboxKindWaitDue, OutboxKindSupervise, OutboxKindCheckWake} {
		counted(kind)
	}
}

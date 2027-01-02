//go:build testhooks

package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const bootRetiredIndex = "issues_in_flight"

func readBootRetiredIndex(t *testing.T, database *store.Store) (stands, readable bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(), `select true, i.indisvalid and i.indisready and i.indislive
		from pg_index i where i.indexrelid = to_regclass($1)`, "public."+bootRetiredIndex).Scan(&stands, &readable)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read %s: %v", bootRetiredIndex, err)
	}
	return stands, readable
}

func keptIndexesOfIssues(t *testing.T, database *store.Store) []string {
	t.Helper()
	var names []string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(c.relname::text order by c.relname), '{}')
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'public.issues'::regclass and i.indisvalid and i.indisready and i.indislive
		  and 'public.' || c.relname <> all($1)`, store.RetiredIndexes()).Scan(&names); err != nil {
		t.Fatalf("read the indexes of issues: %v", err)
	}
	return names
}

const bootServesWithin = 2 * time.Minute

// If this test fails because it is brittle, delete it.
func TestABootRetiresAnIndexOnceItServesAndServesWhileMaintenanceHoldsTheTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activateUpkeep(t, database)
	ctx := context.Background()
	kept := keptIndexesOfIssues(t, database)
	for _, statement := range store.RetiredIndexRebuildsForTest() {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("rebuild %q: %v", statement, err)
		}
	}
	if stands, readable := readBootRetiredIndex(t, database); !stands || !readable {
		t.Fatalf("after the rebuild %s stands: %t, valid: %t; want both", bootRetiredIndex, stands, readable)
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { holder.Close(context.Background()) })
	maintenance, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := maintenance.Exec(ctx, "lock table issues in share update exclusive mode"); err != nil {
		t.Fatalf("hold SHARE UPDATE EXCLUSIVE on issues: %v", err)
	}
	started := time.Now()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	process.waitHealthy(t)
	if took := time.Since(started); took > bootServesWithin {
		t.Fatalf("the process became healthy %v after its start while maintenance held issues; want within %v, before any wait for the drop's lock bound could end", took, bootServesWithin)
	}
	testwait.Until(t, "the retirement's drop to wait behind the maintenance", func() (int32, bool) {
		var pid int32
		err := database.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and query like 'drop index concurrently%' || $1 || '%' and `+lockwaittest.Waiting, bootRetiredIndex).Scan(&pid)
		return pid, err == nil
	})
	project := uniqueProjectKey(t, "RET")
	process.createProject(t, project, "Retirement")
	process.createIssueIn(t, project, "An issue written while the drop waits", "Its row goes to the table of the waiting drop.")
	process.waitHealthy(t)
	if stands, readable := readBootRetiredIndex(t, database); !stands || !readable {
		t.Fatalf("while the drop waits %s stands: %t, valid: %t; want both, since the drop waits for its first lock", bootRetiredIndex, stands, readable)
	}
	if err := maintenance.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	process.waitForLoggedLine(t, time.Minute, logLine("dispatch: retired the indexes this release no longer reads"))
	if stands, _ := readBootRetiredIndex(t, database); stands {
		t.Fatalf("after the removal's line %s stands; want it dropped", bootRetiredIndex)
	}
	if got := keptIndexesOfIssues(t, database); !slices.Equal(got, kept) {
		t.Fatalf("after the retirement the kept indexes of issues are %q; want %q", got, kept)
	}
	process.waitForLoggedLine(t, time.Minute, logLine("dispatch: retired the older search upkeep"))
	if standing, err := store.RetiredUpkeepStanding(ctx, database.Pool); err != nil || len(standing) != 0 {
		t.Fatalf("after the removal's line %q of the older search upkeep stand (%v); want none", standing, err)
	}
	process.createIssueIn(t, project, "An issue written after the retirement", "Its row goes to the same table.")
}

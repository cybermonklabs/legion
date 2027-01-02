//go:build testhooks

package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func bootRetiredGraph(t *testing.T, database *store.Store) (stands, readable bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(), `select true, i.indisvalid and i.indisready and i.indislive
		from pg_index i where i.indexrelid = to_regclass('public.embeddings_cosine')`).Scan(&stands, &readable)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read embeddings_cosine: %v", err)
	}
	return stands, readable
}

func bootHNSWIndexes(t *testing.T, database *store.Store) []string {
	t.Helper()
	var names []string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(c.relname::text order by c.relname), '{}')
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
		where i.indrelid = 'public.embeddings'::regclass and am.amname = 'hnsw'
		  and i.indisvalid and i.indisready and i.indislive`).Scan(&names); err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	return names
}

const bootServesWithin = 2 * time.Minute

// If this test fails because it is brittle, delete it.
func TestABootRetiresTheGraphOnceItServesAndServesWhileMaintenanceHoldsTheTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activateUpkeep(t, database)
	ctx := context.Background()
	for _, statement := range store.RetiredIndexRebuildsForTest() {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("rebuild %q: %v", statement, err)
		}
	}
	if stands, readable := bootRetiredGraph(t, database); !stands || !readable {
		t.Fatalf("after the rebuild embeddings_cosine stands: %t, valid: %t; want both", stands, readable)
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
	if _, err := maintenance.Exec(ctx, "lock table embeddings in share update exclusive mode"); err != nil {
		t.Fatalf("hold SHARE UPDATE EXCLUSIVE on embeddings: %v", err)
	}
	started := time.Now()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{})
	process.waitHealthy(t)
	if took := time.Since(started); took > bootServesWithin {
		t.Fatalf("the process became healthy %v after its start while maintenance held embeddings; want within %v, before any wait for the drop's lock bound could end", took, bootServesWithin)
	}
	testwait.Until(t, "the retirement's drop to wait behind the maintenance", func() (int32, bool) {
		var pid int32
		err := database.Pool.QueryRow(ctx, `select pid from pg_stat_activity
			where datname = current_database() and query like 'drop index concurrently%embeddings_cosine%' and `+lockwaittest.Waiting).Scan(&pid)
		return pid, err == nil
	})
	const written = "select (select count(*) from embeddings) + (select count(*) from embedding_queue)"
	var before int
	if err := database.Pool.QueryRow(ctx, written).Scan(&before); err != nil {
		t.Fatal(err)
	}
	project := uniqueProjectKey(t, "RET")
	process.createProject(t, project, "Retirement")
	process.createIssueIn(t, project, "An issue written while the drop waits", "Its windows go to the embedding queue.")
	testwait.Until(t, "the issue's windows written while the drop waits", func() (int, bool) {
		var after int
		err := database.Pool.QueryRow(ctx, written).Scan(&after)
		return after, err == nil && after > before
	})
	process.waitHealthy(t)
	if stands, readable := bootRetiredGraph(t, database); !stands || !readable {
		t.Fatalf("while the drop waits embeddings_cosine stands: %t, valid: %t; want both, since the drop waits for its first lock", stands, readable)
	}
	if err := maintenance.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	process.waitForLoggedLine(t, time.Minute, logLine("dispatch: retired the indexes this release no longer reads"))
	if stands, _ := bootRetiredGraph(t, database); stands {
		t.Fatal("after the removal's line embeddings_cosine stands; want it dropped")
	}
	if got, want := bootHNSWIndexes(t, database), []string{"embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}; !slices.Equal(got, want) {
		t.Fatalf("after the retirement the HNSW indexes of embeddings are %q; want %q", got, want)
	}
	process.waitForLoggedLine(t, time.Minute, logLine("dispatch: retired the older search upkeep"))
	if standing, err := store.RetiredUpkeepStanding(ctx, database.Pool); err != nil || len(standing) != 0 {
		t.Fatalf("after the removal's line %q of the older search upkeep stand (%v); want none", standing, err)
	}
	process.createIssueIn(t, project, "An issue written after the retirement", "Its windows go to the embedding queue too.")
}

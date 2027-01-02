package upkeep_test

import (
	"regexp"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/upkeep"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// No batch of the activation reads the whole of a table that grows with the windows: neither the
// ages, which start empty, nor the queue. Each batch takes the plan that its connection keeps, so a
// plan made for an empty table would read all of it in every batch, however large it grows. The
// counts fill reads the queue once. Nor does a batch, or a later write of a window, look an age up
// through the index that the coverage read has. PostgreSQL knows embeddings and not yet the ages
// here, as it does in a deploy.
func TestNoBatchOfTheActivationReadsAWholeTable(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	const batches = 8
	seed := begin(t, f, pgx.ReadCommitted)
	exec(t, seed, `set local session_replication_role = replica`)
	exec(t, seed, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		select 'comment_block', 'READ-' || n || '#b1', 'Text ' || n, 'h', case when n % 2 = 0 then 'h' end, 'm',
			case when n % 2 = 0 then ('[1' || repeat(',0', 1535) || ']')::vector end
		from generate_series(1, $1::int) n`, 2*batches*upkeep.BatchSize)
	exec(t, seed, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
		select kind, id, text_snapshot, content_hash from embeddings where embedding is null`)
	exec(t, seed, `analyze embeddings`)
	exec(t, seed, `alter table search_upkeep_window_ages set (autovacuum_enabled = false)`)
	must(t, seed.Commit(t.Context()))

	leases, _ := oneConnection(t, f.Pool.Config())
	must(t, upkeep.NewTestWorker(leases, holdUpkeep(t, f)).Activate(t.Context()))
	exec(t, leases, `select pg_stat_force_next_flush()`)
	requireNoAgeReadByModel := func(after string) {
		t.Helper()
		if read := number(t, f, `select idx_tup_read::int from pg_stat_user_indexes
			where indexrelname = 'search_upkeep_window_ages_model'`); read != 0 {
			t.Errorf("%s read %d entries of search_upkeep_window_ages_model, want none", after, read)
		}
	}
	requireNoAgeReadByModel("the activation")
	if ages, queued := number(t, f, `select count(*)::int from search_upkeep_window_ages`),
		number(t, f, `select count(*)::int from embedding_queue`); ages != batches*upkeep.BatchSize || queued != batches*upkeep.BatchSize {
		t.Fatalf("the activation left %d ages and %d queued windows, want %d of each, or its batches were too few to keep a plan",
			ages, queued, batches*upkeep.BatchSize)
	}
	if scans := number(t, f, `select seq_scan::int from pg_stat_user_tables where relname = 'search_upkeep_window_ages'`); scans > 1 {
		t.Errorf("search_upkeep_window_ages was read whole %d times, want this test's own count alone", scans)
	}
	if scans := number(t, f, `select seq_scan::int from pg_stat_user_tables where relname = 'embedding_queue'`); scans > 2 {
		t.Errorf("embedding_queue was read whole %d times, want the counts fill's read and this test's own count alone", scans)
	}

	const writes, written = 8, 100
	for write := range writes {
		exec(t, leases, `update embeddings set content_hash = 'newer' where kind = 'comment_block' and id in (
			select 'READ-' || n || '#b1' from generate_series($1::int + 1, $1::int + $2::int) n)`, write*written, written)
	}
	exec(t, leases, `select pg_stat_force_next_flush()`)
	requireNoAgeReadByModel("a write of windows")
	if ages, want := number(t, f, `select count(*)::int from search_upkeep_window_ages`), batches*upkeep.BatchSize-writes*written/2; ages != want {
		t.Errorf("%d ages are left after %d stored windows got a newer text, want %d", ages, writes*written/2, want)
	}
}

// The age fill's cursor stops before a window that another transaction holds, and the fill waits with no lock of its own.
// A cursor that passed the window would leave its age out until the next daily recount.
func TestTheAgeFillComesBackToTheWindowAnotherWriterHolds(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"owner", "slot"} {
		t.Run(held+" held", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := openFixture(t, false)
			f.api(t)
			busy, free := f.create(t, "One issue of the page", ""), f.create(t, "Another issue of the page", "")
			if busy.PrimaryArtifactID < free.PrimaryArtifactID {
				busy, free = free, busy
			}
			for _, issue := range []model.Issue{busy, free} {
				saveVector(t, f, issue.Key, currentText(t, f, issue.Key))
				exec(t, f.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
					values ('document_block', $1 || '#b1', 'A window', $2, $2, 'test-model', $3::text::vector)`, issue.PrimaryArtifactID, hash("A window"), vector)
			}
			exec(t, f.Pool, `delete from search_upkeep_window_ages`)
			writer := begin(t, f, pgx.ReadCommitted)
			if held == "owner" {
				must(t, store.LockOwners(ctx, writer, store.IssueOwner(busy.Key)))
			} else {
				storetest.HoldUpkeepSlot(t, writer, "document_block", busy.PrimaryArtifactID)
			}
			w, _ := f.worker(t)
			treatAsAutovacuum(t, w, writer)
			var waits atomic.Bool
			w.BeforeHeldRetry(func() { waits.Store(true) })
			ran := async(func() error { return w.Activate(ctx) })
			testwait.UntilBeforeAnswer(t, "the age fill came to wait for "+busy.Key, "the activation", ran, func() (bool, bool) {
				reached := waits.Load()
				return reached, reached
			})
			aged := func(issue model.Issue) int {
				return number(t, f, `select count(*) from search_upkeep_window_ages where kind = 'document_block' and id = $1 || '#b1'`, issue.PrimaryArtifactID)
			}
			if n := aged(busy); n != 0 {
				t.Errorf("the held window has %d ages while its writer holds it, want 0", n)
			}
			must(t, writer.Rollback(ctx))
			must(t, testwait.Receive(t, "the activation to end once "+busy.Key+" is free", ran))
			if ages := [2]int{aged(busy), aged(free)}; ages != [2]int{1, 1} {
				t.Errorf("the activation ended with %v ages of the held and the free window, want one each", ages)
			}
		})
	}
}

func TestTheAgesIndexHoldsEveryWindowKind(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	var predicate string
	if err := f.Pool.QueryRow(t.Context(), `select pg_get_expr(indpred, indrelid) from pg_index
		where indexrelid = 'search_upkeep_window_ages_model'::regclass`).Scan(&predicate); err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile(`'[a-z_]+'`)
	held, kinds := literal.FindAllString(predicate, -1), literal.FindAllString(refs.WindowKinds, -1)
	slices.Sort(held)
	slices.Sort(kinds)
	if !slices.Equal(held, kinds) {
		t.Errorf("search_upkeep_window_ages_model holds the kinds %v, want refs.WindowKinds, %v: the coverage read finds no age of a kind that it leaves out",
			held, kinds)
	}
}

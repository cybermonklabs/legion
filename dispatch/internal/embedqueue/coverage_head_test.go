package embedqueue

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/embed"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/kepttriggers"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/upkeep"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

//go:embed testdata/head_coverage_query.sql
var headCoverageQuery string

var headCoverageWorkers atomic.Int64

func headCoverageWorker(t *testing.T, db *store.Store, wake <-chan struct{}) func() func() {
	t.Helper()
	callers, err := db.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.ForAll(fmt.Sprintf("search upkeep %d of the tests", headCoverageWorkers.Add(1)))
	if err != nil {
		t.Fatal(err)
	}
	return func() func() {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			upkeep.Run(ctx, upkeep.Config{Leases: leases, Wake: wake})
		}()
		stop := sync.OnceFunc(func() {
			cancel()
			testwait.Receive(t, "the search upkeep worker to stop", done)
		})
		t.Cleanup(stop)
		return stop
	}
}

func waitForHeadCoverage(t *testing.T, db *store.Store) {
	t.Helper()
	testwait.Eventually(t, "the head's coverage to activate and its own marks to drain", func() bool {
		var ready bool
		err := db.Pool.QueryRow(t.Context(), `select activated_at is not null and ages_filled_at is not null
			and not exists (select from search_upkeep_marks where source = any($1)) from search_upkeep_state where id`, upkeep.OwnSources).Scan(&ready)
		if err != nil {
			t.Fatal(err)
		}
		return ready
	})
}

func openHeadCoverage(t *testing.T) *store.Store {
	t.Helper()
	db := storetest.Open(t)
	mustExec(t, db.Pool, kepttriggers.DropSQL)
	if _, err := Coverage(t.Context(), db, ""); !errors.Is(err, ErrCoverageNotFilled) {
		t.Fatalf("before activation Coverage returned %v, want %v", err, ErrCoverageNotFilled)
	}
	stop := headCoverageWorker(t, db, nil)()
	waitForHeadCoverage(t, db)
	stop()
	return db
}

func headWindowVector(t *testing.T, q querier, id, identity, text, pendingSince string) {
	t.Helper()
	mustExec(t, q, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, pending_since)
		select 'document_block', $1, $2::text, hash, hash, $3, $4::vector, $5::timestamptz
		from (select `+contentHash("$2::text")+` as hash) h
		on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
			embedded_hash = excluded.embedded_hash, model = excluded.model, embedding = excluded.embedding, pending_since = excluded.pending_since`,
		id, text, identity, embed.Literal(oneVector()), pendingSince)
}

func saveHeadIssueVector(t *testing.T, q querier, key, identity string) {
	t.Helper()
	mustExec(t, q, `with source as (
		select key, issue_embedding_text(title, issue_embedding_spec(key)) as text from issues where key = $1
	), input as (
		select key, text, `+contentHash("text")+` as hash from source
	)
	insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, pending_since)
	select 'issue', key, text, hash, hash, $2::vector, $3, now(), now() from input
	on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
		embedded_hash = excluded.embedded_hash, embedding = excluded.embedding, model = excluded.model,
		embedded_at = excluded.embedded_at, pending_since = excluded.pending_since`, key, embed.Literal(oneVector()), identity)
	mustExec(t, q, `delete from embedding_queue where kind = 'issue' and id = $1`, key)
}

func saveIssueVectorAt(t *testing.T, q querier, key, title, spec string) {
	t.Helper()
	mustExec(t, q, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'issue', $1, input.text, `+contentHash("input.text")+`, `+contentHash("input.text")+`, $4::vector, $5, now()
		from (select issue_embedding_text($2, $3) as text) input
		on conflict (kind, id) do update set embedded_hash = excluded.embedded_hash, embedding = excluded.embedding,
			model = excluded.model, embedded_at = excluded.embedded_at`, key, title, spec, embed.Literal(oneVector()), configuredIdentity)
}

func requireHeadAnswer(t *testing.T, db *store.Store, stage string) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, identity := range []string{configuredIdentity, foreignIdentity, ""} {
		want, source := coverageRowsOf(t, tx, headCoverageQuery, identity)
		var report model.SearchCoverage
		inSavepoint(t, tx, func(tx pgx.Tx) {
			mustExec(t, tx, coverageSettings)
			if err := planUpkeepCoverage(ctx, tx); err != nil {
				t.Fatal(err)
			}
			report, err = queryCoverage(ctx, tx, upkeepCoverageReadStatement, identity, upkeep.OwnSources)
			if err != nil {
				t.Fatalf("%s, %q: %v", stage, identity, err)
			}
		})
		got, _ := reportRowsOf(report)
		if !slices.Equal(got, want) {
			t.Errorf("%s, %q:\n report %v\n source %v", stage, identity, got, want)
		}
		total := coverageRow{kind: "total", indexed: true}
		for _, row := range source {
			if !row.indexed {
				continue
			}
			total.items, total.current, total.failed = total.items+row.items, total.current+row.current, total.failed+row.failed
			if row.oldest != nil && (total.oldest == nil || *row.oldest > *total.oldest) {
				total.oldest = row.oldest
			}
		}
		reported := coverageRow{kind: "total", indexed: true, items: report.Total.Items, current: report.Total.Current,
			failed: report.Total.Failed, oldest: report.Total.OldestLackingSeconds}
		if reported.String() != total.String() || report.Total.Lacking != total.items-total.current-total.failed {
			t.Errorf("%s, %q: report %s lacking=%d, source %s", stage, identity, reported, report.Total.Lacking, total)
		}
	}
}

func TestTheHeadOracleIsMainsWhereNoItemWaitsOrIsDead(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "SYNC", "SYNC-1", "A settled issue")
	seedSpec(t, db.Pool, "SYNC", "SYNC-1", "Its spec")
	inTx := func(tx pgx.Tx) {
		saveHeadIssueVector(t, tx, "SYNC-1", configuredIdentity)
		headWindowVector(t, tx, "comparison#1", foreignIdentity, "A settled window", "2025-01-01")
	}
	withCoverageWrite(t, db, inTx)
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, identity := range []string{configuredIdentity, foreignIdentity, ""} {
		got, _ := coverageRowsOf(t, tx, headCoverageQuery, identity)
		want, _ := mainRouteRowsOf(t, tx, identity)
		if !slices.Equal(got, want) {
			t.Errorf("identity %q: head source %v, main source %v", identity, got, want)
		}
	}
}

func withCoverageWrite(t *testing.T, db *store.Store, write func(pgx.Tx)) {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	write(tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func readHeadCoverage(t *testing.T, db *store.Store, identity string) model.SearchCoverage {
	t.Helper()
	report, err := Coverage(t.Context(), db, identity)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func requireHeadAge(t *testing.T, db *store.Store, from time.Time, identity string, counts func(model.SearchCoverage) model.SearchCoverageCounts) {
	t.Helper()
	before := time.Now()
	report := readHeadCoverage(t, db, identity)
	requireAgedFrom(t, "head coverage", counts(report).OldestLackingSeconds, from, before, time.Now())
}

// TestAnIssueWaitsFromItsEditWhileTheKeptTriggersStand: the issue is from 2025, so an age from its creation is wrong by
// months. The kept triggers stamp the vector's row at each edit, so only the mark is moved back to tell the two apart.
func TestAnIssueWaitsFromItsEditWhileTheKeptTriggersStand(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	issue := func(r model.SearchCoverage) model.SearchCoverageCounts { return r.Kinds.Issue }
	seedIssue(t, db, "WAIT", "WAIT-1", "The first text")
	spec := seedSpec(t, db.Pool, "WAIT", "WAIT-1", "The first spec")
	mustExec(t, db.Pool, `update issues set created_at = '2025-01-01' where key = 'WAIT-1'`)
	start := headCoverageWorker(t, db, nil)
	stop := start()
	waitForHeadCoverage(t, db)
	edit := func(change func(pgx.Tx)) (at time.Time) {
		t.Helper()
		withCoverageWrite(t, db, func(tx pgx.Tx) {
			saveHeadIssueVector(t, tx, "WAIT-1", configuredIdentity)
			change(tx)
			if err := tx.QueryRow(t.Context(), `select now()`).Scan(&at); err != nil {
				t.Fatal(err)
			}
		})
		return at
	}
	retitle := func(title string) func(pgx.Tx) {
		return func(tx pgx.Tx) { mustExec(t, tx, `update issues set title = $1 where key = 'WAIT-1'`, title) }
	}

	titled := edit(retitle("A second text"))
	waitForHeadCoverage(t, db)
	requireHeadAge(t, db, titled, configuredIdentity, issue)
	respecified := edit(func(tx pgx.Tx) { addVersion(t, tx, spec, 2, "A second spec") })
	waitForHeadCoverage(t, db)
	requireHeadAge(t, db, respecified, configuredIdentity, issue)

	stop()
	unapplied := edit(retitle("A third text"))
	requireHeadAge(t, db, unapplied, configuredIdentity, issue)
	backdated := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	mustExec(t, db.Pool, `update search_upkeep_marks set written_at = $1 where source = any($2) and key = 'WAIT-1'`, backdated, upkeep.OwnSources)
	requireHeadAge(t, db, backdated, configuredIdentity, issue)
	start()
	waitForHeadCoverage(t, db)
	requireHeadAge(t, db, backdated, configuredIdentity, issue)
}

func TestTheOldestLackingSkipsAnItemAMarkNames(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"embedded", "blank", "dead"} {
		t.Run(change, func(t *testing.T) {
			db := storetest.Open(t)
			mustExec(t, db.Pool, kepttriggers.DropSQL)
			seedIssue(t, db, "WAIT", "WAIT-1", "First issue")
			seedIssue(t, db, "WAIT", "WAIT-2", "Second issue")
			mustExec(t, db.Pool, `update issues set created_at = '2025-01-01' where key in ('WAIT-1','WAIT-2')`)
			mustExec(t, db.Pool, `update search_upkeep_marks set written_at = case key when 'WAIT-1' then '2025-01-01'::timestamptz else '2025-02-01' end
				where source = any($1) and key in ('WAIT-1','WAIT-2')`, upkeep.OwnSources)
			stop := headCoverageWorker(t, db, nil)()
			waitForHeadCoverage(t, db)
			stop()
			issue := func(r model.SearchCoverage) model.SearchCoverageCounts { return r.Kinds.Issue }
			requireHeadAge(t, db, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), configuredIdentity, issue)
			switch change {
			case "embedded":
				withCoverageWrite(t, db, func(tx pgx.Tx) { saveHeadIssueVector(t, tx, "WAIT-1", configuredIdentity) })
			case "blank":
				mustExec(t, db.Pool, `update issues set title = ' ' where key = 'WAIT-1'`)
			case "dead":
				mustExec(t, db.Pool, `update embedding_queue set dead = true where kind = 'issue' and id = 'WAIT-1'`)
			}
			requireHeadAge(t, db, time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC), configuredIdentity, issue)
		})
	}
}

func TestStartingTheWorkerKeepsAnItemsWait(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	mustExec(t, db.Pool, kepttriggers.DropSQL)
	start := headCoverageWorker(t, db, nil)
	stop := start()
	seedIssue(t, db, "WAIT", "WAIT-1", "The text before the edit")
	const body = "A primary spec whose text stays the same."
	spec := seedSpec(t, db.Pool, "WAIT", "WAIT-1", body)
	mustExec(t, db.Pool, `update issues set created_at = '2025-01-01' where key = 'WAIT-1'`)
	waitForHeadCoverage(t, db)
	stop()
	mustExec(t, db.Pool, `update issues set title = 'A new text with the worker stopped' where key = 'WAIT-1'`)
	var at time.Time
	if err := db.Pool.QueryRow(t.Context(), `update search_upkeep_marks set written_at = written_at - interval '1 minute'
		where source = any($1) and source = 'issue_text' and key = 'WAIT-1' returning written_at`, upkeep.OwnSources).Scan(&at); err != nil {
		t.Fatal(err)
	}
	addVersion(t, db.Pool, spec, 2, body)
	issue := func(r model.SearchCoverage) model.SearchCoverageCounts { return r.Kinds.Issue }
	requireHeadAge(t, db, at, configuredIdentity, issue)
	requireHeadAnswer(t, db, "the changed mark followed by the same primary text")
	start()
	waitForHeadCoverage(t, db)
	requireHeadAge(t, db, at, configuredIdentity, issue)
	requireHeadAnswer(t, db, "the same wait after the worker drained")
}

func TestTheHeadRecountRepairsCountsAndWindowAges(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	mustExec(t, db.Pool, kepttriggers.DropSQL)
	seedIssue(t, db, "REPR", "REPR-1", "A current issue")
	withCoverageWrite(t, db, func(tx pgx.Tx) { saveHeadIssueVector(t, tx, "REPR-1", configuredIdentity) })
	stop := headCoverageWorker(t, db, nil)()
	waitForHeadCoverage(t, db)
	stop()
	mustExec(t, db.Pool, `insert into embedding_queue (kind,id,text_snapshot,content_hash,pending_since)
		values ('document_block','settled#1','text',`+contentHash("'text'")+`,'2025-01-01')`)
	withTableTriggersOff(t, db, "embeddings", func(q querier) {
		headWindowVector(t, q, "settled#1", foreignIdentity, "text", "2025-01-01")
	})
	withTableTriggersOff(t, db, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'An edit without marking' where key = 'REPR-1'`)
	})
	mustExec(t, db.Pool, `create table client_checks (written text, setting text);
		create function witness_client_check() returns trigger language plpgsql as $$begin
			insert into client_checks values (tg_table_name, current_setting('client_connection_check_interval'));
			return null;
		end$$;
		create trigger witness_client_check after insert or update on search_upkeep_counts for each row execute function witness_client_check();
		create trigger witness_client_check after insert or update on search_upkeep_issues for each row execute function witness_client_check();
		create trigger witness_client_check after insert or update on search_upkeep_window_ages for each row execute function witness_client_check();
		alter function search_upkeep_issue_classes(text[]) rename to unwatched_issue_classes;
		create function search_upkeep_issue_classes(p_keys text[])
		returns table (key text, has_text boolean, matched boolean, model text, dead boolean, waited_since timestamptz)
		language plpgsql stable as $$begin
			if p_keys is null and current_setting('client_connection_check_interval') <> '1s' then
				raise exception 'the measurement would outlive its client';
			end if;
			return query select * from unwatched_issue_classes(p_keys);
		end$$`)
	active, err := (CountsDeps{Store: db}).recountUpkeep(t.Context())
	if err != nil || !active {
		t.Fatalf("recount returned active=%t, %v", active, err)
	}
	var checks string
	if err := db.Pool.QueryRow(t.Context(), `select string_agg(written || ' ' || setting, ', ' order by written, setting)
		from (select distinct written, setting from client_checks) c`).Scan(&checks); err != nil {
		t.Fatal(err)
	}
	if want := "search_upkeep_counts 1s, search_upkeep_issues 1s, search_upkeep_window_ages 1s"; checks != want {
		t.Errorf("the recount wrote with client_connection_check_interval %q, want %q: a write must end with its client", checks, want)
	}
	mustExec(t, db.Pool, `drop function search_upkeep_issue_classes(text[]);
		alter function unwatched_issue_classes(text[]) rename to search_upkeep_issue_classes`)
	requireHeadAnswer(t, db, "after the recount")
	window := func(r model.SearchCoverage) model.SearchCoverageCounts { return r.Kinds.DocumentBlock }
	requireHeadAge(t, db, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), configuredIdentity, window)
	var queued bool
	if err := db.Pool.QueryRow(t.Context(), `select exists (select from embedding_queue where kind='document_block' and id='settled#1')`).Scan(&queued); err != nil || queued {
		t.Fatalf("recount did not settle the queue row: queued=%v, %v", queued, err)
	}
}

func TestAStalledUpkeepRecountIsEndedByTheServer(t *testing.T) {
	t.Parallel()
	for _, stage := range []struct {
		name  string
		begin int
	}{
		{"guard-created", 1},
		{"measurement-created", 2},
		{"inputs-locked", 0},
	} {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			mustExec(t, db.Pool, kepttriggers.DropSQL)
			seedIssue(t, db, "STALL", "STALL-1", "A current issue")
			withCoverageWrite(t, db, func(tx pgx.Tx) { saveHeadIssueVector(t, tx, "STALL-1", configuredIdentity) })
			stop := headCoverageWorker(t, db, nil)()
			waitForHeadCoverage(t, db)
			stop()
			withTableTriggersOff(t, db, "issues", func(q querier) {
				mustExec(t, q, `update issues set title = 'An edit without marking' where key = 'STALL-1'`)
			})
			open := func() int {
				var n int
				if err := db.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
					where datname = current_database() and pid <> pg_backend_pid()
					and backend_type = 'client backend' and xact_start is not null`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			drifted := func() []string {
				rows, err := db.Pool.Query(t.Context(), upkeepIssueDrift, []string{})
				if err != nil {
					t.Fatal(err)
				}
				keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return keys
			}
			if keys := drifted(); !slices.Equal(keys, []string{"STALL-1"}) {
				t.Fatalf("before the stalled recount the issue states that differ from their source are %v, want STALL-1's", keys)
			}
			stalled := false
			stall := func() {
				stalled = true
				want := 2
				if stage.begin == 1 {
					want = 1
				}
				if n := open(); n != want {
					t.Fatalf("the stalled recount holds %d open transactions, want %d", n, want)
				}
				testwait.Eventually(t, "the server to end the stalled recount's transactions", func() bool { return open() == 0 })
			}
			deps := CountsDeps{Store: db, recountBound: 5 * time.Second}
			if stage.begin == 0 {
				deps = withAfterRecountInputsLocked(t, deps, stall)
			} else {
				tracer := &recountBeginStall{at: stage.begin, stall: stall}
				deps.Store = &store.Store{Pool: storetest.Traced(t, db.Pool, tracer, map[string]string{
					"idle_in_transaction_session_timeout": "0",
					"transaction_timeout":                 "0",
				})}
			}
			if _, err := deps.recountUpkeep(t.Context()); err == nil || !stalled {
				t.Fatalf("the stalled recount returned %v (stalled: %t), want an error", err, stalled)
			}
			if keys := drifted(); !slices.Equal(keys, []string{"STALL-1"}) {
				t.Fatalf("after the stalled recount the issue states that differ from their source are %v, want STALL-1's still", keys)
			}
			active, err := (CountsDeps{Store: db}).recountUpkeep(t.Context())
			if err != nil || !active {
				t.Fatalf("the next recount returned active=%t, %v", active, err)
			}
			if keys := drifted(); len(keys) != 0 {
				t.Fatalf("after the next recount the issue states that differ from their source are %v, want none", keys)
			}
			requireHeadAnswer(t, db, "after the stalled recount and the next")
		})
	}
}

type recountBeginKey struct{}

type recountBeginStall struct {
	at, began int
	pending   *pgx.Conn
	stall     func()
}

func (s *recountBeginStall) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if s.pending == conn {
		s.pending = nil
		s.stall()
	}
	if strings.HasPrefix(data.SQL, "begin") {
		return context.WithValue(ctx, recountBeginKey{}, true)
	}
	return ctx
}

func (s *recountBeginStall) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(recountBeginKey{}) != true || data.Err != nil {
		return
	}
	s.began++
	if s.began == s.at {
		s.pending = conn
	}
}

func TestTheAgeFillMatchesTheWindows(t *testing.T) {
	t.Parallel()
	for _, dropped := range []bool{false, true} {
		name := "with kept triggers"
		if dropped {
			name = "without kept triggers"
		}
		t.Run(name, func(t *testing.T) {
			db := storetest.Open(t)
			if dropped {
				mustExec(t, db.Pool, kepttriggers.DropSQL)
			}
			seed := func(q querier) {
				mustExec(t, q, `insert into embeddings
					(kind,id,text_snapshot,content_hash,embedded_hash,model,embedding,pending_since)
					select 'document_block','corpus#'||lpad(g::text,4,'0'),'text','hash','hash',
						case when g % 2 = 0 then 'model' end,$1::vector,'2025-02-03'
					from generate_series(1,500) g`, embed.Literal(oneVector()))
				headWindowVector(t, q, "zz#target", configuredIdentity, "a raw SQL vector", "2025-01-02")
				headWindowVector(t, q, "blank#stored", configuredIdentity, " ", "2025-01-01")
			}
			if dropped {
				seed(db.Pool)
			} else {
				withTableTriggersOff(t, db, "embeddings", seed)
			}
			mustExec(t, db.Pool, `select embedding_windows_enqueue('document_block','corpus','[{"suffix":"0001","text":"new text","covers":["b1"]}]');
				select embedding_windows_enqueue('comment_block','dead','[{"suffix":"1","text":"dead text","covers":["b1"]}]');
				update embedding_queue set dead=true where (kind,id)=('comment_block','dead#1')`)
			if !dropped {
				mustExec(t, db.Pool, `update embeddings set dead=true where (kind,id)=('comment_block','dead#1')`)
				mustExec(t, db.Pool, `create function test_hold_last_age() returns trigger language plpgsql as $$
					begin if new.id = 'zz#target' then perform pg_advisory_xact_lock(7301501); end if; return new; end $$;
					create trigger test_hold_last_age before insert on search_upkeep_window_ages
					for each row execute function test_hold_last_age()`)
				ctx := t.Context()
				conn, err := db.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Release()
				mustExec(t, conn, `select pg_advisory_lock(7301501)`)
				unlock := sync.OnceFunc(func() { _, _ = conn.Exec(context.Background(), `select pg_advisory_unlock(7301501)`) })
				defer unlock()
				start := headCoverageWorker(t, db, nil)
				stop := start()
				testwait.Eventually(t, "the first age page to commit without the second page", func() bool {
					var partial bool
					err := db.Pool.QueryRow(ctx, `select ages_cursor is not null and ages_filled_at is null
						from search_upkeep_state where id`).Scan(&partial)
					if err != nil {
						t.Fatal(err)
					}
					return partial
				})
				stop()
				unlock()
				start()
				waitForHeadCoverage(t, db)
			}
			var difference int
			err := db.Pool.QueryRow(t.Context(), `with source as (
				select kind,id,model,pending_since from embeddings e
				where embedding is not null and embedded_hash = content_hash and text_snapshot ~ '[^[:space:]]'
				and not exists (select from embedding_queue q where (q.kind,q.id) = (e.kind,e.id))
			)
			select count(*) from source s full join search_upkeep_window_ages a using (kind,id)
			where (s.model,s.pending_since) is distinct from (a.model,a.written_at)`).Scan(&difference)
			if err != nil || difference != 0 {
				t.Fatalf("age table differs from the stored windows in %d rows: %v", difference, err)
			}
		})
	}
}

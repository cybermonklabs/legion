package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The boot snapshot reads each project at its own newest visibility event, so a change in flight
// as it reads outranks it once it lands. P and Q are public. A first transaction takes P's lock as
// the API does and makes P private, which takes event id x and does not commit; a second makes Q
// private and commits, at y > x. The snapshot then reads P public at an id below x, and Q private
// at y; P's change, once it commits, carries x, above P's snapshot row. Control: P's row stamped
// with the log's newest id a read in the snapshot's moment sees, as a snapshot stamped with that
// id would be, is refused by the same check, so the check can fail.
func TestTheBootSnapshotReadsEachProjectAtItsOwnVisibilityEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner) values
			('PP', 'P', 'olga@example.com', 'olga@example.com'),
			('QQ', 'Q', 'olga@example.com', 'olga@example.com');
	`); err != nil {
		t.Fatalf("seed two public projects: %v", err)
	}
	by := model.Actor{Kind: "user", ID: "olga@example.com"}

	inFlight, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inFlight.Rollback(ctx) }()
	if _, err := access.LockForAccessWrite(ctx, inFlight, "PP", "", ""); err != nil {
		t.Fatalf("take P's lock: %v", err)
	}
	_, x, err := access.SetVisibility(ctx, inFlight, events.NewBroker(), "PP", model.ProjectPrivate, by)
	if err != nil {
		t.Fatalf("make P private in the open transaction: %v", err)
	}

	committed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = committed.Rollback(ctx) }()
	_, y, err := access.SetVisibility(ctx, committed, events.NewBroker(), "QQ", model.ProjectPrivate, by)
	if err != nil {
		t.Fatalf("make Q private: %v", err)
	}
	if err := committed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if y.ID <= x.ID {
		t.Fatalf("Q's change took id %d, not above P's in-flight %d, so the in-flight case is not reached", y.ID, x.ID)
	}

	snapshot, err := projectVisibilities(database.Pool)(ctx)
	if err != nil {
		t.Fatalf("read the boot snapshot: %v", err)
	}
	newest := newestEventID(t, database.Pool.BeginTx)
	if err := inFlight.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	read := map[string]telemetry.Visibility{}
	for _, project := range snapshot {
		read[project.Project] = project
	}
	// keepsInFlight is the check of P's row: public, the visibility it had before the change in
	// flight, at an id below that change's, so the change outranks it once it lands.
	keepsInFlight := func(p telemetry.Visibility) error {
		if p.Visibility != model.ProjectPublic || p.EventID >= uint64(x.ID) {
			return fmt.Errorf("the snapshot reads P %q at event %d, want public at an id below its in-flight change's %d", p.Visibility, p.EventID, x.ID)
		}
		return nil
	}
	if err := keepsInFlight(read["PP"]); err != nil {
		t.Error(err)
	}
	if q := read["QQ"]; q.Visibility != model.ProjectPrivate || q.EventID != uint64(y.ID) {
		t.Errorf("the snapshot reads Q %q at event %d, want private at its change's %d", q.Visibility, q.EventID, y.ID)
	}
	if err := keepsInFlight(telemetry.Visibility{Project: "PP", Visibility: read["PP"].Visibility, EventID: uint64(newest)}); err == nil {
		t.Errorf("control: P's row stamped with the log's newest id %d passes the check, so the check cannot tell it from P's own id", newest)
	}
	t.Logf("P's in-flight change took %d, Q's %d; the snapshot read P public at %d and Q private at %d; the log's newest visible id was %d", x.ID, y.ID, read["PP"].EventID, read["QQ"].EventID, newest)
}

// The boot snapshot carries each project's GitHub repositories as Dispatch counts them (api's
// projectsNameRepositoryQuery): its default repository, as PUT /api/v1/projects/{key}/default-
// repository writes it, and each repository one of its issues names as its own, as the issue
// create writes it, each once, in lower case as the store's GitHub and CI tables hold them. A
// project with neither has none. A row of repo_projects adds nothing: no Dispatch code writes or
// reads that table now, and INFRA-8501 drops it. The store keeps a private project's GitHub and CI
// rows from legion_reader by these names. PP has a default, an issue naming another repository, an
// issue naming its default and an issue naming none; RR has an issue's repository alone, SS a
// default alone, QQ neither.
func TestTheBootSnapshotCarriesEachProjectsRepositories(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner) values
			('PP', 'P', 'olga@example.com', 'olga@example.com'),
			('QQ', 'Q', 'olga@example.com', 'olga@example.com'),
			('RR', 'R', 'olga@example.com', 'olga@example.com'),
			('SS', 'S', 'olga@example.com', 'olga@example.com');
		insert into repo_projects (repo, project, created_by, renamed_to) values
			('acme/pp-legacy', 'PP', '{"kind":"user","id":"olga@example.com"}', 'acme/pp-legacy-new');
	`); err != nil {
		t.Fatalf("seed four projects and a legacy repo_projects row: %v", err)
	}
	setDefaultRepository(t, database.Pool, "PP", "acme/pp-default")
	setDefaultRepository(t, database.Pool, "SS", "acme/ss-default")
	createIssueNaming(t, database.Pool, "PP-1", "PP", 1, "acme/pp-tools")
	createIssueNaming(t, database.Pool, "PP-2", "PP", 2, "acme/pp-default")
	createIssueNaming(t, database.Pool, "PP-3", "PP", 3, "")
	createIssueNaming(t, database.Pool, "RR-1", "RR", 1, "acme/rr")
	snapshot, err := projectVisibilities(database.Pool)(ctx)
	if err != nil {
		t.Fatalf("read the boot snapshot: %v", err)
	}
	read := map[string][]string{}
	for _, project := range snapshot {
		read[project.Project] = project.Repositories
	}
	for project, want := range map[string][]string{
		"PP": {"acme/pp-default", "acme/pp-tools"},
		"QQ": {},
		"RR": {"acme/rr"},
		"SS": {"acme/ss-default"},
	} {
		if got, ok := read[project]; !ok || !slices.Equal(got, want) {
			t.Errorf("the snapshot reads %s's repositories %q (read: %t), want %q", project, got, ok, want)
		}
	}
	t.Logf("the snapshot's repositories: %v", read)
}

// setDefaultRepository sets project key's default repository to repo with the statement Dispatch's
// PUT /api/v1/projects/{key}/default-repository runs (api's writeProjectDefaultRepository).
func setDefaultRepository(t *testing.T, pool *store.Pool, key, repo string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		update projects set default_repo = $2
		where key = $1 and default_repo is distinct from $2
	`, key, repo); err != nil {
		t.Fatalf("set %s's default repository to %s: %v", key, repo, err)
	}
}

// createIssueNaming inserts issue key of project, numbered number, naming repo as its own
// repository ("" for none), with the columns of the issue create's insert (api's createIssue) it
// does not leave null. Each issue of one project takes its own number, which ranks it.
func createIssueNaming(t *testing.T, pool *store.Pool, key, project string, number int, repo string) {
	t.Helper()
	var named *string
	if repo != "" {
		named = &repo
	}
	if _, err := pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank, repo)
		values ($1, $2, $3, $4, '{"kind":"user","id":"olga@example.com"}', $5, $6)
	`, key, project, number, "an issue of "+project, string(rune('T'+number)), named); err != nil {
		t.Fatalf("create issue %s naming repository %q: %v", key, repo, err)
	}
}

// newestEventID is the newest event id a REPEATABLE READ transaction begun now sees.
func newestEventID(t *testing.T, begin func(context.Context, pgx.TxOptions) (pgx.Tx, error)) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := begin(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var newest int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	return newest
}

// visibilityEventsByOwner is each project's newest event of the two types that state its
// visibility, found by the event's owner, the expression the outbox orders an owner's events by,
// over every event of those types: the answer the snapshot's read by project_key must give.
const visibilityEventsByOwner = `
	select p.key, coalesce(stated.id, 0)
	from projects p
	left join (
		select coalesce(e.issue_key, e.artifact_id::text, e.project_key) as owner, max(e.id) as id
		from events e
		where e.type in ('project.created', 'project.access_changed')
		group by 1
	) stated on stated.owner = p.key
	order by p.key`

// snapshotPlanNode is a node of EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)'s plan, as far as the
// snapshot's tests read it.
type snapshotPlanNode struct {
	NodeType    string             `json:"Node Type"`
	Relation    string             `json:"Relation Name"`
	Index       string             `json:"Index Name"`
	HeapFetches int64              `json:"Heap Fetches"`
	SharedHit   int64              `json:"Shared Hit Blocks"`
	SharedRead  int64              `json:"Shared Read Blocks"`
	Plans       []snapshotPlanNode `json:"Plans"`
}

// The boot snapshot reads each project's newest visibility event from events_project_visibility
// alone: each read of events in its statement's plan is an index-only scan of that index, which
// fetches at most one heap page a project, and the index pages those reads touch do not grow with
// the log's other events. A heap fetch is a page the visibility map does not mark all-visible,
// such as one whose row a vacuum could not yet mark while another transaction's snapshot needed it,
// so its count is bounded by the rows the read answers, not by the log. PP has a
// project.access_changed and QQ a project.created; then each project holds events of another type
// under its own key, beside events of no owner, 500 and 5,000 at first, then 5,000 and 50,000 more.
// At each size the snapshot's id of each project is the one the read by owner over every event of
// the two types gives (visibilityEventsByOwner). Control: without the index (migration
// 20261220003939), the read of events visits the heap, and its pages grow with the log.
func TestTheBootSnapshotReadsEachProjectsNewestVisibilityEventFromItsIndexAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner) values
			('PP', 'P', 'olga@example.com', 'olga@example.com'),
			('QQ', 'Q', 'olga@example.com', 'olga@example.com');
		insert into events (project_key, seq, type, actor, payload, notify, published_at)
		values ('QQ', 1, 'project.created', '{"kind":"user","id":"olga@example.com"}', '{"key":"QQ"}', false, now());
		update projects set last_seq = 1 where key = 'QQ';
	`); err != nil {
		t.Fatalf("seed two projects and QQ's project.created: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, _, err := access.SetVisibility(ctx, tx, events.NewBroker(), "PP", model.ProjectPrivate, model.Actor{Kind: "user", ID: "olga@example.com"}); err != nil {
		t.Fatalf("make PP private: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	fill := func(perProject, ownerless int) {
		t.Helper()
		for _, step := range []struct {
			statement string
			count     int
		}{
			{`insert into events (project_key, seq, type, actor, payload, notify, published_at)
				select p.key, p.last_seq + g, 'test.filler', '{"kind":"system","id":"test"}', '{}', false, now()
				from projects p, generate_series(1, $1::int) g`, perProject},
			{`update projects set last_seq = last_seq + $1::int`, perProject},
			{`insert into events (seq, type, actor, payload, notify, published_at)
				select 0, 'test.filler', '{"kind":"system","id":"test"}', '{}', false, now()
				from generate_series(1, $1::int)`, ownerless},
		} {
			if _, err := database.Pool.Exec(ctx, step.statement, step.count); err != nil {
				t.Fatalf("write %d events of another type: %v", step.count, err)
			}
		}
		// An index-only scan skips the heap only for the pages the visibility map marks all-visible.
		if _, err := database.Pool.Exec(ctx, `vacuum (analyze) events`); err != nil {
			t.Fatalf("vacuum events: %v", err)
		}
	}
	read := func(size string) int64 {
		t.Helper()
		var plan string
		if err := database.Pool.QueryRow(ctx, "explain (analyze, buffers, format json) "+projectVisibilitiesStatement).Scan(&plan); err != nil {
			t.Fatalf("read the snapshot's plan at %s: %v", size, err)
		}
		var roots []struct {
			Plan snapshotPlanNode `json:"Plan"`
		}
		if err := json.Unmarshal([]byte(plan), &roots); err != nil {
			t.Fatalf("decode the snapshot's plan at %s: %v", size, err)
		}
		var indexPages, heapFetches int64
		var reads []string
		var walk func(snapshotPlanNode)
		walk = func(node snapshotPlanNode) {
			if node.Relation == "events" {
				indexPages += node.SharedHit + node.SharedRead - node.HeapFetches
				heapFetches += node.HeapFetches
				reads = append(reads, fmt.Sprintf("%s using %q, %d heap fetches", node.NodeType, node.Index, node.HeapFetches))
				if node.NodeType != "Index Only Scan" || node.Index != "events_project_visibility" {
					t.Errorf("at %s the snapshot reads events by %s using %q, want an index-only scan of events_project_visibility",
						size, node.NodeType, node.Index)
				}
			}
			for _, child := range node.Plans {
				walk(child)
			}
		}
		for _, root := range roots {
			walk(root.Plan)
		}
		if len(reads) == 0 {
			t.Fatalf("at %s the snapshot's plan reads no events: %s", size, plan)
		}

		rows, err := database.Pool.Query(ctx, visibilityEventsByOwner)
		if err != nil {
			t.Fatalf("read each project's newest visibility event by owner at %s: %v", size, err)
		}
		want := map[string]uint64{}
		var key string
		var id int64
		if _, err := pgx.ForEachRow(rows, []any{&key, &id}, func() error {
			want[key] = uint64(id)
			return nil
		}); err != nil {
			t.Fatalf("read each project's newest visibility event by owner at %s: %v", size, err)
		}
		snapshot, err := projectVisibilities(database.Pool)(ctx)
		if err != nil {
			t.Fatalf("read the boot snapshot at %s: %v", size, err)
		}
		got := map[string]uint64{}
		for _, project := range snapshot {
			got[project.Project] = project.EventID
		}
		if len(got) != len(want) || got["PP"] != want["PP"] || got["QQ"] != want["QQ"] || want["PP"] == 0 || want["QQ"] == 0 {
			t.Errorf("at %s the snapshot reads each project's newest visibility event as %v, want %v, the read by owner, each above 0", size, got, want)
		}
		if heapFetches > int64(len(want)) {
			t.Errorf("at %s the snapshot's reads of events fetched %d heap pages, want at most one for each of the %d projects", size, heapFetches, len(want))
		}
		t.Logf("at %s the snapshot reads events by %v, %d index pages, and answers %v", size, reads, indexPages, got)
		return indexPages
	}

	fill(500, 5_000)
	first := read("500 other events a project and 5,000 of no owner")
	fill(5_000, 50_000)
	second := read("5,500 other events a project and 55,000 of no owner")
	if second > first {
		t.Errorf("the snapshot's reads of events touched %d index pages at the first size and %d at the second: they grow with the log's other events", first, second)
	}
}

// snapshotSettingsStatement answers, in projectVisibilitiesStatement's columns, the isolation of
// its transaction, then whether the transaction is read only and its transaction_timeout,
// statement_timeout and lock_timeout in milliseconds.
const snapshotSettingsStatement = `
	select current_setting('transaction_isolation'),
		concat_ws(' ', current_setting('transaction_read_only'),
			(select setting from pg_settings where name = 'transaction_timeout'),
			(select setting from pg_settings where name = 'statement_timeout'),
			(select setting from pg_settings where name = 'lock_timeout')),
		0::bigint, '{}'::text[]`

// snapshotHeldSpan is how long the test holds events in access exclusive mode, as a migration's
// statement does, before it lets go: past a refusal at a 1 ms lock_timeout by far, so a read that
// waits for the table is still waiting when it ends.
const snapshotHeldSpan = 2 * time.Second

// snapshotRefusedWithin is the longest the snapshot may take to answer its refusal while events
// is held: a begin and one refused parse, with room for a slow test database.
const snapshotRefusedWithin = time.Second

// The boot snapshot's transaction holds its bounds before its read is parsed. Read in it, its
// settings are repeatable read, read only, transaction_timeout 4.5 s, statement_timeout 3.5 s and
// lock_timeout 1 ms (projectVisibilitiesBegin). While another transaction holds events in access
// exclusive mode, as a migration's statement does, the snapshot's parse of its read is refused at
// 55P03 within snapshotRefusedWithin and waits for nothing. Control: the snapshot begun with
// pgx's options alone (repeatable read, read only) reads none of those bounds, and waits for the
// table inside its transaction until its holder lets go.
func TestTheBootSnapshotsTransactionIsBoundBeforeItsReadIsParsed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)

	t.Run("its settings", func(t *testing.T) {
		read, err := readProjectVisibilities(ctx, database.Pool, snapshotSettingsStatement)
		if err != nil {
			t.Fatalf("read the snapshot transaction's settings: %v", err)
		}
		want := fmt.Sprintf("on %d %d 1", projectVisibilitiesTransactionTimeout.Milliseconds(), projectVisibilitiesStatementTimeout.Milliseconds())
		if len(read) != 1 || read[0].Project != "repeatable read" || read[0].Visibility != want {
			t.Errorf("the snapshot's transaction reads %+v, want repeatable read with read only, transaction_timeout, statement_timeout and lock_timeout %q", read, want)
		}
	})

	t.Run("events held as a migration holds it", func(t *testing.T) {
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if _, err := holder.Exec(ctx, `lock table events in access exclusive mode`); err != nil {
			t.Fatalf("hold events: %v", err)
		}
		type answer struct {
			err  error
			took time.Duration
		}
		answered := make(chan answer, 1)
		go func() {
			began := time.Now()
			_, err := projectVisibilities(database.Pool)(ctx)
			answered <- answer{err: err, took: time.Since(began)}
		}()
		got, inTime := testwait.Within(answered, snapshotHeldSpan)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if !inTime {
			got = testwait.Receive(t, "the snapshot once events was let go", answered)
			t.Errorf("the snapshot gave no answer within %s while events was held, and answered %v after %s once it was let go: its read waited for the table inside its transaction",
				snapshotHeldSpan, got.err, got.took)
			return
		}
		if store.ReadSQLState(got.err).Code() != "55P03" || got.took > snapshotRefusedWithin {
			t.Errorf("the snapshot answered %v after %s while events was held, want its read refused at 55P03 within %s", got.err, got.took, snapshotRefusedWithin)
		}
	})
}

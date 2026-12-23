package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// requestAskerVersion is the version of the migration this file tests.
const requestAskerVersion = 20261207090000

// requestAskerRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const requestAskerRelease = "the release whose request on a closed issue starts one next change"

// requestAskerColumn reads the person each request keeps, which only the migration adds.
const requestAskerColumn = `select person from defects order by id`

// ownWriteAskersRows reads each fenced status write of the daemon's that the migration's table
// holds, with who asked for it and its operation.
const ownWriteAskersRows = `select row(issue, reading_seq, status, requester, person, operation)::text from own_write_askers order by issue, reading_seq`

// The migration adds defects.person, the person who asked for a request of a person, which every
// row the upgrade finds holds empty: such a request names nobody, so any person's done ends it as
// before. Before it the column is not there. After it a request of a person takes a person, and
// the check refuses one on a request of the controller and on a production check's reason. It
// adds the table own_write_askers too, which is not there before it: each fenced status write of
// the daemon's with who asked for it, one row for each issue and reading, at a reading of a
// sequence, asked by a person, the controller, an architect or no one (the daemon's own write),
// naming a person only where a person asked, and naming its operation, which its checks and its
// key hold. The table keeps no time, so no row of it expires.
//
// Its way back is the rollback of its release to the release before it, run as the migration's
// header carries it. It prints the three lists a person keeps: each open request of a person with
// its asker, a request whose door named nobody among them and a withdrawn one left out; each
// request that no change carries yet, whoever asked, with its issue's phase and the status Dispatch
// shows, a carried one and a withdrawn one left out; and each issue whose merge read was pending,
// with its requester, its asker and its request. It deletes the rows the release before cannot
// read, the merge reads and the merge-unread notices, keeps every other row of the outbox and
// every row of defects, and drops the table own_write_askers and the column. Run a second time it
// fails nothing, prints the first and the third list empty and the kept requests again, which it
// keeps, and the server's notices that the table and the column are gone. The store then matches
// the schema without the request-asker migration, its dependent tree fence, and the tables whose
// triggers call the fence: shared_return_reports' fence and the blocker merge tables.
//
// The negative controls are the migration absent, where the check's refusals are taken and the
// test fails there, the way back without its delete of the merge reads, where the outbox still
// holds a merge read after it, and the way back without its drop of the table, where the store
// after it holds the table the release before lacks.
func TestTheMigrationOfTheRequestAsker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	// migrateWithoutRequestAsker applies every embedded migration but the request asker's, the tree
	// fence that depends on it and the two whose triggers call the fence. Where claimWordsPending
	// holds it leaves out the claim words' migrations too (idleReleaseRemovedVersion and above),
	// which drop tables the fence names, so a later Migrate applies them after the fence, as the
	// upgrade does; the schema the way back leaves, which runs no claim words' way back, holds them.
	migrateWithoutRequestAsker := func(t *testing.T, store *Store, claimWordsPending bool) {
		t.Helper()
		for _, migration := range all {
			if migration.Version == requestAskerVersion || migration.Version == treeFenceVersion ||
				migration.Version == sharedReturnReportsFenceVersion || migration.Version == blockerMergeReadsVersion ||
				(claimWordsPending && migration.Version >= idleReleaseRemovedVersion) {
				continue
			}
			if _, err := store.apply(t.Context(), migration); err != nil {
				t.Fatalf("apply %s without the request-asker migration: %v", migration.Name, err)
			}
		}
	}
	store := emptyStore(t)
	migrateWithoutRequestAsker(t, store, true)
	execAll(t, store, doneByChecksIssue("ACME-1", "ACME-1", "done", "todo", 2, 2),
		`insert into defects (issue, generation, kind, text, role, reported_at) values ('ACME-1', 2, 'request', 'found at the upgrade', 'person', now())`)
	if _, err := store.Pool().Exec(ctx, requestAskerColumn); err == nil {
		t.Fatalf("the requests keep their asker before the migration, want no such column")
	}
	if _, err := store.Pool().Exec(ctx, ownWriteAskersRows); err == nil || !strings.Contains(err.Error(), "own_write_askers") {
		t.Fatalf("reading the askers of own status writes before the migration = %v, want the table unknown", err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the request-asker migration: %v", err)
	}
	if got := rowsAsText(t, store, requestAskerColumn); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("the asker of the request the upgrade found = %q, want nobody", got)
	}
	execAll(t, store, `insert into defects (issue, generation, kind, text, role, person, reported_at)
		values ('ACME-1', 2, 'request', 'a person asked', 'person', 'a-person', now())`)
	for name, statement := range map[string]string{
		"a request of the controller": `insert into defects (issue, generation, kind, text, role, person, reported_at)
			values ('ACME-1', 2, 'request', 'the controller asked', 'controller', 'a-person', now())`,
		"a production check's reason": `insert into defects (issue, generation, kind, text, person, reported_at)
			values ('ACME-1', 2, 'production', 'the deploy failed', 'a-person', now())`,
	} {
		if _, err := store.Pool().Exec(ctx, statement); err == nil || !strings.Contains(err.Error(), "defects_person_check") {
			t.Fatalf("%s that names a person = %v, want it refused by defects_person_check", name, err)
		}
	}
	execAll(t, store, `insert into own_write_askers (issue, reading_seq, status, requester, operation) values ('ACME-1', 4, 'todo', 'controller', 'legion:set_status:ACME-1:k1')`,
		`insert into own_write_askers (issue, reading_seq, status, requester, person, operation) values ('ACME-1', 5, 'todo', 'person', 'operator', 'legion:set_status:ACME-1:k2')`,
		`insert into own_write_askers (issue, reading_seq, status, requester, operation) values ('ACME-1', 6, 'in_progress', '', 'legion:outbox:7')`)
	if got, want := rowsAsText(t, store, ownWriteAskersRows), []string{`(ACME-1,4,todo,controller,"",legion:set_status:ACME-1:k1)`,
		"(ACME-1,5,todo,person,operator,legion:set_status:ACME-1:k2)", `(ACME-1,6,in_progress,"","",legion:outbox:7)`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the askers after the migration = %q, want %q", got, want)
	}
	for name, refusal := range map[string]struct{ statement, constraint string }{
		"a second asker at one reading": {`insert into own_write_askers (issue, reading_seq, status, requester, operation) values ('ACME-1', 4, 'backlog', 'architect', 'legion:rerun_child:ACME-1:k3')`,
			"own_write_askers_pkey"},
		"an asker at no reading": {`insert into own_write_askers (issue, reading_seq, status, requester, operation) values ('ACME-2', 0, 'todo', 'controller', 'legion:set_status:ACME-2:k4')`,
			"own_write_askers_reading_seq_check"},
		"an asker of no requester's role": {`insert into own_write_askers (issue, reading_seq, status, requester, operation) values ('ACME-2', 3, 'todo', 'reviewer', 'legion:set_status:ACME-2:k5')`,
			"own_write_askers_requester_check"},
		"a person named on no person's request": {`insert into own_write_askers (issue, reading_seq, status, requester, person, operation) values ('ACME-2', 3, 'todo', 'controller', 'operator', 'legion:set_status:ACME-2:k6')`,
			"own_write_askers_person_check"},
		"a write of no operation": {`insert into own_write_askers (issue, reading_seq, status, requester, operation) values ('ACME-2', 3, 'todo', 'controller', '')`,
			"own_write_askers_operation_check"},
		"a write landed at its own reading": {`insert into own_write_askers (issue, reading_seq, status, requester, operation, landed_seq) values ('ACME-2', 3, 'todo', 'controller', 'legion:set_status:ACME-2:k7', 3)`,
			"own_write_askers_landed_seq_check"},
	} {
		if _, err := store.Pool().Exec(ctx, refusal.statement); err == nil || !strings.Contains(err.Error(), refusal.constraint) {
			t.Fatalf("%s = %v, want it refused by %s", name, err, refusal.constraint)
		}
	}
	if _, err := store.Pool().Exec(ctx, `select recorded_at from own_write_askers`); err == nil {
		t.Fatal("own_write_askers keeps a time, want none: no row of it may expire")
	}

	block := wayBackOf(t, requestAskerVersion, requestAskerRelease)
	lines := strings.Split(strings.TrimSpace(block), "\n")
	if len(lines) < 3 || lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %s is not one transaction:\n%s", requestAskerRelease, block)
	}

	t.Run("its way back", func(t *testing.T) {
		store := emptyStore(t)
		if _, err := store.Migrate(t.Context()); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		// A release rollback removes the fence, after the triggers that call it, before dropping
		// the table it protects.
		execAll(t, store, wayBackOf(t, blockerMergeReadsVersion, "the release that ends code waits after all planned merges"),
			wayBackOf(t, sharedReturnReportsFenceVersion, "the write fence on shared_return_reports"),
			wayBackOf(t, treeFenceVersion, "the tree write fence"))
		notice := func(kind, noticeKind string) string {
			return `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('` + kind + `', 'ACME-1', '{"kind": "` + noticeKind + `"}', 0, now(), '')`
		}
		execAll(t, store, doneByChecksIssue("ACME-1", "ACME-1", "done", "todo", 2, 2), doneByChecksIssue("ACME-2", "ACME-2", "done", "todo", 2, 2),
			`insert into defects (issue, generation, kind, text, role, person, reported_at)
				values ('ACME-1', 2, 'request', 'the export drops its header', 'person', 'a-person', now())`,
			`insert into defects (issue, generation, kind, text, role, person, reported_at, withdrawn_at, withdraw_reason)
				values ('ACME-1', 2, 'request', 'a withdrawn request', 'person', 'b-person', now(), now(), 'closed_by_person')`,
			`insert into defects (issue, generation, kind, text, role, reported_at)
				values ('ACME-1', 2, 'request', 'a request of the listing', 'person', now())`,
			`insert into defects (issue, generation, kind, text, role, reported_at)
				values ('ACME-1', 2, 'request', 'a request of the controller', 'controller', now())`,
			`insert into defects (issue, generation, kind, text, role, reported_at, carried_by)
				values ('ACME-1', 2, 'request', 'a carried request', 'controller', now(), 3)`,
			`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('merge_read', 'ACME-1', '{"issue": "ACME-1", "generation": 2, "requester": "person", "request": "todo of c-person", "person": "c-person"}', 0, now(), '')`,
			`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('merge_read', 'ACME-2', '{"issue": "ACME-2", "generation": 2, "requester": "controller", "request": "set_status todo", "toldAt": "2026-11-29T00:00:00Z"}', 0, now(), '')`,
			notice("notice", "merge-unread"), notice("controller_notice", "merge-unread"), notice("notice", "worker-died"),
			`insert into own_write_askers (issue, reading_seq, status, requester, operation) values ('ACME-1', 2, 'todo', 'controller', 'legion:set_status:ACME-1:k1')`)
		const defects = `select row(id, issue, kind, text, role, reported_at, withdrawn_at, withdraw_reason)::text from defects order by id`
		keptDefects := rowsAsText(t, store, defects)

		notices, err := openWayBackConn(t, store).run(t, block, "")
		if err != nil {
			t.Fatalf("run the way back: %v", err)
		}
		if len(notices) != 3 {
			t.Fatalf("the way back printed %q, want its three lists", notices)
		}
		requests := notices[0]
		for _, want := range []string{"open requests of a person: ", `"person":"a-person"`, "the export drops its header", `"person":""`, "a request of the listing"} {
			if !strings.Contains(requests, want) {
				t.Fatalf("the list of open requests = %q, want it to hold %s", requests, want)
			}
		}
		if strings.Contains(requests, "a withdrawn request") || strings.Contains(requests, "a request of the controller") {
			t.Fatalf("the list of open requests = %q, which names a withdrawn request or one of the controller", requests)
		}
		kept := notices[1]
		for _, want := range []string{"kept requests: ", "the export drops its header", "a request of the listing", "a request of the controller", `"role":"controller"`,
			`"phase":"done"`, `"shows":`} {
			if !strings.Contains(kept, want) {
				t.Fatalf("the list of kept requests = %q, want it to hold %s", kept, want)
			}
		}
		if strings.Contains(kept, "a withdrawn request") || strings.Contains(kept, "a carried request") {
			t.Fatalf("the list of kept requests = %q, which names a withdrawn request or one a change carries", kept)
		}
		reads := notices[2]
		for _, want := range []string{"pending merge reads: ", `"issue":"ACME-1"`, `"person":"c-person"`, `"issue":"ACME-2"`, `"requester":"controller"`,
			`"request":"set_status todo"`} {
			if !strings.Contains(reads, want) {
				t.Fatalf("the list of pending merge reads = %q, want it to hold %s", reads, want)
			}
		}
		if got := rowsAsText(t, store, `select kind || ' ' || coalesce(payload->>'kind', '') from outbox order by id`); !slices.Equal(got, []string{"notice worker-died"}) {
			t.Fatalf("the outbox after the way back = %v, want the worker-died notice alone: the merge reads and the merge-unread notices go", got)
		}
		if got := rowsAsText(t, store, defects); !reflect.DeepEqual(got, keptDefects) {
			t.Fatalf("the defects after the way back = %v, want every row as it was: %v", got, keptDefects)
		}
		if _, err := store.Pool().Exec(t.Context(), requestAskerColumn); err == nil {
			t.Fatalf("the requests keep their asker after the way back, want the column dropped")
		}
		if _, err := store.Pool().Exec(t.Context(), ownWriteAskersRows); err == nil {
			t.Fatalf("the askers of own status writes stand after the way back, want the table dropped")
		}

		// Run again, the drop of a table and of a column that are gone prints the server's own
		// notice that it skips each.
		again, err := openWayBackConn(t, store).run(t, block, "")
		if err != nil {
			t.Fatalf("run the way back a second time: %v", err)
		}
		if len(again) != 5 || again[0] != "open requests of a person: []" || again[1] != kept || again[2] != "pending merge reads: []" ||
			!strings.Contains(again[3], `table "own_write_askers" does not exist, skipping`) ||
			!strings.Contains(again[4], `column "person" of relation "defects" does not exist, skipping`) {
			t.Fatalf("the way back run again printed %q, want the first and the third list empty, the kept requests as before and the two skipped drops", again)
		}
		released := emptyStore(t)
		migrateWithoutRequestAsker(t, released, false)
		if got, want := schemaShape(t, store), schemaShape(t, released); !reflect.DeepEqual(got, want) {
			extra, missing := shapeDiff(got, want)
			t.Fatalf("the store after the way back is not the schema without the request-asker migration:\nit holds besides: %q\nit lacks: %q", extra, missing)
		}
	})
}

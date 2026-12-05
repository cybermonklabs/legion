package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// requestAskerVersion is the version of the migration this file tests, so each test can migrate
// through everything before it whatever lands beside it.
const requestAskerVersion = 20261205184157

// requestAskerRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const requestAskerRelease = "the release whose request on a closed issue starts one next change"

// requestAskerColumn reads the person each request keeps, which only the migration adds.
const requestAskerColumn = `select person from defects order by id`

// The migration adds defects.person, the person who asked for a request of a person, which every
// row the upgrade finds holds empty: such a request names nobody, so any person's done ends it as
// before. Before it the column is not there. After it a request of a person takes a person, and
// the check refuses one on a request of the controller and on a production check's reason.
//
// Its way back is the rollback of its release to the release before it, run as the migration's
// header carries it. It prints the three lists a person keeps: each open request of a person with
// its asker, a request whose door named nobody among them and a withdrawn one left out; each
// request that no change carries yet, whoever asked, with its issue's phase and the status Dispatch
// shows, a carried one and a withdrawn one left out; and each issue whose merge read was pending,
// with its requester, its asker and its request. It deletes the rows the release before cannot
// read, the merge reads and the merge-unread notices, keeps every other row of the outbox and
// every row of defects, and drops the column. Run a second time it fails nothing, prints the first
// and the third list empty and the kept requests again, which it keeps. The store is then exactly
// the store the release before migrated, which is the store that release boots on.
//
// The negative controls are the migration absent, where the check's refusals are taken and the
// test fails there, and the way back without its delete of the merge reads, where the outbox still
// holds a merge read after it.
func TestTheMigrationOfTheRequestAsker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := emptyStore(t)
	migrateThrough(t, store, requestAskerVersion-1)
	execAll(t, store, doneByChecksIssue("ACME-1", "ACME-1", "done", "todo", 2, 2),
		`insert into defects (issue, generation, kind, text, role, reported_at) values ('ACME-1', 2, 'request', 'found at the upgrade', 'person', now())`)
	if _, err := store.Pool().Exec(ctx, requestAskerColumn); err == nil {
		t.Fatalf("the requests keep their asker before the migration, want no such column")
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
			notice("notice", "merge-unread"), notice("controller_notice", "merge-unread"), notice("notice", "worker-died"))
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

		// Run again, the drop of a column that is gone prints the server's own notice that it skips it.
		again, err := openWayBackConn(t, store).run(t, block, "")
		if err != nil {
			t.Fatalf("run the way back a second time: %v", err)
		}
		if len(again) != 4 || again[0] != "open requests of a person: []" || again[1] != kept || again[2] != "pending merge reads: []" ||
			!strings.Contains(again[3], `column "person" of relation "defects" does not exist, skipping`) {
			t.Fatalf("the way back run again printed %q, want the first and the third list empty, the kept requests as before and the skipped drop", again)
		}
		released := emptyStore(t)
		migrateThrough(t, released, requestAskerVersion-1)
		if got, want := schemaShape(t, store), schemaShape(t, released); !reflect.DeepEqual(got, want) {
			extra, missing := shapeDiff(got, want)
			t.Fatalf("the store after the way back is not the store the release before migrated:\nit holds besides: %q\nit lacks: %q", extra, missing)
		}
	})
}

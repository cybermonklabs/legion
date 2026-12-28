package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// laterMigrations are files that a release after this one can have. A trigger on issues runs each with the rights of the
// request that writes. stands is there before the run. A file that opens its own table to dispatch_open needs nothing of
// the runner, so it has no control.
var laterMigrations = []struct {
	name, stands, file string
	withoutControl     bool
}{
	{name: "a function that dispatch_app alone may run", file: `
		create function public.later_word(title text) returns text language sql immutable as 'select lower(title)';
		revoke all on function public.later_word(text) from public;
		grant execute on function public.later_word(text) to dispatch_app;
		create function public.later_step() returns trigger language plpgsql as $$ begin perform public.later_word(new.title); return new; end $$;
		create trigger later_step after insert or update on public.issues for each row execute function public.later_step();`},
	{name: "a right on one new column", stands: `
		create table public.later_notes (id integer primary key);
		revoke all on public.later_notes from dispatch_app;
		grant select (id) on public.later_notes to dispatch_app;`, file: `
		alter table public.later_notes add column word text;
		grant select (word) on public.later_notes to dispatch_app;
		create function public.later_step() returns trigger language plpgsql as $$ begin perform word from public.later_notes where id = 1; return new; end $$;
		create trigger later_step after insert or update on public.issues for each row execute function public.later_step();`},
	{name: "a table with row security that opens itself", withoutControl: true, file: laterTable + `
		create policy dispatch_open_role on public.later_saves to dispatch_open using (true) with check (true);`},
	{name: "a table with row security that the runner has to open", file: laterTable},
}

const laterTable = `
	create table public.later_saves (title text);
	alter table public.later_saves enable row level security;
	create policy later_rule on public.later_saves to dispatch_app using (true) with check (true);
	create function public.later_step() returns trigger language plpgsql as $$ begin insert into public.later_saves values (new.title); return new; end $$;
	create trigger later_step after insert or update on public.issues for each row execute function public.later_step();`

// TestAServerSavesBetweenTwoLaterMigrations: a server of this build works as dispatch_open, and goes on while a later
// release migrates. The second file waits, so the saves come before the end of the run. In the control the rights are made
// equal at that end alone.
func TestAServerSavesBetweenTwoLaterMigrations(t *testing.T) {
	t.Parallel()
	for _, later := range laterMigrations {
		t.Run(later.name, func(t *testing.T) {
			t.Parallel()
			saveBetweenLaterMigrations(t, later.stands, later.file, false)
		})
		if !later.withoutControl {
			t.Run("control: "+later.name, func(t *testing.T) {
				t.Parallel()
				saveBetweenLaterMigrations(t, later.stands, later.file, true)
			})
		}
	}
}

func saveBetweenLaterMigrations(t *testing.T, stands, file string, equalAtTheEnd bool) {
	t.Helper()
	_, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	storetest.AsReleased(t, database)
	server := newPublicPairAsItStands(t, deps, database).request
	var roles storetest.RequestRoles
	send := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		request := newDispatchRequest(t, http.MethodPost, path, body, "alice")
		return server.serve(t, request.WithContext(roles.Watch(request.Context(), "POST "+path)))
	}
	saved := func(what, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		response := send(path, body)
		requireTaken(t, what, response, http.StatusCreated)
		return response
	}
	saved("make the project", "/api/v1/projects", map[string]any{"key": "LATER", "name": "Later"})
	issue := map[string]any{"project": "LATER", "title": "Saved between two migrations", "force": true}

	run := func(files map[string]string) error {
		set := fstest.MapFS{}
		for name, text := range files {
			set[name+".up.sql"] = &fstest.MapFile{Data: []byte(text)}
		}
		_, err := database.MigrateVersions(store.WithSystemWork(context.WithoutCancel(t.Context())), set, nil)
		return err
	}
	if stands != "" {
		if err := run(map[string]string{"20991231000001_later_stands": stands}); err != nil {
			t.Fatal(err)
		}
	}
	const makesEqual = "public.dispatch_equal_request_roles()"
	var function string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::regprocedure)`, makesEqual).Scan(&function); err != nil {
		t.Fatal(err)
	}
	if equalAtTheEnd {
		seedExec(t, database, "keep the roles apart", `create or replace function `+makesEqual+` returns void language sql as 'select'`)
	}
	seedExec(t, database, "hold the second file back", `create table public.later_gate (closed boolean)`)
	seedExec(t, database, "close its gate", `insert into public.later_gate values (true)`)
	done := make(chan error, 1)
	go func() {
		done <- run(map[string]string{
			"20991231000002_later_first": file,
			"20991231000003_later_second": `do $$ begin while exists (select from public.later_gate) loop perform pg_sleep(0.02); end loop; end $$;
				drop table public.later_gate; grant select on public.issues to dispatch_app;`,
		})
	}()
	testwait.Eventually(t, "the first file to be committed", func() bool {
		return countRows(t, database, `select count(*) from schema_migrations where version = 20991231000002`) == 1
	})

	if equalAtTheEnd {
		if response := send("/api/v1/issues", issue); response.Code < http.StatusInternalServerError {
			t.Errorf("before the rights are equal the save answers %d %s, want it to fail", response.Code, response.Body)
		}
		seedExec(t, database, "make the roles equal again", function)
	} else {
		key := decodeBody[model.Issue](t, saved("save an issue", "/api/v1/issues", issue)).Key
		saved("save a comment", "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Saved too."})
		saved("save a document", "/api/v1/issues/"+key+"/artifacts", map[string]any{"name": "notes.md", "content": "# Notes\n"})
		roles.Require(t, "between two later migrations", store.OpenRole)
	}
	seedExec(t, database, "open the gate", `delete from public.later_gate`)
	if err := testwait.Receive(t, "the run to end", done); err != nil {
		t.Fatalf("the run of the later files returned %v", err)
	}
	saved("save an issue after the run", "/api/v1/issues", issue)
	server.awaitWork(t)
}

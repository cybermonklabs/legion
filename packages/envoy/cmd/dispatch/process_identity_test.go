package main

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// poolIdentityLine is a `dispatch: pool session identity` line of a process's output, with the
// pool, instance and capabilities it reports.
var poolIdentityLine = regexp.MustCompile(`msg="dispatch: pool session identity" pool=(\S+) instance=(\S+) capabilities=(\S*)`)

// A served process has one identity, made before it connected: its registry row's instance is the
// instance its document service names its listener session by (dispatch-listener <instance>), and
// every pool it holds at boot reports that instance and the built-in capability restore-events in
// its log (`dispatch: pool session identity`), since another session's custom settings are not
// visible through pg_stat_activity. Each transaction that names itself under the test hooks, an
// issue PATCH's and a settlement's, is named `<name> <instance>` while it waits on the issue's lock.
// A subcommand run through runSubcommand with an identity carries it on its connection: versions
// reads the version table behind a view that refuses any other session, and is refused with
// another identity.
func TestAServedProcessHasOneIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})

	var instance string
	if err := database.Pool.QueryRow(ctx, `select instance::text from server_processes`).Scan(&instance); err != nil {
		t.Fatalf("read the process's one registry row: %v", err)
	}
	listener := testwait.Until(t, "the process's listener session (dispatch-listener <instance>)", func() ([]string, bool) {
		rows, err := database.Pool.Query(ctx, `select application_name from pg_stat_activity
			where datname = current_database() and application_name like $1`, docs.ListenerApplicationPrefix+"%")
		if err != nil {
			t.Fatalf("read the listener sessions: %v", err)
		}
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("read a listener session: %v", err)
			}
			names = append(names, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the listener sessions: %v", err)
		}
		return names, len(names) > 0
	})
	if len(listener) != 1 || listener[0] != docs.ListenerApplicationPrefix+instance {
		t.Errorf("the listener sessions are %q, want one, %q: the document service runs under another id than the registry row's", listener, docs.ListenerApplicationPrefix+instance)
	}

	lines := poolIdentityLine.FindAllStringSubmatch(process.Output.String(), -1)
	if len(lines) == 0 {
		t.Errorf("the process logged no `dispatch: pool session identity` line")
	}
	pools := map[string]bool{}
	for _, line := range lines {
		if pools[line[1]] {
			t.Errorf("the process logged the session identity of pool %s twice", line[1])
		}
		pools[line[1]] = true
		if line[2] != instance || line[3] != "restore-events" {
			t.Errorf("pool %s reports instance %s and capabilities %q, want the registry row's %s and %q", line[1], line[2], line[3], instance, "restore-events")
		}
	}

	key, artifactID := process.createIssue(t)
	process.editOwingSettlement(t, database, artifactID)
	holder := lockIssue(t, database, key)
	go func() {
		// Its answer is not this test's.
		_, _ = process.renameIssue(key, "Renamed")
	}()
	named := func(what, name string) {
		t.Helper()
		pid := storetest.WaitForSessionBehind(t, database, holder, name, store.OwnerLockStatement)
		var got string
		if err := database.Pool.QueryRow(ctx, `select application_name from pg_stat_activity where pid = $1`, pid).Scan(&got); err != nil {
			t.Fatalf("read the application_name of %s: %v", what, err)
		}
		if want := name + " " + instance; got != want {
			t.Errorf("%s is named %q in pg_stat_activity, want %q", what, got, want)
		}
	}
	named("the issue PATCH's transaction", api.IssuePatchApplicationName)
	named("the settlement's transaction", docs.SettlementApplicationName)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}

	t.Run("a subcommand", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		identity := newProcessIdentity()
		for _, statement := range []string{
			`create function process_identity_test_guard() returns boolean language plpgsql volatile as $$
			begin
				if current_setting('dispatch.instance', true) is distinct from '` + identity.Instance + `'
					or current_setting('dispatch.capabilities', true) is distinct from 'restore-events' then
					raise exception 'this session carries dispatch.instance % and dispatch.capabilities %',
						current_setting('dispatch.instance', true), current_setting('dispatch.capabilities', true);
				end if;
				return true;
			end $$`,
			`alter table schema_migrations rename to process_identity_test_versions`,
			`create view schema_migrations as select * from process_identity_test_versions where process_identity_test_guard()`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("put schema_migrations behind a view only the identity reads: %v", err)
			}
		}
		env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
		var stdout, stderr bytes.Buffer
		if code := runSubcommand(ctx, newProcessIdentity(), []string{"versions"}, env, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "this session carries dispatch.instance") {
			t.Fatalf("control: versions with another identity exited %d, want 2 and the view's refusal:\nstdout: %s\nstderr: %s", code, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := runSubcommand(ctx, identity, []string{"versions"}, env, &stdout, &stderr); code != 0 {
			t.Errorf("versions with the identity the view reads exited %d, want 0:\nstdout: %s\nstderr: %s", code, stdout.String(), stderr.String())
		}
	})
}

package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheServerRefusesToStartWhereTheRequestRoleHoldsAnOwnersPrivileges(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want string
		inherited  bool
	}{
		{"it owns a relation", "owns 1 relations of schema public", false},
		{"it inherits a relation's owner", "inherits ownership of 1 relations of schema public", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			owner := "dispatch_app"
			if row.inherited {
				owner = pgx.Identifier{strings.ToLower(uniqueProjectKey(t, "boot_owner_"))}.Sanitize()
				migrateSQL(t, database, `create role `+owner+` nologin nosuperuser nobypassrls`)
				t.Cleanup(func() {
					if _, err := database.Pool.Exec(context.Background(), `drop owned by `+owner+`; drop role `+owner); err != nil {
						t.Errorf("drop the role dispatch_app inherited: %v", err)
					}
				})
				migrateSQL(t, database, `grant `+owner+` to dispatch_app with inherit true, set false`)
			}
			migrateSQL(t, database, `create table public.boot_owned (id int)`)
			migrateSQL(t, database, `alter table public.boot_owned owner to `+owner)
			process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{})
			process.WaitExit(t, "its refused start")
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.logged("open the request pool; refusing to start", row.want) {
				t.Fatalf("Dispatch exited %d, want 1 and a refusal that says %q:\n%s", code, row.want, process.Output.String())
			}
		})
	}
}

func TestTheServerRefusesToServeRequestsOnTheOwnersStore(t *testing.T) {
	t.Parallel()
	owner := storetest.Open(t)
	if err := requireRequestStore(storetest.Request(t, owner)); err != nil {
		t.Errorf("the request store is refused: %v", err)
	}
	for name, served := range map[string]*store.Store{"the owner's store": owner, "no store": nil} {
		if err := requireRequestStore(served); err == nil {
			t.Errorf("%s may serve requests, want a refusal: row security does not hold it", name)
		}
	}
}

const (
	startStoreEnv      = "DISPATCH_TEST_START_STORE"
	startRequestsStore = "requests"
	startOwnersStore   = "owner"
	startGaveAPIStore  = "test: the start gave the API its store"
)

// startWithStore runs the server's start through the step that gives the API its store, in a process of its own since a
// refusal ends the process. Under startOwnersStore the owner's store stands where the start opened the request store.
func startWithStore(served string) {
	startup := prepareStartup()
	startup.connectMessageBus()
	startup.listenWhileStarting()
	startup.openDatabase()
	if served == startOwnersStore {
		startup.requests = startup.database
	}
	startup.prepareServices()
	startup.prepareServiceTokens()
	startup.configureRuntime()
	slog.Info(startGaveAPIStore)
}

func TestTheServerRefusesToStartOnTheOwnersStore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		served, logged string
		code           int
	}{
		{startRequestsStore, startGaveAPIStore, 0},
		{startOwnersStore, "check the store the API serves requests on; refusing to start", 1},
	} {
		t.Run(row.served, func(t *testing.T) {
			process := startDispatchProcessWith(t, databaseURLOf(t, storetest.Open(t)), dispatchOptions{
				Binary: dispatchCopy(t), Env: map[string]string{startStoreEnv: row.served},
			})
			process.WaitExit(t, "its start")
			if code := process.Cmd.ProcessState.ExitCode(); code != row.code || !process.logged(row.logged) {
				t.Fatalf("a start on the %s store exited %d, want %d and %q:\n%s", row.served, code, row.code, row.logged, process.Output.String())
			}
		})
	}
}

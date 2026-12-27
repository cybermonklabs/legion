package main

import (
	"context"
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

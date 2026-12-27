package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func TestPutArchitectureSourceWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
			t.Parallel()
			holdWriterBehindOwnerLock(t, "putArchitectureSource", sourceOwnerWindow(t, true, false, existing))
		})
	}
}

func TestDeleteArchitectureSourceWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	holdWriterBehindOwnerLock(t, "deleteArchitectureSource", sourceOwnerWindow(t, true, true, true))
}

func TestPutSpecSourceWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
			t.Parallel()
			holdWriterBehindOwnerLock(t, "putSpecSource", sourceOwnerWindow(t, false, false, existing))
		})
	}
}

func TestDeleteSpecSourceWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	holdWriterBehindOwnerLock(t, "deleteSpecSource", sourceOwnerWindow(t, false, true, true))
}

func sourceOwnerWindow(t *testing.T, architecture, deleting, existing bool) lockedItemWrite {
	t.Helper()
	handler, database, deps := newTestServer(t, architectureAppOptions(t, specSourceFake("acme/app")))
	createReferenceAPIProject(t, handler, "CORE")
	path, table, eventType := specSourcePath("CORE", "acme/app"), "spec_sources", "settings.spec_source.updated"
	events := specSourceEvents
	if architecture {
		path, table, eventType = sourcePath("CORE", "acme/app"), "architecture_sources", "settings.architecture_source.updated"
		events = sourceEvents
	}
	if existing {
		response := dispatchRequest(t, handler, http.MethodPut, path, map[string]string{"branch": "main"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("seed %s: status=%d body=%s", table, response.Code, response.Body.String())
		}
	}
	callHandler, pid := oneConnectionHandler(t, deps)
	awaitSettledDocuments(t, database)
	baseline := events(t, database)
	method, branch, status := http.MethodPut, "release", http.StatusOK
	var input any = map[string]string{"branch": branch}
	if deleting {
		method, branch, status, input = http.MethodDelete, "main", http.StatusNoContent, nil
	}
	var response *httptest.ResponseRecorder
	return lockedItemWrite{
		database: database,
		owner:    store.ProjectOwner("CORE"),
		pid:      pid,
		writes:   table + " and " + eventType,
		call: func() string {
			response = dispatchRequest(t, callHandler, method, path, input, "alice")
			return fmt.Sprintf("status=%d body=%s", response.Code, response.Body.String())
		},
		meanwhile: func(t *testing.T, holder pgx.Tx) {
			requireSourceWindowWithoutXID(t, holder, pid)
		},
		wrote: func(t *testing.T) {
			if response.Code != status {
				t.Fatalf("write %s after owner release: status=%d body=%s, want %d", table, response.Code, response.Body.String(), status)
			}
			var count int
			var storedBranch string
			if err := database.Pool.QueryRow(t.Context(), "select count(*), coalesce(min(branch), '') from "+table+" where project_key = 'CORE' and repo = 'acme/app'").Scan(&count, &storedBranch); err != nil {
				t.Fatalf("read %s after owner release: %v", table, err)
			}
			wantCount, wantBranch := 1, branch
			if deleting {
				wantCount, wantBranch = 0, ""
			}
			if count != wantCount || storedBranch != wantBranch {
				t.Fatalf("%s has %d rows on %q, want %d on %q", table, count, storedBranch, wantCount, wantBranch)
			}
			want := append(slices.Clone(baseline), fmt.Sprintf("CORE acme/app@%s deleted=%t by alice", branch, deleting))
			if got := events(t, database); !slices.Equal(got, want) {
				t.Fatalf("%s events = %v, want %v", eventType, got, want)
			}
		},
	}
}

func requireSourceWindowWithoutXID(t *testing.T, holder pgx.Tx, pid uint32) {
	t.Helper()
	var xid *string
	var granted, target bool
	var held int
	if err := holder.QueryRow(context.Background(), `
		select a.backend_xid::text, exists (
			select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'transactionid' and l.granted
		), (select count(*) from pg_locks l where l.pid = pg_backend_pid() and l.locktype = 'advisory' and l.granted`+advisorystore.WithoutRequestKeyHolder+`),
		exists (
			select 1 from pg_locks h join pg_locks w
			  on w.locktype = h.locktype and w.database = h.database
			 and w.classid = h.classid and w.objid = h.objid and w.objsubid = h.objsubid
			where h.pid = pg_backend_pid() and h.locktype = 'advisory' and h.granted
			  and h.mode = 'ExclusiveLock' and h.classid = ($2::bigint & 4294967295)::oid
			  and h.objid = (hashtext('project:CORE')::bigint & 4294967295)::oid and h.objsubid = 2
			  and h.database = (select oid from pg_database where datname = current_database())
			  and w.pid = a.pid and not w.granted
		)
		from pg_stat_activity a where a.pid = $1 and a.datname = current_database()
	`, pid, store.OwnerLockNamespace).Scan(&xid, &granted, &held, &target); err != nil {
		t.Fatalf("read operation backend %d in this database: %v", pid, err)
	}
	if xid != nil || granted {
		t.Fatalf("operation backend %d waits with backend_xid=%v granted transactionid=%t, want neither", pid, xid, granted)
	}
	if held != 1 || !target {
		t.Fatalf("operation backend %d target project wait=%t, holder advisory locks=%d, want only project:CORE", pid, target, held)
	}
}

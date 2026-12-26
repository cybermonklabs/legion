package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *backlinkRelayRig) retried() int {
	r.retries.Lock()
	defer r.retries.Unlock()
	return len(r.retries.attempts)
}

// TestADroppedFunctionOfTheStoredReadSendsReadsToTheLiveCount holds a process that holds its
// definition and keeps it current with its identity loop (refs.RunBacklinkIdentity), which no
// fallback tick wakes but the check's own, to each function the stored read calls being dropped:
// the keys function, G2's and the fingerprint function, each in a database of its own, over an
// issue whose stored count is one below its live count, a cite the worker has not counted.
//
//   - The issue read first: once the function is dropped, the next issue read, on a connection
//     where the read before it prepared its row statement, fails, and the process holds no
//     definition with no refresh called by hand; the next issue read answers the live count, and
//     the next backlink_count subscription's first frame null, for no definition.
//   - The function made again: the next fallback tick registers the definition again, and the
//     issue read answers the stored count.
//   - The subscription first: once the function is dropped again, the next subscription's stored
//     read fails and the relay tries again, finds the process holding no definition, and sends the
//     first frame null; the issue read answers the live count, and once the function is made again
//     the next fallback tick turns the stored read on.
//   - The issue read on fresh connections, by each of two readers: alice, who sees every row while
//     no project is private, so her read prepares the plain row statement, and carol, a restricted
//     member ACME's access list names, who does not, so her read prepares the row statement that
//     binds her visibility. For each, once the function is dropped again and the pool's idle
//     connections are closed, the reader's next issue read prepares its row statement again, which
//     fails before any row is read, and the process holds no definition; the reader's next issue
//     read answers the live count, and once the function is made again the next fallback tick
//     turns the stored read on.
func TestADroppedFunctionOfTheStoredReadSendsReadsToTheLiveCount(t *testing.T) {
	t.Parallel()
	var called []string
	refs.WithStoredBacklinkCount(func(column string) string {
		for _, function := range namedFunctions(sqlTokens(column)) {
			if function.schema == "public" {
				called = append(called, function.name)
			}
		}
		return ""
	})
	for _, prefix := range []string{"issue_backlink_count_keys_", "issue_backlink_count_catalog_rows_", "issue_backlink_count_fingerprint_of"} {
		t.Run(strings.TrimSuffix(prefix, "_"), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newBacklinkRelayRig(t, testServerOptions{})
			createReferenceAPIProject(t, rig.handler, "ACME")
			const restricted = "carol@example.com"
			seedMember(t, rig.database, rig.served.deps, restricted, "restricted", "ACME")
			target := rig.issue(t, "ACME", "Counted target", nil)
			host := rig.issue(t, "ACME", "Discussion host", nil)
			rig.cite(t, host, target)
			rig.settle(t)
			rig.cite(t, host, target)
			live := refstest.BacklinkCount(t, rig.database.Pool, target, nil)

			var signature, definition string
			var functions int
			if err := rig.database.Pool.QueryRow(ctx, `
				select p.oid::regprocedure::text, pg_catalog.pg_get_functiondef(p.oid), pg_catalog.count(*) over ()
				from pg_catalog.pg_proc p
				where p.pronamespace = 'public'::regnamespace and pg_catalog.starts_with(p.proname, $1)
					and p.proname = any($2::text[])`, prefix, called).Scan(&signature, &definition, &functions); err != nil {
				t.Fatalf("read the stored reader's function named %s...: %v", prefix, err)
			}
			if functions != 1 {
				t.Fatalf("the stored reader calls %d functions named %s..., want one", functions, prefix)
			}

			loop, stop := context.WithCancel(ctx)
			fallback := make(chan time.Time)
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				refs.RunBacklinkIdentity(loop, rig.identity, nil, fallback)
			}()
			testcleanup.Add(t, func() {
				stop()
				<-stopped
			})

			exec := func(what, statement string) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			read := func(login string) *httptest.ResponseRecorder {
				t.Helper()
				return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+target, nil, login)
			}
			requireCount := func(login string, want int, what string) {
				t.Helper()
				response := read(login)
				var answer struct {
					ReferencedByCount *int `json:"referenced_by_count"`
				}
				if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil || answer.ReferencedByCount == nil || *answer.ReferencedByCount != want {
					t.Fatalf("%s, %s's issue read of %s answers %d with the count %v, want 200 and %d: %s",
						what, login, target, response.Code, answer.ReferencedByCount, want, cutBody(response.Body.String()))
				}
			}
			holdsNone := func(what string) {
				t.Helper()
				testwait.Until(t, what, func() (bool, bool) {
					_, holds := rig.identity.Current()
					return holds, !holds
				})
			}
			remake := func(login, what string) {
				t.Helper()
				exec("make "+signature+" again", definition)
				select {
				case fallback <- time.Now():
				case <-testwait.Context(t).Done():
					t.Fatal("the identity loop never took the fallback tick")
				}
				testwait.Until(t, "the fallback tick to register the definition again", func() (bool, bool) {
					_, holds := rig.identity.Current()
					return holds, holds
				})
				requireCount(login, live-1, what)
			}
			client := rig.dialBuild(t, "dev", asUser("alice"))

			requireCount("alice", live-1, "before the drop")
			exec("drop "+signature, "drop function "+signature)
			if failed := read("alice"); failed.Code != http.StatusInternalServerError {
				t.Fatalf("the issue read of %s right after the drop of %s answers %d, want 500: its stored read fails", target, signature, failed.Code)
			}
			holdsNone("the identity loop to hold no definition once the issue read failed")
			requireCount("alice", live, "after the failed read")
			client.send(t, backlinkSubscribe(t, "after-the-failed-read", target))
			requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame after the failed read"), "after-the-failed-read", target, "null")
			remake("alice", "once the function is made again and a fallback tick")

			retried := rig.retried()
			exec("drop "+signature+" again", "drop function "+signature)
			client.send(t, backlinkSubscribe(t, "subscribed-first", target))
			requireBacklinkFrame(t, client.backlinkMembers(t, "the first frame of the subscription that read first"), "subscribed-first", target, "null")
			if rig.retried() == retried {
				t.Errorf("the relay answered the subscription that read first with no stored read tried again: its read of the dropped %s never failed", signature)
			}
			holdsNone("the identity loop to hold no definition once the subscription's read failed")
			requireCount("alice", live, "after the subscription's failed read")
			remake("alice", "once the function is made again after the subscription and a fallback tick")

			for _, reader := range []struct{ login, statement string }{
				{"alice", "row statement"},
				{restricted, "row statement that binds her visibility"},
			} {
				exec("drop "+signature+" before "+reader.login+"'s read on a fresh connection", "drop function "+signature)
				for _, conn := range rig.database.Pool.AcquireAllIdle(ctx) {
					_ = conn.Hijack().Close(ctx)
				}
				if failed := read(reader.login); failed.Code != http.StatusInternalServerError {
					t.Fatalf("%s's issue read of %s on a fresh connection after the drop of %s answers %d, want 500: the prepare of its %s fails",
						reader.login, target, signature, failed.Code, reader.statement)
				}
				holdsNone("the identity loop to hold no definition once " + reader.login + "'s issue read's prepare failed")
				requireCount(reader.login, live, "after "+reader.login+"'s failed prepare")
				remake(reader.login, "once the function is made again after "+reader.login+"'s failed prepare and a fallback tick")
			}
		})
	}
}

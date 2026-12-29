package main

// The INFRA-7307 tester's served drive of every route the daemon's client writes, under the fence.
// Scratch: never committed.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestZZTesterClientRoutes raises P's fence to 2 and sends each write of the daemon's client
// (packages/daemon/internal/dispatch) three times to the served program: at P/1 and with no
// Legion-Epoch it is refused 409 STALE_EPOCH, stores nothing and leaves no row of its key; at P/2 the
// fence refuses it no more, whatever the route's own rules then answer, and it is no unknown route.
func TestZZTesterClientRoutes(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	issue, _ := p.createIssueIn(t, P, "Tester: an issue the daemon's client writes", "Body.\n")
	var comment struct {
		ID string `json:"id"`
	}
	written := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", tJSON(t, map[string]any{"body": "A comment of a person."}), asUser(dispatchTestLogin))
	if err := json.Unmarshal(written.body, &comment); err != nil || comment.ID == "" {
		t.Fatalf("a person's comment answered %s: %v", written, err)
	}
	s.raise(t, P, 2)
	run, launch, receipt, wait := uuid.NewString(), "1", uuid.NewString(), uuid.NewString()
	v1, v2 := "/api/v1/issues/"+issue, "/api/v2/issues/"+issue
	p1, p2 := "/api/v1/projects/"+P, "/api/v2/projects/"+P
	run2 := v2 + "/runs/" + run
	routes := []struct {
		method, path string
		keyed        bool
	}{
		{http.MethodPost, p1 + "/delivery-rank", false},
		{http.MethodPatch, v1, false},
		{http.MethodPatch, v1, true},
		{http.MethodDelete, v1 + "/claim", false},
		{http.MethodPut, p1 + "/gated-steps", false},
		{http.MethodPut, p1 + "/controller", false},
		{http.MethodPut, v1 + "/design-gates", false},
		{http.MethodPut, v2 + "/role-holder-session-set", false},
		{http.MethodPut, v1 + "/steps/" + uuid.NewString(), false},
		{http.MethodPut, v1 + "/steps/" + uuid.NewString() + "/rating", false},
		{http.MethodPut, v1 + "/steps/" + uuid.NewString() + "/experiment", false},
		{http.MethodPut, v1 + "/steps/" + uuid.NewString() + "/commit-set", false},
		{http.MethodPut, v1 + "/plans/" + uuid.NewString(), false},
		{http.MethodPut, v1 + "/attestations/1/a/c/1", false},
		{http.MethodPost, v1 + "/comments", false},
		{http.MethodPost, v1 + "/comments", true},
		{http.MethodPost, v1 + "/artifacts", false},
		{http.MethodPost, v1 + "/handoffs/implement", true},
		{http.MethodPost, "/api/v1/messages/" + uuid.NewString() + "/reply", false},
		{http.MethodPost, "/api/v1/comments/" + comment.ID + "/reply", false},
		{http.MethodPost, v2 + "/notice-comments", true},
		{http.MethodPost, p2 + "/legion-outages", true},
		{http.MethodPost, v2 + "/close", false},
		{http.MethodPut, v2 + "/plans/" + uuid.NewString(), false},
		{http.MethodPost, v2 + "/tasks/a/take", false},
		{http.MethodPost, v2 + "/tasks/a/release/open", false},
		{http.MethodPost, v2 + "/tasks/a/release/close", false},
		{http.MethodPut, run2 + "/launches/" + launch, false},
		{http.MethodPut, run2 + "/launches/" + launch + "/execution", false},
		{http.MethodDelete, run2 + "/launches/" + launch, false},
		{http.MethodDelete, run2 + "/launches/" + launch + "?cancel=true", false},
		{http.MethodDelete, run2 + "/launches/" + launch + "?result=checkout_mismatch", false},
		{http.MethodPut, run2 + "/reports", true},
		{http.MethodPut, run2 + "/report-applications/" + receipt, false},
		{http.MethodPut, run2 + "/report-returns/" + receipt, false},
		{http.MethodPut, v2 + "/workflow/waits/" + wait, false},
		{http.MethodPut, v2 + "/workflow/waits/" + wait + "/acknowledgement", false},
		{http.MethodPost, v2 + "/workflow/prepared-pull-check", false},
		{http.MethodPut, v2 + "/workflow/import", false},
		{http.MethodPut, v2 + "/workflow/import/continuation", false},
	}
	send := func(method, path, key, epoch string) httpAnswer {
		bare, _, _ := strings.Cut(path, "?")
		signed := s.daemon.Signed(t, method, servedFenceOrigin+bare, servedDaemonToken(P))
		header := http.Header{}
		header.Set("Authorization", signed.Header.Get("Authorization"))
		header.Set("DPoP", signed.Header.Get("DPoP"))
		if key != "" {
			header.Set("Idempotency-Key", key)
		}
		if epoch != "" {
			header.Set(contracts.LegionEpochHeader, epoch)
		}
		return p.send(t, method, path, tJSON(t, map[string]any{"actor": servedDaemonActor(P)}), header)
	}
	var refused, passed int
	for _, route := range routes {
		label := route.method + " " + strings.ReplaceAll(route.path, issue, "{key}")
		before := tSettled(t, s.database)
		for _, epoch := range []string{P + "/1", ""} {
			key := ""
			if route.keyed {
				key = "tester-route-" + uuid.NewString()
			}
			got := send(route.method, route.path, key, epoch)
			judged, _, detail := tDiff(before, tSnap(t, s.database))
			var rows int
			if err := s.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&rows); err != nil {
				t.Fatalf("read the key rows: %v", err)
			}
			if got.status != http.StatusConflict || got.code() != "STALE_EPOCH" || len(judged) != 0 || rows != 0 {
				t.Errorf("FAIL %s at %q answered %s, want 409 STALE_EPOCH with nothing stored; judged tables %v, key rows %d\n%s", label, epoch, got, judged, rows, detail)
				continue
			}
			refused++
		}
		key := ""
		if route.keyed {
			key = "tester-route-" + uuid.NewString()
		}
		got := send(route.method, route.path, key, P+"/2")
		t.Logf("OBS %s at the fence -> %d %s", label, got.status, got.code())
		if got.code() == "STALE_EPOCH" || got.code() == "EPOCH_NOT_RAISED" || got.code() == "NO_ROUTE" || got.status == http.StatusMethodNotAllowed || got.status >= 500 {
			t.Errorf("FAIL %s at the fence answered %s, want the route's own answer", label, got)
			continue
		}
		passed++
	}
	t.Logf("OBS %d forms: %d refusals below the fence of %d, %d answers at the fence", len(routes), refused, 2*len(routes), passed)
}

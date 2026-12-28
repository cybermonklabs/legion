package main

// The INFRA-7307 tester's served drive of c-transaction's clause on the daemon client's calls that
// no route serves. Scratch: never committed.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// tUnmountedCalls is the daemon client's write calls that no route of the server serves, each a shape
// "METHOD /path/{}/...", from the tester's comparison by hand of packages/daemon/internal/dispatch
// with the served routes: ReplyToDirectPost of replies.go alone.
func tUnmountedCalls(t *testing.T) ([]string, string) {
	t.Helper()
	return []string{"POST /api/v2/comments/{}/direct-replies"}, "the hand comparison"
}

// TestZZTesterUnmountedClientPaths sends each write call of the daemon's client that the census
// lists as served by no route (daemonClientWritesBeforeTheirRoute, read at run time) on a real
// comment, with the daemon credential of P, at P/2, at P/1 and with no Legion-Epoch, each with and
// without an Idempotency-Key, after P's fence is raised to 2. Each must answer 404 with the code
// NO_ROUTE, move no series of envoy_dispatch_legion_fence_checks_total, change no judged table, and
// leave request_keys as it was. A mounted write of the client on the same comment at P/1 shows that
// the fence's counter and refusal are live on that comment.
func TestZZTesterUnmountedClientPaths(t *testing.T) {
	shapes, at := tUnmountedCalls(t)
	t.Logf("OBS the census lists %d unmounted client calls at %s: %v", len(shapes), at, shapes)
	if len(shapes) == 0 {
		t.Fatalf("INCONCLUSIVE the census at %s lists no call", at)
	}
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	issue, _ := p.createIssueIn(t, P, "Tester: a comment the daemon's unmounted calls name", "Body.\n")
	created := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", tJSON(t, map[string]any{"body": "A person's comment that the daemon's calls name."}), asUser(dispatchTestLogin))
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.body, &comment); err != nil || created.status != http.StatusCreated || comment.ID == "" {
		t.Fatalf("create the comment: %s (%v)", created, err)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := s.database.Pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	if n := count(`select count(*) from comments where id::text = $1`, comment.ID); n != 1 {
		t.Fatalf("INCONCLUSIVE the comment %s has %d rows, want 1", comment.ID, n)
	}
	t.Logf("OBS the comment: %s on %s", comment.ID, issue)
	s.raise(t, P, 2)
	t.Logf("OBS raise %s to 2: 200", P)
	actor := servedDaemonActor(P)

	// The instrument: a mounted write of the daemon's client on the same comment, at P/1, is refused
	// by the fence and counted once.
	{
		m := tMetrics(t, s)
		answer := s.daemonWrite(t, P, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", P+"/1", nil,
			tJSON(t, map[string]any{"actor": actor, "target": "ses-tester-target", "attempt": 1, "body": "A deposed daemon's reply, tester."}))
		d := tDelta(m, tMetrics(t, s))
		t.Logf("OBS instrument: mounted POST /api/v1/comments/{id}/reply at P/1 -> %d %s counter %v", answer.status, answer.code(), d)
		if answer.status != http.StatusConflict || answer.code() != "STALE_EPOCH" || !tSameDelta(d, map[string]int64{"request/stale_epoch": 1}) {
			t.Errorf("INCONCLUSIVE the mounted reply at P/1 answered %s with counter %v, want 409 STALE_EPOCH and request/stale_epoch:1", answer, d)
		}
	}

	fill := func(pattern string) string {
		parts := strings.Split(pattern, "/")
		for i, part := range parts {
			if part != "{}" {
				continue
			}
			switch prev := parts[i-1]; prev {
			case "issues":
				parts[i] = issue
			case "projects":
				parts[i] = P
			default:
				parts[i] = comment.ID
			}
		}
		return strings.Join(parts, "/")
	}
	epochs := []struct{ label, value string }{{"P/2", P + "/2"}, {"P/1", P + "/1"}, {"no header", ""}}
	sent, failed := 0, 0
	for index, shape := range shapes {
		method, pattern, ok := strings.Cut(shape, " ")
		if !ok {
			t.Fatalf("the census's %q is no METHOD /path shape", shape)
		}
		path := fill(pattern)
		body := tJSON(t, map[string]any{"actor": actor, "attempt": 1, "target": "ses-tester-target", "body": "A deposed daemon's direct reply, tester."})
		before := tSettled(t, s.database)
		keysBefore := count(`select count(*) from request_keys`)
		for _, epoch := range epochs {
			for _, keyed := range []bool{false, true} {
				header := http.Header{}
				key := ""
				if keyed {
					key = fmt.Sprintf("tester-unmounted-%d-%s", index, strings.ReplaceAll(epoch.label, " ", "-"))
					header.Set("Idempotency-Key", key)
				}
				m := tMetrics(t, s)
				answer := s.daemonWrite(t, P, method, path, epoch.value, header, body)
				d := tDelta(m, tMetrics(t, s))
				judged, background, detail := tDiff(before, tSnap(t, s.database))
				keysAfter := count(`select count(*) from request_keys`)
				keyRows := 0
				if keyed {
					keyRows = count(`select count(*) from request_keys where idempotency_key = $1`, key)
				}
				ok := answer.status == http.StatusNotFound && answer.code() == "NO_ROUTE" && len(d) == 0 && len(judged) == 0 &&
					keysAfter == keysBefore && keyRows == 0
				sent++
				t.Logf("OBS %s %s at %-9s key %-5v -> %d %s counter %v judged-changed %v background-changed %v request_keys %d->%d key rows %d ok=%v body %s",
					method, path, epoch.label, keyed, answer.status, answer.code(), d, judged, background, keysBefore, keysAfter, keyRows, ok, tShort(strings.TrimSpace(string(answer.body))))
				if !ok {
					failed++
					t.Errorf("FAIL the unmounted %s (%s) at %s with key %v: answered %s, counter %v (want none), judged tables changed %v, request_keys %d -> %d, rows of the key %d\n%s",
						shape, path, epoch.label, keyed, answer, d, judged, keysBefore, keysAfter, keyRows, detail)
				}
			}
		}
	}
	if n := count(`select count(*) from comments where id::text = $1`, comment.ID); n != 1 {
		t.Errorf("FAIL the comment %s has %d rows after the sends, want 1", comment.ID, n)
	}
	t.Logf("OBS unmounted sends: %d, failed %d", sent, failed)
}

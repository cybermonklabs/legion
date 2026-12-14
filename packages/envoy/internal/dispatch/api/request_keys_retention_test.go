// request_keys_retention_test.go holds what the keyed layer keeps and deletes: a keyed route that
// writes nothing keeps its success's status alone under its key and keeps and replays its refusal,
// every delete of an expired key logs what it held, the 24-hour rule holds on a restored database,
// and a key's route is the registered pattern it was made under, which key sizes are grouped by.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// roundTripBodies is a request of each of the four routes that write nothing (scopeNoWrite), by
// "<method> <pattern>", and another request of it.
var roundTripBodies = map[string][2]map[string]any{
	"POST /api/v1/markdown/round-trip":       {{"markdown": "1. one\n1. two\n"}, {"markdown": "1. three\n"}},
	"POST /api/v1/markdown/file-round-trip":  {{"file": []byte("1. one\n1. two\n")}, {"file": []byte("1. three\n")}},
	"POST /api/v2/markdown-round-trips":      {{"markdown": "1. one\n1. two\n"}, {"markdown": "1. three\n"}},
	"POST /api/v2/markdown-file-round-trips": {{"file": []byte("1. one\n1. two\n")}, {"file": []byte("1. three\n")}},
}

// keptKeyAnswer is what the key of a request holds: its status, whether it holds headers, and the
// bytes of its kept answer, -1 for none.
func keptKeyAnswer(t *testing.T, database *store.Store, key string) (status int, headers bool, bytes int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(status, 0), headers is not null, coalesce(octet_length(response), -1)
		  from request_keys where idempotency_key = $1`, key).Scan(&status, &headers, &bytes); err != nil {
		t.Fatalf("read the key %s: %v", key, err)
	}
	return status, headers, bytes
}

// keyRoutes is a ServeMux of every route served mounts, by its "<method> <pattern>" as register
// mounts it (server.go), each with a handler that does nothing: what registeredRouteOf matches a
// key's stored method and path against, as the server's own mux matches a request.
func keyRoutes(served *server) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range served.routes() {
		mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
	}
	return mux
}

// registeredRouteOf is the registered route a keyed write's stored method and path (request_keys'
// method and path, the request's r.URL.Path) were made under, as routes matches it, so the four
// handoff paths of an issue are one route; and the path itself, marked unregistered, where no
// route matches it, so a figure for it is named apart rather than dropped.
func registeredRouteOf(routes *http.ServeMux, method, path string) string {
	if _, pattern := routes.Handler(&http.Request{Method: method, URL: &url.URL{Path: path}}); pattern != "" {
		return pattern
	}
	return "unregistered " + method + " " + path
}

// The route of a key is its registered pattern: the four handoff paths of an issue are one route;
// an id, a key and a project are each one wildcard; a path no route serves is named apart, and so
// is a served path under a method its route does not take.
func TestTheRouteOfAKeyIsItsRegisteredPattern(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	routes := keyRoutes(served)
	for _, row := range []struct{ method, path, want string }{
		{"POST", "/api/v1/issues/ACME-1/handoffs/plan", "POST /api/v1/issues/{key}/handoffs/{phase}"},
		{"POST", "/api/v1/issues/ACME-1/handoffs/implement", "POST /api/v1/issues/{key}/handoffs/{phase}"},
		{"POST", "/api/v1/issues/ACME-22/handoffs/test", "POST /api/v1/issues/{key}/handoffs/{phase}"},
		{"POST", "/api/v1/issues/OTHER-7/handoffs/review", "POST /api/v1/issues/{key}/handoffs/{phase}"},
		{"PATCH", "/api/v1/artifacts/0b7c2f4e-1d3a-4c5b-9e8f-7a6b5c4d3e2f", "PATCH /api/v1/artifacts/{id}"},
		{"POST", "/api/v1/issues/ACME-1/comments", "POST /api/v1/issues/{key}/comments"},
		{"POST", "/api/v1/projects/ACME/related", "POST /api/v1/projects/{key}/related"},
		{"POST", "/api/v1/markdown/round-trip", "POST /api/v1/markdown/round-trip"},
		{"POST", "/api/v1/no-such-route", "unregistered POST /api/v1/no-such-route"},
		{"DELETE", "/api/v1/markdown/round-trip", "unregistered DELETE /api/v1/markdown/round-trip"},
	} {
		if got := registeredRouteOf(routes, row.method, row.path); got != row.want {
			t.Errorf("the route of %s %s is %q, want %q", row.method, row.path, got, row.want)
		}
	}
}

// The keyed routes of write class scopeNoWrite are the four markdown round trips, by name, and
// noWriteKeyedRoutes, which a sweep line counts the round trips' kept bytes by, names exactly them.
// A route of that class keeps its success's status and headers and no body under its key; a route
// of another class keeps its answer, as a route whose answer holds a secret keeps none. Each holds
// its answer until its key has stored it, whatever the class: its handler writes the answer in two
// parts, and between them no byte has reached the client, which an answer written through at its
// first byte would have, and once the handler has returned the client has the whole answer.
func TestEveryRouteThatWritesNothingKeepsItsStatusAlone(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	var noWrite []string
	for _, route := range served.routes() {
		if keyedMethod(route) && route.Scope == scopeNoWrite {
			noWrite = append(noWrite, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(noWrite)
	want := slices.Sorted(maps.Keys(roundTripBodies))
	if !slices.Equal(noWrite, want) || !slices.Equal(slices.Sorted(slices.Values(noWriteKeyedRoutes)), want) {
		t.Fatalf("the keyed routes that write nothing are %q, and noWriteKeyedRoutes names %q; want the four round trips %q",
			noWrite, noWriteKeyedRoutes, want)
	}

	// client is the recorder the request in flight is answered on, and reached the bytes of the
	// answer that had reached it between the handler's two writes, -1 until that handler runs.
	var client *httptest.ResponseRecorder
	var reached int
	mux := http.NewServeMux()
	for _, declaration := range []routeDecl{
		{Method: http.MethodPost, Pattern: "/test/writes-nothing", WriteClass: scopeNoWrite},
		{Method: http.MethodPost, Pattern: "/test/writes"},
	} {
		mux.HandleFunc(declaration.Method+" "+declaration.Pattern, routeContext(served.keyedWrites(v1Route(served, declaration, nil),
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"answer":`))
				reached = client.Body.Len()
				_, _ = w.Write([]byte(`"kept or not"}`))
			})))
	}
	answering := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client = w.(*httptest.ResponseRecorder)
		mux.ServeHTTP(w, r)
	})
	for pattern, wantBody := range map[string]bool{"/test/writes-nothing": false, "/test/writes": true} {
		key := "class" + strings.ReplaceAll(pattern, "/", "-")
		reached = -1
		response := keyedRequest(t, answering, http.MethodPost, pattern, map[string]any{}, "alice", key)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", pattern, response.Code, response.Body.String())
		}
		if reached != 0 || response.Body.String() != `{"answer":"kept or not"}` {
			t.Fatalf("%s: %d bytes of the answer had reached the client after the handler's first write, and the client was answered %q; want none (the answer held), then the whole answer",
				pattern, reached, response.Body.String())
		}
		status, headers, bytes := keptKeyAnswer(t, database, key)
		if status != http.StatusOK || !headers || (bytes > 0) != wantBody {
			t.Fatalf("%s's key keeps status %d, headers %t and %d bytes; want status 200, its headers, and a body kept %t",
				pattern, status, headers, bytes, wantBody)
		}
	}
}

// Each of the four round trips answers in full and echoes its key; its key keeps the status, the
// headers and the request's digest and no body; a repeat with the same body is answered with the
// first status, marked replayed, as an answer not kept because the route writes nothing; a repeat
// with another body is refused 422 KEY_REUSED; and the sweep deletes the key past 24 hours as any
// other. A keyed comment beside them keeps its answer. The test logs, for each registered route of
// the fixture, the bytes its keys keep and the bytes they would keep under the 1 MiB cap alone
// (keyedAnswerKept).
func TestARoundTripKeepsItsStatusAloneUnderItsKey(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	answered := map[string]int{}
	for name, bodies := range roundTripBodies {
		method, target, _ := strings.Cut(name, " ")
		key := "round-trip" + strings.ReplaceAll(target, "/", "-")
		first := keyedRequest(t, handler, method, target, bodies[0], "alice", key)
		if first.Code != http.StatusOK || first.Header().Get(contracts.IdempotencyKeyHeader) != key || first.Body.Len() == 0 {
			t.Fatalf("%s: status=%d key=%q body=%s; want the whole 200 echoing its key", name, first.Code,
				first.Header().Get(contracts.IdempotencyKeyHeader), first.Body.String())
		}
		answered[key] = first.Body.Len()
		status, headers, bytes := keptKeyAnswer(t, database, key)
		var digest string
		if err := database.Pool.QueryRow(context.Background(), `select request_digest from request_keys where idempotency_key = $1`, key).Scan(&digest); err != nil {
			t.Fatalf("%s: read the key's digest: %v", name, err)
		}
		if status != http.StatusOK || !headers || bytes != -1 || digest == "" {
			t.Fatalf("%s's key keeps status %d, headers %t, %d bytes and digest %q; want status 200, its headers, its digest and no body",
				name, status, headers, bytes, digest)
		}
		again := keyedRequest(t, handler, method, target, bodies[0], "alice", key)
		code, text := refusalOf(t, again)
		if again.Code != http.StatusOK || !replayed(again) || code != apicode.AnswerNotKept.Name() || !strings.Contains(text, "the route writes nothing") {
			t.Fatalf("%s's repeat: status=%d replayed=%t %s %q; want 200, replayed, %s naming the route's class",
				name, again.Code, replayed(again), code, text, apicode.AnswerNotKept.Name())
		}
		other := keyedRequest(t, handler, method, target, bodies[1], "alice", key)
		if code, _ := refusalOf(t, other); other.Code != http.StatusUnprocessableEntity || code != apicode.KeyReused.Name() {
			t.Fatalf("%s's repeat with another body: status=%d body=%s; want 422 %s", name, other.Code, other.Body.String(), apicode.KeyReused.Name())
		}
	}
	issue := createInteractionIssue(t, handler, "KEYS", "A keyed comment beside the round trips", "A spec")
	comment := keyedRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Kept."}, "alice", "a-comment")
	if comment.Code != http.StatusCreated {
		t.Fatalf("the keyed comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	answered["a-comment"] = comment.Body.Len()
	if _, _, bytes := keptKeyAnswer(t, database, "a-comment"); bytes != comment.Body.Len() {
		t.Fatalf("the comment's key keeps %d bytes of its answer of %d; want it whole", bytes, comment.Body.Len())
	}

	logKeptBytes(t, database, keyRoutes(served), answered)
	if _, err := database.Pool.Exec(context.Background(), `update request_keys set created_at = now() - interval '25 hours'`); err != nil {
		t.Fatalf("age the keys: %v", err)
	}
	if err := sweepRequestKeys(context.Background(), database.Pool, contracts.IdempotencyKeyTTL, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if left := countRequestKeys(t, database); left != 0 {
		t.Fatalf("the sweep left %d of the fixture's keys past 24 hours; want none", left)
	}
}

// logKeptBytes logs, for each registered route of the keys database holds, how many keys, the
// bytes of answer they keep, and the bytes they would keep under keyedAnswerKept alone: each
// answer whole up to it, by the answer's length answered names for its key.
func logKeptBytes(t *testing.T, database *store.Store, routes *http.ServeMux, answered map[string]int) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select idempotency_key, method, path, coalesce(octet_length(response), 0), octet_length(request_digest)
		  from request_keys`)
	if err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	defer rows.Close()
	type sizes struct{ keys, after, before, digest int }
	byRoute := map[string]*sizes{}
	for rows.Next() {
		var key, method, path string
		var after, digest int
		if err := rows.Scan(&key, &method, &path, &after, &digest); err != nil {
			t.Fatalf("read a key: %v", err)
		}
		route := registeredRouteOf(routes, method, path)
		if byRoute[route] == nil {
			byRoute[route] = &sizes{}
		}
		before := answered[key]
		if before > keyedAnswerKept {
			before = 0
		}
		byRoute[route].keys++
		byRoute[route].after += after
		byRoute[route].before += before
		byRoute[route].digest += digest
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	for _, route := range slices.Sorted(maps.Keys(byRoute)) {
		size := byRoute[route]
		t.Logf("request_keys sizes: route=%q keys=%d answer_bytes_under_the_rule=%d answer_bytes_before_the_rule=%d digest_bytes=%d",
			route, size.keys, size.after, size.before, size.digest)
	}
}

// Every delete of an expired key logs what it held, one line for each UTC minute of creation
// among the keys it deleted, with exactly their count, the bytes of their kept answers and those
// of the round trips' kept successes: a round trip's kept refusal is in the bytes of every answer
// and not apart; a sweep over keys of two minutes past 24 hours logs two lines and deletes none of
// the key inside its window; a sweep that deletes nothing logs nothing; and a repeat of an expired
// key, deleted before any sweep (claimRequestKey), logs its line too.
func TestEveryDeleteOfAnExpiredKeyLogsWhatItHeld(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	minute := time.Now().UTC().Add(-26 * time.Hour).Truncate(time.Minute)
	for _, row := range []struct {
		key, path string
		at        time.Time
		status    int
		response  *string
	}{
		// Keyed writes do not store successful round-trip response bodies. Seed one directly to
		// check that the sweep counts its bytes in no_write_answer_bytes.
		{"rt-a", "/api/v1/markdown/round-trip", minute.Add(5 * time.Second), http.StatusOK, new(strings.Repeat("r", 300))},
		{"rt-b", "/api/v2/markdown-round-trips", minute.Add(59 * time.Second), http.StatusOK, nil},
		// A round trip's refusal is kept as any route's, and its bytes are in answer_bytes alone.
		{"rt-refused", "/api/v2/markdown-file-round-trips", minute.Add(45 * time.Second), http.StatusBadRequest, new(strings.Repeat("n", 120))},
		{"comment-a", "/api/v1/issues/ACME-1/comments", minute.Add(30 * time.Second), http.StatusOK, new(strings.Repeat("c", 70))},
		{"comment-b", "/api/v1/issues/ACME-1/comments", minute.Add(61 * time.Second), http.StatusOK, new(strings.Repeat("c", 40))},
		{"inside", "/api/v1/issues/ACME-1/comments", time.Now().Add(-time.Hour), http.StatusOK, new("i")},
	} {
		if _, err := database.Pool.Exec(ctx, `
			insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, response, created_at)
			values ('alice', $1, 'digest', 'POST', $2, null, $5, convert_to($3, 'UTF8'), $4)`, row.key, row.path, row.response, row.at, row.status); err != nil {
			t.Fatalf("seed the key %s: %v", row.key, err)
		}
	}
	var sweepLogs logtest.Buffer
	if err := sweepRequestKeys(ctx, database.Pool, contracts.IdempotencyKeyTTL, slog.New(slog.NewTextHandler(&sweepLogs, nil))); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	requireSweepLines(t, "the sweep", &sweepLogs,
		fmt.Sprintf("created_minute=%s keys=4 answer_bytes=490 no_write_answer_bytes=300", minute.Format(time.RFC3339)),
		fmt.Sprintf("created_minute=%s keys=1 answer_bytes=40 no_write_answer_bytes=0", minute.Add(time.Minute).Format(time.RFC3339)))
	if left := countRequestKeys(t, database); left != 1 {
		t.Fatalf("the sweep left %d keys; want the one inside its window", left)
	}
	var idleLogs logtest.Buffer
	if err := sweepRequestKeys(ctx, database.Pool, contracts.IdempotencyKeyTTL, slog.New(slog.NewTextHandler(&idleLogs, nil))); err != nil || idleLogs.Len() != 0 {
		t.Fatalf("a sweep that deletes nothing: %v, logged %q; want nothing", err, idleLogs.String())
	}

	var repeatLogs logtest.Buffer
	served.requestKeyLogger = slog.New(slog.NewTextHandler(&repeatLogs, nil))
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" /test/writes", routeContext(served.keyedWrites(
		v1Route(served, routeDecl{Method: http.MethodPost, Pattern: "/test/writes"}, nil),
		func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusCreated, map[string]string{"kept": "yes"})
		})))
	first := keyedRequest(t, mux, http.MethodPost, "/test/writes", map[string]any{}, "alice", "repeated")
	if _, err := database.Pool.Exec(ctx, `update request_keys set created_at = $1 where idempotency_key = 'repeated'`, minute.Add(2*time.Minute)); err != nil {
		t.Fatalf("age the repeated key: %v", err)
	}
	if again := keyedRequest(t, mux, http.MethodPost, "/test/writes", map[string]any{}, "alice", "repeated"); again.Code != http.StatusCreated || replayed(again) {
		t.Fatalf("a repeat of an expired key: status=%d replayed=%t; want it run again", again.Code, replayed(again))
	}
	requireSweepLines(t, "the repeat's delete of its expired key", &repeatLogs,
		fmt.Sprintf("created_minute=%s keys=1 answer_bytes=%d no_write_answer_bytes=0", minute.Add(2*time.Minute).Format(time.RFC3339), first.Body.Len()))
}

// requireSweepLines fails unless logs holds exactly one requestKeySweepLine for each of want, in
// order, each ending with its fields.
func requireSweepLines(t *testing.T, what string, logs *logtest.Buffer, want ...string) {
	t.Helper()
	lines := logLinesHolding(logs, `msg="`+requestKeySweepLine+`"`)
	if len(lines) != len(want) {
		t.Fatalf("%s logged %q; want one line for each of %q", what, lines, want)
	}
	for i, line := range lines {
		if !strings.HasSuffix(line, want[i]) {
			t.Fatalf("%s's line %d is %q; want it to end %q", what, i, line, want[i])
		}
	}
}

// sweepPeriodPastTheClock is the switch of TestTheTwentyFourHourRuleHoldsOnARestoredDatabase's
// negative control: true runs the sweep with a 48-hour period, so the key a day and a second old
// stays, and the test fails naming the key.
const sweepPeriodPastTheClock = false

// The 24-hour rule holds on a restored database: a keyed comment's database, dumped and restored
// before its key expires, holds the key's kept answer byte for byte, and replays a repeat with the
// same status, headers, body and replay mark, and the comment is written once. The comment route
// answers a repeat by reading its post again (keyedRereads), re-encoded, so the repeat's body is
// the first one's JSON, its members in another order. In the source, the key aged to 24 hours and
// a second, the sweep deletes it before any repeat, and a repeat then runs as a new write.
func TestTheTwentyFourHourRuleHoldsOnARestoredDatabase(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "KEYS", "A keyed comment", "A spec")
	const key = "the-comment-of-a-restore"
	body := map[string]any{"body": "Written once under its key."}
	target := "/api/v1/issues/" + issue.Key + "/comments"
	first := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
	if first.Code != http.StatusCreated {
		t.Fatalf("the keyed comment: status=%d body=%s", first.Code, first.Body.String())
	}
	countComments := func(database *store.Store) int {
		t.Helper()
		var comments int
		if err := database.Pool.QueryRow(ctx, `select count(*) from comments where issue_key = $1`, issue.Key).Scan(&comments); err != nil {
			t.Fatalf("count the comments: %v", err)
		}
		return comments
	}

	keptRow := func(database *store.Store) string {
		t.Helper()
		var row string
		if err := database.Pool.QueryRow(ctx, `
			select format('%s %s %s', status, headers::text, encode(response, 'hex'))
			  from request_keys where idempotency_key = $1`, key).Scan(&row); err != nil {
			t.Fatalf("read the key %s: %v", key, err)
		}
		return row
	}

	restored := storetest.Restore(t, database)
	if source, copied := keptRow(database), keptRow(restored); copied != source {
		t.Fatalf("the restored key holds %q; want the source's kept answer %q", copied, source)
	}
	restoredHandler, _, _ := newTestServer(t, testServerOptions{store: restored})
	again := keyedRequest(t, restoredHandler, http.MethodPost, target, body, "alice", key)
	if again.Code != first.Code || !replayed(again) || !jsonEqual(t, again.Body.Bytes(), first.Body.String()) ||
		again.Header().Get("Content-Type") != first.Header().Get("Content-Type") ||
		again.Header().Get(contracts.IdempotencyKeyHeader) != first.Header().Get(contracts.IdempotencyKeyHeader) || countComments(restored) != 1 {
		t.Fatalf("a repeat on the restored database: status=%d replayed=%t headers=%v body=%s, %d comments; want the kept answer %d headers=%v %s and one comment",
			again.Code, replayed(again), again.Header(), again.Body.String(), countComments(restored), first.Code, first.Header(), first.Body.String())
	}

	if _, err := database.Pool.Exec(ctx, `update request_keys set created_at = now() - interval '24 hours 1 second' where idempotency_key = $1`, key); err != nil {
		t.Fatalf("age the key: %v", err)
	}
	period := contracts.IdempotencyKeyTTL
	if sweepPeriodPastTheClock {
		period = 48 * time.Hour
	}
	if err := sweepRequestKeys(ctx, database.Pool, period, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the key %s, 24 hours and a second old, is still stored after the sweep (%d rows, %v); want it deleted", key, left, err)
	}
	if after := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key); after.Code != http.StatusCreated || replayed(after) || countComments(database) != 2 {
		t.Fatalf("a repeat after the sweep: status=%d replayed=%t, %d comments; want it run as a new write", after.Code, replayed(after), countComments(database))
	}
}

// A round trip's refusal of a text is replayed under its key as it was given: its status, its
// code and its words, and contracts.TextRefusalHeader, which is how `dispatch artifact` tells
// Dispatch's refusal of the text from a call that failed (packages/envoy-client's
// dispatch-commands/stored-text.ts). The cap of nothing a route that writes nothing keeps
// (keyedNoWriteAnswerKept) is for its answer of the text, whose bytes would be most of the bytes
// keys keep; a refusal is a few hundred bytes, and a refusal answered ANSWER_NOT_KEPT is one no
// client asks again (contracts' answerNotKept reads a 2xx alone), so `dispatch artifact` would
// refuse its upload as a check that could not run, in place of Dispatch's refusal of the text.
func TestARefusedRoundTripRepeatsItsRefusalUnderItsKey(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{})
	refused := map[string]map[string]any{
		"POST /api/v1/markdown/round-trip":       {"markdown": "a\x00b"},
		"POST /api/v1/markdown/file-round-trip":  {"file": []byte("a\x00b")},
		"POST /api/v2/markdown-round-trips":      {"markdown": "a\x00b"},
		"POST /api/v2/markdown-file-round-trips": {"file": []byte("a\x00b")},
	}
	for name, body := range refused {
		method, target, _ := strings.Cut(name, " ")
		key := "refused" + strings.ReplaceAll(target, "/", "-")
		first := keyedRequest(t, handler, method, target, body, "alice", key)
		firstCode, firstText := refusalOf(t, first)
		if first.Code != http.StatusBadRequest || firstCode != "NUL_CHARACTER" || first.Header().Get(contracts.TextRefusalHeader) == "" {
			t.Fatalf("%s of a text holding NUL: status=%d code=%s %s=%q; want Dispatch's 400 NUL_CHARACTER refusal of the text, marked",
				name, first.Code, firstCode, contracts.TextRefusalHeader, first.Header().Get(contracts.TextRefusalHeader))
		}
		again := keyedRequest(t, handler, method, target, body, "alice", key)
		code, text := refusalOf(t, again)
		if again.Code != first.Code || !replayed(again) || code != firstCode || text != firstText ||
			again.Header().Get(contracts.TextRefusalHeader) != first.Header().Get(contracts.TextRefusalHeader) {
			t.Errorf("%s's repeat of its refusal under key %s: status=%d replayed=%t code=%s %s=%q %q; want the refusal replayed: %d %s %s=%q %q",
				name, key, again.Code, replayed(again), code, contracts.TextRefusalHeader, again.Header().Get(contracts.TextRefusalHeader), text,
				first.Code, firstCode, contracts.TextRefusalHeader, first.Header().Get(contracts.TextRefusalHeader), firstText)
		}
	}
}

// productionKeyRoutes holds the observed route frequencies and total kept-answer bytes of one
// production snapshot so the fixture measures representative per-route and whole-table storage
// under the 1 MiB cap versus the route rule. The snapshot holds no status or within-route size
// distribution; each route uses its mean width with non-repetitive payloads so TOAST compression
// does not collapse synthetic answers to nothing.
var productionKeyRoutes = []struct {
	method   string
	route    string
	keys     int
	response int64
}{
	{"POST", "/api/v1/markdown/round-trip", 12038, 534515250},
	{"POST", "/api/v1/markdown/file-round-trip", 6374, 363738517},
	{"POST", "/api/v1/issues/{key}/comments", 47845, 108639274},
	{"POST", "/api/v1/issues/{key}/artifacts", 30143, 91093260},
	{"POST", "/api/v1/issues/{key}/results", 15776, 42551459},
	{"POST", "/api/v1/projects/{project}/artifacts", 790, 35135940},
	{"POST", "/api/v1/artifacts/{id}/edits", 10919, 20458408},
	{"PATCH", "/api/v1/comments/{id}", 807, 14088482},
	{"POST", "/api/v1/projects/{project}/related", 4240, 3609697},
	{"PATCH", "/api/v1/issues/{key}", 739, 1049646},
	{"POST", "/api/v1/artifacts/{id}/plan-reviews", 1493, 999148},
	{"POST", "/api/v1/issues/{key}/messages", 343, 678441},
	{"POST", "/api/v1/issues/{key}/asks", 490, 671715},
	{"POST", "/api/v1/asks/{id}/answer", 265, 517825},
	{"POST", "/api/v1/issues", 312, 477331},
	{"POST", "/api/v1/results/{id}/retract", 591, 449911},
	{"POST", "/api/v1/issues/{key}/results/dry-run", 1744, 366167},
	{"POST", "/api/v1/issues/{key}/claim", 227, 343076},
	{"POST", "/api/v1/issues/{key}/handoffs/implement", 773, 326077},
	{"POST", "/api/v1/messages/{id}/reply", 199, 235408},
	{"POST", "/api/v1/issues/{key}/handoffs/test", 560, 230392},
	{"POST", "/api/v1/issues/{key}/handoffs/review", 509, 210346},
	{"POST", "/api/v1/artifacts/{id}/approval-requests", 112, 190194},
	{"POST", "/api/v1/agents/{id}/messages", 131, 178233},
	{"PATCH", "/api/v1/asks/{id}", 69, 129744},
	{"POST", "/api/v1/asks/{id}/resolve", 59, 101417},
	{"POST", "/api/v2/issues/{key}/status-writes", 27, 39650},
	{"POST", "/api/v1/messages/{id}/deliveries/1/accept", 111, 25037},
	{"POST", "/api/v1/issues/{key}/handoffs/plan", 57, 24955},
	{"POST", "/api/v1/comments/{id}/resolve", 12, 22036},
	{"POST", "/api/v1/issues/{key}/handoffs/architect", 46, 21955},
	{"POST", "/api/v1/asks/{id}/decline", 9, 18978},
	{"POST", "/api/v1/artifacts/{id}/comments", 4, 12618},
	{"POST", "/api/v1/artifacts/{id}/versions/3/reviews", 16, 12325},
	{"PATCH", "/api/v1/messages/{id}", 5, 11441},
	{"POST", "/api/v1/artifacts/{id}/versions/4/reviews", 13, 10260},
	{"POST", "/api/v1/artifacts/{id}/versions/2/reviews", 7, 5448},
	{"POST", "/api/v2/issues/{key}/comments", 4, 5153},
	{"POST", "/api/v1/artifacts/{id}/versions/5/reviews", 6, 4833},
	{"POST", "/api/v1/me/inbox/dismiss", 277, 4709},
	{"POST", "/api/v1/search-records/{id}/opened-hits", 25, 3599},
	{"POST", "/api/v1/asks/{id}/rewrites", 2, 3256},
	{"POST", "/api/v1/artifacts/{id}/versions/16/reviews", 4, 3211},
	{"POST", "/api/v1/artifacts/{id}/versions/6/reviews", 4, 3193},
	{"POST", "/api/v1/artifacts/{id}/versions/11/reviews", 4, 2861},
	{"POST", "/api/v1/artifacts/{id}/versions/10/reviews", 3, 2398},
	{"POST", "/api/v1/artifacts/{id}/versions/17/reviews", 3, 2225},
	{"POST", "/api/v1/artifacts/{id}/versions/20/reviews", 2, 1970},
	{"POST", "/api/v1/artifacts/{id}/versions/48/reviews", 2, 1896},
	{"POST", "/api/v1/artifacts/{id}/versions/59/reviews", 2, 1642},
	{"POST", "/api/v1/artifacts/{id}/versions/21/reviews", 2, 1627},
	{"POST", "/api/v2/artifacts/{id}/edits", 1, 1607},
	{"POST", "/api/v1/artifacts/{id}/versions/50/reviews", 2, 1575},
	{"POST", "/api/v1/artifacts/{id}/versions/8/reviews", 2, 1558},
	{"POST", "/api/v1/artifacts/{id}/versions/9/reviews", 2, 1485},
	{"POST", "/api/v1/artifacts/{id}/versions/37/reviews", 2, 1389},
	{"POST", "/api/v1/artifacts/{id}/versions/43/reviews", 1, 965},
	{"POST", "/api/v1/artifacts/{id}/versions/70/reviews", 1, 900},
	{"POST", "/api/v1/artifacts/{id}/versions/127/reviews", 1, 887},
	{"POST", "/api/v1/artifacts/{id}/versions/182/reviews", 1, 843},
	{"POST", "/api/v1/artifacts/{id}/versions/117/reviews", 1, 838},
	{"POST", "/api/v1/artifacts/{id}/versions/189/reviews", 1, 829},
	{"POST", "/api/v1/artifacts/{id}/versions/65/reviews", 1, 825},
	{"POST", "/api/v1/artifacts/{id}/versions/71/reviews", 1, 810},
	{"POST", "/api/v1/artifacts/{id}/versions/66/reviews", 1, 799},
	{"POST", "/api/v1/artifacts/{id}/versions/14/reviews", 1, 799},
	{"POST", "/api/v1/artifacts/{id}/versions/58/reviews", 1, 787},
	{"POST", "/api/v1/artifacts/{id}/versions/45/reviews", 1, 784},
	{"POST", "/api/v1/artifacts/{id}/versions/184/reviews", 1, 784},
	{"POST", "/api/v1/artifacts/{id}/versions/18/reviews", 1, 777},
	{"POST", "/api/v1/artifacts/{id}/versions/15/reviews", 1, 772},
	{"POST", "/api/v1/artifacts/{id}/versions/52/reviews", 1, 763},
	{"POST", "/api/v1/artifacts/{id}/versions/72/reviews", 1, 749},
	{"POST", "/api/v1/artifacts/{id}/versions/32/reviews", 1, 747},
	{"POST", "/api/v1/artifacts/{id}/versions/25/reviews", 1, 710},
	{"POST", "/api/v1/deploys", 2, 650},
}

func keyFixtureAnswer(size int, stream, row uint64) []byte {
	if size == 0 {
		return nil
	}
	if size < len(`{"evidence":""}`) {
		return []byte(strings.Repeat("x", size))
	}
	body := make([]byte, size)
	copy(body, `{"evidence":"`)
	random := rand.New(rand.NewPCG(stream, row))
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
	for i := len(`{"evidence":"`); i < len(body)-2; i++ {
		body[i] = alphabet[random.IntN(len(alphabet))]
	}
	copy(body[len(body)-2:], `"}`)
	return body
}

// Measures request_keys on a production-shaped fixture across the observed routes, comparing the
// previous 1 MiB answer cap with the current route policy through settleRequestKey.
func TestTheKeySizesOnAProductionShapedFixture(t *testing.T) {
	t.Parallel()
	totalObserved := 0
	for _, route := range productionKeyRoutes {
		totalObserved += route.keys
	}
	const targetRows = 2048
	type routeSize struct {
		Route                   string  `json:"route"`
		Rows                    int     `json:"rows"`
		AnswerBytes             int64   `json:"answer_bytes"`
		TupleBytes              int64   `json:"tuple_bytes"`
		HeaderBytes             int64   `json:"header_bytes"`
		EstimatedAllocatedBytes float64 `json:"estimated_allocated_bytes"`
	}
	type fixtureSize struct {
		Policy      string      `json:"policy"`
		Rows        int64       `json:"rows"`
		TotalBytes  int64       `json:"total_bytes"`
		HeapBytes   int64       `json:"heap_bytes"`
		IndexBytes  int64       `json:"index_bytes"`
		AnswerBytes int64       `json:"answer_bytes"`
		BytesPerKey float64     `json:"bytes_per_key"`
		Routes      []routeSize `json:"routes"`
	}
	results := map[string]fixtureSize{}
	var noWrite map[string]bool
	for _, policy := range []string{"previous_1MiB_cap_model", "current_route_policy"} {
		_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		noWrite = map[string]bool{}
		for _, declaration := range served.routes() {
			if keyedMethod(declaration) && declaration.Scope == scopeNoWrite {
				noWrite[declaration.Method+" "+declaration.Pattern] = true
			}
		}
		for routeIndex, route := range productionKeyRoutes {
			count := max(1, int(math.Round(float64(route.keys)*targetRows/float64(totalObserved))))
			width := int(math.Round(float64(route.response) / float64(route.keys)))
			path := strings.NewReplacer(
				"{key}", "SHAPE-1",
				"{id}", "00000000-0000-0000-0000-000000000001",
				"{project}", "SHAPE",
			).Replace(route.route)
			for row := range count {
				key := fmt.Sprintf("shape-%03d-%05d", routeIndex, row)
				digest := sha256.Sum256([]byte(key))
				if _, err := database.Pool.Exec(context.Background(), `
					insert into request_keys (login, idempotency_key, request_digest, method, path)
					values ('measurement', $1, $2, $3, $4)`,
					key, hex.EncodeToString(digest[:]), route.method, path); err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(route.method, path, nil)
				answer := &keyedAnswer{
					w:             httptest.NewRecorder(),
					request:       request,
					writesNothing: policy == "current_route_policy" && noWrite[route.method+" "+route.route],
				}
				answer.Header().Set("Content-Type", "application/json")
				answer.WriteHeader(http.StatusOK)
				if _, err := answer.Write(keyFixtureAnswer(width, uint64(routeIndex+1), uint64(row+1))); err != nil {
					t.Fatal(err)
				}
				served.settleRequestKey(context.Background(), request, requestKeyClaim{login: "measurement", key: key, attempt: 1}, answer, true, false)
			}
		}
		var unfinished int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from request_keys where status is null or leased_at is not null`).Scan(&unfinished); err != nil || unfinished != 0 {
			t.Fatalf("%s left %d unsettled keys (%v)", policy, unfinished, err)
		}
		var size fixtureSize
		size.Policy = policy
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*), pg_total_relation_size('request_keys'),
			       pg_relation_size('request_keys'), pg_indexes_size('request_keys'),
			       coalesce(sum(octet_length(response)), 0)
			  from request_keys`).Scan(&size.Rows, &size.TotalBytes, &size.HeapBytes, &size.IndexBytes, &size.AnswerBytes); err != nil {
			t.Fatal(err)
		}
		size.BytesPerKey = float64(size.TotalBytes) / float64(size.Rows)
		mux := keyRoutes(served)
		rows, err := database.Pool.Query(context.Background(), `
			select method, path, count(*), coalesce(sum(octet_length(response)), 0),
			       sum(pg_column_size(k)), coalesce(sum(pg_column_size(headers)), 0)
			  from request_keys k group by method, path`)
		if err != nil {
			t.Fatal(err)
		}
		grouped := map[string]*routeSize{}
		for rows.Next() {
			var method, path string
			var count int
			var answerBytes, tupleBytes, headerBytes int64
			if err := rows.Scan(&method, &path, &count, &answerBytes, &tupleBytes, &headerBytes); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			name := registeredRouteOf(mux, method, path)
			entry := grouped[name]
			if entry == nil {
				entry = &routeSize{Route: name}
				grouped[name] = entry
			}
			entry.Rows += count
			entry.AnswerBytes += answerBytes
			entry.TupleBytes += tupleBytes
			entry.HeaderBytes += headerBytes
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		rows.Close()
		for _, name := range slices.Sorted(maps.Keys(grouped)) {
			entry := grouped[name]
			entry.EstimatedAllocatedBytes = float64(entry.AnswerBytes) +
				float64(entry.Rows)*float64(size.TotalBytes-size.AnswerBytes)/float64(size.Rows)
			size.Routes = append(size.Routes, *entry)
		}
		encoded, err := json.Marshal(size)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("request_keys production-shaped sizes: %s", encoded)
		results[policy] = size
	}
	previous := results["previous_1MiB_cap_model"]
	current := results["current_route_policy"]
	if current.Rows != previous.Rows {
		t.Fatalf("fixture row counts differ: current=%d previous=%d", current.Rows, previous.Rows)
	}
	prevByRoute := map[string]routeSize{}
	for _, r := range previous.Routes {
		prevByRoute[r.Route] = r
	}
	for _, r := range current.Routes {
		if noWrite[r.Route] {
			if r.AnswerBytes != 0 {
				t.Errorf("%s kept %d answer bytes under current_route_policy, want 0", r.Route, r.AnswerBytes)
			}
			continue
		}
		if r.AnswerBytes != prevByRoute[r.Route].AnswerBytes {
			t.Errorf("%s kept %d answer bytes under current_route_policy, want %d", r.Route, r.AnswerBytes, prevByRoute[r.Route].AnswerBytes)
		}
	}
	if current.AnswerBytes*2 >= previous.AnswerBytes || current.TotalBytes*2 >= previous.TotalBytes {
		t.Fatalf("current_route_policy did not cut production-shaped storage by more than half: answer %d vs %d, total %d vs %d",
			current.AnswerBytes, previous.AnswerBytes, current.TotalBytes, previous.TotalBytes)
	}
}

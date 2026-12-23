package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// requireBodyPolicy sends each write of walk that no decoder reads, an /api/v1 route file's, on a
// comment on an issue with a body its route cannot take, and fails where the answer is not the one
// the route's body policy gives (drainBeforeAnswer), whichever layer reads the body:
//   - a JSON body of exactly one byte past the route's limit answers the route's 413;
//   - over a connection, a body that ends before its declared length, its sender's side then
//     closed, answers 400 INVALID_JSON where the route reads its body;
//   - over a connection, a body announced with Expect: 100-continue and never sent gets the
//     route's final answer first, with no 100 Continue, where the route reads no body;
//   - on PATCH /api/v1/comments/{id}, an unsent Expect: 100-continue body under an invalid key and
//     under a key in flight gets the key's refusal first;
//   - on PATCH /api/v1/comments/{id}, over a connection, the whole body at its declared length,
//     its sender's side then closed, answers 200 under a key of its own, which the keyed layer
//     spools and runs. A different body under an in-flight key answers 422 KEY_REUSED without
//     changing the key or comment: a digest-read failure's fallback 409 must not satisfy the row.
//     The keyed layer runs on past a client gone after its body, so the ownership read after
//     that body must be independent of the client's close.
func requireBodyPolicy(t *testing.T, tour *routeTour, walk []ownerlessWalkStep) {
	t.Helper()
	unread := map[string]bool{}
	for _, name := range []string{"PUT /api/v1/comments/{id}/followers/{session_id}", "DELETE /api/v1/comments/{id}/followers/{session_id}"} {
		if !slices.ContainsFunc(walk, func(step ownerlessWalkStep) bool { return step.route.Method+" "+step.route.Pattern == name }) {
			t.Fatalf("the walk holds no %s, whose handler reads no body", name)
		}
		unread[name] = true
	}
	served := httptest.NewServer(tour.handler)
	defer served.Close()
	// overTheWire sends sending's method, target and headers over a connection of its own with
	// Content-Length declared, then sent, closing the sending side after sent where closed holds,
	// and answers the first answer the server writes, an interim 1xx included. It closes the
	// connection once it has the answer, so a server still waiting on the body sees it end.
	overTheWire := func(sending *http.Request, declared int, sent string, closed bool) (*http.Response, []byte) {
		t.Helper()
		wire := sendPartOfBody(t, served.Listener.Addr().String(), sending.Method, sending.URL.RequestURI(), sending.Header, declared, []byte(sent))
		defer wire.connection.Close()
		if closed {
			if err := wire.connection.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
		}
		return wire.answer()
	}
	// A string that never closes, so a route that decodes the body reads on to its limit.
	const opening = `{"body":"`
	for _, step := range walk {
		if step.route.columns || step.route.Method == http.MethodGet {
			continue
		}
		request := step.setup(t, tour)
		request.Key = ""
		limit, tooLarge := step.route.BodyLimit.Bytes, step.route.BodyLimit.TooLarge.code
		oversized := tour.request(t, step.route, request, "")
		oversized.Body = io.NopCloser(io.MultiReader(strings.NewReader(opening), endlessBody(limit+1-int64(len(opening)))))
		oversized.ContentLength = -1
		if answer := tour.serve(oversized); answer.Code != tooLarge.V1Status() || decodeBody[refusedAnswer](t, answer).Code != tooLarge.V1Name() {
			t.Errorf("%s of a comment on an issue with a body one byte past its limit: status=%d body=%s, want %d %s",
				step.name, answer.Code, answer.Body.String(), tooLarge.V1Status(), tooLarge.V1Name())
		}
		if unread[step.route.Method+" "+step.route.Pattern] {
			waiting := tour.request(t, step.route, request, "")
			waiting.Header.Set("Expect", "100-continue")
			if response, _ := overTheWire(waiting, 1, "", false); response.StatusCode != http.StatusNoContent {
				t.Errorf("%s of a comment on an issue with an Expect: 100-continue body never sent: first answer %d, want final 204",
					step.name, response.StatusCode)
			}
			continue
		}
		response, body := overTheWire(tour.request(t, step.route, request, ""), 100, `{"body":"x"`, true)
		if response.StatusCode != http.StatusBadRequest || refusalCode(body) != apicode.InvalidJSON.V1Name() {
			t.Errorf("%s of a comment on an issue with a body cut short of its declared length: status=%d body=%s, want 400 %s",
				step.name, response.StatusCode, body, apicode.InvalidJSON.V1Name())
		}
		if step.route.Method != http.MethodPatch || step.route.Pattern != "/api/v1/comments/{id}" {
			continue
		}
		whole, err := json.Marshal(request.Body)
		if err != nil {
			t.Fatal(err)
		}
		heldState := func(key string) string {
			t.Helper()
			var state string
			if err := tour.database.Pool.QueryRow(context.Background(), `
				select jsonb_build_object('key', to_jsonb(k), 'comment', to_jsonb(c))::text
				from request_keys k cross join comments c
				where k.login = 'alice' and k.idempotency_key = $1 and c.id = $2
			`, key, request.Path["id"]).Scan(&state); err != nil {
				t.Fatalf("read the held key %s and comment %s: %v", key, request.Path["id"], err)
			}
			return state
		}
		for _, keyed := range []struct {
			under  string
			key    string
			held   bool
			closed bool
			status int
			code   string
		}{
			{under: "an invalid key, its body announced and never sent", key: "invalid/key",
				status: http.StatusBadRequest, code: apicode.KeyInvalid.V1Name()},
			{under: "a key in flight, its body announced and never sent", key: "ownerless-body-in-flight-" + uuid.NewString(), held: true,
				status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight},
			{under: "a key of its own, its whole body sent and its sender's side then closed", key: "ownerless-body-closed-" + uuid.NewString(), closed: true,
				status: http.StatusOK},
			{under: "a key in flight, a different whole body sent and its sender's side then closed", key: "ownerless-body-closed-in-flight-" + uuid.NewString(),
				held: true, closed: true, status: http.StatusUnprocessableEntity, code: apicode.KeyReused.V1Name()},
		} {
			var heldBefore string
			if keyed.held {
				first := request
				if keyed.closed {
					first.Body = map[string]any{"body": "The first request holds a different edit."}
				}
				held := tour.request(t, step.route, first, keyed.key)
				held.SetPathValue("id", request.Path["id"])
				holdRequestKey(t, tour.database, heldKey{login: "alice", key: keyed.key, request: held, pattern: step.route.Pattern})
				if keyed.closed {
					heldBefore = heldState(keyed.key)
				}
			}
			sending := tour.request(t, step.route, request, keyed.key)
			declared, sent := 100, ""
			if keyed.closed {
				declared, sent = len(whole), string(whole)
			} else {
				sending.Header.Set("Expect", "100-continue")
			}
			response, body := overTheWire(sending, declared, sent, keyed.closed)
			if response.StatusCode != keyed.status || keyed.code != "" && refusalCode(body) != keyed.code {
				t.Errorf("%s under %s: first answer %d %s, want %d %s", step.name, keyed.under, response.StatusCode, body, keyed.status, keyed.code)
			}
			if heldBefore != "" {
				if after := heldState(keyed.key); after != heldBefore {
					t.Errorf("%s under %s changed the held key or comment:\n%s\nwant\n%s",
						step.name, keyed.under, after, heldBefore)
				}
			}
		}
	}
}

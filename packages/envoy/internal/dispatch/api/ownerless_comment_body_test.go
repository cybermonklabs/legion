//go:build testhooks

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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func requireBodyPolicy(t *testing.T, thread ownerlessThread, walk []ownerlessWalkStep) {
	tour := thread.tour
	const edit = "PATCH /api/v1/comments/{id}"
	followers := []string{"PUT /api/v1/comments/{id}/followers/{session_id}", "DELETE /api/v1/comments/{id}/followers/{session_id}"}
	onDocument := map[string]bool{}
	for _, name := range append(slices.Clone(followers), edit) {
		if !slices.ContainsFunc(walk, func(step ownerlessWalkStep) bool { return step.route.Method+" "+step.route.Pattern == name }) {
			t.Fatalf("the walk holds no %s, whose body policy a comment on the project document is held to", name)
		}
		onDocument[name] = true
	}
	served := httptest.NewServer(tour.handler)
	defer served.Close()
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
	keyRows := func(key string) int {
		t.Helper()
		var stored int
		if err := tour.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
			t.Fatalf("count the request keys under %s: %v", key, err)
		}
		return stored
	}
	type bodyOwner struct {
		name    string
		onIssue bool
		request tourRequest
	}
	type keyedSend struct {
		under          string
		key            string
		held           bool
		sent           string
		declared       int
		expect, closed bool
		status         int
		code           string
		keys           int
		saved          bool
	}
	const opening, cut = `{"body":"`, `{"body":"x"`
	for _, step := range walk {
		name := step.route.Method + " " + step.route.Pattern
		if step.route.Method == http.MethodGet || step.route.columns {
			continue
		}
		request := step.setup(t, tour)
		request.Key = ""
		owners := []bodyOwner{{name: "a comment on an issue", onIssue: true, request: request}}
		if onDocument[name] {
			document := thread.commentOnDocument(t, map[string]any{"body": "A comment on the project document."})
			owners = append(owners, bodyOwner{name: "a comment on the project document", request: request.withID(document)})
		}
		for _, owner := range owners {
			of := step.name + " of " + owner.name
			limit, tooLarge := step.route.BodyLimit.Bytes, step.route.BodyLimit.Code
			oversized := tour.request(t, step.route, owner.request, "")
			oversized.Body = io.NopCloser(io.MultiReader(strings.NewReader(opening), endlessBody(limit+1-int64(len(opening)))))
			oversized.ContentLength = -1
			if answer := tour.serve(oversized); answer.Code != tooLarge.V1Status() || refusalCode(answer.Body.Bytes()) != tooLarge.V1Name() {
				t.Errorf("%s with a body one byte past its limit: status=%d body=%s, want %d %s",
					of, answer.Code, answer.Body.String(), tooLarge.V1Status(), tooLarge.V1Name())
			}
			if slices.Contains(followers, name) {
				waiting := tour.request(t, step.route, owner.request, "")
				waiting.Header.Set("Expect", "100-continue")
				if response, _ := overTheWire(waiting, 1, "", false); response.StatusCode != http.StatusNoContent {
					t.Errorf("%s with an Expect: 100-continue body never sent: first answer %d, want final 204", of, response.StatusCode)
				}
			} else {
				response, body := overTheWire(tour.request(t, step.route, owner.request, ""), 100, cut, true)
				if response.StatusCode != http.StatusBadRequest || refusalCode(body) != apicode.InvalidJSON.V1Name() {
					t.Errorf("%s with a body cut short of its declared length: status=%d body=%s, want 400 %s",
						of, response.StatusCode, body, apicode.InvalidJSON.V1Name())
				}
			}
			if !keyedMethod(step.route) {
				continue
			}
			keyed := owner.request
			keyed.As = tourPerson("alice")
			if step.route.Caller.Kind == callerBearer {
				keyed.As = tourBearer(tour.personToken)
			}
			whole, err := json.Marshal(keyed.Body)
			if err != nil {
				t.Fatal(err)
			}
			id := keyed.Path["id"]
			heldState := func(key string) string {
				t.Helper()
				var state string
				if err := tour.database.Pool.QueryRow(context.Background(), `
					select coalesce((
						select jsonb_build_object('key', to_jsonb(k), 'comment', to_jsonb(c))::text
						from request_keys k cross join comments c
						where k.login = 'alice' and k.idempotency_key = $1 and c.id = $2
					), 'no row under the key')
				`, key, id).Scan(&state); err != nil {
					t.Fatalf("read the held key %s and comment %s: %v", key, id, err)
				}
				return state
			}
			invalidStatus, invalidCode := answerOn(step.route, apicode.KeyInvalid)
			inFlightStatus, inFlightCode := answerOn(step.route, apicode.KeyInFlight)
			sends := []keyedSend{
				{under: "an invalid key, its body announced and never sent", key: "invalid/key", declared: 100, expect: true,
					status: invalidStatus, code: invalidCode},
				{under: "a key in flight, its body announced and never sent", key: "ownerless-body-in-flight-" + uuid.NewString(), held: true,
					declared: 100, expect: true, status: inFlightStatus, code: inFlightCode, keys: 1},
			}
			if name == edit {
				sends = append(sends, keyedSend{under: "a key of its own, its body cut short of its declared length", key: "ownerless-body-cut-" + uuid.NewString(),
					sent: cut, declared: 100, closed: true, status: http.StatusBadRequest, code: apicode.RequestBodyUnreadable.V1Name()})
				if owner.onIssue {
					sends = append(sends,
						keyedSend{under: "a key of its own, its whole body sent and its sender's side then closed", key: "ownerless-body-closed-" + uuid.NewString(),
							sent: string(whole), declared: len(whole), closed: true, status: http.StatusOK, keys: 1, saved: true},
						keyedSend{under: "a key in flight, a different whole body sent and its sender's side then closed", key: "ownerless-body-closed-in-flight-" + uuid.NewString(),
							held: true, sent: string(whole), declared: len(whole), closed: true, status: http.StatusUnprocessableEntity, code: apicode.KeyReused.V1Name(), keys: 1},
					)
				}
			}
			for _, send := range sends {
				var heldBefore string
				if send.held {
					first := keyed
					if send.closed {
						first.Body = map[string]any{"body": "The first request holds a different edit."}
					}
					held := tour.request(t, step.route, first, send.key)
					held.SetPathValue("id", id)
					holdRequestKey(t, tour.database, heldKey{login: "alice", key: send.key, request: held, pattern: step.route.Pattern})
					heldBefore = heldState(send.key)
				}
				sending := tour.request(t, step.route, keyed, send.key)
				if send.expect {
					sending.Header.Set("Expect", "100-continue")
				}
				response, body := overTheWire(sending, send.declared, send.sent, send.closed)
				if response.StatusCode != send.status || send.code != "" && refusalCode(body) != send.code {
					t.Errorf("%s under %s: first answer %d %s, want %d %s", of, send.under, response.StatusCode, body, send.status, send.code)
				}
				if stored := keyRows(send.key); stored != send.keys {
					t.Errorf("%s under %s: request_keys holds %d rows under its key, want %d", of, send.under, stored, send.keys)
				}
				if heldBefore != "" {
					if after := heldState(send.key); after != heldBefore {
						t.Errorf("%s under %s changed the held key or comment:\n%s\nwant\n%s", of, send.under, after, heldBefore)
					}
				}
				if !send.saved {
					continue
				}
				var edited struct {
					Body string `json:"body"`
				}
				if err := json.Unmarshal(whole, &edited); err != nil {
					t.Fatal(err)
				}
				var saved string
				if err := tour.database.Pool.QueryRow(context.Background(), `select body from comments where id = $1`, id).Scan(&saved); err != nil {
					t.Fatalf("read the body of comment %s: %v", id, err)
				}
				if saved != edited.Body {
					t.Errorf("%s under %s: the comment holds %q, want the edit %q saved", of, send.under, saved, edited.Body)
				}
			}
		}
	}
}

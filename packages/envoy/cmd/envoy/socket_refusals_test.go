package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
)

// refusalCalls are the command lines that reach r's route: for GET /session a local read and a
// send, which both read the session first; for the other routes the one leaf that sends that
// route, with the topic or role of r's request.
func refusalCalls(t *testing.T, r agentsockettest.SessionRefusal) [][]string {
	t.Helper()
	var request struct {
		Topics []string `json:"topics"`
		Role   string   `json:"role"`
	}
	if r.Request != "" {
		if err := json.Unmarshal([]byte(r.Request), &request); err != nil {
			t.Fatalf("request %q of %s %s: %v", r.Request, r.Method, r.Route, err)
		}
	}
	switch r.Method + " " + r.Route {
	case "GET /session":
		return [][]string{{"topic", "list"}, {"session", "send", sessionB, "--message-file", "-"}}
	case "POST /subscribe":
		return [][]string{append([]string{"topic", "follow"}, request.Topics...)}
	case "POST /unsubscribe":
		if len(request.Topics) == 0 {
			return [][]string{{"topic", "unfollow", "--all"}}
		}
		return [][]string{append([]string{"topic", "unfollow"}, request.Topics...)}
	case "POST /role":
		return [][]string{{"role", "claim", request.Role}}
	case "GET /inbox":
		return [][]string{{"inbox", "view"}}
	}
	t.Fatalf("no envoy leaf sends %s %s", r.Method, r.Route)
	return nil
}

// c-socket part (2) on each socket kind: each refusal of local contract draft 11 on each route
// that can answer it (agentsockettest.Refusals) ends the command with exit 1, apart from the
// socket's HTTP status, with the socket's code and words as its own error, in text and in the
// --json problem, with applied no and retryable only for not_connected. The leaf sends its
// route once with the request the case names, and nothing reaches the listener or the broker.
func TestCommandEachRefusalOfDraft11IsItsOwnError(t *testing.T) {
	refusals := agentsockettest.Refusals()
	kinds := agentsockettest.SocketKinds()
	if len(refusals) == 0 || len(kinds) == 0 {
		t.Fatalf("UNKNOWN: %d refusals on %d socket kinds; no case ran", len(refusals), len(kinds))
	}
	codes := map[string]bool{}
	for _, kind := range kinds {
		for _, refusal := range refusals {
			codes[refusal.Code] = true
			for _, args := range refusalCalls(t, refusal) {
				name := kind.Name + "/" + refusal.Code + "/" + refusal.Method + " " + refusal.Route + "/" + strings.Join(args, " ")
				t.Run(name, func(t *testing.T) {
					socket := agentsockettest.NewRefusalCase(t, kind, sessionA, refusal)
					r := envoyopstest.New(t).WithServer(socket, kind.Env)
					text := rigEnvoy(t, r, "omp", "hello", args...)
					if text.exit != 1 || text.stdout != "" {
						t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1 and no stdout", text.exit, text.stdout, text.stderr)
					}
					if !strings.HasPrefix(text.stderr, refusal.Code+": "+refusal.Detail) {
						t.Errorf("stderr %q; want %q first", text.stderr, refusal.Code+": "+refusal.Detail)
					}
					problem := expectFailure(t, rigEnvoy(t, r, "omp", "hello", append(args, "--json")...), 1, refusal.Code)
					detail, _ := problem["detail"].(string)
					if !strings.HasPrefix(detail, refusal.Detail) || problem["status"] != float64(refusal.Status) || problem["applied"] != "no" || problem["retryable"] != refusal.Retryable {
						t.Errorf("problem %v; want detail %q, status %d, applied no and retryable %t", problem, refusal.Detail, refusal.Status, refusal.Retryable)
					}
					expectNothingSent(t, r)
					if refusal.Route == "/session" {
						return
					}
					sent := r.SocketRequests(refusal.Route)
					if len(sent) != 2 {
						t.Fatalf("%d requests to %s for two calls; want one each", len(sent), refusal.Route)
					}
					for _, request := range sent {
						if request.Method != refusal.Method || !sameJSON(string(request.Body), refusal.Request) {
							t.Errorf("request %s %s %q; want %s with %q", request.Method, request.Path, request.Body, refusal.Method, refusal.Request)
						}
					}
				})
			}
		}
	}
	for _, code := range []string{"invalid", "role_held", "role_fixed", "refused", "no_session", "not_connected", "turn_over"} {
		if !codes[code] {
			t.Errorf("no case of %s, a code of draft 11", code)
		}
	}
}

// sameJSON reports whether got and want hold the same JSON value; an empty want matches an empty
// body.
func sameJSON(got, want string) bool {
	if strings.TrimSpace(want) == "" {
		return strings.TrimSpace(got) == ""
	}
	var a, b any
	return json.Unmarshal([]byte(got), &a) == nil && json.Unmarshal([]byte(want), &b) == nil && reflect.DeepEqual(a, b)
}

package agentsockettest_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
)

// draft11Routes is the "Errors" table of local contract draft 11 with the routes whose answer
// each code can be, read from the contract apart from Refusals: invalid for a request that
// cannot be read or a topic or role name of a wrong form; role_held and role_fixed for POST
// /role; refused for a role and for a subagent's reply address (GET /session); no_session for
// GET /session before a conversation; not_connected for GET /session, a role, and an
// unsubscribe from every topic; turn_over for GET /session in the Go harness.
var draft11Routes = map[string][]string{
	"invalid":       {"GET /inbox", "POST /role", "POST /subscribe", "POST /unsubscribe"},
	"role_held":     {"POST /role"},
	"role_fixed":    {"POST /role"},
	"refused":       {"GET /session", "POST /role"},
	"no_session":    {"GET /session"},
	"not_connected": {"GET /session", "POST /role", "POST /unsubscribe"},
	"turn_over":     {"GET /session"},
}

var draft11Status = map[string]int{
	"invalid": 400, "role_held": 409, "role_fixed": 409, "refused": 403, "no_session": 503, "not_connected": 503, "turn_over": 409,
}

func TestRefusalsHoldEachCodeOfDraft11OnEachOfItsRoutes(t *testing.T) {
	refusals := agentsockettest.Refusals()
	if len(refusals) == 0 {
		t.Fatal("UNKNOWN: Refusals gave no case, so no code of draft 11 was checked")
	}
	got := map[string][]string{}
	for _, r := range refusals {
		route := r.Method + " " + r.Route
		got[r.Code] = append(got[r.Code], route)
		if want, ok := draft11Status[r.Code]; !ok || r.Status != want || r.Answer.Status != want {
			t.Errorf("%s %s: status %d (answer %d); draft 11 gives %s the status %d", route, r.Code, r.Status, r.Answer.Status, r.Code, want)
		}
		if strings.TrimSpace(r.Detail) == "" || r.Answer.Body != `{"code":"`+r.Code+`","error":"`+r.Detail+`"}` {
			t.Errorf("%s %s: answer %s with detail %q; want draft 11's error object with Envoy's reason", route, r.Code, r.Answer.Body, r.Detail)
		}
		if (r.Method == http.MethodPost) == (r.Request == "") {
			t.Errorf("%s %s: request %q; want a body for a POST and none for a GET", route, r.Code, r.Request)
		}
	}
	for code, routes := range draft11Routes {
		have := slices.Sorted(slices.Values(got[code]))
		if !slices.Equal(have, routes) {
			t.Errorf("code %s on %q; draft 11 gives it on %q", code, have, routes)
		}
	}
	for code := range got {
		if _, ok := draft11Routes[code]; !ok {
			t.Errorf("code %s is no code of draft 11", code)
		}
	}
}

func TestEachRefusalReachesTheClientAsItsOwnErrorAndAppliesNothing(t *testing.T) {
	t.Parallel()
	for _, r := range agentsockettest.Refusals() {
		t.Run(r.Method+" "+r.Route+"/"+r.Name, func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.NewRefusalCase(t, agentsockettest.ProgramSocket, agentsessiontest.SessionA, r)
			c := agentsocket.New(agentsocket.Options{Path: fixture.Path})
			var request struct {
				Topics []string `json:"topics"`
				Role   string   `json:"role"`
			}
			if r.Request != "" {
				if err := json.Unmarshal([]byte(r.Request), &request); err != nil {
					t.Fatalf("request %q: %v", r.Request, err)
				}
			}
			var err error
			switch r.Route {
			case "/session":
				_, err = c.Session(t.Context())
			case "/inbox":
				_, err = c.Inbox(t.Context(), 50)
			case "/subscribe":
				_, err = c.Subscribe(t.Context(), request.Topics)
			case "/unsubscribe":
				_, err = c.Unsubscribe(t.Context(), request.Topics)
			case "/role":
				_, err = c.Role(t.Context(), request.Role)
			default:
				t.Fatalf("no client call for route %s", r.Route)
			}
			var e *agentsocket.Error
			if !errors.As(err, &e) || e.Code != r.Code || e.Status != r.Status || e.Detail != r.Detail || e.Applied != "no" || e.Retryable != r.Retryable {
				t.Fatalf("error %#v; want %s %d with Envoy's text %q, nothing applied, retryable %t", err, r.Code, r.Status, r.Detail, r.Retryable)
			}
			want := []string{"GET /session"}
			if r.Route != "/session" {
				want = append(want, r.Method+" "+r.Route)
			}
			requests := fixture.Requests()
			var have []string
			for _, q := range requests {
				have = append(have, q.Method+" "+q.Path)
			}
			if !slices.Equal(have, want) {
				t.Fatalf("requests %q; want %q, each once", have, want)
			}
			if r.Method == http.MethodPost && string(requests[1].Body) != r.Request {
				t.Errorf("request body %s; want %s", requests[1].Body, r.Request)
			}
			if len(fixture.Effects()) != 0 {
				t.Errorf("effects %d; a refusal applies nothing", len(fixture.Effects()))
			}
		})
	}
}

func TestSocketKindsNameTheirSessionMembers(t *testing.T) {
	kinds := agentsockettest.SocketKinds()
	if len(kinds) != 3 {
		t.Fatalf("UNKNOWN: %d socket kinds; want Envoy's program, the terminal plugin's and the Go harness's", len(kinds))
	}
	session := agentsessiontest.SessionA
	for _, k := range kinds {
		fixture := agentsockettest.New(t)
		fixture.Script(http.MethodGet, "/session", k.Session(session, ""))
		got, err := agentsocket.New(agentsocket.Options{Path: fixture.Path, Kind: k.Env}).Session(t.Context())
		if err != nil || got.Session != session || got.DirectSource() != k.Direct(session) {
			t.Fatalf("%s: session %+v, %v; want %s with a direct source %s", k.Name, got, err, session, k.Direct(session))
		}
		if alias := k.Direct(session); k == agentsockettest.TerminalSocket && (alias == session || !strings.HasPrefix(alias, "subagent~")) {
			t.Errorf("terminal: direct source %q; want the subagent's alias", alias)
		}
		if k == agentsockettest.GoHarnessSocket && got.TurnMode != "assigned" {
			t.Errorf("go-harness: turn mode %q; want assigned", got.TurnMode)
		}
	}
}

package envoytools_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

const followed = `{"added":["notifications.team.example"],"already":[],"refused":[],"warnings":[]}`

var (
	followArgs     = map[string]any{"topics": []any{"notifications.team.example"}}
	errorTextRuns  = [][]string{nil, {"P6a"}}
	localWriteCall = map[string]toolCall{
		"/subscribe":   {"envoy_subscribe", followArgs},
		"/unsubscribe": {"envoy_unsubscribe", followArgs},
		"/role":        {"envoy_role_set", map[string]any{"role": "example-lead"}},
	}
)

type toolCall struct {
	tool string
	args map[string]any
}

type problemText struct {
	code, detail string
	facts        map[string]string
}

func problemOf(text string) problemText {
	lines := strings.Split(text, "\n")
	out := problemText{facts: map[string]string{}}
	if code, detail, ok := strings.Cut(lines[0], ": "); ok && code != "" && strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_") == "" {
		out.code, out.detail = code, detail
	}
	for _, line := range lines[1:] {
		if label, value, ok := strings.Cut(line, ": "); ok {
			out.facts[label] = value
		}
	}
	return out
}

func outcomeName(declined []string) string {
	if len(declined) == 0 {
		return "every change"
	}
	return "declined " + strings.Join(declined, "+")
}

func refusedAs(t *testing.T, text string, declined []string, code, detail string) {
	t.Helper()
	p := problemOf(text)
	if slices.Contains(declined, "P6a") {
		if p.code != "" || p.facts["Applied"] != "" || !strings.Contains(text, detail) {
			t.Errorf("under the alternative of P6 (a): %q; want today's message, with no code or applied line, holding %q", text, detail)
		}
		return
	}
	if p.code != code || !strings.Contains(p.detail, detail) {
		t.Errorf("under the change of P6 (a): %q; want the code %s and a detail holding %q", text, code, detail)
	}
}

func openWithChoices(t *testing.T, r *envoyopstest.Rig, declined []string) *mcp.ClientSession {
	t.Helper()
	return connect(t, envoytools.Options{Config: r.Config(), Choices: choicesOf(t, declined...)})
}

func TestASessionChangeRefusesThatCallAndEveryLaterCallOfTheProcess(t *testing.T) {
	for _, declined := range errorTextRuns {
		t.Run(outcomeName(declined), func(t *testing.T) {
			r := envoyopstest.New(t).WithServer(agentsockettest.NewReconnectCase(t), "")
			r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: followed})
			session := openWithChoices(t, r, declined)
			succeed(t, session, "envoy_subscribe", followArgs)
			if n := len(r.Socket.Effects()); n != 1 {
				t.Fatalf("the write under the first A applied %d times, want once", n)
			}
			r.Socket.Stop()
			r.Socket.Start()
			for i, c := range []toolCall{{"envoy_subscribe", followArgs}, {"envoy_inbox", nil}, {"envoy_subscribe", followArgs}, {"envoy_whoami", nil}} {
				text := fail(t, session, c.tool, c.args)
				refusedAs(t, text, declined, "SESSION_CHANGED", "")
				if strings.Contains(text, "for B") {
					t.Errorf("call %d (%s) after the socket named B: %q holds B's message", i, c.tool, text)
				}
			}
			if n, reads := len(r.Socket.Effects()), len(r.SocketRequests("/inbox")); n != 1 || reads != 0 {
				t.Errorf("after the change the socket applied %d writes in all and saw %d inbox reads; want the one write before it and no read", n, reads)
			}
			succeed(t, openWithChoices(t, r, declined), "envoy_subscribe", followArgs)
			if n := len(r.Socket.Effects()); n != 2 {
				t.Errorf("a new server process on the socket that names A again applied %d writes in all, want its own one beside the first", n)
			}
		})
	}
}

func TestAnInboxReadThatSeesAnotherSessionReturnsNothingAndLaterWritesAreRefused(t *testing.T) {
	for _, declined := range errorTextRuns {
		t.Run(outcomeName(declined), func(t *testing.T) {
			r := envoyopstest.New(t).WithServer(agentsockettest.NewReconnectCase(t), "")
			r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: followed})
			session := openWithChoices(t, r, declined)
			succeed(t, session, "envoy_whoami", nil)
			text := fail(t, session, "envoy_inbox", nil)
			refusedAs(t, text, declined, "SESSION_CHANGED", "")
			if strings.Contains(text, "for B") {
				t.Errorf("the inbox read that saw B: %q holds B's message", text)
			}
			for range 2 {
				refusedAs(t, fail(t, session, "envoy_subscribe", followArgs), declined, "SESSION_CHANGED", "")
			}
			if n, reads := len(r.Socket.Effects()), len(r.SocketRequests("/inbox")); n != 0 || reads != 0 {
				t.Errorf("the socket applied %d writes and saw %d inbox reads; want none", n, reads)
			}
			succeed(t, openWithChoices(t, r, declined), "envoy_subscribe", followArgs)
			if n := len(r.Socket.Effects()); n != 1 {
				t.Errorf("a new server process on the socket that names A applied %d writes, want one", n)
			}
		})
	}
}

func TestOfTwoConcurrentFirstWritesAfterARefusedStartOneBindsTheSession(t *testing.T) {
	for _, start := range agentsockettest.FirstBindingStarts() {
		t.Run(start.Body, func(t *testing.T) {
			socket := agentsockettest.NewFirstBindingCase(t, start)
			socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: followed})
			r := envoyopstest.New(t).WithServer(socket, "")
			server, err := envoytools.NewServer(envoytools.Options{Config: r.Config()})
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			armed, entered := false, 0
			both := make(chan struct{})
			server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
				return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
					mu.Lock()
					wait := armed && method == "tools/call"
					if wait {
						entered++
						if entered == 2 {
							close(both)
						}
					}
					mu.Unlock()
					if wait {
						select {
						case <-both:
						case <-time.After(5 * time.Second):
						}
					}
					return next(ctx, method, req)
				}
			})
			session := connectServer(t, server)
			fail(t, session, "envoy_subscribe", followArgs)
			if n := len(socket.Effects()); n != 0 {
				t.Fatalf("the refused start applied %d writes, want none", n)
			}
			mu.Lock()
			armed = true
			mu.Unlock()
			var wait sync.WaitGroup
			texts, failed := make([]string, 2), make([]bool, 2)
			for i := range texts {
				wait.Go(func() { texts[i], failed[i] = call(t, session, "envoy_subscribe", followArgs) })
			}
			wait.Wait()
			mu.Lock()
			overlapped := entered == 2
			armed = false
			mu.Unlock()
			if !overlapped {
				t.Fatal("the two first writes did not reach the server together, so they did not overlap: UNKNOWN")
			}
			succeeded := 0
			for i := range texts {
				if !failed[i] {
					succeeded++
				} else {
					refusedAs(t, texts[i], nil, "SESSION_CHANGED", "")
				}
			}
			if succeeded != 1 || len(socket.Effects()) != 1 {
				t.Errorf("%d successes and %d applied writes from two concurrent first writes (%q); want one owner bound and one write", succeeded, len(socket.Effects()), texts)
			}
			refusedAs(t, fail(t, session, "envoy_subscribe", followArgs), nil, "SESSION_CHANGED", "")
			if n := len(socket.Effects()); n != 1 {
				t.Errorf("a write after the socket names B applied: %d writes in all; want A bound first, and no second write", n)
			}
		})
	}
}

func TestALostLocalWriteIsReportedUnknownAfterOneWrite(t *testing.T) {
	for _, route := range agentsockettest.LocalWrites {
		c, ok := localWriteCall[route]
		if !ok {
			t.Fatalf("no tool writes %s in this test: UNKNOWN", route)
		}
		for _, declined := range errorTextRuns {
			t.Run(route+" "+outcomeName(declined), func(t *testing.T) {
				r := envoyopstest.New(t).WithServer(agentsockettest.NewLostWriteCase(t, route), "")
				text := fail(t, openWithChoices(t, r, declined), c.tool, c.args)
				if p := problemOf(text); !slices.Contains(declined, "P6a") && p.facts["Applied"] != "unknown" {
					t.Errorf("%s: %q; want the outcome reported unknown", c.tool, text)
				}
				if writes, applied := len(r.SocketRequests(route)), len(r.Socket.Effects()); writes != 1 || applied != 1 {
					t.Errorf("%d writes to %s and %d applied; want one of each, with no second try", writes, route, applied)
				}
			})
		}
	}
}

func TestTheSocketWaitDialsWithoutAWriteAndEndsAfterTenSeconds(t *testing.T) {
	t.Run("a socket that answers after refused dials", func(t *testing.T) {
		t.Parallel()
		const refused = 3
		socket := agentsockettest.NewRefusedDialsCase(t, "/subscribe", refused)
		r := envoyopstest.New(t).WithServer(socket, "")
		config := r.Config()
		config.SocketTimeout = 0
		succeed(t, connect(t, envoytools.Options{Config: config}), "envoy_subscribe", followArgs)
		if applied, dials := len(socket.Effects()), socket.Dials(); applied != 1 || dials <= refused {
			t.Errorf("%d applied writes after %d dials; want one write after the %d refused dials", applied, dials, refused)
		}
	})
	t.Run("a socket that never answers", func(t *testing.T) {
		t.Parallel()
		socket := agentsockettest.NewRefusedDialsCase(t, "/subscribe", -1)
		r := envoyopstest.New(t).WithServer(socket, "")
		config := r.Config()
		config.SocketTimeout = 0
		session := connect(t, envoytools.Options{Config: config})
		start := time.Now()
		text := fail(t, session, "envoy_subscribe", followArgs)
		took := time.Since(start)
		if took < 9500*time.Millisecond || took > 13*time.Second {
			t.Errorf("the error came after %s; want it when the 10 s wait of R13 ends", took)
		}
		if requests := len(socket.Requests()); requests != 0 {
			t.Errorf("the socket recorded %d requests; want none, since no connection was taken", requests)
		}
		if dials := socket.Dials(); dials < 2 || dials > 201 {
			t.Errorf("%d dials in the wait; want repeated dials, at most one every 50 ms", dials)
		}
		if p := problemOf(text); p.code != "not_connected" {
			t.Errorf("the error after the wait: %q; want not_connected, as the shared case reports", text)
		}
	})
}

func TestARefusedRoleClaimGivesTheErrorTextOfP6aInBothOutcomesOfP4(t *testing.T) {
	refusals := agentsockettest.RoleRefusals()
	if !slices.ContainsFunc(refusals, func(r agentsockettest.SessionRefusal) bool { return r.Code == "role_fixed" }) {
		t.Fatal("agentsockettest.RoleRefusals has no role_fixed answer, so role_fixed is not checked: UNKNOWN")
	}
	for _, refusal := range refusals {
		for _, declined := range [][]string{nil, {"P4"}, {"P6a"}, {"P4", "P6a"}} {
			t.Run(refusal.Name+" "+outcomeName(declined), func(t *testing.T) {
				r := envoyopstest.New(t).WithSocket(t, "", agentsockettest.Session(sessionA, ""))
				r.Socket.Script(http.MethodPost, "/role", refusal.Answer)
				text := fail(t, openWithChoices(t, r, declined), "envoy_role_set", map[string]any{"role": agentsockettest.RefusedRole})
				refusedAs(t, text, declined, refusal.Code, refusal.Detail)
				if p := problemOf(text); !slices.Contains(declined, "P6a") && p.facts["Applied"] != "no" {
					t.Errorf("%q; want the claim reported not applied", text)
				}
				if writes, applied, contacts := len(r.SocketRequests("/role")), len(r.Socket.Effects()), len(r.Listener.Requests()); writes != 1 || applied != 0 || contacts != 0 {
					t.Errorf("%d role writes, %d applied, %d listener requests; want one refused write and no listener request", writes, applied, contacts)
				}
			})
		}
	}
}

func TestATopicTheSocketRefusesIsRefusedByTheSocketAlone(t *testing.T) {
	for _, c := range agentsockettest.InvalidSubscriptions() {
		for _, declined := range errorTextRuns {
			t.Run(c.Name+" "+outcomeName(declined), func(t *testing.T) {
				r := envoyopstest.New(t).WithServer(agentsockettest.NewInvalidSubscriptionCase(t, c), "")
				text := fail(t, openWithChoices(t, r, declined), "envoy_subscribe", map[string]any{"topics": []any{c.Topic}})
				refusedAs(t, text, declined, "invalid", c.Detail)
				if writes, applied, contacts := len(r.SocketRequests("/subscribe")), len(r.Socket.Effects()), len(r.Listener.Requests()); writes != 1 || applied != 0 || contacts != 0 {
					t.Errorf("%d subscribe writes, %d applied, %d listener requests; want the one write the socket refused", writes, applied, contacts)
				}
			})
			t.Run(c.Name+" accepted "+outcomeName(declined), func(t *testing.T) {
				r := envoyopstest.New(t).WithSocket(t, "", agentsockettest.Session(sessionA, ""))
				r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["` + c.Topic + `"],"already":[],"refused":[],"warnings":[]}`})
				succeed(t, openWithChoices(t, r, declined), "envoy_subscribe", map[string]any{"topics": []any{c.Topic}})
				if writes, applied := len(r.SocketRequests("/subscribe")), len(r.Socket.Effects()); writes != 1 || applied != 1 {
					t.Errorf("control: %d writes and %d applied for a socket that takes the topic; want one of each", writes, applied)
				}
			})
		}
	}
}

func TestARoleThatAnotherSessionHoldsIsTakenWithOnePost(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", agentsockettest.Session(sessionA, ""))
	r.Socket.Script(http.MethodPost, "/role", agentsockettest.Answer{Body: `{"role":"example-lead","released":"example-helper","warnings":[]}`})
	text := succeed(t, open(t, r), "envoy_role_set", map[string]any{"role": "example-lead"})
	if strings.Contains(text, "is held by") {
		t.Errorf("the takeover result %q holds the text of today's 409, which R42 says never appears", text)
	}
	if writes, contacts := len(r.SocketRequests("/role")), r.Listener.Requests(); writes != 1 || len(contacts) != 0 {
		t.Errorf("%d role writes and listener requests %v; want one POST /role and no holder read", writes, contacts)
	}
}

func TestAGrantKeyedWriteKeepsTheGrantsKeyAcrossARetryAndStoresOneMessage(t *testing.T) {
	for _, newCase := range []func(testing.TB) agentsockettest.GrantCase{agentsockettest.NewGrantCase, agentsockettest.NewPublishGrantCase} {
		g := newCase(t)
		path, c := "/v1/messages/send", toolCall{"envoy_send", map[string]any{"session_id": g.Destination, "message": "hi"}}
		receipt := listenerclienttest.Answer{Receipt: true}
		if g.Route != "envoy.send" {
			path, c = "/v1/messages/publish", toolCall{"envoy_publish", map[string]any{"topic": g.Destination, "message": "hi"}}
			receipt = listenerclienttest.Answer{}
			for _, rc := range listenerclienttest.Receipts() {
				if rc.Route == path && rc.Status == http.StatusOK {
					receipt = listenerclienttest.Answer{Status: rc.Status, Body: rc.Body}
				}
			}
			if receipt.Body == "" {
				t.Fatalf("listenerclienttest has no delivered receipt for %s: UNKNOWN", path)
			}
		}
		for _, declined := range [][]string{nil, {"P6b"}} {
			t.Run(g.Route+" "+outcomeName(declined), func(t *testing.T) {
				g := newCase(t)
				r := envoyopstest.New(t).WithServer(g.Server, "go-harness")
				r.Listener.Script(http.MethodPost, path, listenerclienttest.Answer{Drop: true}, receipt)
				session := openWithChoices(t, r, declined)
				refusedAs(t, fail(t, session, c.tool, c.args), nil, "turn_over", "")
				if n := len(r.Requests(path)); n != 0 {
					t.Fatalf("the ended turn sent %d requests, want none", n)
				}
				succeed(t, session, c.tool, c.args)
				requests := r.Requests(path)
				for _, request := range requests {
					if key := decoded(t, request.Body)["idempotency_key"]; key != g.Key {
						t.Errorf("a request under the grant carries key %v; want the grant's %s", key, g.Key)
					}
				}
				if len(requests) < 2 || len(r.Listener.Effects(path)) != 1 {
					t.Errorf("%d requests and %d stored messages after a dropped answer; want a second try with the grant's key and one stored message", len(requests), len(r.Listener.Effects(path)))
				}
				if g.Route == "envoy.send" {
					fail(t, session, c.tool, map[string]any{"session_id": g.Destination, "message": "hi", "idempotency_key": "0123456789abcdef0123456789abcdef"})
					if n := len(r.Requests(path)); n != len(requests) {
						t.Errorf("a caller key that differs from the grant's sent %d more requests; want it refused before any send", n-len(requests))
					}
					r.Listener.Script(http.MethodPost, path, receipt)
					succeed(t, session, c.tool, map[string]any{"session_id": g.Destination, "message": "hi", "idempotency_key": g.Key})
					resent := r.Requests(path)
					if len(resent) != len(requests)+1 || decoded(t, resent[len(resent)-1].Body)["idempotency_key"] != g.Key {
						t.Errorf("a resend under the grant's own key: %d more requests; want one, under %s, with no UUID refusal", len(resent)-len(requests), g.Key)
					}
				}
			})
		}
	}
}

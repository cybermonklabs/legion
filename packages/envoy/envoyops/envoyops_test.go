package envoyops_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest/seam"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/slackpost"
)

const (
	sessionA = agentsessiontest.SessionA
	sessionB = agentsessiontest.SessionB
	sessionC = agentsessiontest.SessionC
)

func open(t *testing.T, r *envoyopstest.Rig) *envoyops.Ops {
	t.Helper()
	ops, err := envoyops.New(r.Config())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return ops
}

func message(text string) envoyops.Message { return envoyops.Message{Text: text} }

func body(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("request body %q: %v", raw, err)
	}
	return decoded
}

func scriptSends(r *envoyopstest.Rig) {
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
	r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Body: `{"event_id":"e-2","recipients":1}`})
}

func code(err error) string {
	var listener *listenerclient.Error
	var socket *agentsocket.Error
	var ops *envoyops.Error
	switch {
	case errors.As(err, &listener):
		return listener.Code
	case errors.As(err, &socket):
		return socket.Code
	case errors.As(err, &ops):
		return ops.Code
	}
	return ""
}

func applied(err error) string {
	var listener *listenerclient.Error
	var socket *agentsocket.Error
	var ops *envoyops.Error
	switch {
	case errors.As(err, &listener):
		return listener.Applied
	case errors.As(err, &socket):
		return socket.Applied
	case errors.As(err, &ops):
		return ops.Applied
	}
	return ""
}

func TestReplyAddressNamesTheDirectSourceAndPublishNamesTheOwner(t *testing.T) {
	for _, tc := range agentsockettest.ReplyAddressCases(sessionA, listenerclienttest.TaskAlias(sessionA, "task")) {
		t.Run(tc.Name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, tc.Member))
			r.Env["OMP_SESSION_ID"], r.Env["AGENT_SECRETS_SESSION"] = sessionC, sessionC
			scriptSends(r)
			ops := open(t, r)
			self, err := ops.ViewSelf(t.Context())
			if err != nil || self.Session != sessionA || self.ReplyAddress != tc.Direct {
				t.Fatalf("ViewSelf = %+v, %v; want owner %s and reply address %q", self, err, sessionA, tc.Direct)
			}
			if _, err := ops.Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if _, err := ops.Publish(t.Context(), envoyops.PublishInput{Topic: "notifications.team.example", Message: message("hello")}); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			sent := body(t, r.Requests("/v1/messages/send")[0].Body)
			source, named := sent["source_session"]
			if tc.Direct == "" && named || tc.Direct != "" && source != tc.Direct || sent["source"] != "agent" {
				t.Errorf("send body %v; want source agent and source_session %q (none when empty)", sent, tc.Direct)
			}
			published := body(t, r.Requests("/v1/messages/publish")[0].Body)
			if published["source_session"] != sessionA || published["source"] != "agent" {
				t.Errorf("publish body %v; want source agent and the owner %s", published, sessionA)
			}
			if got := r.Broker.Sessions(); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != sessionA }) {
				t.Errorf("trades named %q; want only the owner %s", got, sessionA)
			}
		})
	}
}

func TestAFailedRegistrationSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer agentsockettest.Answer
		want   string
	}{
		{"registration_error", envoyopstest.SocketSession(sessionA, `,"registration_error":"not connected to Envoy"`), envoyops.CodeRegistrationFailed},
		{"GET /session refused", agentsockettest.Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"no_session","error":"waiting"}`}, "no_session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", tc.answer)
			scriptSends(r)
			ops := open(t, r)
			_, err := ops.Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")})
			if code(err) != tc.want {
				t.Errorf("Send: %v; want %s", err, tc.want)
			}
			_, err = ops.Publish(t.Context(), envoyops.PublishInput{Topic: "notifications.team.example", Message: message("hello")})
			if code(err) != tc.want {
				t.Errorf("Publish: %v; want %s", err, tc.want)
			}
			if got := r.Listener.Requests(); len(got) != 0 {
				t.Errorf("the listener got %d requests; want none", len(got))
			}
			if got := r.Broker.Sessions(); len(got) != 0 {
				t.Errorf("the broker traded for %q; want no trade", got)
			}
		})
	}
}

func TestASocketThatFailsNeverFallsBack(t *testing.T) {
	t.Run("at startup", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, "")).UnderOhMyPi(sessionB)
		r.Env["AGENT_SECRETS_SESSION"] = sessionC
		r.Socket.Stop()
		scriptSends(r)
		ops := open(t, r)
		_, err := ops.Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")})
		if code(err) != "not_connected" {
			t.Fatalf("Send: %v; want not_connected", err)
		}
		if got := len(r.Listener.Requests()) + len(r.Broker.Sessions()); got != 0 {
			t.Errorf("%d listener requests or trades; want none", got)
		}
	})
	t.Run("on reconnect", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
		scriptSends(r)
		ops := open(t, r)
		_, err := ops.Send(t.Context(), envoyops.SendInput{Session: sessionC, Message: message("hello")})
		if code(err) != "SESSION_CHANGED" {
			t.Fatalf("Send: %v; want SESSION_CHANGED", err)
		}
		if got := r.Requests("/v1/messages/send"); len(got) != 0 {
			t.Errorf("%d sends; want none", len(got))
		}
	})
}

// A session change returns none of the other session's messages: after an earlier read bound A,
// and on a reconnect during the inbox read itself (the first connection reads A and loses the
// inbox read; the next reads B).
func TestASessionChangeReturnsNothingOfTheOtherSession(t *testing.T) {
	forB := agentsockettest.Answer{Body: `{"messages":[{"id":"m-1","from":"agent:` + sessionB + `","text":"for B"}]}`}
	for _, tc := range []struct {
		name   string
		inbox  []agentsockettest.Answer
		bind   bool
		lookup int
	}{
		{"after a read that bound A", []agentsockettest.Answer{forB}, true, 0},
		{"on a reconnect during the read", []agentsockettest.Answer{{Drop: true}, forB}, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
			r.Socket.Script(http.MethodGet, "/inbox", tc.inbox...)
			ops := open(t, r)
			if tc.bind {
				if _, err := ops.Topics(t.Context()); err != nil {
					t.Fatalf("Topics: %v", err)
				}
			}
			answer, err := ops.Inbox(t.Context(), 10)
			if code(err) != "SESSION_CHANGED" || len(answer.Messages) != 0 {
				t.Fatalf("Inbox = %+v, %v; want SESSION_CHANGED and no message", answer, err)
			}
			if got := r.SocketRequests("/inbox"); len(got) != tc.lookup {
				t.Errorf("%d inbox reads; want %d, none on B's connection", len(got), tc.lookup)
			}
		})
	}
}

func localWrites() []struct {
	route string
	write func(context.Context, *envoyops.Ops) error
} {
	return []struct {
		route string
		write func(context.Context, *envoyops.Ops) error
	}{
		{"/subscribe", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Follow(ctx, []string{"notifications.team.example"})
			return err
		}},
		{"/unsubscribe", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: []string{"notifications.team.example"}})
			return err
		}},
		{"/role", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.ClaimRole(ctx, "example-lead")
			return err
		}},
	}
}

// A write after an earlier read bound A sees B on its own connection and writes nothing.
func TestASessionChangeWritesNothingAsTheOtherSession(t *testing.T) {
	for _, tc := range localWrites() {
		t.Run(tc.route, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
			r.Socket.Script(http.MethodPost, tc.route, agentsockettest.Answer{Body: `{}`})
			ops := open(t, r)
			if _, err := ops.Topics(t.Context()); err != nil {
				t.Fatalf("Topics: %v", err)
			}
			if err := tc.write(t.Context(), ops); code(err) != "SESSION_CHANGED" {
				t.Fatalf("%s: %v; want SESSION_CHANGED", tc.route, err)
			}
			if got := r.SocketRequests(tc.route); len(got) != 0 {
				t.Errorf("%d writes to %s; want none", len(got), tc.route)
			}
		})
	}
}

func TestTheFirstValidSessionBindsAfterARefusedStart(t *testing.T) {
	for _, start := range agentsockettest.FirstBindingStarts() {
		t.Run(start.Body, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", start, envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
			r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":["notifications.team.example"],"already":[],"refused":[],"warnings":[]}`})
			ops := open(t, r)
			follow := func() error {
				_, err := ops.Follow(t.Context(), []string{"notifications.team.example"})
				return err
			}
			if err := follow(); err == nil || len(r.SocketRequests("/subscribe")) != 0 {
				t.Fatalf("the refused start: %v with %d writes; want a refusal and no write", err, len(r.SocketRequests("/subscribe")))
			}
			if err := follow(); err != nil || len(r.SocketRequests("/subscribe")) != 1 {
				t.Fatalf("the first valid session: %v with %d writes; want one write", err, len(r.SocketRequests("/subscribe")))
			}
			if err := follow(); code(err) != "SESSION_CHANGED" || len(r.SocketRequests("/subscribe")) != 1 {
				t.Fatalf("a later session: %v with %d writes; want SESSION_CHANGED and no more writes", err, len(r.SocketRequests("/subscribe")))
			}
		})
	}
	t.Run("two concurrent first writes", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
		r.Socket.Script(http.MethodPost, "/subscribe", agentsockettest.Answer{Body: `{"added":[],"already":[],"refused":[],"warnings":[]}`})
		ops := open(t, r)
		var wait sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wait.Go(func() { _, errs[i] = ops.Follow(t.Context(), []string{"notifications.team.example"}) })
		}
		wait.Wait()
		succeeded := 0
		for _, err := range errs {
			switch {
			case err == nil:
				succeeded++
			case code(err) != "SESSION_CHANGED":
				t.Errorf("a concurrent first write: %v; want success or SESSION_CHANGED", err)
			}
		}
		if writes := len(r.SocketRequests("/subscribe")); writes > 1 || writes != succeeded {
			t.Errorf("%d writes for %d successes; want at most one, each for a success", writes, succeeded)
		}
	})
}

func TestALostLocalWriteIsNotRepeated(t *testing.T) {
	for _, tc := range localWrites() {
		t.Run(tc.route, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""))
			r.Socket.Script(http.MethodPost, tc.route, agentsockettest.Answer{Drop: true}, agentsockettest.Answer{Body: `{}`})
			err := tc.write(t.Context(), open(t, r))
			if code(err) != "OUTCOME_UNKNOWN" || applied(err) != listenerclient.AppliedUnknown {
				t.Fatalf("%s: %v; want OUTCOME_UNKNOWN with applied unknown", tc.route, err)
			}
			if got := r.SocketRequests(tc.route); len(got) != 1 {
				t.Errorf("%d writes to %s; want exactly one", len(got), tc.route)
			}
		})
	}
}

func TestTurnOverSendsNothing(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "go-harness", agentsockettest.Answer{Status: http.StatusConflict, Body: `{"code":"turn_over","error":"turn ended"}`})
	scriptSends(r)
	_, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")})
	if code(err) != "turn_over" {
		t.Fatalf("Send: %v; want turn_over", err)
	}
	if got := len(r.Listener.Requests()) + len(r.Broker.Sessions()); got != 0 {
		t.Errorf("%d listener requests or trades; want none", got)
	}
}

func grantKey(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := json.Marshal(append([]string{"answer/v1"}, parts...))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:32]
}

func TestTheGoHarnessWritesOnlyToTheGrantsDestination(t *testing.T) {
	grant := `,"turn_mode":"message","reply_grant":{"recipient":"r-1","delivery":"d-1","route":"envoy.send","destination":"` + sessionB + `"}`
	want := grantKey(t, "r-1", "d-1", "envoy.send", sessionB)
	t.Run("another destination", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		scriptSends(r)
		_, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionC, Message: message("hello")})
		if code(err) != "refused" || len(r.Listener.Requests())+len(r.Broker.Sessions()) != 0 {
			t.Fatalf("Send to another destination: %v, %d requests; want refused with none", err, len(r.Listener.Requests()))
		}
	})
	t.Run("a publish", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		scriptSends(r)
		_, err := open(t, r).Publish(t.Context(), envoyops.PublishInput{Topic: "notifications.team.example", Message: message("hello")})
		if code(err) != "refused" || len(r.Listener.Requests()) != 0 {
			t.Fatalf("Publish: %v; want refused with no request", err)
		}
	})
	t.Run("another key", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		scriptSends(r)
		_, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: envoyops.Message{Text: "hello", IdempotencyKey: "other-key"}})
		if code(err) != "refused" || len(r.Listener.Requests()) != 0 {
			t.Fatalf("Send with another key: %v; want refused with no request", err)
		}
	})
	t.Run("the grant's destination", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		scriptSends(r)
		if _, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")}); err != nil {
			t.Fatalf("Send: %v", err)
		}
		sent := body(t, r.Requests("/v1/messages/send")[0].Body)
		if sent["idempotency_key"] != want || sent["target_session"] != sessionB {
			t.Errorf("send body %v; want the grant's key %s", sent, want)
		}
	})
	t.Run("a lost answer is sent again with the grant's key", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
		if _, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")}); err != nil {
			t.Fatalf("Send: %v", err)
		}
		expectKeyedAttempts(t, r, want)
	})
	t.Run("two lost answers leave the outcome unknown under the grant's key", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, grant))
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"error":"busy"}`})
		_, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")})
		var refusal *listenerclient.Error
		if !errors.As(err, &refusal) || refusal.Applied != listenerclient.AppliedUnknown || refusal.IdempotencyKey != want {
			t.Fatalf("Send: %v; want applied unknown with the grant's key", err)
		}
		expectKeyedAttempts(t, r, want)
	})
	t.Run("no turn mode", func(t *testing.T) {
		r := envoyopstest.New(t).WithSocket(t, "go-harness", envoyopstest.SocketSession(sessionA, ""))
		scriptSends(r)
		_, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")})
		if code(err) != "refused" || len(r.Listener.Requests()) != 0 {
			t.Fatalf("Send: %v; want refused with no request", err)
		}
	})
}

func expectKeyedAttempts(t *testing.T, r *envoyopstest.Rig, key string) {
	t.Helper()
	sends := r.Requests("/v1/messages/send")
	if len(sends) != 2 {
		t.Fatalf("%d sends; want two attempts", len(sends))
	}
	for i, request := range sends {
		if got := body(t, request.Body)["idempotency_key"]; got != key {
			t.Errorf("attempt %d key %v; want the grant's key %s", i+1, got, key)
		}
	}
}

func TestAWriteReturnsTheSessionItWasCheckedAgainst(t *testing.T) {
	for _, tc := range []struct {
		route  string
		answer string
		write  func(context.Context, *envoyops.Ops) (*agentsocket.Session, error)
	}{
		{"/subscribe", `{"added":["notifications.team.example"],"already":[],"refused":[],"warnings":[]}`, func(ctx context.Context, ops *envoyops.Ops) (*agentsocket.Session, error) {
			result, err := ops.Follow(ctx, []string{"notifications.team.example"})
			return result.Session, err
		}},
		{"/role", `{"role":"example-lead","warnings":[]}`, func(ctx context.Context, ops *envoyops.Ops) (*agentsocket.Session, error) {
			result, err := ops.ClaimRole(ctx, "example-lead")
			return result.Session, err
		}},
	} {
		for _, start := range agentsockettest.FirstBindingStarts() {
			t.Run(tc.route+"/"+start.Body, func(t *testing.T) {
				r := envoyopstest.New(t).WithSocket(t, "", start, envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
				r.Socket.Script(http.MethodPost, tc.route, agentsockettest.Answer{Body: tc.answer})
				ops := open(t, r)
				if _, err := tc.write(t.Context(), ops); err == nil {
					t.Fatal("the refused start: no error; want a refusal")
				}
				session, err := tc.write(t.Context(), ops)
				if err != nil || session == nil || session.Session != sessionA {
					t.Fatalf("the first valid session: %+v, %v; want session %s, which the write was checked against", session, err, sessionA)
				}
				if reads := len(r.SocketRequests("/session")); reads != 3 {
					t.Errorf("%d session reads; want three: the refused start, then the pin and the write's own read, so the returned session cost no read of its own", reads)
				}
				if self, err := ops.ViewSelf(t.Context()); err == nil && self.Session == sessionA {
					t.Errorf("ViewSelf after the write = %+v; the fixture's next read must show another session", self)
				}
			})
		}
	}
}

func TestTheSessionAndTheTrade(t *testing.T) {
	for _, tc := range []struct {
		name          string
		rig           func(*envoyopstest.Rig)
		trade, source string
	}{
		{"C3: a timer names no session", func(r *envoyopstest.Rig) {}, "", ""},
		{"C1: host variables that conflict give one session", func(r *envoyopstest.Rig) {
			r.UnderOhMyPi(sessionA)
			r.Env["DISPATCH_SESSION_ID"], r.Env["AGENT_SECRETS_SESSION"] = sessionB, sessionC
		}, sessionA, sessionA},
		{"D1: with no session the broker client names the trade", func(r *envoyopstest.Rig) {
			r.Env["OMP_SESSION_ID"], r.Env["AGENT_SECRETS_SESSION"] = sessionA, sessionC
		}, sessionC, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t)
			tc.rig(r)
			scriptSends(r)
			if _, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			sent := body(t, r.Requests("/v1/messages/send")[0].Body)
			if source, named := sent["source_session"]; tc.source == "" && named || tc.source != "" && source != tc.source || sent["source"] != "agent" {
				t.Errorf("send body %v; want source agent and source_session %q (none when empty)", sent, tc.source)
			}
			if got := r.Broker.Sessions(); !slices.Equal(got, []string{tc.trade}) {
				t.Errorf("trades named %q; want [%q]", got, tc.trade)
			}
		})
	}
}

func TestACredentialForAnotherOwnerSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		name, reply, want string
		requests          int
	}{
		{"an alias of another owner", listenerclienttest.TaskAlias(sessionB, "task"), "CREDENTIAL_SESSION_MISMATCH", 0},
		{"an alias of the owner", listenerclienttest.TaskAlias(sessionA, "task"), "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, `,"reply_address":"`+tc.reply+`"`))
			scriptSends(r)
			r.Listener.Credential("DPoP "+r.Broker.Token, sessionA)
			_, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionC, Message: message("hello")})
			if code(err) != tc.want || len(r.Listener.Requests()) != tc.requests {
				t.Fatalf("Send: %v with %d requests; want %q with %d", err, len(r.Listener.Requests()), tc.want, tc.requests)
			}
		})
	}
	t.Run("control: a bearer bound to another session reaches the listener", func(t *testing.T) {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Env["ENVOY_TOKEN"] = "control-token"
		scriptSends(r)
		r.Listener.Credential("Bearer control-token", sessionB)
		_, err := open(t, r).Send(t.Context(), envoyops.SendInput{Session: sessionC, Message: message("hello")})
		var refusal *listenerclient.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden || len(r.Requests("/v1/messages/send")) != 1 {
			t.Fatalf("Send: %v; want the listener's 403 after one request", err)
		}
		if got := r.Broker.Sessions(); len(got) != 0 {
			t.Errorf("a bearer call traded for %q", got)
		}
	})
}

func TestPublishKeep(t *testing.T) {
	for _, tc := range listenerclienttest.KeepCases() {
		t.Run(tc.Name, func(t *testing.T) {
			r := envoyopstest.New(t)
			scriptSends(r)
			if _, err := open(t, r).Publish(t.Context(), envoyops.PublishInput{Topic: "notifications.team.example", Message: message("hello"), Keep: tc.Keep}); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(r.Requests("/v1/messages/publish")[0].Body, &members); err != nil {
				t.Fatal(err)
			}
			if got := string(members["keep"]); got != tc.Member {
				t.Errorf("keep member %q; want %q", got, tc.Member)
			}
		})
	}
}

func TestBroadcastKeysEachRecipientAndSendsToTheRest(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionB + `"},{"session_id":"` + sessionC + `"}]`})
	r.Listener.Script(http.MethodPost, "/v1/messages/send",
		listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`},
		listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"error":"busy"}`})
	invocation := "0f8fad5b-d9cb-469f-a165-70867728950e"
	result, err := open(t, r).Broadcast(t.Context(), envoyops.BroadcastInput{InvocationID: invocation, Message: message("hello")})
	var incomplete *envoyops.BroadcastError
	if !errors.As(err, &incomplete) || len(incomplete.Result.Failed) != 1 {
		t.Fatalf("Broadcast: %v; want a *BroadcastError with the failed step", err)
	}
	keys := map[string]string{}
	for _, recipient := range []string{sessionB, sessionC} {
		keys[recipient] = uuid.NewSHA1(uuid.MustParse(invocation), []byte(recipient)).String()
	}
	if len(result.Sent) != 1 || result.Sent[0].Session != sessionB || result.Sent[0].Key != keys[sessionB] {
		t.Errorf("sent %+v; want %s with key %s", result.Sent, sessionB, keys[sessionB])
	}
	if len(result.Failed) != 1 || result.Failed[0].Session != sessionC || result.Failed[0].Applied() != listenerclient.AppliedUnknown {
		t.Errorf("failed %+v; want %s with applied unknown", result.Failed, sessionC)
	}
	list := r.Requests("/v1/sessions")[0].Query
	if list.Get("exclude_ids") != sessionA || list.Get("machine") != envoyopstest.Machine || list.Get("subagents") != "false" || list.Get("untitled") != "false" || list.Has("limit") || list.Has("page_token") {
		t.Errorf("list query %v; want the caller excluded, this machine, no subagents, no untitled, and no limit or page token", list)
	}
	for _, request := range r.Requests("/v1/messages/send") {
		sent := body(t, request.Body)
		if sent["idempotency_key"] != keys[sent["target_session"].(string)] || sent["source_session"] != sessionA {
			t.Errorf("send body %v; want the recipient's key and source_session %s", sent, sessionA)
		}
	}
}

func openWith(t *testing.T, r *envoyopstest.Rig, detect func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection) *envoyops.Ops {
	t.Helper()
	config := r.Config()
	config.Detect = detect
	ops, err := envoyops.New(config)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return ops
}

func scriptTheListener(r *envoyopstest.Rig) {
	scriptSends(r)
	interest := `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":["notifications.team.example"],"updated_at":1}`
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Header: http.Header{listenerwire.SessionsTotalHeader: {"1"}}, Body: `[{"session_id":"` + sessionB + `"}]`})
	r.Listener.Script(http.MethodGet, "/v1/roles/example-lead", listenerclienttest.Answer{Body: `{"role":"example-lead","holder":"` + sessionB + `","holder_state":"connected","machine_id":"m","claim_revision":1}`})
	r.Listener.Script(http.MethodPost, "/v1/interests/subscribe", listenerclienttest.Answer{Body: interest})
	r.Listener.Script(http.MethodPost, "/v1/interests/unsubscribe", listenerclienttest.Answer{Body: `{"removed":["notifications.team.example"]}`})
	r.Listener.Script(http.MethodGet, "/v1/interests/"+sessionA, listenerclienttest.Answer{Body: interest})
	r.Listener.Script(http.MethodPost, "/v1/roles/set", listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":[],"updated_at":1,"holder_epoch":3}`})
}

type operation struct {
	name string
	run  func(context.Context, *envoyops.Ops) error
}

func TestWithoutASocketTheLocalOperationsSendNothing(t *testing.T) {
	local := []operation{
		{"Follow", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Follow(ctx, []string{"notifications.team.example"})
			return err
		}},
		{"Unfollow", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: []string{"notifications.team.example"}})
			return err
		}},
		{"Unfollow all", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Unfollow(ctx, envoyops.UnfollowInput{All: true})
			return err
		}},
		{"Topics", func(ctx context.Context, ops *envoyops.Ops) error { _, err := ops.Topics(ctx); return err }},
		{"ClaimRole", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.ClaimRole(ctx, "example-lead")
			return err
		}},
		{"Inbox", func(ctx context.Context, ops *envoyops.Ops) error { _, err := ops.Inbox(ctx, 10); return err }},
	}
	for _, tc := range []struct {
		name   string
		rig    func(*envoyopstest.Rig)
		detect func(agentsession.Lookup, agentsession.Ancestry) agentsession.Detection
	}{
		{"a timer", func(*envoyopstest.Rig) {}, nil},
		{"a person's terminal", func(r *envoyopstest.Rig) { r.Processes = agentsessiontest.Terminal }, nil},
		{"a detected session", func(r *envoyopstest.Rig) { r.UnderOhMyPi(sessionA) }, nil},
		{"an agent session of unknown identity", func(r *envoyopstest.Rig) { r.Processes = agentsessiontest.UnderOhMyPi }, seam.UnknownIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t)
			tc.rig(r)
			scriptTheListener(r)
			ops := openWith(t, r, tc.detect)
			for _, call := range local {
				err := call.run(t.Context(), ops)
				var refusal *envoyops.Error
				if !errors.As(err, &refusal) || refusal.Code != envoyops.CodeNoSocket || refusal.Applied != listenerclient.AppliedNo || !strings.Contains(refusal.Detail, agentsession.SocketVar) {
					t.Errorf("%s: %v; want NO_SOCKET with applied no, naming %s", call.name, err, agentsession.SocketVar)
				}
			}
			if got := len(r.Listener.Requests()) + len(r.Broker.Sessions()); got != 0 {
				t.Errorf("%d listener requests or trades; want none", got)
			}
		})
	}
}

func TestWithoutASessionViewSelfRefuses(t *testing.T) {
	r := envoyopstest.New(t)
	if _, err := open(t, r).ViewSelf(t.Context()); code(err) != envoyops.CodeNoSession {
		t.Errorf("ViewSelf: %v; want NO_SESSION", err)
	}
	if got := len(r.Listener.Requests()) + len(r.Broker.Sessions()); got != 0 {
		t.Errorf("%d requests or trades; want none", got)
	}
}

func TestAnUnknownIdentitySendsNothingAsSessionless(t *testing.T) {
	identityDependent := []operation{
		{"Send", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Send(ctx, envoyops.SendInput{Session: sessionB, Message: message("hello")})
			return err
		}},
		{"Publish", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Publish(ctx, envoyops.PublishInput{Topic: "notifications.team.example", Message: message("hello")})
			return err
		}},
		{"Broadcast", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.Broadcast(ctx, envoyops.BroadcastInput{Message: message("hello")})
			return err
		}},
		{"PreviewBroadcast", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.PreviewBroadcast(ctx, envoyops.BroadcastInput{})
			return err
		}},
		{"ViewSelf", func(ctx context.Context, ops *envoyops.Ops) error { _, err := ops.ViewSelf(ctx); return err }},
	}
	reads := []operation{
		{"ListSessions", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.ListSessions(ctx, envoyops.SessionFilter{}, 10)
			return err
		}},
		{"ListAllSessions", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.ListAllSessions(ctx, envoyops.SessionFilter{})
			return err
		}},
		{"ViewSession", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.ViewSession(ctx, sessionB)
			return err
		}},
		{"ViewRole", func(ctx context.Context, ops *envoyops.Ops) error {
			_, err := ops.ViewRole(ctx, "example-lead")
			return err
		}},
	}
	refused := func(t *testing.T, name string, err error) {
		t.Helper()
		var refusal *envoyops.Error
		if !errors.As(err, &refusal) || refusal.Code != envoyops.CodeUnknownIdentity || refusal.Applied != listenerclient.AppliedNo || !strings.Contains(refusal.Detail, agentsession.SocketVar) {
			t.Errorf("%s: %v; want UNKNOWN_IDENTITY with applied no, naming %s", name, err, agentsession.SocketVar)
		}
	}
	rig := func(t *testing.T) *envoyopstest.Rig {
		r := envoyopstest.New(t)
		r.Processes = agentsessiontest.UnderOhMyPi
		r.Env["AGENT_SECRETS_SESSION"] = sessionC
		scriptTheListener(r)
		return r
	}
	t.Run("with a broker route", func(t *testing.T) {
		r := rig(t)
		ops := openWith(t, r, seam.UnknownIdentity)
		for _, call := range append(identityDependent, reads...) {
			refused(t, call.name, call.run(t.Context(), ops))
		}
		_, _, err := ops.CompletionRequest(t.Context())
		refused(t, "CompletionRequest", err)
		if got := len(r.Listener.Requests()) + len(r.Broker.Sessions()); got != 0 {
			t.Errorf("%d listener requests or trades (%q); want none", got, r.Broker.Sessions())
		}
	})
	t.Run("with a bearer", func(t *testing.T) {
		r := rig(t)
		r.Env["ENVOY_TOKEN"] = "reader-token"
		ops := openWith(t, r, seam.UnknownIdentity)
		for _, call := range identityDependent {
			refused(t, call.name, call.run(t.Context(), ops))
		}
		for _, call := range reads {
			if err := call.run(t.Context(), ops); err != nil {
				t.Errorf("%s with a bearer: %v; want the listener's answer", call.name, err)
			}
		}
		if got := len(r.Listener.Requests()); got != len(reads) || len(r.Requests("/v1/messages/send"))+len(r.Requests("/v1/messages/publish")) != 0 {
			t.Errorf("%d listener requests; want one for each of the %d reads and no message", got, len(reads))
		}
		if got := r.Broker.Sessions(); len(got) != 0 {
			t.Errorf("a bearer call traded for %q", got)
		}
	})
	t.Run("control: the same caller with its session", func(t *testing.T) {
		r := rig(t).UnderOhMyPi(sessionA)
		if _, err := openWith(t, r, nil).Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")}); err != nil {
			t.Fatalf("Send: %v", err)
		}
		if sent := body(t, r.Requests("/v1/messages/send")[0].Body); sent["source_session"] != sessionA {
			t.Errorf("send body %v; want source_session %s", sent, sessionA)
		}
	})
}

func TestARoleWithNoLiveHolder(t *testing.T) {
	r := envoyopstest.New(t)
	r.Listener.Script(http.MethodGet, "/v1/roles/example-lead", listenerclienttest.Answer{Status: http.StatusNotFound, Body: `{"error":"role has no live holder","reason":"vacant","claim_revision":0}`})
	lookup, err := open(t, r).ViewRole(t.Context(), "example-lead")
	if code(err) != envoyops.CodeRoleNotHeld || lookup.NoHolder == nil {
		t.Fatalf("ViewRole = %+v, %v; want ROLE_NOT_HELD with the refusal", lookup, err)
	}
	var refusal *envoyops.Error
	if errors.As(err, &refusal); !strings.Contains(refusal.Detail, "no live holder") {
		t.Errorf("detail %q does not say the role has no live holder", refusal.Detail)
	}
}

func TestASlowBearerCommandHoldsNoCallerBackAndOutlivesACancelledOne(t *testing.T) {
	r := envoyopstest.New(t)
	path := filepath.Join(t.TempDir(), "envoy.json")
	settings := mustJSON(t, map[string]any{"envoy": map[string]any{"enabled": true, "url": r.Listener.URL(), "token": "!sleep 2; printf slow-token"}})
	if err := os.WriteFile(path, []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Env["ENVOY_CONFIG_FILE"] = path
	r.Listener.Script(http.MethodGet, "/v1/roles/example-lead", listenerclienttest.Answer{Status: http.StatusNotFound, Body: `{"error":"role has no live holder","reason":"vacant","claim_revision":0}`})
	ops := open(t, r)

	first, cancel := context.WithCancel(t.Context())
	timer := time.AfterFunc(300*time.Millisecond, cancel)
	defer timer.Stop()
	started := time.Now()
	if _, err := ops.ViewRole(first, "example-lead"); !errors.Is(err, context.Canceled) || time.Since(started) > time.Second {
		t.Fatalf("the cancelled call = %v after %s; want its own cancellation when it was cancelled", err, time.Since(started))
	}

	waiting := make(chan error, 1)
	go func() { _, err := ops.ViewRole(t.Context(), "example-lead"); waiting <- err }()
	time.Sleep(100 * time.Millisecond)
	short, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	started = time.Now()
	if _, err := ops.ViewRole(short, "example-lead"); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > time.Second {
		t.Fatalf("a call beside one that waits for the bearer = %v after %s; want its own deadline", err, time.Since(started))
	}
	if err := <-waiting; code(err) != envoyops.CodeRoleNotHeld {
		t.Fatalf("the call that waited for the bearer = %v; want the listener's answer", err)
	}
	if _, err := ops.ViewRole(t.Context(), "example-lead"); code(err) != envoyops.CodeRoleNotHeld {
		t.Fatalf("a later call = %v; want the listener's answer", err)
	}
	requests := r.Requests("/v1/roles/example-lead")
	if len(requests) != 2 {
		t.Fatalf("the listener got %d requests; want 2, from the waiting call and the later one", len(requests))
	}
	for _, request := range requests {
		if request.Header.Get("Authorization") != "Bearer slow-token" {
			t.Fatalf("a request carried another bearer than the command's (present %t)", request.Header.Get("Authorization") != "")
		}
	}
}

func TestTheGoHarnessWithoutASocket(t *testing.T) {
	r := envoyopstest.New(t)
	r.Env["ENVOY_AGENT_SOCKET_KIND"] = "go-harness"
	if _, err := envoyops.New(r.Config()); code(err) != envoyops.CodeGoHarnessWithoutSocket {
		t.Fatalf("New: %v; want GO_HARNESS_WITHOUT_SOCKET", err)
	}
}

func TestAKeptOrTakenWriteReturnsTheListenersAnswer(t *testing.T) {
	taken := `{"event_id":"e-held","source":"","payload_summary":"","duplicate":true,"recipient":"` + sessionB + `","state":"connected"}`
	for _, tc := range []struct {
		name, route, code, answer string
		status                    int
	}{
		{"send kept", "/v1/messages/send", "KEPT", `{"event_id":"e-1","source":"agent","source_event_id":"","topic":"","dedupe_key":"","issued_at":1,"payload_summary":"","trace_id":"","recipient":"` + sessionB + `","kept":true,"kept_until":99}`, http.StatusAccepted},
		{"send key taken", "/v1/messages/send", "KEY_TAKEN", taken, http.StatusOK},
		{"publish kept", "/v1/messages/publish", "KEPT", `{"event_id":"e-1","source":"agent","source_event_id":"","topic":"notifications.role.example","dedupe_key":"","issued_at":1,"payload_summary":"","trace_id":"","kept":true,"kept_reason":"unclaimed","kept_until":99}`, http.StatusAccepted},
		{"publish key taken", "/v1/messages/publish", "KEY_TAKEN", taken, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t)
			r.Listener.Script(http.MethodPost, tc.route, listenerclienttest.Answer{Status: tc.status, Body: tc.answer})
			ops := open(t, r)
			var raw []byte
			var status int
			var value string
			var err error
			if tc.route == "/v1/messages/send" {
				var result listenerclient.Result[listenerwire.SendResponse]
				result, err = ops.Send(t.Context(), envoyops.SendInput{Session: sessionB, Message: message("hello")})
				raw, status, value = result.Raw, result.Status, result.Value.EventID
			} else {
				var result listenerclient.Result[listenerwire.PublishResponse]
				result, err = ops.Publish(t.Context(), envoyops.PublishInput{Topic: "notifications.team.example", Message: message("hello")})
				raw, status, value = result.Raw, result.Status, result.Value.EventID
			}
			if code(err) != tc.code {
				t.Fatalf("%s: %v; want %s", tc.route, err, tc.code)
			}
			if string(raw) != tc.answer || status != tc.status {
				t.Errorf("result raw %q status %d; want the listener's %q and %d", raw, status, tc.answer, tc.status)
			}
			if tc.code == "KEPT" && value != "e-1" {
				t.Errorf("a kept result's value has event_id %q; want e-1", value)
			}
		})
	}
}

func TestABroadcastEncodesItsStepsAndItsProblem(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionB + `"},{"session_id":"` + sessionC + `"}]`})
	sent := `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`
	r.Listener.Script(http.MethodPost, "/v1/messages/send",
		listenerclienttest.Answer{Body: sent},
		listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"error":"busy"}`})
	invocation := "0f8fad5b-d9cb-469f-a165-70867728950e"
	result, err := open(t, r).Broadcast(t.Context(), envoyops.BroadcastInput{InvocationID: invocation, Message: message("hello")})
	if err == nil {
		t.Fatal("Broadcast with a failed step returned no error")
	}
	keyB := uuid.NewSHA1(uuid.MustParse(invocation), []byte(sessionB)).String()
	keyC := uuid.NewSHA1(uuid.MustParse(invocation), []byte(sessionC)).String()
	failed := `{"type":"urn:legion:cli:problem:SERVER_REFUSED","title":"Command failed","detail":"Busy.","status":503,"code":"SERVER_REFUSED","applied":"unknown","retryable":true,"idempotency_key":"` + keyC + `",` +
		`"hint":"The message may have landed. Send it again with the same idempotency key, the same message and the same target, while the listener still holds the key: envoy session send ` + sessionC + ` --idempotency-key ` + keyC + `. The listener does not deliver one key twice."}`
	want := `{"invocation_id":"` + invocation + `","total":2,"sent":[{"session_id":"` + sessionB + `","key":"` + keyB + `","answer":` + sent + `}],` +
		`"stored":[],"failed":[{"session_id":"` + sessionC + `","key":"` + keyC + `","applied":"unknown","problem":` + failed + `}]}`
	got, err2 := json.Marshal(result)
	if err2 != nil || string(got) != want {
		t.Errorf("json.Marshal(result) =\n%s\nwant\n%s", got, want)
	}
	steps, err3 := json.Marshal(envoyops.Problem(err))
	wantSteps := `{"type":"","title":"","detail":"The broadcast sent to 1 of 2 sessions: ` + sessionB + `: sent; ` + sessionC + `: unknown (SERVER_REFUSED).","code":"BROADCAST_INCOMPLETE","applied":"unknown","invocation_id":"` + invocation + `",` +
		`"hint":"A message may have landed. Send the same message again to each recipient whose step is unknown, with that step's key (envoy session send ` + sessionC + ` --idempotency-key ` + keyC + `): the listener does not deliver one key twice.",` +
		`"steps":[{"step":"` + sessionB + `","applied":"yes","key":"` + keyB + `"},{"step":"` + sessionC + `","applied":"unknown","key":"` + keyC + `"}]}`
	if err3 != nil || string(steps) != wantSteps {
		t.Errorf("Problem(err) =\n%s\nwant\n%s", steps, wantSteps)
	}
	empty, _ := json.Marshal(envoyops.BroadcastResult{InvocationID: invocation})
	if want := `{"invocation_id":"` + invocation + `","total":0,"sent":[],"stored":[],"failed":[]}`; string(empty) != want {
		t.Errorf("an empty result = %s, want %s", empty, want)
	}
}

func TestEachUnknownBroadcastStepIsRecoveredBySendingItsKey(t *testing.T) {
	const sessionD = "1c9d8f7e-6b5a-4f3e-9d2c-1b0a9f8e7d6c"
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionB + `"},{"session_id":"` + sessionC + `"},{"session_id":"` + sessionD + `"}]`})
	r.Listener.Script(http.MethodPost, "/v1/messages/send",
		listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`},
		listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"error":"busy"}`})
	invocation := "0f8fad5b-d9cb-469f-a165-70867728950e"
	ops := open(t, r)
	_, err := ops.Broadcast(t.Context(), envoyops.BroadcastInput{InvocationID: invocation, Message: message("hello")})
	keyC := uuid.NewSHA1(uuid.MustParse(invocation), []byte(sessionC)).String()
	keyD := uuid.NewSHA1(uuid.MustParse(invocation), []byte(sessionD)).String()
	p := envoyops.Problem(err)
	wantHint := "A message may have landed. Send the same message again to each recipient whose step is unknown, with that step's key (" +
		"envoy session send " + sessionC + " --idempotency-key " + keyC + "; envoy session send " + sessionD + " --idempotency-key " + keyD +
		"): the listener does not deliver one key twice."
	if p.Applied != "unknown" || p.Hint != wantHint {
		t.Fatalf("Problem(err) applied %q, hint %q; want unknown and %q", p.Applied, p.Hint, wantHint)
	}
	var lastToC []byte
	for _, request := range r.Requests("/v1/messages/send") {
		if body(t, request.Body)["target_session"] == sessionC {
			lastToC = request.Body
		}
	}
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-2","recipient":"` + sessionC + `","state":"connected"}`})
	before := len(r.Requests("/v1/messages/send"))
	if _, err := ops.Send(t.Context(), envoyops.SendInput{Session: sessionC, Message: envoyops.Message{Text: "hello", IdempotencyKey: keyC}}); err != nil {
		t.Fatalf("the recovering Send: %v", err)
	}
	sends := r.Requests("/v1/messages/send")
	if len(sends) != before+1 {
		t.Fatalf("the recovering Send made %d requests; want one", len(sends)-before)
	}
	recovered, broadcast := body(t, sends[before].Body), body(t, lastToC)
	if a, b := mustJSON(t, recovered), mustJSON(t, broadcast); a != b {
		t.Errorf("the recovering send's body %s differs from the broadcast's write to %s %s; the listener keeps one key only for the same inputs", a, sessionC, b)
	}
}

func TestAnAnswerLostBroadcastStepIsRecoveredBySendingItsKey(t *testing.T) {
	const sessionD = "1c9d8f7e-6b5a-4f3e-9d2c-1b0a9f8e7d6c"
	invocation := "0f8fad5b-d9cb-469f-a165-70867728950e"
	keyC := uuid.NewSHA1(uuid.MustParse(invocation), []byte(sessionC)).String()
	keyD := uuid.NewSHA1(uuid.MustParse(invocation), []byte(sessionD)).String()
	rerunC := "envoy session send " + sessionC + " --idempotency-key " + keyC
	rerunD := "envoy session send " + sessionD + " --idempotency-key " + keyD
	sent := func(session string) listenerclienttest.Answer {
		return listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + session + `","state":"connected"}`}
	}
	noReceipt := listenerclienttest.Answer{Status: http.StatusOK, Body: `{}`}
	busy := listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"error":"busy"}`}
	for _, tc := range []struct {
		name, applied, whose, reruns string
		answers                      []listenerclienttest.Answer
	}{
		{"alone", "", "answer_lost", rerunC, []listenerclienttest.Answer{sent(sessionB), noReceipt, sent(sessionD)}},
		{"beside an unknown step", "unknown", "unknown or answer_lost", rerunC + "; " + rerunD, []listenerclienttest.Answer{sent(sessionB), noReceipt, busy}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionB + `"},{"session_id":"` + sessionC + `"},{"session_id":"` + sessionD + `"}]`})
			r.Listener.Script(http.MethodPost, "/v1/messages/send", tc.answers...)
			ops := open(t, r)
			_, err := ops.Broadcast(t.Context(), envoyops.BroadcastInput{InvocationID: invocation, Message: message("hello")})
			p := envoyops.Problem(err)
			wantHint := "A message may have landed. Send the same message again to each recipient whose step is " + tc.whose +
				", with that step's key (" + tc.reruns + "): the listener does not deliver one key twice."
			if string(p.Applied) != tc.applied || p.Hint != wantHint {
				t.Fatalf("Problem(err) applied %q, hint %q; want %q and %q", p.Applied, p.Hint, tc.applied, wantHint)
			}
			lost := false
			for _, step := range p.Steps {
				lost = lost || step.Step == sessionC && step.Applied == "answer_lost" && step.Key == keyC
			}
			if !lost {
				t.Fatalf("steps %+v; want %s answer_lost with key %s", p.Steps, sessionC, keyC)
			}
			var toC [][]byte
			for _, request := range r.Requests("/v1/messages/send") {
				if body(t, request.Body)["target_session"] == sessionC {
					toC = append(toC, request.Body)
				}
			}
			if len(toC) != 1 {
				t.Fatalf("%d broadcast writes to %s; want one, as a 2xx answer is not sent again", len(toC), sessionC)
			}
			r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-2","duplicate":true,"source":"agent","source_session":"` + sessionA + `","recipient":"` + sessionC + `","state":"connected"}`})
			before := len(r.Requests("/v1/messages/send"))
			receipt, err := ops.Send(t.Context(), envoyops.SendInput{Session: sessionC, Message: envoyops.Message{Text: "hello", IdempotencyKey: keyC}})
			if err != nil || receipt.Value.EventID != "e-2" || !receipt.Value.Duplicate {
				t.Fatalf("the recovering Send: %+v, %v; want the landed message's receipt, e-2, as a duplicate", receipt.Value, err)
			}
			sends := r.Requests("/v1/messages/send")
			if len(sends) != before+1 {
				t.Fatalf("the recovering Send made %d requests; want one", len(sends)-before)
			}
			if a, b := mustJSON(t, body(t, sends[before].Body)), mustJSON(t, body(t, toC[0])); a != b {
				t.Errorf("the recovering send's body %s differs from the broadcast's write to %s %s; the listener keeps one key only for the same inputs", a, sessionC, b)
			}
		})
	}
}

func TestABroadcastUnderAReplyGrantSendsTheGrantsKeyToItsDestination(t *testing.T) {
	g := agentsockettest.NewGrantCase(t)
	r := envoyopstest.New(t).WithServer(g.Server, "go-harness")
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + g.Destination + `"},{"session_id":"` + sessionC + `"}]`})
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + g.Destination + `","state":"connected"}`})
	ops := open(t, r)
	in := envoyops.BroadcastInput{InvocationID: "0f8fad5b-d9cb-469f-a165-70867728950e", Message: message("hello")}
	if _, err := ops.Broadcast(t.Context(), in); code(err) != "turn_over" || len(r.Listener.Requests()) != 0 {
		t.Fatalf("the first Broadcast: %v, %d listener requests; want turn_over and none", err, len(r.Listener.Requests()))
	}
	result, err := ops.Broadcast(t.Context(), in)
	sends := r.Requests("/v1/messages/send")
	if len(sends) != 1 {
		t.Fatalf("Broadcast: %v, %d sends, steps %+v; want one send, to the grant's destination", err, len(sends), result)
	}
	if sent := body(t, sends[0].Body); sent["target_session"] != g.Destination || sent["idempotency_key"] != g.Key {
		t.Errorf("send body %v; want the grant's destination %s with the grant's key %s", sent, g.Destination, g.Key)
	}
	if len(result.Sent) != 1 || result.Sent[0].Session != g.Destination || result.Sent[0].Key != g.Key {
		t.Errorf("sent steps %+v; want one to %s under the grant's key %s, the key a rerun must name", result.Sent, g.Destination, g.Key)
	}
	if len(result.Failed) != 1 || result.Failed[0].Session != sessionC || code(result.Failed[0].Err) != "refused" || result.Failed[0].Applied() != listenerclient.AppliedNo {
		t.Errorf("failed steps %+v; want %s refused before any request", result.Failed, sessionC)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestProblemMapsEachErrorOfTheOperations(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"own", &envoyops.Error{Code: envoyops.CodeNoSession, Detail: "this process names no Envoy session", Applied: "no"},
			`{"type":"","title":"","detail":"This process names no Envoy session.","code":"NO_SESSION","applied":"no"}`},
		{"listener refusal", &listenerclient.Error{Code: "FORBIDDEN", Detail: "the credential does not prove the source session", Status: 403, Applied: "no", Expected: []string{"source_session"}, RequestID: "r-1"},
			`{"type":"","title":"","detail":"The credential does not prove the source session.","status":403,"code":"FORBIDDEN","applied":"no","request_id":"r-1","hint":"The listener expects: source_session."}`},
		{"socket lost write", &agentsocket.Error{Code: "OUTCOME_UNKNOWN", Detail: "the socket connection closed after the request", Applied: "unknown"},
			`{"type":"","title":"","detail":"The socket connection closed after the request.","code":"OUTCOME_UNKNOWN","applied":"unknown","retryable":false,"hint":"The agent socket may have applied the change, and it is not sent again. Read the session's state before you repeat it."}`},
		{"socket refused the session", &agentsocket.Error{Code: "refused", Detail: "Envoy refuses the address subagent~QQ~task", Status: 403, Applied: "no"},
			`{"type":"","title":"","detail":"Envoy refuses the address subagent~QQ~task","status":403,"code":"refused","applied":"no","retryable":false}`},
		{"socket not connected", &agentsocket.Error{Code: "not_connected", Detail: "Envoy does not answer", Status: 503, Applied: "no", Retryable: true},
			`{"type":"","title":"","detail":"Envoy does not answer","status":503,"code":"not_connected","applied":"no","retryable":true}`},
		{"socket invalid", &agentsocket.Error{Code: "invalid", Detail: "notifications.role.example-lead is a role's topic: its mail goes to who has the role, so take the role", Status: 400, Applied: "no"},
			`{"type":"","title":"","detail":"notifications.role.example-lead is a role's topic: its mail goes to who has the role, so take the role","status":400,"code":"invalid","applied":"no","retryable":false}`},
		{"unknown identity", &envoyops.Error{Code: envoyops.CodeUnknownIdentity, Detail: "nothing was sent", Applied: "no"},
			`{"type":"","title":"","detail":"Nothing was sent.","code":"UNKNOWN_IDENTITY","applied":"no"}`},
		{"a detail that starts with an identifier", &envoyops.Error{Code: envoyops.CodeSettings, Detail: "envoy_whoami named no session", Applied: "no"},
			`{"type":"","title":"","detail":"envoy_whoami named no session.","code":"SETTINGS_INVALID","applied":"no"}`},
		{"a listener detail that starts with a topic", &listenerclient.Error{Code: "SERVER_REFUSED", Detail: "notifications.agent.x takes direct messages only", Status: 400, Applied: "no"},
			`{"type":"","title":"","detail":"notifications.agent.x takes direct messages only.","status":400,"code":"SERVER_REFUSED","applied":"no"}`},
		{"a first word with a trailing colon", &envoyops.Error{Code: envoyops.CodeSettings, Detail: "envoy.json: the token is empty", Applied: "no"},
			`{"type":"","title":"","detail":"envoy.json: the token is empty.","code":"SETTINGS_INVALID","applied":"no"}`},
		{"slack may have posted", &slackpost.Error{Code: slackpost.PosterTimeout, Outcome: slackpost.MayHavePosted, Detail: "slack_post's poster exited 1 without an answer: the post may have landed, and posting again may post it twice"},
			`{"type":"","title":"","detail":"slack_post's poster exited 1 without an answer: the post may have landed, and posting again may post it twice","code":"POSTER_TIMEOUT","applied":"unknown","hint":"The post may have landed, and posting again may post it twice. Look in the channel before you post again."}`},
		{"slack refused", &slackpost.Error{Code: slackpost.SlackRefused, Outcome: slackpost.NotPosted, Detail: "the secrets broker has not granted ACME_SLACK_BOT_TOKEN: nothing was posted", SlackError: "channel_not_found"},
			`{"type":"","title":"","detail":"the secrets broker has not granted ACME_SLACK_BOT_TOKEN: nothing was posted","code":"SLACK_REFUSED","applied":"no","problems":["Slack answered channel_not_found."]}`},
		{"other", errors.New("boom"), `{"type":"","title":"","detail":"Boom.","code":"FAILED"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(envoyops.Problem(tc.err))
			if err != nil || string(got) != tc.want {
				t.Errorf("Problem =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

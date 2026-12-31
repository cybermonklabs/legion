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
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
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
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"recipient":"` + sessionB + `","state":"connected"}`})
	r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Body: `{"recipients":1}`})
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

func TestASessionChangeReturnsNothingOfTheOtherSession(t *testing.T) {
	r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
	r.Socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Body: `{"messages":[{"id":"m-1","from":"agent:` + sessionB + `","text":"for B"}]}`})
	ops := open(t, r)
	answer, err := ops.Inbox(t.Context(), 10)
	if code(err) != "SESSION_CHANGED" || len(answer.Messages) != 0 {
		t.Fatalf("Inbox = %+v, %v; want SESSION_CHANGED and no message", answer, err)
	}
	if got := r.SocketRequests("/inbox"); len(got) != 0 {
		t.Errorf("%d inbox reads; want none", len(got))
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

func TestASessionChangeWritesNothingAsTheOtherSession(t *testing.T) {
	for _, tc := range localWrites() {
		t.Run(tc.route, func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", envoyopstest.SocketSession(sessionA, ""), envoyopstest.SocketSession(sessionB, ""))
			r.Socket.Script(http.MethodPost, tc.route, agentsockettest.Answer{Body: `{}`})
			if err := tc.write(t.Context(), open(t, r)); code(err) != "SESSION_CHANGED" {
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
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Body: `{"recipient":"` + sessionB + `","state":"connected"}`})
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
					t.Errorf("%d session reads; want three, so the returned session cost no read after the write", reads)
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
		listenerclienttest.Answer{Body: `{"recipient":"` + sessionB + `","state":"connected"}`},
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

func TestWithoutASessionTheSessionOperationsRefuse(t *testing.T) {
	r := envoyopstest.New(t)
	ops := open(t, r)
	ctx := t.Context()
	for name, call := range map[string]func() error{
		"Follow":   func() error { _, err := ops.Follow(ctx, []string{"notifications.team.example"}); return err },
		"Unfollow": func() error { _, err := ops.Unfollow(ctx, envoyops.UnfollowInput{All: true}); return err },
		"Topics":   func() error { _, err := ops.Topics(ctx); return err },
		"Claim":    func() error { _, err := ops.ClaimRole(ctx, "example-lead"); return err },
		"Self":     func() error { _, err := ops.ViewSelf(ctx); return err },
	} {
		if err := call(); code(err) != envoyops.CodeNoSession {
			t.Errorf("%s: %v; want NO_SESSION", name, err)
		}
	}
	if _, err := ops.Inbox(ctx, 10); code(err) != envoyops.CodeNoSocket {
		t.Errorf("Inbox: %v; want NO_SOCKET", err)
	}
	if got := len(r.Listener.Requests()) + len(r.Broker.Sessions()); got != 0 {
		t.Errorf("%d requests or trades; want none", got)
	}
}

func TestWithoutASocketTheSessionOperationsUseTheListener(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodPost, "/v1/interests/subscribe", listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":["notifications.team.example","notifications.team.other"],"updated_at":1}`})
	r.Listener.Script(http.MethodPost, "/v1/interests/unsubscribe", listenerclienttest.Answer{Body: `{"removed":["notifications.team.other"]}`})
	r.Listener.Script(http.MethodGet, "/v1/interests/"+sessionA, listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":["notifications.team.example"],"updated_at":1}`})
	r.Listener.Script(http.MethodPost, "/v1/roles/set", listenerclienttest.Answer{Body: `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/w","topics":[],"updated_at":1,"holder_epoch":3}`})
	ops := open(t, r)
	ctx := t.Context()
	follow, err := ops.Follow(ctx, []string{"notifications.team.example"})
	if err != nil || !slices.Equal(follow.Answer.Added, []string{"notifications.team.example"}) || follow.Listener == nil || follow.Session != nil {
		t.Errorf("Follow = %+v, %v; want the topic added from the listener's answer and no socket session", follow, err)
	}
	unfollow, err := ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: []string{"notifications.team.other"}})
	if err != nil || !slices.Equal(unfollow.Answer.Removed, []string{"notifications.team.other"}) {
		t.Errorf("Unfollow = %+v, %v", unfollow, err)
	}
	topics, err := ops.Topics(ctx)
	if err != nil || len(topics.Topics) != 1 || topics.Topics[0] != (agentsocket.Topic{Topic: "notifications.team.example", Source: "registry"}) {
		t.Errorf("Topics = %+v, %v", topics, err)
	}
	claim, err := ops.ClaimRole(ctx, "example-lead")
	if err != nil || claim.Answer.Role != "example-lead" || claim.Listener == nil || claim.Listener.Value.HolderEpoch != 3 || claim.Session != nil {
		t.Errorf("ClaimRole = %+v, %v; want the listener's answer and no socket session", claim, err)
	}
	for path, want := range map[string]map[string]any{
		"/v1/interests/subscribe":   {"session_id": sessionA, "topics": []any{"notifications.team.example"}},
		"/v1/interests/unsubscribe": {"session_id": sessionA, "topics": []any{"notifications.team.other"}},
		"/v1/roles/set":             {"session_id": sessionA, "role": "example-lead"},
	} {
		requests := r.Requests(path)
		if len(requests) != 1 {
			t.Errorf("%s: %d requests; want one", path, len(requests))
			continue
		}
		got := body(t, requests[0].Body)
		for key, value := range want {
			if a, _ := json.Marshal(got[key]); string(a) != mustJSON(t, value) {
				t.Errorf("%s body %v; want %s = %v", path, got, key, value)
			}
		}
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
	taken := `{"event_id":"e-held","duplicate":true,"recipient":"` + sessionB + `","state":"connected"}`
	for _, tc := range []struct {
		name, route, code, answer string
		status                    int
	}{
		{"send kept", "/v1/messages/send", "KEPT", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"kept","kept_until":99}`, http.StatusAccepted},
		{"send key taken", "/v1/messages/send", "KEY_TAKEN", taken, http.StatusOK},
		{"publish kept", "/v1/messages/publish", "KEPT", `{"event_id":"e-1","holder":"` + sessionB + `","recipients":0}`, http.StatusAccepted},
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
	failed := `{"type":"","title":"","detail":"Busy.","status":503,"code":"SERVER_REFUSED","applied":"unknown","retryable":true,"idempotency_key":"` + keyC + `",` +
		`"hint":"The message may have landed. Send it again with the same idempotency key and inputs: the listener does not deliver one key twice."}`
	want := `{"invocation_id":"` + invocation + `","total":2,"sent":[{"session_id":"` + sessionB + `","key":"` + keyB + `","answer":` + sent + `}],` +
		`"failed":[{"session_id":"` + sessionC + `","key":"` + keyC + `","applied":"unknown","problem":` + failed + `}]}`
	got, err2 := json.Marshal(result)
	if err2 != nil || string(got) != want {
		t.Errorf("json.Marshal(result) =\n%s\nwant\n%s", got, want)
	}
	steps, err3 := json.Marshal(envoyops.Problem(err))
	wantSteps := `{"type":"","title":"","detail":"The broadcast sent to 1 of 2 sessions; these failed: ` + sessionC + `: SERVER_REFUSED.","code":"BROADCAST_INCOMPLETE","applied":"unknown","invocation_id":"` + invocation + `",` +
		`"hint":"A message may have landed. Send the broadcast again with the same invocation id and inputs: each recipient keeps its key, so none gets a message twice.",` +
		`"steps":[{"step":"` + sessionB + `","applied":"yes","key":"` + keyB + `"},{"step":"` + sessionC + `","applied":"unknown","key":"` + keyC + `"}]}`
	if err3 != nil || string(steps) != wantSteps {
		t.Errorf("Problem(err) =\n%s\nwant\n%s", steps, wantSteps)
	}
	empty, _ := json.Marshal(envoyops.BroadcastResult{InvocationID: invocation})
	if want := `{"invocation_id":"` + invocation + `","total":0,"sent":[],"failed":[]}`; string(empty) != want {
		t.Errorf("an empty result = %s, want %s", empty, want)
	}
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
			`{"type":"","title":"","detail":"The socket connection closed after the request.","code":"OUTCOME_UNKNOWN","applied":"unknown","hint":"The agent socket may have applied the change, and it is not sent again. Read the session's state before you repeat it."}`},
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

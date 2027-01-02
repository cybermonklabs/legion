//go:build unix

package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type clientOfBothSides struct {
	pathSession
	oldSide
}

func (c clientOfBothSides) comesToTheListener(t *testing.T, token string) movesRegistered {
	t.Helper()
	signed := ciphertokentest.NewCallerWith(t, c.proof).Signed(t, http.MethodPost, c.registerURL(), token)
	return c.registration(t, signed.Header, c.name, c.follows())
}

func (c clientOfBothSides) follows() string { return "notifications.team." + c.name }

func (c clientOfBothSides) hasAConsumer(t *testing.T) bool {
	t.Helper()
	name, ok := bus.SessionConsumerName(c.name)
	if !ok {
		t.Fatalf("%s names no consumer", c.name)
	}
	_, err := c.js.ConsumerInfo(bus.Stream, name)
	if err != nil && !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func (c clientOfBothSides) requireStored(t *testing.T, want, when string) {
	t.Helper()
	if got := c.stored(t, c.name); got != want {
		t.Fatalf("%s, the stored path of %s is %q, want %q", when, c.name, got, want)
	}
}

func (c clientOfBothSides) requireTold(t *testing.T, want string, replaces ...string) string {
	t.Helper()
	token, told, problem := c.token(t, c.brokers[0], replaces...)
	if told != want || problem != "" {
		t.Fatalf("the token of %s that follows %v is told %q and the problem %q, want %q and none", c.name, replaces, told, problem, want)
	}
	return token
}

func (c clientOfBothSides) requireServed(t *testing.T, token, when string) {
	t.Helper()
	if answer := c.comesToTheListener(t, token); answer.status != http.StatusOK || !c.hasAConsumer(t) {
		t.Fatalf("%s, the listener answers the registration of %s with %d %s, and its consumer stands: %t; want 200 and one", when, c.name, answer.status, answer.body, c.hasAConsumer(t))
	}
}

func (s *pathStand) asksTheLogin(t *testing.T) listenertest.Options {
	t.Helper()
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(accountToken(t, s.cluster, s.key, listenerAccount)), 0o600); err != nil {
		t.Fatal(err)
	}
	return listenertest.Options{PublicURL: true, Env: []string{
		"ENVOY_AGENT_SECRETS_URL=http://" + s.brokers[0].Addr, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + account,
	}}
}

func TestASessionWithoutAPathIsServedByOneSide(t *testing.T) {
	t.Parallel()
	seed, key := testnats.User(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"), testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}})
	s.start(t, []string{offersNative})
	side := s.startOldSide(t, seed, s.asksTheLogin(t))
	moved := s.session(t, "ses_moved")
	moved.requireAdmittedOn(t, "legacy")
	s.move(t, moved.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})

	t.Run("the listener serves it first", func(t *testing.T) {
		t.Parallel()
		c := clientOfBothSides{s.session(t, "ses_at_the_listener_first"), side}
		token := c.requireTold(t, "legacy")
		c.requireStored(t, "none", "before the registration")
		c.requireServed(t, token, "at its first registration")
		c.requireStored(t, "legacy", "once the listener serves it")
		next := c.requireTold(t, "legacy", moved.name)
		c.admitted(t, next, "legacy").Close()
		c.requireServed(t, next, "after a sign-in at the hub")
	})

	t.Run("the listener serves it already", func(t *testing.T) {
		t.Parallel()
		c := clientOfBothSides{s.session(t, "ses_served_before_the_word"), side}
		if answer := c.registration(t, sharedCredential(), c.name, c.follows()); answer.status != http.StatusOK || !c.hasAConsumer(t) {
			t.Fatalf("the registration with a shared token is answered %d %s, want 200 and a consumer", answer.status, answer.body)
		}
		c.requireStored(t, "none", "after a registration with a shared token")
		c.requireServed(t, c.requireTold(t, "legacy"), "at its next heartbeat")
		c.requireStored(t, "legacy", "after a heartbeat with its own token")
		c.admitted(t, c.requireTold(t, "legacy", moved.name), "legacy").Close()
	})

	t.Run("its token is told the new path", func(t *testing.T) {
		t.Parallel()
		c := clientOfBothSides{s.session(t, "ses_after_a_moved_one"), side}
		token := c.requireTold(t, "native", moved.name)
		refused := c.comesToTheListener(t, token)
		if refused.status != http.StatusServiceUnavailable || !strings.Contains(refused.body, `"path_unknown"`) || c.hasAConsumer(t) {
			t.Fatalf("the listener answers the registration with %d %s, and a consumer stands: %t; want 503 path_unknown and none", refused.status, refused.body, c.hasAConsumer(t))
		}
		c.requireStored(t, "none", "after the registration that the listener refused")
		c.admitted(t, token, "native").Close()
		c.requireStored(t, "native", "after the sign-in at the hub")
		testwait.UntilPolling(t, time.Second, "the listener to say that the new path serves the session", func() (string, bool) {
			answer := c.comesToTheListener(t, token)
			return answer.body, answer.elsewhere()
		})
		if c.hasAConsumer(t) {
			t.Error("a consumer of the old path stands for a session on the new one")
		}
	})
}

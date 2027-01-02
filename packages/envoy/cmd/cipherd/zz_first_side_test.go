//go:build unix

package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (c clientOfBothSides) asks(t *testing.T, method, path, token, body string) int {
	t.Helper()
	signed := ciphertokentest.NewCallerWith(t, c.proof).Signed(t, method, c.listener.URL+path, token)
	request, err := http.NewRequestWithContext(testwait.Context(t), method, c.listener.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = signed.Header.Clone()
	request.Header.Set("Content-Type", "application/json")
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	answer.Body.Close()
	return answer.StatusCode
}

func TestZFirstSide(t *testing.T) {
	seed, key := testnats.User(t)
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"), testnats.StaticUser{NKey: key, Publish: []string{">"}, Subscribe: []string{">"}})
	s.start(t, []string{offersNative})
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(accountToken(t, s.cluster, s.key, listenerAccount)), 0o600); err != nil {
		t.Fatal(err)
	}
	side := s.startOldSide(t, seed, listenertest.Options{PublicURL: true, Env: []string{
		"ENVOY_AGENT_SECRETS_URL=http://" + s.brokers[0].Addr, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + account,
	}})
	moved := s.session(t, "ses_moved")
	moved.requireAdmittedOn(t, "legacy")
	s.move(t, moved.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	shared := func(t *testing.T, c clientOfBothSides) {
		t.Helper()
		if answer := c.registration(t, sharedCredential(), c.name, c.follows()); answer.status != http.StatusOK || !c.hasAConsumer(t) {
			t.Fatalf("the registration with a shared token is answered %d %s", answer.status, answer.body)
		}
		c.requireStored(t, "none", "after a registration with a shared token")
	}

	t.Run("A served already, and it holds a token told native", func(t *testing.T) {
		c := clientOfBothSides{s.session(t, "ses_a"), side}
		shared(t, c)
		native := c.requireTold(t, "native", moved.name)
		c.requireServed(t, c.requireTold(t, "legacy"), "at its next heartbeat")
		c.requireStored(t, "legacy", "after the heartbeat")
		c.refused(t, native, "with a token told native from before the heartbeat")
		c.requireStored(t, "legacy", "after the refused sign-in")
		c.requireServed(t, native, "with the token told native, once legacy is stored")
		c.admitted(t, c.requireTold(t, "legacy"), "legacy").Close()
	})

	t.Run("B an answer without the word is kept", func(t *testing.T) {
		c := clientOfBothSides{s.session(t, "ses_b"), side}
		token := c.requireTold(t, "legacy")
		t.Logf("sessions answered %d, publish answered %d", c.asks(t, http.MethodGet, "/v1/sessions", token, ""),
			c.asks(t, http.MethodPost, "/v1/messages/publish", token, `{"topic":"notifications.team.x","message":"m"}`))
		c.requireStored(t, "none", "after requests that serve nobody")
		c.requireServed(t, token, "right after them")
		c.requireStored(t, "legacy", "after a registration within the six seconds")
	})

	t.Run("C both sides at the same moment", func(t *testing.T) {
		const number = 18
		var mu sync.Mutex
		outcomes := map[string]int{}
		var all sync.WaitGroup
		defer all.Wait()
		for i := range number {
			c := clientOfBothSides{s.session(t, fmt.Sprintf("ses_c_%d", i)), side}
			native := c.requireTold(t, "native", moved.name)
			atListener := native
			if i%4 != 0 {
				atListener = c.requireTold(t, "legacy")
			}
			all.Go(func() {
				var answer movesRegistered
				var both sync.WaitGroup
				both.Go(func() {
					time.Sleep(time.Duration(i%5) * 8 * time.Millisecond)
					answer = c.comesToTheListener(t, atListener)
				})
				time.Sleep(time.Duration(i%7) * 6 * time.Millisecond)
				conn, err := c.signIn(native)
				both.Wait()
				hub := "refused"
				if err == nil {
					defer conn.Close()
					if hub, err = c.pathOf(conn); err != nil {
						t.Errorf("%s: %v", c.name, err)
					}
				}
				stored, consumer := c.stored(t, c.name), c.hasAConsumer(t)
				if hub == "native" && (consumer || answer.status == http.StatusOK) {
					t.Errorf("BOTH SIDES serve %s: listener %d %s, consumer %t, hub %s, stored %s", c.name, answer.status, answer.body, consumer, hub, stored)
				}
				mu.Lock()
				outcomes[fmt.Sprintf("token at the listener told native=%t: listener %d, consumer %t, hub %s, stored %s", atListener == native, answer.status, consumer, hub, stored)]++
				mu.Unlock()
			})
		}
		all.Wait()
		for what, times := range outcomes {
			t.Logf("%2d × %s", times, what)
		}
	})

	t.Run("D served already, and its only token is told native", func(t *testing.T) {
		c := clientOfBothSides{s.session(t, "ses_d"), side}
		shared(t, c)
		native := c.requireTold(t, "native", moved.name)
		answer := c.comesToTheListener(t, native)
		t.Logf("its heartbeat is answered %d %s; consumer %t; stored %s", answer.status, answer.body, c.hasAConsumer(t), c.stored(t, c.name))
		if !c.hasAConsumer(t) {
			t.Error("what stands does not go on")
		}
		conn := c.admitted(t, native, "native")
		defer conn.Close()
		t.Logf("after the sign-in on native: consumer %t", c.hasAConsumer(t))
		answer = c.comesToTheListener(t, native)
		t.Logf("its next heartbeat is answered %d %s; consumer %t", answer.status, answer.body, c.hasAConsumer(t))
	})

	t.Run("E a relay socket says it", func(t *testing.T) {
		c := clientOfBothSides{s.session(t, "ses_e"), side}
		shared(t, c)
		token := c.requireTold(t, "legacy")
		url := c.listener.URL + "/v1/sessions/" + c.name + "/relay"
		header := ciphertokentest.NewCallerWith(t, c.proof).Signed(t, http.MethodGet, url, token).Header.Clone()
		dialer := websocket.Dialer{Subprotocols: []string{"envoy-relay.v1"}, HandshakeTimeout: 10 * time.Second}
		conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(url, "http"), header)
		if err != nil {
			t.Fatalf("the relay socket: %v (%v)", err, response)
		}
		defer conn.Close()
		t.Logf("the relay socket is open: %s", response.Status)
		c.requireStored(t, "legacy", "after the relay socket opened")
	})

	t.Run("F the sign-in service hangs", func(t *testing.T) {
		served, fresh := clientOfBothSides{s.session(t, "ses_f_served"), side}, clientOfBothSides{s.session(t, "ses_f_new"), side}
		token := served.requireTold(t, "legacy")
		served.requireServed(t, token, "before the outage")
		other := fresh.requireTold(t, "legacy")
		process := s.brokers[0].Cmd.Process
		if err := process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		time.Sleep(7 * time.Second)
		heartbeat, first := served.comesToTheListener(t, token), fresh.comesToTheListener(t, other)
		t.Logf("in the outage the heartbeat is answered %d %s, and the new session %d %s", heartbeat.status, heartbeat.body, first.status, first.body)
		if !served.hasAConsumer(t) || fresh.hasAConsumer(t) {
			t.Errorf("in the outage the served session's consumer stands: %t, the new one's: %t", served.hasAConsumer(t), fresh.hasAConsumer(t))
		}
		if err := process.Signal(syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		testwait.UntilPolling(t, time.Second, "the new session to be served after the outage", func() (string, bool) {
			answer := fresh.comesToTheListener(t, other)
			return answer.body, answer.status == http.StatusOK
		})
		fresh.requireStored(t, "legacy", "after the outage")
	})
}

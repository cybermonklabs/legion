//go:build unix

package main

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const endsTheOldPath = "BROKER_NATS_SESSION_PROFILES=native"

func (s *pathStand) wasLastSeen(t *testing.T, session string, ago time.Duration) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), s.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if done, err := conn.Exec(t.Context(), `update session_paths set used_at = clock_timestamp() - $2::interval where session = $1`, session, ago); err != nil || done.RowsAffected() != 1 {
		t.Fatalf("the time of %s was stored in %d rows: %v", session, done.RowsAffected(), err)
	}
}

func (s *pathStand) startWithoutTheOldPath(t *testing.T) *brokerProcess {
	t.Helper()
	return startBroker(t, brokerOptions{Binary: s.binary, NoWaitForListening: true, Env: slices.Concat(s.env, []string{endsTheOldPath, startsOnNative})})
}

func (s *pathStand) requireLeft(t *testing.T, sessions ...string) {
	t.Helper()
	broker := s.startWithoutTheOldPath(t)
	testwait.Until(t, "the copy that cannot end the old path to stop", func() (string, bool) {
		select {
		case <-broker.Exited:
			return broker.Log(), true
		default:
		}
		if len(recordsWith(broker.Log(), natslogin.OldPathEndedMessage, nil)) != 0 {
			t.Fatalf("the old path has ended, and %q are left on it", sessions)
		}
		return broker.Log(), false
	})
	if broker.Cmd.ProcessState.Success() {
		t.Fatal("the copy that could not end the old path exited successfully")
	}
	var left []string
	for _, record := range recordsWith(broker.Log(), natslogin.SessionLeftMessage, nil) {
		session, _ := record["session"].(string)
		left = append(left, session)
		if who, _ := record["behind_it"].(string); who == "" || record["program"] == "" || record["last_connected"] == "" {
			t.Errorf("the log names %s as %v, want who is behind it, what its program can run and when it last connected", session, record)
		}
	}
	slices.Sort(sessions)
	if slices.Sort(left); !slices.Equal(left, sessions) {
		t.Fatalf("the log names %q as left on the old path, want %q", left, sessions)
	}
}

func (s *pathStand) endsSession(t *testing.T, signIn, session string) {
	t.Helper()
	token := filepath.Join(t.TempDir(), "operator-token")
	if err := os.WriteFile(token, []byte(s.operatorToken(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	said, err := exec.CommandContext(t.Context(), cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"}),
		"session", "end", session, "--reason", "example person says so", "--sign-in-url", signIn, "--token-file", token).CombinedOutput()
	if err != nil || !strings.HasPrefix(string(said), "ended: "+session+" ") {
		t.Fatalf("the end of %s: %v\n%s", session, err, said)
	}
}

func (w *loginWire) requireTwoSubscribes(t *testing.T, p pathSession, token string) {
	t.Helper()
	key, err := nkeys.FromSeed([]byte(p.keys.XKeySeed))
	if err != nil {
		t.Fatal(err)
	}
	before := len(w.signed(t, key, p.name))
	p.letIn(t, func() (*nats.Conn, error) { return p.signIn(token) }).Close()
	user := w.login(t, p.pathStand, p.name, before+1).user
	want := []string{"agentstream." + p.name + ".control", "notifications.envoy.deliver." + p.name}
	if got := slices.Sorted(slices.Values(user.Sub.Allow)); !slices.Equal(got, want) || !slices.Equal(user.Pub.Deny, []string{">"}) {
		t.Errorf("%s may subscribe to %q and may not publish to %q, want %q and no publish", p.name, got, user.Pub.Deny, want)
	}
}

func (c clientOfBothSides) requireSentAway(t *testing.T, token, reason, says string) {
	t.Helper()
	answer := c.comesToTheListener(t, token)
	if answer.status != http.StatusConflict || !strings.Contains(answer.body, `"`+reason+`"`) || !strings.Contains(answer.body, says) || c.hasAConsumer(t) {
		t.Errorf("the listener answers the registration of %s with %d %s, and its consumer stands: %t; want 409 %s with %q and none",
			c.name, answer.status, answer.body, c.hasAConsumer(t), reason, says)
	}
}

func TestTheOldPathEndsOnceNobodyIsLeftOnIt(t *testing.T) {
	t.Parallel()
	wire := newLoginWire(t)
	s := newMoveStandOn(t, func(s *pathStand) listenertest.Options { return s.asksTheLogin(t) }, wire.user)
	wire.listen(t, s.hub)
	older := s.brokers[0]
	moved := s.mover(t, "moved")
	move := moved.run(t)

	onLegacy := func(name string, ago time.Duration) clientOfBothSides {
		c := clientOfBothSides{s.session(t, name), s.oldSide}
		c.requireAdmittedOn(t, "legacy")
		s.wasLastSeen(t, name, ago)
		return c
	}
	back := onLegacy("ses_moved_back", 0)
	s.move(t, back.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	stopped, away := onLegacy("ses_stopped_today", 5*time.Hour), onLegacy("ses_away_for_a_week", 7*24*time.Hour)
	connected := s.mover(t, "connected")
	s.move(t, back.name, pathAsked{Transfer: moveID(2), From: "native", To: "legacy"})
	testwait.Eventually(t, "the service to have moved "+moved.id, func() bool {
		path, _, _ := moved.state(t)
		return path == "native"
	})

	s.requireLeft(t, connected.id, stopped.name, back.name)
	if answer := connected.registers(t); answer.status != http.StatusOK {
		t.Errorf("after the refused end the listener answers the registration of %s with %d %s", connected.id, answer.status, answer.body)
	}
	connected.mail(t, "after the refused end")
	connected.hears(t, "after the refused end")
	connected.login.requireAdmittedOn(t, "legacy")

	s.move(t, stopped.name, pathAsked{Transfer: moveID(3), From: "legacy", To: "native"})
	s.move(t, connected.id, pathAsked{Transfer: moveID(4), From: "legacy", To: "native"})
	s.endsSession(t, s.signIn, back.name)
	moved.requireMoved(t, move)
	newer := s.startWithoutTheOldPath(t)
	newer.AwaitListening(t)
	newer.AwaitRecord(t, "broker: the NATS auth service is answering", map[string]any{"servers": s.hub})
	s.brokers = append(s.brokers, newer)

	for _, broker := range []*brokerProcess{older, newer} {
		if status, answer := s.askOf(t, broker, moved.id, pathAsked{Transfer: moveID(5), From: "native", To: "legacy"}); status != http.StatusConflict || answer["error"] != "old_path_ended" {
			t.Errorf("the way back of %s = %d %v, want 409 old_path_ended", moved.id, status, answer)
		}
	}
	isNew := clientOfBothSides{s.session(t, "ses_new_after_the_end"), s.oldSide}
	for _, c := range []clientOfBothSides{{moved.login, s.oldSide}, stopped, away, isNew} {
		token := c.requireTold(t, "native")
		c.admitted(t, token, "native").Close()
		c.requireStored(t, "native", "after the end of the old path")
		if answer := c.comesToTheListener(t, token); !answer.elsewhere() || c.hasAConsumer(t) {
			t.Errorf("the listener answers the registration of %s with %d %s, and its consumer stands: %t; want 503 path_elsewhere and none",
				c.name, answer.status, answer.body, c.hasAConsumer(t))
		}
	}
	heard := moved.client.Frames()
	moved.mail(t, "after the end of the old path")
	if now := moved.client.Frames(); now != heard {
		t.Errorf("the old side delivered %d messages after its end", now-heard)
	}

	for _, c := range []struct {
		client clientOfBothSides
		stored string
	}{
		{clientOfBothSides{moved.login, s.oldSide}, "native"},
		{clientOfBothSides{s.session(t, "ses_of_an_old_program"), s.oldSide}, "none"},
	} {
		form := with(exchangeForm(c.client.podToken(t), c.client.name), oauthwire.FormPaths, "legacy")
		token, path, problem := c.client.tokenFor(t, older, form)
		if path != "native" || problem != "program_too_old" {
			t.Errorf("an old program of %s is told the path %q and the problem %q, want native and program_too_old", c.client.name, path, problem)
		}
		wire.requireTwoSubscribes(t, c.client.pathSession, token)
		c.client.requireSentAway(t, token, "path_too_old", pathInstall)
		c.client.requireStored(t, c.stored, "after an old program")
	}

	token, path, problem := back.token(t, older)
	if path != "" || problem != "old_path_ended" {
		t.Errorf("an ended session is told the path %q and the problem %q, want none and old_path_ended", path, problem)
	}
	wire.requireTwoSubscribes(t, back.pathSession, token)
	back.requireSentAway(t, token, "path_ended", "start a new session in its place")
	back.requireStored(t, "ended", "after its sign-in")
}

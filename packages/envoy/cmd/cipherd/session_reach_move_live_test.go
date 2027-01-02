//go:build unix && testhooks

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheMoveToolTakesSessionsOverAndBack runs the built move tool under its own login, beside the built programs of
// the listener, fan-out and the read service. It takes one session to the new path while it takes another back. Each
// path brings what it finds unread and what came during the move. It can also bring messages again that are younger than
// a minute.
func TestTheMoveToolTakesSessionsOverAndBack(t *testing.T) {
	t.Parallel()
	for name, onNewServers := range map[string]bool{"today's servers": false, "the new servers": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newReachServers(t, pathBuild("7s"), onNewServers)
			old := s.startOldSide(t, s.makerSeed, listenertest.Options{Env: []string{bus.ReplicasEnvVar + "=3"}})
			s.makesReachStores(t)
			s.letsIn(t, startsOnLegacy, startsOnNative)
			s.startsMailPrograms(t)
			moves := s.movesSessions(t, old)
			t.Run("over", func(t *testing.T) {
				t.Parallel()
				s.requireGoesOver(t, moves.mover(t, "goes over"))
			})
			t.Run("back", func(t *testing.T) {
				t.Parallel()
				s.requireComesBack(t, moves.newMover(t, "comes back", s.brokers[1], "native"))
			})
		})
	}
}

const registersEvery = 250 * time.Millisecond

func (s *reachStand) requireGoesOver(t *testing.T, m *realMover) {
	t.Helper()
	run := m.run(t)
	m.mail(t, "during the move")
	testwait.UntilPolling(t, registersEvery, "the listener to delete the session's consumer", func() (string, bool) {
		return m.registers(t).body, m.consumer(t) == nil
	})
	m.requireDone(t, run, "handed over: native serves")
	onNative := s.joinsAs(t, m.login, s.sessions[0], true)
	onNative.hears(t, "unread")
	onNative.hears(t, "during the move")
}

func (s *reachStand) requireComesBack(t *testing.T, m *realMover) {
	t.Helper()
	onNative := s.joinsAs(t, m.login, s.sessions[0], true)
	onNative.follows(t, m.follows)
	m.mail(t, "on native")
	onNative.hears(t, "on native")
	onNative.library.Close()

	back := []string{"--to", "legacy"}
	if s.native != nil {
		back = append(back, "--native-servers", strings.Join(s.sessions, ","))
	}
	run := m.run(t, back...)
	testwait.Until(t, "the move to have a record", func() (bool, bool) { return false, m.hasARecord(t) })
	m.mail(t, "during the move")
	testwait.UntilPolling(t, registersEvery, "the listener to serve the session again", func() (string, bool) {
		answer := m.registers(t)
		return answer.body, answer.status == http.StatusOK
	})
	m.requireDone(t, run, "handed back: legacy serves")
	m.mail(t, "after the move")
	m.hears(t, "during the move")
	m.hears(t, "after the move")
}

// hears reads the session's mail up to the message with the text.
func (p *reachSession) hears(t *testing.T, text string) {
	t.Helper()
	for testwait.Receive(t, p.name+" to get "+text, p.mail).Envelope.PayloadSummary != text {
	}
}

func (m *realMover) requireDone(t *testing.T, run *realRun, said string) {
	t.Helper()
	if result, code := run.end(t); code != sessionmove.ExitDone || !strings.HasPrefix(result, said+" "+m.id+" ") {
		t.Fatalf("the move ended with %d and\n%s\nwant %q of %s", code, result, said, m.id)
	}
}

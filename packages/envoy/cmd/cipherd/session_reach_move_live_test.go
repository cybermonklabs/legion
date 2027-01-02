//go:build unix && testhooks

package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheMoveToolTakesSessionsOverAndBackOnTodaysServers(t *testing.T) {
	t.Parallel()
	requireSessionsGoOverAndBack(t, false)
}

func TestTheMoveToolTakesSessionsOverAndBackOnTheNewServers(t *testing.T) {
	t.Parallel()
	requireSessionsGoOverAndBack(t, true)
}

// requireSessionsGoOverAndBack runs the built move tool under its own login, beside the built programs of the listener,
// fan-out and the read service. It takes one session to the new path while it takes another back. Each path brings what
// it finds unread and what came during the move. It can also bring messages again that are younger than a minute.
func requireSessionsGoOverAndBack(t *testing.T, onNewServers bool) {
	t.Helper()
	at(t, `requireSessionsGoOverAndBack: s := newReachServers(t, pathBuild("7s"), onNewServers)`)
	t.Cleanup(func() { at(t, `CLEAN after requireSessionsGoOverAndBack: s := newReachServers(t, pathBuild("7s"), onNewServers)`) })
	s := newReachServers(t, pathBuild("7s"), onNewServers)
	at(t, `requireSessionsGoOverAndBack: old := s.startOldSide(t, s.makerSeed, listenertest.Options{E`)
	t.Cleanup(func() { at(t, `CLEAN after requireSessionsGoOverAndBack: old := s.startOldSide(t, s.makerSeed, listenertest.Options{E`) })
	old := s.startOldSide(t, s.makerSeed, listenertest.Options{Env: []string{bus.ReplicasEnvVar + "=3"}})
	at(t, `requireSessionsGoOverAndBack: s.makesReachStores(t)`)
	t.Cleanup(func() { at(t, `CLEAN after requireSessionsGoOverAndBack: s.makesReachStores(t)`) })
	s.makesReachStores(t)
	at(t, `requireSessionsGoOverAndBack: s.letsIn(t, startsOnLegacy, startsOnNative)`)
	t.Cleanup(func() { at(t, `CLEAN after requireSessionsGoOverAndBack: s.letsIn(t, startsOnLegacy, startsOnNative)`) })
	s.letsIn(t, startsOnLegacy, startsOnNative)
	at(t, `requireSessionsGoOverAndBack: s.startsMailPrograms(t)`)
	t.Cleanup(func() { at(t, `CLEAN after requireSessionsGoOverAndBack: s.startsMailPrograms(t)`) })
	s.startsMailPrograms(t)
	at(t, `requireSessionsGoOverAndBack: moves := s.movesSessions(t, old)`)
	t.Cleanup(func() { at(t, `CLEAN after requireSessionsGoOverAndBack: moves := s.movesSessions(t, old)`) })
	moves := s.movesSessions(t, old)
	at(t, `requireSessionsGoOverAndBack: t.Run("over", func(t *testing.T) {`)
	t.Cleanup(func() { at(t, `CLEAN after requireSessionsGoOverAndBack: t.Run("over", func(t *testing.T) {`) })
	t.Run("over", func(t *testing.T) {
		t.Parallel()
		s.requireGoesOver(t, moves.mover(t, "goes over"))
	})
	at(t, `requireSessionsGoOverAndBack: t.Run("back", func(t *testing.T) {`)
	t.Cleanup(func() { at(t, `CLEAN after requireSessionsGoOverAndBack: t.Run("back", func(t *testing.T) {`) })
	t.Run("back", func(t *testing.T) {
		t.Parallel()
		s.requireComesBack(t, moves.newMover(t, "comes back", s.brokers[1], "native"))
	})
}

const registersEvery = 250 * time.Millisecond

func (s *reachStand) requireGoesOver(t *testing.T, m *realMover) {
	t.Helper()
	at(t, `requireGoesOver: run := m.run(t)`)
	run := m.run(t)
	at(t, `requireGoesOver: m.mail(t, "during the move")`)
	m.mail(t, "during the move")
	at(t, `requireGoesOver: m.awaitOldEnded(t)`)
	m.awaitOldEnded(t)
	at(t, `requireGoesOver: run = m.runsAgain(t, run)`)
	run = m.runsAgain(t, run)
	at(t, `requireGoesOver: testwait.UntilPolling(t, registersEvery, "the listener to de`)
	testwait.UntilPolling(t, registersEvery, "the listener to delete the session's consumer", func() (string, bool) {
		answer := m.registers(t)
		at(t, "registered: "+answer.body)
		return answer.body, m.consumer(t) == nil
	})
	at(t, `requireGoesOver: m.requireDone(t, run, "handed over: native serves")`)
	m.requireDone(t, run, "handed over: native serves")
	at(t, `requireGoesOver: onNative := s.joinsAs(t, m.login, s.brokers[0], s.sessions[0`)
	onNative := s.joinsAs(t, m.login, s.brokers[0], s.sessions[0], true)
	at(t, `requireGoesOver: onNative.hears(t, "unread")`)
	onNative.hears(t, "unread")
	at(t, `requireGoesOver: onNative.hears(t, "during the move")`)
	onNative.hears(t, "during the move")
}

func (s *reachStand) requireComesBack(t *testing.T, m *realMover) {
	t.Helper()
	at(t, `requireComesBack: onNative := s.joinsAs(t, m.login, s.brokers[1], s.sessions[0`)
	onNative := s.joinsAs(t, m.login, s.brokers[1], s.sessions[0], true)
	at(t, `requireComesBack: onNative.follows(t, m.follows)`)
	onNative.follows(t, m.follows)
	at(t, `requireComesBack: m.mail(t, "on native")`)
	m.mail(t, "on native")
	at(t, `requireComesBack: onNative.hears(t, "on native")`)
	onNative.hears(t, "on native")
	at(t, `requireComesBack: onNative.library.Close()`)
	onNative.library.Close()

	at(t, `requireComesBack: back := []string{"--to", "legacy"}`)
	back := []string{"--to", "legacy"}
	at(t, `requireComesBack: if s.native != nil {`)
	if s.native != nil {
		back = append(back, "--native-servers", strings.Join(s.sessions, ","))
	}
	at(t, `requireComesBack: run := m.run(t, back...)`)
	run := m.run(t, back...)
	at(t, `requireComesBack: testwait.Until(t, "the move to have a record", func() (bool,`)
	testwait.Until(t, "the move to have a record", func() (bool, bool) { return false, m.hasARecord(t) })
	at(t, `requireComesBack: m.mail(t, "during the move")`)
	m.mail(t, "during the move")
	at(t, `requireComesBack: m.awaitOldEnded(t)`)
	m.awaitOldEnded(t)
	at(t, `requireComesBack: run = m.runsAgain(t, run, back...)`)
	run = m.runsAgain(t, run, back...)
	at(t, `requireComesBack: testwait.UntilPolling(t, registersEvery, "the listener to se`)
	testwait.UntilPolling(t, registersEvery, "the listener to serve the session again", func() (string, bool) {
		answer := m.registers(t)
		return answer.body, answer.status == http.StatusOK && m.consumer(t) != nil
	})
	at(t, `requireComesBack: m.requireDone(t, m.runsAgain(t, run, back...), "handed back:`)
	m.requireDone(t, m.runsAgain(t, run, back...), "handed back: legacy serves")
	at(t, `requireComesBack: m.mail(t, "after the move")`)
	m.mail(t, "after the move")
	at(t, `requireComesBack: m.hears(t, "during the move")`)
	m.hears(t, "during the move")
	at(t, `requireComesBack: m.hears(t, "after the move")`)
	m.hears(t, "after the move")
}

// hears reads the session's mail up to the message with the text.
func (p *reachSession) hears(t *testing.T, text string) {
	t.Helper()
	for testwait.Receive(t, p.name+" to get "+text, p.mail).Envelope.PayloadSummary != text {
	}
}

// runsAgain stops the tool as Ctrl-C does, and runs it again. The next run goes on from the move's record at once, where
// the first would look again only 15 seconds after its last look. A move that is done says so again.
func (m *realMover) runsAgain(t *testing.T, run *realRun, args ...string) *realRun {
	t.Helper()
	_ = run.command.Process.Signal(os.Interrupt)
	if result, code := run.end(t); code != sessionmove.ExitOpen && code != sessionmove.ExitDone {
		t.Fatalf("the stopped move ended with %d and\n%s\nwant %d or %d", code, result, sessionmove.ExitOpen, sessionmove.ExitDone)
	}
	return m.run(t, args...)
}

func (m *realMover) requireDone(t *testing.T, run *realRun, said string) {
	t.Helper()
	if result, code := run.end(t); code != sessionmove.ExitDone || !strings.HasPrefix(result, said+" "+m.id+" ") {
		t.Fatalf("the move ended with %d and\n%s\nwant %q of %s", code, result, said, m.id)
	}
}

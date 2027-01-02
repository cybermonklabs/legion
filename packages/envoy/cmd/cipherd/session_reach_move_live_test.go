//go:build unix && testhooks

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheMoveToolTakesASessionOverAndBack runs the built move tool under its own login, beside the built programs of
// the listener, fan-out and the read service. Each message reaches the session once, on the path that serves it. Only a
// move in the first minute of fan-out's store can bring one again that the session had before it (stores.Identity.NameAt).
func TestTheMoveToolTakesASessionOverAndBack(t *testing.T) {
	t.Parallel()
	for name, onNewServers := range map[string]bool{"today's servers": false, "the new servers": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newReachServers(t, pathBuild("7s"), onNewServers)
			old := s.startOldSide(t, s.makerSeed, listenertest.Options{Env: []string{bus.ReplicasEnvVar + "=3"}})
			s.makesReachStores(t)
			s.letsIn(t)
			s.startsMailPrograms(t)
			m := s.movesSessions(t, old).mover(t, "goes over and back")
			back := []string{"--to", "legacy"}
			if onNewServers {
				back = append(back, "--native-servers", strings.Join(s.sessions, ","))
			}

			m.requireDone(t, m.run(t), "native")
			onNative := s.joinsAs(t, m.login, s.sessions[0], true)
			for _, want := range []string{"unread", "on native"} {
				if want != "unread" {
					m.mail(t, want)
				}
				got := testwait.Receive(t, "the session to get "+want, onNative.mail)
				if want == "unread" && got.Envelope.PayloadSummary == "first" {
					got = testwait.Receive(t, "the session to get "+want, onNative.mail)
				}
				if got.Envelope.PayloadSummary != want {
					t.Fatalf("the session gets %q on native, want %q", got.Envelope.PayloadSummary, want)
				}
			}
			onNative.library.Close()

			run := m.run(t, back...)
			testwait.Until(t, "the listener to serve the session again", func() (string, bool) {
				answer := m.registers(t)
				return answer.body, answer.status == http.StatusOK
			})
			m.requireDone(t, run, "legacy")
			m.mail(t, "after the way back")
			for heard := ""; !strings.Contains(heard, "after the way back"); {
				if heard = string(m.client.Next(t).Msg.Data); strings.Contains(heard, "on native") {
					t.Error("the old path gives the session a message again that it had on native")
				}
			}
		})
	}
}

func (m *realMover) requireDone(t *testing.T, run *realRun, path string) {
	t.Helper()
	if result, code := run.end(t); code != sessionmove.ExitDone || !strings.HasPrefix(result, "handed over: "+path+" serves "+m.id+" ") {
		t.Fatalf("the move ended with %d and\n%s\nwant %s to serve the session", code, result, path)
	}
}

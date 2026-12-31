//go:build natslive

package main

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestASessionOnTheMoveIsNotServed(t *testing.T) {
	t.Parallel()
	const moves, stays, machine = "ses_live_moves", "ses_live_stays", "moves-a"
	uri := testnats.URL(t)
	records := openMoveRecords(t, uri)
	binary := listenertest.Binary(t, listenertest.Build{})
	serves, other := startListenerProcess(t, binary, uri, machine), startListenerProcess(t, binary, uri, "moves-b")
	publisher := connectPublisher(t, uri)
	standIns := map[string]*listenertest.StandIn{}
	for _, listener := range []*listenerProcess{serves, other} {
		listener.waitHealthy(t)
	}
	for _, session := range []string{moves, stays} {
		standIns[session] = listenertest.StartStandIn(t, testnats.Connect(t, uri), session, listenertest.Done)
		registerAsTheClientDoes(t, serves.port, consumerRegistration(session, "epoch-1"))
		requireFrameOf(t, standIns[session], publisher, session, "before the move of "+moves)
	}
	refused := func(listener *listenerProcess, when string) {
		t.Helper()
		status, body := postRegistration(t, "http://127.0.0.1:"+strconv.Itoa(listener.port), http.MethodPost, consumerRegistration(moves, "epoch-1"), func(request *http.Request) {
			request.Header.Set("Authorization", "Bearer "+listenerTestToken)
		})
		if status != http.StatusServiceUnavailable || !strings.Contains(body, `"path_elsewhere"`) {
			t.Fatalf("%s: a registration at the listener on port %d answered %d %s, want 503 path_elsewhere", when, listener.port, status, body)
		}
	}

	records.put(t, moves, moveOpen)
	stopped, _ := relayHandOverLines(relayCancelPathElsewhere)
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "the delivery that runs to stop within a minute of the move's start", func() bool {
		return len(linesIn(serves.Output.String(), stopped, map[string]any{"session_id": moves, "reason": relayCancelPathElsewhere.String()})) > 0
	})
	heard := standIns[moves].Frames()
	publish(t, publisher, newEnvelope("agent", "notifications.agent."+moves, "while it moves"))
	requireFrameOf(t, standIns[stays], publisher, stays, "while "+moves+" moves")
	refused(serves, "while the move is open")
	refused(other, "while the move is open")

	records.put(t, moves, moveEnded(native.SideNative, false))
	serves.Terminate(t)
	serves.WaitExit(t, "SIGTERM")
	next := startListenerProcess(t, binary, uri, machine)
	next.waitHealthy(t)
	requireFrameOf(t, standIns[stays], publisher, stays, "by the listener that started anew")
	refused(next, "after the move")
	if frames := standIns[moves].Frames(); frames != heard {
		t.Fatalf("%d frames reached the session since its move began, want none", frames-heard)
	}

	records.put(t, moves, moveEnded(native.SideLegacy, true))
	registerAsTheClientDoes(t, next.port, consumerRegistration(moves, "epoch-2"))
	for !strings.Contains(string(standIns[moves].Next(t).Msg.Data), "while it moves") {
	}
}

package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rule, row by row: each reading of a session's entry and probe, and what every route makes of
// it - the send's state and recipient_state (for an entry whose age reads live, gone for no entry),
// whether the message is stored for the session alone or the session is stopped (hand-off and
// wake), whether connected_only takes it, and the state a view answers a session with no entry in.
func TestTheSessionRuleAnswersEachReadingOfEntryAndProbe(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		reading   sessionReading
		want      sessionVerdict
		state     string
		recipient session.State
		runs      bool
		stopped   bool
		connected bool
		view      string
	}{
		{"an entry whose probe was answered", sessionReading{standing: true, heard: relayAnswered}, sessionConnected, "connected", session.Live, true, false, true, ""},
		{"an entry whose probe met silence", sessionReading{standing: true, heard: relaySilent}, sessionConnected, "connected", session.Live, true, false, true, ""},
		{"an entry whose probe failed", sessionReading{standing: true, heard: relayFailed}, sessionConnected, "connected", session.Live, true, false, true, ""},
		{"an entry recording no consumer delivery, not probed", sessionReading{standing: true}, sessionConnected, "connected", session.Live, true, false, true, ""},
		{"an entry with no delivery mode, not probed", sessionReading{standing: true, modeless: true}, sessionConnected, "connected", session.Live, true, false, true, ""},
		{"an entry with no delivery mode whose probe was answered", sessionReading{standing: true, heard: relayAnswered, modeless: true}, sessionNoReceiver, "no_receiver", "", true, false, true, ""},
		{"an entry with no delivery mode whose probe met silence", sessionReading{standing: true, heard: relaySilent, modeless: true}, sessionNoReceiver, "no_receiver", "", true, false, true, ""},
		{"an entry whose probe met no responders", sessionReading{standing: true, heard: relayNoResponders}, sessionUnanswered, "", session.Unresponsive, true, false, false, ""},
		{"an entry with no delivery mode whose probe met no responders", sessionReading{standing: true, heard: relayNoResponders, modeless: true}, sessionUnanswered, "", session.Unresponsive, true, false, false, ""},
		{"a task subagent's address whose parent's probe was answered", sessionReading{standing: true, heard: relayAnswered, modeless: true, alias: true}, sessionConnected, "connected", session.Live, true, false, true, ""},
		{"a task subagent's address whose parent's probe met no responders", sessionReading{standing: true, heard: relayNoResponders, alias: true}, sessionUnanswered, "", session.Unresponsive, true, false, false, ""},
		{"a task subagent's address whose parent records no consumer delivery", sessionReading{standing: true, alias: true}, sessionUnanswered, "", session.Unresponsive, true, false, false, ""},
		{"no entry, and a plugin answered the probe", sessionReading{heard: relayAnswered}, sessionRuns, "connected", session.Unresponsive, true, false, true, "unresponsive"},
		{"no entry, and the probe met silence", sessionReading{heard: relaySilent}, sessionStopped, "stopped", session.Gone, false, true, false, "stopped"},
		{"no entry, and the probe met no responders", sessionReading{heard: relayNoResponders}, sessionStopped, "stopped", session.Gone, false, true, false, "stopped"},
		{"no entry, and no probe sent", sessionReading{}, sessionStopped, "stopped", session.Gone, false, true, false, "stopped"},
		{"no entry, and the probe failed", sessionReading{heard: relayFailed}, sessionUnread, "", "", false, false, true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			verdict := judgeSession(row.reading)
			if verdict != row.want {
				t.Fatalf("judgeSession(%+v) = %d, want %d", row.reading, verdict, row.want)
			}
			age := session.Live
			if !row.reading.standing {
				age = session.Gone
			}
			if got := verdict.state(); got != row.state {
				t.Errorf("state = %q, want %q", got, row.state)
			}
			if got := verdict.recipient(age); got != row.recipient {
				t.Errorf("recipient(%s) = %q, want %q", age, got, row.recipient)
			}
			if got := verdict.runs(); got != row.runs {
				t.Errorf("runs = %t, want %t", got, row.runs)
			}
			if got := verdict.stopped(); got != row.stopped {
				t.Errorf("stopped = %t, want %t", got, row.stopped)
			}
			if got := verdict.connected(); got != row.connected {
				t.Errorf("connected = %t, want %t", got, row.connected)
			}
			if got := verdict.viewState(); got != row.view {
				t.Errorf("viewState = %q, want %q", got, row.view)
			}
		})
	}
}

// The list's probes run at most listProbeConcurrency at once: the first listProbeConcurrency of
// more sessions than that are held at the probe until all of them have arrived, and no further one
// arrives meanwhile. Every session's reading comes back in the order the ids name. A probe whose
// turn comes once the list's context has ended is not sent, and reads failed, never silent.
func TestTheListProbesAtMostItsBoundAtOnce(t *testing.T) {
	t.Parallel()
	ids := make([]string, 2*listProbeConcurrency+1)
	for i := range ids {
		ids[i] = "ses_listed_" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	var arrived, inFlight, most atomic.Int32
	gate := make(chan struct{})
	probe := func(ctx context.Context, id string) (relayProbe, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for seen := most.Load(); n > seen && !most.CompareAndSwap(seen, n); seen = most.Load() {
		}
		arrived.Add(1)
		<-gate
		if id == ids[1] {
			return relaySilent, nil
		}
		return relayAnswered, nil
	}
	done := make(chan []relayProbe, 1)
	go func() {
		heard, _ := probeEach(t.Context(), ids, probe)
		done <- heard
	}()
	testwait.Eventually(t, "the first probes to arrive", func() bool { return arrived.Load() == listProbeConcurrency })
	close(gate)
	heard := testwait.Receive(t, "every probe to end", done)
	if got := most.Load(); got != listProbeConcurrency {
		t.Fatalf("at most %d probes ran at once, want %d", got, listProbeConcurrency)
	}
	for i, each := range heard {
		want := relayAnswered
		if i == 1 {
			want = relaySilent
		}
		if each != want {
			t.Fatalf("the probe of %s heard %d, want %d", ids[i], each, want)
		}
	}

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	sent := atomic.Int32{}
	heard, errs := probeEach(ended, ids[:3], func(context.Context, string) (relayProbe, error) {
		sent.Add(1)
		return relayAnswered, nil
	})
	for i, each := range heard {
		if each != relayFailed || !errors.Is(errs[i], context.Canceled) {
			t.Fatalf("a probe on an ended context heard %d with %v, want failed with the context's error", each, errs[i])
		}
	}
	if got := sent.Load(); got != 0 {
		t.Fatalf("%d probes were sent on an ended context, want none", got)
	}
}

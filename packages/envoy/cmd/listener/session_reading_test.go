package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

// The rule, row by row: each reading of a session's entry and probe, the verdict every route acts
// on (sessionStopped alone is handed off and woken for, sessionUnread alone is asked again), and
// what each verdict answers - the send's state and recipient_state (for an entry whose age reads
// live, gone for no entry), whether connected_only takes it, and the state a view answers a session
// with no entry in.
func TestTheSessionRuleAnswersEachReadingOfEntryAndProbe(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		reading   sessionReading
		want      sessionVerdict
		state     string
		recipient session.State
		connected bool
		view      string
	}{
		{"an entry whose probe was answered", sessionReading{standing: true, heard: relayAnswered}, sessionConnected, "connected", session.Live, true, ""},
		{"an entry whose probe met silence", sessionReading{standing: true, heard: relaySilent}, sessionConnected, "connected", session.Live, true, ""},
		{"an entry whose probe failed", sessionReading{standing: true, heard: relayFailed}, sessionConnected, "connected", session.Live, true, ""},
		{"an entry recording no consumer delivery, not probed", sessionReading{standing: true}, sessionConnected, "connected", session.Live, true, ""},
		{"an entry with no delivery mode, not probed", sessionReading{standing: true, modeless: true}, sessionConnected, "connected", session.Live, true, ""},
		{"an entry with no delivery mode whose probe was answered", sessionReading{standing: true, heard: relayAnswered, modeless: true}, sessionNoReceiver, "no_receiver", "", true, ""},
		{"an entry with no delivery mode whose probe met silence", sessionReading{standing: true, heard: relaySilent, modeless: true}, sessionNoReceiver, "no_receiver", "", true, ""},
		{"an entry whose probe met no responders", sessionReading{standing: true, heard: relayNoResponders}, sessionUnanswered, "", session.Unresponsive, false, ""},
		{"an entry with no delivery mode whose probe met no responders", sessionReading{standing: true, heard: relayNoResponders, modeless: true}, sessionUnanswered, "", session.Unresponsive, false, ""},
		{"a task subagent's address whose parent's probe was answered", sessionReading{standing: true, heard: relayAnswered, modeless: true, alias: true}, sessionConnected, "connected", session.Live, true, ""},
		{"a task subagent's address whose parent's probe met no responders", sessionReading{standing: true, heard: relayNoResponders, alias: true}, sessionUnanswered, "", session.Unresponsive, false, ""},
		{"a task subagent's address whose parent records no consumer delivery", sessionReading{standing: true, alias: true}, sessionUnanswered, "", session.Unresponsive, false, ""},
		{"no entry, and a plugin answered the probe", sessionReading{heard: relayAnswered}, sessionRuns, "connected", session.Unresponsive, true, "unresponsive"},
		{"no entry, a plugin answered the probe, and the record declares no delivery mode", sessionReading{heard: relayAnswered, undeclared: true}, sessionRunsUndeclared, "connected", session.Unresponsive, false, "unresponsive"},
		{"no entry, a plugin answered the probe, and only an entry's empty capabilities are set", sessionReading{heard: relayAnswered, modeless: true}, sessionRuns, "connected", session.Unresponsive, true, "unresponsive"},
		{"no entry, the probe met silence, and the record declares no delivery mode", sessionReading{heard: relaySilent, undeclared: true}, sessionStopped, "stopped", session.Gone, false, "stopped"},
		{"no entry, the probe failed, and the record declares no delivery mode", sessionReading{heard: relayFailed, undeclared: true}, sessionUnread, "", "", true, ""},
		{"no entry, and the probe met silence", sessionReading{heard: relaySilent}, sessionStopped, "stopped", session.Gone, false, "stopped"},
		{"no entry, and the probe met no responders", sessionReading{heard: relayNoResponders}, sessionStopped, "stopped", session.Gone, false, "stopped"},
		{"no entry, and no probe sent", sessionReading{}, sessionStopped, "stopped", session.Gone, false, "stopped"},
		{"no entry, and the probe failed", sessionReading{heard: relayFailed}, sessionUnread, "", "", true, ""},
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
// turn comes once the list's context has ended is not sent, and one that context cut short heard
// nothing either: each reads as no probe, never silent and never failed. A published probe of the
// first listProbeConcurrency had the whole of that context, so no reply to it is silence, and to a
// later one it is not. A probe that failed on its own reads failed, and so does one that waited out
// a reconnect until that context ended, since a reconnect says the listener cannot probe, whatever
// ended its wait.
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
	heard, _ = probeEach(ended, ids[:3], func(context.Context, string) (relayProbe, error) {
		sent.Add(1)
		return relayAnswered, nil
	})
	if got := sent.Load(); got != 0 {
		t.Fatalf("%d probes were sent on an ended context, want none", got)
	}
	for _, each := range heard {
		if each != relayUnprobed {
			t.Fatalf("a probe the ended context left unsent heard %d, want no probe", each)
		}
	}

	cut, cutAll := context.WithCancel(t.Context())
	denied, waiting := make(chan struct{}), make(chan struct{})
	heard, errs := probeEach(cut, []string{"ses_denied", "ses_cut", "ses_reconnecting"}, func(ctx context.Context, id string) (relayProbe, error) {
		switch id {
		case "ses_denied":
			defer close(denied)
			return relayFailed, bus.ErrPublishDenied
		case "ses_reconnecting":
			close(waiting)
			<-ctx.Done()
			return relayFailed, fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, ctx.Err())
		}
		<-denied
		<-waiting
		cutAll()
		return relayFailed, ctx.Err()
	})
	if heard[0] != relayFailed || !errors.Is(errs[0], bus.ErrPublishDenied) {
		t.Fatalf("a probe that failed on its own heard %d with %v, want the failed probe", heard[0], errs[0])
	}
	if heard[1] != relayUnprobed {
		t.Fatalf("a probe its context cut heard %d with %v, want no probe", heard[1], errs[1])
	}
	if heard[2] != relayFailed || !errors.Is(errs[2], bus.ErrReconnecting) {
		t.Fatalf("a probe whose reconnect wait its context ended heard %d with %v, want the failed probe naming %v", heard[2], errs[2], bus.ErrReconnecting)
	}

	window, end := context.WithCancel(t.Context())
	var waitingFromTheStart sync.WaitGroup
	waitingFromTheStart.Add(listProbeConcurrency - 1)
	heard, _ = probeEach(window, ids[:listProbeConcurrency+1], func(ctx context.Context, id string) (relayProbe, error) {
		switch id {
		case ids[0]:
			return relayAnswered, nil
		case ids[listProbeConcurrency]:
			waitingFromTheStart.Wait()
			end()
		default:
			waitingFromTheStart.Done()
		}
		<-ctx.Done()
		return relayFailed, fmt.Errorf("bus: %w: %w", bus.ErrNoReply, ctx.Err())
	})
	if heard[1] != relaySilent || heard[listProbeConcurrency] != relayUnprobed {
		t.Fatalf("the window ended with no reply to a probe sent at its start, which heard %d, and to one sent once a slot was free, which heard %d; want silence and no probe", heard[1], heard[listProbeConcurrency])
	}
}

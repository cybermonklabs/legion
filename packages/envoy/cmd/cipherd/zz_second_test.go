//go:build unix

package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/nativeclient"
)

type secondSend struct {
	at             time.Time
	kind, text     string
	status         int
	answered, when string
}

func TestZSubagentsOfASecondMove(t *testing.T) {
	r := newRepairs(t)
	fanoutBegan := time.Now()
	a, other := r.agent("second"), r.agent("other")
	const kept, never = "Kept", "Never"
	a.jobAgent.mu.Lock()
	a.names = []string{contracts.LegacyAgentSubject(a.subagent(kept))}
	a.jobAgent.mu.Unlock()
	if status, text := r.beat(a.jobAgent); status != http.StatusOK {
		t.Fatalf("the registration with a subagent is answered %d %s", status, text)
	}
	began := time.Now()
	var lock sync.Mutex
	var sends []secondSend
	sending := make(chan struct{})
	var wait sync.WaitGroup
	kinds := []string{"from the registered subagent", "from one that nobody registered", "to the registered subagent", "to one that nobody registered"}
	for i, kind := range kinds {
		name := kept
		if strings.Contains(kind, "nobody") {
			name = never
		}
		r.every(&wait, sending, 2*time.Second, time.Duration(i)*500*time.Millisecond, func(int) {
			send := secondSend{at: time.Now(), kind: kind, text: fmt.Sprintf("sub-%d-end", r.count.Add(1))}
			by, body := a.jobAgent, map[string]any{"target_session": other.id, "source_session": a.subagent(name), "message": send.text}
			if strings.HasPrefix(kind, "to ") {
				by, body = other.jobAgent, map[string]any{"target_session": a.subagent(name), "source_session": other.id, "message": send.text}
			}
			status, answer := r.call(by, http.MethodPost, "/v1/messages/send", body)
			send.status, send.answered = status, jobReason(status, answer)
			lock.Lock()
			sends = append(sends, send)
			lock.Unlock()
		})
	}
	phases := []string{"1 on the old path", "2 the first move runs", "3 on native", "4 the way back runs", "5 back on the old path", "6 the second move runs", "7 on native again"}
	starts := []time.Time{began}
	enters := func(i int) { r.enters(phases[i]); starts = append(starts, time.Now()) }
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))
	for i, to := range []string{"native", "legacy", "native"} {
		enters(2*i + 1)
		r.moves(phases[2*i+1], a, to)
		enters(2*i + 2)
		a.isOn(t, to)
		t.Logf("RESULT its program is on %s %s after the end of the move", to, time.Since(starts[len(starts)-1]).Round(time.Millisecond))
		testwait.Pause(40 * time.Second)
	}
	close(sending)
	wait.Wait()
	testwait.Pause(40 * time.Second)

	counts := map[string]map[string]int{}
	for _, send := range sends {
		when := phases[0]
		for i, from := range starts {
			if !send.at.Before(from) {
				when = phases[i]
			}
		}
		said := fmt.Sprintf("refused, %d %s", send.status, send.answered)
		to := a
		if strings.HasPrefix(send.kind, "from ") {
			to = other
		}
		old, _ := to.gotTimes(strings.TrimSuffix(send.text, "-end"), began)
		to.lock.Lock()
		onNative := to.subagents[send.text]
		to.lock.Unlock()
		if send.status == http.StatusOK {
			said = fmt.Sprintf("taken, came %d times on the old side and %d times on the new", old, onNative)
			if old+onNative != 1 {
				t.Errorf("%s %s, %s: %s", send.at.UTC().Format("15:04:05.000"), when, send.kind, said)
			}
		} else if old+onNative > 0 {
			t.Errorf("%s %s, %s: refused with %d, and it came %d times", send.at.UTC().Format("15:04:05.000"), when, send.kind, send.status, old+onNative)
		}
		switch registered := !strings.Contains(send.kind, "nobody"); {
		case registered && send.status != http.StatusOK:
			t.Errorf("%s %s, %s: %s", send.at.UTC().Format("15:04:05.000"), when, send.kind, said)
		case !registered && send.status == http.StatusOK && when != phases[2] && when != phases[6]:
			t.Errorf("%s %s, %s: %s", send.at.UTC().Format("15:04:05.000"), when, send.kind, said)
		}
		key := when + ", " + send.kind
		if counts[key] == nil {
			counts[key] = map[string]int{}
		}
		counts[key][said]++
	}
	for _, key := range slices.Sorted(maps.Keys(counts)) {
		t.Logf("RESULT %s: %s", key, batchCounts(counts[key]))
	}
	for i, from := range starts {
		for _, kind := range kinds {
			for _, send := range sends {
				if send.kind == kind && !send.at.Before(from) && send.status == http.StatusOK {
					t.Logf("RESULT the first that is taken from %q on, %s: %s after its start", phases[i], kind, send.at.Sub(from).Round(time.Millisecond))
					break
				}
			}
		}
	}
	r.ends([]*repairAgent{a, other})
}

const replacedAnswered = "a replaced session is answered: "

func TestZSubagentOfAReplacedSession(t *testing.T) { runReplaced(t, takeoverOver) }

func TestZTakeoverThatIsNotOver(t *testing.T) { runReplaced(t, takeoverOpen) }

func TestZTakeoverOfACrashedSession(t *testing.T) { runReplaced(t, takeoverCrashed) }

const (
	takeoverOver    = "over"
	takeoverOpen    = "open"
	takeoverCrashed = "open for long, since the first session crashed"
)

func runReplaced(t *testing.T, takeover string) {
	isOver := takeover == takeoverOver
	r := newRepairs(t)
	fanoutBegan := time.Now()
	first, next, other := r.agent("first"), r.agent("next"), r.agent("other")
	began := time.Now()
	const kept = "Kept"
	first.jobAgent.mu.Lock()
	first.names = []string{contracts.LegacyAgentSubject(first.subagent(kept))}
	first.jobAgent.mu.Unlock()
	if status, text := r.beat(first.jobAgent); status != http.StatusOK {
		t.Fatalf("the registration with a subagent is answered %d %s", status, text)
	}
	hasAll := func(agents ...*repairAgent) {
		t.Helper()
		testwait.WithinPolling(t, 2*time.Minute, time.Second, "all mail so far to have come", func() bool { return r.missing(agents) == 0 })
		testwait.Pause(10 * time.Second)
	}
	testwait.Pause(time.Until(fanoutBegan.Add(75 * time.Second)))
	r.moves("the first agent goes to native", first, "native")
	first.isOn(t, "native")
	testwait.Pause(20 * time.Second)
	first.hushed.Store(true)
	hasAll(first)

	handled := make(chan []string, 1)
	next.lock.Lock()
	next.mail.Replaced = []nativeclient.ReplacedSession{{Session: first.id}}
	next.mail.HandledBefore = handled
	next.lock.Unlock()
	r.moves("the next agent goes to native", next, "native")
	next.isOn(t, "native")
	first.lock.Lock()
	old := first.client
	first.lock.Unlock()
	var ids []string
	if takeover == takeoverCrashed {
		first.stopNative()
		t.Logf("RESULT the first session's program is gone without a word")
	} else {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		var err error
		ids, err = old.HandOver(ctx)
		cancel()
		t.Logf("RESULT the first session hands over %d ids, error %v", len(ids), err)
	}
	ended := time.Now()
	handled <- ids
	testwait.WithinPolling(t, time.Minute, 200*time.Millisecond, "an answer on the replaced session", func() bool {
		next.lock.Lock()
		defer next.lock.Unlock()
		for word := range next.words {
			if strings.HasPrefix(word, replacedAnswered) {
				t.Logf("RESULT %s", word)
				return true
			}
		}
		return false
	})
	came := func(text string) (before, onNative int) {
		before, _ = next.gotTimes(strings.TrimSuffix(text, "-end"), began)
		next.lock.Lock()
		defer next.lock.Unlock()
		return before, next.subagents[text]
	}
	sends := func(what, to string) string {
		t.Helper()
		text := fmt.Sprintf("sub-%d-end", r.count.Add(1))
		status, answer := r.call(other.jobAgent, http.MethodPost, "/v1/messages/send", map[string]any{"target_session": to, "source_session": other.id, "message": text})
		t.Logf("RESULT the message to %s is answered %d %s", what, status, jobReason(status, answer))
		if status != http.StatusOK {
			t.Fatal("the message is refused, so its sender knows, and nothing can stay behind")
		}
		return text
	}
	if isOver {
		probe := sends("the replaced session, as a probe", first.id)
		sent := time.Now()
		testwait.WithinPolling(t, 5*time.Minute, time.Second, "the replaced session's mail to come to the next one", func() bool { _, n := came(probe); return n > 0 })
		t.Logf("RESULT the takeover is over: the probe came after %s, %s after the first session ended", time.Since(sent).Round(time.Second), time.Since(ended).Round(time.Second))
	}
	if takeover == takeoverCrashed {
		testwait.Pause(3 * time.Minute)
	}
	testwait.Pause(10 * time.Second)
	next.hushed.Store(true)
	hasAll(next)
	next.stopNative()
	t.Logf("RESULT the next agent's program is stopped, %s after the first session ended", time.Since(ended).Round(time.Second))

	texts := map[string]string{"the replaced session's subagent": sends("the replaced session's subagent", first.subagent(kept))}
	if !isOver {
		texts["the replaced session itself"] = sends("the replaced session itself", first.id)
	}
	testwait.Pause(20 * time.Second)
	since := time.Now()
	run := r.command(next.id, moveTo("legacy")...)
	said := oneLine(run.out + run.errout)
	t.Logf("RESULT the way back: exit %d after %s: %s", run.code, run.took.Round(time.Millisecond), said)
	if run.code != 0 {
		t.Errorf("the way back ended with %d", run.code)
	}
	next.isOn(t, "legacy")
	testwait.Pause(3 * time.Minute)
	_, gaps, letters := next.count(since)
	named, uncounted := 0, 0
	next.batchSession.mu.Lock()
	for _, letter := range next.texts {
		if letter.at.After(since) && strings.Contains(letter.text, first.id) {
			named++
		}
		if letter.at.After(since) && strings.Contains(letter.text, "Messages can have been left behind that wait unread. Envoy could not count them.") {
			uncounted++
		}
	}
	next.batchSession.mu.Unlock()
	t.Logf("RESULT the agent got %d letters, %d of its texts name the replaced session, %d say that the mail could not be counted, and %d gaps", letters, named, uncounted, gaps)
	lost := 0
	for what, text := range texts {
		before, onNative := came(text)
		t.Logf("RESULT the message to %s came %d times on the old side and %d times on the new", what, before, onNative)
		if before+onNative == 0 {
			lost++
		}
	}
	switch {
	case lost == 0:
	case isOver:
		if !strings.Contains(said, fmt.Sprintf("stays behind: %d unread message", lost)) || !strings.Contains(said, first.id) {
			t.Errorf("%d messages came nowhere, and the command does not name them", lost)
		}
		if letters == 0 || named == 0 {
			t.Errorf("%d messages came nowhere, and the agent's letter does not name the session that they were for", lost)
		}
	default:
		if !strings.Contains(said, "stays behind: nobody could count it") {
			t.Errorf("%d messages came nowhere, and the command does not say that it could not count them", lost)
		}
		if uncounted == 0 {
			t.Errorf("%d messages came nowhere, and no letter tells the agent that they could not be counted", lost)
		}
	}
	next.hushed.Store(false)
	r.ends([]*repairAgent{next, other})
}

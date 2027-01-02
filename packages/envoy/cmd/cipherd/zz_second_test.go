//go:build unix

package main

import (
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

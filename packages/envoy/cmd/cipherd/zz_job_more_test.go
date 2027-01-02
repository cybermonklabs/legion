//go:build unix

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (b *batch) mailsEach(what string, agents []*jobAgent, count int) {
	b.t.Helper()
	for range count {
		for _, a := range agents {
			if _, err := b.mails(a.batchSession); err != nil {
				b.t.Fatal(err)
			}
		}
	}
	b.t.Logf("%d messages to each: %s", count, what)
}

func (b *batch) mailsRoles(what string, by *jobAgent, agents []*jobAgent) {
	b.t.Helper()
	answers := map[string]int{}
	for _, a := range agents {
		status, text := b.sendsToRole(by, a.role, what+"-for-"+a.role+"-end")
		answers[fmt.Sprintf("%d %s", status, jobReason(status, text))]++
	}
	b.t.Logf("RESULT %s: a message to the role of each is answered %s", what, batchCounts(answers))
}

func (b *batch) stopsAll(agents []*jobAgent) map[string]uint64 {
	last := map[string]uint64{}
	for _, a := range agents {
		a.gone.Store(true)
		_ = a.sub.Unsubscribe()
		a.sub = nil
		a.old.Close()
		a.batchSession.mu.Lock()
		last[a.id] = a.seqs[len(a.seqs)-1]
		a.batchSession.mu.Unlock()
	}
	return last
}

func (b *batch) stoppedJob(name string, count int, away time.Duration) {
	t := b.t
	agents := b.agents(t, "stopped", count)
	stop := make(chan struct{})
	probe := b.session(t, "probe")
	b.inPhase(name + ", before")
	watching := b.watch(probe, stop)
	t.Cleanup(func() { b.report() })
	other := b.agents(t, "other", 1)[0]
	var wait sync.WaitGroup
	b.runs(&wait, stop, other, 0, 1)
	b.mailsEach("while they ran", agents, 3)
	testwait.Until(t, "each to get its first messages", func() (any, bool) {
		for _, a := range agents {
			if missing, _, _, _ := a.divided(0, ^uint64(0), 0); len(missing) > 0 {
				return missing, false
			}
		}
		return nil, true
	})
	testwait.Pause(3 * time.Second)
	last := b.stopsAll(agents)
	b.roleHolders(name+", right after the stop", agents, other)
	b.mailsEach("while they were stopped, before the Job", agents, 2)
	testwait.Pause(away)
	b.roleHolders(fmt.Sprintf("%s, %s after the stop", name, away), agents, other)
	b.mailsRoles("before-the-Job", other, agents)
	entries := 0
	for _, a := range agents {
		if (clientOfBothSides{a.pathSession, b.moveStand.oldSide}).hasAConsumer(t) {
			entries++
		}
	}
	t.Logf("RESULT %s: %d of %d still have a consumer when the Job starts", name, entries, count)
	b.inPhase(name + ", the Job")
	first := b.job(t.Context(), name, count, agents)
	b.inPhase(name + ", after")
	b.roleHolders(name+", after the Job", agents, other)
	b.mailsEach("while they were stopped, after the Job", agents, 2)
	b.mailsRoles("after-the-Job", other, agents)
	starts := map[string]int{}
	for i, a := range agents {
		if first.code[a.id] != 0 {
			t.Errorf("the move of %s ended with %d", a.id, first.code[a.id])
			continue
		}
		start := b.start(t, a.batchSession)
		where := "right after the last message that it confirmed"
		if start.Seq != last[a.id] {
			where = fmt.Sprintf("at %d, %d after the last message that it confirmed", start.Seq, int64(start.Seq)-int64(last[a.id]))
			t.Errorf("%s: native starts at %+v, want it after %d", a.id, start, last[a.id])
		}
		starts[fmt.Sprintf("%s, %s, lost %v", where, start.Source, start.Lost)]++
		token, path, err := b.tokenOf(t, a.batchSession, i)
		if err != nil || path != "native" {
			t.Errorf("%s comes back and is told %q: %v", a.id, path, err)
			continue
		}
		a.native = a.admitted(t, token, "native")
	}
	t.Logf("RESULT %s: native starts: %s", name, batchCounts(starts))
	again := b.job(t.Context(), name+", the same Job again", count, agents)
	for _, a := range agents {
		if again.code[a.id] != 0 {
			t.Errorf("the second move of %s ended with %d", a.id, again.code[a.id])
		}
	}
	close(stop)
	wait.Wait()
	watching.Wait()
}

func TestZStoppedJobOf100(t *testing.T) {
	newJobBatch(t, deployedTimesBuild()).stoppedJob("100 stopped", 100, 6*time.Minute)
}

func TestZLongStopped(t *testing.T) {
	newJobBatch(t, pathBuild("7s"), "ENVOY_SESSION_LIVE_WINDOW=20s", "ENVOY_SESSION_GONE_HORIZON=40s").stoppedJob("10 stopped for longer than the listener keeps an entry", 10, 3*time.Minute)
}

func TestZKilledJob(t *testing.T) {
	b := newJobBatch(t, pathBuild("7s"))
	agents := b.agents(t, "killed", 20)
	stop, wait := make(chan struct{}), new(sync.WaitGroup)
	for i, a := range agents {
		b.every(wait, stop, batchMailEvery, time.Duration(i)*50*time.Millisecond, func(int) {
			if _, err := b.mails(a.batchSession); err != nil {
				b.fault("mail: " + err.Error())
			}
		})
		b.every(wait, stop, batchBeatEvery, time.Duration(i)*150*time.Millisecond, func(int) { b.beat(a) })
	}
	testwait.Pause(3 * time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 37*time.Second)
	first := b.job(ctx, "the Job that is killed after 37 s", 10, agents)
	cancel()
	states := map[string]int{}
	for _, a := range agents {
		said := "no record"
		stored, err := b.js.GetLastMsg("KV_"+native.TransfersBucket, movesRecords+a.id)
		switch {
		case err == nil:
			record, err := native.DecodeTransfer(stored.Data)
			said = fmt.Sprintf("record %s at %s", record.State, record.Step)
			if err != nil {
				said = err.Error()
			}
		case !errors.Is(err, nats.ErrMsgNotFound):
			said = err.Error()
		}
		states[fmt.Sprintf("exit code %d, %s", first.code[a.id], said)]++
	}
	t.Logf("RESULT after the kill: %s", batchCounts(states))
	testwait.Pause(5 * time.Second)
	again := b.job(t.Context(), "the same Job again", 10, agents)
	for i, a := range agents {
		if again.code[a.id] != 0 {
			t.Errorf("the move of %s ended with %d in the second Job", a.id, again.code[a.id])
			continue
		}
		token, path, err := b.tokenOf(t, a.batchSession, i)
		if err != nil || path != "native" {
			t.Errorf("%s is told %q after its move: %v", a.id, path, err)
			continue
		}
		a.native = a.admitted(t, token, "native")
	}
	close(stop)
	wait.Wait()
	testwait.Pause(3 * time.Second)
	sessions := make([]*batchSession, len(agents))
	for i, a := range agents {
		sessions[i] = a.batchSession
		start := b.start(t, a.batchSession)
		a.places[1] = start.Seq
		if start.Source != native.StartSourceServer || len(start.Lost) > 0 {
			t.Errorf("the new side of %s starts at %+v", a.id, start)
		}
	}
	b.divides("the killed Job and the second one", sessions, func(m *batchSession) (uint64, uint64, int) { return 0, m.places[1], 0 })
	third := b.job(t.Context(), "the same Job a third time", 10, agents)
	for _, a := range agents {
		if third.code[a.id] != 0 {
			t.Errorf("the move of %s ended with %d in the third Job", a.id, third.code[a.id])
		}
	}
}

func TestZSubagentInAMove(t *testing.T) {
	b := newJobBatch(t, deployedTimesBuild())
	one, other := b.agents(t, "one", 1)[0], b.agents(t, "other", 1)[0]
	address := func(name string) string {
		return native.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(one.id)) + "~" + name
	}
	before, during := address("Before"), address("During")
	beats := func(a *jobAgent, subagents ...string) (int, string) {
		topics := []string{a.follows}
		for _, each := range subagents {
			topics = append(topics, contracts.LegacyAgentSubject(each))
		}
		return b.call(a, http.MethodPost, "/v1/interests/subscribe", map[string]any{
			"session_id": a.id, "self_subscribed": true, "topics": topics, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		})
	}
	if status, text := beats(one, before); status != http.StatusOK {
		t.Fatalf("the agent's registration with its subagent is answered %d %s", status, text)
	}
	stop := make(chan struct{})
	var wait sync.WaitGroup
	t.Cleanup(func() { close(stop); wait.Wait() })
	b.every(&wait, stop, clientBeatEvery, clientBeatEvery, func(int) { beats(one, before); beats(other) })
	b.every(&wait, stop, jobTokenEvery, jobTokenEvery, func(int) { b.renewToken(one, 0); b.renewToken(other, 0) })
	began := time.Now()
	var texts []string
	acts := func(when string) {
		for name, alias := range map[string]string{"registered before the move": before, "that starts in the move": during} {
			text := strings.ReplaceAll(when+"-"+name, " ", "-")
			status, answer := b.call(one, http.MethodPost, "/v1/messages/send", map[string]any{"target_session": other.id, "source_session": alias, "message": text + "-end"})
			t.Logf("RESULT %s (%s after the start), a subagent %s sends: %d %.200s", when, time.Since(began).Round(time.Second), name, status, answer)
			if status < 300 {
				texts = append(texts, text)
			}
		}
	}
	acts("before the move")
	began = time.Now()
	done := make(chan jobRun, 1)
	go func() { done <- b.job(t.Context(), "one with a subagent", 1, []*jobAgent{one}) }()
	for _, minute := range []time.Duration{1, 4, 7, 10} {
		testwait.Pause(time.Until(began.Add(minute * time.Minute)))
		status, text := beats(one, before, during)
		t.Logf("RESULT minute %d, the registration of a subagent that starts now: %d %.200s", minute, status, text)
		acts(fmt.Sprintf("minute %d", minute))
	}
	if run := <-done; run.code[one.id] != 0 {
		t.Errorf("the move ended with %d", run.code[one.id])
	}
	acts("right after the move")
	testwait.Pause(5 * time.Second)
	for _, text := range texts {
		times, took := other.gotTimes(text, began.Add(-time.Hour))
		t.Logf("RESULT %q came %d times (%s)", text, times, took.Round(time.Second))
		if times != 1 {
			t.Errorf("%q came %d times", text, times)
		}
	}
}

package supervise

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestTheMachineKeepsTheLastAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	if got := h.m.LastAnswer(); got != (Answer{}) {
		t.Fatalf("the answer before any = %+v, want none", got)
	}

	h.must(StreamAnswered{Claim: h.token, Model: "a/1", Generation: h.generation()})
	h.must(StreamAnswered{Claim: h.token, Model: "b/2", Generation: h.generation()})
	if got := h.m.LastAnswer(); got.Model != "b/2" {
		t.Fatalf("the answer after two = %+v, want b/2", got)
	}

	read := make(chan Answer, 1)
	h.m.mu.Lock()
	go func() { read <- h.m.LastAnswer() }()
	select {
	case got := <-read:
		if got.Model != "b/2" {
			t.Errorf("the answer read under a decision = %+v, want b/2", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("the answer read waited on the decision lock")
	}
	h.m.mu.Unlock()

	replaced := h.generation()
	h.must(RequestStop{Claim: h.token, By: AskedByOperator})
	h.must(RequestRetry{Claim: h.token, From: AskedLaunch(), FreshSession: true})
	h.wantState(StateLaunching)
	if got := h.m.LastAnswer(); got != (Answer{}) {
		t.Fatalf("the answer once the session was abandoned = %+v, want none", got)
	}
	h.registerFresh()
	if got := h.m.LastAnswer(); got != (Answer{}) {
		t.Fatalf("the answer of the fresh session before it answered = %+v, want none: b/2 answered the session before it", got)
	}
	h.must(StreamAnswered{Claim: h.token, Model: "old/late", Generation: replaced})
	if got := h.m.LastAnswer(); got != (Answer{}) {
		t.Fatalf("the fresh session's answer after a late answer of the replaced launch = %+v, want none: old/late answered the session before it", got)
	}
	h.must(StreamAnswered{Claim: h.token, Model: "c/3", Generation: h.generation()})
	if got := h.m.LastAnswer(); got.Model != "c/3" {
		t.Fatalf("the fresh session's answer = %+v, want c/3", got)
	}
	h.conns.Remove(h.token)
	h.conns.Register(h.token, h.conn)
	h.must(StreamAnswered{Claim: h.token, Model: "d/4", Generation: h.generation()})
	if got := h.m.LastAnswer(); got.Model != "d/4" {
		t.Fatalf("the answer of the session's launch read before its shim reconnected = %+v, want d/4", got)
	}
}

func TestAQueuedAnswerSurvivesAResumeOfTheSameSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	before, generation := h.claim().Session, h.generation()
	h.must(StreamAnswered{Claim: h.token, Model: "earlier/1", Generation: generation})
	h.must(RequestEnd{Claim: h.token})
	h.must(RequestSpawn{Claim: h.token, From: AskedLaunch(), Exempt: true})
	h.wantCalls("Resume", 1)
	h.relaunched()
	if before == "" || h.claim().Session != before || h.generation() == generation {
		t.Fatalf("the fixture resumed session %q at generation %d from %q at %d, want the same session at another launch",
			h.claim().Session, h.generation(), before, generation)
	}
	h.must(StreamAnswered{Claim: h.token, Model: "queued/2", Generation: generation})
	if got := h.m.LastAnswer(); got.Model != "queued/2" {
		t.Fatalf("the answer queued behind the resume = %+v, want queued/2: an earlier launch of the same session gave it", got)
	}
	h.must(StreamAnswered{Claim: h.token, Model: "resumed/3", Generation: h.generation()})
	if got := h.m.LastAnswer(); got.Model != "resumed/3" {
		t.Fatalf("the resumed process's answer = %+v, want resumed/3", got)
	}
}

func TestAnAnswerOfALostSessionIsNoneOfTheFreshAgentThatReplacedIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	lost := h.generation()
	h.must(StreamAnswered{Claim: h.token, Model: "lost/1", Generation: lost})
	h.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: no OMP session anywhere", testToken, runtime.ErrSessionFileMissing)})
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.wantCalls("Resume", 1)
	h.registerFresh()
	if h.generation() == lost || h.claim().Session == session {
		t.Fatalf("the fixture is at generation %d with session %q, want a fresh session at another launch", h.generation(), h.claim().Session)
	}
	h.must(StreamAnswered{Claim: h.token, Model: "lost/late", Generation: lost})
	if got := h.m.LastAnswer(); got != (Answer{}) {
		t.Fatalf("the fresh agent's answer after a late answer of the lost session = %+v, want none", got)
	}
	h.must(StreamAnswered{Claim: h.token, Model: "fresh/2", Generation: h.generation()})
	if got := h.m.LastAnswer(); got.Model != "fresh/2" {
		t.Fatalf("the fresh agent's answer = %+v, want fresh/2", got)
	}
}

func TestAnEndedClaimsWriteKeepsItsLastAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(StreamAnswered{Claim: h.token, Model: "a/1", Generation: h.generation()})
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	if got := h.store.load(h.token).AnsweredModel; got != "" {
		t.Fatalf("the working claim's write keeps model %q, want none: only an ended claim's write keeps one", got)
	}
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.must(RequestEnd{Claim: h.token})
	h.wantState(StateQueued)
	h.must(StreamAnswered{Claim: h.token, Model: "late/2", Generation: h.generation()})
	if got := h.store.load(h.token).AnsweredModel; got != "a/1" {
		t.Fatalf("the ended claim's write keeps model %q, want a/1", got)
	}
	if got := h.m.LastAnswer(); got.Model != "a/1" {
		t.Fatalf("the ended machine's answer = %+v, want a/1: a queued claim ignores every later answer", got)
	}
	h.restart()
	if got := h.m.LastAnswer(); got.Model != "a/1" {
		t.Fatalf("the answer of a machine built from the ended claim's row = %+v, want a/1", got)
	}
}

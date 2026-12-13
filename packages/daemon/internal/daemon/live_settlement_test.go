//go:build e2e

// The acknowledgements the fake-agent live proofs share. This file is copied with a proof's
// driver into a control tree; it replaces none of that tree's existing harness.
package daemon

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// proofSettlement acknowledges an applied cause before a fake-agent proof checks what it did
// not produce. It waits on the running boot's own admission, outbox and machine acknowledgements,
// never on a new admission pass or on the absence the caller is testing.
type proofSettlement struct {
	sup       atomic.Pointer[supervisor]
	admission func(*testing.T, *supervisor) bool
}

func (p *proofSettlement) capture(o *overrides) {
	supervising := o.supervising
	o.supervising = func(s *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		p.sup.Store(s)
		if supervising != nil {
			supervising(s, apply)
		}
	}
	p.admission = proofAdmissionBarrier(o)
}

func (p *proofSettlement) supervisor(t *testing.T) *supervisor {
	t.Helper()
	s := p.sup.Load()
	if s == nil {
		t.Fatal("the daemon has not handed over its supervisor")
	}
	return s
}

// machine first acknowledges the events already posted to this claim, including the feeder's
// wake of its siblings after a turn ends, then the sends those events started. An open agent
// turn is not a send and does not hold this wait.
func (p *proofSettlement) machine(t *testing.T, token claim.Token) {
	t.Helper()
	s := p.supervisor(t)
	drained := make(chan struct{})
	s.drained(token, drained)
	testwait.Receive(t, "the claim's posted events handled", drained)
	done := make(chan struct{})
	go func() {
		if m, ok := s.Machine(token); ok {
			m.Wait()
		}
		close(done)
	}()
	testwait.Receive(t, "the claim's sends and outcomes finished", done)
}

// readThrough is for peers with a continuous reader that records Prompt before answering the
// next GetState. The first response orders the peer's preceding frames before the stream mark;
// the second follows every prompt write the first mark's machine work started.
func (p *proofSettlement) readThrough(t *testing.T, token claim.Token) {
	t.Helper()
	s := p.supervisor(t)
	listener, ok := s.deps.Conns.(*stream.Listener)
	if !ok {
		t.Fatal("the proof's connection directory is not its worker-stream listener")
	}
	conn, ok := listener.Conn(token)
	if !ok {
		p.machine(t, token)
		return
	}
	if _, err := conn.GetState(testwait.Context(t)); err != nil {
		t.Fatalf("read the fake peer's state before draining its frames: %v", err)
	}
	testwait.Receive(t, "the fake peer's previous frames handled", listener.Drain(token))
	p.machine(t, token)
	if _, err := conn.GetState(testwait.Context(t)); err != nil {
		t.Fatalf("read the fake peer's state after the daemon's sends: %v", err)
	}
	testwait.Receive(t, "the fake peer's replies handled", listener.Drain(token))
	p.machine(t, token)
}

// effects finishes the admission and immediate effects of an already acknowledged fact.
// Only scheduled timer rows beyond horizon are excluded: a newly queued immediate effect or
// a retry still counts even if handling its predecessor took past that horizon. Leased rows
// count until their runner records its outcome. The caller supplies every issue the cause
// can affect and keeps the original negative assertion outside this wait.
func (p *proofSettlement) effects(t *testing.T, st *store.Store, horizon time.Time, issues ...string) {
	t.Helper()
	p.effectsAfterMergerWait(t, st, horizon, 0, "", issues...)
}

// effectsAfterMergerWait also accepts a merger start retained by this step's closed gate.
// Its row must be newer than before, have completed an attempt with exactly reason, and no
// longer be leased. An old attempt, a different refusal or a send still running settles nothing.
func (p *proofSettlement) effectsAfterMergerWait(t *testing.T, st *store.Store, horizon time.Time, before int64, reason string, issues ...string) {
	t.Helper()
	s := p.supervisor(t)
	empty := func() bool {
		var pending bool
		if err := st.Pool().QueryRow(testwait.Context(t), `select exists(select 1 from outbox
			where issue = any($1) and (kind not in
				('linger_close', 'retro_bound', 'check_wake', 'check_look', 'check_bound', 'conflict_confirm', 'close_read')
				or attempts > 0 or next_at <= $2 or lease_token <> '')
				and not ($4 <> '' and id > $3 and kind = 'supervise'
					and payload->>'op' = 'start' and payload->>'role' = 'merger'
					and attempts > 0 and lease_token = '' and last_error = $4))`,
			issues, horizon, before, reason).Scan(&pending); err != nil {
			t.Fatalf("read pending outbox effects of %v: %v", issues, err)
		}
		return !pending
	}
	testwait.Eventually(t, "the applied fact's admission and outbox effects finished", func() bool {
		if !p.admission(t, s) || !empty() {
			return false
		}
		for _, m := range s.supervised() {
			for _, issue := range issues {
				if m.View().Issue == issue {
					p.machine(t, m.View().Token)
					break
				}
			}
		}
		// A completed machine outcome can enqueue another fact and its outbox effects.
		return p.admission(t, s) && empty()
	})
}

// consumed receives the broker's acknowledgement of this boot's already-observed input.
// Unlike processed_events alone, an empty consumer also follows ApplyFact's ordinary commit
// hooks, including the hook that queues a merge-state ladder. Each proof owns this consumer.
func (p *liveProof) consumed(source string) {
	p.t.Helper()
	ctx := testwait.Context(p.t)
	name := "legion-go-" + p.cfg.Project + "-" + source
	consumer, err := p.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
	if err != nil {
		p.t.Fatalf("read the %s consumer: %v", source, err)
	}
	testwait.Eventually(p.t, "the "+source+" consumer acknowledged its observed inputs", func() bool {
		info, err := consumer.Info(ctx)
		if err != nil {
			p.t.Fatalf("read the %s consumer's acknowledgements: %v", source, err)
		}
		return info.NumPending == 0 && info.NumAckPending == 0
	})
}

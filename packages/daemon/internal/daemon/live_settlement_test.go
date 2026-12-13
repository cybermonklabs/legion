//go:build e2e

// The acknowledgements the fake-agent live proofs share. This file is copied with a proof's
// driver into a control tree; it replaces none of that tree's existing harness.
package daemon

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// effects acknowledges the admission and immediate effects of an already acknowledged fact.
// Only scheduled timer rows beyond horizon and suspensions acknowledged by their live machine's
// hold are excluded. A newly queued immediate effect or any other retry still counts, even if
// handling its predecessor took past that horizon. Leased and due suspension rows count until
// their runner records its outcome. The caller supplies every issue the cause can affect and
// keeps the original negative assertion outside this wait.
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
	ctx := testwait.Context(t)
	var pending []proofPendingEffect
	paid, acknowledged := false, false
	defer func() {
		if !acknowledged {
			text := fmt.Sprintf("proof settlement: issues=%v admission_paid=%t last pending=%+v", issues, paid, pending)
			fmt.Fprintln(os.Stderr, text)
			t.Log(text)
		}
	}()
	const unfinished = ` from outbox
		where issue = any($1) and (kind not in
			('linger_close', 'retro_bound', 'check_wake', 'check_look', 'check_bound', 'conflict_confirm', 'close_read')
			or attempts > 0 or next_at <= $2 or lease_token <> '')
			and not ($4 <> '' and id > $3 and kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'role' = 'merger'
				and attempts > 0 and lease_token = '' and last_error = $4)`
	empty := func() bool {
		rows, err := st.Pool().Query(ctx, `select id, kind, issue,
			coalesce(payload->>'op', ''), coalesce(payload->>'tree', ''),
			coalesce(payload->>'role', ''), coalesce(payload->>'claim', ''),
			attempts, next_at, lease_token, last_error`+unfinished+` order by id`,
			issues, horizon, before, reason)
		if err != nil {
			t.Fatalf("read pending outbox effects of %v: %v; last pending: %+v", issues, err, pending)
		}
		var observed []proofPendingEffect
		for rows.Next() {
			var row proofPendingEffect
			if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Op, &row.Tree,
				&row.Role, &row.Claim, &row.Attempts, &row.NextAt, &row.Lease, &row.LastError); err != nil {
				rows.Close()
				t.Fatalf("read pending outbox effect of %v: %v; last pending: %+v", issues, err, pending)
			}
			observed = append(observed, row)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatalf("read pending outbox effects of %v: %v; last pending: %+v", issues, err, pending)
		}
		pending = nil
		var heldIDs []int64
		var heldAttempts []int
		var heldErrors []string
		for _, row := range observed {
			if row.suspensionHeld(s) {
				heldIDs = append(heldIDs, row.ID)
				heldAttempts = append(heldAttempts, row.Attempts)
				heldErrors = append(heldErrors, row.LastError)
			} else {
				pending = append(pending, row)
			}
		}
		if len(pending) > 0 || len(heldIDs) == 0 {
			return len(pending) == 0
		}
		// Checking a machine can wait out a decision. Read the outbox again so a new effect,
		// a lease, a now-due retry or a different attempt outcome cannot pass on that old read.
		var remains bool
		if err := st.Pool().QueryRow(ctx, `select exists(select 1`+unfinished+`
			and not (attempts > 0 and lease_token = '' and next_at > clock_timestamp()
				and exists (select 1 from unnest($5::bigint[], $6::integer[], $7::text[]) as held(id, attempts, last_error)
					where held.id = outbox.id and held.attempts = outbox.attempts and held.last_error = outbox.last_error)))`,
			issues, horizon, before, reason, heldIDs, heldAttempts, heldErrors).Scan(&remains); err != nil {
			t.Fatalf("re-read outbox effects after the live suspension holds: %v; last rows: %+v", err, observed)
		}
		return !remains
	}
	testwait.Eventually(t, "the applied fact's admission and outbox effects acknowledged", func() bool {
		if ctx.Err() != nil {
			return false
		}
		paid = p.admission(t, s)
		if !paid || !empty() {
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
		paid = p.admission(t, s)
		acknowledged = paid && empty()
		return acknowledged
	})
}

// proofPendingEffect reads only the outbox's common columns and payload keys, so this helper
// also builds in control trees whose typed supervise request predates named claims.
type proofPendingEffect struct {
	ID        int64
	Kind      string
	Issue     string
	Op        string
	Tree      string
	Role      claim.Role
	Claim     claim.Token
	Attempts  int
	NextAt    time.Time
	Lease     string
	LastError string
}

// suspensionHeld acknowledges only a completed suspend attempt that yielded to this claim's
// live daemon hold (supervise.holdSuspension or holdSuspendUntilReady). That hold owns the stop
// at turn end or ready; deleting its durable retry would require the fake peer to end that
// intentionally held state. The exact error excludes a joined settle/write failure, and a
// newer start, a vanished hold, a due retry or a lease requires another runner outcome.
func (row proofPendingEffect) suspensionHeld(s *supervisor) bool {
	if row.Kind != "supervise" || (row.Op != "suspend" && row.Op != "step_stop") ||
		row.Attempts == 0 || row.Lease != "" || !row.NextAt.After(time.Now()) {
		return false
	}
	token := row.Claim
	if token == "" {
		var err error
		token, err = claim.NewToken(s.project, row.Issue, row.Role)
		if err != nil {
			return false
		}
	}
	if row.LastError != fmt.Sprintf("suspend claim %s: %v", token, supervise.ErrSuspendHeld) {
		return false
	}
	m, ok := s.Machine(token)
	if !ok {
		return false
	}
	c := m.Claim()
	return c.Issue == row.Issue && c.Tree == row.Tree && c.Role == row.Role &&
		c.LastStartRow < row.ID && c.SuspensionHeld && c.SuspensionHeldBy == supervise.SuspendedByDaemon &&
		(c.State == supervise.StateLaunching || c.State == supervise.StateShimConnected || c.State == supervise.StateWorking) &&
		row.NextAt.After(time.Now())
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

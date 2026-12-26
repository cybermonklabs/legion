package supervise_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const lateReplyError = "the provider refused this prompt"
const lateReplyRPC = 10 * time.Second

type lateReplyTimer struct {
	clock  *lateReplyClock
	kind   supervise.TimerKind
	at     time.Time
	call   func()
	active bool
}

func (t *lateReplyTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	active := t.active
	t.active = false
	return active
}

type lateReplyClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*lateReplyTimer
}

func (c *lateReplyClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *lateReplyClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.AfterFuncKind("", d, f)
}

func (c *lateReplyClock) At(at time.Time, f func()) supervise.Cancel {
	return c.AtKind("", at, f)
}

func (c *lateReplyClock) AfterFuncKind(kind supervise.TimerKind, d time.Duration, f func()) supervise.Cancel {
	return c.AtKind(kind, c.Now().Add(d), f)
}

func (c *lateReplyClock) AtKind(kind supervise.TimerKind, at time.Time, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &lateReplyTimer{clock: c, kind: kind, at: at, call: f, active: true}
	c.timers = append(c.timers, timer)
	return timer
}

func (c *lateReplyClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func (c *lateReplyClock) deadline(kind supervise.TimerKind) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, timer := range c.timers {
		if timer.active && timer.kind == kind {
			return timer.at, true
		}
	}
	return time.Time{}, false
}

func (c *lateReplyClock) elapse(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *lateReplyClock) advance(at time.Time) {
	for {
		c.mu.Lock()
		var next *lateReplyTimer
		for _, timer := range c.timers {
			if timer.active && !timer.at.After(at) && (next == nil || timer.at.Before(next.at)) {
				next = timer
			}
		}
		if next == nil {
			c.now = at
			c.mu.Unlock()
			return
		}
		c.now, next.active = next.at, false
		c.mu.Unlock()
		next.call()
	}
}

func (c *lateReplyClock) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, timer := range c.timers {
		timer.active = false
	}
}

type lateReplyNotice struct {
	token    claim.Token
	delivery string
	reason   string
}

type lateReplyRig struct {
	t       *testing.T
	ctx     context.Context
	cancel  context.CancelFunc
	st      *store.Store
	m       *supervise.Machine
	deps    supervise.Deps
	clock   *lateReplyClock
	rt      *fake.Runtime
	conns   *fake.Conns
	conn    *fake.Conn
	token   claim.Token
	mu      sync.Mutex
	notices []lateReplyNotice
}

func newLateReplyRig(t *testing.T) *lateReplyRig {
	t.Helper()
	testdb.RequireUnderBazel(t)
	r := &lateReplyRig{t: t, ctx: context.Background(), st: testpg.CloneStore(t, "legion_supervise_test"),
		clock: &lateReplyClock{now: time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)},
		rt:    fake.NewRuntime(), conns: fake.NewConns(), conn: fake.NewConn()}
	var err error
	r.token, err = claim.NewToken("legion", "LEGION-209", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", "LEGION-208", treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	queued, err := r.st.AdmitClaim(r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-209", Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	r.deps = supervise.Deps{Runtime: r.rt, Conns: r.conns, Store: r.st, Specs: fixedSpecs{}, Clock: r.clock,
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 3, RPC: lateReplyRPC,
			Probe: time.Minute, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 1, RefreshGate: supervise.NewRefreshGate(0),
		PromptAnswersReached: func(_ context.Context, c supervise.Claim, reason string) (bool, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.notices = append(r.notices, lateReplyNotice{token: c.Token, delivery: c.Pending.ID, reason: reason})
			return true, nil
		}}
	r.build(queued)
	t.Cleanup(func() {
		r.cancel()
		r.clock.clear()
		testwait.Returns(t, "the stopped machine's decisions", r.m.Wait)
	})
	r.handle(supervise.RequestSpawn{Claim: r.token})
	r.conns.Register(r.token, r.conn)
	r.ready()
	return r
}

func (r *lateReplyRig) build(c supervise.Claim) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.ctx)
	m, err := supervise.NewMachine(ctx, r.deps, c)
	if err != nil {
		cancel()
		r.t.Fatal(err)
	}
	r.m, r.cancel = m, cancel
}

func (r *lateReplyRig) wait() {
	r.t.Helper()
	testwait.Returns(r.t, "the machine's asynchronous decisions", r.m.Wait)
}

func (r *lateReplyRig) begin(ev supervise.Event) {
	r.t.Helper()
	if err := r.m.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("%T: %v", ev, err)
	}
}

func (r *lateReplyRig) handle(ev supervise.Event) {
	r.t.Helper()
	r.begin(ev)
	r.wait()
}

func (r *lateReplyRig) ready() {
	r.t.Helper()
	generation := r.m.Claim().Generation
	r.handle(supervise.StreamHello{Claim: r.token, Generation: generation})
	r.handle(supervise.RequestRegister{Claim: r.token, Generation: generation, Session: "ses_late_reply",
		SessionFile: "/state/sessions/late-reply.jsonl", CapabilityHash: []byte("capability"), PluginContract: 1})
	r.handle(supervise.RequestReady{Claim: r.token, Generation: generation, Session: "ses_late_reply"})
}

func (r *lateReplyRig) restart() {
	r.t.Helper()
	r.cancel()
	r.wait()
	r.clock.clear()
	r.build(r.row())
}

func (r *lateReplyRig) row() supervise.Claim {
	r.t.Helper()
	return readBack(r.t, r.ctx, r.st, r.token)
}

func (r *lateReplyRig) queue() fake.Prompt {
	r.t.Helper()
	before := len(r.conn.Prompts())
	r.handle(supervise.RequestDeliver{Claim: r.token, ID: "late-task", Task: "implement the task",
		Phase: phase.Implementing, Generation: 71})
	return r.promptAfter(before)
}

func (r *lateReplyRig) sweepEvent() supervise.Event {
	return supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *r.m.Claim().Locator,
		Kind: runtime.Alive, At: r.clock.Now()}}
}

func (r *lateReplyRig) issue(err error) fake.Prompt {
	r.t.Helper()
	r.conn.FailPrompt(err)
	before := len(r.conn.Prompts())
	r.handle(r.sweepEvent())
	return r.promptAfter(before)
}

func (r *lateReplyRig) promptAfter(before int) fake.Prompt {
	r.t.Helper()
	prompts := r.conn.Prompts()
	if len(prompts) != before+1 {
		r.t.Fatalf("committed prompts = %d, want %d: the retry must actually issue a distinct send", len(prompts), before+1)
	}
	return prompts[before]
}

func (r *lateReplyRig) expire() time.Time {
	r.t.Helper()
	at, ok := r.clock.deadline(supervise.TimerTurn)
	if !ok {
		r.t.Fatal("no turn timer is armed")
	}
	r.clock.advance(at)
	r.wait()
	return at
}

func (r *lateReplyRig) reply(kind string, sent fake.Prompt, sequence uint64) {
	r.t.Helper()
	if kind == "refusal" || kind == "busy" {
		outcome := runtime.OutcomePromptRefused
		if kind == "busy" {
			outcome = runtime.OutcomeAgentBusy
		}
		r.handle(supervise.StreamLateRefusal{Claim: r.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
			Error: lateReplyError, Outcome: outcome, ConnSequence: sequence})
		return
	}
	r.handle(supervise.StreamPromptResult{Claim: r.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		AgentInvoked: false, Error: lateReplyError, Outcome: runtime.OutcomeNoTurnRun, Generation: r.m.Claim().Generation})
}

func (r *lateReplyRig) wantAccounting(count, notices int) {
	r.t.Helper()
	c := r.row()
	if c.Pending == nil {
		r.t.Fatal("the stored task disappeared")
	}
	if c.Pending.AnsweredFailures != count || c.Pending.AnsweredTold != (count >= 3) {
		r.t.Errorf("stored answer accounting = count %d, told %t; want count %d, told %t",
			c.Pending.AnsweredFailures, c.Pending.AnsweredTold, count, count >= 3)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.notices) != notices {
		r.t.Errorf("architect notices = %d, want %d: %+v", len(r.notices), notices, r.notices)
	}
	for _, notice := range r.notices {
		if notice.token != r.token || notice.delivery != c.Pending.ID ||
			!strings.Contains(notice.reason, string(r.token)) || !strings.Contains(notice.reason, c.Pending.ID) {
			r.t.Errorf("notice does not name the claim and task: %+v", notice)
		}
	}
}

func (r *lateReplyRig) wantBudgets(want supervise.Budgets) {
	r.t.Helper()
	if got := r.row().Budgets; got != want {
		r.t.Errorf("stored budgets = %+v, want %+v", got, want)
	}
	if got := r.m.Claim().Budgets; got != want {
		r.t.Errorf("live budgets = %+v, want %+v", got, want)
	}
}

func (r *lateReplyRig) wantRunning() {
	r.t.Helper()
	c := r.row()
	if c.State == supervise.StateFailed || c.Failure != "" || c.Budgets.PromptRetires != 0 || len(r.rt.CallsOf("Stop")) != 0 {
		r.t.Errorf("answered failures stopped or retired the worker: state %s, failure %q, budgets %+v, stops %+v",
			c.State, c.Failure, c.Budgets, r.rt.CallsOf("Stop"))
	}
}

func (r *lateReplyRig) wantMark(mark supervise.Delivery, deadline time.Time) {
	r.t.Helper()
	p := r.row().Pending
	if p.MarkedBy != mark.MarkedBy || !p.DeliveredAt.Equal(mark.DeliveredAt) || !p.ConfirmedAt.Equal(mark.ConfirmedAt) {
		r.t.Errorf("newer mark changed: got %q at %s confirmed %s, want %q at %s confirmed %s",
			p.MarkedBy, p.DeliveredAt, p.ConfirmedAt, mark.MarkedBy, mark.DeliveredAt, mark.ConfirmedAt)
	}
	if got, armed := r.clock.deadline(supervise.TimerTurn); !armed || !got.Equal(deadline) {
		r.t.Errorf("newer turn wait = %s, armed %t; want original deadline %s", got, armed, deadline)
	}
}

func TestALateFirstFailureCountsAfterTransportChurn(t *testing.T) {
	for _, kind := range []string{"refusal", "no-turn result"} {
		for _, mode := range []string{"same daemon", "daemon restart", "restart and same-generation reconnect"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				r := newLateReplyRig(t)
				first := r.queue()
				r.reply("refusal", first, r.conn.Sequence())
				second := r.issue(nil)
				r.reply("no-turn result", second, r.conn.Sequence())
				r.wantAccounting(2, 0)
				lost := errors.New("transport lost")
				delayed := r.issue(lost)
				sequence := r.conn.Sequence()
				unresolved := []string{delayed.SendID}
				for range 33 {
					unresolved = append(unresolved, r.issue(lost).SendID)
				}
				if len(slices.Compact(slices.Sorted(slices.Values(unresolved)))) != 34 {
					t.Fatal("the transport churn reused a send identity")
				}
				checkUnresolved := func() {
					t.Helper()
					stored := r.row().Pending.IssuedSends
					missing := 0
					for _, id := range unresolved {
						if !slices.ContainsFunc(stored, func(s supervise.IssuedSend) bool {
							return s.Request == id && s.Generation == r.m.Claim().Generation && !s.Answered
						}) {
							missing++
						}
					}
					if missing != 0 {
						t.Errorf("stored unresolved identities lost %d of 34 committed sends after 33 distinct newer transport failures", missing)
					}
				}
				checkUnresolved()
				r.wantAccounting(2, 0)
				if mode != "same daemon" {
					r.restart()
					checkUnresolved()
				}
				var newer fake.Prompt
				var mark supervise.Delivery
				var due time.Time
				if mode == "restart and same-generation reconnect" {
					r.conn = fake.NewConn()
					r.conns.Register(r.token, r.conn)
					r.handle(supervise.StreamHello{Claim: r.token, Generation: r.m.Claim().Generation})
					newer = r.promptAfter(0)
					mark = *r.row().Pending
					due, _ = r.clock.deadline(supervise.TimerTurn)
				}
				r.reply(kind, delayed, sequence)
				r.wantAccounting(3, 1)
				r.wantBudgets(supervise.Budgets{})
				r.wantRunning()
				if newer.SendID != "" {
					r.wantMark(mark, due)
				} else {
					newer = r.issue(nil)
				}
				r.reply("refusal", newer, r.conn.Sequence())
				r.wantAccounting(4, 1)
				r.restart()
				r.reply(kind, delayed, sequence)
				r.wantAccounting(4, 1)
				r.wantRunning()
			})
		}
	}
}

type lateHeldConn struct {
	*fake.Conn
	sent    chan runtime.Send
	release chan struct{}
}

func (c *lateHeldConn) Prompt(ctx context.Context, sent runtime.Send, text string) error {
	c.sent <- sent
	select {
	case <-c.release:
		return c.Conn.Prompt(ctx, sent, text)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestALateRepliesPreserveTheNewerSend(t *testing.T) {
	for _, kind := range []string{"refusal", "no-turn result"} {
		for _, mode := range []string{"same connection", "same-generation reconnect", "newer send in flight"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				r := newLateReplyRig(t)
				older := r.queue()
				sequence := r.conn.Sequence()
				r.expire()
				r.wantBudgets(supervise.Budgets{PromptFailures: 1})
				if mode == "same-generation reconnect" {
					r.conn = fake.NewConn()
					r.conns.Register(r.token, r.conn)
				}
				if mode == "newer send in flight" {
					held := &lateHeldConn{Conn: r.conn, sent: make(chan runtime.Send, 1), release: make(chan struct{})}
					release := sync.OnceFunc(func() { close(held.release) })
					t.Cleanup(release)
					r.conns.Register(r.token, held)
					r.begin(r.sweepEvent())
					newer := testwait.ReceiveWithin(t, time.Second, "the newer prompt", "the newer send never entered Prompt", held.sent)
					r.begin(replyEvent(r, kind, older, sequence))
					r.wantAccounting(1, 0)
					r.wantBudgets(supervise.Budgets{})
					release()
					r.wait()
					if p := r.row().Pending; p.MarkedBy != newer.ID {
						t.Errorf("the older reply consumed the newer in-flight outcome: mark %q, want %q", p.MarkedBy, newer.ID)
					}
					if _, armed := r.clock.deadline(supervise.TimerTurn); !armed {
						t.Error("the newer in-flight send's acknowledgement armed no turn wait")
					}
					return
				}
				newer := r.issue(nil)
				mark := *r.row().Pending
				due, _ := r.clock.deadline(supervise.TimerTurn)
				r.clock.elapse(time.Second)
				r.reply(kind, older, sequence)
				r.wantAccounting(1, 0)
				r.wantBudgets(supervise.Budgets{})
				r.wantMark(mark, due)
				r.clock.advance(due)
				r.wait()
				r.wantBudgets(supervise.Budgets{PromptFailures: 1})
				r.reply("refusal", newer, r.conn.Sequence())
				r.wantAccounting(2, 0)
				r.wantRunning()
			})
		}
	}
	t.Run("retained replay after restart preserves the newer silent run and wait", func(t *testing.T) {
		r := newLateReplyRig(t)
		older := r.queue()
		r.reply("refusal", older, r.conn.Sequence())
		r.restart()
		r.issue(nil)
		r.expire()
		r.issue(nil)
		mark := *r.row().Pending
		due, _ := r.clock.deadline(supervise.TimerTurn)
		r.clock.elapse(time.Second)
		r.reply("no-turn result", older, r.conn.Sequence())
		r.reply("refusal", older, r.conn.Sequence())
		r.wantAccounting(1, 0)
		r.wantBudgets(supervise.Budgets{PromptFailures: 1})
		r.wantMark(mark, due)
		r.clock.advance(due)
		r.wait()
		r.wantBudgets(supervise.Budgets{PromptFailures: 2})
		r.wantRunning()
	})
	t.Run("real stream first refusal and copied refusal", testLateReplyThroughStream)
	for _, kind := range []string{"completed", "error", "busy"} {
		t.Run("real stream deduped aliases/"+kind, func(t *testing.T) {
			testLateReplyAliasesThroughStream(t, kind)
		})
	}
}

func replyEvent(r *lateReplyRig, kind string, sent fake.Prompt, sequence uint64) supervise.Event {
	if kind == "refusal" {
		return supervise.StreamLateRefusal{Claim: r.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
			Error: lateReplyError, Outcome: runtime.OutcomePromptRefused, ConnSequence: sequence}
	}
	return supervise.StreamPromptResult{Claim: r.token, DeliveryID: sent.DeliveryID, SendID: sent.SendID,
		AgentInvoked: false, Error: lateReplyError, Outcome: runtime.OutcomeNoTurnRun, Generation: r.m.Claim().Generation}
}

func TestLateReplyAccountingCompatibility(t *testing.T) {
	t.Run("busy consumes once across restart without owning the newer send", func(t *testing.T) {
		r := newLateReplyRig(t)
		older := r.queue()
		r.expire()
		r.issue(nil)
		mark := *r.row().Pending
		due, _ := r.clock.deadline(supervise.TimerTurn)
		r.reply("busy", older, r.conn.Sequence())
		r.wantAccounting(0, 0)
		r.wantBudgets(supervise.Budgets{})
		r.wantMark(mark, due)
		if c := r.row(); c.State == supervise.StateWorking {
			t.Error("the older busy answer marked the newer send busy")
		}
		r.reply("refusal", older, r.conn.Sequence())
		r.wantAccounting(0, 0)
		r.restart()
		r.reply("no-turn result", older, r.conn.Sequence())
		r.wantAccounting(0, 0)
	})

	for _, mode := range []string{"no send ID", "never issued", "legacy row", "prior generation refusal", "prior generation result"} {
		t.Run(mode, func(t *testing.T) {
			r := newLateReplyRig(t)
			older := r.queue()
			r.expire()
			switch mode {
			case "legacy row":
				if _, err := r.st.Pool().Exec(r.ctx, `update pending_task_deliveries set answered_failures = jsonb_build_object('delivery', delivery_id, 'failures', 0) where claim_token = $1`, string(r.token)); err != nil {
					t.Fatal(err)
				}
				r.restart()
				if got := r.row().Pending.IssuedSends; len(got) != 0 {
					t.Fatalf("legacy omitted-list row decoded sends %+v", got)
				}
			case "no send ID":
				older.SendID = ""
			case "never issued":
				older.SendID = runtime.NewSend(older.DeliveryID).ID
			case "prior generation refusal", "prior generation result":
				c := r.row()
				c.Generation++
				if _, err := r.st.PutClaim(r.ctx, c); err != nil {
					t.Fatal(err)
				}
				r.restart()
			}
			if mode == "prior generation result" {
				r.handle(supervise.StreamPromptResult{Claim: r.token, DeliveryID: older.DeliveryID, SendID: older.SendID,
					AgentInvoked: false, Outcome: runtime.OutcomeNoTurnRun, Generation: r.m.Claim().Generation - 1})
				r.wantBudgets(supervise.Budgets{PromptFailures: 1})
			} else {
				r.reply("refusal", older, r.conn.Sequence())
				r.wantBudgets(supervise.Budgets{})
			}
			r.wantAccounting(0, 0)
			r.wantRunning()
		})
	}

	t.Run("mixed unresolved and consumption-ordered answered history", func(t *testing.T) {
		r := newLateReplyRig(t)
		r.conn.FailPrompt(errors.New("transport lost"))
		oldest := r.queue()
		unresolved := []fake.Prompt{oldest}
		for range 34 {
			unresolved = append(unresolved, r.issue(errors.New("transport lost")))
		}
		for i := 1; i <= 33; i++ {
			r.reply("no-turn result", unresolved[i], r.conn.Sequence())
		}
		r.reply("refusal", oldest, r.conn.Sequence())
		r.wantAccounting(34, 1)
		stored := r.row().Pending.IssuedSends
		answered := 0
		for _, send := range stored {
			if send.Answered {
				answered++
			}
		}
		if answered != 32 || !slices.ContainsFunc(stored, func(s supervise.IssuedSend) bool { return s.Request == oldest.SendID && s.Answered }) ||
			!slices.ContainsFunc(stored, func(s supervise.IssuedSend) bool { return s.Request == unresolved[34].SendID && !s.Answered }) {
			t.Errorf("stored mixed history = %+v, want 32 consumed IDs including newly consumed oldest and the remaining unresolved ID", stored)
		}
		r.reply("refusal", oldest, r.conn.Sequence())
		r.wantAccounting(34, 1)
		r.restart()
		r.reply("no-turn result", oldest, r.conn.Sequence())
		r.wantAccounting(34, 1)
		newer := r.issue(nil)
		r.expire()
		r.reply("refusal", unresolved[1], r.conn.Sequence())
		r.wantAccounting(34, 1)
		r.wantBudgets(supervise.Budgets{})
		r.reply("refusal", newer, r.conn.Sequence())
		r.wantAccounting(35, 1)
		r.wantRunning()
	})

	t.Run("stored marks remain authoritative and lifecycle identities expire", func(t *testing.T) {
		r := newLateReplyRig(t)
		older := r.queue()
		r.reply("refusal", older, r.conn.Sequence())
		r.restart()
		r.reply("no-turn result", older, r.conn.Sequence())
		r.wantAccounting(1, 0)
		if retired, err := r.m.RetireStoppedTask(r.ctx, phase.Implementing, 71, 0); err != nil || !retired {
			t.Fatalf("retire the old task = %t, %v", retired, err)
		}
		if r.row().Pending != nil {
			t.Fatal("the retired delivery remains stored")
		}
		r.handle(supervise.RequestDeliver{Claim: r.token, ID: "next-task", Task: "the next task", Phase: phase.Implementing, Generation: 72})
		r.reply("refusal", older, r.conn.Sequence())
		r.wantAccounting(0, 0)
		for _, s := range r.row().Pending.IssuedSends {
			if s.Request == older.SendID {
				t.Error("the replaced delivery's identity was written into its replacement")
			}
		}
		c := r.row()
		prior := slices.Clone(c.Pending.IssuedSends)
		c.Generation++
		if _, err := r.st.PutClaim(r.ctx, c); err != nil {
			t.Fatal(err)
		}
		r.restart()
		r.conn.FailPrompt(errors.New("transport lost"))
		r.handle(supervise.StreamHello{Claim: r.token, Generation: c.Generation})
		for _, s := range r.row().Pending.IssuedSends {
			if s.Generation != c.Generation {
				t.Errorf("a delivery write retained prior-generation identity %+v from %+v", s, prior)
			}
		}
		r.wantAccounting(0, 0)
	})
}

type lateReplyShim struct {
	r        *lateReplyRig
	listener *stream.Listener
	conn     runtime.Conn
	socket   net.Conn
	writer   *shimwire.Writer
	frames   chan shimwire.Frame
}

func newLateReplyShim(r *lateReplyRig) *lateReplyShim {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.ctx)
	generation := r.m.Claim().Generation
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(boot string) (claim.Token, uint64, bool, bool, error) {
		return r.token, generation, false, boot == "late-reply-boot", nil
	}, stream.Options{RPCTimeout: time.Second, Log: r.deps.Log})
	if err != nil {
		cancel()
		r.t.Fatal(err)
	}
	socket, err := net.DialTimeout("tcp", strings.TrimPrefix(listener.Addr(), "tcp://"), time.Second)
	if err != nil {
		cancel()
		r.t.Fatal(err)
	}
	s := &lateReplyShim{r: r, listener: listener, socket: socket, writer: shimwire.NewWriter(socket), frames: make(chan shimwire.Frame, 16)}
	r.t.Cleanup(func() {
		socket.Close()
		cancel()
		testwait.Returns(r.t, "the stream listener to close", func() {
			for range listener.Events() {
			}
		})
	})
	s.write(shimwire.Hello2{BootToken: "late-reply-boot"})
	reader := shimwire.NewReader(socket)
	if _, err := reader.ReadLine(); err != nil {
		r.t.Fatal(err)
	}
	hello := testwait.ReceiveWithin(r.t, time.Second, "the real stream hello", "the shim did not register", listener.Events())
	if _, ok := hello.(stream.Hello); !ok {
		r.t.Fatalf("stream registration = %T, want Hello", hello)
	}
	s.conn, err = listener.Await(r.ctx, r.token)
	if err != nil {
		r.t.Fatal(err)
	}
	r.conns.Register(r.token, s.conn)
	go func() {
		defer close(s.frames)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			if negotiation, ok := frame.(shimwire.NegotiateProtocol); ok {
				_ = s.writer.WriteFrame(shimwire.Response{ID: negotiation.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
				continue
			}
			if state, ok := frame.(shimwire.GetState); ok {
				_ = s.writer.WriteFrame(shimwire.Response{ID: state.ID, Command: shimwire.TypeGetState, Success: true,
					Data: []byte(`{"isStreaming":false}`)})
				continue
			}
			s.frames <- frame
		}
	}()
	return s
}

func (s *lateReplyShim) write(frame shimwire.Frame) {
	s.r.t.Helper()
	if err := s.writer.WriteFrame(frame); err != nil {
		s.r.t.Fatal(err)
	}
}

func (s *lateReplyShim) prompt() shimwire.Prompt {
	s.r.t.Helper()
	frame := testwait.ReceiveWithin(s.r.t, time.Second, "the real stream prompt", "the daemon sent no prompt", s.frames)
	prompt, ok := frame.(shimwire.Prompt)
	if !ok {
		s.r.t.Fatalf("the daemon wrote %T, want Prompt", frame)
	}
	return prompt
}

func (s *lateReplyShim) ackPrompt() shimwire.Prompt {
	s.r.t.Helper()
	prompt := s.prompt()
	s.write(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	s.r.wait()
	return prompt
}

func (s *lateReplyShim) dispatchUntilBarrier() []stream.Event {
	s.r.t.Helper()
	s.write(shimwire.ToolExecutionStart{ToolName: "late-reply-barrier", ToolCallID: "barrier"})
	var events []stream.Event
	for {
		ev := testwait.ReceiveWithin(s.r.t, time.Second, "the stream barrier", "the reader did not reach the barrier", s.listener.Events())
		if tool, ok := ev.(stream.ToolStep); ok && tool.CallID == "barrier" {
			return events
		}
		events = append(events, ev)
		switch e := ev.(type) {
		case stream.LateRefusal:
			s.r.handle(supervise.StreamLateRefusal{Claim: e.Claim, DeliveryID: e.DeliveryID, SendID: e.SendID,
				Error: e.Error, Outcome: e.Outcome, Replayed: e.Replayed, Unanswered: e.Unanswered, ConnSequence: e.ConnSequence})
		case stream.PromptResult:
			s.r.handle(supervise.StreamPromptResult{Claim: e.Claim, DeliveryID: e.DeliveryID, SendID: e.SendID,
				AgentInvoked: e.AgentInvoked, Status: e.Status, Error: e.Error, Outcome: e.Outcome, Generation: e.Generation,
				TurnSequence: e.TurnSequence, Retryable: e.Retryable, HTTPStatus: e.HTTPStatus,
				Provider: e.Provider, Model: e.Model, Code: e.Code})
		case stream.TurnStart:
			s.r.handle(supervise.StreamTurnStart{Claim: e.Claim, DeliveryID: e.DeliveryID})
		case stream.TurnEnd:
			s.r.handle(supervise.StreamTurnEnd{Claim: e.Claim})
		default:
			s.r.t.Fatalf("unexpected stream event %T", ev)
		}
	}
}

func testLateReplyThroughStream(t *testing.T) {
	r := newLateReplyRig(t)
	s := newLateReplyShim(r)
	r.begin(supervise.RequestDeliver{Claim: r.token, ID: "late-task", Task: "implement the task", Phase: phase.Implementing, Generation: 71})
	older := s.ackPrompt()
	r.expire()
	r.begin(r.sweepEvent())
	newer := s.ackPrompt()
	mark := *r.row().Pending
	due, _ := r.clock.deadline(supervise.TimerTurn)
	r.clock.elapse(time.Second)
	refusal := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: false, Error: lateReplyError, Code: "provider_refused"}
	}
	s.write(refusal(older.ID))
	events := s.dispatchUntilBarrier()
	if len(events) != 1 {
		t.Errorf("the older first refusal emitted %d events, want one LateRefusal: %+v", len(events), events)
	} else if e, ok := events[0].(stream.LateRefusal); !ok || e.SendID != older.ID || e.DeliveryID != older.DeliveryID || e.ConnSequence != s.conn.Sequence() {
		t.Errorf("the older first refusal lost its wire identity: %+v", events)
	}
	r.wantAccounting(1, 0)
	r.wantBudgets(supervise.Budgets{})
	r.wantMark(mark, due)
	s.write(refusal(older.ID))
	if events := s.dispatchUntilBarrier(); len(events) != 0 {
		t.Errorf("a replay forwarded a second refusal: %+v", events)
	}
	r.wantAccounting(1, 0)
	r.wantMark(mark, due)
	r.clock.advance(due)
	r.wait()
	r.wantBudgets(supervise.Budgets{PromptFailures: 1})
	s.write(refusal(newer.ID))
	s.dispatchUntilBarrier()
	r.wantAccounting(2, 0)
	s.write(refusal(newer.ID))
	s.dispatchUntilBarrier()
	r.wantAccounting(2, 0)
	r.begin(r.sweepEvent())
	normal := s.ackPrompt()
	s.write(shimwire.AgentStart{DeliveryID: normal.DeliveryID})
	s.dispatchUntilBarrier()
	s.write(shimwire.PromptResult{ID: normal.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted, TurnSequence: 1})
	s.dispatchUntilBarrier()
	s.write(shimwire.AgentEnd{})
	s.dispatchUntilBarrier()
	if p := r.row().Pending; p != nil {
		t.Errorf("the real AgentInvoked result did not complete its normal delivery: %+v", p)
	}
	r.wantRunning()
}

func testLateReplyAliasesThroughStream(t *testing.T, kind string) {
	r := newLateReplyRig(t)
	s := newLateReplyShim(r)
	var dedupe shimwire.Dedupe
	r.begin(supervise.RequestDeliver{Claim: r.token, ID: "late-task", Task: "implement the task", Phase: phase.Implementing, Generation: 71})
	original := s.prompt()
	if forward, replies := dedupe.DaemonFrame(original); !forward || len(replies) != 0 {
		t.Fatalf("first physical prompt = forward %t, replies %+v; want forwarded with no local answer", forward, replies)
	}
	ack := shimwire.Response{ID: original.ID, Command: shimwire.TypePrompt, Success: true}
	if replies := dedupe.AgentFrame(ack); len(replies) != 0 {
		t.Fatalf("first acknowledgement copied replies with no aliases: %+v", replies)
	}
	s.write(ack)
	r.wait()
	aliases := []shimwire.Prompt{original}
	for failures := 1; failures <= 2; failures++ {
		r.expire()
		r.wantBudgets(supervise.Budgets{PromptFailures: failures})
		r.begin(r.sweepEvent())
		retry := s.prompt()
		if retry.ID == original.ID || retry.DeliveryID != original.DeliveryID {
			t.Fatalf("retry identity = %+v, want a distinct send of %s", retry, original.DeliveryID)
		}
		forward, replies := dedupe.DaemonFrame(retry)
		if forward || len(replies) != 1 {
			t.Fatalf("retry = forward %t, replies %+v; want one local acknowledgement and no physical prompt", forward, replies)
		}
		if got, ok := replies[0].(shimwire.Response); !ok || got.ID != retry.ID || !got.Success {
			t.Fatalf("retry reply = %+v, want its own successful acknowledgement", replies[0])
		}
		s.write(replies[0])
		r.wait()
		aliases = append(aliases, retry)
	}
	mark := *r.row().Pending
	due, _ := r.clock.deadline(supervise.TimerTurn)
	r.clock.elapse(time.Second)
	result := shimwire.PromptResult{ID: original.ID, Status: shimwire.PromptStatusCompleted}
	if kind != "completed" {
		result.Status = "error"
		result.Error = &shimwire.PromptError{Message: lateReplyError, Provider: "provider", Model: "model",
			HTTPStatus: 529, Retryable: true, Code: "provider_refused"}
		if kind == "busy" {
			result.Error.Code = shimwire.CodeSessionBusy
		}
	}
	copies := dedupe.AgentFrame(result)
	s.write(result)
	s.dispatchUntilBarrier()
	count := 1
	if kind == "busy" {
		count = 0
	}
	r.wantAccounting(count, 0)
	r.wantBudgets(supervise.Budgets{})
	r.wantMark(mark, due)
	if len(copies) != 2 {
		t.Fatalf("no-turn completion produced %d alias results, want both retained retries: %+v", len(copies), copies)
	}
	for i, frame := range copies {
		copied, ok := frame.(shimwire.PromptResult)
		if !ok || copied.ID != aliases[i+1].ID || copied.AgentInvoked {
			t.Fatalf("alias result %d = %+v, want no-turn result for %s", i, frame, aliases[i+1].ID)
		}
		s.write(frame)
		s.dispatchUntilBarrier()
		if kind != "busy" {
			count++
		}
		notices := 0
		if count == 3 {
			notices = 1
		}
		r.wantAccounting(count, notices)
		r.wantBudgets(supervise.Budgets{})
		if i == 0 {
			r.wantMark(mark, due)
		}
	}
	if _, armed := r.clock.deadline(supervise.TimerTurn); armed {
		t.Fatal("the newest alias's own terminal result left its silent-turn deadline armed")
	}
	r.clock.advance(due)
	r.wait()
	r.wantBudgets(supervise.Budgets{})
	for _, prompt := range aliases {
		replay := result
		replay.ID = prompt.ID
		s.write(replay)
	}
	s.dispatchUntilBarrier()
	notices := 1
	if kind == "busy" {
		notices = 0
	}
	r.wantAccounting(count, notices)
	r.wantBudgets(supervise.Budgets{})
	r.wantRunning()
	if kind == "busy" {
		return
	}
	r.begin(r.sweepEvent())
	next := s.prompt()
	if forward, replies := dedupe.DaemonFrame(next); !forward || len(replies) != 0 {
		t.Fatalf("next physical prompt = forward %t, replies %+v; want forwarded after local completion", forward, replies)
	}
	s.write(shimwire.Response{ID: next.ID, Command: shimwire.TypePrompt, Success: true})
	r.wait()
	r.wantAccounting(3, 1)
	r.wantBudgets(supervise.Budgets{})
	r.wantRunning()
}

package supervise

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// lookFence is a test stub for Deps.LookHolds: it holds a single open look and id while the issue
// is out of the workflow, matching record.LookHolds.
type lookFence struct {
	mu         sync.Mutex
	openLook   CheckLook
	openID     string
	inWorkflow bool
}

func (f *lookFence) open(look CheckLook, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openLook, f.openID, f.inWorkflow = look, id, false
}

func (f *lookFence) end() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openLook, f.openID = CheckLook{}, ""
}

func (f *lookFence) enterWorkflow() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inWorkflow = true
}

func (f *lookFence) holds(_ context.Context, _ string, look CheckLook, lookID string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inWorkflow || f.openID == "" || lookID == "" {
		return false, nil
	}
	return look.same(f.openLook) && lookID == f.openID, nil
}

func newLookHarness(t *testing.T, initial Claim) (*harness, *lookFence) {
	t.Helper()
	h := newBareHarness(t)
	h.token = initial.Token
	fence := &lookFence{}
	h.deps.LookHolds = fence.holds
	if err := h.store.PutClaim(h.ctx, initial); err != nil {
		t.Fatalf("seed claim: %v", err)
	}
	if initial.Pending != nil {
		if err := h.store.PutDelivery(h.ctx, initial.Token, *initial.Pending); err != nil {
			t.Fatalf("seed pending delivery: %v", err)
		}
	}
	h.start(initial)
	return h, fence
}

// TestAnEndedLooksTaskGivesWayToTheNextTask holds every row of the state table for a pending
// production-check look task and a newer task or retirement (dispatch://INFRA-3518, D4 and D5).
func TestAnEndedLooksTaskGivesWayToTheNextTask(t *testing.T) {
	t.Parallel()

	opened := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	look1 := CheckLook{Look: 1, OpenedAt: opened}
	look2 := CheckLook{Look: 2, OpenedAt: opened}
	const (
		look1ID = "LOOKID00000000000000000001"
		look2ID = "LOOKID00000000000000000002"
	)
	reqL1 := RequestDeliver{
		Claim: testToken, ID: "outbox:1", Row: 1,
		Task:       "Production check of LEGION-209 (look 1).",
		Generation: 1, CheckLook: look1, LookID: look1ID,
	}
	reqL2 := RequestDeliver{
		Claim: testToken, ID: "outbox:2", Row: 2,
		Task:       "Production check of LEGION-209 (look 2).",
		Generation: 1, CheckLook: look2, LookID: look2ID,
	}

	// setupAckedL1 reaches StateReady, sends and acknowledges L1 so TimerTurn is armed and L1 is
	// outstanding, then moves the fence to look 2 (L1 ended).
	setupAckedL1 := func(t *testing.T) (*harness, *lookFence) {
		t.Helper()
		h, fence := newLookHarness(t, queuedClaim())
		fence.open(look1, look1ID)
		h.reach(StateReady)
		h.must(reqL1)
		h.wantPrompts(1)
		if !h.armed(TimerTurn) {
			t.Fatal("setup: TimerTurn is not armed after L1 acknowledgement")
		}
		if len(h.outstanding()) != 1 || h.outstanding()[0] != reqL1.ID {
			t.Fatalf("setup: outstanding = %v, want [%s]", h.outstanding(), reqL1.ID)
		}
		fence.open(look2, look2ID)
		return h, fence
	}

	rows := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "1 queued never sent replaced by L2 start",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				h.conns.Remove(testToken)
				h.must(reqL1)
				h.wantPrompts(0)

				fence.open(look2, look2ID)
				h.conns.Register(testToken, h.conn)
				h.must(reqL2)

				p := h.pending()
				if p.ID != reqL2.ID || p.CheckLook != look2 || p.LookID != look2ID {
					t.Fatalf("pending = %+v, want L2 (%s)", p, reqL2.ID)
				}
				sent := h.wantPrompts(1)[0]
				if sent.DeliveryID != reqL2.ID || sent.Message != reqL2.Task {
					t.Fatalf("sent = %+v, want L2", sent)
				}
			},
		},
		{
			name: "2 send in flight refuses L2 then retry replaces L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				gated := newGatedConn()
				h.conns.Register(testToken, gated)
				if err := h.m.Handle(h.ctx, reqL1); err != nil {
					t.Fatalf("start L1 send: %v", err)
				}
				waitFor(t, "L1 send", gated.entered)

				fence.open(look2, look2ID)
				// First half: queue retires no ended look's task while its send is in flight, so
				// L2 is refused ErrDeliveryPending and L1 stays pending.
				if err := h.m.Handle(h.ctx, reqL2); !errors.Is(err, ErrDeliveryPending) {
					t.Fatalf("L2 while L1 send is in flight = %v, want ErrDeliveryPending", err)
				}
				if p := h.pending(); p.ID != reqL1.ID {
					t.Fatalf("pending while L1 send is in flight = %+v, want L1 kept", p)
				}

				gated.release <- struct{}{}
				h.m.Wait()

				// Second half: once L1's send is answered, L2's retry replaces L1 as row 3.
				h.conns.Register(testToken, h.conn)
				h.must(reqL2)
				p := h.pending()
				if p.ID != reqL2.ID || p.CheckLook != look2 {
					t.Fatalf("pending after retry = %+v, want L2", p)
				}
				sent := h.wantPrompts(1)[0]
				if sent.DeliveryID != reqL2.ID || sent.Message != reqL2.Task {
					t.Fatalf("sent = %+v, want L2", sent)
				}
			},
		},
		{
			name: "3 acknowledged TimerTurn armed replaced by L2 start",
			run: func(t *testing.T) {
				h, _ := setupAckedL1(t)
				gated := newGatedConn()
				h.conns.Register(testToken, gated)

				if err := h.m.Handle(h.ctx, reqL2); err != nil {
					t.Fatalf("L2 start behind acknowledged ended L1: %v", err)
				}
				gotID := waitFor(t, "L2 send", gated.entered)
				if gotID != reqL2.ID {
					t.Fatalf("sent delivery = %s, want L2 (%s)", gotID, reqL2.ID)
				}
				if p := h.pending(); p.ID != reqL2.ID || p.CheckLook != look2 {
					t.Fatalf("pending = %+v, want L2", p)
				}
				if out := h.outstanding(); len(out) != 0 {
					t.Fatalf("outstanding prompts after L1 retirement = %v, want none", out)
				}
				if h.armed(TimerTurn) {
					t.Fatal("TimerTurn is still armed after L1 retirement")
				}
				gated.release <- struct{}{}
				h.m.Wait()
			},
		},
		{
			name: "4 L2 send busy then L1 late turn confirms nothing then L2 resent",
			run: func(t *testing.T) {
				h, _ := setupAckedL1(t)
				h.conn.SetStreaming(true)
				h.conn.FailPrompt(busyRefusal())

				h.must(reqL2)
				h.wantPrompts(2)
				h.wantState(StateWorking)

				// L1's late turn starts and must confirm nothing.
				h.must(StreamTurnStart{Claim: testToken})
				if p := h.pending(); p.ID != reqL2.ID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending during L1's late turn = %+v, want L2 unconfirmed", p)
				}

				h.conn.FailPrompt(nil)
				h.conn.SetStreaming(false)
				h.mustQuiet(StreamTurnEnd{Claim: testToken})

				sent := h.wantPrompts(3)[2]
				if sent.DeliveryID != reqL2.ID || sent.Message != reqL2.Task {
					t.Fatalf("sent after L1's late turn = %+v, want L2 resent", sent)
				}
			},
		},
		{
			name: "5 L1 late turn during L2 send then busy takes confirmation back",
			run: func(t *testing.T) {
				h, _ := setupAckedL1(t)
				gated := newGatedConn()
				gated.SetStreaming(true)
				gated.FailPrompt(busyRefusal())
				h.conns.Register(testToken, gated)

				if err := h.m.Handle(h.ctx, reqL2); err != nil {
					t.Fatalf("L2 start: %v", err)
				}
				waitFor(t, "L2 send", gated.entered)

				// L1's late turn starts while L2's send is in flight, tentatively confirming L2.
				if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
					t.Fatalf("L1 late turn start: %v", err)
				}
				if p := h.pending(); p.ID != reqL2.ID || p.ConfirmedAt.IsZero() {
					t.Fatalf("pending on turn start during L2 send = %+v, want L2 tentatively confirmed", p)
				}

				// The busy answer takes L2's confirmation back.
				gated.release <- struct{}{}
				h.m.Wait()
				if p := h.pending(); p.ID != reqL2.ID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after busy answer = %+v, want L2 confirmation taken back", p)
				}
				h.wantState(StateWorking)

				// When L1's turn ends, L2 is sent again.
				h.conns.Register(testToken, h.conn)
				h.mustQuiet(StreamTurnEnd{Claim: testToken})
				sent := h.wantPrompts(2)[1]
				if sent.DeliveryID != reqL2.ID || sent.Message != reqL2.Task {
					t.Fatalf("sent after L1's turn = %+v, want L2", sent)
				}
			},
		},
		{
			name: "6 L2 acknowledged then late busy refusal takes L2 back unread and resends",
			run: func(t *testing.T) {
				h, _ := setupAckedL1(t)
				h.must(reqL2)
				h.wantPrompts(2)
				if p := h.pending(); p.ID != reqL2.ID || p.DeliveredAt.IsZero() {
					t.Fatalf("pending after L2 ack = %+v, want L2 marked read", p)
				}

				h.conn.SetStreaming(true)
				h.must(StreamLateRefusal{
					Claim: testToken, DeliveryID: reqL2.ID,
					Outcome: runtime.OutcomeAgentBusy, Error: busyWords,
				})
				p := h.pending()
				if p.ID == reqL2.ID || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() || p.CheckLook != look2 {
					t.Fatalf("pending after L2 late busy refusal = %+v, want L2 taken back unread under rotated id", p)
				}
				h.wantState(StateWorking)

				h.conn.SetStreaming(false)
				h.mustQuiet(StreamTurnEnd{Claim: testToken})
				sent := h.wantPrompts(3)[2]
				if sent.DeliveryID != p.ID || sent.Message != reqL2.Task {
					t.Fatalf("sent after busy turn = %+v, want L2 under rotated id %s", sent, p.ID)
				}
			},
		},
		{
			name: "7 L1 prompt_result after L2 is pending is fenced as stale",
			run: func(t *testing.T) {
				// L2's start replaces L1 as in row 3, which drops L1's outstanding prompts, so L1 is
				// neither pending nor outstanding and its late prompt_result is fenced as stale.
				h, _ := setupAckedL1(t)
				h.must(reqL2)
				h.wantPrompts(2)

				before := h.claim()
				h.must(StreamPromptResult{Claim: testToken, DeliveryID: reqL1.ID, AgentInvoked: true})

				after := h.claim()
				if after.Pending == nil || after.Pending.ID != reqL2.ID || !after.Pending.ConfirmedAt.IsZero() {
					t.Fatalf("pending after stale L1 prompt_result = %+v, want L2 unchanged and unconfirmed", after.Pending)
				}
				if after.ServingCheckLook != before.ServingCheckLook || after.State != before.State {
					t.Fatalf("claim changed on stale L1 prompt_result: before=%+v after=%+v", before, after)
				}
			},
		},
		{
			name: "8 confirmed L1 turn running replaced by L2 sent after turn",
			run: func(t *testing.T) {
				// queue retires a confirmed delivery as served and sends the replacement after the
				// running turn ends.
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				h.must(reqL1)
				h.must(StreamTurnStart{Claim: testToken})
				h.wantState(StateWorking)

				fence.open(look2, look2ID)
				h.must(reqL2)
				if got := h.claim().ServingCheckLook; got != look1 {
					t.Fatalf("ServingCheckLook = %+v, want L1 (%+v)", got, look1)
				}
				if stored := h.store.load(testToken); stored.ServingCheckLook != look1 {
					t.Fatalf("stored ServingCheckLook = %+v, want L1 (%+v)", stored.ServingCheckLook, look1)
				}
				if p := h.pending(); p.ID != reqL2.ID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending during L1's turn = %+v, want L2 unconfirmed", p)
				}
				h.wantPrompts(1)

				h.mustQuiet(StreamTurnEnd{Claim: testToken})
				sent := h.wantPrompts(2)[1]
				if sent.DeliveryID != reqL2.ID || sent.Message != reqL2.Task {
					t.Fatalf("sent after L1's turn = %+v, want L2", sent)
				}
			},
		},
		{
			name: "9 operator suspended claim retire_look then resume sends nothing of L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				h.conns.Remove(testToken)
				h.must(reqL1)
				h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator, Reason: "operator hold"})
				h.wantState(StateSuspended)

				fence.end()
				retired, err := h.m.RetireLookTask(h.ctx, look1, false)
				if err != nil || !retired {
					t.Fatalf("RetireLookTask on suspended claim = %t, %v; want retired", retired, err)
				}
				if p := h.claim().Pending; p != nil {
					t.Fatalf("pending after RetireLookTask = %+v, want nil", p)
				}

				h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
				h.connect()
				h.register()
				h.ready()
				h.wantPrompts(0)
			},
		},
		{
			name: "10 failed claim retire_look then retry and L2 sends only L2",
			run: func(t *testing.T) {
				failed := fixture(StateFailed)
				failed.Failure = "prompt failures ran out"
				failed.Budgets = Budgets{PromptFailures: 3, PromptRetires: 2}
				failed.Pending = &Delivery{
					ID: reqL1.ID, Task: reqL1.Task, Generation: 1,
					CheckLook: look1, LookID: look1ID, QueuedAt: opened,
				}
				h, fence := newLookHarness(t, failed)
				fence.end()

				retired, err := h.m.RetireLookTask(h.ctx, look1, false)
				if err != nil || !retired {
					t.Fatalf("RetireLookTask on failed claim = %t, %v; want retired", retired, err)
				}
				if p := h.claim().Pending; p != nil {
					t.Fatalf("pending after RetireLookTask = %+v, want nil", p)
				}

				fence.open(look2, look2ID)
				h.must(RequestRetry{Claim: testToken, OneAttemptLeft: true})
				h.must(reqL2)
				h.connect()
				h.register()
				h.ready()

				prompts := h.wantPrompts(1)
				if prompts[0].DeliveryID != reqL2.ID || prompts[0].Message != reqL2.Task {
					t.Fatalf("sent after retry = %+v, want L2 alone", prompts[0])
				}
			},
		},
		{
			name: "11 L2 replaced L1 before restart L2 unacknowledged streaming does not take L2",
			run: func(t *testing.T) {
				h, _ := setupAckedL1(t)
				// Disconnect before queuing L2 so L2 replaces L1 without being sent or acknowledged.
				h.conns.Remove(testToken)
				h.must(reqL2)
				if p := h.pending(); p.ID != reqL2.ID || !p.DeliveredAt.IsZero() {
					t.Fatalf("pending before restart = %+v, want unacknowledged L2", p)
				}

				h.restart()
				if _, askFirst := h.marks(); !askFirst {
					t.Fatal("restarted claim has no askFirst armed")
				}
				h.conn.SetStreaming(true)
				h.conn.FailPrompt(busyRefusal())
				h.connect()

				// askFirst must NOT confirm unacknowledged L2; L2 must be sent (and refused busy).
				sent := h.wantPrompts(2)[1]
				if sent.DeliveryID != reqL2.ID || sent.Message != reqL2.Task {
					t.Fatalf("sent after restart = %+v, want L2 sent rather than taken by askFirst", sent)
				}
				if p := h.pending(); p.ID != reqL2.ID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after busy send = %+v, want L2 unconfirmed", p)
				}
			},
		},
		{
			name: "12 issue re-entered workflow phase start replaces queued L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				h.conns.Remove(testToken)
				h.must(reqL1)

				fence.enterWorkflow()
				phaseReq := RequestDeliver{
					Claim: testToken, ID: "outbox:10", Row: 10,
					Task:       "Continue Workflow. Issue: LEGION-209. Phase: testing.",
					Generation: 2, Phase: phase.Testing, Entry: 1,
				}
				h.must(phaseReq)

				p := h.pending()
				if p.ID != phaseReq.ID || p.Phase != phase.Testing || p.Generation != 2 {
					t.Fatalf("pending = %+v, want the new run's phase task", p)
				}
			},
		},
		{
			name: "13 queued L1 whose look ended dropped at ready nothing sent",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateRegistered)
				h.must(reqL1)
				h.wantPrompts(0)

				fence.end()
				h.ready()

				h.wantPrompts(0)
				if p := h.claim().Pending; p != nil {
					t.Fatalf("pending after ready = %+v, want L1 dropped", p)
				}
				if got := h.logs.String(); strings.Contains(got, look1ID) || strings.Contains(got, reqL1.Task) {
					t.Fatalf("drop log leaked look id or task text:\n%s", got)
				}
			},
		},
		{
			name: "14 L1 carries no look id dropped at ready nothing sent",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				// Look 1 is open with a valid look id, but the queued delivery carries none.
				fence.open(look1, look1ID)
				h.reach(StateRegistered)
				h.must(RequestDeliver{
					Claim: testToken, ID: "outbox:old", Row: 1,
					Task:       "Production check of LEGION-209 (older daemon, no look id).",
					Generation: 1, CheckLook: look1,
				})
				h.wantPrompts(0)

				h.ready()

				h.wantPrompts(0)
				if p := h.claim().Pending; p != nil {
					t.Fatalf("pending after ready = %+v, want look task with no id dropped", p)
				}
			},
		},
		{
			name: "15 pending testing task of new run stays and Reported clears budgets",
			run: func(t *testing.T) {
				idle := fixture(StateIdle)
				idle.Budgets = Budgets{PromptFailures: 2, PromptRetires: 1}
				idle.Pending = &Delivery{
					ID: "outbox:20", Task: "Continue Workflow. Issue: LEGION-209. Phase: testing.",
					Generation: 2, Phase: phase.Testing, Entry: 1, QueuedAt: opened,
				}
				h, fence := newLookHarness(t, idle)
				fence.enterWorkflow()

				retired, err := h.m.RetireLookTask(h.ctx, look1, true)
				if err != nil || retired {
					t.Fatalf("RetireLookTask(reported=true) = %t, %v; want not retired, nil", retired, err)
				}
				if p := h.pending(); p.ID != "outbox:20" || p.Phase != phase.Testing || p.Generation != 2 {
					t.Fatalf("pending = %+v, want the new run's testing task kept", p)
				}
				c := h.claim()
				if c.Budgets.PromptFailures != 0 || c.Budgets.PromptRetires != 0 {
					t.Fatalf("budgets = %+v, want PromptFailures=0 and PromptRetires=0", c.Budgets)
				}
				if c.ServingCheckLook != look1 {
					t.Fatalf("ServingCheckLook = %+v, want %+v", c.ServingCheckLook, look1)
				}
				stored := h.store.load(testToken)
				if stored.Budgets.PromptFailures != 0 || stored.Budgets.PromptRetires != 0 || stored.ServingCheckLook != look1 {
					t.Fatalf("stored claim = budgets %+v servingLook %+v, want zero prompt budgets and %+v",
						stored.Budgets, stored.ServingCheckLook, look1)
				}
			},
		},
		{
			name: "16 L1 confirmed stays until turn ends and Reported clears budgets",
			run: func(t *testing.T) {
				// The restored L1 holds its turn's result (Delivery.Ran), so the turn's end
				// retires it: a restored confirmation with no recorded result would wait for that
				// result first.
				working := fixture(StateWorking)
				working.Budgets = Budgets{PromptFailures: 2, PromptRetires: 1}
				working.Pending = &Delivery{
					ID: reqL1.ID, Task: reqL1.Task, Generation: 1,
					CheckLook: look1, LookID: look1ID,
					QueuedAt: opened, DeliveredAt: opened, ConfirmedAt: opened, Ran: true,
				}
				h, fence := newLookHarness(t, working)
				fence.end()

				retired, err := h.m.RetireLookTask(h.ctx, look1, true)
				if err != nil || retired {
					t.Fatalf("RetireLookTask(reported=true) on confirmed L1 = %t, %v; want not retired, nil", retired, err)
				}
				if p := h.pending(); p.ID != reqL1.ID || p.ConfirmedAt.IsZero() {
					t.Fatalf("pending = %+v, want confirmed L1 kept until turn ends", p)
				}
				if b := h.claim().Budgets; b.PromptFailures != 0 || b.PromptRetires != 0 {
					t.Fatalf("budgets = %+v, want PromptFailures=0 and PromptRetires=0", b)
				}

				h.must(StreamTurnEnd{Claim: testToken})
				if p := h.claim().Pending; p != nil {
					t.Fatalf("pending after turn end = %+v, want L1 retired", p)
				}
				if got := h.claim().ServingCheckLook; got != look1 {
					t.Fatalf("ServingCheckLook after turn end = %+v, want %+v", got, look1)
				}
				if stored := h.store.load(testToken); stored.ServingCheckLook != look1 || stored.Budgets.PromptFailures != 0 || stored.Budgets.PromptRetires != 0 {
					t.Fatalf("stored after turn end = look %+v budgets %+v", stored.ServingCheckLook, stored.Budgets)
				}
			},
		},
		{
			name: "17 L1 unconfirmed no send with Reported retired as served TimerTurn disarmed budgets zero",
			run: func(t *testing.T) {
				// Also verify that a report + close (one row with Reported true and one without)
				// ends in the same state in either order (D5).
				for _, order := range []struct {
					name  string
					calls []bool
				}{
					{name: "reported then close", calls: []bool{true, false}},
					{name: "close then reported", calls: []bool{false, true}},
				} {
					t.Run(order.name, func(t *testing.T) {
						ready := fixture(StateReady)
						ready.Pending = nil
						ready.Budgets = Budgets{PromptFailures: 2, PromptRetires: 1}
						h, fence := newLookHarness(t, ready)
						h.conns.Register(testToken, h.conn)
						fence.open(look1, look1ID)
						h.must(reqL1)
						if !h.armed(TimerTurn) {
							t.Fatal("setup: TimerTurn not armed")
						}

						fence.end()
						for i, reported := range order.calls {
							retired, err := h.m.RetireLookTask(h.ctx, look1, reported)
							if err != nil {
								t.Fatalf("call %d (reported=%t): %v", i, reported, err)
							}
							if wantRetired := i == 0; retired != wantRetired {
								t.Fatalf("call %d (reported=%t) retired = %t, want %t", i, reported, retired, wantRetired)
							}
						}

						if p := h.claim().Pending; p != nil {
							t.Fatalf("pending = %+v, want nil", p)
						}
						if h.armed(TimerTurn) {
							t.Fatal("TimerTurn still armed after RetireLookTask")
						}
						if out := h.outstanding(); len(out) != 0 {
							t.Fatalf("outstanding = %v, want none", out)
						}
						c := h.claim()
						if c.ServingCheckLook != look1 {
							t.Fatalf("ServingCheckLook = %+v, want %+v", c.ServingCheckLook, look1)
						}
						if c.Budgets.PromptFailures != 0 || c.Budgets.PromptRetires != 0 {
							t.Fatalf("budgets = %+v, want zero prompt budgets", c.Budgets)
						}
						stored := h.store.load(testToken)
						if stored.Pending != nil || stored.ServingCheckLook != look1 || stored.Budgets.PromptFailures != 0 || stored.Budgets.PromptRetires != 0 {
							t.Fatalf("stored = pending %+v look %+v budgets %+v", stored.Pending, stored.ServingCheckLook, stored.Budgets)
						}
					})
				}
			},
		},
		{
			name: "18 L1 send in flight retire_look returns ErrTaskSending then retry retires L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				gated := newGatedConn()
				h.conns.Register(testToken, gated)
				if err := h.m.Handle(h.ctx, reqL1); err != nil {
					t.Fatalf("start L1 send: %v", err)
				}
				waitFor(t, "L1 send", gated.entered)

				fence.end()
				if retired, err := h.m.RetireLookTask(h.ctx, look1, false); retired || !errors.Is(err, ErrTaskSending) {
					t.Fatalf("RetireLookTask while sending = %t, %v; want false, ErrTaskSending", retired, err)
				}
				if p := h.pending(); p.ID != reqL1.ID {
					t.Fatalf("pending while sending = %+v, want L1 kept", p)
				}

				gated.release <- struct{}{}
				h.m.Wait()

				retired, err := h.m.RetireLookTask(h.ctx, look1, false)
				if err != nil || !retired {
					t.Fatalf("RetireLookTask retry = %t, %v; want true, nil", retired, err)
				}
				if p := h.claim().Pending; p != nil {
					t.Fatalf("pending after retry = %+v, want nil", p)
				}
				if h.armed(TimerTurn) {
					t.Fatal("TimerTurn still armed after RetireLookTask retry")
				}
			},
		},
	}

	for _, row := range rows {
		t.Run(row.name, row.run)
	}
}

// TestAnEndedLookWhoseConfirmationReturnsToDoubtRetiresItsTask holds each row of the state table
// for a production check look's task whose look ended while a confirmation in doubt kept it
// pending. RetireLookTask leaves a confirmed task for its turn's end. A let-go at that end takes a
// confirmation in doubt back (letGo, sendUnproven): one the question a daemon restart leaves made
// on the agent's word, or one a build from the store found with no result recorded. The task is
// then pending and unconfirmed on a suspended or failed claim, and nothing sends it again. The
// decision that let the process go retires it there, once the look fence answers that its look
// ended (settle, lookHolds). A look that still holds, a send in flight, a claim still working or
// idle, and a fence that answers an error each keep the task.
//
// The rows that read the prompt and death counts after an event (R1, R7 and R13) seed them after
// the confirmation and the rebuild, under the machine's lock: PromptFailures 2, PromptRetires 1 and
// Deaths 2, each nonzero and below its limit (testLimits), so the seed alone relaunches and fails
// nothing. Each count is read one field at a time right before the event, and the claim's failure
// text and launch failures are read apart from them.
func TestAnEndedLookWhoseConfirmationReturnsToDoubtRetiresItsTask(t *testing.T) {
	t.Parallel()

	opened := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	look1 := CheckLook{Look: 1, OpenedAt: opened}
	look2 := CheckLook{Look: 2, OpenedAt: opened}
	const (
		look1ID = "LOOKID00000000000000000001"
		look2ID = "LOOKID00000000000000000002"
	)
	reqL1 := RequestDeliver{
		Claim: testToken, ID: "outbox:1", Row: 1,
		Task:       "Production check of LEGION-209 (look 1).",
		Generation: 1, CheckLook: look1, LookID: look1ID,
	}
	reqL2 := RequestDeliver{
		Claim: testToken, ID: "outbox:2", Row: 2,
		Task:       "Production check of LEGION-209 (look 2).",
		Generation: 1, CheckLook: look2, LookID: look2ID,
	}
	const seedPromptFailures, seedPromptRetires, seedDeaths = 2, 1, 2
	const suspendReason = "LEGION-209 left the production check"

	// claimRead is the claim as one reader holds it: the machine's memory or the store's row.
	type claimRead struct {
		where string
		c     Claim
	}
	// both is h's claim in memory and as the store holds it.
	both := func(h *harness) []claimRead {
		h.t.Helper()
		return []claimRead{{"the claim", h.claim()}, {"the stored claim", h.store.load(h.token)}}
	}
	// memory is h's claim in memory alone: a seed is memory's until a write takes it to the store.
	memory := func(h *harness) []claimRead {
		h.t.Helper()
		return []claimRead{{"the claim", h.claim()}}
	}
	// wantCounts is each prompt and death count of each read, one field at a time. The whole
	// Budgets is never compared: LaunchFailures is read apart (wantKept).
	wantCounts := func(h *harness, when string, reads []claimRead, promptFailures, promptRetires, deaths int) {
		h.t.Helper()
		for _, r := range reads {
			if got := r.c.Budgets.PromptFailures; got != promptFailures {
				h.t.Fatalf("%s, %s counts PromptFailures %d, want %d", when, r.where, got, promptFailures)
			}
			if got := r.c.Budgets.PromptRetires; got != promptRetires {
				h.t.Fatalf("%s, %s counts PromptRetires %d, want %d", when, r.where, got, promptRetires)
			}
			if got := r.c.Budgets.Deaths; got != deaths {
				h.t.Fatalf("%s, %s counts Deaths %d, want %d", when, r.where, got, deaths)
			}
		}
	}
	// seed sets the claim's prompt and death counts to the seeds in memory, under the machine's
	// lock with no decision in flight, and reads each field back.
	seed := func(h *harness) {
		h.t.Helper()
		h.m.mu.Lock()
		b := &h.m.claim.Budgets
		b.PromptFailures, b.PromptRetires, b.Deaths = seedPromptFailures, seedPromptRetires, seedDeaths
		h.m.mu.Unlock()
		wantCounts(h, "after the seed", memory(h), seedPromptFailures, seedPromptRetires, seedDeaths)
	}
	// wantKept is the claim's failure text and launch failures as the caller read them, in memory
	// and in the store: a retirement leaves both as it finds them.
	wantKept := func(h *harness, when, failure string, launchFailures int) {
		h.t.Helper()
		for _, r := range both(h) {
			if r.c.Failure != failure {
				h.t.Fatalf("%s, %s carries the failure %q, want %q kept", when, r.where, r.c.Failure, failure)
			}
			if got := r.c.Budgets.LaunchFailures; got != launchFailures {
				h.t.Fatalf("%s, %s counts LaunchFailures %d, want %d kept", when, r.where, got, launchFailures)
			}
		}
	}
	// wantServing is look as the look the claim served, in memory and in the store.
	wantServing := func(h *harness, when string, look CheckLook) {
		h.t.Helper()
		for _, r := range both(h) {
			if r.c.ServingCheckLook != look {
				h.t.Fatalf("%s, %s serves the look %+v, want %+v", when, r.where, r.c.ServingCheckLook, look)
			}
		}
	}
	// wantRetired is the ended look's task retired: the claim holds no task, and the store holds no
	// delivery and retired id. A claim that still holds the task fails naming the task, its id and
	// whether it is confirmed.
	wantRetired := func(h *harness, id, after string) {
		h.t.Helper()
		c := h.claim()
		if p := c.Pending; p != nil {
			confirmation := "unconfirmed"
			if !p.ConfirmedAt.IsZero() {
				confirmation = "confirmed"
			}
			h.t.Fatalf("after %s, the %s claim still holds the ended look's task %s, pending and %s (look %d, look id %q, deaths %d); want it retired: the fence says its look ended and no send of it is in flight",
				after, c.State, p.ID, confirmation, p.CheckLook.Look, p.LookID, c.Budgets.Deaths)
		}
		if stored, held := h.store.delivery(h.token); held || !deliveryRetired(h, id) {
			h.t.Fatalf("after %s, the store holds the delivery %+v (held %t, delivery writes %v); want %s retired",
				after, stored, held, h.store.deliveryLog(), id)
		}
	}
	// wantKeptUnconfirmed is the task kept, unconfirmed, under its own id, in memory and in the
	// store, and never retired.
	wantKeptUnconfirmed := func(h *harness, id, after string) {
		h.t.Helper()
		for _, r := range both(h) {
			if p := r.c.Pending; p == nil || p.ID != id || !p.ConfirmedAt.IsZero() {
				h.t.Fatalf("after %s, %s holds the task %+v; want %s kept unconfirmed", after, r.where, p, id)
			}
		}
		if deliveryRetired(h, id) {
			h.t.Fatalf("after %s, the store retired %s (delivery writes %v); want it kept", after, id, h.store.deliveryLog())
		}
	}
	// wantSuspendedBy is the claim suspended by by.
	wantSuspendedBy := func(h *harness, by SuspendSource) {
		h.t.Helper()
		h.wantState(StateSuspended)
		if got := h.claim().SuspendedBy; got != by {
			h.t.Fatalf("the claim is suspended by %s, want %s", got, by)
		}
	}
	// questioned brings h to deliver's task confirmed by the question a daemon restart leaves
	// (confirmByQuestion), with the doubt of that confirmation standing and no result behind it:
	// the task is sent and acknowledged while its look is open, the daemon restarts with no shim
	// connected, and the shim's hello finds the agent in a turn, which the question takes for the
	// task's on the agent's word. An acknowledged look task is one the question may take
	// (askFirstNeverTakes). The look stays open through the hello, since the hello's send drops the
	// task of a look that ended (pendingDrop) before the question can confirm it.
	questioned := func(h *harness, fence *lookFence, deliver RequestDeliver) {
		h.t.Helper()
		fence.open(deliver.CheckLook, deliver.LookID)
		h.reach(StateReady)
		h.must(deliver)
		if sent := h.wantPrompts(1)[0]; sent.DeliveryID != deliver.ID || sent.Message != deliver.Task {
			h.t.Fatalf("fixture: the task went out as %+v, want %s carrying its task alone", sent, deliver.ID)
		}
		if stored, ok := h.store.delivery(h.token); !ok || stored.ID != deliver.ID || stored.DeliveredAt.IsZero() || !stored.ConfirmedAt.IsZero() {
			h.t.Fatalf("fixture: the stored delivery is %+v (held %t), want %s acknowledged and unconfirmed", stored, ok, deliver.ID)
		}
		restartWithNoShim(h)
		h.conn.SetStreaming(true)
		h.connect()
		h.wantState(StateWorking)
		h.wantPrompts(1)
		if stored := wantStoredConfirmed(h, deliver.ID); stored.Ran {
			h.t.Fatalf("fixture: the stored delivery %+v holds a result, want none behind the question's confirmation", stored)
		}
		h.conn.SetStreaming(false)
		wantDoubtLines(h, AwaitsResultLine, deliver.ID, doubtByQuestion)
	}
	// keptByTheReport is RetireLookTask(look1, true) over look 1's task, confirmed: it answers false
	// and nil, keeps the task confirmed for its turn's end, writes look 1 as the look the claim
	// served and clears the two prompt counts, and leaves Deaths at deaths for a later decision.
	keptByTheReport := func(h *harness, deaths int) {
		h.t.Helper()
		retired, err := h.m.RetireLookTask(h.ctx, look1, true)
		if err != nil || retired {
			h.t.Fatalf("RetireLookTask(look 1, reported) over the confirmed task = %t, %v; want false, nil", retired, err)
		}
		if p := h.pending(); p.ID != reqL1.ID || p.ConfirmedAt.IsZero() {
			h.t.Fatalf("pending after RetireLookTask = %+v, want %s kept confirmed until its turn ends", p, reqL1.ID)
		}
		wantServing(h, "after RetireLookTask", look1)
		wantCounts(h, "after RetireLookTask", both(h), 0, 0, deaths)
	}
	// heldBy is the suspension by by of a claim in a turn, held for the turn's end (holdSuspension,
	// ErrSuspendHeld).
	heldBy := func(by SuspendSource) func(*harness) {
		return func(h *harness) {
			h.t.Helper()
			if err := h.handle(RequestSuspend{Claim: h.token, By: by, Reason: suspendReason}); !errors.Is(err, ErrSuspendHeld) {
				h.t.Fatalf("fixture: the suspension by %s of a claim in a turn answered %v, want it held for the turn's end", by, err)
			}
		}
	}
	// landsAtTheTurnsEnd holds a suspension (hold) and ends the turn with no result of the task's
	// prompt behind it, so the suspension lands at that end (turnEnded, suspendHeldAtEnd) and its
	// let-go takes the confirmation in doubt back (letGo, sendUnproven).
	landsAtTheTurnsEnd := func(h *harness, hold func(*harness), by SuspendSource) {
		h.t.Helper()
		hold(h)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantSuspendedBy(h, by)
	}
	// resumesWithNothingOfLook1 resumes the daemon's suspension by rule and walks the relaunch to
	// ready: no prompt from then on carries look 1's delivery id or task, and the claim holds no
	// task of look 1. It counts no prompts, since the ready may send the daemon's own delivery of
	// the let-go's record (finishReady).
	resumesWithNothingOfLook1 := func(h *harness) {
		h.t.Helper()
		before := len(h.prompts())
		h.must(RequestRuleResume{Claim: h.token, Reason: "LEGION-209 runs in the workflow again"})
		h.relaunched()
		for _, sent := range h.prompts()[before:] {
			if sent.DeliveryID == reqL1.ID || strings.Contains(sent.Message, reqL1.Task) {
				h.t.Fatalf("after the resume the claim was sent %+v, want nothing of look 1's ended task %s", sent, reqL1.ID)
			}
		}
		if p := h.claim().Pending; p != nil && (p.ID == reqL1.ID || p.CheckLook.same(look1)) {
			h.t.Fatalf("after the resume the claim holds %+v, want no task of look 1", p)
		}
	}
	// countReads puts a count in front of fence's answer (Deps.LookHolds), in h's machine and in
	// each machine a restart builds after installation. It counts reads in subsequent decisions.
	// A read while failWith holds an error answers that error in place of the fence's answer. It
	// answers the count and that switch.
	countReads := func(h *harness, fence *lookFence) (reads func() int, failWith func(error)) {
		h.t.Helper()
		var mu sync.Mutex
		count, failing := 0, error(nil)
		holds := func(ctx context.Context, issue string, look CheckLook, lookID string) (bool, error) {
			mu.Lock()
			count++
			err := failing
			mu.Unlock()
			if err != nil {
				return false, err
			}
			return fence.holds(ctx, issue, look, lookID)
		}
		h.deps.LookHolds = holds
		h.m.mu.Lock()
		h.m.deps.LookHolds = holds
		h.m.mu.Unlock()
		reads = func() int {
			mu.Lock()
			defer mu.Unlock()
			return count
		}
		failWith = func(err error) {
			mu.Lock()
			defer mu.Unlock()
			failing = err
		}
		return reads, failWith
	}

	rows := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "R1 question confirmed L1 in doubt reported then daemon suspension at turn end retires L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				questioned(h, fence, reqL1)
				fence.end()

				seed(h)
				before := h.claim()
				keptByTheReport(h, seedDeaths)

				landsAtTheTurnsEnd(h, heldBy(SuspendedByDaemon), SuspendedByDaemon)
				wantRetired(h, reqL1.ID, "the daemon's suspension landed at the end of the turn the question confirmed")
				wantServing(h, "after the retirement", look1)
				wantKept(h, "after the retirement", before.Failure, before.Budgets.LaunchFailures)
				// The turn's end clears Deaths too (turnEnded), so Deaths 0 does not show alone
				// that the retirement ran; the store's retirement above shows it.
				wantCounts(h, "after the retirement", both(h), 0, 0, 0)
				resumesWithNothingOfLook1(h)
			},
		},
		{
			name: "R2 unreported then reported RetireLookTask keeps confirmed L1 then daemon suspension retires L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				questioned(h, fence, reqL1)
				fence.end()

				retired, err := h.m.RetireLookTask(h.ctx, look1, false)
				if err != nil || retired {
					t.Fatalf("RetireLookTask(look 1, unreported) over the confirmed task = %t, %v; want false, nil", retired, err)
				}
				if p := h.pending(); p.ID != reqL1.ID || p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after the unreported RetireLookTask = %+v, want %s kept confirmed", p, reqL1.ID)
				}
				wantServing(h, "after the unreported RetireLookTask", CheckLook{})
				keptByTheReport(h, 0)

				landsAtTheTurnsEnd(h, heldBy(SuspendedByDaemon), SuspendedByDaemon)
				wantRetired(h, reqL1.ID, "the daemon's suspension landed at the end of the turn the question confirmed")
				wantServing(h, "after the retirement", look1)
				wantCounts(h, "after the retirement", both(h), 0, 0, 0)
				resumesWithNothingOfLook1(h)
			},
		},
		{
			name: "R3 L1 whose look holds is kept unconfirmed under its id and sent again on the resume",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				questioned(h, fence, reqL1)

				landsAtTheTurnsEnd(h, heldBy(SuspendedByDaemon), SuspendedByDaemon)
				wantKeptUnconfirmed(h, reqL1.ID, "the daemon's suspension while look 1 holds")

				before := len(h.prompts())
				h.must(RequestRuleResume{Claim: h.token, Reason: "LEGION-209's production check look 1 runs on"})
				h.relaunched()
				wantTaskSentToTheNextProcess(h, reqL1.ID, reqL1.Task, before)
				if sent := h.prompts()[before]; sent.DeliveryID != reqL1.ID {
					t.Fatalf("after the resume the task went out under %s, want its own id %s", sent.DeliveryID, reqL1.ID)
				}
			},
		},
		{
			name: "R4 rebuild confirmed L1 with no result reported then daemon suspension retires L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				if doubt := workingInDoubt(h, reqL1); doubt != reqL1.ID {
					t.Fatalf("fixture: the task in doubt is %s, want L1 (%s)", doubt, reqL1.ID)
				}
				if stored := wantStoredConfirmed(h, reqL1.ID); stored.Ran {
					t.Fatalf("fixture: the stored delivery %+v holds a result, want none behind the rebuilt confirmation", stored)
				}
				wantDoubtLines(h, AwaitsResultLine, reqL1.ID, doubtByRestart)
				fence.end()
				keptByTheReport(h, 0)

				landsAtTheTurnsEnd(h, heldBy(SuspendedByDaemon), SuspendedByDaemon)
				wantRetired(h, reqL1.ID, "the daemon's suspension landed at the end of the turn the rebuild found")
				wantServing(h, "after the retirement", look1)
			},
		},
		{
			name: "R5 operator suspension at turn end retires the ended look L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				questioned(h, fence, reqL1)
				fence.end()
				keptByTheReport(h, 0)

				landsAtTheTurnsEnd(h, holdsTheSuspension, SuspendedByOperator)
				wantRetired(h, reqL1.ID, "the operator's suspension landed at the end of the turn the question confirmed")
				wantServing(h, "after the retirement", look1)
			},
		},
		{
			name: "R6 released suspension at turn end retires the ended look L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				questioned(h, fence, reqL1)
				fence.end()
				keptByTheReport(h, 0)

				landsAtTheTurnsEnd(h, heldBy(SuspendedByReleased), SuspendedByReleased)
				wantRetired(h, reqL1.ID, "the release landed at the end of the turn the question confirmed")
				wantServing(h, "after the retirement", look1)
			},
		},
		{
			name: "R7 death that spends the deaths fails the claim and retires the ended look L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				questioned(h, fence, reqL1)
				fence.end()

				seed(h)
				before := h.claim()
				keptByTheReport(h, seedDeaths)

				// The death takes the task back under a new id (died, interrupted) and counts
				// Deaths from 2 to its limit, 3, so it fails the claim rather than relaunch it
				// (chargeDeath, fail). No turn ends on this path (turnEnded), so Deaths 0 after it
				// is the retirement's.
				mark := len(h.store.deliveryLog())
				at := h.clock.Now()
				h.observe(runtime.Gone)
				h.wantState(StateFailed)
				h.wantFailure(CauseDied, "deaths with work outstanding ran out", at)
				rotated := ""
				for _, write := range h.store.deliveryLog()[mark:] {
					if id, ok := strings.CutPrefix(write, "put "); ok && id != reqL1.ID {
						rotated = id
					}
				}
				if rotated == "" {
					t.Fatalf("fixture: the death wrote no take-back of the task under a new id (delivery writes %v)", h.store.deliveryLog()[mark:])
				}

				wantRetired(h, rotated, "the death that failed the claim")
				failed := h.claim()
				wantKept(h, "after the retirement", failed.Failure, before.Budgets.LaunchFailures)
				if stored := h.store.load(h.token); stored.State != StateFailed || stored.FailureCause != CauseDied {
					t.Fatalf("after the retirement the stored claim is %s with the cause %q, want %s with %q kept",
						stored.State, stored.FailureCause, StateFailed, CauseDied)
				}
				wantServing(h, "after the retirement", look1)
				wantCounts(h, "after the retirement", both(h), 0, 0, 0)
			},
		},
		{
			name: "R8 L1 confirmed with an acknowledged outstanding prompt is retired at turn end as before",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				h.must(reqL1)
				h.wantPrompts(1)
				h.must(StreamTurnStart{Claim: h.token})
				h.wantState(StateWorking)
				wantStoredConfirmed(h, reqL1.ID)
				if out := h.outstanding(); len(out) != 1 || out[0] != reqL1.ID {
					t.Fatalf("fixture: the prompts waiting on a result are %v, want [%s]", out, reqL1.ID)
				}
				fence.end()
				keptByTheReport(h, 0)

				landsAtTheTurnsEnd(h, heldBy(SuspendedByDaemon), SuspendedByDaemon)
				wantRetired(h, reqL1.ID, "the daemon's suspension landed at the end of the turn its prompt started")
				wantServing(h, "after the retirement", look1)
			},
		},
		{
			name: "R9 stored suspended claim with unconfirmed ended L1 retired by settle at the first decision",
			run: func(t *testing.T) {
				suspended := fixture(StateSuspended)
				suspended.SuspendedBy = SuspendedByDaemon
				suspended.Pending = &Delivery{
					ID: reqL1.ID, Task: reqL1.Task, Generation: 1,
					CheckLook: look1, LookID: look1ID, QueuedAt: opened,
				}
				h, _ := newLookHarness(t, suspended)
				h.restart()
				if p := h.pending(); p.ID != reqL1.ID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("fixture: the rebuilt claim holds %+v, want L1 (%s) unconfirmed: a build decides nothing", p, reqL1.ID)
				}
				wantSuspendedBy(h, SuspendedByDaemon)

				h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: suspendReason})
				wantRetired(h, reqL1.ID, "the first decision of the rebuilt suspended claim")
				wantSuspendedBy(h, SuspendedByDaemon)
			},
		},
		{
			name: "R10 working then idle claim with no suspension keeps confirmed L1 and settle reads no fence",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				reads, _ := countReads(h, fence)
				questioned(h, fence, reqL1)
				if reads() == 0 {
					t.Fatal("fixture: the sends of L1 never read the counted fence, so the count reads nothing")
				}
				fence.end()

				// No suspension lands, so no let-go takes the confirmation back: the task stays
				// confirmed and waits for its result (resultPending), the turn's end retires
				// nothing (turnOver), and nothing is sent (sendPending). The decision runs settle
				// in working, before the row, and in idle, after it.
				before := reads()
				keptByTheReport(h, 0)
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.wantState(StateIdle)
				if got := reads(); got != before {
					t.Fatalf("the working and idle decisions read the look fence %d times, want none", got-before)
				}
				if p := h.pending(); p.ID != reqL1.ID || p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after the turn's end = %+v, want L1 (%s) kept confirmed for its result", p, reqL1.ID)
				}
				wantStoredConfirmed(h, reqL1.ID)
				if deliveryRetired(h, reqL1.ID) {
					t.Fatalf("the store retired %s (delivery writes %v), want it kept for its result", reqL1.ID, h.store.deliveryLog())
				}
				h.wantPrompts(1)
			},
		},
		{
			name: "R11 fence error at the suspension keeps L1 then the next decision retires it",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				reads, failWith := countReads(h, fence)
				questioned(h, fence, reqL1)
				fence.end()

				heldBy(SuspendedByDaemon)(h)
				failWith(errBoom)
				if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); !errors.Is(err, errBoom) {
					t.Fatalf("the turn's end that landed the suspension answered %v, want the fence's error: the claim holds a task of a look the fence did not answer for", err)
				}
				wantSuspendedBy(h, SuspendedByDaemon)
				wantKeptUnconfirmed(h, reqL1.ID, "the fence's error")

				failWith(nil)
				before := reads()
				h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: suspendReason})
				wantRetired(h, reqL1.ID, "the next decision once the fence answers")
				if reads() == before {
					t.Fatal("the next decision retired the task with no read of the fence, want it to ask the fence again")
				}
			},
		},
		{
			name: "R12 L2 of a look that holds is kept when look 1 ends and the suspension lands",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				questioned(h, fence, reqL2)

				retired, err := h.m.RetireLookTask(h.ctx, look1, true)
				if err != nil || retired {
					t.Fatalf("RetireLookTask(look 1, reported) over L2's task = %t, %v; want false, nil", retired, err)
				}
				if p := h.pending(); p.ID != reqL2.ID || p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after RetireLookTask of look 1 = %+v, want L2 (%s) kept confirmed", p, reqL2.ID)
				}
				wantServing(h, "after RetireLookTask of look 1", look1)

				landsAtTheTurnsEnd(h, heldBy(SuspendedByDaemon), SuspendedByDaemon)
				wantKeptUnconfirmed(h, reqL2.ID, "the daemon's suspension while look 2 holds")
				if p := h.pending(); p.CheckLook != look2 || p.LookID != look2ID {
					t.Fatalf("pending after the suspension = %+v, want L2 of look 2 (%s)", p, look2ID)
				}
			},
		},
		{
			name: "R13 ready L1 send in flight answers ErrTaskSending then the retry retires L1",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				gated := newGatedConn()
				h.conns.Register(testToken, gated)
				// A check that fails while the send waits at the gate lets the send through when
				// the test ends, so the send's goroutine does not wait at the gate after the test.
				t.Cleanup(func() {
					select {
					case gated.release <- struct{}{}:
					default:
					}
				})
				if err := h.m.Handle(h.ctx, reqL1); err != nil {
					t.Fatalf("start L1 send: %v", err)
				}
				if id := waitFor(t, "L1 send", gated.entered); id != reqL1.ID {
					t.Fatalf("fixture: the gated send carries %s, want L1 (%s)", id, reqL1.ID)
				}
				sendInFlight := func() bool {
					h.m.mu.Lock()
					defer h.m.mu.Unlock()
					return h.m.send != nil && h.m.send.id == reqL1.ID
				}
				if !sendInFlight() {
					t.Fatal("fixture: no send of L1 is in flight while its prompt waits at the gate")
				}
				h.wantState(StateReady)
				if p := h.pending(); p.ID != reqL1.ID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("fixture: pending while L1 is sent = %+v, want L1 (%s) unconfirmed", p, reqL1.ID)
				}

				// The look ends before any suspension, while the send still waits at the gate.
				fence.end()
				seed(h)
				before := h.claim()
				if retired, err := h.m.RetireLookTask(h.ctx, look1, true); retired || !errors.Is(err, ErrTaskSending) {
					t.Fatalf("RetireLookTask(look 1, reported) while L1 is sent = %t, %v; want false, ErrTaskSending", retired, err)
				}
				if p := h.pending(); p.ID != reqL1.ID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending after the refused RetireLookTask = %+v, want L1 (%s) kept unconfirmed", p, reqL1.ID)
				}
				// The guard answers before the reported branch, so nothing of the claim changed.
				after := h.claim()
				if after.ServingCheckLook != before.ServingCheckLook {
					t.Fatalf("after the refused RetireLookTask the claim serves the look %+v, want %+v unchanged", after.ServingCheckLook, before.ServingCheckLook)
				}
				if after.Budgets.LaunchFailures != before.Budgets.LaunchFailures {
					t.Fatalf("after the refused RetireLookTask the claim counts LaunchFailures %d, want %d unchanged", after.Budgets.LaunchFailures, before.Budgets.LaunchFailures)
				}
				wantCounts(h, "after the refused RetireLookTask", memory(h), seedPromptFailures, seedPromptRetires, seedDeaths)

				gated.release <- struct{}{}
				h.settle(h.m)
				if p := h.pending(); p.ID != reqL1.ID || !p.ConfirmedAt.IsZero() {
					t.Fatalf("pending once the send was answered = %+v, want L1 (%s) still unconfirmed", p, reqL1.ID)
				}
				if sendInFlight() {
					t.Fatal("a send of L1 is still in flight once its answer came")
				}

				// Seeded again, so the zero counts after the retry are the retry's own.
				seed(h)
				retired, err := h.m.RetireLookTask(h.ctx, look1, true)
				if err != nil || !retired {
					t.Fatalf("RetireLookTask(look 1, reported) retry = %t, %v; want true, nil", retired, err)
				}
				wantRetired(h, reqL1.ID, "the retry of RetireLookTask")
				if h.armed(TimerTurn) {
					t.Fatal("TimerTurn is still armed after the retry retired L1")
				}
				if out := h.outstanding(); len(out) != 0 {
					t.Fatalf("the prompts waiting on a result after the retry are %v, want none", out)
				}
				wantServing(h, "after the retry", look1)
				wantCounts(h, "after the retry", both(h), 0, 0, 0)
				wantKept(h, "after the retry", before.Failure, before.Budgets.LaunchFailures)
			},
		},
		{
			name: "R14 late prompt_result of the retired L1 is fenced and brings nothing back",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				questioned(h, fence, reqL1)
				fence.end()
				keptByTheReport(h, 0)
				landsAtTheTurnsEnd(h, heldBy(SuspendedByDaemon), SuspendedByDaemon)
				wantRetired(h, reqL1.ID, "the daemon's suspension landed at the end of the turn the question confirmed")

				mark := len(h.store.deliveryLog())
				sent := len(h.prompts())
				h.must(StreamPromptResult{Claim: h.token, DeliveryID: reqL1.ID, AgentInvoked: true})

				wantRetired(h, reqL1.ID, "the late prompt_result of the retired task")
				if writes := h.store.deliveryLog()[mark:]; len(writes) != 0 {
					t.Fatalf("the late prompt_result wrote the deliveries %v, want none: it confirms nothing", writes)
				}
				wantSuspendedBy(h, SuspendedByDaemon)
				wantServing(h, "after the late prompt_result", look1)
				h.wantPrompts(sent)
			},
		},
		{
			name: "R15 ready claim keeps unsent unconfirmed L1 during a message mark and reads no fence",
			run: func(t *testing.T) {
				h, fence := newLookHarness(t, queuedClaim())
				fence.open(look1, look1ID)
				h.reach(StateReady)
				for _, r := range both(h) {
					if p := r.c.Pending; p != nil {
						t.Fatalf("fixture: %s holds %+v before L1 is queued, want no pending task", r.where, p)
					}
				}
				h.conns.Remove(h.token)
				h.must(reqL1)

				wantReadyUnsent := func(after string) {
					t.Helper()
					wantKeptUnconfirmed(h, reqL1.ID, after)
					for _, r := range both(h) {
						if r.c.State != StateReady {
							t.Fatalf("after %s, %s is %s, want %s", after, r.where, r.c.State, StateReady)
						}
						p := r.c.Pending
						if p.Phase != "" {
							t.Fatalf("after %s, %s holds L1 in phase %q, want no phase", after, r.where, p.Phase)
						}
						if p.CheckLook != look1 || p.LookID != look1ID {
							t.Fatalf("after %s, %s holds the task %+v, want L1 of look %+v (%s)", after, r.where, p, look1, look1ID)
						}
						if !p.DeliveredAt.IsZero() {
							t.Fatalf("after %s, %s holds the delivered task %+v, want L1 never sent", after, r.where, p)
						}
					}
					h.m.mu.Lock()
					sending := h.m.send != nil
					h.m.mu.Unlock()
					if sending {
						t.Fatalf("after %s, a send is in flight, want L1 never sent", after)
					}
					h.wantPrompts(0)
				}
				wantReadyUnsent("L1 is queued while its look holds")

				reads, _ := countReads(h, fence)
				before := reads()
				// Ending the fence posts no event; the message mark is the next decision.
				fence.end()
				h.must(MessageMarked{Claim: h.token, At: h.clock.Now()})

				wantReadyUnsent("the message mark while look 1 has ended")
				if got := reads(); got != before {
					t.Fatalf("the ready message-mark decision read the look fence %d times, want none", got-before)
				}
			},
		},
	}

	for _, row := range rows {
		t.Run(row.name, row.run)
	}
}

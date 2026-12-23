package supervise

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// samples is one event of every kind the table distinguishes, by Go type. A Timer is one kind per
// TimerKind.
func samples() map[string][]Event {
	byType := map[string][]Event{
		"RuntimeObservation":    {RuntimeObservation{}},
		"StreamHello":           {StreamHello{}},
		"StreamTurnStart":       {StreamTurnStart{}},
		"StreamTurnEnd":         {StreamTurnEnd{}},
		"ProjectReleaseCleared": {ProjectReleaseCleared{}},
		"StreamPromptResult":    {StreamPromptResult{}},
		"StreamToolStep":        {StreamToolStep{}},
		"StreamAnswered":        {StreamAnswered{}},
		"StreamClosed":          {StreamClosed{}},
		"StreamLateRefusal":     {StreamLateRefusal{}},
		"PromptAcked":           {PromptAcked{}},
		"PromptRefused":         {PromptRefused{}},
		"PodUpdateOpen":         {PodUpdateOpen{}},
		"PodUpdateEnded":        {PodUpdateEnded{}},
		"RoundHoldReleased":     {RoundHoldReleased{}},
		"StalePlugin":           {StalePlugin{}},
		"RecordedDeath":         {RecordedDeath{}},
		"StallBackstop":         {StallBackstop{}},
		"ReviewHeadMoved":       {ReviewHeadMoved{}},
		"TurnPastBound":         {TurnPastBound{}},
		"PodUpdateSignalled":    {PodUpdateSignalled{}},
		"RequestSpawn":          {RequestSpawn{}},
		"RequestRegister":       {RequestRegister{}},
		"RequestReady":          {RequestReady{}},
		"RequestSuspend":        {RequestSuspend{}},
		"RequestResume":         {RequestResume{}},
		"RequestRuleResume":     {RequestRuleResume{}},
		"RequestStop":           {RequestStop{}},
		"RequestTreeClose":      {RequestTreeClose{}},
		"RequestSpawnRetire":    {RequestSpawnRetire{}},
		"RequestIssueClose":     {RequestIssueClose{}},
		"RequestOperatorClose":  {RequestOperatorClose{}},
		"RequestRetry":          {RequestRetry{}},
		"RequestAskedRetry":     {RequestAskedRetry{}},
		"RequestForgetSession":  {RequestForgetSession{}},
		"RequestDeliver":        {RequestDeliver{}},
		"RequestExit":           {RequestExit{}},
		"RequestTurnOutcome":    {RequestTurnOutcome{}},
		"RequestCompact":        {RequestCompact{}},
		"ResumePause":           {ResumePause{}},
		"CompactEnded":          {CompactEnded{}},
		"MessageMarked":         {MessageMarked{}},
		"SignOffMarked":         {SignOffMarked{}},
		"PodSessionTaken":       {PodSessionTaken{}},
	}
	for _, kind := range tableTimers() {
		byType["Timer"] = append(byType["Timer"], Timer{Kind: kind})
	}
	return byType
}

func tableTimers() []TimerKind {
	var timers []TimerKind
	for k := range table {
		if kind, ok := strings.CutPrefix(string(k.kind), string(timerPrefix)); ok && !slices.Contains(timers, TimerKind(kind)) {
			timers = append(timers, TimerKind(kind))
		}
	}
	slices.Sort(timers)
	return timers
}

// A refused spawn can release and retire its own unlaunched claim, but cannot release a claim
// with a locator or one that has left the queue.
func TestASpawnRetireReleasesOnlyAQueuedClaimWithoutALocator(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		state       ClaimState
		withLocator bool
	}{
		{name: "queued without a locator", state: StateQueued},
		{name: "queued with a locator", state: StateQueued, withLocator: true},
		{name: "launching", state: StateLaunching},
		{name: "ready", state: StateReady},
		{name: "idle", state: StateIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queuedClaim()
			if tc.withLocator {
				c.Locator = &runtime.Locator{Claim: c.Token, Runtime: "fake", Incarnation: "existing-process"}
			}
			h := newHarnessOf(t, c)
			h.reach(tc.state)
			before, stored := h.claim(), h.store.load(c.Token)
			err := h.handle(RequestSpawnRetire{Claim: c.Token})
			if tc.state == StateQueued && !tc.withLocator {
				if err != nil {
					t.Fatal(err)
				}
				h.wantState(StateRetired)
				wantReleasedWithNoLocator(t, h, c.Token)
				if got := h.store.load(c.Token).State; got != StateRetired {
					t.Fatalf("stored state = %s, want retired", got)
				}
				return
			}
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.State != tc.state {
				t.Fatalf("the spawn retire returned %v, want RefusedError in %s", err, tc.state)
			}
			h.wantCalls("Release", 0)
			if after := h.claim(); !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused retire changed the claim from %+v to %+v", before, after)
			}
			if after := h.store.load(c.Token); !reflect.DeepEqual(after, stored) {
				t.Fatalf("the refused retire changed the stored claim from %+v to %+v", stored, after)
			}
		})
	}
}

func TestTheTableHasARowOrANamedIgnoreForEveryEventInEveryState(t *testing.T) {
	t.Parallel()
	states := States()
	covered := map[key]bool{}
	for name, events := range samples() {
		for _, ev := range events {
			for _, state := range states {
				k := key{state, kindOf(ev)}
				covered[k] = true
				r, ok := table[k]
				if !ok {
					t.Errorf("%s in %s (kind %q): no row and no named ignore", name, state, k.kind)
					continue
				}
				switch {
				case r.act != nil && r.ignore != "":
					t.Errorf("%s in %s: both a row (%s) and an ignore (%s)", name, state, r.name, r.ignore)
				case r.act == nil && r.ignore == "":
					t.Errorf("%s in %s: neither a row nor a named ignore", name, state)
				case r.act != nil && r.name == "":
					t.Errorf("%s in %s: a row with no name", name, state)
				case r.act == nil && len(r.to) > 0:
					t.Errorf("%s in %s: an ignore that names destination states %v", name, state, r.to)
				}
			}
		}
	}
	for k := range table {
		if !covered[k] {
			t.Errorf("row %s/%s is keyed on a state States does not list or an event kind no sample has", k.state, k.kind)
		}
	}
}

// Two event types keyed on one kind would share every row the table holds for it, which is how an
// event meant to be answered its own way answers as another: the close split is worth nothing if a
// later close can be aliased onto onStop in kindOf. A Timer is the one type that spreads over
// several kinds, by its TimerKind, and each of those is one kind of one type.
func TestNoTwoEventTypesShareAKind(t *testing.T) {
	t.Parallel()
	byKind := map[eventKind]string{}
	for name, events := range samples() {
		for _, ev := range events {
			k := kindOf(ev)
			if k == "" {
				t.Errorf("%s has no kind: kindOf answers nothing for it, so the table cannot key on it", name)
				continue
			}
			if owner, taken := byKind[k]; taken && owner != name {
				t.Errorf("%s and %s are both kind %q: each event type answers its own way, so each takes its own kind", owner, name, k)
			}
			byKind[k] = name
		}
	}
}

// fixture is a claim restored in state with everything an event needs to pass its fences: the
// generation, a recorded session, a locator for the states that have a process, and a pending
// delivery (confirmed while working, as a delivered turn leaves it).
func fixture(state ClaimState) Claim {
	c := queuedClaim()
	c.State = state
	c.Generation = 3
	c.Pending = &Delivery{ID: "delivery-1", Task: "the task", QueuedAt: epoch}
	switch state {
	case StateQueued:
		c.Generation = 0
	case StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle:
		c.Locator = &runtime.Locator{
			Runtime:     runtime.RuntimeTmux,
			Claim:       testToken,
			Incarnation: "4242:77",
			Tmux:        &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
		}
	}
	switch state {
	case StateRegistered, StateReady, StateWorking, StateIdle, StateSuspended, StateFailed, StateRetired:
		c.Session, c.SessionFile = session, sessionFile
	}
	if state == StateWorking {
		c.Pending.DeliveredAt, c.Pending.ConfirmedAt = epoch, epoch
	}
	return c
}

// fenced fills a sample in with the fixture's own generation, incarnation, session, and delivery,
// so that it reaches the table rather than stopping at a fence.
func fenced(ev Event, c Claim) Event {
	switch ev := ev.(type) {
	case RuntimeObservation:
		// A claim with no process can only be told about an incarnation it does not hold.
		ev.Observation.Locator = runtime.Locator{Claim: c.Token, Incarnation: "1:1"}
		if c.Locator != nil {
			ev.Observation.Locator = *c.Locator
		}
		ev.Observation.Kind = runtime.Alive
		return ev
	case StreamHello:
		return StreamHello{Claim: c.Token, Generation: c.Generation}
	case StreamTurnStart:
		return StreamTurnStart{Claim: c.Token}
	case StreamTurnEnd:
		return StreamTurnEnd{Claim: c.Token}
	case StreamPromptResult:
		return StreamPromptResult{Claim: c.Token, DeliveryID: c.Pending.ID, AgentInvoked: true}
	case StreamClosed:
		return StreamClosed{Claim: c.Token}
	case StreamToolStep:
		return StreamToolStep{Claim: c.Token, Tool: "bash", CallID: "toolu_turn1_0",
			ArgsBytes: len(toolArgs), ArgsHash: toolArgsHash(toolArgs)}
	case StreamAnswered:
		// The stream stamps an answer with the generation of the launch whose connection read it.
		return StreamAnswered{Claim: c.Token, Model: "anthropic/claude-sonnet-4-5", Generation: c.Generation}
	case StreamLateRefusal:
		return StreamLateRefusal{Claim: c.Token, DeliveryID: c.Pending.ID, Error: "busy"}
	case PromptAcked:
		return PromptAcked{Claim: c.Token, Generation: c.Generation, DeliveryID: c.Pending.ID}
	case PromptRefused:
		return PromptRefused{Claim: c.Token, Generation: c.Generation, DeliveryID: c.Pending.ID, Err: errBoom}
	case Timer:
		return Timer{Claim: c.Token, Kind: ev.Kind, Generation: c.Generation, Seq: 7777, DeliveryID: c.Pending.ID}
	case StalePlugin:
		return StalePlugin{Claim: c.Token}
	case RecordedDeath:
		return RecordedDeath{Claim: c.Token, Generation: c.Generation}
	case StallBackstop:
		return StallBackstop{Claim: c.Token, Bound: time.Hour, Deadline: epoch.Add(-time.Hour)}
	case ReviewHeadMoved:
		return ReviewHeadMoved{Claim: c.Token, Generation: c.Generation, Head: "head-2"}
	case TurnPastBound:
		return TurnPastBound{Claim: c.Token, Bound: time.Hour, TurnStart: c.LastTurnStart}
	case PodUpdateSignalled:
		return PodUpdateSignalled{Claim: c.Token, Generation: c.Generation, Session: session, Head: "deadbeef"}
	case PodUpdateOpen:
		return PodUpdateOpen{Claim: c.Token, Round: PodRound("a-pod-uid"), Reasons: "image"}
	case PodUpdateEnded:
		return PodUpdateEnded{Claim: c.Token}
	case RoundHoldReleased:
		return RoundHoldReleased{Claim: c.Token, Hold: PodReplacementHold{Incarnation: "an-incarnation", Operation: "an-operation", PodUID: "pod-uid"}}
	case RequestSpawn:
		return RequestSpawn{Claim: c.Token}
	case RequestSpawnRetire:
		return RequestSpawnRetire{Claim: c.Token}
	case RequestRegister:
		return RequestRegister{Claim: c.Token, Generation: c.Generation, Session: session, SessionFile: sessionFile}
	case RequestReady:
		return RequestReady{Claim: c.Token, Generation: c.Generation, Session: session}
	case RequestSuspend:
		return RequestSuspend{Claim: c.Token, By: SuspendedByOperator}
	case RequestResume:
		return RequestResume{Claim: c.Token, By: SuspendedByOperator}
	case RequestRuleResume:
		return RequestRuleResume{Claim: c.Token, Reason: "it owns its issue's phase"}
	case RequestStop:
		return RequestStop{Claim: c.Token, By: SuspendedByOperator}
	case RequestRetry:
		return RequestRetry{Claim: c.Token}
	case RequestAskedRetry:
		return RequestAskedRetry{Claim: c.Token, By: SuspendedByOperator}
	case RequestForgetSession:
		return RequestForgetSession{Claim: c.Token, Session: c.Session, By: SuspendedByOperator}
	case RequestDeliver:
		return RequestDeliver{Claim: c.Token, Task: "another task"}
	case RequestExit:
		return RequestExit{Claim: c.Token, Generation: c.Generation, Session: session, Reason: "done"}
	case ResumePause:
		return ResumePause{Claim: c.Token, Pause: 1}
	case RequestTurnOutcome:
		return RequestTurnOutcome{Claim: c.Token, Generation: c.Generation, Sequence: 1}
	case RequestCompact:
		return RequestCompact{Claim: c.Token}
	case CompactEnded:
		return CompactEnded{Claim: c.Token, Generation: c.Generation, Compacted: true}
	case ProjectReleaseCleared:
		return ProjectReleaseCleared{Claim: c.Token}
	}
	panic("unhandled sample")
}

// Every named ignore does what it says: the claim does not move, nothing is asked of the runtime
// or the agent, nothing is written — and a request the state does not allow is refused, naming
// the state, rather than answered as if it had happened.
func TestEveryNamedIgnoreChangesNothingAndRefusesARequest(t *testing.T) {
	t.Parallel()
	states := States()
	for _, events := range samples() {
		for _, sample := range events {
			for _, state := range states {
				r := table[key{state, kindOf(sample)}]
				if r.ignore == "" {
					continue
				}
				t.Run(string(state)+"/"+string(kindOf(sample)), func(t *testing.T) {
					h := newBareHarness(t)
					c := fixture(state)
					if err := h.store.PutClaim(h.ctx, c); err != nil {
						t.Fatal(err)
					}
					if err := h.store.PutDelivery(h.ctx, c.Token, *c.Pending); err != nil {
						t.Fatal(err)
					}
					h.conns.Register(testToken, h.conn)
					h.start(c)
					ev := fenced(sample, c)
					if timer, ok := ev.(Timer); ok {
						h.m.timers[timer.Kind] = armed{seq: timer.Seq, deliveryID: timer.DeliveryID}
					}
					if end, ok := ev.(CompactEnded); ok {
						// The fence answers an end whose compaction the claim no longer holds
						// before any row sees it (ownsCompaction), so the compaction it names is
						// recorded here, as a timer's arming is.
						h.m.compacting = &compacting{generation: end.Generation, back: c.State}
					}
					before := h.claim()
					puts := len(h.store.history())

					err := h.handle(ev)

					if wantsRefusal(ev) {
						var refused *RefusedError
						if !errors.As(err, &refused) || refused.State != state {
							t.Errorf("refusal = %v, want a RefusedError naming %s", err, state)
						}
					} else if err != nil {
						t.Errorf("ignored event returned %v", err)
					}
					after := h.claim()
					if after.State != before.State || after.Budgets != before.Budgets || after.Generation != before.Generation {
						t.Errorf("claim moved: %+v -> %+v", before, after)
					}
					// An answer reaches its ignore, not the generation fence in front of it
					// (Machine.fence): a stop at the fence changes nothing too, and would pass. A
					// claim with no process stops an observation at its fence by design (fenced), so
					// this holds of the answer alone.
					if _, answer := ev.(StreamAnswered); answer {
						if lines := h.logs.lines("dropped a stale event", "event=StreamAnswered"); len(lines) > 0 {
							t.Errorf("the answer stopped at a fence, not at its ignore: %q", lines)
						}
					}
					if calls := h.rt.Methods(); len(calls) > 0 {
						t.Errorf("asked the runtime %v", calls)
					}
					if prompts := h.conn.Prompts(); len(prompts) > 0 {
						t.Errorf("prompted the agent %+v", prompts)
					}
					if got := len(h.store.history()); got != puts {
						t.Errorf("wrote the claim %d times", got-puts)
					}
				})
			}
		}
	}
}

// The machine holds an action to its row: a row that names where it may leave the claim cannot
// leave it anywhere else, and the error that says so names the row and carries errOutsideRow, by
// which a reader tells that fault from the decision's own answer.
//
//nolint:paralleltest // it changes table, a variable of the whole test binary.
func TestARowCannotMoveTheClaimOutsideTheStatesItNames(t *testing.T) {
	h := newHarness(t)
	k := key{StateQueued, kindOf(RequestSpawn{})}
	saved := table[k]
	t.Cleanup(func() { table[k] = saved })
	table[k] = rule{name: "a rogue row", to: []ClaimState{StateLaunching}, act: func(m *Machine, _ context.Context, _ Event) error {
		m.claim.State = StateWorking
		return nil
	}}

	err := h.handle(RequestSpawn{Claim: testToken})
	if !errors.Is(err, errOutsideRow) || !strings.Contains(err.Error(), "a rogue row") {
		t.Fatalf("a row that moved the claim to working, outside [launching], returned %v, want errOutsideRow naming the row", err)
	}
}

func TestAnEventForAnotherClaimIsAnError(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := claim.Token("legion-LEGION-209-tester")
	for _, ev := range []Event{
		RequestSpawn{Claim: other},
		StreamHello{Claim: other, Generation: 1},
		RuntimeObservation{Observation: runtime.Observation{Locator: runtime.Locator{Claim: other}}},
	} {
		if err := h.handle(ev); err == nil || !strings.Contains(err.Error(), string(other)) {
			t.Errorf("%T for %s handled by %s's machine: %v", ev, other, testToken, err)
		}
	}
	if calls := h.rt.Methods(); len(calls) > 0 {
		t.Errorf("asked the runtime %v", calls)
	}
}

// wantsRefusal is whether an ignored event is a request, which its caller is told was refused.
func wantsRefusal(ev Event) bool {
	switch ev.(type) {
	case RequestSpawn, RequestRegister, RequestReady, RequestSuspend, RequestResume, RequestStop,
		RequestRetry, RequestAskedRetry, RequestForgetSession, RequestDeliver, RequestExit, RequestCompact,
		RequestSpawnRetire,
		RequestTurnOutcome, PodUpdateSignalled:
		return true
	}
	return false
}

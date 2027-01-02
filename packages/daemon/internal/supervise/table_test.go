package supervise

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func samples() map[string][]Event {
	byType := map[string][]Event{
		"RuntimeObservation":    {RuntimeObservation{}},
		"StreamHello":           {StreamHello{}},
		"StreamTurnStart":       {StreamTurnStart{}},
		"StreamTurnEnd":         {StreamTurnEnd{}},
		"ProjectReleaseCleared": {},
		"StreamPromptResult":    {},
		"StreamToolStep":        {},
		"StreamAnswered":        {},
		"StreamClosed":          {},
		"StreamLateRefusal":     {},
		"PromptAcked":           {},
		"PromptRefused":         {PromptRefused{}},
		"PodUpdateOpen":         {PodUpdateOpen{}},
		"PodUpdateEnded":        {PodUpdateEnded{}},
		"RoundHoldReleased":     {RoundHoldReleased{}},
		"RecordedDeath":         {RecordedDeath{}},
		"ReportSettled":         {ReportSettled{}},
		"PodUpdateSignalled":    {PodUpdateSignalled{}},
		"RequestSpawn":          {RequestSpawn{}},
		"RequestRegister":       {RequestRegister{}},
		"RequestReady":          {RequestReady{}},
		"RequestEnd":            {RequestEnd{}},
		"RequestFreshSession":   {RequestFreshSession{}},
		"RequestStop":           {RequestStop{}},
		"RequestTreeClose":      {RequestTreeClose{}},
		"RequestSpawnRetire":    {RequestSpawnRetire{}},
		"RequestIssueClose":     {RequestIssueClose{}},
		"RequestOperatorClose":  {RequestOperatorClose{}},
		"RequestRetry":          {RequestRetry{}},
		"RequestAskedRetry":     {RequestAskedRetry{}},
		"RequestDeliver":        {},
		"RequestExit":           {RequestExit{}},
		"RequestTurnOutcome":    {},
		"RequestCompact":        {RequestCompact{}},
		"ResumePause":           {ResumePause{}},
		"CompactEnded":          {CompactEnded{}},
		"MessageMarked":         {MessageMarked{}},
		"OverMoved":             {OverMoved{}},
		"SignOffMarked":         {SignOffMarked{}},
		"PodSessionTaken":       {PodSessionTaken{}},
		"SessionConflict":       {SessionConflict{}},
		"NewTriesSpent":         {NewTriesSpent{}},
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
				h.wantState(StateQueued)
				wantReleasedWithNoLocator(t, h, c.Token)
				if got := h.store.load(c.Token).State; got != StateQueued {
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

func fixture(state ClaimState) Claim {
	c := queuedClaim()
	c.State = state
	c.Generation = 3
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
	case StateRegistered, StateReady, StateWorking, StateIdle, StateQueued, StateFailed:
		c.Session, c.SessionFile = session, sessionFile
	}
	if state == StateWorking {
	}
	return c
}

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
					if _, err := h.store.PutClaim(h.ctx, c); err != nil {
						t.Fatal(err)
					}
					h.conns.Register(testToken, h.conn)
					h.start(c)
					ev := fenced(sample, c)
					if timer, ok := ev.(Timer); ok {
						h.m.timers[timer.Kind] = armed{seq: timer.Seq}
					}
					if end, ok := ev.(CompactEnded); ok {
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

func wantsRefusal(ev Event) bool {
	switch ev.(type) {
	case RequestSpawn, RequestRegister, RequestReady, RequestEnd, RequestFreshSession, RequestStop,
		RequestRetry, RequestAskedRetry, RequestExit, RequestCompact,
		RequestSpawnRetire,
		PodUpdateSignalled, SessionConflict:
		return true
	}
	return false
}

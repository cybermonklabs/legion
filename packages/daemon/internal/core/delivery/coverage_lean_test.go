package delivery_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
)

// What the generated sequences of the ci depth must reach, so a comparison that passes says
// something: each kind the core emits, and each end of an obligation.
var mustReach = []delivery.EffectKind{
	delivery.EffectRender, delivery.EffectPrepare, delivery.EffectPrompt, delivery.EffectAskState,
	delivery.EffectCompact, delivery.EffectPublish, delivery.EffectTaskStarted, delivery.EffectTaskEnded,
	delivery.EffectInvalidateWork, delivery.EffectAlarm, delivery.EffectOpen, delivery.EffectClose,
	delivery.EffectMoot, delivery.EffectNoticeCarried, delivery.EffectNeed, delivery.EffectNoNeed,
	delivery.EffectReplace, delivery.EffectFail, delivery.EffectProgress, delivery.EffectWork,
	delivery.EffectWaitEnded,
}

// The witness runs more seeds than the comparison: it says that the generator reaches each kind,
// and it costs no Lean call.
func TestGeneratedSequencesReachEachEffect(t *testing.T) {
	l := leancopy.CompareLimits()
	var seen []delivery.EffectKind
	for seed := uint64(1); seed <= 32; seed++ {
		s := delivery.State{}
		for _, e := range leancopy.Generate(120, seed) {
			var effects []delivery.Effect
			s, effects = delivery.Step(l, s, e)
			for _, f := range effects {
				if !slices.Contains(seen, f.Kind) {
					seen = append(seen, f.Kind)
				}
			}
		}
	}
	for _, kind := range mustReach {
		if !slices.Contains(seen, kind) {
			t.Errorf("the generated sequences of seeds 1 to 32 emit no %s", kind)
		}
	}
}

// The two rules of a blocked recipient (doc.go:88-98, notices.go): a notice whose controller is
// blocked goes to the operator, and a publish to a blocked agent is refused. A seed run that reaches
// neither says nothing about them.
func TestGeneratedSequencesReachTheBlockedRecipientRules(t *testing.T) {
	l := delivery.Defaults()
	reached := map[string]bool{
		"a notice to the operator while the controller is blocked": false,
		"a publish refused to a blocked agent":                     false,
	}
	for seed := uint64(1); seed <= 32; seed++ {
		s := delivery.State{}
		for _, e := range leancopy.Generate(120, seed) {
			var effects []delivery.Effect
			s, effects = delivery.Step(l, s, e)
			for _, n := range s.Notices {
				if n.To != "operator" && n.Route == "operator" && blockedController(s) {
					reached["a notice to the operator while the controller is blocked"] = true
				}
			}
			// Where a session is ready and a recipient but blocked, no publish of this step names it.
			for _, x := range s.Sessions {
				if !x.Known || !x.Up || x.Facts.Blocked == "" || x.Launch != x.Facts.Launch || !x.Facts.Ready ||
					!x.Facts.Recipient || len(s.Notices) == 0 {
					continue
				}
				if !slices.ContainsFunc(effects, func(f delivery.Effect) bool {
					return f.Kind == delivery.EffectPublish && f.Publish.Recipient == x.Agent
				}) {
					reached["a publish refused to a blocked agent"] = true
				}
			}
		}
	}
	for rule, ok := range reached {
		if !ok {
			t.Errorf("the generated sequences of seeds 1 to 32 reach no %s", rule)
		}
	}
}

// r9DeliveryRule is one input the compared sequences must reach (R9, R10, and the inputs the
// package documentation lists): hit says whether event e, given to state s, with the answer next
// and fx under limits l, is that input.
type r9DeliveryRule struct {
	name string
	hit  func(l delivery.Limits, s delivery.State, e delivery.Event, next delivery.State, fx []delivery.Effect) bool
}

// r9RunningWithoutEnd is the rule a whole sequence meets: a running report that no later report or
// launch ends.
const r9RunningWithoutEnd = "a background-job report of running that nothing ends by the sequence's end"

// r9Sends says whether fx renders, prepares or prompts agent's task id.
func r9Sends(fx []delivery.Effect, agent, id string) bool {
	return slices.ContainsFunc(fx, func(f delivery.Effect) bool {
		switch f.Kind {
		case delivery.EffectRender:
			return f.Render.Agent == agent && f.Render.Task == id
		case delivery.EffectPrepare:
			return f.Prepare.Agent == agent && f.Prepare.Task == id
		case delivery.EffectPrompt:
			return f.Prompt.Agent == agent && f.Prompt.Task == id
		}
		return false
	})
}

var r9DeliveryRules = []r9DeliveryRule{
	{"an agent_state that answers a pending ask_state",
		func(_ delivery.Limits, s delivery.State, e delivery.Event, _ delivery.State, _ []delivery.Effect) bool {
			return e.Kind == delivery.EventAgentState && slices.ContainsFunc(s.Pending, func(p delivery.Pending) bool {
				return p.ID == e.AgentState.Effect && p.Kind == delivery.EffectAskState
			})
		}},
	{"a tick", func(_ delivery.Limits, _ delivery.State, e delivery.Event, _ delivery.State, _ []delivery.Effect) bool {
		return e.Kind == delivery.EventTick
	}},
	{"a step at a waiting notice's RetryAt that publishes it",
		func(_ delivery.Limits, s delivery.State, e delivery.Event, _ delivery.State, fx []delivery.Effect) bool {
			now := max(s.Now, e.At)
			return slices.ContainsFunc(s.Notices, func(n delivery.Notice) bool {
				return n.Phase == delivery.NoticeWaiting && n.RetryAt != 0 && n.RetryAt == now &&
					slices.ContainsFunc(fx, func(f delivery.Effect) bool {
						return f.Kind == delivery.EffectPublish && f.Publish.Notice == n.ID
					})
			})
		}},
	{"a step at a queued task's SendAt that sends it",
		func(_ delivery.Limits, s delivery.State, e delivery.Event, _ delivery.State, fx []delivery.Effect) bool {
			now := max(s.Now, e.At)
			return slices.ContainsFunc(s.Tasks, func(u delivery.Task) bool {
				return u.Phase == delivery.TaskQueued && u.SendAt != 0 && u.SendAt == now && r9Sends(fx, u.Agent, u.ID)
			})
		}},
	{"a turn that passes its role's stall bound (a non-empty Limits.StallBounds)",
		func(_ delivery.Limits, _ delivery.State, _ delivery.Event, _ delivery.State, fx []delivery.Effect) bool {
			return slices.ContainsFunc(fx, func(f delivery.Effect) bool {
				return f.Kind == delivery.EffectReplace && f.Replace.Reason == "its turn showed no step"
			})
		}},
}

// r9DeliveryReach adds to hits, for each rule, the events of the sequence that meet it, and the
// sequence to r9RunningWithoutEnd when it ends with a running report nothing ended.
func r9DeliveryReach(l delivery.Limits, events []delivery.Event, hits map[string]int) {
	var s delivery.State
	running := map[string]bool{}
	for _, e := range events {
		next, fx := delivery.Step(l, s, e)
		for _, r := range r9DeliveryRules {
			if r.hit(l, s, e, next, fx) {
				hits[r.name]++
			}
		}
		if e.Kind == delivery.EventActivityReported {
			i := slices.IndexFunc(next.Sessions, func(x delivery.Session) bool { return x.Agent == e.Background.Agent })
			if i >= 0 && next.Sessions[i].Launch == e.Background.Launch {
				running[e.Background.Agent] = e.Background.Running
			}
		}
		s = next
	}
	if slices.ContainsFunc(s.Sessions, func(x delivery.Session) bool { return x.Background && running[x.Agent] }) {
		hits[r9RunningWithoutEnd]++
	}
}

// The sequences TestStepAgreesWithLean compares, with its limits, reach each input of R9 and of
// the package documentation that the delivery core takes (R10).
func TestComparedSequencesReachEveryR9Input(t *testing.T) {
	l := leancopy.CompareLimits()
	hits := map[string]int{}
	for _, seed := range seeds {
		r9DeliveryReach(l, leancopy.Generate(120, seed), hits)
	}
	names := []string{r9RunningWithoutEnd}
	for _, r := range r9DeliveryRules {
		names = append(names, r.name)
	}
	for _, name := range names {
		switch {
		case hits[name] == 0 && strings.Contains(name, "StallBounds"):
			t.Errorf("no compared sequence has %s: the comparison's limits, leancopy.CompareLimits(), hold %d stall bounds",
				name, len(l.StallBounds))
		case hits[name] == 0:
			t.Errorf("no compared sequence has %s", name)
		default:
			t.Logf("%d of the compared sequences' events or ends have %s", hits[name], name)
		}
	}
}

// blockedController says whether the project's controller session is known and blocked.
func blockedController(s delivery.State) bool {
	return slices.ContainsFunc(s.Sessions, func(x delivery.Session) bool {
		return x.Known && x.Facts.Controller && x.Facts.Blocked != ""
	})
}

// Each rule of TestComparedSequencesReachEveryR9Input is met by a sequence written for it, so a
// rule that fails says the generator misses a reachable input.
func TestEveryDeliveryR9RuleIsReachable(t *testing.T) {
	l := leancopy.CompareLimits()
	pending := func(l delivery.Limits, evs []delivery.Event, k delivery.EffectKind) core.EffectID {
		var s delivery.State
		for _, e := range evs {
			s, _ = delivery.Step(l, s, e)
		}
		for _, p := range s.Pending {
			if p.Kind == k {
				return p.ID
			}
		}
		t.Fatalf("no %s pending after the witness's events", k)
		return 0
	}
	start := func() []delivery.Event {
		return []delivery.Event{
			delivery.NewUp(1000, delivery.Up{Agent: "worker-a", Launch: 1}),
			delivery.NewFacts(1000, "worker-a", delivery.Facts{Launch: 1, Ready: true, Sendable: true, Recipient: true,
				Owner: "ctl", Owners: []string{"ctl"}, Role: "implementer"}),
		}
	}
	asked := append(start(), delivery.NewRestart(2000))
	asked = append(asked, delivery.NewAgentState(3000, delivery.AgentState{Effect: pending(l, asked, delivery.EffectAskState),
		Obs: delivery.Obs{Conn: 1, Frame: 1}, Streaming: true}))
	retried := append(start(), delivery.NewNoticeReady(2000, delivery.NoticeReady{Notice: "N1", To: "worker-a",
		Issue: "INFRA-1", Cause: "overdue"}))
	retried = append(retried, delivery.NewPublished(3000, pending(l, retried, delivery.EffectPublish), delivery.PublishFailed),
		delivery.NewTick(3000+l.PublishRetry))
	refused := append(start(), delivery.NewTaskReady(2000, delivery.TaskReady{Task: "T1", Agent: "worker-a", Run: "R1",
		Role: "implementer", Assignment: delivery.Assignment{StartAt: true}}))
	refused = append(refused, delivery.NewRendered(2100, delivery.Rendered{Effect: pending(l, refused, delivery.EffectRender),
		Digest: "d"}))
	refused = append(refused, delivery.NewPrepared(2200, delivery.Prepared{Effect: pending(l, refused, delivery.EffectPrepare),
		Obs: delivery.Obs{Conn: 1, Frame: 1}, Outcome: delivery.PrepareRefused}), delivery.NewTick(2200+l.ProbeInterval))
	running := append(start(), delivery.NewActivityReported(2000, delivery.Background{Agent: "worker-a", Launch: 1,
		Running: true}))
	implementer := slices.IndexFunc(l.StallBounds, func(b delivery.RoleBound) bool { return b.Role == "implementer" })
	if implementer < 0 {
		t.Fatal("the compared limits hold no stall bound for the implementer")
	}
	stalled := append(start(), delivery.NewTurnStarted(2000, delivery.Turn{Agent: "worker-a", Launch: 1,
		Obs: delivery.Obs{Conn: 1, Frame: 1}}), delivery.NewTick(2000+l.StallBounds[implementer].Bound))
	for _, c := range []struct {
		rule   string
		events []delivery.Event
	}{
		{r9DeliveryRules[0].name, asked}, {r9DeliveryRules[1].name, retried}, {r9DeliveryRules[2].name, retried},
		{r9DeliveryRules[3].name, refused}, {r9DeliveryRules[4].name, stalled}, {r9RunningWithoutEnd, running},
	} {
		hits := map[string]int{}
		r9DeliveryReach(l, c.events, hits)
		if hits[c.rule] == 0 {
			t.Errorf("the sequence written for %q meets it at no event", c.rule)
			continue
		}
		t.Logf("the sequence written for %q meets it at %d event(s)", c.rule, hits[c.rule])
	}
}

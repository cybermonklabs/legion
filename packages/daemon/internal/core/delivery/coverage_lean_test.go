package delivery_test

import (
	"slices"
	"testing"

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
	l := delivery.Defaults()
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

// blockedController says whether the project's controller session is known and blocked.
func blockedController(s delivery.State) bool {
	return slices.ContainsFunc(s.Sessions, func(x delivery.Session) bool {
		return x.Known && x.Facts.Controller && x.Facts.Blocked != ""
	})
}

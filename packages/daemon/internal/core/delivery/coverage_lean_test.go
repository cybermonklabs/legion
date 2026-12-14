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

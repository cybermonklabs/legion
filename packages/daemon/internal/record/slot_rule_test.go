package record

import (
	"testing"
)

// The daemon starts a P0 issue outside the cap since R10 reached it in cybermonklabs/legion#5488:
// the rule it is built with (MainRule), and the zero rule that names none, start one there.
// before-p0 starts none (StartsNow off), so a P0 issue under it waits for a slot of the cap as any
// issue does.
func TestTheDaemonStartsAP0OutsideTheCapAndBeforeP0DoesNot(t *testing.T) {
	urgent := Issue{Key: "ACME-1", Priority: P0}
	if !MainRule.StartsNow || !MainRule.StartsOutsideCap(urgent) || !(SlotRule{}).StartsOutsideCap(urgent) {
		t.Errorf("the daemon's own rule starts no P0 issue outside the cap (StartsNow %t), and it starts one since cybermonklabs/legion#5488",
			MainRule.StartsNow)
	}
	if rule := beforeP0(); rule.StartsOutsideCap(urgent) {
		t.Errorf("the rule %q starts a P0 issue outside the cap (StartsNow %t), want none", rule.Name, rule.StartsNow)
	}
}

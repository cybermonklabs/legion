package daemon

import "testing"

// TestNrtTrace prints what Envoy saw and what the log says for a few orders.
func TestNrtTrace(t *testing.T) {
	for _, order := range []string{"LSR", "SR", "LSYR", "RSYH", "LSZZR", "LPR", "LSRE"} {
		w := newNrtWorld(t)
		for i := range len(order) {
			w.step(order[i])
		}
		w.settle()
		w.check()
		t.Logf("order %s", order)
		for _, s := range w.envoy.all() {
			t.Logf("  send daemon=%d launch=%d at=%s key=%s taken=%v keptBefore=%v", s.daemon, s.launch, s.at.Format("15:04:05"), s.key, s.taken, s.keptAt != 0)
		}
		for _, line := range w.log.told() {
			t.Logf("  log session=%s launch=%s cause=%q", line.attrs["session"], line.attrs["launch"], line.attrs["cause"])
		}
		for _, f := range w.failures {
			t.Logf("  failure %s: %s", f.kind, f.detail)
		}
	}
}

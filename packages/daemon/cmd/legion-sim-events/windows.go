package main

import (
	"math/big"
	"strings"
	"time"
)

func (v *validator) checkReaderWindows() {
	found := map[string]bool{}
	owner := ""
	for _, l := range v.ledgers {
		for _, c := range l.callers {
			for _, prefix := range []string{"reader-app/reading/", "reader-app/results/"} {
				id := c.s("caller_id")
				if !strings.HasPrefix(id, prefix) {
					continue
				}
				require(c["load_relation"] == "bounded" && l.k.Kind == "app_installation", "reader window %s must be a bounded installation caller", id)
				if owner == "" {
					owner = l.k.ID
				}
				require(owner == l.k.ID, "reader windows name different installations")
				b := asObject(c["bound"], "bound")
				iv := asObject(b["interval"], "interval")
				lo, hi := stamp(iv["start"], "start"), stamp(iv["end"], "end")
				require(lo >= v.h.cohortFrom && hi <= v.h.cohortEnd && lo < hi, "reader window %s lies outside cohort", id)
				require(stamp(strings.TrimPrefix(id, prefix), "reader window suffix") == lo, "reader window id suffix differs from its interval start")
				found[prefix] = true
			}
		}
	}
	require(found["reader-app/reading/"] && found["reader-app/results/"], "target-load background is missing reader-app reading/results windows")
}

func ceilRat(r *big.Rat) *big.Int {
	n := new(big.Int).Quo(r.Num(), r.Denom())
	if !r.IsInt() {
		n.Add(n, big.NewInt(1))
	}
	return n
}
func (v *validator) checkReportedInterval(value any, l *ledger, content, models bool, length int64) {
	p := asObject(value, "reported peak")
	units := rational(p["units_or_bound"], "reported units")
	if p["interval_start"] == nil || p["interval_end"] == nil {
		require(units.Sign() == 0, "positive reported peak has null interval")
		return
	}
	lo, hi := stamp(p["interval_start"], "interval_start"), stamp(p["interval_end"], "interval_end")
	require(hi-lo == length, "reported rolling/reset peak is not a 60-minute interval")
	actual := v.windowMetric(l, lo, hi, content, models)
	require(units.Cmp(new(big.Rat).SetInt(ceilRat(actual.units))) == 0, "reported peak interval does not contain its claimed independently reconstructed units")
}
func (v *validator) checkResetIntervals(value any, l *ledger, models bool) {
	for _, x := range list(value, "reset window peaks") {
		v.checkReportedInterval(x, l, false, models, int64(time.Hour))
	}
}

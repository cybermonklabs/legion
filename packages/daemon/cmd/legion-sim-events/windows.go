package main

import (
	"math/big"
	"strings"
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

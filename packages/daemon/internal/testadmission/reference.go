// Package testadmission shares observation leaves of the admission/reference comparisons.
// It runs the existing simulator; it implements no admission or ranking rule.
package testadmission

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Difference is one issue's unequal slot transition at a checkpoint, counted from zero.
type Difference struct {
	Step             int
	Issue            string
	Actual, Expected string
}

// CompareHolders compares grants and releases, not just the resulting holder sets. Both
// histories have one reading per checkpoint and begin with no holders. No differences are allowed.
func CompareHolders(actual, expected []map[string]bool) []Difference {
	var out []Difference
	for at := range actual {
		var keys []string
		for _, holders := range []map[string]bool{actual[at], expected[at], held(actual, at-1), held(expected, at-1)} {
			for key := range holders {
				if !slices.Contains(keys, key) {
					keys = append(keys, key)
				}
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			got := moveOf(held(actual, at-1)[key], actual[at][key])
			want := moveOf(held(expected, at-1)[key], expected[at][key])
			if got != want {
				out = append(out, Difference{Step: at, Issue: key, Actual: got, Expected: want})
			}
		}
	}
	return out
}

func held(holders []map[string]bool, at int) map[string]bool {
	if at < 0 {
		return nil
	}
	return holders[at]
}

func moveOf(before, after bool) string {
	switch {
	case !before && after:
		return "took one of the cap's slots"
	case before && !after:
		return "gave its slot back"
	}
	return "neither took a slot nor gave one back"
}

// HoldersAt reads half-open slot spans, including a grant and excluding a release at at.
func HoldersAt(result sim.Result, at time.Time) map[string]bool {
	holders := map[string]bool{}
	for key, issue := range result.Issues {
		for _, slot := range issue.Slots {
			if !slot.Taken.After(at) && (slot.Given.IsZero() || slot.Given.After(at)) {
				holders[key] = true
			}
		}
	}
	return holders
}

// Offer copies the pre-decision fields needed to distinguish a new ordinary offer from a
// continuation. Pass.Line is borrowed, so no IssueState or slice of the pass is retained.
type Offer struct {
	At        time.Time
	Key       string
	Slot      bool
	Permitted bool
	Phase     phase.Phase
}

type observedAdmission struct {
	sim.AdmissionRule
	offers *[]Offer
	line   []Offer
}

func (r *observedAdmission) WrappedAdmission() sim.AdmissionRule { return r.AdmissionRule }

func (r *observedAdmission) Pass(p sim.Pass) sim.Decision {
	line := slices.Grow(r.line[:0], len(p.Line))[:len(p.Line)]
	r.line = line
	for at, state := range p.Line {
		line[at] = Offer{At: p.At, Key: state.Key, Permitted: state.Permitted, Phase: state.Phase}
	}
	decision := r.AdmissionRule.Pass(p)
	for _, start := range decision.Start {
		for _, before := range line {
			if before.Key == start.Key {
				before.Slot = start.Slot
				*r.offers = append(*r.offers, before)
				break
			}
		}
	}
	return decision
}

// RunReference observes main/shared-rank/recorded without changing its decisions or lifecycle.
// Decision.Start contains offers, not confirmed grants. Every counted ordinary offer must have
// a matching actual SlotSpan.Taken; a refused or repeated offer fails the observation instead
// of disappearing from the expected order. The returned offers are in global decision order,
// independent of how many passes happen at one instant.
func RunReference(w window.Window) (sim.Result, []Offer, error) {
	var offers []Offer
	rules := sim.NewRegistry()
	for _, err := range []error{
		sim.Register(rules, sim.Admission, sim.Rule[sim.AdmissionRule]{
			Name: "main", Doc: "observe the unchanged live admission reference",
			New: func(sim.Params) (sim.AdmissionRule, error) {
				rule, err := sim.Pick[sim.AdmissionRule](sim.Rules, sim.Admission, record.MainRule.Name)
				return &observedAdmission{AdmissionRule: rule, offers: &offers}, err
			},
		}),
		sim.Register(rules, sim.Priority, sim.Rule[sim.PriorityRule]{
			Name: "shared-rank", Doc: "the existing independent shared rank",
			New: func(sim.Params) (sim.PriorityRule, error) {
				return sim.Pick[sim.PriorityRule](sim.Rules, sim.Priority, "shared-rank")
			},
		}),
		sim.Register(rules, sim.Merge, sim.Rule[sim.MergeRule]{
			Name: "recorded", Doc: "the existing recorded merge rule",
			New: func(sim.Params) (sim.MergeRule, error) {
				return sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, "recorded")
			},
		}),
	} {
		if err != nil {
			return sim.Result{}, nil, err
		}
	}
	result, err := sim.Run(w, sim.Options{Rules: rules, Admission: "main", Priority: "shared-rank",
		Merge: "recorded", InitialPermits: map[string]uint64{}})
	if err != nil {
		return sim.Result{}, nil, err
	}
	type grant struct {
		key string
		at  time.Time
	}
	seen := map[grant]bool{}
	var ordinary []Offer
	for _, offer := range offers {
		if !offer.Slot || offer.Permitted || offer.Phase == phase.AwaitingPerson {
			continue
		}
		id := grant{key: offer.Key, at: offer.At}
		if seen[id] || !slices.ContainsFunc(result.Issues[offer.Key].Slots, func(slot sim.SlotSpan) bool {
			return slot.Taken.Equal(offer.At)
		}) {
			return sim.Result{}, nil, fmt.Errorf("ordinary reference offer %+v has no unique committed slot span", offer)
		}
		seen[id] = true
		ordinary = append(ordinary, offer)
	}
	return result, ordinary, nil
}

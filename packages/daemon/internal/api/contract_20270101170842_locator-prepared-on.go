package api

import "github.com/cybermonklabs/legion/packages/daemon/internal/runtime"

// 20270101170842 locator-prepared-on: the locator of a prepared task start can carry
// `preparedOn` in state, issue-record and operator claim responses. It identifies the
// launcher connection that prepared the start and the time it did so, when known.
// Earlier contracts receive the locator without this field so their strict readers can
// still read the claim. Operator requests without a stated contract omit it as well.
const locatorPreparedOnContract = 20270101170842

func init() {
	registerEntry(contractEntry{
		id: locatorPreparedOnContract, slug: "locator-prepared-on",
		bands: []stateNarrowing{{
			contract: locatorPreparedOnContract, issue: withoutLocatorPreparedOn,
			dropped: "the claim views' locator.preparedOn",
		}},
	})
}

func withoutLocatorPreparedOn(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.Locator = locatorWithoutPreparedOn(view.Locator)
		return view
	})
}

func locatorWithoutPreparedOn(locator *runtime.Locator) *runtime.Locator {
	if locator == nil || locator.PreparedOn == nil {
		return locator
	}
	narrowed := *locator
	narrowed.PreparedOn = nil
	return &narrowed
}

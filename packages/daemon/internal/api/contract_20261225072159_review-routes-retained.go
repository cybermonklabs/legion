package api

// 20261225072159 review-routes-retained: existing plugins can assign and submit reviews while
// their original reviewer attempts still run. Dispatch task reports use their own path.
const reviewRoutesRetainedContract = 20261225072159

func init() {
	registerEntry(contractEntry{id: reviewRoutesRetainedContract, slug: "review-routes-retained"})
}

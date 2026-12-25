package api

// 20261225152557 review-check-states: the state and issue record omit the optional mergeWait
// views of issues and tasks because review rounds wait for Dispatch's check answer at the
// approved head. The response types keep the field for readers of older daemon records.
const reviewCheckStatesContract = 20261225152557

func init() {
	registerEntry(contractEntry{id: reviewCheckStatesContract, slug: "review-check-states"})
}

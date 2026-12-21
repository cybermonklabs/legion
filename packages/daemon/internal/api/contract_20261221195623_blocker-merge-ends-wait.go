package api

// 20261221195623 blocker-merge-ends-wait: readers type the setting as an optional boolean so they
// can read the switch without rejecting a daemon that leaves it off. Older readers pass unknown settings through.
const blockerMergeEndsWaitContract = 20261221195623

func init() {
	registerEntry(contractEntry{
		id: blockerMergeEndsWaitContract, slug: "blocker-merge-ends-wait",
		typedSettings: []TypedSetting{{Key: "blocker_merge_ends_wait", Since: blockerMergeEndsWaitContract}},
	})
}

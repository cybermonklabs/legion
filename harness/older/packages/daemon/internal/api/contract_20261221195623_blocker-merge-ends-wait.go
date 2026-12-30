package api

// 20261221195623 blocker-merge-ends-wait: the state's `settings` carry `blocker_merge_ends_wait`,
// true where the project lets confirmed merges end a `blocked_by` wait and absent while it is off;
// readers type the setting as an optional boolean, so they read the switch without rejecting a
// daemon that leaves it off, and older readers pass unknown settings through.
// The observed view of the route, `GET /legion/v1/state?view=observed` (api.ObservedIssue),
// carries `issues.<key>.generation`, the issue's current generation, and a state event
// (`notifications.legion.<token>.state`) names a new generation as a change of the field
// `generation` (stateevent.FieldGeneration), so Dispatch can tell when a blocker's next change
// began before its first step. No band shapes either for an older caller: Dispatch's decoders are
// the readers of the observed view and of the events, and they ignore an unknown key or change
// field; `packages/contracts/src/legion-api.ts` types the key as optional and the field as a
// positive generation.
const blockerMergeEndsWaitContract = 20261221195623

func init() {
	registerEntry(contractEntry{
		id: blockerMergeEndsWaitContract, slug: "blocker-merge-ends-wait",
		typedSettings: []TypedSetting{{Key: "blocker_merge_ends_wait", Since: blockerMergeEndsWaitContract}},
	})
}

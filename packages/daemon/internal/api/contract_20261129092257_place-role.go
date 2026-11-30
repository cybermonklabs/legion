package api

// 20261129092257 place-role: each issue of `GET /legion/v1/state`, and the record route's issue
// (`GET /legion/v1/issues/{key}/record`), gains `placeRole`, the role of the claim that works its
// task's place, read from the issue's plan rows (record.Issue.PlaceRole): the architect at a step
// whose key is owner or at the retro of a task whose last step of the type implementation is the
// owner's or that has no such step, the step's own role at any other step, and at any other retro
// the role of the task's last step of the type implementation; it is absent on an issue with no
// plan rows, before the first step and at the merge. Why: from this change the owner of a task,
// the issue's own architect, does each step of its plan whose key is owner, whatever its role, and
// is told it with the notice `owner-step`, so the phase alone no longer names who works an issue:
// at an owner's `implementer:owner` step the phase is
// implementing and the claim that works it is the architect's. A reader such as the plugin's
// phase reminder, which arms itself only for the claim that works the issue's place, reads it. A
// caller whose contract (the one it states, else its pod's) is below this entry is served each
// issue without `placeRole` on both routes (the entry's one band, shaping.go's withoutPlaceRole),
// since a plugin of an older release reads an issue as a strict object and would refuse the whole
// body for a key it does not name. `packages/contracts/src/legion-api.ts` mirrors the key on
// `legionIssue`, optional. No route, no request and no other key or value of any answer moves.
//
// placeRoleContract is this entry's id, never a contract number: each build numbers the entry by
// its place in main's merge order (entryNumber), and its band names the entry by this constant,
// so no line moves when another entry merges before it.
const placeRoleContract = 20261129092257

func init() {
	registerEntry(contractEntry{
		id: placeRoleContract, slug: "place-role",
		bands: []stateNarrowing{
			{contract: placeRoleContract, issue: withoutPlaceRole, dropped: "the issues' placeRole"},
		},
	})
}

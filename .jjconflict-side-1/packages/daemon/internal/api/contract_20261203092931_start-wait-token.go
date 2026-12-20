package api

import "slices"

// 20261203092931 start-wait-token: each start of an issue's `startWaitsForPod`, in
// `GET /legion/v1/state` and in `GET /legion/v1/issues/{key}/record`, is an object of its role and
// the token of the claim it acts on, `{role, token}` (api.StartWaitView), one for each role and
// claim, where the list held the role of each start, each role once. A start's claim is the one its
// row names, else the role's own (record.SuperviseRequest.ClaimOf), the claim the outbox starts when the pod is
// replaced; the role alone does not name it, since a second agent of the role, such as
// `implementer-2`, names its own claim (api.ClaimNameInIssue says why). A caller whose contract is
// below this entry's number is served the list as before, the role of each start, each role once
// (the entry's one band, withoutStartWaitTokens in this file): a plugin below it reads the list as
// strings and would refuse the whole state over an object. A caller below the start-waits-for-pod
// entry is served no list, as before (withoutStartWaitsForPod). Why: a reader of the state that
// cannot tell the start of a second agent of a role from the role's own start reads the two as one,
// and the daemon's log alone says which claim each start brings up. The sentence of an issue's
// `why` at `claim_stopped` names its stranded worker as `legion state` names a claim
// (api.ClaimNameInIssue): `its implementer is stranded at failed` for the role's own claim, and the
// token beside the role, `its implementer (claim <token>) is stranded at failed`, for any other
// claim of the role. No plugin parses that sentence, and its key is unchanged, so every contract is
// served it.
//
// startWaitTokenContract is this entry's id, never a contract number: each build numbers the entry
// by its place in main's merge order (entryNumber), and every row below names the entry by this
// constant, so no line moves when another entry merges before it.
const startWaitTokenContract = 20261203092931

func init() {
	registerEntry(contractEntry{
		id: startWaitTokenContract, slug: "start-wait-token",
		bands: []stateNarrowing{
			{contract: startWaitTokenContract, issue: withoutStartWaitTokens,
				dropped: "the claim tokens of the issues' startWaitsForPod, " +
					"served as the roles of its starts, each once"},
		},
	})
}

// withoutStartWaitTokens is the issue whose `startWaitsForPod` is the roles of its starts, each role
// once and in the order of the first start of it, as a caller below startWaitTokenContract reads the
// list: each entry left is written as its role alone (StartWaitView.asRole). An issue whose list is
// empty is returned as it is; otherwise the list is built anew, so the state the source answered is
// left as it was.
func withoutStartWaitTokens(issue Issue) (Issue, bool) {
	if len(issue.StartWaitsForPod) == 0 {
		return issue, false
	}
	roles := make([]StartWaitView, 0, len(issue.StartWaitsForPod))
	for _, start := range issue.StartWaitsForPod {
		named := func(listed StartWaitView) bool { return listed.Role == start.Role }
		if !slices.ContainsFunc(roles, named) {
			roles = append(roles, StartWaitView{Role: start.Role, asRole: true})
		}
	}
	issue.StartWaitsForPod = roles
	return issue, true
}

package api

// 20261215015214 owner-run-requests: plan registration and completion requests gain ownerRunId,
// and completion gains ownerJoinAttempt, which a sub-owner sends and an architect does not. The
// state and record also gain a sub-owner's task (TaskView kind owner, carrying the declared role),
// its worker, its start wait and its stranded claim, waiting wake and pause stop. A caller whose contract is
// below this entry's number is served none of those: no sub-owner task, worker or start wait of an
// issue, and no stranded claim, waiting wake or pause stop of a sub-owner, since its claim-role
// schema predates the sub-owner literal. The daemon logs one line for each claim it leaves out
// (leftAClaimOut). A sub-owner launch also carries LEGION_OWNER_ROLE for its declared role's skills.
const ownerRunRequestsContract = 20261215015214

func init() {
	registerEntry(contractEntry{
		id: ownerRunRequestsContract, slug: "owner-run-requests",
		bands: []stateNarrowing{
			{contract: ownerRunRequestsContract, state: withoutOwnerClaims, issue: withoutOwnerTasks,
				left:    leftOwnerClaims,
				dropped: "the sub-owner tasks, workers and start waits of the issues, and the stranded claims, waiting wakes and pause stops of a sub-owner"},
		},
	})
}

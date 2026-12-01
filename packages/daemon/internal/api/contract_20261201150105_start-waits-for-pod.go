package api

// 20261201150105 start-waits-for-pod: dispatch://INFRA-4333 -- each issue of `GET /legion/v1/state`
// and of `GET /legion/v1/issues/{key}/record` gains `startWaitsForPod`, a list of role names
// (`api.Issue.StartWaitsForPod`, projected from record.Store.StartsWaitingForPod): the roles of the
// issue whose start row waits because the issue's pod was built before the deployment defined them
// (the row's last error begins with pods.StartWaitsForPodPrefix, which the outbox's
// roleWaitsForItsPod writes), each once, in the order their rows were queued. Such a role has no
// claim for the state to show, and its start tries again on its backoff until the pod's update
// round or its release replaces the pod. An issue no such start waits on carries no
// `startWaitsForPod`. Why: without the key a reader of the state sees nothing of such a role, and
// only the daemon's log says why it does not start. A caller whose contract (the one it states,
// else its pod's) is below this entry is served each issue without `startWaitsForPod` on both
// routes (the entry's band, `withoutStartWaitsForPod`), since a reader of an older contract parses
// the issue with a strict schema and would refuse the whole body for a key it does not name. The
// list holds role names, the deployment's own roles among them, which no reader enumerates, so the
// entry adds no enumerated field. `packages/contracts/src/legion-api.ts` mirrors the key on
// `legionIssue`, optional, a list of strings. No route, no request and no other key or value of
// any answer moves.
//
// startWaitsForPodContract is this entry's id, never a contract number: each build numbers the
// entry by its place in main's merge order (entryNumber), and every row below names the entry by
// this constant, so no line moves when another entry merges before it.
const startWaitsForPodContract = 20261201150105

func init() {
	registerEntry(contractEntry{
		id: startWaitsForPodContract, slug: "start-waits-for-pod",
		bands: []stateNarrowing{
			{contract: startWaitsForPodContract, issue: withoutStartWaitsForPod, dropped: "the issues' startWaitsForPod"},
		},
	})
}

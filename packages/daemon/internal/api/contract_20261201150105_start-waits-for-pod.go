package api

// 20261201150105 start-waits-for-pod: dispatch://INFRA-4333 -- each issue of `GET /legion/v1/state`
// and of `GET /legion/v1/issues/{key}/record` gains `startWaitsForPod`, a list of role names
// (`api.Issue.StartWaitsForPod`, projected from record.Store.StartsWaitingForPodSince): the roles of the
// issue whose start row waits because the issue's pod was built before the deployment defined them
// (its outbox row's awaits_pod_since, which RetryOutbox sets when a try of the start ends in that
// wait, runtime.ErrAwaitsPodUpdate, and clears at any other end; pods.StartWaitsForPodSQL), each
// once, in the order their rows were queued. The pod runs no process of such a role yet, and its
// start tries again on its backoff until the pod's update round or its release replaces the pod;
// a role whose claim exists already, a resume's or a retry's, is under `workers` too. The rows
// carry the wait in the column the migration 20261201160224_outbox_awaits_pod adds. An issue no
// such start waits on carries no `startWaitsForPod`. Why: without the key a reader of the state
// cannot tell why such a role does not start, which only the daemon's log says. A caller whose
// contract (the one it states, else its pod's) is below this entry is served each issue without
// `startWaitsForPod` on both routes (the entry's band, `withoutStartWaitsForPod`), since a reader
// of an older contract parses the issue with a strict schema and would refuse the whole body for
// a key it does not name. The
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

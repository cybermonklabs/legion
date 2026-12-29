package api

// 20261227122158 close-wait-in-flight-heads: the close wait of an issue record, and of every issue
// of the state, names the heads an open pull request of the issue still holds, as
// closeWait.inFlight, each with its task, its head and the time it has stood. Such a head is
// neither work no merge holds nor evidence that a merge holds it, so the close waits for it until
// a counted read classifies it; before this entry the daemon held the close for it and named it
// nowhere a reader could see. The key is absent where no head is in flight, no request shape
// moves, and no other key of the close wait changes.
const closeWaitInFlightHeadsContract = 20261227122158

func init() {
	registerEntry(contractEntry{
		id:   closeWaitInFlightHeadsContract,
		slug: "close-wait-in-flight-heads",
		bands: []stateNarrowing{
			{contract: closeWaitInFlightHeadsContract, issue: withoutInFlightHeads,
				dropped: "the issues' closeWait.inFlight"},
		},
	})
}

// withoutInFlightHeads serves a caller below this entry the close wait it read before: a strict
// reader refuses a key it does not name, and the heads still in flight are the only key this entry
// adds. The verifying entry's band takes the whole closeWait for a caller below both.
func withoutInFlightHeads(issue Issue) (Issue, bool) {
	if issue.CloseWait == nil || len(issue.CloseWait.InFlight) == 0 {
		return issue, false
	}
	wait := *issue.CloseWait
	wait.InFlight = nil
	issue.CloseWait = &wait
	return issue, true
}

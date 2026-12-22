package api

// 20261222015927 wait-time-and-id-taken: `POST /legion/v1/claims/wait` takes a `wakeAt` less than
// one minute after the declaration, and one at or before it, both of which it refused
// `WAIT_TOO_SOON` (400). A wake time that has passed is recorded as the worker named it, and its
// deadline is due at once, at the declaration. A `wakeAt` more than 24 hours ahead is still refused
// `WAIT_TOO_FAR`. `POST /legion/v1/claims/wait-news` takes a `waitId` that holds `/`, which it
// refused `WAIT_ID_INVALID` (400) under entry 20261218082831, and ends the wait of the requesting
// claim whose whole id it names and never another claim's: the daemon reads that wait by the claim
// and the id together, and joins a claim and a wait id in no key that could read as another
// claim's. A retro of no phase of the issue's current run (beside the merge, or after the close of
// that run) declares a wait on its own retro run; its wait holds neither the merge nor the close,
// and its time reaches the retro's agent while that run is open. The request and response shapes
// stay the same.
const waitTimeAndIdTakenContract = 20261222015927

func init() {
	registerEntry(contractEntry{id: waitTimeAndIdTakenContract, slug: "wait-time-and-id-taken"})
}

package api

// 20261214075104 plugin-serving-floor: a plugin is stale only below the daemon's serving floor
// (PluginFloor), or above the daemon's own contract, where it was stale at every contract but the
// daemon's own. The floor was this entry's number, and a later release raises it, by naming its own
// entry there, only when it stops serving an older plugin; an entry that adds to the contract
// moves the daemon's contract and not the floor, so it relaunches no running session. A session at
// or above the floor is served as it is: its calls and its registration are answered as a current
// claim's, and its answers are shaped by the contract it speaks. Below the floor every rule of
// entry 20261212205340 stands, and the stale registration's 409 names the floor in its sentence:
// "pi-legion speaks daemon API contract <got>; this daemon requires <want>: the daemon relaunches
// this process onto the current plugin now; a session on a plugin contract below this daemon's
// floor that does not register again is served until the daemon's next task to it, which
// relaunches it". The operator's controller registers and is served on any contract at or above
// the floor too; `legion controller start` still mints a secret only for a plugin at the daemon's
// own contract, since it starts a new session.
//
// The daemon-launched controller found below the floor in a turn keeps that turn and is relaunched
// at its end, as every working session is; out of a turn it is relaunched at once, as before, and
// only then are its calls refused with the stale-caller 409. `claimsToRefresh` counts the same
// claims, now those below the floor.
//
// The wake pacing draws no jitter: a rate a deployment sets lets its wakes out exactly one
// interval apart, so `dueAt` in `wakesWaiting` counts each turn ahead at the interval alone. An
// architect's `catch-up` notice is no longer held on the pacing, and no notice waits behind one:
// `wakesWaiting` names no wake of kind `catch-up` any more, and the notice is published when it
// is due. No key, request or answer changes its shape and no code is added or removed, so
// DaemonAPIFloor does not move: a plugin below this entry reads every answer as it did.
const pluginServingFloorContract = 20261214075104

func init() {
	registerEntry(contractEntry{id: pluginServingFloorContract, slug: "plugin-serving-floor"})
}

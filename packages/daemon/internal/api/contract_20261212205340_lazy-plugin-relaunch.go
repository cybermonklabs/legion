package api

// 20261212205340 lazy-plugin-relaunch: at a new plugin contract the daemon relaunches no idle
// claim at once, so an idle claim on a plugin contract this daemon does not serve (below its floor,
// entry 20261214075104 plugin-serving-floor) is served until the daemon's next task to it, which
// relaunches it onto the current plugin. Its `legion` calls — ready, exit, turn-outcome,
// activity, release-records, owed, ready-for-update, the grants route's claim form and every
// grant-bearing route — are answered as a current claim's are, where a claim out of its turn was
// refused with the stale-caller 409; a ready claim is served the same way. A stale claim is
// refused only while it is registered and not yet ready, and the daemon-launched controller's
// calls are refused only out of a turn, where the daemon relaunches the controller at once; in a
// turn it is served, and relaunched at that turn's end.
//
// A registration on a contract this daemon does not serve is still relaunched at once and
// answered 409, with a new sentence: "pi-legion speaks daemon API contract <got>; this daemon
// requires <want>: the daemon relaunches this process onto the current plugin now; a session on a
// plugin contract below this daemon's floor that does not register again is served until the
// daemon's next task to it, which relaunches it".
//
// `claimsToRefresh` in `GET /legion/v1/state` counts the claims the stale-plugin lane relaunches
// without a task: the daemon-managed controller, and the claims in a turn that began before the
// daemon started or carry a confirmed task. No key, request or answer changes its shape and no
// code is added or removed, so DaemonAPIFloor does not move: a plugin below this entry reads every
// answer it is now served as it read a current claim's.
const lazyPluginRelaunchContract = 20261212205340

func init() {
	registerEntry(contractEntry{id: lazyPluginRelaunchContract, slug: "lazy-plugin-relaunch"})
}

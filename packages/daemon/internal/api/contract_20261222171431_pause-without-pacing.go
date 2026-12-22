package api

// 20261222171431 pause-without-pacing: a resume lets the held work out at once where
// `worker_wakes_per_minute` sets no rate, rather than through a pacing: the pause's gate is the
// supervisor's own and needs no pacer.
//
// `worker_wakes_per_minute` has no default any more: a `legion.yaml` that names no rate loads 0,
// the pacing off, where it loaded 8, so the settings of `GET /legion/v1/state` read
// `worker_wakes_per_minute: 0` for such a file. `worker_wake_burst` keeps its default of 1. No
// key, request or answer changes its shape, and no code is added or removed, so DaemonAPIFloor
// does not move: a plugin below this entry reads the pause's answer and the settings as it did.
const pauseWithoutPacingContract = 20261222171431

func init() {
	registerEntry(contractEntry{id: pauseWithoutPacingContract, slug: "pause-without-pacing"})
}

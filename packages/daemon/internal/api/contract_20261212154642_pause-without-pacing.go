package api

// 20261212154642 pause-without-pacing: a daemon with `worker_wakes_per_minute: 0`, the wake
// pacing off, holds a project pause. `POST /legion/v1/project/pause` and
// `POST /legion/v1/operator/project/pause` answer such a daemon 200 where they answered
// 409 `PAUSE_UNAVAILABLE` naming that setting, and its resume lets the held work out at once
// rather than through a pacing: the pause's gate is the supervisor's own and needs no pacer.
// `PAUSE_UNAVAILABLE` now names one of two settings, `runtime: tmux` and
// `runtime.kubernetes.idle_release.idle_minutes: 0`, and `legion config check` prints
// `pause unavailable: <setting>` for those two alone.
//
// `worker_wakes_per_minute` has no default any more: a `legion.yaml` that names no rate loads 0,
// the pacing off, where it loaded 8, so the settings of `GET /legion/v1/state` read
// `worker_wakes_per_minute: 0` for such a file. `worker_wake_burst` keeps its default of 1. No
// key, request or answer changes its shape, and no code is added or removed, so DaemonAPIFloor
// does not move: a plugin below this entry reads both answers and the settings as it did.
const pauseWithoutPacingContract = 20261212154642

func init() {
	registerEntry(contractEntry{id: pauseWithoutPacingContract, slug: "pause-without-pacing"})
}

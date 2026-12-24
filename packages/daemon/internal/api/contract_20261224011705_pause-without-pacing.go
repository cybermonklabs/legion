package api

// 20261224011705 pause-without-pacing: `worker_wakes_per_minute` has no default any more. A
// `legion.yaml` without the key loads 0, which turns the wake pacing off; before this entry it
// loaded 8. `GET /legion/v1/state` then shows `worker_wakes_per_minute: 0` in its settings.
// `worker_wake_burst` keeps its default of 1.
//
// When the pacing is off, a project resume releases the work the pause held at once. The pause
// holds that work itself and needs no pacing to release it.
//
// No key, request, answer or refusal code changes, so DaemonAPIFloor does not move: a plugin
// whose contract is below this entry's number reads the pause's answer and the settings as before.
const pauseWithoutPacingContract = 20261224011705

func init() {
	registerEntry(contractEntry{id: pauseWithoutPacingContract, slug: "pause-without-pacing"})
}

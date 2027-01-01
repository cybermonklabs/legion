package api

// 20261229230759 kept-volume-limit: `GET /legion/v1/state` gains `keptVolumes`
// (api.KeptVolumesView: `claims`, `limit` and `refusals`), served while the project's microVM
// issue pods keep their volume or one of its issue Sandboxes owns a kept claim: how many of the
// project's issue Sandboxes own a kept claim, read from the daemon's Sandbox store, the configured
// runtime.kubernetes.sandbox.microvm.keep_volume_limit (absent while no limit is set), and how
// many times this daemon process refused a kept volume because the count was at the limit: a new
// issue Sandbox made with a pod-owned disk, or a wait of a launch under codex_issues. The state's
// settings gain that key at `settings.runtime.kubernetes.sandbox.microvm.keep_volume_limit`, a
// nested key no reader types.
// The daemon omits `keptVolumes` for a caller that states a contract below this entry's number
// (withoutKeptVolumes); the band composes with the older bands.
const keptVolumeLimitContract = 20261229230759

func init() {
	registerEntry(contractEntry{
		id:   keptVolumeLimitContract,
		slug: "kept-volume-limit",
		bands: []stateNarrowing{
			{contract: keptVolumeLimitContract, state: withoutKeptVolumes, dropped: "the project's kept volume count"},
		},
	})
}

func withoutKeptVolumes(state State) (State, bool) {
	moved := state.KeptVolumes != nil
	state.KeptVolumes = nil
	return state, moved
}

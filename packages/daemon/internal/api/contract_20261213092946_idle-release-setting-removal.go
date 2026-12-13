package api

// 20261213092946 idle-release-setting-removal: Removes
// settings.runtime.kubernetes.idle_release.idle_minutes because quiet time no longer
// authorizes releasing an issue pod. A caller below this entry receives idle_minutes: 0,
// which preserves its shape without promising an idle release. backstop_minutes stays
// readable and configures the backstop used by project pause and historical recovery.
// The pause-unavailable setting remains a string; idle_minutes no longer prevents pause.
const idleReleaseSettingRemovalContract = 20261213092946

func init() {
	registerEntry(contractEntry{
		id: idleReleaseSettingRemovalContract, slug: "idle-release-setting-removal",
		standIns: []standIn{{contract: idleReleaseSettingRemovalContract, state: withLegacyIdleReleaseSetting}},
	})
}

func withLegacyIdleReleaseSetting(state State) State {
	if state.Settings.Runtime.Kubernetes == nil {
		return state
	}
	block := *state.Settings.Runtime.Kubernetes
	block.IdleRelease.idleMinutesShown = true
	state.Settings.Runtime.Kubernetes = &block
	return state
}

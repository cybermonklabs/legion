package api

// 20261230002413 pi-dispatch-settings: GET /legion/v1/state now includes
// settings.runtime.kubernetes.plugins.pi_dispatch when the daemon has a source
// for Pi Dispatch. Earlier clients ignore the new key. The daemon omits it for
// an older installation where Pi Envoy still carries the command and skills.
const piDispatchSettingsContract = 20261230002413

func init() {
	registerEntry(contractEntry{id: piDispatchSettingsContract, slug: "pi-dispatch-settings"})
}

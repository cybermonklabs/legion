package api

// 20261230002413 pi-dispatch-settings: `GET /legion/v1/state`'s `settings.plugins` gains
// `pi_dispatch`, the pi-dispatch plugin source the daemon installs alongside pi-envoy and
// pi-legion, absent while the project configures none (the field's `omitempty`). The plugin
// reads settings loosely, so a caller of any earlier contract reads the key's absence as it
// reads any setting it was not served, and no stand-in restores it. The worker image's install
// guard now checks for pi-dispatch beside the pair.
const piDispatchSettingsContract = 20261230002413

func init() {
	registerEntry(contractEntry{id: piDispatchSettingsContract, slug: "pi-dispatch-settings"})
}

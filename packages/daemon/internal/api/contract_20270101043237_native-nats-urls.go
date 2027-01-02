package api

// 20270101043237 native-nats-urls: the daemon puts `ENVOY_NATIVE_NATS_URL` in the environment of each
// agent it starts, the controller's included, where its configuration names `native_nats_urls`: the
// NATS servers the agent's Envoy client connects to when the Envoy listener puts its session on the
// native path, joined with commas as `ENVOY_NATS_URL` is. `settings.native_nats_urls` of `GET
// /legion/v1/state` shows the same list, with each URL masked as `settings.nats_urls` masks its own.
// Where the configuration names no such server, the variable is not set, an inherited one is removed,
// and the setting is absent. An agent started before this entry has no such variable; one in a pod is
// started again once the daemon's configuration names a native server. No reader types the setting, and
// no route, request field or other answer key moves. Why: a NATS client may connect to any server of
// its list, so the two paths of an agent's mail can share one list only where one set of servers
// carries both.
const nativeNatsUrlsContract = 20270101043237

func init() {
	registerEntry(contractEntry{id: nativeNatsUrlsContract, slug: "native-nats-urls"})
}

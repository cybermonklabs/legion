package api

// 20261230082657 virtual-vwsd-probe: `legion probe-image --virtual-workspace` checks that
// /opt/lattice/bin/vwsd runs and adds vwsd=runnable before daemon-api-version on its OK line.
// The daemon requires that mark when its probe passes --virtual-workspace, because an older
// worker CLI can confirm the requested daemon API contract without running vwsd.
// An older daemon reads the other marks and the trailing contract as before.
// A probe without that flag needs no mark, including a probe of a separate Block work image.
// vwsd uses the remaining command budget, with the existing no-verdict exit when it expires.
// The preflight verdict keeps its format and matches the daemon's revision and contract.
// The API floor and request and response shapes stay the same.
const virtualVwsdProbeContract = 20261230082657

func init() {
	registerEntry(contractEntry{id: virtualVwsdProbeContract, slug: "virtual-vwsd-probe"})
}

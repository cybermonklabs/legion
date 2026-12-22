package api

// 20261222083901 metrics-exposition: GET /metrics serves the daemon's Prometheus
// catalogue without a credential so an operator can scrape it from the API port.
// It serves text, not a modeled plugin response. No plugin request or answer shape changes.
const metricsExpositionContract = 20261222083901

func init() {
	registerEntry(contractEntry{id: metricsExpositionContract, slug: "metrics-exposition"})
}

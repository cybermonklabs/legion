//go:build cgo

package main

// censusFlow prints the census of the flow once the scan is done (see debugCensus in sinks.go).
func censusFlow(flow *goFlow) {
	debugCensus(flow, "final", true)
}

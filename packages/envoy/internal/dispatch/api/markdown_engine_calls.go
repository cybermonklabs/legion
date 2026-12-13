package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/metrics"
)

// markdownEngineCallsMetric counts every call the process has sent the Markdown engine, of every
// op (mdengine.Engine.Calls), so a reader of /metrics around a request learns whether that
// request's path calls the engine and how often. The registry holds no counter whose value a
// function reads, so this is a gauge read at each scrape. Its value only rises while the process
// runs, and a rate over it reads as a counter's would.
const markdownEngineCallsMetric = "envoy_dispatch_markdown_engine_calls"

// registerMarkdownEngineCalls adds markdownEngineCallsMetric to registry. A build without cgo,
// which holds no engine, writes no sample: the series is absent rather than a count of calls no
// engine took. Reading it makes no isolate (mdengine.New). A nil registry registers nothing.
func registerMarkdownEngineCalls(registry *metrics.Registry) {
	if registry == nil {
		return
	}
	registry.NewOptionalGaugeFunc(markdownEngineCallsMetric,
		"Calls this process has sent the Markdown engine since it started, of every op: reads, writes and the rest",
		func() (int64, bool) {
			engine, err := mdengine.Shared()
			if err != nil {
				return 0, false
			}
			return int64(engine.Calls()), true
		})
}

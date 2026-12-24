package api

// 20261223134900 evidence-wait-signals: A2 waits can name a review round or
// evidence record by ID. A matching change after declaration wakes the wait.
// An unsupported predicate or invalid selector returns WAIT_PREDICATE_INVALID (400).
const evidenceWaitSignalsContract = 20261223134900

func init() {
	registerEntry(contractEntry{id: evidenceWaitSignalsContract, slug: "evidence-wait-signals"})
}

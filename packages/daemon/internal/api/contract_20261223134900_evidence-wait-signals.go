package api

// 20261223134900 evidence-wait-signals: A2 waits can name a review round or
// evidence record by ID. A matching change after declaration wakes the wait.
// Unsupported predicates and invalid selector values, including null and empty
// strings, return WAIT_PREDICATE_INVALID (400). Numbers, booleans, arrays and
// objects in selector fields get the invalid-body refusal.
const evidenceWaitSignalsContract = 20261223134900

func init() {
	registerEntry(contractEntry{id: evidenceWaitSignalsContract, slug: "evidence-wait-signals"})
}

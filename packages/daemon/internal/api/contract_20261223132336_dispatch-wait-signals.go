package api

// 20261223132336 dispatch-wait-signals: A2 waits can name an ask by ID or a child
// by issue key. An untyped A2 request cannot replace a standing typed wait.
const dispatchWaitSignalsContract = 20261223132336

func init() {
	registerEntry(contractEntry{id: dispatchWaitSignalsContract, slug: "dispatch-wait-signals"})
}

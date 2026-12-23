package api

// 20261223075606 typed-engine-waits: `POST /legion/v1/claims/wait` lets the current
// A2 attempt declare a wait on `work.obligation_opened`, with an optional obligation ID.
// The request requires `waitId`, a nonempty `endsOn`, and the existing `wakeAt` deadline.
// The daemon registers the wait before checking for the obligation or deadline.
// Legacy requests and response fields keep their shape.
const typedEngineWaitsContract = 20261223075606

func init() {
	registerEntry(contractEntry{id: typedEngineWaitsContract, slug: "typed-engine-waits"})
}

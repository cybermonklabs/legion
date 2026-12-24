package api

// 20261224045142 queue-and-close-basis-waits: `POST /legion/v1/claims/wait`
// accepts `merge_queue.entry_changed` with an optional opaque entry ID, and
// `issue.close_basis` without a selector. An A1 issue with a current engine attempt
// may wait on close basis. This lets Dispatch wake a waiting session when its
// queue entry or close basis changes without waiting for the deadline.
const queueAndCloseBasisWaitsContract = 20261224045142

func init() {
	registerEntry(contractEntry{id: queueAndCloseBasisWaitsContract, slug: "queue-and-close-basis-waits"})
}

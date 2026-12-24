package api

// 20261224045142 close-basis-waits: `POST /legion/v1/claims/wait` accepts
// `issue.close_basis` without a selector. An A1 issue with a current engine attempt
// may wait on close basis. This lets Dispatch wake a waiting session when its
// close basis changes without waiting for the deadline.
const closeBasisWaitsContract = 20261224045142

func init() {
	registerEntry(contractEntry{id: closeBasisWaitsContract, slug: "close-basis-waits"})
}

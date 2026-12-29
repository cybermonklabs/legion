package api

// 20261225051221 dispatch-read-cause: a 502 DISPATCH_FAILED from register_plan or register_gate
// now identifies the failed Dispatch read and its transport cause or HTTP status in the existing
// error field. When Dispatch supplies an invalid issue key or document ID, the refusal identifies
// the read that supplied it and omits the invalid value. Older callers use the same refusal shape.
const dispatchReadCauseContract = 20261225051221

func init() {
	registerEntry(contractEntry{id: dispatchReadCauseContract, slug: "dispatch-read-cause"})
}

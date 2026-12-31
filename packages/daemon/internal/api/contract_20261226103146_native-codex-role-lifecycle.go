package api

// 20261226103146 native-codex-role-lifecycle: Operator and controller compaction use the
// session's recorded backend when present and the role configuration as a fallback. They
// return CLAIM_NOT_ON_OMP (409) for a non-Oh My Pi session before taking the claim.
// POST /legion/v1/claims/wait-news recognizes an update ask key only in its original form
// or with a single Envoy role-forward prefix. A recorded Codex session keeps the wait standing
// only for an update ask key the daemon recorded before publishing. A lookup failure returns
// WAIT_READ_FAILED (500) so the caller can retry without ending the wait. The request and
// response shapes stay the same.
const nativeCodexRoleLifecycleContract = 20261226103146

func init() {
	registerEntry(contractEntry{id: nativeCodexRoleLifecycleContract, slug: "native-codex-role-lifecycle"})
}

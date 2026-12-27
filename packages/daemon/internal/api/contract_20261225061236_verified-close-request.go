package api

// 20261225061236 verified-close-request: close_root asks Dispatch's verified close for a root or
// a child its architect owns and answers once the request is queued; it writes no status, and
// Dispatch's refusal reaches the architect as a close-refused notice. sign_off writes no status
// either. close_root no longer answers ROOT_REQUIRED, CLOSE_AFTER_MERGE, CLOSE_AFTER_PHASE_STARTED,
// CLOSE_BRANCHES_UNREAD or CLOSE_CHECKS_NOT_PASSING, 500 GITHUB_TOKEN_SOURCE_UNAVAILABLE from the
// GitHub read of a held root, or a 502 that carries Dispatch's own code. Both no longer answer
// SIGNOFF_CHILD_OPEN from Dispatch's parent rule, or the DISPATCH_FAILED and ISSUE_CHANGED answers
// of their former status write.
const verifiedCloseRequestContract = 20261225061236

func init() {
	registerEntry(contractEntry{id: verifiedCloseRequestContract, slug: "verified-close-request"})
}

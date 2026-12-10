package api

// signoff and phase/backward accept optional commit, the full lower-case SHA
// the caller read. The engine records explicit-verdict review evidence and
// refuses replaced heads. After a landing, callers on this entry must name
// their commit. Older deployed callers retain their previous behavior.
const reviewCommitContract = 20261208191539

func init() {
	registerEntry(contractEntry{id: reviewCommitContract, slug: "review-commit"})
}

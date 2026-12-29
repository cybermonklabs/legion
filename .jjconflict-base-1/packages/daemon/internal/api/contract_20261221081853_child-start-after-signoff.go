package api

// 20261221081853 child-start-after-signoff: releasing or rerunning a child no longer fails
// because an ancestor signed off. The daemon no longer serves accepted_ancestor in
// admission.held or sends its child-status hold notice. Existing readers can still decode
// the old value from an earlier daemon. The request and response shapes stay the same.
const childStartAfterSignoffContract = 20261221081853

func init() {
	registerEntry(contractEntry{id: childStartAfterSignoffContract, slug: "child-start-after-signoff"})
}

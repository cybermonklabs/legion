package api

// 20261201103851 review-shared-workspace: reviewers use the issue workspace with verified
// file and diff reads at their launch head, without moving another role's checkout.
const reviewSharedWorkspaceContract = 20261201103851

func init() {
	registerEntry(contractEntry{id: reviewSharedWorkspaceContract, slug: "review-shared-workspace"})
}

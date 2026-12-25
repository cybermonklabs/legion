package api

// BranchPreparationContract adds optional branch preparation metadata to the role's default
// GitHub hosts.yml in panes and pods. Only the claim preparing a task without implementation
// receives it. The git credential helper reads it for pushes to the task's repository, and the gh
// relay reads it for branch and pull request creation. Other commands read the role's usual token.
// Launcher starts may include a digest of the whole hosts file alongside the ordinary token digest.
// Older readers ignore the metadata and the full-file digest. The daemon's HTTP API is unchanged.
const BranchPreparationContract = 20261224120550

func init() {
	registerEntry(contractEntry{id: BranchPreparationContract, slug: "branch-preparation-credential"})
}

package api

// BranchPreparationContract adds optional branch preparation metadata to the role's default
// GitHub hosts.yml in panes and pods. Only the claim preparing a task without implementation
// receives it. The git credential helper reads it for pushes to the task's repository, and the gh
// relay reads it for branch and pull request creation. Other commands read the role's usual token.
// Launcher starts may include a digest of the whole hosts file alongside the ordinary token digest.
// Older readers ignore the hosts file metadata and its digest. A claim's issue record serves
// completionPushes when it names a phase completion. The flag tells the client whether the
// step implements or prepares the branch, so the client can check the commit against origin.
// The flag grants no authority, and callers below this entry receive no completionPushes key.
const BranchPreparationContract = 20261224120550

func init() {
	registerEntry(contractEntry{
		id: BranchPreparationContract, slug: "branch-preparation-credential",
		bands: []stateNarrowing{
			{contract: BranchPreparationContract, issue: withoutCompletionPushes, dropped: "the issue's completionPushes"},
		},
	})
}

func withoutCompletionPushes(issue Issue) (Issue, bool) {
	present := issue.CompletionPushes != nil
	issue.CompletionPushes = nil
	return issue, present
}

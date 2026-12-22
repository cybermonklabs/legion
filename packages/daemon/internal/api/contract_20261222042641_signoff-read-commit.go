package api

// 20261222042641 signoff-read-commit: the sign-off request requires the commit the owner read.
// When that is not the commit being passed, the daemon answers 409 SIGNOFF_HEAD_MISMATCH and
// records nothing. The owner's acceptance notice waits for a plugin that can send the commit.
const signoffReadCommitContract = 20261222042641

func init() {
	registerEntry(contractEntry{id: signoffReadCommitContract, slug: "signoff-read-commit"})
}

func AcceptancePluginContract() int {
	return entryNumber(signoffReadCommitContract)
}

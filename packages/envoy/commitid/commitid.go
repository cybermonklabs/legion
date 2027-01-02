package commitid

import "github.com/cybermonklabs/legion/internal/contracts"

const Words = contracts.CommitIDRule

func Valid(id string) bool {
	return contracts.ValidCommitID(id)
}

func Zero(id string) bool {
	return contracts.ZeroCommitID(id)
}

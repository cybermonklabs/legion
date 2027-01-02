package commitid

import "github.com/sjawhar/envoy/internal/contracts"

const Words = contracts.CommitIDRule

func Valid(id string) bool {
	return len(id) != 64 && contracts.ValidCommitID(id)
}

func Zero(id string) bool {
	return contracts.ZeroCommitID(id)
}

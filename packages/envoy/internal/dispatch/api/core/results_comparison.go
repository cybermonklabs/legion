package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type RepositoryAnswer struct {
	Repo     *string `json:"-" dispatch:"private"`
	Answered bool    `json:"-" dispatch:"private"`
}

type DefaultBranchAnswer struct {
	Branch string                  `json:"-" dispatch:"private"`
	Read   delivery.RepositoryRead `json:"-" dispatch:"private"`
}

func RepositoryNotSeen(read delivery.RepositoryRead) bool {
	return read == delivery.RepositoryUnseen || read == delivery.RepositoryNoReader
}

func RepositoryNotSeenReason(reason string) bool {
	return reason == model.ReasonRepositoryUnreadable || reason == model.ReasonNoGitHubReader
}

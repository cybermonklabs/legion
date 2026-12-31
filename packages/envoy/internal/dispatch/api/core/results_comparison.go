package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type RepositoryAnswer struct {
	Repo     *string `json:"-" dispatch:"private"`
	Answered bool    `json:"-" dispatch:"private"`
}

type DefaultBranchAnswer struct {
	Branch string                  `json:"-" dispatch:"private"`
	Read   delivery.RepositoryRead `json:"-" dispatch:"private"`
}

type ComparedBranchCommit struct {
	Answer delivery.BranchAnswer            `json:"-" dispatch:"private"`
	Stored delivery.StoredBranchObservation `json:"-" dispatch:"private"`
}

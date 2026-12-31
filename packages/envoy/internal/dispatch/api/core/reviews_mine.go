package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type MyReviewRead struct {
	ArtifactReviewRead `dispatch:"private"`
	Document           model.MyReviewDocument `json:"document"`
	Ref                string                 `json:"ref"`
	Project            string                 `json:"project,omitempty"`
	Root               string                 `json:"root,omitempty"`
}

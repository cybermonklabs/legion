package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type MyReviewRead struct {
	ArtifactReviewRead `dispatch:"private"`
	Document           model.MyReviewDocument `json:"document"`
	Ref                string                 `json:"ref"`
	Project            string                 `json:"project,omitempty"`
	Root               string                 `json:"root,omitempty"`
}

type MyReviewsRead struct {
	Rows   []MyReviewRead `json:"rows"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

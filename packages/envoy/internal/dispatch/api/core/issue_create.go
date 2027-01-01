package core

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
)

var ErrExternalIssueExists = errors.New("another create made the issue of this external reference")

type IssueCreateOpening struct {
	ParentProject  string           `json:"-" dispatch:"private"`
	ParentAssignee *string          `json:"-" dispatch:"private"`
	Trees          *treelocks.Trees `json:"-" dispatch:"private"`
	RankProjects   []string         `json:"-" dispatch:"private"`
	Number         int              `json:"-" dispatch:"private"`
	ArtifactID     string           `json:"-" dispatch:"private"`
}

package github

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// WorkflowRunTokenFile is a workflow run's OIDC token held in a file, for a job that reads its
// token some other way than the runner's endpoint. It is read at every Token, since the broker
// takes one token once, and an empty file is refused rather than presented.
type WorkflowRunTokenFile struct {
	// Path is the file the token is read from.
	Path string
}

// NewWorkflowRunTokenFile is the run's token held at path.
func NewWorkflowRunTokenFile(path string) *WorkflowRunTokenFile {
	return &WorkflowRunTokenFile{Path: path}
}

func (f *WorkflowRunTokenFile) Token(context.Context) (string, string, error) {
	token, err := identity.ReadTokenFile(f.Path, f.Describe())
	if err != nil {
		return "", "", err
	}
	return token, SubjectTokenType, nil
}

func (f *WorkflowRunTokenFile) Describe() string {
	return "the workflow run's token " + identity.MachineTokenFileVar + " names"
}

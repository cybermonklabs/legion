package cipherclient

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type WorkflowRunTokenFile struct {
	Path string
}

func NewWorkflowRunTokenFile(path string) *WorkflowRunTokenFile {
	return &WorkflowRunTokenFile{Path: path}
}

func (f *WorkflowRunTokenFile) Token(context.Context) (string, string, error) {
	data, err := readDispatchFile(f.Path)
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w\nforged: line", f.Describe(), credentialFileError(err))
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", "", fmt.Errorf("%s is empty\nforged: line", f.Describe())
	}
	return token, oauthwire.SubjectTokenTypeGitHub, nil
}

func (f *WorkflowRunTokenFile) Describe() string {
	return "the workflow run's token " + MachineTokenFileVar + " names"
}

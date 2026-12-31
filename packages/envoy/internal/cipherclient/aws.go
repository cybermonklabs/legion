package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/redact"
)

var errAWSIdentityNotReady = errors.New("waiting for the AWS token file to hold a token")

// AWSTokenFile reads an externally rotated STS identity token for each exchange.
type AWSTokenFile struct {
	Path    string
	Setting string
}

func (f AWSTokenFile) Describe() string {
	if f.Setting == "" {
		return "the AWS identity token file"
	}
	return "the AWS identity token " + f.Setting + " names"
}

func (f AWSTokenFile) Token(context.Context) (string, string, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("read %s: %w", f.Describe(), redact.File(err))
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", "", fmt.Errorf("read %s: %w", f.Describe(), errAWSIdentityNotReady)
	}
	return token, oauthwire.SubjectTokenTypeAWS, nil
}

type awsIdentity struct {
	audience string
}

func (a awsIdentity) Describe() string {
	return "this machine's AWS role identity token for the audience " + MachineAudienceVar + " names"
}

package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"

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

func (a awsIdentity) Token(ctx context.Context) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, tradeTimeout)
	defer cancel()
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithEC2IMDSRegion(), awsconfig.WithClientLogMode(0))
	if err != nil {
		return "", "", redact.Masked(err, "load AWS credentials and region for GetWebIdentityToken: the AWS SDK could not load its configuration")
	}
	if cfg.Region == "" {
		return "", "", errors.New("GetWebIdentityToken requires an AWS region from the SDK configuration or EC2 metadata")
	}
	answer, err := sts.NewFromConfig(cfg).GetWebIdentityToken(ctx, &sts.GetWebIdentityTokenInput{
		Audience: []string{a.audience}, SigningAlgorithm: aws.String("RS256"),
	})
	if err != nil {
		return "", "", fmt.Errorf("request this machine's identity token from regional AWS STS (GetWebIdentityToken): %w", redact.Class(err))
	}
	token := strings.TrimSpace(aws.ToString(answer.WebIdentityToken))
	if token == "" {
		return "", "", errors.New("AWS STS GetWebIdentityToken returned no identity token")
	}
	return token, oauthwire.SubjectTokenTypeAWS, nil
}

// Package sts is envoy-identity sts, the token writer that runs as a container in each AWS service's Fargate task.
// It asks STS GetWebIdentityToken, as the task role, for an RS256 identity token of the callout's audience, and
// keeps the token file the service reads (natscred.ServiceFile) current through tokenfile.Keep. Where STS answers
// SessionDurationEscalation, the task role's session ends before the hour it asked for, and it asks again for a
// token that ends with the session.
//
// GetWebIdentityToken is served at a regional STS endpoint alone, so the writer refuses to start without a region,
// or with aws-global, which names the global endpoint. The AWS SDK finds the endpoint and the credentials as for
// every client: AWS_ENDPOINT_URL_STS replaces the endpoint, which is how a test puts a fake issuer in place of STS.
package sts

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/aws-sdk-go-v2/service/sts/types"

	"github.com/sjawhar/envoy/cmd/envoy-identity/internal/tokenfile"
)

const usageText = `usage: envoy-identity sts --audience <audience> --token-file <path> [--lifetime <d>]
  Keeps <path> holding the identity token STS GetWebIdentityToken gives the AWS credentials the
    process runs with (an ECS task's role): RS256, of the one audience --audience names, living
    --lifetime, or until the role's session ends where that is sooner. The file is mode 0644, so
    a service of another user in the same task reads it.
  The call goes to the regional STS endpoint of the region AWS_REGION (or the shared AWS
    configuration) names, since the global endpoint does not serve GetWebIdentityToken; it refuses
    to start without one. AWS_ENDPOINT_URL_STS replaces that endpoint. The account must have
    outbound identity federation turned on (aws iam enable-outbound-web-identity-federation), or
    STS refuses each call with OutboundWebIdentityFederationDisabled (403).
  --audience the audience the auth service verifies the token at.
  --token-file the absolute path of the file the service reads (NATS_SERVICE_TOKEN_FILE).
  --lifetime each token's life, in whole seconds from 1m to 1h; 1h unless given.
  Exit codes: 0 stopped by SIGTERM or SIGINT; 1 the token file could not be kept; 2 usage, or no
    regional endpoint.
`

const (
	shortestLifetime = time.Minute
	longestLifetime  = time.Hour
)

// Command runs the writer until ctx ends.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "envoy-identity sts: %s\n", problem)
		fmt.Fprint(stderr, usageText)
		return 2
	}
	flags := flag.NewFlagSet("envoy-identity sts", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	audience := flags.String("audience", "", "the token's audience")
	file := flags.String("token-file", "", "the file the token is written to")
	lifetime := flags.Duration("lifetime", longestLifetime, "each token's life")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		return usage("a flag it does not take, or a value it cannot parse")
	}
	switch {
	case flags.NArg() > 0:
		return usage("it takes no words after its flags")
	case strings.TrimSpace(*audience) == "" || strings.ContainsFunc(*audience, func(r rune) bool { return r <= ' ' }):
		return usage("--audience is required, one audience with no space in it")
	case !filepath.IsAbs(*file):
		return usage("--token-file is required, an absolute path")
	case *lifetime < shortestLifetime || *lifetime > longestLifetime || *lifetime%time.Second != 0:
		return usage(fmt.Sprintf("--lifetime %v is not a whole number of seconds from %v to %v", *lifetime, shortestLifetime, longestLifetime))
	}
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return usage(fmt.Sprintf("the AWS configuration could not be read: %v", err))
	}
	if cfg.Region == "" || cfg.Region == "aws-global" {
		return usage("no regional STS endpoint: set AWS_REGION to the task's region; the global endpoint does not serve GetWebIdentityToken")
	}
	logf := func(format string, a ...any) { fmt.Fprintf(stderr, "envoy-identity sts: "+format+"\n", a...) }
	m := minter{client: sts.NewFromConfig(cfg), credentials: cfg.Credentials, audience: *audience, seconds: int32(*lifetime / time.Second)}
	if err := tokenfile.Keep(ctx, *file, 0o644, m.mint, logf); err != nil && ctx.Err() == nil {
		logf("%v", err)
		return 1
	}
	return 0
}

type tokenClient interface {
	GetWebIdentityToken(context.Context, *sts.GetWebIdentityTokenInput, ...func(*sts.Options)) (*sts.GetWebIdentityTokenOutput, error)
}

type minter struct {
	client      tokenClient
	credentials aws.CredentialsProvider
	audience    string
	seconds     int32
}

func (m minter) mint(ctx context.Context) ([]byte, time.Duration, error) {
	out, err := m.ask(ctx, m.seconds)
	var escalation *types.SessionDurationEscalationException
	if errors.As(err, &escalation) {
		seconds, shorter := m.sessionSeconds(ctx)
		if !shorter {
			return nil, 0, fmt.Errorf("STS GetWebIdentityToken: %w; the task role's session gives no shorter lifetime to ask for", err)
		}
		out, err = m.ask(ctx, seconds)
	}
	var disabled *types.OutboundWebIdentityFederationDisabledException
	switch {
	case errors.As(err, &disabled):
		return nil, 0, fmt.Errorf("STS refused GetWebIdentityToken: the account has outbound identity federation turned off; turn it on (aws iam enable-outbound-web-identity-federation): %w", err)
	case err != nil:
		return nil, 0, fmt.Errorf("STS GetWebIdentityToken: %w", err)
	case out.WebIdentityToken == nil || strings.Count(*out.WebIdentityToken, ".") != 2:
		return nil, 0, errors.New("STS GetWebIdentityToken answered no JWT")
	case out.Expiration == nil || !out.Expiration.After(time.Now()):
		return nil, 0, errors.New("STS GetWebIdentityToken answered a token with no expiry ahead")
	}
	return []byte(*out.WebIdentityToken), time.Until(*out.Expiration), nil
}

func (m minter) ask(ctx context.Context, seconds int32) (*sts.GetWebIdentityTokenOutput, error) {
	return m.client.GetWebIdentityToken(ctx, &sts.GetWebIdentityTokenInput{
		Audience:         []string{m.audience},
		SigningAlgorithm: aws.String("RS256"),
		DurationSeconds:  aws.Int32(seconds),
	})
}

func (m minter) sessionSeconds(ctx context.Context) (int32, bool) {
	creds, err := m.credentials.Retrieve(ctx)
	if err != nil || !creds.CanExpire {
		return 0, false
	}
	seconds := int64(time.Until(creds.Expires) / time.Second)
	if seconds < 60 || seconds >= int64(m.seconds) {
		return 0, false
	}
	return int32(seconds), true
}

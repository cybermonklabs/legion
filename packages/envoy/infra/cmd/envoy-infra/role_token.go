package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/aws/smithy-go"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	roleTokenCallTimeout = 10 * time.Second
	roleTokenRetryDelay  = 2 * time.Second
)

// roleTokenRefreshLead is how much of a token is left when the command asks for the next one, where
// the role session allows. It must exceed natscred.ServiceRenewBefore, the ten minutes that the
// listener's keeper needs left on a token to log in with it, with time to retry a refused request.
const roleTokenRefreshLead = 12 * time.Minute

// roleTokenSessionCushion is how much of the role session a token leaves unused. STS refuses a token
// that would outlive the session it is asked on (SessionDurationEscalationException), and the
// request takes up to roleTokenCallTimeout to arrive.
const roleTokenSessionCushion = 30 * time.Second

// roleTokenLeast is the shortest token STS issues, and how much longer than the published token a
// new one must last for the command to ask for it.
const roleTokenLeast = time.Minute

func awsRoleTokenUsage(stderr io.Writer) {
	stderrf(stderr, "usage: envoy-infra aws-role-token --audience <audience> --file <absolute path> [--owner <user>]\n")
	stderrf(stderr, "       envoy-infra aws-role-token --check --file <absolute path>\n")
	stderrf(stderr, "Uses the AWS SDK region and credentials. The output directory must already exist.\n")
	stderrf(stderr, "Requests a token of up to %d seconds, shorter only when the role session ends sooner, and replaces it with %s left. Keeps the last file on errors.\n",
		core.AWSRoleTokenSeconds, roleTokenRefreshLead)
	stderrf(stderr, "--check exits 0 while the token is current and 1 otherwise. The file's modification time records its STS expiration.\n")
}

func runAWSRoleToken(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("envoy-infra aws-role-token", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { awsRoleTokenUsage(stderr) }
	audience := flags.String("audience", "", "intended recipient of the AWS role token")
	file := flags.String("file", "", "absolute path for the token file")
	owner := flags.String("owner", "", "local user that owns the token file")
	check := flags.Bool("check", false, "check whether the published token has expired")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		stderrf(stderr, "envoy-infra aws-role-token: unexpected positional arguments\n")
		return 2
	}
	if *check && (*audience != "" || *owner != "") {
		stderrf(stderr, "envoy-infra aws-role-token: --check takes --file only\n")
		return 2
	}
	path := filepath.Clean(*file)
	if !filepath.IsAbs(path) || filepath.Dir(path) == path {
		stderrf(stderr, "envoy-infra aws-role-token: --file requires an absolute file path\n")
		return 2
	}
	if *check {
		if !roleTokenFileExpiry(path).After(time.Now()) {
			return 1
		}
		return 0
	}
	if err := core.CheckAWSRoleTokenAudience("--audience", *audience); err != nil {
		stderrf(stderr, "envoy-infra aws-role-token: %v\n", err)
		return 2
	}
	uid := -1
	if *owner != "" {
		account, err := user.Lookup(*owner)
		if err == nil {
			uid, err = strconv.Atoi(account.Uid)
		}
		if err != nil || uid < 0 {
			stderrf(stderr, "envoy-infra aws-role-token: --owner requires a local user with a numeric UID\n")
			return 2
		}
	}

	loadCtx, cancelLoad := context.WithTimeout(ctx, roleTokenCallTimeout)
	cfg, err := loadRoleTokenConfig(loadCtx)
	cancelLoad()
	if ctx.Err() != nil {
		return 0
	}
	if err != nil {
		stderrf(stderr, "envoy-infra aws-role-token: %v\n", err)
		return 1
	}
	if cfg.Region == "" || cfg.Region == "aws-global" {
		stderrf(stderr, "envoy-infra aws-role-token: configure a regional STS endpoint with AWS_REGION\n")
		return 2
	}
	writer := &roleTokenWriter{
		client: roleTokenClient(cfg), credentials: cfg.Credentials,
		audience: *audience, path: path, uid: uid, current: roleTokenFileExpiry(path),
	}
	for ctx.Err() == nil {
		expiration, err := writer.refresh(ctx)
		if ctx.Err() != nil {
			break
		}
		delay := roleTokenRetryDelay
		if err != nil {
			stderrf(stderr, "envoy-infra aws-role-token: %v\n", err)
		} else {
			remaining := time.Until(expiration)
			delay = roleTokenRefreshDelay(remaining)
			if remaining < roleTokenRefreshLead {
				stderrf(stderr, "envoy-infra aws-role-token: the published token has %s left, less than %s. The next attempt is in %s.\n",
					remaining.Round(time.Second), roleTokenRefreshLead, delay.Round(time.Second))
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return 0
}

func roleTokenFileExpiry(path string) time.Time {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return time.Time{}
	}
	return info.ModTime()
}

// loadRoleTokenConfig loads the AWS SDK configuration. Its credential cache keeps the role session's
// real expiration, which the SDK's default window for container credentials shortens by five
// minutes, so the command can size a token to the session.
func loadRoleTokenConfig(ctx context.Context) (aws.Config, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithClientLogMode(0),
		config.WithCredentialsCacheOptions(func(options *aws.CredentialsCacheOptions) {
			options.ExpiryWindow = 0
		}))
	if err != nil {
		return cfg, &roleTokenFailure{words: "could not load AWS SDK configuration: check AWS_REGION, AWS_PROFILE and the shared AWS configuration files", err: err}
	}
	return cfg, nil
}

// roleTokenClient is the STS client the command calls. It retries nothing itself.
func roleTokenClient(cfg aws.Config) *sts.Client {
	return sts.NewFromConfig(cfg, func(options *sts.Options) {
		options.Retryer = aws.NopRetryer{}
	})
}

func roleTokenRequest(audience string, seconds int32) *sts.GetWebIdentityTokenInput {
	return &sts.GetWebIdentityTokenInput{
		Audience:         []string{audience},
		SigningAlgorithm: aws.String(core.AWSRoleTokenSigningAlgorithm),
		DurationSeconds:  aws.Int32(seconds),
	}
}

// roleTokenRefreshDelay is how long the command waits, after it publishes a token that has
// remaining left, before it tries again: until roleTokenRefreshLead is left, and never less than
// roleTokenRetryDelay. After a token shorter than the lead, which a role session near its end
// gives, the command reads the session every roleTokenRetryDelay, and asks STS only when the session
// allows a token that outlives the published one.
func roleTokenRefreshDelay(remaining time.Duration) time.Duration {
	return max(remaining-roleTokenRefreshLead, roleTokenRetryDelay)
}

// roleTokenSeconds is how long a token asked for at now can last on session:
// core.AWSRoleTokenSeconds, or less when the session ends sooner, with roleTokenSessionCushion of
// the session left unused. It is 0 when the session leaves no room.
func roleTokenSeconds(session aws.Credentials, now time.Time) int32 {
	if !session.CanExpire {
		return core.AWSRoleTokenSeconds
	}
	room := session.Expires.Sub(now) - roleTokenSessionCushion
	return int32(min(max(room/time.Second, 0), core.AWSRoleTokenSeconds))
}

// roleTokenWriter keeps one token file current. current is when the published token expires: the
// writer never replaces it with a token that ends sooner. renew makes the next refresh read the role
// session again from its source, because the last session would have ended within a token's
// lifetime.
type roleTokenWriter struct {
	client      *sts.Client
	credentials aws.CredentialsProvider
	audience    string
	path        string
	uid         int
	current     time.Time
	renew       bool
}

// refresh publishes a new token when the role session allows one that outlives the published token
// by roleTokenLeast, and returns its expiration. It signs the request with the session it measured.
func (w *roleTokenWriter) refresh(ctx context.Context) (time.Time, error) {
	callCtx, cancel := context.WithTimeout(ctx, roleTokenCallTimeout)
	defer cancel()
	if w.credentials == nil {
		return time.Time{}, errors.New("could not read the task role's AWS credentials: the AWS SDK found no credential source")
	}
	cache, cached := w.credentials.(*aws.CredentialsCache)
	reread := cached && w.renew
	if reread {
		cache.Invalidate()
	}
	session, err := w.credentials.Retrieve(callCtx)
	if err != nil {
		return time.Time{}, &roleTokenFailure{words: "could not read the task role's AWS credentials: check the task role and its credentials endpoint", err: err}
	}
	now := time.Now()
	seconds := roleTokenSeconds(session, now)
	if cached && !reread && seconds < core.AWSRoleTokenSeconds {
		// Check whether the source already has a fresh session before settling for a shorter token.
		cache.Invalidate()
		if fresh, err := cache.Retrieve(callCtx); err == nil {
			session = fresh
		}
		now = time.Now()
		seconds = roleTokenSeconds(session, now)
	}
	w.renew = seconds < core.AWSRoleTokenSeconds
	if end := now.Add(time.Duration(seconds) * time.Second); seconds < int32(roleTokenLeast/time.Second) || !end.After(w.current.Add(roleTokenLeast)) {
		return time.Time{}, fmt.Errorf("the task role's session allows a token of %d seconds, which would not outlive the published token by %s. The command keeps the published token and reads the session again", seconds, roleTokenLeast)
	}
	out, err := w.client.GetWebIdentityToken(callCtx, roleTokenRequest(w.audience, seconds), func(options *sts.Options) {
		options.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return session, nil })
	})
	if err != nil {
		w.renew = w.renew || errors.As(err, new(*types.SessionDurationEscalationException))
		return time.Time{}, roleTokenCallFailure(callCtx, err)
	}
	token := aws.ToString(out.WebIdentityToken)
	switch {
	case token == "" || out.Expiration == nil:
		return time.Time{}, errors.New("STS GetWebIdentityToken returned no usable token and expiration")
	case !out.Expiration.After(time.Now()):
		return time.Time{}, errors.New("STS GetWebIdentityToken returned a token that has already expired; it is not published (check the host clock)")
	case !out.Expiration.After(w.current):
		return time.Time{}, errors.New("STS GetWebIdentityToken returned a token that ends no later than the published one; the command keeps the published token")
	}
	if err := writeAWSRoleToken(w.path, token, w.uid, *out.Expiration); err != nil {
		return time.Time{}, fmt.Errorf("publish the token file: %w", err)
	}
	w.current = *out.Expiration
	return w.current, nil
}

// roleTokenFailure prints only words this command wrote: no token, no message AWS chose and no
// value of an AWS setting. It keeps the AWS SDK's error for errors.Is and errors.As.
type roleTokenFailure struct {
	words string
	err   error
}

func (f *roleTokenFailure) Error() string { return f.words }

func (f *roleTokenFailure) Unwrap() error { return f.err }

// roleTokenCallFailure names what made a GetWebIdentityToken call fail. Of an STS refusal it names
// the error code, a constant of the STS API, and never AWS's message, which the server chooses.
func roleTokenCallFailure(callCtx context.Context, err error) error {
	const call = "STS GetWebIdentityToken"
	var session *roleTokenFailure
	var api smithy.APIError
	var status interface{ HTTPStatusCode() int }
	var network *net.OpError
	switch {
	case errors.As(err, &session):
		return session
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		return &roleTokenFailure{words: call + " timed out after " + roleTokenCallTimeout.String(), err: err}
	case errors.As(err, &api):
		return &roleTokenFailure{words: call + " was refused: " + roleTokenRefusal(api), err: err}
	case errors.As(err, &status):
		return &roleTokenFailure{words: fmt.Sprintf("%s answered HTTP %d in a form the AWS SDK could not read", call, status.HTTPStatusCode()), err: err}
	case errors.As(err, &network):
		return &roleTokenFailure{words: call + " failed before a response was received: the network " + network.Op + " failed", err: err}
	}
	return &roleTokenFailure{words: call + " failed before a response was received: check the regional STS endpoint and task network", err: err}
}

func roleTokenRefusal(api smithy.APIError) string {
	var disabled *types.OutboundWebIdentityFederationDisabledException
	var escalation *types.SessionDurationEscalationException
	switch {
	case errors.As(api, &disabled):
		return "OutboundWebIdentityFederationDisabledException: outbound web identity federation is off for this AWS account. Run aws iam enable-outbound-web-identity-federation once for the account."
	case errors.As(api, &escalation):
		return "SessionDurationEscalationException: the task role's session ends sooner than the requested token would. The command reads the session again and asks for a token that ends with it."
	case api.ErrorCode() == "AccessDenied" || api.ErrorCode() == "AccessDeniedException":
		return fmt.Sprintf("%s: the task role needs sts:GetWebIdentityToken for this audience with sts:DurationSeconds of at most %d, sts:SigningAlgorithm %s and sts:SubjectMode AWSIdentity",
			api.ErrorCode(), core.AWSRoleTokenSeconds, core.AWSRoleTokenSigningAlgorithm)
	case api.ErrorCode() == "ExpiredToken" || api.ErrorCode() == "ExpiredTokenException":
		return api.ErrorCode() + ": the task role's credentials have expired"
	}
	return "an error code this command does not name"
}

func writeAWSRoleToken(path, token string, uid int, expiresAt time.Time) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".aws-role-token-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.WriteString(token); err != nil {
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if uid >= 0 {
		if err := file.Chown(uid, -1); err != nil {
			return err
		}
	}
	if err := os.Chtimes(file.Name(), time.Time{}, expiresAt); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

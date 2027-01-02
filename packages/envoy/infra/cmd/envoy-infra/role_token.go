package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/endpointcreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/awsbody"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	roleTokenReadTimeout     = 10 * time.Second
	roleTokenCallTimeout     = 10 * time.Second
	roleTokenEndpointTimeout = 8 * time.Second
	roleTokenRetryDelay      = 2 * time.Second
	roleSignInTimeout        = 10 * time.Second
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
	stderrf(stderr, "       envoy-infra aws-role-token --sign-in --audience <audience> --role <role ARN> --nats <URL>[,<URL>...] --nats-user <user>\n")
	stderrf(stderr, "Uses the AWS SDK region and credentials. The output directory must already exist.\n")
	stderrf(stderr, "Requests a token of up to %d seconds, shorter only when the role session ends sooner, and starts renewal with %s left. Keeps the last file on errors.\n",
		core.AWSRoleTokenSeconds, roleTokenRefreshLead)
	stderrf(stderr, "--check exits 0 while the token is current and 1 otherwise. The file's modification time records its STS expiration.\n")
	stderrf(stderr, "--sign-in checks once that the AWS credentials are a session of --role, asks STS for a token and signs in to NATS with it as --nats-user. It writes no file, and exits 0 when NATS admits the token and 1 otherwise.\n")
}

func runAWSRoleToken(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("envoy-infra aws-role-token", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { awsRoleTokenUsage(stderr) }
	audience := flags.String("audience", "", "intended recipient of the AWS role token")
	file := flags.String("file", "", "absolute path for the token file")
	owner := flags.String("owner", "", "local user that owns the token file")
	check := flags.Bool("check", false, "check whether the published token has expired")
	signIn := flags.Bool("sign-in", false, "sign in to NATS once with a new token, and write no file")
	role := flags.String("role", "", "with --sign-in, the ARN of the IAM role that the AWS credentials must be a session of")
	natsURLs := flags.String("nats", "", "with --sign-in, the NATS servers, comma-separated")
	natsUser := flags.String("nats-user", "", "with --sign-in, the NATS user that presents the token")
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
	if *signIn {
		if *check || *file != "" || *owner != "" {
			stderrf(stderr, "envoy-infra aws-role-token: --sign-in writes no file: leave --check, --file and --owner off\n")
			return 2
		}
		return runAWSRoleSignIn(ctx, *audience, *role, *natsURLs, *natsUser, stderr)
	}
	if *role != "" || *natsURLs != "" || *natsUser != "" {
		stderrf(stderr, "envoy-infra aws-role-token: --role, --nats and --nats-user go with --sign-in\n")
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
	cfg, err := loadRoleTokenConfig(loadCtx, roleTokenEndpointTimeout)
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

func runAWSRoleSignIn(ctx context.Context, audience, role, urls, user string, stderr io.Writer) int {
	if err := core.CheckAWSRoleTokenAudience("--audience", audience); err != nil {
		stderrf(stderr, "envoy-infra aws-role-token: %v\n", err)
		return 2
	}
	want, roleName, ok := roleOfARN(role)
	if !ok {
		stderrf(stderr, "envoy-infra aws-role-token: --role must be the ARN of an IAM role, arn:<partition>:iam::<account>:role/<name>\n")
		return 2
	}
	if strings.TrimSpace(urls) == "" || strings.Contains(urls, "@") {
		stderrf(stderr, "envoy-infra aws-role-token: --nats needs the NATS servers, comma-separated, with no user name or password, which the NATS client would present in place of the token\n")
		return 2
	}
	if _, at, why := natsurl.Check(strings.Split(urls, ",")); why != "" {
		stderrf(stderr, "envoy-infra aws-role-token: --nats server %d: %s\n", at, why)
		return 2
	}
	if user == "" {
		stderrf(stderr, "envoy-infra aws-role-token: --nats-user names the NATS user that presents the token\n")
		return 2
	}

	loadCtx, cancelLoad := context.WithTimeout(ctx, roleTokenCallTimeout)
	cfg, err := loadRoleTokenConfig(loadCtx, roleTokenEndpointTimeout)
	cancelLoad()
	if err != nil {
		stderrf(stderr, "envoy-infra aws-role-token: %v\n", err)
		return 1
	}
	if cfg.Region == "" || cfg.Region == "aws-global" {
		stderrf(stderr, "envoy-infra aws-role-token: configure a regional STS endpoint with AWS_REGION\n")
		return 2
	}
	client := roleTokenClient(cfg)
	callCtx, cancelCall := context.WithTimeout(ctx, roleTokenCallTimeout)
	identity, err := client.GetCallerIdentity(callCtx, &sts.GetCallerIdentityInput{})
	cancelCall()
	if err != nil {
		stderrf(stderr, "envoy-infra aws-role-token: %v\n", redact.Masked(err, "STS GetCallerIdentity failed: check the AWS credentials and the regional STS endpoint"))
		return 1
	}
	if caller := aws.ToString(identity.Arn); !sessionOfRole(caller, want, roleName) {
		stderrf(stderr, "envoy-infra aws-role-token: the AWS credentials are %s, not a session of %s. A role that an instance profile takes anew reaches the instance when EC2 replaces the profile association or its credentials rotate\n", caller, role)
		return 1
	}
	token, _, err := (&roleTokenWriter{client: client, credentials: cfg.Credentials, audience: audience}).mint(ctx)
	if err != nil {
		stderrf(stderr, "envoy-infra aws-role-token: %v\n", err)
		return 1
	}
	conn, err := nats.Connect(urls, nats.UserInfo(user, token), nats.Name("envoy-infra aws-role-token --sign-in"),
		nats.Timeout(roleSignInTimeout), nats.NoReconnect())
	if err != nil {
		stderrf(stderr, "envoy-infra aws-role-token: NATS did not admit the token of %s as %s: %v\n", role, user, err)
		return 1
	}
	server := "NATS"
	if connected, err := url.Parse(conn.ConnectedUrl()); err == nil && connected.Scheme != "" && connected.Host != "" {
		server = connected.Scheme + "://" + connected.Host
	}
	conn.Close()
	stderrf(stderr, "envoy-infra aws-role-token: %s admitted the token of %s as %s\n", server, role, user)
	return 0
}

func roleOfARN(role string) (arn.ARN, string, bool) {
	parsed, err := arn.Parse(role)
	if err != nil || parsed.Service != "iam" || parsed.AccountID == "" || !strings.HasPrefix(parsed.Resource, "role/") {
		return arn.ARN{}, "", false
	}
	name := parsed.Resource[strings.LastIndex(parsed.Resource, "/")+1:]
	return parsed, name, name != ""
}

func sessionOfRole(caller string, role arn.ARN, name string) bool {
	parsed, err := arn.Parse(caller)
	if err != nil || parsed.Service != "sts" || parsed.Partition != role.Partition || parsed.AccountID != role.AccountID {
		return false
	}
	parts := strings.Split(parsed.Resource, "/")
	return len(parts) == 3 && parts[0] == "assumed-role" && parts[1] == name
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
func loadRoleTokenConfig(ctx context.Context, endpointTimeout time.Duration) (aws.Config, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithClientLogMode(0),
		config.WithCredentialsCacheOptions(func(options *aws.CredentialsCacheOptions) {
			options.ExpiryWindow = 0
		}),
		config.WithEndpointCredentialOptions(func(options *endpointcreds.Options) {
			options.HTTPClient = awshttp.NewBuildableClient().WithTimeout(endpointTimeout)
		}))
	if err != nil {
		return cfg, redact.Masked(err, "could not load AWS SDK configuration: check AWS_REGION, AWS_PROFILE and the shared AWS configuration files")
	}
	return cfg, nil
}

// roleTokenClient is the STS client the command calls. It retries nothing itself.
func roleTokenClient(cfg aws.Config) *sts.Client {
	return sts.NewFromConfig(cfg, func(options *sts.Options) {
		options.HTTPClient = awsbody.Client(options.HTTPClient)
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

type roleTokenWriter struct {
	client      *sts.Client
	credentials aws.CredentialsProvider
	audience    string
	path        string
	uid         int
	current     time.Time
	session     aws.Credentials
}

// refresh publishes a new token when the role session allows one that outlives the published token
// by roleTokenLeast, and returns its expiration. It signs the request with the session it measured.
func (w *roleTokenWriter) refresh(ctx context.Context) (time.Time, error) {
	token, expiration, err := w.mint(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if err := writeAWSRoleToken(w.path, token, w.uid, expiration); err != nil {
		return time.Time{}, fmt.Errorf("publish the token file: %w", err)
	}
	w.current = expiration
	return w.current, nil
}

func (w *roleTokenWriter) mint(ctx context.Context) (string, time.Time, error) {
	const unavailable = "could not read the task role's AWS credentials: check the task role and its credentials endpoint"
	freshCtx, cancelFresh := context.WithTimeout(ctx, roleTokenReadTimeout)
	session, readErr := w.credentials.Retrieve(freshCtx)
	cancelFresh()
	if readErr == nil {
		if cache, ok := w.credentials.(*aws.CredentialsCache); ok {
			cache.Invalidate()
		}
		if !session.HasKeys() || session.Expired() {
			readErr = errors.New("the credentials source returned empty or expired AWS credentials")
		}
	}
	if readErr == nil {
		w.session = session
	} else {
		session = w.session
		if !session.HasKeys() || session.Expired() {
			return "", time.Time{}, redact.Masked(readErr, unavailable)
		}
	}
	now := time.Now()
	seconds := roleTokenSeconds(session, now)
	if end := now.Add(time.Duration(seconds) * time.Second); seconds < int32(roleTokenLeast/time.Second) || !end.After(w.current.Add(roleTokenLeast)) {
		if readErr != nil {
			return "", time.Time{}, redact.Masked(readErr, unavailable)
		}
		return "", time.Time{}, fmt.Errorf("the task role's session allows a token of %d seconds, which would not outlive the published token by %s. The command keeps the published token and reads the session again", seconds, roleTokenLeast)
	}
	callCtx, cancelCall := context.WithTimeout(ctx, roleTokenCallTimeout)
	defer cancelCall()
	out, err := w.client.GetWebIdentityToken(callCtx, roleTokenRequest(w.audience, seconds), func(options *sts.Options) {
		options.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return session, nil })
	})
	if err != nil {
		return "", time.Time{}, roleTokenCallFailure(callCtx, err)
	}
	token := aws.ToString(out.WebIdentityToken)
	switch {
	case token == "" || out.Expiration == nil:
		return "", time.Time{}, errors.New("STS GetWebIdentityToken returned no usable token and expiration")
	case !out.Expiration.After(time.Now()):
		return "", time.Time{}, errors.New("STS GetWebIdentityToken returned a token that has already expired; it is not published (check the host clock)")
	case !out.Expiration.After(w.current):
		return "", time.Time{}, errors.New("STS GetWebIdentityToken returned a token that ends no later than the published one; the command keeps the published token")
	}
	return token, *out.Expiration, nil
}

func roleTokenCallFailure(callCtx context.Context, err error) error {
	const call = "STS GetWebIdentityToken"
	var api smithy.APIError
	var response interface{ HTTPStatusCode() int }
	status := ""
	if errors.As(err, &response) && response.HTTPStatusCode() != 0 {
		status = fmt.Sprintf(" (HTTP %d)", response.HTTPStatusCode())
	}
	switch {
	case errors.As(err, &api):
		return redact.Masked(err, call+" was refused: "+roleTokenRefusal(api.ErrorCode())+status)
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		return redact.Masked(err, call+" timed out"+status)
	case status != "":
		return redact.Masked(err, fmt.Sprintf("%s answered HTTP %d in a form the AWS SDK could not read", call, response.HTTPStatusCode()))
	default:
		return redact.Masked(err, call+" failed before a response was received: check the regional STS endpoint and task network")
	}
}

func roleTokenRefusal(code string) string {
	switch code {
	case "OutboundWebIdentityFederationDisabledException":
		return code + ": outbound web identity federation is off for this AWS account. Run aws iam enable-outbound-web-identity-federation once for the account."
	case "SessionDurationEscalationException":
		return code + ": the task role's session ends sooner than the requested token would. The command reads the session again and asks for a token that fits it."
	case "AccessDenied", "AccessDeniedException":
		return fmt.Sprintf("%s: the task role needs sts:GetWebIdentityToken for this audience with sts:DurationSeconds of at most %d, sts:SigningAlgorithm %s and sts:SubjectMode AWSIdentity",
			code, core.AWSRoleTokenSeconds, core.AWSRoleTokenSigningAlgorithm)
	case "ExpiredToken", "ExpiredTokenException":
		return code + ": the task role's credentials have expired"
	default:
		return cmp.Or(redact.Code(code), "an error code that is not printed")
	}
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

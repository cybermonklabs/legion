package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts/types"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

func TestAWSRoleTokenRefreshesFromRegionalSTS(t *testing.T) {
	const firstToken = "fixture.initial.role-token"
	const nextToken = "fixture.renewed.role-token"
	const errorToken = "fixture.error.must-stay-private"
	const audience = "https://receiver.example.test/auth?purpose=deployment&source=task"
	var calls atomic.Int32
	firstExpiration := make(chan time.Time, 1)
	thirdRequest := make(chan struct{})
	publishNext := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse STS request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		want := url.Values{
			"Action":            {"GetWebIdentityToken"},
			"Version":           {"2011-06-15"},
			"Audience.member.1": {audience},
			"SigningAlgorithm":  {"RS256"},
			"DurationSeconds":   {"3600"},
		}
		if r.Method != http.MethodPost || r.URL.Path != "/" || !reflect.DeepEqual(r.PostForm, want) {
			t.Errorf("unexpected STS request: %s %s %v", r.Method, r.URL.Path, r.PostForm)
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") ||
			!strings.Contains(auth, "/us-east-1/sts/aws4_request,") || !strings.Contains(auth, "Signature=") ||
			r.Header.Get("X-Amz-Security-Token") != "test-sts-session" {
			t.Error("STS request lacked a signature scoped to the configured region and session credentials")
		}
		w.Header().Set("Content-Type", "text/xml")
		switch calls.Add(1) {
		case 1:
			expiration := time.Now().Add(3 * time.Second)
			firstExpiration <- expiration
			writeRoleTokenFixture(w, firstToken, expiration)
		case 2:
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>`+errorToken+`</Message></Error><RequestId>fixture-denied</RequestId></ErrorResponse>`)
		case 3:
			close(thirdRequest)
			select {
			case <-publishNext:
				writeRoleTokenFixture(w, nextToken, time.Now().Add(time.Hour))
			case <-r.Context().Done():
			}
		default:
			t.Error("the command requested another token after receiving an hour of validity")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)

	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "token")
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	done := make(chan int, 1)
	checkAWSRoleTokenReadiness(t, ctx, path, 1)
	if calls.Load() != 0 {
		t.Fatal("checking a missing token contacted STS")
	}
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("aws-role-token did not stop after cancellation")
		}
	}()
	go func() {
		code := run(ctx, []string{"aws-role-token", "--audience", audience, "--file", path, "--owner", owner.Username}, &stdout, &stderr, openers{})
		done <- code
		close(done)
	}()

	waitForRoleTokenFile(t, ctx, done, path, "", firstToken)
	original, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	originalInfo, err := original.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !originalInfo.Mode().IsRegular() || originalInfo.Mode().Perm() != 0o600 {
		t.Fatalf("first token file mode %v, want a regular file with mode 0600", originalInfo.Mode())
	}

	select {
	case <-thirdRequest:
	case <-ctx.Done():
		t.Fatal("no retry after STS refused the first refresh")
	}
	retainedInfo, err := os.Stat(path)
	if err != nil || !os.SameFile(retainedInfo, originalInfo) || retainedInfo.Mode().Perm() != 0o600 {
		t.Fatalf("the refused refresh did not retain the private token file: %v", err)
	}
	waitForRoleTokenFile(t, ctx, done, path, "", firstToken)
	expiryTimer := time.NewTimer(time.Until(<-firstExpiration))
	defer expiryTimer.Stop()
	select {
	case <-expiryTimer.C:
	case <-ctx.Done():
		t.Fatal("the observation ended before the original STS token expired")
	}
	checkAWSRoleTokenReadiness(t, ctx, path, 1)
	close(publishNext)
	waitForRoleTokenFile(t, ctx, done, path, firstToken, nextToken)
	checkAWSRoleTokenReadiness(t, ctx, path, 0)

	currentInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if currentInfo.Mode().Perm() != 0o600 || os.SameFile(currentInfo, originalInfo) {
		t.Fatalf("rotation must install a new private file, got mode %v", currentInfo.Mode())
	}
	if data, err := io.ReadAll(original); err != nil || string(data) != firstToken {
		t.Fatalf("an open reader lost its original token during rotation: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Fatalf("the token directory should contain only the published file: %v, error %v", entries, err)
	}

	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d after cancellation, want 0", code)
	}
	if stderr.Len() == 0 {
		t.Error("the command silently retained the token after a failed STS refresh")
	}
	if stdout.Len() != 0 || strings.Contains(stderr.String(), firstToken) ||
		strings.Contains(stderr.String(), nextToken) || strings.Contains(stderr.String(), errorToken) {
		t.Error("the command exposed token data in its output")
	}
}

func checkAWSRoleTokenReadiness(t *testing.T, ctx context.Context, path string, want int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"aws-role-token", "--check", "--file", path}, &stdout, &stderr, openers{})
	if code != want {
		t.Errorf("role token readiness exited %d, want %d", code, want)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Error("role token readiness produced output")
	}
}

func TestAWSRoleTokenRejectsInvalidArgumentsBeforeSTS(t *testing.T) {
	const token = "fixture.rotated.role-token"
	const marker = "fixture-audience-marker"
	const prefix = " https://recipient.example/id?key=" + marker + "&source=aws+task/"
	audience := prefix + strings.Repeat("界", 999-len(prefix)) + " "
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if err := r.ParseForm(); err != nil || r.PostForm.Get("Audience.member.1") != audience {
			t.Error("STS received the wrong audience")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		writeRoleTokenFixture(w, token, time.Now().Add(5*time.Minute))
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, badFile string
		flag          string
		badExtra      []string
		goodExtra     []string
		check         bool
	}{
		{name: "missing audience", flag: "--audience", goodExtra: []string{"--audience", audience}},
		{name: "blank Unicode audience", flag: "--audience", badExtra: []string{"--audience", "\u3000"}, goodExtra: []string{"--audience", audience}},
		{name: "audience over the rune limit", flag: "--audience", badExtra: []string{"--audience", audience + "界"}, goodExtra: []string{"--audience", audience}},
		{name: "relative file", flag: "--file", badFile: "token", badExtra: []string{"--audience", audience}, goodExtra: []string{"--audience", audience}},
		{name: "unknown owner", flag: "--owner", badExtra: []string{"--audience", audience, "--owner", "no/such/envoy-user"}, goodExtra: []string{"--audience", audience, "--owner", owner.Username}},
		{name: "check with mint arguments", flag: "--check", badExtra: []string{"--check", "--audience", audience}, goodExtra: []string{"--check"}, check: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			path := filepath.Join(dir, "token")
			if tc.check {
				writeCurrentRoleTokenFile(t, path, token)
			}
			badFile := path
			if tc.badFile != "" {
				badFile = tc.badFile
			}
			before := calls.Load()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			args := append([]string{"aws-role-token", "--file", badFile}, tc.badExtra...)
			code := run(ctx, args, &stdout, &stderr, openers{})
			if code != 2 || stdout.Len() != 0 || calls.Load() != before {
				t.Fatalf("invalid arguments exited %d with %d STS calls and stdout %q, want a usage refusal before STS", code, calls.Load()-before, stdout.String())
			}
			if strings.Contains(stderr.String(), marker) {
				t.Fatal("the refusal printed the audience value")
			}
			if !strings.Contains(stderr.String(), tc.flag) {
				t.Errorf("the refusal did not name %s", tc.flag)
			}
			repaired := append([]string{"aws-role-token", "--file", path}, tc.goodExtra...)
			if tc.check {
				if data, err := os.ReadFile(path); err != nil || string(data) != token {
					t.Fatalf("the refused check changed the token file: %v", err)
				}
				stdout.Reset()
				stderr.Reset()
				if code := run(ctx, repaired, &stdout, &stderr, openers{}); code != 0 ||
					stdout.Len() != 0 || stderr.Len() != 0 || calls.Load() != before {
					t.Fatalf("checking the same current token without mint flags exited %d with %d STS calls", code, calls.Load()-before)
				}
				return
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("invalid mint arguments changed the token file: %v", err)
			}
			runRoleTokenUntilPublished(t, repaired, path, token)
			if calls.Load() != before+1 {
				t.Fatalf("the repaired invocation sent %d STS requests, want one", calls.Load()-before)
			}
		})
	}
}

func writeCurrentRoleTokenFile(t *testing.T, path, token string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(5 * time.Minute)
	if err := os.Chtimes(path, time.Time{}, expires); err != nil {
		t.Fatal(err)
	}
}

func runRoleTokenUntilPublished(t *testing.T, args []string, path, token string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- run(ctx, args, io.Discard, io.Discard, openers{}) }()
	waitForRoleTokenFile(t, ctx, done, path, "", token)
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("the invocation that published the token exited %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("the token writer did not stop after cancellation")
	}
	checkAWSRoleTokenReadiness(t, t.Context(), path, 0)
}

func writeRoleTokenFixture(w http.ResponseWriter, token string, expiration time.Time) {
	_, _ = fmt.Fprintf(w, `<GetWebIdentityTokenResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
<GetWebIdentityTokenResult><WebIdentityToken>%s</WebIdentityToken><Expiration>%s</Expiration></GetWebIdentityTokenResult>
<ResponseMetadata><RequestId>fixture-response</RequestId></ResponseMetadata></GetWebIdentityTokenResponse>`, token, expiration.UTC().Format(time.RFC3339Nano))
}

func setRoleTokenFixtureEnv(t *testing.T, endpoint string) {
	t.Helper()
	for _, assignment := range awsEnv(t, endpoint) {
		key, value, _ := strings.Cut(assignment, "=")
		if key != "PATH" && key != "HOME" {
			t.Setenv(key, value)
		}
	}
	t.Setenv("AWS_ENDPOINT_URL_STS", endpoint)
	t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "false")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_DEFAULT_PROFILE", "")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_DEFAULT_REGION", "us-west-2")
	t.Setenv("AWS_SESSION_TOKEN", "test-sts-session")
}

func waitForRoleTokenFile(t *testing.T, ctx context.Context, done <-chan int, path, previous, want string) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		data, err := os.ReadFile(path)
		switch {
		case err == nil && string(data) == want:
			return
		case err == nil && (previous == "" || string(data) != previous):
			t.Fatal("a reader saw a partial or unexpected token")
		case err != nil && (!os.IsNotExist(err) || previous != ""):
			t.Fatalf("read token: %v", err)
		}
		select {
		case code := <-done:
			t.Fatalf("aws-role-token returned exit %d before publishing the token file", code)
		case <-ctx.Done():
			t.Fatal("timed out waiting for the token file")
		case <-tick.C:
		}
	}
}

// TestAWSRoleTokenReplacesAnHourTokenWithTwelveMinutesLeft: an hour token is replaced with twelve
// minutes left, more than the listener's keeper needs left to log in with it. After a token with
// less than that left, the command tries again every two seconds, never in a tight loop. A token is
// as long as the role session allows, up to an hour.
func TestAWSRoleTokenReplacesAnHourTokenWithTwelveMinutesLeft(t *testing.T) {
	if core.AWSRoleTokenSeconds != 3600 {
		t.Fatalf("the command asks for a %d-second token, want 3600", core.AWSRoleTokenSeconds)
	}
	if roleTokenRefreshLead != 12*time.Minute || roleTokenRefreshLead <= natscred.ServiceRenewBefore {
		t.Fatalf("the command replaces a token with %s left, want 12m0s, more than the %s the keeper needs", roleTokenRefreshLead, natscred.ServiceRenewBefore)
	}
	for _, row := range []struct {
		name             string
		remaining, delay time.Duration
	}{
		{"an hour token", time.Hour, 48 * time.Minute},
		{"an hour token that took a second to arrive", time.Hour - time.Second, 48*time.Minute - time.Second},
		{"a token with twice the lead left", 24 * time.Minute, 12 * time.Minute},
		{"a token with less than twice the lead left", 20 * time.Minute, 8 * time.Minute},
		{"a five-minute token", 5 * time.Minute, 2 * time.Second},
		{"a token about to expire", time.Millisecond, 2 * time.Second},
	} {
		if got := roleTokenRefreshDelay(row.remaining); got != row.delay {
			t.Errorf("%s: the next request comes after %s, want %s", row.name, got, row.delay)
		} else if row.remaining >= 2*roleTokenRefreshLead && row.remaining-got < roleTokenRefreshLead {
			t.Errorf("%s: the next request leaves %s of the token, want at least %s", row.name, row.remaining-got, roleTokenRefreshLead)
		}
	}
	now := time.Now()
	for _, row := range []struct {
		name    string
		session aws.Credentials
		seconds int32
	}{
		{"a session that does not expire", aws.Credentials{}, 3600},
		{"a six-hour session", aws.Credentials{CanExpire: true, Expires: now.Add(6 * time.Hour)}, 3600},
		{"a session with 40 minutes left", aws.Credentials{CanExpire: true, Expires: now.Add(40 * time.Minute)}, 2370},
		{"a session with 20 seconds left", aws.Credentials{CanExpire: true, Expires: now.Add(20 * time.Second)}, 0},
	} {
		if got := roleTokenSeconds(row.session, now); got != row.seconds {
			t.Errorf("%s: the command asks for %d seconds, want %d", row.name, got, row.seconds)
		}
	}
}

// TestAWSRoleTokenNamesWhyAWSRefusedWithoutItsMessage checks the error code and HTTP status.
// The error keeps the SDK cause and excludes the service's message or a malformed code.
func TestAWSRoleTokenNamesWhyAWSRefusedWithoutItsMessage(t *testing.T) {
	const secret = "fixture.refusal-message.must-stay-private"
	for _, row := range []struct {
		name, code, want string
		status           int
		unsafeCode       bool
		cause            func(error) bool
	}{
		{"federation off for the account", "OutboundWebIdentityFederationDisabledException",
			"refused: OutboundWebIdentityFederationDisabledException: outbound web identity federation is off for this AWS account. Run aws iam enable-outbound-web-identity-federation",
			http.StatusForbidden, false, func(err error) bool {
				return errors.As(err, new(*types.OutboundWebIdentityFederationDisabledException))
			}},
		{"a role without the permission", "AccessDenied",
			"refused: AccessDenied: the task role needs sts:GetWebIdentityToken for this audience with sts:DurationSeconds of at most 3600, sts:SigningAlgorithm RS256 and sts:SubjectMode AWSIdentity",
			http.StatusForbidden, false, roleTokenErrorCode("AccessDenied")},
		{"a session that ends before the token", "SessionDurationEscalationException",
			"refused: SessionDurationEscalationException: the task role's session ends sooner than the requested token would",
			http.StatusBadRequest, false, func(err error) bool { return errors.As(err, new(*types.SessionDurationEscalationException)) }},
		{"an unfamiliar code", "FixturePrivateCredentialCanary", "refused: FixturePrivateCredentialCanary",
			http.StatusBadRequest, false, roleTokenErrorCode("FixturePrivateCredentialCanary")},
		{"a malformed code", "fixture.code.must-stay-private", "refused: an error code that is not printed",
			http.StatusBadRequest, true, roleTokenErrorCode("fixture.code.must-stay-private")},
	} {
		t.Run(row.name, func(t *testing.T) {
			path, err := roleTokenAttempt(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/xml")
				w.WriteHeader(row.status)
				_, _ = fmt.Fprint(w, roleTokenRefusalBody(row.code, secret))
			})
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the refusal reads %v, want it to hold %q", err, row.want)
			}
			status := fmt.Sprintf("HTTP %d", row.status)
			if !strings.Contains(err.Error(), status) {
				t.Errorf("the refusal reads %v, want it to hold %q", err, status)
			}
			if strings.Contains(err.Error(), secret) || (row.unsafeCode && strings.Contains(err.Error(), row.code)) {
				t.Fatalf("the refusal printed text the server chose: %v", err)
			}
			if !row.cause(err) {
				t.Fatal("the refusal lost the AWS SDK's error as its cause")
			}
			if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Fatalf("a refused request wrote the token file: %v", statErr)
			}
		})
	}
	t.Run("an expired token", func(t *testing.T) {
		path, err := roleTokenAttempt(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/xml")
			writeRoleTokenFixture(w, secret, time.Now().Add(-time.Minute))
		})
		if err == nil || !strings.Contains(err.Error(), "already expired") || strings.Contains(err.Error(), secret) {
			t.Fatalf("an expired token was reported as %v, want it named expired without the token", err)
		}
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("an expired token was published: %v", statErr)
		}
	})
	t.Run("no credentials", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
		defer server.Close()
		setRoleTokenFixtureEnv(t, server.URL)
		withoutAWSCredentials(t)
		cfg, err := loadRoleTokenConfig(t.Context(), roleTokenEndpointTimeout)
		if err != nil {
			t.Fatal(err)
		}
		writer := &roleTokenWriter{client: roleTokenClient(cfg), credentials: cfg.Credentials, audience: "fixture-audience", path: filepath.Join(t.TempDir(), "token"), uid: -1}
		_, err = writer.refresh(t.Context())
		if err == nil || !strings.HasPrefix(err.Error(), "could not read the task role's AWS credentials") || calls.Load() != 0 {
			t.Fatalf("with no credentials the call reported %v after %d STS requests, want a credentials failure before STS", err, calls.Load())
		}
	})
}

func TestAWSRoleTokenReportsHTTPStatusWhenSTSBodyTimesOut(t *testing.T) {
	const canary = "fixture.partial-error.must-stay-private"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "<ErrorResponse>"+canary)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	cfg, err := loadRoleTokenConfig(t.Context(), roleTokenEndpointTimeout)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "token")
	writer := &roleTokenWriter{client: roleTokenClient(cfg), credentials: cfg.Credentials,
		audience: "fixture-audience", path: path, uid: -1}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = writer.refresh(ctx)
	var response interface{ HTTPStatusCode() int }
	if !errors.As(err, &response) || response.HTTPStatusCode() != http.StatusServiceUnavailable {
		t.Fatalf("the partial response did not retain the SDK HTTP status: %v", err)
	}
	if !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "HTTP 503") || strings.Contains(err.Error(), canary) {
		t.Fatalf("the diagnostic should include the timeout and received HTTP status while masking the partial body: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the partial response published a file: %v", err)
	}
}

// TestAWSRoleTokenKeepsIssuingWhileTheRoleSessionRotates: ECS hands a task its next role session
// only minutes before the old one ends, and STS refuses a token that would outlive the session it is
// asked on. The command asks for a token that ends with the old session, then for a full hour once
// the session's source hands out the next session. While the source keeps the old session, the
// command keeps the published token.
func TestAWSRoleTokenKeepsIssuingWhileTheRoleSessionRotates(t *testing.T) {
	const oldToken = "fixture.old-session.role-token"
	const newToken = "fixture.new-session.role-token"
	for _, row := range []struct {
		name   string
		rotate bool
	}{
		{"the source hands out the next session", true},
		{"the source keeps the old session", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			oldEnds := time.Now().Add(10*time.Minute + 35*time.Second).Truncate(time.Second)
			var rotated atomic.Bool
			var reads, oldCalls, newCalls atomic.Int32
			var oldSeconds atomic.Int64
			sessions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				key, session, ends := "ASIAOLDSESSION", "fixture-old-session", oldEnds
				if rotated.Load() {
					key, session, ends = "ASIANEWSESSION", "fixture-new-session", time.Now().Add(6*time.Hour)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"AccessKeyId":%q,"SecretAccessKey":"fixture-signing-key","Token":%q,"Expiration":%q}`,
					key, session, ends.UTC().Format(time.RFC3339))
			}))
			defer sessions.Close()
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/xml")
				auth, session := r.Header.Get("Authorization"), r.Header.Get("X-Amz-Security-Token")
				ends, token, calls := oldEnds, oldToken, &oldCalls
				switch {
				case strings.Contains(auth, "Credential=ASIANEWSESSION/") && session == "fixture-new-session":
					ends, token, calls = time.Now().Add(6*time.Hour), newToken, &newCalls
				case !strings.Contains(auth, "Credential=ASIAOLDSESSION/") || session != "fixture-old-session":
					t.Error("STS received a request signed with neither session")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				calls.Add(1)
				seconds, err := strconv.Atoi(r.FormValue("DurationSeconds"))
				expires := time.Now().Add(time.Duration(seconds) * time.Second)
				if err != nil || seconds < 60 || seconds > 3600 || expires.After(ends) {
					t.Errorf("STS refused a %d-second request that did not fit its signing session", seconds)
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprint(w, roleTokenRefusalBody("SessionDurationEscalationException", "fixture-refusal"))
					return
				}
				if token == newToken && seconds != 3600 {
					t.Errorf("the request on the next session asked for %d seconds, want 3600", seconds)
				}
				if token == oldToken {
					oldSeconds.Store(int64(seconds))
					rotated.Store(row.rotate)
				}
				writeRoleTokenFixture(w, token, expires)
			}))
			defer service.Close()
			setRoleTokenFixtureEnv(t, service.URL)
			withoutAWSCredentials(t)
			t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", sessions.URL+"/credentials")

			path := filepath.Join(t.TempDir(), "token")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var stderr bytes.Buffer
			done := make(chan int, 1)
			go func() {
				done <- run(ctx, []string{"aws-role-token", "--audience", "fixture-audience", "--file", path}, io.Discard, &stderr, openers{})
			}()
			waitForRoleTokenFile(t, ctx, done, path, "", oldToken)
			if seconds := oldSeconds.Load(); seconds < 540 || seconds > 605 {
				t.Fatalf("the request on the old session asked for %d seconds, want what its 10m35s leave after the cushion", seconds)
			}
			oldInfo, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if row.rotate {
				waitForRoleTokenFile(t, ctx, done, path, oldToken, newToken)
				if info, err := os.Stat(path); err != nil || info.ModTime().Before(time.Now().Add(59*time.Minute)) {
					t.Fatalf("the token on the next session does not last an hour: %v", err)
				}
			} else {
				for reads.Load() < 4 && ctx.Err() == nil {
					time.Sleep(10 * time.Millisecond)
				}
			}
			cancel()
			if code := <-done; code != 0 {
				t.Fatalf("exit %d after cancellation, want 0", code)
			}
			wantNew := int32(0)
			if row.rotate {
				wantNew = 1
			}
			if oldCalls.Load() != 1 || newCalls.Load() != wantNew {
				t.Fatalf("STS saw %d requests on the old session and %d on the next, want 1 and %d", oldCalls.Load(), newCalls.Load(), wantNew)
			}
			if !row.rotate {
				if reads.Load() < 4 {
					t.Fatalf("the command read the role session %d times, want it read again while the session is short", reads.Load())
				}
				info, err := os.Stat(path)
				data, readErr := os.ReadFile(path)
				if err != nil || readErr != nil || string(data) != oldToken || !info.ModTime().Equal(oldInfo.ModTime()) {
					t.Fatalf("a short session replaced the published token: %v %v", err, readErr)
				}
				if !strings.Contains(stderr.String(), "keeps the published token and reads the session again") {
					t.Errorf("the command did not say it keeps the published token: %q", stderr.String())
				}
			}
			if strings.Contains(stderr.String(), "SessionDurationEscalationException") {
				t.Errorf("STS refused a token that outlived its session: %q", stderr.String())
			}
			for _, secret := range []string{"fixture-old-session", "fixture-new-session", "fixture-signing-key", "fixture-refusal", oldToken, newToken} {
				if strings.Contains(stderr.String(), secret) {
					t.Errorf("the command printed %q", secret)
				}
			}
		})
	}
}

func TestAWSRoleTokenChecksForANewSessionBeforeShortening(t *testing.T) {
	checkRoleTokenReadsFreshSession(t, 40*time.Minute)
}

func TestAWSRoleTokenReadsNewSessionEvenWhenCachedOneFits(t *testing.T) {
	checkRoleTokenReadsFreshSession(t, 2*time.Hour)
}

func checkRoleTokenReadsFreshSession(t *testing.T, oldLifetime time.Duration) {
	t.Helper()
	var reads, calls atomic.Int32
	sessions := aws.NewCredentialsCache(aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		key, expiry := "ASIAOLDSESSION", time.Now().Add(oldLifetime)
		if reads.Add(1) > 1 {
			key, expiry = "ASIANEWSESSION", time.Now().Add(6*time.Hour)
		}
		return aws.Credentials{AccessKeyID: key, SecretAccessKey: "fixture-key", SessionToken: "fixture-session",
			CanExpire: true, Expires: expiry}, nil
	}))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		if calls.Add(1) == 1 {
			if !strings.Contains(r.Header.Get("Authorization"), "Credential=ASIAOLDSESSION/") {
				t.Error("the first STS request did not use the first session")
			}
			writeRoleTokenFixture(w, "fixture.old.role-token", time.Now().Add(5*time.Minute))
			return
		}
		if r.FormValue("DurationSeconds") != "3600" ||
			!strings.Contains(r.Header.Get("Authorization"), "Credential=ASIANEWSESSION/") {
			t.Error("STS received a request signed with the old session while a new session was available")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		writeRoleTokenFixture(w, "fixture.new.role-token", time.Now().Add(time.Hour))
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	cfg, err := loadRoleTokenConfig(t.Context(), roleTokenEndpointTimeout)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Credentials = sessions
	writer := &roleTokenWriter{client: roleTokenClient(cfg), credentials: sessions, audience: "fixture-audience",
		path: filepath.Join(t.TempDir(), "token"), uid: -1}
	if _, err := writer.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if expiry, err := writer.refresh(t.Context()); err != nil || expiry.Before(time.Now().Add(59*time.Minute)) {
		t.Fatalf("the available new role session did not yield an hour of validity: %v", err)
	}
}

func TestAWSRoleTokenRenewsWithValidSessionWhenFreshReadFails(t *testing.T) {
	lookupErr := errors.New("the fixture credentials endpoint is unavailable")
	t.Run("endpoint unavailable", func(t *testing.T) {
		checkRoleTokenFallback(t, aws.Credentials{}, lookupErr, true)
	})
	t.Run("endpoint unavailable and fallback too short", func(t *testing.T) {
		checkRoleTokenFallback(t, aws.Credentials{}, lookupErr, false)
	})
	t.Run("empty credentials", func(t *testing.T) {
		checkRoleTokenFallback(t, aws.Credentials{}, nil, true)
	})
	t.Run("expired credentials", func(t *testing.T) {
		expired := aws.Credentials{AccessKeyID: "ASIAEXPIRED", SecretAccessKey: "fixture-expired-key",
			SessionToken: "fixture-expired-session", CanExpire: true, Expires: time.Now().Add(-time.Minute)}
		checkRoleTokenFallback(t, expired, nil, true)
	})
}

func checkRoleTokenFallback(t *testing.T, unusable aws.Credentials, lookupErr error, extends bool) {
	t.Helper()
	var reads, calls atomic.Int32
	expires := time.Now().Add(2 * time.Hour)
	firstTokenEnds := time.Now().Add(5 * time.Minute)
	if !extends {
		expires = time.Now().Add(5 * time.Minute)
		firstTokenEnds = expires.Add(-30 * time.Second)
	}
	sessions := aws.NewCredentialsCache(aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		if reads.Add(1) > 1 {
			return unusable, lookupErr
		}
		return aws.Credentials{AccessKeyID: "ASIAOLDSESSION", SecretAccessKey: "fixture-key", SessionToken: "fixture-session",
			CanExpire: true, Expires: expires}, nil
	}))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Authorization"), "Credential=ASIAOLDSESSION/") ||
			(extends && r.FormValue("DurationSeconds") != "3600") {
			t.Error("STS did not receive a request signed with the usable session")
		}
		w.Header().Set("Content-Type", "text/xml")
		if calls.Add(1) == 1 {
			writeRoleTokenFixture(w, "fixture.first.role-token", firstTokenEnds)
			return
		}
		writeRoleTokenFixture(w, "fixture.next.role-token", time.Now().Add(time.Hour))
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	cfg, err := loadRoleTokenConfig(t.Context(), roleTokenEndpointTimeout)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "token")
	writer := &roleTokenWriter{client: roleTokenClient(cfg), credentials: sessions, audience: "fixture-audience", path: path, uid: -1}
	if _, err := writer.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	expiry, err := writer.refresh(t.Context())
	wantCalls, wantToken := int32(2), "fixture.next.role-token"
	if extends {
		if err != nil || expiry.Before(time.Now().Add(59*time.Minute)) {
			t.Fatalf("the usable previous session did not renew the token after an unusable response: %v", err)
		}
	} else {
		wantCalls, wantToken = 1, "fixture.first.role-token"
		if !errors.Is(err, lookupErr) || !strings.Contains(err.Error(), "could not read the task role's AWS credentials") {
			t.Fatalf("a fallback too short to extend should explain the failed source read: %v", err)
		}
	}
	if reads.Load() != 2 || calls.Load() != wantCalls {
		t.Fatalf("got %d source reads and %d STS requests, want two reads and %d requests", reads.Load(), calls.Load(), wantCalls)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != wantToken {
		t.Fatalf("the writer did not keep the expected token file: %v", err)
	}
}

func TestAWSRoleTokenCredentialEndpointKeepsSDKRedirectPolicy(t *testing.T) {
	var redirected atomic.Bool
	credentials := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/credentials" {
			http.Redirect(w, r, "/replacement", http.StatusFound)
			return
		}
		redirected.Store(true)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer credentials.Close()
	setRoleTokenFixtureEnv(t, credentials.URL)
	withoutAWSCredentials(t)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", credentials.URL+"/credentials")
	cfg, err := loadRoleTokenConfig(t.Context(), roleTokenEndpointTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Credentials.Retrieve(t.Context()); err == nil || redirected.Load() {
		t.Fatalf("the SDK credential client followed a 302 redirect or accepted it: %v", err)
	}
}

func TestAWSRoleTokenRecoversFromAStalledEndpointAndExplainsRefusals(t *testing.T) {
	const private = "fixture.refusal-detail.must-stay-private"
	var reads, calls atomic.Int32
	var unavailable atomic.Bool
	releaseStall := make(chan struct{})
	credentials := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			select {
			case <-r.Context().Done():
			case <-releaseStall:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if unavailable.Load() {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"Code":"AccessDenied","Message":%q}`, private)
			return
		}
		expires := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
		_, _ = fmt.Fprintf(w, `{"AccessKeyId":"ASIAUSABLE","SecretAccessKey":"fixture-key","Token":"fixture-session","Expiration":%q}`, expires)
	}))
	defer credentials.Close()
	defer close(releaseStall)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		if !strings.Contains(r.Header.Get("Authorization"), "Credential=ASIAUSABLE/") {
			t.Error("STS did not receive a request signed with the usable session")
		}
		switch calls.Add(1) {
		case 1:
			writeRoleTokenFixture(w, "fixture.first.role-token", time.Now().Add(5*time.Minute))
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, roleTokenRefusalBody("Throttling", private))
		case 3:
			writeRoleTokenFixture(w, "fixture.full-hour.role-token", time.Now().Add(time.Hour))
		default:
			t.Error("STS received a request after the current token could no longer be extended")
		}
	}))
	defer service.Close()
	setRoleTokenFixtureEnv(t, service.URL)
	withoutAWSCredentials(t)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", credentials.URL+"/credentials")
	cfg, err := loadRoleTokenConfig(t.Context(), 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "token")
	writer := &roleTokenWriter{client: roleTokenClient(cfg), credentials: cfg.Credentials, audience: "fixture-audience", path: path, uid: -1}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if _, err = writer.refresh(ctx); err != nil {
		_, err = writer.refresh(ctx)
	}
	if err != nil || reads.Load() < 2 || calls.Load() != 1 {
		t.Fatalf("the credential endpoint did not recover after its first stalled request: %v", err)
	}
	if _, err := writer.refresh(t.Context()); err == nil || !strings.Contains(err.Error(), "refused: Throttling (HTTP 400)") ||
		strings.Contains(err.Error(), private) || !roleTokenErrorCode("Throttling")(err) {
		t.Fatalf("STS throttling should show its code and status without the response text: %v", err)
	}
	unavailable.Store(true)
	if _, err := writer.refresh(t.Context()); err != nil {
		t.Fatalf("the writer could not use its previous session during the outage: %v", err)
	}
	if _, err := writer.refresh(t.Context()); err == nil || !strings.Contains(err.Error(), "could not read the task role's AWS credentials") ||
		strings.Contains(err.Error(), private) || calls.Load() != 3 {
		t.Fatalf("the writer should explain the outage once the saved session cannot extend the file: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "fixture.full-hour.role-token" {
		t.Fatalf("the writer did not keep the last published token: %v", err)
	}
	service.Close()
	unavailable.Store(false)
	writer.current = time.Time{}
	if _, err := writer.refresh(t.Context()); err == nil || !strings.Contains(err.Error(), "check the regional STS endpoint and task network") ||
		strings.Contains(err.Error(), "HTTP 0") {
		t.Fatalf("a refused connection should name the endpoint and network without an HTTP status: %v", err)
	}
}

func TestAWSRoleTokenUsesCredentialsThatArrivedAfterDeadline(t *testing.T) {
	var reads, calls atomic.Int32
	ready := make(chan struct{})
	sessions := aws.NewCredentialsCache(aws.CredentialsProviderFunc(func(ctx context.Context) (aws.Credentials, error) {
		if reads.Add(1) != 1 {
			return aws.Credentials{}, errors.New("the only available session was returned by the first read")
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return aws.Credentials{}, ctx.Err()
		}
		return aws.Credentials{AccessKeyID: "ASIALATESESSION", SecretAccessKey: "fixture-key", SessionToken: "fixture-session",
			CanExpire: true, Expires: time.Now().Add(2 * time.Hour)}, nil
	}))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.FormValue("DurationSeconds") != "3600" ||
			!strings.Contains(r.Header.Get("Authorization"), "Credential=ASIALATESESSION/") {
			t.Error("STS did not receive an hour-long request signed with the late session")
		}
		w.Header().Set("Content-Type", "text/xml")
		writeRoleTokenFixture(w, "fixture.first.role-token", time.Now().Add(time.Hour))
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	cfg, err := loadRoleTokenConfig(t.Context(), roleTokenEndpointTimeout)
	if err != nil {
		t.Fatal(err)
	}
	writer := &roleTokenWriter{client: roleTokenClient(cfg), credentials: sessions, audience: "fixture-audience",
		path: filepath.Join(t.TempDir(), "token"), uid: -1}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, err = writer.refresh(ctx)
	cancel()
	close(ready)
	if !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 0 {
		t.Fatalf("the first read should time out before STS is called: %v", err)
	}
	if _, err := sessions.Retrieve(t.Context()); err != nil || reads.Load() != 1 {
		t.Fatalf("the first SDK read did not finish: %d reads, %v", reads.Load(), err)
	}
	if expiry, err := writer.refresh(t.Context()); err != nil || expiry.Before(time.Now().Add(59*time.Minute)) {
		t.Fatalf("the retry discarded credentials that arrived after the deadline: %v", err)
	}
	if reads.Load() != 1 || calls.Load() != 1 {
		t.Fatalf("got %d source reads and %d STS requests, want one of each", reads.Load(), calls.Load())
	}
}

func TestAWSRoleTokenKeepsAnExistingLongerLivedFile(t *testing.T) {
	const old = "fixture.previous.role-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("STS received a request that cannot extend the existing token")
		w.Header().Set("Content-Type", "text/xml")
		writeRoleTokenFixture(w, "fixture.short.role-token", time.Now().Add(4*time.Minute))
	}))
	defer server.Close()
	session := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		expires := time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)
		_, _ = fmt.Fprintf(w, `{"AccessKeyId":"ASIAOLDSESSION","SecretAccessKey":"fixture-key","Token":"fixture-session","Expiration":%q}`, expires)
	}))
	defer session.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	withoutAWSCredentials(t)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", session.URL+"/credentials")
	path := filepath.Join(t.TempDir(), "token")
	writeCurrentRoleTokenFile(t, path, old)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var stderr bytes.Buffer
	if code := run(ctx, []string{"aws-role-token", "--audience", "fixture-audience", "--file", path},
		io.Discard, &stderr, openers{}); code != 0 {
		t.Fatalf("the writer exited %d after cancellation", code)
	}
	if current, err := os.ReadFile(path); err != nil || string(current) != old ||
		!strings.Contains(stderr.String(), "keeps the published token") {
		t.Fatalf("the writer failed to retain its existing file: %v, %s", err, stderr.String())
	}
}

func TestAWSRoleTokenKeepsFileWhenSTSExpiresBeforeIt(t *testing.T) {
	const old = "fixture.previous.role-token"
	path := filepath.Join(t.TempDir(), "token")
	writeCurrentRoleTokenFile(t, path, old)
	expires := roleTokenFileExpiry(path)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.FormValue("DurationSeconds") != "3600" {
			t.Error("STS did not receive an hour-long request")
		}
		w.Header().Set("Content-Type", "text/xml")
		writeRoleTokenFixture(w, "fixture.short.role-token", expires.Add(-time.Minute))
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	cfg, err := loadRoleTokenConfig(t.Context(), roleTokenEndpointTimeout)
	if err != nil {
		t.Fatal(err)
	}
	writer := &roleTokenWriter{client: roleTokenClient(cfg), credentials: cfg.Credentials,
		audience: "fixture-audience", path: path, uid: -1, current: expires}
	if _, err := writer.refresh(t.Context()); err == nil || !strings.Contains(err.Error(), "ends no later than the published one") {
		t.Fatalf("STS returned an earlier expiration, but refresh reported %v", err)
	}
	if current, err := os.ReadFile(path); err != nil || string(current) != old ||
		!roleTokenFileExpiry(path).Equal(expires) || calls.Load() != 1 {
		t.Fatalf("the writer failed to retain its existing file after one STS request: %v", err)
	}
}

func roleTokenAttempt(t *testing.T, sts http.HandlerFunc) (string, error) {
	t.Helper()
	server := httptest.NewServer(sts)
	t.Cleanup(server.Close)
	setRoleTokenFixtureEnv(t, server.URL)
	cfg, err := loadRoleTokenConfig(t.Context(), roleTokenEndpointTimeout)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "token")
	writer := &roleTokenWriter{client: roleTokenClient(cfg), credentials: cfg.Credentials, audience: "fixture-audience", path: path, uid: -1}
	_, err = writer.refresh(t.Context())
	return path, err
}

func roleTokenRefusalBody(code, message string) string {
	return `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type><Code>` + code +
		`</Code><Message>` + message + `</Message></Error><RequestId>fixture-refused</RequestId></ErrorResponse>`
}

func roleTokenErrorCode(code string) func(error) bool {
	return func(err error) bool {
		var api interface{ ErrorCode() string }
		return errors.As(err, &api) && api.ErrorCode() == code
	}
}

func withoutAWSCredentials(t *testing.T) {
	t.Helper()
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_WEB_IDENTITY_TOKEN_FILE",
		"AWS_ROLE_ARN", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_AUTHORIZATION_TOKEN"} {
		t.Setenv(name, "")
	}
}

func TestAWSRoleTokenSignInChecksTheRoleAndTheLogin(t *testing.T) {
	const token = "fixture-header.fixture-payload.fixture_signature-0"
	const audience = "https://broker.example.test/nats"
	const role = "arn:aws:iam::000000000000:role/envoy/example-store-reader"
	var caller atomic.Value
	caller.Store("arn:aws:sts::000000000000:assumed-role/example-store-reader/i-0123456789abcdef0")
	var identities, mints atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		switch r.PostForm.Get("Action") {
		case "GetCallerIdentity":
			identities.Add(1)
			_, _ = fmt.Fprintf(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult>`+
				`<Arn>%s</Arn><UserId>AROAEXAMPLE:i-0123456789abcdef0</UserId><Account>000000000000</Account></GetCallerIdentityResult>`+
				`<ResponseMetadata><RequestId>fixture-identity</RequestId></ResponseMetadata></GetCallerIdentityResponse>`, caller.Load())
		case "GetWebIdentityToken":
			mints.Add(1)
			if r.PostForm.Get("Audience.member.1") != audience {
				t.Error("STS received the wrong audience")
			}
			writeRoleTokenFixture(w, token, time.Now().Add(time.Hour))
		default:
			t.Errorf("unexpected STS action %q", r.PostForm.Get("Action"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: natscred.ClickHouseUser, Password: token})
	signIn := func(t *testing.T, args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		code := run(ctx, append([]string{"aws-role-token"}, args...), &stdout, &stderr, openers{})
		require.Empty(t, stdout.String())
		if strings.Contains(stderr.String(), token) {
			t.Fatal("the command printed the token")
		}
		return code, stderr.String()
	}
	as := func(role, user string) []string {
		return []string{"--sign-in", "--audience", audience, "--role", role, "--nats", hub.URL(), "--nats-user", user}
	}

	for _, tc := range []struct{ name, flag string }{
		{"a file", "--file"},
		{"an owner", "--owner"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			code, out := signIn(t, append(as(role, natscred.ClickHouseUser), tc.flag, "/run/token")...)
			require.Equal(t, 2, code)
			require.Contains(t, out, "--sign-in writes no file")
		})
	}
	for _, tc := range []struct{ name, role string }{
		{"a user ARN", "arn:aws:iam::000000000000:user/example"},
		{"a role ARN without a name", "arn:aws:iam::000000000000:role/"},
		{"no ARN", "example-store-reader"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			code, out := signIn(t, as(tc.role, natscred.ClickHouseUser)...)
			require.Equal(t, 2, code)
			require.Contains(t, out, "--role must be the ARN of an IAM role")
		})
	}
	t.Run("refuses a URL with a password", func(t *testing.T) {
		args := as(role, natscred.ClickHouseUser)
		args[6] = "nats://clickhouse:fixture-url-password@" + strings.TrimPrefix(hub.URL(), "nats://")
		code, out := signIn(t, args...)
		require.Equal(t, 2, code)
		require.Contains(t, out, "--nats needs the NATS servers")
		require.NotContains(t, out, "fixture-url-password")
	})
	t.Run("refuses a URL that does not parse, without printing it", func(t *testing.T) {
		args := as(role, natscred.ClickHouseUser)
		args[6] = hub.URL() + "," + hub.URL() + "/fixture-%zz?fixture-query=fixture-value"
		code, out := signIn(t, args...)
		require.Equal(t, 2, code, out)
		require.Contains(t, out, "--nats server 2: it does not parse as a URL")
		require.NotContains(t, out, "fixture-", "a proxy's path or query can carry a credential")
	})
	t.Run("refuses --role without --sign-in", func(t *testing.T) {
		code, out := signIn(t, "--audience", audience, "--file", filepath.Join(t.TempDir(), "token"), "--role", role)
		require.Equal(t, 2, code)
		require.Contains(t, out, "--role, --nats and --nats-user go with --sign-in")
	})
	require.Zero(t, identities.Load()+mints.Load(), "a refused invocation calls no STS")

	code, out := signIn(t, as(role, natscred.ClickHouseUser)...)
	require.Equal(t, 0, code, out)
	require.Contains(t, out, hub.URL()+" admitted the token of "+role+" as clickhouse")
	require.EqualValues(t, 1, mints.Load())

	withQuery := as(role, natscred.ClickHouseUser)
	withQuery[6] = hub.URL() + "/fixture-path?fixture-query=fixture-value"
	code, out = signIn(t, withQuery...)
	require.Equal(t, 0, code, out)
	require.Contains(t, out, hub.URL()+" admitted the token of "+role+" as clickhouse")
	require.NotContains(t, out, "fixture-", "the output names the server by its scheme and host alone, as a proxy's path or query can carry a credential")
	require.EqualValues(t, 2, mints.Load())

	code, out = signIn(t, as(role, natscred.ServiceUser)...)
	require.Equal(t, 1, code, "control: NATS refuses the token as another user")
	require.Contains(t, out, "NATS did not admit the token of "+role+" as service")
	require.Contains(t, strings.ToLower(out), "authorization violation")

	for _, other := range []string{
		"arn:aws:sts::000000000000:assumed-role/example-store-instance-role/i-0123456789abcdef0",
		"arn:aws:sts::111111111111:assumed-role/example-store-reader/i-0123456789abcdef0",
	} {
		caller.Store(other)
		before := mints.Load()
		code, out = signIn(t, as(role, natscred.ClickHouseUser)...)
		require.Equal(t, 1, code, "credentials of another role do not pass: %s", other)
		require.Contains(t, out, "the AWS credentials are "+other+", not a session of "+role)
		require.Equal(t, before, mints.Load(), "the command asks for no token with the credentials of another role")
	}
}

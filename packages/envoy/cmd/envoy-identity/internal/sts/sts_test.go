package sts

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

type answer struct {
	token, code string
	life        time.Duration
}

// fakeSTS answers GetWebIdentityToken as STS's query protocol does, one answer per call in order, the last repeated;
// an answer with a code is that error.
type fakeSTS struct {
	mu      sync.Mutex
	answers []answer
	calls   []url.Values
}

func (f *fakeSTS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	a := f.answers[min(len(f.calls), len(f.answers)-1)]
	f.calls = append(f.calls, r.PostForm)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/xml")
	if a.code != "" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type>`+
			`<Code>%s</Code><Message>refused</Message></Error><RequestId>example-request</RequestId></ErrorResponse>`, a.code)
		return
	}
	_, _ = fmt.Fprintf(w, `<GetWebIdentityTokenResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetWebIdentityTokenResult>`+
		`<WebIdentityToken>%s</WebIdentityToken><Expiration>%s</Expiration></GetWebIdentityTokenResult>`+
		`<ResponseMetadata><RequestId>example-request</RequestId></ResponseMetadata></GetWebIdentityTokenResponse>`,
		a.token, time.Now().Add(a.life).UTC().Format(time.RFC3339Nano))
}

func (f *fakeSTS) seen() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.calls...)
}

const jwt = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJyb2xlIn0.signature"

const signingKey = "example-signing-key"

type session struct{ expires time.Time }

func (s session) Retrieve(context.Context) (aws.Credentials, error) {
	return aws.Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: signingKey, CanExpire: true, Expires: s.expires}, nil
}

func minterOf(t *testing.T, f *fakeSTS, expires time.Time) minter {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	creds := session{expires: expires}
	client := sts.New(sts.Options{Region: "us-west-2", BaseEndpoint: aws.String(server.URL), Credentials: creds, RetryMaxAttempts: 1})
	return minter{client: client, credentials: creds, audience: "envoy-nats", seconds: 3600}
}

// serve points the AWS SDK of Command at f alone, as a test that puts a fake issuer in place of STS does:
// AWS_ENDPOINT_URL_STS and static credentials, no shared configuration and no instance metadata.
func serve(t *testing.T, f *fakeSTS, region string) {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	for key, value := range map[string]string{
		"AWS_ENDPOINT_URL_STS": server.URL, "AWS_ENDPOINT_URL": "", "AWS_ACCESS_KEY_ID": "AKIDEXAMPLE",
		"AWS_SECRET_ACCESS_KEY": signingKey, "AWS_SESSION_TOKEN": "", "AWS_PROFILE": "",
		"AWS_CONFIG_FILE": filepath.Join(dir, "config"), "AWS_SHARED_CREDENTIALS_FILE": filepath.Join(dir, "credentials"),
		"AWS_REGION": region, "AWS_DEFAULT_REGION": "", "AWS_EC2_METADATA_DISABLED": "true", "AWS_MAX_ATTEMPTS": "1",
	} {
		t.Setenv(key, value)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestTheWriterKeepsTheTokenFileOfTheTaskRole(t *testing.T) {
	f := &fakeSTS{answers: []answer{{token: jwt, life: time.Hour}}}
	serve(t, f, "us-west-2")
	file := filepath.Join(t.TempDir(), "token")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	stderr, done := &lockedBuffer{}, make(chan int, 1)
	go func() {
		done <- Command(ctx, []string{"--audience", "envoy-nats", "--token-file", file}, &bytes.Buffer{}, stderr)
	}()
	testwait.Until(t, "the token file to hold STS's token", func() (string, bool) {
		got, err := os.ReadFile(file)
		return string(got), err == nil && string(got) == jwt
	})
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), info.Mode().Perm(), "the service that reads the file runs as another user than the writer")
	testwait.Until(t, "the line the stale-token alarm counts", func() (string, bool) {
		return stderr.String(), strings.Contains(stderr.String(), "envoy-identity sts: token written")
	})
	cancel()
	require.Equal(t, 0, testwait.Receive(t, "the writer's exit once stopped", done), "a writer stopped by its signal exits 0")
}

func TestTheWriterAsksForAnRS256TokenOfTheCalloutsAudienceForAnHour(t *testing.T) {
	f := &fakeSTS{answers: []answer{{token: jwt, life: time.Hour}}}
	token, life, err := minterOf(t, f, time.Now().Add(6*time.Hour)).mint(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, jwt, string(token))
	require.InDelta(t, time.Hour.Seconds(), life.Seconds(), 60)
	call := f.seen()[0]
	require.Equal(t, "GetWebIdentityToken", call.Get("Action"))
	require.Equal(t, []string{"envoy-nats"}, call["Audience.member.1"])
	require.Equal(t, "RS256", call.Get("SigningAlgorithm"), "the auth service verifies RS256 alone")
	require.Equal(t, "3600", call.Get("DurationSeconds"), "the auth service takes a service token that lives an hour at most")
}

func TestTheWriterAsksForTheLifetimeItIsGiven(t *testing.T) {
	f := &fakeSTS{answers: []answer{{token: jwt, life: time.Minute}}}
	serve(t, f, "us-west-2")
	file := filepath.Join(t.TempDir(), "token")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := make(chan int, 1)
	go func() {
		done <- Command(ctx, []string{"--audience", "envoy-nats", "--token-file", file, "--lifetime", "1m"}, &bytes.Buffer{}, &lockedBuffer{})
	}()
	testwait.Until(t, "the token file to hold STS's token", func() (string, bool) {
		got, err := os.ReadFile(file)
		return string(got), err == nil && string(got) == jwt
	})
	cancel()
	require.Equal(t, 0, testwait.Receive(t, "the writer's exit once stopped", done))
	require.Equal(t, "60", f.seen()[0].Get("DurationSeconds"))
}

func TestTheWriterAsksAgainForATokenThatEndsWithTheSession(t *testing.T) {
	f := &fakeSTS{answers: []answer{{code: "SessionDurationEscalationException"}, {token: jwt, life: 20 * time.Minute}}}
	token, _, err := minterOf(t, f, time.Now().Add(20*time.Minute)).mint(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, jwt, string(token))
	calls := f.seen()
	require.Len(t, calls, 2)
	seconds, err := strconv.Atoi(calls[1].Get("DurationSeconds"))
	require.NoError(t, err)
	require.True(t, seconds >= 60 && seconds <= 20*60, "the second ask is for the session's remaining %d s at most", seconds)
}

func TestTheWriterNamesFederationTurnedOff(t *testing.T) {
	f := &fakeSTS{answers: []answer{{code: "OutboundWebIdentityFederationDisabledException"}}}
	_, _, err := minterOf(t, f, time.Now().Add(time.Hour)).mint(testwait.Context(t))
	require.ErrorContains(t, err, "enable-outbound-web-identity-federation")
}

func TestTheWriterRefusesToRunWithoutARegionalEndpoint(t *testing.T) {
	for _, region := range []string{"", "aws-global"} {
		t.Run("region "+strconv.Quote(region), func(t *testing.T) {
			f := &fakeSTS{answers: []answer{{token: jwt, life: time.Hour}}}
			serve(t, f, region)
			file := filepath.Join(t.TempDir(), "token")
			var stderr bytes.Buffer
			code := Command(testwait.Context(t), []string{"--audience", "envoy-nats", "--token-file", file}, &bytes.Buffer{}, &stderr)
			require.Equal(t, 2, code, "stderr: %s", stderr.String())
			require.Contains(t, stderr.String(), "regional")
			require.Empty(t, f.seen(), "nothing was asked of STS")
			_, err := os.Stat(file)
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestTheWriterRefusesAnIncompleteCommandLine(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	for _, args := range [][]string{
		{"--token-file", file},
		{"--audience", "envoy-nats"},
		{"--audience", " ", "--token-file", file},
		{"--audience", "envoy-nats", "--token-file", "token"},
		{"--audience", "envoy-nats", "--token-file", file, "extra"},
		{"--audience", "envoy-nats", "--token-file", file, "--lifetime", "59s"},
		{"--audience", "envoy-nats", "--token-file", file, "--lifetime", "61m"},
		{"--audience", "envoy-nats", "--token-file", file, "--lifetime", "90500ms"},
	} {
		var stderr bytes.Buffer
		require.Equal(t, 2, Command(testwait.Context(t), args, &bytes.Buffer{}, &stderr), "%q", args)
		require.True(t, strings.HasPrefix(stderr.String(), "envoy-identity sts: "), "%q: %s", args, stderr.String())
	}
}

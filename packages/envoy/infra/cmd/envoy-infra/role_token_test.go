package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
			"DurationSeconds":   {"300"},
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
				writeRoleTokenFixture(w, nextToken, time.Now().Add(5*time.Minute))
			case <-r.Context().Done():
			}
		default:
			t.Error("the command requested another token after receiving five minutes of validity")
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
		code := run(ctx, []string{"aws-role-token", "--audience", audience, "--file", path, "--owner", owner.Username}, &stdout, &stderr, nil, nil, nil)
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
	if !strings.Contains(stderr.String(), "HTTP status 403") {
		t.Error("the command did not report the failed STS refresh")
	}
	if stdout.Len() != 0 || strings.Contains(stderr.String(), firstToken) ||
		strings.Contains(stderr.String(), nextToken) || strings.Contains(stderr.String(), errorToken) {
		t.Error("the command exposed token data in its output")
	}
}

func checkAWSRoleTokenReadiness(t *testing.T, ctx context.Context, path string, want int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"aws-role-token", "--check", "--file", path}, &stdout, &stderr, nil, nil, nil)
	if code != want {
		t.Errorf("role token readiness exited %d, want %d", code, want)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Error("role token readiness produced output")
	}
}

func TestAWSRoleTokenRejectsInvalidArgumentsBeforeSTS(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	setRoleTokenFixtureEnv(t, server.URL)
	path := filepath.Join(t.TempDir(), "token")

	for _, tc := range []struct {
		name string
		args []string
		flag string
	}{
		{"missing audience", []string{"--file", path}, "--audience"},
		{"relative file", []string{"--audience", "fixture-aud", "--file", "token"}, "--file"},
		{"unknown owner", []string{"--audience", "fixture-aud", "--file", path, "--owner", "no/such/envoy-user"}, "--owner"},
		{"check with mint arguments", []string{"--check", "--file", path, "--audience", "fixture-aud"}, "--check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			code := run(ctx, append([]string{"aws-role-token"}, tc.args...), &stdout, &stderr, nil, nil, nil)
			if code != 2 || !strings.Contains(stderr.String(), tc.flag) || !strings.Contains(stderr.String(), "aws-role-token") {
				t.Errorf("exit %d with stderr %q, want usage error naming aws-role-token and %s", code, stderr.String(), tc.flag)
			}
			if stdout.Len() != 0 {
				t.Error("invalid arguments wrote to stdout")
			}
		})
	}
	if calls.Load() != 0 {
		t.Errorf("invalid arguments reached STS %d times", calls.Load())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("invalid arguments changed the token file: %v", err)
	}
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

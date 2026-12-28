//go:build linux

package helper

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func answered(status int, retryAfter string) error {
	h := http.Header{}
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	return &oauth2.RetrieveError{Response: &http.Response{StatusCode: status, Header: h}, ErrorCode: "invalid_request"}
}

func TestAfterALostAnswerAnsweredRefusalsKeepTheFixedRetry(t *testing.T) {
	t.Parallel()
	lost := &url.Error{Op: "Post", URL: "https://broker.internal.example/v1/oauth/token", Err: io.ErrUnexpectedEOF}
	s := (&Broker{}).newRetrySchedule()
	if wait := s.next(lost); wait != defaultRefreshRetry {
		t.Fatalf("after the lost answer: %s; want %s", wait, defaultRefreshRetry)
	}
	for i, err := range []error{answered(400, ""), answered(403, ""), answered(429, "600"), answered(400, ""), lost, answered(401, "")} {
		if wait := s.next(err); wait != defaultRefreshRetry {
			t.Fatalf("answer %d after the lost one: wait %s; want the fixed %s", i+1, wait, defaultRefreshRetry)
		}
	}
	s.reset()
	if wait := s.next(answered(400, "")); wait != defaultRefreshBackoff {
		t.Fatalf("a 400 after a success: %s; want the backoff's %s", wait, defaultRefreshBackoff)
	}
}

func TestARefreshWithNoCredentialSettlesNothing(t *testing.T) {
	t.Parallel()
	if err := (&Broker{}).refresh(context.Background()); !errors.Is(err, errNoOutcome) {
		t.Fatalf("a refresh holding no credential = %v; want errNoOutcome", err)
	}
	lost := &url.Error{Op: "Post", URL: "https://broker.internal.example/v1/oauth/token", Err: io.ErrUnexpectedEOF}
	s := (&Broker{}).newRetrySchedule()
	day := func() time.Duration { return 24 * time.Hour }
	s.after(lost, day)
	s.after(errNoOutcome, day)
	if wait := s.after(answered(400, ""), day); wait != defaultRefreshRetry {
		t.Fatalf("a 400 after a lost answer and a refresh with no outcome: %s; want the fixed %s", wait, defaultRefreshRetry)
	}
	if wait := s.after(nil, day); wait != 24*time.Hour || s.unknown {
		t.Fatalf("a settled refresh: wait %s, unknown %v; want a day, cleared", wait, s.unknown)
	}
}

func TestARetryAfterIsCappedAtAMinute(t *testing.T) {
	t.Parallel()
	s := (&Broker{}).newRetrySchedule()
	for retryAfter, want := range map[string]time.Duration{"45": 45 * time.Second, "60": time.Minute, "61": time.Minute, "86400": time.Minute} {
		if wait := s.next(answered(429, retryAfter)); wait != want {
			t.Fatalf("Retry-After %s: wait %s; want %s", retryAfter, wait, want)
		}
	}
}

func TestARetryAfterIsReadByTheOneBound(t *testing.T) {
	t.Parallel()
	limited := func(header http.Header) error {
		return &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusTooManyRequests, Header: header}, ErrorCode: "invalid_request"}
	}
	exhausted := func(reset string) http.Header {
		return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}
	}
	rows := []struct {
		name     string
		header   http.Header
		resetIn  time.Duration
		min, max time.Duration
		waits    time.Duration
	}{
		{"a Retry-After of 9999999999 seconds", http.Header{"Retry-After": {"9999999999"}}, 0, time.Hour, time.Hour, maxRetryAfter},
		{"an X-RateLimit-Reset of math.MaxInt64 with no requests left", exhausted(strconv.FormatInt(math.MaxInt64, 10)), 0, time.Hour, time.Hour, maxRetryAfter},
		{"a negative Retry-After", http.Header{"Retry-After": {"-30"}}, 0, 0, 0, defaultRefreshRetry},
		{"a Retry-After of 30 seconds", http.Header{"Retry-After": {"30"}}, 0, 30 * time.Second, 30 * time.Second, 30 * time.Second},
		{"an X-RateLimit-Reset 90 seconds out with no requests left", nil, 90 * time.Second, 0, 0, maxRetryAfter},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			header, low, high := row.header, row.min, row.max
			before := time.Now()
			reset := time.Unix(before.Add(row.resetIn).Unix(), 0)
			if row.resetIn != 0 {
				header = exhausted(strconv.FormatInt(reset.Unix(), 10))
			}
			err := limited(header)
			read := retryAfter(err)
			if row.resetIn != 0 {
				low, high = reset.Sub(time.Now()), reset.Sub(before)
			}
			if read < low || read > high {
				t.Errorf("retryAfter = %s, want %s to %s", read, low, high)
			}
			s := (&Broker{}).newRetrySchedule()
			if wait := s.next(err); wait != row.waits {
				t.Errorf("the schedule waits %s, want %s", wait, row.waits)
			}
		})
	}
}

func TestATokenAnswerWithoutARefreshTokenIsNotSaved(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	held := b.cred.Load()
	f.mu.Lock()
	f.refreshOutcome = "no_refresh_token"
	f.mu.Unlock()
	err := b.refresh(context.Background())
	if err == nil {
		t.Fatal("a token answer with no refresh_token must be an error")
	}
	if wait := b.newRetrySchedule(); wait.next(err) != defaultRefreshRetry {
		t.Fatalf("its retry: %s; want %s", wait.next(err), defaultRefreshRetry)
	}
	if b.cred.Load() != held {
		t.Fatal("the answer without a refresh_token replaced the held login")
	}
	if kept, err := LoadMachineFile(b.MachineFile); err != nil || kept.RefreshToken != held.refreshToken {
		t.Fatalf("machine file %+v, %v; want the presented token kept", kept, err)
	}
}

func TestAReLoginAfterALauncherRefusalRetiresTheDroppedCredential(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	dropped := b.cred.Load().id
	f.mu.Lock()
	f.enrollUnauthorizedNext = 1
	f.mu.Unlock()
	if _, _, err := b.EnrollIdentity(context.Background(), identity{RuntimeID: "rt", Thumbprint: "tp"}); !errors.Is(err, errNoCredential) {
		t.Fatalf("the refused enroll: %v; want errNoCredential", err)
	}
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { cred := b.cred.Load(); return cred != nil && cred.id != dropped })
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Contains(f.retired, dropped)
	})
}

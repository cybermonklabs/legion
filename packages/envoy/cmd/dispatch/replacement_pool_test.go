package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"time"
)

func TestReplacementSignsInUsingTheLastSharedConnection(t *testing.T) {
	t.Parallel()
	opts := earlierAccountRigOptions()
	opts.dispatchConnections = 2
	r := newCredentialsRig(t, opts)
	a := r.signIn(rigAda)
	r.mintPersonalToken(a)
	ctx := testwait.Context(t)
	reserved, err := r.people.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if reserved != nil {
			reserved.Release()
		}
	}()
	if r.people.pool.Stat().MaxConns() != 2 {
		t.Fatal("the fixture must give Dispatch two shared connections")
	}
	same := makeReviewCallback(t, r, a.email, a.subject)
	if got := r.serve(same.WithContext(ctx)); got.status != http.StatusFound {
		t.Fatalf("same-account control with one free connection: %s", got)
	}
	b := &rigPerson{email: a.email, subject: anotherGoogleSubject}
	callback := makeReviewCallback(t, r, a.email, b.subject)
	pending := make(chan credentialAnswer, 1)
	go func() { pending <- r.serve(callback.WithContext(ctx)) }()
	var blockedSince time.Time
	result := testwait.Until(t, "callback answer or a sign-in stuck while holding the people row", func() (credentialAnswer, bool) {
		select {
		case got := <-pending:
			return got, true
		default:
		}
		var waiting bool
		err := reserved.QueryRow(ctx, `select exists (
    select 1 from pg_stat_activity where datname=current_database() and pid <> pg_backend_pid()
    and state='idle in transaction' and query like 'select coalesce(sub, % for update')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if !waiting {
			blockedSince = time.Time{}
			return credentialAnswer{}, false
		}
		if blockedSince.IsZero() {
			blockedSince = time.Now()
		}
		if time.Since(blockedSince) < 250*time.Millisecond {
			return credentialAnswer{}, false
		}
		return credentialAnswer{status: -1}, true
	})
	if result.status == -1 {
		reserved.Release()
		reserved = nil
		got := testwait.Receive(t, "callback released by returning spare connection", pending)
		if got.status != http.StatusFound {
			t.Fatalf("freeing the spare did not unblock the callback: %s", got)
		}
		requireEarlierAccount(t, r, a, b)
		t.Fatal("replacement held the last connection and waited for a second connection; returning the reserved connection immediately unblocked it")
	}
	if result.status != http.StatusFound {
		t.Fatalf("replacement with the last shared connection: %s", result)
	}
	reserved.Release()
	reserved = nil
	requireEarlierAccount(t, r, a, b)
}

func makeReviewCallback(t *testing.T, r *credentialsRig, email, subject string) *http.Request {
	t.Helper()
	var callback *http.Request
	codeFlowSignIn(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/auth/callback" {
			callback = req
			return
		}
		r.handler.ServeHTTP(w, req)
	}), r.google, map[string]any{"sub": subject, "email": email, "email_verified": true, "hd": "example.com"})
	if callback == nil {
		t.Fatal("did not prepare callback")
	}
	return callback.WithContext(context.Background())
}

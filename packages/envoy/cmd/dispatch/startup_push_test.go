package main

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/push"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPushMembershipDistinguishesIssuerOutageFromRevocation(t *testing.T) {
	t.Parallel()
	ctx, db := testwait.Context(t), storetest.Open(t).Pool
	const login = "push-reader@example.test"
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "test-key"), "client", "secret", "https://dispatch.example.test/auth/callback")
	people := peoplestore.NewPgPeopleStore(db, auth.SingleSigningKey("fixture"), nil)
	if err := people.SignIn(ctx, login, "test-refresh", ""); err != nil {
		t.Fatal(err)
	}
	lapse := func() {
		t.Helper()
		if _, err := db.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, login); err != nil {
			t.Fatal(err)
		}
	}
	lapse()
	flow := oidc.NewCodeFlow(issuer.URL(), "client", "secret", "", oidc.WithWaitArm(testwait.BoundArm(t)))
	confirm := pushMembership(&identity.Membership{
		People: people, Rule: identity.GroupRule{Group: "members"},
		SignIn: flow,
	})
	issuer.FailToken(http.StatusServiceUnavailable, "")
	if _, err := confirm(ctx, login); !errors.Is(err, push.ErrMembershipUnavailable) {
		t.Fatalf("issuer outage = %v, want membership unavailable", err)
	}
	issuer.FailToken(http.StatusBadRequest, "invalid_grant")
	refusedAfter := func(before func() error) error {
		_, err := pushMembership(&identity.Membership{
			People: people, Rule: identity.GroupRule{Group: "members"},
			SignIn: refreshAfter{flow, before},
		})(ctx, login)
		return err
	}
	if err := refusedAfter(func() error { return people.End(ctx, login) }); !errors.Is(err, push.ErrMembershipUnavailable) {
		t.Fatalf("revoked grant of a sign-in that a sign-out ended = %v, want membership unavailable, which keeps the subscriptions", err)
	}
	if err := people.SignIn(ctx, login, "test-refresh", ""); err != nil {
		t.Fatal(err)
	}
	lapse()
	if err := refusedAfter(func() error { return people.SignIn(ctx, login, "newer-refresh", "") }); err != nil {
		t.Fatalf("revoked grant of a sign-in that a newer one replaced = %v, want the newer sign-in to stand", err)
	}
	lapse()
	if _, err := confirm(ctx, login); !errors.Is(err, push.ErrMembershipEnded) {
		t.Fatalf("revoked grant = %v, want membership ended", err)
	}
}

type refreshAfter struct {
	identity.Refresher
	before func() error
}

func (r refreshAfter) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	if err := r.before(); err != nil {
		return oidc.Session{}, err
	}
	return r.Refresher.Refresh(ctx, refreshToken)
}

type passkeyCheck func(context.Context, string) error

func (f passkeyCheck) Confirm(ctx context.Context, email string) error { return f(ctx, email) }

// A fresh Google sign-in does not carry the push of an address whose passkey confirmation has
// lapsed: the push's membership rechecks the passkey first, and a recheck that finds the invitation
// gone ends the membership, on which the sender sends nothing and deletes the address's devices.
// An address with no passkey account keeps its membership until its Google confirmation ends, with
// no passkey check.
func TestALapsedPasskeyStopsThePushOfAFreshGoogleSignIn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		passkey bool
		refused error
		checks  int
	}{
		{name: "a_lapsed_passkey_account", passkey: true, refused: push.ErrMembershipEnded, checks: 1},
		{name: "no_passkey_account", passkey: false, checks: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, db := testwait.Context(t), storetest.Open(t).Pool
			const login = "push-reader@example.test"
			people := peoplestore.NewPgPeopleStore(db, auth.SingleSigningKey("fixture"), nil)
			if err := people.SignIn(ctx, login, "a Google refresh token", ""); err != nil {
				t.Fatal(err)
			}
			if row.passkey {
				if _, err := db.Exec(ctx, `update people set passkey_handle = $2, passkey_confirmed_at = clock_timestamp() - interval '2 hours' where email = $1`,
					login, make([]byte, 16)); err != nil {
					t.Fatal(err)
				}
			}
			checks := 0
			confirm := pushMembership(&identity.Membership{People: people, Passkeys: passkeyCheck(func(context.Context, string) error {
				checks++
				return identity.ErrNoIdentity
			})})
			asked := time.Now()
			until, err := confirm(ctx, login)
			if !errors.Is(err, row.refused) || checks != row.checks {
				t.Fatalf("confirm: error %v, passkey checks %d; want %v and %d", err, checks, row.refused, row.checks)
			}
			// The database dates the sign-in on its own clock; a minute allows for its skew.
			if row.refused == nil && (!until.After(time.Now()) || until.After(asked.Add(identity.MembershipMaxAge+time.Minute))) {
				t.Fatalf("the fresh sign-in stands until %s, want a moment after now and within %s of %s", until, identity.MembershipMaxAge, asked)
			}
		})
	}
}

func TestPushWaitingPairsCarriesTheAskAddressAndQuestion(t *testing.T) {
	t.Parallel()
	ctx, db := testwait.Context(t), storetest.Open(t).Pool
	const login = "push-reader@example.test"
	for _, sql := range []string{
		`insert into people (email) values ('push-reader@example.test')`,
		`insert into projects (key, name, default_assignee) values ('PUSH', 'Push fixture', 'push-reader@example.test')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PUSH-1', 'PUSH', 1, 'Release plan', '{"kind":"user","id":"author"}', 'U')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by) values ('70000000-0000-0000-0000-000000000003', 'PUSH', 'runbook', 'Runbook', 'doc', '{"kind":"user","id":"author"}')`,
		`insert into asks (id, issue_key, author, question) values ('70000000-0000-0000-0000-000000000001', 'PUSH-1', '{"kind":"user","id":"author"}', 'Ship it?')`,
		`insert into asks (id, artifact_id, author, question) values ('70000000-0000-0000-0000-000000000002', '70000000-0000-0000-0000-000000000003', '{"kind":"user","id":"author"}', 'Run the check?')`,
	} {
		if _, err := db.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	issue, title, slug, name := "PUSH-1", "Release plan", "runbook", "Runbook"
	want := map[string]push.WaitingPair{
		"70000000-0000-0000-0000-000000000001": {AskID: "70000000-0000-0000-0000-000000000001", Login: login, ProjectKey: "PUSH", IssueKey: &issue, IssueTitle: &title, Question: "Ship it?"},
		"70000000-0000-0000-0000-000000000002": {AskID: "70000000-0000-0000-0000-000000000002", Login: login, ProjectKey: "PUSH", DocumentSlug: &slug, DocumentName: &name, Question: "Run the check?"},
	}
	var before, after time.Time
	if err := db.QueryRow(ctx, `select clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	pairs, err := pushWaitingPairs(ctx, db, []string{login}, time.Now())
	if err != nil || len(pairs) != len(want) {
		t.Fatalf("read %d push waits, want %d: %v", len(pairs), len(want), err)
	}
	if err := db.QueryRow(ctx, `select clock_timestamp()`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	for _, pair := range pairs {
		if pair.AsOf.Before(before) || pair.AsOf.After(after) || !pair.AsOf.Equal(pairs[0].AsOf) {
			t.Fatalf("ask %s has a stamp outside the shared waiting-list read: %s", pair.AskID, pair.AsOf)
		}
		pair.AsOf = time.Time{}
		if expected, ok := want[pair.AskID]; !ok || !reflect.DeepEqual(pair, expected) {
			t.Fatalf("adapter returned wrong fields for ask %s: %+v", pair.AskID, pair)
		}
		delete(want, pair.AskID)
	}
}

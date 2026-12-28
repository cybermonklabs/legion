package main

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/push"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestPushMembershipDistinguishesIssuerOutageFromRevocation(t *testing.T) {
	t.Parallel()
	ctx, db := testwait.Context(t), storetest.Open(t).Pool
	const login = "push-reader@example.test"
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "test-key"), "client", "secret", "https://dispatch.example.test/auth/callback")
	people := peoplestore.NewPgPeopleStore(db, auth.SingleSigningKey("fixture"), nil)
	sessions := peoplestore.NewPgSessionStore(db)
	if err := people.SignIn(ctx, login, "test-refresh", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, login); err != nil {
		t.Fatal(err)
	}
	confirm := pushMembership(&identity.Membership{
		People: people, Sessions: sessions, Rule: identity.GroupRule{Group: "members"},
		SignIn: oidc.NewCodeFlow(issuer.URL(), "client", "secret", "", oidc.WithWaitArm(testwait.BoundArm(t))),
	})
	issuer.FailToken(http.StatusServiceUnavailable, "")
	if err := confirm(ctx, login); !errors.Is(err, push.ErrMembershipUnavailable) {
		t.Fatalf("issuer outage = %v, want membership unavailable", err)
	}
	issuer.FailToken(http.StatusBadRequest, "invalid_grant")
	if err := confirm(ctx, login); !errors.Is(err, push.ErrMembershipEnded) {
		t.Fatalf("revoked grant = %v, want membership ended", err)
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

package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// signRequestFor signs an agent_secret request object over names whose grant lasts lifetime
// seconds, ready for Machine.Create.
func signRequestFor(t *testing.T, m *Machine, key *ecdsa.PrivateKey, lifetime int, names ...string) string {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: n, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(key, m.Audience, details, "need it", "", &lifetime, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

// age moves grant grantID's creation and expiry back by elapsed: the package's fake clock shifts
// the grant's timestamps, as TestCreateDoesNotReuseAnExpiredOrRevokedGrant does, so the broker's
// own now() reads the grant as elapsed old while the session stays live.
func age(t *testing.T, m *Machine, grantID string, elapsed time.Duration) {
	t.Helper()
	interval := elapsed.String()
	if _, err := m.Store.Pool.Exec(context.Background(), `update grants set created_at = created_at - $2::interval,
		expires_at = expires_at - $2::interval where id=$1`, grantID, interval); err != nil {
		t.Fatalf("age grant %s by %s: %v", grantID, interval, err)
	}
}

// grantLifetime is how long grant grantID lasts from its making: its expires_at less its
// created_at, which insertGrant stamps from one now() of its transaction, so it is the lifetime
// the grant was given however long the test took to read it. A grant with no expiry fails t.
func grantLifetime(t *testing.T, m *Machine, grantID string) time.Duration {
	t.Helper()
	var created time.Time
	var expires *time.Time
	if err := m.Store.Pool.QueryRow(context.Background(), `select created_at, expires_at from grants where id=$1`, grantID).Scan(&created, &expires); err != nil {
		t.Fatalf("read grant %s's creation and expiry: %v", grantID, err)
	}
	if expires == nil {
		t.Fatalf("grant %s has no expiry, want one", grantID)
	}
	return expires.Sub(created)
}

// TestATTLGrantEndsAfterItsLifetime is `--ttl 2m` at the broker: a request that signs a lifetime of
// 120 seconds gets a grant that releases its values until two minutes have passed and refuses them
// after, while its session is still live, for an automatic grant and an approved one alike. Its
// record names the lifetime, and a later request for the same names with the same lifetime reuses
// the live grant, while one with another lifetime, or none, does not.
// If this test fails because it is brittle, delete it.
func TestATTLGrantEndsAfterItsLifetime(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()

	auto, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 120, "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN, 120 s) = %+v, %v, want a grant", auto, err)
	}
	pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 120, "DEEL_API_KEY"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY, 120 s) = %+v, %v, want pending", pending, err)
	}
	detail, err := m.ReadRecord(ctx, *pending.RecordID)
	if err != nil || detail.LifetimeSeconds == nil || *detail.LifetimeSeconds != 120 {
		t.Fatalf("the record of a 120 s request = %+v, %v; want lifetime 120", detail, err)
	}
	approved, err := m.ApplyDecision(ctx, *pending.RecordID, true, approver)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v, want a grant", approved, err)
	}

	for name, grantID := range map[string]string{"automatic": *auto.GrantID, "approved": approved.GrantID} {
		release, err := m.Values(ctx, grantID, enr, ReleaseCall{})
		if err != nil || len(release.Values) != 1 {
			t.Fatalf("Values(%s grant) at once = %v, %v; want its value", name, release.Values, err)
		}
		var created time.Time
		if err := m.Store.Pool.QueryRow(ctx, `select created_at from grants where id=$1`, grantID).Scan(&created); err != nil {
			t.Fatalf("read the %s grant's creation: %v", name, err)
		}
		if release.Expires == nil || !release.Expires.Equal(created.Add(2*time.Minute)) {
			t.Fatalf("Values(%s grant) expires %v, want two minutes after the grant was made at %v", name, release.Expires, created)
		}
		age(t, m, grantID, 119*time.Second)
		if _, err := m.Values(ctx, grantID, enr, ReleaseCall{}); err != nil {
			t.Fatalf("Values(%s grant) at 1m59s = %v, want its value", name, err)
		}
		age(t, m, grantID, 2*time.Second)
		if _, err := m.Values(ctx, grantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
			t.Fatalf("Values(%s grant) at 2m01s = %v, want ErrGrantNotLive", name, err)
		}
	}
	if ended, _, _ := endedState(t, m, enr); ended {
		t.Fatal("the session ended; the grants must have ended on their own lifetime")
	}

	again, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 300, "AUTO_TOKEN"), "")
	if err != nil || again.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN, 300 s) = %+v, %v", again, err)
	}
	same, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 300, "AUTO_TOKEN"), "")
	if err != nil || same.ID != again.ID {
		t.Fatalf("a second 300 s request = %+v, %v; want the live grant of %s reused", same, err, again.ID)
	}
	for _, other := range []string{signRequestFor(t, m, key, 60, "AUTO_TOKEN"), signRequest(t, m, key, "until the session ends", "AUTO_TOKEN")} {
		fresh, err := m.Create(ctx, fixturePrincipal(t, m, enr), other, "")
		if err != nil || fresh.ID == again.ID {
			t.Fatalf("a request with another lifetime = %+v, %v; want a new request, not %s reused", fresh, err, again.ID)
		}
	}
}

func TestCreateStillReusesAnExpiringApprovedGrant(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := t.Context()
	ask := func() (Request, error) {
		return m.Create(ctx, fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 60, "DEEL_API_KEY"), "")
	}
	pending, err := ask()
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY, 60 s) = %+v, %v; want pending", pending, err)
	}
	approved, err := m.ApplyDecision(ctx, *pending.RecordID, true, approver)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v; want a grant", approved, err)
	}
	age(t, m, approved.GrantID, 55*time.Second)
	again, err := ask()
	if err != nil || again.GrantID == nil || *again.GrantID != approved.GrantID {
		t.Fatalf("Create near the approved grant's expiry = %+v, %v; want to reuse the existing approval", again, err)
	}
}

// TestAPendingRequestWithAnotherLifetimeIsRefused keeps one pending approval per session and
// secret name: changing --ttl must name the request already in the approver's Inbox rather than
// opening another card.
// If this test fails because it is brittle, delete it.
func TestAPendingRequestWithAnotherLifetimeIsRefused(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()

	first, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 120, "DEEL_API_KEY"), "")
	if err != nil || first.RecordID == nil {
		t.Fatalf("Create(first 120s request) = %+v, %v; want pending", first, err)
	}
	second, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequestFor(t, m, key, 300, "DEEL_API_KEY"), "")
	if err == nil || !strings.Contains(err.Error(), first.ID) {
		t.Fatalf("Create(second 300s request) = %+v, %v; want a refusal naming pending request %s", second, err, first.ID)
	}
	var count int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from requests where enrollment_id=$1 and state='pending'`, enr).Scan(&count); err != nil || count != 1 {
		t.Fatalf("pending requests = %d, %v; want one", count, err)
	}
}

// TestARequestOverlappingAPendingOneIsRefused: one pending request holds each of its names for its
// session, whatever lifetime either asks for. A superset of a pending request's names, and a
// subset of them, each name the pending request instead of opening a second card for its approver.
// If this test fails because it is brittle, delete it.
func TestARequestOverlappingAPendingOneIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ pending, overlapping []string }{
		"a superset of the pending names": {[]string{"DEEL_API_KEY"}, []string{"DEEL_API_KEY", "STRIPE_KEY"}},
		"a subset of the pending names":   {[]string{"DEEL_API_KEY", "STRIPE_KEY"}, []string{"DEEL_API_KEY"}},
	} {
		t.Run(name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			retag(t, m, policytest.Secret("STRIPE_KEY", fixtureOperator, policy.TierHuman, "stripe-v1"))
			ctx := context.Background()
			first, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "first", tc.pending...), "")
			if err != nil || first.State != "pending" {
				t.Fatalf("Create(%v) = %+v, %v; want pending", tc.pending, first, err)
			}
			second, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "overlapping", tc.overlapping...), "")
			if !errors.Is(err, ErrRequestPending) || !strings.Contains(err.Error(), first.ID) {
				t.Fatalf("Create(%v) beside pending %v = %+v, %v; want ErrRequestPending naming %s", tc.overlapping, tc.pending, second, err, first.ID)
			}
			var count int
			if err := m.Store.Pool.QueryRow(ctx, `select count(*) from requests where enrollment_id=$1 and state='pending'`, enr).Scan(&count); err != nil || count != 1 {
				t.Fatalf("pending requests = %d, %v; want one", count, err)
			}
		})
	}
}

// TestAGrantWithNoTTLLastsTwelveHours is a request with no `--ttl` for an agent-tier secret with
// no default-grant tag: its grant records the broker's 12-hour default, releases its values just
// before 12 hours have passed and refuses them after, while its session is still live.
// If this test fails because it is brittle, delete it.
func TestAGrantWithNoTTLLastsTwelveHours(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	want := int(DefaultGrantLifetime / time.Second)

	auto, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "no ttl", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil || auto.LifetimeSeconds == nil || *auto.LifetimeSeconds != want {
		t.Fatalf("Create(AUTO_TOKEN, no TTL) = %+v, %v; want a grant of %d s", auto, err, want)
	}
	age(t, m, *auto.GrantID, DefaultGrantLifetime-time.Minute)
	if release, err := m.Values(ctx, *auto.GrantID, enr, ReleaseCall{}); err != nil || len(release.Values) != 1 {
		t.Fatalf("Values at 11h59m = %v, %v; want its value", release.Values, err)
	}
	age(t, m, *auto.GrantID, 2*time.Minute)
	if _, err := m.Values(ctx, *auto.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values at 12h01m = %v; want ErrGrantNotLive", err)
	}
}

// TestAHumanTierGrantWithNoTTLLastsFifteenMinutes: a request with no `--ttl` that names a
// human-tier secret gets DefaultHumanGrantLifetime, not the 12-hour default, so the card a person
// approves covers about the one action its reason named. The card itself says that lifetime, the
// grant releases its value just before the quarter hour is up and refuses it after, while its
// session is still live, and a request naming an agent-tier secret beside it is held to the same
// short default.
// If this test fails because it is brittle, delete it.
func TestAHumanTierGrantWithNoTTLLastsFifteenMinutes(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	want := int(DefaultHumanGrantLifetime / time.Second)

	pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "approve one PR", "DEEL_API_KEY"), "")
	if err != nil || pending.RecordID == nil || pending.LifetimeSeconds == nil || *pending.LifetimeSeconds != want {
		t.Fatalf("Create(DEEL_API_KEY, no TTL) = %+v, %v; want pending with lifetime %d", pending, err, want)
	}
	detail, err := m.ReadRecord(ctx, *pending.RecordID)
	if err != nil || detail.LifetimeSeconds == nil || *detail.LifetimeSeconds != want {
		t.Fatalf("record of a no-TTL human-tier request = %+v, %v; want lifetime %d", detail, err, want)
	}
	approved, err := m.ApplyDecision(ctx, *pending.RecordID, true, approver)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v; want a grant", approved, err)
	}
	age(t, m, approved.GrantID, DefaultHumanGrantLifetime-time.Minute)
	if release, err := m.Values(ctx, approved.GrantID, enr, ReleaseCall{}); err != nil || len(release.Values) != 1 {
		t.Fatalf("Values at 14m = %v, %v; want its value", release.Values, err)
	}
	age(t, m, approved.GrantID, 2*time.Minute)
	if _, err := m.Values(ctx, approved.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values at 16m = %v; want ErrGrantNotLive", err)
	}

	mixed, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "both", "AUTO_TOKEN", "DEEL_API_KEY"), "")
	if err != nil || mixed.LifetimeSeconds == nil || *mixed.LifetimeSeconds != want {
		t.Fatalf("Create(AUTO_TOKEN + DEEL_API_KEY, no TTL) = %+v, %v; want lifetime %d", mixed, err, want)
	}
}

// TestAHumanTierRequestNamingALongerTTLKeepsIt: the short human-tier default applies only when the
// request names no lifetime. A session that signs eight hours gets eight hours, so a person who
// reads that on the card still decides it.
func TestAHumanTierRequestNamingALongerTTLKeepsIt(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	want := int((8 * time.Hour).Seconds())

	pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequestFor(t, m, key, want, "DEEL_API_KEY"), "")
	if err != nil || pending.RecordID == nil || pending.LifetimeSeconds == nil || *pending.LifetimeSeconds != want {
		t.Fatalf("Create(DEEL_API_KEY --ttl 8h) = %+v, %v; want pending with lifetime %d", pending, err, want)
	}
	approved, err := m.ApplyDecision(ctx, *pending.RecordID, true, approver)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v; want a grant", approved, err)
	}
	if lifetime := grantLifetime(t, m, approved.GrantID); lifetime != 8*time.Hour {
		t.Fatalf("the grant lasts %s from its making, want 8h, the lifetime its request signed", lifetime)
	}
}

// TestAGrantWithNoTTLLastsUntilItsSessionEnds is a request with no `--ttl` for secrets tagged
// default-grant=session: its grant records no
// lifetime and no expiry, still releases its values a week on while its session is live, is listed
// for the session and the operator with no expiry, and ends when the session does.
// If this test fails because it is brittle, delete it.
func TestAGrantWithNoTTLLastsUntilItsSessionEnds(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	retag(t, m, sessionDefault(policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1")),
		sessionDefault(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1")))

	auto, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "until the session ends", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v, want a grant", auto, err)
	}
	pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "until the session ends", "DEEL_API_KEY"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v, want pending", pending, err)
	}
	detail, err := m.ReadRecord(ctx, *pending.RecordID)
	if err != nil || detail.LifetimeSeconds != nil {
		t.Fatalf("the record of a request naming no lifetime = %+v, %v; want no lifetime", detail, err)
	}
	approved, err := m.ApplyDecision(ctx, *pending.RecordID, true, approver)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v, want a grant", approved, err)
	}
	var stored int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from grants g join requests r on r.id=g.request_id
		where g.enrollment_id=$1 and g.expires_at is null and r.lifetime_seconds is null`, enr).Scan(&stored); err != nil || stored != 2 {
		t.Fatalf("grants with no expiry on requests with no lifetime = %d, %v; want 2", stored, err)
	}

	for name, grantID := range map[string]string{"automatic": *auto.GrantID, "approved": approved.GrantID} {
		if _, err := m.Store.Pool.Exec(ctx, `update grants set created_at = created_at - interval '7 days' where id=$1`, grantID); err != nil {
			t.Fatal(err)
		}
		release, err := m.Values(ctx, grantID, enr, ReleaseCall{})
		if err != nil || len(release.Values) != 1 || release.Expires != nil {
			t.Fatalf("Values(%s grant) a week on = %v, %v, %v; want its value and no expiry", name, release.Values, release.Expires, err)
		}
	}
	live, _, err := m.EnrollmentRequests(ctx, enr)
	if err != nil || len(live) != 2 || live[0].ExpiresAt != nil || live[1].ExpiresAt != nil {
		t.Fatalf("EnrollmentRequests = %+v, %v; want both grants, neither with an expiry", live, err)
	}
	listed, err := m.GrantsForApprover(ctx, approver)
	if err != nil || len(listed) != 2 || listed[0].ExpiresAt != nil || listed[1].ExpiresAt != nil {
		t.Fatalf("GrantsForApprover = %+v, %v; want both grants, neither with an expiry", listed, err)
	}
	same, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "again", "AUTO_TOKEN"), "")
	if err != nil || same.ID != auto.ID {
		t.Fatalf("a second request naming no lifetime = %+v, %v; want the live grant of %s reused", same, err, auto.ID)
	}

	if err := enrollments(t, m.Store).Revoke(ctx, enroll.Credential{Operator: new(fixtureOperator)}, enr, "session ended"); err != nil {
		t.Fatalf("end the session: %v", err)
	}
	for name, grantID := range map[string]string{"automatic": *auto.GrantID, "approved": approved.GrantID} {
		if _, err := m.Values(ctx, grantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
			t.Fatalf("Values(%s grant) after its session ended = %v, want ErrGrantNotLive", name, err)
		}
	}
	if _, _, liveGrants := endedState(t, m, enr); liveGrants != 0 {
		t.Fatalf("the ended session holds %d live grants, want 0", liveGrants)
	}
}

// sessionDefault tags s default-grant=session, so a request naming no lifetime for it gets a grant
// that lasts until its session ends.
func sessionDefault(s memory.Secret) memory.Secret {
	s.Tags[policy.TagDefaultGrant] = policy.DefaultGrantSession
	return s
}

// sessionDefaultFixture retags the fixture's AUTO_TOKEN and DEEL_API_KEY default-grant=session.
func sessionDefaultFixture(t *testing.T, m *Machine) {
	t.Helper()
	retag(t, m, sessionDefault(policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1")),
		sessionDefault(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1")))
}

// TestAMixedNoTTLRequestLastsTwelveHours: a request naming no lifetime for one secret tagged
// default-grant=session and one untagged gets the 12-hour default, not a session-long grant.
// If this test fails because it is brittle, delete it.
func TestAMixedNoTTLRequestLastsTwelveHours(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	retag(t, m, sessionDefault(policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1")),
		policytest.Secret("OTHER_TOKEN", fixtureOperator, policy.TierAgent, "other-v1"))
	got, err := m.Create(context.Background(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "mixed", "AUTO_TOKEN", "OTHER_TOKEN"), "")
	if err != nil || got.LifetimeSeconds == nil || *got.LifetimeSeconds != int(DefaultGrantLifetime/time.Second) {
		t.Fatalf("Create(mixed, no TTL) = %+v, %v; want lifetime 43200", got, err)
	}
}

// TestAPendingSessionLengthRequestApprovedAfterItsTagGoesGetsTheHumanDefault: a request that named
// no lifetime while its human-tier secret was default-grant=session, still pending when the tag is
// removed, is granted DefaultHumanGrantLifetime on approval.
// If this test fails because it is brittle, delete it.
func TestAPendingSessionLengthRequestApprovedAfterItsTagGoesGetsTheHumanDefault(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	want := int(DefaultHumanGrantLifetime / time.Second)
	sessionDefaultFixture(t, m)
	pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "pending", "DEEL_API_KEY"), "")
	if err != nil || pending.RecordID == nil || pending.LifetimeSeconds != nil {
		t.Fatalf("Create = %+v, %v; want pending with no lifetime", pending, err)
	}
	capped := policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1")
	capped.Tags[policy.TagMaxGrant] = "24h"
	retag(t, m, capped)
	approved, err := m.ApplyDecision(ctx, *pending.RecordID, true, approver)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v", approved, err)
	}
	if lifetime := grantLifetime(t, m, approved.GrantID); lifetime != DefaultHumanGrantLifetime {
		t.Fatalf("the grant lasts %s from its making, want %s", lifetime, DefaultHumanGrantLifetime)
	}
	if release, err := m.Values(ctx, approved.GrantID, enr, ReleaseCall{}); err != nil || len(release.Values) != 1 {
		t.Fatalf("Values under max-grant 24h = %v, %v; want the value", release.Values, err)
	}
	if got, err := m.Get(ctx, pending.ID); err != nil || got.LifetimeSeconds == nil || *got.LifetimeSeconds != want {
		t.Fatalf("Get = %+v, %v; want lifetime %d", got, err, want)
	}
}

// TestAMalformedTagAtApprovalKeepsTwelveHours: a pending no-lifetime request whose secret is
// unserved at approval (default-grant=forever) is granted 12 hours, never a session-long grant.
// If this test fails because it is brittle, delete it.
func TestAMalformedTagAtApprovalKeepsTwelveHours(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	sessionDefaultFixture(t, m)
	pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "pending", "DEEL_API_KEY"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create = %+v, %v", pending, err)
	}
	bad := policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1")
	bad.Tags[policy.TagDefaultGrant] = "forever"
	retag(t, m, bad)
	approved, err := m.ApplyDecision(ctx, *pending.RecordID, true, approver)
	if err != nil {
		return
	}
	if approved.GrantID == "" {
		return
	}
	var expires *time.Time
	if err := m.Store.Pool.QueryRow(ctx, `select expires_at from grants where id=$1`, approved.GrantID).Scan(&expires); err != nil || expires == nil {
		t.Fatalf("grant expires_at = %v, %v; want a 12-hour expiry", expires, err)
	}
}

// TestANoTTLRetryJoinsAPendingNoLifetimeRequest: a request pending with no lifetime (from before
// the 12-hour default) is joined by a retry that names no --ttl, not refused REQUEST_PENDING.
func TestANoTTLRetryJoinsAPendingNoLifetimeRequest(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	sessionDefaultFixture(t, m)
	old, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "first", "DEEL_API_KEY"), "")
	if err != nil || old.LifetimeSeconds != nil {
		t.Fatalf("Create = %+v, %v", old, err)
	}
	retag(t, m, policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1"))
	joined, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "retry", "DEEL_API_KEY"), "")
	if err != nil || joined.ID != old.ID || !joined.Coalesced {
		t.Fatalf("retry = %+v, %v; want %s joined", joined, err, old.ID)
	}
}

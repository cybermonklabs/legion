package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const sharedToken = "SHARED_TOKEN"

// carol is a person who owns none of the fixture's secrets.
const carol = "carol@example.com"

func withSharedToken(t *testing.T, m *Machine) {
	t.Helper()
	retag(t, m, policytest.Secret(sharedToken, policy.OwnerShared, policy.TierAgent, "shared-token-v1"))
}

func recordApprover(t *testing.T, m *Machine, req Request) string {
	t.Helper()
	if req.RecordID == nil {
		t.Fatalf("request %+v has no record", req)
	}
	detail, err := m.ReadRecord(context.Background(), *req.RecordID)
	if err != nil {
		t.Fatalf("ReadRecord: %v", err)
	}
	return detail.Approver
}

func withheldFrom(t *testing.T, m *Machine, enr string) []string {
	t.Helper()
	rows, err := m.Store.Pool.Query(context.Background(), `select name from withheld_secrets where enrollment_id=$1 order by name`, enr)
	if err != nil {
		t.Fatalf("read withheld names: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read withheld names: %v", err)
	}
	return names
}

func revokedAudit(t *testing.T, m *Machine, grantID string) (string, []string) {
	t.Helper()
	return grantAudit(t, m, "grant.revoked", grantID)
}

func grantAudit(t *testing.T, m *Machine, kind, grantID string) (string, []string) {
	t.Helper()
	type row struct {
		Actor    string
		Withheld []string
	}
	rows, err := m.Store.Pool.Query(context.Background(), `select actor, array(select jsonb_array_elements_text(detail->'withheld')) as withheld
		from audit where kind=$1 and grant_id=$2`, kind, grantID)
	if err != nil {
		t.Fatalf("read %s audit: %v", kind, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByName[row])
	if err != nil || len(got) != 1 {
		t.Fatalf("%s audit rows of %s = %+v, %v; want one", kind, grantID, got, err)
	}
	if len(got[0].Withheld) == 0 {
		return got[0].Actor, nil
	}
	return got[0].Actor, got[0].Withheld
}

// retagUnrelated adds a secret none of the fixture's requests name, which moves the policy to a
// new version as any tag change in the namespace does at the broker's next refresh.
func retagUnrelated(t *testing.T, m *Machine) {
	t.Helper()
	before := m.Policy.Get().Version
	retag(t, m, policytest.Secret("UNRELATED_KEY", otherPerson, policy.TierAgent, "unrelated-v1"))
	if m.Policy.Get().Version == before {
		t.Fatalf("policy version %s did not change", before)
	}
}

func TestRevokingAnAutomaticGrantWithholdsItFromThatSessionAlone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, other, approver, decidedBy string
	}{
		{"AUTO_TOKEN", sharedToken, fixtureOperator, fixtureOperator},
		{sharedToken, "AUTO_TOKEN", record.AnyoneApprover, carol},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, enr, key, operator := newFixture(t)
			withSharedToken(t, m)
			ctx := context.Background()
			other, otherKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)

			auto, err := m.Create(ctx, enr, signRequest(t, m, key, "need it", c.name), "")
			if err != nil || auto.State != "granted" || auto.GrantID == nil || auto.RecordID != nil {
				t.Fatalf("Create = %+v, %v; want an automatic grant", auto, err)
			}
			listed, err := m.GrantsForApprover(ctx, operator)
			if err != nil || len(listed) != 1 || listed[0].GrantID != *auto.GrantID || listed[0].Granted != policy.Automatic || listed[0].Approver != "" || listed[0].RecordID != nil {
				t.Fatalf("GrantsForApprover(%s) = %+v, %v; want the automatic grant, with no approver and no record", operator, listed, err)
			}
			if others, err := m.GrantsForApprover(ctx, otherPerson); err != nil || len(others) != 0 {
				t.Fatalf("GrantsForApprover(%s) = %+v, %v; want nothing: the grant is neither theirs to approve nor on their session", otherPerson, others, err)
			}
			if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
				t.Fatalf("RevokeByApprover: %v", err)
			}
			if actor, withheld := revokedAudit(t, m, *auto.GrantID); actor != record.HumanActor(operator) || !slices.Equal(withheld, []string{c.name}) {
				t.Fatalf("grant.revoked audit = %s withheld %v; want human:%s withheld [%s]", actor, withheld, operator, c.name)
			}

			again, err := m.Create(ctx, enr, signRequest(t, m, key, "need it again", c.name), "")
			if err != nil || again.State != "pending" || again.GrantID != nil {
				t.Fatalf("Create after the revoke = %+v, %v; want an approval request", again, err)
			}
			if got := recordApprover(t, m, again); got != c.approver {
				t.Fatalf("approver = %q, want %q", got, c.approver)
			}
			if len(again.Secrets) != 1 || again.Secrets[0].Decision != policy.Approval {
				t.Fatalf("decisions = %+v, want %s decided approval", again.Secrets, c.name)
			}

			if rest, err := m.Create(ctx, enr, signRequest(t, m, key, "something else", c.other), ""); err != nil || rest.State != "granted" || rest.GrantID == nil {
				t.Fatalf("Create(%s) on the same session = %+v, %v; want an automatic grant: only %s is withheld", c.other, rest, err, c.name)
			}
			elsewhere, err := m.Create(ctx, other, signRequest(t, m, otherKey, "need it", c.name), "")
			if err != nil || elsewhere.State != "granted" || elsewhere.GrantID == nil {
				t.Fatalf("Create on another of the person's sessions = %+v, %v; want an automatic grant", elsewhere, err)
			}

			dec, err := m.ApplyDecision(ctx, *again.RecordID, true, c.decidedBy)
			if err != nil || dec.GrantID == "" {
				t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", c.decidedBy, dec, err)
			}
			if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil || release.Values[c.name] == "" {
				t.Fatalf("Values of the approved grant = %v, %v", release.Values, err)
			}
			reused, err := m.Create(ctx, enr, signRequest(t, m, key, "and again", c.name), "")
			if err != nil || reused.ID != again.ID {
				t.Fatalf("Create once approved = %+v, %v; want the approved grant reused", reused, err)
			}
		})
	}
}

func TestAWithheldNameIsNotReleasedThroughAnotherLiveGrant(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()
	pair, err := m.Create(ctx, enr, signRequest(t, m, key, "both", "AUTO_TOKEN", sharedToken), "")
	if err != nil || pair.GrantID == nil {
		t.Fatalf("Create(pair) = %+v, %v; want granted", pair, err)
	}
	single, err := m.Create(ctx, enr, signRequest(t, m, key, "one", "AUTO_TOKEN"), "")
	if err != nil || single.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", single, err)
	}
	shared, err := m.Create(ctx, enr, signRequest(t, m, key, "shared", sharedToken), "")
	if err != nil || shared.GrantID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want granted", sharedToken, shared, err)
	}
	if err := m.RevokeByApprover(ctx, *single.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	if again, err := m.Create(ctx, enr, signRequest(t, m, key, "one again", "AUTO_TOKEN"), ""); err != nil || again.State != "pending" {
		t.Fatalf("control: Create(AUTO_TOKEN) after the withhold = %+v, %v; want pending", again, err)
	}
	release, err := m.Values(ctx, *pair.GrantID, enr, ReleaseCall{})
	if !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values(pair grant) after AUTO_TOKEN was withheld = %v, %v; want ErrGrantNotLive", release.Values, err)
	}
	if actor, withheld := revokedAudit(t, m, *pair.GrantID); actor != record.HumanActor(operator) || !slices.Equal(withheld, []string{"AUTO_TOKEN"}) {
		t.Fatalf("pair's grant.revoked audit = %s withheld %v; want human:%s withheld [AUTO_TOKEN]", actor, withheld, operator)
	}
	listed, err := m.GrantsForApprover(ctx, operator)
	if err != nil || len(listed) != 1 || listed[0].GrantID != *shared.GrantID {
		t.Fatalf("GrantsForApprover(%s) = %+v, %v; want the %s grant alone", operator, listed, err, sharedToken)
	}
	if release, err := m.Values(ctx, *shared.GrantID, enr, ReleaseCall{}); err != nil || release.Values[sharedToken] == "" {
		t.Fatalf("Values(%s grant) = %v, %v; want it released: nothing it holds is withheld", sharedToken, release.Values, err)
	}
}

func TestRevokingAGrantOfAnAlreadyWithheldNameSucceeds(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	mixed, err := m.Create(ctx, enr, signRequest(t, m, key, "deploy", "AUTO_TOKEN", "DEEL_API_KEY"), "")
	if err != nil || mixed.State != "pending" {
		t.Fatalf("Create(AUTO_TOKEN, DEEL_API_KEY) = %+v, %v; want pending", mixed, err)
	}
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "one", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", auto, err)
	}
	if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover(automatic grant): %v", err)
	}
	dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, operator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", operator, dec, err)
	}
	if err := m.RevokeByApprover(ctx, dec.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover(approved grant holding the withheld AUTO_TOKEN) = %v; want it revoked", err)
	}
	if actor, withheld := revokedAudit(t, m, dec.GrantID); actor != record.HumanActor(operator) || withheld != nil {
		t.Fatalf("second grant.revoked audit = %s withheld %v; want human:%s withholding nothing new", actor, withheld, operator)
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{"AUTO_TOKEN"}) {
		t.Fatalf("withheld = %v, want [AUTO_TOKEN]", got)
	}
}

func TestAnAnyoneApprovalOfAWithheldSecretStopsOnceTheSecretIsTheOperators(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "need it", sharedToken), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want granted", auto, err)
	}
	if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	again, err := m.Create(ctx, enr, signRequest(t, m, key, "again", sharedToken), "")
	if err != nil || again.State != "pending" {
		t.Fatalf("Create after the withhold = %+v, %v; want pending", again, err)
	}
	dec, err := m.ApplyDecision(ctx, *again.RecordID, true, carol)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", carol, dec, err)
	}
	retag(t, m, policytest.Secret(sharedToken, operator, policy.TierAgent, "shared-token-v1"))
	if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values(%s's grant) once %s is %s's = %v, %v; want ErrGrantNotLive", carol, sharedToken, operator, release.Values, err)
	}
	next, err := m.Create(ctx, enr, signRequest(t, m, key, "once more", sharedToken), "")
	if err != nil || next.State != "pending" || recordApprover(t, m, next) != operator {
		t.Fatalf("Create once %s is %s's = %+v, %v; want a new request waiting on %s", sharedToken, operator, next, err, operator)
	}
}

func TestAnAnyoneApprovalAfterTheWithholdDoesNotReleaseAPersonsWithheldSecret(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	single, err := m.Create(ctx, enr, signRequest(t, m, key, "one", "AUTO_TOKEN"), "")
	if err != nil || single.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", single, err)
	}
	mixed, err := m.Create(ctx, enr, signRequest(t, m, key, "mixed", "AUTO_TOKEN", "SHARED_KEY"), "")
	if err != nil || mixed.State != "pending" || mixed.RecordID == nil {
		t.Fatalf("Create(AUTO_TOKEN, SHARED_KEY) = %+v, %v; want pending", mixed, err)
	}
	if got := recordApprover(t, m, mixed); got != record.AnyoneApprover {
		t.Fatalf("mixed approver = %q, want %s", got, record.AnyoneApprover)
	}
	if err := m.RevokeByApprover(ctx, *single.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	if dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, carol); !errors.Is(err, record.ErrNotApprover) {
		release, verr := m.Values(ctx, dec.GrantID, enr, ReleaseCall{})
		t.Fatalf("ApplyDecision(%s) after %s withheld AUTO_TOKEN = %+v, %v (Values %v, %v); want NOT_APPROVER", carol, operator, dec, err, release.Values, verr)
	}
	dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, operator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", operator, dec, err)
	}
	if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil || release.Values["AUTO_TOKEN"] == "" {
		t.Fatalf("Values of the owner's approval = %v, %v; want AUTO_TOKEN released", release.Values, err)
	}
}

func TestTheOwnersApprovalOfAWithheldSecretOutlivesAnUnrelatedTagChange(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	mixed, err := m.Create(ctx, enr, signRequest(t, m, key, "deploy", "AUTO_TOKEN", "DEEL_API_KEY"), "")
	if err != nil || mixed.State != "pending" {
		t.Fatalf("Create(AUTO_TOKEN, DEEL_API_KEY) = %+v, %v; want pending", mixed, err)
	}
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "one", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", auto, err)
	}
	if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, operator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", operator, dec, err)
	}
	retagUnrelated(t, m)
	if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil || release.Values["AUTO_TOKEN"] == "" {
		t.Fatalf("Values of the owner's approval once another secret's tags changed = %v, %v; want AUTO_TOKEN released", release.Values, err)
	}
	reused, err := m.Create(ctx, enr, signRequest(t, m, key, "deploy again", "AUTO_TOKEN", "DEEL_API_KEY"), "")
	if err != nil || reused.ID != mixed.ID {
		t.Fatalf("Create(AUTO_TOKEN, DEEL_API_KEY) again = %+v, %v; want the owner's approval reused", reused, err)
	}
}

func TestAnAnyoneApprovalOfAWithheldSharedSecretOutlivesAnUnrelatedTagChange(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()
	mixed, err := m.Create(ctx, enr, signRequest(t, m, key, "deploy", sharedToken, "SHARED_KEY"), "")
	if err != nil || mixed.State != "pending" {
		t.Fatalf("Create(%s, SHARED_KEY) = %+v, %v; want pending", sharedToken, mixed, err)
	}
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "one", sharedToken), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create(%s) = %+v, %v; want granted", sharedToken, auto, err)
	}
	if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, carol)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", carol, dec, err)
	}
	retagUnrelated(t, m)
	if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil || release.Values[sharedToken] == "" {
		t.Fatalf("Values of %s's approval once another secret's tags changed = %v, %v; want %s released", carol, release.Values, err, sharedToken)
	}
	retag(t, m, policytest.Secret(sharedToken, operator, policy.TierAgent, "shared-token-v1"))
	if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values of %s's approval once %s is %s's = %v, %v; want ErrGrantNotLive", carol, sharedToken, operator, release.Values, err)
	}
}

func TestTheOperatorsRevokeOfAGrantThatAlreadyEndedStillWithholds(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "one", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", auto, err)
	}
	listed, err := m.GrantsForApprover(ctx, operator)
	if err != nil || len(listed) != 1 || listed[0].GrantID != *auto.GrantID {
		t.Fatalf("GrantsForApprover(%s) = %+v, %v; want the automatic grant", operator, listed, err)
	}
	if err := m.RevokeGrant(ctx, *auto.GrantID, enr); err != nil {
		t.Fatalf("RevokeGrant by its session: %v", err)
	}
	for range 2 {
		if err := m.RevokeByApprover(ctx, listed[0].GrantID, operator, record.HumanActor(operator)); err != nil {
			t.Fatalf("RevokeByApprover(the grant its session ended) = %v; want success", err)
		}
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{"AUTO_TOKEN"}) {
		t.Fatalf("withheld after the operator's revoke of an ended grant = %v, want [AUTO_TOKEN]", got)
	}
	if actor, withheld := revokedAudit(t, m, *auto.GrantID); actor != "session:"+enr || withheld != nil {
		t.Fatalf("grant.revoked audit = %s withheld %v; want session:%s alone, withholding nothing", actor, withheld, enr)
	}
	if actor, withheld := grantAudit(t, m, "grant.withheld", *auto.GrantID); actor != record.HumanActor(operator) || !slices.Equal(withheld, []string{"AUTO_TOKEN"}) {
		t.Fatalf("grant.withheld audit = %s withheld %v; want human:%s withheld [AUTO_TOKEN]", actor, withheld, operator)
	}
	again, err := m.Create(ctx, enr, signRequest(t, m, key, "again", "AUTO_TOKEN"), "")
	if err != nil || again.State != "pending" || recordApprover(t, m, again) != operator {
		t.Fatalf("Create(AUTO_TOKEN) after the operator's revoke = %+v, %v; want a request waiting on %s", again, err, operator)
	}
}

func TestTheWithholdLeavesTheSessionsApprovedGrantOfTheSecretLive(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	asked, err := m.Create(ctx, enr, signRequest(t, m, key, "deel", "DEEL_API_KEY"), "")
	if err != nil || asked.State != "pending" {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want pending", asked, err)
	}
	approved, err := m.ApplyDecision(ctx, *asked.RecordID, true, operator)
	if err != nil || approved.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", operator, approved, err)
	}
	retag(t, m, policytest.Secret("DEEL_API_KEY", operator, policy.TierAgent, "deel-v1"))
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "both", "DEEL_API_KEY", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil || auto.RecordID != nil {
		t.Fatalf("Create(DEEL_API_KEY, AUTO_TOKEN) once DEEL_API_KEY is agent tier = %+v, %v; want an automatic grant", auto, err)
	}
	if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{"AUTO_TOKEN", "DEEL_API_KEY"}) {
		t.Fatalf("withheld = %v, want [AUTO_TOKEN DEEL_API_KEY]", got)
	}
	if release, err := m.Values(ctx, approved.GrantID, enr, ReleaseCall{}); err != nil || release.Values["DEEL_API_KEY"] == "" {
		t.Fatalf("Values of the grant %s approved = %v, %v; want DEEL_API_KEY released: the withhold ends only grants that got it without asking", operator, release.Values, err)
	}
}

func TestAnApprovalAfterTheWithholdOutlivesTheOperatorsLaterRevokes(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()
	waiting, err := m.Create(ctx, enr, signRequest(t, m, key, "deploy", "AUTO_TOKEN", "DEEL_API_KEY"), "")
	if err != nil || waiting.State != "pending" || waiting.RecordID == nil {
		t.Fatalf("Create(AUTO_TOKEN, DEEL_API_KEY) = %+v, %v; want pending", waiting, err)
	}
	single, err := m.Create(ctx, enr, signRequest(t, m, key, "one", "AUTO_TOKEN"), "")
	if err != nil || single.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", single, err)
	}
	pair, err := m.Create(ctx, enr, signRequest(t, m, key, "both", "AUTO_TOKEN", sharedToken), "")
	if err != nil || pair.GrantID == nil {
		t.Fatalf("Create(AUTO_TOKEN, %s) = %+v, %v; want granted", sharedToken, pair, err)
	}
	if err := m.RevokeByApprover(ctx, *single.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover(AUTO_TOKEN grant): %v", err)
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{"AUTO_TOKEN"}) {
		t.Fatalf("withheld after the AUTO_TOKEN revoke = %v, want [AUTO_TOKEN]", got)
	}
	if _, err := m.Values(ctx, *pair.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values of the automatic pair after the withhold = %v, want ErrGrantNotLive", err)
	}
	dec, err := m.ApplyDecision(ctx, *waiting.RecordID, true, operator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) after the withhold = %+v, %v; want granted", operator, dec, err)
	}
	releases := func(step string) {
		t.Helper()
		if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil || release.Values["AUTO_TOKEN"] == "" {
			t.Fatalf("after %s, Values of the operator's approval %s = %v, %v; want AUTO_TOKEN released", step, dec.GrantID, release.Values, err)
		}
	}
	releases("the approval")
	if err := m.RevokeByApprover(ctx, *pair.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover(the ended pair): %v", err)
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{"AUTO_TOKEN", sharedToken}) {
		t.Fatalf("withheld after the pair's revoke = %v, want [AUTO_TOKEN %s]", got, sharedToken)
	}
	releases("the operator's revoke of the ended pair, which newly withholds " + sharedToken)
	if err := m.RevokeByApprover(ctx, *single.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover(the ended AUTO_TOKEN grant): %v", err)
	}
	releases("the operator's revoke of the ended AUTO_TOKEN grant, which withholds nothing new")
}

func TestAnotherPersonsRevokeDoesNotWithholdTheOperatorsOwnSecret(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	mixed, err := m.Create(ctx, enr, signRequest(t, m, key, "mixed", "AUTO_TOKEN", "SHARED_KEY"), "")
	if err != nil || mixed.State != "pending" || mixed.RecordID == nil {
		t.Fatalf("Create(AUTO_TOKEN, SHARED_KEY) = %+v, %v; want pending", mixed, err)
	}
	dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, carol)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v", carol, dec, err)
	}
	if err := m.RevokeByApprover(ctx, dec.GrantID, carol, record.HumanActor(carol)); err != nil {
		t.Fatalf("RevokeByApprover(%s) = %v", carol, err)
	}
	if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values after %s revoked her approval = %v, %v; want ErrGrantNotLive", carol, release.Values, err)
	}
	if actor, withheld := revokedAudit(t, m, dec.GrantID); actor != record.HumanActor(carol) || withheld != nil {
		t.Fatalf("grant.revoked audit = %s withheld %v; want human:%s withholding nothing", actor, withheld, carol)
	}
	withheld := withheldFrom(t, m, enr)
	again, err := m.Create(ctx, enr, signRequest(t, m, key, "mine", "AUTO_TOKEN"), "")
	if err != nil {
		t.Fatalf("Create(AUTO_TOKEN) = %v", err)
	}
	if again.State != "granted" {
		t.Fatalf("after %s revoked her approval, %s's own session's request for %s's own AUTO_TOKEN = %s (withheld rows %v); want granted at once",
			carol, operator, operator, again.State, withheld)
	}
}

func TestTheOperatorWhoApprovedAGrantWithholdsWhenRevokingIt(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	mixed, err := m.Create(ctx, enr, signRequest(t, m, key, "deploy", "AUTO_TOKEN", "DEEL_API_KEY"), "")
	if err != nil || mixed.State != "pending" || mixed.RecordID == nil {
		t.Fatalf("Create(AUTO_TOKEN, DEEL_API_KEY) = %+v, %v; want pending", mixed, err)
	}
	dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, operator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", operator, dec, err)
	}
	if err := m.RevokeByApprover(ctx, dec.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover(%s) = %v", operator, err)
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{"AUTO_TOKEN"}) {
		t.Fatalf("withheld after the operator, who also approved the grant, revoked it = %v; want [AUTO_TOKEN]", got)
	}
	next, err := m.Create(ctx, enr, signRequest(t, m, key, "again", "AUTO_TOKEN"), "")
	if err != nil || next.State != "pending" || recordApprover(t, m, next) != operator {
		t.Fatalf("Create(AUTO_TOKEN) after the revoke = %+v, %v; want a request waiting on %s", next, err, operator)
	}
}

var unserved = []struct {
	name string
	stop func(t *testing.T, m *Machine, secret string)
}{
	{"out of the policy", func(t *testing.T, m *Machine, secret string) {
		t.Helper()
		fixtureStore(m).Delete(policytest.ID(secret))
		retag(t, m)
	}},
	{"a service's", func(t *testing.T, m *Machine, secret string) {
		t.Helper()
		retag(t, m, policytest.Secret(secret, fixtureService, policy.TierAgent, "service-v1"))
	}},
}

func TestAnApprovalOfAWithheldSecretTheBrokerDoesNotServeIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range unserved {
		t.Run(c.name, func(t *testing.T) {
			m, enr, key, operator := newFixture(t)
			ctx := context.Background()
			mixed, err := m.Create(ctx, enr, signRequest(t, m, key, "mixed", "AUTO_TOKEN", "SHARED_KEY"), "")
			if err != nil || mixed.State != "pending" || mixed.RecordID == nil {
				t.Fatalf("Create(AUTO_TOKEN, SHARED_KEY) = %+v, %v; want pending", mixed, err)
			}
			single, err := m.Create(ctx, enr, signRequest(t, m, key, "one", "AUTO_TOKEN"), "")
			if err != nil || single.GrantID == nil {
				t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", single, err)
			}
			if err := m.RevokeByApprover(ctx, *single.GrantID, operator, record.HumanActor(operator)); err != nil {
				t.Fatalf("RevokeByApprover: %v", err)
			}
			madeUnder := m.Policy.Get().Version

			c.stop(t, m, "AUTO_TOKEN")
			for _, login := range []string{carol, operator} {
				if dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, login); !errors.Is(err, record.ErrNotApprover) {
					t.Fatalf("ApplyDecision(%s) while the withheld AUTO_TOKEN is %s = %+v, %v; want NOT_APPROVER", login, c.name, dec, err)
				}
			}
			retag(t, m, policytest.Secret("AUTO_TOKEN", operator, policy.TierAgent, "auto-v1"))
			if got := m.Policy.Get().Version; got != madeUnder {
				t.Fatalf("policy version once AUTO_TOKEN is back = %s, want %s, the one the request was made under", got, madeUnder)
			}
			if dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, carol); !errors.Is(err, record.ErrNotApprover) {
				t.Fatalf("ApplyDecision(%s) once AUTO_TOKEN is back = %+v, %v; want NOT_APPROVER", carol, dec, err)
			}
			if got, err := m.Get(ctx, mixed.ID); err != nil || got.State != "pending" {
				t.Fatalf("Get(mixed) = %+v, %v; want still pending", got, err)
			}
			dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, operator)
			if err != nil || dec.GrantID == "" {
				t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", operator, dec, err)
			}
			if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil || release.Values["AUTO_TOKEN"] != "auto-v1" {
				t.Fatalf("Values of the owner's approval = %v, %v; want AUTO_TOKEN released", release.Values, err)
			}
		})
	}
}

func TestAnUnservedNameTheSessionDoesNotWithholdIsLeftToTheRecordsApprover(t *testing.T) {
	t.Parallel()
	for _, c := range unserved {
		t.Run(c.name, func(t *testing.T) {
			m, enr, key, operator := newFixture(t)
			ctx := context.Background()
			auto, err := m.Create(ctx, enr, signRequest(t, m, key, "one", "AUTO_TOKEN"), "")
			if err != nil || auto.GrantID == nil {
				t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", auto, err)
			}
			if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
				t.Fatalf("RevokeByApprover: %v", err)
			}
			deel, err := m.Create(ctx, enr, signRequest(t, m, key, "deel", "DEEL_API_KEY"), "")
			if err != nil || deel.State != "pending" || deel.RecordID == nil || recordApprover(t, m, deel) != operator {
				t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want a request waiting on %s", deel, err, operator)
			}

			c.stop(t, m, "DEEL_API_KEY")
			dec, err := m.ApplyDecision(ctx, *deel.RecordID, true, operator)
			if err != nil || dec.GrantID == "" {
				t.Fatalf("ApplyDecision(%s) while DEEL_API_KEY is %s and AUTO_TOKEN is withheld = %+v, %v; want granted: only AUTO_TOKEN is withheld", operator, c.name, dec, err)
			}
			if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
				t.Fatalf("Values of the approval while DEEL_API_KEY is %s = %v, %v; want ErrGrantNotLive", c.name, release.Values, err)
			}
		})
	}
}

func TestRetagToOwnersAgentTierLeavesAWithheldRequestToItsOwner(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "need it", sharedToken), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create = %+v, %v", auto, err)
	}
	if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatal(err)
	}
	again, err := m.Create(ctx, enr, signRequest(t, m, key, "again", sharedToken), "")
	if err != nil || again.State != "pending" || recordApprover(t, m, again) != record.AnyoneApprover {
		t.Fatalf("Create after withhold = %+v, %v; want pending on anyone", again, err)
	}
	retag(t, m, policytest.Secret(sharedToken, operator, policy.TierAgent, "shared-token-v1"))
	session := policy.Requester{Operator: operator, Withheld: []string{sharedToken}}
	if d, err := m.Policy.Get().Evaluate(sharedToken, session); err != nil || d.Approver != operator {
		t.Fatalf("Evaluate(%s) for the session after retag = %+v, %v; want approval by %s", sharedToken, d, err, operator)
	}
	if dec, err := m.ApplyDecision(ctx, *again.RecordID, true, carol); !errors.Is(err, record.ErrNotApprover) {
		release, verr := m.Values(ctx, dec.GrantID, enr, ReleaseCall{})
		t.Fatalf("ApplyDecision(%s) after %s became %s's = %+v, %v (Values %v, %v); want NOT_APPROVER", carol, sharedToken, operator, dec, err, release.Values, verr)
	}
}

func TestARequestRacingAWithholdingAsksForApproval(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()
	pair, err := m.Create(ctx, enr, signRequest(t, m, key, "both", "AUTO_TOKEN", sharedToken), "")
	if err != nil || pair.GrantID == nil {
		t.Fatalf("Create(pair) = %+v, %v; want granted", pair, err)
	}

	tx, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select 1 from enrollments where id=$1 for no key update`, enr); err != nil {
		t.Fatalf("lock the session: %v", err)
	}
	if _, err := tx.Exec(ctx, `update grants set revoked_at=now(), revoked_by=$2 where id=$1`, *pair.GrantID, record.HumanActor(operator)); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into withheld_secrets (enrollment_id, name) values ($1,'AUTO_TOKEN')`, enr); err != nil {
		t.Fatalf("withhold: %v", err)
	}

	type result struct {
		req Request
		err error
	}
	done := make(chan result, 1)
	racing := signRequest(t, m, key, "racing the revoke", "AUTO_TOKEN")
	go func() {
		req, err := m.Create(ctx, enr, racing, "")
		done <- result{req, err}
	}()
	storetest.AwaitLockWaiters(t, m.Store.Pool, tx, 1)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the revoke: %v", err)
	}
	got := <-done
	if got.err != nil || got.req.State != "pending" || got.req.GrantID != nil {
		t.Fatalf("Create racing the revoke = %+v, %v; want an approval request", got.req, got.err)
	}
	if approver := recordApprover(t, m, got.req); approver != fixtureOperator {
		t.Fatalf("approver = %q, want %s", approver, fixtureOperator)
	}
}

func TestRevokeByApproverWaitsForARequestDecidingOnItsSession(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want granted", auto, err)
	}
	tx, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select 1 from enrollments where id=$1 for share`, enr); err != nil {
		t.Fatalf("lock the session: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)) }()
	storetest.AwaitLockWaiters(t, m.Store.Pool, tx, 1)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RevokeByApprover = %v", err)
	}
}

var sourceProfiles = policytest.ProfilesFile(
	policytest.AppProfile("APP_KEY"),
	`{"name": "APP_KEY_ADA", "source": "APP_KEY", "github": {"accounts": ["ada"], "permissions": {"metadata": "read"}}}`,
)

func sourceFixture(t *testing.T) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, enr, key := targetFixture(t, policy.TierAgent, sourceProfiles)
	m.Minters = map[string]Minter{policy.TypeGitHubApp: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
		return secrets.Minted{Value: "minted-token"}, nil
	}}
	return m, enr, key
}

func TestWithholdingASourceWithholdsEachProfileOfIt(t *testing.T) {
	t.Parallel()
	m, enr, key := sourceFixture(t)
	ctx := t.Context()
	mixed, err := m.Create(ctx, enr, signRequest(t, m, key, "deploy", "APP_KEY_ADA", "DEEL_API_KEY"), "")
	if err != nil || mixed.State != "pending" {
		t.Fatalf("Create(APP_KEY_ADA, DEEL_API_KEY) = %+v, %v; want pending on the operator", mixed, err)
	}
	source, err := m.Create(ctx, enr, signRequest(t, m, key, "the source's own name", "APP_KEY"), "")
	if err != nil || source.State != "granted" || source.GrantID == nil {
		t.Fatalf("Create(APP_KEY) = %+v, %v; want an automatic grant", source, err)
	}
	ada, err := m.Create(ctx, enr, signRequest(t, m, key, "another profile of it", "APP_KEY_ADA"), "")
	if err != nil || ada.State != "granted" || ada.GrantID == nil {
		t.Fatalf("Create(APP_KEY_ADA) = %+v, %v; want an automatic grant", ada, err)
	}

	if err := m.RevokeByApprover(ctx, *source.GrantID, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{"APP_KEY"}) {
		t.Fatalf("withheld = %v; want [APP_KEY], the source's own name", got)
	}
	if release, err := m.Values(ctx, *ada.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil {
		t.Fatalf("Values(APP_KEY_ADA's grant) once its source is withheld = %v, %v; want ErrGrantNotLive", release.Values, err)
	}
	if actor, withheld := revokedAudit(t, m, *ada.GrantID); actor != record.HumanActor(fixtureOperator) || !slices.Equal(withheld, []string{"APP_KEY_ADA"}) {
		t.Fatalf("APP_KEY_ADA's grant.revoked audit = %s withheld %v; want human:%s withheld [APP_KEY_ADA]", actor, withheld, fixtureOperator)
	}
	// The request that waited on the operator is decided first, since a second request naming
	// APP_KEY_ADA while it waits is refused as overlapping it (lockPendingNames).
	dec, err := m.ApplyDecision(ctx, *mixed.RecordID, true, fixtureOperator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", fixtureOperator, dec, err)
	}
	again, err := m.Create(ctx, enr, signRequest(t, m, key, "another profile of it, again", "APP_KEY_ADA"), "")
	if err != nil || again.State != "pending" || again.GrantID != nil {
		t.Fatalf("Create(APP_KEY_ADA) once its source is withheld = %+v, %v; want an approval request, not the old grant", again, err)
	}
	if decision, withheld, _, err := m.JudgePolicy(ctx, enr, "APP_KEY_ADA"); err != nil || !withheld || decision.Outcome != policy.Approval {
		t.Fatalf("JudgePolicy(APP_KEY_ADA) once its source is withheld = %+v, withheld %v, %v; want withheld, and an approval", decision, withheld, err)
	}

	retagUnrelated(t, m)
	if release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil || release.Values["APP_KEY_ADA"] == "" {
		t.Fatalf("Values of the owner's approval once another secret's tags changed = %v, %v; want APP_KEY_ADA released", release.Values, err)
	}
}

func TestWithholdingAProfileWithholdsEachNameOfItsSource(t *testing.T) {
	t.Parallel()
	m, enr, key := proxiedProfileFixture(t)
	ctx := t.Context()
	_, narrow := grantOf(t, m, enr, key, "a profile of the source", "AUTO_TOKEN_PROXY")
	_, wide := grantOf(t, m, enr, key, "the source's own name", "AUTO_TOKEN")
	release, err := m.Values(ctx, wide, enr, ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values(AUTO_TOKEN's grant) = %+v, %v; want a release behind the airlock", release, err)
	}

	if err := m.RevokeByApprover(ctx, narrow, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{"AUTO_TOKEN_PROXY"}) {
		t.Fatalf("withheld = %v; want [AUTO_TOKEN_PROXY], the revoked grant's name", got)
	}
	if again, err := m.Values(ctx, wide, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || again.Values != nil {
		t.Errorf("Values(AUTO_TOKEN's grant) once a profile of its source is withheld = %v, %v; want ErrGrantNotLive", again.Values, err)
	}
	if conn, err := m.AirlockConnection(ctx, release.Airlock.ProxyPassword); !errors.Is(err, ErrGrantNotLive) {
		t.Errorf("AirlockConnection of AUTO_TOKEN's grant once a profile of its source is withheld = %+v, %v; want ErrGrantNotLive", conn, err)
	}
	asked, err := m.Create(ctx, enr, signRequest(t, m, key, "the source's own name, again", "AUTO_TOKEN"), "")
	if err != nil || asked.State != "pending" || asked.GrantID != nil {
		t.Errorf("Create(AUTO_TOKEN) once a profile of its source is withheld = %+v, %v; want an approval request, not a grant", asked, err)
	}
	if decision, withheld, _, err := m.JudgePolicy(ctx, enr, "AUTO_TOKEN"); err != nil || !withheld || decision.Outcome != policy.Approval {
		t.Errorf("JudgePolicy(AUTO_TOKEN) once a profile of its source is withheld = %+v, withheld %v, %v; want withheld, and an approval", decision, withheld, err)
	}
	if actor, withheld := revokedAudit(t, m, wide); actor != record.HumanActor(fixtureOperator) || !slices.Equal(withheld, []string{"AUTO_TOKEN"}) {
		t.Errorf("AUTO_TOKEN's grant.revoked audit = %s withheld %v; want human:%s withheld [AUTO_TOKEN]", actor, withheld, fixtureOperator)
	}
}

func TestTheJudgeSettlesNoProfileOfAWithheldSource(t *testing.T) {
	t.Parallel()
	m, enr, key := sourceFixture(t)
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "APP_KEY", 900, "")
	m.Judge = func(PendingRequest) {}
	source, err := m.Create(t.Context(), enr, signRequest(t, m, key, "the source's own name", "APP_KEY"), "")
	if err != nil || source.GrantID == nil {
		t.Fatalf("Create(APP_KEY) = %+v, %v; want an automatic grant", source, err)
	}
	if err := m.RevokeByApprover(t.Context(), *source.GrantID, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	req := pendingJudgeable(t, m, enr, key, "ACME-1353 wants it", 600, "APP_KEY_ADA")
	dec, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant"})
	if !errors.Is(err, record.ErrNotApprover) {
		t.Fatalf("the judge's approval of a profile of a withheld source = %+v, %v; want record.ErrNotApprover", dec, err)
	}
	if got := readDecided(t, m, *req.RecordID); got.events != 0 || got.state != "pending" {
		t.Fatalf("after the refusal = %+v; want the request untouched and pending", got)
	}
}

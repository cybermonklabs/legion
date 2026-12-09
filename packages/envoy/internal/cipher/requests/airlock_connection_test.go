package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// twoNameRules are the names the connection tests release behind the proxy: a stored key pair,
// behind the aws kind, whose two slots prove that any slot of a grant opens a connection, and a
// google-login, whose type the connection answers.
func twoNameRules() proxyrules.Rules {
	return bound(rule("AWS_KEY", "aws"), rule("LOGIN_KEY", "example"))
}

// twoNameGrant is a live grant of AWS_KEY and LOGIN_KEY, released once so its placeholders exist,
// with reason as its request's signed reason.
func twoNameGrant(t *testing.T, reason string) (m *Machine, enrollmentID, grantID string, release Release) {
	t.Helper()
	m, enrollmentID, key, _ := newPlaceholderFixture(t, twoNameRules())
	retag(t, m,
		policytest.Secret("AWS_KEY", fixtureOperator, policy.TierAgent, `{"acc`+`ess_key_id":"AKI`+`AONE","sec`+`ret_acc`+`ess_key":"real-secret"}`),
		policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
	)
	m.Minters = map[string]Minter{policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
		return secrets.Minted{Value: "real-access-token"}, nil
	}}
	_, grantID = grantOf(t, m, enrollmentID, key, reason, "AWS_KEY", "LOGIN_KEY")
	release, err := m.Values(t.Context(), grantID, enrollmentID, ReleaseCall{})
	if err != nil {
		t.Fatalf("Values: %v", err)
	}
	return m, enrollmentID, grantID, release
}

// TestAirlockConnectionAnswersEverySlotOfALiveGrant: a connection opened with any one of a live
// grant's placeholders proves the whole grant — its ids, its expiry, the issue its request named,
// and every airlock name with its slots and its type — so the proxy can swap any of them.
func TestAirlockConnectionAnswersEverySlotOfALiveGrant(t *testing.T) {
	t.Parallel()
	m, enr, grantID, release := twoNameGrant(t, "deploy for INFRA-1352 today")
	for slot, placeholder := range maps.Clone(release.Airlock.Names["AWS_KEY"].Slots) {
		conn, err := m.AirlockConnection(t.Context(), placeholder)
		if err != nil {
			t.Fatalf("AirlockConnection(the %s placeholder): %v", slot, err)
		}
		if conn.GrantID != grantID || conn.EnrollmentID != enr {
			t.Errorf("connection on the %s placeholder = grant %s of enrollment %s; want %s and %s", slot, conn.GrantID, conn.EnrollmentID, grantID, enr)
		}
		if conn.Issue != "INFRA-1352" {
			t.Errorf("connection issue = %q, want INFRA-1352, which the request's reason named", conn.Issue)
		}
		if conn.Expires == nil || release.Expires == nil || !conn.Expires.Equal(*release.Expires) {
			t.Errorf("connection expires %v, want the grant's own %v", conn.Expires, release.Expires)
		}
		if got := slices.Sorted(maps.Keys(conn.Names)); !slices.Equal(got, []string{"AWS_KEY", "LOGIN_KEY"}) {
			t.Fatalf("connection names = %v; want both of the grant's", got)
		}
		if got, want := conn.Names["AWS_KEY"].Slots, release.Airlock.Names["AWS_KEY"].Slots; !maps.Equal(got, want) {
			t.Errorf("AWS_KEY's slots = %v, want the released %v", got, want)
		}
		if got := conn.Names["AWS_KEY"].Type; got != "" {
			t.Errorf("AWS_KEY's type = %q, want empty: it is a stored secret", got)
		}
		if got := conn.Names["LOGIN_KEY"].Type; got != policy.TypeGoogleLogin {
			t.Errorf("LOGIN_KEY's type = %q, want %s", got, policy.TypeGoogleLogin)
		}
	}
}

// TestAirlockConnectionRefusesWhatOpensNothing: a placeholder no row holds and a placeholder
// whose grant has ended are both ErrGrantNotLive, which the proxy answers 407. A revoked grant's
// own string is the case that matters: it is in a running command's environment.
func TestAirlockConnectionRefusesWhatOpensNothing(t *testing.T) {
	t.Parallel()
	m, enr, grantID, release := twoNameGrant(t, "no issue here")
	if conn, err := m.AirlockConnection(t.Context(), placeholder.Prefix+"neverMintedByThisBrokerAtAll00"); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("AirlockConnection(an unknown placeholder) = %+v, %v; want ErrGrantNotLive", conn, err)
	}
	if conn, err := m.AirlockConnection(t.Context(), ""); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("AirlockConnection(no placeholder) = %+v, %v; want ErrGrantNotLive", conn, err)
	}
	placeholder := release.Airlock.ProxyPassword
	if err := m.RevokeGrant(t.Context(), grantID, enr); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	if conn, err := m.AirlockConnection(t.Context(), placeholder); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("AirlockConnection(a revoked grant's placeholder) = %+v, %v; want ErrGrantNotLive", conn, err)
	}
}

// TestAirlockConnectionDropsAWithheldName: a name its operator withheld from the session is not
// on the connection of a grant nobody decided, so the proxy carries nothing for it, and a
// connection left with no name at all is refused with ErrAirlockNoNames rather than opened empty.
// The rows are written directly: what the connection reads is withheld_secrets, whatever wrote
// it, and the grant is one the session got without asking, which a withhold that wrote them
// would also have ended (withhold).
func TestAirlockConnectionDropsAWithheldName(t *testing.T) {
	t.Parallel()
	m, enr, _, release := twoNameGrant(t, "read both")
	placeholder := release.Airlock.Names["AWS_KEY"].Slots[SlotAWSAccessKeyID]
	withhold := func(name string) {
		t.Helper()
		if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,$2)`, enr, name); err != nil {
			t.Fatal(err)
		}
	}

	withhold("LOGIN_KEY")
	conn, err := m.AirlockConnection(t.Context(), placeholder)
	if err != nil {
		t.Fatalf("AirlockConnection with LOGIN_KEY withheld: %v", err)
	}
	if got := slices.Sorted(maps.Keys(conn.Names)); !slices.Equal(got, []string{"AWS_KEY"}) {
		t.Fatalf("connection names = %v; want AWS_KEY alone, with the withheld LOGIN_KEY dropped", got)
	}

	withhold("AWS_KEY")
	if conn, err := m.AirlockConnection(t.Context(), placeholder); !errors.Is(err, ErrAirlockNoNames) {
		t.Fatalf("AirlockConnection with every name withheld = %+v, %v; want ErrAirlockNoNames", conn, err)
	}
}

// proxiedProfileFile is a profiles file of two profiles of the stored secret AUTO_TOKEN behind the
// example kind, which the session gets without asking: AUTO_TOKEN, which holds the source's own
// name, so the session can ask for the source and its operator withhold it by revoking that grant,
// and AUTO_TOKEN_PROXY, a profile of another name.
var proxiedProfileFile = policytest.KindsFile(
	`{"name": "AUTO_TOKEN", "proxy": "example"}`,
	`{"name": "AUTO_TOKEN_PROXY", "source": "AUTO_TOKEN", "proxy": "example"}`,
)

// proxiedProfileFixture is newAirlockFixture serving proxiedProfileFile with the proxy's URL and
// certificate, so a release of either profile takes the placeholder path.
func proxiedProfileFixture(t *testing.T) (*Machine, string, *ecdsa.PrivateKey) {
	t.Helper()
	m, enr, key := newAirlockFixture(t, proxiedProfileFile)
	m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
	return m, enr, key
}

// TestAirlockConnectionDropsAProfileOfAWithheldSource: a session's operator who withholds a source
// withholds each profile of it (policy.Set.Withholds), so a connection whose grant, one the
// session got without asking, holds a proxied profile of another name is refused with
// ErrAirlockNoNames once the source alone is withheld, as it is when the profile's own name is.
func TestAirlockConnectionDropsAProfileOfAWithheldSource(t *testing.T) {
	t.Parallel()
	m, enr, key := proxiedProfileFixture(t)
	_, grantID := grantOf(t, m, enr, key, "read it through the proxy", "AUTO_TOKEN_PROXY")
	release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
	if err != nil {
		t.Fatalf("Values: %v", err)
	}
	placeholder := release.Airlock.ProxyPassword
	if conn, err := m.AirlockConnection(t.Context(), placeholder); err != nil || !slices.Equal(slices.Sorted(maps.Keys(conn.Names)), []string{"AUTO_TOKEN_PROXY"}) {
		t.Fatalf("AirlockConnection before the withhold = %+v, %v; want AUTO_TOKEN_PROXY carried", conn, err)
	}

	if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,'AUTO_TOKEN')`, enr); err != nil {
		t.Fatal(err)
	}
	if conn, err := m.AirlockConnection(t.Context(), placeholder); !errors.Is(err, ErrAirlockNoNames) {
		t.Fatalf("AirlockConnection with the profile's source withheld = %+v, %v; want ErrAirlockNoNames", conn, err)
	}
}

// TestAirlockConnectionDropsTheSourcesOwnNameOnceAProfileOfItIsWithheld is the other direction: a
// withhold decides by source (policy.Set.Withholds), so a connection whose grant, one the session
// got without asking, holds AUTO_TOKEN, the proxied profile that holds the source's own name, is
// refused with ErrAirlockNoNames once AUTO_TOKEN_PROXY, another profile of that source, is the one
// name withheld.
func TestAirlockConnectionDropsTheSourcesOwnNameOnceAProfileOfItIsWithheld(t *testing.T) {
	t.Parallel()
	m, enr, key := proxiedProfileFixture(t)
	_, grantID := grantOf(t, m, enr, key, "the source through the proxy", "AUTO_TOKEN")
	release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
	if err != nil {
		t.Fatalf("Values: %v", err)
	}
	placeholder := release.Airlock.ProxyPassword
	if conn, err := m.AirlockConnection(t.Context(), placeholder); err != nil || !slices.Equal(slices.Sorted(maps.Keys(conn.Names)), []string{"AUTO_TOKEN"}) {
		t.Fatalf("AirlockConnection before the withhold = %+v, %v; want AUTO_TOKEN carried", conn, err)
	}

	if _, err := m.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1,'AUTO_TOKEN_PROXY')`, enr); err != nil {
		t.Fatal(err)
	}
	if conn, err := m.AirlockConnection(t.Context(), placeholder); !errors.Is(err, ErrAirlockNoNames) {
		t.Fatalf("AirlockConnection with another profile of the source withheld = %+v, %v; want ErrAirlockNoNames", conn, err)
	}
}

// withholdAsItsOperator withholds source from session enr as its operator does: the session gets
// source without asking, and the operator revokes that grant (RevokeByApprover, withhold).
func withholdAsItsOperator(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, source string) {
	t.Helper()
	_, auto := grantOf(t, m, enr, key, "the source, without asking", source)
	if err := m.RevokeByApprover(t.Context(), auto, fixtureOperator, record.HumanActor(fixtureOperator)); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	if got := withheldFrom(t, m, enr); !slices.Equal(got, []string{source}) {
		t.Fatalf("withheld = %v; want [%s]", got, source)
	}
}

// approveAndRelease approves pending request req as the operator, who owns every name the
// fixture's withhold sends to a person, and answers the first release of its grant, failing t
// unless that release holds a name back behind the airlock.
func approveAndRelease(t *testing.T, m *Machine, enr string, req Request) Release {
	t.Helper()
	if req.State != "pending" || req.RecordID == nil {
		t.Fatalf("request %+v; want it pending on a person", req)
	}
	dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want granted", fixtureOperator, dec, err)
	}
	release, err := m.Values(t.Context(), dec.GrantID, enr, ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values of the approved grant = %+v, %v; want a release behind the airlock", release, err)
	}
	return release
}

// carries fails t unless a connection opened with release's proxy password carries want and
// nothing else.
func carries(t *testing.T, m *Machine, release Release, want ...string) {
	t.Helper()
	conn, err := m.AirlockConnection(t.Context(), release.Airlock.ProxyPassword)
	if err != nil {
		t.Fatalf("AirlockConnection of the approved grant: %v; want %v carried", err, want)
	}
	if got := slices.Sorted(maps.Keys(conn.Names)); !slices.Equal(got, want) {
		t.Fatalf("connection names = %v; want %v", got, want)
	}
}

// TestAirlockConnectionCarriesAWithheldNameAPersonApproved: a withhold ends every grant that got
// the name without asking, in its own transaction (withhold), and an approval given after it
// stands, as Values releases it (stillAllowed). So the proxy carries a withheld name its owner
// approved for the session after the withhold, as it carries any other approval.
func TestAirlockConnectionCarriesAWithheldNameAPersonApproved(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
	withholdAsItsOperator(t, m, enr, key, "AUTO_TOKEN")
	asked, err := m.Create(t.Context(), enr, signRequest(t, m, key, "asked again once withheld", "AUTO_TOKEN"), "")
	if err != nil {
		t.Fatalf("Create(AUTO_TOKEN) once withheld: %v", err)
	}
	carries(t, m, approveAndRelease(t, m, enr, asked), "AUTO_TOKEN")
}

// TestAirlockConnectionCarriesAProfileOfAWithheldSourceAPersonApproved: the same for a proxied
// profile whose source is withheld, which the withhold sends to the source's owner
// (policy.Set.Withholds): the owner's approval of the profile after the withhold is carried.
func TestAirlockConnectionCarriesAProfileOfAWithheldSourceAPersonApproved(t *testing.T) {
	t.Parallel()
	m, enr, key := proxiedProfileFixture(t)
	withholdAsItsOperator(t, m, enr, key, "AUTO_TOKEN")
	asked, err := m.Create(t.Context(), enr, signRequest(t, m, key, "the profile, once its source is withheld", "AUTO_TOKEN_PROXY"), "")
	if err != nil {
		t.Fatalf("Create(AUTO_TOKEN_PROXY) once its source is withheld: %v", err)
	}
	carries(t, m, approveAndRelease(t, m, enr, asked), "AUTO_TOKEN_PROXY")
}

// TestAirlockConnectionCarriesAWithheldNameARequestGotWithoutAskingThatAPersonApproved: a request
// that got a proxied profile without asking while it waited on the operator for another name, and
// that the operator approves after withholding the profile's source, is an approval like any
// other (TestWithholdingASourceWithholdsEachProfileOfIt): Values releases the profile, its
// automatic decision notwithstanding, since the person who decided the request approved it under
// the withhold (stillAllowed). So the proxy carries it too.
func TestAirlockConnectionCarriesAWithheldNameARequestGotWithoutAskingThatAPersonApproved(t *testing.T) {
	t.Parallel()
	m, enr, key := proxiedProfileFixture(t)
	mixed, err := m.Create(t.Context(), enr, signRequest(t, m, key, "deploy", "AUTO_TOKEN_PROXY", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(AUTO_TOKEN_PROXY, DEEL_API_KEY): %v", err)
	}
	withholdAsItsOperator(t, m, enr, key, "AUTO_TOKEN")
	release := approveAndRelease(t, m, enr, mixed)
	if release.Values["DEEL_API_KEY"] != "deel-v1" {
		t.Fatalf("released values = %v; want DEEL_API_KEY's", release.Values)
	}
	carries(t, m, release, "AUTO_TOKEN_PROXY")
}

// TestAirlockValuesAnswersTheRealValuesOfTheAirlocksNames: what the proxy swaps in, and the
// policy version the checks ran under, which the proxy holds beside them. The names the
// rules do not hold back are no part of it, since the session already holds them.
func TestAirlockValuesAnswersTheRealValuesOfTheAirlocksNames(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
	retag(t, m, policytest.Secret("SECOND_TOKEN", fixtureOperator, policy.TierAgent, "second-v1"))
	_, grantID := grantOf(t, m, enr, key, "read both", "AUTO_TOKEN", "SECOND_TOKEN")
	if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values: %v", err)
	}

	values, version, err := m.AirlockValues(t.Context(), grantID)
	if err != nil {
		t.Fatalf("AirlockValues: %v", err)
	}
	if want := m.PolicyVersion(); version != want {
		t.Fatalf("AirlockValues read under policy version %q, want the live %q", version, want)
	}
	if len(values) != 1 {
		t.Fatalf("AirlockValues = %v, want the airlock's name alone: the session already holds the rest", values)
	}
	held := values["AUTO_TOKEN"]
	if want := map[string]string{SlotValue: "auto-v1"}; !maps.Equal(held.Slots, want) {
		t.Fatalf("AUTO_TOKEN's slots = %v, want %v: a stored secret is its value slot alone", held.Slots, want)
	}
	if !held.Expires.IsZero() || held.Type != "" {
		t.Fatalf("AUTO_TOKEN = %+v; want no expiry and no type: a stored value is read again only when its name is", held)
	}
}

// TestAirlockValuesEndsAGrantWhoseAirlockEntryChanged: the proxy's own read makes the full
// release checks, so a grant Values would end is ended here too rather than going on being
// proxied by the pod that holds the connection: here a grant whose profile moved to another kind.
func TestAirlockValuesEndsAGrantWhoseAirlockEntryChanged(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values: %v", err)
	}

	rollProfiles(t, m, rulesProfiles(t, bound(rule("AUTO_TOKEN", "slack"))))
	if values, version, err := m.AirlockValues(t.Context(), grantID); !errors.Is(err, ErrGrantNotLive) || values != nil || version != "" {
		t.Fatalf("AirlockValues after the entry changed = %v, %q, %v; want ErrGrantNotLive and no value", values, version, err)
	}
	if by, audits := endedForGood(t, m, grantID); by != GrantEndedActor || audits != 1 {
		t.Fatalf("grant revoked_by = %q with %d grant.revoked rows by it; want %s and 1, as Values ends it", by, audits, GrantEndedActor)
	}
	if _, err := m.AirlockConnection(t.Context(), placeholderRows(t, m, grantID)["AUTO_TOKEN/"+SlotValue]); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("AirlockConnection after the grant ended = %v; want ErrGrantNotLive", err)
	}
}

// TestTheSweeperDeletesThePlaceholdersOfGrantsThatHaveEnded: the rows of a live grant stay and
// the rows of a revoked one go, so the table does not grow with every grant the broker ever made.
func TestTheSweeperDeletesThePlaceholdersOfGrantsThatHaveEnded(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
	_, ended := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	if _, err := m.Values(t.Context(), ended, enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values: %v", err)
	}
	if deleted, err := m.deleteSpentPlaceholders(t.Context()); err != nil || deleted != 0 {
		t.Fatalf("the sweep deleted %d rows of a live grant, %v; want none", deleted, err)
	}
	if err := m.RevokeGrant(t.Context(), ended, enr); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	if deleted, err := m.deleteSpentPlaceholders(t.Context()); err != nil || deleted != 1 {
		t.Fatalf("the sweep deleted %d rows of the revoked grant, %v; want its one row", deleted, err)
	}
	if rows := placeholderRows(t, m, ended); len(rows) != 0 {
		t.Fatalf("the revoked grant still holds %v", rows)
	}
}

// TestAirlockConnectionAnswersTheEnrollmentsSessionAndRuntime: the proxy names the caller of each
// tunnel it opens and each dial it fails by the session and the runtime behind the grant
// (proxy's dialFields), and this read is where both come from. They are the enrollment's
// own columns, read in the join the connection read already makes, so an enrollment with no
// session answers the empty string rather than refusing the connection.
func TestAirlockConnectionAnswersTheEnrollmentsSessionAndRuntime(t *testing.T) {
	t.Parallel()
	m, enr, _, release := twoNameGrant(t, "reach the service")
	placeholder := release.Airlock.Names["LOGIN_KEY"].Slots[SlotValue]
	// The fixture enrolls with no session, so the row names one: a read that answered the empty
	// string for the session, or read another table's session column, would otherwise pass.
	session := "session-" + t.Name()
	nameSession(t, m, enr, session)
	var runtimeID string
	if err := m.Store.Pool.QueryRow(t.Context(),
		`select runtime_id from enrollments where id=$1`, enr).Scan(&runtimeID); err != nil {
		t.Fatalf("read the enrollment's runtime: %v", err)
	}
	if runtimeID == "" {
		t.Fatal("the fixture's enrollment names no runtime, so this row could not tell a read of that column from an empty one")
	}
	conn, err := m.AirlockConnection(t.Context(), placeholder)
	if err != nil {
		t.Fatalf("AirlockConnection: %v", err)
	}
	if conn.RuntimeID != runtimeID {
		t.Errorf("connection runtime = %q, want the enrollment's %q", conn.RuntimeID, runtimeID)
	}
	if conn.SessionID != session {
		t.Errorf("connection session = %q, want the enrollment's %q", conn.SessionID, session)
	}

	// An enrollment with no session at all: the column is null, which the read answers as the
	// empty string rather than failing the scan, so a session that names none still opens a
	// connection and the proxy's lines about it name no session.
	if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set session_id=null where id=$1`, enr); err != nil {
		t.Fatalf("clear the enrollment's session: %v", err)
	}
	conn, err = m.AirlockConnection(t.Context(), placeholder)
	if err != nil {
		t.Fatalf("AirlockConnection with no session on the enrollment: %v", err)
	}
	if conn.SessionID != "" || conn.RuntimeID != runtimeID {
		t.Fatalf("connection session = %q and runtime = %q; want no session and the enrollment's runtime", conn.SessionID, conn.RuntimeID)
	}
}

// TestAirlockTargetIsAJudgedGrantsTargetAlone: the target the airlock holds a name's calls to is
// the target its request recorded, in proxyrules' form for each of R12's kinds, where the model
// judge decided the grant (decided_by a judge actor), and none for a grant a person decided, one
// nobody decided, and a judged one whose request names no target.
func TestAirlockTargetIsAJudgedGrantsTargetAlone(t *testing.T) {
	t.Parallel()
	judge := record.JudgeActor(judgeModel)
	resource := func(kind, subscription, name string) record.Target {
		return record.Target{Resource: record.Resource{Kind: kind, Subscription: subscription, Name: name}}
	}
	const subscription = "00000000-0000-4000-8000-000000000001"
	for _, row := range []struct {
		name      string
		decidedBy string
		target    record.Target
		want      *proxyrules.Target
	}{
		{"a judged GitHub target", judge, record.Target{Account: "acme", Repositories: []string{"gadgets", "widgets"}},
			&proxyrules.Target{Kind: record.TargetGitHubRepository, Resources: []string{"acme/gadgets", "acme/widgets"}}},
		{"a judged account form, which names no repository", judge, record.Target{Account: "acme"},
			&proxyrules.Target{Kind: record.TargetGitHubRepository, Resources: []string{}}},
		{"a judged Azure resource group", judge, resource(record.TargetAzureResourceGroup, subscription, "rg-a"),
			&proxyrules.Target{Kind: record.TargetAzureResourceGroup, Resources: []string{subscription + "/rg-a"}}},
		{"a judged Google project", judge, resource(record.TargetGoogleProject, "", "p-a"),
			&proxyrules.Target{Kind: record.TargetGoogleProject, Resources: []string{"p-a"}}},
		{"a judged Tailscale device", judge, resource(record.TargetTailscaleDevice, "", "d-a"),
			&proxyrules.Target{Kind: record.TargetTailscaleDevice, Resources: []string{"d-a"}}},
		{"a judged grant of no target", judge, record.Target{}, nil},
		{"a person's decision", fixtureOperator, record.Target{Account: "acme", Repositories: []string{"widgets"}}, nil},
		{"nobody's decision", "", resource(record.TargetGoogleProject, "", "p-a"), nil},
		{"the judge's prefix naming no model", "judge:", resource(record.TargetGoogleProject, "", "p-a"), nil},
	} {
		if got := airlockTarget(policy.Secret{}, row.decidedBy, row.target); !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s: airlockTarget(%q, %+v) = %+v; want %+v", row.name, row.decidedBy, row.target, got, row.want)
		}
	}
}

// TestAJudgedGrantsAirlockReleaseCarriesItsTarget: AirlockValues answers, beside a name's values,
// the target the proxy holds the name's calls to (AirlockSecret.Target, which the proxy puts in
// proxyrules.Grant): for a grant of a judge key the model judge decided, the target its request
// recorded, as the stored fact requests.decided_by = judge:<model> says the judge decided it; and
// none for a request of the same key and kind its person decided once the judge's hold ended,
// whose GitHub target the release cuts a token to as before R12.
func TestAJudgedGrantsAirlockReleaseCarriesItsTarget(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule("DEEL_API_KEY", "example")))
	rollProfiles(t, m, policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"example","target":"github-repository"}`))
	policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "")
	m.JudgeRemote = true
	ask := func(location string) Request {
		t.Helper()
		lifetime := 600
		compact, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{
			{Type: record.KindAgentSecret, Identifier: "DEEL_API_KEY", Actions: []string{"inject"}, Locations: []string{location}},
		}, "ACME-1353 wants it", "", &lifetime, time.Now())
		if err != nil {
			t.Fatalf("record.Sign: %v", err)
		}
		req, err := m.Create(t.Context(), enr, compact, "")
		if err != nil || req.RecordID == nil || req.State != "pending" {
			t.Fatalf("Create(DEEL_API_KEY --target %s) = %+v, %v; want it pending on the judge", location, req, err)
		}
		return req
	}
	targetOf := func(grantID string) *proxyrules.Target {
		t.Helper()
		values, _, err := m.AirlockValues(t.Context(), grantID)
		if err != nil {
			t.Fatalf("AirlockValues(%s): %v", grantID, err)
		}
		held, ok := values["DEEL_API_KEY"]
		if !ok {
			t.Fatalf("AirlockValues(%s) = %v; want DEEL_API_KEY behind the airlock", grantID, values)
		}
		return held.Target
	}

	judged := ask(policytest.JudgedTarget)
	dec, err := m.ApplyJudgeDecision(t.Context(), *judged.RecordID, judgeModel, audit.Judged{Verdict: "grant"}, m.scopeForDecision(t.Context(), *judged.RecordID))
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyJudgeDecision = %+v, %v; want a grant", dec, err)
	}
	if got := readDecided(t, m, *judged.RecordID).decidedBy; got != record.JudgeActor(judgeModel) {
		t.Fatalf("the judged request was decided by %q; want %q", got, record.JudgeActor(judgeModel))
	}
	if got, want := targetOf(dec.GrantID), (&proxyrules.Target{Kind: record.TargetGitHubRepository, Resources: []string{"acme-org/widgets"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("the judged grant's target = %+v; want %+v", got, want)
	}
	released, err := m.Values(t.Context(), dec.GrantID, enr, ReleaseCall{})
	if err != nil {
		t.Fatal(err)
	}
	password := released.Airlock.Names["DEEL_API_KEY"].Slots[SlotValue]
	connection, err := m.AirlockConnection(t.Context(), password)
	if err != nil {
		t.Fatal(err)
	}
	var revision string
	if err := m.Store.Pool.QueryRow(t.Context(), `select policy_revision::text from requests where id=$1`, judged.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if !connection.Judged || connection.GrantRevision != revision ||
		connection.Names["DEEL_API_KEY"].TargetKind != record.TargetGitHubRepository ||
		!slices.Equal(connection.Names["DEEL_API_KEY"].TargetResources, []string{"acme-org/widgets"}) {
		t.Errorf("judged connection evidence = %+v; want revision %s and the recorded target", connection, revision)
	}
	others, err := m.ProxyGrantsOfEnrollment(t.Context(), enr, "", []string{"DEEL_API_KEY"})
	if err != nil || len(others) != 1 || !reflect.DeepEqual(others[0], connection) {
		t.Errorf("enrollment evidence = %+v, %v; want %+v", others, err, connection)
	}

	personal := ask("https://github.com/acme-org/gadgets")
	endHold(t, m, personal.ID)
	dec, err = m.ApplyDecision(t.Context(), *personal.RecordID, true, fixtureOperator)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(%s) = %+v, %v; want a grant", fixtureOperator, dec, err)
	}
	if got := targetOf(dec.GrantID); got != nil {
		t.Errorf("the target of the grant a person decided = %+v; want none", got)
	}
}

func TestAirlockConnectionNamesAJudgedProbeWithNoTarget(t *testing.T) {
	t.Parallel()
	const name = "AIRLOCK_JUDGE_PROBE"
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule(name, "example")))
	rollProfiles(t, m, policytest.KindsFile())
	probe := policytest.Judged(policytest.Proxied(policytest.Secret(name, fixtureOperator, policy.TierHuman, "probe-fixture"), "example"), 900, "grant the probe")
	delete(probe.Tags, policy.TagTarget)
	retag(t, m, probe)
	m.JudgeRemote = true
	req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "ACME-1353 wants it", name), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("Create = %+v, %v; want a held probe request", req, err)
	}
	dec, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, audit.Judged{Verdict: "grant"}, m.scopeForDecision(t.Context(), *req.RecordID))
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyJudgeDecision = %+v, %v", dec, err)
	}
	release, err := m.Values(t.Context(), dec.GrantID, enr, ReleaseCall{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := m.AirlockConnection(t.Context(), release.Airlock.Names[name].Slots[SlotValue])
	if err != nil {
		t.Fatal(err)
	}
	if !conn.Judged || conn.GrantRevision == "" || conn.Names[name].TargetKind != "" || len(conn.Names[name].TargetResources) != 0 {
		t.Errorf("probe connection evidence = %+v; want judged with its revision and no target", conn)
	}
}

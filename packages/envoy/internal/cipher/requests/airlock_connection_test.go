package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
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
	m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
		return secrets.Minted{Value: "real-access-token"}, nil
	}, Metadata: m.Minters[policy.TypeGoogleLogin].Metadata}}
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
// If this test fails because it is brittle, delete it.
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
// If this test fails because it is brittle, delete it.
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
	if err := m.RevokeGrant(t.Context(), grantID, enr, nil); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	if conn, err := m.AirlockConnection(t.Context(), placeholder); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("AirlockConnection(a revoked grant's placeholder) = %+v, %v; want ErrGrantNotLive", conn, err)
	}
}

// TestAirlockConnectionNamesAnEndedGrantOnlyOnceItsPlaceholderResolved: a placeholder whose own
// row the read finds, of a grant that has ended - revoked, of an enrollment that ended, or expired
// - is refused with an EndedGrantError naming that row's grant, and so is one whose grant the read
// itself ends for good: its person a restricted member (endGrant), or a name of it in a private
// project the session no longer names (proxyNamesOf's project rule). It is ErrGrantNotLive to
// errors.Is and reads as the refusal it wraps, so the proxy's 407 reads as it did, and the grant id
// is in no word of it. A read after the grant ended for good is the same typed refusal, in
// ErrGrantNotLive's own words. A placeholder no row holds, and no placeholder at all, are the bare
// ErrGrantNotLive and name no grant: the proxy takes a named grant's values out of its pod, and a
// string a command made up must never choose which.
func TestAirlockConnectionNamesAnEndedGrantOnlyOnceItsPlaceholderResolved(t *testing.T) {
	t.Parallel()
	type endedGrantRow struct {
		m                     *Machine
		enrollmentID, grantID string
		placeholders          []string
	}
	twoNames := func(t *testing.T) endedGrantRow {
		m, enr, grantID, release := twoNameGrant(t, "read both")
		return endedGrantRow{m, enr, grantID, slices.Collect(maps.Values(release.Airlock.Names["AWS_KEY"].Slots))}
	}
	for _, c := range []struct {
		name  string
		grant func(t *testing.T) endedGrantRow
		end   func(t *testing.T, g endedGrantRow)
		// words is the refusal the first read after the end answers in, word for word, and is
		// the sentinel that refusal wraps beside ErrGrantNotLive.
		words, is error
	}{
		{"revoked", twoNames, func(t *testing.T, g endedGrantRow) {
			if err := g.m.RevokeGrant(t.Context(), g.grantID, g.enrollmentID, nil); err != nil {
				t.Fatalf("RevokeGrant: %v", err)
			}
		}, ErrGrantNotLive, ErrGrantNotLive},
		{"its enrollment ended", twoNames, func(t *testing.T, g endedGrantRow) {
			if _, err := g.m.Store.Pool.Exec(t.Context(), `update enrollments set revoked_at=now() where id=$1`, g.enrollmentID); err != nil {
				t.Fatalf("end enrollment %s: %v", g.enrollmentID, err)
			}
		}, ErrGrantNotLive, ErrGrantNotLive},
		{"expired", twoNames, func(t *testing.T, g endedGrantRow) {
			age(t, g.m, g.grantID, grantLifetime(t, g.m, g.grantID)+time.Minute)
		}, ErrGrantNotLive, ErrGrantNotLive},
		{"its person a restricted member", twoNames, func(t *testing.T, g endedGrantRow) {
			stand := projectaccesstest.NewServer(t, nil, map[string]string{fixtureOperator: projectaccess.MemberRestricted})
			g.m.Projects = projectaccess.New(stand.URL, stand.Account, nil)
		}, restrictedMember(), errRestrictedMember},
		{"its name's project private and unnamed", func(t *testing.T) endedGrantRow {
			m, enr, key, _ := newProjectFixture(t, bound(rule("TEAM_TOKEN", "example")), publicTeam)
			_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN")
			if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
				t.Fatalf("Values: %v", err)
			}
			return endedGrantRow{m, enr, grantID, []string{placeholderRows(t, m, grantID)["TEAM_TOKEN/"+SlotValue]}}
		}, func(t *testing.T, g endedGrantRow) {
			answerFrom(t, g.m, dispatchRows(privateTeam(fixtureOperator)))
		}, projectNotNamed("TEAM_TOKEN"), errProjectNotNamed},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := c.grant(t)
			var ended *EndedGrantError
			for what, presented := range map[string]string{"an unknown placeholder": placeholder.Prefix + "neverMintedByThisBrokerAtAll00", "no placeholder": ""} {
				if conn, err := g.m.AirlockConnection(t.Context(), presented); !errors.Is(err, ErrGrantNotLive) || errors.As(err, &ended) || conn.GrantID != "" {
					t.Fatalf("AirlockConnection(%s) = %+v, %v; want the bare ErrGrantNotLive, which names no grant", what, conn, err)
				}
			}
			if conn, err := g.m.AirlockConnection(t.Context(), g.placeholders[0]); err != nil || conn.GrantID != g.grantID {
				t.Fatalf("AirlockConnection before the grant %s = %+v, %v; want grant %s", c.name, conn, err, g.grantID)
			}
			c.end(t, g)
			for i, presented := range g.placeholders {
				words, is := c.words, c.is
				if i > 0 {
					words, is = ErrGrantNotLive, ErrGrantNotLive
				}
				conn, err := g.m.AirlockConnection(t.Context(), presented)
				if !errors.As(err, &ended) || ended.GrantID != g.grantID {
					t.Fatalf("AirlockConnection(placeholder %d of a grant that %s) = %+v, %v; want an EndedGrantError naming grant %s", i, c.name, conn, err, g.grantID)
				}
				if !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, is) || err.Error() != words.Error() || conn.GrantID != "" {
					t.Fatalf("AirlockConnection(placeholder %d of a grant that %s) = %+v, %q; want ErrGrantNotLive in the words %q and no connection", i, c.name, conn, err, words)
				}
			}
			if conn, err := g.m.AirlockConnection(t.Context(), g.placeholders[0]); !errors.As(err, &ended) || ended.GrantID != g.grantID || err.Error() != ErrGrantNotLive.Error() || conn.GrantID != "" {
				t.Fatalf("AirlockConnection again after the grant %s = %+v, %v; want an EndedGrantError naming grant %s in ErrGrantNotLive's own words", c.name, conn, err, g.grantID)
			}
		})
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
// If this test fails because it is brittle, delete it.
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
	asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "asked again once withheld", "AUTO_TOKEN"), "")
	if err != nil {
		t.Fatalf("Create(AUTO_TOKEN) once withheld: %v", err)
	}
	carries(t, m, approveAndRelease(t, m, enr, asked), "AUTO_TOKEN")
}

// TestAirlockConnectionCarriesAProfileOfAWithheldSourceAPersonApproved: the same for a proxied
// profile whose source is withheld, which the withhold sends to the source's owner
// (policy.Set.Withholds): the owner's approval of the profile after the withhold is carried.
// If this test fails because it is brittle, delete it.
func TestAirlockConnectionCarriesAProfileOfAWithheldSourceAPersonApproved(t *testing.T) {
	t.Parallel()
	m, enr, key := proxiedProfileFixture(t)
	withholdAsItsOperator(t, m, enr, key, "AUTO_TOKEN")
	asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "the profile, once its source is withheld", "AUTO_TOKEN_PROXY"), "")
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
	mixed, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "deploy", "AUTO_TOKEN_PROXY", "DEEL_API_KEY"), "")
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

// TestAReleaseIsCheckedWithoutReadingAValue: the check the proxy makes of a call that is open when a
// policy activates refuses what a release would, and ends the grant as one does, but reads no value,
// so a provider that does not answer holds it up nowhere.
//
// Control: have AirlockCheck call airlockValues, and each check reads the value once.
func TestAReleaseIsCheckedWithoutReadingAValue(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	check := func() error {
		t.Helper()
		before := fixtureStore(m).Calls("read")
		_, err := m.AirlockCheck(t.Context(), grantID)
		if reads := fixtureStore(m).Calls("read") - before; reads != 0 {
			t.Errorf("the check read the store %d times; want none", reads)
		}
		return err
	}
	if err := check(); err != nil {
		t.Fatalf("AirlockCheck of a grant that releases = %v; want nil", err)
	}

	rollProfiles(t, m, rulesProfiles(t, bound(rule("AUTO_TOKEN", "slack"))))
	if err := check(); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("AirlockCheck after the entry changed = %v; want ErrGrantNotLive", err)
	}
	if by, audits := endedForGood(t, m, grantID); by != GrantEndedActor || audits != 1 {
		t.Fatalf("grant revoked_by = %q with %d grant.revoked rows by it; want %s and 1, as a release ends it", by, audits, GrantEndedActor)
	}
}

// TestAirlockCheckMakesAirlockValuesChecksAndReleasesNothing: the proxy's check of a grant with no
// value read answers the live policy version of a live grant and writes no grant.used row, where
// AirlockValues, the control, writes one: the check releases nothing. It makes AirlockValues'
// release checks, so it ends a grant whose profile moved to another kind as AirlockValues ends it,
// and refuses a grant revoked since its release.
func TestAirlockCheckMakesAirlockValuesChecksAndReleasesNothing(t *testing.T) {
	t.Parallel()
	used := func(t *testing.T, m *Machine, grantID string) int {
		t.Helper()
		var rows int
		if err := m.Store.Pool.QueryRow(t.Context(), `select count(*) from audit where kind='grant.used' and grant_id=$1`, grantID).Scan(&rows); err != nil {
			t.Fatalf("count the grant.used rows: %v", err)
		}
		return rows
	}
	released := func(t *testing.T) (*Machine, string, string) {
		t.Helper()
		m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
		_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
		if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
			t.Fatalf("Values: %v", err)
		}
		return m, enr, grantID
	}

	t.Run("a live grant, then its entry changed", func(t *testing.T) {
		t.Parallel()
		m, _, grantID := released(t)
		before := used(t, m, grantID)
		if version, err := m.AirlockCheck(t.Context(), grantID); err != nil || version != m.PolicyVersion() {
			t.Fatalf("AirlockCheck of a live grant = %q, %v; want the live policy version %q", version, err, m.PolicyVersion())
		}
		if got := used(t, m, grantID) - before; got != 0 {
			t.Fatalf("AirlockCheck wrote %d grant.used rows; want none, since it releases nothing", got)
		}
		if _, _, err := m.AirlockValues(t.Context(), grantID); err != nil {
			t.Fatalf("AirlockValues: %v", err)
		}
		if got := used(t, m, grantID) - before; got != 1 {
			t.Fatalf("AirlockValues, the control, wrote %d grant.used rows; want one, or this count sees none", got)
		}

		rollProfiles(t, m, rulesProfiles(t, bound(rule("AUTO_TOKEN", "slack"))))
		if version, err := m.AirlockCheck(t.Context(), grantID); !errors.Is(err, ErrGrantNotLive) || version != "" {
			t.Fatalf("AirlockCheck after the entry changed = %q, %v; want ErrGrantNotLive and no version", version, err)
		}
		if by, audits := endedForGood(t, m, grantID); by != GrantEndedActor || audits != 1 {
			t.Fatalf("grant revoked_by = %q with %d grant.revoked rows by it; want %s and 1, as AirlockValues ends it", by, audits, GrantEndedActor)
		}
	})
	t.Run("a revoked grant", func(t *testing.T) {
		t.Parallel()
		m, enr, grantID := released(t)
		if err := m.RevokeGrant(t.Context(), grantID, enr, nil); err != nil {
			t.Fatalf("RevokeGrant: %v", err)
		}
		if version, err := m.AirlockCheck(t.Context(), grantID); !errors.Is(err, ErrGrantNotLive) || version != "" {
			t.Fatalf("AirlockCheck of a revoked grant = %q, %v; want ErrGrantNotLive and no version", version, err)
		}
	})
}

// TestTheSweeperDeletesThePlaceholdersOfGrantsThatHaveEnded: the rows of a live grant stay; the
// rows of a revoked one stay for endedPlaceholdersKept, so the refusal of its placeholder still
// names the grant (EndedGrant), and go once the grant ended longer ago than that, so the table
// does not grow with every grant the broker ever made.
//
// The named revert: delete an ended grant's rows at once, as the sweep did before it kept them,
// and the sweep of the grant revoked just now deletes its row.
// If this test fails because it is brittle, delete it.
func TestTheSweeperDeletesThePlaceholdersOfGrantsThatHaveEnded(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
	if err != nil {
		t.Fatalf("Values: %v", err)
	}
	if deleted, err := m.deleteSpentPlaceholders(t.Context()); err != nil || deleted != 0 {
		t.Fatalf("the sweep deleted %d rows of a live grant, %v; want none", deleted, err)
	}
	if err := m.RevokeGrant(t.Context(), grantID, enr, nil); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	if deleted, err := m.deleteSpentPlaceholders(t.Context()); err != nil || deleted != 0 {
		t.Fatalf("the sweep deleted %d rows of a grant revoked just now, %v; want none, since it keeps them %v", deleted, err, endedPlaceholdersKept)
	}
	var ended *EndedGrant
	if _, err := m.AirlockConnection(t.Context(), release.Airlock.ProxyPassword); !errors.As(err, &ended) || ended.GrantID != grantID {
		t.Fatalf("AirlockConnection(the kept placeholder of the revoked grant) = %v; want the EndedGrant of %s", err, grantID)
	}
	endedLongAgo(t, m, grantID)
	if deleted, err := m.deleteSpentPlaceholders(t.Context()); err != nil || deleted != 1 {
		t.Fatalf("the sweep deleted %d rows of a grant revoked longer ago than %v, %v; want its one row", deleted, endedPlaceholdersKept, err)
	}
	if rows := placeholderRows(t, m, grantID); len(rows) != 0 {
		t.Fatalf("the revoked grant still holds %v", rows)
	}
	if _, err := m.AirlockConnection(t.Context(), release.Airlock.ProxyPassword); !errors.Is(err, ErrGrantNotLive) || errors.As(err, new(*EndedGrant)) {
		t.Fatalf("AirlockConnection(the swept placeholder) = %v; want ErrGrantNotLive naming no grant", err)
	}
}

// endedLongAgo moves grantID's revocation back past what the sweep keeps (endedPlaceholdersKept),
// as if the grant had been revoked that long and a minute more ago.
func endedLongAgo(t *testing.T, m *Machine, grantID string) {
	t.Helper()
	if _, err := m.Store.Pool.Exec(t.Context(), `update grants set revoked_at = now() - make_interval(secs => $2) where id = $1`,
		grantID, (endedPlaceholdersKept + time.Minute).Seconds()); err != nil {
		t.Fatalf("move grant %s's revocation back: %v", grantID, err)
	}
}

// TestAirlockConnectionNamesTheEndOfAGrantThatIsNotLive: a placeholder whose grant the broker still
// holds a row of, but which is not live, is refused with an *EndedGrant, which is ErrGrantNotLive
// to errors.Is and in its words, so the proxy answers it as every ended grant, and which names the
// grant, its enrollment's session and runtime, the first end that came to it with when, and who
// revoked it. An enrollment's end that revokes its grants at the same moment is named as the
// enrollment's. A placeholder no row holds is ErrGrantNotLive and names nothing, the control.
//
// The named revert: answer ErrGrantNotLive alone for a row that is not live, as AirlockConnection
// did before, and every row but the control fails.
// If this test fails because it is brittle, delete it.
func TestAirlockConnectionNamesTheEndOfAGrantThatIsNotLive(t *testing.T) {
	t.Parallel()
	at := func(t *testing.T, m *Machine, query string, args ...any) time.Time {
		t.Helper()
		var when time.Time
		if err := m.Store.Pool.QueryRow(t.Context(), query, args...).Scan(&when); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return when
	}
	for _, row := range []struct {
		name string
		// end ends grant grantID of enrollment enr and answers when the end the row names came.
		end func(t *testing.T, m *Machine, enr, grantID string) time.Time
		why string
		// revokedBy is who the grant's row says revoked it, from the enrollment's id.
		revokedBy func(enr string) string
	}{
		{
			name: "a grant its session revoked", why: GrantRevoked,
			end: func(t *testing.T, m *Machine, enr, grantID string) time.Time {
				if err := m.RevokeGrant(t.Context(), grantID, enr, nil); err != nil {
					t.Fatalf("RevokeGrant: %v", err)
				}
				return at(t, m, `select revoked_at from grants where id = $1`, grantID)
			},
			revokedBy: func(enr string) string { return "session:" + enr },
		},
		{
			name: "a grant whose lifetime ran out", why: GrantExpired,
			end: func(t *testing.T, m *Machine, _, grantID string) time.Time {
				return at(t, m, `update grants set expires_at = now() - interval '1 minute' where id = $1 returning expires_at`, grantID)
			},
		},
		{
			name: "a grant whose enrollment's lease lapsed", why: GrantLeaseLapsed,
			end: func(t *testing.T, m *Machine, enr, _ string) time.Time {
				return at(t, m, `update enrollments set lease_expires_at = now() - interval '1 minute' where id = $1 returning lease_expires_at`, enr)
			},
		},
		{
			name: "a grant whose enrollment ended, which revoked it at the same moment", why: GrantEnrollmentEnded,
			end: func(t *testing.T, m *Machine, enr, grantID string) time.Time {
				return at(t, m, `with ended as (update enrollments set revoked_at = now() where id = $2 returning revoked_at)
					update grants set revoked_at = (select revoked_at from ended), revoked_by = 'broker' where id = $1 returning revoked_at`, grantID, enr)
			},
			revokedBy: func(string) string { return "broker" },
		},
		{
			name: "a grant whose enrollment the end of its pod took, which cut its lease first", why: GrantEnrollmentEnded,
			end: func(t *testing.T, m *Machine, enr, _ string) time.Time {
				return at(t, m, `update enrollments set lease_expires_at = $2, revoked_at = now() where id = $1 returning revoked_at`, enr, enroll.LeaseCut)
			},
		},
		{
			name: "a grant a person revoked an hour before its enrollment ended", why: GrantRevoked,
			end: func(t *testing.T, m *Machine, enr, grantID string) time.Time {
				revoked := at(t, m, `update grants set revoked_at = now() - interval '1 hour', revoked_by = 'a-person@example.com' where id = $1 returning revoked_at`, grantID)
				at(t, m, `update enrollments set revoked_at = now() where id = $1 returning revoked_at`, enr)
				return revoked
			},
			revokedBy: func(string) string { return "a-person@example.com" },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, enr, grantID, release := twoNameGrant(t, "reach the service")
			session := "session-" + grantID
			nameSession(t, m, enr, session)
			var runtimeID string
			if err := m.Store.Pool.QueryRow(t.Context(), `select runtime_id from enrollments where id = $1`, enr).Scan(&runtimeID); err != nil {
				t.Fatalf("read the enrollment's runtime: %v", err)
			}
			endedAt := row.end(t, m, enr, grantID)
			conn, err := m.AirlockConnection(t.Context(), release.Airlock.ProxyPassword)
			var ended *EndedGrant
			if !errors.Is(err, ErrGrantNotLive) || err.Error() != ErrGrantNotLive.Error() || !errors.As(err, &ended) || conn.GrantID != "" {
				t.Fatalf("AirlockConnection = %+v, %v; want an *EndedGrant in ErrGrantNotLive's words, and no grant", conn, err)
			}
			want := EndedGrant{GrantID: grantID, SessionID: session, RuntimeID: runtimeID, Why: row.why, At: endedAt}
			if row.revokedBy != nil {
				want.RevokedBy = row.revokedBy(enr)
			}
			if got := *ended; got.GrantID != want.GrantID || got.SessionID != want.SessionID || got.RuntimeID != want.RuntimeID ||
				got.Why != want.Why || !got.At.Equal(want.At) || got.RevokedBy != want.RevokedBy {
				t.Fatalf("the refusal names %+v, want %+v", got, want)
			}
		})
	}
	t.Run("a placeholder no row holds", func(t *testing.T) {
		t.Parallel()
		m, _, _, _ := twoNameGrant(t, "reach the service")
		_, err := m.AirlockConnection(t.Context(), placeholder.Prefix+"neverMintedByThisBrokerAtAll00")
		if !errors.Is(err, ErrGrantNotLive) || errors.As(err, new(*EndedGrant)) {
			t.Fatalf("AirlockConnection(a placeholder no row holds) = %v; want ErrGrantNotLive naming no grant", err)
		}
	})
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

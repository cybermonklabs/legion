// packages/envoy/internal/cipher/requests/judge_tag_end_test.go
// What a later change of a key's judge tag does to a grant the model judge already made of it.
package requests

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestAJudgeTagLoweredBelowAJudgedGrantOrTakenOffEndsItForGood: the broker's docs say that
// `agent-secrets secret retag --judge none` "ends each live grant the judge made of the secret at
// its next release", and a change of the seconds ends the grants it no longer admits. A max-grant
// tag lowered below a live grant does exactly that (TestAMaxGrantLoweredBelowAGrantAndRaisedBackLeavesItEnded):
// the release that finds the tag no longer admits the grant ends it in the store, so putting the
// tag back does not bring the grant back. A judge tag taken off the key, or lowered below the
// grant's lifetime, is held to the same rule here. The control row lowers the tag to exactly the
// grant's lifetime, which still admits it: that grant keeps releasing, before and after.
//
// A key the policy stops serving for a reason that is not its judge tag pauses the grant instead,
// as it pauses a person's (noLongerServed): the paused row writes a judge tag of 1800, which the
// load refuses (judge-out-of-range), so the key is served nowhere. The release is refused as a key
// no longer served, with no broken-chain line and no end, and once the key is served again with a
// tag that admits the grant, the same grant releases.
// If this test fails because it is brittle, delete it.
func TestAJudgeTagLoweredBelowAJudgedGrantOrTakenOffEndsItForGood(t *testing.T) {
	t.Parallel()
	deel := func(judge int) memory.Secret {
		s := policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1")
		if judge == 0 {
			return s
		}
		return policytest.Judged(s, judge, "")
	}
	for name, c := range map[string]struct {
		judge  int
		ends   bool
		pauses bool
	}{
		"control: the tag lowered to exactly the grant's lifetime": {judge: 600},
		"the tag lowered below the grant's lifetime":               {judge: 599, ends: true},
		"the tag taken off the key":                                {judge: 0, ends: true},
		"a judge tag the load refuses, so the key is not served":   {judge: 1800, pauses: true},
	} {
		t.Run(name, func(t *testing.T) {
			m, session, key := newJudgeFixture(t)
			judged := judgedGrant(t, m, session, key, 600, "DEEL_API_KEY")
			if release, err := m.Values(t.Context(), judged, session, ReleaseCall{}); err != nil || releasedValue(release, "DEEL_API_KEY") == "" {
				t.Fatalf("Values before the retag = %+v, %v; want DEEL_API_KEY released", release, err)
			}
			capture := captureRecords(m)
			retag(t, m, deel(c.judge))
			release, err := m.Values(t.Context(), judged, session, ReleaseCall{})
			if c.pauses {
				if _, served := m.Policy.Get().Secrets["DEEL_API_KEY"]; served {
					t.Fatalf("a judge tag of %d left DEEL_API_KEY served; this row needs a key the load refuses", c.judge)
				}
				if !errors.Is(err, ErrGrantNotLive) || !strings.Contains(err.Error(), "DEEL_API_KEY is no longer an agent secret") {
					t.Fatalf("Values while DEEL_API_KEY is not served = %+v, %v; want the grant paused as a key no longer served", release, err)
				}
				if lines := loggedLines(t, capture, GrantChainInvalidMessage); len(lines) != 0 {
					t.Fatalf("a key that is not served wrote %d %q lines: %v; want none, since its chain is not what failed", len(lines), GrantChainInvalidMessage, lines)
				}
				if by, audits := endedForGood(t, m, judged); by != "" || audits != 0 {
					t.Fatalf("grant revoked_by = %q with %d grant.revoked rows; want neither: a key the policy stops serving pauses its grants", by, audits)
				}
				retag(t, m, deel(900))
				if release, err := m.Values(t.Context(), judged, session, ReleaseCall{}); err != nil || releasedValue(release, "DEEL_API_KEY") == "" {
					t.Fatalf("Values once DEEL_API_KEY is served again under judge 900 = %+v, %v; want the paused grant released", release, err)
				}
				return
			}
			if !c.ends {
				if err != nil || releasedValue(release, "DEEL_API_KEY") == "" {
					t.Fatalf("Values under judge %d = %+v, %v; want DEEL_API_KEY released: the tag still admits the grant", c.judge, release, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Values under judge %d = %+v; want the grant refused", c.judge, release)
			}
			retag(t, m, deel(900))
			if release, err := m.Values(t.Context(), judged, session, ReleaseCall{}); err == nil || releasedValue(release, "DEEL_API_KEY") != "" {
				t.Fatalf("Values once the tag is back at 900 = %+v, %v; want the grant to stay ended, as the docs say the change ended it", release, err)
			}
			if by, audits := endedForGood(t, m, judged); by != GrantEndedActor || audits != 1 {
				t.Fatalf("grant revoked_by = %q with %d grant.revoked rows by it; want %s and 1: the change of the judge tag ends the grant in the store", by, audits, GrantEndedActor)
			}
		})
	}
}

// TestAValueRefusedBetweenTheCaptureAndTheChainCheckPausesAJudgedGrant: the judge granted
// LOGIN_KEY, a google-login type secret whose judge tag gives the judge 900 seconds, for 600. A
// release captures its set, which serves LOGIN_KEY, and while its chain check reads the grant's
// record (armedFetch) a mint elsewhere on the pod refuses LOGIN_KEY's stored value
// (Current.RefuseValue), which publishes a set of the same revision that serves LOGIN_KEY no
// longer. The chain is held to the judge tags of the set the release captured, as every other
// check of the release is, so the refusal ends nothing: the release goes on under that set, and its
// own mint is refused as the other was (ErrMintFailed). The next release captures the set that
// withholds LOGIN_KEY and is refused as a key no longer served. Neither writes a broken-chain line
// or a grant.revoked row, and the grant stays live: a value the policy cannot read pauses a judged
// grant, as it pauses a person's.
// If this test fails because it is brittle, delete it.
func TestAValueRefusedBetweenTheCaptureAndTheChainCheckPausesAJudgedGrant(t *testing.T) {
	t.Parallel()
	m, session, key := newJudgeFixture(t)
	retag(t, m, policytest.Judged(requestTypeSecret("LOGIN_KEY", policy.TypeGoogleLogin, policy.TierHuman, ""), 900, ""))
	m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
		return secrets.Minted{}, fmt.Errorf("%w: the fixture's minter refuses it", secrets.ErrMintStoredValue)
	}}}
	judged := judgedGrant(t, m, session, key, 600, "LOGIN_KEY")
	capture := captureRecords(m)
	arm := armedFetch(m, func(ctx context.Context) {
		m.Policy.RefuseValue(ctx, "LOGIN_KEY", m.Policy.Get().ValueVersion("LOGIN_KEY"), policy.TypeGoogleLogin, errors.New("the stored value does not parse"))
	})
	arm()
	release, err := m.Values(t.Context(), judged, session, ReleaseCall{})
	if _, served := m.Policy.Get().Secrets["LOGIN_KEY"]; served {
		t.Fatal("the refusal during the chain check left LOGIN_KEY served; this test needs it withheld")
	}
	if by, audits := endedForGood(t, m, judged); by != "" || audits != 0 {
		t.Fatalf("grant revoked by %q with %d grant.revoked rows after the release whose chain check met the refusal; want neither: a value the policy cannot read pauses the grant", by, audits)
	}
	if !errors.Is(err, ErrMintFailed) || release.Values != nil {
		t.Fatalf("the release whose chain check met the refusal = %+v, %v; want its own mint refused (ErrMintFailed) under the set it captured", release, err)
	}
	release, err = m.Values(t.Context(), judged, session, ReleaseCall{})
	if !errors.Is(err, ErrGrantNotLive) || !strings.Contains(err.Error(), "LOGIN_KEY is no longer an agent secret") || release.Values != nil {
		t.Fatalf("the release under the set that withholds LOGIN_KEY = %+v, %v; want the grant paused as a key no longer served", release, err)
	}
	if lines := loggedLines(t, capture, GrantChainInvalidMessage); len(lines) != 0 {
		t.Fatalf("the refused value wrote %d %q lines: %v; want none, since no chain failed", len(lines), GrantChainInvalidMessage, lines)
	}
	if by, audits := endedForGood(t, m, judged); by != "" || audits != 0 {
		t.Fatalf("grant revoked by %q with %d grant.revoked rows; want neither", by, audits)
	}
	requireGrantLive(t, m, judged)
}

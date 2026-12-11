package requests

import (
	"crypto/ecdsa"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// requestersGroup is who may ask for LISTED_KEY (listedKey): a group that lists the fixture's
// operator, the person the requesting session acts for.
const (
	requestersGroup = "requesters@example.com"
	requestersForm  = record.GroupPrefix + requestersGroup
)

// teamKey is TEAM_KEY as the table serves it: approversGroup's key at judge tier, with a cap of
// seconds, stored by its own name behind kind (its proxy tag), so a change of kind changes its
// profile and a change of its cap does not.
func teamKey(kind string, seconds int) memory.Secret {
	return policytest.Proxied(policytest.Judged(policytest.Secret("TEAM_KEY", approversForm, policy.TierJudge, "team-v1"), seconds, "ordinary"), kind)
}

// listedKey is LISTED_KEY: the fixture operator's key at judge tier, which only requestersGroup's
// members may ask for.
func listedKey() memory.Secret {
	return policytest.Judged(policytest.ListedSecret("LISTED_KEY", fixtureOperator, policy.TierJudge, requestersForm, "listed-v1"), 900, "ordinary")
}

// newKeyRefusalFixture is newScopedFixture also serving teamKey("example", 900) and listedKey,
// under a policy that declares the kinds of policytest.Kinds and reads directory, a group reader
// listing groupMember in approversGroup and the fixture's operator in requestersGroup. The
// machine's decisions and its chain check read the same directory.
func newKeyRefusalFixture(t *testing.T) (*Machine, string, *ecdsa.PrivateKey, *groupstest.Directory) {
	t.Helper()
	m, enr, key := newScopedFixture(t)
	directory := groupstest.New()
	directory.Set(approversGroup, groupMember)
	directory.Set(requestersGroup, fixtureOperator)
	fixtureStore(m).Put(teamKey("example", 900))
	fixtureStore(m).Put(listedKey())
	loader := policytest.Loader(fixtureStore(m), fixtureService)
	loader.Groups = directory
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, policytest.KindsFile()), fixtureService)
	m.Policy = policytest.Bound(t, loader, m.Store, m.clock())
	m.Groups = directory
	m.Chain = NewChainVerifier(m.Store, m.Audience, m.Skew, m.Policy)
	m.Chain.Groups = directory
	return m, enr, key, directory
}

// approvesOnThePage hands name of r over to the people who decide it, and approver, one of them,
// approves it on the broker's page: the key's owner, or a member of the group that owns it.
func approvesOnThePage(t *testing.T, m *Machine, r Request, name, approver string) {
	t.Helper()
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{name}, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	session, err := m.signInToThePage(t.Context(), approver)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, personScopes(t, m, r, name), true, session); err != nil || d.Key.Result != "granted" {
		t.Fatalf("%s's approval of %s = %+v, %v; want the key granted", approver, name, d, err)
	}
}

// keyRefusalCase is one cause that takes a key's authority away, or that keeps the broker from
// reading it, run through the final grant of a per-key request, a release of its grant and a reuse
// of that grant.
type keyRefusalCase struct {
	name string
	// subject is the key the cause falls on, asked for beside SECOND_JUDGED_KEY, which the judge
	// decides last; decide decides subject first, and is nil for a key the policy gives without
	// asking.
	subject string
	decide  func(t *testing.T, m *Machine, r Request, name string)
	// cause takes effect once subject is decided: before the final grant, or once the grant has
	// released; restore undoes it.
	cause, restore func(t *testing.T, m *Machine, directory *groupstest.Directory)
	// finalDetail is the exact detail the final grant denies the request with, and endErr the exact
	// refusal a release answers and a release or a reuse ends the grant for (its grant.revoked
	// reason). Both are empty for a cause that pauses, whose refusal is pausedBy, holding pausedIn.
	finalDetail, endErr string
	pausedBy            error
	pausedIn            string
}

func (c keyRefusalCase) ends() bool { return c.finalDetail != "" }

// asked is the per-key request of c's subject and SECOND_JUDGED_KEY, its subject decided.
func (c keyRefusalCase) asked(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) Request {
	t.Helper()
	r := scopedPending(t, m, enr, key, c.subject, secondJudgeKey)
	if c.decide != nil {
		c.decide(t, m, r, c.subject)
	}
	return r
}

// atTheFinalGrant: the cause, then the judge's grant of SECOND_JUDGED_KEY, whose transaction is the
// request's final grant.
func (c keyRefusalCase) atTheFinalGrant(t *testing.T) {
	m, enr, key, directory := newKeyRefusalFixture(t)
	r := c.asked(t, m, enr, key)
	c.cause(t, m, directory)
	d, err := m.ApplyJudgeKeyResult(t.Context(), keyClaim(t, m, r, secondJudgeKey), JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: "the guidance admits this work"})
	if err != nil || d.Key.Result != "granted" || d.GrantID != "" {
		t.Fatalf("the last key's grant after %s = %+v, %v; want the key granted and no grant", c.name, d, err)
	}
	if c.ends() {
		if d.State != "denied" || d.FinalizeError != nil || d.Detail != c.finalDetail {
			t.Fatalf("the final grant after %s = %+v; want the request denied with %q", c.name, d, c.finalDetail)
		}
		c.restore(t, m, directory)
		if again, err := m.FinalizeKeyRequest(t.Context(), *r.RecordID); !errors.Is(err, ErrTerminal) || again.GrantID != "" {
			t.Fatalf("the final grant once %s is undone = %+v, %v; want ErrTerminal and no grant", c.name, again, err)
		}
		if s := keyState(t, m, r); s.State != "denied" || s.DecidedBy != PolicyDeniedActor || s.Detail != c.finalDetail {
			t.Fatalf("the request once %s is undone = %s by %q (%q); want denied by %s with %q", c.name, s.State, s.DecidedBy, s.Detail, PolicyDeniedActor, c.finalDetail)
		}
		if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 1 || audits != 1 {
			t.Fatalf("terminal rows = %d grants, %d events, %d audits; want one denial and no grant", g, events, audits)
		}
		return
	}
	if d.State != "pending" || !errors.Is(d.FinalizeError, c.pausedBy) || !strings.Contains(d.FinalizeError.Error(), c.pausedIn) {
		t.Fatalf("the final grant after %s = %+v; want the request pending on %v naming %q", c.name, d, c.pausedBy, c.pausedIn)
	}
	if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 0 || audits != 0 {
		t.Fatalf("terminal rows = %d grants, %d events, %d audits; want none while the request waits", g, events, audits)
	}
	c.restore(t, m, directory)
	if again, err := m.FinalizeKeyRequest(t.Context(), *r.RecordID); err != nil || again.State != "granted" || again.GrantID == "" {
		t.Fatalf("the final grant once %s is undone = %+v, %v; want the request granted", c.name, again, err)
	}
}

// atARelease: the judge's grant of SECOND_JUDGED_KEY grants the request; its grant releases once;
// then the cause, and the grant's next release, or, with reuse, a request for the same keys that
// would reuse the grant.
func (c keyRefusalCase) atARelease(t *testing.T, reuse bool) {
	m, enr, key, directory := newKeyRefusalFixture(t)
	r := c.asked(t, m, enr, key)
	grant := keyResult(t, m, keyClaim(t, m, r, secondJudgeKey), "grant").GrantID
	if grant == "" {
		t.Fatalf("the last key's grant before %s made no grant", c.name)
	}
	names := []string{c.subject, secondJudgeKey}
	slices.Sort(names)
	releasesEach(t, m, enr, grant, names)
	c.cause(t, m, directory)
	if reuse {
		if _, ok := reuseOf(t, m, enr, names); ok {
			t.Fatalf("reuse after %s reused the grant; want it not reused", c.name)
		}
	} else {
		release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
		if c.ends() {
			if !errors.Is(err, ErrGrantNotLive) || err.Error() != c.endErr || release.Values != nil || release.Airlock != nil {
				t.Fatalf("Values after %s = %+v, %v; want ErrGrantNotLive with exact text %q", c.name, release, err, c.endErr)
			}
		} else if !errors.Is(err, c.pausedBy) || !strings.Contains(err.Error(), c.pausedIn) || release.Values != nil || release.Airlock != nil {
			t.Fatalf("Values after %s = %+v, %v; want the grant refused on %v naming %q", c.name, release, err, c.pausedBy, c.pausedIn)
		}
	}
	wantBy, wantAudits := "", 0
	if c.ends() {
		wantBy, wantAudits = GrantEndedActor, 1
	}
	if by, audits := endedForGood(t, m, grant); by != wantBy || audits != wantAudits {
		t.Fatalf("after %s the grant is revoked by %q with %d grant.revoked rows; want %q and %d", c.name, by, audits, wantBy, wantAudits)
	}
	if c.ends() {
		if audited := endedReason(t, m, grant); audited != c.endErr {
			t.Fatalf("grant.revoked reason after %s = %q; want %q", c.name, audited, c.endErr)
		}
	}
	c.restore(t, m, directory)
	if !c.ends() {
		if !reuse {
			releasesEach(t, m, enr, grant, names)
			return
		}
		if reused, ok := reuseOf(t, m, enr, names); !ok || reused.ID != r.ID {
			t.Fatalf("reuse once %s is undone = %+v, %v; want the request %s reused", c.name, reused, ok, r.ID)
		}
		return
	}
	if reuse {
		if _, ok := reuseOf(t, m, enr, names); ok {
			t.Fatalf("reuse once %s is undone reused the ended grant", c.name)
		}
	}
	release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
	if !errors.Is(err, ErrGrantNotLive) || slices.ContainsFunc(names, func(n string) bool { return releasedValue(release, n) != "" }) {
		t.Fatalf("Values once %s is undone = %+v, %v; want the grant to stay ended", c.name, release, err)
	}
	if by, audits := endedForGood(t, m, grant); by != GrantEndedActor || audits != 1 {
		t.Fatalf("once %s is undone the grant is revoked by %q with %d grant.revoked rows; want %s and 1", c.name, by, audits, GrantEndedActor)
	}
}

// releasesEach fails t unless a release of grant to enr hands the session each of names.
func releasesEach(t *testing.T, m *Machine, enr, grant string, names []string) {
	t.Helper()
	release, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
	if err != nil {
		t.Fatalf("Values = %+v, %v; want %v released", release, err, names)
	}
	for _, n := range names {
		if releasedValue(release, n) == "" {
			t.Fatalf("Values left %s empty: %+v", n, release)
		}
	}
}

// reuseOf is a request of enr's for names, sorted, for 600 seconds, as Create's reuse of a live
// grant answers it: the request whose grant it reuses, and whether it reused one.
func reuseOf(t *testing.T, m *Machine, enr string, names []string) (Request, bool) {
	t.Helper()
	e, err := m.enrollment(t.Context(), enr)
	if err != nil {
		t.Fatal(err)
	}
	r, ok, err := m.reuseLiveGrant(t.Context(), e, names, new(600), true, m.Policy.Get(), record.Target{}, projectFacts{}, nil)
	if err != nil {
		t.Fatalf("reuse of %v = %v", names, err)
	}
	return r, ok
}

// endedReason is the reason grant's grant.revoked audit row naming GrantEndedActor records: the
// text of the refusal the broker ended it for.
func endedReason(t *testing.T, m *Machine, grant string) string {
	t.Helper()
	var reason string
	if err := m.Store.Pool.QueryRow(t.Context(), `select detail->>'reason' from audit where kind='grant.revoked' and grant_id=$1 and actor=$2`, grant, GrantEndedActor).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	return reason
}

// TestAKeyRefusalThatEndsWinsAtTheFinalGrantReleaseAndReuse: one table of causes, each run through
// the three paths that check a key's decision again under the policy as it stands: the final
// grant of a per-key request (final-grant: the judge decides SECOND_JUDGED_KEY last, after the
// cause), a release of the grant it made (release) and a request that would reuse that grant
// (reuse), the grant released once before the cause. Each path picks a key's refusal by one rule
// (chooseKeyRefusal): a refusal that ends the key's decision wins over one a later read can lift,
// on the same key as on another. A cause that ends denies the request with its exact detail, or
// ends the grant for good with its exact reason (GrantEndedActor, one grant.revoked row), and
// undoing it grants and releases nothing: a judge-decided key the policy load refuses for its
// tags (an admin tag at judge tier, or a proxy tag naming no kind, whose refusal carries a
// detail); a group approver's stale read together with the same key's changed profile; and the
// same stale read together with the key's max-grant lowered below the request's lifetime. A cause
// that pauses leaves the request pending, or the grant refused and live, and once undone the
// final grant grants, the release releases and the reuse reuses: a key waiting for its value, a
// requesters group the broker has not read in two hours, a key the store no longer lists, and the
// tag refusal on a key a person decided or on an automatic key.
func TestAKeyRefusalThatEndsWinsAtTheFinalGrantReleaseAndReuse(t *testing.T) {
	t.Parallel()
	judgeGrants := func(t *testing.T, m *Machine, r Request, name string) {
		t.Helper()
		keyResult(t, m, keyClaim(t, m, r, name), "grant")
	}
	ownerGrants := func(t *testing.T, m *Machine, r Request, name string) {
		t.Helper()
		approvesOnThePage(t, m, r, name, fixtureOperator)
	}
	memberApproves := func(t *testing.T, m *Machine, r Request, name string) {
		t.Helper()
		approvesOnThePage(t, m, r, name, groupMember)
	}
	retagTo := func(secret func() memory.Secret) func(*testing.T, *Machine, *groupstest.Directory) {
		return func(t *testing.T, m *Machine, _ *groupstest.Directory) { retag(t, m, secret()) }
	}
	// staleWith marks approversGroup stale and retags TEAM_KEY as teamKey(kind, seconds); freshWith
	// retags it so and reads the group fresh again.
	staleWith := func(kind string, seconds int) func(*testing.T, *Machine, *groupstest.Directory) {
		return func(t *testing.T, m *Machine, directory *groupstest.Directory) {
			directory.MarkStale(approversGroup)
			retag(t, m, teamKey(kind, seconds))
		}
	}
	freshWith := func(kind string, seconds int) func(*testing.T, *Machine, *groupstest.Directory) {
		return func(t *testing.T, m *Machine, directory *groupstest.Directory) {
			retag(t, m, teamKey(kind, seconds))
			directory.Set(approversGroup, groupMember)
		}
	}
	cases := []keyRefusalCase{
		{
			name:        "judged-key-the-load-refuses-for-an-admin-tag",
			subject:     "DEEL_API_KEY",
			decide:      judgeGrants,
			cause:       retagTo(judgeAdminDeel),
			restore:     retagTo(judgedDeel),
			finalDetail: "the decision on DEEL_API_KEY no longer stands: the policy load refuses DEEL_API_KEY's tags (admin-tier)",
			endErr:      "grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (admin-tier)",
		},
		{
			name:        "judged-key-the-load-refuses-for-an-unknown-proxy-kind",
			subject:     "DEEL_API_KEY",
			decide:      judgeGrants,
			cause:       retagTo(unknownProxyDeel),
			restore:     retagTo(judgedDeel),
			finalDetail: `the decision on DEEL_API_KEY no longer stands: the policy load refuses DEEL_API_KEY's tags (proxy-kind-unknown: the proxy tag names "other", which is no kind of the profiles file)`,
			endErr:      `grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (proxy-kind-unknown: the proxy tag names "other", which is no kind of the profiles file)`,
		},
		{
			name:        "stale-group-and-changed-profile",
			subject:     "TEAM_KEY",
			decide:      memberApproves,
			cause:       staleWith("slack", 900),
			restore:     freshWith("example", 900),
			finalDetail: "the decision on TEAM_KEY no longer stands: TEAM_KEY's profile changed since this grant was decided: its entry in the profiles file, or its own proxy tag",
			endErr:      "grant is expired, revoked, or its session ended: TEAM_KEY's profile changed since this grant was decided: its entry in the profiles file, or its own proxy tag",
		},
		{
			name:        "stale-group-and-a-cap-below-the-lifetime",
			subject:     "TEAM_KEY",
			decide:      memberApproves,
			cause:       staleWith("example", 300),
			restore:     freshWith("example", 900),
			finalDetail: "the decision on TEAM_KEY no longer stands: TEAM_KEY now allows grants of at most 5m, shorter than this request asks",
			endErr:      "grant is expired, revoked, or its session ended: a requested secret requires a shorter grant lifetime: TEAM_KEY now allows grants of at most 5m",
		},
		{
			name:     "value-pending",
			subject:  "DEEL_API_KEY",
			decide:   judgeGrants,
			cause:    retagTo(waitingDeel),
			restore:  retagTo(judgedDeel),
			pausedBy: ErrGrantNotLive,
			pausedIn: "DEEL_API_KEY is no longer an agent secret",
		},
		{
			name:     "requesters-group-unread",
			subject:  "LISTED_KEY",
			decide:   judgeGrants,
			cause:    func(_ *testing.T, _ *Machine, d *groupstest.Directory) { d.MarkStale(requestersGroup) },
			restore:  func(_ *testing.T, _ *Machine, d *groupstest.Directory) { d.Set(requestersGroup, fixtureOperator) },
			pausedBy: ErrRequestersGroupUnread,
			pausedIn: "LISTED_KEY",
		},
		{
			name:    "name-the-listing-does-not-hold",
			subject: "DEEL_API_KEY",
			decide:  judgeGrants,
			cause: func(t *testing.T, m *Machine, _ *groupstest.Directory) {
				fixtureStore(m).Delete(policytest.ID("DEEL_API_KEY"))
				retag(t, m)
			},
			restore:  retagTo(judgedDeel),
			pausedBy: ErrGrantNotLive,
			pausedIn: "DEEL_API_KEY is no longer an agent secret",
		},
		{
			name:     "person-decided-key-the-load-refuses-for-a-tag",
			subject:  "DEEL_API_KEY",
			decide:   ownerGrants,
			cause:    retagTo(judgeAdminDeel),
			restore:  retagTo(judgedDeel),
			pausedBy: ErrGrantNotLive,
			pausedIn: "DEEL_API_KEY is no longer an agent secret",
		},
		{
			name:     "automatic-key-the-load-refuses-for-a-tag",
			subject:  "AUTO_TOKEN",
			cause:    retagTo(adminAutoToken),
			restore:  retagTo(legacyAutoToken),
			pausedBy: ErrGrantNotLive,
			pausedIn: "AUTO_TOKEN is no longer an agent secret",
		},
	}
	for _, path := range []struct {
		name string
		run  func(keyRefusalCase, *testing.T)
	}{
		{"final-grant", keyRefusalCase.atTheFinalGrant},
		{"release", func(c keyRefusalCase, t *testing.T) { c.atARelease(t, false) }},
		{"reuse", func(c keyRefusalCase, t *testing.T) { c.atARelease(t, true) }},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					path.run(c, t)
				})
			}
		})
	}
}

// TestAWholeRequestGrantWhoseGroupNoLongerListsItsDeciderIsRefusedFirstAndEndsNothing: a release
// or a reuse checks a whole-request grant's names again under the policy as it stands
// (grantedAuthorityError, whose answer decides whether the grant ends). TEAM_KEY's group approver,
// read fresh, no longer lists the decider the grant records: the answer is ErrGrantChainInvalid,
// naming that decider, and the grant does not end, though a later check of the same key would end
// it (its profile changed since the decision), an earlier name's refusal would pause it (a name
// the store no longer lists), or both. Control: a group that cannot say whether the decider is a
// member now pauses the key instead, so the same changed profile ends the grant.
func TestAWholeRequestGrantWhoseGroupNoLongerListsItsDeciderIsRefusedFirstAndEndsNothing(t *testing.T) {
	t.Parallel()
	// gone is a name of the grant the store no longer lists, which its owner approved.
	gone := requestedSecret{name: "GONE_KEY", decision: policy.Approval, actor: groupOwner, approver: groupOwner}
	for _, c := range []struct {
		name string
		// decider is who the grant records as having decided TEAM_KEY, which approversGroup
		// approves; stale is whether the group's last read is too old to say who is a member now;
		// changed is whether TEAM_KEY's profile changed since; earlier is whether the grant holds
		// GONE_KEY too, a name it checks ahead of TEAM_KEY.
		decider                 string
		stale, changed, earlier bool
	}{
		{name: "a-later-changed-profile", decider: groupOutsider, changed: true},
		{name: "an-earlier-name-that-pauses", decider: groupOutsider, earlier: true},
		{name: "an-earlier-name-that-pauses-and-a-later-changed-profile", decider: groupOutsider, changed: true, earlier: true},
		{name: "control-a-stale-group-and-a-later-changed-profile", decider: groupMember, stale: true, changed: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			directory := groupstest.New()
			directory.Set(approversGroup, groupMember)
			set := groupSecretsSet(t, directory)
			if c.stale {
				directory.MarkStale(approversGroup)
			}
			team := requestedSecret{name: "TEAM_KEY", decision: policy.Approval, profileDigest: set.Secrets["TEAM_KEY"].ProfileDigest, actor: c.decider, approver: approversForm}
			if c.changed {
				team.profileDigest = "the fingerprint of a profile TEAM_KEY no longer has"
			}
			granted := []requestedSecret{team}
			if c.earlier {
				granted = []requestedSecret{gone, team}
			}
			err, ends := grantedAuthorityError(set, sourceRule{}, granted, new(600), policy.Requester{Operator: groupAsker}, false, directory)
			if c.stale {
				if !ends || !errors.Is(err, ErrGrantNotLive) || errors.Is(err, ErrGrantChainInvalid) || !strings.Contains(err.Error(), "TEAM_KEY's profile changed") {
					t.Fatalf("grantedAuthorityError after %s = %v, ends %t; want TEAM_KEY's changed profile, ending the grant", c.name, err, ends)
				}
				return
			}
			if ends || !errors.Is(err, ErrGrantChainInvalid) || errors.Is(err, ErrGrantNotLive) || !strings.Contains(err.Error(), groupOutsider) {
				t.Fatalf("grantedAuthorityError after %s = %v, ends %t; want ErrGrantChainInvalid naming %s alone, ending nothing", c.name, err, ends, groupOutsider)
			}
		})
	}
}

// TestAFailedReadForAKeysDeciderHidesNoRefusalThatEndsItAtTheFinalGrant: before its transaction,
// the final grant reads Dispatch for each key's decider (keyedFacts). A read that failed is a cause
// a later read can lift, which pauses the request, but it hides none of the same key's other
// checks under the policy in force (scopedKeyAdmission). The judge grants DEEL_API_KEY on a request
// whose reason names a TEAM issue, and SECOND_JUDGED_KEY goes to its person. Then DEEL_API_KEY's
// judge tier is taken off, and Dispatch stops answering the questions that name no person: the
// final grant asks one, the judge's check of TEAM (judgeMayDecide), for DEEL_API_KEY. The person's
// approval of SECOND_JUDGED_KEY is the final grant, and it denies the request for DEEL_API_KEY's
// tier. Putting the tier back once Dispatch answers again grants nothing. Control: the same failed
// read with the tier left on pauses the request on that read, and once Dispatch answers, the next
// final grant grants it.
func TestAFailedReadForAKeysDeciderHidesNoRefusalThatEndsItAtTheFinalGrant(t *testing.T) {
	t.Parallel()
	const tierless = "the decision on DEEL_API_KEY no longer stands: DEEL_API_KEY is not judge tier now"
	for _, c := range []struct {
		name string
		// tierOff is whether DEEL_API_KEY's judge tier is taken off before the final grant.
		tierOff bool
	}{
		{name: "the-judge-tier-taken-off", tierOff: true},
		{name: "control-no-authority-change"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key := newScopedFixture(t)
			answerFrom(t, m, judgeRows(publicTeam))
			r, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, teamProject+"-7: rotate the deploy key", 600, "DEEL_API_KEY", secondJudgeKey), "")
			if err != nil || r.State != "pending" || r.RecordID == nil {
				t.Fatalf("Create = %+v, %v; want a pending request", r, err)
			}
			keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
			if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, []string{secondJudgeKey}, "no verdict", false); err != nil {
				t.Fatal(err)
			}
			if c.tierOff {
				retag(t, m, policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1"))
			}
			session, err := m.signInToThePage(t.Context(), otherPerson)
			if err != nil {
				t.Fatal(err)
			}
			scopes := personScopes(t, m, r, secondJudgeKey)
			answers := m.Projects
			m.Projects = failForPerson{inner: answers, person: ""}
			d, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, scopes, true, session)
			m.Projects = answers
			if c.tierOff {
				if err != nil || d.State != "denied" || d.FinalizeError != nil || d.GrantID != "" || d.Key.Result != "granted" || d.Detail != tierless {
					t.Fatalf("the last key's approval while the judge's read fails and DEEL_API_KEY's judge tier is off = %+v, %v; want the key granted and the request denied with %q", d, err, tierless)
				}
				retag(t, m, judgedDeel())
				if again, err := m.FinalizeKeyRequest(t.Context(), *r.RecordID); !errors.Is(err, ErrTerminal) || again.GrantID != "" {
					t.Fatalf("the final grant once the tier is back and Dispatch answers = %+v, %v; want ErrTerminal and no grant", again, err)
				}
				if s := keyState(t, m, r); s.State != "denied" || s.DecidedBy != PolicyDeniedActor || s.Detail != tierless {
					t.Fatalf("the request once the tier is back = %s by %q (%q); want denied by %s with %q", s.State, s.DecidedBy, s.Detail, PolicyDeniedActor, tierless)
				}
				if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 1 || audits != 1 {
					t.Fatalf("terminal rows = %d grants, %d events, %d audits; want one denial and no grant", g, events, audits)
				}
				return
			}
			if err != nil || d.State != "pending" || d.GrantID != "" || d.Key.Result != "granted" || !errors.Is(d.FinalizeError, ErrProjectAccessUnavailable) {
				t.Fatalf("the last key's approval while the judge's read fails = %+v, %v; want the key granted and the request pending on %v", d, err, ErrProjectAccessUnavailable)
			}
			if g, events, audits := terminalCounts(t, m, r); g != 0 || events != 0 || audits != 0 {
				t.Fatalf("terminal rows = %d grants, %d events, %d audits; want none while the request waits", g, events, audits)
			}
			if again, err := m.FinalizeKeyRequest(t.Context(), *r.RecordID); err != nil || again.State != "granted" || again.GrantID == "" {
				t.Fatalf("the final grant once Dispatch answers = %+v, %v; want the request granted", again, err)
			}
		})
	}
}

// TestCreateReuseEndsLiveGrantsBeforeEarlyRefusals exercises the public Create reuse path
// (POST /v1/requests) rather than calling the private reuseLiveGrant helper directly: a live
// grant whose key's decision is ended by a tag-rule load refusal or by a lowered max-grant must
// end for good when Create runs, not survive because Create returned earlier on evaluate or
// acceptedLifetime and then revive once tags or caps are restored. Control: a pending value
// pauses and leaves the live grant reusable once its value returns.
func TestCreateReuseEndsLiveGrantsBeforeEarlyRefusals(t *testing.T) {
	t.Parallel()
	judgeGrants := func(t *testing.T, m *Machine, r Request, name string) {
		t.Helper()
		keyResult(t, m, keyClaim(t, m, r, name), "grant")
	}
	memberApproves := func(t *testing.T, m *Machine, r Request, name string) {
		t.Helper()
		approvesOnThePage(t, m, r, name, groupMember)
	}
	cases := []struct {
		name, subject string
		decide        func(t *testing.T, m *Machine, r Request, name string)
		cause         func(t *testing.T, m *Machine, d *groupstest.Directory)
		restore       func(t *testing.T, m *Machine, d *groupstest.Directory)
		endErr        string
	}{
		{
			name:    "judged-key-the-load-refuses-for-an-admin-tag",
			subject: "DEEL_API_KEY",
			decide:  judgeGrants,
			cause:   func(t *testing.T, m *Machine, _ *groupstest.Directory) { retag(t, m, judgeAdminDeel()) },
			restore: func(t *testing.T, m *Machine, _ *groupstest.Directory) { retag(t, m, judgedDeel()) },
			endErr:  "grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (admin-tier)",
		},
		{
			name:    "stale-group-and-a-cap-below-the-lifetime",
			subject: "TEAM_KEY",
			decide:  memberApproves,
			cause: func(t *testing.T, m *Machine, d *groupstest.Directory) {
				d.MarkStale(approversGroup)
				retag(t, m, teamKey("example", 300))
			},
			restore: func(t *testing.T, m *Machine, d *groupstest.Directory) {
				retag(t, m, teamKey("example", 900))
				d.Set(approversGroup, groupMember)
			},
			endErr: "grant is expired, revoked, or its session ended: a requested secret requires a shorter grant lifetime: TEAM_KEY now allows grants of at most 5m",
		},
		{
			name:    "control-value-pending",
			subject: "DEEL_API_KEY",
			decide:  judgeGrants,
			cause:   func(t *testing.T, m *Machine, _ *groupstest.Directory) { retag(t, m, waitingDeel()) },
			restore: func(t *testing.T, m *Machine, _ *groupstest.Directory) { retag(t, m, judgedDeel()) },
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, directory := newKeyRefusalFixture(t)
			names := []string{c.subject, secondJudgeKey}
			slices.Sort(names)
			r := scopedPending(t, m, enr, key, names...)
			c.decide(t, m, r, c.subject)
			grant := keyResult(t, m, keyClaim(t, m, r, secondJudgeKey), "grant").GrantID
			if grant == "" {
				t.Fatalf("the last key's grant before %s made no grant", c.name)
			}
			releasesEach(t, m, enr, grant, names)
			c.cause(t, m, directory)
			created, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "reuse during "+c.name, 600, names...), "")
			if err == nil && (created.ID == r.ID || (created.GrantID != nil && *created.GrantID == grant)) {
				t.Fatalf("Create during %s reused grant %s (%+v); want no reuse", c.name, grant, created)
			}
			ends := c.endErr != ""
			wantBy, wantAudits := "", 0
			if ends {
				wantBy, wantAudits = GrantEndedActor, 1
			}
			if by, audits := endedForGood(t, m, grant); by != wantBy || audits != wantAudits {
				t.Fatalf("after Create during %s (err=%v) grant %s is revoked by %q with %d grant.revoked rows; want %q and %d", c.name, err, grant, by, audits, wantBy, wantAudits)
			}
			if ends {
				if audited := endedReason(t, m, grant); audited != c.endErr {
					t.Fatalf("grant.revoked reason after %s = %q; want %q", c.name, audited, c.endErr)
				}
			}
			c.restore(t, m, directory)
			after, afterErr := m.Create(t.Context(), enr, signJudgeable(t, m, key, "reuse after "+c.name, 600, names...), "")
			if !ends {
				if afterErr != nil || after.ID != r.ID || after.GrantID == nil || *after.GrantID != grant {
					t.Fatalf("Create once %s is undone = %+v, %v; want original request %s / grant %s reused", c.name, after, afterErr, r.ID, grant)
				}
				releasesEach(t, m, enr, grant, names)
				return
			}
			if afterErr == nil && (after.ID == r.ID || (after.GrantID != nil && *after.GrantID == grant)) {
				t.Fatalf("Create once %s is undone reused ended grant %s (%+v); want no reuse", c.name, grant, after)
			}
			release, relErr := m.Values(t.Context(), grant, enr, ReleaseCall{})
			if !errors.Is(relErr, ErrGrantNotLive) || slices.ContainsFunc(names, func(n string) bool { return releasedValue(release, n) != "" }) {
				t.Fatalf("Values once %s is undone = %+v, %v; want grant %s to stay ended", c.name, release, relErr, grant)
			}
			if by, audits := endedForGood(t, m, grant); by != GrantEndedActor || audits != 1 {
				t.Fatalf("once %s is undone grant %s is revoked by %q with %d grant.revoked rows; want %s and 1", c.name, grant, by, audits, GrantEndedActor)
			}
		})
	}
}

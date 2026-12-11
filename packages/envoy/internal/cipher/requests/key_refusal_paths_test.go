package requests

import (
	"crypto/ecdsa"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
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
// and SECOND_JUDGED_KEY behind the "example" kind, so every grant of the table holds a name the
// airlock proxy releases (AirlockValues), under a policy that declares the kinds of
// policytest.Kinds and reads directory, a group reader listing groupMember in approversGroup and
// the fixture's operator in requestersGroup. The machine's decisions and its chain check read the
// same directory.
func newKeyRefusalFixture(t *testing.T) (*Machine, string, *ecdsa.PrivateKey, *groupstest.Directory) {
	t.Helper()
	m, enr, key := newScopedFixture(t)
	directory := groupstest.New()
	directory.Set(approversGroup, groupMember)
	directory.Set(requestersGroup, fixtureOperator)
	fixtureStore(m).Put(teamKey("example", 900))
	fixtureStore(m).Put(listedKey())
	fixtureStore(m).Put(policytest.Proxied(policytest.Judged(policytest.Secret(secondJudgeKey, otherPerson, policy.TierJudge, "second-v1"), 900, "ordinary"), "example"))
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
// reading it, run through each public entry that checks a key's decision again: the judge's last
// key result, the runner's finish and the sweep's final grant, a session's release (Values), the
// airlock proxy's release (AirlockValues) and Create's reuse.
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
	// createErr is the refusal Create answers a new request for the same names with while the
	// cause holds, and created, where createErr is nil, the state of the request it writes. Either
	// way the old grant is re-checked first: ended where the cause ends it, left live otherwise.
	createErr error
	created   string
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

// atARelease runs the cause and its reversal through the same public entry:
// Create for reuse, Values for a session release, or AirlockValues for a proxy release.
func (c keyRefusalCase) atARelease(t *testing.T, path string) {
	m, enr, key, directory := newKeyRefusalFixture(t)
	r := c.asked(t, m, enr, key)
	grant := keyResult(t, m, keyClaim(t, m, r, secondJudgeKey), "grant").GrantID
	if grant == "" {
		t.Fatalf("the last key's grant before %s made no grant", c.name)
	}
	names := []string{c.subject, secondJudgeKey}
	slices.Sort(names)
	release := func() (bool, error) {
		if path == "airlock" {
			values, version, err := m.AirlockValues(t.Context(), grant)
			if err == nil && (version == "" || values[secondJudgeKey].Slots[SlotValue] != "second-v1") {
				t.Fatalf("AirlockValues = %+v, %q; want the companion's real value and a policy version", values, version)
			}
			return values == nil && version == "", err
		}
		values, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
		if err == nil {
			for _, name := range names {
				if releasedValue(values, name) == "" {
					t.Fatalf("Values left %s empty: %+v", name, values)
				}
			}
		}
		return values.Values == nil && values.Airlock == nil, err
	}
	if _, err := release(); err != nil {
		t.Fatalf("%s before the cause = %v", path, err)
	}
	c.cause(t, m, directory)
	if path == "reuse" {
		created, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "reuse during "+c.name, 600, names...), "")
		switch {
		case c.createErr != nil:
			if !errors.Is(err, c.createErr) {
				t.Fatalf("Create after %s = %+v, %v; want %v", c.name, created, err, c.createErr)
			}
		case err != nil || created.State != c.created || created.ID == r.ID || created.GrantID != nil:
			t.Fatalf("Create after %s = %+v, %v; want a new %s request and no reused grant", c.name, created, err, c.created)
		}
	} else {
		empty, err := release()
		if c.ends() {
			if !errors.Is(err, ErrGrantNotLive) || err.Error() != c.endErr || !empty {
				t.Fatalf("%s after %s = empty %t, %v; want no values and exact text %q", path, c.name, empty, err, c.endErr)
			}
		} else if !errors.Is(err, c.pausedBy) || !strings.Contains(err.Error(), c.pausedIn) || !empty {
			t.Fatalf("%s after %s = empty %t, %v; want no values and %v naming %q", path, c.name, empty, err, c.pausedBy, c.pausedIn)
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
	if path == "reuse" {
		after, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "reuse after "+c.name, 600, names...), "")
		if err != nil {
			t.Fatalf("Create once %s is undone = %+v, %v", c.name, after, err)
		}
		reused := after.ID == r.ID && after.GrantID != nil && *after.GrantID == grant
		if reused == c.ends() {
			t.Fatalf("Create once %s is undone = %+v; want original grant reused %t", c.name, after, !c.ends())
		}
	}
	empty, err := release()
	if !c.ends() {
		if err != nil {
			t.Fatalf("%s once %s is undone = %v; want release resumed", path, c.name, err)
		}
		return
	}
	if !errors.Is(err, ErrGrantNotLive) || !empty {
		t.Fatalf("%s once %s is undone = empty %t, %v; want the grant to stay ended", path, c.name, empty, err)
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

// atFinalization runs c where a per-key request's every key is granted and only its final grant
// is left: a final check that failed at the last key's result leaves the request so, and here a
// stale read of FINAL_GRANT_GATE's group, a third key a group member approved, fails it, since
// that read pauses the check without refusing SECOND_JUDGED_KEY's own admission. No row is
// written by hand. With the group fresh again, the cause, then two runs of finish (nil: the
// sweep's Sweeper.Tick); the restore, then two runs more. finish answers its run's final grant,
// and finalized false for a run that found the request no longer pending and finished nothing.
func (c keyRefusalCase) atFinalization(t *testing.T, finish func(*testing.T, *Machine, PendingRequest) (d KeyDecision, finalized bool, err error)) {
	m, enr, key, directory := newKeyRefusalFixture(t)
	const gate = "FINAL_GRANT_GATE"
	retag(t, m, policytest.Judged(policytest.Secret(gate, approversForm, policy.TierJudge, "gate-v1"), 900, "ordinary"))
	created := make(chan PendingRequest, 1)
	m.Judge = func(p PendingRequest) { created <- p }
	r := scopedPending(t, m, enr, key, c.subject, secondJudgeKey, gate)
	work := testwait.Receive(t, "the committed judge request", created)
	if c.decide != nil {
		c.decide(t, m, r, c.subject)
	}
	approvesOnThePage(t, m, r, gate, groupMember)
	directory.MarkStale(approversGroup)
	staged, err := m.ApplyJudgeKeyResult(t.Context(), keyClaim(t, m, r, secondJudgeKey), JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: "the guidance admits this work"})
	if err != nil || staged.AdmissionError != nil || staged.Key.Result != "granted" || staged.State != "pending" || staged.GrantID != "" || staged.FinalizeError == nil {
		t.Fatalf("staging the final check = %+v, %v; want all keys granted and the parent paused by the gate", staged, err)
	}
	kept := keyState(t, m, r)
	if !kept.JudgeHeld || kept.Expired {
		t.Fatalf("staged request is not live and judge-held: %+v", kept)
	}
	directory.Set(approversGroup, groupMember)
	c.cause(t, m, directory)
	capture := captureRecords(m)
	var woken []wakeCall
	var sweeper *Sweeper
	if finish == nil {
		sweeper = sweeperOf(t, m, &woken)
	}
	var last KeyDecision
	finalized := 0
	run := func() {
		if finish == nil {
			sweeper.Tick(t.Context())
			return
		}
		d, ran, err := finish(t, m, work)
		if err != nil {
			t.Fatalf("the runner's finish after %s = %+v, %v", c.name, d, err)
		}
		if ran {
			last, finalized = d, finalized+1
		}
	}
	// runs runs finish twice and fails t unless the runner finished want of them: a run that
	// meets a request no longer pending finishes nothing.
	runs := func(want int) {
		t.Helper()
		finalized = 0
		for range 2 {
			run()
		}
		if finish != nil && finalized != want {
			t.Fatalf("the runner finished %d of two runs after %s; want %d", finalized, c.name, want)
		}
	}
	want, finishes := "pending", 2
	if c.ends() {
		want, finishes = "denied", 1
	}
	runs(finishes)
	s := keyState(t, m, r)
	if s.State != want || !reflect.DeepEqual(s.Keys, kept.Keys) {
		t.Fatalf("finalization after %s = %+v; want %s with the original key results", c.name, s, want)
	}
	switch {
	case c.ends():
		if s.DecidedBy != PolicyDeniedActor || s.Detail != c.finalDetail || finish != nil && (last.State != "denied" || last.Detail != c.finalDetail) {
			t.Fatalf("finalization after %s = %+v, by %q with %q; want denied by %s with %q", c.name, last, s.DecidedBy, s.Detail, PolicyDeniedActor, c.finalDetail)
		}
	case finish != nil:
		if last.State != "pending" || !errors.Is(last.FinalizeError, c.pausedBy) || !strings.Contains(last.FinalizeError.Error(), c.pausedIn) {
			t.Fatalf("the runner's finish after %s = %+v; want the request pending on %v naming %q", c.name, last, c.pausedBy, c.pausedIn)
		}
	default:
		lines := linesOf(capture, FinalGrantFailedMessage)
		if len(lines) != 1 || !strings.Contains(lines[0]["error"], c.pausedBy.Error()) || !strings.Contains(lines[0]["error"], c.pausedIn) {
			t.Fatalf("the sweep after %s logged %+v; want the request's pause on %v naming %q once", c.name, lines, c.pausedBy, c.pausedIn)
		}
	}
	terminals := 0
	if c.ends() {
		terminals = 1
	}
	if g, e, a := terminalCounts(t, m, r); g != 0 || e != terminals || a != terminals {
		t.Fatalf("finalization after %s wrote grants/events/audits %d/%d/%d; want 0/%d/%d", c.name, g, e, a, terminals, terminals)
	}
	c.restore(t, m, directory)
	grants, finishes := 1, 1
	want = "granted"
	if c.ends() {
		grants, finishes, want = 0, 0, "denied"
	}
	runs(finishes)
	s = keyState(t, m, r)
	if s.State != want || !reflect.DeepEqual(s.Keys, kept.Keys) {
		t.Fatalf("finalization once %s is undone = %+v; want %s with the original key results", c.name, s, want)
	}
	if c.ends() && (s.DecidedBy != PolicyDeniedActor || s.Detail != c.finalDetail) {
		t.Fatalf("finalization once %s is undone changed the denial: %+v", c.name, s)
	}
	if !c.ends() && finish != nil && (last.State != "granted" || last.GrantID == "") {
		t.Fatalf("the runner's finish once %s is undone = %+v; want the request granted", c.name, last)
	}
	if g, e, a := terminalCounts(t, m, r); g != grants || e != 1 || a != 1 {
		t.Fatalf("finalization once %s is undone wrote grants/events/audits %d/%d/%d; want %d/1/1", c.name, g, e, a, grants)
	}
	if finish == nil && !slices.Equal(woken, []wakeCall{{enr, r.ID, want}}) {
		t.Fatalf("the sweep woke %+v after %s; want one %s wake for %s", woken, c.name, want, r.ID)
	}
}

// RunKeyRefusalRowsAtTheRunnersFinish runs every row of the key refusal table through finish, the
// judge runner's finish, as atFinalization does through the sweep. The runner's package imports
// this one, so only an external test can drive it; it exists in tests alone.
func RunKeyRefusalRowsAtTheRunnersFinish(t *testing.T, finish func(*testing.T, *Machine, PendingRequest) (KeyDecision, bool, error)) {
	t.Helper()
	for _, c := range keyRefusalCases(t) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.atFinalization(t, finish)
		})
	}
}

// keyRefusalCases is the same authority-loss and pause matrix at each public entry.
func keyRefusalCases(t *testing.T) []keyRefusalCase {
	t.Helper()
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
	return []keyRefusalCase{
		{
			name:        "judged-key-the-load-refuses-for-an-admin-tag",
			subject:     "DEEL_API_KEY",
			decide:      judgeGrants,
			cause:       retagTo(judgeAdminDeel),
			restore:     retagTo(judgedDeel),
			finalDetail: "the decision on DEEL_API_KEY no longer stands: the policy load refuses DEEL_API_KEY's tags (admin-tier)",
			endErr:      "grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (admin-tier)",
			createErr:   policy.ErrUnknownSecret,
		},
		{
			name:        "judged-key-the-load-refuses-for-an-unknown-proxy-kind",
			subject:     "DEEL_API_KEY",
			decide:      judgeGrants,
			cause:       retagTo(unknownProxyDeel),
			restore:     retagTo(judgedDeel),
			finalDetail: `the decision on DEEL_API_KEY no longer stands: the policy load refuses DEEL_API_KEY's tags (proxy-kind-unknown: the proxy tag names "other", which is no kind of the profiles file)`,
			endErr:      `grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (proxy-kind-unknown: the proxy tag names "other", which is no kind of the profiles file)`,
			createErr:   policy.ErrUnknownSecret,
		},
		{
			name:        "stale-group-and-changed-profile",
			subject:     "TEAM_KEY",
			decide:      memberApproves,
			cause:       staleWith("slack", 900),
			restore:     freshWith("example", 900),
			finalDetail: "the decision on TEAM_KEY no longer stands: TEAM_KEY's profile changed since this grant was decided: its entry in the profiles file, or its own proxy tag",
			endErr:      "grant is expired, revoked, or its session ended: TEAM_KEY's profile changed since this grant was decided: its entry in the profiles file, or its own proxy tag",
			created:     "pending",
		},
		{
			name:        "stale-group-and-a-cap-below-the-lifetime",
			subject:     "TEAM_KEY",
			decide:      memberApproves,
			cause:       staleWith("example", 300),
			restore:     freshWith("example", 900),
			finalDetail: "the decision on TEAM_KEY no longer stands: TEAM_KEY now allows grants of at most 5m, shorter than this request asks",
			endErr:      "grant is expired, revoked, or its session ended: a requested secret requires a shorter grant lifetime: TEAM_KEY now allows grants of at most 5m",
			createErr:   ErrGrantRequiresLifetime,
		},
		{
			name:      "value-pending",
			subject:   "DEEL_API_KEY",
			decide:    judgeGrants,
			cause:     retagTo(waitingDeel),
			restore:   retagTo(judgedDeel),
			pausedBy:  ErrGrantNotLive,
			pausedIn:  "DEEL_API_KEY is no longer an agent secret",
			createErr: policy.ErrPendingValue,
		},
		{
			name:     "requesters-group-unread",
			subject:  "LISTED_KEY",
			decide:   judgeGrants,
			cause:    func(_ *testing.T, _ *Machine, d *groupstest.Directory) { d.MarkStale(requestersGroup) },
			restore:  func(_ *testing.T, _ *Machine, d *groupstest.Directory) { d.Set(requestersGroup, fixtureOperator) },
			pausedBy: ErrRequestersGroupUnread,
			pausedIn: "LISTED_KEY",
			created:  "denied",
		},
		{
			name:    "name-the-listing-does-not-hold",
			subject: "DEEL_API_KEY",
			decide:  judgeGrants,
			cause: func(t *testing.T, m *Machine, _ *groupstest.Directory) {
				fixtureStore(m).Delete(policytest.ID("DEEL_API_KEY"))
				retag(t, m)
			},
			restore:   retagTo(judgedDeel),
			pausedBy:  ErrGrantNotLive,
			pausedIn:  "DEEL_API_KEY is no longer an agent secret",
			createErr: policy.ErrUnknownSecret,
		},
		{
			name:      "person-decided-key-the-load-refuses-for-a-tag",
			subject:   "DEEL_API_KEY",
			decide:    ownerGrants,
			cause:     retagTo(judgeAdminDeel),
			restore:   retagTo(judgedDeel),
			pausedBy:  ErrGrantNotLive,
			pausedIn:  "DEEL_API_KEY is no longer an agent secret",
			createErr: policy.ErrUnknownSecret,
		},
		{
			name:      "automatic-key-the-load-refuses-for-a-tag",
			subject:   "AUTO_TOKEN",
			cause:     retagTo(adminAutoToken),
			restore:   retagTo(legacyAutoToken),
			pausedBy:  ErrGrantNotLive,
			pausedIn:  "AUTO_TOKEN is no longer an agent secret",
			createErr: policy.ErrUnknownSecret,
		},
	}
}

// TestAKeyRefusalThatEndsWinsAtTheFinalGrantReleaseAndReuse: one table of causes, each run through
// the public entries that check a key's decision again under the policy as it stands: the judge's
// result for the last key, whose transaction is the request's final grant (final-grant); the
// sweep's final grant of a request whose every key is granted (sweep); a session's release
// (release, Values) and the airlock proxy's (airlock, AirlockValues) of the grant it made; and
// Create for the same names and lifetime (reuse), which re-checks that grant before it answers,
// whatever it then answers the new request. The judge runner's finish runs the same rows in
// TestAKeyRefusalThatEndsWinsAtTheJudgeRunnersFinish. Each entry picks a key's refusal by one rule
// (chooseKeyRefusal): a refusal that ends the key's decision wins over one a later read can lift,
// on the same key as on another. A cause that ends denies the request with its exact detail, or
// ends the grant for good with its exact reason (GrantEndedActor, one grant.revoked row), and
// undoing it grants, releases and reuses nothing: a judge-decided key the policy load refuses for
// its tags (an admin tag at judge tier, or a proxy tag naming no kind, whose refusal carries a
// detail); a group approver's stale read together with the same key's changed profile; and the
// same stale read together with the key's max-grant lowered below the request's lifetime. A cause
// that pauses leaves the request pending, or the grant refused and live, and once undone the
// final grant grants, the release releases and Create reuses the grant: a key waiting for its
// value, a requesters group the broker has not read in two hours, a key the store no longer
// lists, and the tag refusal on a key a person decided or on an automatic key. Create's own answer
// to the new request is held too: its refusal (an unknown name, a pending value, a lifetime past
// the cap) or the request it writes.
func TestAKeyRefusalThatEndsWinsAtTheFinalGrantReleaseAndReuse(t *testing.T) {
	t.Parallel()
	cases := keyRefusalCases(t)
	for _, path := range []struct {
		name string
		run  func(keyRefusalCase, *testing.T)
	}{
		{"final-grant", keyRefusalCase.atTheFinalGrant},
		{"sweep", func(c keyRefusalCase, t *testing.T) { c.atFinalization(t, nil) }},
		{"release", func(c keyRefusalCase, t *testing.T) { c.atARelease(t, "values") }},
		{"airlock", func(c keyRefusalCase, t *testing.T) { c.atARelease(t, "airlock") }},
		{"reuse", func(c keyRefusalCase, t *testing.T) { c.atARelease(t, "reuse") }},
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

// TestCreateReChecksALiveGrantOfAnotherLifetimeBeforeItRefuses: Create re-checks each live grant
// of the asked names before it answers, not only one that answers the asked lifetime. A grant of
// DEEL_API_KEY and SECOND_JUDGED_KEY for 600 seconds, then a cause and a request for the same
// names for 300 seconds, which that grant can never answer. Where the cause ends the judge's
// decision of DEEL_API_KEY (an admin tag at judge tier), Create refuses the request for the name
// it no longer serves and ends the grant for good with the tag refusal's reason, so a request for
// 600 seconds once the tag is gone gets a new request rather than that grant. Control: where the
// cause pauses it (a value waiting), Create refuses the request for the waiting value and leaves
// the grant live, and once the value is back a request for 600 seconds reuses it.
func TestCreateReChecksALiveGrantOfAnotherLifetimeBeforeItRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		cause     func() memory.Secret
		createErr error
		// endErr is the grant.revoked reason of a cause that ends the grant, "" for one that
		// pauses it.
		endErr string
	}{
		{"judged-key-the-load-refuses-for-an-admin-tag", judgeAdminDeel, policy.ErrUnknownSecret, "grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (admin-tier)"},
		{"control-value-pending", waitingDeel, policy.ErrPendingValue, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newKeyRefusalFixture(t)
			names := []string{"DEEL_API_KEY", secondJudgeKey}
			r := scopedPending(t, m, enr, key, names...)
			keyResult(t, m, keyClaim(t, m, r, "DEEL_API_KEY"), "grant")
			grant := keyResult(t, m, keyClaim(t, m, r, secondJudgeKey), "grant").GrantID
			if grant == "" {
				t.Fatalf("the last key's grant before %s made no grant", c.name)
			}
			releasesEach(t, m, enr, grant, names)
			retag(t, m, c.cause())
			if created, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "a shorter grant during "+c.name, 300, names...), ""); !errors.Is(err, c.createErr) {
				t.Fatalf("Create for 300 seconds after %s = %+v, %v; want %v", c.name, created, err, c.createErr)
			}
			ends := c.endErr != ""
			wantBy, wantAudits := "", 0
			if ends {
				wantBy, wantAudits = GrantEndedActor, 1
			}
			if by, audits := endedForGood(t, m, grant); by != wantBy || audits != wantAudits {
				t.Fatalf("after %s the 600-second grant is revoked by %q with %d grant.revoked rows; want %q and %d", c.name, by, audits, wantBy, wantAudits)
			}
			if ends {
				if audited := endedReason(t, m, grant); audited != c.endErr {
					t.Fatalf("grant.revoked reason after %s = %q; want %q", c.name, audited, c.endErr)
				}
			}
			retag(t, m, judgedDeel())
			after, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "the grant's own lifetime after "+c.name, 600, names...), "")
			if err != nil {
				t.Fatalf("Create for 600 seconds once %s is undone = %+v, %v", c.name, after, err)
			}
			if reused := after.ID == r.ID && after.GrantID != nil && *after.GrantID == grant; reused == ends {
				t.Fatalf("Create for 600 seconds once %s is undone = %+v; want the original grant reused %t", c.name, after, !ends)
			}
			if !ends {
				releasesEach(t, m, enr, grant, names)
				return
			}
			if release, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil || release.Airlock != nil {
				t.Fatalf("Values once %s is undone = %+v, %v; want the grant to stay ended", c.name, release, err)
			}
		})
	}
}

// TestCreateRechecksEveryMatchingLiveGrantBeforeAnswering makes two reachable grants of the
// same names, older for 600 seconds and newer for 300. Create for 300 seconds must re-check both
// before it answers: a tag refusal ends both, a cap ends only the older over-cap grant while the
// newer answers, and a pending value pauses both. Restoring the policy revives neither ended
// grant; paused grants resume at their own signed lifetimes.
func TestCreateRechecksEveryMatchingLiveGrantBeforeAnswering(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, subject string
		decide        func(*testing.T, *Machine, Request, string)
		cause         func() memory.Secret
		restore       func() memory.Secret
		createErr     error
		endErr        [2]string
	}{
		{
			name: "judged-key-the-load-refuses-for-an-admin-tag", subject: "DEEL_API_KEY",
			decide: func(t *testing.T, m *Machine, r Request, name string) {
				keyResult(t, m, keyClaim(t, m, r, name), "grant")
			},
			cause: judgeAdminDeel, restore: judgedDeel, createErr: policy.ErrUnknownSecret,
			endErr: [2]string{
				"grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (admin-tier)",
				"grant is expired, revoked, or its session ended: the policy load refuses DEEL_API_KEY's tags (admin-tier)",
			},
		},
		{
			name: "a-cap-below-only-the-older-lifetime", subject: "TEAM_KEY",
			decide: func(t *testing.T, m *Machine, r Request, name string) {
				approvesOnThePage(t, m, r, name, groupMember)
			},
			cause:   func() memory.Secret { return teamKey("example", 300) },
			restore: func() memory.Secret { return teamKey("example", 900) },
			endErr: [2]string{
				"grant is expired, revoked, or its session ended: a requested secret requires a shorter grant lifetime: TEAM_KEY now allows grants of at most 5m",
				"",
			},
		},
		{
			name: "control-value-pending", subject: "DEEL_API_KEY",
			decide: func(t *testing.T, m *Machine, r Request, name string) {
				keyResult(t, m, keyClaim(t, m, r, name), "grant")
			},
			cause: waitingDeel, restore: judgedDeel, createErr: policy.ErrPendingValue,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newKeyRefusalFixture(t)
			names := []string{c.subject, secondJudgeKey}
			lifetimes := [2]int{600, 300}
			var requests [2]Request
			var grants [2]string
			for i, seconds := range lifetimes {
				r, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "make the pair for "+c.name, seconds, names...), "")
				if err != nil || r.State != "pending" || r.RecordID == nil {
					t.Fatalf("Create for %d seconds before %s = %+v, %v; want a new pending request", seconds, c.name, r, err)
				}
				c.decide(t, m, r, c.subject)
				grants[i] = keyResult(t, m, keyClaim(t, m, r, secondJudgeKey), "grant").GrantID
				if grants[i] == "" {
					t.Fatalf("the %d-second request before %s made no grant", seconds, c.name)
				}
				requests[i] = r
				releasesEach(t, m, enr, grants[i], names)
			}
			retag(t, m, c.cause())
			for range 2 {
				created, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "reuse the pair during "+c.name, 300, names...), "")
				if !errors.Is(err, c.createErr) {
					t.Fatalf("Create for 300 seconds during %s = %+v, %v; want %v", c.name, created, err, c.createErr)
				}
				if c.createErr == nil && (created.State != "granted" || created.ID != requests[1].ID || created.GrantID == nil || *created.GrantID != grants[1] || created.LifetimeSeconds == nil || *created.LifetimeSeconds != 300) {
					t.Fatalf("Create during %s = %+v; want only the newer 300-second grant %s", c.name, created, grants[1])
				}
				// Read both durable ends before a release could repair an unvisited grant.
				for i, grant := range grants {
					wantBy, wantAudits := "", 0
					if c.endErr[i] != "" {
						wantBy, wantAudits = GrantEndedActor, 1
					}
					if by, audits := endedForGood(t, m, grant); by != wantBy || audits != wantAudits {
						t.Fatalf("after Create during %s the %d-second grant is revoked by %q with %d grant.revoked rows; want %q and %d", c.name, lifetimes[i], by, audits, wantBy, wantAudits)
					}
					if c.endErr[i] != "" {
						if reason := endedReason(t, m, grant); reason != c.endErr[i] {
							t.Fatalf("grant.revoked reason during %s for %d seconds = %q; want %q", c.name, lifetimes[i], reason, c.endErr[i])
						}
					}
				}
			}
			retag(t, m, c.restore())
			for i, seconds := range lifetimes {
				after, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "reuse the pair after "+c.name, seconds, names...), "")
				if c.endErr[i] == "" {
					if err != nil || after.ID != requests[i].ID || after.GrantID == nil || *after.GrantID != grants[i] {
						t.Fatalf("Create for %d seconds after %s = %+v, %v; want original grant %s resumed", seconds, c.name, after, err, grants[i])
					}
					releasesEach(t, m, enr, grants[i], names)
				} else {
					var wantErr error
					if i == 1 && c.endErr[0] != "" {
						// The fresh 600-second request now waits for a decision.
						wantErr = ErrRequestPending
					}
					if !errors.Is(err, wantErr) || (err == nil && (after.ID == requests[i].ID || after.State != "pending" || after.GrantID != nil)) {
						t.Fatalf("Create for %d seconds after %s = %+v, %v; want no ended grant reused and %v", seconds, c.name, after, err, wantErr)
					}
					if release, err := m.Values(t.Context(), grants[i], enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) || release.Values != nil || release.Airlock != nil {
						t.Fatalf("Values for %d seconds after %s = %+v, %v; want the grant to stay ended", seconds, c.name, release, err)
					}
				}
				wantBy, wantAudits := "", 0
				if c.endErr[i] != "" {
					wantBy, wantAudits = GrantEndedActor, 1
				}
				if by, audits := endedForGood(t, m, grants[i]); by != wantBy || audits != wantAudits {
					t.Fatalf("after restoring %s the %d-second grant is revoked by %q with %d grant.revoked rows; want %q and %d", c.name, seconds, by, audits, wantBy, wantAudits)
				}
			}
		})
	}
}

// TestCreateKeepsItsReuseSelectionWhileCheckingOlderGrants holds the answer selection apart
// from the complete authority walk: a later pause cannot overrule a selected grant, and ending
// the first covering grant cannot make an older covering grant selectable.
func TestCreateKeepsItsReuseSelectionWhileCheckingOlderGrants(t *testing.T) {
	t.Parallel()
	t.Run("selected-grant-survives-a-later-pause", func(t *testing.T) {
		t.Parallel()
		m, enr, key, directory := newKeyRefusalFixture(t)
		retag(t, m, policytest.Secret("TEAM_KEY", approversForm, policy.TierHuman, "team-v1"))
		older := personGrant(t, m, enr, key, groupMember, new(3600), nil, "TEAM_KEY")
		retag(t, m, policytest.Secret("TEAM_KEY", fixtureOperator, policy.TierHuman, "team-v1"))
		newer := personGrant(t, m, enr, key, fixtureOperator, new(1800), nil, "TEAM_KEY")
		directory.MarkStale(approversGroup)
		for range 2 {
			got, err := m.Create(t.Context(), enr, signAsk(t, m, key, nil, nil, "TEAM_KEY"), "")
			if err != nil || got.ID != newer.request || got.GrantID == nil || *got.GrantID != newer.grant {
				t.Fatalf("Create with selected-grant-survives-a-later-pause = %+v, %v; want newer grant %s", got, err, newer.grant)
			}
			for _, grant := range []string{older.grant, newer.grant} {
				if by, audits := endedForGood(t, m, grant); by != "" || audits != 0 {
					t.Fatalf("selected-grant-survives-a-later-pause revoked grant %s by %q with %d audits; want neither ended", grant, by, audits)
				}
			}
		}
		directory.Set(approversGroup, groupMember)
		retag(t, m, policytest.Secret("TEAM_KEY", approversForm, policy.TierHuman, "team-v1"))
		got, err := m.Create(t.Context(), enr, signAsk(t, m, key, new(3600), nil, "TEAM_KEY"), "")
		if err != nil || got.ID != older.request || got.GrantID == nil || *got.GrantID != older.grant {
			t.Fatalf("Create after selected-grant-survives-a-later-pause = %+v, %v; want older grant %s resumed", got, err, older.grant)
		}
	})
	t.Run("ending-covering-grant-does-not-fall-back", func(t *testing.T) {
		t.Parallel()
		m, enr, key, _ := newKeyRefusalFixture(t)
		names := []string{"TEAM_KEY", secondJudgeKey}
		var requests [2]Request
		var grants [2]string
		for i, seconds := range []int{300, 600} {
			r, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "make covering pair", seconds, names...), "")
			if err != nil || r.State != "pending" || r.RecordID == nil {
				t.Fatalf("Create for %d seconds = %+v, %v; want a pending request", seconds, r, err)
			}
			approvesOnThePage(t, m, r, "TEAM_KEY", groupMember)
			grants[i] = keyResult(t, m, keyClaim(t, m, r, secondJudgeKey), "grant").GrantID
			if grants[i] == "" {
				t.Fatalf("the %d-second request made no grant", seconds)
			}
			requests[i] = r
		}
		retag(t, m, teamKey("example", 300))
		got, err := m.Create(t.Context(), enr, signAsk(t, m, key, nil, nil, names...), "")
		if err != nil || got.State != "pending" || got.ID == requests[0].ID || got.ID == requests[1].ID || got.GrantID != nil {
			t.Fatalf("Create with ending-covering-grant-does-not-fall-back = %+v, %v; want a new pending request, not either old grant", got, err)
		}
		if by, audits := endedForGood(t, m, grants[1]); by != GrantEndedActor || audits != 1 {
			t.Fatalf("ending-covering-grant-does-not-fall-back left the newer over-cap grant revoked by %q with %d audits; want %s and 1", by, audits, GrantEndedActor)
		}
		if by, audits := endedForGood(t, m, grants[0]); by != "" || audits != 0 {
			t.Fatalf("ending-covering-grant-does-not-fall-back revoked the older valid grant by %q with %d audits; want it live", by, audits)
		}
		// Only a later Create, after the first answer ended the newer grant, may select the old one.
		again, err := m.Create(t.Context(), enr, signAsk(t, m, key, nil, nil, names...), "")
		if err != nil || again.ID != requests[0].ID || again.GrantID == nil || *again.GrantID != grants[0] {
			t.Fatalf("the next Create after ending-covering-grant-does-not-fall-back = %+v, %v; want the older valid grant %s", again, err, grants[0])
		}
	})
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

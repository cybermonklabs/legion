package policywrite

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// humanApp is a human-tier credential: a profile of it may not be looser than it is.
const humanApp = "HUMAN_APP"

// A profile's first label is the kind it is served behind and its second label a namespace the
// profiles file declares, as a converted profile's name is (policy.ProfileNameFault,
// namespaceFault). appProfile is a profile of Ada's agent-tier credential and humanProfile one of
// her human-tier credential.
const (
	appProfile   = "github.legion.read"
	humanProfile = "github.legion.human"
	bindingName  = "github.legion.app-operations"
)

// githubScope is a profile's GitHub scope as the policy store holds it, with the metadata read
// every installation token carries.
const githubScope = `{"accounts":["acme"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`

// profileFixture is the fixture the profile checks run against: Ada's agent-tier credential, a
// human-tier credential she also owns, and one converted profile of each. Both credentials carry
// the proxy tag the conversion reads, since a profile is served behind its source's kind.
func profileFixture() policyrev.Rows {
	rows := appRows()
	rows.Credentials = append(rows.Credentials, policyrev.CredentialRow{
		Name: humanApp, StoreID: "secrets/human-app", Attributes: policyrev.CredentialAttributes{
			Kind: "github-app", Owner: ada, Tier: "human", AppID: fixtureAppID, Accounts: []string{"acme"},
			Legacy: map[string]string{"type": "github-app", "proxy": "github"}}})
	rows.Policies = append(rows.Policies, permitRow("converted/"+humanApp+"/administer", []string{humanApp},
		`permit (principal == Person::"`+ada+`", action == Action::"administer", resource in Credential::"`+humanApp+`");`))
	for i := range rows.Credentials {
		if rows.Credentials[i].Name == app {
			rows.Credentials[i].Attributes.Legacy["proxy"] = "github"
		}
	}
	// The human-tier profile is seeded with its tier written out, so the put below that leaves it
	// out is a real change: a file identical to the revision is refused POLICY_NO_CHANGE.
	// Each live row carries the kind its credential's tag names, as the conversion and the write
	// path both store it: a row with no kind under a tagged credential is a row neither of them
	// writes, and a fixture of one binds no host for the rule that weighs a later put.
	rows.Profiles = []policyrev.ProfileRow{
		{Name: appProfile, Credential: app, GitHub: json.RawMessage(githubScope), ProxyKind: "github"},
		{Name: humanProfile, Credential: humanApp, GitHub: json.RawMessage(githubScope), ProxyKind: "github", Tier: "human"},
	}
	return rows
}

// profileKinds is the deployment's kind definitions, which a profile's checks read: a profile
// behind a kind no file declares is refused, and so is one in a namespace no file declares.
func profileKinds(t *testing.T) policy.Profiles {
	t.Helper()
	return policytest.Profiles(t, policytest.Declaring(policytest.KindsFile(), "legion"))
}

// profileRig is the write path with those kind definitions.
func profileRig(t *testing.T) *rig {
	t.Helper()
	return rigWithKinds(t, profileFixture())
}

func rigWithKinds(t *testing.T, rows policyrev.Rows) *rig {
	t.Helper()
	r := newRig(t, rows)
	kinds := profileKinds(t)
	r.service.Kinds = func() policy.Profiles { return kinds }
	return r
}

// profilePut is a change that puts one profile row.
func profilePut(row policyrev.ProfileRow) policyfile.File {
	return policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{row}}
}

// TestProfileTierNarrowing refuses agent tier on a human-tier source before anything is saved, and
// accepts an inherited tier and a human-tier override of an agent-tier source. The control is the
// same change with the profile checks skipped, which saves the looser profile, and the test fails
// on it.
func TestProfileTierNarrowing(t *testing.T) {
	t.Parallel()
	r := profileRig(t)
	r.signIn(ada)
	looser := policyrev.ProfileRow{Name: humanProfile, Credential: humanApp, GitHub: json.RawMessage(githubScope), Tier: "agent"}

	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(looser))
	requireProblem(t, "agent tier on a human-tier source", refusalOf(t, "agent tier on a human-tier source", err), "profile "+looser.Name, ReasonProfileInvalid)
	r.wroteNothing("agent tier on a human-tier source")

	for _, row := range []policyrev.ProfileRow{
		{Name: humanProfile, Credential: humanApp, GitHub: json.RawMessage(githubScope)},
		{Name: appProfile, Credential: app, GitHub: json.RawMessage(githubScope), Tier: "human"},
	} {
		change := r.propose(ada, "api", profilePut(row))
		if _, err := r.service.Confirm(t.Context(), change.ID, ada, change.ReportHash); err != nil {
			t.Fatalf("the profile %s at tier %q was refused: %v", row.Name, row.Tier, err)
		}
	}
	r.wrote("the inherited tier and the human-tier override", 3, 2)

	r.service.hooks.SkipProfileChecks = true
	control := r.propose(ada, "api", profilePut(looser))
	if _, err := r.service.Confirm(t.Context(), control.ID, ada, control.ReportHash); err != nil {
		t.Fatalf("the build that skips the profile checks refused the looser profile too, so the refusal above proves nothing: %v", err)
	}
}

// TestProfileWriteRunsTodaysChecks refuses a profile whose GitHub scope the profile checks refuse —
// a permission at a level GitHub does not give — with no revision and no audit row, and its
// control in the same test saves it.
//
// A permission name of GitHub's own form that the pinned table does not list is accepted here,
// deliberately: nothing in this build holds a name to that table, so a name GitHub has and the pin
// lacks is never refused by Cipher. The mint fails against GitHub with GitHub's own message
// instead.
func TestProfileWriteRunsTodaysChecks(t *testing.T) {
	t.Parallel()
	r := profileRig(t)
	r.signIn(ada)
	refused := policyrev.ProfileRow{Name: appProfile, Credential: app,
		GitHub: json.RawMessage(`{"accounts":["acme"],"permissions":{"metadata":"read","contents":"sudo"},"value":"installations"}`)}

	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(refused))
	requireProblem(t, "a permission at a level GitHub does not give", refusalOf(t, "a permission at a level GitHub does not give", err), "profile "+refused.Name, ReasonProfileInvalid)
	r.wroteNothing("a permission at a level GitHub does not give")
	if head, err := r.st.PolicyHead(t.Context()); err != nil || head.Revision != r.head.Revision {
		t.Fatalf("after the refusal the head is revision %d (%v); want the fixture's %d", head.Revision, err, r.head.Revision)
	}

	r.service.hooks.SkipProfileChecks = true
	control := r.propose(ada, "api", profilePut(refused))
	if _, err := r.service.Confirm(t.Context(), control.ID, ada, control.ReportHash); err != nil {
		t.Fatalf("the build that skips the profile checks refused it too, so the refusal above proves nothing: %v", err)
	}
	r.wrote("the control's save of a level GitHub does not give", 2, 1)
}

// TestProfileMoveRefused refuses an edit that makes a profile's source another credential, even
// with every owner's approval, and its control applies the move.
func TestProfileMoveRefused(t *testing.T) {
	t.Parallel()
	r := profileRig(t)
	r.signIn(ada)
	moved := policyrev.ProfileRow{Name: appProfile, Credential: humanApp, GitHub: json.RawMessage(githubScope)}

	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(moved))
	requireProblem(t, "a profile moved to another credential", refusalOf(t, "a profile moved to another credential", err), "profile "+moved.Name, ReasonProfileMoved)
	r.wroteNothing("a profile moved to another credential")

	r.service.hooks.SkipProfileMoved = true
	control := r.propose(ada, "api", profilePut(moved))
	if _, err := r.service.Confirm(t.Context(), control.ID, ada, control.ReportHash); err != nil {
		t.Fatalf("the build that skips the profile-moved check refused the move too, so the refusal above proves nothing: %v", err)
	}
	r.wrote("the control's move", 2, 1)
}

// TestBindingProfileReservedToConverter refuses a person's binding profile, an edit of one and its
// removal, and a binding App id on another profile.
func TestBindingProfileReservedToConverter(t *testing.T) {
	t.Parallel()
	rows := profileFixture()
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: bindingName,
		Credential: app, GitHub: json.RawMessage(githubScope), BindingAppID: "101"})
	r := rigWithKinds(t, rows)
	r.signIn(ada)
	for name, file := range map[string]policyfile.File{
		"an edit of a binding profile": profilePut(policyrev.ProfileRow{Name: bindingName, Credential: app, GitHub: json.RawMessage(githubScope)}),
		"a binding App id on another profile": profilePut(policyrev.ProfileRow{Name: appProfile, Credential: app,
			GitHub: json.RawMessage(githubScope), BindingAppID: "101"}),
		"a removal of a binding profile": {Format: policyfile.Format, Remove: policyfile.Remove{Profiles: []string{bindingName}}},
	} {
		_, err := r.service.Propose(t.Context(), ada, "api", file)
		refusal := refusalOf(t, name, err)
		if refusal.Code != "POLICY_INVALID" || !slices.ContainsFunc(refusal.Problems, func(p Problem) bool {
			return p.Reason == ReasonBindingProfileReserved
		}) {
			t.Fatalf("%s was refused %s with %+v; want %s", name, refusal.Code, refusal.Problems, ReasonBindingProfileReserved)
		}
		r.wroteNothing(name)
	}
}

// teamProfile is a profile of the credential the eng group owns.
const teamProfile = "github.legion.team"

// teamFixture is profileFixture with the group-owned credential behind the proxy kind too, so a
// profile of it is served and checked as a profile of Ada's own credentials is.
func teamFixture() policyrev.Rows {
	rows := profileFixture()
	for i := range rows.Credentials {
		if rows.Credentials[i].Name == team {
			rows.Credentials[i].Attributes.Legacy["proxy"] = "github"
		}
	}
	// A live profile of the group's credential, behind the same kind: the first profile of a
	// credential binds a host nothing of that credential binds yet, which the host rule refuses
	// by design, so the fixture holds one as a converted revision would.
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: "github.legion.team-read",
		Credential: team, GitHub: json.RawMessage(githubScope), ProxyKind: "github"})
	rows.Policies = append(rows.Policies, bobAdministers(team))
	return rows
}

// TestProfileChangeWaitsForCredentialOwner requires a profile change by somebody outside the
// owning group to wait for a member of it, and a member's own put to apply with no other
// approval. The non-owner's confirmation before the approval is the profile half of the rule that
// a non-owner's change is not applied early.
//
// Its control is testdata/mutants/policywrite-approval-reads-policies-only.patch, which asks for
// the approvals of a policy item alone: under it the non-member's put applies at once and this
// test fails. It is a mutant rather than a hook because no exported or package-private lever of
// the write path may weaken an approval.
func TestProfileChangeWaitsForCredentialOwner(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, teamFixture())
	put := profilePut(policyrev.ProfileRow{Name: teamProfile, Credential: team, GitHub: json.RawMessage(githubScope)})

	r.signIn(bob)
	change := r.propose(bob, "command", put)
	if !slices.Equal(change.OwnersWaiting, []string{eng}) {
		t.Fatalf("a non-member's profile put waits for %v; want the owning group %s", change.OwnersWaiting, eng)
	}
	_, err := r.service.Confirm(t.Context(), change.ID, bob, change.ReportHash)
	if refusal := refusalOf(t, "a non-member's confirm of a profile put", err); refusal.Code != "POLICY_OWNERS_WAITING" {
		t.Fatalf("a non-member's confirm was refused %s; want POLICY_OWNERS_WAITING", refusal.Code)
	}
	r.wroteNothing("a non-member's profile put before the group approved")

	r.signIn(carol)
	if err := r.service.Approve(t.Context(), change.ID, carol, change.ReportHash); err != nil {
		t.Fatalf("a member of the owning group could not approve: %v", err)
	}
	r.signIn(bob)
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the approved profile put committed revision %d; want 2", head.Revision)
	}
	if items := r.appliedItems(change.ID); !slices.Equal(items, []string{"put profile " + teamProfile}) {
		t.Fatalf("the change applied %v; want its one profile", items)
	}
	r.wrote("the approved profile put", 2, 1)

	// A member's own put needs nobody else's word.
	r.signIn(carol)
	own := profilePut(policyrev.ProfileRow{Name: teamProfile, Credential: team, GitHub: json.RawMessage(githubScope), Tier: "human"})
	members := r.propose(carol, "command", own)
	if len(members.OwnersWaiting) != 0 {
		t.Fatalf("a member's own put waits for %v; want nobody", members.OwnersWaiting)
	}
	if head := r.confirm(members); head.Revision != 3 {
		t.Fatalf("a member's own put committed revision %d; want 3", head.Revision)
	}
	r.wrote("a member's own put", 3, 2)
}

// TestProfileChangeNeedsReportHash refuses a profile change confirmed without the hash of the
// report its author was shown, with no revision and no audit row, and applies the same change
// with it. A profile written outside the checked path would carry no report at all, which is what
// the hash requirement refuses.
func TestProfileChangeNeedsReportHash(t *testing.T) {
	t.Parallel()
	r := profileRig(t)
	r.signIn(ada)
	change := r.propose(ada, "api", profilePut(policyrev.ProfileRow{
		Name: appProfile, Credential: app, GitHub: json.RawMessage(githubScope), Tier: "human"}))

	for name, hash := range map[string]string{"no report hash": "", "another report's hash": "sha256:not-this-report"} {
		_, err := r.service.Confirm(t.Context(), change.ID, ada, hash)
		if refusal := refusalOf(t, "a profile change confirmed with "+name, err); refusal.Code != "POLICY_REPORT_STALE" {
			t.Fatalf("a profile change confirmed with %s was refused %s; want POLICY_REPORT_STALE", name, refusal.Code)
		}
		r.wroteNothing("a profile change confirmed with " + name)
	}
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the profile change with its own report committed revision %d; want 2", head.Revision)
	}
	r.wrote("the profile change with its own report", 2, 1)
}

// TestNonOwnerChangeNotAppliedEarly is the profile half of the rule: a non-owner's profile change
// leaves the head, the rows and the audit exactly as they were until the owner approves it, and
// applies once they have. Its control is the same mutant as
// TestProfileChangeWaitsForCredentialOwner's, under which the first confirmation applies it.
func TestNonOwnerChangeNotAppliedEarly(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, teamFixture())
	head, err := r.st.PolicyHead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rows := len(r.rowsAt(head.Revision).Profiles)
	_, audits := r.counts()

	r.signIn(bob)
	change := r.propose(bob, "command", profilePut(policyrev.ProfileRow{
		Name: teamProfile, Credential: team, GitHub: json.RawMessage(githubScope)}))
	if _, err := r.service.Confirm(t.Context(), change.ID, bob, change.ReportHash); err == nil {
		t.Fatal("a non-owner's profile change applied before its owner approved")
	}
	after, err := r.st.PolicyHead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	nowRows := len(r.rowsAt(after.Revision).Profiles)
	_, nowAudits := r.counts()
	if after.Revision != head.Revision || nowRows != rows || nowAudits != audits {
		t.Fatalf("after the refused confirm the head is %d with %d profiles and %d audit rows; want %d, %d and %d",
			after.Revision, nowRows, nowAudits, head.Revision, rows, audits)
	}
	if r.stateOf(change.ID) != "pending" {
		t.Fatalf("the refused change is %s; want it still pending", r.stateOf(change.ID))
	}

	r.signIn(carol)
	if err := r.service.Approve(t.Context(), change.ID, carol, change.ReportHash); err != nil {
		t.Fatal(err)
	}
	r.signIn(bob)
	applied := r.confirm(change)
	if applied.Revision == head.Revision || len(r.rowsAt(applied.Revision).Profiles) != rows+1 {
		t.Fatalf("after the owner approved, revision %d holds %d profiles; want a new revision with %d",
			applied.Revision, len(r.rowsAt(applied.Revision).Profiles), rows+1)
	}
	r.wrote("the approved profile change", 2, 1)
}

// bindingRows is the fixture with a binding profile of App operations on credential, as the
// conversion writes one: a name, a credential and a binding App id, with the permit for the
// caller's account and nothing else. No set serves it, so the checks of a served profile say
// nothing about it.
func bindingRows(credential string) policyrev.Rows {
	rows := teamFixture()
	rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{Name: bindingName, Credential: credential, BindingAppID: "101"})
	rows.Policies = append(rows.Policies, permitRow("converted/"+credential+"/app-operation/dispatch/1", []string{credential},
		`permit (principal == Workload::"account:dispatch", action == Action::"app-operation", resource == Profile::"`+bindingName+
			`") when { context.decision == "automatic" };`))
	return rows
}

// liveProfile is the profile row of name at the current head, and whether the revision holds one.
func (r *rig) liveProfile(name string) (policyrev.ProfileRow, bool) {
	r.t.Helper()
	head, err := r.st.PolicyHead(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, row := range r.rowsAt(head.Revision).Profiles {
		if row.Name == name {
			return row, true
		}
	}
	return policyrev.ProfileRow{}, false
}

// TestCredentialWithABindingIsHandedOver requires the owner of a credential that serves App
// operations to be able to hand it to another owner: the binding profile the conversion wrote is
// held to its credential's kind and not to the checks of a served profile, which refuse every
// binding row. The binding and its permit must come through the change untouched.
func TestCredentialWithABindingIsHandedOver(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, bindingRows(app))
	before, held := r.liveProfile(bindingName)
	if !held || before.BindingAppID == "" {
		t.Fatalf("the fixture holds no binding profile: %+v", before)
	}

	r.signIn(ada)
	handover := newCredential(app, eng)
	handover.Credentials[0].StoreID = "secrets/github-app"
	handover.Credentials[0].Attributes.Legacy = map[string]string{"type": "github-app", "proxy": "github"}
	change := r.propose(ada, "api", handover)
	r.signIn(carol)
	if err := r.service.Approve(t.Context(), change.ID, carol, change.ReportHash); err != nil {
		t.Fatalf("a member of the new owning group could not approve: %v", err)
	}
	r.signIn(ada)
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the handover of a credential with a binding committed revision %d; want 2", head.Revision)
	}

	after, held := r.liveProfile(bindingName)
	if !held || !reflect.DeepEqual(after, before) {
		t.Fatalf("the binding profile after the handover is %+v (held %t); want it unchanged: %+v", after, held, before)
	}
	if !r.holdsPolicy("converted/" + app + "/app-operation/dispatch/1") {
		t.Fatal("the binding's App-operation permit did not survive the handover")
	}
	if owner := r.ownerOf(app); owner != eng {
		t.Fatalf("%s is owned by %s after the handover; want %s", app, owner, eng)
	}
}

// TestCredentialWithAnInvalidProfileIsEdited requires a profile the conversion left invalid to
// block no later edit of its credential, and its three controls to be refused all the same: a
// credential change that makes a valid profile invalid, the invalid profile written by the change
// itself, and a binding left on a credential that is no GitHub App.
func TestCredentialWithAnInvalidProfileIsEdited(t *testing.T) {
	t.Parallel()
	broken := policyrev.ProfileRow{Name: humanProfile, Credential: humanApp,
		GitHub: json.RawMessage(`{"accounts":["acme"],"permissions":{"metadata":"read","contents":"sudo"},"value":"installations"}`)}
	rows := teamFixture()
	for i := range rows.Profiles {
		if rows.Profiles[i].Name == humanProfile {
			rows.Profiles[i] = broken
		}
	}
	r := rigWithKinds(t, rows)
	r.signIn(ada)

	edit := newCredential(humanApp, ada)
	edit.Credentials[0].StoreID = "secrets/human-app"
	edit.Credentials[0].Attributes.Tier = "human"
	edit.Credentials[0].Attributes.Accounts = []string{"acme", "widgets"}
	edit.Credentials[0].Attributes.Legacy = map[string]string{"type": "github-app", "proxy": "github"}
	change := r.propose(ada, "api", edit)
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("an edit of a credential whose profile was already invalid committed revision %d; want 2", head.Revision)
	}
	r.wrote("the edit beside an already invalid profile", 2, 1)

	t.Run("a credential change that makes a valid profile invalid is refused", func(t *testing.T) {
		t.Parallel()
		r := rigWithKinds(t, rows)
		r.signIn(ada)
		kindless := newCredential(app, ada)
		kindless.Credentials[0].StoreID = "secrets/github-app"
		kindless.Credentials[0].Attributes.Legacy = map[string]string{"type": "github-app", "proxy": "nosuchkind"}
		_, err := r.service.Propose(t.Context(), ada, "api", kindless)
		requireProblem(t, "a credential change that breaks its profile", refusalOf(t, "a credential change that breaks its profile", err),
			"profile "+appProfile, ReasonProfileInvalid)
		r.wroteNothing("a credential change that breaks its profile")
	})

	t.Run("the invalid profile written by the change is refused", func(t *testing.T) {
		t.Parallel()
		r := rigWithKinds(t, rows)
		r.signIn(ada)
		_, err := r.service.Propose(t.Context(), ada, "api", profilePut(broken))
		requireProblem(t, "the invalid profile written again", refusalOf(t, "the invalid profile written again", err),
			"profile "+humanProfile, ReasonProfileInvalid)
		r.wroteNothing("the invalid profile written again")
	})

	t.Run("a binding left on a credential that is no GitHub App is refused", func(t *testing.T) {
		t.Parallel()
		r := rigWithKinds(t, bindingRows(team))
		r.signIn(carol)
		// The store's own secret is a login now, so the row may say so; a person who wrote another
		// type than the store's would be refused for that (storeFacts).
		r.owners[team] = eng
		stored := r.service.StoredSecret
		r.service.StoredSecret = func(ctx context.Context, name string) (StoredSecret, bool, error) {
			secret, found, err := stored(ctx, name)
			secret.Type = "google-login"
			return secret, found, err
		}
		moved := newCredential(team, eng)
		moved.Credentials[0].StoreID = "secrets/team-app"
		moved.Credentials[0].Attributes.Legacy = map[string]string{"type": "google-login", "proxy": "github"}
		_, err := r.service.Propose(t.Context(), carol, "api", moved)
		requireProblem(t, "a binding left on a credential that is no GitHub App",
			refusalOf(t, "a binding left on a credential that is no GitHub App", err), "profile "+bindingName, ReasonProfileInvalid)
		r.wroteNothing("a binding left on a credential that is no GitHub App")
	})
}

// TestACredentialEditIsRefusedForTheRuleItBreaks requires the exemption for a profile the change
// does not write to cover the fault that row already carried and nothing more: a row with a bad
// GitHub block whose credential edit also breaks a rule the credential decides is refused for
// that rule.
func TestACredentialEditIsRefusedForTheRuleItBreaks(t *testing.T) {
	t.Parallel()
	broken := policyrev.ProfileRow{Name: appProfile, Credential: app,
		GitHub: json.RawMessage(`{"accounts":["acme"],"permissions":{"metadata":"read","contents":"sudo"},"value":"installations"}`)}
	rows := teamFixture()
	for i := range rows.Profiles {
		if rows.Profiles[i].Name == appProfile {
			rows.Profiles[i] = broken
		}
	}
	r := rigWithKinds(t, rows)
	r.signIn(ada)

	// The credential keeps its kind: the row's own block fault is not this change's doing.
	edit := newCredential(app, ada)
	edit.Credentials[0].StoreID = "secrets/github-app"
	edit.Credentials[0].Attributes.Accounts = []string{"acme", "widgets"}
	edit.Credentials[0].Attributes.Legacy = map[string]string{"type": "github-app", "proxy": "github"}
	change := r.propose(ada, "api", edit)
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("an edit that broke no rule of the credential committed revision %d; want 2", head.Revision)
	}

	// The same edit pointing the credential at a kind no file declares breaks a rule the
	// credential decides, and the row's own fault no longer covers it.
	kindless := newCredential(app, ada)
	kindless.Credentials[0].StoreID = "secrets/github-app"
	kindless.Credentials[0].Attributes.Legacy = map[string]string{"type": "github-app", "proxy": "nosuchkind"}
	_, err := r.service.Propose(t.Context(), ada, "api", kindless)
	requireProblem(t, "a credential edit that breaks a rule of an already invalid profile",
		refusalOf(t, "a credential edit that breaks a rule of an already invalid profile", err), "profile "+appProfile, ReasonProfileInvalid)
}

// TestProfileNamedAfterAnotherCredentialRefused refuses a profile that carries the name of a
// credential other than its own, since the name would mean one row or the other by the action
// asked. A profile named after its own credential is how every uppercase App is served and stays.
func TestProfileNamedAfterAnotherCredentialRefused(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, teamFixture())
	r.signIn(ada)

	clash := profilePut(policyrev.ProfileRow{Name: team, Credential: app, GitHub: json.RawMessage(githubScope)})
	_, err := r.service.Propose(t.Context(), ada, "api", clash)
	requireProblem(t, "a profile named after another credential",
		refusalOf(t, "a profile named after another credential", err), "profile "+team, ReasonProfileNameIsCredential)
	r.wroteNothing("a profile named after another credential")

	own := profilePut(policyrev.ProfileRow{Name: app, Credential: app, GitHub: json.RawMessage(githubScope)})
	if _, err := r.service.Propose(t.Context(), ada, "api", own); err != nil {
		t.Fatalf("a profile named after its own credential was refused: %v; want it accepted, as every uppercase App is served", err)
	}
}

// TestAnOldFaultHidesNoNewOne requires every fault a change adds to a profile it does not write
// to refuse it, not only the first: a row that already fails one rule of its credential would
// otherwise carry every rule the change breaks behind that one. The control is the first half:
// the same already-faulty row, under an edit that breaks no further rule, saves.
func TestAnOldFaultHidesNoNewOne(t *testing.T) {
	t.Parallel()
	// Its namespace is nobody's: the row fails that rule against the credential as it stands and
	// as it stood, so that fault is not this change's doing.
	stranded := policyrev.ProfileRow{Name: "github.nobody.read", Credential: app,
		GitHub: json.RawMessage(githubScope), Tier: "agent", ProxyKind: "github"}
	rows := teamFixture()
	rows.Profiles = append(rows.Profiles, stranded)
	r := rigWithKinds(t, rows)
	r.signIn(ada)

	harmless := newCredential(app, ada)
	harmless.Credentials[0].StoreID = "secrets/github-app"
	harmless.Credentials[0].Attributes.Accounts = []string{"acme", "widgets"}
	harmless.Credentials[0].Attributes.Legacy = map[string]string{"type": "github-app", "proxy": "github"}
	change := r.propose(ada, "api", harmless)
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("an edit that added no fault committed revision %d; want 2", head.Revision)
	}

	// The credential becomes human tier, which the agent-tier row above is now looser than. That
	// fault is new, and the namespace fault it stands behind must not hide it.
	narrowed := newCredential(app, ada)
	narrowed.Credentials[0].StoreID = "secrets/github-app"
	narrowed.Credentials[0].Attributes.Tier = "human"
	narrowed.Credentials[0].Attributes.Legacy = map[string]string{"type": "github-app", "proxy": "github"}
	_, err := r.service.Propose(t.Context(), ada, "api", narrowed)
	requireProblem(t, "an edit that adds a fault behind an older one",
		refusalOf(t, "an edit that adds a fault behind an older one", err), "profile "+stranded.Name, ReasonProfileInvalid)
}

// TestNoKindRowIsStoredWithTheTagsKind requires a written profile that names no kind, under a
// credential whose proxy tag names one, to be stored with that kind: the tag wins
// (policy.ProfileKind) and the conversion writes the kind it resolves into the row, so the row
// this store holds is the row the conversion would write, and the profile is served behind the
// proxy. A person who writes a file without proxy_kind is not refused for leaving it out.
//
// The binding row of App operations under the same tagged App is the exception, and it is held
// here: it serves no credential, the conversion writes it with no kind, and no change gives it
// one.
func TestNoKindRowIsStoredWithTheTagsKind(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, bindingRows(app))
	r.signIn(ada)
	change := r.propose(ada, "api", profilePut(policyrev.ProfileRow{
		Name: appProfile, Credential: app, GitHub: json.RawMessage(githubScope), Tier: "human"}))
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("a profile with no proxy kind committed revision %d; want 2", head.Revision)
	}
	stored, held := r.liveProfile(appProfile)
	if !held || stored.ProxyKind != "github" {
		t.Fatalf("the stored row is %+v; want it holding the kind its credential's tag names", stored)
	}
	kind, err := stored.Kind("github", profileKinds(t).Kinds())
	if err != nil || kind == nil || kind.Name != "github" {
		t.Fatalf("the stored row is served behind %v (%v); want the proxy kind github", kind, err)
	}
	binding, held := r.liveProfile(bindingName)
	if !held || binding.ProxyKind != "" || len(binding.PrivateKind) != 0 {
		t.Fatalf("the binding row under the same tagged App is %+v; want it with no kind, as the conversion wrote it", binding)
	}
}

// TestOneFileOfGoodAndBadRowsIsRefusedWhole requires a file holding a valid row with no kind, a
// row that names another kind than its credential's tag, and a row carrying another profile's
// private kind to be refused as one: each bad row is named, the good one is not, and nothing is
// written.
func TestOneFileOfGoodAndBadRowsIsRefusedWhole(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, profileFixture())
	r.signIn(ada)
	borrowed, err := policyrev.EncodePrivateKind(proxyrules.Kind{
		Name: policyrev.PrivateKindName("github.legion.other"), Ways: []string{proxyrules.WayMint},
		Hosts: []string{"api.github.com"}})
	if err != nil {
		t.Fatal(err)
	}
	file := policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{
		{Name: appProfile, Credential: app, GitHub: json.RawMessage(githubScope), Tier: "human"},
		{Name: humanProfile, Credential: humanApp, GitHub: json.RawMessage(githubScope), ProxyKind: "other"},
		{Name: teamProfile, Credential: team, GitHub: json.RawMessage(githubScope),
			ProxyKind: policyrev.PrivateKindName("github.legion.other"), PrivateKind: borrowed},
	}}
	refusal := refusalOf(t, "a file of one good row and two bad ones", mustRefuse(r, ada, file))
	named := map[string]bool{}
	for _, p := range refusal.Problems {
		named[p.Item] = true
	}
	for _, want := range []string{"profile " + humanProfile, "profile " + teamProfile} {
		if !named[want] {
			t.Errorf("the refusal does not name %s: %+v", want, refusal.Problems)
		}
	}
	if named["profile "+appProfile] {
		t.Errorf("the refusal names the valid row: %+v", refusal.Problems)
	}
	r.wroteNothing("a file of one good row and two bad ones")
	if changes := r.changeRows(); changes != 1 {
		t.Fatalf("the refused file left %d change rows; want the fixture's 1", changes)
	}
}

// TestWithheldFloorCannotBeRemoved requires the floor that holds back every withheld name to be
// refused to a person who owns every credential: a revision without it releases each name
// somebody asked to be held back, and no owner administers that away.
func TestWithheldFloorCannotBeRemoved(t *testing.T) {
	t.Parallel()
	rows := appRows(policyrev.PolicyRow{ID: WithheldFloorID, Effect: "forbid",
		Text: `forbid (principal, action == Action::"use", resource) when { context.withheld };`})
	for i := range rows.Credentials {
		rows.Credentials[i].Attributes.Owner = ada
	}
	r := newRig(t, rows)
	r.signIn(ada)
	_, err := r.service.Propose(t.Context(), ada, "api", policyfile.File{Format: policyfile.Format,
		Remove: policyfile.Remove{Policies: []string{WithheldFloorID}}})
	refusal := refusalOf(t, "a removal of the withheld floor", err)
	if refusal.Code != "POLICY_NOT_ADMINISTERED" || !slices.Contains(refusal.Items, "policy "+WithheldFloorID) {
		t.Fatalf("a removal of the withheld floor was refused %s %v; want POLICY_NOT_ADMINISTERED naming it", refusal.Code, refusal.Items)
	}
	r.wroteNothing("a removal of the withheld floor")
}

// mustRefuse proposes file and answers the error, failing the test where it is accepted.
func mustRefuse(r *rig, author string, file policyfile.File) error {
	r.t.Helper()
	_, err := r.service.Propose(r.t.Context(), author, "api", file)
	return err
}

// TestProfilesOfACredentialWithNoProxyTag requires the commonest shape to save: a credential with
// no proxy tag and profiles behind no proxy, stored with no kind of any sort and served. The third
// case shows where the line is: a profile of the whole App needs a proxy, and is refused as the
// profiles file refuses it.
func TestProfilesOfACredentialWithNoProxyTag(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, appRows())
	r.signIn(ada)
	scope := func(value string) json.RawMessage {
		return json.RawMessage(`{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"` + value + `"}`)
	}
	for name, value := range map[string]string{"APP_INSTALLATIONS": "installations", "APP_TOKEN": "token"} {
		row := policyrev.ProfileRow{Name: name, Credential: app, GitHub: scope(value)}
		change := r.propose(ada, "api", profilePut(row))
		if _, err := r.service.Confirm(t.Context(), change.ID, ada, change.ReportHash); err != nil {
			t.Fatalf("a profile of value %s behind no proxy was refused: %v", value, err)
		}
		stored, held := r.liveProfile(name)
		if !held || stored.ProxyKind != "" || len(stored.PrivateKind) != 0 {
			t.Fatalf("the stored row of %s is %+v; want it behind no kind, as the conversion writes it", name, stored)
		}
		kind, err := stored.Kind("", profileKinds(t).Kinds())
		if err != nil || kind != nil {
			t.Fatalf("%s resolves to the kind %v (%v); want none", name, kind, err)
		}
	}
	whole := policyrev.ProfileRow{Name: "APP_WHOLE", Credential: app, GitHub: scope("app")}
	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(whole))
	refusal := refusalOf(t, "a whole-App profile behind no proxy", err)
	requireProblem(t, "a whole-App profile behind no proxy", refusal, "profile APP_WHOLE", ReasonProfileInvalid)
	for _, p := range refusal.Problems {
		if p.Item == "profile APP_WHOLE" && !strings.Contains(p.Detail, policy.ReasonProfileSourceNotProxied) {
			t.Errorf("the refusal of a whole-App profile is %q; want it to name %s", p.Detail, policy.ReasonProfileSourceNotProxied)
		}
	}
	if revisions, audits := r.counts(); revisions != 3 || audits != r.baseAudits+2 {
		t.Fatalf("a whole-App profile behind no proxy left %d revisions and %d audit rows; want those of the two saves above alone, 3 and %d",
			revisions, audits, r.baseAudits+2)
	}
}

// TestWithheldFloorCannotBeEmptied requires a put of the floor to be refused as its removal is: a
// forbid that refuses nothing ends every withheld name as surely as deleting the policy, and no
// App's owner may end that for other people.
func TestWithheldFloorCannotBeEmptied(t *testing.T) {
	t.Parallel()
	rows := appRows(policyrev.PolicyRow{ID: WithheldFloorID, Effect: "forbid",
		Text: `forbid (principal, action == Action::"use", resource) when { context.withheld };`})
	for i := range rows.Credentials {
		rows.Credentials[i].Attributes.Owner = ada
	}
	r := newRig(t, rows)
	r.signIn(ada)
	empty := policyFile(policyfile.Policy{ID: WithheldFloorID,
		Text: `forbid (principal, action == Action::"use", resource) when { false };`})
	refusal := refusalOf(t, "a put that empties the withheld floor", mustRefuse(r, ada, empty))
	if refusal.Code != "POLICY_NOT_ADMINISTERED" || !slices.Contains(refusal.Items, "policy "+WithheldFloorID) {
		t.Fatalf("a put that empties the withheld floor was refused %s %v; want POLICY_NOT_ADMINISTERED naming it", refusal.Code, refusal.Items)
	}
	r.wroteNothing("a put that empties the withheld floor")
}

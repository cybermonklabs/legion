package policywrite

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// adminApp is a credential an administrator holds: human tier, admin, with the permit that names
// who may ask for it and the cap such a grant is held to.
const adminApp = "ADMIN_APP"

const adminPermit = `@maxGrant("3600s") permit (principal == Person::"` + bob + `", action == Action::"use", resource == Credential::"` + adminApp + `") when { context.decision == "person" && (!context.session && context.lifetime <= duration("3600s")) };`

// adminRows is the fixture of an admin credential Ada owns, with its requesters and its cap.
func adminRows() policyrev.Rows {
	rows := appRows(permitRow("converted/"+adminApp+"/use/1", []string{adminApp}, adminPermit))
	rows.Credentials = append(rows.Credentials, policyrev.CredentialRow{
		Name: adminApp, StoreID: "secrets/admin-app", Attributes: policyrev.CredentialAttributes{
			Kind: "github-app", Owner: ada, Tier: "human", Admin: true, AppID: fixtureAppID, Accounts: []string{"acme"},
			Legacy: map[string]string{"type": "github-app"}}})
	rows.Policies = append(rows.Policies, permitRow("converted/"+adminApp+"/administer", []string{adminApp},
		`permit (principal == Person::"`+ada+`", action == Action::"administer", resource in Credential::"`+adminApp+`");`))
	return rows
}

// newCredential is a change that puts one credential row of its own.
func newCredential(name, owner string) policyfile.File {
	return policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{{
		Name: name, StoreID: "secrets/" + name, Attributes: policyrev.CredentialAttributes{
			Kind: "github-app", Owner: owner, Tier: "agent", AppID: fixtureAppID, Accounts: []string{"acme"},
			Legacy: map[string]string{"type": "github-app"}}}}}
}

// TestOwnerMustBePersonOrGroup refuses every owner that is nobody who can answer for a credential,
// and accepts a person and a group. A refused row writes no change row at all.
func TestOwnerMustBePersonOrGroup(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	r.signIn(ada)
	const name = "WIDGETS_APP"
	r.owners[name] = ada
	for _, owner := range []string{policy.OwnerShared, daemon, "vm-runner", ""} {
		_, err := r.service.Propose(t.Context(), ada, "api", newCredential(name, owner))
		refusal := refusalOf(t, "a row owned by "+owner, err)
		requireProblem(t, "a row owned by "+owner, refusal, "credential "+name, ReasonOwnerNotPersonOrGroup)
		if changes := r.changeRows(); changes != 1 {
			t.Fatalf("a row owned by %q left %d change rows; want the fixture's 1", owner, changes)
		}
	}
	// A row's author must be the owner its secret's tag names, or a member of that group, so the
	// group's row is proposed by the member the fixture's group read lists.
	for _, accepted := range []struct{ owner, author string }{{ada, ada}, {eng, carol}} {
		r.owners[name] = accepted.owner
		if _, err := r.service.Propose(t.Context(), accepted.author, "api", newCredential(name, accepted.owner)); err != nil {
			t.Fatalf("a row owned by %s, proposed by %s, was refused: %v", accepted.owner, accepted.author, err)
		}
	}
}

// TestOwnerChangeWaitsForNewOwner requires an owner's handover to wait for the new owner, and to
// apply once a member of that group has approved it.
func TestOwnerChangeWaitsForNewOwner(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	r.signIn(ada)
	handover := newCredential(app, eng)
	handover.Credentials[0].StoreID = "secrets/github-app"
	change := r.propose(ada, "api", handover)
	if !slices.Equal(change.OwnersWaiting, []string{eng}) {
		t.Fatalf("the handover waits for %v; want the new owner %s", change.OwnersWaiting, eng)
	}
	_, err := r.service.Confirm(t.Context(), change.ID, ada, change.ReportHash)
	if refusal := refusalOf(t, "a handover with no approval", err); refusal.Code != "POLICY_OWNERS_WAITING" {
		t.Fatalf("a handover with no approval was refused %s; want POLICY_OWNERS_WAITING", refusal.Code)
	}
	r.wroteNothing("a handover the new owner has not approved")

	r.signIn(carol)
	if err := r.service.Approve(t.Context(), change.ID, carol, change.ReportHash); err != nil {
		t.Fatalf("a member of the new owning group could not approve: %v", err)
	}
	r.signIn(ada)
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the approved handover committed revision %d; want 2", head.Revision)
	}
	if items := r.appliedItems(change.ID); !slices.Equal(items, []string{"put credential " + app}) {
		t.Fatalf("the handover applied %v; want its one credential row", items)
	}
	r.wrote("the approved handover", 2, 1)
	if owner := r.ownerOf(app); owner != eng {
		t.Fatalf("after the handover %s is owned by %s; want %s", app, owner, eng)
	}
}

// TestEveryCredentialHasAnAdministrator requires each converted credential to have an administer
// permit for its own owner, and a group owner's read to list at least one member, so every
// credential has somebody who can answer for it.
func TestEveryCredentialHasAnAdministrator(t *testing.T) {
	t.Parallel()
	r := newRig(t, adminRows())
	head, err := r.st.PolicyHead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rows := r.rowsAt(head.Revision)
	if len(rows.Credentials) == 0 {
		t.Fatal("the fixture holds no credential row, so this check enumerated nothing")
	}
	for _, credential := range rows.Credentials {
		owner := credential.Attributes.Owner
		person := owner
		if address, isGroup := record.GroupOf(owner); isGroup {
			members := r.groups.members[address]
			if len(members) == 0 {
				t.Fatalf("%s is owned by the group %s, whose read lists no member", credential.Name, owner)
			}
			person = members[0]
		}
		if got := r.administers(credential.Name, person); got == "" {
			t.Fatalf("%s is owned by %s, and no administer permit admits %s", credential.Name, owner, person)
		}
		if got := r.administers(credential.Name, "stranger@example.com"); got != "" {
			t.Fatalf("%s is administered by a stranger through %s", credential.Name, got)
		}
	}
}

// TestAdminCredentialKeepsItsRequesters requires a change that leaves an administrator's
// credential admitting everyone to be refused, and one that keeps a named requester to save. The
// control, the same change with the admin rules dropped, saves the permit that admits everyone,
// and the test fails on it.
func TestAdminCredentialKeepsItsRequesters(t *testing.T) {
	t.Parallel()
	r := newRig(t, adminRows())
	r.signIn(ada)
	id := "converted/" + adminApp + "/use/1"
	everyone := `@maxGrant("3600s") permit (principal, action == Action::"use", resource == Credential::"` + adminApp + `") when { context.decision == "person" && (!context.session && context.lifetime <= duration("3600s")) };`

	_, err := r.service.Propose(t.Context(), ada, "api", policyFile(policyfile.Policy{ID: id, Text: everyone}))
	requireProblem(t, "an admin permit that names no principal", refusalOf(t, "an admin permit that names no principal", err), "policy "+id, ReasonAdminRequesters)
	r.wroteNothing("an admin permit that names no principal")

	kept := `@maxGrant("3600s") permit (principal in Group::"` + engAddr + `", action == Action::"use", resource == Credential::"` + adminApp + `") when { context.decision == "person" && (!context.session && context.lifetime <= duration("3600s")) };`
	change := r.propose(ada, "api", policyFile(policyfile.Policy{ID: id, Text: kept}))
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("an admin permit that keeps a requester committed revision %d; want 2", head.Revision)
	}
	r.wrote("an admin permit that keeps a requester", 2, 1)

	r.service.hooks.SkipAdminRules = true
	control := r.propose(ada, "api", policyFile(policyfile.Policy{ID: id, Text: everyone}))
	if head := r.confirm(control); head.Revision != 3 {
		t.Fatalf("the admin-rules-dropped build refused the permit too, so the refusal above proves nothing: revision %d", head.Revision)
	}
}

// TestAdminCredentialKeepsItsGrantCap requires a change that leaves an administrator's credential
// with no grant cap, or one over an hour, to be refused, with the same control.
func TestAdminCredentialKeepsItsGrantCap(t *testing.T) {
	t.Parallel()
	r := newRig(t, adminRows())
	r.signIn(ada)
	id := "converted/" + adminApp + "/use/1"
	uncapped := `permit (principal == Person::"` + bob + `", action == Action::"use", resource == Credential::"` + adminApp + `") when { context.decision == "person" };`

	_, err := r.service.Propose(t.Context(), ada, "api", policyFile(policyfile.Policy{ID: id, Text: uncapped}))
	requireProblem(t, "an admin credential left uncapped", refusalOf(t, "an admin credential left uncapped", err), "credential "+adminApp, ReasonMaxGrantRequired)
	r.wroteNothing("an admin credential left uncapped")

	r.service.hooks.SkipAdminRules = true
	control := r.propose(ada, "api", policyFile(policyfile.Policy{ID: id, Text: uncapped}))
	if head := r.confirm(control); head.Revision != 2 {
		t.Fatalf("the admin-rules-dropped build refused the uncapped permit too, so the refusal above proves nothing: revision %d", head.Revision)
	}
}

// administers is the administer permit that admits login on name, and "" where none does.
func (r *rig) administers(name, login string) string {
	r.t.Helper()
	head, err := r.st.PolicyHead(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	snapshot := r.snapshotAt(head.Revision)
	decision, err := snapshot.Decide("administer", name, policy.Requester{Person: true, Operator: login},
		policy.Lifetime{Seconds: 1}, policy.Target{}, false, r.groups)
	if err != nil || decision.Kind == "" {
		return ""
	}
	return strings.Join(decision.Policies, " ")
}

// ownerOf is the owner the live credential row holds.
func (r *rig) ownerOf(name string) string {
	r.t.Helper()
	head, err := r.st.PolicyHead(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, row := range r.rowsAt(head.Revision).Credentials {
		if row.Name == name {
			return row.Attributes.Owner
		}
	}
	r.t.Fatalf("the policy store holds no credential %s", name)
	return ""
}

// changeRows is how many policy changes the store holds.
func (r *rig) changeRows() int {
	r.t.Helper()
	var changes int
	if err := r.st.Pool.QueryRow(r.t.Context(), `select count(*) from policy_changes`).Scan(&changes); err != nil {
		r.t.Fatal(err)
	}
	return changes
}

// TestAPolicyRefusedEarlyStillNamesItsOwners requires a change refused before the policy stage to
// carry the credentials its policies cover, since those are the owners the page names: a change
// that waits for somebody must not tell them it waits for nobody.
func TestAPolicyRefusedEarlyStillNamesItsOwners(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	// The same policy id twice, which the shape stage refuses before any policy is read.
	change := policyrev.PolicyChange{Author: bob, Via: "api", Put: policyrev.Rows{Policies: []policyrev.PolicyRow{
		{ID: "team/twice", Text: bobsPermit}, {ID: "team/twice", Text: bobsPermit}}}}
	p := &proposal{change: change, base: appRows()}
	if err := r.service.validate(t.Context(), p); err == nil {
		t.Fatal("one policy id written twice was accepted")
	}
	for _, row := range p.change.Put.Policies {
		if !slices.Contains(row.Credentials, app) {
			t.Fatalf("the refused change's policy %s covers %v; want the credential its scope names", row.ID, row.Credentials)
		}
	}
	owners, err := r.service.ownersWaiting(t.Context(), p, nil, "")
	if err != nil || !slices.Equal(owners, []string{ada}) {
		t.Fatalf("the refused change waits for %v (%v); want its credential's owner %s", owners, err, ada)
	}
}

// TestApprovalForAGroupOnlyTheChangeNames requires a credential handed to a group that nothing
// else names to be approvable: its members are read when the change needs them, a member's
// approval carries it, and a person who is not a member cannot approve for it.
//
// Two controls are in the same test. With no reader the approval is refused for the reason that
// the group could not be read, never as "not an owner" — a build that read an unread group as
// empty would tell the owner they are not one. And the non-member is refused after the read, so
// the read is not what carries the approval.
func TestApprovalForAGroupOnlyTheChangeNames(t *testing.T) {
	t.Parallel()
	const fresh = "new@example.com"
	r := newRig(t, appRows())
	// Nothing has read this group: it is in no tag, no policy and no roster.
	r.groups.stale[fresh] = true
	r.signIn(ada)

	handover := newCredential(app, "group:"+fresh)
	handover.Credentials[0].StoreID = "secrets/github-app"

	// The control first: with no reader, every call that needs the group refuses for that.
	_, err := r.service.Propose(t.Context(), ada, "api", handover)
	if refusal := refusalOf(t, "a handover to an unread group with no reader", err); refusal.Code != "POLICY_GROUP_UNREAD" {
		t.Fatalf("a handover to an unread group was refused %s %q; want POLICY_GROUP_UNREAD", refusal.Code, refusal.Detail)
	}

	reads := 0
	r.service.ReadGroup = func(_ context.Context, address string) error {
		reads++
		delete(r.groups.stale, address)
		r.groups.members[address] = []string{carol}
		return nil
	}
	change := r.propose(ada, "api", handover)
	if reads == 0 {
		t.Fatal("the change waits for a group nobody read, and nothing read it")
	}
	if !slices.Equal(change.OwnersWaiting, []string{"group:" + fresh}) {
		t.Fatalf("the handover waits for %v; want the group it names", change.OwnersWaiting)
	}

	r.signIn(bob)
	if err := r.service.Approve(t.Context(), change.ID, bob, change.ReportHash); !errors.Is(err, policyfile.ErrChangeNotFound) {
		t.Fatalf("a non-member's approval for the proposed owner answers %v; want what an unknown change answers, since he may not see this one", err)
	}

	r.signIn(carol)
	if err := r.service.Approve(t.Context(), change.ID, carol, change.ReportHash); err != nil {
		t.Fatalf("a member of the group the change names could not approve: %v", err)
	}
	r.signIn(ada)
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the approved handover committed revision %d; want 2", head.Revision)
	}
	if owner := r.ownerOf(app); owner != "group:"+fresh {
		t.Fatalf("%s is owned by %s; want the group it was handed to", app, owner)
	}
}

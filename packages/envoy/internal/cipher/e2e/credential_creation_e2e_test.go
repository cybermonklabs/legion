package e2e

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/policywrite"
	"github.com/sjawhar/envoy/internal/testwait"
)

// createdApp is a GitHub App stored after the conversion, which the policy holds no row of.
const createdApp = "CREATED_APP"

// rowOwnedBy is a policy file that creates createdApp's row with owner. It leaves out each fact of the
// stored secret, which Cipher writes itself.
func rowOwnedBy(owner string) policyfile.File {
	return policyfile.File{Format: policyfile.Format, Credentials: []policyrev.CredentialRow{{
		Name: createdApp, Attributes: policyrev.CredentialAttributes{Owner: owner, Tier: policy.TierAgent, Accounts: []string{standAccount}},
	}}}
}

// holdsCreated reports whether the policy holds a row of createdApp.
func (r *policyRig) holdsCreated(t *testing.T) bool {
	t.Helper()
	held, err := r.Writes.Export(testwait.Context(t), r.head(t).Revision)
	if err != nil {
		t.Fatalf("export the policy: %v", err)
	}
	return slices.ContainsFunc(held.Credentials, func(row policyrev.CredentialRow) bool { return row.Name == createdApp })
}

// TestACredentialIsCreatedByTheOwnerItsTagNames: the row of a new credential is written once, by the person
// its stored secret's owner tag names or by a current member of the group it names, with that owner in the
// row. The tag and the membership are read where the change is proposed and again where it is confirmed. A
// tag that names nobody who can answer, shared or a service, creates no row. Once the row is there the tag
// says nothing: a later tag gives its person no authority and takes none from the row's owner. The transfer
// of a row to another owner is TestAnOwnerTransfersACredentialOnlyWithTheNewOwnersApproval's.
//
// The tag is read from the store by policywrite.StoredSecretOf, as the boot reads it. The service is a
// registered one: a tag naming a service no deployment registers is a malformed tag, which the load refuses
// with no owner, and a case of it would be refused for an unreadable tag rather than for naming a service.
//
// Its control is the mutant e2e-creation-ignores-the-tag.
func TestACredentialIsCreatedByTheOwnerItsTagNames(t *testing.T) {
	t.Parallel()
	const service = "vm-runner"
	north := northOwners.owner()
	options := func() policyRigOptions { return policyRigOptions{groups: bothGroups(), services: []string{service}} }

	// why is the words the owner rule opens with for a row it refuses: each says why the row's owner is no
	// owner, so a row refused for another fault of its owner does not pass.
	for what, c := range map[string]struct {
		tag, author, owner string
		status             int
		code, why          string
	}{
		"another person, with the tag's owner in the row": {policyOwner, policyMember, policyOwner, http.StatusForbidden, "POLICY_NOT_ADMINISTERED", ""},
		"another person, with themselves in the row":      {policyOwner, policyMember, policyMember, http.StatusForbidden, "POLICY_NOT_ADMINISTERED", ""},
		"the tag's owner, with another person in the row": {policyOwner, policyOwner, policyMember, http.StatusForbidden, "POLICY_NOT_ADMINISTERED", ""},
		"a person who is no member of the tag's group":    {north, southOwners.member, north, http.StatusForbidden, "POLICY_NOT_ADMINISTERED", ""},
		"a shared secret, with shared in the row":         {policy.OwnerShared, policyOwner, policy.OwnerShared, http.StatusBadRequest, codePolicyInvalid, "shared is no owner"},
		"a shared secret, with its author in the row":     {policy.OwnerShared, policyOwner, policyOwner, http.StatusForbidden, "POLICY_NOT_ADMINISTERED", ""},
		"a service's secret, with the service in the row": {service, policyOwner, service, http.StatusBadRequest, codePolicyInvalid, "the service " + service + " is no owner"},
		"a service's secret, with its author in the row":  {service, policyOwner, policyOwner, http.StatusForbidden, "POLICY_NOT_ADMINISTERED", ""},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			r := newPolicyRig(t, options())
			r.Secrets.Put(appOwnedBy(createdApp, c.tag))
			revision, audit := r.state(t)
			answer := r.proposeOverAPI(t, c.author, rowOwnedBy(c.owner))
			if answer.status != c.status || answer.code != c.code {
				t.Fatalf("the row answered %d %s %+v; want %d %s", answer.status, answer.code, answer.refuse, c.status, c.code)
			}
			if c.code == codePolicyInvalid && !slices.ContainsFunc(answer.refuse, func(p policywrite.Problem) bool {
				return p.Reason == policywrite.ReasonOwnerNotPersonOrGroup && p.Item == "credential "+createdApp && strings.HasPrefix(p.Detail, c.why)
			}) {
				t.Fatalf("the row was refused with %+v; want %s on credential %s, saying %q", answer.refuse, policywrite.ReasonOwnerNotPersonOrGroup, createdApp, c.why)
			}
			// The creation rule's own refusal, of the one row. The authority check after it refuses with the
			// same code, and a row it refused would say nothing about the tag.
			if c.status == http.StatusForbidden && (!strings.HasPrefix(answer.detail, policywrite.ReasonCreateNotOwner) ||
				!slices.Equal(answer.items, []string{"credential " + createdApp})) {
				t.Fatalf("the row was refused saying %q of %v; want %s of credential %s", answer.detail, answer.items, policywrite.ReasonCreateNotOwner, createdApp)
			}
			if now, audited := r.state(t); now != revision || audited != audit || r.holdsCreated(t) {
				t.Fatalf("a refused row left revision %d and %d audit rows; want the %d and %d there were, and no row", now, audited, revision, audit)
			}
		})
	}

	// created proposes the row as author and confirms it once undo has put back what change moved: while it
	// is moved, the confirmation is refused and writes nothing.
	created := func(t *testing.T, r *policyRig, author, owner string, move, undo func()) {
		t.Helper()
		answer := r.proposeOverAPI(t, author, rowOwnedBy(owner))
		if answer.status != http.StatusCreated || len(answer.change.OwnersWaiting) != 0 {
			t.Fatalf("the owner's row answered %d %s %+v, waiting for %v; want it recorded, waiting for nobody",
				answer.status, answer.code, answer.refuse, answer.change.OwnersWaiting)
		}
		revision, audit := r.state(t)
		move()
		// The creation rule's refusal, read again at the confirmation: a confirmation refused for anything
		// else, a stale report or an unread group, would say nothing of the tag or the membership moved.
		_, err := r.confirm(t, author, answer.change.ID, answer.change.ReportHash)
		var refusal *policywrite.Refusal
		if !errors.As(err, &refusal) || refusal.Code != "POLICY_NOT_ADMINISTERED" || !strings.HasPrefix(refusal.Detail, policywrite.ReasonCreateNotOwner) {
			t.Fatalf("the confirmation by %s, who is the owner no longer, answered %v; want POLICY_NOT_ADMINISTERED for %s", author, err, policywrite.ReasonCreateNotOwner)
		}
		if now, audited := r.state(t); now != revision || audited != audit || r.holdsCreated(t) {
			t.Fatalf("the refused confirmation left revision %d and %d audit rows; want the %d and %d there were, and no row", now, audited, revision, audit)
		}
		undo()
		head, err := r.confirm(t, author, answer.change.ID, answer.change.ReportHash)
		if err != nil || head.Revision != revision+1 {
			t.Fatalf("the owner's confirmation answered revision %d, %v; want %d", head.Revision, err, revision+1)
		}
		if held := r.ownerIn(t, createdApp); held != owner {
			t.Fatalf("the row's owner is %s; want the tag's, %s", held, owner)
		}
	}

	t.Run("a current member of the tag's group", func(t *testing.T) {
		t.Parallel()
		r := newPolicyRig(t, policyRigOptions{groups: bothGroups()})
		r.Secrets.Put(appOwnedBy(createdApp, north))
		created(t, r, northOwners.member, north,
			func() { r.Groups.Set(northOwners.address, "somebody.else@example.com") },
			func() { r.Groups.Set(northOwners.address, northOwners.member) })
	})

	t.Run("the person the tag names, whose tag then moves", func(t *testing.T) {
		t.Parallel()
		r := newPolicyRig(t, policyRigOptions{groups: bothGroups()})
		tagged := func(owner string) func() { return func() { r.Secrets.Put(appOwnedBy(createdApp, owner)) } }
		tagged(policyOwner)()
		created(t, r, policyOwner, policyOwner, tagged(policyMember), tagged(policyOwner))

		// The secret is given to another person in the store, and the policy is read again.
		tagged(policyMember)()
		if err := r.Policy.Refresh(testwait.Context(t)); err != nil {
			t.Fatalf("load the policy after the tag moved: %v", err)
		}
		if held := r.ownerIn(t, createdApp); held != policyOwner {
			t.Fatalf("the row's owner became %s with the tag; want %s still", held, policyOwner)
		}
		permit := func(person string) policyfile.File {
			return policyFile("created/use", `permit (principal in Person::"`+person+`", action == Action::"use", resource in Credential::"`+
				createdApp+`") when { context.decision == "automatic" };`)
		}
		revision, _ := r.state(t)
		if answer := r.proposeOverAPI(t, policyMember, permit(policyMember)); answer.status != http.StatusForbidden || answer.code != "POLICY_NOT_ADMINISTERED" {
			t.Fatalf("a policy by the person of the new tag answered %d %s; want 403 POLICY_NOT_ADMINISTERED", answer.status, answer.code)
		}
		if now := r.putPolicy(t, policyOwner, permit(policyOwner)); now != revision+1 {
			t.Fatalf("the row's owner committed revision %d after the tag moved; want %d", now, revision+1)
		}
	})
}

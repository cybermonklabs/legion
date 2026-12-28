package policywrite

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

const (
	everythingID = "team/everything"

	forbidEverything = `forbid (principal, action == Action::"use", resource) when { context.session };`
)

// TestAPolicyWaitsForTheOwnerOfACredentialAddedSince: Ada writes a policy that names no resource while
// hers is the only credential, so her word is enough. Bob then adds one of his own, which the policy
// covers from that moment. To remove the policy, or to narrow it to her own credential, Ada now needs a
// permit to change Bob's and his approval. Each step is read with what the store holds, and the change
// applies once he has approved it.
//
// Its control is the source mutant policywrite-scope-from-stored-list, a build that reads what the
// policy covered on the day it was written.
func TestAPolicyWaitsForTheOwnerOfACredentialAddedSince(t *testing.T) {
	t.Parallel()
	const widgets = "WIDGETS_APP"
	for name, change := range map[string]policyfile.File{
		"a removal": {Format: policyfile.Format, Remove: policyfile.Remove{Policies: []string{everythingID}}},
		"a replacement that names one credential": policyFile(policyfile.Policy{ID: everythingID,
			Text: `forbid (principal, action == Action::"use", resource in Credential::"` + app + `") when { context.session };`}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows := appRows()
			rows.Credentials, rows.Policies = rows.Credentials[:1], rows.Policies[:1]
			r := newRig(t, rows)
			r.signIn(ada)
			alone := r.propose(ada, "api", policyFile(policyfile.Policy{ID: everythingID, Text: forbidEverything}))
			if len(alone.OwnersWaiting) != 0 {
				t.Fatalf("a policy over her own credential alone waits for %v", alone.OwnersWaiting)
			}
			r.confirm(alone)
			r.owners[widgets] = bob
			r.signIn(bob)
			r.confirm(r.propose(bob, "api", newCredential(widgets, bob)))

			r.signIn(ada)
			_, err := r.service.Propose(t.Context(), ada, "api", change)
			if refusal := refusalOf(t, name+" by one who may not change "+widgets, err); refusal.Code != "POLICY_NOT_ADMINISTERED" ||
				!slices.Contains(refusal.Items, "policy "+everythingID) {
				t.Fatalf("%s by one who may not change %s was refused %s %v; want POLICY_NOT_ADMINISTERED naming the policy", name, widgets, refusal.Code, refusal.Items)
			}

			r.signIn(bob)
			r.confirm(r.propose(bob, "api", policyFile(policyfile.Policy{ID: "team/widgets/ada-administers",
				Text: `permit (principal == Person::"` + ada + `", action == Action::"administer", resource in Credential::"` + widgets + `");`})))
			r.signIn(ada)
			waiting := r.propose(ada, "api", change)
			if !slices.Equal(waiting.OwnersWaiting, []string{bob}) {
				t.Fatalf("%s waits for %v; want %s, whose credential the policy covers now", name, waiting.OwnersWaiting, bob)
			}
			revisions, audits := r.counts()
			_, err = r.service.Confirm(t.Context(), waiting.ID, ada, waiting.ReportHash)
			if refusal := refusalOf(t, name+" confirmed before its approval", err); refusal.Code != "POLICY_OWNERS_WAITING" {
				t.Fatalf("%s confirmed before its approval was refused %s; want POLICY_OWNERS_WAITING", name, refusal.Code)
			}
			if nowRevisions, nowAudits := r.counts(); nowRevisions != revisions || nowAudits != audits {
				t.Fatalf("the refused confirmation left %d revisions and %d audit rows; want %d and %d", nowRevisions, nowAudits, revisions, audits)
			}

			r.signIn(bob)
			if err := r.service.Approve(t.Context(), waiting.ID, bob, waiting.ReportHash); err != nil {
				t.Fatalf("%s approves %s: %v", bob, name, err)
			}
			r.signIn(ada)
			r.confirm(waiting)
			if now, _ := r.counts(); now != revisions+1 {
				t.Fatalf("the approved change left %d revisions; want %d", now, revisions+1)
			}
		})
	}
}

// TestAChangeLeavesNoPolicyCoveringNothing: a change that takes away the one thing a policy names is
// refused by that policy, since nobody could change the policy again. The same change saves with the
// policy taken away too, and a policy that covers other credentials holds nothing up. The withheld
// floor does not either: no change may remove it, so it could never be taken away.
//
// Its control is the source mutant policywrite-stranded-policy-saved.
func TestAChangeLeavesNoPolicyCoveringNothing(t *testing.T) {
	t.Parallel()
	const administersTeam = "converted/" + team + "/administer"
	for _, row := range []struct {
		name         string
		change       policyfile.File
		item, reason string // the refusal, and "" for a change that saves
	}{
		{"a profile whose permit stays", policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Profiles: []string{profileName}}},
			"policy " + useID, ReasonPolicyCoversNothing},
		{"a permit moved to a profile that does not exist", policyFile(policyfile.Policy{ID: useID,
			Text: `permit (principal, action == Action::"use", resource == Profile::"GONE_APP.read") when { context.decision == "automatic" };`}),
			"policy " + useID, ReasonPolicyCoversNothing},
		{"a credential whose permit stays", policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Credentials: []string{team}}},
			"credential " + team, ReasonCredentialRowReferenced},
		{"a profile and its permit", policyfile.File{Format: policyfile.Format,
			Remove: policyfile.Remove{Profiles: []string{profileName}, Policies: []string{useID}}}, "", ""},
		{"a credential and its permit", policyfile.File{Format: policyfile.Format,
			Remove: policyfile.Remove{Credentials: []string{team}, Policies: []string{administersTeam}}}, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rows := caseRows(policyrev.CredentialAttributes{}, permitUseWhen("true"),
				policyrev.PolicyRow{ID: everythingID, Effect: "forbid", Credentials: []string{app, team}, Text: forbidEverything},
				policyrev.PolicyRow{ID: WithheldFloorID, Effect: "forbid", Credentials: []string{app, team},
					Text: `forbid (principal, action == Action::"use", resource) when { context.withheld };`})
			rows.Credentials[1].Attributes.Owner = ada
			r := newRig(t, rows)
			r.signIn(ada)
			if row.reason == "" {
				r.confirm(r.propose(ada, "api", row.change))
				return
			}
			requireProblem(t, row.name, refusalOf(t, row.name, mustRefuse(r, ada, row.change)), row.item, row.reason)
			r.wroteNothing(row.name)
		})
	}
}

// TestNobodyAdministersCiphersOwnAuthority: a policy on an action of Cipher itself is written by its
// conversion and by no person. Ada owns every credential there is. She may not write such a policy,
// under a new name or over one of her own, nor change, replace or remove the one the store holds. A
// policy that names one of those actions beside a credential's is refused her too, and so is one that
// names no action and no resource, since either would give her the same authority. A stored one holds up
// no other change of hers, and a policy that names her credential stays hers whatever action it names.
//
// Its controls are the source mutants policywrite-nobodys-policy-is-everybodys and
// policywrite-unscoped-action-is-access-alone.
func TestNobodyAdministersCiphersOwnAuthority(t *testing.T) {
	t.Parallel()
	const newID, onBroker = "team/authority", `resource == Broker::"cipher");`
	owned := func(t *testing.T, stored ...policyrev.PolicyRow) *rig {
		t.Helper()
		rows := caseRows(policyrev.CredentialAttributes{}, append(stored, permitUseWhen("true"))...)
		rows.Credentials[1].Attributes.Owner = ada
		r := newRig(t, rows)
		r.signIn(ada)
		return r
	}
	put := func(id, text string) policyfile.File { return policyFile(policyfile.Policy{ID: id, Text: text}) }
	refused := func(r *rig, what, id string, change policyfile.File) {
		r.t.Helper()
		refusal := refusalOf(r.t, what, mustRefuse(r, ada, change))
		if refusal.Status != http.StatusForbidden || refusal.Code != "POLICY_NOT_ADMINISTERED" || !slices.Equal(refusal.Items, []string{"policy " + id}) {
			r.t.Errorf("%s was refused %d %s %v with problems %+v; want 403 POLICY_NOT_ADMINISTERED naming the policy %s", what, refusal.Status, refusal.Code, refusal.Items, refusal.Problems, id)
		}
		r.wroteNothing(what)
	}
	for _, action := range []string{"introspect", "login", "enrol", "register", "operate", "connect"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			storedID, permit := "converted/cipher/"+action, `permit (principal, action == Action::"`+action+`", `
			r := owned(t, policyrev.PolicyRow{ID: storedID, Effect: "permit", Credentials: []string{},
				Text: `permit (principal in Service::"` + daemon + `", action == Action::"` + action + `", ` + onBroker})
			refused(r, "a new policy", newID, put(newID, permit+onBroker))
			refused(r, "a new policy that names no resource", newID, put(newID, permit+`resource);`))
			refused(r, "one over her own policy", useID, put(useID, permit+onBroker))
			refused(r, "a change of the stored one", storedID, put(storedID, permit+onBroker))
			refused(r, "a policy on her credential over the stored one", storedID, put(storedID, forbidUse+`context.session };`))
			refused(r, "a removal of the stored one", storedID, policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Policies: []string{storedID}}})

			r.confirm(r.propose(ada, "api", withoutUse()))
			if !r.holdsPolicy(storedID) {
				t.Errorf("a change of another policy took %s with it", storedID)
			}
		})
	}
	for _, row := range []struct {
		name, text string
		saves      bool
	}{
		{"an unscoped action on an unscoped resource is refused", `permit (principal, action, resource);`, false},
		{"an unscoped action on resource is Broker is refused", `permit (principal, action, resource is Broker);`, false},
		{"an unscoped action on resource in Broker is refused", `permit (principal, action, resource in Broker::"cipher");`, false},
		{"enrol and login on resource is Broker are refused", `permit (principal, action in [Action::"enrol", Action::"login"], resource is Broker);`, false},
		{"enrol and login on an unscoped resource are refused", `permit (principal, action in [Action::"enrol", Action::"login"], resource);`, false},
		{"enrol and use on an unscoped resource are refused", `permit (principal, action in [Action::"enrol", Action::"use"], resource);`, false},
		{"use on an unscoped resource is accepted for the owner of every credential", forbidEverything, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := owned(t)
			if row.saves {
				r.confirm(r.propose(ada, "api", put(newID, row.text)))
				return
			}
			refused(r, row.name, newID, put(newID, row.text))
		})
	}
	t.Run("an unscoped action on a credential is accepted for its owner", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, caseRows(policyrev.CredentialAttributes{}))
		r.signIn(ada)
		r.confirm(r.propose(ada, "api", put(newID, `forbid (principal, action, resource in Credential::"`+app+`") when { context.session };`)))
	})
}

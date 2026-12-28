package policywrite

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// The policies the strict validation is tried on: three the pinned validator must refuse in strict
// mode, and a valid floor and lifetime policy that must save.
const (
	// faultyAttribute names an attribute the schema does not declare on a Credential.
	faultyAttribute = `permit (principal, action == Action::"use", resource == Credential::"` + app + `") when { resource.secretValue == "anything" };`
	// faultyEntity names an entity type the schema does not declare.
	faultyEntity = `permit (principal == Robot::"one", action == Action::"use", resource == Credential::"` + app + `");`
	// faultyOptional reads an optional attribute of context.target with no has guard.
	faultyOptional = `permit (principal, action == Action::"use", resource == Credential::"` + app + `") when { context.target.host == "api.github.com" };`
	// validLifetime is a permit with a grant cap and the annotation that must match it.
	validLifetime = `@maxGrant("900s") permit (principal, action == Action::"use", resource == Credential::"` + app + `") when { context.decision == "automatic" && (!context.session && context.lifetime <= duration("900s")) };`
	// validFloor is a floor no permit lowers.
	validFloor = `forbid (principal, action == Action::"use", resource in Credential::"` + app + `") unless { context.decision == "person" };`
)

// TestCedarValidationRefusesFaultyPoliciesOnSaves tries the validation on actual saves: each of
// the three policies the strict validator must refuse is refused by a real Propose through the
// write path, with no revision and no audit row written. The control is in the same test and in
// the same store: the same file saved by a build with the Cedar validation dropped from the save
// path, which writes the row and moves the revision. So the refusal above is the validation's and
// not an earlier check's, and a build without it stores what the check must reject.
func TestCedarValidationRefusesFaultyPoliciesOnSaves(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"names an attribute the schema lacks":   faultyAttribute,
		"names an entity type the schema lacks": faultyEntity,
		"reads an unguarded optional attribute": faultyOptional,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, appRows())
			r.signIn(ada)
			id := "team/faulty"
			file := policyFile(policyfile.Policy{ID: id, Text: text})

			_, err := r.service.Propose(t.Context(), ada, "api", file)
			refusal := refusalOf(t, "a policy that "+name, err)
			if refusal.Code != "POLICY_INVALID" {
				t.Fatalf("a policy that %s was refused %s; want POLICY_INVALID", name, refusal.Code)
			}
			requireProblem(t, "a policy that "+name, refusal, "policy "+id, ReasonPolicyInvalid)
			r.wroteNothing("a policy that " + name)
			if r.holdsPolicy(id) {
				t.Fatalf("a policy that %s reached the policy store", name)
			}

			r.service.hooks.SkipCedarValidation = true
			change := r.propose(ada, "api", file)
			if head := r.confirm(change); head.Revision != 2 {
				t.Fatalf("the validation-removed build committed revision %d; want 2", head.Revision)
			}
			r.wrote("the validation-removed build's save", 2, 1)
			if !r.holdsPolicy(id) {
				t.Fatalf("the validation-removed build refused a policy that %s too, so the refusal above proves nothing about the validation", name)
			}
		})
	}
}

// TestValidFloorAndLifetimePolicySaves is the other half: the valid pair the validator must accept
// reaches the store, one revision and one audit row for each item.
func TestValidFloorAndLifetimePolicySaves(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	r.signIn(ada)
	change := r.propose(ada, "api", policyFile(
		policyfile.Policy{ID: "team/lifetime", Text: validLifetime},
		policyfile.Policy{ID: "team/floor", Text: validFloor}))
	head := r.confirm(change)
	if head.Revision != 2 {
		t.Fatalf("the valid pair committed revision %d; want 2", head.Revision)
	}
	r.wrote("the valid pair", 2, 2)
	for _, id := range []string{"team/lifetime", "team/floor"} {
		if !r.holdsPolicy(id) {
			t.Fatalf("the policy store holds no %s", id)
		}
	}
}

// TestTheSessionsPersonIsWhatCipherRecords proves the original caller: what Cipher acts on is the
// person the browser session holds, never a login the call carries. A call whose argument and
// session disagree is refused, another person's session cannot confirm, no session at all cannot,
// and the change that applies is attributed to the session's person.
func TestTheSessionsPersonIsWhatCipherRecords(t *testing.T) {
	t.Parallel()
	r := newRig(t, appRows())
	r.signIn(ada)
	change := r.propose(ada, "api", policyFile(policyfile.Policy{ID: "team/lifetime", Text: validLifetime}))

	_, err := r.service.Confirm(t.Context(), change.ID, bob, change.ReportHash)
	if refusal := refusalOf(t, "a confirm naming one person and signed in as another", err); refusal.Code != "POLICY_SESSION_LOGIN_DIFFERS" {
		t.Fatalf("a confirm naming %s under %s's session was refused %s; want POLICY_SESSION_LOGIN_DIFFERS", bob, ada, refusal.Code)
	}
	r.wroteNothing("a confirm whose argument and session disagree")

	r.signIn(bob)
	_, err = r.service.Confirm(t.Context(), change.ID, bob, change.ReportHash)
	if refusal := refusalOf(t, "another person's confirm", err); refusal.Code != "POLICY_NOT_AUTHOR" {
		t.Fatalf("%s's confirm of %s's change was refused %s; want POLICY_NOT_AUTHOR", bob, ada, refusal.Code)
	}
	r.wroteNothing("another person's confirm")

	r.acting = store.BrowserSessionRef{}
	_, err = r.service.Confirm(t.Context(), change.ID, ada, change.ReportHash)
	if refusal := refusalOf(t, "a confirm with no browser session", err); refusal.Code != "POLICY_BROWSER_SESSION_REQUIRED" {
		t.Fatalf("a confirm with no browser session was refused %s; want POLICY_BROWSER_SESSION_REQUIRED", refusal.Code)
	}
	r.wroteNothing("a confirm with no browser session")

	r.signIn(ada)
	r.confirm(change)
	r.wrote("the author's confirm", 2, 1)
	if actors := r.auditActors(); !slices.Equal(actors, []string{ada, "broker:conversion"}) {
		t.Fatalf("the audit names %v; want the change attributed to %s and the fixture to the conversion", actors, ada)
	}
}

// holdsPolicy reports whether the policy store holds a live row of id.
func (r *rig) holdsPolicy(id string) bool {
	r.t.Helper()
	var held bool
	if err := r.st.Pool.QueryRow(r.t.Context(),
		`select exists(select 1 from cedar_policies where id=$1 and removed_revision is null)`, id).Scan(&held); err != nil {
		r.t.Fatal(err)
	}
	return held
}

// TestProjectAttributeOnAccountActionsRefused refuses an authored policy on the account actions
// that reads a project fact: Cipher resolves none for the accounts that ask for one, so a policy
// that read one would be decided against facts nobody filled in. The control is in the same test:
// the same condition on a use policy saves, so the refusal is the action's and not the
// condition's.
func TestProjectAttributeOnAccountActionsRefused(t *testing.T) {
	t.Parallel()
	const id = "team/project-facts"
	for name, text := range map[string]string{
		"an app-operation policy reading the resource's project state": `permit (principal == Workload::"account:dispatch", action == Action::"app-operation", resource == Credential::"` + app + `") when { resource.projectState == "public" };`,
		"an app-field policy reading the principal's projects":         `permit (principal == Person::"` + ada + `", action == Action::"app-field", resource == Credential::"` + app + `") when { principal.projects.contains("INFRA") };`,
		"an administer policy reading the resource's project":          `permit (principal == Person::"` + ada + `", action == Action::"administer", resource == Credential::"` + app + `") when { resource.project == "INFRA" };`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, appRows())
			r.signIn(ada)
			_, err := r.service.Propose(t.Context(), ada, "api", policyFile(policyfile.Policy{ID: id, Text: text}))
			requireProblem(t, name, refusalOf(t, name, err), "policy "+id, ReasonProjectFactsUnresolved)
			r.wroteNothing(name)
		})
	}
	t.Run("the same condition on a use policy saves", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, appRows())
		r.signIn(ada)
		use := `permit (principal == Person::"` + ada + `", action == Action::"use", resource == Credential::"` + app + `") when { context.decision == "automatic" && resource.project == "INFRA" };`
		change := r.propose(ada, "api", policyFile(policyfile.Policy{ID: id, Text: use}))
		if head := r.confirm(change); head.Revision != 2 {
			t.Fatalf("a use policy reading the same project fact committed revision %d; want 2, so that the refusals above are the action's", head.Revision)
		}
		r.wrote("a use policy reading a project fact", 2, 1)
	})
}

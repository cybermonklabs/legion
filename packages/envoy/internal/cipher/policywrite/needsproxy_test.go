package policywrite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// The policies a raw profile is weighed against: one that limits a request by its repository,
// which a token held to a list of repositories is itself held to, and one that limits it by the
// method, which such a token is not.
const (
	byRepository = `permit (principal, action == Action::"use", resource == Credential::"` + app +
		`") when { context.target has repository && context.target.repository == GitHubRepository::"acme/widgets" };`
	byMethod = `permit (principal, action == Action::"use", resource == Credential::"` + app +
		`") when { context.target has method && context.target.method == "GET" };`
	// The same limit on the fixture's own raw profile alone, and as a rule on who may administer.
	byMethodOnOne   = `permit (principal, action == Action::"use", resource == Profile::"APP_RAW") when { context.target has method && context.target.method == "GET" };`
	administersByIt = `permit (principal, action == Action::"administer", resource == Credential::"` + app +
		`") when { context.target has method && context.target.method == "GET" };`
)

// rawScope is a GitHub block listing repositories, and one listing none.
func rawScope(repositories ...string) json.RawMessage {
	block := `{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"installations"`
	if len(repositories) > 0 {
		block += `,"repositories":["` + strings.Join(repositories, `","`) + `"]`
	}
	return json.RawMessage(block + "}")
}

// rawRow is a profile behind no proxy: its credential carries no proxy tag and the row names no
// kind, so its token is handed to the session.
func rawRow(name string, repositories ...string) policyrev.ProfileRow {
	return policyrev.ProfileRow{Name: name, Credential: app, GitHub: rawScope(repositories...)}
}

// rawRows is the fixture: Ada's credential with no proxy tag, one raw profile listing one
// repository, and the policy its argument names covering that credential.
func rawRows(policies ...policyrev.PolicyRow) policyrev.Rows {
	rows := appRows(policies...)
	rows.Profiles = []policyrev.ProfileRow{rawRow("APP_RAW", "acme/widgets")}
	return rows
}

func rawFile(rows ...policyrev.ProfileRow) policyfile.File {
	return policyfile.File{Format: policyfile.Format, Profiles: rows}
}

// TestARawProfileIsRefusedAPolicyItCannotBeHeldTo requires a profile behind no proxy to be refused
// where a policy covering it limits a request by a field its token is not held to, and accepted
// where the policy limits it by the repository and the profile lists its repositories. A token
// handed to the session is never decided request by request, so such a policy would limit
// nothing; GitHub holds the token to the listed repositories, so that one still decides.
//
// Its control is the set of accepted cases beside the refused ones: a build that refused every
// raw profile, or weighed none, fails one half or the other. The mutant
// policywrite-needs-proxy-live-policies-only asks the live policies alone, so a policy put in the
// same change is not seen.
func TestARawProfileIsRefusedAPolicyItCannotBeHeldTo(t *testing.T) {
	t.Parallel()
	repoPolicy := permitRow("team/by-repository", []string{app}, byRepository)
	methodPolicy := permitRow("team/by-method", []string{app}, byMethod)
	// The live row lists this repository already, so the same row again is no change and is refused before
	// this rule is asked. A stricter tier makes it an edit, and one that gives nobody more.
	narrower := rawRow("APP_RAW", "acme/widgets")
	narrower.Tier = policy.TierHuman
	for name, c := range map[string]struct {
		policies []policyrev.PolicyRow
		write    policyfile.File
		refused  bool
		field    string
	}{
		"one listed repository changed to all, under a policy that reads the repository": {
			[]policyrev.PolicyRow{repoPolicy}, rawFile(rawRow("APP_RAW")), true, "list the repositories"},
		"the same edit with no such policy": {
			nil, rawFile(rawRow("APP_RAW")), false, ""},
		"an edit that narrows, under a policy that reads the method": {
			[]policyrev.PolicyRow{methodPolicy}, rawFile(narrower), false, ""},
		"a new profile listing two repositories, under a policy that reads the repository": {
			[]policyrev.PolicyRow{repoPolicy}, rawFile(rawRow("APP_NEW", "acme/widgets", "acme/gadgets")), false, ""},
		"a new profile listing none, under a policy that reads the repository": {
			[]policyrev.PolicyRow{repoPolicy}, rawFile(rawRow("APP_NEW")), true, "list the repositories"},
		"a new profile listing one, under a policy that reads the method": {
			[]policyrev.PolicyRow{methodPolicy}, rawFile(rawRow("APP_NEW", "acme/widgets")), true, "method"},
		"the same, where the policy's stored list of credentials leaves this one out": {
			[]policyrev.PolicyRow{permitRow("team/by-method", nil, byMethod)}, rawFile(rawRow("APP_NEW", "acme/widgets")), true, "method"},
		"a new profile, under a policy that reads the method of another profile of the App": {
			[]policyrev.PolicyRow{permitRow("team/by-method", []string{app}, byMethodOnOne)}, rawFile(rawRow("APP_NEW", "acme/widgets")), false, ""},
		"a new profile, under a policy on another action that reads the method": {
			[]policyrev.PolicyRow{permitRow("team/administers", []string{app}, administersByIt)}, rawFile(rawRow("APP_NEW", "acme/widgets")), false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rawRows(c.policies...))
			r.signIn(ada)
			if !c.refused {
				change := r.propose(ada, "api", c.write)
				if head := r.confirm(change); head.Revision != 2 {
					t.Fatalf("%s committed revision %d; want 2", name, head.Revision)
				}
				return
			}
			_, err := r.service.Propose(t.Context(), ada, "api", c.write)
			refusal := refusalOf(t, name, err)
			requireProblem(t, name, refusal, "profile "+c.write.Profiles[0].Name, ReasonProfileNeedsProxy)
			named := false
			for _, p := range refusal.Problems {
				if p.Reason == ReasonProfileNeedsProxy && strings.Contains(p.Detail, c.field) {
					named = true
				}
			}
			if !named {
				t.Errorf("the refusal does not say %q: %+v", c.field, refusal.Problems)
			}
			r.wroteNothing(name)
		})
	}
}

// TestAPolicyPutInTheSameChangeCounts requires a raw profile and the policy that cannot hold it,
// written together, to be refused together: the rule asks the policies of the revision the change
// leaves, not only those the store already holds.
func TestAPolicyPutInTheSameChangeCounts(t *testing.T) {
	t.Parallel()
	r := newRig(t, rawRows())
	r.signIn(ada)
	together := rawFile(rawRow("APP_NEW"))
	together.Policies = []policyfile.Policy{{ID: "team/by-repository", Text: byRepository}}
	_, err := r.service.Propose(t.Context(), ada, "api", together)
	requireProblem(t, "a raw profile and its policy written together",
		refusalOf(t, "a raw profile and its policy written together", err), "profile APP_NEW", ReasonProfileNeedsProxy)
	r.wroteNothing("a raw profile and its policy written together")
}

// TestAPolicyOverAnExistingRawProfileIsAccepted requires a policy written over a raw profile that
// the change leaves alone to be accepted: the rule weighs profiles a change writes, and a live
// raw profile keeps working.
func TestAPolicyOverAnExistingRawProfileIsAccepted(t *testing.T) {
	t.Parallel()
	r := newRig(t, rawRows())
	r.signIn(ada)
	change := r.propose(ada, "api", policyFile(policyfile.Policy{ID: "team/by-method", Text: byMethod}))
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("a policy written over a live raw profile committed revision %d; want 2", head.Revision)
	}
	r.wrote("a policy over a live raw profile", 2, 1)
}

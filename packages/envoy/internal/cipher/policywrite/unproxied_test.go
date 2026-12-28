package policywrite

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

const (
	bareProfile    = "APP_BARE"
	proxiedProfile = "APP_PROXIED"
	// methodPolicy reads a request's method, which Cipher reads for a profile it carries the
	// requests of and never for one whose token it handed over.
	methodPolicy = `permit (principal, action == Action::"use", resource in Credential::"` + app +
		`") when { context.target has method && context.target.method == "GET" };`
	// repositoryPolicy reads a repository, which a grant of a profile that lists its repositories
	// is decided at, and which holds nothing for a profile that lists none.
	repositoryPolicy = `permit (principal, action == Action::"use", resource in Credential::"` + app +
		`") when { context.target has repository && context.target.repository == GitHubRepository::"acme/widgets" };`
	// teamPolicy covers the other App's credential and no profile of this one.
	teamPolicy = `permit (principal, action == Action::"use", resource in Credential::"` + team +
		`") when { context.target has method && context.target.method == "GET" };`
	// administerPolicy reads a request and decides no token: it says who may change the
	// credential's own policies, which no token of any profile is held to.
	administerPolicy = `permit (principal == Person::"` + ada + `", action == Action::"administer", resource in Credential::"` + app +
		`") when { context.target has method && context.target.method == "GET" };`
	// fieldPolicy hands a proxied profile's token to one person through the old github_app field.
	fieldPolicy = `permit (principal in Person::"` + ada + `", action == Action::"app-field", resource == Credential::"` + app + `");`
)

// bareRow is a profile behind no kind: Cipher hands its token to the session.
func bareRow(name, github string) policyrev.ProfileRow {
	return policyrev.ProfileRow{Name: name, Credential: app, GitHub: json.RawMessage(github)}
}

// proxiedRow is the same profile behind the github kind, whose requests Cipher carries.
func proxiedRow(name, github string) policyrev.ProfileRow {
	return policyrev.ProfileRow{Name: name, Credential: app, GitHub: json.RawMessage(github), ProxyKind: "github"}
}

// unproxiedOf is the unproxied member of the report one proposal carries. The author must
// administer what the file writes, so a file on the eng group's credential is proposed by a
// member of it and not by Ada, who administers none of it.
func unproxiedOf(t *testing.T, r *rig, author string, file policyfile.File) []unproxiedProfile {
	t.Helper()
	r.signIn(author)
	return r.reportOf(r.propose(author, "api", file)).UnproxiedProfiles
}

// unproxiedEntry is the one entry for name, and fails the test where the report holds none.
func unproxiedEntry(t *testing.T, entries []unproxiedProfile, name string) unproxiedProfile {
	t.Helper()
	for _, entry := range entries {
		if entry.Profile == name {
			return entry
		}
	}
	t.Fatalf("the report holds no unproxied entry for %s: %+v", name, entries)
	return unproxiedProfile{}
}

func unproxiedHolds(entries []unproxiedProfile, name string) bool {
	return slices.ContainsFunc(entries, func(e unproxiedProfile) bool { return e.Profile == name })
}

// policyOf is a change that writes one policy.
func policyOf(id, text string) policyfile.File {
	return policyFile(policyfile.Policy{ID: id, Text: text})
}

// TestUnproxiedProfilesNameWhatAPolicyCannotHold is the report an owner reads before they take a
// policy on a whole App for a limit on every profile of it. The change is accepted: one profile
// of the App already hands its token over, and refusing the policy for that would stop the owner
// limiting the profile they can limit.
//
// The two cases are each other's control. A build that left the entry out fails the first, where
// the profile behind no kind must be listed with the policy that cannot hold it; a build that
// listed every profile fails the second, where the profile behind the github kind must be in no
// entry, since Cipher carries its requests and the policy holds exactly what it says.
func TestUnproxiedProfilesNameWhatAPolicyCannotHold(t *testing.T) {
	t.Parallel()
	r := scopeRig(t, bareRow(bareProfile, everyRepo), proxiedRow(proxiedProfile, everyRepo))
	entries := unproxiedOf(t, r, ada, policyOf("team/get-only", methodPolicy))

	entry := unproxiedEntry(t, entries, bareProfile)
	if entry.Credential != app || entry.Scope == nil || entry.ScopeUnread != "" {
		t.Fatalf("the entry for a profile that hands its token over is %+v; want its credential and the scope of its token", entry)
	}
	if entry.Scope.Kind != nil || entry.Scope.Placement == "" {
		t.Fatalf("the entry's scope names a kind for a profile behind none: %+v", entry.Scope)
	}
	if len(entry.NotEnforced) != 1 || entry.NotEnforced[0].Policy != "team/get-only" ||
		!slices.Equal(entry.NotEnforced[0].Fields, []string{"method"}) {
		t.Fatalf("the entry names %+v as not enforced; want the one policy and the method it reads", entry.NotEnforced)
	}
	if unproxiedHolds(entries, proxiedProfile) {
		t.Fatalf("a profile behind the github kind is listed as handing its token over: %+v", entries)
	}
}

// TestUnproxiedProfilesHoldARepositoryOnlyWhereItIsListed pins the one field whose answer is not
// the same for every profile: a grant of a profile that lists its repositories is decided at each
// of them and the minted token reaches no other, so a repository condition holds; with no list the
// token reaches every repository of the installation and the condition holds nothing.
func TestUnproxiedProfilesHoldARepositoryOnlyWhereItIsListed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		github string
		fields []string
	}{
		"a profile that lists its repositories": {oneRepo, nil},
		"a profile that lists none":             {everyRepo, []string{"repository"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := scopeRig(t, bareRow(bareProfile, c.github))
			entries := unproxiedOf(t, r, ada, policyOf("team/widgets-only", repositoryPolicy))
			entry := unproxiedEntry(t, entries, bareProfile)
			if c.fields == nil {
				if len(entry.NotEnforced) != 0 {
					t.Fatalf("a repository condition is reported as holding nothing for a profile that lists its repositories: %+v", entry.NotEnforced)
				}
				return
			}
			if len(entry.NotEnforced) != 1 || !slices.Equal(entry.NotEnforced[0].Fields, c.fields) {
				t.Fatalf("the entry names %+v as not enforced; want the repository it cannot hold", entry.NotEnforced)
			}
		})
	}
}

// TestUnproxiedProfilesListNothingOfAnotherApp holds the member to the change: a policy on one
// App says nothing about another's profiles, and a report that listed them would teach its reader
// to pass over the section.
func TestUnproxiedProfilesListNothingOfAnotherApp(t *testing.T) {
	t.Parallel()
	r := scopeRig(t, bareRow(bareProfile, everyRepo))
	if entries := unproxiedOf(t, r, carol, policyOf("team/other-app", teamPolicy)); len(entries) != 0 {
		t.Fatalf("a change to %s lists %+v; want nothing of %s", team, entries, app)
	}
	// The control: the same profile under a policy of its own App is listed, so the case above
	// cannot pass on a build that lists nothing at all.
	if entries := unproxiedOf(t, r, ada, policyOf("team/get-only", methodPolicy)); !unproxiedHolds(entries, bareProfile) {
		t.Fatalf("a policy of %s lists none of its profiles: %+v", app, entries)
	}
}

// TestUnproxiedProfilesMoveTheReportHash holds the member inside the hash the author confirms
// with: a change whose only difference is which profiles hand their tokens over is a change the
// person confirming must be shown again.
func TestUnproxiedProfilesMoveTheReportHash(t *testing.T) {
	t.Parallel()
	bare := scopeRig(t, bareRow(bareProfile, everyRepo))
	proxied := scopeRig(t, proxiedRow(bareProfile, everyRepo))
	file := policyOf("team/get-only", methodPolicy)
	withEntry, withNone := bare.propose(ada, "api", file), proxied.propose(ada, "api", file)
	if !unproxiedHolds(bare.reportOf(withEntry).UnproxiedProfiles, bareProfile) ||
		len(proxied.reportOf(withNone).UnproxiedProfiles) != 0 {
		t.Fatalf("the two rigs do not differ in the member, so this test says nothing about the hash")
	}
	if withEntry.ReportHash == withNone.ReportHash {
		t.Fatalf("two reports that differ only in which profiles hand their tokens over hash the same: %s", withEntry.ReportHash)
	}
}

// TestUnproxiedProfilesListOnlyPoliciesThatDecideTokens holds the member to the policies that
// limit a token at all. A policy on administer reads a request in the same words as one on use,
// and limits no token of any profile, so naming it as a limit Cipher cannot hold would name a
// limit it never was. The control is the same profile under a use policy, which must be listed,
// so this cannot pass on a build that lists nothing.
func TestUnproxiedProfilesListOnlyPoliciesThatDecideTokens(t *testing.T) {
	t.Parallel()
	r := scopeRig(t, bareRow(bareProfile, everyRepo))
	entries := unproxiedOf(t, r, ada, policyOf("team/who-administers", administerPolicy))
	for _, entry := range entries {
		if len(entry.NotEnforced) != 0 {
			t.Fatalf("a policy that decides no token is named as a limit Cipher cannot hold: %+v", entry.NotEnforced)
		}
	}
	if entries := unproxiedOf(t, r, ada, policyOf("team/get-only", methodPolicy)); len(unproxiedEntry(t, entries, bareProfile).NotEnforced) != 1 {
		t.Fatalf("a use policy that reads a request is named by no entry: %+v", entries)
	}
}

// TestUnproxiedProfilesNameTheGitHubAppField lists a profile that stands behind a proxy and whose
// token still leaves, through the old github_app field, and says for whom. The control is the
// same proxied profile with no app-field permit, which must be in no entry at all, so this cannot
// pass on a build that lists every proxied profile.
func TestUnproxiedProfilesNameTheGitHubAppField(t *testing.T) {
	t.Parallel()
	r := scopeRig(t, proxiedRow(proxiedProfile, everyRepo))
	file := policyFile(
		policyfile.Policy{ID: "converted/" + app + "/app-field/owner", Text: fieldPolicy},
		policyfile.Policy{ID: "team/get-only", Text: methodPolicy})
	entry := unproxiedEntry(t, unproxiedOf(t, r, ada, file), proxiedProfile)
	want := []string{"through the github_app field, for Person " + ada}
	if !slices.Equal(entry.HandedOver, want) {
		t.Fatalf("the entry says its token leaves by %q; want %q", entry.HandedOver, want)
	}
	if len(entry.NotEnforced) != 1 || entry.NotEnforced[0].Policy != "team/get-only" ||
		!slices.Equal(entry.NotEnforced[0].Fields, []string{"method"}) {
		t.Fatalf("the entry names %+v as not enforced; want the method the use policy reads", entry.NotEnforced)
	}

	if entries := unproxiedOf(t, r, ada, policyOf("team/get-only", methodPolicy)); len(entries) != 0 {
		t.Fatalf("a proxied profile with no app-field permit is listed: %+v", entries)
	}
}

// TestUnproxiedProfilesNameBothWaysOut holds a profile that leaves by both ways to both lines: a
// reader who put it behind a proxy and left the app-field permit standing has changed less than
// they think, and one line would hide the half that did not change.
func TestUnproxiedProfilesNameBothWaysOut(t *testing.T) {
	t.Parallel()
	r := scopeRig(t, bareRow(bareProfile, everyRepo))
	file := policyFile(policyfile.Policy{ID: "converted/" + app + "/app-field/owner", Text: fieldPolicy})
	entry := unproxiedEntry(t, unproxiedOf(t, r, ada, file), bareProfile)
	want := []string{"no proxy kind stands in front of it, so the session holds its token", "through the github_app field, for Person " + ada}
	if !slices.Equal(entry.HandedOver, want) {
		t.Fatalf("a profile that leaves by both ways says %q; want both of %q", entry.HandedOver, want)
	}
}

// TestUnproxiedProfilesHoldARepositoryThroughTheField pins the one field whose answer the field
// shares with a profile behind no proxy: use and app-field are both asked at each listed
// repository, so a repository condition holds there, and holds nothing where the profile lists
// none.
func TestUnproxiedProfilesHoldARepositoryThroughTheField(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		github string
		fields []string
	}{
		"a profile that lists its repositories": {oneRepo, nil},
		"a profile that lists none":             {everyRepo, []string{"repository"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := scopeRig(t, proxiedRow(proxiedProfile, c.github))
			file := policyFile(
				policyfile.Policy{ID: "converted/" + app + "/app-field/owner", Text: fieldPolicy},
				policyfile.Policy{ID: "team/widgets-only", Text: repositoryPolicy})
			entry := unproxiedEntry(t, unproxiedOf(t, r, ada, file), proxiedProfile)
			if c.fields == nil {
				if len(entry.NotEnforced) != 0 {
					t.Fatalf("a repository condition is reported as holding nothing for a profile that lists its repositories: %+v", entry.NotEnforced)
				}
				return
			}
			if len(entry.NotEnforced) != 1 || !slices.Equal(entry.NotEnforced[0].Fields, c.fields) {
				t.Fatalf("the entry names %+v as not enforced; want the repository it cannot hold", entry.NotEnforced)
			}
		})
	}
}

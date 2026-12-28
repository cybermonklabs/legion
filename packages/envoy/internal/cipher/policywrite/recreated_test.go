package policywrite

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// bareRowOf is a profile of credential behind no proxy kind, so its grant hands the token out.
func bareRowOf(name, credential string) policyrev.ProfileRow {
	return policyrev.ProfileRow{Name: name, Credential: credential, GitHub: json.RawMessage(githubScope)}
}

func removeProfile(name string) policyfile.File {
	return policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Profiles: []string{name}}}
}

// TestARemovedProfileComesBackBehindItsProxy: one change may not take the proxy off a profile, and
// neither may two. Its owner removes it and confirms, and the same name with no kind is refused, also
// after it came back behind its proxy and was removed once more.
//
// Its control is the mutant policywrite-forgets-removed-rows.
func TestARemovedProfileComesBackBehindItsProxy(t *testing.T) {
	t.Parallel()
	const name = "APP_SECOND"
	proxied := kindRow(t, name, app, appHost)
	r := rigWithKinds(t, hostRows(t, proxied))
	r.signIn(ada)
	refuseBare := func(when string) {
		t.Helper()
		revisions, audits := r.counts()
		_, err := r.service.Propose(t.Context(), ada, "api", profilePut(bareRowOf(name, app)))
		requireProblem(t, when, refusalOf(t, when, err), "profile "+name, ReasonPrivateKindRemoved)
		if _, held := r.liveProfile(name); held {
			t.Fatalf("%s: %s is live", when, name)
		}
		if nowRevisions, nowAudits := r.counts(); nowRevisions != revisions || nowAudits != audits {
			t.Fatalf("%s: %d revisions and %d audit rows; want the %d and %d there were", when, nowRevisions, nowAudits, revisions, audits)
		}
	}

	r.confirm(r.propose(ada, "api", removeProfile(name)))
	refuseBare("bare after its removal")

	r.confirm(r.propose(ada, "api", profilePut(proxied)))
	if row, held := r.liveProfile(name); !held || row.ProxyKind != proxied.ProxyKind {
		t.Fatalf("%s came back as %+v (live %t); want it behind %s", name, row, held, proxied.ProxyKind)
	}
	r.confirm(r.propose(ada, "api", removeProfile(name)))
	refuseBare("bare after its second removal")
}

// TestARemovedNameSaysNothingOfAnotherProfile is the other side: a profile that was behind no kind
// comes back behind none, and a name that another credential held behind a proxy is free.
func TestARemovedNameSaysNothingOfAnotherProfile(t *testing.T) {
	t.Parallel()
	const wasBare, wasTeams = "APP_OPEN", "SHARED_READ"
	rows := hostRows(t, bareRowOf(wasBare, app), kindRow(t, wasTeams, team, teamHost))
	rows.Policies = append(rows.Policies, bobAdministers(team))
	r := rigWithKinds(t, rows)

	// Carol is a member of the group that owns the team's App, so her removal waits for nobody.
	r.signIn(carol)
	r.confirm(r.propose(carol, "api", removeProfile(wasTeams)))
	r.signIn(ada)
	r.confirm(r.propose(ada, "api", removeProfile(wasBare)))
	for _, name := range []string{wasBare, wasTeams} {
		r.confirm(r.propose(ada, "api", profilePut(bareRowOf(name, app))))
		if row, held := r.liveProfile(name); !held || row.Credential != app || row.ProxyKind != "" {
			t.Fatalf("%s is %+v (live %t); want a profile of %s behind no kind", name, row, held, app)
		}
	}
}

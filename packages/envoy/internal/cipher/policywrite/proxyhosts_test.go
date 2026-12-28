package policywrite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

const (
	appHost   = "api.github.com"
	teamHost  = "api.example.com"
	extraHost = "api.extra.com"
)

// kindRow is a profile of credential behind a proxy kind of its own, on hosts.
func kindRow(t *testing.T, name, credential string, hosts ...string) policyrev.ProfileRow {
	t.Helper()
	raw, err := policyrev.EncodePrivateKind(proxyrules.Kind{Name: policyrev.PrivateKindName(name),
		Ways: []string{proxyrules.WayMint}, Hosts: hosts})
	if err != nil {
		t.Fatal(err)
	}
	return policyrev.ProfileRow{Name: name, Credential: credential, GitHub: json.RawMessage(githubScope),
		ProxyKind: policyrev.PrivateKindName(name), PrivateKind: raw}
}

// hostRows is the fixture: Ada's credential bound to one host, the eng group's to another.
func hostRows(t *testing.T, extra ...policyrev.ProfileRow) policyrev.Rows {
	t.Helper()
	rows := appRows()
	rows.Profiles = append([]policyrev.ProfileRow{
		kindRow(t, "APP_READ", app, appHost),
		kindRow(t, "TEAM_READ", team, teamHost),
	}, extra...)
	return rows
}

// TestAHostOfAnotherCredentialIsRefused requires a profile of one credential to be refused a host
// that only another credential's profiles bind. Where the proxy decrypts a host it holds that
// credential's token for it, so without this one App's owner writes another App's host into their
// own kind and the broker sends their token there.
//
// Its controls are the two mutants beside it: policywrite-hosts-from-every-credential, which
// weighs the hosts every credential binds, and policywrite-hosts-from-the-change, which weighs
// the rows the change leaves, so a row approves its own host.
func TestAHostOfAnotherCredentialIsRefused(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, hostRows(t))
	r.signIn(ada)
	_, err := r.service.Propose(t.Context(), ada, "api",
		profilePut(kindRow(t, "APP_OTHER", app, teamHost)))
	refusal := refusalOf(t, "a profile of one credential on another's host", err)
	requireProblem(t, "a profile of one credential on another's host", refusal, "profile APP_OTHER", ReasonProxyHostNotApproved)
	named := false
	for _, p := range refusal.Problems {
		if strings.Contains(p.Detail, teamHost) && strings.Contains(p.Detail, app) {
			named = true
		}
	}
	if !named {
		t.Errorf("the refusal names neither the host nor the credential: %+v", refusal.Problems)
	}
	r.wroteNothing("a profile of one credential on another's host")
}

// TestAHostTheCredentialAlreadyBindsIsAccepted is the other side: the same profile, on a host
// another live profile of its own credential binds, saves. Without it a build that refused every
// host would pass the test above.
func TestAHostTheCredentialAlreadyBindsIsAccepted(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, hostRows(t))
	r.signIn(ada)
	change := r.propose(ada, "api", profilePut(kindRow(t, "APP_OTHER", app, appHost)))
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("a profile on a host its own credential binds committed revision %d; want 2", head.Revision)
	}
	r.wrote("a profile on a host its own credential binds", 2, 1)
}

// TestARowThatNamesNoKindIsWeighed: a stage that ran before the profile stage would weigh a row
// naming no kind before the kind of its credential's tag is written in, and the row would reach
// the revision with that kind's hosts unweighed. The row is weighed in the form the store would
// hold it, so a tag naming a kind no live profile of the credential is behind is refused like any
// other host.
func TestARowThatNamesNoKindIsWeighed(t *testing.T) {
	t.Parallel()
	rows := hostRows(t)
	for i := range rows.Credentials {
		if rows.Credentials[i].Name == app {
			rows.Credentials[i].Attributes.Legacy["proxy"] = "github"
		}
	}
	// The fixture's own kind must bind a host, or a refusal below would prove nothing.
	declared := profileKinds(t).Kinds()
	bound := false
	for _, kind := range declared {
		if kind.Name == "github" && len(kind.Hosts) > 0 {
			bound = true
		}
	}
	if !bound {
		t.Fatal("the declared github kind binds no host, so this test cannot tell a refusal from an empty set")
	}
	r := rigWithKinds(t, rows)
	r.signIn(ada)
	bare := policyrev.ProfileRow{Name: "APP_BARE", Credential: app, GitHub: json.RawMessage(githubScope)}
	_, err := r.service.Propose(t.Context(), ada, "api", policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{bare}})
	requireProblem(t, "a row that names no kind under a tagged credential",
		refusalOf(t, "a row that names no kind under a tagged credential", err), "profile APP_BARE", ReasonProxyHostNotApproved)
	r.wroteNothing("a row that names no kind under a tagged credential")
}

// TestAHostStaysRemoved requires a host that no live profile of the credential binds any longer
// to stay gone: its owner removes the one profile that bound it, confirms, and the same row,
// exactly as it was, is refused.
func TestAHostStaysRemoved(t *testing.T) {
	t.Parallel()
	only := kindRow(t, "APP_EXTRA", app, extraHost)
	r := rigWithKinds(t, hostRows(t, only))
	r.signIn(ada)
	removal := policyfile.File{Format: policyfile.Format, Remove: policyfile.Remove{Profiles: []string{only.Name}}}
	change := r.propose(ada, "api", removal)
	if head := r.confirm(change); head.Revision != 2 {
		t.Fatalf("the removal committed revision %d; want 2", head.Revision)
	}
	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(only))
	requireProblem(t, "the removed profile proposed again",
		refusalOf(t, "the removed profile proposed again", err), "profile "+only.Name, ReasonProxyHostNotApproved)
	if _, held := r.liveProfile(only.Name); held {
		t.Fatalf("%s is live again", only.Name)
	}
}

// TestAnUnreadableKindIsRefused requires a kind nobody can resolve to be a refusal and not a row
// passed over: this is the one stage that says where a credential may be sent, and a kind it
// cannot read is a kind it cannot weigh.
func TestAnUnreadableKindIsRefused(t *testing.T) {
	t.Parallel()
	r := rigWithKinds(t, hostRows(t))
	r.signIn(ada)
	borrowed := kindRow(t, "APP_OTHER", app, appHost)
	borrowed.ProxyKind = policyrev.PrivateKindName("APP_READ")
	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(borrowed))
	refusal := refusalOf(t, "a profile whose kind cannot be read", err)
	if refusal.Code != "POLICY_INVALID" {
		t.Fatalf("a profile whose kind cannot be read was refused %s; want POLICY_INVALID", refusal.Code)
	}
}

package policywrite

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

const (
	scopeName      = "APP_READ"
	twoRepos       = `{"accounts":["acme"],"repositories":["acme/gadgets","acme/widgets"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
	oneRepo        = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
	everyRepo      = `{"accounts":["acme"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
	raisedContents = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"write","metadata":"read"},"value":"installations"}`
	// reordered writes the same scope as oneRepo with its keys in another order.
	reordered = `{"value":"installations","permissions":{"metadata":"read","contents":"read"},"repositories":["acme/widgets"],"accounts":["acme"]}`
)

// scopeRow is a profile of Ada's credential with one GitHub scope, behind no proxy.
func scopeRow(name, scope string) policyrev.ProfileRow {
	return policyrev.ProfileRow{Name: name, Credential: app, GitHub: json.RawMessage(scope)}
}

// scopeRig is the write path over one profile of Ada's credential, which carries no proxy tag.
func scopeRig(t *testing.T, rows ...policyrev.ProfileRow) *rig {
	t.Helper()
	base := appRows()
	base.Profiles = rows
	r := rigWithKinds(t, base)
	r.signIn(ada)
	return r
}

// scopesOf is the scope member of the report one proposal carries.
func scopesOf(t *testing.T, r *rig, file policyfile.File) []profileScope {
	t.Helper()
	return r.reportOf(r.propose(ada, "api", file)).ProfileScopes
}

// entryOf is the one entry for name, and fails the test where the report holds none.
func entryOf(t *testing.T, scopes []profileScope, name string) profileScope {
	t.Helper()
	for _, entry := range scopes {
		if entry.Profile == name {
			return entry
		}
	}
	t.Fatalf("the report holds no scope entry for %s: %+v", name, scopes)
	return profileScope{}
}

// TestProfileScopesNamesWhatAChangeReaches requires an entry for each profile whose effective
// scope the change moves, with what grew named, and no entry at all for a profile written with
// the same meaning. The last two cases are the ones a report must never get wrong: a narrower
// profile is an entry with nothing in its wider list, and a profile rewritten with its keys in
// another order is no entry.
func TestProfileScopesNamesWhatAChangeReaches(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before, after string
		wider         []string
		entry         bool
	}{
		"a repositories list removed": {oneRepo, everyRepo,
			[]string{"its repositories list is removed: every repository of the installation is reachable"}, true},
		"a permission raised": {oneRepo, raisedContents,
			[]string{"the permission contents is raised from read to write"}, true},
		"a narrower profile":           {twoRepos, oneRepo, []string{}, true},
		"the same scope written again": {oneRepo, reordered, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := scopeRig(t, scopeRow(scopeName, c.before))
			// A second profile changes in every case, so a report with no entry at all would not
			// pass the cases that want none.
			file := policyfile.File{Format: policyfile.Format, Profiles: []policyrev.ProfileRow{
				scopeRow(scopeName, c.after), scopeRow("APP_OTHER", everyRepo)}}
			scopes := scopesOf(t, r, file)
			if !c.entry {
				for _, entry := range scopes {
					if entry.Profile == scopeName {
						t.Fatalf("the report holds an entry for a profile written with the same meaning: %+v", entry)
					}
				}
				entryOf(t, scopes, "APP_OTHER")
				return
			}
			entry := entryOf(t, scopes, scopeName)
			if !slices.Equal(entry.Wider, c.wider) {
				t.Fatalf("wider = %v; want %v", entry.Wider, c.wider)
			}
			if entry.Credential != app || entry.Before == nil || entry.After == nil {
				t.Fatalf("the entry is %+v; want both sides read and the credential named", entry)
			}
		})
	}
}

// TestProfileScopesReadsTheProxyKind requires a host added to a profile's own proxy kind to be
// named, and an allow that becomes no allow at all, from rows and from nothing, to be named as
// any method and path.
func TestProfileScopesReadsTheProxyKind(t *testing.T) {
	t.Parallel()
	kindOf := func(hosts []string, allow []proxyrules.Allow) json.RawMessage {
		t.Helper()
		raw, err := policyrev.EncodePrivateKind(proxyrules.Kind{Name: policyrev.PrivateKindName(scopeName),
			Ways: []string{proxyrules.WayMint}, Hosts: hosts, Allow: allow})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	own := func(hosts []string, allow []proxyrules.Allow) policyrev.ProfileRow {
		row := scopeRow(scopeName, oneRepo)
		row.ProxyKind = policyrev.PrivateKindName(scopeName)
		row.PrivateKind = kindOf(hosts, allow)
		return row
	}
	rows := []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/"}}
	// A second live profile of the same credential, bound to both hosts. A profile may bind only
	// a host that a live profile of its credential binds already, so without this the change
	// below is refused and the report could never show a host added.
	companion := func(name string, hosts []string) policyrev.ProfileRow {
		t.Helper()
		raw, err := policyrev.EncodePrivateKind(proxyrules.Kind{Name: policyrev.PrivateKindName(name),
			Ways: []string{proxyrules.WayMint}, Hosts: hosts})
		if err != nil {
			t.Fatal(err)
		}
		row := scopeRow(name, oneRepo)
		row.ProxyKind, row.PrivateKind = policyrev.PrivateKindName(name), raw
		return row
	}
	for name, c := range map[string]struct {
		before, after policyrev.ProfileRow
		want          string
	}{
		"a host added to its own kind": {own([]string{"api.github.com"}, rows),
			own([]string{"api.github.com", "api.example.com"}, rows), "the host api.example.com is added"},
		"an allow of rows that becomes none": {own([]string{"api.github.com"}, rows),
			own([]string{"api.github.com"}, nil), "its proxy kind allows any method and path"},
		"an allow of nothing that becomes none": {own([]string{"api.github.com"}, []proxyrules.Allow{}),
			own([]string{"api.github.com"}, nil), "its proxy kind allows any method and path"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := scopeRig(t, c.before, companion("APP_BOTH_HOSTS", []string{"api.github.com", "api.example.com"}))
			entry := entryOf(t, scopesOf(t, r, policyfile.File{Format: policyfile.Format,
				Profiles: []policyrev.ProfileRow{c.after}}), scopeName)
			if !slices.Contains(entry.Wider, c.want) {
				t.Fatalf("wider = %v; want it to name %q", entry.Wider, c.want)
			}
		})
	}
}

// TestACredentialEditIsReportedForItsProfiles requires an edit of a credential row to report the
// scope of the profiles it really moves, and of no others. Its tier is inherited by a profile
// whose row names none, so lowering it widens that profile and not the one with a tier of its
// own. Its accounts are not: what a token is minted for is the profile's own list, which the
// credential's only has to hold (requests' target, the GitHub mint).
func TestACredentialEditIsReportedForItsProfiles(t *testing.T) {
	t.Parallel()
	inherits, ownTier := scopeRow("APP_INHERITS", oneRepo), scopeRow("APP_OWN_TIER", oneRepo)
	ownTier.Tier = "human"
	credentialAt := func(tier string, accounts []string) policyfile.File {
		edit := newCredential(app, ada)
		edit.Credentials[0].StoreID = "secrets/github-app"
		edit.Credentials[0].Attributes.Tier = tier
		edit.Credentials[0].Attributes.Accounts = accounts
		edit.Credentials[0].Attributes.Legacy = map[string]string{"type": "github-app"}
		return edit
	}
	t.Run("its tier moves the profile that inherits it", func(t *testing.T) {
		t.Parallel()
		base := appRows()
		for i := range base.Credentials {
			if base.Credentials[i].Name == app {
				base.Credentials[i].Attributes.Tier = "human"
			}
		}
		base.Profiles = []policyrev.ProfileRow{inherits, ownTier}
		r := rigWithKinds(t, base)
		r.signIn(ada)
		scopes := scopesOf(t, r, credentialAt("agent", []string{"acme"}))
		entry := entryOf(t, scopes, inherits.Name)
		want := "it moves from the human tier to the agent tier, so the limits the human tier carries outside Cedar no longer hold it: the default lifetime of a grant of it, and the mint's human-tier requirement"
		if !slices.Contains(entry.Wider, want) {
			t.Fatalf("wider = %v; want it to name the tier it lost", entry.Wider)
		}
		for _, entry := range scopes {
			if entry.Profile == ownTier.Name {
				t.Fatalf("the profile with a tier of its own was reported: %+v", entry)
			}
		}
	})
	t.Run("its accounts move none of them", func(t *testing.T) {
		t.Parallel()
		r := scopeRig(t, inherits)
		if scopes := scopesOf(t, r, credentialAt("agent", []string{"acme", "widgets"})); len(scopes) != 0 {
			t.Fatalf("an edit of the credential's accounts reported %+v; want no entry, since a token is minted for the profile's own accounts", scopes)
		}
	})
	t.Run("a proxy tag that leaves a profile's kind in doubt is refused", func(t *testing.T) {
		t.Parallel()
		r := scopeRig(t, inherits)
		tagged := credentialAt("agent", []string{"acme"})
		tagged.Credentials[0].Attributes.Legacy["proxy"] = "other"
		_, err := r.service.Propose(t.Context(), ada, "api", tagged)
		refusal := refusalOf(t, "a tag that names a kind the profile's row does not", err)
		if refusal.Code != "POLICY_INVALID" || !strings.Contains(refusal.Error(), policy.ReasonProfileRowUnreadable) || !strings.Contains(refusal.Error(), inherits.Name) {
			t.Fatalf("the refusal is %v; want POLICY_INVALID naming %s, whose kind the change leaves unreadable", refusal, inherits.Name)
		}
		r.wroteNothing("a refused proxy tag")
	})
}

// TestTheHashMovesWhenOnlyAScopeDiffers requires the report's hash to move for a change that
// alters nothing but a profile's scope: the scope member is hashed with the rest, so a person
// confirms the scope they were shown.
func TestTheHashMovesWhenOnlyAScopeDiffers(t *testing.T) {
	t.Parallel()
	r := scopeRig(t, scopeRow(scopeName, oneRepo))
	same := r.propose(ada, "api", policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{scopeRow(scopeName, raisedContents)}})
	wider := r.propose(ada, "api", policyfile.File{Format: policyfile.Format,
		Profiles: []policyrev.ProfileRow{scopeRow(scopeName, everyRepo)}})
	if same.ReportHash == wider.ReportHash {
		t.Fatalf("two changes of different scope carry one hash %s", same.ReportHash)
	}
	if !strings.Contains(string(same.Report), `"profile_scopes"`) {
		t.Fatalf("the report writes no profile_scopes member: %s", same.Report)
	}
}

// TestAStoredRowNobodyCanReadIsRepaired requires a stored profile whose kind nobody can resolve
// to be repairable by its owner, who must name a kind: a repair that names none would release the
// credential with no proxy before it, so it is refused and writes nothing. The entry of the repair
// carries why the old side could not be read, with everything it reaches now to be read as new.
func TestAStoredRowNobodyCanReadIsRepaired(t *testing.T) {
	t.Parallel()
	broken := scopeRow(scopeName, oneRepo)
	broken.ProxyKind = "nosuchkind"
	// A second live profile of the same credential, behind the kind the repair names. A profile
	// may bind only a host that a live profile of its credential binds already, and the broken row
	// binds none, so without this the repair is refused: a credential whose only proxied profile
	// nobody can read is one its owner cannot mend.
	beside := scopeRow("APP_BESIDE", oneRepo)
	beside.ProxyKind = "github"
	r := scopeRig(t, broken, beside)
	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(scopeRow(scopeName, oneRepo)))
	requireProblem(t, "a repair that names no kind", refusalOf(t, "a repair that names no kind", err), "profile "+scopeName, ReasonPrivateKindRemoved)
	r.wroteNothing("a repair that names no kind")

	repaired := scopeRow(scopeName, oneRepo)
	repaired.ProxyKind = "github"
	entry := entryOf(t, scopesOf(t, r, profilePut(repaired)), scopeName)
	if entry.BeforeUnread == "" || entry.Before != nil {
		t.Fatalf("the entry is %+v; want the old side unread, with its reason", entry)
	}
	if entry.After == nil || entry.AfterUnread != "" {
		t.Fatalf("the entry is %+v; want the repaired side read", entry)
	}
	want := "what it reached before cannot be read, so everything it reaches now is to be read as new"
	if !slices.Equal(entry.Wider, []string{want}) {
		t.Fatalf("wider = %v; want %q", entry.Wider, want)
	}
}

// TestAStoredRowNobodyCanReadAndNothingBesideItIsRefused is the other side of the repair: where
// the broken row is the only proxied profile of its credential, nothing binds the host its repair
// would bind, so the repair is refused and writes nothing. Only the operator can mend such a
// credential, by restoring the kind the row names.
func TestAStoredRowNobodyCanReadAndNothingBesideItIsRefused(t *testing.T) {
	t.Parallel()
	broken := scopeRow(scopeName, oneRepo)
	broken.ProxyKind = "nosuchkind"
	r := scopeRig(t, broken)
	r.signIn(ada)
	repaired := scopeRow(scopeName, oneRepo)
	repaired.ProxyKind = "github"
	_, err := r.service.Propose(t.Context(), ada, "api", profilePut(repaired))
	requireProblem(t, "a repair with nothing beside it",
		refusalOf(t, "a repair with nothing beside it", err), "profile "+scopeName, ReasonProxyHostNotApproved)
	r.wroteNothing("a repair with nothing beside it")
}

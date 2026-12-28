package scopediff

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// credential is a GitHub App row, with the proxy tag its argument names and none for "".
func credential(proxy string) policyrev.CredentialRow {
	legacy := map[string]string{"type": "github-app"}
	if proxy != "" {
		legacy["proxy"] = proxy
	}
	return policyrev.CredentialRow{Name: "GITHUB_APP", StoreID: "secrets/github-app",
		Attributes: policyrev.CredentialAttributes{Kind: "github-app", Owner: "ada@example.com", Tier: "agent",
			AppID: "101", Accounts: []string{"acme"}, Legacy: legacy}}
}

// profileRow is a profile of that credential with the GitHub scope its argument names.
func profileRow(kind, scope string) policyrev.ProfileRow {
	return policyrev.ProfileRow{Name: "APP_READ", Credential: "GITHUB_APP", ProxyKind: kind,
		GitHub: json.RawMessage(scope)}
}

const (
	twoRepositories = `{"accounts":["acme"],"repositories":["acme/widgets","acme/gadgets"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
	oneRepository   = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
	everyRepository = `{"accounts":["acme"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
	raisedContents  = `{"accounts":["acme"],"repositories":["acme/widgets"],"permissions":{"contents":"write","metadata":"read"},"value":"installations"}`
	twoAccounts     = `{"accounts":["acme","widgets"],"repositories":["acme/widgets"],"permissions":{"contents":"read","metadata":"read"},"value":"installations"}`
	emptyList       = `{"accounts":["acme"],"repositories":[],"permissions":{"metadata":"read"},"value":"installations"}`
)

func kinds(t *testing.T) policy.Profiles {
	t.Helper()
	return policytest.Profiles(t, policytest.KindsFile())
}

func scopeOf(t *testing.T, row policyrev.ProfileRow, proxy string) *Scope {
	t.Helper()
	scope, err := Of(row, credential(proxy), kinds(t), 0)
	if err != nil {
		t.Fatalf("the scope of %+v: %v", row, err)
	}
	return scope
}

// TestWiderNamesWhatGrows requires each widening to be named and nothing else to be, over the
// scopes a row gives.
func TestWiderNamesWhatGrows(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before, after string
		want          []string
	}{
		"a repositories list removed": {oneRepository, everyRepository,
			[]string{"its repositories list is removed: every repository of the installation is reachable"}},
		"a repository added":             {oneRepository, twoRepositories, []string{"the repository acme/gadgets is added"}},
		"a permission raised":            {oneRepository, raisedContents, []string{"the permission contents is raised from read to write"}},
		"an account added":               {oneRepository, twoAccounts, []string{"the account widgets is added"}},
		"a repositories list narrowed":   {twoRepositories, oneRepository, nil},
		"a list put on every repository": {everyRepository, oneRepository, nil},
		"the same scope":                 {oneRepository, oneRepository, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before := scopeOf(t, profileRow("", c.before), "")
			after := scopeOf(t, profileRow("", c.after), "")
			if got := Wider(before, after); !slices.Equal(got, c.want) {
				t.Fatalf("Wider = %v; want %v", got, c.want)
			}
		})
	}
}

// TestANewProfileWithNoProxySaysSo requires a new profile behind no proxy to say that its token is
// handed to the session, which "it is new" alone does not, and one behind a proxy to say where
// Cipher sends the credential instead.
func TestANewProfileWithNoProxySaysSo(t *testing.T) {
	t.Parallel()
	if wider := Wider(nil, &Scope{}); !slices.Contains(wider, handedBare) {
		t.Fatalf("a new profile with no proxy is reported as %q; want it to say %q", wider, handedBare)
	}
	behind := &Scope{Kind: &Kind{Name: "github"}, hosts: []string{"api.github.com"}}
	if wider := Wider(nil, behind); slices.Contains(wider, handedBare) || !slices.Contains(wider, newlySent(behind)) {
		t.Fatalf("a new profile behind a proxy is reported as %q; want it to say %q, and nothing of a token handed out", wider, newlySent(behind))
	}
}

// TestAProxyPutInFrontSaysWhereCipherSends requires a profile that was behind no kind and is behind
// one to name one thing as wider, the hosts Cipher itself now sends the credential to. For the
// session every host, header, way and allow row of the kind is a limit where there was none, so none
// of them is named as added. The second half is the other direction.
func TestAProxyPutInFrontSaysWhereCipherSends(t *testing.T) {
	t.Parallel()
	bare := scopeOf(t, profileRow("", oneRepository), "")
	behind := scopeOf(t, profileRow("github", oneRepository), "github")
	if bare.Kind != nil || bare.Placement != HandedToSession {
		t.Fatalf("a profile behind no proxy reads %+v; want no kind and %q", bare, HandedToSession)
	}
	if behind.Kind == nil || behind.Placement != BehindTheProxy+"github" {
		t.Fatalf("a profile behind the proxy reads %+v; want the kind github", behind)
	}
	if len(behind.Kind.Hosts) == 0 {
		t.Fatal("the fixture's kind binds no host, so there is nothing for the sentence to name")
	}
	sent := []string{"Cipher starts to send the credential to " + strings.Join(behind.Kind.Hosts, ", ")}
	if got := Wider(bare, behind); !slices.Equal(got, sent) {
		t.Fatalf("putting a proxy in front names %q as wider; want %q alone", got, sent)
	}
	want := []string{"the token is handed to the session, and no host limits it"}
	if got := Wider(behind, bare); !slices.Equal(got, want) {
		t.Fatalf("taking the proxy away names %v; want %v", got, want)
	}
}

// TestADefaultedHeaderIsNoNewHeader requires a kind that names no header and one that names the
// header the proxy swaps by default to compare as the same: proxyrules reads the first as the
// second, and a report that did not would name a new header on every such change.
func TestADefaultedHeaderIsNoNewHeader(t *testing.T) {
	t.Parallel()
	named := behindKind(t, proxyrules.Kind{Name: "github", Ways: []string{proxyrules.WayMint},
		Hosts: []string{"api.github.com"}, Headers: []string{"authorization"}})
	none := behindKind(t, proxyrules.Kind{Name: "github", Ways: []string{proxyrules.WayMint},
		Hosts: []string{"api.github.com"}})
	if !slices.Equal(none.Kind.Headers, []string{"authorization"}) {
		t.Fatalf("a kind that names no header reads %v; want the header the proxy swaps", none.Kind.Headers)
	}
	if got := Wider(none, named); len(got) != 0 {
		t.Fatalf("naming the default header reads as %v; want nothing wider", got)
	}
	if got := Wider(named, none); len(got) != 0 {
		t.Fatalf("leaving the default header out reads as %v; want nothing wider", got)
	}
}

// TestAKindThatGainsAnAllowIsNoWider requires a kind with no allow, which reaches any method and
// path, to be no narrower than one with rows: proxyrules.Covers answers true for a missing old
// list, so nothing of the new rows is outside it. The other direction is the whole of any method
// and path.
func TestAKindThatGainsAnAllowIsNoWider(t *testing.T) {
	t.Parallel()
	open := behindKind(t, proxyrules.Kind{Name: "github", Ways: []string{proxyrules.WayMint}, Hosts: []string{"api.github.com"}})
	narrowed := behindKind(t, proxyrules.Kind{Name: "github", Ways: []string{proxyrules.WayMint}, Hosts: []string{"api.github.com"},
		Allow: []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/"}}})
	if got := Wider(open, narrowed); len(got) != 0 {
		t.Fatalf("a kind that gains an allow reads as %v; want nothing wider", got)
	}
	if got := Wider(narrowed, open); len(got) != 1 || got[0] != "its proxy kind allows "+AnyPath {
		t.Fatalf("a kind that loses its allow reads as %v; want it to name %q", got, AnyPath)
	}
}

// TestAnEmptyRepositoriesListIsRefused holds why this package reads a missing list, and only a
// missing list, as every repository: a profile may not hold an empty one at all.
func TestAnEmptyRepositoriesListIsRefused(t *testing.T) {
	t.Parallel()
	fault := policy.CheckProfileRow(profileRow("", emptyList), credential(""), kinds(t), 0)
	if fault.Reason == "" {
		t.Fatal("a profile with an empty repositories list was accepted; this package reads a missing list as every repository on the strength of that refusal")
	}
}

// behindKind is a scope behind one private kind, built by hand so that a test can name the kind's
// own fields.
func behindKind(t *testing.T, kind proxyrules.Kind) *Scope {
	t.Helper()
	return &Scope{
		Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"},
		Placement: BehindTheProxy + kind.Name,
		Kind: &Kind{Name: kind.Name, Hosts: kind.Hosts, Headers: kind.HeaderNames(), Ways: kind.Ways,
			Allow: rowWords(kind.Allow)},
		kindAllow: kind.Allow, hosts: kind.Hosts, headers: kind.HeaderNames(), ways: kind.Ways,
	}
}

// TestWhatAProfileHandsOutIsRead requires each move of github.value to be read and named, because
// no other member of a scope shows it: a profile that starts handing out the App's own JSON Web
// Token reaches everything the App reaches, and before this the report had no entry for it at
// all. The narrower moves are entries with nothing in their wider list, and a missing value is
// installations, never nothing.
func TestWhatAProfileHandsOutIsRead(t *testing.T) {
	t.Parallel()
	scope := func(value string) string {
		return `{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"` + value + `"}`
	}
	const noValue = `{"accounts":["acme"],"permissions":{"metadata":"read"}}`
	toTheApp := "it hands out the App's own JSON Web Token, which is the whole App's and not a token cut to this profile"
	toAToken := "its token is chosen once when the grant is released, so Cipher no longer decides each request"
	for name, c := range map[string]struct {
		before, after string
		want          []string
	}{
		"installations to the App":  {scope(ValueInstallations), scope(ValueApp), []string{toTheApp}},
		"a token to the App":        {scope(ValueToken), scope(ValueApp), []string{toTheApp}},
		"installations to a token":  {scope(ValueInstallations), scope(ValueToken), []string{toAToken}},
		"no value to a token":       {noValue, scope(ValueToken), []string{toAToken}},
		"a token to installations":  {scope(ValueToken), scope(ValueInstallations), nil},
		"the App to installations":  {scope(ValueApp), scope(ValueInstallations), nil},
		"the App to a token":        {scope(ValueApp), scope(ValueToken), nil},
		"no value to installations": {noValue, scope(ValueInstallations), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before := scopeOf(t, profileRow("", c.before), "")
			after := scopeOf(t, profileRow("", c.after), "")
			if got := Wider(before, after); !slices.Equal(got, c.want) {
				t.Fatalf("Wider = %v; want %v", got, c.want)
			}
		})
	}
	bare := scopeOf(t, profileRow("", noValue), "")
	if bare.Released != releasedInstallations {
		t.Fatalf("a profile that names no value reads %q; want it read as installations", bare.Released)
	}
}

// TestEveryFieldOfTheBlockIsWeighed fails for a field of policy.GitHubBlock that no case of the
// scope tests moves. A field nobody compares is a widening the report cannot see.
func TestEveryFieldOfTheBlockIsWeighed(t *testing.T) {
	t.Parallel()
	// Each field, and the test that moves it.
	weighed := map[string]string{
		"Accounts":     "TestWiderNamesWhatGrows/an_account_added",
		"Repositories": "TestWiderNamesWhatGrows/a_repositories_list_removed",
		"Permissions":  "TestWiderNamesWhatGrows/a_permission_raised",
		"Value":        "TestWhatAProfileHandsOutIsRead",
	}
	block := reflect.TypeOf(policy.GitHubBlock{})
	for i := range block.NumField() {
		if name := block.Field(i).Name; weighed[name] == "" {
			t.Errorf("policy.GitHubBlock.%s is in no scope the report compares: a field nobody weighs is a widening nobody sees", name)
		}
	}
	if len(weighed) != block.NumField() {
		t.Errorf("this test names %d fields and the block holds %d; a name that no longer exists hides a field that does", len(weighed), block.NumField())
	}
}

// TestTheProfilesOwnAllowIsWeighed moves the profile's own allow, which no other case of this
// package moves, so the field table below can name a test that really exercises it.
func TestTheProfilesOwnAllowIsWeighed(t *testing.T) {
	t.Parallel()
	rows := []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/"}}
	narrow := &Scope{Permissions: map[string]string{}, allow: rows, Allow: rowWords(rows)}
	open := &Scope{Permissions: map[string]string{}}
	if got := Wider(narrow, open); !slices.Equal(got, []string{"its allow reaches " + AnyPath}) {
		t.Fatalf("an allow of rows that becomes none reads as %v; want it named", got)
	}
	if got := Wider(open, narrow); len(got) != 0 {
		t.Fatalf("an allow put on a profile that had none reads as %v; want nothing wider", got)
	}
}

// TestTheTierIsWeighed moves the effective tier, which the credential's row carries for a profile
// whose own row names none.
func TestTheTierIsWeighed(t *testing.T) {
	t.Parallel()
	human := &Scope{Permissions: map[string]string{}, Tier: policy.TierHuman}
	agent := &Scope{Permissions: map[string]string{}, Tier: "agent"}
	if got := Wider(human, agent); len(got) != 1 || !strings.Contains(got[0], "human tier") {
		t.Fatalf("a profile that loses the human tier reads as %v; want it named", got)
	}
	if got := Wider(agent, human); len(got) != 0 {
		t.Fatalf("a profile that gains the human tier reads as %v; want nothing wider", got)
	}
}

// Every field of a profile row, and of the credential attributes a profile inherits from, is
// either moved by a case of this package's tests or stands here with the reason it is no part of
// what the profile reaches. A field in neither is a widening the report cannot see, which is how
// github.value and the tier were each missed once.
var (
	profileRowWeighed = map[string]string{
		"GitHub":      "TestWiderNamesWhatGrows and TestWhatAProfileHandsOutIsRead",
		"Allow":       "TestTheProfilesOwnAllowIsWeighed",
		"ProxyKind":   "TestAProxyPutInFrontSaysWhereCipherSends",
		"PrivateKind": "TestADefaultedHeaderIsNoNewHeader and TestAKindThatGainsAnAllowIsNoWider",
		"Tier":        "TestTheTierIsWeighed",
	}
	profileRowAside = map[string]string{
		"Name":             "the profile's own name, which the entry names; it reaches nothing of itself",
		"Credential":       "which credential it is of, which the entry names; a change of it is refused as profile-moved",
		"BindingAppID":     "an App-operations binding row serves no credential and gets no entry at all",
		"ConvertedDigest":  "the fingerprint the profile had before the conversion: it decides whether live grants survive a rewrite, not what the profile reaches, and no person's file may write it",
		"ConvertedContent": "the hash of the inputs that fingerprint reads, written and read only with ConvertedDigest",
	}
	credentialWeighed = map[string]string{
		"Tier":   "TestTheTierIsWeighed; a profile whose row names no tier is served at its credential's",
		"Legacy": "TestAProxyPutInFrontSaysWhereCipherSends; its proxy tag decides the kind a profile is served behind",
	}
	credentialAside = map[string]string{
		"Kind":            "the secret's type; it decides which ways suit the credential, which the write path refuses at the proposal rather than reporting",
		"Owner":           "who administers the credential and whose approval a change waits for",
		"Admin":           "whether every grant waits for a person; the write path's admin rules refuse a change that drops it",
		"Project":         "the project the credential belongs to, which decides who may be granted a profile and not what the profile reaches; a replayed case shows a change of it only where the window holds a decision that read it",
		"ProjectChannels": "the project's channels, which decide who may be granted a profile, as the project does",
		"Proxied":         "whether the broker's proxy serves the requests, which the placement of each profile already says",
		"Accounts":        "the accounts the credential may mint for; a token is minted for the profile's own list, which this one only has to hold",
		"AppID":           "the App's public id, which no change may set: it is the stored secret's own (policywrite's storeFacts)",
	}
	credentialRowWeighed = map[string]string{
		"Attributes": "each of its own fields, in the lists above",
	}
	credentialRowAside = map[string]string{
		"Name":    "the credential's own name, which the entry names",
		"StoreID": "where the secret was kept: no person may change it, and no release reads it (policywrite's storeFacts, policy's credentialLocation)",
	}
)

// TestEveryFieldOfARowIsWeighed fails for a field of a profile row, or of the credential
// attributes it inherits from, that neither a test moves nor the tables above set aside, and for
// a name in those tables that the struct no longer has. Its control is the last case: a type with
// a field nobody lists, which it must report.
func TestEveryFieldOfARowIsWeighed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		typ            reflect.Type
		weighed, aside map[string]string
	}{
		"a profile row":             {reflect.TypeOf(policyrev.ProfileRow{}), profileRowWeighed, profileRowAside},
		"a credential's attributes": {reflect.TypeOf(policyrev.CredentialAttributes{}), credentialWeighed, credentialAside},
		"a credential's row":        {reflect.TypeOf(policyrev.CredentialRow{}), credentialRowWeighed, credentialRowAside},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			missing, gone := unweighed(c.typ, c.weighed, c.aside)
			if len(missing) != 0 {
				t.Errorf("%s: %v is in no scope and in no list of what a profile does not reach", name, missing)
			}
			if len(gone) != 0 {
				t.Errorf("%s: the lists name %v, which the struct no longer holds, so a field it does hold may be hidden", name, gone)
			}
		})
	}
	t.Run("the check reports a field nobody lists", func(t *testing.T) {
		t.Parallel()
		type row struct {
			Named     string
			Forgotten string
		}
		missing, gone := unweighed(reflect.TypeOf(row{}), map[string]string{"Named": "a test"}, nil)
		if !slices.Equal(missing, []string{"Forgotten"}) || len(gone) != 0 {
			t.Fatalf("the check answered %v, %v for a type with one unlisted field; want Forgotten alone", missing, gone)
		}
		missing, gone = unweighed(reflect.TypeOf(row{}), map[string]string{"Named": "a test", "Removed": "a test"},
			map[string]string{"Forgotten": "a reason"})
		if len(missing) != 0 || !slices.Equal(gone, []string{"Removed"}) {
			t.Fatalf("the check answered %v, %v for a list naming a field the type lost; want Removed alone", missing, gone)
		}
	})
}

// unweighed is each field of t that neither map names, and each name in them that t does not
// hold.
func unweighed(t reflect.Type, weighed, aside map[string]string) (missing, gone []string) {
	held := map[string]bool{}
	for i := range t.NumField() {
		name := t.Field(i).Name
		held[name] = true
		if weighed[name] == "" && aside[name] == "" {
			missing = append(missing, name)
		}
	}
	for _, named := range []map[string]string{weighed, aside} {
		for name := range named {
			if !held[name] {
				gone = append(gone, name)
			}
		}
	}
	slices.Sort(missing)
	slices.Sort(gone)
	return missing, gone
}

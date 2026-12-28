package policy_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/metrics"
)

var accessTestServices = []string{"legion-daemon", "legion-worker", "agent-session"}

// aliceApp is a dotted github-app secret github.alice owned by alice@example.com, with
// github-owners set to acme and requesters set to alice@example.com.
func aliceApp(tier string) memory.Secret {
	return aliceAppOf(tier, policy.TypeGitHubApp)
}

// aliceAppOf is aliceApp of secretType, one of the two types whose minter acts as the App
// (policy.ActsAsGitHubApp).
func aliceAppOf(tier, secretType string) memory.Secret {
	app := policytest.TypeSecret("github.alice", alice, tier, secretType, policytest.TypeValue(secretType))
	app.Tags[policy.TagGitHubOwners] = "acme"
	app.Tags[policy.TagRequesters] = alice
	return app
}

// TestEachWordsMapIsTheTable: AccessWords lists the five access words in order, AccessWord answers
// the exact permissions of the table under "GitHub App access words" in
// docs/site/src/content/docs/broker/concepts.md as a fresh map each call, and refuses any other
// spelling.
// If this test fails because it is brittle, delete it.
func TestEachWordsMapIsTheTable(t *testing.T) {
	wantOrder := []string{"read", "admin-read", "review", "push", "write"}
	gotOrder := policy.AccessWords()
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("AccessWords() = %v; want %v", gotOrder, wantOrder)
	}
	gotOrder[0] = "mutated"
	if !slices.Equal(policy.AccessWords(), wantOrder) {
		t.Fatalf("mutating AccessWords()'s slice changed a later call: %v", policy.AccessWords())
	}

	readPerms := map[string]string{
		"contents":      "read",
		"metadata":      "read",
		"pull_requests": "read",
		"issues":        "read",
		"actions":       "read",
		"checks":        "read",
		"statuses":      "read",
		"attestations":  "read",
	}
	adminReadPerms := maps.Clone(readPerms)
	for _, name := range []string{
		"administration", "environments", "secrets", "actions_variables",
		"security_events", "packages", "organization_administration",
		"organization_self_hosted_runners", "members",
	} {
		adminReadPerms[name] = "read"
	}
	reviewPerms := maps.Clone(readPerms)
	reviewPerms["pull_requests"] = "write"
	reviewPerms["actions"] = "write"
	pushPerms := maps.Clone(reviewPerms)
	pushPerms["contents"] = "write"
	writePerms := maps.Clone(pushPerms)
	writePerms["workflows"] = "write"

	wantTable := map[string]map[string]string{
		"read":       readPerms,
		"admin-read": adminReadPerms,
		"review":     reviewPerms,
		"push":       pushPerms,
		"write":      writePerms,
	}
	for _, word := range wantOrder {
		got, ok := policy.AccessWord(word)
		if !ok || !maps.Equal(got, wantTable[word]) {
			t.Errorf("AccessWord(%q) = %v, %t; want %v, true", word, got, ok, wantTable[word])
			continue
		}
		got["contents"] = "admin"
		delete(got, "metadata")
		again, ok := policy.AccessWord(word)
		if !ok || !maps.Equal(again, wantTable[word]) {
			t.Errorf("AccessWord(%q) after mutating the first map = %v, %t; want a fresh copy %v", word, again, ok, wantTable[word])
		}
	}
	for _, bad := range []string{"admin", "Read", "", "read-all"} {
		if got, ok := policy.AccessWord(bad); ok || got != nil {
			t.Errorf("AccessWord(%q) = %v, %t; want nil, false", bad, got, ok)
		}
	}
}

// TestAWordsNameIsReservedByItsShape: WordName recognizes a dotted name whose first label is
// github, that has three or more labels, and whose last label is one of the five access words,
// regardless of what the store holds.
// If this test fails because it is brittle, delete it.
func TestAWordsNameIsReservedByItsShape(t *testing.T) {
	for _, row := range []struct {
		name, app, word string
		ok              bool
	}{
		{"github.a.read", "github.a", "read", true},
		{"github.a.b.read", "github.a.b", "read", true},
		{"github.a.admin-read", "github.a", "admin-read", true},
		{"github.a.review", "github.a", "review", true},
		{"github.a.push", "github.a", "push", true},
		{"github.a.write", "github.a", "write", true},
		{"github.read", "", "", false},
		{"datadog.a.read", "", "", false},
		{"github.a.read-all", "", "", false},
		{"GITHUB_READ", "", "", false},
	} {
		app, word, ok := policy.WordName(row.name)
		if app != row.app || word != row.word || ok != row.ok {
			t.Errorf("WordName(%q) = %q, %q, %t; want %q, %q, %t", row.name, app, word, ok, row.app, row.word, row.ok)
		}
	}
}

// TestAPersonsWordGoesToThatPersonAlone: a dotted github-app secret serves its five access words
// with no profile entry in the file (and with no profiles file), carrying the App's owner, tier,
// requesters and github-owners accounts with value token, and so does a dotted github-app-kms
// secret, whose words carry no App JSON Web Token either. A human-tier App serves each word at
// human tier, and an App tagged proxy-narrowed=true gets no words and stays served through its
// one file profile with an allow.
// If this test fails because it is brittle, delete it.
func TestAPersonsWordGoesToThatPersonAlone(t *testing.T) {
	for name, cur := range map[string]*policy.Current{
		"an empty profiles file": policytest.ProfiledCurrent(t, memory.New(aliceApp(policy.TierAgent)), policytest.ProfilesFile(), accessTestServices...),
		"no profiles file":       policytest.Current(t, memory.New(aliceApp(policy.TierAgent)), accessTestServices...),
		"a github-app-kms App":   policytest.Current(t, memory.New(aliceAppOf(policy.TierAgent, policy.TypeGitHubAppKMS)), accessTestServices...),
	} {
		t.Run(name, func(t *testing.T) {
			set := cur.Get()
			d, err := set.Evaluate("github.alice.push", policy.Requester{Operator: alice}, policy.Lifetime{})
			if err != nil || d.Outcome != policy.Automatic {
				t.Errorf("Evaluate(github.alice.push, alice) = %+v, %v; want Automatic", d, err)
			}
			for who, req := range map[string]policy.Requester{
				"legion-daemon": {Service: "legion-daemon"},
				"bob":           {Operator: bob},
			} {
				d, err := set.Evaluate("github.alice.push", req, policy.Lifetime{})
				if err != nil || d.Outcome != policy.Deny || d.Reason != policy.ReasonRequesterNotListed {
					t.Errorf("Evaluate(github.alice.push, %s) = %+v, %v; want Deny %s", who, d, err, policy.ReasonRequesterNotListed)
				}
			}
			for _, word := range policy.AccessWords() {
				wordName := "github.alice." + word
				got := servedProfile(t, set, wordName)
				wantPerms, _ := policy.AccessWord(word)
				if got.Owner != alice || got.Tier != policy.TierAgent || got.Requesters != alice || got.GitHubOwners != "acme" {
					t.Errorf("%s = %+v; want owner %s, tier agent, requesters %s, github-owners acme", wordName, got, alice, alice)
				}
				if got.Profile.Source != "github.alice" || got.Profile.GitHub == nil ||
					!slices.Equal(got.Profile.GitHub.Accounts, []string{"acme"}) ||
					!maps.Equal(got.Profile.GitHub.Permissions, wantPerms) ||
					got.Profile.GitHub.Value != githubname.ValueToken {
					t.Errorf("%s.Profile = %+v (github %+v); want source github.alice, accounts [acme], word permissions and value token", wordName, got.Profile, got.Profile.GitHub)
				}
			}
		})
	}

	t.Run("human tier", func(t *testing.T) {
		set := policytest.Current(t, memory.New(aliceApp(policy.TierHuman)), accessTestServices...).Get()
		for _, word := range policy.AccessWords() {
			wordName := "github.alice." + word
			d, err := set.Evaluate(wordName, policy.Requester{Operator: alice}, policy.Lifetime{})
			if err != nil || d.Outcome != policy.Approval || d.Approver != alice {
				t.Errorf("Evaluate(%s, alice) on a human-tier App = %+v, %v; want Approval by %s", wordName, d, err, alice)
			}
		}
	})

	t.Run("proxy-narrowed gets no words", func(t *testing.T) {
		narrowed := policytest.Narrowed(policytest.Proxied(aliceApp(policy.TierAgent), "github"))
		file := policytest.KindsFile(
			`{"name": "github.alice.ci", "source": "github.alice", "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}, "allow": [{"method": "GET", "pathPrefix": "/repos/"}]}`,
		)
		set := policytest.ProfiledCurrent(t, memory.New(narrowed), file, accessTestServices...).Get()
		for _, word := range policy.AccessWords() {
			wordName := "github.alice." + word
			if secret, served := set.Secrets[wordName]; served {
				t.Errorf("%s is served (%+v); a proxy-narrowed App must get no access words", wordName, secret)
			}
			if _, err := set.Evaluate(wordName, policy.Requester{Operator: alice}, policy.Lifetime{}); !errors.Is(err, policy.ErrUnknownSecret) || errors.Is(err, policy.ErrProfileRefused) {
				t.Errorf("Evaluate(%s) on a proxy-narrowed App = %v; want ErrUnknownSecret", wordName, err)
			}
		}
		servedProfile(t, set, "github.alice.ci")
	})
}

// TestAnAppByItsOwnNameIsRefusedAndNamesItsWords: a dotted github-app secret is refused by its own
// name with github-app-by-name naming its five words, is never placed in Set.Refused (so it adds
// no broker_unservable_secrets series), answers github-app-by-name on a reread, and refuses any
// file profile of its own name under profile:<name> with github-app-by-name.
// If this test fails because it is brittle, delete it.
func TestAnAppByItsOwnNameIsRefusedAndNamesItsWords(t *testing.T) {
	t.Run("a github-app-kms App", func(t *testing.T) {
		set := policytest.Current(t, memory.New(aliceAppOf(policy.TierAgent, policy.TypeGitHubAppKMS)), accessTestServices...).Get()
		_, err := set.Evaluate("github.alice", policy.Requester{Operator: alice}, policy.Lifetime{})
		if !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), "github.alice.read") {
			t.Fatalf("Evaluate(github.alice) of a github-app-kms App = %v; want ErrProfileRefused naming its words", err)
		}
	})
	store := memory.New(aliceApp(policy.TierAgent))
	registry := metrics.New()
	cur := policytest.MeteredCurrent(t, store, registry, accessTestServices...)
	set := cur.Get()

	if secret, served := set.Secrets["github.alice"]; served {
		t.Fatalf("github.alice is served (%+v); want it refused by its own name", secret)
	}
	_, err := set.Evaluate("github.alice", policy.Requester{Operator: alice}, policy.Lifetime{})
	if !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), policy.ReasonGitHubAppByName) {
		t.Fatalf("Evaluate(github.alice) = %v; want ErrProfileRefused naming %s", err, policy.ReasonGitHubAppByName)
	}
	for _, word := range policy.AccessWords() {
		if want := "github.alice." + word; !strings.Contains(err.Error(), want) {
			t.Errorf("Evaluate(github.alice) = %q; does not name %q", err, want)
		}
	}
	if refusal, refused := set.Refused[policytest.ID("github.alice")]; refused {
		t.Errorf("Set.Refused holds %s = %+v; a dotted App served through its words must not enter Set.Refused", policytest.ID("github.alice"), refusal)
	}
	if got := samplesOf(t, registry, "broker_unservable_secrets"); got != "" {
		t.Errorf("broker_unservable_secrets reads\n%s\nwant no series for a dotted App served through its words", got)
	}
	lk, err := cur.RefreshOne(t.Context(), "github.alice")
	if err != nil || lk.Served || lk.Reason != policy.ReasonGitHubAppByName || lk.Owner != alice {
		t.Errorf("RefreshOne(github.alice) = %+v, %v; want refused %s with owner %s", lk, err, policy.ReasonGitHubAppByName, alice)
	}

	t.Run("a file profile of the App's own name", func(t *testing.T) {
		file := policytest.ProfilesFile(`{"name": "github.alice", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`)
		set := policytest.ProfiledCurrent(t, memory.New(aliceApp(policy.TierAgent)), file, accessTestServices...).Get()
		refusedProfile(t, set, "github.alice", policy.ReasonGitHubAppByName)
		if refusal, refused := set.Refused[policytest.ID("github.alice")]; refused {
			t.Errorf("Set.Refused holds %s = %+v; want only profile:github.alice", policytest.ID("github.alice"), refusal)
		}
		_, err := set.Evaluate("github.alice", policy.Requester{Operator: alice}, policy.Lifetime{})
		if !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), policy.ReasonGitHubAppByName) {
			t.Fatalf("Evaluate(github.alice) with a file profile of its name = %v; want ErrProfileRefused naming %s", err, policy.ReasonGitHubAppByName)
		}
		for _, word := range policy.AccessWords() {
			if want := "github.alice." + word; !strings.Contains(err.Error(), want) {
				t.Errorf("Evaluate(github.alice) = %q; does not name %q", err, want)
			}
			servedProfile(t, set, "github.alice."+word)
		}
	})
}

// TestAStoredSecretNamedAsAWordIsRefused: a stored secret whose name has a word's shape is refused
// name-is-access-word whether or not its App exists, while the App's word of that name is still
// served, and a reread of it answers the same refusal and records it in the live set; names
// outside that shape load as stored secrets.
// If this test fails because it is brittle, delete it.
func TestAStoredSecretNamedAsAWordIsRefused(t *testing.T) {
	store := memory.New(
		aliceApp(policy.TierAgent),
		policytest.Secret("github.alice.read", alice, policy.TierAgent, "stored-v1"),
		policytest.Secret("github.carol.read", carol, policy.TierAgent, "stored-v1"),
		policytest.Secret("datadog.acme.read", policy.OwnerShared, policy.TierAgent, "dd-v1"),
		policytest.Secret("github.alice.read-all", alice, policy.TierAgent, "pat-v1"),
		policytest.Secret("github.read", "read@example.com", policy.TierAgent, "pat-v1"),
	)
	cur := policytest.ProfiledCurrent(t, store, policytest.Declaring(policytest.ProfilesFile(), "acme"), accessTestServices...)
	set := cur.Get()

	if refusal := set.Refused[policytest.ID("github.alice.read")]; refusal.Reason != policy.ReasonNameIsAccessWord || refusal.Owner != alice {
		t.Errorf("Refused[github.alice.read] = %+v; want %s owned by %s", refusal, policy.ReasonNameIsAccessWord, alice)
	}
	wantRead, _ := policy.AccessWord("read")
	if got := servedProfile(t, set, "github.alice.read"); got.Profile.GitHub == nil || !maps.Equal(got.Profile.GitHub.Permissions, wantRead) {
		t.Errorf("github.alice.read = %+v; want the read word served with %v", got, wantRead)
	}
	if refusal := refusedSecret(t, set, "github.carol.read", policy.ReasonNameIsAccessWord); refusal.Owner != carol {
		t.Errorf("Refused[github.carol.read] = %+v; want owner %s", refusal, carol)
	}
	if lk, err := cur.RefreshOne(t.Context(), "github.carol.read"); err != nil || lk.Served || lk.Reason != policy.ReasonNameIsAccessWord || lk.Owner != carol {
		t.Errorf("RefreshOne(github.carol.read) = %+v, %v; want %s owned by %s, as the load refuses it", lk, err, policy.ReasonNameIsAccessWord, carol)
	}
	store.Put(policytest.Secret("github.carol.push", carol, policy.TierAgent, "stored-v1"))
	if _, refused := cur.Get().Refused[policytest.ID("github.carol.push")]; refused {
		t.Fatalf("the live set refuses github.carol.push before any read of it")
	}
	if lk, err := cur.RefreshOne(t.Context(), "github.carol.push"); err != nil || lk.Served || lk.Reason != policy.ReasonNameIsAccessWord || lk.Owner != carol {
		t.Errorf("RefreshOne(github.carol.push) = %+v, %v; want %s owned by %s, as the load refuses it", lk, err, policy.ReasonNameIsAccessWord, carol)
	}
	if refusal, refused := cur.Get().Refused[policytest.ID("github.carol.push")]; !refused || refusal.Reason != policy.ReasonNameIsAccessWord || refusal.Owner != carol {
		t.Errorf("Refused[github.carol.push] after its reread = %+v (present %t); want %s owned by %s", refusal, refused, policy.ReasonNameIsAccessWord, carol)
	}
	for _, kept := range []string{"datadog.acme.read", "github.alice.read-all", "github.read"} {
		servedSecret(t, set, kept)
	}
}

// TestAProfileNamedAsAWordIsRefused: a file profile whose name is a word's name is refused
// name-is-access-word under profile:<name>, never placed in profileRefused, and leaves the App's
// word served with the word's own permissions, whether the profile names that App or another.
// If this test fails because it is brittle, delete it.
func TestAProfileNamedAsAWordIsRefused(t *testing.T) {
	wantRead, _ := policy.AccessWord("read")

	t.Run("same source and absent App", func(t *testing.T) {
		file := policytest.ProfilesFile(
			`{"name": "github.alice.read", "source": "github.alice", "github": {"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}}`,
			`{"name": "github.carol.read", "source": "github.carol", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`,
		)
		set := policytest.ProfiledCurrent(t, memory.New(aliceApp(policy.TierAgent)), file, accessTestServices...).Get()

		if refusal := set.Refused[profileKey("github.alice.read")]; refusal.Reason != policy.ReasonNameIsAccessWord {
			t.Errorf("Refused[profile:github.alice.read] = %+v; want %s", refusal, policy.ReasonNameIsAccessWord)
		}
		got := servedProfile(t, set, "github.alice.read")
		if got.Profile.GitHub == nil || !maps.Equal(got.Profile.GitHub.Permissions, wantRead) {
			t.Errorf("github.alice.read's permissions = %v; want the read word's %v", got.Profile.GitHub, wantRead)
		}
		if d, err := set.Evaluate("github.alice.read", policy.Requester{Operator: alice}, policy.Lifetime{}); err != nil || d.Outcome != policy.Automatic {
			t.Errorf("Evaluate(github.alice.read, alice) = %+v, %v; want Automatic", d, err)
		}
		refusedProfile(t, set, "github.carol.read", policy.ReasonNameIsAccessWord)
		if _, err := set.Evaluate("github.carol.read", policy.Requester{Operator: carol}, policy.Lifetime{}); !errors.Is(err, policy.ErrUnknownSecret) || errors.Is(err, policy.ErrProfileRefused) {
			t.Errorf("Evaluate(github.carol.read) = %v; want ErrUnknownSecret (not in profileRefused)", err)
		}
	})

	t.Run("another source", func(t *testing.T) {
		legionApp := policytest.TypeSecret("github.legion", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		legionApp.Tags[policy.TagGitHubOwners] = "acme"
		file := policytest.Declaring(policytest.ProfilesFile(
			`{"name": "github.alice.read", "source": "github.legion", "github": {"accounts": ["acme"], "permissions": {"contents": "write", "metadata": "read"}}}`,
		), "legion")
		set := policytest.ProfiledCurrent(t, memory.New(aliceApp(policy.TierAgent), legionApp), file, accessTestServices...).Get()

		if refusal := set.Refused[profileKey("github.alice.read")]; refusal.Reason != policy.ReasonNameIsAccessWord {
			t.Errorf("Refused[profile:github.alice.read] = %+v; want %s", refusal, policy.ReasonNameIsAccessWord)
		}
		got := servedProfile(t, set, "github.alice.read")
		if got.Profile.Source != "github.alice" || !maps.Equal(got.Profile.GitHub.Permissions, wantRead) {
			t.Errorf("github.alice.read = %+v; want github.alice's read word", got.Profile)
		}
		if slices.Contains(set.ProfilesOf("github.legion"), "github.alice.read") {
			t.Errorf("ProfilesOf(github.legion) = %v; must not hold the refused profile github.alice.read", set.ProfilesOf("github.legion"))
		}
	})
}

// TestAnUppercaseAppKeepsTodaysRule: an uppercase github-app secret gets no access words, is
// served through its declared profiles (ErrServedOnlyAsProfiles by its own name), and with no
// profile is refused in Set.Refused with github-app-by-name saying no profile names it. A
// github-installations secret, dotted or uppercase, gets no access words either.
// If this test fails because it is brittle, delete it.
func TestAnUppercaseAppKeepsTodaysRule(t *testing.T) {
	upperApp := func() memory.Secret {
		app := policytest.TypeSecret("GITHUB_APP_TEST", alice, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		app.Tags[policy.TagGitHubOwners] = "acme"
		return app
	}

	t.Run("with a profile", func(t *testing.T) {
		file := policytest.ProfilesFile(
			`{"name": "GITHUB_APP_TEST_READ", "source": "GITHUB_APP_TEST", "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}}`,
		)
		set := policytest.ProfiledCurrent(t, memory.New(upperApp()), file, accessTestServices...).Get()
		servedProfile(t, set, "GITHUB_APP_TEST_READ")
		for _, word := range policy.AccessWords() {
			if secret, served := set.Secrets["GITHUB_APP_TEST."+word]; served {
				t.Errorf("GITHUB_APP_TEST.%s is served (%+v); an uppercase App gets no words", word, secret)
			}
		}
		if _, served := set.Secrets["GITHUB_APP_TEST"]; served {
			t.Errorf("GITHUB_APP_TEST is served by its own name; want ErrServedOnlyAsProfiles")
		}
		if _, err := set.Evaluate("GITHUB_APP_TEST", policy.Requester{Operator: alice}, policy.Lifetime{}); !errors.Is(err, policy.ErrServedOnlyAsProfiles) || !strings.Contains(err.Error(), "GITHUB_APP_TEST_READ") {
			t.Errorf("Evaluate(GITHUB_APP_TEST) = %v; want ErrServedOnlyAsProfiles naming GITHUB_APP_TEST_READ", err)
		}
		if refusal, refused := set.Refused[policytest.ID("GITHUB_APP_TEST")]; refused {
			t.Errorf("GITHUB_APP_TEST is in Set.Refused: %+v; want none while its profile serves it", refusal)
		}
	})

	t.Run("with no profile", func(t *testing.T) {
		for name, cur := range map[string]*policy.Current{
			"an empty profiles file": policytest.ProfiledCurrent(t, memory.New(upperApp()), policytest.ProfilesFile(), accessTestServices...),
			"no profiles file":       policytest.Current(t, memory.New(upperApp()), accessTestServices...),
		} {
			t.Run(name, func(t *testing.T) {
				set := cur.Get()
				for _, word := range policy.AccessWords() {
					if secret, served := set.Secrets["GITHUB_APP_TEST."+word]; served {
						t.Errorf("GITHUB_APP_TEST.%s is served (%+v); an uppercase App gets no words", word, secret)
					}
				}
				refusal := set.Refused[policytest.ID("GITHUB_APP_TEST")]
				if refusal.Reason != policy.ReasonGitHubAppByName || refusal.Owner != alice || !strings.Contains(refusal.Detail, "no profile") {
					t.Errorf("Refused[GITHUB_APP_TEST] = %+v; want %s owned by %s saying no profile", refusal, policy.ReasonGitHubAppByName, alice)
				}
				if _, err := set.Evaluate("GITHUB_APP_TEST", policy.Requester{Operator: alice}, policy.Lifetime{}); !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), policy.ReasonGitHubAppByName) || !strings.Contains(err.Error(), "no profile") {
					t.Errorf("Evaluate(GITHUB_APP_TEST) = %v; want ErrProfileRefused naming %s and no profile", err, policy.ReasonGitHubAppByName)
				}
			})
		}
	})

	t.Run("tagged proxy-narrowed=true with no profile", func(t *testing.T) {
		set := policytest.ProfiledCurrent(t, memory.New(policytest.Narrowed(upperApp())), policytest.ProfilesFile(), accessTestServices...).Get()
		if refusal := set.Refused[policytest.ID("GITHUB_APP_TEST")]; refusal.Reason != policy.ReasonGitHubAppByName || !strings.Contains(refusal.Detail, "no profile") {
			t.Errorf("Refused[GITHUB_APP_TEST] tagged %s=%s = %+v; want %s saying no profile", policy.TagProxyNarrowed, policy.ProxyNarrowedTrue, refusal, policy.ReasonGitHubAppByName)
		}
	})

	t.Run("a dotted github-installations secret gets no words", func(t *testing.T) {
		inst := policytest.TypeSecret("github.alice.tokens", alice, policy.TierAgent, policy.TypeGitHubInstallations, policytest.TypeValue(policy.TypeGitHubInstallations))
		set := policytest.Current(t, memory.New(inst), accessTestServices...).Get()
		for _, word := range policy.AccessWords() {
			if secret, served := set.Secrets["github.alice.tokens."+word]; served {
				t.Errorf("github.alice.tokens.%s is served (%+v); a github-installations secret gets no words", word, secret)
			}
		}
		if refusal := set.Refused[policytest.ID("github.alice.tokens")]; refusal.Reason != policy.ReasonGitHubInstallationsNoProfile {
			t.Errorf("Refused[github.alice.tokens] = %+v; want %s", refusal, policy.ReasonGitHubInstallationsNoProfile)
		}
	})

	t.Run("a dotted App of another first label gets no words", func(t *testing.T) {
		app := policytest.TypeSecret("gitlab.alice", alice, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		app.Tags[policy.TagGitHubOwners] = "acme"
		stored := policytest.Secret("gitlab.alice.read", alice, policy.TierAgent, "v")
		set := policytest.Current(t, memory.New(app, stored), accessTestServices...).Get()
		for _, word := range policy.AccessWords() {
			name := "gitlab.alice." + word
			secret, served := set.Secrets[name]
			if word != "read" {
				if served {
					t.Errorf("%s is served (%+v); an App whose first label is not github gets no words", name, secret)
				}
				continue
			}
			if !served || secret.Profile != nil || secret.Source != policytest.Source(name) {
				t.Errorf("%s is served as %+v, %t; want the stored secret itself, from its own id", name, secret, served)
			}
		}
		refusal := set.Refused[policytest.ID("gitlab.alice")]
		if refusal.Reason != policy.ReasonGitHubAppByName || refusal.Owner != alice || !strings.Contains(refusal.Detail, "no profile names it") {
			t.Errorf("Refused[gitlab.alice] = %+v; want %s owned by %s saying no profile names it", refusal, policy.ReasonGitHubAppByName, alice)
		}
		if _, err := set.Evaluate("gitlab.alice", policy.Requester{Operator: alice}, policy.Lifetime{}); !errors.Is(err, policy.ErrProfileRefused) || !strings.Contains(err.Error(), policy.ReasonGitHubAppByName) {
			t.Errorf("Evaluate(gitlab.alice) = %v; want ErrProfileRefused naming %s", err, policy.ReasonGitHubAppByName)
		}
	})
}

// legionApp is github.legion, Legion's own App as the test file of Legion's profiles serves it: a
// shared, agent-tier github-app secret of the account acme behind the github kind, which Legion's
// two services may ask for. Its namespace, legion, is one that file declares (legionFile), since
// a shared owner holds no person's namespace.
func legionApp() memory.Secret {
	app := policytest.Proxied(policytest.TypeSecret("github.legion", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github")
	app.Tags[policy.TagGitHubOwners] = "acme"
	app.Tags[policy.TagRequesters] = "legion-daemon legion-worker"
	return app
}

// legionFile is the test file of Legion's profiles: the kinds of policytest.Kinds, the namespace
// legion, and three profiles of github.legion. github.legion.verdict and github.legion.app go to
// the daemon alone: the first writes the verdict's check run with a bare token, and the second is
// the App's own JSON Web Token. github.legion.merge goes to both services, with the permissions of
// the write word and no allow.
func legionFile(t *testing.T) string {
	t.Helper()
	write, _ := policy.AccessWord("write")
	permissions, err := json.Marshal(write)
	if err != nil {
		t.Fatal(err)
	}
	return policytest.Declaring(policytest.KindsFile(
		`{"name": "github.legion.verdict", "source": "github.legion", "requesters": ["legion-daemon"], "github": {"accounts": ["acme"], "permissions": {"checks": "write", "metadata": "read"}, "value": "token"}}`,
		`{"name": "github.legion.app", "source": "github.legion", "requesters": ["legion-daemon"], "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "app"}}`,
		`{"name": "github.legion.merge", "source": "github.legion", "requesters": ["legion-daemon", "legion-worker"], "github": {"accounts": ["acme"], "permissions": `+string(permissions)+`, "value": "token"}}`,
	), "legion")
}

// legionSet is the live policy of a store holding github.legion under legionFile, with the three
// services of Legion's deployment registered.
func legionSet(t *testing.T) *policy.Set {
	t.Helper()
	return policytest.ProfiledCurrent(t, memory.New(legionApp()), legionFile(t), accessTestServices...).Get()
}

// TestTheVerdictAndAppProfilesGoToTheDaemonAlone: github.legion.verdict and github.legion.app, the
// second the App's own JSON Web Token behind the github kind, are served to legion-daemon with no
// approval, and denied to legion-worker and agent-session with requester-not-listed.
func TestTheVerdictAndAppProfilesGoToTheDaemonAlone(t *testing.T) {
	set := legionSet(t)
	for name, value := range map[string]string{"github.legion.verdict": githubname.ValueToken, "github.legion.app": githubname.ValueApp} {
		t.Run(name, func(t *testing.T) {
			if got := servedProfile(t, set, name); got.Profile.GitHub == nil || got.Profile.GitHub.Value != value || got.Proxy != "github" {
				t.Errorf("%s is served as %+v (github %+v); want value %s behind the github kind", name, got, got.Profile.GitHub, value)
			}
			if d, err := set.Evaluate(name, policy.Requester{Service: "legion-daemon"}, policy.Lifetime{}); err != nil || d.Outcome != policy.Automatic {
				t.Errorf("Evaluate(%s, legion-daemon) = %+v, %v; want Automatic", name, d, err)
			}
			for _, service := range []string{"legion-worker", "agent-session"} {
				if d, err := set.Evaluate(name, policy.Requester{Service: service}, policy.Lifetime{}); err != nil || d.Outcome != policy.Deny || d.Reason != policy.ReasonRequesterNotListed {
					t.Errorf("Evaluate(%s, %s) = %+v, %v; want Deny %s", name, service, d, err, policy.ReasonRequesterNotListed)
				}
			}
		})
	}
}

// TestTheMergeProfileGoesToLegionsServices: github.legion.merge, with the permissions of the write
// word and no allow, is served to legion-daemon and legion-worker with no approval, and denied to
// agent-session with requester-not-listed.
// If this test fails because it is brittle, delete it.
func TestTheMergeProfileGoesToLegionsServices(t *testing.T) {
	set := legionSet(t)
	merge := servedProfile(t, set, "github.legion.merge")
	if want, _ := policy.AccessWord("write"); merge.Profile.GitHub == nil || !maps.Equal(merge.Profile.GitHub.Permissions, want) || merge.Profile.Allow != nil {
		t.Errorf("github.legion.merge is served as %+v (github %+v); want the write word's permissions and no allow", merge.Profile, merge.Profile.GitHub)
	}
	for _, service := range []string{"legion-daemon", "legion-worker"} {
		if d, err := set.Evaluate("github.legion.merge", policy.Requester{Service: service}, policy.Lifetime{}); err != nil || d.Outcome != policy.Automatic {
			t.Errorf("Evaluate(github.legion.merge, %s) = %+v, %v; want Automatic", service, d, err)
		}
	}
	if d, err := set.Evaluate("github.legion.merge", policy.Requester{Service: "agent-session"}, policy.Lifetime{}); err != nil || d.Outcome != policy.Deny || d.Reason != policy.ReasonRequesterNotListed {
		t.Errorf("Evaluate(github.legion.merge, agent-session) = %+v, %v; want Deny %s", d, err, policy.ReasonRequesterNotListed)
	}
}

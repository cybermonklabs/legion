package policy_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestOneLiveTokenTagRefusals(t *testing.T) {
	t.Parallel()
	const account = "robot-1@example-project.iam.gserviceaccount.com"
	for _, check := range []struct {
		name, tag, tier, kind, proxy string
		want                         string
	}{
		{"ordinary secret", "true", "human", "", "", "one-live-token-type"},
		{"false", "false", "human", "google-service-account", "", "one-live-token-malformed"},
		{"empty", "", "human", "google-service-account", "", "one-live-token-malformed"},
		{"agent tier", "true", "agent", "google-service-account", "", "one-live-token-tier"},
		{"proxy", "true", "human", "google-service-account", "gcp", "one-live-token-proxy"},
		{"allowed", "true", "human", "google-service-account", "", ""},
	} {
		t.Run(check.name, func(t *testing.T) {
			const name = "GCP_TOKEN"
			source := policytest.TypeSecret(name, owner, check.tier, check.kind, `{"service_account":"`+account+`"}`)
			source.Tags["one-live-token"] = check.tag
			if check.kind == "" {
				delete(source.Tags, "type")
			}
			if check.proxy != "" {
				source.Tags["proxy"] = check.proxy
			}
			loader := policytest.Loader(memory.New(source))
			loader.Configuration.ServiceAccounts = map[string]string{name: account}
			loader.Profiles = policytest.Profiles(t, policytest.KindsFile())
			found, err := loader.LoadOne(t.Context(), name)
			if err != nil || found.Reason != check.want || found.Served != (check.want == "") {
				t.Fatalf("LoadOne(%s) served = %t, reason = %q, err = %v; want reason %q", name, found.Served, found.Reason, err, check.want)
			}
		})
	}
}

func TestOneLiveTokenRefusesUntaggedAccountAlias(t *testing.T) {
	t.Parallel()
	const account = "robot-1@example-project.iam.gserviceaccount.com"
	source := func(name string) memory.Secret {
		return policytest.TypeSecret(name, owner, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
	}
	tagged, untagged := source("GCP_TAGGED"), source("GCP_UNTAGGED")
	tagged.Tags["one-live-token"] = "true"
	memoryStore := memory.New(tagged, untagged)
	loader := policytest.Loader(memoryStore)
	loader.Configuration.ServiceAccounts = map[string]string{
		"GCP_TAGGED": account, "GCP_UNTAGGED": account,
	}
	list, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	servedSecret(t, list, "GCP_TAGGED")
	refusedSecret(t, list, "GCP_UNTAGGED", "one-live-token-account")
	current, err := policy.NewCurrentOn(t.Context(), loader, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	found, err := current.RefreshOne(t.Context(), "GCP_UNTAGGED")
	if err != nil || found.Served || found.Reason != "one-live-token-account" {
		t.Fatalf("RefreshOne of untagged alias served = %t, reason = %q, err = %v", found.Served, found.Reason, err)
	}
	refusedSecret(t, current.Get(), "GCP_UNTAGGED", "one-live-token-account")
	untagged.Tags["one-live-token"] = "true"
	memoryStore.Put(untagged)
	if found, err := current.RefreshOne(t.Context(), "GCP_UNTAGGED"); err != nil || !found.Served {
		t.Fatalf("RefreshOne after tagging alias served = %t, reason = %q, err = %v", found.Served, found.Reason, err)
	}
	servedSecret(t, current.Get(), "GCP_UNTAGGED")
}

func TestOneLiveTokenRefusesProxiedProfiles(t *testing.T) {
	t.Parallel()
	tagged := policytest.TypeSecret("GCP_TAGGED", owner, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	tagged.Tags["one-live-token"] = "true"
	loader := policytest.Loader(memory.New(tagged))
	loader.Configuration.ServiceAccounts = map[string]string{"GCP_TAGGED": "robot-1@acme-deployment.iam.gserviceaccount.com"}
	loader.Profiles = policytest.Profiles(t, policytest.KindsFile(`{"name":"GCP_PROFILE","source":"GCP_TAGGED","proxy":"gcp"}`))
	current, err := policy.NewCurrentOn(t.Context(), loader, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	set := current.Get()
	if _, served := set.Secrets["GCP_PROFILE"]; served || set.ProxyRules().Lookup("GCP_PROFILE") != nil {
		t.Fatal("a proxied profile of a tagged source was served")
	}
}

// TestOneLiveTokenRefusesAProtectedAccountAsAMintSource: BROKER_SERVICE_ACCOUNT_MINT_SOURCES names
// the account of a one-live-token secret as the minting source of a stored secret (GCP_READER) and
// of a profile (GCP_PROFILE). Before the tag both are served; once a policy update tags the
// account's secret, the reload refuses both, each naming itself and the account, a bare Load
// refuses the stored one, and a reread answers the refusal. The control: a name whose minting
// source is an untagged account (GCP_CONTROL) stays served, and so does the tagged secret.
func TestOneLiveTokenRefusesAProtectedAccountAsAMintSource(t *testing.T) {
	t.Parallel()
	const (
		protected = "robot-1@example-project.iam.gserviceaccount.com"
		target    = "robot-2@example-project.iam.gserviceaccount.com"
		untagged  = "robot-3@example-project.iam.gserviceaccount.com"
	)
	secret := func(name, account string) memory.Secret {
		return policytest.TypeSecret(name, owner, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
	}
	tagged := secret("GCP_TAGGED", protected)
	memoryStore := memory.New(tagged, secret("GCP_READER", target), secret("GCP_SOURCE", target), secret("GCP_PLAIN", untagged), secret("GCP_CONTROL", target))
	loader := policytest.Loader(memoryStore)
	loader.Configuration.ServiceAccounts = map[string]string{
		"GCP_TAGGED": protected, "GCP_READER": target, "GCP_SOURCE": target, "GCP_PROFILE": target, "GCP_PLAIN": untagged, "GCP_CONTROL": target,
	}
	loader.Configuration.GoogleMintSources = map[string]string{"GCP_READER": protected, "GCP_PROFILE": protected, "GCP_CONTROL": untagged}
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(`{"name":"GCP_PROFILE","source":"GCP_SOURCE"}`))
	current, err := policy.NewCurrentOn(t.Context(), loader, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	servedSecret(t, current.Get(), "GCP_READER")
	servedProfile(t, current.Get(), "GCP_PROFILE")

	tagged.Tags[policy.TagOneLiveToken] = "true"
	memoryStore.Put(tagged)
	if err := current.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	set := current.Get()
	for _, refusal := range []policy.Refusal{
		refusedSecret(t, set, "GCP_READER", policy.ReasonOneLiveTokenMintSource),
		refusedProfile(t, set, "GCP_PROFILE", policy.ReasonOneLiveTokenMintSource),
	} {
		if !strings.Contains(refusal.Detail, protected) || !strings.Contains(refusal.Detail, "GCP_TAGGED") {
			t.Errorf("refusal detail %q does not name the protected account %s and its tagged secret", refusal.Detail, protected)
		}
	}
	if detail := set.Refused[policytest.ID("GCP_READER")].Detail; !strings.Contains(detail, "GCP_READER") {
		t.Errorf("GCP_READER's refusal %q does not name GCP_READER", detail)
	}
	if detail := set.Refused[profileKey("GCP_PROFILE")].Detail; !strings.Contains(detail, "GCP_PROFILE") {
		t.Errorf("GCP_PROFILE's refusal %q does not name GCP_PROFILE", detail)
	}
	if _, err := set.Evaluate("GCP_PROFILE", policy.Requester{}); !errors.Is(err, policy.ErrProfileRefused) {
		t.Errorf("Evaluate(GCP_PROFILE) = %v; want ErrProfileRefused", err)
	}
	if found, err := current.RefreshOne(t.Context(), "GCP_READER"); err != nil || found.Served || found.Reason != policy.ReasonOneLiveTokenMintSource {
		t.Errorf("RefreshOne(GCP_READER) served = %t, reason = %q, err = %v; want %s", found.Served, found.Reason, err, policy.ReasonOneLiveTokenMintSource)
	}
	servedSecret(t, current.Get(), "GCP_CONTROL")
	servedSecret(t, current.Get(), "GCP_TAGGED")
	bare, err := loader.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	refusedSecret(t, bare, "GCP_READER", policy.ReasonOneLiveTokenMintSource)
	servedSecret(t, bare, "GCP_CONTROL")
}

// TestARedundantProxyProfileRefusedAsAMintSourceDoesNotStopTheReload: a profile whose proxy
// string repeats its source's proxy tag is in the set's redundant-proxy list, and the reload
// writes ProxyKindRedundantMessage for it. Once a policy update tags the account its minting
// source names, the reload refuses it one-live-token-mint-source, after the profiles are applied,
// and goes on: it does not panic on the refused profile's list entry, and it writes no redundant
// line for it. Both shapes the redundant list takes: a google-service-account source behind the
// gcp kind, and a plain source behind github.
func TestARedundantProxyProfileRefusedAsAMintSourceDoesNotStopTheReload(t *testing.T) {
	// No t.Parallel: the log capture is global, so a parallel test's lines would land in it.
	const protected, target = "robot-1@example-project.iam.gserviceaccount.com", "robot-2@example-project.iam.gserviceaccount.com"
	google := func(name, account string) memory.Secret {
		return policytest.TypeSecret(name, owner, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
	}
	for _, shape := range []struct {
		name, kind string
		source     func() memory.Secret
	}{
		{"google source behind gcp", "gcp", func() memory.Secret { return policytest.Proxied(google("GCP_SOURCE", target), "gcp") }},
		{"plain source behind github", "github", func() memory.Secret {
			return policytest.Proxied(policytest.Secret("GCP_SOURCE", appOwner, policy.TierAgent, "plain-v1"), "github")
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			logged := policytest.CaptureLog(t)
			tagged := google("GCP_TAGGED", protected)
			store := memory.New(tagged, shape.source())
			loader := policytest.Loader(store, daemonService)
			loader.Configuration.ServiceAccounts = map[string]string{"GCP_TAGGED": protected, "GCP_SOURCE": target, "GCP_PROFILE": target}
			loader.Configuration.GoogleMintSources = map[string]string{"GCP_PROFILE": protected}
			loader.Profiles = policytest.Profiles(t, policytest.KindsFile(`{"name":"GCP_PROFILE","source":"GCP_SOURCE","proxy":"`+shape.kind+`"}`), daemonService)
			current, err := policy.NewCurrentOn(t.Context(), loader, time.Hour, nil)
			if err != nil {
				t.Fatal(err)
			}
			servedProfile(t, current.Get(), "GCP_PROFILE")
			if !strings.Contains(logged.String(), policy.ProxyKindRedundantMessage) {
				t.Fatalf("the boot wrote no %q line for GCP_PROFILE, so it is in no redundant-proxy list:\n%s", policy.ProxyKindRedundantMessage, logged.String())
			}
			tagged.Tags[policy.TagOneLiveToken] = "true"
			store.Put(tagged)
			boot := len(logged.String())
			var panicked any
			func() {
				defer func() { panicked = recover() }()
				err = current.Refresh(t.Context())
			}()
			if panicked != nil {
				t.Fatalf("the reload that refuses GCP_PROFILE as a minting source panicked: %v", panicked)
			}
			if err != nil {
				t.Fatal(err)
			}
			refusedProfile(t, current.Get(), "GCP_PROFILE", policy.ReasonOneLiveTokenMintSource)
			if reload := logged.String()[boot:]; strings.Contains(reload, policy.ProxyKindRedundantMessage) {
				t.Errorf("the reload wrote %q for the refused GCP_PROFILE:\n%s", policy.ProxyKindRedundantMessage, reload)
			}
		})
	}
}

// TestTheRevisionIdentityNamesTheMintSources: two loaders over one store that differ only in
// BROKER_SERVICE_ACCOUNT_MINT_SOURCES serve different sets (one serves GCP_READER, the other
// refuses it one-live-token-mint-source), so their revision identities differ: the minting
// sources are a member of the configuration the identity's configuration digest covers.
func TestTheRevisionIdentityNamesTheMintSources(t *testing.T) {
	t.Parallel()
	const protected, target = "robot-1@example-project.iam.gserviceaccount.com", "robot-2@example-project.iam.gserviceaccount.com"
	google := func(name, account string) memory.Secret {
		return policytest.TypeSecret(name, owner, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
	}
	tagged := google("GCP_TAGGED", protected)
	tagged.Tags[policy.TagOneLiveToken] = "true"
	store := memory.New(tagged, google("GCP_READER", target))
	without := policytest.Loader(store)
	without.Configuration.ServiceAccounts = map[string]string{"GCP_TAGGED": protected, "GCP_READER": target}
	with := without
	with.Configuration.GoogleMintSources = map[string]string{"GCP_READER": protected}
	var identities [2]string
	var served [2]bool
	for i, loader := range []policy.Loader{without, with} {
		current, err := policy.NewCurrentOn(t.Context(), loader, time.Hour, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, served[i] = current.Get().Secrets["GCP_READER"]
		set, err := loader.Load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if identities[i], err = policy.RevisionDigestForTest(loader, set); err != nil {
			t.Fatal(err)
		}
	}
	if !served[0] || served[1] {
		t.Fatalf("GCP_READER served without the minting source %t, with it %t; want served without and refused with", served[0], served[1])
	}
	if identities[0] == identities[1] {
		t.Errorf("the loaders with and without the minting source give one revision identity %s for two served sets", identities[0])
	}
}

// TestLoadRefusesEachUnservableSecretByNameWithTheExactLine pins every reason a secret under the
// prefix is refused, each handed to the set under its whole name in the store with its reason
// and its owner tag, while every other secret is still served: one person's malformed tag never
// freezes anyone else's policy. The owner is the tag as the store holds it, and empty for the two
// reasons that tag is itself the fault. A secret with no value and a tag or key fault is refused
// for the fault, which a value alone would not fix. The pod's first load over the same store
// writes the exact RefusedMessage line for each, marked first_load and in the order of the
// secrets' names. The one secret it serves carries shape=document, so the table holds both
// halves of that tag: a word the loader knows is carried into the Secret, and a word it does not
// is refused.
// If this test fails because it is brittle, delete it.
func TestLoadRefusesEachUnservableSecretByNameWithTheExactLine(t *testing.T) {
	refusals := map[string]struct {
		secret memory.Secret
		want   policy.Refusal
	}{}
	refuse := func(name, reason, refusedOwner string, edit func(*memory.Secret)) {
		s := policytest.Secret(name, owner, policy.TierAgent, "v")
		edit(&s)
		refusals[name] = struct {
			secret memory.Secret
			want   policy.Refusal
		}{s, policy.Refusal{Reason: reason, Owner: refusedOwner}}
	}
	refuse("NO_OWNER", policy.ReasonOwnerTagMissing, "", func(s *memory.Secret) { delete(s.Tags, policy.TagOwner) })
	refuse("GITHUB_LOGIN_OWNER", policy.ReasonOwnerTagMalformed, "", func(s *memory.Secret) { s.Tags[policy.TagOwner] = "octocat" })
	refuse("CASED_OWNER", policy.ReasonOwnerTagMalformed, "", func(s *memory.Secret) { s.Tags[policy.TagOwner] = "Person@Example.com" })
	refuse("EMPTY_OWNER", policy.ReasonOwnerTagMalformed, "", func(s *memory.Secret) { s.Tags[policy.TagOwner] = "" })
	refuse("UNREGISTERED_SERVICE", policy.ReasonOwnerTagMalformed, "", func(s *memory.Secret) { s.Tags[policy.TagOwner] = "dispatch" })
	refuse("NO_TIER", policy.ReasonTierTagMissing, owner, func(s *memory.Secret) { delete(s.Tags, policy.TagTier) })
	refuse("ADMIN_TIER", policy.ReasonTierTagMalformed, owner, func(s *memory.Secret) { s.Tags[policy.TagTier] = "admin" })
	refuse("CASED_TAG_KEY", policy.ReasonOwnerTagMissing, "", func(s *memory.Secret) {
		s.Tags["Owner"] = s.Tags[policy.TagOwner]
		delete(s.Tags, policy.TagOwner)
	})
	refuse("SERVICE_HUMAN", policy.ReasonServiceOwnerHumanTier, legion, func(s *memory.Secret) {
		s.Tags[policy.TagOwner], s.Tags[policy.TagTier] = legion, policy.TierHuman
	})
	refuse("MANAGED_KEY", policy.ReasonNotOnAgentSecretsKey, owner, func(s *memory.Secret) { s.OffKey = true })
	refuse("ANOTHER_KEY", policy.ReasonNotOnAgentSecretsKey, owner, func(s *memory.Secret) { s.OffKey = true })
	refuse("ANOTHER_KEYS_ALIAS", policy.ReasonNotOnAgentSecretsKey, owner, func(s *memory.Secret) { s.OffKey = true })
	refuse("NO_VALUE", policy.ReasonNoCurrentValue, owner, func(s *memory.Secret) { s.Value = "" })
	refuse("NO_TIER_NOR_VALUE", policy.ReasonTierTagMissing, owner, func(s *memory.Secret) {
		delete(s.Tags, policy.TagTier)
		s.Value = ""
	})
	refuse("MANAGED_KEY_NO_VALUE", policy.ReasonNotOnAgentSecretsKey, owner, func(s *memory.Secret) {
		s.OffKey = true
		s.Value = ""
	})

	wellTagged := policytest.Secret("WELL_TAGGED", owner, policy.TierAgent, "v")
	store := memory.New(wellTagged)
	want := map[string]policy.Refusal{}
	for name, r := range refusals {
		store.Put(r.secret)
		want[policytest.ID(name)] = r.want
	}
	badName := policytest.Secret("X", owner, policy.TierAgent, "v")
	badName.Name = policytest.Prefix + "Deel_Api_Key"
	store.Put(badName)
	want[badName.Name] = policy.Refusal{Reason: policy.ReasonNameMalformed, Owner: owner}

	logged := policytest.CaptureLog(t)
	loader := policytest.Loader(store, legion)
	set, err := loader.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(set.Secrets) != 1 || set.Secrets["WELL_TAGGED"].Name != "WELL_TAGGED" {
		t.Fatalf("served %+v, want only WELL_TAGGED", set.Secrets)
	}
	if !maps.Equal(set.Refused, want) {
		t.Errorf("Load refused\n%+v\nwant\n%+v", set.Refused, want)
	}
	if logged.String() != "" {
		t.Fatalf("Load logged; the state-change lines are Current's:\n%s", logged)
	}

	if _, err := policy.NewCurrent(t.Context(), loader, time.Hour); err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	var lines strings.Builder
	for _, id := range slices.Sorted(maps.Keys(want)) {
		lines.WriteString(refusedLine(id, want[id].Reason, want[id].Owner, true, ""))
	}
	lines.WriteString(noProfilesLine)
	if logged.String() != lines.String() {
		t.Errorf("the first load logged:\n%s\nwant one line for each refused secret, in the order of their names, then the profiles line:\n%s", logged, lines.String())
	}
}

// TestReloadServesASecretOnceItIsGivenAValue pins that a secret created and tagged without a value
// is left out of the live policy, and that the reload after its value is put serves it, with no
// restart. The first load writes its refusal once, marked first_load, the reloads that find it
// still without a value write nothing, and the reload that serves it writes the one line that
// says so (now=servable). Its synctest bubble (testwait.Bubble) waits for the reload goroutine
// to return.
func TestReloadServesASecretOnceItIsGivenAValue(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		const interval = 10 * time.Millisecond
		store := memory.New(policytest.Secret("SEEDED_LATER", owner, policy.TierHuman, ""))
		logged := policytest.CaptureLog(t)
		cur, err := policy.NewCurrent(t.Context(), policytest.Loader(store), interval)
		if err != nil {
			t.Fatalf("NewCurrent: %v", err)
		}
		if _, served := cur.Get().Secrets["SEEDED_LATER"]; served {
			t.Fatalf("served SEEDED_LATER before it had a value: %+v", cur.Get().Secrets)
		}
		refused := refusedLine(policytest.ID("SEEDED_LATER"), policy.ReasonNoCurrentValue, owner, true, "") + noProfilesLine
		time.Sleep(3 * interval)
		synctest.Wait()
		if logged.String() != refused {
			t.Fatalf("logged:\n%s\nwant the first load's lines alone:\n%s", logged, refused)
		}

		store.Put(policytest.Secret("SEEDED_LATER", owner, policy.TierHuman, "seeded-v1"))
		awaitQuiet(t, "the reload after its value was put to serve SEEDED_LATER", func() (string, bool) {
			name := cur.Get().Secrets["SEEDED_LATER"].Name
			return name, name == "SEEDED_LATER"
		})
		if want := refused + servableLine(policytest.ID("SEEDED_LATER"), policy.ReasonNoCurrentValue, owner, "servable"); logged.String() != want {
			t.Fatalf("logged:\n%s\nwant:\n%s", logged, want)
		}
	})
}

// failingSecrets fails List once failing is set, with the error AWS Secrets Manager answers a
// caller over its rate, as the AWS store words a failed listing.
type failingSecrets struct {
	*memory.Store
	mu      sync.Mutex
	failing bool
}

func (f *failingSecrets) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	f.mu.Lock()
	failing := f.failing
	f.mu.Unlock()
	if failing {
		return nil, fmt.Errorf("list secrets under %s: %w", prefix, errors.New("ThrottlingException: Rate exceeded"))
	}
	return f.Store.List(ctx, prefix, opts)
}

// TestReloadKeepsThePolicyWhenSecretsManagerFails pins the live policy across reloads: a tag edit
// takes effect on the next tick, a reload that cannot reach Secrets Manager logs the exact
// LoadFailedMessage line and keeps the previous policy, and a first load that fails fails the
// broker's boot. Its synctest bubble (testwait.Bubble) waits for the reload goroutine to return,
// so no failed reload logs into a later test's capture.
// If this test fails because it is brittle, delete it.
func TestReloadKeepsThePolicyWhenSecretsManagerFails(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		store := &failingSecrets{Store: memory.New(policytest.Secret("DEEL_API_KEY", owner, policy.TierAgent, "v"))}
		loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: policytest.Prefix}}
		logged := policytest.CaptureLog(t)
		cur, err := policy.NewCurrent(t.Context(), loader, 10*time.Millisecond)
		if err != nil {
			t.Fatalf("NewCurrent: %v", err)
		}
		first := cur.Get()

		store.Put(policytest.Secret("DEEL_API_KEY", owner, policy.TierHuman, "v"))
		awaitQuiet(t, "the reload after the tag edit to serve DEEL_API_KEY at the human tier", func() (string, bool) {
			tier := cur.Get().Secrets["DEEL_API_KEY"].Tier
			return tier, tier == policy.TierHuman
		})
		if cur.Get().Version == first.Version {
			t.Fatalf("a tag edit left the version at %s", first.Version)
		}

		edited := cur.Get()
		store.mu.Lock()
		store.failing = true
		store.mu.Unlock()
		const failed = "ERROR agent secret policy load failed; previous policy kept error=\"list secrets under " + policytest.Prefix + ": ThrottlingException: Rate exceeded\"\n"
		awaitQuiet(t, "the failed reload's line", func() (string, bool) {
			log := logged.String()
			return log, strings.Contains(log, failed)
		})
		if cur.Get() != edited {
			t.Fatalf("a failed reload replaced the policy: %+v", cur.Get())
		}

		if _, err := policy.NewCurrent(t.Context(), loader, time.Hour); err == nil {
			t.Fatal("NewCurrent with Secrets Manager failing = nil error, want the first load's failure")
		}
	})
}

// awaitQuiet waits, inside a bubble testwait.Bubble runs, until read holds, asking it only once
// every other goroutine of the bubble is durably blocked (synctest.Wait), so it reads what a
// reload left once that reload has run to its end. It is testwait.Until, whose pace steps the
// bubble's clock and so the reload ticker, at no cost in real time.
func awaitQuiet[T any](t testing.TB, what string, read func() (T, bool)) T {
	t.Helper()
	return testwait.Until(t, what, func() (T, bool) {
		synctest.Wait()
		return read()
	})
}

// TestVersionNamesThePolicyNotItsValues pins that the version is a function of the served policy
// alone: a value change gives the same version, and any owner, tier or name change gives another.
// That the listing's order gives none and a source's change gives another is the AWS store's
// half, over ListSecrets (secretstore/aws, TestVersionNamesThePolicyNotItsListingOrder).
func TestVersionNamesThePolicyNotItsValues(t *testing.T) {
	load := func(ss ...memory.Secret) string {
		t.Helper()
		set, err := policytest.Loader(memory.New(ss...)).Load(context.Background())
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return set.Version
	}
	a := policytest.Secret("A_KEY", owner, policy.TierAgent, "v")
	b := policytest.Secret("B_KEY", policy.OwnerShared, policy.TierHuman, "v")
	base := load(a, b)
	value := b
	value.Value = "another value"
	if load(a, value) != base {
		t.Fatal("a value change gave another version; the version names the policy, not the values")
	}
	for name, changed := range map[string]memory.Secret{
		"owner": policytest.Secret("B_KEY", other, policy.TierHuman, "v"),
		"tier":  policytest.Secret("B_KEY", policy.OwnerShared, policy.TierAgent, "v"),
		"name":  policytest.Secret("C_KEY", policy.OwnerShared, policy.TierHuman, "v"),
	} {
		if load(a, changed) == base {
			t.Errorf("a changed %s left the version unchanged", name)
		}
	}
}

// TestTheProfileDigestIsInTheVersion pins the three things a profiles file may do to a
// deployment's policy version. A deployment with no profiles file gives every secret an empty
// digest; a file whose one profile serves nothing (its source is absent) leaves the version
// exactly where such a deployment has it, so the file alone ends no running grant; and a profile
// of one secret's own name, behind the kind its proxy string names, moves it, as an edit of that
// entry moves it again, which is what ends the grants that entry affects.
// If this test fails because it is brittle, delete it.
func TestTheProfileDigestIsInTheVersion(t *testing.T) {
	store := memory.New(
		policytest.Secret("A_KEY", owner, policy.TierAgent, "v"),
		policytest.Secret("B_KEY", policy.OwnerShared, policy.TierHuman, "v"),
	)
	served := func(profiles ...string) *policy.Set {
		t.Helper()
		if profiles == nil {
			return policytest.Current(t, store).Get()
		}
		return policytest.ProfiledCurrent(t, store, policytest.KindsFile(profiles...)).Get()
	}
	none := served()
	for _, name := range []string{"A_KEY", "B_KEY"} {
		if d := none.Secrets[name].ProfileDigest; d != "" {
			t.Errorf("a deployment with no profiles file gave %s the digest %q, want none", name, d)
		}
	}
	if unnamed := served(`{"name": "OTHER_KEY", "proxy": "example"}`); unnamed.Version != none.Version {
		t.Errorf("a profile that serves nothing moved the version to %s, want %s", unnamed.Version, none.Version)
	}
	named := served(`{"name": "B_KEY", "proxy": "example"}`)
	if got := named.Secrets["B_KEY"].ProfileDigest; got == "" {
		t.Error("B_KEY, which a profile holds, has no digest")
	}
	if named.Version == none.Version {
		t.Error("a secret a profile holds left the version unchanged")
	}
	if changed := served(`{"name": "B_KEY", "proxy": "github"}`); changed.Version == named.Version {
		t.Error("a changed entry left the version unchanged")
	}
}

// goldenFixture is a fixed namespace whose Version a full Load produced at legion main 7544b767,
// before NewSet existed. A change to the digest's bytes or order fails TestGoldenDigest, and the
// production digests (requests.rules_version rows) would shift with it.
func goldenFixture() *memory.Store {
	return memory.New(
		policytest.Secret("A0", "ada@example.com", policy.TierAgent, "v1"),
		policytest.Secret("A_B", "ada@example.com", policy.TierHuman, "v1"),
		policytest.Secret("DEEL_API_KEY", policy.OwnerShared, policy.TierHuman, "v1"),
	)
}

// If this test fails because it is brittle, delete it.
func TestGoldenDigest(t *testing.T) {
	const want = "252a3be479774f1163b99a7fbeeec17d523eb5e7048d54f90b8cb5e702fc16ca"
	set, err := policytest.Loader(arnSourced{goldenFixture()}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if set.Version != want {
		t.Fatalf("Version = %s, want the pre-change golden %s: the digest bytes or order changed", set.Version, want)
	}
}

// TestGoldenDigestWithTypeAndMaxGrant pins the lines of secrets that carry a max-grant or
// github-owners: a type is in the Source (TypeSource), and the two tags are a fifth field in
// time.Duration's own form (0s for none) and a sixth (empty for none). The expected value is the
// SHA-256 of the lines printed by hand, so it holds the bytes, not just their stability:
// printf 'A_B\tada@example.com\thuman\t<arn>/a-b\nA0\t…\tagent\t<arn>/a0\n
// DEEL_API_KEY\tshared\thuman\t<arn>/deel-api-key\n
// GOLDEN_APP\tada@example.com\tagent\tmint:github-app:<arn>/golden-app\t0s\tacme ada\n
// GOLDEN_TYPE\tada@example.com\tagent\tmint:google-login:<arn>/golden-type\t1h0m0s\t\n' | sha256sum,
// with <arn> arn:aws:secretsmanager:local:000000000000:secret:example/agent-secrets.
// If this test fails because it is brittle, delete it.
func TestGoldenDigestWithTypeAndMaxGrant(t *testing.T) {
	store := goldenFixture()
	secretType := policytest.TypeSecret("GOLDEN_TYPE", "ada@example.com", policy.TierAgent, policy.TypeGoogleLogin, "v1")
	secretType.Tags[policy.TagMaxGrant] = "1h"
	store.Put(secretType)
	app := policytest.TypeSecret("GOLDEN_APP", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, "v1")
	app.Tags[policy.TagGitHubOwners] = "Ada  acme"
	store.Put(app)
	const want = "2baba37d254f41d900fc8e07b45a97c870e2049d9ee96ecaef7c20fab84af71d"
	set, err := policytest.Loader(arnSourced{store}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if set.Version != want {
		t.Fatalf("Version = %s, want the type golden %s", set.Version, want)
	}
}

// TestGoldenDigestWithScopesAndAdmin pins the lines of secrets that carry a scopes or an admin
// tag: NewSet ends such a line, after the requesters list, with "\tscopes=<list>" and then
// "\tadmin=true". A google-service-account secret carrying neither writes the bytes it wrote
// before the two tags existed, so no deployed secret's digest shifts when a release adds them,
// and each tag gives the secret a line, and a version, of its own. The expected values are the
// SHA-256 of the lines printed by hand, so they hold the bytes and not just their stability:
// printf 'A_B\tada@example.com\thuman\t<arn>/a-b\nA0\t…\tagent\t<arn>/a0\n
// DEEL_API_KEY\tshared\thuman\t<arn>/deel-api-key\n
// GOLDEN_ACCOUNT\tada@example.com\thuman\tmint:google-service-account:<arn>/golden-account
// \t1h0m0s\t\trequesters=ada@example.com<tail>\n' | sha256sum, with <arn>
// arn:aws:secretsmanager:local:000000000000:secret:example/agent-secrets and <tail> empty,
// "\tscopes=admin.directory.group apps.groups.settings" or "\tadmin=true".
// If this test fails because it is brittle, delete it.
func TestGoldenDigestWithScopesAndAdmin(t *testing.T) {
	version := func(edit func(*memory.Secret)) string {
		t.Helper()
		store := goldenFixture()
		account := policytest.TypeSecret("GOLDEN_ACCOUNT", "ada@example.com", policy.TierHuman,
			policy.TypeGoogleServiceAccount, `{"service_account": "releases@example-project.iam.gserviceaccount.com"}`)
		edit(&account)
		store.Put(account)
		set, err := policytest.Loader(arnSourced{store}).Load(context.Background())
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return set.Version
	}
	for name, tc := range map[string]struct {
		want string
		edit func(*memory.Secret)
	}{
		"neither tag": {"e918b72687a566e455b7d59585df0e5ac6edd7529ac1d9822ff7b8a7115c20e8", func(*memory.Secret) {}},
		"scopes": {"04a5ed5dd44be3bfa0f6bf2b28d9035ad8976b3a48cac2899d2dce10e4922130", func(s *memory.Secret) {
			s.Tags[policy.TagScopes] = "apps.groups.settings  admin.directory.group"
		}},
		"admin": {"3327086f9c271078a77058b80d6ac88623de5ae6f0ced1bc36bad6a737518b24", func(s *memory.Secret) {
			s.Tags[policy.TagAdmin] = "true"
		}},
	} {
		if got := version(tc.edit); got != tc.want {
			t.Errorf("Version with %s = %s, want the golden %s", name, got, tc.want)
		}
	}
}

// TestALeftoverShapeTagIsIgnored: a shape tag is no tag of this broker's. A secret a writer left
// one on loads exactly as it would without it, whatever word the tag holds — a word the tag once
// took and a word it never did alike — and the namespace's version is the version of the same
// namespace with the tags removed, so no leftover tag moves a deployment's policy version.
func TestALeftoverShapeTagIsIgnored(t *testing.T) {
	load := func(leftover map[string]string) *policy.Set {
		t.Helper()
		store := goldenFixture()
		for name, word := range leftover {
			s := policytest.Secret(name, policy.OwnerShared, policy.TierHuman, "v1")
			if word != "" {
				s.Tags["shape"] = word
			}
			store.Put(s)
		}
		set, err := policytest.Loader(store).Load(context.Background())
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return set
	}
	tagged := load(map[string]string{"DEEL_API_KEY": "token", "SECOND_KEY": "bogus"})
	for _, name := range []string{"DEEL_API_KEY", "SECOND_KEY"} {
		if _, served := tagged.Secrets[name]; !served {
			t.Errorf("%s carrying a leftover shape tag is not served; refused %+v", name, tagged.Refused)
		}
	}
	if plain := load(map[string]string{"DEEL_API_KEY": "", "SECOND_KEY": ""}); tagged.Version != plain.Version {
		t.Errorf("the version with leftover shape tags is %s, want the version without them, %s", tagged.Version, plain.Version)
	}
}

// TestMergedSetVersionEqualsAFullLoads pins the digest contract: building the same contents by a
// full Load and by single-name merges gives byte-equal Versions — including names whose slug order
// differs from their Name order ("A_B" vs "A0": '-' < '0' but '_' > '0').
func TestMergedSetVersionEqualsAFullLoads(t *testing.T) {
	store := memory.New(policytest.Secret("A0", "ada@example.com", policy.TierAgent, "v1"))
	cur := policytest.Current(t, store)
	store.Put(policytest.Secret("A_B", "ada@example.com", policy.TierAgent, "v1"))
	if lk, err := cur.RefreshOne(context.Background(), "A_B"); err != nil || !lk.Served {
		t.Fatalf("RefreshOne(A_B) = %+v, %v", lk, err)
	}
	merged := cur.Get().Version
	full, err := policytest.Loader(store).Load(context.Background())
	if err != nil || full.Version != merged {
		t.Fatalf("merged Version %s != full load's %s (%v)", merged, full.Version, err)
	}
}

// TestLoadOneAnswersOneNameByLoadsRules pins LoadOne against Load for the same secret: served, or
// refused with the reason and the owner Load hands to the set for it (the owner empty for a
// reason that is the owner tag's own), or absent - none exists, or it is scheduled for deletion -
// which is no refusal. Like Load it logs nothing: the lines are Current's. A name no secret can
// carry is ErrNameInvalid.
func TestLoadOneAnswersOneNameByLoadsRules(t *testing.T) {
	deleting := policytest.Secret("DELETING", owner, policy.TierAgent, "v")
	deleting.DeletedAt = new(time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC))
	noOwner := policytest.Secret("NO_OWNER", owner, policy.TierAgent, "v")
	delete(noOwner.Tags, policy.TagOwner)
	store := memory.New(
		policytest.Secret("SERVED", owner, policy.TierHuman, "v"),
		policytest.Secret("ADMIN_TIER", owner, "admin", "v"),
		noOwner,
		deleting,
	)
	loader := policytest.Loader(store)
	logged := policytest.CaptureLog(t)
	ctx := context.Background()
	set, err := loader.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, listed := set.Secrets["DELETING"]; listed {
		t.Fatalf("Load served a secret scheduled for deletion: %+v", set.Secrets)
	}

	lk, err := loader.LoadOne(ctx, "SERVED")
	if s := lk.Secret; err != nil || !lk.Served || lk.Reason != "" || s.Name != "SERVED" || s.Owner != owner || s.Tier != policy.TierHuman || s.Source != policytest.Source("SERVED") {
		t.Fatalf("LoadOne(SERVED) = %+v, %v; want it served, %s's, human, read by its ARN", lk, err, owner)
	}
	for name, want := range map[string]policy.Refusal{
		"ADMIN_TIER": {Reason: policy.ReasonTierTagMalformed, Owner: owner},
		"NO_OWNER":   {Reason: policy.ReasonOwnerTagMissing},
		"MISSING":    {Reason: policy.ReasonAbsent},
		"DELETING":   {Reason: policy.ReasonAbsent},
	} {
		lk, err := loader.LoadOne(ctx, name)
		if err != nil || lk.Served || lk.Reason != want.Reason || lk.Owner != want.Owner {
			t.Errorf("LoadOne(%s) = %+v, %v; want unserved for %s, owner %q", name, lk, err, want.Reason, want.Owner)
		}
		if loaded, refused := set.Refused[policytest.ID(name)]; refused != (want.Reason != policy.ReasonAbsent) || refused && loaded != want {
			t.Errorf("Load refused %s as %+v (%t), want the refusal LoadOne answers, %+v", name, loaded, refused, want)
		}
	}
	if logged.String() != "" {
		t.Errorf("LoadOne and Load logged %q, want nothing: the lines are Current's", logged.String())
	}
	if _, err := loader.LoadOne(ctx, "serv-ed"); !errors.Is(err, policy.ErrNameInvalid) {
		t.Errorf("LoadOne(serv-ed) = %v, want ErrNameInvalid", err)
	}
}

// TestLoadOneMakesNoCallForAnIDPastSecretsManagersNameLimit pins the 512-character limit on a
// secret's name: a request name whose id under the prefix is exactly that long is described as any
// other, and one a character longer is ErrNameInvalid with no DescribeSecret made, since Secrets
// Manager refuses a longer SecretId as invalid input rather than answering it not found.
func TestLoadOneMakesNoCallForAnIDPastSecretsManagersNameLimit(t *testing.T) {
	store := memory.New()
	count := &secretstoretest.Counting{Store: store}
	loader := policytest.Loader(count)
	ctx := context.Background()

	atLimit := "A" + strings.Repeat("B", 512-len(policytest.Prefix)-1)
	if lk, err := loader.LoadOne(ctx, atLimit); err != nil || lk.Served || lk.Reason != policy.ReasonAbsent || count.Describes.Load() != 1 {
		t.Fatalf("LoadOne(a name whose id is 512 characters) = %+v, %v after %d DescribeSecret calls; want absent after one", lk, err, count.Describes.Load())
	}
	if lk, err := loader.LoadOne(ctx, atLimit+"C"); !errors.Is(err, policy.ErrNameInvalid) || count.Describes.Load() != 1 {
		t.Fatalf("LoadOne(a name whose id is 513 characters) = %+v, %v after %d DescribeSecret calls; want ErrNameInvalid with no further call", lk, err, count.Describes.Load())
	}
}

// samplesOf is every sample of metric the registry serves, one per line in the order the scrape
// writes them.
func samplesOf(t *testing.T, registry *metrics.Registry, metric string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var samples strings.Builder
	for line := range strings.Lines(recorder.Body.String()) {
		if strings.HasPrefix(line, metric+"{") {
			samples.WriteString(line)
		}
	}
	return samples.String()
}

// TestLoadCountsEachStoreReadByWhatItRead pins broker_policy_store_reads_total, the observable
// for "this pod read the store": each List a Load makes is one read="list", each Describe a
// LoadOne makes is one read="describe" whatever it found (served or absent), a List the store
// fails is counted all the same, since it was asked of the store, and a name no secret can carry
// makes no call and counts nothing.
// If this test fails because it is brittle, delete it.
func TestLoadCountsEachStoreReadByWhatItRead(t *testing.T) {
	store := &failingSecrets{Store: memory.New(policytest.Secret("SERVED", owner, policy.TierAgent, "v"))}
	registry := metrics.New()
	loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: policytest.Prefix}, StoreReads: policy.NewStoreReads(registry)}
	ctx := context.Background()

	for _, step := range []struct {
		name string
		read func() error
		want string
	}{
		{"a whole-namespace load", func() error { _, err := loader.Load(ctx); return err },
			`broker_policy_store_reads_total{read="list"} 1` + "\n"},
		{"a reread of a secret the store serves", func() error { _, err := loader.LoadOne(ctx, "SERVED"); return err },
			`broker_policy_store_reads_total{read="describe"} 1` + "\n" + `broker_policy_store_reads_total{read="list"} 1` + "\n"},
		{"a reread of a name the store does not hold", func() error { _, err := loader.LoadOne(ctx, "MISSING"); return err },
			`broker_policy_store_reads_total{read="describe"} 2` + "\n" + `broker_policy_store_reads_total{read="list"} 1` + "\n"},
		{"a name no secret can carry", func() error {
			if _, err := loader.LoadOne(ctx, "serv-ed"); !errors.Is(err, policy.ErrNameInvalid) {
				return fmt.Errorf("LoadOne(serv-ed) = %v, want ErrNameInvalid", err)
			}
			return nil
		}, `broker_policy_store_reads_total{read="describe"} 2` + "\n" + `broker_policy_store_reads_total{read="list"} 1` + "\n"},
		{"a load the store fails", func() error {
			store.mu.Lock()
			store.failing = true
			store.mu.Unlock()
			if _, err := loader.Load(ctx); err == nil {
				return errors.New("Load with the store failing = nil error, want the List's failure")
			}
			return nil
		}, `broker_policy_store_reads_total{read="describe"} 2` + "\n" + `broker_policy_store_reads_total{read="list"} 2` + "\n"},
	} {
		if err := step.read(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := samplesOf(t, registry, "broker_policy_store_reads_total"); got != step.want {
			t.Fatalf("after %s the counter reads\n%s\nwant\n%s", step.name, got, step.want)
		}
	}
}

// TestRequestersLoad pins what the loader makes of a requesters tag, each refusal handed to the
// set with its own reason and its owner: a list it cannot read at all
// is requesters-malformed, an entry naming a service this deployment does not register included;
// a google-service-account secret whose grants are unbounded, or bounded past an hour, is
// max-grant-required, the cap its type demands; and one whose requesters are not its own person
// owner is requesters-not-owner, a missing list included. The well-tagged secret beside them is
// served, so the rules refuse these secrets and not every secret. A secret that merely lists its
// requesters is held to no cap of its own: SERVED_KEY carries one, but dropping it would leave
// the secret served.
func TestRequestersLoad(t *testing.T) {
	const (
		person = "person@example.com"
		other  = "other@example.com"
		daemon = "legion-daemon"
	)
	type refusal struct {
		secret memory.Secret
		reason string
	}
	refusals := map[string]refusal{}
	refuse := func(name, reason string, edit func(*memory.Secret)) {
		s := policytest.ListedSecret(name, person, policy.TierAgent, person, "v")
		edit(&s)
		refusals[name] = refusal{s, reason}
	}
	refuseType := func(name, reason string, edit func(*memory.Secret)) {
		s := policytest.TypeSecret(name, person, policy.TierAgent, policy.TypeGoogleServiceAccount,
			`{"service_account": "releases@example-project.iam.gserviceaccount.com"}`)
		edit(&s)
		refusals[name] = refusal{s, reason}
	}
	refuse("COMMA_LIST", policy.ReasonRequestersMalformed, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = person + "," + daemon
	})
	refuse("EMPTY_LIST", policy.ReasonRequestersMalformed, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = "  "
	})
	refuse("CASED_EMAIL", policy.ReasonRequestersMalformed, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = "Person@Example.com"
	})
	refuse("UNKNOWN_SERVICE", policy.ReasonRequestersMalformed, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = "dispatch"
	})
	refuseType("ACCOUNT_NO_MAX_GRANT", policy.ReasonMaxGrantRequired, func(s *memory.Secret) {
		delete(s.Tags, policy.TagMaxGrant)
	})
	refuseType("ACCOUNT_LONG_MAX_GRANT", policy.ReasonMaxGrantRequired, func(s *memory.Secret) {
		s.Tags[policy.TagMaxGrant] = "2h"
	})
	refuseType("ACCOUNT_NO_LIST", policy.ReasonRequestersNotOwner, func(s *memory.Secret) {
		delete(s.Tags, policy.TagRequesters)
	})
	refuseType("ACCOUNT_TWO_PEOPLE", policy.ReasonRequestersNotOwner, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = person + " " + other
	})
	refuseType("ACCOUNT_ANOTHER_PERSON", policy.ReasonRequestersNotOwner, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = other
	})

	served := policytest.ListedSecret("SERVED_KEY", person, policy.TierAgent, person, "v")
	store := memory.New(served)
	for _, r := range refusals {
		store.Put(r.secret)
	}

	set, err := policytest.Loader(store, daemon).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(set.Secrets) != 1 || set.Secrets["SERVED_KEY"].Requesters != person {
		t.Fatalf("served %+v, want only SERVED_KEY, listing %s", set.Secrets, person)
	}
	want := map[string]policy.Refusal{}
	for name, r := range refusals {
		want[policytest.ID(name)] = policy.Refusal{Reason: r.reason, Owner: person}
	}
	if !maps.Equal(set.Refused, want) {
		t.Errorf("refused\n%+v\nwant each refusal with its own reason\n%+v", set.Refused, want)
	}

	unregistered := policytest.ListedSecret("SERVICE_LIST_KEY", person, policy.TierAgent, daemon, "v")
	bare, err := policytest.Loader(memory.New(unregistered)).Load(context.Background())
	if err != nil {
		t.Fatalf("Load with no registered services: %v", err)
	}
	if len(bare.Secrets) != 0 {
		t.Errorf("a loader registering no service served %+v, want the list naming %s refused", bare.Secrets, daemon)
	}
	if want := (policy.Refusal{Reason: policy.ReasonRequestersMalformed, Owner: person}); bare.Refused[policytest.ID("SERVICE_LIST_KEY")] != want || len(bare.Refused) != 1 {
		t.Errorf("refused %+v, want SERVICE_LIST_KEY alone, as %+v", bare.Refused, want)
	}
}

// TestAdminCap pins every rule the admin tag and the scopes tag bring, both ways, driven through
// the loader as TestRequestersLoad is: the refusal a row reads is the one the load hands to the
// set, not TagRules' answer called directly. An admin secret is human tier, names its
// requesters and caps its grants at an hour, so every release of it is approved, asked for by
// someone it names and short enough to review while it is live; a secret that merely lists its
// requesters keeps its own cap, or none, whatever its tier. A google-service-account secret
// carries that same hour's cap, is asked for by its one person owner, and may name registered
// services beside that owner only at human tier and only where the deployment binds it to an
// account that is not one person's own dev-<name> one. The scopes tag is read on that type alone.
func TestAdminCap(t *testing.T) {
	const (
		person       = "person@example.com"
		other        = "other@example.com"
		daemon       = "legion-daemon"
		fleetAccount = "releases@example-project.iam.gserviceaccount.com"
		devAccount   = "dev-person@example-agent-identities.iam.gserviceaccount.com"
		accountValue = `{"service_account": "releases@example-project.iam.gserviceaccount.com"}`
	)
	adminSecret := func(name, tier string, edit func(*memory.Secret)) memory.Secret {
		s := policytest.ListedSecret(name, person, tier, person, "v")
		s.Tags[policy.TagAdmin] = "true"
		edit(&s)
		return s
	}
	loginSecret := func(name, tier string, edit func(*memory.Secret)) memory.Secret {
		s := policytest.TypeSecret(name, person, tier, policy.TypeGoogleLogin, "v")
		s.Tags[policy.TagRequesters] = person
		edit(&s)
		return s
	}
	accountSecret := func(name, tier string, edit func(*memory.Secret)) memory.Secret {
		s := policytest.TypeSecret(name, person, tier, policy.TypeGoogleServiceAccount, accountValue)
		edit(&s)
		return s
	}
	unedited := func(*memory.Secret) {}
	nameOf := func(s memory.Secret) string {
		return policy.SlugToName(strings.TrimPrefix(s.Name, policytest.Prefix))
	}

	served := []memory.Secret{
		adminSecret("ADMIN_KEY", policy.TierHuman, unedited),
		loginSecret("LISTED_HUMAN", policy.TierHuman, unedited),
		loginSecret("LISTED_AGENT", policy.TierAgent, unedited),
		loginSecret("LISTED_LONG_CAP", policy.TierHuman, func(s *memory.Secret) {
			s.Tags[policy.TagMaxGrant] = "12h"
		}),
		accountSecret("ACCOUNT_DAEMON", policy.TierHuman, func(s *memory.Secret) {
			s.Tags[policy.TagRequesters] = person + " " + daemon
		}),
	}
	refusals := map[string]struct {
		secret memory.Secret
		reason string
	}{}
	refuse := func(secret memory.Secret, reason string) {
		refusals[nameOf(secret)] = struct {
			secret memory.Secret
			reason string
		}{secret, reason}
	}
	refuse(adminSecret("ADMIN_NO_CAP", policy.TierHuman, func(s *memory.Secret) {
		delete(s.Tags, policy.TagMaxGrant)
	}), policy.ReasonMaxGrantRequired)
	refuse(adminSecret("ADMIN_LONG_CAP", policy.TierHuman, func(s *memory.Secret) {
		s.Tags[policy.TagMaxGrant] = "2h"
	}), policy.ReasonMaxGrantRequired)
	refuse(adminSecret("ADMIN_AGENT_TIER", policy.TierAgent, unedited), policy.ReasonAdminTier)
	refuse(adminSecret("ADMIN_NO_LIST", policy.TierHuman, func(s *memory.Secret) {
		delete(s.Tags, policy.TagRequesters)
	}), policy.ReasonAdminRequesters)
	refuse(adminSecret("ADMIN_YES", policy.TierHuman, func(s *memory.Secret) {
		s.Tags[policy.TagAdmin] = "yes"
	}), policy.ReasonAdminMalformed)
	refuse(accountSecret("ACCOUNT_NO_CAP", policy.TierHuman, func(s *memory.Secret) {
		delete(s.Tags, policy.TagMaxGrant)
	}), policy.ReasonMaxGrantRequired)
	refuse(accountSecret("ACCOUNT_SERVICE_AGENT", policy.TierAgent, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = person + " " + daemon
	}), policy.ReasonRequestersNotOwner)
	refuse(accountSecret("ACCOUNT_TWO_PEOPLE", policy.TierHuman, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = person + " " + other
	}), policy.ReasonRequestersNotOwner)
	refuse(accountSecret("ACCOUNT_DEV_BOUND", policy.TierHuman, func(s *memory.Secret) {
		s.Tags[policy.TagRequesters] = person + " " + daemon
	}), policy.ReasonRequestersNotOwner)
	appScopes := policytest.TypeSecret("APP_SCOPES", person, policy.TierAgent, policy.TypeGitHubApp, "v")
	appScopes.Tags[policy.TagScopes] = "cloud-platform"
	refuse(appScopes, policy.ReasonScopesType)
	refuse(accountSecret("ACCOUNT_BAD_SCOPES", policy.TierHuman, func(s *memory.Secret) {
		s.Tags[policy.TagScopes] = "cloud-platform,bigquery"
	}), policy.ReasonScopesMalformed)

	store := memory.New(served...)
	for _, r := range refusals {
		store.Put(r.secret)
	}
	loader := policytest.Loader(store, daemon)
	loader.Configuration.ServiceAccounts = map[string]string{"ACCOUNT_DAEMON": fleetAccount, "ACCOUNT_DEV_BOUND": devAccount}

	set, err := loader.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, s := range served {
		if _, ok := set.Secrets[nameOf(s)]; !ok {
			t.Errorf("%s was refused, want it served", nameOf(s))
		}
	}
	if len(set.Secrets) != len(served) {
		t.Errorf("served %+v, want only the %d rows the rules allow", set.Secrets, len(served))
	}
	if !set.Secrets["ADMIN_KEY"].Admin {
		t.Errorf("ADMIN_KEY = %+v, want it served as an administrator's secret", set.Secrets["ADMIN_KEY"])
	}
	want := map[string]policy.Refusal{}
	for name, r := range refusals {
		want[policytest.ID(name)] = policy.Refusal{Reason: r.reason, Owner: person}
	}
	if !maps.Equal(set.Refused, want) {
		t.Errorf("refused\n%+v\nwant each refusal with its own reason\n%+v", set.Refused, want)
	}
}

// TestNewSetDigest pins what a requesters tag does to the digest: two spellings of one list — the
// entries in another order, separated by more space — are one policy and one version, a changed
// list is another, and a namespace that carries no requesters digests to the bytes it digested
// before the tag existed, written out here, so a change that moved them fails. The expected value
// is the SHA-256 of the lines printed by hand:
// printf 'LIMITED_KEY\tada@example.com\thuman\t<arn>/limited-key\t1h0m0s\t\n
// PLAIN_KEY\tada@example.com\tagent\t<arn>/plain-key\n' | sha256sum, with <arn>
// arn:aws:secretsmanager:local:000000000000:secret:example/agent-secrets.
// If this test fails because it is brittle, delete it.
func TestNewSetDigest(t *testing.T) {
	const (
		person = "person@example.com"
		daemon = "legion-daemon"
	)
	version := func(requesters string) string {
		t.Helper()
		s := policytest.ListedSecret("LISTED_KEY", person, policy.TierAgent, requesters, "v1")
		set, err := policytest.Loader(arnSourced{memory.New(s)}, daemon).Load(context.Background())
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return set.Version
	}
	if first, again := version(daemon+" "+person), version("  "+person+"   "+daemon+" "); first != again {
		t.Errorf("two spellings of one list gave %s and %s, want one version", first, again)
	}
	if listed, narrowed := version(daemon+" "+person), version(person); listed == narrowed {
		t.Error("dropping a requester from the list left the version unchanged")
	}

	const want = "4b1e0cfefd5df408721f6fa65119a8991fadc3f4e91b46bba981f7a22de6c9c3"
	limited := policytest.Secret("LIMITED_KEY", "ada@example.com", policy.TierHuman, "v1")
	limited.Tags[policy.TagMaxGrant] = "1h"
	plain := policytest.Secret("PLAIN_KEY", "ada@example.com", policy.TierAgent, "v1")
	set, err := policytest.Loader(arnSourced{memory.New(limited, plain)}).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if set.Version != want {
		t.Fatalf("Version = %s, want %s: a namespace with no requesters digests the bytes it always did", set.Version, want)
	}
}

// TestAnIDThatIsNoNameIsRefused: a store id under the prefix that gives back no name of either
// form is refused at the load, name-malformed, under its whole name in the store with the owner
// its tag names: an empty label (two underscores, one at either end), a label that starts with a
// hyphen or holds an uppercase letter, and the id of a name one character past the 200 a dotted
// name may have. The dotted secret and the uppercase one beside them are served.
// If this test fails because it is brittle, delete it.
func TestAnIDThatIsNoNameIsRefused(t *testing.T) {
	store := memory.New(
		storedAt(policytest.Prefix+"github_alice", alice),
		storedAt(policytest.Prefix+"typesafe-api-key", policy.OwnerShared),
	)
	want := map[string]policy.Refusal{}
	tooLong := strings.ReplaceAll(dottedOfLength(policy.MaxDottedName+1), ".", "_")
	for _, slug := range []string{"github__x", "github_", "github_-x", "_github", "github_Legion", tooLong} {
		store.Put(storedAt(policytest.Prefix+slug, alice))
		want[policytest.Prefix+slug] = policy.Refusal{Reason: policy.ReasonNameMalformed, Owner: alice}
	}
	set, err := policytest.Loader(store).Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !maps.Equal(set.Refused, want) {
		t.Errorf("Load refused\n%+v\nwant each id that is no name, and no other\n%+v", set.Refused, want)
	}
	if served := slices.Sorted(maps.Keys(set.Secrets)); !slices.Equal(served, []string{"TYPESAFE_API_KEY", "github.alice"}) {
		t.Errorf("Load served %v; want the dotted secret and the uppercase one", served)
	}
}

// TestAFirstLabelThatIsNotTheKindIsRefused: the first label of a dotted name is the kind its
// secret's proxy tag names. A stored secret whose first label differs is refused
// name-kind-mismatch under its own id, with a detail naming both, at the load and at a reread
// alike; one whose first label is the kind, one with no proxy tag, and an uppercase name behind a
// kind, which has no label, load. A profile's dotted name is held to the kind its source's proxy
// tag names, or else its own proxy string, and an uppercase profile to none. The rule never reads
// the kind of its own that a file of no kinds serves a proxy block behind, so a dotted profile with
// such a block loads behind that kind.
//
// The fixtures are of the namespace legion, the deployment's own, which each profiles file of the
// test declares, and are owned by shared.
// If this test fails because it is brittle, delete it.
func TestAFirstLabelThatIsNotTheKindIsRefused(t *testing.T) {
	stored := func(name string) memory.Secret {
		return policytest.Secret(name, policy.OwnerShared, policy.TierAgent, "v")
	}
	for _, row := range []struct {
		name   string
		secret memory.Secret
		asked  string
		// kind is the kind the secret is served behind, and refusal the load's refusal of it.
		kind    string
		refusal policy.Refusal
	}{
		{"a first label that is not the tag's kind", policytest.Proxied(stored("slack.legion"), "github"), "slack.legion", "",
			policy.Refusal{Reason: policy.ReasonNameKindMismatch, Owner: policy.OwnerShared, Detail: "the first label is slack, and the proxy tag names github"}},
		{"a first label that is the tag's kind", policytest.Proxied(stored("github.legion"), "github"), "github.legion", "github", policy.Refusal{}},
		{"no proxy tag", stored("slack.legion"), "slack.legion", "", policy.Refusal{}},
		{"an uppercase name behind a kind", policytest.Proxied(stored("SLACK_TOKEN"), "github"), "SLACK_TOKEN", "github", policy.Refusal{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			loader := policytest.Loader(memory.New(row.secret))
			loader.Profiles = policytest.Profiles(t, policytest.Declaring(policytest.KindsFile(), "legion"))
			set, err := loader.Load(context.Background())
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			lk, err := loader.LoadOne(context.Background(), row.asked)
			if err != nil {
				t.Fatalf("LoadOne(%s): %v", row.asked, err)
			}
			if row.refusal.Reason != "" {
				if got, refused := set.Refused[row.secret.Name]; !refused || got != row.refusal || len(set.Secrets) != 0 {
					t.Errorf("Load refuses %s as %+v (refused %t) and serves %+v; want it refused %+v", row.asked, got, refused, set.Secrets, row.refusal)
				}
				if lk.Served || lk.Reason != row.refusal.Reason || lk.Owner != row.refusal.Owner {
					t.Errorf("LoadOne(%s) = %+v; want the load's refusal, %+v", row.asked, lk, row.refusal)
				}
				return
			}
			if got, served := set.Secrets[row.asked]; !served || got.Proxy != row.kind || len(set.Refused) != 0 {
				t.Errorf("Load serves %s as %+v (served %t) and refuses %+v; want it served behind the kind %q", row.asked, got, served, set.Refused, row.kind)
			}
			if !lk.Served || lk.Secret.Proxy != row.kind {
				t.Errorf("LoadOne(%s) = %+v; want it served behind the kind %q", row.asked, lk, row.kind)
			}
		})
	}

	t.Run("a profile behind its source's proxy tag or its own proxy string", func(t *testing.T) {
		set := policytest.ProfiledCurrent(t, memory.New(policytest.Proxied(stored("github.legion"), "github"), stored("slack.legion")), policytest.Declaring(policytest.KindsFile(
			`{"name": "slack.legion.x", "source": "github.legion"}`,
			`{"name": "github.legion.x", "source": "github.legion"}`,
			`{"name": "LEGION_READ", "source": "github.legion"}`,
			`{"name": "slack.legion.y", "source": "slack.legion", "proxy": "github"}`,
			`{"name": "slack.legion.z", "source": "slack.legion", "proxy": "slack"}`,
		), "legion"), daemonService).Get()
		for name, detail := range map[string]string{
			"slack.legion.x": "the first label is slack, and its source github.legion's proxy tag names github",
			"slack.legion.y": "the first label is slack, and the profile's proxy string names github",
		} {
			if got, want := refusedProfile(t, set, name, policy.ReasonNameKindMismatch), (policy.Refusal{Reason: policy.ReasonNameKindMismatch, Owner: policy.OwnerShared, Detail: detail}); got != want {
				t.Errorf("the profile %s is refused %+v; want %+v", name, got, want)
			}
		}
		for name, kind := range map[string]string{"github.legion.x": "github", "LEGION_READ": "github", "slack.legion.z": "slack"} {
			if got := servedProfile(t, set, name); got.Proxy != kind {
				t.Errorf("the profile %s is served behind the kind %q; want %q", name, got.Proxy, kind)
			}
		}
	})

	t.Run("a profile behind a proxy block of a file of no kinds", func(t *testing.T) {
		const name = "github.legion.read-all"
		file := policytest.Declaring(policytest.ProfilesFile(`{"name": "`+name+`", "source": "github.legion",
  "github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"},
  "proxy": {"hosts": ["api.github.com"], "headers": ["Authorization"]}}`), "legion")
		app := policytest.TypeSecret("github.legion", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		served := servedProfile(t, policytest.ProfiledCurrent(t, memory.New(app), file).Get(), name)
		if own := policy.ProfileKind(policytest.Profiles(t, file).Lookup(name), ""); own == "" || own == "github" || served.Proxy != own {
			t.Errorf("%s is served behind the kind %q, and its block's own kind is %q; want it behind that kind, which is not the kind github its first label names", name, served.Proxy, own)
		}
	})
}

// TestAnUppercaseNameLoadsWhileTheMoveRuns: a loader that sets nothing serves each uppercase name,
// a stored secret and a file profile alike. With uppercase names off
// (Configuration.UppercaseNamesOff, BROKER_UPPERCASE_NAMES=off), each load refuses each stored
// secret of an uppercase name, name-malformed, under its own id, a reread of it answers the same,
// and each file profile of an uppercase name is refused name-malformed too, one the narrowed rule
// would refuse as well included, while the dotted secret and the dotted profile beside them are
// still served. A dpop profile is a capability the broker mints and no name the policy serves, so
// its uppercase name is no refusal either way.
//
// The dotted fixtures are of the namespaces acme and legion, the deployment's own, which the
// test's profiles files declare, and are owned by shared.
func TestAnUppercaseNameLoadsWhileTheMoveRuns(t *testing.T) {
	load := func(t *testing.T, store *memory.Store, file string, off bool) (*policy.Set, policy.Loader) {
		t.Helper()
		loader := policytest.Loader(store)
		loader.Profiles = policytest.Profiles(t, file)
		loader.Configuration.UppercaseNamesOff = off
		cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
		if err != nil {
			t.Fatalf("NewCurrent: %v", err)
		}
		return cur.Get(), loader
	}
	const block = `"github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}`
	file := policytest.Declaring(policytest.ProfilesFile(
		`{"name": "GITHUB_READ", "source": "github.legion", `+block+`}`,
		`{"name": "github.legion.read-all", "source": "github.legion", `+block+`}`,
		`{"name": "TEST_MINTED_TOKEN", `+mintedBlock+`}`,
	), "acme", "legion")
	store := memory.New(
		policytest.Secret("TYPESAFE_API_KEY", policy.OwnerShared, policy.TierAgent, "v"),
		policytest.Secret("typesafe.acme", policy.OwnerShared, policy.TierAgent, "v"),
		policytest.TypeSecret("github.legion", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
	)

	set, loader := load(t, store, file, false)
	servedSecret(t, set, "TYPESAFE_API_KEY")
	servedSecret(t, set, "typesafe.acme")
	servedProfile(t, set, "GITHUB_READ")
	servedProfile(t, set, "github.legion.read-all")
	if len(set.Refused) != 0 {
		t.Errorf("a loader that sets nothing refuses %+v; want every name served", set.Refused)
	}
	if lk, err := loader.LoadOne(context.Background(), "TYPESAFE_API_KEY"); err != nil || !lk.Served {
		t.Errorf("LoadOne(TYPESAFE_API_KEY) with nothing set = %+v, %v; want it served", lk, err)
	}

	set, loader = load(t, store, file, true)
	if got, want := refusedSecret(t, set, "TYPESAFE_API_KEY", policy.ReasonNameMalformed), (policy.Refusal{Reason: policy.ReasonNameMalformed, Owner: policy.OwnerShared}); got != want {
		t.Errorf("with uppercase names off TYPESAFE_API_KEY is refused %+v; want %+v", got, want)
	}
	if got := refusedProfile(t, set, "GITHUB_READ", policy.ReasonNameMalformed); got.Owner != policy.OwnerShared {
		t.Errorf("with uppercase names off the profile GITHUB_READ is refused %+v; want its source's owner, %s", got, policy.OwnerShared)
	}
	servedSecret(t, set, "typesafe.acme")
	servedProfile(t, set, "github.legion.read-all")
	if len(set.Refused) != 2 {
		t.Errorf("with uppercase names off the policy refuses %+v; want the uppercase secret and the uppercase profile alone, and not the dpop profile", set.Refused)
	}
	if lk, err := loader.LoadOne(context.Background(), "TYPESAFE_API_KEY"); err != nil || lk.Served || lk.Reason != policy.ReasonNameMalformed {
		t.Errorf("LoadOne(TYPESAFE_API_KEY) with uppercase names off = %+v, %v; want it refused %s, as the load refuses it", lk, err, policy.ReasonNameMalformed)
	}
	if lk, err := loader.LoadOne(context.Background(), "typesafe.acme"); err != nil || !lk.Served {
		t.Errorf("LoadOne(typesafe.acme) with uppercase names off = %+v, %v; want it served", lk, err)
	}

	narrowed := memory.New(policytest.Narrowed(policytest.Proxied(policytest.Secret("slack.legion", policy.OwnerShared, policy.TierAgent, "v"), "slack")))
	narrowedFile := policytest.Declaring(policytest.KindsFile(`{"name": "SLACK_READ", "source": "slack.legion"}`), "legion")
	for off, reason := range map[bool]string{false: policy.ReasonProxyNarrowedProfiles, true: policy.ReasonNameMalformed} {
		set, _ := load(t, narrowed, narrowedFile, off)
		refusedProfile(t, set, "SLACK_READ", reason)
	}
}

// TestEachCorrectSecretLoads is the namespace rules' control. A dotted name's second label is its
// namespace, and a namespace the profiles file does not declare is a person's, the local part of
// the owner's email, so github.alice owned by alice@example.com loads. A namespace the file
// declares keeps the owner infrastructure code gives it: over a file whose namespaces are legion
// and acme, github.legion and typesafe.acme owned by shared load, and so does slack.acme.x owned
// by alice@example.com. An uppercase name has no namespace, so TYPESAFE_API_KEY owned by shared
// loads beside them. A reread of each answers it served, as the load does.
func TestEachCorrectSecretLoads(t *testing.T) {
	store := memory.New(
		policytest.Secret("github.alice", alice, policy.TierAgent, "v"),
		policytest.Secret("github.legion", policy.OwnerShared, policy.TierAgent, "v"),
		policytest.Secret("typesafe.acme", policy.OwnerShared, policy.TierAgent, "v"),
		policytest.Secret("slack.acme.x", alice, policy.TierAgent, "v"),
		policytest.Secret("TYPESAFE_API_KEY", policy.OwnerShared, policy.TierAgent, "v"),
	)
	cur := policytest.ProfiledCurrent(t, store, policytest.Declaring(policytest.ProfilesFile(), "legion", "acme"))
	set := cur.Get()
	want := []string{"TYPESAFE_API_KEY", "github.alice", "github.legion", "slack.acme.x", "typesafe.acme"}
	if served := slices.Sorted(maps.Keys(set.Secrets)); !slices.Equal(served, want) || len(set.Refused) != 0 {
		t.Errorf("the load serves %v and refuses %+v; want %v served and nothing refused", served, set.Refused, want)
	}
	for _, name := range want {
		if lk, err := cur.RefreshOne(context.Background(), name); err != nil || !lk.Served {
			t.Errorf("RefreshOne(%s) = %+v, %v; want it served, as the load serves it", name, lk, err)
		}
	}
}

// TestASecretInAPersonsNamespaceOwnedByAnotherIsRefused: a namespace the profiles file does not
// declare is the person's whose email's local part it is, so github.alice owned by
// bob@example.com is refused namespace-owner-mismatch under its own id, with its owner and a
// detail naming the namespace and that owner, and a reread of it answers the same. A profile's
// owner is its source's: github.bob.read-all, a profile of alice@example.com's App github.alice,
// is refused the same, so a file cannot serve a person's App in another person's namespace, while
// github.alice.read-all, a profile of that App in her own namespace, is served.
// If this test fails because it is brittle, delete it.
func TestASecretInAPersonsNamespaceOwnedByAnotherIsRefused(t *testing.T) {
	cur := policytest.ProfiledCurrent(t, memory.New(policytest.Secret("github.alice", bob, policy.TierAgent, "v")), policytest.ProfilesFile())
	want := policy.Refusal{Reason: policy.ReasonNamespaceOwnerMismatch, Owner: bob,
		Detail: "the namespace alice is not one the profiles file declares, so it is the namespace of the person whose email's local part is alice, and its owner is " + bob}
	if got := refusedSecret(t, cur.Get(), "github.alice", policy.ReasonNamespaceOwnerMismatch); got != want {
		t.Errorf("github.alice owned by %s is refused %+v; want %+v", bob, got, want)
	}
	if lk, err := cur.RefreshOne(context.Background(), "github.alice"); err != nil || lk.Served || lk.Reason != want.Reason || lk.Owner != bob {
		t.Errorf("RefreshOne(github.alice) = %+v, %v; want the load's refusal, %+v", lk, err, want)
	}

	const block = `"github": {"accounts": ["acme"], "permissions": {"contents": "read", "metadata": "read"}}`
	app := policytest.TypeSecret("github.alice", alice, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	cur = policytest.ProfiledCurrent(t, memory.New(app), policytest.ProfilesFile(
		`{"name": "github.bob.read-all", "source": "github.alice", `+block+`}`,
		`{"name": "github.alice.read-all", "source": "github.alice", `+block+`}`,
	))
	set := cur.Get()
	if got, want := refusedProfile(t, set, "github.bob.read-all", policy.ReasonNamespaceOwnerMismatch), (policy.Refusal{Reason: policy.ReasonNamespaceOwnerMismatch, Owner: alice,
		Detail: "the namespace bob is not one the profiles file declares, so it is the namespace of the person whose email's local part is bob, and its owner is " + alice}); got != want {
		t.Errorf("the profile github.bob.read-all of %s's App is refused %+v; want %+v", alice, got, want)
	}
	servedProfile(t, set, "github.alice.read-all")
	if lk, err := cur.RefreshOne(context.Background(), "github.bob.read-all"); err != nil || lk.Served || lk.Reason != policy.ReasonNamespaceOwnerMismatch || lk.Owner != alice {
		t.Errorf("RefreshOne(github.bob.read-all) = %+v, %v; want it refused %s with its source's owner, %s", lk, err, policy.ReasonNamespaceOwnerMismatch, alice)
	}
}

// TestASharedOwnerInAPersonsNamespaceIsRefused: github.bob owned by shared is refused
// namespace-undeclared, not namespace-owner-mismatch: bob is no namespace the profiles file
// declares, and shared is no person, and the loader cannot tell a person's namespace from one the
// file leaves out, so the rule for an owner that is no person is weighed first.
// If this test fails because it is brittle, delete it.
func TestASharedOwnerInAPersonsNamespaceIsRefused(t *testing.T) {
	cur := policytest.ProfiledCurrent(t, memory.New(policytest.Secret("github.bob", policy.OwnerShared, policy.TierAgent, "v")), policytest.Declaring(policytest.ProfilesFile(), "legion"))
	want := policy.Refusal{Reason: policy.ReasonNamespaceUndeclared, Owner: policy.OwnerShared,
		Detail: "the namespace bob is not one the profiles file declares, so it is a person's, and its owner shared is no person"}
	if got := refusedSecret(t, cur.Get(), "github.bob", policy.ReasonNamespaceUndeclared); got != want {
		t.Errorf("github.bob owned by shared is refused %+v; want %+v", got, want)
	}
	if lk, err := cur.RefreshOne(context.Background(), "github.bob"); err != nil || lk.Served || lk.Reason != want.Reason || lk.Owner != want.Owner {
		t.Errorf("RefreshOne(github.bob) = %+v, %v; want the load's refusal, %+v", lk, err, want)
	}
}

// TestASharedSecretInAnUndeclaredNamespaceIsRefused: an owner that is no person, shared or a
// registered service, of a secret in a namespace the profiles file does not declare is refused
// namespace-undeclared, with that owner: slack.spend owned by shared, and slack.spend owned by
// the service legion-daemon.
func TestASharedSecretInAnUndeclaredNamespaceIsRefused(t *testing.T) {
	for _, owner := range []string{policy.OwnerShared, daemonService} {
		t.Run(owner, func(t *testing.T) {
			cur := policytest.ProfiledCurrent(t, memory.New(policytest.Secret("slack.spend", owner, policy.TierAgent, "v")), policytest.ProfilesFile(), daemonService)
			if got := refusedSecret(t, cur.Get(), "slack.spend", policy.ReasonNamespaceUndeclared); got.Owner != owner {
				t.Errorf("slack.spend owned by %s is refused %+v; want its owner, %s", owner, got, owner)
			}
		})
	}
}

// TestAGroupOwnerLoadsOnlyInADeclaredNamespace: a group owner is no person, however its address
// reads, so aws.engineering.engineer owned by group:engineering@example.com is refused
// namespace-undeclared, and aws.acme.engineer with that owner loads in acme, a namespace the
// profiles file declares.
func TestAGroupOwnerLoadsOnlyInADeclaredNamespace(t *testing.T) {
	const group = "group:engineering@example.com"
	set := policytest.ProfiledCurrent(t, memory.New(
		policytest.Secret("aws.engineering.engineer", group, policy.TierAgent, "v"),
		policytest.Secret("aws.acme.engineer", group, policy.TierAgent, "v"),
	), policytest.Declaring(policytest.ProfilesFile(), "acme")).Get()
	if got := refusedSecret(t, set, "aws.engineering.engineer", policy.ReasonNamespaceUndeclared); got.Owner != group {
		t.Errorf("aws.engineering.engineer is refused %+v; want its owner, %s", got, group)
	}
	if got := servedSecret(t, set, "aws.acme.engineer"); got.Owner != group {
		t.Errorf("aws.acme.engineer is served as %+v; want its owner, %s", got, group)
	}
}

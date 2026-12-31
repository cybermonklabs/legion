package onepassword_test

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

const testVault = "vault0000000000000000000aa"

const testPrefix = "cipher-"

func owned() map[string]string {
	return map[string]string{"owner": "ada@example.com", "tier": "agent"}
}

type recordingClient struct {
	onepassword.Client
	mu    sync.Mutex
	lists int
	gets  [][]string
}

func (c *recordingClient) List(ctx context.Context) ([]onepassword.Overview, error) {
	c.mu.Lock()
	c.lists++
	c.mu.Unlock()
	return c.Client.List(ctx)
}

func (c *recordingClient) Get(ctx context.Context, ids ...string) ([]onepassword.Item, error) {
	c.mu.Lock()
	c.gets = append(c.gets, slices.Clone(ids))
	c.mu.Unlock()
	return c.Client.Get(ctx, ids...)
}

func (c *recordingClient) since(lists, gets int) (int, [][]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lists - lists, slices.Clone(c.gets[gets:])
}

func (c *recordingClient) mark() (int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lists, len(c.gets)
}

func list(t *testing.T, store secretstore.Store, opts secretstore.ReadOptions) map[string]secretstore.Listing {
	t.Helper()
	listings, err := store.List(context.Background(), testPrefix, opts)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	byID := map[string]secretstore.Listing{}
	for _, ls := range listings {
		if _, twice := byID[ls.ID]; twice {
			t.Fatalf("List answered %s twice", ls.ID)
		}
		byID[ls.ID] = ls
	}
	return byID
}

func TestAListReadsOnlyChangedItems(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	client := &recordingClient{Client: fake}
	store := onepassword.New(client, testVault, onepassword.Unlimited, nil)
	var under []string
	for _, slug := range []string{"deel-api-key", "other-key", "third-key"} {
		under = append(under, fake.Hold(onepassword.Item{Title: testPrefix + slug, Credential: "v", Cipher: owned()}).ID)
	}
	fake.Hold(onepassword.Item{Title: "someone-elses-login", Credential: "v"})

	lists, gets := client.mark()
	list(t, store, secretstore.ReadOptions{})
	if n, got := client.since(lists, gets); n != 1 || len(got) != 1 || !slices.Equal(slices.Sorted(slices.Values(got[0])), slices.Sorted(slices.Values(under))) {
		t.Fatalf("the first List made %d Lists and Gets %v; want one List and one Get of %v", n, got, under)
	}

	changed := fake.Hold(onepassword.Item{ID: under[1], Title: testPrefix + "other-key", Credential: "new", Cipher: owned()})
	lists, gets = client.mark()
	byID := list(t, store, secretstore.ReadOptions{})
	if n, got := client.since(lists, gets); n != 1 || len(got) != 1 || !slices.Equal(got[0], []string{changed.ID}) {
		t.Fatalf("the List after one change made %d Lists and Gets %v; want one List and one Get of %s", n, got, changed.ID)
	}
	if ls := byID[testPrefix+"other-key"]; ls.Version != "2" {
		t.Errorf("%s: Version %q after its change, want 2", ls.ID, ls.Version)
	}

	lists, gets = client.mark()
	list(t, store, secretstore.ReadOptions{})
	if n, got := client.since(lists, gets); n != 1 || len(got) != 0 {
		t.Fatalf("the List after no change made %d Lists and Gets %v; want one List and no Get", n, got)
	}
}

// If this test fails because it is brittle, delete it.
func TestTwoActiveItemsOfOneTitleAreMarked(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	store := onepassword.New(fake, testVault, onepassword.Unlimited, nil)
	title := testPrefix + "deel-api-key"
	first := fake.Hold(onepassword.Item{Title: title, Credential: "one", Cipher: owned()})
	second := fake.Hold(onepassword.Item{Title: title, Credential: "two", Cipher: owned()})
	fake.Hold(onepassword.Item{Title: title, State: onepassword.StateArchived, Credential: "old", Cipher: owned()})
	fake.Hold(onepassword.Item{Title: testPrefix + "other-key", Credential: "v", Cipher: owned()})
	want := []string{onepassword.Source(testVault, first.ID), onepassword.Source(testVault, second.ID)}
	slices.Sort(want)

	byID := list(t, store, secretstore.ReadOptions{IncludeDeleted: true})
	if got := byID[title].Duplicates; !slices.Equal(got, want) {
		t.Errorf("List: %s's Duplicates %v, want %v", title, got, want)
	}
	if got := byID[testPrefix+"other-key"].Duplicates; got != nil {
		t.Errorf("List: a title one item holds has Duplicates %v", got)
	}
	described, err := onepassword.New(fake, testVault, onepassword.Unlimited, nil).Describe(context.Background(), title, secretstore.ReadOptions{})
	if err != nil {
		t.Fatalf("Describe(%s): %v", title, err)
	}
	if !slices.Equal(described.Duplicates, want) {
		t.Errorf("Describe(%s): Duplicates %v, want %v", title, described.Duplicates, want)
	}
}

const (
	sharedAccount = "robot-1@example-project.iam.gserviceaccount.com"
	readerAccount = "robot-2@example-project.iam.gserviceaccount.com"
)

func titleOf(name string) string {
	return testPrefix + strings.ToLower(strings.ReplaceAll(name, "_", "-"))
}

// googleItem is an item of the policy name name for a google-service-account secret of account,
// with the one-live-token tag where tagged.
func googleItem(name, account string, tagged bool) onepassword.Item {
	secret := policytest.TypeSecret(name, "ada@example.com", policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
	if tagged {
		secret.Tags[policy.TagOneLiveToken] = "true"
	}
	return onepassword.Item{Title: titleOf(name), Credential: secret.Value, Cipher: secret.Tags}
}

// sharedAccountConfiguration binds GCP_FIRST and GCP_OTHER to one Google account, and has
// GCP_READER mint its token of another account as that one.
func sharedAccountConfiguration() policy.Configuration {
	return policy.Configuration{
		StoreProvider: onepassword.Name, Prefix: testPrefix, KeySelection: testVault,
		ServiceAccounts:   map[string]string{"GCP_FIRST": sharedAccount, "GCP_OTHER": sharedAccount, "GCP_READER": readerAccount},
		GoogleMintSources: map[string]string{"GCP_READER": sharedAccount},
	}
}

// refusals is the reason set refuses each of names for, "" for one it serves.
func refusals(set *policy.Set, names ...string) map[string]string {
	reasons := make(map[string]string, len(names))
	for _, name := range names {
		if _, served := set.Secrets[name]; served {
			reasons[name] = ""
			continue
		}
		refusal, refused := set.Refused[titleOf(name)]
		reasons[name] = refusal.Reason
		if !refused {
			reasons[name] = "neither served nor refused"
		}
	}
	return reasons
}

// TestATagOnAnyItemOfADuplicatedTitleProtectsTheAccount: an account is protected when any active
// item of a title bound to it carries one-live-token, whichever has the lowest id, which is the one
// the listing is made from. GCP_OTHER, an untagged name of the account, and GCP_READER, which mints
// as it, are then refused. Where no item of the title is tagged, both stay served.
func TestATagOnAnyItemOfADuplicatedTitleProtectsTheAccount(t *testing.T) {
	protected := map[string]string{"GCP_FIRST": policy.ReasonNameDuplicated, "GCP_OTHER": policy.ReasonOneLiveTokenAccount, "GCP_READER": policy.ReasonOneLiveTokenMintSource}
	for _, c := range []struct {
		name  string
		items []bool // GCP_FIRST's items, lowest id first: whether each is tagged
		want  map[string]string
	}{
		{"one tagged item", []bool{true}, map[string]string{"GCP_FIRST": "", "GCP_OTHER": policy.ReasonOneLiveTokenAccount, "GCP_READER": policy.ReasonOneLiveTokenMintSource}},
		{"the second of two is tagged", []bool{false, true}, protected},
		{"the first of two is tagged", []bool{true, false}, protected},
		{"neither of two is tagged", []bool{false, false}, map[string]string{"GCP_FIRST": policy.ReasonNameDuplicated, "GCP_OTHER": "", "GCP_READER": ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := &onepasswordtest.Fake{}
			for _, tagged := range c.items {
				fake.Hold(googleItem("GCP_FIRST", sharedAccount, tagged))
			}
			fake.Hold(googleItem("GCP_OTHER", sharedAccount, false))
			fake.Hold(googleItem("GCP_READER", readerAccount, false))
			loader := policy.Loader{Store: onepassword.New(fake, testVault, onepassword.Unlimited, nil), Configuration: sharedAccountConfiguration()}
			set, err := loader.Load(t.Context())
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := refusals(set, "GCP_FIRST", "GCP_OTHER", "GCP_READER"); !maps.Equal(got, c.want) {
				t.Errorf("the load's refusals are %v, want %v", got, c.want)
			}
		})
	}
}

// TestTaggingTheSecondItemOfADuplicatedTitleReachesTheCommittedPolicy: the committed policy keeps
// each duplicate's tags, so a tag put on the item the listing is not made from commits one
// revision that protects the account, and a reload that finds the vault as it was commits none.
func TestTaggingTheSecondItemOfADuplicatedTitleReachesTheCommittedPolicy(t *testing.T) {
	r := newBudgetRig(t, 900)
	r.fake.Hold(googleItem("GCP_FIRST", sharedAccount, false))
	second := r.fake.Hold(googleItem("GCP_FIRST", sharedAccount, false))
	r.fake.Hold(googleItem("GCP_OTHER", sharedAccount, false))
	r.fake.Hold(googleItem("GCP_READER", readerAccount, false))
	loader := r.loader(r.replica())
	loader.Configuration = sharedAccountConfiguration()
	current, err := policy.NewCurrentOn(t.Context(), loader, time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the first load: %v", err)
	}
	reload := func(what string, commits int, want map[string]string) {
		t.Helper()
		before, _ := r.revisionCounts(t)
		r.clock.Advance(5 * time.Minute)
		if err := current.Refresh(t.Context()); err != nil {
			t.Fatalf("the reload %s: %v", what, err)
		}
		if after, _ := r.revisionCounts(t); after-before != commits {
			t.Errorf("the reload %s committed %d revisions, want %d", what, after-before, commits)
		}
		if got := refusals(current.Get(), "GCP_FIRST", "GCP_OTHER", "GCP_READER"); !maps.Equal(got, want) {
			t.Errorf("the reload %s left the refusals %v, want %v", what, got, want)
		}
	}
	reload("with neither item tagged", 0, map[string]string{"GCP_FIRST": policy.ReasonNameDuplicated, "GCP_OTHER": "", "GCP_READER": ""})
	if _, err := r.fake.PutTags(t.Context(), second, map[string]string{policy.TagOneLiveToken: "true"}, nil); err != nil {
		t.Fatalf("tag the second item: %v", err)
	}
	protected := map[string]string{"GCP_FIRST": policy.ReasonNameDuplicated, "GCP_OTHER": policy.ReasonOneLiveTokenAccount, "GCP_READER": policy.ReasonOneLiveTokenMintSource}
	reload("after the second item is tagged", 1, protected)
	reload("of the same vault", 0, protected)
}

// If this test fails because it is brittle, delete it.
func TestAValueReadUsesTheKeptItem(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	client := &recordingClient{Client: fake}
	at := clocktest.New(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC))
	store := onepassword.New(client, testVault, onepassword.Unlimited, at.Now)
	item := fake.Hold(onepassword.Item{Title: testPrefix + "deel-api-key", Credential: "first", Cipher: owned()})
	source := list(t, store, secretstore.ReadOptions{})[item.Title].Source
	ctx := context.Background()

	lists, gets := client.mark()
	if value, err := store.Read(ctx, source, secretstore.ReadOptions{}); err != nil || value != "first" {
		t.Fatalf("Read(%s) = %q, %v; want first", source, value, err)
	}
	if n, got := client.since(lists, gets); n != 0 || len(got) != 0 {
		t.Fatalf("a Read right after the List made %d Lists and Gets %v; want no call", n, got)
	}

	at.Advance(time.Hour)
	lists, gets = client.mark()
	if value, err := store.Read(ctx, source, secretstore.ReadOptions{}); err != nil || value != "first" {
		t.Fatalf("Read(%s) = %q, %v; want first", source, value, err)
	}
	if n, got := client.since(lists, gets); n != 1 || len(got) != 0 {
		t.Fatalf("a Read an hour after the List made %d Lists and Gets %v; want one List and no Get", n, got)
	}

	fake.Hold(onepassword.Item{ID: item.ID, Title: item.Title, Credential: "second", Cipher: owned()})
	at.Advance(time.Hour)
	lists, gets = client.mark()
	if value, err := store.Read(ctx, source, secretstore.ReadOptions{}); err != nil || value != "second" {
		t.Fatalf("Read(%s) after a change = %q, %v; want second", source, value, err)
	}
	if n, got := client.since(lists, gets); n != 1 || len(got) != 1 || !slices.Equal(got[0], []string{item.ID}) {
		t.Fatalf("a Read after a change made %d Lists and Gets %v; want one List and one Get of %s", n, got, item.ID)
	}

	fake.Remove(item.ID)
	at.Advance(time.Hour)
	if _, err := store.Read(ctx, source, secretstore.ReadOptions{}); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("Read(%s) of a removed item = %v, want ErrNotFound", source, err)
	}
}

func TestADescribesReadIsWhatTheNextValueReadKeeps(t *testing.T) {
	at := clocktest.New(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC))
	fake := &onepasswordtest.Fake{Now: at.Now}
	client := &recordingClient{Client: fake}
	store := onepassword.New(client, testVault, onepassword.Unlimited, at.Now)
	item := fake.Hold(onepassword.Item{Title: testPrefix + "deel-api-key", Credential: "first", Cipher: owned()})
	source := list(t, store, secretstore.ReadOptions{})[item.Title].Source
	ctx := context.Background()

	at.Advance(time.Minute)
	fake.Hold(onepassword.Item{ID: item.ID, Title: item.Title, Credential: "second", Cipher: owned()})
	if ls, err := store.Describe(ctx, item.Title, secretstore.ReadOptions{}); err != nil || ls.Version != "2" {
		t.Fatalf("Describe(%s) after a change = %+v, %v; want Version 2", item.Title, ls, err)
	}
	lists, gets := client.mark()
	if value, err := store.Read(ctx, source, secretstore.ReadOptions{}); err != nil || value != "second" {
		t.Fatalf("Read(%s) after the Describe = %q, %v; want second", source, value, err)
	}
	if n, got := client.since(lists, gets); n != 0 || len(got) != 0 {
		t.Fatalf("the Read after the Describe made %d Lists and Gets %v; want no call, since the Describe read the item", n, got)
	}
}

func TestAMissPathDescribeAnswersTheLastListRegardlessOfAge(t *testing.T) {
	at := clocktest.New(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC))
	fake := &onepasswordtest.Fake{Now: at.Now}
	client := &recordingClient{Client: fake}
	store := onepassword.New(client, testVault, onepassword.Unlimited, at.Now)
	pending := fake.Hold(onepassword.Item{Title: testPrefix + "pending-key", Cipher: owned()})
	list(t, store, secretstore.ReadOptions{})
	ctx := context.Background()
	lagged := secretstore.ReadOptions{FromLastList: true}
	created := fake.Hold(onepassword.Item{Title: testPrefix + "created-key", Credential: "v", Cipher: owned()})

	at.Advance(onepassword.ReadLag - time.Second)
	lists, gets := client.mark()
	for _, title := range []string{testPrefix + "absent-key", created.Title} {
		if ls, err := store.Describe(ctx, title, lagged); !errors.Is(err, secretstore.ErrNotFound) {
			t.Errorf("Describe(%s) within ReadLag of a List that did not answer it = %+v, %v; want ErrNotFound", title, ls, err)
		}
	}
	if ls, err := store.Describe(ctx, pending.Title, lagged); err != nil || ls.ID != pending.Title || ls.HasCurrentValue {
		t.Errorf("Describe(%s) within ReadLag = %+v, %v; want its listing with no value", pending.Title, ls, err)
	}
	if n, got := client.since(lists, gets); n != 0 || len(got) != 0 {
		t.Fatalf("Describes with FromLastList inside ReadLag made %d Lists and Gets %v; want no call", n, got)
	}

	if ls, err := store.Describe(ctx, created.Title, secretstore.ReadOptions{}); err != nil || !ls.HasCurrentValue {
		t.Fatalf("Describe(%s) without FromLastList = %+v, %v; want the item the vault holds now", created.Title, ls, err)
	}
	if n, _ := client.since(lists, gets); n != 1 {
		t.Fatalf("a Describe without FromLastList of a title the last List did not answer made %d Lists; want 1", n)
	}

	later := fake.Hold(onepassword.Item{Title: testPrefix + "later-key", Credential: "v", Cipher: owned()})
	at.Advance(onepassword.ReadLag)
	lists, gets = client.mark()
	if ls, err := store.Describe(ctx, later.Title, lagged); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("miss-path Describe past ReadLag = %+v, %v; want the last List's absence", ls, err)
	}
	if n, got := client.since(lists, gets); n != 0 || len(got) != 0 {
		t.Fatalf("miss-path Describe past ReadLag made %d Lists and Gets %v", n, got)
	}
	list(t, store, secretstore.ReadOptions{})
	if ls, err := store.Describe(ctx, later.Title, lagged); err != nil || !ls.HasCurrentValue {
		t.Fatalf("miss-path Describe after the next List = %+v, %v; want the new item", ls, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestATitleOutsideTheSlugRuleIsNeverServed(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	for _, title := range []string{"Cipher-Deel-Api-Key", "cipher-Deel-Api-Key", "cipher-deel-api-key "} {
		fake.Hold(onepassword.Item{Title: title, Credential: "v", Cipher: owned()})
	}
	loader := policy.Loader{Store: onepassword.New(fake, testVault, onepassword.Unlimited, nil), Configuration: policy.Configuration{Prefix: testPrefix}}
	ctx := context.Background()
	set, err := loader.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(set.Secrets) != 0 {
		t.Errorf("Load served %v, want nothing", slices.Collect(maps.Keys(set.Secrets)))
	}
	if _, listed := set.Refused["Cipher-Deel-Api-Key"]; listed {
		t.Error("Load refused Cipher-Deel-Api-Key, a title outside the prefix it should never have listed")
	}
	for _, id := range []string{"cipher-Deel-Api-Key", "cipher-deel-api-key "} {
		if got := set.Refused[id].Reason; got != policy.ReasonNameMalformed {
			t.Errorf("Load refused %q for %q, want %s", id, got, policy.ReasonNameMalformed)
		}
	}
	lookup, err := loader.LoadOne(ctx, "DEEL_API_KEY")
	if err != nil || lookup.Served || lookup.Reason != policy.ReasonAbsent {
		t.Errorf("LoadOne(DEEL_API_KEY) = %+v, %v; want absent", lookup, err)
	}
}

type oneSource struct{ listed, served string }

// If this test fails because it is brittle, delete it.
func TestTheSourcesAreTheFormAGrantStores(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	deel := fake.Hold(onepassword.Item{Title: testPrefix + "deel-api-key", Credential: "deel-value", Cipher: owned()})
	login := fake.Hold(onepassword.Item{
		Title:      testPrefix + "google-login",
		Credential: `{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r"}`,
		Cipher:     map[string]string{"owner": "ada@example.com", "tier": "human", "type": "google-login"},
	})
	if deel.ID != "fakeitem000000000000000001" || login.ID != "fakeitem000000000000000002" {
		t.Fatalf("UNKNOWN: the fake gave the items %s and %s, not the ids the literal sources below name", deel.ID, login.ID)
	}
	want := map[string]oneSource{
		"DEEL_API_KEY": {
			listed: "onepassword:vault0000000000000000000aa/fakeitem000000000000000001",
			served: "onepassword:vault0000000000000000000aa/fakeitem000000000000000001",
		},
		"GOOGLE_LOGIN": {
			listed: "onepassword:vault0000000000000000000aa/fakeitem000000000000000002",
			served: "mint:google-login:onepassword:vault0000000000000000000aa/fakeitem000000000000000002",
		},
	}
	form := regexp.MustCompile(`^(mint:[a-z-]+:)?onepassword:[a-z0-9]{26}/[a-z0-9]{26}$`)
	ctx := context.Background()
	store := onepassword.New(fake, testVault, onepassword.Unlimited, nil)
	loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: testPrefix}}
	listings, err := store.List(ctx, testPrefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	set, err := loader.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(listings) != len(want) {
		t.Fatalf("List answered %d secrets, want the %d this test holds: %+v", len(listings), len(want), listings)
	}
	for _, ls := range listings {
		name := policy.SlugToName(strings.TrimPrefix(ls.ID, testPrefix))
		secret, served := set.Secrets[name]
		if !served {
			t.Fatalf("%s is not served (refused: %+v); want each secret served", name, set.Refused)
		}
		described, err := store.Describe(ctx, ls.ID, secretstore.ReadOptions{})
		if err != nil {
			t.Fatalf("Describe %s: %v", ls.ID, err)
		}
		lookup, err := loader.LoadOne(ctx, name)
		if err != nil || !lookup.Served {
			t.Fatalf("LoadOne %s = %+v, %v; want it served", name, lookup, err)
		}
		for _, got := range []struct {
			reads string
			oneSource
		}{
			{"List and Load", oneSource{listed: ls.Source, served: secret.Source}},
			{"Describe and LoadOne, a reread", oneSource{listed: described.Source, served: lookup.Secret.Source}},
		} {
			if got.oneSource != want[name] {
				t.Errorf("%s by %s: listed %q and served %q; want listed %q and served %q", name, got.reads, got.listed, got.served, want[name].listed, want[name].served)
			}
			for _, source := range []string{got.listed, got.served} {
				if !form.MatchString(source) {
					t.Errorf("%s by %s: the source %q is not of the form a real vault answers (%s)", name, got.reads, source, form)
				}
			}
		}
	}
}

func TestAWarmStoreAnswersItsKeptValueWhileTheServiceRefusesEverything(t *testing.T) {
	t.Parallel()
	at := clocktest.New(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC))
	fake := &onepasswordtest.Fake{Now: at.Now}
	item := fake.Hold(onepassword.Item{Title: testPrefix + "deel-api-key", Credential: "the-kept-value", Cipher: owned()})
	source := onepassword.Source(testVault, item.ID)
	ctx := context.Background()

	warm := onepassword.New(fake, testVault, onepassword.Unlimited, at.Now)
	if got, err := warm.Read(ctx, source, secretstore.ReadOptions{}); err != nil || got != "the-kept-value" {
		t.Fatalf("the first Read = %q, %v; want the item's value", got, err)
	}

	fake.DenyAll("the service account was deleted")

	cold := onepassword.New(fake, testVault, onepassword.Unlimited, at.Now)
	if _, err := cold.Read(ctx, source, secretstore.ReadOptions{}); !errors.Is(err, onepassword.ErrDenied) {
		t.Fatalf("control: a cold store's Read against a refusing service = %v; want onepassword.ErrDenied", err)
	}

	at.Advance(time.Minute)
	calls := fake.Calls()
	if got, err := warm.Read(ctx, source, secretstore.ReadOptions{}); err != nil || got != "the-kept-value" {
		t.Fatalf("a minute after the service began refusing, the warm Read = %q, %v; want the kept value", got, err)
	}
	if after := fake.Calls(); after[onepasswordtest.CallList] != calls[onepasswordtest.CallList] || after[onepasswordtest.CallGet] != calls[onepasswordtest.CallGet] {
		t.Fatalf("the warm Read inside ReadLag called 1Password (List %d to %d, Get %d to %d); it must answer the kept copy with no call", calls[onepasswordtest.CallList], after[onepasswordtest.CallList], calls[onepasswordtest.CallGet], after[onepasswordtest.CallGet])
	}

	at.Advance(onepassword.ReadLag)
	if got, err := warm.Read(ctx, source, secretstore.ReadOptions{}); !errors.Is(err, onepassword.ErrDenied) {
		t.Fatalf("past ReadLag the warm Read = %q, %v; want onepassword.ErrDenied, since the kept copy has expired", got, err)
	}
}

func TestADeletedSecretsTimeIsItsLastChangeBeforeTheArchive(t *testing.T) {
	at := clocktest.New(time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC))
	fake := &onepasswordtest.Fake{Now: at.Now}
	ctx := context.Background()
	held := fake.Hold(onepassword.Item{Title: testPrefix + "gone-key", Credential: "v", Cipher: owned()})
	at.Advance(time.Hour)
	if err := fake.Archive(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	ls := list(t, onepassword.New(fake, testVault, onepassword.Unlimited, at.Now), secretstore.ReadOptions{IncludeDeleted: true})[held.Title]
	if !ls.Deleted.Equal(held.UpdatedAt) || !ls.LastChanged.Equal(held.UpdatedAt) {
		t.Errorf("the deleted %s: Deleted %s, LastChanged %s; want both its last change before the archive, %s",
			held.Title, ls.Deleted, ls.LastChanged, held.UpdatedAt)
	}
}

package onepassword_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

func testSettings() secretstore.Settings {
	return secretstore.Settings{
		Store: onepassword.Name, Prefix: testPrefix,
		Fields: map[string]string{"onepassword_vault": testVault},
		Words:  func(s string) string { return s },
	}
}

func signedInAs(t *testing.T, o *onepassword.Options, client onepassword.Client, account onepassword.OpAccount) *int {
	t.Helper()
	return onepasswordtest.Use(t, o, client, account)
}

var ada = onepassword.OpAccount{Email: "Ada@Example.com"}

func openWriter(t *testing.T, o onepassword.Options) secretstore.Writer {
	t.Helper()
	w, err := onepassword.Backend{}.OpenWriter(context.Background(), testSettings(), secretstore.WriterOptions{Stores: []secretstore.StoreOptions{o}})
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func itemsTitled(fake *onepasswordtest.Fake, title string) []onepassword.Item {
	var items []onepassword.Item
	for _, item := range fake.Items() {
		if item.Title == title {
			items = append(items, item)
		}
	}
	return items
}

func createWith(w secretstore.Writer, id, value string) (secretstore.Create, error) {
	ctx := context.Background()
	c := w.PrepareCreate(id, owned())
	if _, err := c.Begin(ctx); err != nil {
		return c, err
	}
	return c, c.Store(ctx, value)
}

func TestALostCreateAnswerMakesOneItem(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	faults := onepasswordtest.NewFaults(fake)
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, faults, ada)
	w := openWriter(t, opts)
	id := testPrefix + "deel-api-key"
	fired := faults.LoseNextAnswer(onepasswordtest.CallCreate)
	c, err := createWith(w, id, "first-value")
	if !fired() {
		t.Fatal("the armed loss never fired, so this create's answer came and nothing here was tested")
	}
	if err != nil {
		t.Fatalf("a create whose answer was lost = %v (unsettled %q); want it finished with its own item", err, c.Unsettled())
	}
	items := itemsTitled(fake, id)
	if len(items) != 1 || items[0].Credential != "first-value" {
		t.Fatalf("the vault holds %d items titled %s (%+v); want one, with the value", len(items), id, items)
	}
	if calls := fake.Calls()[onepasswordtest.CallCreate]; calls != 1 {
		t.Errorf("the create called Create %d times; want once", calls)
	}
	held, err := w.CurrentTags(context.Background(), id)
	if err != nil || !maps.Equal(held.Tags, owned()) {
		t.Errorf("CurrentTags = %v, %v; want the created tags %v and no create token", held.Tags, err, owned())
	}
}

type timingOutCreate struct{ onepassword.Client }

func (c timingOutCreate) Create(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	if _, err := c.Client.Create(ctx, item); err != nil {
		return onepassword.Item{}, err
	}
	<-ctx.Done()
	return onepassword.Item{}, ctx.Err()
}

// If this test fails because it is brittle, delete it.
func TestACreateThatTimesOutAfterItLandsFinishesWithItsOwnItem(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, timingOutCreate{fake}, ada)
	w, err := onepassword.Backend{}.OpenWriter(context.Background(), testSettings(), secretstore.WriterOptions{
		CallDeadline: secretstore.CallDeadline(200 * time.Millisecond), Stores: []secretstore.StoreOptions{opts},
	})
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	id := testPrefix + "deel-api-key"
	c, err := createWith(w, id, "first-value")
	if err != nil {
		t.Fatalf("a create whose Create landed and then timed out = %v (unsettled %q); want it finished with its own item", err, c.Unsettled())
	}
	if items := itemsTitled(fake, id); len(items) != 1 || items[0].Credential != "first-value" {
		t.Fatalf("the vault holds %d items titled %s (%+v); want one, with the value", len(items), id, items)
	}
}

// If this test fails because it is brittle, delete it.
func TestACreateRefusesAnArchivedTitle(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, fake, ada)
	w := openWriter(t, opts)
	archived, active := testPrefix+"gone-key", testPrefix+"held-key"
	fake.Hold(onepassword.Item{Title: archived, State: onepassword.StateArchived, Credential: "v", Cipher: owned()})
	fake.Hold(onepassword.Item{Title: active, Credential: "v", Cipher: owned()})
	for id, want := range map[string]string{
		archived: archived + " is an archived item of vault " + testVault + "; restore it, or delete it for good, from the 1Password app's Archive",
		active:   active + " is already an item of vault " + testVault,
	} {
		_, err := w.PrepareCreate(id, owned()).Begin(context.Background())
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Begin of %s = %v; want it refused: %s", id, err, want)
		}
		if n := len(itemsTitled(fake, id)); n != 1 {
			t.Errorf("after the refused create the vault holds %d items titled %s; want 1", n, id)
		}
	}
	if calls := fake.Calls()[onepasswordtest.CallCreate]; calls != 0 {
		t.Errorf("the refused creates called Create %d times; want none", calls)
	}
}

// If this test fails because it is brittle, delete it.
func TestRestoreRefusesNamingTheArchive(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, fake, ada)
	w := openWriter(t, opts)
	id := testPrefix + "gone-key"
	fake.Hold(onepassword.Item{Title: id, State: onepassword.StateArchived, Credential: "v", Cipher: owned()})
	before := len(fake.Calls())
	err := w.Restore(context.Background(), id)
	if !errors.Is(err, secretstore.ErrNoRestore) || !strings.Contains(err.Error(), "restore the item "+id+" from the 1Password app's Archive") {
		t.Fatalf("Restore = %v; want ErrNoRestore naming the item and the 1Password app's Archive", err)
	}
	if after := len(fake.Calls()); after != before {
		t.Errorf("Restore made calls: %v", fake.Calls())
	}
}

type racingClient struct {
	*onepasswordtest.Fake
	retag func()
}

func (c *racingClient) PutTags(ctx context.Context, item onepassword.Item, set map[string]string, removed []string) (onepassword.Item, error) {
	put, err := c.Fake.PutTags(ctx, item, set, removed)
	if retag := c.retag; err == nil && retag != nil {
		c.retag = nil
		retag()
	}
	return put, err
}

func TestARacedTagWriteReadsItsTagsBack(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	client := &racingClient{Fake: fake}
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, client, ada)
	w := openWriter(t, opts)
	ctx := context.Background()
	id := testPrefix + "deel-api-key"
	item := fake.Hold(onepassword.Item{Title: id, Credential: "v", Cipher: owned()})
	held, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	client.retag = func() {
		now, _ := fake.Item(item.ID)
		now.Cipher["tier"] = "human"
		fake.Hold(now)
	}
	refuseOthers := func(after map[string]string) error {
		if after["tier"] != held.Tags["tier"] {
			return secretstore.ErrTagsChanged
		}
		return nil
	}
	err = w.SetTags(ctx, id, held, map[string]string{"judge": "600"}, secretstore.TagCheck{Holds: refuseOthers, What: "the type tag still reads what this retag wrote"})
	if !secretstore.Landed(err) || !errors.Is(err, secretstore.ErrTagsChanged) {
		t.Fatalf("a tag write another writer's retag raced after its Put = %v; want Landed and ErrTagsChanged", err)
	}
	if now, _ := fake.Item(item.ID); now.Cipher["judge"] != "600" || now.Cipher["tier"] != "human" {
		t.Errorf("the item's tags are %v; want the write's judge beside the other writer's tier", now.Cipher)
	}

	stale, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	now, _ := fake.Item(item.ID)
	now.Cipher["tier"] = "agent"
	fake.Hold(now)
	puts := fake.Calls()[onepasswordtest.CallPut]
	if err := w.SetTags(ctx, id, stale, map[string]string{"judge": "300"}, secretstore.TagCheck{Holds: refuseOthers, What: "the type tag still reads what this retag wrote"}); !errors.Is(err, secretstore.ErrTagsChanged) || secretstore.Landed(err) {
		t.Fatalf("a tag write after another writer's retag = %v; want ErrTagsChanged, written nowhere", err)
	}
	if got := fake.Calls()[onepasswordtest.CallPut]; got != puts {
		t.Errorf("the refused tag write made %d Puts; want none", got-puts)
	}
}

// If this test fails because it is brittle, delete it.
func TestAWriteOfATitleTwoItemsHoldIsRefused(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, fake, ada)
	w := openWriter(t, opts)
	id := testPrefix + "deel-api-key"
	first := fake.Hold(onepassword.Item{Title: id, Credential: "one", Cipher: owned()})
	second := fake.Hold(onepassword.Item{Title: id, Credential: "two", Cipher: owned()})
	err := w.Set(context.Background(), id, "three")
	if err == nil || !strings.Contains(err.Error(), onepassword.Source(testVault, first.ID)) || !strings.Contains(err.Error(), onepassword.Source(testVault, second.ID)) {
		t.Fatalf("Set of a title two items hold = %v; want it refused naming both", err)
	}
	if puts := fake.Calls()[onepasswordtest.CallPut]; puts != 0 {
		t.Errorf("the refused Set made %d Puts", puts)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheWriterSignsInAs1PasswordsOwnToolsDo(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	opts := onepasswordtest.Failing(t)
	started := signedInAs(t, &opts, fake, ada)
	ctx := context.Background()

	w := openWriter(t, opts)
	email, err := w.PersonEmail(ctx)
	if w.Identity() != "op: Ada@Example.com" || email != "ada@example.com" || err != nil || w.RerunPrefix() != "" {
		t.Errorf("op sign-in: identity %q, person %q (%v), rerun prefix %q", w.Identity(), email, err, w.RerunPrefix())
	}
	t.Setenv("OP_ACCOUNT", "my team")
	if w := openWriter(t, opts); w.RerunPrefix() != "OP_ACCOUNT='my team' " {
		t.Errorf("rerun prefix with OP_ACCOUNT set = %q", w.RerunPrefix())
	}
	if *started != 0 {
		t.Errorf("the op sign-in started the SDK %d times", *started)
	}

	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "a-token-for-the-test")
	w = openWriter(t, opts)
	if _, err := w.PersonEmail(ctx); err == nil || w.Identity() != "OP_SERVICE_ACCOUNT_TOKEN: a 1Password service account" || w.RerunPrefix() != "" || *started != 1 {
		t.Errorf("token sign-in: identity %q, person error %v, rerun prefix %q, SDK starts %d", w.Identity(), err, w.RerunPrefix(), *started)
	}
	if strings.Contains(w.RerunPrefix()+w.Identity()+w.ChooseAnother(), "a-token-for-the-test") {
		t.Error("the token sign-in prints the token")
	}

	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "")
	signedInAs(t, &opts, fake, onepassword.OpAccount{ServiceAccount: true})
	w = openWriter(t, opts)
	if _, err := w.PersonEmail(ctx); err == nil || w.Identity() != "op: a service account" {
		t.Errorf("op signed in as a service account: identity %q, person error %v", w.Identity(), err)
	}
}

// If this test fails because it is brittle, delete it.
func TestOpenWriterRefusesSettingsWithNoVault(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, fake, ada)
	for _, s := range []secretstore.Settings{
		{Store: onepassword.Name, Prefix: testPrefix, Fields: map[string]string{}, Words: func(s string) string { return s }},
		{Store: onepassword.Name, Prefix: "example/agent-secrets/", Fields: map[string]string{"onepassword_vault": testVault}, Words: func(s string) string { return s }},
	} {
		if _, err := (onepassword.Backend{}).OpenWriter(context.Background(), s, secretstore.WriterOptions{}); err == nil {
			t.Errorf("OpenWriter(%+v) opened a writer", s)
		}
	}
}

func TestARetagThatMeetsAnotherWritersChangeIsTagsChanged(t *testing.T) {
	ctx := context.Background()
	fake := &onepasswordtest.Fake{}
	faults := onepasswordtest.NewFaults(fake)
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, faults, ada)
	w := openWriter(t, opts)
	id := testPrefix + "deel-api-key"
	if _, err := createWith(w, id, "v"); err != nil {
		t.Fatal(err)
	}
	held, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	fired := faults.ChangeBeforeNextPut(fake, func(item *onepassword.Item) { item.Cipher["note"] = "the other writer's" })
	err = w.SetTags(ctx, id, held, map[string]string{"tier": "human"}, secretstore.TagCheck{})
	if !fired() {
		t.Fatal("the other writer's change was never made, so the retag met no stale write")
	}
	var unknown secretstore.OutcomeUnknown
	if !errors.Is(err, secretstore.ErrTagsChanged) || errors.As(err, &unknown) || !w.DefiniteRefusal(err) {
		t.Fatalf("a retag whose Put met another writer's change = %v; want secretstore.ErrTagsChanged, a definite refusal", err)
	}
	items := itemsTitled(fake, id)
	if len(items) != 1 || items[0].Cipher["note"] != "the other writer's" || items[0].Cipher["tier"] != "agent" {
		t.Errorf("the vault holds %+v; want the other writer's change and the retag's tier unwritten", items)
	}
}

func opLikeWriter(t *testing.T, id string) (secretstore.Writer, *onepasswordtest.Fake, *onepasswordtest.Faults) {
	t.Helper()
	fake := &onepasswordtest.Fake{TakesStale: true}
	faults := onepasswordtest.NewFaults(fake)
	opts := onepasswordtest.Failing(t)
	signedInAs(t, &opts, faults, ada)
	w := openWriter(t, opts)
	if _, err := createWith(w, id, "v"); err != nil {
		t.Fatal(err)
	}
	return w, fake, faults
}

// If this test fails because it is brittle, delete it.
func TestSettingAnUnchangedValueKeepsItsVersion(t *testing.T) {
	ctx := context.Background()
	id := testPrefix + "deel-api-key"
	w, _, _ := opLikeWriter(t, id)
	before, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Set(ctx, id, "v"); err != nil {
		t.Fatalf("setting the stored value: %v", err)
	}
	after, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Etag != before.Etag {
		t.Errorf("setting the stored value changed the item's version from %s to %s", before.Etag, after.Etag)
	}
}

func TestARetagThroughOpKeepsAnotherWritersNewValue(t *testing.T) {
	ctx := context.Background()
	id := testPrefix + "deel-api-key"
	w, fake, faults := opLikeWriter(t, id)
	held, err := w.CurrentTags(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	fired := faults.ChangeBeforeNextPut(fake, func(item *onepassword.Item) { item.Credential = "rotated" })
	if err := w.SetTags(ctx, id, held, map[string]string{"tier": "human"}, secretstore.TagCheck{}); err != nil {
		t.Fatalf("SetTags: %v", err)
	}
	if !fired() {
		t.Fatal("the other writer's value was never set, so the retag met no other write")
	}
	items := itemsTitled(fake, id)
	if len(items) != 1 || items[0].Credential != "rotated" || items[0].Cipher["tier"] != "human" {
		t.Errorf("the vault holds %+v; want the other writer's value, rotated, beside the retag's tier", items)
	}
}

// If this test fails because it is brittle, delete it.
func TestAValueWriteThroughOpThatMeetsAnotherWriteSaysItMayHaveUndoneIt(t *testing.T) {
	ctx := context.Background()
	id := testPrefix + "deel-api-key"
	w, fake, faults := opLikeWriter(t, id)
	fired := faults.ChangeBeforeNextPut(fake, func(item *onepassword.Item) { delete(item.Cipher, "tier") })
	err := w.Set(ctx, id, "new")
	if !fired() {
		t.Fatal("the other writer's tag was never removed, so the value write met no other write")
	}
	if !secretstore.Landed(err) || !strings.Contains(err.Error(), "may have undone it") {
		t.Fatalf("a value write that met another writer's removal = %v; want secretstore.TagsLanded saying that write may have been undone", err)
	}
	items := itemsTitled(fake, id)
	if len(items) != 1 || items[0].Credential != "new" || items[0].Cipher["tier"] != "agent" {
		t.Errorf("the vault holds %+v; want the new value, with the removed tier back, which is what the error says may have happened", items)
	}

	if err := w.Set(ctx, id, "newer"); err != nil {
		t.Errorf("a value write that met no other write = %v; want nil", err)
	}
}

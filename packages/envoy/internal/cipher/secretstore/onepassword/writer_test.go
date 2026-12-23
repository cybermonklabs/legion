package onepassword_test

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

// testSettings are a broker's settings on the 1Password store over testVault, under testPrefix,
// from an address that prints its fields.
func testSettings() secretstore.Settings {
	return secretstore.Settings{
		Store: onepassword.Name, Prefix: testPrefix,
		Fields: map[string]string{"onepassword_vault": testVault},
		Words:  func(s string) string { return s },
	}
}

// signedInAs makes every writer OpenWriter opens for the rest of t run op over client, signed in
// as account, with neither OP_SERVICE_ACCOUNT_TOKEN nor OP_ACCOUNT set; it answers how many
// times the SDK was started.
func signedInAs(t *testing.T, o *onepassword.Options, client onepassword.Client, account onepassword.OpAccount) *int {
	t.Helper()
	return onepasswordtest.Use(t, o, client, account)
}

// ada is a person op is signed in as.
var ada = onepassword.OpAccount{Email: "Ada@Example.com"}

// openWriter opens the writer of testSettings, failing t on an error.
func openWriter(t *testing.T, o onepassword.Options) secretstore.Writer {
	t.Helper()
	w, err := onepassword.Backend{}.OpenWriter(context.Background(), testSettings(), secretstore.WriterOptions{Stores: []secretstore.StoreOptions{o}})
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

// itemsTitled is the vault's items titled title.
func itemsTitled(fake *onepasswordtest.Fake, title string) []onepassword.Item {
	var items []onepassword.Item
	for _, item := range fake.Items() {
		if item.Title == title {
			items = append(items, item)
		}
	}
	return items
}

// createWith runs a whole create of id with value through w and answers its error.
func createWith(w secretstore.Writer, id, value string) (secretstore.Create, error) {
	ctx := context.Background()
	c := w.PrepareCreate(id, owned())
	if _, err := c.Begin(ctx); err != nil {
		return c, err
	}
	return c, c.Store(ctx, value)
}

// TestALostCreateAnswerMakesOneItem: the fake carries out the first create and its answer is
// lost; the create reads the title again, finds the item its own token marks, and finishes with
// it, so the vault holds one item of the title, with the value, and its tags carry no create
// token.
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

// timingOutCreate is Client whose Create is carried out and then answers only once its call's
// deadline has passed, as a create 1Password made whose answer did not come in time.
type timingOutCreate struct{ onepassword.Client }

func (c timingOutCreate) Create(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	if _, err := c.Client.Create(ctx, item); err != nil {
		return onepassword.Item{}, err
	}
	<-ctx.Done()
	return onepassword.Item{}, ctx.Err()
}

// TestACreateThatTimesOutAfterItLandsFinishesWithItsOwnItem: a Create that 1Password carries out
// and answers only past the writer's call deadline uses that deadline up; the read after it runs
// under a deadline of its own, taken from the caller's context, finds the item its token marks,
// and the create ends with that item rather than unsettled.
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

// TestACreateRefusesAnArchivedTitle: a title an archived item holds is refused, before the value
// is read, naming the 1Password app's Archive; a title an active item holds is refused too; and
// neither refusal makes an item.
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

// TestRestoreRefusesNamingTheArchive: Restore answers ErrNoRestore, naming the 1Password app's
// Archive and the item's title, and makes no call.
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

// racingClient is a client whose next tag write, once it lands, lets another writer retag the
// item.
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

// TestARacedTagWriteReadsItsTagsBack: another writer's retag that lands between the tag write's
// Put and its read-back is beside the write, so the write reads its tags back and holds them to
// the check, whose refusal comes after the write landed: Landed, and ErrTagsChanged through it.
// A retag before the write's read refuses it, writing nothing.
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

// TestAWriteOfATitleTwoItemsHoldIsRefused: a write of a title two active items hold is refused
// naming both, and writes neither.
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

// TestTheWriterSignsInAs1PasswordsOwnToolsDo: with OP_SERVICE_ACCOUNT_TOKEN set the writer starts
// the SDK and names the service account, which is no person; without it, it runs op and names
// whom op answered, its email lowercased as the person's, with OP_ACCOUNT in the rerun prefix
// where it chose the account; and a service account op answered is no person either.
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

// TestOpenWriterRefusesSettingsWithNoVault: settings that name no vault id, or a prefix that is no
// title prefix, are refused before any sign-in.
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

// TestARetagThatMeetsAnotherWritersChangeIsTagsChanged: another writer changes the item between
// the retag's fresh read and its Put, so the Put names an older Version and the vault refuses it
// (onepassword.ErrStale, as the SDK answers 1Password's refusal). The retag answers
// secretstore.ErrTagsChanged, a definite refusal after which nothing was written, not an outcome
// it cannot tell (secretstore.OutcomeUnknown); and the vault keeps the other writer's change.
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

// opLikeWriter is a writer over a fake vault that takes a write naming an older Version, as op
// does (onepasswordtest.Fake.TakesStale), with faults between them, holding one item titled id
// with the value "v" and the tags owned() gives.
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

// TestARetagThroughOpKeepsAnotherWritersNewValue: another writer sets a new value between the
// retag's read and its write, on a vault that takes a write naming an older Version, as op does.
// The retag writes the tags it changed alone (PutTags, op's field assignments), so the other
// writer's value stands beside the retag's tier. Written as a whole item, it would put the old
// value back.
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

// TestAValueWriteThroughOpThatMeetsAnotherWriteSaysItMayHaveUndoneIt: another writer removes a tag
// between the value write's read and its write, on a vault that takes a write naming an older
// Version, as op does. The value write must send the whole item, so the removed tag is back; the
// Version 1Password answers is two past the read's, and Set answers secretstore.TagsLanded: the
// new value stands, and its words say the other write may have been undone. Through the SDK the
// same write is refused and nothing is written.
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

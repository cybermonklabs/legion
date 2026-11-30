package onepasswordtest_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

// TestALossReachesTheClientAndThrowsItsAnswerAway: the call is made and the vault holds what it
// asked for, with only its answer lost. It fires once, on a call the client carries out: a call
// the client fails keeps its own error and leaves the loss armed.
func TestALossReachesTheClientAndThrowsItsAnswerAway(t *testing.T) {
	ctx := context.Background()
	fake := &onepasswordtest.Fake{}
	faults := onepasswordtest.NewFaults(fake)

	// A Put the vault fails: an item read, then removed before the write, so the call reaches the
	// vault, which answers that it holds no such item.
	gone := fake.Hold(onepassword.Item{Title: "cipher-gone", Credential: "v"})
	read, err := faults.Get(ctx, gone.ID)
	if err != nil || len(read) != 1 {
		t.Fatalf("Get(%s) = %v, %v", gone.ID, read, err)
	}
	fake.Remove(gone.ID)
	fired := faults.LoseNextAnswer(onepasswordtest.CallPut)
	if _, err := faults.Put(ctx, read[0]); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("a Put the vault fails = %v; want the vault's own not-found, not the lost answer", err)
	}
	if calls := fake.Calls()[onepasswordtest.CallPut]; calls != 1 {
		t.Fatalf("the failed Put reached the vault %d times; want once, so the vault itself failed it", calls)
	}
	if fired() {
		t.Fatal("the loss fired on a call the vault failed; it must wait for a call the vault carries out")
	}

	fired = faults.LoseNextAnswer(onepasswordtest.CallCreate)
	made, err := faults.Create(ctx, onepassword.Item{Title: "cipher-held", Credential: "v"})
	if !errors.Is(err, onepasswordtest.ErrAnswerLost) || made.ID != "" {
		t.Fatalf("the armed Create = %+v, %v; want no item and the lost answer", made, err)
	}
	if !fired() {
		t.Error("the loss did not report that it fired, so a contract case would not know the call came")
	}
	items := fake.Items()
	if len(items) != 1 || items[0].Title != "cipher-held" {
		t.Fatalf("the vault holds %+v; the loss must throw the answer away after the call, not instead of it", items)
	}

	// It fires once: the call after it answers as usual.
	if _, err := faults.Create(ctx, onepassword.Item{Title: "cipher-second", Credential: "v"}); err != nil {
		t.Fatalf("the Create after the armed one: %v; want it to answer as usual", err)
	}

	// The Put loss armed first is still armed, and fires on the next Put the vault carries out.
	held := fake.Items()[0]
	held.Credential = "w"
	if _, err := faults.Put(ctx, held); !errors.Is(err, onepasswordtest.ErrAnswerLost) {
		t.Fatalf("the Put after the failed one = %v; want the lost answer still armed", err)
	}
	if got, _ := fake.Item(held.ID); got.Credential != "w" {
		t.Errorf("the vault holds %q after the lost Put; want the value it asked for", got.Credential)
	}
}

// TestADenialIsRefusedBeforeTheCallReachesTheClient: the armed call is refused as access denied,
// carrying the given words, and never reaches the client. It refuses once.
func TestADenialIsRefusedBeforeTheCallReachesTheClient(t *testing.T) {
	ctx := context.Background()
	fake := &onepasswordtest.Fake{}
	faults := onepasswordtest.NewFaults(fake)

	faults.DenyNext(onepasswordtest.CallCreate, "the service account may not create items in this vault")
	_, err := faults.Create(ctx, onepassword.Item{Title: "cipher-refused", Credential: "v"})
	if !errors.Is(err, onepassword.ErrDenied) || !strings.Contains(err.Error(), "may not create items") {
		t.Fatalf("the denied Create = %v; want onepassword.ErrDenied carrying the given words", err)
	}
	if calls := fake.Calls()[onepasswordtest.CallCreate]; calls != 0 {
		t.Fatalf("the denied Create reached the client %d times; a refusal must come before the call", calls)
	}
	if items := fake.Items(); len(items) != 0 {
		t.Fatalf("the vault holds %+v after a refused Create", items)
	}
	if _, err := faults.Create(ctx, onepassword.Item{Title: "cipher-allowed", Credential: "v"}); err != nil {
		t.Fatalf("the Create after the refused one: %v", err)
	}
}

// TestTheWriterRigArmsTheCallEachContractCallMakes: the rig every 1Password writer contract run
// uses, the fake's and the live one, arms a contract call's fault on the client call it makes:
// tags and set are Put, delete is Archive. Restore makes no call on 1Password, so its loss never
// fires and its denial arms nothing that a later call would meet.
func TestTheWriterRigArmsTheCallEachContractCallMakes(t *testing.T) {
	ctx := context.Background()
	fake := &onepasswordtest.Fake{}
	faults := onepasswordtest.NewFaults(fake)
	rig := faults.WriterRig(nil, "cipher-", fake)

	held := fake.Hold(onepassword.Item{Title: "cipher-held", Credential: "v"})
	fired := rig.LoseNextAnswer("tags")
	if _, err := faults.Put(ctx, held); !errors.Is(err, onepasswordtest.ErrAnswerLost) || !fired() {
		t.Fatalf("a Put after the rig armed a tags loss = %v, fired %v; want the lost answer", err, fired())
	}
	rig.DenyNext("delete", "the service account may not archive")
	if err := faults.Archive(ctx, held.ID); !errors.Is(err, onepassword.ErrDenied) {
		t.Fatalf("an Archive after the rig armed a delete denial = %v; want onepassword.ErrDenied", err)
	}

	restore := rig.LoseNextAnswer("restore")
	rig.DenyNext("restore", "nothing to refuse")
	if err := faults.Archive(ctx, held.ID); err != nil {
		t.Fatalf("an Archive after the rig armed restore's faults = %v; restore arms no call", err)
	}
	if restore() {
		t.Error("restore's loss fired, but restore makes no call on 1Password")
	}
}

// TestTheFakeRefusesAPutOfAnItemNoGetAnswered: the fake refuses, before the call, a Put of an item
// no Get or Create answered, as both real clients do (onepassword.ErrUnreadPut), and counts no
// Put. It is what keeps a rig that writes a fresh item over a held one from passing against the
// fake and failing against a real vault; the item the vault holds is left as it was.
func TestTheFakeRefusesAPutOfAnItemNoGetAnswered(t *testing.T) {
	ctx := context.Background()
	fake := &onepasswordtest.Fake{}
	held := fake.Hold(onepassword.Item{Title: "cipher-held", Credential: "v"})

	_, err := fake.Put(ctx, onepassword.Item{ID: held.ID, Title: "cipher-held", Credential: "w"})
	if !errors.Is(err, onepassword.ErrUnreadPut) {
		t.Fatalf("a Put of an item no Get answered = %v; want onepassword.ErrUnreadPut", err)
	}
	if calls := fake.Calls()[onepasswordtest.CallPut]; calls != 0 {
		t.Errorf("the refused Put counted %d Puts; it is refused before the call", calls)
	}
	if got, _ := fake.Item(held.ID); got.Credential != "v" {
		t.Errorf("the vault holds %q after a refused Put; want the value it held, v", got.Credential)
	}

	// The same write onto the item as Get answered it is carried out.
	read, err := fake.Get(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	read[0].Credential = "w"
	if _, err := fake.Put(ctx, read[0]); err != nil {
		t.Fatalf("a Put of the item Get answered = %v; want it carried out", err)
	}
}

// TestTheFakeRefusesAReadOfAnArchivedItem: the fake refuses a Get naming an archived item as the
// SDK client does (onepassword.Client.Get), answering secretstore.ErrNotFound for the whole call,
// and counts the call; a Get of the active item alone is answered. It is what makes the registry's
// contract run over the fake fail, for a store that reads an archived item, as a read of an archived
// item fails against the live vault.
func TestTheFakeRefusesAReadOfAnArchivedItem(t *testing.T) {
	ctx := context.Background()
	fake := &onepasswordtest.Fake{}
	held := fake.Hold(onepassword.Item{Title: "cipher-held", Credential: "v"})
	gone := fake.Hold(onepassword.Item{Title: "cipher-gone", Credential: "v", State: onepassword.StateArchived})

	items, err := fake.Get(ctx, held.ID, gone.ID)
	if !errors.Is(err, secretstore.ErrNotFound) || items != nil {
		t.Fatalf("a Get naming an archived item = %+v, %v; want no items and secretstore.ErrNotFound", items, err)
	}
	if calls := fake.Calls()[onepasswordtest.CallGet]; calls != 1 {
		t.Errorf("the refused Get counted %d Gets; the call is made and refused, so it counts once", calls)
	}
	if items, err := fake.Get(ctx, held.ID); err != nil || len(items) != 1 {
		t.Errorf("a Get of the active item alone = %+v, %v; want it answered", items, err)
	}
}

// TestTheFakeRefusesAPutOfAStaleVersion: a Put of an item read at Version 1, after another write
// moved it to 2, is onepassword.ErrStale, which is secretstore.ErrTagsChanged, as the SDK client
// answers 1Password's refusal of it; the vault keeps the other write, and a Put of a fresh read is
// carried out.
func TestTheFakeRefusesAPutOfAStaleVersion(t *testing.T) {
	ctx := context.Background()
	fake := &onepasswordtest.Fake{}
	held := fake.Hold(onepassword.Item{Title: "cipher-held", Credential: "first"})
	read, err := fake.Get(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	stale, other := read[0], read[0]
	other.Credential = "second"
	if _, err := fake.Put(ctx, other); err != nil {
		t.Fatalf("the other writer's Put: %v", err)
	}
	stale.Credential = "stale"
	if _, err := fake.Put(ctx, stale); !errors.Is(err, onepassword.ErrStale) || !errors.Is(err, secretstore.ErrTagsChanged) {
		t.Fatalf("a Put read at Version %d after another write = %v; want onepassword.ErrStale, which is secretstore.ErrTagsChanged", stale.Version, err)
	}
	if got, _ := fake.Item(held.ID); got.Credential != "second" {
		t.Errorf("the vault holds %q after the stale Put; want the other write's, second", got.Credential)
	}
	fresh, err := fake.Get(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh[0].Credential = "third"
	if _, err := fake.Put(ctx, fresh[0]); err != nil {
		t.Errorf("a Put of a fresh read = %v; want it carried out", err)
	}
}

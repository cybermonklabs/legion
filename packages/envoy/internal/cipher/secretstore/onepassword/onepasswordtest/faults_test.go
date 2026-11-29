package onepasswordtest_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

// TestALossReachesTheClientAndThrowsItsAnswerAway: a loss is not a refusal before the call. The
// call is made, the vault holds what it asked for, and only the answer is thrown away, which is
// what a dropped connection does and what the writer contract's lost-answer cases judge. It fires
// once, on a call the client carries out: a call the client fails keeps its own error and leaves
// the loss armed.
func TestALossReachesTheClientAndThrowsItsAnswerAway(t *testing.T) {
	ctx := context.Background()
	fake := &onepasswordtest.Fake{}
	faults := onepasswordtest.NewFaults(fake)

	fired := faults.LoseNextAnswer(onepasswordtest.CallPut)
	if _, err := faults.Put(ctx, onepassword.Item{ID: "no-such-item", Title: "cipher-missing"}); errors.Is(err, onepasswordtest.ErrAnswerLost) || err == nil {
		t.Fatalf("a Put the vault fails = %v; want the vault's own error, not the lost answer", err)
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

// TestADenialIsRefusedBeforeTheCallReachesTheClient: a denial is not a skip. The armed call is
// refused as access denied, carrying the given words, and it never reaches the client, so on a
// real vault nothing is written by a call the case expects to be refused. It refuses once.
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

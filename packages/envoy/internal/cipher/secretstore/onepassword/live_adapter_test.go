//go:build onepasswordlive

package onepassword_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
)

// TestTheLiveWriterRigsHooksWorkBeforeAVaultExists runs the live rig's own hooks, the ones
// TestOnePasswordLiveRunsTheWriterContract installs, with the fake in place of the real client.
// It needs no vault, so the adapter is proved before the live run can happen: without it the
// first live run would fail for the rig's reasons rather than 1Password's, which is what a
// no-op hook does.
//
// Every case must run and pass, and none may skip: a live run counts only when each contract case
// passes and none is skipped (R4 of this store's approved requirements). The denial case runs too,
// its refusal made at the client's edge as the fake makes one.
func TestTheLiveWriterRigsHooksWorkBeforeAVaultExists(t *testing.T) {
	secretstoretest.WriterContract(t, "onepassword-live-adapter", func(t *testing.T) secretstoretest.WriterRig {
		fake := &onepasswordtest.Fake{}
		arms := &liveArms{arms: map[string]liveArm{}}
		opts := onepasswordtest.Failing(t)
		onepasswordtest.Use(t, &opts, armed{Client: fake, arms: arms}, onepassword.OpAccount{Email: "ada@example.com"})
		w, err := onepassword.Backend{}.OpenWriter(context.Background(), secretstore.Settings{
			Store: onepassword.Name, Prefix: "cipher-",
			Fields: map[string]string{"onepassword_vault": "vault0000000000000000000aa"},
			Words:  func(s string) string { return s },
		}, secretstore.WriterOptions{Stores: []secretstore.StoreOptions{opts}})
		if err != nil {
			t.Fatalf("OpenWriter: %v", err)
		}
		t.Cleanup(func() { _ = w.Close() })
		return secretstoretest.WriterRig{
			Writer: w, Prefix: "cipher-",
			LoseNextAnswer: liveLoseNextAnswer(arms),
			DenyNext:       liveDenyNext(arms),
			Retag: func(t *testing.T, id string, tags map[string]string) {
				t.Helper()
				liveRetag(t, fake, id, tags)
			},
		}
	})
}

// TestTheLiveRigsLossReachesTheServiceAndThrowsItsAnswerAway: the loss the live rig arms is not a
// refusal before the call. The call is made, the vault holds what it asked for, and only the
// answer is thrown away, which is what a dropped connection does and what the contract's
// lost-answer cases judge.
func TestTheLiveRigsLossReachesTheServiceAndThrowsItsAnswerAway(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	arms := &liveArms{arms: map[string]liveArm{}}
	client := armed{Client: fake, arms: arms}

	fired := liveLoseNextAnswer(arms)("create")
	made, err := client.Create(context.Background(), onepassword.Item{Title: "cipher-held", Credential: "v"})
	if !errors.Is(err, errAnswerLost) {
		t.Fatalf("the armed Create = %+v, %v; want the lost answer", made, err)
	}
	if !fired() {
		t.Error("the loss did not report that it fired, so a contract case would not know the call came")
	}
	items := fake.Items()
	if len(items) != 1 || items[0].Title != "cipher-held" {
		t.Fatalf("the vault holds %+v; the loss must throw the answer away after the call, not instead of it", items)
	}

	// It fires once: the call after it answers as usual.
	if _, err := client.Create(context.Background(), onepassword.Item{Title: "cipher-second", Credential: "v"}); err != nil {
		t.Fatalf("the Create after the armed one: %v; want it to answer as usual", err)
	}
}

// TestTheLiveRigsDenialIsRefusedBeforeTheCallReachesTheVault: the rig's denial is not a skip. The
// armed call is refused as access denied, carrying the given words, and it never reaches the
// client, so on a real vault nothing is written by a call the case expects to be refused.
func TestTheLiveRigsDenialIsRefusedBeforeTheCallReachesTheVault(t *testing.T) {
	fake := &onepasswordtest.Fake{}
	arms := &liveArms{arms: map[string]liveArm{}}
	client := armed{Client: fake, arms: arms}

	liveDenyNext(arms)("create", "the service account may not create items in this vault")
	_, err := client.Create(context.Background(), onepassword.Item{Title: "cipher-refused", Credential: "v"})
	if !errors.Is(err, onepassword.ErrDenied) || !strings.Contains(err.Error(), "may not create items") {
		t.Fatalf("the denied Create = %v; want onepassword.ErrDenied carrying the given words", err)
	}
	if calls := fake.Calls()[onepasswordtest.CallCreate]; calls != 0 {
		t.Fatalf("the denied Create reached the client %d times; a refusal must come before the call", calls)
	}
	if items := fake.Items(); len(items) != 0 {
		t.Fatalf("the vault holds %+v after a refused Create", items)
	}
	// It refuses once: the call after it reaches the client.
	if _, err := client.Create(context.Background(), onepassword.Item{Title: "cipher-allowed", Credential: "v"}); err != nil {
		t.Fatalf("the Create after the refused one: %v", err)
	}
}

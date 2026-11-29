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
// Every case the rig claims to run must pass, and the one case a real vault cannot produce must
// skip by name with its reason rather than pass. Both halves are checked here.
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
			DenyNext:       liveDenyNext(t),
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

// TestTheLiveRigsDenialSkipsItsCaseByName: a real vault cannot be made to refuse one call of a
// token that may write, so the rig skips that case rather than passing it. The skip names the
// call and says why, and the read-only token's denial is the live permission case instead.
func TestTheLiveRigsDenialSkipsItsCaseByName(t *testing.T) {
	skipped := &skipRecorder{T: t}
	liveDenyNext(skipped)("set", "access denied")
	if !skipped.skipped {
		t.Fatal("the rig's DenyNext did not skip its case; a hook that does nothing makes the case fail for the rig's reason, not the service's")
	}
	for _, want := range []string{"set", "cannot be made to deny", "read-only token"} {
		if !strings.Contains(skipped.message, want) {
			t.Errorf("the skip's reason is %q, which does not say %q", skipped.message, want)
		}
	}
}

// skipRecorder records a Skipf rather than skipping, so a test can read what the rig said.
type skipRecorder struct {
	*testing.T
	skipped bool
	message string
}

func (s *skipRecorder) Skipf(format string, args ...any) {
	s.skipped = true
	s.message = sprintf(format, args...)
}

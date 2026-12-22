package oauth_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// standingThatPanics is the store the hold gate keeps Dispatch's answers in, except that its read
// of one person's kept standing panics.
type standingThatPanics struct {
	projectaccess.Keeper
	person string
}

func (k standingThatPanics) PersonStanding(ctx context.Context, person string) (store.Standing, bool, error) {
	if person == k.person {
		panic("the stand-in's read of " + person + "'s standing panics")
	}
	return k.Keeper.PersonStanding(ctx, person)
}

// batchReader is the listed caller these batch calls ask as. No fixture binds a token's entry to
// any account, so every position reads as it would to any listed caller.
var batchReader = identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:dispatch:dispatch"}

// TestAHoldCheckThatPanicsLeavesItsPersonUncheckable: IntrospectBatch asks the hold gate on
// goroutines of its own, where no HTTP server recovers a panic. With Dispatch down and the
// client's cache aged out, the gate answers each person from the standing it kept, and the
// stand-in's read of ada's panics. Each of ada's positions is a *HoldUncheckableError naming the
// panic, which the batch route answers 503 HOLD_UNCHECKABLE, and none is answered inactive; each
// of bob's is answered live from his kept standing; and the test binary lives on.
//
// Control: the batch's hold check without its recover ends the test binary with the panic.
func TestAHoldCheckThatPanicsLeavesItsPersonUncheckable(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob)
	d.access.Keep(standingThatPanics{Keeper: d.store, person: person}, nil, nil)
	f := newExchangeFixture(t, d.configure)
	// Each machine login's redemption asks the gate while Dispatch answers, which keeps each
	// person's standing and reads none.
	ada := f.devBoxToken(t, newKey(t), person)
	bob := f.devBoxToken(t, newKey(t), servedBob)
	d.standIn.SetDown(true)
	d.pastCache()

	tokens := []string{ada, bob, ada, bob}
	results, err := f.provider.IntrospectBatch(t.Context(), tokens, batchReader)
	if err != nil || len(results) != len(tokens) {
		t.Fatalf("IntrospectBatch = %d results, %v; want %d", len(results), err, len(tokens))
	}
	for i, token := range tokens {
		got := results[i]
		if token == bob {
			if got.Err != nil || !got.Answer.Active || got.Answer.Held {
				t.Errorf("bob's position %d = %+v, %v; want live and not held, from his kept standing", i, got.Answer, got.Err)
			}
			continue
		}
		var uncheckable *oauth.HoldUncheckableError
		if !errors.As(got.Err, &uncheckable) || !reflect.DeepEqual(got.Answer, oauthwire.Introspection{}) {
			t.Errorf("ada's position %d = %+v, %v; want no answer and a HoldUncheckableError", i, got.Answer, got.Err)
			continue
		}
		cause := uncheckable.Verdict.Err
		if status, code, _ := uncheckable.Verdict.Refusal(); status != http.StatusServiceUnavailable || code != hold.CodeUncheckable ||
			uncheckable.Verdict.Person != person || cause == nil || !strings.Contains(cause.Error(), "panicked: the stand-in's read of "+person+"'s standing panics") {
			t.Errorf("ada's position %d is refused %d %s for %q, %v; want 503 %s for %s, naming the panic", i, status, code,
				uncheckable.Verdict.Person, cause, hold.CodeUncheckable, person)
		}
	}
}

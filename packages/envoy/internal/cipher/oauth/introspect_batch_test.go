package oauth_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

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

var batchReader = identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:dispatch:dispatch"}

func TestAHoldCheckThatPanicsLeavesItsPersonUncheckable(t *testing.T) {
	t.Parallel()
	d := newHoldDispatch(t, nil, person, servedBob)
	d.access.Keep(standingThatPanics{Keeper: d.store, person: person}, nil, nil)
	f := newExchangeFixture(t, d.configure)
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

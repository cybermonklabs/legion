package oauth_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var batchReader = identity.Account{Kind: "kubernetes", Address: "system:serviceaccount:dispatch:dispatch"}

func TestAHoldCheckThatPanicsLeavesItsPersonUncheckable(t *testing.T) {
	t.Parallel()
	var panicOnCheck atomic.Bool
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.Exchange.Hold = hold.New(func(_ context.Context, login string) hold.Verdict {
			if login == person && panicOnCheck.Load() {
				panic("the stand-in's hold check panics")
			}
			return hold.Verdict{Kind: hold.Served, Person: login}
		})
	})
	adaKey := newKey(t)
	ada := f.devBoxToken(t, adaKey, person)
	bob := f.devBoxToken(t, newKey(t), servedBob)
	panicOnCheck.Store(true)

	tokens := []string{ada, bob, ada, bob}
	results, err := f.provider.IntrospectBatch(t.Context(), tokens, batchReader)
	if err != nil || len(results) != len(tokens) {
		t.Fatalf("IntrospectBatch = %d results, %v; want %d", len(results), err, len(tokens))
	}
	for i, token := range tokens {
		got := results[i]
		if token == bob {
			if got.Err != nil || !got.Answer.Active || got.Answer.Held {
				t.Errorf("bob's position %d = %+v, %v; want live and served", i, got.Answer, got.Err)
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
			uncheckable.Verdict.Person != person || cause == nil || !strings.Contains(cause.Error(), "panicked: the stand-in's hold check panics") {
			t.Errorf("ada's position %d is refused %d %s for %q, %v; want 503 %s for %s, naming the panic", i, status, code,
				uncheckable.Verdict.Person, cause, hold.CodeUncheckable, person)
		}
	}

	before := f.count(t, "oauth_access_tokens")
	status, body := f.exchange(t, exchangeForm(ada, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), adaKey)
	expectTrade(t, "a token trade while the hold check panics", status, body, http.StatusInternalServerError, "server_error", uncheckableWords)
	expectNothingMinted(t, f, "the uncheckable trade", before)
}

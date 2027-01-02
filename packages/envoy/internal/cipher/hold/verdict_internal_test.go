package hold

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestVerdictRefusalUsesFixedWords(t *testing.T) {
	const person = "ada@example.com"
	const heldWords = "Your credentials are held by the sign-in service. Sign in to Dispatch again to end the hold. Nothing needs to be issued again."
	const uncheckableWords = "Cipher cannot reach the sign-in service, so it cannot check holds. Nothing is revoked. Try again in a few minutes. A new sign-in does not help."
	diagnostic := errors.New("failed to connect to user=broker database=broker_db host=10.0.0.7: connection refused")
	for _, tc := range []struct {
		name   string
		kind   Kind
		status int
		code   string
		words  string
	}{
		{"served", Served, 0, "", ""},
		{"held", Held, http.StatusForbidden, "MEMBERSHIP_HELD", heldWords},
		{"uncheckable", Uncheckable, http.StatusServiceUnavailable, "HOLD_UNCHECKABLE", uncheckableWords},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := Verdict{Kind: tc.kind, Person: person, Err: diagnostic}
			status, code, words := v.Refusal()
			if status != tc.status || code != tc.code || words != tc.words {
				t.Errorf("Refusal() = %d %q %q, want %d %q %q", status, code, words, tc.status, tc.code, tc.words)
			}
			if got := v.Words(); got != tc.words {
				t.Errorf("Words() = %q, want %q", got, tc.words)
			}
			if strings.Contains(words, "user=") || strings.Contains(words, "10.0.0.7") || strings.Contains(words, person) {
				t.Errorf("Refusal() exposed a diagnostic or person in %q", words)
			}
		})
	}

	v := Verdict{Kind: Held, Person: person, Err: diagnostic}
	if got := v.HeldWords(); got != heldWords {
		t.Errorf("HeldWords() = %q, want %q", got, heldWords)
	}
}

func TestDecideOfANilGateServes(t *testing.T) {
	var g *Gate
	for _, person := range []string{"ada@example.com", "", "  "} {
		want := Verdict{Kind: Served, Person: person}
		if got := g.Decide(t.Context(), person); got != want {
			t.Errorf("a nil gate's Decide(%q) = %+v, want %+v", person, got, want)
		}
	}
}

func TestNewWithoutASourceReturnsNil(t *testing.T) {
	if g := New(nil); g != nil {
		t.Fatal("New(nil) returned a gate")
	}
}

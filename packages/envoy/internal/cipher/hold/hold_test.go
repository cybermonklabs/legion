package hold_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/hold"
)

func TestHoldGateChecksTheCanonicalLogin(t *testing.T) {
	const person = "ada@example.com"
	ctx := t.Context()
	gate := hold.New(func(gotCtx context.Context, login string) hold.Verdict {
		if gotCtx != ctx {
			t.Error("the source received a different context")
		}
		if login == person {
			return hold.Verdict{Kind: hold.Held}
		}
		return hold.Verdict{Kind: hold.Served}
	})
	const input = " Ada@Example.com "
	want := hold.Verdict{Kind: hold.Held, Person: person}
	if got := gate.Decide(ctx, input); got != want {
		t.Fatalf("Decide(%q) = %+v, want %+v", input, got, want)
	}
}

func TestHoldGateReadsTheCurrentSourceVerdict(t *testing.T) {
	const person = "ada@example.com"
	unavailable := errors.New("cannot read applied hold state")
	var answer hold.Verdict
	gate := hold.New(func(context.Context, string) hold.Verdict { return answer })
	for _, want := range []hold.Verdict{
		{Kind: hold.Served, Person: person},
		{Kind: hold.Held, Person: person},
		{Kind: hold.Uncheckable, Person: person, Err: unavailable},
		{Kind: hold.Served, Person: person},
	} {
		answer = hold.Verdict{Kind: want.Kind, Err: want.Err}
		if got := gate.Decide(t.Context(), person); got != want {
			t.Fatalf("Decide(%q) = %+v, want %+v", person, got, want)
		}
	}
}

func TestHoldGateRefusesAnEmptyLogin(t *testing.T) {
	gate := hold.New(func(context.Context, string) hold.Verdict {
		t.Error("the source received an empty login")
		return hold.Verdict{Kind: hold.Served}
	})
	for _, person := range []string{"", "  "} {
		if got := gate.Decide(t.Context(), person); got.Kind != hold.Uncheckable || got.Person != "" || got.Err == nil {
			t.Errorf("Decide(%q) = %+v, want Uncheckable with an empty person and a diagnostic error", person, got)
		}
	}
}

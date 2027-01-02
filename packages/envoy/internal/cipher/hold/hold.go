package hold

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// Source decides the hold for a canonical login.
type Source func(context.Context, string) Verdict

type Gate struct {
	source Source
}

// New returns a gate backed by source, or nil when source is nil.
func New(source Source) *Gate {
	if source == nil {
		return nil
	}
	return &Gate{source: source}
}

func (g *Gate) Decide(ctx context.Context, person string) Verdict {
	if g == nil {
		return Verdict{Kind: Served, Person: person}
	}
	person = record.CanonicalLogin(person)
	if person == "" {
		return Verdict{Kind: Uncheckable, Err: errors.New("hold: a person's hold is checked, and none was named")}
	}
	verdict := g.source(ctx, person)
	verdict.Person = person
	return verdict
}

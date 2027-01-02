package hold

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"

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

// Decide fails closed if the source panics, including when called outside an HTTP handler.
func (g *Gate) Decide(ctx context.Context, person string) (verdict Verdict) {
	if g == nil {
		return Verdict{Kind: Served, Person: person}
	}
	person = record.CanonicalLogin(person)
	if person == "" {
		return Verdict{Kind: Uncheckable, Err: errors.New("hold: a person's hold is checked, and none was named")}
	}
	defer func() {
		if panicValue := recover(); panicValue != nil {
			err := fmt.Errorf("hold: checking %s panicked: %v", person, panicValue)
			slog.ErrorContext(ctx, "broker: a hold check panicked", "error", err, "stack", string(debug.Stack()))
			verdict = Verdict{Kind: Uncheckable, Person: person, Err: err}
		}
	}()
	verdict = g.source(ctx, person)
	verdict.Person = person
	return verdict
}

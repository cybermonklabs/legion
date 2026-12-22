package intake

import (
	"context"
	"errors"
	"fmt"
)

type factReadsKey struct{}

type commitComparison struct {
	Repository string
	Base       string
	Head       string
	Session    string
	Roles      string
}

type ownerBranch struct {
	repo, branch, fallback string
}

type factReads map[any]any

type deferredFactRead struct {
	request any
	word    string
	read    func(context.Context) (any, error)
}

func (r *deferredFactRead) Error() string {
	return r.word
}

// CompareBeforeFact returns a read made outside the fact's transaction. The
// caller can discover the required range only after the workflow resolves the
// step's pull request. A changed range or session requires a new read.
func CompareBeforeFact(ctx context.Context, repo, base, head, session, roles string, read func(context.Context) (bool, error)) (bool, error) {
	return readForFact(ctx, commitComparison{Repository: repo, Base: base, Head: head, Session: session, Roles: roles},
		"read commit attribution on "+repo+" at "+head, read)
}

// OwnerBaseBeforeFact pins the start of an owner's implementation run without
// reading a moving branch inside the fact's transaction.
func OwnerBaseBeforeFact(ctx context.Context, repo, branch, fallback string, read func(context.Context) (string, error)) (string, error) {
	return readForFact(ctx, ownerBranch{repo, branch, fallback}, "read owner implementation base on "+repo+" at "+branch, read)
}

func readForFact[T any](ctx context.Context, request any, word string, read func(context.Context) (T, error)) (T, error) {
	var zero T
	reads, ok := ctx.Value(factReadsKey{}).(*factReads)
	if !ok {
		return zero, fmt.Errorf("%s: requires an outer fact", word)
	}
	if candidate, ok := (*reads)[request]; ok {
		return candidate.(T), nil
	}
	return zero, &deferredFactRead{request: request, word: word, read: func(ctx context.Context) (any, error) {
		return read(ctx)
	}}
}

// WithCommitComparisons is the same read/replay boundary for a standalone
// runner operation, such as the work point of a start that waited for its agent.
func WithCommitComparisons(ctx context.Context, apply func(context.Context) error) error {
	var reads factReads
	ctx = context.WithValue(ctx, factReadsKey{}, &reads)
	for {
		again, err := reads.resolve(ctx, apply(ctx))
		if !again {
			return err
		}
	}
}

func (r *factReads) resolve(ctx context.Context, err error) (bool, error) {
	var lookup *deferredFactRead
	if !errors.As(err, &lookup) {
		return false, err
	}
	value, readErr := lookup.read(ctx)
	if readErr != nil {
		return false, fmt.Errorf("%s: %w", lookup, readErr)
	}
	if *r == nil {
		*r = make(factReads)
	}
	(*r)[lookup.request] = value
	return true, nil
}

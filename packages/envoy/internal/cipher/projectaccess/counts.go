package projectaccess

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
)

// uncounted stands for a count that could not be read. No loss ever makes a count this one.
const uncounted = -1

var errUncounted = errors.New("projectaccess: how often access was lost could not be read before the question")

// unstored is err, how the write of an answer stamped with counts ended. The store answers
// accesscount.ErrMoved for uncounted too, where no loss need have come: that write failed.
func unstored(err error, counts accesscount.Counts) error {
	if errors.Is(err, accesscount.ErrMoved) && slices.Contains(slices.Collect(maps.Values(counts)), uncounted) {
		return errUncounted
	}
	return err
}

// counts answers what an answer of Dispatch to a question that is asked now is stamped with: the counts
// of names from before the question. In a decision they are those that it first read.
func (c *Client) counts(ctx context.Context, names ...accesscount.Name) accesscount.Counts {
	if c.kept == nil {
		return nil
	}
	read := func(names []accesscount.Name) (accesscount.Counts, error) {
		ctx, cancel := context.WithTimeout(ctx, keptReadTimeout)
		defer cancel()
		return c.kept.keeper.AccessCounts(ctx, names)
	}
	decision := accesscount.From(ctx)
	var counts accesscount.Counts
	var err error
	if decision == nil {
		counts, err = read(names)
	} else {
		counts, err = decision.Counts(names, read)
	}
	if err == nil {
		return counts
	}
	if decision != nil {
		decision.Move()
	}
	counts = accesscount.Counts{}
	for _, name := range names {
		counts[name] = uncounted
	}
	return counts
}

// basis is what a decision rests on for one question. Outside a decision it is the zero basis.
type basis struct {
	decision *accesscount.Seen
	counts   accesscount.Counts
}

func (c *Client) basisOf(ctx context.Context, names ...accesscount.Name) basis {
	decision := accesscount.From(ctx)
	if decision == nil {
		return basis{}
	}
	return basis{decision: decision, counts: c.counts(ctx, names...)}
}

// takes says whether the decision can rest on an answer that is stamped with counts. One that refuses
// gives nothing back that a loss took, so it stands whatever its counts are.
func (b basis) takes(counts accesscount.Counts, refuses bool) bool {
	return b.decision == nil || refuses || maps.Equal(counts, b.counts)
}

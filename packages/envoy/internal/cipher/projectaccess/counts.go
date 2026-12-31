package projectaccess

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
)

// uncounted stands for a count that could not be read. No loss ever makes a count this one.
const uncounted = -1

// look is the counts that the questions of one request compare the answers in memory with. Each count is
// read once, before the first answer that needs it.
type look struct {
	mu       sync.Mutex
	counts   accesscount.Counts
	expected map[accesscount.Name]bool
}

type lookKey struct{}

// Expect is ctx for a request that will ask about person, where it is not empty, and about projects.
// The first count that the request needs is then read together with theirs, so that a list costs one
// read and not one for each row. A question without Expect is answered as well, and reads its own.
//
// The counts are read once, so ctx is for one operation, and not for one that waits or repeats. In a
// decision (accesscount.Track), which reads its counts itself, it is ctx unchanged.
func Expect(ctx context.Context, person string, projects ...string) context.Context {
	if accesscount.From(ctx) != nil {
		return ctx
	}
	seen, _ := ctx.Value(lookKey{}).(*look)
	if seen == nil {
		seen = &look{counts: accesscount.Counts{}, expected: map[accesscount.Name]bool{}}
		ctx = context.WithValue(ctx, lookKey{}, seen)
	}
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if person != "" {
		seen.expect(accesscount.Person(person))
	}
	for _, project := range projects {
		seen.expect(accesscount.Project(project))
	}
	return ctx
}

func (l *look) expect(name accesscount.Name) {
	if _, known := l.counts[name]; !known {
		l.expected[name] = true
	}
}

// of answers the counts of names. Those that the request has not read yet it reads with read, and one
// that cannot be read is uncounted for the whole request.
func (l *look) of(names []accesscount.Name, read func([]accesscount.Name) (accesscount.Counts, error)) accesscount.Counts {
	l.mu.Lock()
	defer l.mu.Unlock()
	if slices.ContainsFunc(names, func(name accesscount.Name) bool { _, known := l.counts[name]; return !known }) {
		for _, name := range names {
			l.expect(name)
		}
		asked := slices.Collect(maps.Keys(l.expected))
		clear(l.expected)
		now, err := read(asked)
		for _, name := range asked {
			l.counts[name] = uncounted
			if err == nil {
				l.counts[name] = now[name]
			}
		}
	}
	counts := accesscount.Counts{}
	for _, name := range names {
		counts[name] = l.counts[name]
	}
	return counts
}

type endedWithTokenKey struct{}

// EndedWithToken is ctx for a caller of Client.MemberKind that lets a person in only with a token of
// theirs that the database calls good. The loss that limits a person ends each token of theirs, so a full
// in memory lets nobody in there who was limited since, and the question reads no count.
func EndedWithToken(ctx context.Context) context.Context {
	return context.WithValue(ctx, endedWithTokenKey{}, true)
}

func endedWithToken(ctx context.Context) bool {
	marked, _ := ctx.Value(endedWithTokenKey{}).(bool)
	return marked
}

// counts answers what an answer of Dispatch to a question that is asked now is stamped with: the counts
// of names from before the question. In a decision they are those that it first read, and in any other
// request those of its look.
func (c *Client) counts(ctx context.Context, names ...accesscount.Name) accesscount.Counts {
	if c.kept == nil {
		return nil
	}
	decision := accesscount.From(ctx)
	if decision == nil {
		seen, _ := Expect(ctx, "").Value(lookKey{}).(*look)
		return seen.of(names, func(names []accesscount.Name) (accesscount.Counts, error) {
			// The read serves the whole request, so the end of one question's time does not end it.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keptReadTimeout)
			defer cancel()
			return c.kept.keeper.AccessCounts(ctx, names)
		})
	}
	counts, err := decision.Counts(names, func(names []accesscount.Name) (accesscount.Counts, error) {
		ctx, cancel := context.WithTimeout(ctx, keptReadTimeout)
		defer cancel()
		return c.kept.keeper.AccessCounts(ctx, names)
	})
	if err == nil {
		return counts
	}
	decision.Move()
	counts = accesscount.Counts{}
	for _, name := range names {
		counts[name] = uncounted
	}
	return counts
}

// basis is what a decision, or any other request, rests on for one question.
type basis struct {
	decision *accesscount.Seen
	counts   accesscount.Counts
}

func (c *Client) basisOf(ctx context.Context, names ...accesscount.Name) basis {
	return basis{decision: accesscount.From(ctx), counts: c.counts(ctx, names...)}
}

// takes says whether an answer that is stamped with counts can be rested on. One that refuses gives
// nothing back that a loss took, so it stands whatever its counts are. In a decision each other answer
// has the counts that the decision read, since its token is stored at them. Outside one it was asked at
// those counts or at later ones, which hold each loss that the request can know of.
func (b basis) takes(counts accesscount.Counts, refuses bool) bool {
	if refuses {
		return true
	}
	if b.decision != nil {
		return maps.Equal(counts, b.counts)
	}
	for name, now := range b.counts {
		if at, asked := counts[name]; !asked || now == uncounted || at < now {
			return false
		}
	}
	return true
}

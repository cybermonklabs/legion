package projectaccess

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"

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

// ErrOvertaken is a decision that losses of access overtook twice while it asked Dispatch.
var ErrOvertaken = errors.New("projectaccess: the losses of access moved while the decision was made, and again when it was made anew")

// look is the counts that the questions of one request compare the answers in memory with. Each count is
// read once with read, before the first answer that needs it. The read serves the whole request, so it ends
// with ctx, the context of the request, and not with the time of the question that comes first.
type look struct {
	mu       sync.Mutex
	ctx      context.Context
	counts   accesscount.Counts
	expected map[accesscount.Name]bool
	asked    map[accesscount.Name]bool
	read     func(context.Context, []accesscount.Name) (accesscount.Counts, error)
}

type lookKey struct{}

// settledKey marks a context whose counts are read once more by the Settle that made it, or by nobody
// (AsOfNow).
type settledKey struct{}

// Expect is ctx for a request that will ask about person, where it is not empty, and about projects.
// The first count that the request needs is then read together with theirs, so that a list costs one
// read and not one for each row. A question without Expect is answered as well, and reads its own.
//
// The counts are read once, so ctx is for one operation, and not for one that waits or repeats. In a
// trade (accesscount.Track), which reads its counts itself, it is ctx unchanged.
func Expect(ctx context.Context, person string, projects ...string) context.Context {
	if accesscount.From(ctx) != nil {
		return ctx
	}
	seen, _ := ctx.Value(lookKey{}).(*look)
	if seen == nil {
		seen = &look{ctx: ctx, counts: accesscount.Counts{}, expected: map[accesscount.Name]bool{}, asked: map[accesscount.Name]bool{}}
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

// Settle answers what decide answers, which gives one verdict on several answers of Dispatch. A question
// can take seconds, and a loss can come after it while decide asks the next one. So the counts are read
// once more at the verdict, and where one that decide rests on has moved, decide runs again. Where one
// moves then too, the error is ErrOvertaken. An error of decide lets nobody in, so it stands.
//
// decide writes nothing where it answers no error. Within another Settle, or in a trade, it runs once.
func Settle[T any](ctx context.Context, decide func(ctx context.Context) (T, error)) (T, error) {
	if ctx.Value(settledKey{}) != nil || accesscount.From(ctx) != nil {
		return decide(ctx)
	}
	ctx = AsOfNow(ctx)
	seen, _ := ctx.Value(lookKey{}).(*look)
	for range 2 {
		got, err := decide(ctx)
		if err != nil || !seen.moved() {
			return got, err
		}
	}
	var none T
	return none, ErrOvertaken
}

// AsOfNow is ctx for a list, whose rows are all judged by the counts from its start. A Settle within it
// runs once, so that the list does not read the counts for each row.
func AsOfNow(ctx context.Context) context.Context {
	return context.WithValue(Expect(ctx, ""), settledKey{}, true)
}

func (l *look) expect(name accesscount.Name) {
	if _, known := l.counts[name]; !known {
		l.expected[name] = true
	}
}

// of answers the counts of names. Those that the request has not read yet it reads with read, and one
// that cannot be read is uncounted for the whole request.
func (l *look) of(names []accesscount.Name, read func(context.Context, []accesscount.Name) (accesscount.Counts, error)) accesscount.Counts {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.read = read
	for _, name := range names {
		l.asked[name] = true
	}
	if slices.ContainsFunc(names, func(name accesscount.Name) bool { _, known := l.counts[name]; return !known }) {
		for _, name := range names {
			l.expect(name)
		}
		asked := slices.Collect(maps.Keys(l.expected))
		clear(l.expected)
		now, err := read(l.ctx, asked)
		maps.Copy(l.counts, orUncounted(asked, now, err))
	}
	counts := accesscount.Counts{}
	for _, name := range names {
		counts[name] = l.counts[name]
	}
	return counts
}

// moved reads the counts of the look once more and says whether one that decide asked for is another than
// before. One that can be read only now counts as moved, since a loss can have come after the answer that
// decide rests on. So does one that can no longer be read. The look forgets that one, and decide reads it
// anew before its first question, so that one failed read refuses nobody. One that can be read neither time
// has not moved: nothing tells of a loss. The read has time of its own, since a decision can have used up
// the time of its request and rest on stored answers.
func (l *look) moved() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.counts) == 0 {
		return false
	}
	before, names := l.counts, slices.Collect(maps.Keys(l.counts))
	read, err := l.read(context.WithoutCancel(l.ctx), names)
	now := orUncounted(names, read, err)
	l.counts = now
	if err != nil {
		l.counts = accesscount.Counts{}
		for _, name := range names {
			l.expected[name] = true
		}
	}
	return slices.ContainsFunc(names, func(name accesscount.Name) bool { return l.asked[name] && before[name] != now[name] })
}

// orUncounted answers the count of each of names in read, or uncounted for each where the read failed.
func orUncounted(names []accesscount.Name, read accesscount.Counts, err error) accesscount.Counts {
	counts := accesscount.Counts{}
	for _, name := range names {
		counts[name] = uncounted
		if err == nil {
			counts[name] = read[name]
		}
	}
	return counts
}

type endedWithTokenKey struct{}

// EndedWithToken is ctx for a caller of Client.MemberKind that lets a person in only with a token of
// theirs that the database calls good. The loss that limits a person ends each token of theirs, so a full
// in memory lets nobody in there who was limited since, and it is taken without a read of the counts.
func EndedWithToken(ctx context.Context) context.Context {
	return context.WithValue(ctx, endedWithTokenKey{}, true)
}

func endedWithToken(ctx context.Context) bool {
	marked, _ := ctx.Value(endedWithTokenKey{}).(bool)
	return marked
}

// counts answers what an answer of Dispatch to a question that is asked now is stamped with: the counts
// of names from before the question. In a trade they are those that it first read, and in any other
// request those of its look.
func (c *Client) counts(ctx context.Context, names ...accesscount.Name) accesscount.Counts {
	if c.kept == nil {
		return nil
	}
	decision := accesscount.From(ctx)
	if decision == nil {
		seen, _ := Expect(ctx, "").Value(lookKey{}).(*look)
		return seen.of(names, c.readCounts)
	}
	counts, err := decision.Counts(names, func(names []accesscount.Name) (accesscount.Counts, error) {
		return c.readCounts(ctx, names)
	})
	if err == nil {
		return counts
	}
	decision.Move()
	return orUncounted(names, nil, err)
}

func (c *Client) readCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
	ctx, cancel := context.WithTimeout(ctx, keptReadTimeout)
	defer cancel()
	return c.kept.keeper.AccessCounts(ctx, names)
}

// basis is what a request rests on for one question. Only a trade has a decision.
type basis struct {
	decision *accesscount.Seen
	counts   accesscount.Counts
}

func (c *Client) basisOf(ctx context.Context, names ...accesscount.Name) basis {
	return basis{decision: accesscount.From(ctx), counts: c.counts(ctx, names...)}
}

// takes says whether an answer that is stamped with counts can be rested on. One that refuses gives
// nothing back that a loss took, so it stands whatever its counts are. In a trade each other answer has
// the counts that the trade read, since its token is stored at them. Outside one it was asked at those
// counts or at later ones, which hold each loss that the request can know of.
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

package serverlevel

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Run compares the servers until every store has passed, or until the limit ends. Its error is that
// of ctx, or of a comparison that does not name the hub's servers. Every other finding, a server
// that cannot be read among them, is in the Result.
func (c Comparison) Run(ctx context.Context) (Result, error) {
	if len(c.Servers) != serverCount {
		return Result{}, fmt.Errorf("the hub has %d servers, and the comparison names %d", serverCount, len(c.Servers))
	}
	end := c.Clock.Now().Add(c.Limit)
	within, cancel := c.Clock.WithDeadline(ctx, end)
	defer cancel()
	p := progress{passes: map[Store]Pass{}}
	for {
		p.add(within, c, c.read(within))
		result := p.result()
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if result.Level || c.Clock.Now().Add(Interval).After(end) {
			return result, nil
		}
		if err := c.Clock.Sleep(ctx, Interval); err != nil {
			return result, err
		}
	}
}

type progress struct {
	// window are the last rounds, each of which read every server at the same starts.
	window []round
	last   round
	starts map[string]time.Time
	passes map[Store]Pass
	// behind is the last judgement of each store that is left.
	behind map[Store][]Behind
}

// add takes one round in. A round that could not read every server ends the window: what the server
// held then is not known. A server that started again takes back every pass and every finding, and
// ends the window too, since a start can lose messages or bring them back.
func (p *progress) add(ctx context.Context, c Comparison, r round) {
	p.last = r
	if len(r.unread) > 0 {
		p.window = nil
		return
	}
	if starts := r.starts(); !maps.EqualFunc(p.starts, starts, time.Time.Equal) {
		p.starts, p.window, p.behind = starts, nil, nil
		clear(p.passes)
	}
	p.window = append(p.window, r)
	for len(p.window) > 1 && r.began.Sub(p.window[1].ended) >= Window {
		p.window = p.window[1:]
	}
	if r.began.Sub(p.window[0].ended) < Window {
		return
	}
	stores := p.left()
	v := judge(p.window, stores, c.Leftovers, nil)
	if len(v.questions) > 0 {
		v = judge(p.window, stores, c.Leftovers, c.answers(ctx, v.questions))
	}
	p.behind = v.behind
	if len(p.absent()) > 0 {
		return
	}
	for _, store := range v.level {
		p.passes[store] = Pass{Store: store, At: r.ended, Starts: p.starts}
	}
}

func (p *progress) left() []Store {
	var left []Store
	for store := range p.reported() {
		if _, passed := p.passes[store]; !passed {
			left = append(left, store)
		}
	}
	slices.SortFunc(left, byName)
	return left
}

func byName(a, b Store) int {
	return cmp.Or(cmp.Compare(a.Account, b.Account), cmp.Compare(a.Name, b.Name))
}

func (p *progress) reported() map[Store]reading {
	reported := map[Store]reading{}
	// Backward, so that a store stays with the first server that reports it.
	for _, one := range slices.Backward(p.last.read) {
		for store := range one.copies {
			reported[store] = one
		}
	}
	return reported
}

func (p *progress) absent() map[Store][]Behind {
	absent := map[Store][]Behind{}
	for store, than := range p.reported() {
		for _, one := range p.last.read {
			if _, ok := one.copies[store]; !ok {
				absent[store] = append(absent[store], Behind{
					Server: one.server, Than: than.server, Absent: true, At: p.last.ended, ThanReading: than.copies[store].Copy,
				})
			}
		}
	}
	return absent
}

func (p *progress) result() Result {
	result := Result{
		Passes: slices.SortedFunc(maps.Values(p.passes), func(a, b Pass) int { return byName(a.Store, b.Store) }),
		Unread: p.last.unread,
	}
	absent := p.absent()
	for _, store := range p.left() {
		behind, ok := absent[store]
		if !ok {
			behind = p.behind[store]
		}
		result.Left = append(result.Left, Left{Store: store, Behind: behind})
	}
	result.Level = len(result.Unread) == 0 && len(result.Left) == 0
	return result
}

func (c Comparison) answers(ctx context.Context, questions map[Store]question) map[Store]answer {
	answers := make(map[Store]answer, len(questions))
	for store, q := range questions {
		ended, err := c.ended(ctx, store, q)
		if err != nil {
			answers[store] = answer{refusal: err.Error()}
			continue
		}
		answers[store] = answer{ended: ended}
	}
	return answers
}

// ended goes down the leader's copy of store from q.below and counts the messages, each past its
// end; one that is not is an error. Numbers rise with the time of storing, so where no message has
// a life of its own, the first one past max_age answers for all below it, and the way down ends
// once it has counted what q asks for. Else each one is asked for.
func (c Comparison) ended(ctx context.Context, store Store, q question) (uint64, error) {
	if c.LastBelow == nil {
		return 0, fmt.Errorf("nobody can ask the leader for its last message below %d", q.below)
	}
	below, count := q.below, uint64(0)
	for {
		m, err := c.LastBelow(ctx, store, below)
		switch {
		case err != nil:
			return 0, fmt.Errorf("ask the leader for its last message below %d: %w", below, err)
		case m.Number >= below:
			return 0, fmt.Errorf("the leader answered message %d as its last below %d", m.Number, below)
		case m.Number == 0 && count == 0:
			return 0, fmt.Errorf("the leader holds none of the messages below %d", q.below)
		case m.Number == 0:
			return count, nil
		}
		below = m.Number
		if _, leftover := c.Leftovers.holders[Leftover{Store: store, Number: m.Number}]; leftover {
			continue
		}
		if !m.ended(c.Clock.Now(), q.maxAge) {
			return 0, fmt.Errorf("message %d is not past its end", m.Number)
		}
		count++
		if !q.ownLives && count >= q.count {
			return count, nil
		}
	}
}

func (m Message) ended(now time.Time, maxAge time.Duration) bool {
	age := now.Sub(m.Stored)
	return m.Life >= 0 && maxAge > 0 && age >= maxAge || m.Life > 0 && age >= m.Life
}

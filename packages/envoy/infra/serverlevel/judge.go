package serverlevel

import (
	"fmt"
	"time"
)

// verdict is what one Window of readings shows of the stores that it was asked about. A store in
// neither level nor behind was not on every server at every reading.
type verdict struct {
	level  []Store
	behind map[Store][]Behind
	// questions are what the leaders have to answer before the judgement of these stores is final.
	questions map[Store]question
}

// question is about the messages that a server which started again alone no longer holds at the
// front of its copy: are all those below `below` past their end, and does the leader hold at least
// `count` of them?
type question struct {
	below, count uint64
	maxAge       time.Duration
	ownLives     bool
}

// answer is what the leader's copy says to a question. With no refusal, every message below the
// question's number is past its end, and the leader holds at least ended of them.
type answer struct {
	ended   uint64
	refusal string
}

// judge compares the servers in each of stores over window, whose every round read every server.
// answers are the leaders' answers so far.
func judge(window []round, stores []Store, leftovers Leftovers, answers map[Store]answer) verdict {
	v := verdict{behind: map[Store][]Behind{}, questions: map[Store]question{}}
	for _, store := range stores {
		copies, ok := extents(window, store, leftovers)
		if !ok {
			continue
		}
		found := compare(copies)
		age := ""
		if q, server, ok := ask(window[len(window)-1], store, copies, found); ok {
			if a, answered := answers[store]; !answered {
				v.questions[store] = q
			} else {
				found, age = explain(copies, found, server, q, a)
			}
		}
		if len(found) == 0 {
			v.level = append(v.level, store)
			continue
		}
		last := window[len(window)-1]
		for _, p := range found {
			server, than := last.read[p.server], last.read[p.than]
			v.behind[store] = append(v.behind[store], Behind{
				Server: server.server, Than: than.server, Fewer: p.fewer, Later: p.later, Age: age,
				At: last.ended, Reading: server.copies[store].Copy, ThanReading: than.copies[store].Copy,
			})
		}
	}
	return v
}

// extent is how far one server's copy of a store moved over a window, without its leftovers.
type extent struct {
	first, messages between
	lowestLast      uint64
	now             Copy
}

type between struct{ low, high uint64 }

func (b between) and(n uint64) between { return between{min(b.low, n), max(b.high, n)} }

// extents are the extents of store on each server of window, or false where a server did not report
// it at every reading.
func extents(window []round, store Store, leftovers Leftovers) ([]extent, bool) {
	copies := make([]extent, len(window[0].read))
	for i, r := range window {
		for server, one := range r.read {
			held, ok := one.copies[store]
			if !ok {
				return nil, false
			}
			c := leftovers.without(store, one.server, held.Copy)
			e := &copies[server]
			if i == 0 {
				*e = extent{first: between{c.First, c.First}, messages: between{c.Messages, c.Messages}, lowestLast: c.Last}
			}
			e.first, e.messages = e.first.and(c.First), e.messages.and(c.Messages)
			e.lowestLast = min(e.lowestLast, c.Last)
			e.now = c
		}
	}
	return copies, true
}

// pair is one server behind another, each by its place in the comparison's order.
type pair struct {
	server, than int
	fewer, later bool
}

func compare(copies []extent) []pair {
	var found []pair
	for server, a := range copies {
		for than, b := range copies {
			p := pair{server: server, than: than, fewer: a.messages.high < b.messages.low, later: a.first.low > b.first.high}
			if p.fewer || p.later {
				found = append(found, p)
			}
		}
	}
	return found
}

// ask is what the leader has to say before a server counts as behind, and that server. There is
// something to ask only where messages of the store end, one server is behind and nothing else is
// wrong, that server started after both others, and another holds messages below its first. The two
// others are then level with each other, so the answer is the same whichever of them leads.
func ask(last round, store Store, copies []extent, found []pair) (question, int, bool) {
	if len(found) == 0 {
		return question{}, 0, false
	}
	server := found[0].server
	for other, one := range last.read {
		if other != server && !last.read[server].started.After(one.started) {
			return question{}, 0, false
		}
	}
	held := last.read[server].copies[store]
	q := question{below: copies[server].now.First, maxAge: held.maxAge, ownLives: held.ownLives}
	if q.maxAge == 0 && !q.ownLives {
		return question{}, 0, false
	}
	older := false
	for _, p := range found {
		if p.server != server {
			return question{}, 0, false
		}
		than := copies[p.than]
		older = older || than.now.First < q.below
		if copies[server].now.Messages < than.numbersFrom(q.below) {
			q.count = max(q.count, less(than.messages.low, copies[server].now.Messages))
		}
	}
	return q, server, older
}

// numbersFrom is how many numbers e's copy has from first on, so the most messages that it can hold
// there.
func (e extent) numbersFrom(first uint64) uint64 { return less(e.lowestLast+1, first) }

// explain takes out of found each pair that the answer to q explains: from its first number on, the
// server holds as many messages as the other can. That is as many as the other has numbers there,
// or as many as it has messages without those that the leader counted. Where a pair is left, it
// also says why.
func explain(copies []extent, found []pair, server int, q question, a answer) ([]pair, string) {
	if a.refusal != "" {
		return found, a.refusal
	}
	var left []pair
	for _, p := range found {
		than := copies[p.than]
		if copies[server].now.Messages < min(than.numbersFrom(q.below), less(than.messages.low, a.ended)) {
			left = append(left, p)
		}
	}
	return left, fmt.Sprintf("every message below %d is past its end, and it lacks others", q.below)
}

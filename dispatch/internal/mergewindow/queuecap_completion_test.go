package mergewindow_test

import (
	"fmt"
	"math/rand"
	randv2 "math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/internal/testkit/cputest"
)

type capReadiness uint8

const (
	capReady capReadiness = iota
	capCheckNotPassed
	capChangesRequested
	capNoApproval
	capOwnersUnread
	capReviewsUnread
	capStateUnread
	capDraftStateUnread
	capReadinessCount
)

func (r capReadiness) apply(p *mergewindow.PullRequest) {
	switch r {
	case capCheckNotPassed:
		failedChecks(p)
	case capChangesRequested:
		changesRequested(p)
	case capNoApproval:
		reviewRequired(p)
	case capOwnersUnread:
		unreadChecks(p)
	case capReviewsUnread:
		unreadReview(p)
	case capStateUnread:
		p.Unread = []string{mergewindow.UnreadState}
	case capDraftStateUnread:
		p.Draft, p.Unread = true, []string{mergewindow.UnreadState}
	}
}

func (r capReadiness) completions() []capReadiness {
	switch r {
	case capOwnersUnread:
		return []capReadiness{capCheckNotPassed, capReady}
	case capReviewsUnread, capStateUnread:
		return []capReadiness{capChangesRequested, capReady}
	}
	return nil
}

type capSample struct {
	stack, other    []capReadiness
	stackRank, rank []int
	lower, upper    capReadiness
	lowerRank       int
	upperRank       int
	limit, occupied int
	edges           []edge
}

func (c capSample) readiness() map[int]capReadiness {
	out := map[int]capReadiness{21: c.lower, 22: c.upper}
	for k, r := range c.stack {
		out[k+1] = r
	}
	for k, r := range c.other {
		out[11+k] = r
	}
	return out
}

func (c capSample) snapshot(override map[int]capReadiness) mergewindow.Snapshot {
	with := func(n int, r capReadiness) func(*mergewindow.PullRequest) {
		if value, ok := override[n]; ok {
			r = value
		}
		return r.apply
	}
	prs := make([]mergewindow.PullRequest, 0, len(c.stack)+len(c.other)+2)
	base := "main"
	for k, r := range c.stack {
		n := k + 1
		p := pull(n, issueAt("ACME", c.stackRank[k]), with(n, r))
		if len(c.stack) > 1 {
			layerOf(5, base)(&p)
		}
		prs = append(prs, p)
		base = p.HeadRef
	}
	for k, r := range c.other {
		n := 11 + k
		prs = append(prs, pull(n, issueAt("ACME", c.rank[k]), with(n, r)))
	}
	prs = append(prs,
		pull(21, issueAt("ACME", c.lowerRank), layerOf(9, "main"), with(21, c.lower)),
		pull(22, issueAt("ACME", c.upperRank), layerOf(9, "b21"), with(22, c.upper)),
	)
	var entries []mergewindow.QueueEntry
	if c.occupied != 0 {
		entries = inQueue(90)
	}
	return capped(c.limit, entries, prs...)
}

type capOutcome uint8

const (
	capPass capOutcome = 1 << iota
	capWait
	capNeither
	capUnread
)

func capEffect(v mergewindow.VerdictKind) capOutcome {
	switch v {
	case mergewindow.Free, mergewindow.ConflictsWithBase, mergewindow.Queued:
		return capPass
	case mergewindow.WaitsForCap, mergewindow.WaitsForLayer:
		return capWait
	case mergewindow.NotJudged:
		return capUnread
	default:
		return capNeither
	}
}

func capOutcomes(e mergewindow.Evaluation, out map[int]capOutcome) map[int]capOutcome {
	clear(out)
	for _, h := range e.Heads {
		for _, p := range h.PullRequests {
			out[p.Number] = capEffect(p.Kind)
		}
	}
	return out
}

func capEvaluate(s mergewindow.Snapshot, edges []edge, answers mergewindow.Answers) mergewindow.Evaluation {
	clear(answers)
	conflictFiles := []string{"s.txt"}
	w := mergewindow.NewPassWindow(s)
	for _, q := range w.Needed() {
		verdict, files := conflicts.VerdictClean, []string{}
		if slices.Contains(edges, edge{q.Head, q.Protected}) {
			verdict, files = conflicts.VerdictConflict, conflictFiles
		}
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] =
			conflicts.Answer{Question: q, Verdict: verdict, Files: files, Method: conflicts.MethodVersion}
	}
	e := w.Evaluate(answers)
	return e
}

type capOracle struct {
	verdicts, depends, passes, waits, wrongPass, wrongWait, needlessUnread int
}

func (o *capOracle) check(t *testing.T, trial, n int, got, completions capOutcome, requireJudged bool) {
	t.Helper()
	o.verdicts++
	if completions&(completions-1) != 0 {
		o.depends++
	}
	if completions&capPass != 0 {
		o.passes++
	}
	if completions&capWait != 0 {
		o.waits++
	}
	if got == capPass && completions != capPass {
		o.wrongPass++
		if o.wrongPass <= 3 {
			t.Errorf("trial %d: #%d passed, but the completions have outcomes %03b", trial, n, completions)
		}
	}
	if got == capWait && completions&capPass != 0 {
		o.wrongWait++
		if o.wrongWait <= 3 {
			t.Errorf("trial %d: #%d waits, but a completion passed (outcomes %03b)", trial, n, completions)
		}
	}
	if requireJudged && got == capUnread && (completions == capPass || completions == capWait) {
		o.needlessUnread++
		if o.needlessUnread <= 3 {
			t.Errorf("trial %d: #%d is Not judged, but the completions agree (outcome %03b)", trial, n, completions)
		}
	}
}

func (o capOracle) report(t *testing.T, dependent bool) {
	t.Helper()
	if o.verdicts == 0 || o.passes == 0 || o.waits == 0 || dependent && o.depends == 0 {
		t.Fatalf("UNKNOWN: the check did not exercise both outcomes and the required dependence: %+v", o)
	}
	t.Logf("%d verdicts, %d depend on an unread fact, %d wrong passes, %d wrong waits, %d needless Not judged", o.verdicts, o.depends, o.wrongPass, o.wrongWait, o.needlessUnread)
}

type capTrial struct {
	iter          int
	sample        capSample
	read          mergewindow.Snapshot
	numbers       []int
	unread        []int
	got, possible [23]capOutcome
}

func (d *capTrial) judge(answers mergewindow.Answers, out map[int]capOutcome) {
	for n, kind := range capOutcomes(capEvaluate(d.read, d.sample.edges, answers), out) {
		d.got[n] = kind
	}
	kinds := d.sample.readiness()
	override := make(map[int]capReadiness, len(d.unread))
	for mask := range 1 << len(d.unread) {
		for bit, n := range d.unread {
			override[n] = kinds[n].completions()[mask>>bit&1]
		}
		capOutcomes(capEvaluate(d.sample.snapshot(override), d.sample.edges, answers), out)
		for _, n := range d.numbers {
			if kind, ok := out[n]; ok {
				d.possible[n] |= kind
			} else {
				d.possible[n] |= capNeither
			}
		}
	}
}

type capChoices struct {
	picks, widths []int
	read          int
}

func (c *capChoices) intN(n int) int {
	if c.read == len(c.picks) {
		c.picks, c.widths = append(c.picks, 0), append(c.widths, n)
	}
	pick := c.picks[c.read]
	c.read++
	return pick
}

func (c *capChoices) next() bool {
	for k := c.read - 1; k >= 0; k-- {
		c.picks[k]++
		if c.picks[k] < c.widths[k] {
			c.picks, c.widths, c.read = c.picks[:k+1], c.widths[:k+1], 0
			return true
		}
	}
	return false
}

func TestQueueCapCompletionInvariant(t *testing.T) {
	t.Parallel()
	t.Run("stacks and holders", func(t *testing.T) {
		r := rand.New(rand.NewSource(2331))
		const draws = 20000
		var trials []capTrial
		for iter := range draws {
			var c capSample
			for k := 0; k < 1+r.Intn(3); k++ {
				c.stack = append(c.stack, capReadiness(r.Intn(int(capReadinessCount))))
				c.stackRank = append(c.stackRank, 1+r.Intn(60))
			}
			for k := 0; k < 1+r.Intn(3); k++ {
				c.other = append(c.other, capReadiness(r.Intn(int(capReadinessCount))))
				c.rank = append(c.rank, 1+r.Intn(60))
			}
			c.lower, c.lowerRank = capReadiness(r.Intn(2)), 1+r.Intn(60)
			c.upper, c.upperRank = capReadiness(r.Intn(int(capReadinessCount))), 1+r.Intn(60)
			c.limit, c.occupied = 1+r.Intn(3), r.Intn(2)
			numbers := []int{21, 22}
			for k := range c.stack {
				numbers = append(numbers, k+1)
			}
			for k := range c.other {
				numbers = append(numbers, 11+k)
			}
			for _, a := range numbers {
				for _, b := range numbers {
					if a < b && r.Intn(5) == 0 {
						c.edges = append(c.edges, conflictEdges(headOf(a), headOf(b))...)
					}
				}
			}
			s := c.snapshot(nil)
			unread := make([]int, 0, 4)
			kinds := c.readiness()
			for n, r := range kinds {
				if r.completions() != nil {
					unread = append(unread, n)
				}
			}
			if len(unread) == 0 || len(unread) > 4 {
				continue
			}
			trials = append(trials, capTrial{iter: iter, sample: c, read: s, numbers: numbers, unread: unread})
		}
		inParallel(len(trials), func() func(int) {
			answers, out := make(mergewindow.Answers), make(map[int]capOutcome)
			return func(k int) { trials[k].judge(answers, out) }
		})
		var oracle capOracle
		var evaluatedWorlds int
		for k := range trials {
			d := &trials[k]
			evaluatedWorlds += 1 << len(d.unread)
			for n, kind := range d.got {
				if kind == 0 {
					continue
				}
				if kind == capPass && d.possible[n] != capPass && oracle.wrongPass < 3 {
					t.Logf("trial %d snapshot: %+v", d.iter, d.sample)
				}
				oracle.check(t, d.iter, n, kind, d.possible[n], false)
			}
		}
		oracle.report(t, true)
		t.Logf("evaluated %d eligible partial inputs from %d draws and evaluated %d completions", len(trials), draws, evaluatedWorlds)
	})
	for _, cases := range []struct {
		scenario string
		inputs   int
	}{
		{"equal ranks", 2}, {"recorded entries", 100}, {"moving heads", 200}, {"unread ranks", 150}, {"two unread ranks", 100},
		{"impossible heads", 102}, {"rank-only candidates", 100}, {"unread queue place", 100}, {"unread stack", 100},
		{"unread places of others", 936},
	} {
		scenario := cases.scenario
		t.Run(scenario, func(t *testing.T) {
			var choices capChoices
			var oracle capOracle
			out := make(map[int]capOutcome)
			iter := 0
			for ; ; iter++ {
				read, completions := capCompletionSnapshots(&choices, scenario)
				const subject = 10
				var edges []edge
				if scenario == "two unread ranks" {
					edges = []edge{{"h11", "h90"}, {"h13", "h90"}}
				}
				if scenario == "unread queue place" && read.QueueCap == 2 {
					edges = []edge{{"h10", "h11"}}
				}
				got := capOutcomes(evaluate(read, edges...), out)[subject]
				var want capOutcome
				for _, completed := range completions {
					outcome := capOutcomes(evaluate(completed, edges...), out)[subject]
					if outcome == 0 {
						t.Fatalf("UNKNOWN: %s trial %d omitted #%d from a completion", scenario, iter, subject)
					}
					want |= outcome
				}
				if got == 0 || want == 0 {
					t.Fatalf("UNKNOWN: %s trial %d did not compare #%d", scenario, iter, subject)
				}
				requireJudged := scenario == "recorded entries" || scenario == "impossible heads" || scenario == "rank-only candidates" || scenario == "unread places of others"
				oracle.check(t, iter, subject, got, want, requireJudged)
				if scenario == "unread queue place" && want&(want-1) != 0 && got != capUnread {
					t.Fatalf("trial %d: verdict %03b must be Not judged when queue readings disagree (%03b)", iter, got, want)
				}
				if !choices.next() {
					break
				}
			}
			if iter+1 != cases.inputs {
				t.Fatalf("UNKNOWN: %s enumerated %d inputs, want %d", scenario, iter+1, cases.inputs)
			}
			oracle.report(t, scenario != "recorded entries" && scenario != "impossible heads" && scenario != "rank-only candidates")
		})
	}
}

// A draft whose state at its head is unread may be ready, and a ready pull request takes a place
// under the queue cap, so the replay counts such a draft among the pull requests that may fill the
// cap's places. Window: #21, ready, and #22, a draft above it whose state is unread, are a stack on
// main; #11's state is unread; #12 is a draft whose state is unread; and #1, which a failed
// required check keeps from ready, conflicts with #21. With three places, where #11 and #22 both read
// ready, #11 and the stack take every place first, and #1 waits for the cap, so #1 is Not judged on
// both facts. Control: with five places, a place stays for #1 in every outcome, and #1 is Free.
func TestTheQueueCapCountsADraftWhoseStateIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		limit int
		want  mergewindow.VerdictKind
	}{
		{"three places", 3, mergewindow.NotJudged},
		{"control: five places", 5, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := capSample{stack: []capReadiness{capCheckNotPassed}, other: []capReadiness{capStateUnread, capDraftStateUnread},
				stackRank: []int{14}, rank: []int{45, 8}, lower: capReady, upper: capDraftStateUnread, lowerRank: 58, upperRank: 36,
				limit: row.limit, edges: conflictEdges("h1", "h21")}
			_, v := verdictOf(t, capEvaluate(c.snapshot(nil), c.edges, make(mergewindow.Answers)).Heads, 1)
			if v.Kind != row.want {
				t.Fatalf("#1 = kind %d on %q; want kind %d", v.Kind, v.Unread, row.want)
			}
			for _, fact := range []string{"the GitHub facts of #11 at its current head and base", "the GitHub facts of #22 at its current head and base"} {
				if row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, fact) {
					t.Fatalf("#1 is Not judged on %q; want %s among them", v.Unread, fact)
				}
			}
		})
	}
}

// The queue place of a pull request at a head decides whether the queue gives that head its place
// or the head waits for one of the cap's places, so the replay of another pull request at that head
// tries it where it is unread. Window: the cap is 1 and #90 fills the queue; #1 and #12, both
// ready, share head h1, and #1's queue place is unread. Where #1 is in the queue, the queue holds
// h1 and #12 is Free; where it is not, h1 waits for the cap. So #12 is Not judged on #1's queue
// place. Controls: #1 read as out of the queue, and #12 waits for the cap; #1 read in the queue,
// and #12 is Free.
func TestTheReplayTriesTheUnreadQueuePlaceOfAPullRequestAtTheSameHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		queue   func(*mergewindow.PullRequest)
		entries []mergewindow.QueueEntry
		want    mergewindow.VerdictKind
	}{
		{"#1's queue place unread", func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) },
			inQueue(90), mergewindow.NotJudged},
		{"control: #1 read as out of the queue", func(*mergewindow.PullRequest) {}, inQueue(90), mergewindow.WaitsForCap},
		{"control: #1 read in the queue", func(p *mergewindow.PullRequest) { p.Queued, p.QueueHead = true, p.Head },
			inQueue(90, 1), mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			mate := pull(1, issueAt("ACME", 40), row.queue)
			subject := pull(12, issueAt("ACME", 2), atHead(mate.Head))
			e := capEvaluate(capped(1, row.entries, mate, subject), nil, make(mergewindow.Answers))
			_, v := verdictOf(t, e.Heads, subject.Number)
			if v.Kind != row.want || row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, "the queue of #1") {
				t.Fatalf("#12 = kind %d on %q; want kind %d, on the queue of #1 where Not judged", v.Kind, v.Unread, row.want)
			}
		})
	}
}

// A pull request in the queue takes a place under the cap first, so where the places may run out,
// the replay tries each unread queue place in the window. Window: the cap is 2 and the queue is
// empty; #1 at rank 47 is ready, and #3 at rank 57 and #11 at rank 54 are drafts whose states and
// queue places are unread. Where both are in the queue, they take both places and #1 waits for the
// cap; where neither is, #1 takes a place. So #1 is Not judged on both queue places. Controls: #3
// and #11 read as drafts out of the queue, and #1 is Free; both read ready in the queue, and #1
// waits for the cap.
func TestTheReplayTriesTheUnreadQueuePlacesThatMayFillTheCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		fill    func(*mergewindow.PullRequest)
		entries []mergewindow.QueueEntry
		want    mergewindow.VerdictKind
	}{
		{"their states and queue places unread", func(p *mergewindow.PullRequest) {
			p.Draft, p.Unread = true, append(p.Unread, mergewindow.UnreadState, mergewindow.UnreadQueue)
		}, nil, mergewindow.NotJudged},
		{"control: read as drafts out of the queue", func(p *mergewindow.PullRequest) { p.Draft = true }, nil, mergewindow.Free},
		{"control: read ready in the queue", func(p *mergewindow.PullRequest) { p.Queued, p.QueueHead = true, p.Head },
			inQueue(3, 11), mergewindow.WaitsForCap},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := capped(2, row.entries, pull(1, issueAt("ACME", 47)), pull(3, issueAt("ACME", 57), row.fill), pull(11, issueAt("ACME", 54), row.fill))
			_, v := verdictOf(t, capEvaluate(s, nil, make(mergewindow.Answers)).Heads, 1)
			if v.Kind != row.want {
				t.Fatalf("#1 = kind %d on %q; want kind %d", v.Kind, v.Unread, row.want)
			}
			for _, fact := range []string{"the queue of #3", "the queue of #11"} {
				if row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, fact) {
					t.Fatalf("#1 is Not judged on %q; want %s among them", v.Unread, fact)
				}
			}
		})
	}
}

// A pull request at a head that the queue holds takes a place under the cap first, so a draft whose
// state is unread, at the head of a pull request on its way into the queue, may take a place before
// any other. Window: the cap is 3 and #90 is in the queue; #1 at rank 19 is ready; #2 at rank 48
// has an unread queue place, so it is on its way in and takes a place first, and #12 at rank 47, a
// draft whose state is unread, shares #2's head. Where #12 is ready, #2 and #12 take both free
// places and #1 waits for the cap; where #12 is a draft, #1 takes the last place. So #1 is Not
// judged on #12's state. Controls: #12 read ready, and #1 waits for the cap; #12 read as a draft,
// and #1 is Free; #2 read out of the queue, and #1, above #2 and #12, is Free.
func TestADraftAtTheHeadOfAPullRequestOnItsWayIntoTheQueueMayTakeAPlaceFirst(t *testing.T) {
	t.Parallel()
	onItsWay := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }
	for _, row := range []struct {
		name          string
		mate, subject func(*mergewindow.PullRequest)
		want          mergewindow.VerdictKind
	}{
		{"#12's state unread", onItsWay,
			func(p *mergewindow.PullRequest) { p.Draft, p.Unread = true, append(p.Unread, mergewindow.UnreadState) }, mergewindow.NotJudged},
		{"control: #12 read ready", onItsWay, func(*mergewindow.PullRequest) {}, mergewindow.WaitsForCap},
		{"control: #12 read as a draft", onItsWay, func(p *mergewindow.PullRequest) { p.Draft = true }, mergewindow.Free},
		{"control: #2 read out of the queue", func(*mergewindow.PullRequest) {},
			func(p *mergewindow.PullRequest) { p.Draft, p.Unread = true, append(p.Unread, mergewindow.UnreadState) }, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			mate := pull(2, issueAt("ACME", 48), row.mate)
			s := capped(3, inQueue(90), pull(1, issueAt("ACME", 19)), mate, pull(12, issueAt("ACME", 47), atHead(mate.Head), row.subject))
			_, v := verdictOf(t, capEvaluate(s, nil, make(mergewindow.Answers)).Heads, 1)
			const state = "the GitHub facts of #12 at its current head and base"
			if v.Kind != row.want || row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, state) {
				t.Fatalf("#1 = kind %d on %q; want kind %d, on %s where Not judged", v.Kind, v.Unread, row.want, state)
			}
		})
	}
}

type queuePlaceRow struct {
	name    string
	queue   func(*mergewindow.PullRequest)
	entries []mergewindow.QueueEntry
	want    mergewindow.VerdictKind
}

func queuePlaceRows(out, in []mergewindow.QueueEntry, whenOut, whenIn mergewindow.VerdictKind) []queuePlaceRow {
	return []queuePlaceRow{
		{"#2's queue place unread", func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }, out, mergewindow.NotJudged},
		{"control: #2 read as out of the queue", func(*mergewindow.PullRequest) {}, out, whenOut},
		{"control: #2 read in the queue", func(p *mergewindow.PullRequest) { p.Queued, p.QueueHead = true, p.Head }, in, whenIn},
	}
}

func requireQueuePlace(t *testing.T, rows []queuePlaceRow, edges []edge, build func(queue func(*mergewindow.PullRequest), entries []mergewindow.QueueEntry) mergewindow.Snapshot) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, v := verdictOf(t, capEvaluate(build(row.queue, row.entries), edges, make(mergewindow.Answers)).Heads, 1)
			if v.Kind != row.want || row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, "the queue of #2") {
				t.Fatalf("#1 = kind %d on %q; want kind %d, on the queue of #2 where Not judged", v.Kind, v.Unread, row.want)
			}
		})
	}
}

// A head in the queue takes a place under the cap for each pull request at it, so the unread queue
// place of a pull request that the window judges at another head may decide how many places that
// head takes. Window: cap 3; #90 at rank 15 is in the queue; #2 at rank 20 and #3 at rank 30, both
// ready, share head h2, which conflicts with #90; #1 at rank 40 is ready and conflicts with nothing.
// Where #2 is in the queue, h2 takes a place for #2 and one for #3 beside #90's, and #1 waits for
// the cap; where #2 is on its way in, it takes a place first, but #90 holds #3 by rank, which takes
// none, and #1 takes the last place. So #1 is Not judged on #2's queue place.
func TestTheReplayTriesTheUnreadQueuePlaceOfAPullRequestAtAnotherHead(t *testing.T) {
	t.Parallel()
	requireQueuePlace(t, queuePlaceRows(inQueue(90), inQueue(90, 2), mergewindow.Free, mergewindow.WaitsForCap), conflictEdges("h2", "h90"),
		func(queue func(*mergewindow.PullRequest), entries []mergewindow.QueueEntry) mergewindow.Snapshot {
			return capped(3, entries, pull(90, issueAt("ACME", 15), queued), pull(1, issueAt("ACME", 40)),
				pull(2, issueAt("ACME", 20), queue), pull(3, issueAt("ACME", 30), atHead(headOf(2))))
		})
}

// The replay of another head tries a judged pull request on its way into the queue on its way in
// against in the queue, and a conflict question about that pull request tries its queue place
// outside the queue against in it. Where both apply, the replay tries the queue place once, outside
// against in, which covers both: two facts on one queue place would double the outcomes. Window:
// cap 1; #10 at rank 25 and #11 at rank 20, on its way into the queue, both ready at heads of their
// own; the places may run out.
func TestTheReplayTriesTheQueuePlaceOfAPullRequestOnItsWayInOnce(t *testing.T) {
	t.Parallel()
	onItsWay := func(p *mergewindow.PullRequest) { p.Unread = append(p.Unread, mergewindow.UnreadQueue) }
	for _, row := range []struct {
		name  string
		edges []edge
	}{
		{"no conflict", nil},
		{"#11's change conflicts with #10's", conflictEdges("h10", "h11")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := capped(1, nil, pull(10, issueAt("ACME", 25)), pull(11, issueAt("ACME", 20), onItsWay))
			if got, want := mergewindow.ReplayedFacts(s, answer(s, row.edges...), 10), []string{"the queue of #11"}; !slices.Equal(got, want) {
				t.Fatalf("the replay for #10 tries %q, want %q", got, want)
			}
		})
	}
}

// A pull request on its way into the queue gives a first place to each pull request at its head,
// also where the window does not judge it, so the count that decides whether the places may run out
// counts such a pull request at its head that is not viable. Window: cap 2 and an empty queue; #1
// at rank 19 is ready; #2 at rank 48 has no approval; #12 at rank 47, approved, shares #2's head
// and stands in stack 5 on #11, which has no approval. Where #2 is in the queue, it takes a place
// and h2 takes one for #12, and #1 waits for the cap; where it is not, #12 waits for #11 and #1
// takes a place. So #1 is Not judged on #2's queue place.
func TestAPullRequestOnItsWayIntoTheQueueGivesAFirstPlaceAtItsHead(t *testing.T) {
	t.Parallel()
	requireQueuePlace(t, queuePlaceRows(nil, inQueue(2), mergewindow.Free, mergewindow.WaitsForCap), nil,
		func(queue func(*mergewindow.PullRequest), entries []mergewindow.QueueEntry) mergewindow.Snapshot {
			return capped(2, entries, pull(1, issueAt("ACME", 19)), pull(2, issueAt("ACME", 48), reviewRequired, queue),
				pull(11, issueAt("ACME", 60), reviewRequired, layerOf(5, "main")), pull(12, issueAt("ACME", 47), atHead(headOf(2)), layerOf(5, "b11")))
		})
}

// The count that decides whether the places may run out counts each unread queue place that no
// other count holds, here that of a pull request whose trunk is unread. Window: cap 1 and an empty
// queue; #1 at rank 40 is ready; #9, with no approval, is based on main, and #2, with no approval,
// is based on #9's branch and its stack is unread. Where #2 is in the queue, it takes the place and
// #1 waits for the cap; where it is not, #1 takes the place. So #1 is Not judged on #2's queue
// place.
func TestTheQueueCapCountsTheUnreadQueuePlaceOfAPullRequestWhoseTrunkIsUnread(t *testing.T) {
	t.Parallel()
	requireQueuePlace(t, queuePlaceRows(nil, inQueue(2), mergewindow.Free, mergewindow.WaitsForCap), nil,
		func(queue func(*mergewindow.PullRequest), entries []mergewindow.QueueEntry) mergewindow.Snapshot {
			return capped(1, entries, pull(1, issueAt("ACME", 40)), pull(9, issueAt("ACME", 60), reviewRequired),
				pull(2, issueAt("ACME", 20), reviewRequired, func(p *mergewindow.PullRequest) {
					p.BaseRef, p.Stack, p.Unread = "b9", nil, append(p.Unread, mergewindow.UnreadStack)
					p.GitHubReadiness.BaseRef, p.GitHubReadiness.Base = "b9", ""
				}, queue))
		})
}

// An uncapped replay judges only the pull requests at the head it replays, so it charges the pass's
// replay budget (replayBudget) for those alone. Window: no queue cap, 100 pull requests at ranks 10
// to 109, every conflict answer clean, and #1, whose Dispatch issue is unread. The replay for #1
// tries its rank and judges #1 alone in each of its outcomes, so the replays judge 1 to 64 pull
// requests.
func TestAnUncappedReplayChargesTheBudgetForThePullRequestsItJudges(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"})}
	for n := 10; n < 110; n++ {
		prs = append(prs, pull(n, issueAt("ACME", n)))
	}
	s := window(prs...)
	if replayed := mergewindow.ReplayedPullRequests(s, answer(s)); replayed == 0 || replayed > 64 {
		t.Fatalf("the replays judged %d pull requests, want 1 to 64: the replay for #1 judges #1 alone in each outcome", replayed)
	}
}

func capCompletionSnapshots(c *capChoices, scenario string) (mergewindow.Snapshot, []mergewindow.Snapshot) {
	owners := capOwnersUnread.apply
	low := func() bool { return c.intN(2) == 0 }
	var rank int
	drawRank := func() { rank = 15 + c.intN(50) }
	known := func(n int) mergewindow.PullRequest {
		if rank == 0 {
			panic("queue cap fixture " + scenario + " builds a known pull request before it draws its rank")
		}
		return pull(n, issueAt("ACME", rank))
	}
	switch scenario {
	case "equal ranks":
		limit := 1 + c.intN(2)
		subject := pull(10, noIssue)
		return capped(limit, nil, subject, pull(9, noIssue, owners)),
			[]mergewindow.Snapshot{
				capped(limit, nil, subject, pull(9, noIssue)),
				capped(limit, nil, subject, pull(9, noIssue, failedChecks)),
			}
	case "recorded entries":
		limit := 1 + c.intN(2)
		drawRank()
		read := capped(limit, inQueue(5), pull(5, issueAt("ACME", 5), func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadQueue}
			unreadChecks(p)
		}), known(10))
		return read, []mergewindow.Snapshot{
			capped(limit, inQueue(5), pull(5, issueAt("ACME", 5), queued), known(10)),
			capped(limit, inQueue(5), pull(5, issueAt("ACME", 5), changesRequested), known(10)),
		}
	case "moving heads":
		limit := 2 + c.intN(2)
		drawRank()
		moving := func() mergewindow.PullRequest {
			return pull(7, issueAt("ACME", 5), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} })
		}
		if low() {
			return capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), capStateUnread.apply), known(10)),
				[]mergewindow.Snapshot{
					capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7))), known(10)),
					capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), func(p *mergewindow.PullRequest) { p.Draft = true }), known(10)),
				}
		}
		return capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), owners), known(10)),
			[]mergewindow.Snapshot{
				capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7))), known(10)),
				capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), failedChecks), known(10)),
			}
	case "unread ranks":
		limit := 1 + c.intN(3)
		drawRank()
		snapshot := func(upperRank mergewindow.DeliveryRank, edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			return capped(limit, nil, pull(1, issueAt("ACME", rank+10), layerOf(5, "main")),
				pull(2, upperRank, layerOf(5, "b1")), known(10), pull(11, issueAt("ACME", rank+5), edit))
		}
		read := snapshot(mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2"}, owners)
		var completions []mergewindow.Snapshot
		for _, place := range []int{1, rank, 100} {
			for _, readiness := range []capReadiness{capReady, capChangesRequested} {
				completions = append(completions, snapshot(issueAt("ACME", place), readiness.apply))
			}
		}
		return read, completions
	case "two unread ranks":
		entries := inQueue(90)
		limit := 3 + c.intN(2)
		drawRank()
		snapshot := func(a, b mergewindow.DeliveryRank, edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			return capped(limit, entries,
				pull(90, issueAt("ACME", 1), queued),
				pull(10, issueAt("ACME", rank), layerOf(5, "main")),
				pull(11, a, layerOf(5, "b10")),
				pull(12, issueAt("ACME", rank), layerOf(6, "main")),
				pull(13, b, layerOf(6, "b12")),
				pull(14, issueAt("ACME", rank-1), edit),
			)
		}
		read := snapshot(mergewindow.DeliveryRank{Unread: "the Dispatch issue of #11"},
			mergewindow.DeliveryRank{Unread: "the Dispatch issue of #13"}, owners)
		var completions []mergewindow.Snapshot
		for _, a := range []int{rank - 2, rank + 1} {
			for _, b := range []int{rank - 2, rank + 1} {
				for _, state := range []capReadiness{capReady, capChangesRequested} {
					completions = append(completions, snapshot(issueAt("ACME", a), issueAt("ACME", b), state.apply))
				}
			}
		}
		return read, completions
	case "impossible heads":
		limit := 1 + c.intN(2)
		if low() {
			unread := mergewindow.DeliveryRank{Unread: "the Dispatch issue of #12"}
			return capBlockedRankSnapshot(limit, 10, unread, owners), []mergewindow.Snapshot{
				capBlockedRankSnapshot(limit, 10, issueAt("ACME", 1), capReady.apply),
				capBlockedRankSnapshot(limit, 10, issueAt("ACME", 100), changesRequested),
			}
		}
		drawRank()
		snapshot := func(edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			prs := []mergewindow.PullRequest{
				pull(1, issueAt("ACME", 5), layerOf(9, "main"), capNoApproval.apply),
				pull(9, issueAt("ACME", rank-1)),
				known(10),
			}
			for n := 11; n <= 15; n++ {
				prs = append(prs, pull(n, issueAt("ACME", n), layerOf(9, "b1"), edit))
			}
			return capped(limit, nil, prs...)
		}
		return snapshot(owners), []mergewindow.Snapshot{snapshot(capReady.apply), snapshot(changesRequested)}
	case "rank-only candidates":
		limit := 1
		drawRank()
		if low() {
			limit = 3
		}
		snapshot := func(lender mergewindow.DeliveryRank) mergewindow.Snapshot {
			return capped(limit, nil,
				pull(30, issueAt("ACME", rank-1), layerOf(7, "main")),
				pull(31, lender, layerOf(7, "b30")),
				known(10),
			)
		}
		return snapshot(mergewindow.DeliveryRank{Unread: "the Dispatch issue of #31"}), []mergewindow.Snapshot{
			snapshot(issueAt("ACME", 1)), snapshot(issueAt("ACME", 100)),
		}
	case "unread queue place":
		limit := 2
		var entries []mergewindow.QueueEntry
		drawRank()
		if low() {
			limit, entries = 1, inQueue(90)
		}
		snapshot := func(edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			s := capped(limit, entries, pull(10, issueAt("ACME", rank), failedChecks, edit),
				pull(11, issueAt("ACME", rank-1)))
			s.Admission = mergewindow.RequireHeadCIOK
			return s
		}
		return snapshot(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }), []mergewindow.Snapshot{
			snapshot(func(*mergewindow.PullRequest) {}), snapshot(queued),
		}
	case "unread stack":
		limit := 2
		drawRank()
		if low() {
			limit = 3
		}
		snapshot := func(edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			return capped(limit, nil, known(10),
				pull(12, issueAt("ACME", rank+10), layerOf(9, "main")),
				pull(11, issueAt("ACME", rank-1), layerOf(9, "b12"), edit))
		}
		return snapshot(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }), []mergewindow.Snapshot{
			snapshot(capReady.apply), snapshot(func(p *mergewindow.PullRequest) { p.Stack = nil }),
		}
	case "unread places of others":
		limit := 1 + c.intN(3)
		rank = 50
		others := []int{rank - 30, rank, rank + 30}
		var entries []mergewindow.QueueEntry
		if low() {
			entries = inQueue(90)
		}
		places := make([]int, 1+c.intN(3))
		for k := range places {
			places[k] = others[c.intN(3)]
		}
		contender := append([]int{0}, others...)[c.intN(4)]
		snapshot := func(read bool, queuedMask int) mergewindow.Snapshot {
			queue := slices.Clone(entries)
			prs := []mergewindow.PullRequest{known(10)}
			for k, place := range places {
				p := pull(11+k, issueAt("ACME", place), capNoApproval.apply)
				switch {
				case read:
					p.Unread = []string{mergewindow.UnreadQueue}
				case queuedMask&(1<<k) != 0:
					queued(&p)
					queue = append(queue, mergewindow.QueueEntry{Number: p.Number, Head: p.Head, Position: len(queue) + 1})
				}
				prs = append(prs, p)
			}
			if contender != 0 {
				prs = append(prs, pull(20, issueAt("ACME", contender)))
			}
			return capped(limit, queue, prs...)
		}
		var completions []mergewindow.Snapshot
		readings := 1 << len(places)
		for mask := range readings {
			completions = append(completions, snapshot(false, mask))
		}
		return snapshot(true, 0), completions
	}
	panic("unknown queue cap fixture")
}

func capBlockedRankSnapshot(limit, subject int, lender mergewindow.DeliveryRank, edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
	prs := []mergewindow.PullRequest{
		pull(1, issueAt("ACME", 10), layerOf(9, "main"), capNoApproval.apply),
		pull(11, issueAt("ACME", 15), layerOf(9, "b1")),
		pull(12, lender, layerOf(9, "b11")),
		pull(21, issueAt("ACME", 40)),
		pull(subject, issueAt("ACME", 50)),
	}
	for n := 31; n <= 34; n++ {
		prs = append(prs, pull(n, issueAt("ACME", 60+n), edit))
	}
	return capped(limit, nil, prs...)
}

func TestReplayCostAtTwoHundredHeads(t *testing.T) {
	const count = 200
	prs := make([]mergewindow.PullRequest, 0, count)
	var edges []edge
	for n := 1; n <= count; n++ {
		var edit []func(*mergewindow.PullRequest)
		if n%2 == 0 {
			edit = append(edit, capReviewsUnread.apply)
		}
		prs = append(prs, pull(n, issueAt("ACME", n), edit...))
		if n > 1 {
			edges = append(edges, conflictEdges(headOf(n-1), headOf(n))...)
		}
	}
	s := window(prs...)
	a := answer(s, edges...)
	// The limit is CPU time on the thread that runs Evaluate, which runs on one goroutine. Other
	// work on the runner's CPUs makes the wall clock slower, but it does not add to this time.
	const limit = 500 * time.Millisecond
	best := time.Duration(1<<63 - 1)
	for range 3 {
		heads := 0
		took := cputest.OnThread(func() { heads = len(mergewindow.Evaluate(s, a).Heads) })
		best = min(best, took)
		if heads != count {
			t.Fatalf("judged %d heads, want %d", heads, count)
		}
		if best < limit {
			break
		}
		if best > 2*limit {
			break
		}
	}
	t.Logf("%d heads: Evaluate used %s of CPU time on its thread (limit %s)", count, best, limit)
	if best >= limit {
		t.Errorf("evaluating %d heads uses %s or more of CPU time", count, limit)
	}
}

// The replay of 64 outcomes stays within its time at 200 heads under a cap with the merge bot on
// and two layers whose stacks are unread: #2 at rank 30 above #1 and #4 at rank 40 above #3 have
// their stacks unread and no answer of the bot, which takes each other pull request; each other
// pull request conflicts with the one before it, and every second one has its reviews unread, so
// each replay tries the stacks of #2 and #4, the bot's answers for both and the reviews of its
// neighbours. Rows: #5 at rank 10 conflicts with #2 and #4; #5 conflicts with #2 and #6 at rank 20
// with #4. The outcomes of each replay depend on the pull requests it reads only by the stacks it
// tries, so a replay of the same facts for another head reuses them: the replays judge at most
// 30000 pull requests (20000 and 21200 in the rows; 40000 and 34000 without that reuse).
//
//nolint:paralleltest // Evaluate's time against each row's limit
func TestReplayCostWithTwoUnreadStacksUnderACap(t *testing.T) {
	const count = 200
	stackUnread := func(p *mergewindow.PullRequest) {
		p.Stack, p.Unread = nil, append(p.Unread, mergewindow.UnreadStack)
	}
	for _, row := range []struct {
		name  string
		edges []edge
	}{
		{"#5 conflicts with #2 and #4", slices.Concat(conflictEdges("h5", "h2"), conflictEdges("h5", "h4"))},
		{"#5 conflicts with #2 and #6 with #4", slices.Concat(conflictEdges("h5", "h2"), conflictEdges("h6", "h4"))},
	} {
		t.Run(row.name, func(t *testing.T) {
			prs := []mergewindow.PullRequest{
				pull(1, issueAt("ACME", 50), layerOf(7, "main")), pull(2, issueAt("ACME", 30), layerOf(7, "b1"), stackUnread),
				pull(3, issueAt("ACME", 60), layerOf(8, "main")), pull(4, issueAt("ACME", 40), layerOf(8, "b3"), stackUnread),
				pull(5, issueAt("ACME", 10)), pull(6, issueAt("ACME", 20)),
			}
			edges := slices.Clone(row.edges)
			take := mergewindow.BotTake{Take: true}
			takes := map[int]mergewindow.BotTake{1: take, 3: take, 5: take, 6: take}
			for n := 7; n <= count; n++ {
				var edit []func(*mergewindow.PullRequest)
				if n%2 == 0 {
					edit = append(edit, capReviewsUnread.apply)
				}
				prs = append(prs, pull(n, issueAt("ACME", 100+n), edit...))
				takes[n] = take
				if n > 7 {
					edges = append(edges, conflictEdges(headOf(n-1), headOf(n))...)
				}
			}
			s := capped(5, nil, prs...)
			s.Bot = &mergewindow.BotFacts{Takes: takes}
			answers := make(mergewindow.Answers)
			e := capEvaluate(s, edges, answers)
			if len(e.Heads) != count {
				t.Fatalf("judged %d heads, want %d", len(e.Heads), count)
			}
			if h, v := verdictOf(t, e.Heads, 5); v.Kind != mergewindow.Free {
				t.Fatalf("#5 = kind %d on %q, title %q; want Free", v.Kind, v.Unread, h.Title)
			}
			const limit = 2 * time.Second
			best := time.Duration(1<<63 - 1)
			for range 3 {
				start := time.Now()
				mergewindow.Evaluate(s, answers)
				best = min(best, time.Since(start))
				if best < limit || best > 2*limit {
					break
				}
			}
			replayed := mergewindow.ReplayedPullRequests(s, answers)
			t.Logf("%d heads: Evaluate took %s (limit %s), replays judged %d pull requests", count, best, limit, replayed)
			if best >= limit {
				t.Errorf("evaluating %d heads exceeds %s", count, limit)
			}
			if replayed == 0 {
				t.Errorf("UNKNOWN: the replays judged no pull request, so the row measures no replay")
			}
			if replayed > 30_000 {
				t.Errorf("the replays judged %d pull requests, want at most 30000: a replay of the facts of another head reuses its outcomes", replayed)
			}
		})
	}
}

// The replay stays within its time in large windows under a queue cap of 5: count pull requests at
// spread ranks (n·7919 mod 100003), where every tenth is the upper layer of a stack on the one
// before it and the stacks of the first two such layers are unread, every third other one has no
// approval, and each fifth conflicts with the one before it. With the merge bot on, it takes each
// ready pull request but those two layers. The place under the cap of each ready pull request below
// the two layers depends on their stacks, so most heads replay the same two stacks. Rows: 200 pull
// requests with the merge bot on, where a replay of the facts of another head reuses its outcomes,
// so the replays judge at most 40000 pull requests (24800; 168800 without that reuse), and 900
// without the bot, where the stacks the replays try differ from head to head, so the pass's budget
// of replayed outcomes (replayBudget) bounds the cost: the replays judge at most 400000 pull
// requests (294300; 1341900 without the budget).
//
// Fails by the count of pull requests the replays judge where a pass replays 64 outcomes for every
// head whatever it has spent, or where a replay reuses no outcomes of another head; and by time
// where the order under the cap compares every pair of candidates in each outcome: the 900 row then
// takes minutes.
//
//nolint:paralleltest // Evaluate's time against each row's limit
func TestReplayCostWithTwoUnreadStacksInLargeWindowsUnderACap(t *testing.T) {
	for _, row := range []struct {
		name     string
		count    int
		bot      bool
		limit    time.Duration
		replayed int
	}{
		{"200 pull requests, the merge bot on", 200, true, 8 * time.Second, 40_000},
		{"900 pull requests, the merge bot off", 900, false, 12 * time.Second, 400_000},
	} {
		t.Run(row.name, func(t *testing.T) {
			var prs []mergewindow.PullRequest
			var edges []edge
			takes := map[int]mergewindow.BotTake{}
			unread := 2
			for n := 1; n <= row.count; n++ {
				var edit []func(*mergewindow.PullRequest)
				stacked := false
				switch n % 10 {
				case 0:
					edit = append(edit, layerOf(1000+n, fmt.Sprintf("b%d", n-1)))
					if unread > 0 {
						unread--
						stacked = true
						edit = append(edit, func(p *mergewindow.PullRequest) {
							p.Stack, p.Unread = nil, append(p.Unread, mergewindow.UnreadStack)
						})
					}
				case 9:
					edit = append(edit, layerOf(1000+n+1, "main"))
				}
				if n%3 == 0 && !stacked {
					edit = append(edit, reviewRequired)
				}
				prs = append(prs, pull(n, issueAt("ACME", (n*7919)%100003), edit...))
				if !stacked {
					takes[n] = mergewindow.BotTake{Take: n%3 != 0}
				}
				if n > 1 && n%5 == 0 {
					edges = append(edges, conflictEdges(headOf(n-1), headOf(n))...)
				}
			}
			s := capped(5, nil, prs...)
			if row.bot {
				s.Bot = &mergewindow.BotFacts{Takes: takes}
			}
			answers := answer(s, edges...)
			best := time.Duration(1<<63 - 1)
			var e mergewindow.Evaluation
			for range 3 {
				start := time.Now()
				e = mergewindow.Evaluate(s, answers)
				best = min(best, time.Since(start))
				if best < row.limit || best > 2*row.limit {
					break
				}
			}
			replayed := mergewindow.ReplayedPullRequests(s, answers)
			t.Logf("%d pull requests: Evaluate took %s (limit %s), judged %d heads, replays judged %d pull requests", row.count, best, row.limit, len(e.Heads), replayed)
			if best >= row.limit {
				t.Errorf("evaluating %d pull requests exceeds %s", row.count, row.limit)
			}
			if replayed == 0 {
				t.Errorf("UNKNOWN: the replays judged no pull request, so the row measures no replay")
			}
			if replayed > row.replayed {
				t.Errorf("the replays judged %d pull requests, want at most %d", replayed, row.replayed)
			}
		})
	}
}

// TestReplayCostWithManyUnreadReviewsUnderACap: under cap 5, pull requests whose reviews are unread
// give the replay of almost every head more facts than it tries, so no replay runs there. Rows: 400
// pull requests, each with its reviews unread; 400 in chains of 3, the reviews of each bottom layer
// unread; 200 in chains of 10, all at one rank, the reviews of each bottom layer unread, where the
// window also checks for each peer of each layer whether it could rank above the run, for Needed
// too.
//
//nolint:paralleltest // Evaluate's time against each row's limit
func TestReplayCostWithManyUnreadReviewsUnderACap(t *testing.T) {
	for _, row := range []struct {
		name          string
		count, depth  int
		oneRank       bool
		limit, needed time.Duration
	}{
		{"400 pull requests, each with its reviews unread", 400, 1, false, 6 * time.Second, 2 * time.Second},
		{"400 in chains of 3, the reviews of each bottom layer unread", 400, 3, false, 6 * time.Second, 2 * time.Second},
		{"200 in chains of 10 at one rank, the reviews of each bottom layer unread", 200, 10, true, 3 * time.Second, 2 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			var prs []mergewindow.PullRequest
			for n := 1; n <= row.count; n++ {
				rank := issueAt("ACME", n)
				if row.oneRank {
					rank = issueAt("ACME", 1)
				}
				var edit []func(*mergewindow.PullRequest)
				if row.depth > 1 {
					base := "main"
					if (n-1)%row.depth != 0 {
						base = fmt.Sprintf("b%d", n-1)
					}
					edit = append(edit, layerOf(1000+(n-1)/row.depth, base))
				}
				if (n-1)%row.depth == 0 {
					edit = append(edit, capReviewsUnread.apply)
				}
				prs = append(prs, pull(n, rank, edit...))
			}
			s := capped(5, nil, prs...)
			start := time.Now()
			asked := len(mergewindow.Needed(s))
			needed := time.Since(start)
			answers := answer(s)
			best := time.Duration(1<<63 - 1)
			var e mergewindow.Evaluation
			for range 3 {
				start := time.Now()
				e = mergewindow.Evaluate(s, answers)
				best = min(best, time.Since(start))
				if best < row.limit || best > 2*row.limit {
					break
				}
			}
			t.Logf("%s: Needed took %s for %d questions (limit %s), Evaluate took %s for %d heads (limit %s)", row.name, needed, asked, row.needed, best, len(e.Heads), row.limit)
			if needed >= row.needed {
				t.Errorf("Needed takes %s, limit %s", needed, row.needed)
			}
			if best >= row.limit {
				t.Errorf("Evaluate takes %s, limit %s", best, row.limit)
			}
		})
	}
}

type capPlaceTrial struct {
	snapshot           mergewindow.Snapshot
	edges              []edge
	contenders, places int
}

func drawCapPlaceTrial(r *randv2.Rand, iter int) capPlaceTrial {
	places := 2 + r.IntN(3)
	contenders := 2 + r.IntN(3)
	prs := make([]mergewindow.PullRequest, 0, contenders+places)
	for k := range contenders {
		prs = append(prs, pull(10+k, issueAt("ACME", 1+r.IntN(5))))
	}
	mode := iter % 4
	for k := range places {
		p := pull(30+k, issueAt("ACME", 1+r.IntN(5)), capNoApproval.apply)
		p.Unread = []string{mergewindow.UnreadQueue}
		if mode == 1 && k == 0 {
			atHead(prs[r.IntN(contenders)].Head)(&p)
		}
		if mode == 2 {
			layerOf(9, "main")(&p)
			if k > 0 {
				layerOf(9, prs[len(prs)-1].HeadRef)(&p)
			}
		}
		if mode == 3 && k == 0 {
			layerOf(9, "main")(&prs[0])
			layerOf(9, prs[0].HeadRef)(&p)
		}
		prs = append(prs, p)
	}
	var edges []edge
	for a := range prs {
		for b := range prs {
			if a != b && r.IntN(5) == 0 {
				edges = append(edges, edge{prs[a].Head, prs[b].Head})
			}
		}
	}
	s := capped(1+r.IntN(4), nil, prs...)
	if iter%5 == 0 {
		s.Queue = inQueue(90)
	}
	return capPlaceTrial{snapshot: s, edges: edges, contenders: contenders, places: places}
}

func checkCapPlaceTrials(t *testing.T, trials []capPlaceTrial, first int) {
	var oracle capOracle
	answers := make(mergewindow.Answers)
	got, out := make(map[int]capOutcome), make(map[int]capOutcome)
	for k, c := range trials {
		iter := first + k
		s := c.snapshot
		capOutcomes(capEvaluate(s, c.edges, answers), got)
		possible := make([]capOutcome, 10+c.contenders)
		for mask := range 1 << c.places {
			v := s
			v.PullRequests, v.Queue = slices.Clone(s.PullRequests), slices.Clone(s.Queue)
			for bit := range c.places {
				p := &v.PullRequests[c.contenders+bit]
				p.Unread = nil
				if mask&(1<<bit) != 0 {
					p.Queued = true
					v.Queue = append(v.Queue, mergewindow.QueueEntry{Number: p.Number, Head: p.Head, Position: len(v.Queue) + 1})
				}
			}
			capOutcomes(capEvaluate(v, c.edges, answers), out)
			for n := 10; n < 10+c.contenders; n++ {
				if out[n] == 0 {
					t.Fatalf("UNKNOWN: trial %d omitted #%d from a completion", iter, n)
				}
				possible[n] |= out[n]
			}
		}
		for n := 10; n < 10+c.contenders; n++ {
			if got[n] == 0 {
				t.Fatalf("UNKNOWN: trial %d did not compare #%d", iter, n)
			}
			wrong := got[n] == capPass && possible[n] != capPass || got[n] == capWait && possible[n]&capPass != 0
			if wrong && oracle.wrongPass+oracle.wrongWait < 3 {
				var prs []string
				for _, p := range s.PullRequests {
					prs = append(prs, fmt.Sprintf("#%d %s %s<-%s %s approved=%t unread=%v", p.Number, p.Head, p.BaseRef, p.HeadRef, p.Rank.IssueKey, p.GitHubReadiness != nil && p.GitHubReadiness.Review == "APPROVED", p.Unread))
				}
				t.Logf("trial %d: cap %d, queue %v, conflicts %v, pull requests %q", iter, s.QueueCap, s.Queue, c.edges, prs)
			}
			oracle.check(t, iter, n, got[n], possible[n], false)
		}
	}
	oracle.report(t, true)
}

// TestQueueCapTriesTheUnreadQueuePlacesOfOthers compares each verdict with every reading of the
// unread queue places of pull requests with no approval, which the cap gives no place: caps of
// one to four, two to four such places, two to four contenders at five ranks with ties, random
// conflicts, a place at a contender's head, places stacked on each other, and a place stacked on
// a contender. No contender may pass where a reading makes it wait, nor wait where one frees it.
func TestQueueCapTriesTheUnreadQueuePlacesOfOthers(t *testing.T) {
	t.Parallel()
	r := randv2.New(randv2.NewPCG(8675309, 10216))
	trials := make([]capPlaceTrial, 6000)
	for k := range trials {
		trials[k] = drawCapPlaceTrial(r, k)
	}
	const parts = 4
	for part := range parts {
		first, end := part*len(trials)/parts, (part+1)*len(trials)/parts
		t.Run(fmt.Sprintf("trials %d to %d", first, end-1), func(t *testing.T) {
			t.Parallel()
			checkCapPlaceTrials(t, trials[first:end], first)
		})
	}
}

func TestAStackWaitThatHasEndedFreesNoMorePullRequestsThanTheCapHasPlaces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
		limit int
		four  mergewindow.VerdictKind
	}{
		{"the wait for #2's stack has ended", true, 3, mergewindow.WaitsForCap},
		{"the wait for #2's stack still runs", false, 3, mergewindow.WaitsForCap},
		{"control: a cap of 4 leaves a place for #4", true, 4, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inQ := func(p *mergewindow.PullRequest) { p.Queued, p.QueueHead = true, p.Head }
			stackUnread := func(p *mergewindow.PullRequest) {
				layerOf(7, "b1")(p)
				p.Stack, p.Unread, p.StackUnreadEnded = nil, append(p.Unread, mergewindow.UnreadStack), row.ended
			}
			s := capped(row.limit, inQueue(1, 2),
				pull(1, issueAt("ACME", 50), layerOf(7, "main"), inQ),
				pull(2, issueAt("ACME", 30), stackUnread, inQ),
				pull(3, issueAt("ACME", 40), atHead("h2")),
				pull(4, issueAt("ACME", 10)))
			e := capEvaluate(s, nil, make(mergewindow.Answers))
			_, three := verdictOf(t, e.Heads, 3)
			_, four := verdictOf(t, e.Heads, 4)
			if three.Kind != mergewindow.Free || four.Kind != row.four {
				t.Fatalf("#3 = kind %d on %q, #4 = kind %d on %q; want #3 Free, #4 kind %d (admissions %+v)",
					three.Kind, three.Unread, four.Kind, four.Unread, row.four, e.Admissions)
			}
			free := 0
			for _, c := range e.Admissions {
				if c.Kind == mergewindow.Free {
					free++
				}
			}
			if free+len(s.Queue) > s.QueueCap {
				t.Fatalf("%d admissions are Free beside %d queue entries under a cap of %d: %+v", free, len(s.Queue), s.QueueCap, e.Admissions)
			}
		})
	}
}

func TestAPullRequestOnABranchTheWindowCannotReadTakesNoPlaceUnderTheCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		base string
		want mergewindow.VerdictKind
	}{
		{"#3 is based on release, neither the default branch nor the head of an open pull request", "release", mergewindow.Free},
		{"control: #3 is based on the default branch", "main", mergewindow.WaitsForCap},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			onto := func(p *mergewindow.PullRequest) {
				p.BaseRef, p.StackKnown, p.Stack = row.base, true, nil
				p.GitHubReadiness.Rules.Ref = row.base
			}
			s := capped(1, nil,
				pull(1, issueAt("ACME", 20)),
				pull(2, issueAt("ACME", 10)),
				pull(3, issueAt("ACME", 30), atHead("h2"), onto))
			s.Admission = mergewindow.RequireHeadCIOK
			take := mergewindow.BotTake{Take: true}
			s.Bot = &mergewindow.BotFacts{Takes: map[int]mergewindow.BotTake{1: take, 2: take, 3: take}}
			e := capEvaluate(s, nil, make(mergewindow.Answers))
			_, one := verdictOf(t, e.Heads, 1)
			if one.Kind != row.want {
				t.Fatalf("#1 = kind %d on %q; want kind %d (admissions %+v)", one.Kind, one.Unread, row.want, e.Admissions)
			}
			if row.want == mergewindow.Free && admissionOf(t, e, 1).Kind != mergewindow.Free {
				t.Fatalf("#1's admission is %+v; want Free", admissionOf(t, e, 1))
			}
		})
	}
}

func TestPullRequestsAtAHeadThatARequestForChangesRefusesLeaveItsVerdictToTheOneTheWindowJudges(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		others []int
	}{
		{"#2 and #3 at #1's head, both refused by a request for changes, with unread ranks", []int{2, 3}},
		{"control: #2 alone at #1's head", []int{2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 10))}
			for _, n := range row.others {
				prs = append(prs, pull(n, mergewindow.DeliveryRank{}, atHead("h1"), changesRequested))
			}
			s := capped(0, nil, prs...)
			_, one := verdictOf(t, capEvaluate(s, nil, make(mergewindow.Answers)).Heads, 1)
			if one.Kind != mergewindow.Free {
				t.Fatalf("#1 = kind %d on %q; want Free", one.Kind, one.Unread)
			}
		})
	}
}

func TestADraftAtTheSubjectsHeadWhoseStateIsReadLeavesItsVerdictToTheRanksThatCount(t *testing.T) {
	t.Parallel()
	owed := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name string
		two  func(*mergewindow.PullRequest)
		want mergewindow.VerdictKind
	}{
		{"#2 a draft whose state is read", func(p *mergewindow.PullRequest) { p.Draft = true }, mergewindow.Free},
		{"control: #2 a draft as last read, its state unread", func(p *mergewindow.PullRequest) {
			p.Draft, p.Unread = true, append(p.Unread, mergewindow.UnreadState)
		}, mergewindow.NotJudged},
		{"control: #2 a draft whose GitHub read is owed past the bound", func(p *mergewindow.PullRequest) { p.Draft, p.ReadOwedSince = true, &owed }, mergewindow.NotJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 10)), pull(2, mergewindow.DeliveryRank{}, atHead("h1"), row.two)}
			var edges []edge
			for n := 3; n <= 7; n++ {
				prs = append(prs, pull(n, issueAt("ACME", 10*n), checksReadAtOlderHead))
				edges = append(edges, edge{"h1", headOf(n)})
			}
			s := window(prs...)
			if _, v := verdictOf(t, mergewindow.Evaluate(s, answer(s, edges...)).Heads, 1); v.Kind != row.want {
				t.Fatalf("#1 = kind %d on %q; want kind %d", v.Kind, v.Unread, row.want)
			}
		})
	}
}

func TestALayerWhoseStackAndQueuePlaceAreUnreadIsTriedInTheQueueWhereItMayLendItsRank(t *testing.T) {
	t.Parallel()
	inQ := func(p *mergewindow.PullRequest) { p.Queued, p.QueueHead = true, p.Head }
	runs := func(p *mergewindow.PullRequest) {
		p.GitHubReadiness.HeadChecks.Contexts[0].State, p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
		p.RequiredCheckStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	}
	for _, row := range []struct {
		name    string
		entries []mergewindow.QueueEntry
		two     func(*mergewindow.PullRequest)
		want    mergewindow.VerdictKind
	}{
		{"#2's stack and queue place unread", inQueue(1), func(p *mergewindow.PullRequest) {
			p.Unread = append(p.Unread, mergewindow.UnreadStack, mergewindow.UnreadQueue)
		}, mergewindow.NotJudged},
		{"control: #2 read in stack 7 and in the queue", inQueue(1, 2), inQ, mergewindow.Held},
		{"control: #2 read in stack 7 and outside the queue", inQueue(1), func(*mergewindow.PullRequest) {}, mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := capped(6, row.entries,
				pull(1, mergewindow.DeliveryRank{Known: true}, layerOf(7, "main"), inQ),
				pull(2, issueAt("ACME", 3), layerOf(7, "b1"), runs, row.two),
				pull(3, issueAt("ACME", 4)))
			s.RunningHolderLimit = 90 * time.Minute
			_, v := verdictOf(t, capEvaluate(s, []edge{{"h3", "h1"}}, make(mergewindow.Answers)).Heads, 3)
			if v.Kind != row.want {
				t.Fatalf("#3 = kind %d on %q; want kind %d", v.Kind, v.Unread, row.want)
			}
			for _, fact := range []string{"the queue of #2", "the stack of #2"} {
				if row.want == mergewindow.NotJudged && !slices.Contains(v.Unread, fact) {
					t.Fatalf("#3 is Not judged on %q; want %s among them", v.Unread, fact)
				}
			}
		})
	}
}

func TestUnderAQueueCapAMemberInFlightWhoseDraftStateIsUnreadIsTriedForTheCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		two  func(*mergewindow.PullRequest)
		want mergewindow.VerdictKind
	}{
		{"#2 last read as a draft, its state unread", func(p *mergewindow.PullRequest) {
			p.Draft, p.Unread = true, append(p.Unread, mergewindow.UnreadState)
		}, mergewindow.NotJudged},
		{"control: #2 a draft as read", func(p *mergewindow.PullRequest) { p.Draft = true }, mergewindow.Free},
		{"control: #2 no draft", func(*mergewindow.PullRequest) {}, mergewindow.WaitsForCap},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			one := pull(1, mergewindow.DeliveryRank{Known: true}, layerOf(7, "main"))
			one.GitHubReadiness.Conflict = ""
			two := pull(2, issueAt("ACME", 5), layerOf(7, one.HeadRef), row.two)
			eleven := pull(11, issueAt("ACME", 6), atHead(headOf(2)))
			s := capped(3, inQueue(90), one, two, eleven)
			s.Bot = &mergewindow.BotFacts{
				InFlight: []mergewindow.HeadRef{{Number: 2, Head: headOf(2)}},
				Takes:    map[int]mergewindow.BotTake{11: {Take: true}},
			}
			e := capEvaluate(s, nil, make(mergewindow.Answers))
			_, v := verdictOf(t, e.Heads, 11)
			if v.Kind != row.want {
				t.Fatalf("#11 = kind %d held by %v on %q; want kind %d", v.Kind, holders(v), v.Unread, row.want)
			}
			if row.want == mergewindow.NotJudged && slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 11 && a.Kind == mergewindow.Free }) {
				t.Errorf("the cap frees a place for #11 while it is Not judged: %+v", e.Admissions)
			}
		})
	}
}

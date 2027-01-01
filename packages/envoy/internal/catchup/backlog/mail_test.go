package backlog

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestPageKeepsOriginalFirstOnResend(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	m := New[fullText](0, 1, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	var pages []Answer[fullText]
	answer := func(page Answer[fullText]) { pages = append(pages, page) }
	request := Request{SID: "one", Listed: []uint64{9, 3}, Whole: true, Old: 10, Last: 9, Mailbox: "first"}
	m.Ask(now, 1, request, answer)
	work := m.Work(now)
	m.Brought(now, work, []Read[fullText]{{Session: 1, Text: fullText{Number: 9, Before: 3}}}, 9, 8)
	if len(pages) != 1 {
		t.Fatalf("got %d pages, want the original page", len(pages))
	}
	m.Ask(now, 2, Request{SID: "two", Listed: []uint64{20}, Whole: true, Old: 21, Last: 20, Mailbox: "first"}, func(Answer[fullText]) {})
	work = m.Work(now)
	m.Brought(now, work, []Read[fullText]{{Session: 2, Text: fullText{Number: 20}}}, 20, 12)
	m.Ask(now.Add(time.Second), 1, request, answer)
	if len(pages) != 2 {
		t.Fatalf("got %d pages, want the original page and its resend", len(pages))
	}
	for _, page := range pages {
		if page.Gone != 3 || page.First != 8 || !slices.Equal(page.Texts, []fullText{{Number: 9, Before: 3}}) {
			t.Errorf("page %+v, want loss 3, copy 9 and the original first number 8", page)
		}
	}
}

func TestForeignQuestionCannotChangeMailbox(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	m := New[fullText](100, 1, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("current")
	request := Request{SID: "one", Listed: []uint64{10}, Whole: true, Old: 20, Last: 10, Mailbox: "current"}
	var page Answer[fullText]
	m.Ask(now, 1, request, func(answer Answer[fullText]) { page = answer })
	before := m.Stats()
	foreign := request
	foreign.Mailbox, foreign.Last = "former", 9999
	var refused Answer[fullText]
	m.Ask(now, 2, foreign, func(answer Answer[fullText]) { refused = answer })
	if refused.RetryAfter < RetryLeast.Milliseconds() || refused.RetryAfter >= RetryMost.Milliseconds() || refused.Why != Reading {
		t.Fatalf("foreign question gets %+v, want a bounded wait", refused)
	}
	if got := m.Stats(); got != before || m.last != 10 {
		t.Fatalf("foreign question changed the reader: %+v, last %d", got, m.last)
	}
	work := m.Work(now)
	m.Brought(now, work, []Read[fullText]{{Session: 1, Text: fullText{Number: 10}}}, 10, 1)
	if !slices.Equal(page.Texts, []fullText{{Number: 10}}) || page.RetryAfter != 0 {
		t.Fatalf("current session gets %+v after a foreign question", page)
	}
}

func TestMailboxChangeDropsOldWorkAndLookups(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	m := New[fullText](100, 1, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	var answers []Answer[fullText]
	m.Ask(now, 1, Request{SID: "one", Listed: []uint64{10}, Whole: true, Old: 20, Last: 10, Mailbox: "first"}, func(answer Answer[fullText]) { answers = append(answers, answer) })
	oldWork := m.Work(now)
	m.Brought(now, oldWork, nil, 10, 1)
	lookup, ok := m.NextLookup(now)
	if !ok || lookup.Number != 10 {
		t.Fatalf("missing number lookup: %+v, %t", lookup, ok)
	}
	m.SetMailbox("second")
	if len(answers) != 1 || answers[0].RetryAfter == 0 {
		t.Fatalf("the old mailbox's open question gets %+v", answers)
	}
	state := m.Stats()
	m.Brought(now, oldWork, []Read[fullText]{{Session: 1, Text: fullText{Number: 10}}}, 10, 1)
	m.LookedUp(now, lookup, FoundCopy, fullText{Number: 10}, 1)
	if got := m.Stats(); got != state || got.Held != 0 || got.Waiting != 0 {
		t.Fatalf("old evidence changed the new mailbox: %+v, want %+v", got, state)
	}
	if next, ok := m.NextLookup(now); ok {
		t.Fatalf("old mailbox still has lookup %+v", next)
	}
	var page Answer[fullText]
	m.Ask(now, 1, Request{SID: "one", Listed: []uint64{3}, Whole: true, Old: 4, Last: 3, Mailbox: "second"}, func(answer Answer[fullText]) { page = answer })
	work := m.Work(now)
	m.Brought(now, work, []Read[fullText]{{Session: 1, Text: fullText{Number: 3}}}, 3, 1)
	if !reflect.DeepEqual(page.Texts, []fullText{{Number: 3}}) {
		t.Fatalf("new mailbox's page %+v", page)
	}
}

func TestPagesReleaseCopiesAtTheLimit(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	m := New[fullText](2, 1, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	for id := 1; id <= 3; id++ {
		m.Ask(now, id, Request{SID: playSID(id), Listed: []uint64{uint64(id)}, Whole: true, Old: 4, Last: 3, Mailbox: "first"}, func(Answer[fullText]) {})
	}
	work := m.Work(now)
	if work.From != 1 || work.Count != 2 {
		t.Fatalf("first work %+v, want two copies from 1", work)
	}
	m.Brought(now, work, []Read[fullText]{{Session: 1, Text: fullText{Number: 1}}, {Session: 2, Text: fullText{Number: 2}}}, 2, 1)
	if state := m.Stats(); state.Held != 2 {
		t.Fatalf("held %d copies, want the limit 2", state.Held)
	}
	work = m.Work(now)
	if work.From != 3 || work.Count != 1 || m.Stats().Held != 0 {
		t.Fatalf("work after sent pages make room: %+v, held %d", work, m.Stats().Held)
	}
}

func TestCopiesThatWaitForTheirNextOneGiveTheirRoomBack(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	m := New[fullText](2, 1, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	const early, late = 2, 1
	answers := map[int][]Answer[fullText]{}
	for i, id := range []int{early, late} {
		m.Ask(now.Add(time.Duration(i)*time.Millisecond), id, Request{SID: playSID(id), Listed: []uint64{uint64(10 + id), uint64(id)}, Whole: true, Old: 13, Last: 12, Mailbox: "first"}, func(answer Answer[fullText]) { answers[id] = append(answers[id], answer) })
	}
	now = now.Add(time.Second)
	m.Brought(now, m.Work(now), []Read[fullText]{{Session: late, Text: fullText{Number: 1}}, {Session: early, Text: fullText{Number: 2}}}, 2, 1)
	if work, held := m.Work(now.Add(PageKeep-1)), m.Stats().Held; work.Count != 0 || held != 2 || len(answers) != 0 {
		t.Fatalf("a full reader asks for %+v, holds %d copies and answers %+v, want it to wait with both", work, held, answers)
	}
	now = now.Add(PageKeep)
	m.Work(now)
	if got := answers[late]; len(got) != 1 || got[0].RetryAfter == 0 || len(answers[early]) != 0 {
		t.Fatalf("the answers are %+v, want a wait for the session that came last alone", answers)
	}
	work := m.Work(now)
	if work.Count != 1 || work.Until != 12 {
		t.Fatalf("the reader goes on with %+v, want one copy up to 12", work)
	}
	m.Brought(now, work, []Read[fullText]{{Session: early, Text: fullText{Number: 12, Before: 2}}}, 12, 1)
	if got := answers[early]; len(got) != 1 || !slices.Equal(got[0].Texts, []fullText{{Number: 2}, {Number: 12, Before: 2}}) {
		t.Fatalf("the session that stayed gets %+v, want its copies 2 and 12", got)
	}
}

func TestPageReleaseThreshold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ready int
		waits time.Duration
		last  bool
		want  bool
	}{
		{20, 0, false, true},
		{19, 0, false, false},
		{1, 4 * time.Second, false, false},
		{1, 5 * time.Second, false, true},
		{0, time.Minute, false, false},
		{1, 0, true, true},
	} {
		if got := GoesOut(row.ready, row.waits, row.last); got != row.want {
			t.Errorf("%d copies after %s with last %t: goes out %t, want %t", row.ready, row.waits, row.last, got, row.want)
		}
	}
}

func TestOnlyOldCopiesEnterTheReader(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	m := New[fullText](0, 1, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	var page Answer[fullText]
	m.Ask(now, 1, Request{SID: "one", Listed: []uint64{12, 9, 3}, Whole: true, Old: 10, Last: 12, Mailbox: "first"}, func(answer Answer[fullText]) { page = answer })
	work := m.Work(now)
	if work.From != 3 || work.Until != 9 {
		t.Fatalf("old work %+v, want copies from 3 through 9", work)
	}
	m.Brought(now, work, []Read[fullText]{{Session: 1, Text: fullText{Number: 3}}, {Session: 1, Text: fullText{Number: 9, Before: 3}}}, 9, 1)
	if !slices.Equal(page.Texts, []fullText{{Number: 3}, {Number: 9, Before: 3}}) {
		t.Fatalf("old page %+v, want copies 3 and 9 without new copy 12", page)
	}
}

func TestQuestionWithoutOldCopiesWaits(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	m := New[fullText](0, 1, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	var page Answer[fullText]
	m.Ask(now, 1, Request{SID: "one", Listed: []uint64{12, 10}, Whole: true, Old: 10, Last: 12, Mailbox: "first"}, func(answer Answer[fullText]) { page = answer })
	if page.RetryAfter < RetryLeast.Milliseconds() || page.RetryAfter >= RetryMost.Milliseconds() || page.Why != Nothing || len(page.Texts) != 0 {
		t.Fatalf("question without old copies gets %+v, want a bounded wait", page)
	}
	if work, state := m.Work(now), m.Stats(); work.Count != 0 || state.Waiting != 0 || state.Held != 0 {
		t.Fatalf("question without old copies scheduled %+v with state %+v", work, state)
	}
}

func TestPageIsKeptFifteenSecondsAfterItsLastSend(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 1)
	chainSweep(t, p, 1, 1, fullText{1, 0})
	p.now += 10 * time.Second
	chainAsk(p, 0, true, false, 1)
	for _, step := range []struct {
		waits time.Duration
		held  int
	}{{15 * time.Second, 1}, {time.Nanosecond, 0}} {
		p.now += step.waits
		if p.mail.Tick(p.clock()); p.mail.Stats().Held != step.held {
			t.Fatalf("%s after the first send the reader holds %d copies, want %d", p.now, p.mail.Stats().Held, step.held)
		}
	}
	chainFinish(t, p)
}

func TestSilentSessionLeavesAfterFortyFiveSeconds(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 2, 1)
	chainSweep(t, p, 1, 1, fullText{1, 0})
	for _, step := range []struct {
		waits         time.Duration
		held, waiting int
	}{{45 * time.Second, 1, 1}, {time.Nanosecond, 0, 0}} {
		p.now += step.waits
		if p.mail.Tick(p.clock()); p.mail.Stats().Held != step.held || p.mail.Stats().Waiting != step.waiting {
			t.Fatalf("%s after its question: %+v, want %d copies of %d sessions", p.now, p.mail.Stats(), step.held, step.waiting)
		}
	}
	chainFinish(t, p)
}

func TestLeaderIsAskedAgainAfterFiftyMilliseconds(t *testing.T) {
	t.Parallel()
	for _, finding := range []Finding{FoundNothing, FoundAbsent} {
		t.Run(fmt.Sprint(finding), func(t *testing.T) {
			p := chainPlay(t, 0, true, false, 1)
			chainSweep(t, p, 1, 1)
			chainLookup(t, p, 1, finding, 0)
			p.now += 50*time.Millisecond - time.Nanosecond
			if lookup, ok := p.mail.NextLookup(p.clock()); ok {
				t.Fatalf("the leader is asked for %d again before the pause ends", lookup.Number)
			}
			p.now += time.Nanosecond
			chainLookup(t, p, 1, FoundCopy, 0)
			chainFinish(t, p)
		})
	}
}

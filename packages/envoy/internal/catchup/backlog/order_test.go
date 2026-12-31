package backlog

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestReaderTouchKeepsRidingGeneration(t *testing.T) {
	at := time.Unix(1000, 0)
	m := New[fullText](0, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	request := Request{SID: "one", Listed: []uint64{2, 1}, Whole: true, Old: 3, Last: 2, Mailbox: "first"}
	var pages []Answer[fullText]
	m.Ask(at, 1, request, func(page Answer[fullText]) { pages = append(pages, page) })
	work := m.Work(at)
	m.Brought(at, work, []Read[fullText]{{Session: 1, Text: fullText{Number: 1}}}, 1, 1)
	work = m.Work(at)
	m.Brought(at, work, []Read[fullText]{{Session: 1, Text: fullText{Number: 2, Before: 1}}}, 2, 1)
	if len(pages) != 1 || !slices.Equal(pages[0].Texts, []fullText{{Number: 1}, {Number: 2, Before: 1}}) {
		t.Fatalf("session gets %v, want both copies on its first way", pages)
	}
	if m.Stats().Ways != 1 {
		t.Fatalf("reader began %d ways, want one", m.Stats().Ways)
	}
}

func TestReaderBlindHorizon(t *testing.T) {
	at := time.Unix(1000, 0)
	m := New[fullText](0, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	m.Ask(at, 1, Request{SID: "one", Listed: []uint64{1}, Whole: true, Old: 4001, Last: 4000, Mailbox: "first"}, func(Answer[fullText]) {})
	m.Ask(at, 2, Request{SID: "two", After: 2000, Listed: []uint64{4000}, Old: 4001, Last: 4000, Mailbox: "first"}, func(Answer[fullText]) {})
	work := m.Work(at)
	if work.From != 1 || work.Until != 1000 || work.Reach != 2000 || work.Count != 1000 {
		t.Fatalf("blind session gets %+v, want first batch and two-batch reach", work)
	}
}

func TestReaderLeaderAnswerReorders(t *testing.T) {
	at := time.Unix(1000, 0)
	m := New[fullText](0, 100, 100, playWait, func(string, string) {})
	m.SetMailbox("first")
	var got Answer[fullText]
	m.Ask(at, 1, Request{SID: "one", Listed: []uint64{3, 2}, Whole: true, Old: 4, Last: 3, Mailbox: "first", Misfit: true}, func(page Answer[fullText]) { got = page })
	lookup, ok := m.NextLookup(at)
	if !ok || lookup.Number != 3 {
		t.Fatalf("newest lookup %+v, %t", lookup, ok)
	}
	m.LookedUp(at, lookup, FoundCopy, fullText{Number: 3, Before: 0}, 1)
	if !slices.Equal(got.Texts, []fullText{{Number: 3}}) {
		t.Fatalf("leader's copy gets page %+v", got)
	}
	if why := checkReaderOrder(m); why != "" {
		t.Fatal(why)
	}
}

func TestReaderPageWaitsForRoomAmongTheAnswers(t *testing.T) {
	for _, row := range []struct{ answering, atOnce int }{{27_999, 1}, {28_000, 0}} {
		t.Run(fmt.Sprint(row.answering), func(t *testing.T) {
			p := chainPlay(t, 0, true, false, 10)
			p.mail.answering = row.answering
			chainSweep(t, p, 10, 1, fullText{10, 0})
			if copies, _, _ := chainAnswers(p); len(copies) != row.atOnce {
				t.Fatalf("with %d copies on their way the page brings %v at once, want %d", row.answering, copies, row.atOnce)
			}
			p.mail.Answered(row.answering)
			p.now += time.Millisecond
			p.mail.Tick(p.clock())
			if copies, _, _ := chainAnswers(p); !slices.Equal(copies, []uint64{10}) {
				t.Fatalf("with room the pages bring %v, want 10 once", copies)
			}
			chainFinish(t, p)
		})
	}
}

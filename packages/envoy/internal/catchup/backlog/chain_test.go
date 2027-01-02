package backlog

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

func chainPlay(t *testing.T, after uint64, whole, misfit bool, listed ...uint64) *fullPlay {
	t.Helper()
	p := newFullPlay(t, 0, 2)
	p.fits = false
	chainAsk(p, after, whole, misfit, listed...)
	return p
}

func chainAsk(p *fullPlay, after uint64, whole, misfit bool, listed ...uint64) {
	p.mail.Ask(p.clock(), 1, Request{SID: playSID(1), After: after, Listed: listed, Whole: whole, Misfit: misfit, Old: 100, Last: 99, Mailbox: "first", Rowed: p.clock().UnixNano()}, func(answer Answer[fullText]) {
		p.said = append(p.said, fullPlaySaid{session: 1, answer: answer})
	})
}

func chainSweep(t *testing.T, p *fullPlay, through, first uint64, copies ...fullText) {
	t.Helper()
	work := p.mail.Work(p.clock())
	if work.Count == 0 {
		t.Fatal("the required chain sweep was not scheduled")
	}
	var reads []Read[fullText]
	for _, text := range copies {
		if text.Number >= work.From && text.Number <= through {
			reads = append(reads, Read[fullText]{Session: 1, Text: text})
		}
	}
	p.mail.Brought(p.clock(), work, reads, through, first)
}

func chainLookup(t *testing.T, p *fullPlay, number uint64, finding Finding, before uint64) {
	t.Helper()
	lookup, ok := p.mail.NextLookup(p.clock())
	if !ok || lookup.Number != number {
		t.Fatalf("leader lookup = %d, %t; want %d", lookup.Number, ok, number)
	}
	first := uint64(1)
	if finding == FoundGone {
		first = number + 1
	}
	p.mail.LookedUp(p.clock(), lookup, finding, fullText{Number: number, Before: before}, first)
}

func chainAnswers(p *fullPlay) (copies, beside []uint64, losses []Answer[fullText]) {
	for _, said := range p.said {
		answer := said.answer
		for _, text := range answer.Texts {
			copies = append(copies, text.Number)
		}
		beside = append(beside, answer.Beside...)
		if answer.Gone != 0 {
			losses = append(losses, answer)
		}
	}
	return copies, beside, losses
}

func chainFinish(t *testing.T, p *fullPlay) {
	t.Helper()
	if why := checkReaderOrder(p.mail); why != "" {
		t.Fatal(why)
	}
	p.now += 2 * time.Minute
	p.mail.Tick(p.clock())
	if state := p.mail.Stats(); state.Held != 0 || state.Waiting != 0 {
		t.Fatalf("finished chain retains %+v", state)
	}
}

func chainRun(p *fullPlay, before map[uint64]uint64, damaged uint64, finding Finding) (lookups int) {
	last := slices.Max(slices.Collect(maps.Keys(before)))
	for range 40 {
		if work := p.mail.Work(p.clock()); work.Count != 0 {
			var reads []Read[fullText]
			for n := work.From; n <= last; n++ {
				if names, stored := before[n]; stored {
					reads = append(reads, Read[fullText]{Session: 1, Text: fullText{n, names}})
				}
			}
			p.mail.Brought(p.clock(), work, reads, last, 1)
		}
		if lookup, ok := p.mail.NextLookup(p.clock()); ok {
			lookups++
			found := FoundCopy
			if lookup.Number == damaged {
				found = finding
			}
			p.mail.LookedUp(p.clock(), lookup, found, fullText{lookup.Number, before[lookup.Number]}, 1)
		}
		p.now += LookupPause
	}
	return lookups
}

func TestChainPassesByChecksPredecessor(t *testing.T) {
	t.Parallel()
	for _, finding := range []Finding{FoundCopy, FoundUnread} {
		t.Run(fmt.Sprint(finding), func(t *testing.T) {
			p := chainPlay(t, 0, true, false, 4, 2, 1)
			for range 2 {
				chainSweep(t, p, 4, 1, fullText{1, 0}, fullText{3, 1}, fullText{4, 2})
			}
			chainLookup(t, p, 2, finding, 1)
			if work := p.mail.Work(p.clock()); work.Count != 0 {
				var reads []Read[fullText]
				for _, text := range []fullText{{3, 1}, {4, 2}} {
					if text.Number >= work.From {
						reads = append(reads, Read[fullText]{Session: 1, Text: text})
					}
				}
				p.mail.Brought(p.clock(), work, reads, 4, 1)
			}
			if finding != FoundCopy {
				chainAsk(p, 1, true, false, 4, 2)
			}
			copies, beside, losses := chainAnswers(p)
			if finding == FoundCopy {
				if !slices.Equal(copies, []uint64{1, 2, 4}) || !slices.Equal(beside, []uint64{3}) || len(losses) != 0 {
					t.Fatalf("copies %v, beside %v, losses %v; want 1,2,4 and only beside 3", copies, beside, losses)
				}
			} else if len(losses) != 1 || losses[0].Gone != 2 || len(p.alerts) < 1 {
				t.Fatalf("missing predecessor has losses %v and alerts %v", losses, p.alerts)
			}
			chainFinish(t, p)
		})
	}
}

func TestChainOmittedPredecessorIsDamaged(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 3, 2, 1)
	for range 2 {
		chainSweep(t, p, 3, 1, fullText{3, 2})
	}
	chainLookup(t, p, 2, FoundUnread, 0)
	chainLookup(t, p, 1, FoundCopy, 0)
	chainSweep(t, p, 3, 1, fullText{3, 2})
	chainAsk(p, 1, true, false, 3, 2)
	copies, _, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{1, 3}) || len(losses) != 1 || losses[0].Gone != 2 || len(p.alerts) != 1 {
		t.Fatalf("damaged omitted predecessor gives copies %v, losses %v, alerts %v; want 1,3 and only loss 2", copies, losses, p.alerts)
	}
	chainFinish(t, p)
}

func TestChainAsideRereadCountsOnce(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, false, false, 4, 3)
	chainSweep(t, p, 4, 1, fullText{1, 0}, fullText{2, 1}, fullText{4, 3})
	chainLookup(t, p, 3, FoundCopy, 1)
	if work := p.mail.Work(p.clock()); work.Count != 0 {
		var reads []Read[fullText]
		for _, text := range []fullText{{3, 1}, {4, 3}} {
			if text.Number >= work.From {
				reads = append(reads, Read[fullText]{Session: 1, Text: text})
			}
		}
		p.mail.Brought(p.clock(), work, reads, 4, 1)
	}
	copies, beside, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{1, 3, 4}) || !slices.Equal(beside, []uint64{2}) || len(losses) != 0 || p.mail.held != 3 {
		t.Fatalf("copies %v, beside %v, losses %v, held %d; want 1,3,4, beside 2 and three charges", copies, beside, losses, p.mail.held)
	}
	chainFinish(t, p)
}

func TestChainWrongNewestCanBecomeDamaged(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, false, true, 9)
	chainLookup(t, p, 9, FoundBeyond, 0)
	p.now += QuestionHold
	p.mail.Tick(p.clock())
	chainAsk(p, 0, false, true, 9)
	chainLookup(t, p, 9, FoundUnread, 0)
	chainSweep(t, p, 9, 1, fullText{5, 0}, fullText{7, 5})
	chainLookup(t, p, 9, FoundUnread, 0)
	chainAsk(p, 7, false, true, 9)
	_, _, losses := chainAnswers(p)
	if len(losses) != 1 || losses[0].Gone != 9 || !strings.Contains(strings.Join(p.alerts, " "), "is damaged") {
		t.Fatalf("the healed wrong row has losses %v, alerts %v", losses, p.alerts)
	}
	chainFinish(t, p)
}

func TestChainUnansweredLookupKeepsWrongRow(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, false, true, 9)
	chainLookup(t, p, 9, FoundOther, 0)
	p.now += QuestionHold
	p.mail.Tick(p.clock())
	chainAsk(p, 0, false, true, 9)
	chainLookup(t, p, 9, FoundNothing, 0)
	p.now += QuestionHold
	p.mail.Tick(p.clock())
	chainAsk(p, 0, false, true, 9)
	chainLookup(t, p, 9, FoundOther, 0)
	if len(p.said) != 2 || p.said[0].answer.Why != WrongRow || p.said[1].answer.Why != WrongRow {
		t.Fatalf("a wrong row gets %+v, want two waits that name it", p.said)
	}
	if len(p.alerts) != 1 || !strings.Contains(p.alerts[0], "names copy 9 as the newest one") {
		t.Fatalf("a row that the leader calls wrong twice has alerts %v", p.alerts)
	}
	chainFinish(t, p)
}

func TestChainDistrustRetainsAside(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 6, 5, 3, 1)
	chainSweep(t, p, 4, 1, fullText{1, 0}, fullText{3, 1}, fullText{4, 1})
	chainSweep(t, p, 5, 1)
	w := p.mail.sessions[1]
	if !w.distrusts || len(w.aside) != 1 || w.aside[0].Number != 4 || p.mail.held != 3 {
		t.Fatalf("switch to a blind ride discarded an unresolved copy: %+v, held %d", w.aside, p.mail.held)
	}
	chainSweep(t, p, 6, 1, fullText{6, 4})
	copies, beside, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{1, 4, 6}) || !slices.Equal(beside, []uint64{3}) || len(losses) != 0 {
		t.Fatalf("copies %v, beside %v, losses %v; want 1,4,6 and beside 3", copies, beside, losses)
	}
	chainFinish(t, p)
}

func TestChainMalformedPredecessorIsDamaged(t *testing.T) {
	t.Parallel()
	for _, before := range []uint64{1, 50} {
		for _, sweep := range []bool{false, true} {
			t.Run(fmt.Sprintf("before_%d_sweep_%t", before, sweep), func(t *testing.T) {
				p := chainPlay(t, 0, true, false, 1)
				for range 2 {
					if sweep {
						chainSweep(t, p, 1, 1, fullText{1, before})
					} else {
						chainSweep(t, p, 1, 1)
					}
					chainLookup(t, p, 1, FoundCopy, before)
				}
				copies, _, losses := chainAnswers(p)
				if len(copies) != 0 || len(losses) != 1 || losses[0].Gone != 1 || len(p.alerts) != 1 {
					t.Fatalf("malformed copy gives copies %v, losses %v, alerts %v", copies, losses, p.alerts)
				}
				chainFinish(t, p)
			})
		}
	}
}

func TestChainDamageRecoversListedCopies(t *testing.T) {
	t.Parallel()
	for _, before := range []uint64{3, 5} {
		t.Run(fmt.Sprintf("six_names_%d", before), func(t *testing.T) {
			p := chainPlay(t, 0, true, false, 8, 6, 3)
			for range 2 {
				chainSweep(t, p, 8, 1, fullText{3, 0})
			}
			chainLookup(t, p, 8, FoundUnread, 0)
			chainLookup(t, p, 6, FoundCopy, before)
			if before == 5 {
				chainLookup(t, p, 5, FoundCopy, 3)
			}
			chainAsk(p, 6, true, false, 8)
			copies, _, losses := chainAnswers(p)
			want := []uint64{3, 6}
			if before == 5 {
				want = []uint64{3, 5, 6}
			}
			if !slices.Equal(copies, want) || len(losses) != 1 || losses[0].Gone != 8 || len(p.alerts) != 1 {
				t.Fatalf("copies %v, losses %v, alerts %v; want %v and only loss 8", copies, losses, p.alerts, want)
			}
			if lookup, ok := p.mail.NextLookup(p.clock()); ok {
				t.Fatalf("already recovered listed copy is asked for again: %+v", lookup)
			}
			chainFinish(t, p)
		})
	}
}

func TestChainUnfoundListedNumberJoinsLoss(t *testing.T) {
	t.Parallel()
	for _, finding := range []Finding{FoundUnread, FoundGone, FoundOther} {
		t.Run(fmt.Sprint(finding), func(t *testing.T) {
			p := chainPlay(t, 0, true, false, 8, 5, 3)
			for range 2 {
				chainSweep(t, p, 8, 1, fullText{3, 0})
			}
			chainLookup(t, p, 8, FoundUnread, 0)
			chainLookup(t, p, 5, finding, 0)
			chainAsk(p, 3, true, false, 8, 5)
			copies, _, losses := chainAnswers(p)
			if !slices.Equal(copies, []uint64{3}) || len(losses) != 1 || losses[0].Gone != 8 || len(p.alerts) != 1 {
				t.Fatalf("copies %v, losses %v, alerts %v; want 3 and one loss through 8 with one alert", copies, losses, p.alerts)
			}
			chainFinish(t, p)
		})
	}
}

func TestChainLossStartsAtNamedCopy(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 8, 3)
	chainSweep(t, p, 8, 1, fullText{3, 0}, fullText{6, 3})
	chainLookup(t, p, 8, FoundUnread, 0)
	chainSweep(t, p, 8, 1)
	chainLookup(t, p, 8, FoundUnread, 0)
	chainAsk(p, 6, true, false, 8)
	copies, _, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{3, 6}) || len(losses) != 1 || losses[0].Gone != 8 || losses[0].Behind != 3 {
		t.Fatalf("copies %v, losses %+v; want 3,6 and loss 8 behind 3", copies, losses)
	}
	chainFinish(t, p)
}

func TestChainLossAfterConfirmedOffchainCopy(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 8, 3)
	chainSweep(t, p, 7, 1, fullText{3, 0}, fullText{6, 3}, fullText{7, 6})
	p.now += RetryLeast
	chainAsk(p, 0, true, false, 8, 3)
	chainAsk(p, 6, true, false, 8)
	chainSweep(t, p, 8, 1)
	chainLookup(t, p, 8, FoundUnread, 0)
	chainSweep(t, p, 8, 1)
	chainLookup(t, p, 8, FoundUnread, 0)
	chainAsk(p, 7, true, false, 8)
	_, _, losses := chainAnswers(p)
	if len(losses) != 1 || losses[0].Gone != 8 || losses[0].Behind != 0 {
		t.Fatalf("loss after confirmed 6 = %+v; want 8 with no named entry above After", losses)
	}
	chainFinish(t, p)
}

func TestChainUnlistedCopyPassesNoListedOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		listed        []uint64
		names         uint64
		first, beside []uint64
	}{
		{"names_an_older_place", []uint64{11, 10, 9, 7, 6}, 2, []uint64{6, 7}, []uint64{8}},
		{"names_the_listed_one_before", []uint64{11, 10, 9, 7, 6}, 6, []uint64{6, 7}, []uint64{8}},
		{"would_pass_a_listed_one_further_back", []uint64{11, 10, 9, 6}, 2, []uint64{6, 7}, []uint64{8}},
		{"passes_only_an_unlisted_one", []uint64{11, 10, 9, 6}, 6, []uint64{6, 8}, []uint64{7}},
		{"is_listed_too", []uint64{11, 10, 9, 8, 7, 6}, 6, []uint64{6, 8}, []uint64{7}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := chainPlay(t, 5, true, false, row.listed...)
			chainRun(p, map[uint64]uint64{6: 5, 7: 6, 8: row.names, 10: 9, 11: 10}, 9, FoundUnread)
			chainAsk(p, row.first[1], true, false, 11, 10, 9)
			copies, beside, losses := chainAnswers(p)
			if !slices.Equal(copies, append(row.first, 10, 11)) || !slices.Equal(beside, row.beside) || len(losses) != 1 || losses[0].Gone != 9 || losses[0].Behind != 6 {
				t.Fatalf("copies %v, beside %v, losses %+v; want %v, 10 and 11, beside %v and loss 9 behind 6", copies, beside, losses, row.first, row.beside)
			}
			chainFinish(t, p)
		})
	}
}

func TestChainUnlistedCopyPassesNoListedOneInHand(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 6, 5, 3, 1)
	chainRun(p, map[uint64]uint64{1: 0, 2: 1, 3: 1, 4: 1, 6: 5}, 5, FoundUnread)
	chainAsk(p, 3, true, false, 6, 5)
	copies, beside, losses := chainAnswers(p)
	slices.Sort(beside)
	if !slices.Equal(copies, []uint64{1, 3, 6}) || !slices.Equal(beside, []uint64{2, 4}) || len(losses) != 1 || losses[0].Gone != 5 || losses[0].Behind != 1 {
		t.Fatalf("copies %v, beside %v, losses %+v; want 1, 3 and 6, beside 2 and 4, and loss 5 behind 1", copies, beside, losses)
	}
	chainFinish(t, p)
}

func TestChainMendedRowBeginsAnew(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 9)
	chainSweep(t, p, 9, 1)
	chainLookup(t, p, 9, FoundOther, 0)
	chainAsk(p, 0, true, false, 2, 1)
	chainSweep(t, p, 2, 1, fullText{1, 0}, fullText{2, 1})
	copies, beside, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{1, 2}) || len(beside) != 0 || len(losses) != 0 {
		t.Fatalf("copies %v, beside %v, losses %+v; want 1 and 2 of the mended row", copies, beside, losses)
	}
	chainFinish(t, p)
}

func TestChainPassedDamagedCopyIsNamedOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		finding Finding
		beside  []uint64
		damaged int
	}{
		{"unreadable", FoundUnread, []uint64{10, 9}, 1},
		{"not_stored", FoundAbsent, []uint64{10}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := chainPlay(t, 0, true, false, 12, 10, 9, 8)
			before := map[uint64]uint64{8: 0, 10: 9, 12: 8}
			chainRun(p, before, 9, row.finding)
			copies, beside, losses := chainAnswers(p)
			if !slices.Equal(copies, []uint64{8, 12}) || !slices.Equal(beside, row.beside) || len(losses) != 0 {
				t.Fatalf("copies %v, beside %v, losses %+v; want 8 and 12, beside %v and no loss", copies, beside, losses, row.beside)
			}
			alerts := slices.DeleteFunc(slices.Clone(p.alerts), func(each string) bool { return !strings.Contains(each, "copy 9 ") })
			if len(alerts) != row.damaged {
				t.Fatalf("alerts on copy 9: %q; want %d", alerts, row.damaged)
			}
			chainFinish(t, p)
		})
	}
}

func TestChainProvenUnlistedCopyEndsTheReading(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 5, true, false, 11, 9, 7, 6)
	lookups := chainRun(p, map[uint64]uint64{6: 5, 7: 6, 8: 6, 9: 10, 11: 8}, 9, FoundCopy)
	copies, beside, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{6, 8, 11}) || !slices.Equal(beside, []uint64{9, 7}) || len(losses) != 0 {
		t.Fatalf("copies %v, beside %v, losses %+v; want 6, 8 and 11, beside 9 and 7 and no loss", copies, beside, losses)
	}
	if lookups > 4 {
		t.Fatalf("the leader is asked %d times", lookups)
	}
	chainFinish(t, p)
}

func TestChainPassedCopyRequiresNamedLookup(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 14, 8, 7)
	for range 8 {
		if work := p.mail.Work(p.clock()); work.Count != 0 {
			var reads []Read[fullText]
			for _, text := range []fullText{{7, 0}, {8, 7}, {11, 7}, {12, 11}, {14, 8}} {
				if text.Number >= work.From {
					reads = append(reads, Read[fullText]{Session: 1, Text: text})
				}
			}
			p.mail.Brought(p.clock(), work, reads, 14, 1)
		}
		if lookup, ok := p.mail.NextLookup(p.clock()); ok {
			if lookup.Number != 8 {
				t.Fatalf("two off-chain copies ask for %d, want the named dependency 8", lookup.Number)
			}
			p.mail.LookedUp(p.clock(), lookup, FoundCopy, fullText{8, 7}, 1)
		}
		if copies, _, _ := chainAnswers(p); slices.Equal(copies, []uint64{7, 8, 14}) {
			break
		}
	}
	copies, beside, losses := chainAnswers(p)
	slices.Sort(beside)
	if !slices.Equal(copies, []uint64{7, 8, 14}) || !slices.Equal(beside, []uint64{11, 12}) || len(losses) != 0 {
		t.Fatalf("two off-chain copies give copies %v, beside %v, losses %v", copies, beside, losses)
	}
	for _, said := range p.said {
		if said.answer.RetryAfter != 0 {
			t.Fatalf("complete healthy mailbox waits: %+v", said.answer)
		}
	}
	chainFinish(t, p)
}

func TestChainBesideWaitsForTheLeader(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 17, 13, 8, 6, 1)
	strays := []fullText{{4, 1}, {11, 6}, {16, 8}}
	for range 2 {
		chainSweep(t, p, 17, 1, strays...)
	}
	chainLookup(t, p, 1, FoundCopy, 0)
	chainSweep(t, p, 17, 1, strays...)
	chainLookup(t, p, 6, FoundCopy, 1)
	chainSweep(t, p, 17, 1, strays...)
	chainLookup(t, p, 17, FoundCopy, 13)
	chainLookup(t, p, 13, FoundCopy, 8)
	chainSweep(t, p, 17, 1, strays...)
	chainLookup(t, p, 17, FoundCopy, 13)
	chainLookup(t, p, 8, FoundCopy, 6)
	p.now += RetryLeast
	p.mail.Tick(p.clock())
	chainAsk(p, 8, true, false, 17, 13)
	chainRun(p, map[uint64]uint64{11: 6, 13: 8, 16: 8, 17: 13}, 0, FoundCopy)
	copies, beside, losses := chainAnswers(p)
	slices.Sort(beside)
	if !slices.Equal(copies, []uint64{1, 6, 8, 13, 17}) || !slices.Equal(beside, []uint64{4, 11, 16}) || len(losses) != 0 {
		t.Fatalf("copies %v, beside %v, losses %v; want 1, 6, 8, 13 and 17, and only beside 4, 11 and 16", copies, beside, losses)
	}
	if len(p.alerts) != 3 {
		t.Fatalf("three copies beside the chain have alerts %q", p.alerts)
	}
	chainFinish(t, p)
}

func TestChainLossAsksForListedNumbersAboveOld(t *testing.T) {
	t.Parallel()
	p := newFullPlay(t, 0, 2)
	p.fits = false
	ask := func(after uint64, listed ...uint64) {
		p.mail.Ask(p.clock(), 1, Request{SID: playSID(1), After: after, Listed: listed, Whole: true, Misfit: after == 0, Old: 2, Last: 99, Mailbox: "first"}, func(answer Answer[fullText]) {
			p.said = append(p.said, fullPlaySaid{session: 1, answer: answer})
		})
	}
	ask(0, 3, 2, 1)
	chainLookup(t, p, 3, FoundUnread, 0)
	chainSweep(t, p, 3, 1, fullText{1, 0})
	chainLookup(t, p, 3, FoundUnread, 0)
	chainLookup(t, p, 2, FoundCopy, 1)
	ask(2, 3)
	copies, _, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{1, 2}) || len(losses) != 1 || losses[0].Gone != 3 {
		t.Fatalf("copies %v, losses %+v; want 1 and 2, and only the loss of 3", copies, losses)
	}
	chainFinish(t, p)
}

func TestChainPageEndsOnNoStrayInsideTheList(t *testing.T) {
	t.Parallel()
	const newest = PageMinimum + 3
	before, want := map[uint64]uint64{PageMinimum + 1: PageMinimum - 1, PageMinimum + 2: PageMinimum + 1, newest: PageMinimum}, []uint64(nil)
	for n := uint64(1); n <= PageMinimum; n++ {
		before[n], want = n-1, append(want, n)
	}
	want = append(want, newest)
	listed := slices.Clone(want)
	slices.Reverse(listed)
	p := chainPlay(t, 0, true, false, listed...)
	chainRun(p, before, 0, FoundCopy)
	copies, beside, losses := chainAnswers(p)
	slices.Sort(beside)
	if !slices.Equal(copies, want) || !slices.Equal(beside, []uint64{PageMinimum + 1, PageMinimum + 2}) || len(losses) != 0 {
		t.Fatalf("copies %v, beside %v, losses %v; want %v and the two strays beside", copies, beside, losses, want)
	}
	chainFinish(t, p)
}

func TestChainHeldCopyIsNotLostAtTheMailboxStart(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 9, 6, 4, 1)
	chainSweep(t, p, 9, 1, fullText{1, 0}, fullText{3, 1}, fullText{6, 4}, fullText{9, 6})
	chainSweep(t, p, 9, 1)
	chainLookup(t, p, 9, FoundCopy, 6)
	chainLookup(t, p, 6, FoundCopy, 4)
	chainLookup(t, p, 4, FoundCopy, 1)
	chainSweep(t, p, 9, 10)
	copies, beside, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{1, 4, 6, 9}) || !slices.Equal(beside, []uint64{3}) || len(losses) != 0 {
		t.Fatalf("copies %v, beside %v, losses %+v; want 1, 4, 6 and 9, beside 3 and no loss", copies, beside, losses)
	}
	chainFinish(t, p)
}

func TestChainHeldCopyIsNotLostAtTheLeader(t *testing.T) {
	t.Parallel()
	for _, finding := range []Finding{FoundGone, FoundAbsent, FoundUnread} {
		t.Run(fmt.Sprint(finding), func(t *testing.T) {
			p := chainPlay(t, 0, true, false, 3)
			chainSweep(t, p, 3, 1)
			chainLookup(t, p, 3, FoundCopy, 2)
			chainSweep(t, p, 3, 1)
			chainLookup(t, p, 3, finding, 0)
			if finding != FoundGone {
				chainLookup(t, p, 2, FoundGone, 0)
			}
			copies, beside, losses := chainAnswers(p)
			if !slices.Equal(copies, []uint64{3}) || len(beside) != 0 || len(losses) != 1 || losses[0].Gone != 2 || len(p.alerts) != 0 {
				t.Fatalf("copies %v, beside %v, losses %+v, alerts %v; want 3 behind the loss of 2", copies, beside, losses, p.alerts)
			}
			chainFinish(t, p)
		})
	}
}

func TestChainPageEndsOnNoStrayBelowAWholeList(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 4, true, false, 9, 8, 7)
	chainSweep(t, p, 9, 1, fullText{8, 7}, fullText{9, 8})
	chainSweep(t, p, 6, 1, fullText{5, 3}, fullText{6, 5})
	for range 2 {
		p.now += 3 * time.Second
		p.mail.Tick(p.clock())
		chainAsk(p, 4, true, false, 9, 8, 7)
	}
	p.now += time.Second
	p.mail.Tick(p.clock())
	chainSweep(t, p, 9, 1, fullText{7, 4}, fullText{8, 7}, fullText{9, 8})
	p.mail.Tick(p.clock())
	copies, beside, losses := chainAnswers(p)
	slices.Sort(beside)
	if !slices.Equal(copies, []uint64{7, 8, 9}) || !slices.Equal(beside, []uint64{5, 6}) || len(losses) != 0 {
		t.Fatalf("copies %v, beside %v, losses %+v; want 7, 8 and 9 with 5 and 6 beside", copies, beside, losses)
	}
	chainFinish(t, p)
}

func TestChainLossStartsBeforeStraysInsideTheList(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, true, false, 8, 4, 1)
	for range 2 {
		chainSweep(t, p, 8, 1, fullText{1, 0}, fullText{5, 1}, fullText{6, 5})
	}
	chainLookup(t, p, 8, FoundUnread, 0)
	chainAsk(p, 6, true, false, 8)
	copies, _, losses := chainAnswers(p)
	if !slices.Equal(copies, []uint64{1, 5, 6}) || len(losses) != 1 || losses[0].Gone != 8 || losses[0].Behind != 1 {
		t.Fatalf("copies %v, losses %+v; want 1, 5, 6 and loss 8 behind 1, since the list names 4 and neither 5 nor 6", copies, losses)
	}
	chainFinish(t, p)
}

func TestChainRepeatedQuestionGetsItsPageThoughTheRowMisfits(t *testing.T) {
	t.Parallel()
	p := chainPlay(t, 0, false, false, 4, 3)
	chainSweep(t, p, 4, 1, fullText{1, 0}, fullText{2, 1}, fullText{3, 2}, fullText{4, 3})
	chainAsk(p, 0, false, true, 4, 3)
	if lookup, ok := p.mail.NextLookup(p.clock()); ok {
		t.Fatalf("the leader is asked for %d, which the page holds", lookup.Number)
	}
	copies, beside, losses := chainAnswers(p)
	if want := []uint64{1, 2, 3, 4, 1, 2, 3, 4}; !slices.Equal(copies, want) || len(beside) != 0 || len(losses) != 0 {
		t.Fatalf("copies %v, beside %v, losses %+v; want the page twice", copies, beside, losses)
	}
	chainFinish(t, p)
}

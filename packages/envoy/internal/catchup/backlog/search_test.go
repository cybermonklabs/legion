package backlog

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

const chainFindsMost = 3

func TestChainMailboxSearch(t *testing.T) {
	for _, mix := range []string{"plain", "omitted", "branch", "short", "wrong", "misfit", "damaged", "branch-omitted", "branch-damaged-wrong-short", "branch-damaged-wrong-short-misfit-resend", "two-branch", "two-branch-omitted-wrong-short-resend", "branch-omitted-slow", "two-branch-slow-long", "two-branch-omitted-slow-long", "omitted-moving", "short-omitted-moving-slow", "omitted-moving-slow-long", "two-branch-omitted-moving-slow-long"} {
		t.Run(mix, func(t *testing.T) {
			for seed := range uint64(600) {
				p := newFullPlay(t, 0, 2)
				p.fits = false
				p.random = rand.New(rand.NewPCG(seed, 7))
				p.mail.retry = func() time.Duration { return RetryLeast }
				if strings.Contains(mix, "slow") {
					p.answersIn = func() time.Duration { return time.Duration(max(0, p.random.IntN(16)-8)) * time.Second }
				}
				var strays []uint64
				copies := 3 + p.random.IntN(6)
				if strings.Contains(mix, "long") {
					copies += 20
				}
				for range copies {
					p.fill(p.random.IntN(3))
					p.store(1, false)
					if strings.Contains(mix, "branch") && p.random.IntN(3) == 0 {
						p.fill(p.random.IntN(2))
						first := p.store(1, true)
						strays = append(strays, first)
						if strings.Contains(mix, "two") {
							second := p.store(1, true)
							p.before[second] = first
							strays = append(strays, second)
						}
					}
				}
				p.store(1, false)
				chain := slices.Clone(p.numbers[1])
				newest := chain[len(chain)-1]
				if strings.Contains(mix, "omitted") || strings.Contains(mix, "damaged") {
					for _, n := range append(slices.Clone(chain), strays...) {
						if p.random.IntN(3) == 0 {
							p.once[n] = 1000
						}
					}
				}
				if strings.Contains(mix, "damaged") {
					for _, n := range chain {
						if p.random.IntN(3) == 0 {
							p.unread[n] = true
						}
					}
				}
				listed := p.names(1)
				if strings.Contains(mix, "wrong") && len(listed) > 3 {
					at := 1 + p.random.IntN(len(listed)-2)
					if foreign := listed[at] + 1; p.random.IntN(2) == 0 && foreign < listed[at-1] && p.own[foreign] < 0 {
						listed = slices.Insert(listed, at, foreign)
					} else {
						listed = slices.Delete(listed, at, at+1)
					}
				}
				if strings.Contains(mix, "short") {
					listed = listed[:1+p.random.IntN(len(listed)-1)]
				}
				p.rows[1] = listed
				if strings.Contains(mix, "misfit") {
					p.changeRequest = func(request *Request) { request.Misfit = true }
				}
				if strings.Contains(mix, "resend") {
					p.lossy = 0.15
				}
				if strings.Contains(mix, "moving") {
					p.takes = func(take func()) {
						held := map[uint64]bool{}
						for _, copied := range slices.Concat(p.mail.sessions[1].aside, p.mail.sessions[1].ready) {
							held[copied.Number] = !copied.lost
						}
						take()
						for _, copied := range slices.Concat(p.mail.sessions[1].ready, p.mail.sessions[1].page) {
							if copied.lost && held[copied.Number] && len(strays) == 0 {
								t.Fatalf("seed %d: copy %d is lost from the reader's hand; the mailbox begins at %d", seed, copied.Number, p.first)
							}
						}
						if p.random.IntN(4) == 0 {
							p.first = min(newest, p.first+uint64(p.random.IntN(12)))
						}
					}
				}
				ended := func(stray uint64) bool {
					return chain[slices.IndexFunc(chain, func(n uint64) bool { return n > stray })] < p.first
				}
				seen, beside, owed := map[uint64]bool{}, map[uint64]bool{}, map[uint64]bool{}
				p.judge = func(_ int, answer Answer[fullText]) {
					for _, n := range answer.Beside {
						if beside[n] || slices.Contains(chain, n) && slices.Contains(listed, n) && (p.first == 1 || len(strays) == 0) {
							t.Fatalf("seed %d: copy %d told beside twice, or though the list and the chain have it", seed, n)
						}
						beside[n] = true
						delete(owed, n)
					}
					at := p.place[1]
					if answer.Gone != 0 {
						if answer.Gone <= at || answer.Behind > at {
							t.Fatalf("seed %d: loss %+v at %d", seed, answer, at)
						}
						for n := range owed {
							if n > answer.Behind && n <= answer.Gone {
								delete(owed, n)
							}
						}
						for _, n := range chain {
							if n > at && n <= answer.Gone && n >= p.first && !p.unread[n] && (p.once[n] == 0 || slices.Contains(listed, n)) && !beside[n] {
								t.Fatalf("seed %d: intact swept copy %d named lost in %+v", seed, n, answer)
							}
						}
						at = answer.Gone
					}
					for _, text := range answer.Texts {
						if text.Number <= at || seen[text.Number] || beside[text.Number] || text.Before > at {
							t.Fatalf("seed %d: duplicate or unchained %+v at %d", seed, text, at)
						}
						if !strings.Contains(mix, "damaged") && !slices.Contains(chain, text.Number) && !ended(text.Number) {
							t.Fatalf("seed %d: off-chain copy %+v handed out", seed, text)
						}
						for _, n := range chain {
							if n > at && n < text.Number && !beside[n] {
								owed[n] = true
							}
						}
						seen[text.Number], at = true, text.Number
					}
					p.place[1] = at
					p.got[1] = len(seen)
					if at >= newest && p.done[1] < 0 {
						p.done[1], p.left = p.now, p.left-1
					}
				}
				p.play(fullPlayWithin)
				if !strings.Contains(mix, "omitted") && !strings.Contains(mix, "damaged") && p.waits[1] != 0 {
					t.Fatalf("seed %d: healthy complete mailbox waits %d times", seed, p.waits[1])
				}
				if p.foundMost > chainFindsMost {
					t.Fatalf("seed %d: the leader gives a copy %d times for one question", seed, p.foundMost)
				}
				if len(owed) != 0 {
					t.Fatalf("seed %d: untold skipped copies %v; chain %v, before %v, list %v", seed, owed, chain, p.before, listed)
				}
				p.alone(0)
				p.mail.Answered(p.mail.Stats().Answering)
				p.now += 2 * time.Minute
				p.mail.Tick(p.clock())
				if state := p.mail.Stats(); state.Held != 0 || state.Waiting != 0 || state.Answering != 0 {
					t.Fatalf("seed %d: leaked %+v", seed, state)
				}
			}
		})
	}
}

func TestChainTwentiethAbsentNamesLoss(t *testing.T) {
	p := chainPlay(t, 0, false, false, 1)
	chainSweep(t, p, 1, 1)
	for attempt := 1; attempt <= 20; attempt++ {
		chainLookup(t, p, 1, FoundAbsent, 0)
		_, _, losses := chainAnswers(p)
		if got := len(losses) != 0; got != (attempt == 20) {
			t.Fatalf("absent answer %d gives losses %+v", attempt, losses)
		}
		p.now += LookupPause
	}
	if len(p.alerts) != 1 {
		t.Fatalf("twentieth absence has alerts %v", p.alerts)
	}
	chainFinish(t, p)
}

func TestChainOmittedRun(t *testing.T) {
	for _, count := range []uint64{2, 5, 10, 20} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var listed []uint64
			for n := count + 1; n != 0; n-- {
				listed = append(listed, n)
			}
			p := chainPlay(t, 0, true, false, listed...)
			lookups := 0
			for range 500 {
				if work := p.mail.Work(p.clock()); work.Count != 0 {
					p.mail.Brought(p.clock(), work, []Read[fullText]{{Session: 1, Text: fullText{count + 1, count}}}, count+1, 1)
				}
				if lookup, ok := p.mail.NextLookup(p.clock()); ok {
					lookups++
					p.mail.LookedUp(p.clock(), lookup, FoundCopy, fullText{lookup.Number, lookup.Number - 1}, 1)
				}
				if copies, _, _ := chainAnswers(p); len(copies) == int(count+1) {
					break
				}
			}
			copies, _, losses := chainAnswers(p)
			var want []uint64
			for n := uint64(1); n <= count+1; n++ {
				want = append(want, n)
			}
			if !slices.Equal(copies, want) || len(losses) != 0 || lookups != int(count) {
				t.Fatalf("omitted run gives %v, losses %v, lookups %d; want %v and one lookup of each omitted copy", copies, losses, lookups, want)
			}
			chainFinish(t, p)
		})
	}
}

func TestChainDamagedOmittedRunRecoversOnce(t *testing.T) {
	for _, count := range []uint64{2, 5, 10, 20} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var listed []uint64
			for n := count + 1; n != 0; n-- {
				listed = append(listed, n)
			}
			p := chainPlay(t, 0, true, false, listed...)
			for range 2 {
				chainSweep(t, p, count+1, 1)
			}
			chainLookup(t, p, count+1, FoundUnread, 0)
			var want []uint64
			for n := uint64(1); n <= count; n++ {
				chainLookup(t, p, n, FoundCopy, n-1)
				want = append(want, n)
			}
			chainAsk(p, count, true, false, count+1)
			copies, _, losses := chainAnswers(p)
			if !slices.Equal(copies, want) || len(losses) != 1 || losses[0].Gone != count+1 {
				t.Fatalf("damaged omitted run gives %v, losses %v; want %v and loss %d", copies, losses, want, count+1)
			}
			if lookup, ok := p.mail.NextLookup(p.clock()); ok {
				t.Fatalf("recovered run is asked for again: %+v", lookup)
			}
			chainFinish(t, p)
		})
	}
}

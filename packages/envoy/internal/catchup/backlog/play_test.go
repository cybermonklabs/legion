package backlog

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

type fullPlayCase struct {
	name   string
	play   func(p *fullPlay)
	most   int
	within time.Duration
	judge  func(t *testing.T, p *fullPlay)
}

func TestFullPlay(t *testing.T) {
	t.Parallel()
	runFullPlays(t, []fullPlayCase{
		{"an hour", func(p *fullPlay) {
			p.deal(fullPlayHour, 0)
			p.atOnce()
		}, 4 * fullPlayGiB, fullPlayWithin, nil},
		{"an hour and a tenth comes later", func(p *fullPlay) {
			p.deal(fullPlayHour, 0)
			p.atOnce()
			for session := 1; session < fullPlaySessions; session += 10 {
				p.asksAt[session] += 15 * time.Second
			}
		}, 2 * fullPlayGiB, fullPlayWithin, nil},
		{"two hours", func(p *fullPlay) {
			p.deal(2*fullPlayHour, 0)
			p.atOnce()
		}, 4 * fullPlayGiB, fullPlayWithin, nil},
	})
}

func TestFullPlayFaults(t *testing.T) {
	t.Parallel()
	runFullPlays(t, []fullPlayCase{
		{"an hour and one answer in twenty is lost", func(p *fullPlay) {
			p.lossy = 0.05
			p.deal(fullPlayHour, 0)
			p.atOnce()
		}, 4 * fullPlayGiB, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if most := p.most(); most > 3 {
				t.Errorf("one block was read %d times, want at most 3", most)
			}
		}},
		{"an hour and every row was made anew", func(p *fullPlay) {
			p.deal(fullPlayHour, 0)
			p.atOnce()
			for session, all := range p.numbers {
				p.rows[session] = p.rowOf(session, len(all)-1)
			}
		}, 4 * fullPlayGiB, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if p.starts[0] != 1 {
				t.Errorf("the first way up begins at %d, and every session lacks its copies from the mailbox's first one on", p.starts[0])
			}
		}},
	})
}

func TestFullPlayFewSessions(t *testing.T) {
	t.Parallel()
	runFullPlays(t, []fullPlayCase{
		{"one session with 22000 copies", func(p *fullPlay) {
			for range 22_000 {
				p.store(1, false)
				p.deal(20, 0)
			}
			p.alone(2)
		}, 2000, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if p.held > 2000 {
				t.Errorf("the reader holds %d copies at most, want 2000", p.held)
			}
		}},
		{"five sessions with ten copies each", func(p *fullPlay) {
			for i := range fullPlayHour {
				if p.deal(1, 5); i%(fullPlayHour/50) == 0 {
					p.store(i/(fullPlayHour/50)%5, false)
				}
			}
			p.alone(5)
		}, 2 * fullPlayGiB, fullOldHolds + fullOldMost + 5*time.Second, func(t *testing.T, p *fullPlay) {
			if p.made != 50 || p.read > 51 {
				t.Errorf("the consumer was brought to %d numbers and read %d copies, want 50 for 50 copies that lie far from each other", p.made, p.read)
			}
		}},
		{"a dense stretch and two copies far ahead", func(p *fullPlay) {
			for range 200 {
				p.store(1, false)
				p.deal(49, 2)
			}
			for range 2 {
				p.deal(100_000, 2)
				p.store(1, false)
				p.store(0, false)
			}
			p.alone(2)
			p.place[1] = p.numbers[1][99]
			p.numbers[1] = p.numbers[1][100:]
		}, 2 * fullPlayGiB, 10 * time.Second, func(t *testing.T, p *fullPlay) {
			if p.made != 3 || p.read > 5010 {
				t.Errorf("the consumer was brought to %d numbers and read %d copies, want 3 and the 5,000 of the stretch", p.made, p.read)
			}
		}},
		{"a new session with three copies", func(p *fullPlay) {
			p.deal(2*fullPlayHour, 2)
			p.store(1, false)
			p.store(0, false)
			p.deal(2*fullPlayHour, 2)
			p.store(1, false)
			p.store(1, false)
			p.alone(2)
		}, 2 * fullPlayGiB, 10 * time.Second, func(t *testing.T, p *fullPlay) {
			if first := uint64(2*fullPlayHour + 1); p.starts[0] != first {
				t.Errorf("the reader begins at %d, and the first copy of the session is %d", p.starts[0], first)
			}
		}},
		{"a row made anew and only the newest copy is missing", func(p *fullPlay) {
			p.deal(fullPlayHour, 0)
			p.store(1, false)
			p.store(0, false)
			for session, all := range p.numbers[:2] {
				p.rows[session] = p.rowOf(session, len(all)-1)
				p.place[session], p.numbers[session] = all[len(all)-2], all[len(all)-1:]
			}
			p.alone(2)
		}, 2 * fullPlayGiB, 10 * time.Second, func(t *testing.T, p *fullPlay) {
			if p.starts[0] != p.numbers[1][0] {
				t.Errorf("the reader begins at %d, and the session lacks copy %d alone", p.starts[0], p.numbers[1][0])
			}
		}},
	})
}

func TestFullPlayFourHours(t *testing.T) {
	t.Parallel()
	runFullPlays(t, []fullPlayCase{
		{"four hours and new sessions for a minute", func(p *fullPlay) {
			p.deal(4*fullPlayHour, 0)
			p.atOnce()
			for i := range 600 {
				p.asksAt[1+i*36] = 30*time.Second + time.Duration(i)*time.Minute/600
			}
		}, 4 * fullPlayGiB, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if most := p.most(); most > 3 {
				t.Errorf("one block was read %d times, want at most 3", most)
			}
		}},
	})
}

func TestFullPlaySilent(t *testing.T) {
	t.Parallel()
	runFullPlays(t, []fullPlayCase{
		{"silent sessions keep no copies with 2000 of them and 1 GiB over four hours", func(p *fullPlay) {
			p.deal(4*fullPlayHour, 0)
			p.atOnce()
			for i := range 2000 {
				p.silent[1+i*10] = true
			}
		}, fullPlayGiB, 10 * time.Minute, nil},
	})
}

func TestFullPlayLong(t *testing.T) {
	t.Parallel()
	runFullPlays(t, []fullPlayCase{
		{"three hours evenly over 200 s", func(p *fullPlay) {
			p.deal(3*fullPlayHour, 0)
			p.evenly(200 * time.Second)
		}, 4 * fullPlayGiB, fullPlayWithin, nil},
	})
}

func TestFullPlayOneMoment(t *testing.T) {
	t.Parallel()
	runFullPlays(t, []fullPlayCase{
		{"four hours all in one moment and one answer in twenty is lost", func(p *fullPlay) {
			p.lossy = 0.05
			p.deal(4*fullPlayHour, 0)
		}, 4 * fullPlayGiB, fullPlayWithin, func(t *testing.T, p *fullPlay) {
			if most := p.most(); most > 2 {
				t.Errorf("one block was read %d times, want at most 2", most)
			}
		}},
	})
}

func runFullPlays(t *testing.T, plays []fullPlayCase) {
	t.Helper()
	for _, row := range plays {
		t.Run(row.name, func(t *testing.T) {
			p := newFullPlay(t, row.most, fullPlaySessions)
			row.play(p)
			longest := p.play(row.within)
			t.Logf("each session has its copies at most %.0f s after its return, the last one at %.0f s, in %d ways up; %d blocks were read, one up to %d times; %d copies were read, the consumer was brought to %d numbers, and the reader held %d copies at most", longest.Seconds(), slices.Max(p.done).Seconds(), p.mail.Stats().Ways, len(p.loads), p.most(), p.read, p.made, p.held)
			t.Log(p.spent())
			if p.gets != 0 || len(p.lost) != 0 || len(p.alerts) != 0 {
				t.Errorf("the leader is asked for %d copies, %d sessions are told of a loss, and %d alerts are raised: %v", p.gets, len(p.lost), len(p.alerts), p.alerts[:min(3, len(p.alerts))])
			}
			if row.judge != nil {
				row.judge(t, p)
			}
		})
	}
}

const fullPlayMissing = 1

func fullPlayFew(t *testing.T, each, apart int) *fullPlay {
	p := newFullPlay(t, 0, 10)
	p.fits = false
	for range each + 11 {
		for session := range p.numbers {
			p.store(session, false)
			p.fill(apart)
		}
	}
	for session, all := range p.numbers {
		p.place[session], p.numbers[session] = all[10], all[11:]
	}
	return p
}

func TestFullPlayRow(t *testing.T) {
	t.Parallel()
	none := func(*fullPlay, []uint64) []uint64 { return nil }
	for _, row := range []struct {
		name   string
		change func(p *fullPlay, all []uint64) (lost []uint64)
		alerts int
	}{
		{"nothing is wrong", none, 0},
		{"the list lacks a number", func(p *fullPlay, _ []uint64) []uint64 {
			p.rows[fullPlayMissing] = slices.Delete(p.names(fullPlayMissing), 5, 6)
			return nil
		}, 0},
		{"the list has a number too many", func(p *fullPlay, _ []uint64) []uint64 {
			names := p.names(fullPlayMissing)
			p.rows[fullPlayMissing] = slices.Insert(names, 5, names[5]+3)
			return nil
		}, 0},
		{"the list has the number of another session's copy", func(p *fullPlay, _ []uint64) []uint64 {
			names := p.names(fullPlayMissing)
			names[5]++
			p.rows[fullPlayMissing] = names
			return nil
		}, 0},
		{"the row was made anew", func(p *fullPlay, all []uint64) []uint64 {
			p.rows[fullPlayMissing] = []uint64{all[len(all)-1], all[len(all)-2]}
			return nil
		}, 0},
		{"a copy is left out once", func(p *fullPlay, all []uint64) []uint64 {
			p.once[all[len(all)-6]] = 1
			return nil
		}, 0},
		{"a copy is left out twice, and the leader has it late", func(p *fullPlay, all []uint64) []uint64 {
			p.once[all[len(all)-6]], p.late[all[len(all)-6]] = 2, 19
			return nil
		}, 0},
		{"the newest copy is left out once", func(p *fullPlay, all []uint64) []uint64 {
			p.once[all[len(all)-1]] = 1
			return nil
		}, 0},
		{"a copy is not there", func(p *fullPlay, all []uint64) []uint64 {
			p.holes[all[len(all)-6]] = true
			return all[len(all)-6 : len(all)-5]
		}, 1},
		{"a copy cannot be read", func(p *fullPlay, all []uint64) []uint64 {
			p.unread[all[len(all)-6]] = true
			return all[len(all)-6 : len(all)-5]
		}, 1},
		{"a copy is not there, and the list lacks the one before", func(p *fullPlay, all []uint64) []uint64 {
			p.holes[all[len(all)-6]] = true
			p.rows[fullPlayMissing] = slices.Delete(p.names(fullPlayMissing), 6, 7)
			return all[len(all)-6 : len(all)-5]
		}, 1},
		{"the newest copy is not there, and the list lacks the one before", func(p *fullPlay, all []uint64) []uint64 {
			p.holes[all[len(all)-1]] = true
			p.rows[fullPlayMissing] = slices.Delete(p.names(fullPlayMissing), 1, 2)
			return all[len(all)-1:]
		}, 1},
		{"the oldest copy is not there", func(p *fullPlay, all []uint64) []uint64 {
			p.holes[all[0]] = true
			return all[:1]
		}, 1},
		{"the oldest copies have ended", func(p *fullPlay, all []uint64) []uint64 {
			p.first = all[10] - 1
			p.alone(fullPlayMissing + 1)
			return all[:10]
		}, 0},
	} {
		for _, size := range []struct{ each, apart int }{{60, 0}, {2000, 0}, {30, fullOldAhead + 100}} {
			t.Run(fmt.Sprintf("%s, %d copies each, %d apart", row.name, size.each, size.apart), func(t *testing.T) {
				p := fullPlayFew(t, size.each, size.apart)
				lost := row.change(p, slices.Clone(p.numbers[fullPlayMissing]))
				p.play(fullPlayWithin)
				if !slices.Equal(p.lost[fullPlayMissing], lost) || len(p.lost) != min(1, len(lost)) {
					t.Errorf("the session is told that %v are lost, want %v, and %d sessions are told of a loss", p.lost[fullPlayMissing], lost, len(p.lost))
				}
				if len(p.alerts) != row.alerts || len(p.beside[fullPlayMissing]) != 0 {
					t.Errorf("%d alerts, want %d, and %v stand beside the chain: %v", len(p.alerts), row.alerts, p.beside[fullPlayMissing], p.alerts)
				}
			})
		}
	}
}

func TestFullPlayBeside(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		behind int
		listed bool
	}{
		{"not on the list", 20, false},
		{"on the list", 20, true},
		{"the last one before the newest", 1, true},
	} {
		for _, each := range []int{fullOldPage - 1, 60, 2000} {
			t.Run(fmt.Sprintf("%s, %d copies each", row.name, each), func(t *testing.T) {
				p := fullPlayFew(t, each, 0)
				stray := p.store(fullPlayMissing, true)
				for range row.behind {
					for session := range p.numbers {
						p.store(session, false)
					}
				}
				if row.listed {
					names := p.names(fullPlayMissing)
					p.rows[fullPlayMissing] = slices.Insert(names, row.behind, stray)
				}
				p.play(fullPlayWithin)
				if got := p.beside[fullPlayMissing]; !slices.Equal(got, []uint64{stray}) || len(p.alerts) != 1 || len(p.lost) != 0 {
					t.Errorf("the session is told of %v beside its chain, want %d, with one alert: %v; %d sessions are told of another loss", got, stray, p.alerts, len(p.lost))
				}
			})
		}
	}
}

func TestFullPlayCut(t *testing.T) {
	t.Parallel()
	for _, cut := range []int{1, 2, 3, 7} {
		t.Run(fmt.Sprintf("%d copies", cut), func(t *testing.T) {
			p := newFullPlay(t, 0, 10)
			for range cut {
				p.store(fullPlayMissing, false)
			}
			p.deal(5000, 2)
			for range 30 {
				p.store(fullPlayMissing, false)
				p.deal(100, 2)
			}
			p.first = 2000
			lost := p.numbers[fullPlayMissing][:cut]
			p.alone(fullPlayMissing + 1)
			p.play(10 * time.Second)
			if !slices.Equal(p.lost[fullPlayMissing], lost) || p.gaps[fullPlayMissing] != 1 || p.got[fullPlayMissing] != cut+30 || len(p.alerts) != 0 {
				t.Errorf("the session is told %d times that %v are lost, want once and %v, and has %d copies: %v", p.gaps[fullPlayMissing], p.lost[fullPlayMissing], lost, p.got[fullPlayMissing], p.alerts)
			}
		})
	}
}

func TestFullPlayEnded(t *testing.T) {
	t.Parallel()
	p := newFullPlay(t, 0, 10)
	for range 5 {
		p.store(fullPlayMissing, false)
	}
	p.deal(5000, 2)
	p.first = 2000
	p.alone(fullPlayMissing + 1)
	p.play(10 * time.Second)
	if want := p.numbers[fullPlayMissing]; !slices.Equal(p.lost[fullPlayMissing], want) || len(p.alerts) != 0 || p.waits[fullPlayMissing] > 1 {
		t.Errorf("the session is told that %v are lost, want %v, after %d waits: %v", p.lost[fullPlayMissing], want, p.waits[fullPlayMissing], p.alerts)
	}
	if p.gaps[fullPlayMissing] != 1 {
		t.Errorf("the session is told of its loss %d times, want once", p.gaps[fullPlayMissing])
	}
}

func TestFullPlayNewest(t *testing.T) {
	t.Parallel()
	const above, other = 1, 2
	p := fullPlayFew(t, 300, 0)
	last := uint64(len(p.own)) - 1
	p.rows[above] = append([]uint64{last + 1000}, p.names(above)...)
	p.rows[other] = append([]uint64{last}, p.names(other)...)
	p.rowed[above], p.rowed[other] = p.clock(), p.clock()
	p.stuck[above], p.stuck[other] = true, true
	for session := 5; session < 10; session++ {
		p.asksAt[session] = 20 * time.Second
	}
	if took := p.play(time.Minute); took > 20*time.Second {
		t.Errorf("the other sessions wait for %s", took)
	}
	told := func(session int) (count int) {
		for _, alert := range p.alerts {
			if strings.HasPrefix(alert, playSID(session)+":") {
				count++
			}
		}
		return count
	}
	for p.now < 50*time.Second {
		p.step()
	}
	if told(above) != 0 || told(other) != 1 {
		t.Errorf("before the row is a minute old there are %d alerts for a number above the last one and %d for another session's, want 0 and 1", told(above), told(other))
	}
	ways := p.mail.Stats().Ways
	for p.now < 5*time.Minute {
		p.step()
	}
	for _, session := range []int{above, other} {
		if told(session) != 1 || len(p.lost[session]) != 0 || p.waits[session] < 8 || p.asksAt[session] == fullPlayNever {
			t.Errorf("%s has %d alerts, is told that %v are lost and gets %d waits", playSID(session), told(session), p.lost[session], p.waits[session])
		}
	}
	if p.mail.Stats().Ways != ways {
		t.Errorf("the reader begins %d ways up for nobody but these two", p.mail.Stats().Ways-ways)
	}
}

func TestFullPlayMute(t *testing.T) {
	t.Parallel()
	const mute, damaged = 1, 2
	for name, at := range map[string]int{"in the middle": 150, "the newest one": 299} {
		t.Run(name, func(t *testing.T) {
			p := fullPlayFew(t, 300, 0)
			never, hole := p.numbers[mute][at], p.numbers[damaged][150]
			p.holes[never], p.mute[never], p.holes[hole] = true, true, true
			p.stuck[mute] = true
			for session := 5; session < 10; session++ {
				p.asksAt[session] = 20 * time.Second
			}
			p.play(fullPlayWithin)
			for session := 5; session < 10; session++ {
				if took := p.done[session] - p.came[session]; took > 10*time.Second {
					t.Errorf("a session that comes later waits for %s", took)
				}
			}
			if want := []uint64{hole}; !slices.Equal(p.lost[damaged], want) || len(p.alerts) != 1 {
				t.Errorf("the session with a damaged copy is told that %v are lost, want %v, with one alert: %v", p.lost[damaged], want, p.alerts)
			}
			for p.now < 4*time.Minute {
				p.step()
			}
			if len(p.lost[mute]) != 0 || p.got[mute] != at-1 || len(p.alerts) != 2 || !strings.Contains(p.alerts[1], fmt.Sprintf("copy %d is asked for", never)) {
				t.Errorf("the session of the number without an answer has %d copies, want the %d whose place in the chain is known, and is told that %v are lost: %v", p.got[mute], at-1, p.lost[mute], p.alerts)
			}
		})
	}
}

func TestFullPlayAlone(t *testing.T) {
	t.Parallel()
	p := newFullPlay(t, 0, 5000)
	p.deal(200_000, 0)
	for session := range p.asksAt {
		p.asksAt[session] = 40*time.Second + time.Duration(session)*20*time.Second/5000
	}
	p.asksAt[1] = 0
	p.play(fullPlayWithin)
	if p.done[1] > 7*time.Second {
		t.Errorf("a session that comes alone has its copies after %s", p.done[1])
	}
	first := fullPlayNever
	for _, done := range p.done[2:] {
		first = min(first, done)
	}
	if first < 54*time.Second || first > 62*time.Second {
		t.Errorf("of the many that come from 40 s on the first one has its copies at %s", first)
	}
}

func TestFullPlayJoins(t *testing.T) {
	t.Parallel()
	p := newFullPlay(t, 0, 4)
	p.store(1, false)
	p.deal(50_000, 3)
	p.store(2, false)
	p.deal(50_000, 3)
	p.store(1, false)
	far := p.numbers[1][1]
	p.alone(2)
	p.asksAt[2] = time.Minute
	p.meanwhile = func(work Work[fullText]) {
		if work.From == far {
			p.asksAt[2] = fullPlayNever
			p.ask(2)
		}
	}
	p.play(2 * time.Minute)
	if p.done[2] > time.Second || p.made != 3 || p.read != 3 || p.gets != 0 {
		t.Errorf("the session has its copy at %s; the consumer was brought to %d numbers and read %d copies, and the leader was asked for %d", p.done[2], p.made, p.read, p.gets)
	}
}

func TestFullPlayFar(t *testing.T) {
	t.Parallel()
	const far, copies = 1, 5000
	for _, row := range []struct {
		name string
		come time.Duration
	}{
		{"with all others", 0},
		{"while others keep coming", 30 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newFullPlay(t, 4*fullPlayGiB, 2170)
			before, nearCopies := 68*fullPlayHour, fullPlayHour/2
			own := copies - nearCopies/2170
			p.own, p.before = slices.Grow(p.own, before+nearCopies), slices.Grow(p.before, before+nearCopies)
			for i := range before {
				if i%(before/own) == 0 {
					p.store(far, false)
				} else {
					p.fill(1)
				}
			}
			p.deal(nearCopies, 0)
			p.atOnce()
			for i := range int(row.come / (5 * time.Second)) {
				p.asksAt[far+1+i] = time.Duration(i+1) * 5 * time.Second
			}
			p.longer[far] = time.Hour
			longest := p.play(fullPlayWithin)
			t.Logf("each near session has its copies at most %.0f s after its return, and the far one %.0f s after its own; %d ways up", longest.Seconds(), (p.done[far] - p.came[far]).Seconds(), p.mail.Stats().Ways)
			t.Log(p.spent())
			for _, page := range p.pages[far] {
				if page.at >= p.came[far]+fullFarWaits && page.at < row.come && !page.nearWaiting {
					t.Errorf("the far session gets a page at %s without near work waiting", page.at)
				}
			}
			for last := p.came[far] + fullFarWaits; last < row.come; {
				next := row.come
				for _, page := range p.pages[far] {
					if page.at > last {
						next = min(next, page.at)
					}
				}
				if next-last > 2*time.Minute {
					t.Errorf("the far session gets no page from %s to %s, while near ones come", last, next)
				}
				last = next
			}
			if p.gets != 0 || len(p.lost) != 0 || len(p.alerts) != 0 {
				t.Errorf("the leader is asked for %d copies, %d sessions are told of a loss, and the alerts are %v", p.gets, len(p.lost), p.alerts)
			}
		})
	}
}

func TestFullPlayNear(t *testing.T) {
	t.Parallel()
	m := New[fullText](0, 1, fullOldAhead, 100, playWait, func(sid, what string) { t.Errorf("%s: %s", sid, what) })
	m.SetMailbox("first")
	now := time.Unix(1_000_000, 0)
	for _, row := range []struct {
		session int
		after   uint64
		listed  []uint64
		last    uint64
		near    bool
	}{
		{4, 0, []uint64{50, 0}, 99, true},
		{1, 890, []uint64{901, 890}, 1000, true},
		{2, 890, []uint64{900, 890}, 1000, false},
		{3, 890, []uint64{950, 901}, 1000, false},
		{1, 890, []uint64{901, 890}, 2000, true},
		{2, 890, []uint64{900, 890}, 2000, false},
	} {
		m.Ask(now, row.session, Request{SID: fmt.Sprint(row.session), After: row.after, Listed: row.listed[:1], Whole: row.listed[1] <= row.after, Old: math.MaxUint64, Last: row.last, Mailbox: "first"}, func(Answer[fullText]) {})
		if near := m.sessions[row.session].near; near != row.near {
			t.Errorf("session %d behind copy %d is near: %t, in a mailbox that ends with %d", row.session, row.after, near, row.last)
		}
	}
	m.distrusts(m.sessions[1])
	if m.sessions[1].near {
		t.Error("a session whose row is wrong is near, and it needs all from copy 891 on in a mailbox that ends with 2000")
	}
}

func TestFullPlayChanges(t *testing.T) {
	t.Parallel()
	const quiet, away, near = 1, 2, 3
	for _, row := range []struct {
		name string

		copies, holes int
	}{
		{"the list lacks a copy", 30, 0},
		{"the list lacks a copy, and the next one is not there", 30, 1},
		{"the list lacks a copy, and the two behind it, the newest ones, are not there", 3, 2},
	} {
		for _, under := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a far way is under way %t", row.name, under), func(t *testing.T) {
				p := newFullPlay(t, 0, 5)
				p.fits, p.mail.within = false, 20_000
				p.store(away, false)
				for i := range 600 {
					if i == 400 {
						p.store(quiet, false)
					}
					p.store(away, false)
					p.fill(1500)
				}
				for i := range 30 {
					if i < row.copies {
						p.store(quiet, false)
					}
					p.store(near, false)
				}
				p.place[quiet], p.numbers[quiet] = p.numbers[quiet][0], p.numbers[quiet][1:]
				copies := p.numbers[quiet]
				lost := slices.Clone(copies[1 : 1+row.holes])
				for _, number := range lost {
					p.holes[number] = true
				}
				p.rows[quiet] = slices.DeleteFunc(p.names(quiet), func(number uint64) bool { return number == copies[0] })
				p.alone(near + 1)
				p.asksAt[quiet], p.asksAt[near] = 10*time.Second, 10*time.Second
				p.longer[away] = 10 * time.Minute
				if !under {
					p.asksAt[away] = fullPlayNever
				}
				p.play(fullPlayWithin)
				if !slices.Equal(p.lost[quiet], lost) || len(p.lost) != min(1, len(lost)) || len(p.alerts) != min(1, len(lost)) {
					t.Errorf("the session is told that %v are lost, want %v: %v", p.lost[quiet], lost, p.alerts)
				}
				if row.holes == 0 && p.mail.Stats().Ways != 2 {
					t.Errorf("the reader begins %d ways up, want one for the near ones and one for the far ones", p.mail.Stats().Ways)
				}
			})
		}
	}
}

func TestFullPlayBehind(t *testing.T) {
	t.Parallel()
	t.Run("short server tail is retried", func(t *testing.T) {
		p := newFullPlay(t, 0, 2)
		for range 10 {
			p.store(1, false)
		}
		ends := 0
		p.lacks = func() uint64 {
			ends++
			if ends == 1 {
				return 5
			}
			return 0
		}
		p.ask(1)
		p.goesUp()
		if p.feed.stands || p.feed.shorts != 1 || p.mail.Stats().Position != 6 {
			t.Fatalf("after a short server tail the consumer stands: %t, retries %d and reading position %d; want a new consumer, one retry and position 6", p.feed.stands, p.feed.shorts, p.mail.Stats().Position)
		}
		if w := p.mail.sessions[1]; w == nil || w.distrusts {
			t.Fatal("the lagging server invalidated a correct row")
		}
		p.play(time.Second)
		if p.got[1] != 10 || p.gets != 0 || len(p.lost) != 0 || len(p.alerts) != 0 || p.feed.shorts != 0 {
			t.Fatalf("after retry: %d copies, %d lookups, %d losses, alerts %v, retries %d", p.got[1], p.gets, len(p.lost), p.alerts, p.feed.shorts)
		}
	})
	const missed = fullPlayHour / 2
	for _, row := range []struct {
		name  string
		store func(p *fullPlay)
	}{
		{"an hour", func(p *fullPlay) { p.deal(fullPlayHour, 0) }},
		{"an hour, and one session in twenty was quiet for long before", fullPlayQuiet},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newFullPlay(t, 4*fullPlayGiB, fullPlaySessions)
			row.store(p)
			p.atOnce()
			server := rand.New(rand.NewPCG(1, 7))
			p.lacks = func() uint64 {
				if server.IntN(3) == 0 {
					return missed
				}
				return 0
			}
			longest := p.play(fullPlayWithin)
			t.Logf("each session has its copies at most %.0f s after its return; %d ways up", longest.Seconds(), p.mail.Stats().Ways)
			t.Log(p.spent())
			if p.gets != 0 || len(p.lost) != 0 || len(p.alerts) != 0 {
				t.Errorf("the leader is asked for %d copies, %d sessions are told of a loss, and the alerts are %v", p.gets, len(p.lost), p.alerts)
			}
		})
	}
}

func fullPlayQuiet(p *fullPlay) {
	quiet := func(session int) bool { return session%20 == 7 }
	for session := range p.numbers {
		if quiet(session) {
			p.store(session, false)
		}
	}
	p.fill(17_000_000)
	for session := range p.numbers {
		if !quiet(session) {
			p.store(session, false)
		}
	}
	for i := range fullPlayHour {
		session := p.random.IntN(fullPlaySessions)
		for quiet(session) {
			session = p.random.IntN(fullPlaySessions)
		}
		p.store(session, false)
		if late := 7 + 20*((i/200)%(fullPlaySessions/20)); i > fullPlayHour*2/5 && i%200 == 0 && len(p.numbers[late]) < 3 {
			p.store(late, false)
		}
	}
	for session, all := range p.numbers {
		if quiet(session) && len(all) < 2 {
			p.store(session, false)
			all = p.numbers[session]
		}
		p.place[session], p.numbers[session] = all[0], all[1:]
	}
}

func TestFullPlayRoom(t *testing.T) {
	t.Parallel()
	const most = 300
	p := newFullPlay(t, most, 50)
	for session := range p.numbers {
		for range fullOldPage {
			p.store(session, false)
		}
	}
	if took := p.play(time.Minute); took > 10*time.Second || p.held > most {
		t.Errorf("the last session waits for %s, and the reader holds %d copies, want at most %d", took, p.held, most)
	}
}

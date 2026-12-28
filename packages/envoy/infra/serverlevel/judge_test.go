package serverlevel

import (
	"context"
	"math/bits"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
)

// numbers are the numbers of a store's messages that a server holds, number n as bit n-1.
type numbers uint

func (s numbers) has(n uint64) bool { return s>>(n-1)&1 == 1 }

// above is the lowest number of s above n, or 0.
func (s numbers) above(n uint64) uint64 {
	if rest := s >> n; rest != 0 {
		return n + uint64(bits.TrailingZeros(uint(rest))) + 1
	}
	return 0
}

// copy is what nats-server says of a copy that holds s in a store whose last number is last: an
// empty one has its first number above its last.
func (s numbers) copy(last uint64) Copy {
	first := s.above(0)
	if first == 0 {
		first = last + 1
	}
	return Copy{First: first, Last: last, Messages: uint64(bits.OnesCount(uint(s)))}
}

var (
	exhaustiveStore   = Store{Account: "$G", Name: "A"}
	exhaustiveServers = []string{"s0", "s1", "s2"}
)

// still is a window in which three servers hold the same at both ends of a minute, the last of them
// started after the two others.
func still(last uint64, like held, holds ...numbers) []round {
	began := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	r := round{began: began, ended: began}
	for i, s := range holds {
		one := like
		one.Copy = s.copy(last)
		started := began.Add(-time.Hour)
		if i == 2 {
			started = began.Add(-time.Minute)
		}
		r.read = append(r.read, reading{server: exhaustiveServers[i], started: started, copies: map[Store]held{exhaustiveStore: one}})
	}
	later := r
	later.began, later.ended = began.Add(Window), began.Add(Window)
	return []round{r, later}
}

// who are the servers that v names behind, each as server and other.
func who(v verdict) [][2]string {
	var out [][2]string
	for _, behind := range v.behind[exhaustiveStore] {
		out = append(out, [2]string{behind.Server, behind.Than})
	}
	return out
}

// For every way in which three servers can hold four messages, and every choice of the messages
// that one server alone holds: with those named, the judgement is that of the same servers had the
// named messages never been there. So a named leftover excuses itself, and every other difference
// that the measure shows still shows. Without the holder's next number no more passes.
func TestTheJudgementWithLeftoversIsThatOfTheStoreWithoutThem(t *testing.T) {
	const last = 4
	judged, level := 0, 0
	for holds := range numbers(1 << (3 * last)) {
		copies := []numbers{holds & 15, holds >> 4 & 15, holds >> 8 & 15}
		alone := (copies[0] ^ copies[1] ^ copies[2]) &^ (copies[0] & copies[1] & copies[2])
		for leftovers := range numbers(1 << last) {
			if leftovers&^alone != 0 {
				continue
			}
			var asked, unasked []Named
			for n := uint64(1); n <= last; n++ {
				if !leftovers.has(n) {
					continue
				}
				named := Named{Leftover: Leftover{Store: exhaustiveStore, Number: n}, Holds: map[string]bool{}}
				for i, s := range copies {
					named.Holds[exhaustiveServers[i]] = s.has(n)
				}
				unasked = append(unasked, named)
				for _, s := range copies {
					if s.has(n) {
						named.Next = s.above(n)
					}
				}
				asked = append(asked, named)
			}
			judgeWith := func(named []Named, holds ...numbers) verdict {
				accepted, err := Accept(exhaustiveServers, named)
				require.NoError(t, err)
				return judge(still(last, held{}, holds...), []Store{exhaustiveStore}, accepted, nil)
			}
			want := judgeWith(nil, copies[0]&^leftovers, copies[1]&^leftovers, copies[2]&^leftovers)
			require.Equal(t, who(want), who(judgeWith(asked, copies...)), "servers %04b, leftovers %04b", copies, leftovers)
			if len(judgeWith(unasked, copies...).level) > 0 {
				require.NotEmpty(t, want.level, "servers %04b, leftovers %04b with no next number", copies, leftovers)
			}
			judged++
			level += len(want.level)
		}
	}
	require.Greater(t, judged, 1<<(3*last))
	require.Greater(t, level, 0)
}

// Two servers hold the same messages, some of them past their end, and the third started again
// alone: it dropped all of those, and can lack more. It is level exactly where it lacks nothing
// else, for every such store of five messages.
func TestTheAgeRuleExcusesExactlyTheMessagesPastTheirEnd(t *testing.T) {
	const last = 5
	now := time.Now()
	for _, row := range []struct {
		name string
		like held
		// end is a message past its end, and whether ended can be past theirs in a store of all.
		end   Message
		could func(all, ended numbers) bool
		// level is whether ended explains the drop, once the third server lacks nothing else.
		level func(kept, ended numbers) bool
	}{
		{
			name: "past max_age", like: held{maxAge: time.Hour}, end: Message{Stored: now.Add(-2 * time.Hour)},
			could: func(all, ended numbers) bool {
				young := (all &^ ended).above(0)
				return young == 0 || ended>>(young-1) == 0
			},
			level: func(numbers, numbers) bool { return true },
		},
		{
			name: "past their own life", like: held{ownLives: true}, end: Message{Stored: now.Add(-2 * time.Hour), Life: time.Hour},
			could: func(numbers, numbers) bool { return true },
			// The question is only about the front of the copy.
			level: func(kept, ended numbers) bool { return kept.above(0) == 0 || ended>>(kept.above(0)-1) == 0 },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			excused := 0
			for all := range numbers(1 << last) {
				for ended := range numbers(1 << last) {
					if ended&^all != 0 || !row.could(all, ended) {
						continue
					}
					c := Comparison{Clock: clock.Real(), LastBelow: func(_ context.Context, _ Store, below uint64) (Message, error) {
						for n := below - 1; n > 0; n-- {
							if all.has(n) {
								m := Message{Number: n, Stored: now}
								if ended.has(n) {
									m.Stored, m.Life = row.end.Stored, row.end.Life
								}
								return m, nil
							}
						}
						return Message{}, nil
					}}
					for holds := range numbers(1 << last) {
						if holds&^(all&^ended) != 0 {
							continue
						}
						window, stores := still(last, row.like, all, all, holds), []Store{exhaustiveStore}
						v := judge(window, stores, Leftovers{}, nil)
						v = judge(window, stores, Leftovers{}, c.answers(t.Context(), v.questions))
						want := holds == all&^ended && row.level(holds, ended)
						require.Equal(t, want, len(v.level) > 0, "others %05b, past their end %05b, the third %05b", all, ended, holds)
						if want && ended != 0 {
							excused++
						}
					}
				}
			}
			require.Greater(t, excused, 0)
		})
	}
}

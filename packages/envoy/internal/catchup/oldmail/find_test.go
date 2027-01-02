package oldmail

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAServerLacksACopyOnlyWhereItLedBeforeAndAfterTheAnswer(t *testing.T) {
	t.Parallel()
	const wanted = 5
	nobodyHas := func(f *fake) {
		for _, name := range all {
			f.lacks[name] = []uint64{wanted}
		}
	}
	onPullAt := func(f *fake, server string, then func()) {
		f.before = func(call string) {
			if call == "pull" && f.leader == server {
				then()
			}
		}
	}
	for _, row := range []struct {
		name    string
		plant   func(f *fake)
		copied  bool
		damaged bool
		without int
		silent  error
	}{
		{"all_three_lack_it", nobodyHas, false, false, 3, nil},
		{"the_last_one_asked_has_it", func(f *fake) { nobodyHas(f); delete(f.lacks, "c") }, true, false, 2, nil},
		{"the_leader_has_it", func(f *fake) { nobodyHas(f); delete(f.lacks, "a") }, true, false, 0, nil},
		{"one_has_it_damaged", func(f *fake) { nobodyHas(f); delete(f.lacks, "b"); f.spoiled["b"] = []uint64{wanted} }, false, true, 3, nil},
		{"one_has_it_damaged_and_one_whole", func(f *fake) { f.spoiled["a"] = []uint64{wanted} }, true, true, 1, nil},

		{"another_server_leads_at_the_answer", func(f *fake) {
			nobodyHas(f)
			onPullAt(f, "b", func() { f.leader, f.since = "c", time.Now() })
		}, false, false, 2, nil},
		{"the_same_server_has_begun_to_lead_anew", func(f *fake) {
			nobodyHas(f)
			onPullAt(f, "b", func() { f.since = f.since.Add(time.Millisecond) })
		}, false, false, 2, nil},
		{"no_answer_says_since_when_it_leads", func(f *fake) { nobodyHas(f); f.undated = true }, false, false, 0, errLeadStays},
		{"the_lead_goes_to_another_one", func(f *fake) {
			nobodyHas(f)
			f.before = func(call string) {
				if call == "info" && f.leader == "b" {
					f.moves("c")
				}
			}
		}, false, false, 2, nil},
		{"one_is_away", func(f *fake) { nobodyHas(f); f.away = []string{"b"} }, false, false, 2, nil},
		{"one_server_alone_says_no_time", func(f *fake) { nobodyHas(f); f.names, f.undated = all[:1], true }, false, false, 1, nil},
		{"no_higher_number_comes", func(f *fake) {
			nobodyHas(f)
			for _, name := range all {
				f.lacks[name] = []uint64{wanted, 8}
			}
		}, false, false, 0, nil},
		{"the_answer_is_not_the_first_after_the_reset", func(f *fake) { nobodyHas(f); f.jumps[8] = 1 }, false, false, 0, nil},
		{"a_damaged_one_is_not_the_first_after_the_reset", func(f *fake) {
			for _, name := range all {
				f.spoiled[name] = []uint64{wanted}
			}
			f.jumps[wanted] = 1
		}, false, false, 0, nil},

		{"one_has_no_word", func(f *fake) {
			nobodyHas(f)
			f.fails = func(call string) error {
				if f.leader == "b" && strings.HasPrefix(call, "reset") {
					return errDown
				}
				return nil
			}
		}, false, false, 2, nil},
		{"none_has_a_word", func(f *fake) {
			f.fails = func(call string) error {
				if strings.HasPrefix(call, "reset") {
					return errDown
				}
				return nil
			}
		}, false, false, 0, errDown},
		{"the_consumer_is_not_there", func(f *fake) { f.fails = func(string) error { return errNoConsumer } }, false, false, 0, errNoConsumer},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				f := newFake(t, 8)
				f.holds(reader, 3, wanted, 8)
				row.plant(f)
				found, servers, err := finder{clock: clock.Real(), wire: f}.finds(t.Context(), []uint64{wanted})
				if row.silent != nil {
					require.ErrorIs(t, err, row.silent)
					return
				}
				require.NoError(t, err)
				require.Equal(t, len(f.names), servers)
				require.Len(t, found, 1)
				require.Equal(t, row.copied, found[0].copied != nil)
				require.Equal(t, row.damaged, found[0].damaged != nil)
				require.Equal(t, row.without, found[0].without)
			})
		})
	}
}

func TestOneQuestionAsksEachServerForEachNumberThatIsStillOpen(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		f := newFake(t, 9)
		f.holds(reader, 2, 4, 6, 9)
		f.lacks["a"], f.lacks["b"], f.lacks["c"] = []uint64{4, 6}, []uint64{4}, []uint64{4}
		found, _, err := finder{clock: clock.Real(), wire: f}.finds(t.Context(), []uint64{2, 4, 6})
		require.NoError(t, err)
		require.EqualValues(t, 2, found[0].copied.number)
		require.Equal(t, shown{without: len(all)}, found[1])
		require.EqualValues(t, 6, found[2].copied.number)
		resets := slices.DeleteFunc(slices.Clone(f.calls), func(call string) bool { return !strings.HasPrefix(call, "reset") })
		require.Equal(t, []string{"reset 2 at a", "reset 4 at a", "reset 6 at a", "reset 4 at b", "reset 6 at b", "reset 4 at c"}, resets)
	})
}

func TestAQuestionLosesOnlyWhatAServerHasNothingFor(t *testing.T) {
	t.Parallel()
	numbers := func(first, last uint64) (run []uint64) {
		for seq := last; seq >= first; seq-- {
			run = append(run, seq)
		}
		return run
	}
	for _, row := range []struct {
		name   string
		plant  func(f *fake)
		within time.Duration
		here   []uint64
		nobody []uint64
		open   []uint64
	}{
		{"one_number_above_the_end", func(f *fake) { f.holds(reader, 150) }, 3 * time.Second, nil, numbers(1, 99), []uint64{180}},
		{"ten_numbers_above_the_end", func(f *fake) { f.holds(reader, 150) }, 3 * time.Second, nil, numbers(1, 90), numbers(180, 189)},
		{"the_second_server_ends_early_and_the_third_has_the_copy", func(f *fake) {
			f.holds(reader, 50, 60)
			f.lacks["a"], f.lacks["b"] = []uint64{50}, []uint64{50, 60}
		}, 3 * time.Second, []uint64{50}, nil, []uint64{55}},
		{"the_others_say_nothing_until_the_asker_goes", func(f *fake) {
			f.holds(reader, 2, 9)
			f.mute, f.slow = []string{"b", "c"}, 100*time.Millisecond
		}, time.Second, []uint64{2}, nil, []uint64{4}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				f := newFake(t, 200)
				row.plant(f)
				r := f.runs()
				want := map[uint64]chains.Found{}
				var wanted []chains.Wanted
				for found, seqs := range map[chains.Found][]uint64{chains.Here: row.here, chains.Nowhere: row.nobody, chains.NoAnswer: row.open} {
					for _, seq := range seqs {
						want[seq], wanted = found, append(wanted, chains.Wanted{Session: reader, Seq: seq})
					}
				}
				slices.SortFunc(wanted, func(a, b chains.Wanted) int { return int(b.Seq) - int(a.Seq) })
				ctx, cancel := context.WithTimeout(t.Context(), row.within)
				defer cancel()
				read, err := r.Entries(ctx, f.at, wanted)
				require.NoError(t, err)
				got := map[uint64]chains.Found{}
				for i, each := range read {
					got[wanted[i].Seq] = each.Found
				}
				require.Equal(t, want, got)
			})
		})
	}
}

func TestTheReaderSaysOfEachNumberWhatTheServersHave(t *testing.T) {
	t.Parallel()
	wanted := []chains.Wanted{{Session: reader, Seq: 2}, {Session: reader, Seq: 4}, {Session: reader, Seq: 5}, {Session: reader, Seq: 6}}
	for _, row := range []struct {
		name  string
		plant func(f *fake)
		want  []chains.Found
	}{
		{"with_all_three", func(*fake) {}, []chains.Found{chains.Here, chains.Nowhere, chains.Foreign, chains.Unread}},
		{"with_one_away", func(f *fake) { f.away = []string{"c"} }, []chains.Found{chains.Here, chains.NoAnswer, chains.Foreign, chains.NoAnswer}},
		{"with_a_fourth_away", func(f *fake) { f.names, f.away = []string{"a", "b", "c", "d"}, []string{"d"} }, []chains.Found{chains.Here, chains.NoAnswer, chains.Foreign, chains.NoAnswer}},
		{"with_the_consumer_on_two", func(f *fake) { f.names = all[:2] }, []chains.Found{chains.Here, chains.NoAnswer, chains.Foreign, chains.NoAnswer}},
		{"with_the_consumer_on_one_of_three", func(f *fake) { f.names, f.undated = all[:1], true }, []chains.Found{chains.Here, chains.NoAnswer, chains.Foreign, chains.NoAnswer}},
		{"with_the_only_server", func(f *fake) { f.names, f.undated, f.at.Info.Config.Replicas = all[:1], true, 1 }, []chains.Found{chains.Here, chains.Nowhere, chains.Foreign, chains.Unread}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				f := newFake(t, 9)
				f.holds(reader, 2, 4, 6, 9)
				f.holds(other, 5)
				for _, name := range all {
					f.lacks[name], f.spoiled[name] = []uint64{4}, []uint64{6}
				}
				row.plant(f)
				r := f.runs()
				read, err := r.Entries(t.Context(), f.at, wanted)
				require.NoError(t, err)
				var found []chains.Found
				for i, each := range read {
					found = append(found, each.Found)
					if each.Found == chains.Here {
						require.Equal(t, wanted[i].Seq, each.Entry.Seq)
						require.NotNil(t, each.Entry.Body)
					} else {
						require.Zero(t, each.Entry)
					}
				}
				require.Equal(t, row.want, found)
				entry, one, err := r.Entry(t.Context(), f.at, reader, 2)
				require.NoError(t, err)
				require.Equal(t, chains.Here, one)
				require.EqualValues(t, 2, entry.Seq)
			})
		})
	}

	t.Run("not_of_other_mailboxes", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			f := newFake(t, 9)
			f.holds(reader, 2)
			r := f.runs()
			asked := f.at
			asked.Name = mailWas
			_, err := r.Entries(t.Context(), asked, wanted[:1])
			require.ErrorIs(t, err, errNoAnswer)
		})
	})
}

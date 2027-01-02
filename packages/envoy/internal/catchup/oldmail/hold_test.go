package oldmail

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestTheReaderBringsAllThatASessionLacks(t *testing.T) {
	t.Parallel()
	numbers := []uint64{3, 5, 8, 11}
	for _, row := range []struct {
		name    string
		plant   func(f *fake)
		lookups bool
		after   uint64
		lost    chains.Lost
		want    []uint64
	}{
		{"as_it_stands", func(*fake) {}, false, 0, chains.Lost{First: 1}, numbers},
		{"the_first_try_skips_a_delivery_number", func(f *fake) {
			f.lacks["a"], f.jumps[11] = []uint64{8}, 1
			f.before = func(call string) {
				if call == "reset 6" {
					delete(f.lacks, "a")
					delete(f.jumps, 11)
				}
			}
		}, false, 0, chains.Lost{First: 1}, numbers},
		{"the_leader_stops_short_of_the_end", func(f *fake) { f.lacks["a"] = []uint64{8, 11, 12, 90} }, false, 0, chains.Lost{First: 1}, numbers},
		{"the_leader_has_nothing_of_the_stretch", func(f *fake) { f.lacks["a"] = []uint64{3, 4, 5, 8, 11, 12, 90} }, false, 0, chains.Lost{First: 1}, numbers},
		{"only_the_third_server_has_the_stretch", func(f *fake) {
			f.lacks["a"] = []uint64{3, 4, 5, 8, 11, 12, 90}
			f.lacks["b"] = f.lacks["a"]
		}, false, 0, chains.Lost{First: 1}, numbers},
		{"the_last_server_by_name_leads_and_only_the_first_has_the_stretch", func(f *fake) {
			f.lacks["b"] = []uint64{3, 4, 5, 8, 11, 12, 90}
			f.lacks["c"] = f.lacks["b"]
			f.moves("c")
		}, false, 0, chains.Lost{First: 1}, numbers},
		{"the_consumers_leader_lacks_one", func(f *fake) {
			f.lacks["b"] = []uint64{5}
			f.moves("b")
		}, true, 0, chains.Lost{First: 1}, numbers},
		{"the_mailboxes_leader_lacks_one", func(f *fake) { f.lacks["a"] = []uint64{5} }, true, 0, chains.Lost{First: 1}, numbers},
		{"the_mailboxes_leader_has_one_damaged", func(f *fake) { f.spoiled["a"] = []uint64{5} }, true, 0, chains.Lost{First: 1}, numbers},
		{"the_mailboxes_leader_has_one_with_a_broken_header", func(f *fake) { f.spoiled["a"], f.broken = []uint64{5}, true }, true, 0, chains.Lost{First: 1}, numbers},
		{"no_server_has_one", func(f *fake) {
			for _, name := range all {
				f.lacks[name] = []uint64{5}
			}
		}, true, 3, chains.Lost{First: 1, Gone: 5}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				f := newFake(t, 100)
				f.holds(reader, numbers...)
				f.holds(other, 4, 12, 90)
				row.plant(f)
				r := f.runs()
				got := r.gets(reader, row.after, numbers[slices.Index(numbers, row.after)+1:]...)
				require.Equal(t, row.want, numbersOf(got))
				require.Equal(t, row.lost, got.Lost)
				for _, each := range got.Entries {
					require.NotNil(t, each.Body)
				}
				f.mu.Lock()
				require.Equal(t, row.lookups, f.lookups != 0, "%d numbers were read one by one", f.lookups)
				f.mu.Unlock()
				require.Empty(t, f.heardSilence())
			})
		})
	}
}

func TestSessionsThatAskAtOneTimeShareOneWay(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		f := newFake(t, 100)
		f.holds(reader, 3, 5, 8)
		f.holds(other, 4, 6, 9)
		r := f.runs()
		answers := make(chan []uint64, 2)
		go func() { answers <- numbersOf(r.gets(reader, 0, 3, 5, 8)) }()
		go func() { answers <- numbersOf(r.gets(other, 0, 4, 6, 9)) }()
		require.ElementsMatch(t, [][]uint64{{3, 5, 8}, {4, 6, 9}}, [][]uint64{<-answers, <-answers})
		require.LessOrEqual(t, f.count("reset"), 2)
	})
}

func TestLargeCopiesLeaveRoomForFewer(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		f := newFake(t, 100)
		f.holds(reader, 10, 20, 30, 40)
		for _, each := range f.copies {
			body, err := native.DecodeCopyBody(native.SessionMailCopyKindMessage, each.msg.Data)
			require.NoError(t, err)
			body.Body = `{"payload":"` + strings.Repeat("x", 3*CopyBytes) + `"}`
			each.msg.Data, err = body.Encode(native.SessionMailCopyKindMessage)
			require.NoError(t, err)
		}
		for number := uint64(1); number < 50; number++ {
			if number%10 != 0 {
				f.holds(other, number)
			}
		}
		f.room = 10 * CopyBytes
		r := f.runs()
		require.Equal(t, []uint64{10, 20}, numbersOf(r.gets(reader, 0, 10, 20, 30, 40)), "three of them leave no room for the fourth")
		require.Equal(t, []uint64{30, 40}, numbersOf(r.gets(reader, 20, 30, 40)))
	})
}

func TestTheSecondQuestionOfACallThatIsHandedOnEndsWithItsReading(t *testing.T) {
	t.Parallel()
	const readingFor = 4 * time.Second
	for phase := range 10 {
		testwait.Bubble(t, func(t testing.TB) {
			f := newFake(t, 100)
			f.holds(reader, 3)
			f.holds(other, 5)
			f.mute = all
			r := f.runs()
			time.Sleep(time.Duration(phase) * tick / 10)
			ctx, cancel := context.WithTimeout(t.Context(), readingFor)
			defer cancel()
			asks := func(session string, number uint64) (chains.OldRun, error) {
				return r.Run(ctx, chains.Question{Session: session, Mailbox: mailNow, Listed: []uint64{number}, Whole: true, Old: 50, Last: 100, RowAt: 77})
			}
			run, err := asks(reader, 3)
			require.NoError(t, err, "%d tenths after a tick", phase)
			require.True(t, run.Waits)
			_, err = asks(other, 5)
			require.ErrorIs(t, err, errNoAnswer, "%d tenths after a tick", phase)
		})
	}
}

func TestAWrongNewestNumberIsSaid(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		f := newFake(t, 100)
		f.holds(reader, 3)
		f.holds(other, 5)
		r := f.runs()
		answer := testwait.Until(t, "the word of the wrong number", func() (chains.OldRun, bool) {
			run, err := r.asks(reader, 0, 3, 5)
			return run, err == nil && run.WrongRow
		})
		require.True(t, answer.Waits)
		require.Empty(t, answer.Entries)
	})
}

func TestTheReaderGoesOnInTheMailboxesThatStandNow(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		f := newFake(t, 100)
		f.holds(reader, 3, 5)
		f.at.Name = mailWas
		r := f.runs()
		require.True(t, testwait.Until(t, "an answer", func() (chains.OldRun, bool) {
			run, err := r.asks(reader, 0, 3, 5)
			return run, err == nil
		}).Waits, "of the mailboxes that the reader does not know yet")
		f.mu.Lock()
		f.at.Name = mailNow
		f.mu.Unlock()
		require.Equal(t, []uint64{3, 5}, numbersOf(r.gets(reader, 0, 3, 5)))
	})
}

func TestAConsumerWithoutAWordIsSaid(t *testing.T) {
	t.Parallel()
	pulls := func(call string) error {
		if call == "pull" {
			return errSilent
		}
		return nil
	}
	for _, row := range []struct {
		name  string
		fails func(call string) error
		asks  func(r *running)
		want  error
	}{
		{"nobody_asks_and_the_consumer_is_not_there", func(string) error { return errNoConsumer }, func(*running) {}, errNoConsumer},
		{"a_run_has_no_answer", pulls, func(r *running) { _, _ = r.asks(reader, 0, 3, 5) }, errSilent},
		{"a_number_has_no_answer", pulls, func(r *running) {
			_, err := r.Entries(r.t.Context(), r.at, []chains.Wanted{{Session: reader, Seq: 3}})
			require.ErrorIs(r.t, err, errNoAnswer)
		}, errSilent},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				f := newFake(t, 100)
				f.holds(reader, 3, 5)
				f.fails = func(call string) error {
					if call == "identity" {
						return nil
					}
					return row.fails(call)
				}
				r := f.runs()
				row.asks(r)
				testwait.Until(t, "the word that the consumer is silent", func() (int, bool) {
					said := f.heardSilence()
					for _, err := range said {
						require.ErrorIs(t, err, row.want)
					}
					return len(said), len(said) != 0
				})

				f.mu.Lock()
				f.fails, f.silent = nil, nil
				f.mu.Unlock()
				require.Equal(t, []uint64{3, 5}, numbersOf(r.gets(reader, 0, 3, 5)))
				testwait.Idle(t, 5*watchEvery, "several looks at the consumer find it there")
				require.Empty(t, f.heardSilence())
			})
		})
	}
}

func TestAStretchThatFailsBringsNothingTwice(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		f := newFake(t, 100)
		f.holds(reader, 3, 5, 8)
		pulls := 0
		f.fails = func(call string) error {
			if call == "pull" {
				if pulls++; pulls == 1 {
					return errDown
				}
			}
			return nil
		}
		r := f.runs()
		require.Equal(t, []uint64{3, 5, 8}, numbersOf(r.gets(reader, 0, 3, 5, 8)))
		require.Equal(t, 2, f.count("reset 3"), "nobody knows where the consumer stands after a failure")
		require.Len(t, f.heardSilence(), 1)
	})
}

func TestOnlyTheReplicaThatReadsAnswers(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		f := newFake(t, 100)
		f.holds(reader, 3, 5)
		elsewhere := func(r *Reader) {
			t.Helper()
			_, err := r.Run(t.Context(), chains.Question{Session: reader, Mailbox: mailNow, Listed: []uint64{5, 3}, Whole: true, Old: 50, Last: 100})
			require.ErrorIs(t, err, chains.ErrElsewhere)
			_, err = r.Entries(t.Context(), f.at, []chains.Wanted{{Session: reader, Seq: 3}})
			require.ErrorIs(t, err, chains.ErrElsewhere)
			_, found, err := r.Entry(t.Context(), f.at, reader, 3)
			require.ErrorIs(t, err, chains.ErrElsewhere)
			require.Equal(t, chains.NoAnswer, found)
			_, known := r.ConsumerSilent(t.Context())
			require.False(t, known)
		}
		elsewhere(newReader(f))
		r := f.runs()
		require.Equal(t, []uint64{3, 5}, numbersOf(r.gets(reader, 0, 3, 5)))
		r.stop()
		elsewhere(r.Reader)
	})
}

func TestAQuestionEndsWithItsContextAndWithTheRightToRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ends func(r *running, end context.CancelFunc)
		want error
	}{
		{"its_context", func(_ *running, end context.CancelFunc) { end() }, context.Canceled},
		{"the_right_to_read", func(r *running, _ context.CancelFunc) { r.stop() }, chains.ErrElsewhere},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				f := newFake(t, 100)
				f.holds(reader, 3, 5)
				f.fails = func(call string) error {
					if strings.HasPrefix(call, "reset") {
						return errDown
					}
					return nil
				}
				r := f.runs()
				ctx, end := context.WithCancel(t.Context())
				defer end()
				run, entry := make(chan error, 1), make(chan error, 1)
				go func() {
					_, err := r.Run(ctx, chains.Question{Session: reader, Mailbox: mailNow, Listed: []uint64{5, 3}, Whole: true, Old: 50, Last: 100, RowAt: 77})
					run <- err
				}()
				testwait.Until(t, "the stretch to fail", func() (int, bool) { said := len(f.heardSilence()); return said, said != 0 })
				go func() {
					_, err := r.Entries(ctx, f.at, []chains.Wanted{{Session: reader, Seq: 3}})
					entry <- err
				}()
				testwait.Idle(t, time.Millisecond, "the reader rests after the failure for longer")
				row.ends(r, end)
				require.ErrorIs(t, <-run, errNoAnswer)
				require.ErrorIs(t, <-entry, row.want)
			})
		})
	}
}

func TestACopyOfAnotherFormIsUnread(t *testing.T) {
	t.Parallel()
	d := delivery{number: 3, msg: mailCopy(t, reader, 3, 0)}
	require.True(t, readable(d))
	entry, found := entryOf(reader, d)
	require.Equal(t, chains.Here, found)
	require.EqualValues(t, 3, entry.Seq)
	_, found = entryOf(other, d)
	require.Equal(t, chains.Foreign, found)
	d.msg = &nats.Msg{Subject: d.msg.Subject, Data: d.msg.Data}
	require.False(t, readable(d))
	_, found = entryOf(reader, d)
	require.Equal(t, chains.Unread, found)
}

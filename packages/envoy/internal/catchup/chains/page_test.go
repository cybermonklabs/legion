package chains

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	reader  = "ses_a"
	other   = "ses_b"
	mailNow = "mail-a.22222222222222222222222222222222"
	mailWas = "mail-a.11111111111111111111111111111111"
)

type box struct {
	t     testing.TB
	at    stores.Identity
	takes time.Duration

	mu       sync.Mutex
	atOnce   int
	mostOnce int
	values   map[uint64]bus.StreamValue
	says     map[uint64]func(ctx context.Context, try int) error
	begun    map[uint64][]time.Time
}

func newBox(t testing.TB) *box {
	return &box{
		t: t, at: identity(1000, native.FanoutLoss{}), values: map[uint64]bus.StreamValue{},
		says: map[uint64]func(context.Context, int) error{}, begun: map[uint64][]time.Time{},
	}
}

func identity(last uint64, loss native.FanoutLoss) stores.Identity {
	return stores.Identity{Name: mailNow, Info: bus.StreamInfo{ID: "mail-a", State: jetstream.StreamState{Msgs: last, FirstSeq: 1, LastSeq: last}}, Loss: loss}
}

type stored struct {
	session string
	header  native.CopyHeader
	body    []byte
	at      time.Time
}

func (b *box) holds(seq, before uint64, change ...func(*stored)) {
	b.t.Helper()
	copied := stored{session: reader, at: time.Now().Add(-time.Hour), header: native.CopyHeader{
		MailboxID: mailNow, MailboxBefore: before, LogSeq: 10 * seq, LogID: "log-a", ListSeq: 1, MessageID: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage, LogTime: 1, Change: 1,
	}}
	body, err := native.CopyBody{FirstAt: 1, PublicationDigest: strings.Repeat("d", 64), Publisher: native.CopyPublisherAgent, OriginSubject: "notifications.agent." + reader, Body: "{}"}.Encode(native.SessionMailCopyKindMessage)
	require.NoError(b.t, err)
	copied.body = body
	for _, each := range change {
		each(&copied)
	}
	subject, err := native.SessionMailboxSubject(copied.session, strings.Repeat("c", 64))
	require.NoError(b.t, err)
	lines, err := copied.header.Encode()
	require.NoError(b.t, err)
	var headers native.Headers
	for name, values := range lines {
		headers = append(headers, native.HeaderField{Name: name, Value: values[0]})
	}
	block, err := native.EncodeHeaderBlock(headers)
	require.NoError(b.t, err)
	b.values[seq] = bus.StreamValue{Subject: subject, Seq: seq, Data: copied.body, Header: block, StoredAt: copied.at}
}

func (b *box) chain(before uint64, numbers ...uint64) {
	b.t.Helper()
	for _, seq := range numbers {
		b.holds(seq, before)
		before = seq
	}
}

func ofAnother(c *stored) { c.session = other }

func storedAgo(age time.Duration) func(*stored) {
	return func(c *stored) { c.at = time.Now().Add(-age) }
}

func (b *box) unreadable(seq uint64) { b.hasHeader(seq, "NATS/1.0\r\n\r\n") }

func (b *box) hasHeader(seq uint64, block string) {
	value := b.values[seq]
	value.Header = []byte(block)
	b.values[seq] = value
}

func (b *box) read(ctx context.Context, seq uint64) (bus.StreamValue, error) {
	b.mu.Lock()
	b.begun[seq] = append(b.begun[seq], time.Now())
	try, says := len(b.begun[seq]), b.says[seq]
	value, stands := b.values[seq]
	b.atOnce++
	b.mostOnce = max(b.mostOnce, b.atOnce)
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.atOnce--
	}()
	if err := clock.Real().Sleep(ctx, b.takes); err != nil {
		return bus.StreamValue{}, err
	}
	if says != nil {
		if err := says(ctx, try); err != nil {
			return bus.StreamValue{}, err
		}
	}
	if !stands {
		return bus.StreamValue{}, bus.ErrNoMessage
	}
	if _, err := nats.DecodeHeadersMsg(value.Header); err != nil {
		return value, fmt.Errorf("%w: %w", bus.ErrBrokenHeader, err)
	}
	return value, nil
}

func (b *box) gets() (count int) {
	for _, begun := range b.begun {
		count += len(begun)
	}
	return count
}

func always(err error) func(context.Context, int) error {
	return func(context.Context, int) error { return err }
}

func silent(ctx context.Context, _ int) error {
	<-ctx.Done()
	return ctx.Err()
}

func rowOf(before uint64, numbers ...uint64) native.FanoutRow {
	older := append([]uint64{before}, numbers[:len(numbers)-1]...)
	slices.Reverse(older)
	return native.FanoutRow{Copy: numbers[len(numbers)-1], Steps: older, MailboxID: mailNow, StoredAt: 77}
}

func steps(from, to uint64) (numbers []uint64) {
	for n := from; n <= to; n += 10 {
		numbers = append(numbers, n)
	}
	return numbers
}

type oldReader struct {
	asked []Question
	says  func(ctx context.Context) (OldRun, error)
}

func (o *oldReader) Run(ctx context.Context, q Question) (OldRun, error) {
	o.asked = append(o.asked, q)
	if o.says == nil {
		return OldRun{Waits: true}, nil
	}
	return o.says(ctx)
}

func (b *box) walks(s Start) (run Run, asked []Question) {
	b.t.Helper()
	old := &oldReader{}
	run = b.walksWith(old, s)
	return run, old.asked
}

func (b *box) walksWith(old Old, s Start) Run {
	b.t.Helper()
	s.Session = reader
	if s.Began.IsZero() {
		s.Began = time.Now()
	}
	if s.Copies == 0 {
		s.Copies, s.Bytes = 100, 1<<20
	}
	w := &Walker{Clock: clock.Real(), Old: old}
	return w.walk(b.t.Context(), leader{at: b.at, read: b.read}, s)
}

func numbersOf(run Run) (numbers []uint64) {
	for _, each := range run.Entries {
		numbers = append(numbers, each.Seq)
	}
	return numbers
}

func requireRun(t testing.TB, run Run, numbers []uint64, stop Stop, why Why) {
	t.Helper()
	require.Equal(t, numbers, numbersOf(run))
	require.Equal(t, stop, run.Stop)
	require.Equal(t, why, run.Why)
}

func TestOnlyWhatFitsGoesOut(t *testing.T) {
	t.Parallel()
	listed := steps(10, 80)
	for _, fault := range []struct {
		name   string
		places []int
		plant  func(b *box, seq uint64)
	}{
		{"is_not_there", []int{1, 2, 6}, func(b *box, seq uint64) { delete(b.values, seq) }},
		{"is_of_another_session", []int{1, 2, 6}, func(b *box, seq uint64) { b.holds(seq, seq-10, ofAnother) }},
		{"cannot_be_read", []int{1, 2, 6}, func(b *box, seq uint64) { b.unreadable(seq) }},
		{"names_a_number_that_is_not_listed", []int{1, 2, 6}, func(b *box, seq uint64) { b.holds(seq, seq-1) }},
		{"names_the_one_before_the_last", []int{2, 6}, func(b *box, seq uint64) { b.holds(seq, max(seq-20, 5)) }},
	} {
		for _, place := range fault.places {
			t.Run(fault.name+"_"+[]string{1: "first", 2: "second", 6: "sixth"}[place], func(t *testing.T) {
				testwait.Bubble(t, func(t testing.TB) {
					b := newBox(t)
					b.chain(5, listed...)
					fault.plant(b, listed[place-1])
					run, asked := b.walks(Start{After: 5, Row: rowOf(5, listed...)})
					if place == 6 {
						requireRun(t, run, steps(10, 40), More, "")
						require.Empty(t, asked)
						return
					}
					requireRun(t, run, nil, Waits, ForOld)
					require.Len(t, asked, 1)
					require.True(t, asked[0].Misfit)
					require.True(t, asked[0].Whole)
				})
			})
		}
	}
	for _, row := range []struct {
		name  string
		after uint64
		plant func(*box)
		want  []uint64
		gets  int
	}{
		{"all_fit", 5, func(*box) {}, listed, 8},
		{"nothing_is_listed_above_the_place", 80, func(*box) {}, nil, 0},
		{"the_page_begins_inside_the_list", 60, func(*box) {}, []uint64{70, 80}, 2},
		{"the_first_names_a_number_below_the_place", 60, func(b *box) { b.holds(70, 40) }, []uint64{70, 80}, 2},
		{"one_with_a_damaged_body_has_its_name", 5, func(b *box) { b.holds(30, 20, func(c *stored) { c.body = []byte("{") }) }, listed, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.chain(5, listed...)
				row.plant(b)
				run, asked := b.walks(Start{After: row.after, Row: rowOf(5, listed...)})
				requireRun(t, run, row.want, Complete, "")
				require.Empty(t, asked)
				require.Equal(t, row.gets, b.gets(), "one request for each copy")
			})
		})
	}
	t.Run("a_number_below_the_first_one_is_not_asked_for", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.chain(5, listed...)
			b.at.Info.State.FirstSeq = 11
			run, asked := b.walks(Start{After: 5, Row: rowOf(5, listed...)})
			requireRun(t, run, nil, Waits, ForOld)
			require.Len(t, asked, 1)
			require.True(t, asked[0].Misfit)
			require.Empty(t, b.begun[10])
		})
	})
}

func TestTheLastCopyWaitsForTheNextOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		listed []uint64
		start  Start
		plant  func(*box)
		want   []uint64
		stop   Stop
		silent uint64
		gets   int
	}{
		{"the_newest_goes_out", steps(10, 30), Start{Copies: 100, Bytes: 1 << 20}, nil, steps(10, 30), Complete, 0, 3},
		{"the_next_one_stands_there_and_names_an_earlier_one", steps(10, 30), Start{Copies: 100, Bytes: 1 << 20}, func(b *box) { b.holds(30, 10) }, []uint64{10}, More, 0, 3},
		{"the_next_one_does_not_come", steps(10, 50), Start{Copies: 100, Bytes: 1 << 20}, func(b *box) { b.says[40] = always(errors.New("no answer")) }, steps(10, 20), More, 40, 5},
		{"reach_goes_out", steps(10, 30), Start{Reach: 40, Copies: 100, Bytes: 1 << 20}, func(b *box) { b.holds(40, 30) }, steps(10, 40), Complete, 0, 4},
		{"the_rows_newest_goes_out_below_reach", steps(10, 30), Start{Reach: 50, Copies: 100, Bytes: 1 << 20}, func(b *box) { b.holds(50, 40) }, steps(10, 30), More, 0, 4},
		{"a_reach_inside_the_list_proves_nothing", steps(10, 50), Start{Reach: 30, Copies: 100, Bytes: 1 << 20}, func(b *box) { b.says[40] = always(errors.New("no answer")) }, steps(10, 20), More, 40, 5},
		{"room_for_one", steps(10, 50), Start{Copies: 1, Bytes: 1 << 20}, nil, []uint64{10}, More, 0, 2},
		{"a_page_can_have_a_hundred", steps(10, 1500), Start{Copies: 100, Bytes: 1 << 20}, nil, steps(10, 1000), More, 0, 101},
		{"the_newest_is_one_too_many", steps(10, 1010), Start{Copies: 100, Bytes: 1 << 20}, nil, steps(10, 1000), More, 0, 101},
		{"a_hundred_are_all", steps(10, 1000), Start{Copies: 100, Bytes: 1 << 20}, nil, steps(10, 1000), Complete, 0, 100},
		{"no_room_in_bytes", steps(10, 400), Start{Copies: 100, Bytes: 1}, nil, steps(10, 70), More, 0, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.takes = time.Millisecond
				b.chain(0, row.listed...)
				if row.plant != nil {
					row.plant(b)
				}
				row.start.Row = rowOf(0, row.listed...)
				run, asked := b.walks(row.start)
				why := Why("")
				if row.silent != 0 {
					why = ForCopy
				}
				requireRun(t, run, row.want, row.stop, why)
				require.Equal(t, row.silent, run.At)
				require.Empty(t, asked)
				require.Equal(t, row.gets, b.gets())
				require.LessOrEqual(t, b.mostOnce, 8)
			})
		})
	}
}

func TestEachEntryThatIsReadIsNamedAlsoWhereThePageHasNoRoom(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		b := newBox(t)
		b.chain(0, steps(10, 50)...)
		b.unreadable(50)
		from := leader{at: b.at, read: b.read}
		var mu sync.Mutex
		var took []uint64
		w := &Walker{Clock: clock.Real(), Old: &oldReader{says: func(context.Context) (OldRun, error) {
			return OldRun{Entries: []copies.Entry{{Seq: 7}}}, nil
		}}, Took: func(entry copies.Entry) {
			mu.Lock()
			defer mu.Unlock()
			took = append(took, entry.Seq)
		}}
		run := w.walk(t.Context(), from, Start{Session: reader, Began: time.Now(), Row: rowOf(0, steps(10, 50)...), Copies: 1, Bytes: 1 << 20})
		require.Equal(t, []uint64{10}, numbersOf(run))
		slices.Sort(took)
		require.Equal(t, []uint64{10, 20}, took)

		old := w.Old
		for _, row := range []struct {
			old  Old
			want []uint64
		}{{&oldReader{}, []uint64{30}}, {old, []uint64{30, 7, 7}}} {
			took, w.Old = nil, row.old
			for _, seq := range []uint64{30, 50, 60} {
				w.one(t.Context(), from, reader, seq)
			}
			require.Equal(t, row.want, took, "one that cannot be read has no text, and the old reader alone can bring it, as one that the leader lacks")
		}

		took, from.at.Info.State.LastSeq = nil, lastOfAll
		w.one(t.Context(), from, reader, 30)
		w.ask(t.Context(), Question{Session: reader, Listed: []uint64{30}}, 30)
		require.Equal(t, []uint64{7, 7}, took, "the old reader brings a single one and a run")
	})
}

func TestAShortListIsProvedByItsLowestCopy(t *testing.T) {
	t.Parallel()
	listed := steps(10, 30)
	for _, row := range []struct {
		name  string
		after uint64
		plant func(*box)
		want  []uint64
	}{
		{"it_names_the_place", 5, func(b *box) { b.holds(10, 5) }, listed},
		{"it_names_a_number_below_the_place", 5, func(b *box) { b.holds(10, 3) }, listed},
		{"it_is_the_first_of_the_session", 5, func(b *box) { b.holds(10, 0) }, listed},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.takes = time.Second
				b.chain(7, listed...)
				row.plant(b)
				run, asked := b.walks(Start{After: row.after, Row: rowOf(7, listed...)})
				requireRun(t, run, row.want, Complete, "")
				require.Empty(t, asked)
				require.Equal(t, 3, b.gets())
				require.Equal(t, time.Second, b.begun[20][0].Sub(b.begun[10][0]), "the lowest is read alone")
			})
		})
	}
	t.Run("a_lowest_copy_that_fills_the_page_still_goes_out", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.chain(5, listed...)
			run, _ := b.walks(Start{After: 5, Row: rowOf(7, listed...), Copies: 100, Bytes: 1})
			requireRun(t, run, []uint64{10}, More, "")
			require.Equal(t, 2, b.gets())
		})
	})
	t.Run("a_new_session_with_three_copies_asks_nobody", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.chain(0, listed...)
			run, asked := b.walks(Start{Row: rowOf(0, listed...)})
			requireRun(t, run, listed, Complete, "")
			require.Empty(t, asked)
		})
	})
	t.Run("it_names_a_number_above_the_place", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.chain(7, listed...)
			run, asked := b.walks(Start{After: 5, Row: rowOf(7, listed...)})
			requireRun(t, run, nil, Waits, ForOld)
			require.Len(t, asked, 1)
			require.False(t, asked[0].Whole)
			require.False(t, asked[0].Misfit)
			require.Equal(t, 1, b.gets(), "no other copy is read")
		})
	})
	t.Run("it_is_not_there", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.chain(10, 20, 30)
			run, asked := b.walks(Start{After: 5, Row: rowOf(7, listed...)})
			requireRun(t, run, nil, Waits, ForOld)
			require.Len(t, asked, 1)
			require.False(t, asked[0].Whole)
			require.True(t, asked[0].Misfit)
			require.Equal(t, 20, b.gets())
		})
	})
	t.Run("the_second_does_not_fit", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.chain(5, listed...)
			b.holds(20, 15)
			run, asked := b.walks(Start{After: 5, Row: rowOf(7, listed...)})
			requireRun(t, run, nil, Waits, ForOld)
			require.Len(t, asked, 1)
			require.True(t, asked[0].Whole, "the first copy has shown it")
			require.True(t, asked[0].Misfit)
		})
	})
}

func TestNoAnswerAsksNobody(t *testing.T) {
	t.Parallel()
	listed := steps(10, 80)
	for name, says := range map[string]func(context.Context, int) error{
		"the_server_says_nothing":      silent,
		"the_server_reports_an_error":  always(&jetstream.APIError{Code: 503, Description: "no leader"}),
		"no_place_is_free":             always(stores.ErrNoPlace),
		"another_number_comes_instead": always(bus.ErrWrongSequence),
		"after_nineteen_misses": func(_ context.Context, try int) error {
			if try < 20 {
				return bus.ErrNoMessage
			}
			return errors.New("no answer")
		},
	} {
		for _, row := range []struct {
			name   string
			before uint64
			place  int
			want   []uint64
		}{
			{"first", 5, 1, nil}, {"first_of_a_short_list", 7, 1, nil}, {"second", 5, 2, nil}, {"second_of_a_short_list", 7, 2, nil}, {"sixth", 5, 6, steps(10, 40)},
		} {
			t.Run(name+"_"+row.name, func(t *testing.T) {
				testwait.Bubble(t, func(t testing.TB) {
					b := newBox(t)
					b.chain(5, listed...)
					b.says[listed[row.place-1]] = says
					run, asked := b.walks(Start{After: 5, Row: rowOf(row.before, listed...)})
					require.Empty(t, asked)
					stop := More
					if row.want == nil {
						stop = Waits
					}
					requireRun(t, run, row.want, stop, ForCopy)
					require.Equal(t, listed[row.place-1], run.At)
				})
			})
		}
	}
	t.Run("it_comes_at_the_twentieth_try", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.chain(5, listed...)
			b.says[10] = func(_ context.Context, try int) error {
				if try < 20 {
					return bus.ErrNoMessage
				}
				return nil
			}
			began := time.Now()
			run, asked := b.walks(Start{After: 5, Row: rowOf(5, listed...)})
			requireRun(t, run, listed, Complete, "")
			require.Empty(t, asked)
			require.Equal(t, 19*50*time.Millisecond, time.Since(began))
		})
	})
}

func TestNoGetBeginsAfterSixSeconds(t *testing.T) {
	t.Parallel()
	listed := steps(10, 400)
	for _, row := range []struct {
		name string
		ago  time.Duration
		want []uint64
		stop Stop
		at   uint64
		gets int
		ends time.Duration
	}{
		{"the_page_has_what_is_there", 0, steps(10, 150), More, 170, 24, 6 * time.Second},
		{"the_call_has_begun_before", 3 * time.Second, steps(10, 70), More, 90, 16, 3 * time.Second},
		{"the_time_is_over", 6 * time.Second, nil, Waits, 10, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.takes = 2500 * time.Millisecond
				b.chain(0, listed...)
				now := time.Now()
				run, asked := b.walks(Start{Row: rowOf(0, listed...), Began: now.Add(-row.ago)})
				require.Empty(t, asked)
				require.Equal(t, row.gets, b.gets())
				require.Equal(t, row.ends, time.Since(now))
				requireRun(t, run, row.want, row.stop, ForTime)
				require.Equal(t, row.at, run.At)
			})
		})
	}
	for name, row := range map[string]struct {
		ago, ends time.Duration
		why       Why
	}{
		"one_get_ends_after_three_seconds":            {0, 3 * time.Second, ForCopy},
		"the_walk_ends_after_two_seconds_of_silence":  {4 * time.Second, 2 * time.Second, ForCopy},
		"the_walk_ends_before_two_seconds_of_silence": {4*time.Second + time.Millisecond, 2*time.Second - time.Millisecond, ForTime},
	} {
		t.Run(name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.chain(0, listed...)
				b.says[60] = silent
				now := time.Now()
				run, _ := b.walks(Start{Row: rowOf(0, listed...), Began: now.Add(-row.ago)})
				requireRun(t, run, steps(10, 40), More, row.why)
				require.Equal(t, uint64(60), run.At)
				require.Equal(t, row.ends, time.Since(now))
			})
		})
	}
}

func TestARowThatIsBehindIsNoMisfit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		after uint64
		row   native.FanoutRow
		plant func(*box)
		want  []uint64
		stop  Stop
		why   Why
		asked []Question
	}{
		{"the_copy_is_younger_than_three_seconds", 20, rowOf(0, 10, 20), func(b *box) { b.holds(40, 30, storedAgo(3*time.Second-time.Millisecond)) }, nil, Waits, ForRow, nil},
		{"the_copy_is_three_seconds_old", 20, rowOf(0, 10, 20), func(b *box) { b.holds(40, 30, storedAgo(3*time.Second)) }, nil, Waits, ForOld, []Question{{After: 20, Listed: []uint64{40}, Whole: true, Misfit: true}}},
		{"another_sessions_young_copy_stands_there", 20, rowOf(0, 10, 20), func(b *box) { b.holds(40, 30, ofAnother, storedAgo(time.Second)) }, nil, Waits, ForRow, nil},
		{"nothing_stands_there", 20, rowOf(0, 10, 20), func(*box) {}, nil, Waits, ForOld, []Question{{After: 20, Listed: []uint64{40}, Whole: true, Misfit: true}}},
		{"it_fits", 20, rowOf(0, 10, 20), func(b *box) { b.holds(40, 20, storedAgo(time.Second)) }, []uint64{40}, Complete, "", nil},
		{"the_row_has_one_more_that_fits", 10, rowOf(0, 10, 20), func(b *box) { b.holds(40, 30, storedAgo(time.Second)) }, []uint64{20}, More, "", nil},
		{"there_is_no_row_yet", 0, native.FanoutRow{}, func(b *box) { b.holds(40, 30, storedAgo(time.Second)) }, nil, Waits, ForRow, nil},
		{"there_is_still_no_row", 0, native.FanoutRow{}, func(b *box) { b.holds(40, 30, storedAgo(time.Minute)) }, nil, Waits, ForOld, []Question{{Listed: []uint64{40}}}},
		{"the_row_names_a_young_copy_that_does_not_fit", 5, rowOf(5, 10, 20), func(b *box) { b.holds(10, 7, storedAgo(time.Second)); b.holds(40, 20) }, nil, Waits, ForRow, nil},
		{"a_short_list_is_no_row_that_is_behind", 5, rowOf(7, 10, 20), func(b *box) { b.holds(10, 7, storedAgo(time.Second)); b.holds(40, 20) }, nil, Waits, ForOld, []Question{{After: 5, Listed: []uint64{40, 20, 10}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				b := newBox(t)
				b.chain(0, 10, 20)
				row.plant(b)
				run, asked := b.walks(Start{After: row.after, Row: row.row, Reach: 40})
				requireRun(t, run, row.want, row.stop, row.why)
				for i := range asked {
					asked[i] = Question{After: asked[i].After, Listed: asked[i].Listed, Whole: asked[i].Whole, Misfit: asked[i].Misfit}
				}
				require.Equal(t, row.asked, asked)
			})
		})
	}
	t.Run("a_young_copy_that_the_row_names_waits_for_no_row", func(t *testing.T) {
		testwait.Bubble(t, func(t testing.TB) {
			b := newBox(t)
			b.holds(10, 7, storedAgo(time.Second))
			_, asked := b.walks(Start{After: 5, Row: rowOf(5, 10), Reach: 10})
			require.Len(t, asked, 1)
			require.True(t, asked[0].Misfit)
		})
	})
}

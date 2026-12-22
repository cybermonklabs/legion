package bodybudget

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestUnsignedBodiesInMemoryStayWithinOneBound(t *testing.T) {
	t.Parallel()
	const total = 4 << 20
	github, slack := NewPartitioned(total, 1<<20)
	var wg sync.WaitGroup
	for _, budget := range []*Partition{github, slack} {
		for range 16 {
			wg.Go(func() {
				_, release, err := budget.Read(context.Background(), bytes.NewReader(make([]byte, 600<<10)), 600<<10, 25<<20, time.Millisecond)
				defer release()
				if err != nil {
					require.ErrorIs(t, err, ErrNoRoom)
				}
				g, _ := github.Stats()
				s, _ := slack.Stats()
				require.LessOrEqual(t, g+s, int64(total))
			})
		}
	}
	wg.Wait()
	g, gmax := github.Stats()
	s, smax := slack.Stats()
	require.Zero(t, g+s)
	require.LessOrEqual(t, gmax+smax, int64(total))
}

func TestReservedBodyRoomCannotBeTakenByTheOtherRoute(t *testing.T) {
	t.Parallel()
	github, slack := NewPartitioned(4<<20, 1<<20)
	holder := &partitionRead{partition: github}
	defer holder.release()
	require.NoError(t, holder.charge(context.Background(), 3<<20))
	_, release, err := slack.Read(context.Background(), bytes.NewReader([]byte("slack")), 5, 1<<20, 0)
	defer release()
	require.NoError(t, err)
	_, releaseOther, err := github.Read(context.Background(), bytes.NewReader([]byte("github")), 6, 25<<20, 0)
	defer releaseOther()
	require.ErrorIs(t, err, ErrNoRoom)
}

// A request that cannot get room holds nothing the budget has not charged: its next buffer is
// allocated only once the charge succeeds, so requests waiting for room add nothing to memory.
func TestABodyReadWaitingForRoomAllocatesNothing(t *testing.T) {
	const step = 16 << 10
	bodies := NewBodyBudget(step, nil)
	// A read larger than the budget takes the one right to go past it, so the next read must wait.
	over := bodies.begin(5 * time.Second)
	defer over.release()
	if _, err := over.grow(context.Background(), nil, 2*step); err != nil {
		t.Fatalf("the first read's buffer: %v", err)
	}
	waiting := bodies.begin(5 * time.Second)
	defer waiting.release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var err error
	allocations := testing.AllocsPerRun(10, func() {
		_, err = waiting.grow(ctx, nil, 25<<20)
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("grow with a full budget and an ended context = %v, want context.Canceled", err)
	}
	if allocations != 0 {
		t.Fatalf("a read that could not get room allocated %.0f times, want none", allocations)
	}
}

// observedBody is a request body that sees what a read takes from it: how often it was read, how
// many bytes it gave, what the read held when it first read, and the most bytes it was asked to
// fill beyond what the read had charged at that moment. held reads what the budget or partition
// holds, and other is what it held for other bodies when the read began.
type observedBody struct {
	held      func() int64
	other     int64
	body      io.Reader
	calls     int
	taken     int64
	firstHeld int64
	uncharged int64
}

func observe(held func() int64, body io.Reader) *observedBody {
	return &observedBody{held: held, other: held(), body: body}
}

func budgetHeld(b *BodyBudget) func() int64 {
	return func() int64 { held, _, _ := b.Stats(); return held }
}

func partitionHeld(p *Partition) func() int64 {
	return func() int64 { held, _ := p.Stats(); return held }
}

func (b *observedBody) Read(p []byte) (int, error) {
	held := b.held() - b.other
	if b.calls == 0 {
		b.firstHeld = held
	}
	b.calls++
	b.uncharged = max(b.uncharged, b.taken+int64(len(p))-held)
	n, err := b.body.Read(p)
	b.taken += int64(n)
	return n, err
}

// payload is size bytes that differ from their neighbours, so a body read out of order differs.
func payload(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i)
	}
	return data
}

// A receiver partition is a hard bound: a body read against a full one takes no byte from its
// sender, since its first buffer is charged before the body is read into it. The partitions are
// filled with real bodies held through Read, and the waiting read's body counts what it gave.
func TestAFullStrictPartitionReadsNoBodyIntoAnUnchargedBuffer(t *testing.T) {
	t.Parallel()
	for _, declared := range []int64{100, -1} {
		t.Run(fmt.Sprintf("declared %d", declared), func(t *testing.T) {
			t.Parallel()
			github, slack := NewPartitioned(2<<10, 1<<10)
			for name, partition := range map[string]*Partition{"github": github, "slack": slack} {
				var fillers []func()
				for range 2 {
					held, release, err := partition.Read(context.Background(), bytes.NewReader(payload(512)), 512, 25<<20, 0)
					fillers = append(fillers, release)
					require.NoError(t, err, name)
					require.Len(t, held, 512, name)
				}
				full, _ := partition.Stats()
				require.Equal(t, int64(1<<10), full, "%s: the held bodies fill the partition", name)

				body := observe(partitionHeld(partition), bytes.NewReader(payload(100)))
				_, release, err := partition.Read(context.Background(), body, declared, 25<<20, 0)
				release()
				require.ErrorIs(t, err, ErrNoRoom, name)
				require.Zero(t, body.taken, "%s: a full partition took body bytes into a buffer it had not charged", name)
				require.Zero(t, body.calls, "%s: a full partition read the body", name)
				held, _ := partition.Stats()
				require.Equal(t, full, held, "%s: the refused read kept a charge", name)

				fillers[0]()
				body = observe(partitionHeld(partition), bytes.NewReader(payload(100)))
				data, release, err := partition.Read(context.Background(), body, declared, 25<<20, 0)
				require.NoError(t, err, "%s: the read once a held body was given back", name)
				require.Equal(t, payload(100), data, name)
				require.LessOrEqual(t, body.uncharged, int64(0), "%s: the body was read into bytes the read had not charged", name)
				release()
				fillers[1]()
				held, peak := partition.Stats()
				require.Zero(t, held, name)
				require.Equal(t, full, peak, "%s: the partition held more than its share", name)
			}
		})
	}
}

// Every byte a receiver partition takes from a body lands in room its read has already charged,
// the first read included, and the read then holds exactly the buffer it returns.
func TestEveryStrictBodyByteLandsInChargedRoom(t *testing.T) {
	t.Parallel()
	for _, size := range []int{1, 100, 512, 5000} {
		for _, known := range []bool{true, false} {
			t.Run(fmt.Sprintf("%d bytes, length known %t", size, known), func(t *testing.T) {
				t.Parallel()
				github, _ := NewPartitioned(64<<10, 1<<10)
				declared := int64(-1)
				if known {
					declared = int64(size)
				}
				body := observe(partitionHeld(github), bytes.NewReader(payload(size)))
				data, release, err := github.Read(context.Background(), body, declared, 25<<20, 0)
				defer release()
				require.NoError(t, err)
				require.Equal(t, payload(size), data)
				require.Positive(t, body.firstHeld, "the body's first read went into a buffer nothing had charged")
				require.LessOrEqual(t, body.uncharged, int64(0), "the body was read into bytes the read had not charged")
				held, _ := github.Stats()
				require.Equal(t, int64(cap(data)), held, "the read holds a charge other than its buffer")
				release()
				held, _ = github.Stats()
				require.Zero(t, held)
			})
		}
	}
}

// The listener's budget keeps its own rule: its first read goes into a small buffer nothing
// charges, so a connection that has sent only headers holds no room.
func TestTheListenersFirstReadStillChargesNothingBeforeBytesArrive(t *testing.T) {
	t.Parallel()
	bodies := NewBodyBudget(1<<20, nil)
	body := observe(budgetHeld(bodies), bytes.NewReader(payload(100)))
	data, release, err := bodies.Read(context.Background(), body, -1, 25<<20, 0)
	defer release()
	require.NoError(t, err)
	require.Equal(t, payload(100), data)
	require.Zero(t, body.firstHeld, "the listener charged room before its body's first bytes arrived")
	held, _, _ := bodies.Stats()
	require.Equal(t, int64(cap(data)), held, "the listener holds a charge other than its buffer")
}

// A tiny partition is no larger than configured: a one-byte share reads a one-byte body whole and
// holds no more, the empty share takes an empty body, and a body longer than its share, of known
// or unknown length, is refused with nothing read from its sender.
func TestATinyStrictPartitionGivesNoExtraRoom(t *testing.T) {
	t.Parallel()
	empty, one := NewPartitioned(1, 1)
	body := observe(partitionHeld(one), bytes.NewReader([]byte("x")))
	data, release, err := one.Read(context.Background(), body, 1, 1<<20, 0)
	require.NoError(t, err)
	require.Equal(t, []byte("x"), data)
	require.LessOrEqual(t, body.uncharged, int64(0), "the body was read into bytes the read had not charged")
	release()
	held, peak := one.Stats()
	require.Zero(t, held)
	require.Equal(t, int64(1), peak, "the one-byte share held more than one byte")

	body = observe(partitionHeld(empty), bytes.NewReader(nil))
	data, release, err = empty.Read(context.Background(), body, 0, 1<<20, 0)
	release()
	require.NoError(t, err)
	require.Empty(t, data)
	require.Zero(t, body.calls, "an empty body was read")

	for name, partition := range map[string]*Partition{"empty": empty, "one byte": one} {
		for _, declared := range []int64{2, -1} {
			body := observe(partitionHeld(partition), bytes.NewReader([]byte("xy")))
			_, release, err := partition.Read(context.Background(), body, declared, 1<<20, 0)
			release()
			require.ErrorIs(t, err, ErrNoRoom, "%s, declared %d", name, declared)
			require.Zero(t, body.taken, "%s, declared %d: bytes were read into a buffer nothing had charged", name, declared)
			held, _ := partition.Stats()
			require.Zero(t, held, "%s, declared %d", name, declared)
		}
	}
	_, emptyPeak := empty.Stats()
	_, onePeak := one.Stats()
	require.Zero(t, emptyPeak, "the empty share held a byte")
	require.Equal(t, int64(1), onePeak, "the one-byte share held more than one byte")
}

// A body of unknown length that fills its route's cap exactly is read whole within a share of twice
// that cap, and one byte more is refused 413 there: the byte past the cap needs no second cap-sized
// buffer beside the first.
func TestAnUndeclaredBodyAtItsCapFitsAShareOfTwiceTheCap(t *testing.T) {
	t.Parallel()
	const limit = 1 << 10
	for _, size := range []int{limit, limit + 1} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			t.Parallel()
			_, partition := NewPartitioned(4*limit, 2*limit)
			body := observe(partitionHeld(partition), bytes.NewReader(payload(size)))
			data, release, err := partition.Read(context.Background(), body, -1, limit, 0)
			defer release()
			if size == limit {
				require.NoError(t, err)
				require.Equal(t, payload(size), data)
			} else {
				var tooLarge *http.MaxBytesError
				require.ErrorAs(t, err, &tooLarge)
			}
			require.LessOrEqual(t, body.uncharged, int64(0), "the body was read into bytes the read had not charged")
			_, peak := partition.Stats()
			require.LessOrEqual(t, peak, int64(2*limit))
		})
	}
}

type panicBody struct{}

func (panicBody) Read([]byte) (int, error) { panic("body reader ended") }

// A receiver read gives back what it charged however it ends: refused before its first read, cut
// short, failed by its reader, past its route's limit, ended by its context, or panicking in the
// body's first read, which happens only once the first buffer is charged.
func TestAStrictReadReturnsItsChargeOnEveryEnd(t *testing.T) {
	t.Parallel()
	broken := errors.New("connection reset")
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	tooLarge := func(t *testing.T, err error) {
		var limit *http.MaxBytesError
		require.ErrorAs(t, err, &limit)
	}
	is := func(want error) func(*testing.T, error) {
		return func(t *testing.T, err error) { require.ErrorIs(t, err, want) }
	}
	for _, row := range []struct {
		name     string
		ctx      context.Context
		body     io.Reader
		declared int64
		limit    int64
		check    func(*testing.T, error)
		read     bool
	}{
		{"declared past its limit", context.Background(), bytes.NewReader(payload(1000)), 1000, 600, tooLarge, false},
		{"unknown length past its limit", context.Background(), bytes.NewReader(payload(1000)), -1, 600, tooLarge, true},
		{"cut short", context.Background(), bytes.NewReader(payload(10)), 1000, 1 << 20, is(io.ErrUnexpectedEOF), true},
		{"reader failed", context.Background(), io.MultiReader(bytes.NewReader(payload(700)), iotest.ErrReader(broken)), -1, 1 << 20, is(broken), true},
		{"context ended", ended, bytes.NewReader(payload(10)), 10, 1 << 20, is(context.Canceled), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			github, _ := NewPartitioned(64<<10, 1<<10)
			body := observe(partitionHeld(github), row.body)
			_, release, err := github.Read(row.ctx, body, row.declared, row.limit, 0)
			row.check(t, err)
			require.Equal(t, row.read, body.calls > 0, "whether the body was read")
			require.LessOrEqual(t, body.uncharged, int64(0), "the body was read into bytes the read had not charged")
			release()
			held, _ := github.Stats()
			require.Zero(t, held, "the ended read kept its charge")
		})
	}
	t.Run("panic in the first read", func(t *testing.T) {
		t.Parallel()
		github, _ := NewPartitioned(64<<10, 1<<10)
		require.PanicsWithValue(t, "body reader ended", func() {
			_, _, _ = github.Read(context.Background(), panicBody{}, -1, 1<<20, 0)
		})
		held, peak := github.Stats()
		require.Equal(t, int64(bodyFirstRead), peak, "the first buffer must be charged before the body is read")
		require.Zero(t, held, "a panic in the body's first read kept its charge")
	})
}

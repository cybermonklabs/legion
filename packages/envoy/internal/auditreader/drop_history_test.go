package auditreader

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
)

func dropHistoryDecidesWhetherAFailedCountMayHideAnOverflow(t *testing.T) {
	t.Parallel()
	saturated := strings.Repeat("arrive overflow take ", 5) + "arrive overflow"
	for _, row := range []struct {
		name          string
		before, after string
		dropped       []int
		gaps          []string
	}{
		{
			"an episode starts and ends after the last successful count",
			"", "arrive overflow take arrive close",
			[]int{0, 1},
			[]string{"drop 12:01:00 to 12:01:10 dropped 1"},
		},
		{
			"an episode open at the last successful count has an empty later drain",
			"arrive overflow", "overflow close",
			[]int{1, 1},
			[]string{"drop 12:00:10 to 12:00:40 dropped 1", "drop 12:01:00 to 12:01:10 dropped 1"},
		},
		{
			"a saturated history has an empty later drain",
			saturated, "overflow close",
			[]int{6, 1},
			[]string{"drop 12:00:10 to 12:00:40 dropped 6", "drop 12:01:00 to 12:01:10 dropped 1"},
		},
		{
			"a short Active drain ends the uncertainty of a saturated history",
			saturated + " count take arrive", "unsubscribe detached",
			[]int{6, 0},
			[]string{"drop 12:00:10 to 12:00:30 dropped 6"},
		},
		{
			"a closed status channel leaves an open episode open",
			"arrive overflow", "overflow unsubscribe",
			[]int{1, 1},
			[]string{"drop 12:00:10 to 12:00:40 dropped 1", "drop 12:01:00 to 12:01:10 dropped 1"},
		},
		{
			"a closed status channel leaves an ended episode ended",
			"arrive overflow take arrive", "unsubscribe detached",
			[]int{1, 0},
			[]string{"drop 12:00:10 to 12:00:40 dropped 1"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, currentPeer, log := fenceDriven(t)
			l, peer := newFenceLink(t, 1)
			sent, overflowed := 0, 0
			run := func(clock, steps string) {
				t.Helper()
				d.at = at(clock)
				for _, step := range strings.Fields(steps) {
					switch step {
					case "arrive", "overflow":
						sent++
						peer.send(fmt.Sprintf("HISTORY_%d", sent))
						peer.barrier(t)
						if step == "overflow" {
							overflowed++
						}
						dropped, err := l.sub.Dropped()
						require.NoError(t, err)
						require.Equal(t, overflowed, dropped, "the client's own count after event %d", sent)
					case "take":
						d.read(l, testwait.Receive(t, "the event that fills the channel", l.events))
					case "count":
						d.countDrops(l)
					case "close":
						l.close()
					case "unsubscribe":
						require.NoError(t, l.sub.Unsubscribe())
					case "detached":
						d.receives(t, currentPeer, clock, "DETACHED")
						peer.send("DETACHED")
						peer.barrier(t)
					default:
						require.Fail(t, "unknown step", step)
					}
				}
			}
			run("10s", "count")
			run("30s", row.before)
			run("40s", "count")
			run("50s", "count")
			d.receives(t, currentPeer, "55s", "EARLIER")
			d.at = at("60s")
			d.ledger.roll(d.at)

			run("65s", row.after)
			_, err := l.sub.Dropped()
			require.ErrorIs(t, err, nats.ErrBadSubscription)
			d.at = at("70s")
			testwait.Returns(t, "the first failed count", func() { d.countDrops(l) })
			d.at = at("71s")
			testwait.Returns(t, "the final accounting, which counts again", func() { d.finish(l) })
			d.at = at("72s")
			testwait.Returns(t, "a repeated final count", func() { d.countDrops(l) })
			d.receives(t, currentPeer, "75s", "LATER")
			d.at = at("120s")
			d.ledger.roll(d.at)

			var dropped []int
			for _, beat := range d.out.lines(t, "heartbeat") {
				require.Positive(t, beat["events_read"])
				dropped = append(dropped, int(beat["events_dropped"].(float64)))
			}
			require.Equal(t, row.dropped, dropped, "the drops of the last successful count's minute and of the failed counts' minute")
			require.Equal(t, row.gaps, d.out.gaps(t))
			require.Equal(t, row.dropped[1] == 0, d.ledger.ready(d.at) == nil, "the later minute counts only without a drop")
			require.NotContains(t, log.String(), `"minute_end"`)
			require.NoError(t, d.ledger.err)
		})
	}
}

func dropHistoryMarksEachUndecidedMinuteOfALateRise(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, overflow string
		counted        bool
		closed         bool
		start          string
	}{
		{name: "failed count, overflow in the earlier minute", overflow: "55s", counted: true, closed: true, start: "12:00:50"},
		{name: "failed count, overflow in the later minute", overflow: "62s", counted: true, closed: true, start: "12:00:50"},
		{name: "failed first count, overflow in the earlier minute", overflow: "55s", closed: true, start: "12:00:00"},
		{name: "failed first count, overflow in the later minute", overflow: "62s", closed: true, start: "12:00:00"},
		{name: "successful late count", overflow: "55s", counted: true, start: "12:00:50"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, currentPeer, log := fenceDriven(t)
			l, peer := newFenceLink(t, 1)
			if row.counted {
				d.at = at("50s")
				d.countDrops(l)
			}
			d.receives(t, currentPeer, "54s", "EARLIER")
			d.at = at(row.overflow)
			peer.send("QUEUED", "OVERFLOW")
			peer.barrier(t)
			dropped, err := l.sub.Dropped()
			require.NoError(t, err)
			require.Equal(t, 1, dropped)
			if row.closed {
				l.close()
			}
			d.at = at("65s")
			d.countDrops(l)
			d.countDrops(l)
			require.Empty(t, d.out.heartbeats(t), "both minutes are undecided when the count rises")
			d.ledger.roll(d.at)
			require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 1"}, d.out.heartbeats(t))
			d.receives(t, currentPeer, "70s", "LATER")
			d.at = at("120s")
			d.ledger.roll(d.at)
			require.Equal(t, []string{
				"12:00:00 to 12:01:00 read 1 dropped 1",
				"12:01:00 to 12:02:00 read 1 dropped 1",
			}, d.out.heartbeats(t), "neither minute counts, wherever the one overflow was")
			require.Equal(t, []string{
				"drop " + row.start + " to 12:01:00 dropped 1",
				"drop 12:01:00 to 12:01:05 dropped 1",
			}, d.out.gaps(t))
			require.Error(t, d.ledger.ready(d.at))
			require.NotContains(t, log.String(), `"minute_end"`, "each minute has its proof, so its drop alone stops it from counting")
			require.NoError(t, d.ledger.err)
		})
	}
}

func dropHistoryKeepsTheStartOfItsIntervalAcrossAFailedCount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		events []string
		counts []string
		first  string
		gaps   []string
	}{
		{
			"no successful count",
			nil, nil,
			"12:00:00 to 12:01:00 read 1 dropped 0",
			[]string{"drop 12:01:00 to 12:02:00 dropped 1", "drop 12:02:00 to 12:02:02 dropped 1"},
		},
		{
			"an episode open at the last successful count",
			[]string{"QUEUED", "OVERFLOW"}, []string{"10s", "110s"},
			"12:00:00 to 12:01:00 read 1 dropped 1",
			[]string{"drop 12:00:00 to 12:00:10 dropped 1", "drop 12:01:50 to 12:02:00 dropped 1", "drop 12:02:00 to 12:02:02 dropped 1"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d, currentPeer, log := fenceDriven(t)
			l, peer := newFenceLink(t, 1)
			d.receives(t, currentPeer, "5s", "DECIDED")
			peer.send(row.events...)
			peer.barrier(t)
			for _, clock := range row.counts {
				d.at = at(clock)
				d.ledger.roll(d.at)
				d.countDrops(l)
			}
			d.at = at("110s")
			d.ledger.roll(d.at)
			d.receives(t, currentPeer, "115s", "EARLIER")
			require.NoError(t, l.sub.Unsubscribe())
			d.at = at("121s")
			testwait.Returns(t, "a failed count that does not rise", func() { d.countDrops(l) })
			peer.send("DETACHED")
			peer.barrier(t)
			d.at = at("122s")
			testwait.Returns(t, "a failed count that rises", func() { d.countDrops(l) })
			d.ledger.roll(d.at)
			d.receives(t, currentPeer, "130s", "LATER")
			d.at = at("180s")
			d.ledger.roll(d.at)
			require.Equal(t, []string{
				row.first,
				"12:01:00 to 12:02:00 read 1 dropped 1",
				"12:02:00 to 12:03:00 read 1 dropped 1",
			}, d.out.heartbeats(t), "a failed count that does not rise must not move the start of the interval")
			require.Equal(t, row.gaps, d.out.gaps(t))
			require.NotContains(t, log.String(), `"minute_end"`)
			require.NoError(t, d.ledger.err)
		})
	}
}

func dropSampleIncludesTimeElapsedBeforeItsCountRead(t *testing.T) {
	t.Parallel()
	d, currentPeer, log := fenceDriven(t)
	l, peer := newFenceLink(t, 1)
	d.at = at("50s")
	d.countDrops(l)
	d.receives(t, currentPeer, "54s", "EARLIER")
	d.at = at("59s")
	stall := sync.OnceFunc(func() {
		d.at = at("62s")
		peer.send("QUEUED", "OVERFLOW")
		peer.barrier(t)
	})
	d.now = func() time.Time {
		before := d.at
		stall()
		return before
	}
	d.countDrops(l)
	d.now = func() time.Time { return d.at }
	d.ledger.roll(d.at)
	d.receives(t, currentPeer, "70s", "LATER")
	d.at = at("120s")
	d.ledger.roll(d.at)
	require.Equal(t, []string{
		"12:00:00 to 12:01:00 read 1 dropped 1",
		"12:01:00 to 12:02:00 read 1 dropped 1",
	}, d.out.heartbeats(t))
	require.NotContains(t, log.String(), `"minute_end"`)
}

func dropSampleSavesATimeNoLaterThanItsRead(t *testing.T) {
	t.Parallel()
	d, currentPeer, log := fenceDriven(t)
	l, peer := newFenceLink(t, 1)
	d.receives(t, currentPeer, "54s", "EARLIER")
	d.at = at("59s")
	stall := sync.OnceFunc(func() { d.at = at("61s") })
	d.now = func() time.Time {
		before := d.at
		stall()
		return before
	}
	d.countDrops(l)
	d.now = func() time.Time { return d.at }
	peer.send("QUEUED", "OVERFLOW")
	peer.barrier(t)
	d.at = at("62s")
	d.countDrops(l)
	d.ledger.roll(d.at)
	d.receives(t, currentPeer, "70s", "LATER")
	d.at = at("120s")
	d.ledger.roll(d.at)
	require.Equal(t, []string{
		"12:00:00 to 12:01:00 read 1 dropped 1",
		"12:01:00 to 12:02:00 read 1 dropped 1",
	}, d.out.heartbeats(t), "the overflow can have happened in either minute since the count was read")
	require.NotContains(t, log.String(), `"minute_end"`)
}

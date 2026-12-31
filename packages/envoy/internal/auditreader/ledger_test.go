package auditreader

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/jsaudit"
)

var noon = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

func at(clock string) time.Time {
	d, err := time.ParseDuration(clock)
	if err != nil {
		panic(err)
	}
	return noon.Add(d)
}

type written struct {
	bytes.Buffer
}

func (w *written) lines(t *testing.T, kind string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for text := range strings.Lines(w.String()) {
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &line), "%s", text)
		require.Equal(t, Schema, line["schema"])
		require.Equal(t, "reader-0", line["replica"])
		if line["kind"] == kind {
			lines = append(lines, line)
		}
	}
	return lines
}

func (w *written) heartbeats(t *testing.T) []string {
	t.Helper()
	var beats []string
	for _, line := range w.lines(t, "heartbeat") {
		beats = append(beats, fmt.Sprintf("%s to %s read %v dropped %v", clockOf(line["start"]), clockOf(line["end"]), line["events_read"], line["events_dropped"]))
	}
	return beats
}

func (w *written) gaps(t *testing.T) []string {
	t.Helper()
	var gaps []string
	for _, line := range w.lines(t, "gap") {
		gap := fmt.Sprintf("%s %s to %s", line["cause"], clockOf(line["start"]), clockOf(line["end"]))
		if dropped, known := line["events_dropped"]; known {
			gap += fmt.Sprintf(" dropped %v", dropped)
		}
		gaps = append(gaps, gap)
	}
	return gaps
}

func clockOf(value any) string {
	moment, err := time.Parse(time.RFC3339Nano, value.(string))
	if err != nil {
		return err.Error()
	}
	return moment.Format("15:04:05")
}

func newLedger(t *testing.T) (*ledger, *written) {
	t.Helper()
	out := &written{}
	makers, err := NewMakers([]string{"dispatch/example"})
	require.NoError(t, err)
	return &ledger{out: out, replica: "reader-0", makers: makers, minute: time.Minute}, out
}

var events atomic.Uint64

func anEvent() jsaudit.Event {
	event, err := jsaudit.Read(fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"event-%d","subject":"$JS.API.INFO","response":"{\"type\":\"io.nats.jetstream.api.v1.account_info_response\"}"}`, events.Add(1)))
	if err != nil {
		panic(err)
	}
	return event
}

func (l *ledger) reading(at time.Time) {
	l.roll(at)
	l.startReading(at)
}

func (l *ledger) readsAt(clock string) {
	l.roll(at(clock))
	l.event(at(clock), anEvent(), jsaudit.Finding{}, nil)
}

func TestAReaderStartedMidMinuteWritesNoHeartbeatForThatMinute(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.reading(at("32s"))
	l.event(at("40s"), anEvent(), jsaudit.Finding{}, nil)
	l.roll(at("60s"))
	require.Empty(t, out.heartbeats(t))
	l.event(at("61s"), anEvent(), jsaudit.Finding{}, nil)
	l.event(at("62s"), anEvent(), jsaudit.Finding{}, nil)
	l.roll(at("120s"))
	require.Equal(t, []string{"12:01:00 to 12:02:00 read 2 dropped 0"}, out.heartbeats(t))
}

func TestAMinuteWithNoConnectionHasItsHeartbeatToo(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.reading(at("52s"))
	l.readsAt("70s")
	l.lost(at("80s"))
	l.roll(at("240s"))
	l.reading(at("250s"))
	l.readsAt("251s")
	l.roll(at("300s"))
	require.Equal(t, []string{
		"12:01:00 to 12:02:00 read 1 dropped 0",
		"12:02:00 to 12:03:00 read 0 dropped 0",
		"12:03:00 to 12:04:00 read 0 dropped 0",
		"12:04:00 to 12:05:00 read 1 dropped 0",
	}, out.heartbeats(t))
	require.Equal(t, []string{
		"disconnect 12:01:20 to 12:02:00", "disconnect 12:02:00 to 12:03:00", "disconnect 12:03:00 to 12:04:00", "disconnect 12:04:00 to 12:04:10",
	}, out.gaps(t), "the lines of one gap, each of which starts where the last one ended")
	require.Regexp(t, `(?s)"kind":"gap"[^\n]*"end":"2026-12-25T12:02:00Z"[^\n]*\n[^\n]*"kind":"heartbeat"[^\n]*"end":"2026-12-25T12:02:00Z"`, out.String(), "a minute's gap goes before its heartbeat")
	for _, line := range out.lines(t, "heartbeat") {
		require.Equal(t, l.makers.Digest(), line["makers_digest"])
	}
}

func TestReadinessFollowsTheHeartbeats(t *testing.T) {
	t.Parallel()
	l, _ := newLedger(t)
	unready := func(when, why string) {
		t.Helper()
		l.roll(at(when))
		require.ErrorContains(t, l.ready(at(when)), why, "at %s", when)
	}
	ready := func(when string) {
		t.Helper()
		l.roll(at(when))
		require.NoError(t, l.ready(at(when)), "at %s", when)
	}
	unready("0s", "not reading")
	l.readsAt("10s")
	unready("65s", "not reading")

	l.reading(at("70s"))
	l.readsAt("70s")
	unready("71s", "whole minute")
	l.readsAt("119s")
	unready("121s", "whole minute")
	l.readsAt("130s")
	ready("180s")
	unready("191s", "no audit event")
	l.readsAt("192s")
	ready("193s")
	l.readsAt("239s")
	ready("299s")
	unready("300s", "no audit event")
	l.readsAt("301s")
	unready("302s", "whole minute")
	l.readsAt("359s")
	ready("360s")

	l.lost(at("370s"))
	unready("371s", "not reading")
	l.reading(at("380s"))
	l.readsAt("381s")
	unready("421s", "whole minute")
	l.readsAt("430s")
	ready("480s")

	l.dropped(at("481s"), at("482s"), 4)
	l.readsAt("483s")
	unready("484s", "whole minute")
	l.readsAt("541s")
	unready("542s", "whole minute")
	ready("600s")
}

func TestTheDropsOfAMinuteGiveOneGapAndItsHeartbeatCountsThem(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.reading(at("0s"))
	l.event(at("5s"), anEvent(), jsaudit.Finding{}, nil)
	l.dropped(at("6s"), at("7s"), 3)
	l.dropped(at("8s"), at("9s"), 2)
	l.dropped(at("59s"), at("61s"), 4)
	l.roll(at("120s"))
	require.Equal(t, []string{"drop 12:00:06 to 12:01:00 dropped 7", "drop 12:01:00 to 12:01:01 dropped 2"}, out.gaps(t))
	require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 7", "12:01:00 to 12:02:00 read 0 dropped 2"}, out.heartbeats(t))
	t.Run("two links preserve their full contributed interval in either sample order", func(t *testing.T) {
		for _, reversed := range []bool{false, true} {
			t.Run(fmt.Sprint(reversed), func(t *testing.T) {
				l, out := newLedger(t)
				l.reading(noon)
				l.event(at("5s"), anEvent(), jsaudit.Finding{}, nil)
				spans := [][2]string{{"6s", "20s"}, {"10s", "30s"}}
				if reversed {
					spans[0], spans[1] = spans[1], spans[0]
				}
				for _, span := range spans {
					l.dropped(at(span[0]), at(span[1]), 1)
				}
				l.roll(at("60s"))
				require.Equal(t, []string{"drop 12:00:06 to 12:00:30 dropped 2"}, out.gaps(t))
				require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 2"}, out.heartbeats(t))
			})
		}
	})
}

func TestEachMinuteThatMayHaveLostAnEventCountsOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		events int
		want   []string
	}{
		{1, []string{"read 1 dropped 1", "read 0 dropped 1", "read 0 dropped 1"}},
		{8, []string{"read 1 dropped 3", "read 0 dropped 3", "read 0 dropped 2"}},
	} {
		l, out := newLedger(t)
		l.reading(at("0s"))
		l.event(at("5s"), anEvent(), jsaudit.Finding{}, nil)
		l.dropped(at("59s"), at("121s"), row.events)
		l.roll(at("121s"))
		l.event(at("122s"), anEvent(), jsaudit.Finding{}, nil)
		l.roll(at("180s"))
		beats := out.heartbeats(t)
		require.Len(t, beats, 3)
		row.want[2] = strings.Replace(row.want[2], "read 0", "read 1", 1)
		for i, want := range row.want {
			require.True(t, strings.HasSuffix(beats[i], want), "%d events lost at some time from 12:00:59 to 12:02:01: minute %d says %q, want %q", row.events, i, beats[i], want)
		}
	}
}

func TestDropsSinceAMinuteThatIsClosedCountInThisOne(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.reading(at("0s"))
	l.event(at("5s"), anEvent(), jsaudit.Finding{}, nil)
	l.roll(at("61s"))
	l.dropped(at("59s"), at("62s"), 5)
	l.roll(at("120s"))
	require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0", "12:01:00 to 12:02:00 read 0 dropped 5"}, out.heartbeats(t))
}

func TestAGapThatStartsInAnEarlierMinuteIsWrittenAtOnceUpToThisOne(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.reading(at("0s"))
	l.event(at("57s"), anEvent(), jsaudit.Finding{}, nil)
	l.roll(at("62s"))
	l.lost(at("57s"))
	require.Equal(t, []string{"disconnect 12:00:57 to 12:01:00"}, out.gaps(t), "the heartbeat of the minute that the gap starts in is written")
	l.roll(at("120s"))
	l.reading(at("130s"))
	require.Equal(t, []string{"disconnect 12:00:57 to 12:01:00", "disconnect 12:01:00 to 12:02:00", "disconnect 12:02:00 to 12:02:10"}, out.gaps(t))
}

func TestAGapThatStartsAfterTheMinuteBeingClosedIsNotPartOfIt(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.reading(at("0s"))
	l.event(at("50s"), anEvent(), jsaudit.Finding{}, nil)
	l.lost(at("61s"))
	l.roll(at("62s"))
	require.Empty(t, out.gaps(t))
	l.reading(at("70s"))
	require.Equal(t, []string{"disconnect 12:01:01 to 12:01:10"}, out.gaps(t))
}

func TestAnUndecodedEventIsADrop(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"cut sho`,
		`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"x","subject":"$JS.API.STREAM.CREATE.ONE","response":"cut sho"}`,
		`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"x","subject":"$JS.API.STREAM.CREATE.ONE","response":"{}"}`,
		`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"x","subject":"$JS.API.STREAM.DELETE.ONE","response":"null"}`,
		`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"x","subject":"$JS.API.INFO","response":"cut sho"}`,
		`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"x","subject":"$JS.API.STREAM.INFO.ONE","response":"{\"type\":null}"}`,
		`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"x","subject":"$JS.API.CONSUMER.INFO.ONE.two","response":{"type":"not an encoded answer"}}`,
	} {
		l, out := newLedger(t)
		l.reading(at("0s"))
		l.event(at("4s"), anEvent(), jsaudit.Finding{}, nil)
		l.message(at("5s"), []byte(raw))
		l.roll(at("60s"))
		require.Equal(t, []string{"undecoded 12:00:04 to 12:00:05 dropped 1"}, out.gaps(t), "%s", raw)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 1"}, out.heartbeats(t), "%s", raw)
	}
}

func TestAnEventReadOnTwoConnectionsIsWrittenAndCountedOnce(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.reading(at("0s"))
	raw := []byte(`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"twice","subject":"$JS.API.STREAM.DELETE.ONE","response":"{\"type\":\"io.nats.jetstream.api.v1.stream_delete_response\",\"success\":true}"}`)
	l.message(at("59s"), raw)
	l.message(at("61s"), raw)
	l.roll(at("120s"))
	require.Len(t, out.lines(t, "write"), 1)
	require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0", "12:01:00 to 12:02:00 read 0 dropped 0"}, out.heartbeats(t))
}

func TestAReaderThatStopsWritesItsGapsAndNoHeartbeatForTheMinute(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.reading(at("0s"))
	l.event(at("5s"), anEvent(), jsaudit.Finding{}, nil)
	l.dropped(at("6s"), at("7s"), 1)
	l.lost(at("20s"))
	l.stopped(at("30s"))
	require.Equal(t, []string{"drop 12:00:06 to 12:00:07 dropped 1", "disconnect 12:00:20 to 12:00:30"}, out.gaps(t))
	require.Empty(t, out.heartbeats(t), "the reader writes a heartbeat for a minute that it did not end")
	t.Run("the stop has one time", func(t *testing.T) {
		d := drive(t)
		d.current = d.link(t, "0s")
		d.reads(d.current, "10s", "first")
		d.tends(t, "60s")
		d.reads(d.current, "119s", "read in the last whole minute")
		d.current.events <- audited("waiting at the stop", "$JS.API.STREAM.DELETE.ONE")
		d.ledger.out = advancingOutput{written: d.out, before: func() { d.at = at("121s") }}
		require.NoError(t, d.stop())
		require.Empty(t, d.out.heartbeats(t), "the minute to 12:02:00 ended after the stop")
		require.Len(t, d.out.lines(t, "write"), 1)
	})
	t.Run("a close waits before the stop", func(t *testing.T) {
		d := drive(t)
		d.current = d.link(t, "0s")
		d.reads(d.current, "10s", "first")
		d.reads(d.current, "17s", "last")
		d.current.closed = make(chan closure, 1)
		d.current.closed <- closure{at: at("19s"), err: io.EOF}
		d.at = at("30s")
		require.NoError(t, d.stop())
		require.Equal(t, []string{"disconnect 12:00:19 to 12:00:30"}, d.out.gaps(t))
		require.Empty(t, d.out.heartbeats(t))
	})
	t.Run("the gaps of the minute that the stop closes go by their starts too", func(t *testing.T) {
		for _, row := range []struct {
			stop string
			want []string
		}{
			{"59.999s", []string{"undecoded 12:00:10 to 12:00:12 dropped 1", "disconnect 12:00:15 to 12:00:59", "drop 12:00:19 to 12:00:20 dropped 1"}},
			{"60s", []string{"undecoded 12:00:10 to 12:00:12 dropped 1", "disconnect 12:00:15 to 12:01:00", "drop 12:00:19 to 12:00:20 dropped 1"}},
			{"60.05s", []string{"undecoded 12:00:10 to 12:00:12 dropped 1", "disconnect 12:00:15 to 12:01:00", "drop 12:00:19 to 12:00:20 dropped 1", "disconnect 12:01:00 to 12:01:00"}},
		} {
			t.Run(row.stop, func(t *testing.T) {
				t.Parallel()
				d, peer, _ := fenceDriven(t)
				d.receives(t, peer, "10s", "EARLY")
				d.ledger.undecoded(at("12s"))
				d.ledger.dropped(at("19s"), at("20s"), 1)
				d.current.closed = make(chan closure, 1)
				d.current.closed <- closure{at: at("15s"), err: io.EOF}
				d.at = at(row.stop)
				require.NoError(t, d.stop())
				require.Equal(t, row.want, d.out.gaps(t))
			})
		}
	})
	t.Run("the part of a counted minute is out before the stop waits for the other connection", func(t *testing.T) {
		d, peer, _ := fenceDriven(t)
		d.receives(t, peer, "50s", "LAST")
		d.at = at("60.05s")
		d.ledger.roll(d.at)
		require.Equal(t, []string{"12:00:00 to 12:01:00 read 1 dropped 0"}, d.out.heartbeats(t))
		replacement, nextPeer := newFenceLink(t, 8)
		nextPeer.mu.Lock()
		nextPeer.terminal = []string{"TERMINAL"}
		nextPeer.mu.Unlock()
		d.adopt(dialled{link: replacement})
		d.current.closed = make(chan closure, 1)
		d.current.closed <- closure{at: at("66s"), err: io.EOF}
		d.at = at("66s")
		require.NoError(t, d.stop())
		require.Equal(t, []string{"disconnect 12:00:50 to 12:01:00", "disconnect 12:01:00 to 12:01:06"}, d.out.gaps(t))
		require.Less(t, strings.Index(d.out.String(), `"kind":"gap"`), strings.Index(d.out.String(), "TERMINAL"))
	})
	t.Run("an undecoded event that the stop finds late starts in the open minute", func(t *testing.T) {
		d, peer, _ := fenceDriven(t)
		d.receives(t, peer, "10s", "EARLY")
		d.at = at("19s")
		d.readDrops()
		d.at = at("20s")
		for i := range cap(d.current.events) + 1 {
			peer.sendAnswer(fmt.Sprintf("UNREADABLE_%d", i), "{")
		}
		peer.barrier(t)
		d.ledger.out = advancingOutput{written: d.out, before: func() {
			d.ledger.out = d.out
			peer.sendAnswer("LATE", "{")
			peer.barrier(t)
		}}
		d.at = at("60.01s")
		require.NoError(t, d.stop())
		require.Equal(t, []string{
			"undecoded 12:00:10 to 12:01:00 dropped 8", "drop 12:00:19 to 12:01:00 dropped 1",
			"drop 12:01:00 to 12:01:00 dropped 1", "undecoded 12:01:00 to 12:01:00 dropped 1",
		}, d.out.gaps(t))
	})
	t.Run("an undecoded event of a counted minute starts in the open one", func(t *testing.T) {
		d, peer, _ := fenceDriven(t)
		d.acquiring = true
		d.receives(t, peer, "10s", "EARLY")
		d.at = at("60.005s")
		d.tend(t.Context())
		require.Len(t, d.out.heartbeats(t), 1)
		d.at = at("60.02s")
		d.read(d.current, &nats.Msg{Data: fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"LATE","timestamp":%q,"subject":"$JS.API.STREAM.DELETE.ONE","response":"{"}`, at("59.995s").Format(time.RFC3339Nano))})
		d.current.closed = make(chan closure, 1)
		d.current.closed <- closure{at: at("65.1s"), err: io.EOF}
		d.at = at("65.101s")
		require.NoError(t, d.stop())
		require.ElementsMatch(t, []string{
			"disconnect 12:00:59 to 12:01:00", "disconnect 12:01:00 to 12:01:05", "undecoded 12:01:00 to 12:01:00 dropped 1",
		}, d.out.gaps(t))
	})
	t.Run("a loss found after the minute's end starts no later than that end", func(t *testing.T) {
		d, peer, _ := fenceDriven(t)
		d.receives(t, peer, "10s", "EARLY")
		d.at = at("59.95s")
		d.readDrops()
		peer.send("READABLE")
		for i := range cap(d.current.events) {
			peer.sendAnswer(fmt.Sprintf("UNREADABLE_%d", i), "{")
		}
		peer.barrier(t)
		d.at = at("60.1s")
		require.NoError(t, d.stop())
		require.Equal(t, []string{
			"drop 12:00:59 to 12:01:00 dropped 1", "undecoded 12:01:00 to 12:01:00 dropped 7", "drop 12:01:00 to 12:01:00 dropped 1",
		}, d.out.gaps(t))
		var starts []any
		for _, gap := range d.out.lines(t, "gap") {
			starts = append(starts, gap["start"])
		}
		require.Equal(t, []any{"2026-12-25T12:00:59.95Z", "2026-12-25T12:01:00Z", "2026-12-25T12:01:00Z"}, starts)
	})
	t.Run("a disconnect out of the losses' order costs no line", func(t *testing.T) {
		l, out := newLedger(t)
		l.reading(at("0s"))
		l.event(at("10s"), anEvent(), jsaudit.Finding{}, nil)
		l.lost(at("40s"))
		l.rememberReading(at("65s"), at("70s"))
		l.dropped(at("66s"), at("68s"), 1)
		l.rememberReading(at("80s"), at("90s"))
		l.stopped(at("95s"))
		require.ElementsMatch(t, []string{
			"disconnect 12:00:40 to 12:01:00", "disconnect 12:01:00 to 12:01:05", "disconnect 12:01:10 to 12:01:20",
			"drop 12:01:06 to 12:01:08 dropped 1", "disconnect 12:01:30 to 12:01:35",
		}, out.gaps(t))
	})
	t.Run("a disconnect takes its place among the losses by its start", func(t *testing.T) {
		l, out := newLedger(t)
		l.reading(at("0s"))
		l.event(at("65s"), anEvent(), jsaudit.Finding{}, nil)
		l.dropped(at("108s"), at("109s"), 1)
		l.lost(at("110s"))
		l.stopAt = at("119s")
		l.dropped(at("118s"), at("121s"), 2)
		l.undecoded(at("121s"))
		l.stopped(at("121s"))
		require.Equal(t, []string{
			"undecoded 12:01:00 to 12:02:01 dropped 1", "drop 12:01:48 to 12:02:00 dropped 2",
			"disconnect 12:01:50 to 12:01:59", "drop 12:02:00 to 12:02:01 dropped 1",
		}, out.gaps(t))
	})
}

func TestAWriteLineNamesTheAnswerAndTheRequesterAndNoBody(t *testing.T) {
	t.Parallel()
	const event = `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"e-1","timestamp":"2026-12-25T12:00:01.5Z","server":"hub-0",` +
		`"client":{"start":"2026-12-25T13:59:00.25+02:00","host":"192.0.2.7","id":9,"acc":"$G","user":%q,"name":"envoy <a> 1","rtt":3},` +
		`"subject":"$JS.API.STREAM.%s.ONE","request":"{\"description\":\"BODY\"}","response":%q}`
	l, out := newLedger(t)
	l.message(noon, fmt.Appendf(nil, event, "dispatch/example", "CREATE", `{"type":"io.nats.jetstream.api.v1.stream_create_response","config":{"name":"ONE","description":"BODY"}}`))
	refused := strings.Replace(fmt.Sprintf(event, "Dispatch/example", "UPDATE", `{"type":"io.nats.jetstream.api.v1.stream_create_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`), "e-1", "e-2", 1)
	l.message(noon, []byte(refused))
	require.NotContains(t, out.String(), "BODY")
	require.Empty(t, out.lines(t, "missing_stream"), "a refused write has its write line alone")
	client := func(user string) map[string]any {
		return map[string]any{"user": user, "host": "192.0.2.7", "name": "envoy <a> 1", "start": "2026-12-25T11:59:00.25Z"}
	}
	require.Equal(t, []map[string]any{
		{
			"schema": "envoy.audit-reader.v1", "kind": "write", "replica": "reader-0", "event_id": "e-1", "event_time": "2026-12-25T12:00:01.5Z",
			"subject": "$JS.API.STREAM.CREATE.ONE", "server": "hub-0", "verb": "create", "stream_name": "ONE", "answer": "success",
			"client": client("dispatch/example"), "maker": true,
		},
		{
			"schema": "envoy.audit-reader.v1", "kind": "write", "replica": "reader-0", "event_id": "e-2", "event_time": "2026-12-25T12:00:01.5Z",
			"subject": "$JS.API.STREAM.UPDATE.ONE", "server": "hub-0", "verb": "update", "stream_name": "ONE", "answer": "error",
			"error_code": 10059.0, "error_description": "stream not found", "client": client("Dispatch/example"), "maker": false,
		},
	}, out.lines(t, "write"))
}

func answered(id, subject, response string) *nats.Msg {
	return &nats.Msg{Data: fmt.Appendf(nil, `{"type":"io.nats.jetstream.advisory.v1.api_audit","id":%q,"timestamp":"2026-12-25T12:00:01.5Z","server":"hub-0",`+
		`"client":{"start":"2026-12-25T13:59:00.25+02:00","host":"192.0.2.7","id":9,"acc":"$G","user":"dispatch/example","name":"envoy <a> 1","rtt":3},`+
		`"subject":%q,"request":"{\"description\":\"BODY\"}","response":%q}`, id, subject, response)}
}

const streamNotFound = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"BODY"}}`

func TestAMissingStreamLineNamesTheStoreAndWhoAskedAndNoBody(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.message(noon, answered("e-1", "$JS.API.CONSUMER.CREATE.KV_example.reader", streamNotFound).Data)
	l.message(noon, answered("e-2", "$JS.API.STREAM.EXAMPLE.KV_example", streamNotFound).Data)
	l.message(noon, answered("e-3", "$JS.API.STREAM.MSG.GET.KV_example", streamNotFound).Data)
	l.message(noon, answered("e-4", "", streamNotFound).Data)
	require.NotContains(t, out.String(), "BODY")
	line := func(id, subject, stream string) map[string]any {
		return map[string]any{
			"schema": "envoy.audit-reader.v1", "kind": "missing_stream", "replica": "reader-0", "event_id": id, "event_time": "2026-12-25T12:00:01.5Z",
			"subject": subject, "server": "hub-0", "stream_name": stream,
			"client": map[string]any{"user": "dispatch/example", "host": "192.0.2.7", "name": "envoy <a> 1", "start": "2026-12-25T11:59:00.25Z"},
		}
	}
	require.Equal(t, []map[string]any{
		line("e-1", "$JS.API.CONSUMER.CREATE.KV_example.reader", "KV_example"),
		line("e-2", "$JS.API.STREAM.EXAMPLE.KV_example", ""),
	}, out.lines(t, "missing_stream"))
	require.Equal(t, 2, strings.Count(out.String(), "\n"), "another line was written: %s", out)
	require.Equal(t, 4, l.eventsRead, "an event with no line is still read")

	t.Run("each of a thousand equal requests has its line", func(t *testing.T) {
		l, out := newLedger(t)
		for i := range 1000 {
			l.message(noon, answered(fmt.Sprintf("e-%d", i), "$JS.API.STREAM.INFO.KV_example", streamNotFound).Data)
		}
		ids := map[any]bool{}
		for _, line := range out.lines(t, "missing_stream") {
			ids[line["event_id"]] = true
		}
		require.Len(t, ids, 1000)
		require.Equal(t, 1000, strings.Count(out.String(), "\n"))
	})
	t.Run("a long client name and a long stream name are cut", func(t *testing.T) {
		l, out := newLedger(t)
		l.replica = strings.Repeat(`"`, (replicaBytes-2)/2)
		long, stream := strings.Repeat(`"`, 60<<10), strings.Repeat("S", 3<<10)
		raw, err := json.Marshal(map[string]any{
			"type": "io.nats.jetstream.advisory.v1.api_audit", "id": long, "server": long, "subject": "$JS.API.STREAM.INFO." + stream, "response": streamNotFound,
			"timestamp": "2026-12-25T12:00:00.123456789Z",
			"client":    map[string]any{"user": "webhook-listener/" + strings.Repeat("\ufffd", 246), "host": long, "name": long, "start": "2026-12-25T11:59:59.123456789Z"},
		})
		require.NoError(t, err)
		l.message(noon, raw)
		require.Less(t, out.Len(), 16<<10, "containerd splits the line")
		var line struct {
			StreamName string `json:"stream_name"`
			Client     clientLine
		}
		require.NoError(t, json.Unmarshal(out.Bytes(), &line))
		require.Equal(t, stream[:textBytes-2], line.StreamName)
		require.Equal(t, long[:(nameBytes-2)/2], line.Client.Name)
		require.True(t, line.Client.NameCut)
	})
}

func TestAMissingStreamIsReadAsAnyOtherAnswer(t *testing.T) {
	t.Parallel()
	t.Run("a renewal that reads it on both connections writes one line", func(t *testing.T) {
		d := drive(t)
		before, after := d.link(t, "0s"), d.link(t, "60s")
		d.current = before
		d.reads(before, "10s", "first")
		d.adopt(dialled{link: after})
		d.runs("63s")
		for id, order := range map[string][]*link{"OLD_FIRST": {before, after}, "NEW_FIRST": {after, before}} {
			for _, connection := range order {
				require.NotNil(t, d.next, "the renewal still has both connections")
				d.read(connection, answered(id, "$JS.API.STREAM.INFO.KV_example", streamNotFound))
			}
		}
		var ids []any
		for _, line := range d.out.lines(t, "missing_stream") {
			ids = append(ids, line["event_id"])
		}
		require.ElementsMatch(t, []any{"OLD_FIRST", "NEW_FIRST"}, ids)
	})
	for _, row := range []struct {
		name, failure, beat string
		gaps                []string
	}{
		{"an error whose code cannot be read is an undecoded event", `{"err_code":"10059"}`,
			"12:00:00 to 12:01:00 read 2 dropped 1", []string{"undecoded 12:00:10 to 12:00:20 dropped 1"}},
		{"an error with no code is read", `{"description":"stream not found"}`, "12:00:00 to 12:01:00 read 3 dropped 0", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := drive(t)
			d.current = d.link(t, "-10s")
			d.reads(d.current, "0s", "starts reading")
			d.reads(d.current, "10s", "before")
			d.runs("20s")
			d.read(d.current, answered("e-1", "$JS.API.STREAM.INFO.KV_example", `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":`+row.failure+`}`))
			d.runs("60s")
			require.Equal(t, []string{row.beat}, d.out.heartbeats(t))
			require.Equal(t, row.gaps, d.out.gaps(t))
			require.Empty(t, d.out.lines(t, "missing_stream"))
		})
	}
}

func TestALongClientNameIsCutAndMarked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		what, name string
		cut        bool
	}{
		{"a name as long as a line keeps", strings.Repeat("n", nameBytes-2), false},
		{"one byte more", strings.Repeat("n", nameBytes-1), true},
		{"a name of control characters", strings.Repeat("\x01", 60<<10), true},
		{"a name of quotes", strings.Repeat(`"`, 60<<10), true},
		{"a name of three-byte runes", strings.Repeat("é…", 30<<10), true},
		{"replacement runes below the name bound", strings.Repeat("\ufffd", 2000), false},
		{"replacement runes at the name bound", strings.Repeat("\ufffd", 2730), false},
		{"replacement runes beyond the name bound", strings.Repeat("\ufffd", 2731), true},
	} {
		t.Run(row.what, func(t *testing.T) {
			l, out := newLedger(t)
			long, user := strings.Repeat(`"`, 60<<10), "audit-drill/system:serviceaccount:"+strings.Repeat("n", textBytes)
			answer, err := json.Marshal(map[string]any{"type": "io.nats.jetstream.api.v1.stream_restore_response", "error": map[string]any{"err_code": 65535, "description": long}})
			require.NoError(t, err)
			body := map[string]any{
				"type": "io.nats.jetstream.advisory.v1.api_audit", "id": long, "server": long, "subject": "$JS.API.STREAM.RESTORE." + long, "response": string(answer),
				"timestamp": "2026-12-25T12:00:00.123456789Z",
				"client":    map[string]any{"user": user, "host": long, "name": row.name, "start": "2026-12-25T11:59:59.123456789Z"},
			}
			var errs bytes.Buffer
			given, err := (Command{Stdout: &errs, Stderr: &errs}).parse([]string{
				"--servers", "nats://hub.example:4222", "--service-token-file", "unused",
				"--replica", strings.Repeat(`"`, (replicaBytes-2)/2), "--maker", "dispatch/example",
			})
			require.NoError(t, err)
			for _, identity := range []string{
				user,
				"webhook-listener/" + strings.Repeat(`"`, 246),
				"webhook-listener/" + strings.Repeat("\ufffd", 246),
				"session/" + strings.Repeat(`"`, 200),
				"audit-drill-control/system:serviceaccount:" + strings.Repeat("n", 63) + ":" + strings.Repeat("a", 253),
			} {
				body["client"].(map[string]any)["user"] = identity
				raw, err := json.Marshal(body)
				require.NoError(t, err)
				l.replica = given.replica
				l.message(noon, raw)
				require.Less(t, out.Len(), 16<<10, "%s with the largest accepted replica and %d-byte user: containerd splits the line", row.what, len(identity))
				require.Equal(t, 1, strings.Count(out.String(), "\n"))
				var line map[string]any
				require.NoError(t, json.Unmarshal(out.Bytes(), &line))
				require.Equal(t, given.replica, line["replica"])
				require.Equal(t, identity, line["client"].(map[string]any)["user"])
				l, out = newLedger(t)
			}
			body["client"].(map[string]any)["user"] = user
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			l.message(noon, raw)
			require.Less(t, out.Len(), 16<<10, "%s: containerd splits the line", row.what)
			client := out.lines(t, "write")[0]["client"].(map[string]any)
			require.Equal(t, user, client["user"], "a set of makers and an alert's label match the whole user")
			require.True(t, strings.HasPrefix(row.name, client["name"].(string)), row.what)
			if row.cut {
				require.Equal(t, true, client["name_cut"], row.what)
				quoted, err := json.Marshal(client["name"])
				require.NoError(t, err)
				require.InDelta(t, nameBytes, len(quoted), 6, row.what)
				return
			}
			require.Equal(t, row.name, client["name"], row.what)
			require.NotContains(t, client, "name_cut", row.what)
		})
	}
}

var forms = map[string]map[string]string{
	"envoy.audit-reader.v1": {
		"write":          "schema string, kind string, replica string, event_id string, event_time time, subject string, server string, verb string, stream_name string, answer string, error_code number?, error_description string?, client {user string, host string, name string, name_cut bool?, start time?}, maker bool",
		"missing_stream": "schema string, kind string, replica string, event_id string, event_time time, subject string, server string, stream_name string, client {user string, host string, name string, name_cut bool?, start time?}",
		"heartbeat":      "schema string, kind string, replica string, start time, end time, events_read number, events_dropped number, makers_digest string",
		"gap":            "schema string, kind string, replica string, cause string, start time, end time, events_dropped number?",
	},
}

func TestAChangeOfALinesKeysChangesTheSchemaName(t *testing.T) {
	t.Parallel()
	written := map[string]string{}
	for kind, of := range map[string]any{kindWrite: writeLine{}, kindMissing: missingLine{}, kindHeartbeat: heartbeatLine{}, kindGap: gapLine{}} {
		written[kind] = keysOf(reflect.TypeOf(of))
	}
	require.Equal(t, forms[Schema], written, "a kind of %s has other keys than those it was released with: give the lines a new schema name, or, for a new kind, add its keys here", Schema)
}

func keysOf(of reflect.Type) string {
	var keys []string
	for i := range of.NumField() {
		field := of.Field(i)
		if field.Anonymous {
			keys = append(keys, keysOf(field.Type))
			continue
		}
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		kind, elem := "", field.Type
		if elem.Kind() == reflect.Pointer {
			elem = elem.Elem()
		}
		switch {
		case elem == reflect.TypeFor[time.Time]():
			kind = "time"
		case elem.Kind() == reflect.Struct:
			kind = "{" + keysOf(elem) + "}"
		case elem.Kind() == reflect.Int:
			kind = "number"
		default:
			kind = elem.Kind().String()
		}
		if strings.Contains(options, "omitempty") {
			kind += "?"
		}
		keys = append(keys, name+" "+kind)
	}
	return strings.Join(keys, ", ")
}

func TestTheDigestIsOfTheSetWhateverItsOrder(t *testing.T) {
	t.Parallel()
	digest := func(names ...string) string {
		makers, err := NewMakers(names)
		require.NoError(t, err)
		return makers.Digest()
	}
	require.Regexp(t, "^sha256:[0-9a-f]{64}$", digest("a", "b"))
	require.Equal(t, digest("a", "b"), digest("b", "a", "b"))
	require.NotEqual(t, digest("a", "b"), digest("a"))
	require.NotEqual(t, digest("a", "b"), digest("ab"))
	require.NotEqual(t, digest("a", "A"), digest("a"), "two makers that differ in letter case are two")
	for _, refused := range [][]string{nil, {""}, {"a", " "}, {"a b"}, {"a\nb"}} {
		_, err := NewMakers(refused)
		require.Error(t, err, "%q", refused)
	}
}

func TestAStreamsNameKeepsTheLineOneObject(t *testing.T) {
	t.Parallel()
	const name = "a \"quoted\"\n<name>\\"
	raw, err := json.Marshal(map[string]any{
		"type": "io.nats.jetstream.advisory.v1.api_audit", "id": "e-1", "subject": "$JS.API.STREAM.DELETE." + name, "response": `{"type":"io.nats.jetstream.api.v1.stream_delete_response","success":true}`,
	})
	require.NoError(t, err)
	l, out := newLedger(t)
	l.message(noon, raw)
	require.Equal(t, 1, strings.Count(out.String(), "\n"))
	require.Equal(t, name, out.lines(t, "write")[0]["stream_name"])
	wholeText := strings.Repeat("\ufffd", 340) + "ab"
	for _, row := range []struct {
		name, input, want string
	}{
		{"at the 1 KiB text bound", wholeText, wholeText},
		{"beyond the 1 KiB text bound", wholeText + "\ufffd", wholeText},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				"type": "io.nats.jetstream.advisory.v1.api_audit", "id": "e-" + row.name, "subject": "$JS.API.STREAM.DELETE." + row.input, "response": `{"type":"io.nats.jetstream.api.v1.stream_delete_response","success":true}`,
			})
			require.NoError(t, err)
			l, out := newLedger(t)
			l.message(noon, raw)
			require.Equal(t, row.want, out.lines(t, "write")[0]["stream_name"], row.name)
		})
	}
}

func TestAnAccountPurgesDeleteIsNoMakersWrite(t *testing.T) {
	t.Parallel()
	l, out := newLedger(t)
	l.message(noon, []byte(`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"e-1","client":{"user":"dispatch/example"},"subject":"$JS.API.ACCOUNT.PURGE.$G",`+
		`"response":"{\"type\":\"io.nats.jetstream.api.v1.stream_delete_response\",\"success\":true}"}`))
	lines := out.lines(t, "write")
	require.Len(t, lines, 1)
	require.Equal(t, "delete", lines[0]["verb"])
	require.Equal(t, false, lines[0]["maker"], "the event's client is the stream's last writer, not the one that asked for the purge")
}

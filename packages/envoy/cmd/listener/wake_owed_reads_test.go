package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The sweeps' KV reads are counted from the JetStream API requests themselves: a subscription
// receives a copy of each request any connection sends.

type owedReads struct {
	t                        *testing.T
	watch, via               *natsgo.Conn
	entryGets, recordGets    *natsgo.Subscription
	lists                    *natsgo.Subscription
	sessions                 string
	marks                    int
	records, entries, listed int
}

func watchOwedReads(t *testing.T, url string, via *natsgo.Conn, sessions string) *owedReads {
	t.Helper()
	watch := testnats.Connect(t, url)
	reads := &owedReads{t: t, watch: watch, via: via, sessions: sessions}
	subscribe := func(subject string) *natsgo.Subscription {
		sub, err := watch.SubscribeSync(subject)
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	reads.entryGets = subscribe("$JS.API.DIRECT.GET.KV_" + bus.LegionAgentBucket + ".>")
	reads.recordGets = subscribe("$JS.API.*.GET.KV_" + bus.OwedWakeBucket + ".>")
	reads.lists = subscribe("$JS.API.CONSUMER.CREATE.KV_" + bus.OwedWakeBucket + ".>")
	if err := watch.Flush(); err != nil {
		t.Fatal(err)
	}
	return reads
}

func (r *owedReads) drain() (records, entries, lists int) {
	r.t.Helper()
	// A request the server answers in line can be answered before its copy reaches the watch
	// connection, so a round trip there proves nothing. The server routes a connection's messages
	// in order, so a marker sent after the requests on their own connection comes after every copy.
	r.marks++
	mark := fmt.Sprintf("$JS.API.DIRECT.GET.KV_%s.$KV.%s.mark.%d", bus.LegionAgentBucket, bus.LegionAgentBucket, r.marks)
	if err := r.via.Publish(mark, nil); err != nil {
		r.t.Fatal(err)
	}
	for {
		msg, err := r.entryGets.NextMsg(10 * time.Second)
		if err != nil {
			r.t.Fatalf("wait for the marker %s: %v", mark, err)
		}
		if msg.Subject == mark {
			break
		}
		if strings.Contains(msg.Subject, ".$KV."+bus.LegionAgentBucket+".session."+r.sessions) {
			entries++
		}
	}
	pending := func(sub *natsgo.Subscription, count func(*natsgo.Msg) bool) int {
		queued, _, err := sub.Pending()
		if err != nil {
			r.t.Fatal(err)
		}
		counted := 0
		for range queued {
			msg, err := sub.NextMsg(time.Second)
			if err != nil {
				r.t.Fatal(err)
			}
			if count(msg) {
				counted++
			}
		}
		return counted
	}
	records = pending(r.recordGets, func(*natsgo.Msg) bool { return true })
	lists = pending(r.lists, func(msg *natsgo.Msg) bool { return bytes.Contains(msg.Data, []byte("$KV."+bus.OwedWakeBucket+".")) })
	r.records, r.entries, r.listed = r.records+records, r.entries+entries, r.listed+lists
	return records, entries, lists
}

func (r *owedReads) skip() int {
	r.t.Helper()
	// What no sweep read: the owe calls' own reads. It answers the owed records they read.
	records, entries, listed := r.records, r.entries, r.listed
	read, _, _ := r.drain()
	r.records, r.entries, r.listed = records, entries, listed
	return read
}

func TestOwedWakeSweepsMakeNoMoreThanSeventeenLookupsForEachWakeIn12Hours(t *testing.T) {
	t.Parallel()
	const (
		// The plan's cost test: about 6,000 owed wakes over 12 h, each looked up at most 17 times in
		// 12 h (at 0, then 1, 2, 4, 8, 16 and 32 minutes later, then hourly), about 102,000 in all.
		// 500 sessions follow 12 topics each, a wake an hour per session, so each record holds wakes
		// of different ages.
		sessions    = 500
		topicsEach  = 12
		wakes       = sessions * topicsEach
		window      = 12 * time.Hour
		lookupsEach = 17
	)
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	clk := handoffClock(t, h)
	owed, lost := watchOwedWakes(t, h)
	retried := watchOwedWakeRetries(t, h)
	ctx := testwait.Context(t)
	prefix := "ses_owed_cost_" + id.New() + "_"
	reads := watchOwedReads(t, rig.url, rig.harness.client.Conn, prefix)

	h.sweepOwed(ctx, true)
	if bound := owedWakeBoundOf(h); bound <= window {
		t.Fatalf("the start sweep read the stream's maximum age as %s, want more than the %s window", bound, window)
	}
	if _, _, lists := reads.drain(); lists != 1 {
		t.Fatalf("control: the start sweep's list of the owed records counted %d lists, want 1: the instrument cannot see the list", lists)
	}
	start := clk.Now()
	every := window / wakes
	made, ownReads, sweeps := 0, 0, 0
	// A report carries a wall-clock time; the hand-off's clock dates its owing and its retries.
	reported := time.Now()
	end := start.Add(window)
	for tick := 1; ; tick++ {
		now := start.Add(time.Duration(tick) * owedWakeSweep)
		if now.After(end) {
			break
		}
		for ; made < wakes && !start.Add(time.Duration(made)*every).After(now); made++ {
			clk.Set(start.Add(time.Duration(made) * every))
			session := fmt.Sprintf("%s%d", prefix, made%sessions)
			topic := fmt.Sprintf("notifications.team.owed-cost-%d", made/sessions)
			key := followedWakeID(session, topic, reported)
			item, ok := wakeReportEnvelope(logging.New("test"), wakeReport{Kind: wakeKindFollowed, Session: session, Topic: topic, At: reported.UnixMilli()}, keyedEventID(key), key)
			if !ok {
				t.Fatal("build a followed-topic wake")
			}
			if err := h.owe(ctx, item, true, false); err != nil {
				t.Fatalf("keep %s's wake owed: %v", session, err)
			}
		}
		clk.Set(now)
		ownReads += reads.skip()
		h.sweepTick(ctx, tick)
		sweeps++
		records, entries, lists := reads.drain()
		switch {
		case lists == 0 && records != entries:
			t.Fatalf("sweep %d listed nothing and read %d owed records and %d registry entries, want one entry for each record", tick, records, entries)
		case lists != 0 && records != 0:
			t.Fatalf("sweep %d listed every record and read %d of them one by one besides, want none", tick, records)
		}
	}
	if ownReads < wakes {
		t.Fatalf("control: owing %d wakes read %d owed records, want at least one each: the instrument cannot see a record's read", wakes, ownReads)
	}
	h.sweepOwed(ctx, true)
	reads.drain()
	tries := retried()
	t.Logf("%d wakes over %s in %d records, %d sweeps: %d registry lookups by the sweeps, %d wake retries, %d record reads, %d lists",
		wakes, window, sessions, sweeps, reads.entries, tries, reads.records, reads.listed)
	// Each wake was looked up once when it was owed, before the listener kept it owed.
	if most := wakes * (lookupsEach - 1); reads.entries > most {
		t.Errorf("the sweeps looked up registry entries %d times, want at most %d: with each wake's first lookup, at most %d for each of %d wakes", reads.entries, most, lookupsEach, wakes)
	}
	if most := int64(wakes * (lookupsEach - 1)); tries > most {
		t.Errorf("the sweeps retried owed wakes %d times, want at most %d: each wake at most %d times in %s after its first lookup", tries, most, lookupsEach-1, window)
	}
	if want := 1 + int(window/time.Hour) + 1; reads.listed != want {
		t.Errorf("the sweeps listed every owed record %d times, want %d: at the start, once an hour and once at the end", reads.listed, want)
	}
	if kept, gone := owed(), lost(wakeLostExpiredUnresolved); kept != wakes || gone != 0 {
		t.Errorf("after %s, %d wakes are owed and %d lost, want all %d still owed", window, kept, gone, wakes)
	}
}

func TestOwedWakeLandingsRunBesideTheSweeps(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	h.landed = make(chan string, owedWakeHints)
	ctx := testwait.Context(t)
	at := time.Now()
	var sessions []string
	for i := range 16 {
		session := fmt.Sprintf("ses_owed_beside_%d_%s", i, id.New())
		topic := owedTopic("beside")
		key := followedWakeID(session, topic, at)
		item, ok := wakeReportEnvelope(logging.New("test"), wakeReport{Kind: wakeKindFollowed, Session: session, Topic: topic, At: at.UnixMilli()}, keyedEventID(key), key)
		if !ok {
			t.Fatal("build a followed-topic wake")
		}
		if err := h.owe(ctx, item, true, false); err != nil {
			t.Fatalf("keep %s's wake owed: %v", session, err)
		}
		sessions = append(sessions, session)
	}
	for _, session := range sessions {
		h.entriesLanded(legionagents.Entry{SessionID: session})
	}
	lifetime, stop := context.WithCancel(context.Background())
	done := startOwedWakes(lifetime, h, time.Millisecond)
	testwait.Eventually(t, "the start sweep to read the stream's maximum age, and every landing to be taken", func() bool {
		return owedWakeBoundOf(h) > 0 && len(h.landed) == 0
	})
	stop()
	testwait.Receive(t, "the owed-wake pass to stop", done)
}

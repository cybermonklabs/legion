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
	t                       *testing.T
	watch, via              *natsgo.Conn
	gets, creates           *natsgo.Subscription
	sessions                string
	marks                   int
	records, entries, lists int
}

func watchOwedReads(t *testing.T, url string, via *natsgo.Conn, sessions string) *owedReads {
	t.Helper()
	watch := testnats.Connect(t, url)
	reads := &owedReads{t: t, watch: watch, via: via, sessions: sessions}
	var err error
	if reads.gets, err = watch.SubscribeSync("$JS.API.DIRECT.GET.KV_" + bus.LegionAgentBucket + ".>"); err != nil {
		t.Fatal(err)
	}
	if reads.creates, err = watch.SubscribeSync("$JS.API.CONSUMER.CREATE.KV_" + bus.LegionAgentBucket + ".>"); err != nil {
		t.Fatal(err)
	}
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
		msg, err := r.gets.NextMsg(10 * time.Second)
		if err != nil {
			r.t.Fatalf("wait for the marker %s: %v", mark, err)
		}
		if msg.Subject == mark {
			break
		}
		switch {
		case strings.Contains(msg.Subject, ".$KV."+bus.LegionAgentBucket+"."+bus.LegionOwedWakeKeys):
			records++
		case strings.Contains(msg.Subject, ".$KV."+bus.LegionAgentBucket+".session."+r.sessions):
			entries++
		}
	}
	pending, _, err := r.creates.Pending()
	if err != nil {
		r.t.Fatal(err)
	}
	for range pending {
		msg, err := r.creates.NextMsg(time.Second)
		if err != nil {
			r.t.Fatal(err)
		}
		if bytes.Contains(msg.Data, []byte("$KV."+bus.LegionAgentBucket+"."+bus.LegionOwedWakeKeys)) {
			lists++
		}
	}
	r.records, r.entries, r.lists = r.records+records, r.entries+entries, r.lists+lists
	return records, entries, lists
}

func (r *owedReads) skip() {
	r.t.Helper()
	// What the owe calls read, which no sweep made.
	records, entries, lists := r.records, r.entries, r.lists
	r.drain()
	r.records, r.entries, r.lists = records, entries, lists
}

func TestOwedWakeSweepsReadEachDueRecordAndItsEntryOnceAndListEveryRecordHourly(t *testing.T) {
	t.Parallel()
	const (
		sessions       = 24
		topicsEach     = 2
		arrivalsWindow = 12 * time.Hour
	)
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	clk := handoffClock(t, h)
	owed, lost := watchOwedWakes(t, h)
	ctx := testwait.Context(t)
	prefix := "ses_owed_reads_" + id.New() + "_"
	reads := watchOwedReads(t, rig.url, rig.harness.client.Conn, prefix)

	h.sweepOwed(ctx, true)
	bound := h.bound()
	if bound <= 0 {
		t.Fatalf("the start sweep read the stream's maximum age as %s", bound)
	}
	if _, _, lists := reads.drain(); lists != 1 {
		t.Fatalf("control: the start sweep's list of the owed records counted %d lists, want 1: the instrument cannot see the list", lists)
	}
	start := clk.Now()
	every := arrivalsWindow / sessions
	end := start.Add(arrivalsWindow + bound + 2*owedRetryMax)
	made, maxEntries, sweeps := 0, 0, 0
	for tick := 1; clk.Now().Before(end); tick++ {
		clk.Advance(owedWakeSweep)
		for made < sessions && !start.Add(time.Duration(made)*every).After(clk.Now()) {
			session := fmt.Sprintf("%s%d", prefix, made)
			for topic := range topicsEach {
				subject := fmt.Sprintf("notifications.team.owed-reads-%d", topic)
				key := followedWakeID(session, subject, clk.Now())
				item, ok := wakeReportEnvelope(logging.New("test"), wakeReport{Kind: wakeKindFollowed, Session: session, Topic: subject, At: clk.Now().UnixMilli()}, keyedEventID(key), key)
				if !ok {
					t.Fatal("build a followed-topic wake")
				}
				if err := h.owe(ctx, item, true); err != nil {
					t.Fatalf("keep %s's wake owed: %v", session, err)
				}
			}
			made++
		}
		reads.skip()
		h.sweepTick(ctx, tick)
		sweeps++
		records, entries, lists := reads.drain()
		switch {
		case lists == 0 && records != entries:
			t.Fatalf("sweep %d listed nothing and read %d owed records and %d registry entries, want one entry for each record", tick, records, entries)
		case lists != 0 && records != 0:
			t.Fatalf("sweep %d listed every record and read %d of them one by one besides, want none", tick, records)
		}
		maxEntries = max(maxEntries, entries)
	}
	hours := int(end.Sub(start) / time.Hour)
	// A record past its first hour is read once an hour; in its first, at 1, 3, 7, 15, 31 and 63
	// minutes; and once past the bound, when it ends.
	most := sessions * (6 + int(bound/owedRetryMax) + 2)
	least := sessions * int(bound/owedRetryMax)
	t.Logf("%d records of %d wakes over %d sweeps (%d h, bound %s): %d record reads, %d entry reads (at most %d in one sweep), %d lists",
		sessions, sessions*topicsEach, sweeps, hours, bound, reads.records, reads.entries, maxEntries, reads.lists)
	if reads.entries > most || reads.entries < least {
		t.Errorf("the sweeps read %d registry entries, want from %d to %d: one for each record at each of its retries", reads.entries, least, most)
	}
	if maxEntries > sessions {
		t.Errorf("one sweep read %d registry entries, want at most one for each of the %d records", maxEntries, sessions)
	}
	if want := 1 + hours; reads.lists != want {
		t.Errorf("the sweeps listed every owed record %d times over %d hours, want %d: at the start and once an hour", reads.lists, hours, want)
	}
	if gone := lost("lost_expired_unresolved"); gone != sessions*topicsEach {
		t.Errorf("%d owed wakes counted lost past the bound, want all %d", gone, sessions*topicsEach)
	}
	h.sweepOwed(ctx, true)
	if left := owed(); left != 0 {
		t.Errorf("%d wakes still owed past the bound, want none", left)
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
		if err := h.owe(ctx, item, true); err != nil {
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

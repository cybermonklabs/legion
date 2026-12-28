package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type owedReads struct {
	t                        *testing.T
	watch, via               *natsgo.Conn
	entryGets, recordGets    *natsgo.Subscription
	lists                    *natsgo.Subscription
	streamInfo               *natsgo.Subscription
	sessions                 string
	marks                    int
	records, entries, listed int
	streamReads              int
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
	reads.streamInfo = subscribe("$JS.API.STREAM.INFO." + bus.Stream)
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
	r.streamReads += pending(r.streamInfo, func(*natsgo.Msg) bool { return true })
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
	const cohorts = 6
	for cohort := range cohorts {
		t.Run(fmt.Sprint(cohort), func(t *testing.T) {
			t.Parallel()
			checkOwedWakeSweepCost(t, cohort, cohorts)
		})
	}
}

func checkOwedWakeSweepCost(t *testing.T, cohort, cohorts int) {
	t.Helper()
	const (
		totalWakes  = 6000
		window      = 12 * time.Hour
		lookupsEach = 17
	)
	wakes := totalWakes / cohorts
	server, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	go server.Start()
	t.Cleanup(server.WaitForShutdown)
	t.Cleanup(server.Shutdown)
	if !server.ReadyForConnections(5 * time.Second) {
		t.Fatal("the cost test's JetStream server did not start")
	}
	url := server.ClientURL()
	rig := newWakeCopiesRigOn(t, newSenderLimitRigOn(t, setupPublishTestClientOn(t, url), url))
	h := rig.deps.handoff
	second := restartedHandoff(t, rig)
	second.clock = h.clock
	routePrivateWakes(t, h, "ACME")
	routePrivateWakes(t, second, "ACME")
	clk := handoffClock(t, h)
	owed, lost := watchOwedWakes(t, h)
	retried := watchOwedWakeRetries(t, h)
	secondRetried := watchOwedWakeRetries(t, second)
	ctx := testwait.Context(t)
	prefix := "ses_owed_cost_" + id.New() + "_"
	reads := watchOwedReads(t, rig.url, rig.harness.client.Conn, prefix)
	if _, err := h.client.JS().StreamInfo(bus.Stream); err != nil {
		t.Fatal(err)
	}
	reads.drain()
	if got := reads.streamReads; got != 1 {
		t.Fatalf("control: counted %d requests for one stream read", got)
	}
	reads.streamReads = 0

	h.sweepOwed(ctx, true)
	if bound := owedWakeBoundOf(h); bound <= window {
		t.Fatalf("the start sweep read the stream's maximum age as %s, want more than the %s window", bound, window)
	}
	if _, _, lists := reads.drain(); lists != 1 {
		t.Fatalf("control: the start sweep's list of the owed records counted %d lists, want 1: the instrument cannot see the list", lists)
	}
	start := clk.Now()
	every := window / totalWakes
	made, ownReads, sweeps := 0, 0, 0
	// A report carries a wall-clock time; the hand-off's clock dates its owing and its retries.
	reported := time.Now()
	end := start.Add(window)
	madeAt := func(made int) time.Time {
		return start.Add(time.Duration(made*cohorts+cohort) * every)
	}
	const topic = "notifications.team.owed-cost"
	for tick := 1; ; tick++ {
		now := start.Add(time.Duration(tick) * owedWakeSweep)
		if now.After(end) {
			break
		}
		for ; made < wakes && !madeAt(made).After(now); made++ {
			clk.Set(madeAt(made))
			session := fmt.Sprintf("%s%d", prefix, made)
			report := wakeReport{Kind: wakeKindFollowed, Session: session, Topic: topic, At: reported.UnixMilli()}
			if err := h.owe(ctx, owedWake{Key: followedWakeID(session, topic, reported), Report: report}); err != nil {
				t.Fatalf("keep %s's wake owed: %v", session, err)
			}
		}
		clk.Set(now)
		ownReads += reads.skip()
		h.sweepTick(ctx, tick)
		second.sweepTick(ctx, tick)
		sweeps++
		reads.drain()
	}
	if ownReads < wakes {
		t.Fatalf("control: owing %d wakes read %d owed records, want at least one each: the instrument cannot see a record's read", wakes, ownReads)
	}
	h.sweepOwed(ctx, true)
	reads.drain()
	tries := retried() + secondRetried()
	t.Logf("%d wakes over %s, %d sweeps per listener: %d registry lookups, %d retries, %d record reads, %d lists, %d stream reads",
		wakes, window, sweeps, reads.entries, tries, reads.records, reads.listed, reads.streamReads)
	wantRefreshes := 2 + 2*(sweeps/60)
	if reads.streamReads != wantRefreshes {
		t.Errorf("unresolved wakes: saw %d stream reads, want exactly %d retention refreshes", reads.streamReads, wantRefreshes)
	}
	// Each wake was looked up once when it was owed, before the listener kept it owed.
	if most := wakes * (lookupsEach - 1); reads.entries > most {
		t.Errorf("the sweeps looked up registry entries %d times, want at most %d: with each wake's first lookup, at most %d for each of %d wakes", reads.entries, most, lookupsEach, wakes)
	} else if reads.entries < wakes {
		t.Errorf("only %d registry lookups for %d wakes; the probe must observe real retries", reads.entries, wakes)
	}
	if most := int64(wakes * (lookupsEach - 1)); tries > most {
		t.Errorf("the sweeps retried owed wakes %d times, want at most %d: each wake at most %d times in %s after its first lookup", tries, most, lookupsEach-1, window)
	}
	if kept, gone := owed(), lost(wakeLostExpiredUnresolved); kept != int64(wakes) || gone != 0 {
		t.Errorf("after %s, %d wakes are owed and %d lost, want all %d still owed", window, kept, gone, wakes)
	}

	probe := prefix + "0"
	rig.agentOf(t, probe, "acme")
	reads.drain()
	before := reads.streamReads
	h.settleLanded(ctx, probe)
	reads.drain()
	if replayReads := reads.streamReads - before; replayReads != 2 {
		t.Errorf("one replay that stored a copy read the stream %d times, want two duplicate-window reads", replayReads)
	}
	requirePrivateWakeAlone(t, "the replay after the registry entry landed", followedCopiesOn(t, h.client, probe, topic),
		followedRaised(probe, topic), owedPrivateLane)
}

func TestOwedWakeRetryTimeIsSharedByTwoListeners(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	first, second := rig.deps.handoff, restartedHandoff(t, rig)
	second.clock = first.clock
	clk := handoffClock(t, first)
	const session = "ses_owed_shared_schedule"
	ctx := testwait.Context(t)
	if err := first.owe(ctx, owedWake{Key: agentWakeID(session, messageKeyOf("shared-schedule")),
		Report: wakeReport{Session: session, Kind: wakeKindAgent, At: time.Now().UnixMilli()}}); err != nil {
		t.Fatal(err)
	}
	second.sweepOwed(ctx, true)
	reads := watchOwedReads(t, rig.url, rig.harness.client.Conn, session)
	clk.Advance(time.Minute)
	first.sweepOwed(ctx, false)
	if _, count, _ := reads.drain(); count != 1 {
		t.Fatalf("control: first listener made %d registry lookups at the retry time, want 1", count)
	}
	second.sweepOwed(ctx, false)
	if _, count, _ := reads.drain(); count != 0 {
		t.Fatalf("second listener made %d registry lookups after the retry was rescheduled, want 0", count)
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
		report := wakeReport{Kind: wakeKindFollowed, Session: session, Topic: topic, At: at.UnixMilli()}
		if err := h.owe(ctx, owedWake{Key: key, Report: report}); err != nil {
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

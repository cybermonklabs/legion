package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	broadTopics  = []string{"notifications.team.broad", "notifications.github.broad.pr.1"}
	broadFollows = []string{"notifications.team.broad", "notifications.github.broad.>"}
)

const (
	broadFollowers = 50
	broadSender    = "ses_bench_sender"
)

// BenchmarkRecipientCountsOnBroadTopics times the recipient counts of one publish on each of
// broadTopics (recipientCounts), followed by broadFollowers live sessions, beside 20,000 or
// 200,000 remembered sessions that follow neither topic: each one a known-session record and an
// interest row on topics of its own. The interest rows lie on 1 machine or on 50. A count whose
// work follows the topic's followers costs the same at either number of remembered sessions, and a
// count that walks each machine's tree of topics in turn costs more on 50 machines than on 1.
//
// Each sub-benchmark fills the three stores the counts read before its timer starts
// (openFilledStores) and checks that both counts name every follower. Its loop is b.Loop, so the
// sub-benchmark's function runs once for each -count and fills the stores once, not once for each
// b.N round.
func BenchmarkRecipientCountsOnBroadTopics(b *testing.B) {
	for _, remembered := range []int{20_000, 200_000} {
		b.Run(fmt.Sprintf("remembered=%d", remembered), func(b *testing.B) {
			for _, machines := range []int{1, 50} {
				b.Run(fmt.Sprintf("machines=%d", machines), func(b *testing.B) {
					benchmarkRecipientCounts(b, remembered, machines)
				})
			}
		})
	}
}

func benchmarkRecipientCounts(b *testing.B, remembered, machines int) {
	_, uri := testnats.Start(b)
	now := time.Now()
	deps := openFilledStores(b, uri, now, broadTopicRecords(remembered, machines, now))
	ctx := b.Context()
	for _, topic := range broadTopics {
		recipients, connected := recipientCounts(ctx, deps, topic, broadSender, true)
		if recipients == nil || connected == nil || *recipients != broadFollowers || *connected != broadFollowers {
			b.Fatalf("a publish on %s counts %s recipients, %s of them connected; want %d of %d",
				topic, countText(recipients), countText(connected), broadFollowers, broadFollowers)
		}
	}
	runtime.GC()
	b.ReportAllocs()
	for b.Loop() {
		for _, topic := range broadTopics {
			recipientCounts(ctx, deps, topic, broadSender, true)
		}
	}
}

func broadTopicRecords(remembered, machines int, now time.Time) storedRecords {
	machine := func(i int) string { return fmt.Sprintf("bench-machine-%02d", i%machines) }
	records := storedRecords{
		interests: make([]store.Interest, 0, broadFollowers+remembered),
		known:     make([]session.KnownSession, 0, broadFollowers+remembered),
		entries:   make([]session.SessionEntry, 0, broadFollowers),
	}
	for i := range broadFollowers {
		id := fmt.Sprintf("ses_bench_follower_%02d", i)
		topics := append([]string{contracts.LegacyAgentSubject(id)}, broadFollows...)
		records.follows(id, topics, now)
		records.row(id, machine(i), topics, now)
		records.entry(id, machine(i), now)
	}
	nearMisses := [...]string{
		"notifications.github.broad.pr.1.*",
		"notifications.github.broad.pr.*.review",
		"notifications.github.broad.*.1.comment",
		"notifications.github.broad.*.*.mention",
		"notifications.github.*.pr.1.*",
		"notifications.github.*.pr.*.review",
		"notifications.github.*.*.1.comment",
		"notifications.github.*.*.*.mention",
		"notifications.team.*.oncall",
	}
	stoppedAt := now.Add(-24 * time.Hour)
	for i := range remembered {
		id := fmt.Sprintf("ses_bench_remembered_%06d", i)
		topics := []string{
			contracts.LegacyAgentSubject(id),
			fmt.Sprintf("notifications.github.repo-%03d.>", i%1000),
			fmt.Sprintf("notifications.team.squad-%03d", i%1000),
			nearMisses[i%len(nearMisses)],
		}
		records.follows(id, topics, stoppedAt)
		records.row(id, machine(i), topics, stoppedAt)
	}
	return records
}

type storedRecords struct {
	interests []store.Interest
	known     []session.KnownSession
	entries   []session.SessionEntry
}

func (r *storedRecords) follows(sessionID string, topics []string, seen time.Time) {
	r.known = append(r.known, session.KnownSession{SessionID: sessionID, Title: sessionID, Topics: topics, LastSeen: seen.UnixMilli()})
}

func (r *storedRecords) row(sessionID, machine string, topics []string, updated time.Time) {
	r.interests = append(r.interests, store.Interest{
		SessionID: sessionID,
		MachineID: machine,
		Dir:       "/count/" + sessionID,
		Topics:    topics,
		UpdatedAt: updated.UnixMilli(),
		Stopped:   machine == "",
	})
}

func (r *storedRecords) entry(sessionID, machine string, heartbeat time.Time) {
	r.entries = append(r.entries, session.SessionEntry{
		SessionID: sessionID,
		MachineID: machine,
		Dir:       "/count/" + sessionID,
		UpdatedAt: heartbeat.UnixMilli(),
		Projects:  []string{},
	})
}

func openFilledStores(tb testing.TB, uri string, now time.Time, records storedRecords) *listenerDeps {
	tb.Helper()
	conn := bustest.Connect(tb, uri)
	tb.Cleanup(conn.Close)
	for _, config := range []*natsgo.KeyValueConfig{
		{Bucket: bus.InterestBucket, Storage: natsgo.FileStorage},
		{Bucket: bus.KnownSessionBucket, TTL: session.KnownSessionRetention, Storage: natsgo.FileStorage},
		{Bucket: bus.SessionBucket, TTL: session.BucketMaxAge, Storage: natsgo.FileStorage},
	} {
		testnats.CreateKeyValueOn(tb, conn, config)
	}
	fillBuckets(tb, conn, records)

	quiet := slog.New(slog.DiscardHandler)
	standing := clocktest.New(now)
	wait := untilGiveUp(tb)
	registry, err := store.Open(tb.Context(), conn, store.WithReplicas(1), store.WithLogger(quiet), store.WithClock(standing.Now), store.WithRequestWait(wait))
	if err != nil {
		tb.Fatalf("open the interest registry: %v", err)
	}
	tb.Cleanup(registry.StopWatch)
	known, err := session.OpenKnownSessions(tb.Context(), conn, session.WithKnownSessionReplicas(1), session.WithKnownSessionLogger(quiet),
		session.WithKnownSessionClock(standing.Now), session.WithKnownSessionOpenWait(wait), session.WithKnownSessionServeWait(wait))
	if err != nil {
		tb.Fatalf("open the known-session store: %v", err)
	}
	tb.Cleanup(known.StopWatch)
	sessions, err := session.OpenSessionRegistry(tb.Context(), conn, session.WithSessionReplicas(1), session.WithSessionLogger(quiet),
		session.WithSessionClock(standing.Now), session.WithSessionRequestWait(wait))
	if err != nil {
		tb.Fatalf("open the session registry: %v", err)
	}
	tb.Cleanup(sessions.StopWatch)
	testwait.Until(tb, "the three stores a count reads to complete their first reads of the filled buckets", func() (bool, bool) {
		answers := known.Opened() && registry.Servable() == nil && sessions.Servable() == nil
		return answers, answers
	})
	requireStoresHold(tb, registry, known, sessions, records, now)
	return &listenerDeps{registry: registry, sessions: sessions, known: known}
}

func fillBuckets(tb testing.TB, conn *natsgo.Conn, records storedRecords) {
	tb.Helper()
	failed := make(chan error, 1)
	js, err := conn.JetStream(testnats.MaxWait(tb), natsgo.PublishAsyncMaxPending(1024),
		natsgo.PublishAsyncErrHandler(func(_ natsgo.JetStream, msg *natsgo.Msg, err error) {
			select {
			case failed <- fmt.Errorf("write %s: %w", msg.Subject, err):
			default:
			}
		}))
	if err != nil {
		tb.Fatalf("open JetStream: %v", err)
	}
	put := func(bucket, key string, value any) {
		data, err := json.Marshal(value)
		if err != nil {
			tb.Fatalf("encode %s's record of %s: %v", bucket, key, err)
		}
		if _, err := js.PublishAsync("$KV."+bucket+"."+key, data, natsgo.StallWait(time.Minute)); err != nil {
			tb.Fatalf("write %s's record of %s: %v", bucket, key, err)
		}
	}
	for _, row := range records.interests {
		put(bus.InterestBucket, row.SessionID, row)
	}
	for _, record := range records.known {
		put(bus.KnownSessionBucket, record.SessionID, record)
	}
	for _, entry := range records.entries {
		put(bus.SessionBucket, entry.SessionID, entry)
	}
	testwait.Receive(tb, "the server to acknowledge every record written to the buckets", js.PublishAsyncComplete())
	select {
	case err := <-failed:
		tb.Fatal(err)
	default:
	}
}

func requireStoresHold(tb testing.TB, registry *store.Registry, known *session.KnownSessions, sessions *session.SessionRegistry, records storedRecords, now time.Time) {
	tb.Helper()
	held := 0
	for _, stopped := range []bool{false, true} {
		rows, err := registry.CountInterests(stopped)
		if err != nil {
			tb.Fatalf("count the interest rows: %v", err)
		}
		held += rows
	}
	if held != len(records.interests) {
		tb.Fatalf("the interest registry holds %d rows, want the %d written", held, len(records.interests))
	}
	if got := sessions.CacheSize(); got != len(records.entries) {
		tb.Fatalf("the session registry holds %d entries, want the %d written", got, len(records.entries))
	}
	cutoff := now.Add(-session.KnownSessionRetention).UnixMilli()
	for _, record := range records.known {
		if _, found := known.Get(record.SessionID); found != (record.LastSeen >= cutoff) {
			tb.Fatalf("the known-session store answers %s's record: %t; want %t, for a record written %s before the store's clock",
				record.SessionID, found, !found, now.Sub(time.UnixMilli(record.LastSeen)))
		}
	}
}

func countText(count *int) string {
	if count == nil {
		return "no"
	}
	return strconv.Itoa(*count)
}

// BenchmarkDurableNeedsDeliveryCIAndPR compares the shared listener's decision with 4,984
// interests, including one stopped GitHub wildcard follower. The PR must wake that follower;
// the CI copy must not.
func BenchmarkDurableNeedsDeliveryCIAndPR(b *testing.B) {
	_, uri := testnats.Start(b)
	now := time.Now()
	var records storedRecords
	for i := range 4983 {
		id := fmt.Sprintf("ses_bench_%d", i)
		records.row(id, "", []string{fmt.Sprintf("notifications.team.bench-%d", i)}, now)
	}
	records.row("ses_bench_github", "", []string{"notifications.github.acme.widgets.>"}, now)
	deps := openFilledStores(b, uri, now, records)
	cfg := listenerDeliveryHandlerConfig{
		registry: deps.registry, sessions: deps.sessions, machineID: "bench-machine",
		followedWakes: &followedWakeMemo{}, now: func() time.Time { return now },
	}
	ci := "notifications.github.acme.widgets.ci.workflow_job.completed"
	pr := "notifications.github.acme.widgets.pr.7"
	if verdict, _ := durableNeedsDelivery(cfg, ci, 1, false); verdict != durableAcknowledge {
		b.Fatalf("CI copy verdict = %v, want acknowledge", verdict)
	}
	if verdict, _ := durableNeedsDelivery(cfg, pr, 1, false); verdict != durableDeliver {
		b.Fatalf("PR verdict = %v, want delivery", verdict)
	}
	runtime.GC()
	for _, row := range []struct{ name, subject string }{{"ci", ci}, {"pr", pr}} {
		b.Run(row.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				durableNeedsDelivery(cfg, row.subject, 1, false)
			}
		})
	}
}

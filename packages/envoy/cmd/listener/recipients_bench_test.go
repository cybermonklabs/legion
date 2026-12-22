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

// broadTopics are the topics each op of BenchmarkRecipientCountsOnBroadTopics counts the
// recipients of, and broadFollows the topics each of their followers follows them by: a team topic
// named as it is spelled, which the count's literal shortcut answers (recipientJudgment.keeps), and
// a GitHub topic followed through a wildcard, which the count judges topic by topic.
var (
	broadTopics  = []string{"notifications.team.broad", "notifications.github.broad.pr.1"}
	broadFollows = []string{"notifications.team.broad", "notifications.github.broad.>"}
)

const (
	// broadFollowers is how many live sessions follow broadTopics.
	broadFollowers = 50
	// broadSender is the sender of each publish the benchmark counts: no record names it, so every
	// follower is a recipient.
	broadSender = "ses_bench_sender"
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

// benchmarkRecipientCounts is one sub-benchmark of BenchmarkRecipientCountsOnBroadTopics, on a
// NATS server of its own.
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
	// The fill leaves garbage in proportion to the records it wrote; collecting it before the loop
	// keeps the loop from paying for it, so the case of 200,000 records times its counts and not
	// its fill.
	runtime.GC()
	b.ReportAllocs()
	for b.Loop() {
		for _, topic := range broadTopics {
			recipientCounts(ctx, deps, topic, broadSender, true)
		}
	}
}

// broadTopicRecords is the benchmark's records: broadFollowers sessions that follow broadTopics,
// each live, with a known-session record, an interest row and a session entry, and remembered
// sessions that stopped a day ago, each with a known-session record and an interest row on its own
// agent subject, one of a thousand team topics, a wildcard over one of a thousand GitHub
// repositories and one of nine wildcards that part from a topic of broadTopics only past its last
// token (nearMisses), none of which matches broadTopics. The interest rows go to machines machines
// by turns.
//
// Each of nearMisses is a topic of broadTopics with one token more, so it matches neither topic,
// and with none, some or all of that topic's last tokens replaced by `*`: the eight GitHub ones are
// every choice of the token or `*` at each of the last three tokens of
// notifications.github.broad.pr.1, and the team one replaces the last token of
// notifications.team.broad. A walk of either topic through a tree of the stored topics by token
// (internal/store's subject index) so enters every branch the ones that extend it add, down to the
// topic's last token, where each of them still has a token left. Remembered session i follows
// nearMisses[i%9] in its record and its row, and its row lies on machine i%machines: 9 and 50
// share no factor, so the first nine remembered sessions on each of 50 machines follow all nine,
// as those on one machine do, and the sessions and their topics are the same on 1 machine as on
// 50, only the machines their rows and entries name differ.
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

// storedRecords are the records the three stores a count reads are filled with, each in the form
// its bucket stores it: interest rows (store.Interest), known-session records
// (session.KnownSession) and session entries (session.SessionEntry).
type storedRecords struct {
	interests []store.Interest
	known     []session.KnownSession
	entries   []session.SessionEntry
}

// follows is sessionID's known-session record of topics, last written at seen.
func (r *storedRecords) follows(sessionID string, topics []string, seen time.Time) {
	r.known = append(r.known, session.KnownSession{SessionID: sessionID, Title: sessionID, Topics: topics, LastSeen: seen.UnixMilli()})
}

// row is sessionID's interest row of topics, written at updated, naming machine, or stopped where
// machine is empty, as the interest reaper leaves the row of a session gone past its grace
// (store.Interest.Stopped).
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

// entry is sessionID's session entry, registered through machine at heartbeat: the time the
// session registry judges the session's state by (session.StateOf).
func (r *storedRecords) entry(sessionID, machine string, heartbeat time.Time) {
	r.entries = append(r.entries, session.SessionEntry{
		SessionID: sessionID,
		MachineID: machine,
		Dir:       "/count/" + sessionID,
		UpdatedAt: heartbeat.UnixMilli(),
		Projects:  []string{},
	})
}

// openFilledStores fills the interest, known-session and session buckets of the server at uri with
// records, and returns the deps a count reads (recipientCounts): the three stores, each opened over
// its filled bucket by the open the listener calls (store.Open, session.OpenKnownSessions,
// session.OpenSessionRegistry) on a clock that stands at now, once each answers and holds every
// record.
//
// The buckets are filled before any store opens, so each store's first read of its bucket reads
// every record, and the store answers (KnownSessions.Opened, Servable) only once that read has
// completed. A store has no other moment that says it holds a record written after it opened.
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

// fillBuckets writes each of records to its bucket, as the value its store writes, under its
// session's key. The writes are asynchronous publishes to the keys' subjects, as
// startRoleScanServer in internal/store writes its role claim bucket, so the 400,000 records of the
// benchmark's largest case are written in seconds rather than in one round trip each; it returns
// once the server has acknowledged every one.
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

// requireStoresHold fails tb unless each store holds every record written to it that it answers:
// each interest row and session entry, and each known-session record within
// session.KnownSessionRetention of now. A record its store could not decode, and so does not hold,
// would leave a count reading fewer records than the case names.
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

// countText is a recipient count as a failure names it: its number, or "no" for a count left out.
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

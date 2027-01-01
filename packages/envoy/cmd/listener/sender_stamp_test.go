package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestSenderStampNamesTheCurrentRegistration(t *testing.T) {
	t.Parallel()
	const (
		moved     = "ses_stamp_registered_through_a_then_b"
		disagrees = "ses_stamp_whose_record_and_entry_disagree"
		noRow     = "ses_stamp_with_no_interest_record"
		malformed = "ses_stamp_whose_interest_record_this_build_cannot_decode"
		frozen    = "ses_stamp_whose_interest_read_does_not_answer"
		title     = "the sender's title"
	)
	relay := startListenerRelay(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	rig := openStampRig(t, client)
	registry := rig.registry

	first := session.SessionEntry{SelfSubscribed: true, MachineID: "listener-a", Dir: "/work/a", Title: title}
	current := session.SessionEntry{SelfSubscribed: true, MachineID: "listener-b", Dir: "/work/b", Title: title}
	register := rig.register
	recordThrough := func(t *testing.T, sessionID string, registrations ...session.SessionEntry) {
		t.Helper()
		for _, through := range registrations {
			if _, err := registry.Upsert(store.Interest{SessionID: sessionID, MachineID: through.MachineID, Dir: through.Dir}, []string{contracts.LegacyAgentSubject(sessionID)}); err != nil {
				t.Fatalf("register %s through %s: %v", sessionID, through.MachineID, err)
			}
		}
		last := registrations[len(registrations)-1]
		testwait.Eventually(t, "the interest cache to hold "+sessionID+"'s record through "+last.MachineID, func() bool {
			row, held := registry.Cached(sessionID)
			return held && row.MachineID == last.MachineID && row.Dir == last.Dir
		})
	}
	requireStamp := func(t *testing.T, sessionID string, stamp *contracts.EnvelopeSender, want session.SessionEntry, names string) {
		t.Helper()
		if stamp == nil {
			t.Fatalf("stamp of %s is nil, want the session itself", sessionID)
		}
		t.Logf("stamp of %s: session %q title %q machine %q cwd %q", sessionID, stamp.SessionID, stamp.Title, stamp.Machine, stamp.Cwd)
		if stamp.SessionID != sessionID || stamp.Title != title {
			t.Errorf("stamp names session %q with title %q, want %s with %q", stamp.SessionID, stamp.Title, sessionID, title)
		}
		if stamp.Machine != want.MachineID || stamp.Cwd != want.Dir {
			t.Errorf("stamp names machine %q cwd %q, want %s %s: %s", stamp.Machine, stamp.Cwd, want.MachineID, want.Dir, names)
		}
	}

	t.Run("control: a session registered through listener A, then B", func(t *testing.T) {
		register(t, moved, current)
		recordThrough(t, moved, first, current)
		requireStamp(t, moved, rig.stampOnStillClock(t, moved), current, "the current registration")
	})

	t.Run("control: the interest record answers and the session entry names another registration", func(t *testing.T) {
		register(t, disagrees, current)
		recordThrough(t, disagrees, first)
		requireStamp(t, disagrees, rig.stampOnStillClock(t, disagrees), first, "the interest record's, which decides wherever its read answers")
	})

	t.Run("case: the interest read finds no record for a registered session", func(t *testing.T) {
		register(t, noRow, current)
		if _, err := registry.Get(testwait.Context(t), noRow); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("the interest read of %s answers %v, want %v: this row is a read that finds no record", noRow, err, nats.ErrKeyNotFound)
		}
		requireStamp(t, noRow, rig.stampOnStillClock(t, noRow), current, "the session entry's, the current registration")
	})

	t.Run("case: the interest read answers a record this build cannot decode", func(t *testing.T) {
		register(t, malformed, current)
		rig.undecodable(t, malformed)
		requireStamp(t, malformed, rig.stampOnStillClock(t, malformed), current, "the session entry's, the current registration")
	})

	t.Run("case: the bus does not answer the interest read", func(t *testing.T) {
		register(t, frozen, current)
		if _, held := registry.Cached(frozen); held {
			t.Fatalf("the interest cache holds %s: its stamp would not read the bus", frozen)
		}
		relay.arm(frozen, 1)
		fake := clocktest.New(time.Unix(0, 0))
		deadline := fake.Now().Add(senderStampReadTimeout)
		answered := rig.startStamp(t, fake, frozen)
		expireFrozenRoute(t, fake, relay, "the sender stamp read", deadline)
		stamp := testwait.Receive(t, "the sender stamp to use the cached entry after one read window", answered)
		requireStamp(t, frozen, stamp, current, "the session entry's, the current registration")
	})
}

func TestTheSenderStampReadsTheInterestRecordBeforeTheSessionEntry(t *testing.T) {
	t.Parallel()
	const (
		sender  = "ses_stamp_read_order_sender"
		machine = "interest-machine"
		dir     = "/work/interest"
	)
	rig := openStampRig(t, setupPublishTestClient(t))
	registry, sessions := rig.registry, rig.sessions
	endCtx := testwait.Context(t)
	registry.EndWatch(endCtx)
	sessions.EndWatch(endCtx)
	writer, err := store.Open(t.Context(), setupPublishTestClient(t).Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the writing listener's registry: %v", err)
	}
	t.Cleanup(writer.StopWatch)
	if _, err := writer.Upsert(store.Interest{SessionID: sender, MachineID: machine, Dir: dir}, []string{contracts.LegacyAgentSubject(sender)}); err != nil {
		t.Fatalf("write %s's interest record: %v", sender, err)
	}
	if _, held := registry.Cached(sender); held {
		t.Fatalf("the listener's interest cache holds %s: its interest read would not go to the bucket", sender)
	}
	if _, err := sessions.Get(sender); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the listener's session cache answers %s with %v: its entry read would not go to the bucket", sender, err)
	}
	readStarted := stallObservedSessionRead(t, nil, sessions)
	fake := clocktest.New(time.Unix(0, 0))
	deadline := fake.Now().Add(senderStampReadTimeout)
	answered := rig.startStamp(t, fake, sender)
	fake.AwaitArmedAt(t, "the sender stamp read window", deadline)
	if key := testwait.Receive(t, "the sender stamp's session entry read to stall", readStarted); key != sender {
		t.Fatalf("the bucket read %q, want the sender %q", key, sender)
	}
	fake.Set(deadline)
	stamp := testwait.Receive(t, "the sender stamp to return after the entry read expires", answered)
	if stamp == nil {
		t.Fatalf("stamp of %s is nil, want the sender itself", sender)
	}
	t.Logf("stamp of %s: session %q machine %q cwd %q", sender, stamp.SessionID, stamp.Machine, stamp.Cwd)
	if stamp.SessionID != sender || stamp.Machine != machine || stamp.Cwd != dir {
		t.Errorf("stamp names session %q machine %q cwd %q, want %s on %s in %s: the interest record, read before the stalled entry read", stamp.SessionID, stamp.Machine, stamp.Cwd, sender, machine, dir)
	}
}

func TestASenderStampLogsAtWarnTheReadThroughThatDidNotAnswer(t *testing.T) {
	t.Parallel()
	const (
		stampLine          = "listener sender stamp left out what a read-through did not answer within its bound"
		cached             = "ses_stamp_warn_both_cached"
		unknown            = "ses_stamp_warn_no_row"
		malformed          = "ses_stamp_warn_undecodable_record"
		interestUnanswered = "ses_stamp_warn_interest_unanswered"
		titleUnanswered    = "ses_stamp_warn_title_unanswered"
		titleFailed        = "ses_stamp_warn_title_read_failed"
		title              = "the sender's title"
	)
	logs := &lockedBuffer{}
	rig := openStampRig(t, setupPublishTestClient(t), store.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	registry, sessions := rig.registry, rig.sessions

	entry := session.SessionEntry{SelfSubscribed: true, MachineID: "entry-machine", Dir: "/work/entry", Title: title}
	register := func(t *testing.T, sessionID string) {
		t.Helper()
		rig.register(t, sessionID, entry)
	}
	record := func(t *testing.T, sessionID string) {
		t.Helper()
		if _, err := registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "interest-machine", Dir: "/work/interest"}, []string{contracts.LegacyAgentSubject(sessionID)}); err != nil {
			t.Fatalf("write %s's interest record: %v", sessionID, err)
		}
		testwait.Eventually(t, "the interest cache to hold "+sessionID+"'s record", func() bool {
			_, held := registry.Cached(sessionID)
			return held
		})
	}
	uncachedInterest := func(t *testing.T, sessionID string) {
		t.Helper()
		if _, held := registry.Cached(sessionID); held {
			t.Fatalf("the interest cache holds %s: its stamp would read no bucket for the record", sessionID)
		}
	}
	uncachedEntry := func(t *testing.T, sessionID string) {
		t.Helper()
		if _, err := sessions.Get(sessionID); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("the session cache answers %s with %v, want %v: its stamp would read no bucket for the title", sessionID, err, nats.ErrKeyNotFound)
		}
	}
	fake := clocktest.New(time.Unix(0, 0))
	ended, cancel := fake.WithTimeout(testwait.Context(t), 0)
	defer cancel()
	stampLines := func(sessionID string) []map[string]any {
		return linesIn(logs.String(), stampLine, map[string]any{"session_id": sessionID})
	}
	requireNoLine := func(t *testing.T, sessionID, why string) {
		t.Helper()
		if lines := stampLines(sessionID); len(lines) != 0 {
			t.Fatalf("the stamp of %s logged %v, want no line: %s", sessionID, lines, why)
		}
	}
	requireLine := func(t *testing.T, sessionID string, carries ...string) {
		t.Helper()
		lines := stampLines(sessionID)
		if len(lines) != 1 {
			t.Fatalf("the stamp of %s logged %d lines %q, want 1:\n%s", sessionID, len(lines), stampLine, logs.String())
		}
		assertRecordFields(t, lines[0], map[string]any{"level": "WARN", "bound": float64(senderStampReadTimeout)})
		for _, want := range carries {
			assertRecordErrorCarries(t, lines[0], want)
		}
	}

	t.Run("control: both caches hold the sender, and the window has ended", func(t *testing.T) {
		register(t, cached)
		record(t, cached)
		stamp := senderStamp(rig.authorizedContext(ended), fake, registry, sessions, cached)
		if stamp == nil || stamp.Machine != "interest-machine" || stamp.Title != title {
			t.Fatalf("stamp of %s is %+v, want the cached record's machine and the cached entry's title", cached, stamp)
		}
		requireNoLine(t, cached, "a cache hit makes no read, so no read went unanswered")
	})

	t.Run("control: neither bucket holds a row of the sender", func(t *testing.T) {
		uncachedInterest(t, unknown)
		uncachedEntry(t, unknown)
		stamp := rig.stampOnStillClock(t, unknown)
		if stamp == nil || stamp.SessionID != unknown || stamp.Machine != "" || stamp.Title != "" {
			t.Fatalf("stamp of %s is %+v, want the session alone", unknown, stamp)
		}
		requireNoLine(t, unknown, "both buckets answered that they hold no row")
	})

	t.Run("control: the interest record does not decode", func(t *testing.T) {
		register(t, malformed)
		rig.undecodable(t, malformed)
		stamp := rig.stampOnStillClock(t, malformed)
		if stamp == nil || stamp.Machine != entry.MachineID {
			t.Fatalf("stamp of %s is %+v, want the entry's machine %s", malformed, stamp, entry.MachineID)
		}
		requireNoLine(t, malformed, "the bucket answered the record, which this build cannot decode")
	})

	t.Run("case: the interest read does not answer within the window", func(t *testing.T) {
		register(t, interestUnanswered)
		uncachedInterest(t, interestUnanswered)
		stamp := senderStamp(rig.authorizedContext(ended), fake, registry, sessions, interestUnanswered)
		if stamp == nil || stamp.Machine != entry.MachineID || stamp.Title != title {
			t.Fatalf("stamp of %s is %+v, want the cached entry's machine and title", interestUnanswered, stamp)
		}
		requireLine(t, interestUnanswered, "interest record", context.DeadlineExceeded.Error())
	})

	t.Run("case: the title read does not answer within the window", func(t *testing.T) {
		record(t, titleUnanswered)
		uncachedEntry(t, titleUnanswered)
		stamp := senderStamp(rig.authorizedContext(ended), fake, registry, sessions, titleUnanswered)
		if stamp == nil || stamp.Machine != "interest-machine" || stamp.Title != "" {
			t.Fatalf("stamp of %s is %+v, want the cached record's machine and no title", titleUnanswered, stamp)
		}
		requireLine(t, titleUnanswered, "read session "+titleUnanswered+" from the bucket", context.DeadlineExceeded.Error())
	})

	t.Run("case: the session bucket fails the title read", func(t *testing.T) {
		record(t, titleFailed)
		uncachedEntry(t, titleFailed)
		failure := errors.New("the session bucket's read failed")
		sessions.StopWatch()
		swapSessionBucket(t, nil, sessions, func(kv nats.KeyValue) nats.KeyValue {
			return bucketThatFails{KeyValue: kv, err: failure}
		})
		stamp := rig.stampOnStillClock(t, titleFailed)
		if stamp == nil || stamp.Machine != "interest-machine" || stamp.Title != "" {
			t.Fatalf("stamp of %s is %+v, want the cached record's machine and no title", titleFailed, stamp)
		}
		requireLine(t, titleFailed, failure.Error())
	})
}

type stampRig struct {
	registry  *store.Registry
	sessions  *session.SessionRegistry
	interests nats.KeyValue
}

func openStampRig(t *testing.T, client *bus.Client, options ...store.OpenOption) stampRig {
	t.Helper()
	registry, sessions := openRouteTestRegistries(t, client, append([]store.OpenOption{store.WithReplicas(1)}, options...))
	interests, err := client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	return stampRig{registry: registry, sessions: sessions, interests: interests}
}

func (r stampRig) authorizedContext(ctx context.Context) context.Context {
	request := httptest.NewRequest("POST", "/v1/messages/publish", nil).WithContext(ctx)
	return authorizeMailRequest(request, &listenerDeps{
		registry: r.registry, sessions: r.sessions, privateProjects: listedCopy(),
	}).Context()
}

func (r stampRig) startStamp(t *testing.T, clk clock.Clock, sender string) <-chan *contracts.EnvelopeSender {
	t.Helper()
	ctx := r.authorizedContext(testwait.Context(t))
	answered := make(chan *contracts.EnvelopeSender, 1)
	go func() {
		if stamp := senderStamp(ctx, clk, r.registry, r.sessions, sender); !testwait.PastGiveUp(ctx) {
			answered <- stamp
		}
	}()
	return answered
}

func (r stampRig) stampOnStillClock(t *testing.T, sender string) *contracts.EnvelopeSender {
	t.Helper()
	return testwait.Receive(t, "the sender stamp to return without advancing the clock",
		r.startStamp(t, clocktest.New(time.Unix(0, 0)), sender))
}

type observedStalledSessionRead struct {
	stalledReadKV
	started chan<- string
}

func (kv observedStalledSessionRead) Get(key string) (nats.KeyValueEntry, error) {
	select {
	case kv.started <- key:
	default:
	}
	return kv.stalledReadKV.Get(key)
}

func stallObservedSessionRead(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry) <-chan string {
	t.Helper()
	started := make(chan string, 1)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	stallsEvery := func(stalledRead) bool { return true }
	swapSessionBucket(t, delivery, sessions, func(kv nats.KeyValue) nats.KeyValue {
		return observedStalledSessionRead{stalledReadKV{KeyValue: kv, stalls: stallsEvery, began: &testwait.Stream[stalledRead]{}, released: release}, started}
	})
	return started
}

func (r stampRig) register(t *testing.T, sessionID string, entry session.SessionEntry) {
	t.Helper()
	if err := r.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("write %s's session entry: %v", sessionID, err)
	}
	if _, err := r.sessions.Get(sessionID); err != nil {
		t.Fatalf("the listener's session cache does not hold %s (%v): its stamp would read the bus for the entry", sessionID, err)
	}
}

func (r stampRig) undecodable(t *testing.T, sessionID string) {
	t.Helper()
	if _, err := r.interests.Put(sessionID, []byte("not a json interest record")); err != nil {
		t.Fatalf("write %s's unreadable interest record: %v", sessionID, err)
	}
	if _, err := r.registry.Get(testwait.Context(t), sessionID); !errors.Is(err, store.ErrMalformedInterest) {
		t.Fatalf("the interest read of %s answers %v, want %v: this row is a record this build cannot decode", sessionID, err, store.ErrMalformedInterest)
	}
}

package githubrateevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// A process restarted under the same name, as a container restarts as pid 1, starts its seq at 1
// again but never repeats an id: the id names the
// process's start time.
func TestARestartAsPidOneNeverRepeatsAnID(t *testing.T) {
	scope := InstallationScope(5341305, 171974194, "octo-org")
	first := Identity{Program: ProgramDispatch, Deployment: "dispatch-60a4923", Process: "dispatch-60a4923-7d9f8c6b5-x2x9q/1",
		StartedAt: time.Date(2026, 12, 19, 1, 2, 3, 456_000_000, time.UTC)}
	restarted := first
	restarted.StartedAt = first.StartedAt.Add(17 * time.Second)
	if a, b := MessageID(first, scope, 1), MessageID(restarted, scope, 1); a == b {
		t.Fatalf("the restarted process's first message repeats the id %q", a)
	}
	want := "github-rate.dispatch.dispatch-60a4923.dispatch-60a4923-7d9f8c6b5-x2x9q/1.1797642123456000000.installation.171974194.157"
	if got := MessageID(first, scope, 157); got != want {
		t.Fatalf("MessageID = %q, want the example's %q", got, want)
	}
}

// A scope that leaves the set and comes back within one process goes on from its last seq, so its
// next message never repeats the id of an earlier one, which the store would keep as a duplicate
// and drop. Its leaving message says leaving, and its return names the leaving message's read time
// as previous_read_at.
func TestAScopeThatLeavesAndComesBackNeverRepeatsAnID(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	scope := InstallationScope(5341305, 171974194, "octo-org")
	held := true
	var sent []Payload
	ids := map[string]bool{}
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDaemon, Deployment: "box", Process: "box/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes: func() []Scope {
			if held {
				return []Scope{scope}
			}
			return nil
		},
		Publish: func(_ context.Context, envelope listenerwire.Envelope) error {
			if ids[envelope.SourceEventID] {
				t.Errorf("message id %s sent twice", envelope.SourceEventID)
			}
			ids[envelope.SourceEventID] = true
			var payload Payload
			if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
				t.Fatal(err)
			}
			sent = append(sent, payload)
			return nil
		},
	})
	pass.Once(t.Context(), at)
	held = false
	pass.Once(t.Context(), at.Add(time.Minute))
	pass.Once(t.Context(), at.Add(2*time.Minute))
	held = true
	pass.Once(t.Context(), at.Add(3*time.Minute))
	if len(sent) != 3 {
		t.Fatalf("sent %d messages, want 3: the first, the leaving one, and the return", len(sent))
	}
	if !sent[1].Leaving || sent[0].Leaving || sent[2].Leaving {
		t.Fatalf("leaving %v, %v, %v; want only the second", sent[0].Leaving, sent[1].Leaving, sent[2].Leaving)
	}
	if sent[2].Seq != 3 || sent[2].PreviousReadAt == nil || !sent[2].PreviousReadAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("the return is seq %d after %v, want seq 3 after the leaving message's read time", sent[2].Seq, sent[2].PreviousReadAt)
	}
}

// countLines is how many of lines are at level with msg.
func countLines(lines []map[string]any, level, msg string) int {
	n := 0
	for _, line := range lines {
		if line["level"] == level && line["msg"] == msg {
			n++
		}
	}
	return n
}

// The calls and holds a process counts under a scope outside its set are let go at each pass, so
// an accumulator holds nothing for a scope no message takes: they would otherwise be kept for the
// life of the process, a cancel App's installation or an App counted under its client ID among
// them. Each such scope is named once, at WARN, with what was let go; a scope in the set keeps its
// calls for its message.
func TestCallsOfAScopeOutsideTheSetAreLetGoAndNamedOnce(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	accumulator := githubrate.NewAccumulator("ci_reconcile")
	var logged bytes.Buffer
	var sent []Payload
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: accumulator,
		Scopes:      func() []Scope { return []Scope{InstallationScope(4242, 101, "octo-org")} },
		Publish: func(_ context.Context, envelope listenerwire.Envelope) error {
			var payload Payload
			if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
				t.Fatal(err)
			}
			sent = append(sent, payload)
			return nil
		},
		Log: slog.New(slog.NewJSONHandler(&logged, nil)),
	})
	call := func(installation string) {
		accumulator.Record(githubrate.Call{Installation: installation, Resource: githubrate.Core, Caller: "ci_reconcile", StatusClass: "2xx", Status: 200})
	}
	for minute := range 3 {
		call("101")
		call("999")
		call(githubrate.AppKey("Iv1.client"))
		pass.Once(t.Context(), at.Add(time.Duration(minute)*time.Minute))
		for _, outside := range []string{"999", githubrate.AppKey("Iv1.client")} {
			callers, _ := accumulator.Take(outside)
			for _, caller := range callers {
				if len(caller.Calls) != 0 {
					t.Fatalf("minute %d: the accumulator still holds %+v of %s, a scope outside the set", minute, caller.Calls, outside)
				}
			}
		}
	}
	if len(sent) != 3 || len(sent[2].Callers) != 1 || len(sent[2].Callers[0].Calls) != 1 || sent[2].Callers[0].Calls[0].Count != 1 {
		t.Fatalf("installation 101's messages: %+v, want 3 each with its own call", sent)
	}
	const dropped = "github rate calls of a scope outside the process's set are not published"
	if got := countLines(logtest.JSONLines(t, logged.String()), "WARN", dropped); got != 2 {
		t.Fatalf("%d WARN lines %q, want one for each of the 2 scopes outside the set:\n%s", got, dropped, logged.String())
	}
}

// A publish that fails, as every one does while the hub's notification stream does not carry the
// github_rate lane, is one WARN when the pass's messages start failing, not one per scope each
// minute, and one INFO when they are taken again; each failed message stays buffered.
func TestFailingPublishesWarnOncePerStateChange(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	failing := true
	var logged bytes.Buffer
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes:      func() []Scope { return []Scope{AppScope(4242), NoneScope(ProgramDispatch)} },
		Publish: func(context.Context, listenerwire.Envelope) error {
			if failing {
				return errors.New("nats: no response from stream")
			}
			return nil
		},
		Log: slog.New(slog.NewJSONHandler(&logged, nil)),
	})
	for minute, fail := range []bool{true, true, true, false, false, true} {
		failing = fail
		pass.Once(t.Context(), at.Add(time.Duration(minute)*time.Minute))
	}
	lines := logtest.JSONLines(t, logged.String())
	const notPublished, publishedAgain = "github rate messages not published; they stay buffered and are sent again", "github rate messages published again"
	if warns, infos := countLines(lines, "WARN", notPublished), countLines(lines, "INFO", publishedAgain); warns != 2 || infos != 1 {
		t.Fatalf("%d WARN %q and %d INFO %q, want 2 and 1:\n%s", warns, notPublished, infos, publishedAgain, logged.String())
	}
	for _, line := range lines {
		if line["level"] == "WARN" && line["msg"] != notPublished {
			t.Fatalf("another WARN line: %v", line)
		}
	}
}

// A minute whose publish fails on a transient disconnect loses none of its calls: its message,
// seq 1 with the 17 calls recorded, stays queued under its own id and is the first message sent
// once the stream takes messages again, ahead of the next minute's seq 2.
func TestATransientPublishFailureLosesNoCalls(t *testing.T) {
	at := time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	identity := Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)}
	scope := NoneScope(ProgramDispatch)
	accumulator := githubrate.NewAccumulator("api")
	failing := true
	var sent []string
	pass := NewPass(Config{
		Identity:    identity,
		Accumulator: accumulator,
		Scopes:      func() []Scope { return []Scope{scope} },
		Ready:       func(context.Context) error { return nil },
		Publish: func(_ context.Context, envelope listenerwire.Envelope) error {
			if failing {
				return errors.New("nats: connection lost before the stream's acknowledgement")
			}
			var payload Payload
			if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
				return err
			}
			calls := 0
			for _, caller := range payload.Callers {
				for _, call := range caller.Calls {
					calls += call.Count
				}
			}
			sent = append(sent, fmt.Sprintf("%s: %d calls", envelope.SourceEventID, calls))
			return nil
		},
		Log: slog.New(slog.DiscardHandler),
	})
	for range 17 {
		accumulator.Record(githubrate.Call{Installation: githubrate.None, Caller: "api", Resource: githubrate.Core, StatusClass: "2xx", Status: 200})
	}
	pass.Once(t.Context(), at)
	failing = false
	pass.Once(t.Context(), at.Add(time.Minute))
	want := []string{MessageID(identity, scope, 1) + ": 17 calls", MessageID(identity, scope, 2) + ": 0 calls"}
	if !slices.Equal(sent, want) {
		t.Fatalf("sent %v, want %v: the failed minute's message sent again with its 17 calls", sent, want)
	}
}

// A set larger than the buffer's bound loses nothing while the stream takes every message: a pass
// over 2,001 installations, each with one call, sends all 2,001 messages and their 2,001 calls, and
// its stop sends all 2,001 leaving messages, with no message dropped from the buffer.
func TestASetLargerThanTheBufferIsSentWhole(t *testing.T) {
	at := time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	accumulator := githubrate.NewAccumulator("api")
	var scopes []Scope
	for id := range int64(2001) {
		scope := InstallationScope(4242, 1000+id, "acct"+strconv.FormatInt(id, 10))
		scopes = append(scopes, scope)
		accumulator.Record(githubrate.Call{Installation: scope.ID, Caller: "api", Resource: githubrate.Core, StatusClass: "2xx", Status: 200})
	}
	var logged bytes.Buffer
	messages, leaving, calls := 0, 0, 0
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: accumulator,
		Scopes:      func() []Scope { return scopes },
		Publish: func(_ context.Context, envelope listenerwire.Envelope) error {
			var payload Payload
			if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
				return err
			}
			if payload.Leaving {
				leaving++
			} else {
				messages++
			}
			for _, caller := range payload.Callers {
				for _, call := range caller.Calls {
					calls += call.Count
				}
			}
			return nil
		},
		Log: slog.New(slog.NewJSONHandler(&logged, nil)),
	})
	pass.Once(t.Context(), at)
	if messages != 2001 || calls != 2001 {
		t.Fatalf("the pass sent %d messages holding %d calls, want 2001 of each\n%s", messages, calls, logged.String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	pass.stop(ctx)
	if leaving != 2001 {
		t.Fatalf("the stop sent %d leaving messages, want 2001\n%s", leaving, logged.String())
	}
	if n := countLines(logtest.JSONLines(t, logged.String()), "WARN", "github rate message buffer full; dropped messages leave gaps in their seq"); n != 0 {
		t.Fatalf("the buffer dropped messages while the stream took every one:\n%s", logged.String())
	}
}

// notificationStream is a NATS server holding the notification stream with every subject this
// build's stream carries (bus.StreamCarriedSubjects), with one replica and a small byte limit, and
// a JetStream context on it. Stream names it as bus.Stream does.
func notificationStream(t *testing.T) (*natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	if Stream != bus.Stream {
		t.Fatalf("Stream = %q, want the notification stream %q", Stream, bus.Stream)
	}
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	config := natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Duplicates: time.Hour, Replicas: 1, MaxBytes: 16 << 20}
	if _, err := legacy.AddStream(&config); err != nil {
		t.Fatalf("make %s: %v", bus.Stream, err)
	}
	return conn, legacy
}

// A pass holds each minute's message until ClickHouse's durable reads the lane. On an
// interest-retention stream, the control publish without that filter is discarded. Two held
// minutes and the current minute then reach the durable separately, with their own sequence,
// timestamp and call count; dropping the held counts makes this test fail.
func TestAPassWaitsUntilClickHousesDurableReadsTheLane(t *testing.T) {
	if ClickHouseDurable != bus.ClickHouseDurable {
		t.Fatalf("ClickHouseDurable = %q, want ClickHouse's durable %q", ClickHouseDurable, bus.ClickHouseDurable)
	}
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stream := natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Retention: natsgo.InterestPolicy,
		Duplicates: time.Hour, Replicas: 1, MaxBytes: 16 << 20}
	if _, err := legacy.AddStream(&stream); err != nil {
		t.Fatalf("make %s: %v", bus.Stream, err)
	}
	durable := bus.ClickHouseDurableConfig()
	durable.FilterSubjects = slices.DeleteFunc(slices.Clone(durable.FilterSubjects), func(filter string) bool {
		return filter == contracts.GithubRateTopicPrefix+">"
	})
	if len(durable.FilterSubjects) != len(bus.ClickHouseFilters())-1 {
		t.Fatalf("the durable's filters %v hold no fewer than this build's %v", durable.FilterSubjects, bus.ClickHouseFilters())
	}
	if _, err := legacy.AddConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("declare ClickHouse's durable without the lane: %v", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stored := func() uint64 {
		t.Helper()
		info, err := legacy.StreamInfo(bus.Stream, testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		return info.State.Msgs
	}

	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	identity := Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)}
	scope := NoneScope(ProgramDispatch)
	control, err := Envelope(identity, scope, 99, at, nil, false, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := JetStreamPublish(js)(t.Context(), control); err != nil {
		t.Fatalf("the control's publish: %v", err)
	}
	if got := stored(); got != 0 {
		t.Fatalf("the stream kept %d message(s) published before ClickHouse's durable read the lane, want none: the control is not a stream of interest retention", got)
	}

	// Control for shutdown: without the readiness gate, a final leaving message is acknowledged by
	// the stream and immediately discarded because the durable's filter does not cover the lane.
	controlIdentity := identity
	controlIdentity.Process = "control/1"
	attempts := 0
	stopControl := NewPass(Config{
		Identity: controlIdentity, Accumulator: githubrate.NewAccumulator(),
		Scopes: func() []Scope { return []Scope{scope} },
		Publish: func(ctx context.Context, item listenerwire.Envelope) error {
			attempts++
			return JetStreamPublish(js)(ctx, item)
		},
		Log: slog.New(slog.DiscardHandler),
	})
	stopControl.stop(t.Context())
	if attempts != 1 || stored() != 0 {
		t.Fatalf("ungated stop made %d publish attempts and the stream kept %d messages; want one acknowledged attempt discarded", attempts, stored())
	}

	accumulator := githubrate.NewAccumulator("ci_reconcile")
	var logged bytes.Buffer
	pass := NewPass(Config{
		Identity: identity, Accumulator: accumulator, Scopes: func() []Scope { return []Scope{scope} },
		Publish: JetStreamPublish(js), Ready: DurableReads(js),
		Log: slog.New(slog.NewJSONHandler(&logged, nil)), Clock: clocktest.New(at),
	})
	call := githubrate.Call{Installation: githubrate.None, Resource: githubrate.Core, Caller: "ci_reconcile", StatusClass: "2xx"}
	accumulator.Record(call)
	accumulator.AddHold(githubrate.None, githubrate.Hold{
		HoldID: "user:7@1", ScopeKind: githubrate.ScopeUser, ScopeID: "7",
		Stops: githubrate.StopsAll, StartedAt: at, Until: at.Add(time.Minute), Cause: githubrate.CausePrimaryLimit,
	})
	pass.Once(t.Context(), at)
	accumulator.Record(call)
	accumulator.Record(call)
	pass.Once(t.Context(), at.Add(time.Minute))
	if got := stored(); got != 0 {
		t.Fatalf("the stream holds %d message(s) after a pass while ClickHouse's durable does not read the lane, want none", got)
	}

	durable.FilterSubjects = bus.ClickHouseFilters()
	if _, err := legacy.UpdateConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("give ClickHouse's durable this build's filters: %v", err)
	}
	accumulator.Record(call)
	pass.Once(t.Context(), at.Add(2*time.Minute))
	info, err := legacy.ConsumerInfo(bus.Stream, bus.ClickHouseDurable)
	if err != nil {
		t.Fatal(err)
	}
	if info.NumPending != 3 {
		t.Fatalf("ClickHouse's durable holds %d messages, want both held minutes and the current minute", info.NumPending)
	}
	sub, err := legacy.PullSubscribe("", bus.ClickHouseDurable, natsgo.Bind(bus.Stream, bus.ClickHouseDurable))
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := sub.Fetch(3, natsgo.Context(t.Context()))
	if err != nil || len(msgs) != 3 {
		t.Fatalf("fetch held messages: %d, %v", len(msgs), err)
	}
	for i, msg := range msgs {
		var envelope listenerwire.Envelope
		var payload Payload
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		wantCount := []int{1, 2, 1}[i]
		if payload.Seq != int64(i+1) || !payload.ReadAt.Equal(at.Add(time.Duration(i)*time.Minute)) ||
			len(payload.Callers) != 1 || len(payload.Callers[0].Calls) != 1 || payload.Callers[0].Calls[0].Count != wantCount {
			t.Fatalf("message %d = %+v, want seq %d, original read time and %d calls", i, payload, i+1, wantCount)
		}
		if (i == 0 && payload.PreviousReadAt != nil) ||
			(i > 0 && (payload.PreviousReadAt == nil || !payload.PreviousReadAt.Equal(at.Add(time.Duration(i-1)*time.Minute)))) {
			t.Errorf("message %d has previous_read_at %v, want the previous buffered minute", i, payload.PreviousReadAt)
		}
		if (i == 0 && (len(payload.HoldsSet) != 1 || payload.HoldsSet[0].HoldID != "user:7@1")) ||
			(i > 0 && len(payload.HoldsSet) != 0) {
			t.Errorf("message %d has holds %+v, want the first minute's hold only", i, payload.HoldsSet)
		}
	}
}

// Once the bounded buffer fills, whether the reader is not ready or the stream does not take the
// messages, its oldest minute is omitted rather than silently folded into a later minute: the
// remaining messages keep their original sequence numbers, exposing the missing minute even when
// it was the first. Repeated overflow logs once for the episode, and the buffer's emptying logs
// how many messages it dropped.
func TestAWaitPastItsBoundLeavesVisibleSequenceGaps(t *testing.T) {
	for _, refused := range []string{"the reader is not ready", "the stream does not take messages"} {
		t.Run(refused, func(t *testing.T) {
			at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
			ready := false
			var messages []listenerwire.Envelope
			var logged bytes.Buffer
			accumulator := githubrate.NewAccumulator("ci_reconcile")
			pass := NewPass(Config{
				Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
				Accumulator: accumulator,
				Scopes:      func() []Scope { return []Scope{NoneScope(ProgramDispatch)} },
				Ready: func(context.Context) error {
					if !ready && refused == "the reader is not ready" {
						return ErrNotRead
					}
					return nil
				},
				Publish: func(_ context.Context, item listenerwire.Envelope) error {
					if !ready {
						return errors.New("nats: no response from stream")
					}
					messages = append(messages, item)
					return nil
				},
				Log: slog.New(slog.NewJSONHandler(&logged, nil)),
			})
			pass.pendingMaxMessages = 2
			for i := range 4 {
				accumulator.Record(githubrate.Call{Installation: githubrate.None, Caller: "ci_reconcile", Resource: githubrate.Core, StatusClass: "2xx"})
				pass.Once(t.Context(), at.Add(time.Duration(i)*time.Minute))
			}
			if len(messages) != 0 {
				t.Fatalf("published %d messages while %s", len(messages), refused)
			}
			ready = true
			pass.Once(t.Context(), at.Add(4*time.Minute))
			if len(messages) != 3 {
				t.Fatalf("published %d messages, want the final two held minutes and the current minute", len(messages))
			}
			for i, msg := range messages {
				var payload Payload
				if err := json.Unmarshal([]byte(msg.Payload), &payload); err != nil {
					t.Fatal(err)
				}
				if want := int64(i + 3); payload.Seq != want {
					t.Fatalf("message %d has seq %d, want %d; the dropped first two minutes must remain visible", i, payload.Seq, want)
				}
			}
			lines := logtest.JSONLines(t, logged.String())
			if n := countLines(lines, "WARN", "github rate message buffer full; dropped messages leave gaps in their seq"); n != 1 {
				t.Fatalf("got %d overflow warnings, want one: %s", n, logged.String())
			}
			var counted []any
			for _, line := range lines {
				if line["level"] == "WARN" && line["msg"] == "github rate messages dropped from a full buffer; each is a gap in its seq" {
					counted = append(counted, line["dropped"])
				}
			}
			if want := []any{float64(2)}; !slices.Equal(counted, want) {
				t.Fatalf("dropped counts %v, want %v: the two dropped minutes, counted once the buffer emptied\n%s", counted, want, logged.String())
			}
		})
	}
}

// If overflow drops the final leaving message of an installation that never comes back, a later
// leaving marker exposes the missing sequence; otherwise the stored stream would end cleanly
// before the lost minute and a reader could not see it.
func TestOverflowOfALeavingMessageLeavesAVisibleGap(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	ready := false
	installation := InstallationScope(42, 7, "acme")
	none := NoneScope(ProgramDispatch)
	scopes := []Scope{installation, none}
	var messages []listenerwire.Envelope
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes:      func() []Scope { return scopes },
		Ready: func(context.Context) error {
			if !ready {
				return ErrNotRead
			}
			return nil
		},
		Publish: func(_ context.Context, item listenerwire.Envelope) error {
			messages = append(messages, item)
			return nil
		},
		Log: slog.New(slog.DiscardHandler),
	})
	pass.pendingMaxMessages = 1
	pass.Once(t.Context(), at)
	scopes = []Scope{none}
	pass.Once(t.Context(), at.Add(time.Minute))
	pass.Once(t.Context(), at.Add(2*time.Minute))
	ready = true
	pass.Once(t.Context(), at.Add(3*time.Minute))
	var found bool
	for _, item := range messages {
		var payload Payload
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.ScopeKind == githubrate.ScopeInstallation && payload.ScopeID == "7" {
			found = true
			if payload.Seq != 3 || !payload.Leaving {
				t.Fatalf("installation marker = %+v, want leaving seq 3 after its first two messages were dropped", payload)
			}
		}
	}
	if !found {
		t.Fatal("no later installation marker exposed the dropped leaving message")
	}
}

// A single message larger than the waiting buffer's byte bound cannot evade the message-count
// bound: it is dropped, its scope is marked lost, and no bytes remain in the buffer. It is dropped
// alone: the messages already held, and their scopes, stay as they were.
func TestAnOversizedWaitingMessageDoesNotExceedTheByteBound(t *testing.T) {
	pass := NewPass(Config{Log: slog.New(slog.DiscardHandler)})
	state := &scopeState{}
	pass.hold(state, listenerwire.Envelope{Payload: strings.Repeat("x", pendingByteLimit)})
	if len(pass.pending) != 0 || pass.pendingBytes != 0 || !state.lost {
		t.Fatalf("oversized message: %d pending, %d bytes, lost=%t; want zero, zero and true", len(pass.pending), pass.pendingBytes, state.lost)
	}

	small, held := listenerwire.Envelope{Payload: "held"}, &scopeState{}
	pass.hold(held, small)
	oversized := &scopeState{}
	pass.hold(oversized, listenerwire.Envelope{Payload: strings.Repeat("x", pendingByteLimit)})
	if len(pass.pending) != 1 || pass.pending[0].envelope.Payload != "held" || pass.pendingBytes != pendingSize(small) || held.lost || !oversized.lost {
		t.Fatalf("after an oversized message: %d pending, %d bytes, held lost=%t, oversized lost=%t; want the one held message of %d bytes kept, its scope not lost, and the oversized one's lost",
			len(pass.pending), pass.pendingBytes, held.lost, oversized.lost, pendingSize(small))
	}
}

// A scope whose leaving message was too large to hold stays lost when an older message of it is
// flushed: the stop sends a later leaving message, whose seq shows the dropped one as a gap. The
// none scope holds seq 1, then its leaving message, seq 2, is dropped; the scope has left the set,
// so only its lost mark makes the stop send seq 3, leaving true.
func TestAnOlderFlushedMessageKeepsANewerDroppedOneVisible(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	var published []Payload
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes:      func() []Scope { return nil },
		Publish: func(_ context.Context, item listenerwire.Envelope) error {
			var payload Payload
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
				return err
			}
			published = append(published, payload)
			return nil
		},
		Log: slog.New(slog.DiscardHandler),
	})
	state := &scopeState{scope: NoneScope(ProgramDispatch), last: at}
	pass.state[string(state.scope.Kind)+"/"+state.scope.ID] = state
	state.seq = 1
	held, err := Envelope(pass.cfg.Identity, state.scope, 1, at, nil, false, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pass.hold(state, held)
	state.seq, state.left = 2, true
	pass.hold(state, listenerwire.Envelope{Payload: strings.Repeat("x", pendingByteLimit)})
	pass.stop(t.Context())
	var got []string
	for _, payload := range published {
		got = append(got, fmt.Sprintf("seq %d leaving=%t", payload.Seq, payload.Leaving))
	}
	if want := []string{"seq 1 leaving=false", "seq 3 leaving=true"}; !slices.Equal(got, want) {
		t.Fatalf("the stop published %v, want %v: the held seq 1, then a leaving message after the dropped seq 2", got, want)
	}
}

// A graceful stop waits within its deadline when the reader is not ready. If the reader becomes
// ready, it sends every buffered minute and then a final leaving message, preserving their order.
func TestStopFlushesBufferedMinutesAndLeavesWhenReaderBecomesReady(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	ready := make(chan struct{})
	checked := make(chan struct{}, 10)
	published := make(chan listenerwire.Envelope, 10)
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator("ci_reconcile"),
		Scopes:      func() []Scope { return []Scope{NoneScope(ProgramDispatch)} },
		Ready: func(context.Context) error {
			checked <- struct{}{}
			select {
			case <-ready:
				return nil
			default:
				return ErrNotRead
			}
		},
		Publish: func(_ context.Context, item listenerwire.Envelope) error { published <- item; return nil },
		Log:     slog.New(slog.DiscardHandler),
	})
	pass.Once(t.Context(), at)
	pass.Once(t.Context(), at.Add(time.Minute))
	<-checked
	<-checked
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); pass.stop(ctx) }()
	select {
	case <-checked:
	case <-ctx.Done():
		t.Fatal("stop did not check readiness")
	}
	select {
	case item := <-published:
		t.Fatalf("published before the reader was ready: %+v", item)
	default:
	}
	close(ready)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("stop did not finish after the reader became ready")
	}
	for i := range 3 {
		select {
		case item := <-published:
			var payload Payload
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Seq != int64(i+1) || payload.Leaving != (i == 2) {
				t.Fatalf("message %d = %+v, want seq %d and leaving=%t", i, payload, i+1, i == 2)
			}
		default:
			t.Fatalf("received only %d messages, want two held minutes and a leaving message", i)
		}
	}
	select {
	case item := <-published:
		t.Fatalf("unexpected extra message: %+v", item)
	default:
	}
}

// A stop sends again, once a second within its deadline, what the stream does not take: the minute
// a pass could not send, refused again at the stop's first send, and the final leaving message both
// reach the stream, in order, and the stop logs no loss.
func TestAStopSendsAgainWhatTheStreamDidNotTake(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	var logged bytes.Buffer
	attempts := 0
	var sent []string
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes:      func() []Scope { return []Scope{NoneScope(ProgramDispatch)} },
		Publish: func(_ context.Context, item listenerwire.Envelope) error {
			if attempts++; attempts <= 2 {
				return errors.New("nats: timeout")
			}
			var payload Payload
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
				return err
			}
			sent = append(sent, fmt.Sprintf("seq %d leaving=%t", payload.Seq, payload.Leaving))
			return nil
		},
		Log: slog.New(slog.NewJSONHandler(&logged, nil)),
	})
	pass.Once(t.Context(), at)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	pass.stop(ctx)
	if want := []string{"seq 1 leaving=false", "seq 2 leaving=true"}; !slices.Equal(sent, want) {
		t.Fatalf("sent %v, want %v: the refused minute sent again, then the leaving message", sent, want)
	}
	if n := countLines(logtest.JSONLines(t, logged.String()), "WARN", "github rate shutdown could not deliver all messages"); n != 0 {
		t.Fatalf("the stop logged a loss after delivering every message:\n%s", logged.String())
	}
}

// A stop whose reader never becomes ready before its deadline publishes nothing and logs the
// undelivered buffered messages once. The interest-retention control in
// TestAPassWaitsUntilClickHousesDurableReadsTheLane shows a direct publish would be discarded.
func TestStopWithoutReadyReaderPublishesNothingAndLogsLoss(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	var logged bytes.Buffer
	var messages []listenerwire.Envelope
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes:      func() []Scope { return []Scope{NoneScope(ProgramDispatch)} },
		Ready:       func(context.Context) error { return ErrNotRead },
		Publish: func(_ context.Context, item listenerwire.Envelope) error {
			messages = append(messages, item)
			return nil
		},
		Log: slog.New(slog.NewJSONHandler(&logged, nil)),
	})
	pass.Once(t.Context(), at)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	pass.stop(ctx)
	if len(messages) != 0 {
		t.Fatalf("published %d messages while the durable was not ready", len(messages))
	}
	const loss = "github rate shutdown ended before the reader was ready; buffered messages were not delivered"
	if n := countLines(logtest.JSONLines(t, logged.String()), "WARN", loss); n != 1 {
		t.Fatalf("got %d loss warnings, want one: %s", n, logged.String())
	}
}

// A stop whose reader never becomes ready reads its readiness once a second (shutdownRetry):
// two or three reads in a stop of 2.5 s, so a process whose grant cannot read the durable's info
// logs a few refusals at a stop rather than one each tenth of a second.
func TestAStopReadsItsReadinessOnceASecond(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	reads := 0
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes:      func() []Scope { return []Scope{NoneScope(ProgramDispatch)} },
		Ready: func(context.Context) error {
			reads++
			return ErrNotRead
		},
		Publish: func(context.Context, listenerwire.Envelope) error { return nil },
		Log:     slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
	defer cancel()
	pass.stop(ctx)
	if reads < 2 || reads > 3 {
		t.Fatalf("a stop of 2.5 s read its reader's readiness %d times, want two or three: once a second", reads)
	}
}

// Run's ordinary cancellation emits the last message of a live scope with leaving true. The
// process join must wait for Run before closing its NATS connection.
func TestRunLeavesItsLiveScopesOnCancellation(t *testing.T) {
	at := time.Now()
	var messages []listenerwire.Envelope
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes:      func() []Scope { return []Scope{NoneScope(ProgramDispatch)} },
		Publish: func(_ context.Context, item listenerwire.Envelope) error {
			messages = append(messages, item)
			return nil
		},
		Log: slog.New(slog.DiscardHandler),
	})
	pass.Once(t.Context(), at)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pass.Run(ctx)
	if len(messages) != 2 {
		t.Fatalf("got %d messages, want one ordinary and one leaving", len(messages))
	}
	var first, last Payload
	if err := json.Unmarshal([]byte(messages[0].Payload), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(messages[1].Payload), &last); err != nil {
		t.Fatal(err)
	}
	if first.Leaving || first.Seq != 1 || !last.Leaving || last.Seq != 2 {
		t.Fatalf("ordinary=%+v last=%+v; want seq 1 ordinary, seq 2 leaving", first, last)
	}
}

// A stop bounded by Config.StopBy, a program's exit deadline, ends by it rather than after
// ShutdownGrace, and drops nothing silently: with the reader never ready, Run stops within a
// second of a StopBy 300 ms ahead, publishes nothing, and logs once that one buffered message and
// two leaving messages (the none scope and the installation first met in the partial minute) were
// not sent.
func TestARunStopsByItsStopByAndCountsWhatItDidNotSend(t *testing.T) {
	at := time.Now()
	var logged bytes.Buffer
	scopes := []Scope{NoneScope(ProgramDispatch)}
	var messages []listenerwire.Envelope
	pass := NewPass(Config{
		Identity:    Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)},
		Accumulator: githubrate.NewAccumulator(),
		Scopes:      func() []Scope { return scopes },
		Ready:       func(context.Context) error { return ErrNotRead },
		Publish: func(_ context.Context, item listenerwire.Envelope) error {
			messages = append(messages, item)
			return nil
		},
		Log:    slog.New(slog.NewJSONHandler(&logged, nil)),
		StopBy: func() time.Time { return time.Now().Add(300 * time.Millisecond) },
	})
	pass.Once(t.Context(), at.Truncate(time.Minute))
	scopes = append(scopes, InstallationScope(4242, 101, "acme"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	began := time.Now()
	pass.Run(ctx)
	if took := time.Since(began); took > time.Second {
		t.Fatalf("Run's stop took %s, want it ended by its StopBy 300 ms after the stop began, not ShutdownGrace (%s)", took, ShutdownGrace)
	}
	if len(messages) != 0 {
		t.Fatalf("published %d messages while the reader was not ready, want none", len(messages))
	}
	const loss = "github rate shutdown ended before the reader was ready; buffered messages were not delivered"
	var counted []string
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["level"] == "WARN" && line["msg"] == loss {
			counted = append(counted, fmt.Sprintf("messages=%v leaving=%v", line["messages"], line["leaving"]))
		}
	}
	if want := []string{"messages=1 leaving=2"}; !slices.Equal(counted, want) {
		t.Fatalf("loss lines %v, want %v: the one buffered minute and the two leaving messages not sent\n%s", counted, want, logged.String())
	}
}

// seqGaps is each seq the stored messages lack, by the stream a reader keys seq by: (program,
// deployment, process, process start, scope kind, scope id), from 1 to that stream's last seq. It
// is the completeness rule of the store's sequences view.
func seqGaps(payloads []Payload) map[string][]int64 {
	seen := map[string]map[int64]bool{}
	for _, payload := range payloads {
		key := strings.Join([]string{payload.Program, payload.Deployment, payload.Process,
			payload.ProcessStartedAt.Format(time.RFC3339Nano), string(payload.ScopeKind), payload.ScopeID}, "|")
		if seen[key] == nil {
			seen[key] = map[int64]bool{}
		}
		seen[key][payload.Seq] = true
	}
	gaps := map[string][]int64{}
	for key, seqs := range seen {
		last := slices.Max(slices.Collect(maps.Keys(seqs)))
		for seq := int64(1); seq <= last; seq++ {
			if !seqs[seq] {
				gaps[key] = append(gaps[key], seq)
			}
		}
	}
	return gaps
}

// A message the stream did not take is sent again under its own id at the next pass, ahead of the
// messages made after it, so the stream holds each seq of each scope once with every call counted:
// of five minutes of three scopes published to the notification stream, each scope with one call a
// minute, the App's seq 3 is refused before it reaches the stream, and the none scope's seq 2 is
// stored but its acknowledgement is lost. Each is sent twice; the stream keeps one copy of the none
// scope's seq 2 by its Nats-Msg-Id, so its 15 messages have no gap and no copy, and hold the 15
// calls. The App's seq 3 keeps its own read time, the previous_read_at of its seq 4.
func TestAMessageTheStreamDidNotTakeIsSentAgainUnderItsID(t *testing.T) {
	conn, legacy := notificationStream(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	identity := Identity{Program: ProgramDaemon, Deployment: "box-lnx-7", Project: "LINUX", Process: "box-lnx-7/4242", StartedAt: at.Add(-time.Hour)}
	published := JetStreamPublish(js)
	refused, unacknowledged := MessageID(identity, AppScope(5341305), 3), MessageID(identity, NoneScope(ProgramDaemon), 2)
	sends := map[string]int{}
	accumulator := githubrate.NewAccumulator("workflow_reads")
	pass := NewPass(Config{
		Identity:    identity,
		Accumulator: accumulator,
		Scopes: func() []Scope {
			return []Scope{InstallationScope(5341305, 171974194, "octo-org"), AppScope(5341305), NoneScope(ProgramDaemon)}
		},
		Publish: func(ctx context.Context, envelope listenerwire.Envelope) error {
			sends[envelope.SourceEventID]++
			if sends[envelope.SourceEventID] > 1 {
				return published(ctx, envelope)
			}
			switch envelope.SourceEventID {
			case refused:
				return errors.New("nats: no response from stream")
			case unacknowledged:
				if err := published(ctx, envelope); err != nil {
					return err
				}
				return errors.New("nats: timeout")
			}
			return published(ctx, envelope)
		},
		Log: slog.New(slog.DiscardHandler),
	})
	for minute := range 5 {
		for _, scope := range []string{"171974194", githubrate.AppKey("5341305"), githubrate.None} {
			accumulator.Record(githubrate.Call{Installation: scope, Caller: "workflow_reads", Resource: githubrate.Core, StatusClass: "2xx"})
		}
		pass.Once(t.Context(), at.Add(time.Duration(minute)*time.Minute))
	}
	if sends[refused] != 2 || sends[unacknowledged] != 2 {
		t.Fatalf("the refused message was sent %d times and the unacknowledged one %d times, want each twice", sends[refused], sends[unacknowledged])
	}
	info, err := legacy.StreamInfo(Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 15 {
		t.Fatalf("the stream holds %d messages, want each scope's five once", info.State.Msgs)
	}
	var stored []Payload
	calls := 0
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := legacy.GetMsg(Stream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		var envelope listenerwire.Envelope
		var payload Payload
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		stored = append(stored, payload)
		for _, caller := range payload.Callers {
			for _, call := range caller.Calls {
				calls += call.Count
			}
		}
	}
	if got := seqGaps(stored); len(got) != 0 {
		t.Fatalf("seq gaps %v, want none: each message the stream did not take is sent again", got)
	}
	if calls != 15 {
		t.Fatalf("the stored messages hold %d calls, want the 15 recorded, none lost and none counted twice", calls)
	}
	for _, payload := range stored {
		if payload.ScopeKind == "app" && payload.Seq == 4 && (payload.PreviousReadAt == nil || !payload.PreviousReadAt.Equal(at.Add(2*time.Minute))) {
			t.Fatalf("the App's seq 4 names previous_read_at %v, want the read of seq 3, sent again, at %v", payload.PreviousReadAt, at.Add(2*time.Minute))
		}
	}
}

func largestMinute(at time.Time) ([]githubrate.Window, []githubrate.CallerCalls, []githubrate.Hold) {
	var callers []githubrate.CallerCalls
	for i := range 60 {
		var calls []githubrate.CallCount
		for _, resource := range []string{"core", "graphql", "search"} {
			for _, class := range []string{"2xx", "304", "3xx", "4xx", "5xx", "error", "refused"} {
				calls = append(calls, githubrate.CallCount{Resource: resource, StatusClass: class, Count: 123456})
			}
		}
		callers = append(callers, githubrate.CallerCalls{Caller: fmt.Sprintf("a_long_caller_kind_name_%02d", i), Calls: calls})
	}
	var windows []githubrate.Window
	for _, resource := range []string{"core", "graphql", "search", "integration_manifest"} {
		windows = append(windows, githubrate.Window{Resource: resource, Limit: 15000, Remaining: 11234, Used: 3766, Reset: at.Add(30 * time.Minute)})
	}
	var holds []githubrate.Hold
	for i := range 20 {
		until := at.Add(time.Duration(i+1) * time.Minute)
		holds = append(holds, githubrate.Hold{HoldID: githubrate.HoldID("installation:171974194/core/"+strconv.Itoa(i), at), ScopeKind: githubrate.ScopeInstallation,
			ScopeID: "171974194", Stops: githubrate.StopsResource, StopsName: "core", StartedAt: at, Until: until, Cause: githubrate.CauseSecondaryLimit,
			Detail: "You have exceeded a secondary rate limit; Retry-After 330"})
	}
	return windows, callers, holds
}

func storedBytesOf(msg *natsgo.RawStreamMsg) int {
	header := len("NATS/1.0\r\n") + len("\r\n")
	for key, values := range msg.Header {
		for _, value := range values {
			header += len(key) + len(": ") + len(value) + len("\r\n")
		}
	}
	return 22 + len(msg.Subject) + 4 + header + len(msg.Data) + 8
}

func payloadOf(t *testing.T, envelope listenerwire.Envelope) Payload {
	t.Helper()
	var payload Payload
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func cellsOf(payloads ...Payload) map[string]int {
	cells := map[string]int{}
	for _, payload := range payloads {
		for _, caller := range payload.Callers {
			cells[caller.Caller] += len(caller.Calls)
			for _, call := range caller.Calls {
				cells[caller.Caller+" "+call.Resource+" "+call.StatusClass] += call.Count
			}
		}
	}
	return cells
}

func TestEveryStoredMessageOfTheLargestMinuteTakesAtMost64KiB(t *testing.T) {
	const storedCap = 65536
	conn, legacy := notificationStream(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	scope := InstallationScope(5341305, 171974194, "octo-org")
	var kinds []string
	for i := range 60 {
		kinds = append(kinds, fmt.Sprintf("a_long_caller_kind_name_%02d", i))
	}
	accumulator := githubrate.NewAccumulator(kinds...)
	for _, caller := range kinds {
		for _, resource := range []string{"core", "graphql", "search"} {
			for _, class := range []string{"2xx", "304", "3xx", "4xx", "5xx", "error", "refused"} {
				accumulator.Record(githubrate.Call{Installation: scope.ID, Caller: caller, Resource: resource, StatusClass: class})
			}
		}
	}
	for i := range 20 {
		name := "resource_" + strconv.Itoa(i)
		accumulator.AddHold(scope.ID, githubrate.Hold{HoldID: githubrate.HoldID("installation:171974194/"+name, at), ScopeKind: githubrate.ScopeInstallation,
			ScopeID: scope.ID, Stops: githubrate.StopsResource, StopsName: name, StartedAt: at, Until: at.Add(time.Duration(i+1) * time.Minute),
			Cause: githubrate.CauseSecondaryLimit, Detail: "You have exceeded a secondary rate limit; Retry-After 330"})
	}
	counter := githubrate.NewCounterWithClock(func() time.Time { return at })
	for _, resource := range []string{githubrate.Core, githubrate.GraphQL} {
		if _, err := counter.Observe(scope.ID, resource, githubrate.Bucket{Used: 3766, Limit: 15000, Reset: at.Add(30 * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	identity := Identity{Program: ProgramDaemon, Deployment: "box-lnx-7", Project: "LINUX", Process: "box-lnx-7/4242", StartedAt: at.Add(-time.Hour)}
	pass := NewPass(Config{Identity: identity, Counter: counter, Accumulator: accumulator, Scopes: func() []Scope { return []Scope{scope} },
		Publish: JetStreamPublish(js), Log: slog.New(slog.DiscardHandler)})
	pass.Once(t.Context(), at)
	info, err := legacy.StreamInfo(Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	total, calls, withWindows, windows := 0, 0, 0, 0
	holds := map[string]bool{}
	var payloads []Payload
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := legacy.GetMsg(Stream, seq, testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		stored := storedBytesOf(msg)
		total += stored
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		payload := payloadOf(t, envelope)
		if stored > storedCap {
			t.Errorf("message %s takes %d bytes in the stream, past the cap of %d", envelope.SourceEventID, stored, storedCap)
		}
		if want := MessageID(identity, scope, payload.Seq); envelope.SourceEventID != want || msg.Header.Get(natsgo.MsgIdHdr) != want {
			t.Errorf("message seq %d has id %q and Nats-Msg-Id %q, want %q", payload.Seq, envelope.SourceEventID, msg.Header.Get(natsgo.MsgIdHdr), want)
		}
		if !payload.ReadAt.Equal(at) || payload.Leaving {
			t.Errorf("message seq %d is read at %v, leaving %v; want the minute's %v, not leaving", payload.Seq, payload.ReadAt, payload.Leaving, at)
		}
		for _, count := range cellsOf(payload) {
			calls += count
		}
		if len(payload.Windows) > 0 {
			withWindows++
			windows += len(payload.Windows)
		}
		for _, hold := range payload.HoldsSet {
			holds[hold.HoldID] = true
		}
		payloads = append(payloads, payload)
	}
	if uint64(total) != info.State.Bytes {
		t.Fatalf("the messages take %d bytes as counted here, the stream counts %d", total, info.State.Bytes)
	}
	if gaps := seqGaps(payloads); len(gaps) != 0 {
		t.Errorf("seq gaps %v, want the minute's messages numbered from 1", gaps)
	}
	if calls != 2*60*3*7 {
		t.Errorf("the messages hold %d calls and listed cells, want the minute's 1,260 calls in 1,260 cells", calls)
	}
	if len(holds) != 20 || withWindows != 1 || windows != 2 {
		t.Errorf("the messages hold %d holds and %d windows in %d messages, want 20 holds and the 2 windows in one message", len(holds), windows, withWindows)
	}
	t.Logf("the largest minute: %d messages, %d bytes in the stream", len(payloads), total)
}

func TestTheLargestMinuteIsPartedUnderTheCapAndAddsUpToItsOneMessage(t *testing.T) {
	if MaxStoredBytes != 65536 {
		t.Fatalf("MaxStoredBytes = %d, want the stated cap of 65,536", MaxStoredBytes)
	}
	conn, legacy := notificationStream(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	windows, callers, holds := largestMinute(at)
	identity := Identity{Program: ProgramDaemon, Deployment: "box-lnx-7", Project: "LINUX", Process: "box-lnx-7/4242", StartedAt: at.Add(-time.Hour)}
	scope := InstallationScope(5341305, 171974194, "octo-org")
	previous := at.Add(-time.Minute)
	stored := func(envelope listenerwire.Envelope) int {
		t.Helper()
		before, err := legacy.StreamInfo(Stream, testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := JetStreamPublish(js)(t.Context(), envelope); err != nil {
			t.Fatalf("publish %s: %v", envelope.SourceEventID, err)
		}
		after, err := legacy.StreamInfo(Stream, testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		charged := int(after.State.Bytes - before.State.Bytes)
		if computed, err := StoredBytes(envelope); err != nil || computed != charged {
			t.Fatalf("StoredBytes gives %d (%v) for %s, the stream charged %d", computed, err, envelope.SourceEventID, charged)
		}
		return charged
	}
	whole, err := Envelope(identity, scope, 99999, at, &previous, false, windows, callers, holds)
	if err != nil {
		t.Fatal(err)
	}
	size := stored(whole)
	if size <= MaxStoredBytes {
		t.Fatalf("control: the minute as one message takes %d bytes, within the cap of %d, so its parts prove nothing", size, MaxStoredBytes)
	}
	t.Logf("control: the minute as one message takes %d bytes in the stream, past the cap of %d", size, MaxStoredBytes)
	one := payloadOf(t, whole)
	for first, leaving := range map[int64]bool{100000: false, 200000: true} {
		parts, err := Envelopes(identity, scope, first, at, &previous, leaving, windows, callers, holds)
		if err != nil {
			t.Fatal(err)
		}
		if len(parts) < 2 {
			t.Fatalf("Envelopes made %d message of the minute, want parts", len(parts))
		}
		var payloads []Payload
		var held []githubrate.Hold
		for i, part := range parts {
			seq := first + int64(i)
			if size := stored(part); size > MaxStoredBytes {
				t.Errorf("part seq %d takes %d bytes in the stream, past the cap of %d", seq, size, MaxStoredBytes)
			}
			payload := payloadOf(t, part)
			wantPrevious, wantWindows := at, 0
			if i == 0 {
				wantPrevious, wantWindows = previous, len(windows)
			}
			if payload.Seq != seq || part.SourceEventID != MessageID(identity, scope, seq) {
				t.Errorf("part %d is seq %d under id %q, want seq %d under its own id", i, payload.Seq, part.SourceEventID, seq)
			}
			if !payload.ReadAt.Equal(at) || payload.Leaving != leaving || payload.PreviousReadAt == nil || !payload.PreviousReadAt.Equal(wantPrevious) {
				t.Errorf("part seq %d: read_at %v, leaving %v, previous_read_at %v; want %v, %v, %v", seq, payload.ReadAt, payload.Leaving, payload.PreviousReadAt, at, leaving, wantPrevious)
			}
			if len(payload.Windows) != wantWindows {
				t.Errorf("part seq %d holds %d windows, want %d: the windows in the first part alone", seq, len(payload.Windows), wantWindows)
			}
			if payload.Part != i+1 || payload.Parts != len(parts) {
				t.Errorf("part seq %d is part %d of %d, want %d of %d", seq, payload.Part, payload.Parts, i+1, len(parts))
			}
			payloads = append(payloads, payload)
			held = append(held, payload.HoldsSet...)
		}
		if got, want := cellsOf(payloads...), cellsOf(one); !maps.Equal(got, want) {
			t.Errorf("the parts hold the calls %v, want the one message's %v", got, want)
		}
		if !slices.EqualFunc(held, one.HoldsSet, func(a, b githubrate.Hold) bool { return a.HoldID == b.HoldID && a.Until.Equal(b.Until) }) {
			t.Errorf("the parts hold the holds %v, want the one message's %v, each once", held, one.HoldsSet)
		}
		t.Logf("leaving %v: the minute in %d parts", leaving, len(parts))
	}
}

func TestAStopThatLosesItsLeavingMinutesLastPartSendsNoMessageThatClosesTheMinute(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	identity := Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)}
	scope := InstallationScope(5341305, 171974194, "octo-org")
	closes := func(payload map[string]any) bool {
		return payload["leaving"] == true && payload["part"] == payload["parts"]
	}
	for _, refused := range []bool{false, true} {
		accumulator := githubrate.NewAccumulator()
		for i := range 60 {
			for _, resource := range []string{"core", "graphql", "search"} {
				for _, class := range []string{"2xx", "304", "3xx", "4xx", "5xx", "error", "refused"} {
					accumulator.Record(githubrate.Call{Installation: scope.ID, Caller: fmt.Sprintf("a_long_caller_kind_name_%02d", i), Resource: resource, StatusClass: class})
				}
			}
		}
		var taken []map[string]any
		sent := 0
		pass := NewPass(Config{Identity: identity, Accumulator: accumulator, Clock: clocktest.New(at), Scopes: func() []Scope { return []Scope{scope} },
			Log: slog.New(slog.DiscardHandler), StopBy: func() time.Time { return time.Now().Add(150 * time.Millisecond) },
			Publish: func(_ context.Context, envelope listenerwire.Envelope) error {
				sent++
				if refused && envelope.SourceEventID != MessageID(identity, scope, 1) {
					return errors.New("the stream refused the stop's last part")
				}
				var payload map[string]any
				if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
					return err
				}
				taken = append(taken, payload)
				return nil
			}})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		pass.Run(ctx)
		var closing []bool
		for _, payload := range taken {
			closing = append(closing, closes(payload))
		}
		switch {
		case !refused && (len(taken) < 2 || slices.Index(closing, true) != len(taken)-1):
			t.Errorf("control: the stop's %d messages close the minute %v, want parts of which the last alone closes it", len(taken), closing)
		case refused && (len(taken) != 1 || sent < 2 || closing[0]):
			t.Errorf("the stream took %d of the stop's messages, closing the minute %v, after %d sends; want the first part alone, not closing it", len(taken), closing, sent)
		}
		t.Logf("refused %v: the stream took %d messages, closing the minute %v", refused, len(taken), closing)
	}
}

func TestAQuietMinuteIsOneMessageAsBefore(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	identity := Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)}
	scope := InstallationScope(5341305, 171974194, "octo-org")
	callers, holds := githubrate.NewAccumulator("api", "ci_reconcile").Take(scope.ID)
	previous := at.Add(-time.Minute)
	one, err := Envelope(identity, scope, 7, at, &previous, false, []githubrate.Window{}, callers, holds)
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := Envelopes(identity, scope, 7, at, &previous, false, []githubrate.Window{}, callers, holds)
	if err != nil {
		t.Fatal(err)
	}
	if len(quiet) != 1 || quiet[0].Payload != one.Payload || quiet[0].SourceEventID != one.SourceEventID ||
		quiet[0].Topic != one.Topic || quiet[0].PayloadSummary != one.PayloadSummary {
		t.Fatalf("Envelopes made %v, want the one message Envelope makes, %v", quiet, one)
	}
}

func TestACallerOrHoldPastAPartIsSplitOrCut(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	identity := Identity{Program: ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)}
	scope := NoneScope(ProgramDispatch)
	var calls []githubrate.CallCount
	for i := range 2000 {
		for _, class := range []string{"2xx", "304", "3xx", "4xx", "5xx", "error", "refused"} {
			calls = append(calls, githubrate.CallCount{Resource: fmt.Sprintf("resource_%04d", i), StatusClass: class, Count: i + 1})
		}
	}
	long := strings.Repeat("\x01<", 100_000)
	callers := []githubrate.CallerCalls{{Caller: "api", Calls: calls}, {Caller: long, Calls: []githubrate.CallCount{{Resource: long, StatusClass: "2xx", Count: 3}}}}
	holds := []githubrate.Hold{{HoldID: long, ScopeKind: githubrate.ScopeUser, ScopeID: long, Stops: githubrate.StopsAll, StopsName: long,
		StartedAt: at, Until: at.Add(time.Minute), Cause: githubrate.CausePrimaryLimit, Detail: long}}
	alone, err := Envelope(identity, scope, 1, at, nil, false, nil, nil, holds)
	if err != nil {
		t.Fatal(err)
	}
	if size, err := StoredBytes(alone); err != nil || size <= MaxStoredBytes {
		t.Fatalf("control: the hold uncut takes %d bytes (%v), within the cap, so its cut proves nothing", size, err)
	}
	parts, err := Envelopes(identity, scope, 1, at, nil, false, nil, callers, holds)
	if err != nil {
		t.Fatal(err)
	}
	var payloads []Payload
	var held []githubrate.Hold
	for i, part := range parts {
		size, err := StoredBytes(part)
		if err != nil {
			t.Fatal(err)
		}
		if size > MaxStoredBytes {
			t.Errorf("part %d takes %d bytes in the stream, past the cap of %d", i, size, MaxStoredBytes)
		}
		payload := payloadOf(t, part)
		payloads = append(payloads, payload)
		held = append(held, payload.HoldsSet...)
	}
	cut := githubrate.Clip(long)
	if len(cut) > githubrate.ErrorLimit {
		t.Fatalf("the cut string is %d bytes, past githubrate.ErrorLimit", len(cut))
	}
	want := cellsOf(Payload{Callers: []githubrate.CallerCalls{callers[0], {Caller: cut, Calls: []githubrate.CallCount{{Resource: cut, StatusClass: "2xx", Count: 3}}}}})
	if got := cellsOf(payloads...); !maps.Equal(got, want) {
		t.Errorf("the parts hold %d cells and callers, want the %d of api's calls split across parts and the long caller's cut", len(got), len(want))
	}
	if len(held) != 1 || held[0].HoldID != cut || held[0].ScopeID != cut || held[0].StopsName != cut || held[0].Detail != cut {
		t.Errorf("the parts hold %d holds, want the one hold with each long string cut to %d bytes", len(held), githubrate.ErrorLimit)
	}
	t.Logf("api's %d calls and the long caller and hold in %d parts", len(calls), len(parts))
}

// A pod's Deployment is its name less the ReplicaSet's and the pod's generated suffixes; a name of
// no such form, a host outside Kubernetes, is its own.
func TestAPodsDeploymentIsItsNameLessItsGeneratedSuffixes(t *testing.T) {
	for pod, want := range map[string]string{
		"dispatch-60a4923-7d9f8c6b5-x2x9q": "dispatch-60a4923",
		"envoy-dispatch-6d8f9c7b5-abcde":   "envoy-dispatch",
		"box-lnx-7":                        "box-lnx-7",
		"dispatch":                         "dispatch",
		"web-Abc12-x2x9q":                  "web-Abc12-x2x9q",
	} {
		if got := PodDeployment(pod); got != want {
			t.Errorf("PodDeployment(%q) = %q, want %q", pod, got, want)
		}
	}
}

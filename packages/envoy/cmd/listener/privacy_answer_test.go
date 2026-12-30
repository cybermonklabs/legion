package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const privacyAnswerLeaderRead = "$JS.API.STREAM.MSG.GET.KV_" + bus.PrivacyAnswerBucket

func createPrivacyAnswerBucket(t *testing.T, client *bus.Client) {
	t.Helper()
	_, err := client.JS().KeyValue(bus.PrivacyAnswerBucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		_, err = client.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: natsgo.MemoryStorage})
	}
	if err != nil {
		t.Fatalf("prepare %s: %v", bus.PrivacyAnswerBucket, err)
	}
}

func storePrivacyAnswer(t *testing.T, client *bus.Client, value string) {
	t.Helper()
	createPrivacyAnswerBucket(t, client)
	if _, err := bus.WritePrivacyAnswer(testwait.Context(t), client, value, nil); err != nil {
		t.Fatalf("store the %s privacy answer: %v", value, err)
	}
}

func listenerPrivacyAnswer(t *testing.T, client *bus.Client, value string) *privacyAnswer {
	t.Helper()
	storePrivacyAnswer(t, client, value)
	answer := newPrivacyAnswer(client, logging.New("test"))
	answer.refresh(t.Context())
	if got := answer.current(); got != value {
		t.Fatalf("the listener's privacy answer = %q, want the stored %q", got, value)
	}
	return answer
}

func pollPrivacyAnswer(t *testing.T, answer *privacyAnswer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		answer.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the privacy answer's reader to stop", done)
	})
}

func attachPrivacyAnswer(rig *privateRig, answer *privacyAnswer) {
	rig.deps.privacy, rig.deps.delivery.privacy, rig.relays.cfg.privacy, rig.private.privacy = answer, answer, answer, answer
}

func rigPrivacyAnswer(t *testing.T, rig *privateRig, value string) {
	t.Helper()
	answer := listenerPrivacyAnswer(t, rig.harness.client, value)
	pollPrivacyAnswer(t, answer)
	attachPrivacyAnswer(rig, answer)
}

func refusedPrivacyRead(context.Context, *bus.Client) (bus.LeaderEntry, error) {
	return bus.LeaderEntry{}, bus.ErrPublishDenied
}

func losePrivacyAnswer(t *testing.T, answer *privacyAnswer) {
	t.Helper()
	answer.read = refusedPrivacyRead
	answer.refresh(t.Context())
	if got := answer.current(); got != "" {
		t.Fatalf("a refused read left the privacy answer %q, want it unknown", got)
	}
}

func readAnswers(t *testing.T, values ...string) *privacyAnswer {
	t.Helper()
	answer := newPrivacyAnswer(nil, logging.New("test"))
	answer.clock = clocktest.New(time.Now())
	for _, value := range values {
		answer.read = refusedPrivacyRead
		if value != "" {
			answer.read = func(context.Context, *bus.Client) (bus.LeaderEntry, error) {
				return bus.LeaderEntry{Kind: bus.LeaderPut, Value: []byte(value)}, nil
			}
		}
		answer.refresh(t.Context())
		if got := answer.current(); got != value {
			t.Fatalf("the privacy answer after a read of %q = %q", value, got)
		}
	}
	return answer
}

func TestAnAnswerStoredWhileTheLastOneEndsIsTheAnswer(t *testing.T) {
	t.Parallel()
	answer, later := readAnswers(t, bus.PrivacyAnswerOpen), clocktest.New(time.Now().Add(privacyAnswerLifetime))
	answer.clock = later
	refresh := sync.OnceFunc(func() {
		answer.view.Store(&privacySnapshot{value: bus.PrivacyAnswerRestricted, started: later.Now(), wall: later.Now().Round(0)})
	})
	answer.wallNow = func() time.Time {
		refresh()
		return later.Now()
	}
	if got := answer.current(); got != bus.PrivacyAnswerRestricted {
		t.Fatalf("the privacy answer read while a fresh one took the place of the one that ended = %q, want %q", got, bus.PrivacyAnswerRestricted)
	}
}

func TestThePrivacyAnswerEndsThirtySecondsAfterItsReadOnEitherClock(t *testing.T) {
	t.Parallel()
	for _, passed := range []string{"both clocks", "the wall clock alone", "the monotonic clock alone"} {
		t.Run(passed, func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			storePrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
			start := time.Now()
			fake := clocktest.New(start)
			var slept atomic.Int64
			answer := newPrivacyAnswer(client, logging.New("test"))
			answer.clock = fake
			answer.wallNow = func() time.Time {
				if passed == "the monotonic clock alone" {
					return start
				}
				return fake.Now().Add(time.Duration(slept.Load()))
			}
			answer.refresh(t.Context())
			pass := func(d time.Duration) {
				if passed != "the wall clock alone" {
					fake.Advance(d)
				} else {
					slept.Add(int64(d))
				}
			}
			pass(30*time.Second - time.Nanosecond)
			if got := answer.current(); got != "open" {
				t.Fatalf("just inside 30 seconds the answer is %q, want open", got)
			}
			pass(time.Nanosecond)
			if got := answer.current(); got != "" {
				t.Fatalf("30 seconds after its read the answer is %q, want unknown", got)
			}
			slept.Store(0)
			if got := answer.current(); got != "" {
				t.Fatalf("a wall clock set back revived the expired answer %q", got)
			}
			answer.refresh(t.Context())
			if got := answer.current(); got != "open" {
				t.Fatalf("a new leader read left the answer %q, want open", got)
			}
		})
	}
}

func TestAPrivacyReadThatAnswersAfterItsLifetimeGrantsNothing(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	storePrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(client, logging.New("test"))
	answer.clock = fake
	read, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	answer.read = func(_ context.Context, client *bus.Client) (bus.LeaderEntry, error) {
		entry, err := bus.ReadPrivacyAnswer(testwait.Context(t), client)
		close(read)
		<-release
		return entry, err
	}
	go func() {
		defer close(finished)
		answer.refresh(t.Context())
	}()
	testwait.Receive(t, "the leader to answer the slow read", read)
	fake.Advance(31 * time.Second)
	close(release)
	testwait.Receive(t, "the slow read to finish", finished)
	if got := answer.current(); got != "" {
		t.Fatalf("a read that answered 31 seconds after it started left the answer %q, want unknown", got)
	}
	if err := client.JS().DeleteKeyValue(bus.PrivacyAnswerBucket); err != nil {
		t.Fatal(err)
	}
	answer.read = bus.ReadPrivacyAnswer
	answer.refresh(t.Context())
	if got := answer.current(); got != "" {
		t.Fatalf("the slow read saw a stored answer, but its loss reads %q, want unknown", got)
	}
}

func TestAMissingPrivacyAnswerBucketIsUnknownWhereAnOperatorMakesTheStores(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithEnvironment(func(key string) (string, bool) {
		return "1", key == bus.StreamsOperatorMadeEnvVar
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	var logged logtest.Buffer
	answer := newPrivacyAnswer(client, logging.NewWithWriter("test", &logged))
	answer.refresh(t.Context())
	if got := answer.current(); got != "" || answer.unknown() != 1 {
		t.Fatalf("with no bucket the answer is %q (unknown %d), want unknown", got, answer.unknown())
	}
	if lines := logged.String(); !strings.Contains(lines, "KV_"+bus.PrivacyAnswerBucket+" is missing") || !strings.Contains(lines, bus.RepairTopologyJob.String()) {
		t.Errorf("the listener logged %s, want the missing bucket and the step that makes it", lines)
	}
	createPrivacyAnswerBucket(t, client)
	answer.refresh(t.Context())
	if got := answer.current(); got != bus.PrivacyAnswerOpen || answer.unknown() != 0 {
		t.Fatalf("with an empty bucket the answer is %q (unknown %d), want open", got, answer.unknown())
	}
	if err := client.JS().DeleteKeyValue(bus.PrivacyAnswerBucket); err != nil {
		t.Fatal(err)
	}
	answer.refresh(t.Context())
	if got := answer.current(); got != "" || answer.unknown() != 1 {
		t.Fatalf("once the bucket is lost again the answer is %q (unknown %d), want unknown at once", got, answer.unknown())
	}
}

func TestOnlyAValidOrNeverStoredPrivacyAnswerIsKnown(t *testing.T) {
	t.Parallel()
	t.Run("no bucket and no key were ever stored", func(t *testing.T) {
		client := setupPublishTestClient(t)
		if err := client.JS().DeleteKeyValue(bus.PrivacyAnswerBucket); err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) && !errors.Is(err, natsgo.ErrBucketNotFound) {
			t.Fatal(err)
		}
		answer := newPrivacyAnswer(client, logging.New("test"))
		if got := answer.current(); got != "" {
			t.Fatalf("before the first read the answer is %q, want unknown", got)
		}
		answer.refresh(t.Context())
		if got := answer.current(); got != "open" {
			t.Fatalf("with no bucket the answer is %q, want open", got)
		}
		createPrivacyAnswerBucket(t, client)
		answer.refresh(t.Context())
		if got := answer.current(); got != "open" {
			t.Fatalf("with no key the answer is %q, want open", got)
		}
	})
	for _, lost := range []struct {
		name string
		lose func(*testing.T, *bus.Client)
	}{
		{"the bucket is lost", func(t *testing.T, client *bus.Client) {
			if err := client.JS().DeleteKeyValue(bus.PrivacyAnswerBucket); err != nil {
				t.Fatal(err)
			}
		}},
		{"the key is purged", func(t *testing.T, client *bus.Client) {
			if err := client.JS().PurgeStream("KV_" + bus.PrivacyAnswerBucket); err != nil {
				t.Fatal(err)
			}
		}},
		{"the key is deleted", func(t *testing.T, client *bus.Client) {
			kv, err := client.JS().KeyValue(bus.PrivacyAnswerBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := kv.Delete(bus.PrivacyAnswerKey); err != nil {
				t.Fatal(err)
			}
		}},
		{"another value is stored", func(t *testing.T, client *bus.Client) { storePrivacyAnswer(t, client, "public") }},
		{"the message server wrote the record", func(t *testing.T, client *bus.Client) {
			kv, err := client.JS().KeyValue(bus.PrivacyAnswerBucket)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.PutString("source", bus.PrivacyAnswerOpen); err != nil {
				t.Fatal(err)
			}
			testnats.ServerCopiesKey(t, client.Connection(), bus.PrivacyAnswerBucket, bus.PrivacyAnswerKey, bus.PrivacyAnswerBucket, "source")
		}},
	} {
		t.Run(lost.name, func(t *testing.T) {
			client := setupPublishTestClient(t)
			answer := listenerPrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
			lost.lose(t, client)
			answer.refresh(t.Context())
			if got := answer.current(); got != "" {
				t.Fatalf("once %s the answer is %q, want unknown", lost.name, got)
			}
			storePrivacyAnswer(t, client, bus.PrivacyAnswerRestricted)
			answer.refresh(t.Context())
			if got := answer.current(); got != "restricted" {
				t.Fatalf("a new stored answer reads %q, want restricted", got)
			}
		})
	}
}

func TestARefusedPrivacyReadEndsTheAnswerButALostHubWaitsForItsAge(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	storePrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(client, logging.New("test"))
	answer.clock = fake
	answer.refresh(t.Context())
	losePrivacyAnswer(t, answer)
	answer.read = bus.ReadPrivacyAnswer
	answer.refresh(t.Context())
	if got := answer.current(); got != "open" {
		t.Fatalf("control: the restored read left the answer %q, want open", got)
	}
	client.Connection().Close()
	fake.Advance(30*time.Second - time.Nanosecond)
	if got := answer.current(); got != "open" {
		t.Fatalf("with its hub connection closed for less than 30 seconds the answer is %q, want open", got)
	}
	fake.Advance(time.Nanosecond)
	if got := answer.current(); got != "" {
		t.Fatalf("with its hub connection closed for 30 seconds the answer is %q, want unknown", got)
	}
}

func TestThePrivacyAnswerIsReadEveryTwoSecondsUntilItsLifetimeEnds(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	storePrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
	fake := clocktest.New(time.Now())
	answer := newPrivacyAnswer(client, logging.New("test"))
	answer.clock = fake
	answer.refresh(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		answer.run(ctx)
	}()
	fake.AwaitArmedAt(t, "the next privacy answer read", fake.Now().Add(2*time.Second))
	storePrivacyAnswer(t, client, bus.PrivacyAnswerRestricted)
	if got := answer.current(); got != "open" {
		t.Fatalf("before the next read the answer is %q, want the last one, open", got)
	}
	fake.Advance(2 * time.Second)
	testwait.Eventually(t, "the scheduled read to take the new answer", func() bool { return answer.current() == "restricted" })
	cancel()
	testwait.Receive(t, "the privacy answer's reader to stop with its lifetime", done)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("the stopped reader left timers armed at %v", armed)
	}
}

func TestTransientPrivacyReadFailuresKeepEitherAnswerUntilItsOriginalExpiry(t *testing.T) {
	t.Parallel()
	for _, value := range []string{bus.PrivacyAnswerOpen, bus.PrivacyAnswerRestricted} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			storePrivacyAnswer(t, client, value)
			fake := clocktest.New(time.Now())
			answer := newPrivacyAnswer(client, logging.New("test"))
			answer.clock = fake
			answer.refresh(t.Context())
			answer.read = func(context.Context, *bus.Client) (bus.LeaderEntry, error) {
				return bus.LeaderEntry{}, natsgo.ErrTimeout
			}
			fake.Advance(29 * time.Second)
			answer.refresh(t.Context())
			if got := answer.current(); got != value {
				t.Fatalf("after a failed read inside its lifetime the answer is %q, want %q", got, value)
			}
			fake.Advance(time.Second)
			answer.refresh(t.Context())
			if got := answer.current(); got != "" {
				t.Fatalf("after a failed read at its original expiry the answer is %q, want unknown", got)
			}
		})
	}
}

func TestPublicRequestsAndDurableFramesContinueAcrossPrivacyReadOutagesUntilExpiry(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"disconnect and reconnect", "disconnect past expiry", "no responders"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			hub := testnats.URL(t)
			rig := newPrivateRigWith(t, privateRigOptions{url: hub, nakDelay: time.Millisecond})
			proxy := testnats.StartProxy(t, hub)
			reader := setupPublishTestClientOn(t, proxy.URL())
			storePrivacyAnswer(t, reader, bus.PrivacyAnswerOpen)
			fake := clocktest.New(time.Now())
			answer := newPrivacyAnswer(reader, logging.New("test"))
			answer.clock = fake
			answer.refresh(t.Context())
			attachPrivacyAnswer(rig, answer)
			access := bus.NewDispatchSessionAccess(rig.harness.client)
			rig.deps.receivingReports = newReceivingReports(rig.harness.client, access, rig.harness.config.logger)
			rig.deps.delivery.sessionAccess, rig.relays.cfg.sessionAccess = access, access
			var itemChecks atomic.Int32
			service := setupPublishTestClientOn(t, hub)
			stop, err := bus.ServeDispatchSessionAccess(t.Context(), service, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				if request.Item != nil {
					itemChecks.Add(1)
					return bus.DispatchSessionAccessAnswer{}, errors.New("no item verdict is available")
				}
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			if err := service.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			receiver := startSessionStandIn(t, hub, privIntruder, answerDone)
			token := rig.personToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the all-public registration before the outage")
			conn := reader.Connection()
			reconnects := conn.Stats().Reconnects
			if mode != "no responders" {
				proxy.Cut()
				t.Cleanup(proxy.Restore)
				testwait.Eventually(t, "the privacy reader to disconnect", func() bool { return !conn.IsConnected() })
			} else {
				answer.read = func(context.Context, *bus.Client) (bus.LeaderEntry, error) {
					return bus.LeaderEntry{}, natsgo.ErrNoResponders
				}
			}
			fake.Advance(29 * time.Second)
			answer.refresh(t.Context())
			deliver := func(stage string) {
				t.Helper()
				registration := rig.subscribe(t, token, privIntruder, infraEvent)
				if registration.Code != http.StatusOK {
					t.Errorf("%s registration inside the original lifetime: status %d (%s), want 200", stage, registration.Code, registration.Body.String())
				}
				item := listenerTestEnvelope(infraEvent, "public-outage-"+stage)
				item.Source = "dispatch"
				if _, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, item)); err != nil {
					t.Fatal(err)
				}
				marker, _ := rig.storeEvent(t, infraEvent)
				if first := receiveFrames(t, receiver, 1)[0]; first.item.EventID != item.EventID {
					t.Fatalf("%s delivered %s before public item %s, want the item before marker %s", stage, first.item.EventID, item.EventID, marker.EventID)
				}
				receiver.noneBefore(t, marker)
			}
			deliver("during the outage")
			if mode == "disconnect and reconnect" {
				proxy.Restore()
				testwait.Eventually(t, "the privacy reader to reconnect without another successful read", func() bool {
					current := reader.Connection()
					return current != nil && current.IsConnected() && (current != conn || current.Stats().Reconnects > reconnects)
				})
				deliver("after reconnect")
				answer.read = func(context.Context, *bus.Client) (bus.LeaderEntry, error) {
					return bus.LeaderEntry{}, natsgo.ErrNoResponders
				}
			}
			fake.Advance(time.Second)
			answer.refresh(t.Context())
			requireUnplacedRefusal(t, rig.subscribe(t, token, privIntruder, infraEvent), "the same registration after the original answer expires")
			waiting := listenerTestEnvelope(infraEvent, "waiting-after-privacy-expiry")
			waiting.Source = "dispatch"
			ack, err := rig.harness.client.JS().Publish(infraEvent, marshalListenerEnvelope(t, waiting))
			if err != nil {
				t.Fatal(err)
			}
			marker, markerSeq := rig.storeEvent(t, infraEvent)
			receiver.noneBefore(t, marker)
			testwait.Until(t, "the expired answer to leave the Dispatch frame pending below a delivered agent marker", func() (*natsgo.ConsumerInfo, bool) {
				info := consumerInfo(t, rig, privIntruder)
				return info, info.AckFloor.Stream < ack.Sequence && info.NumAckPending > 0 && info.Delivered.Stream >= markerSeq
			})
			if mode == "disconnect past expiry" {
				proxy.Restore()
				testwait.Eventually(t, "the expired answer's reader to reconnect for recovery", func() bool {
					return reader.Connection().IsConnected()
				})
			}
			answer.read = bus.ReadPrivacyAnswer
			answer.refresh(t.Context())
			if got := receiveFrames(t, receiver, 1)[0].item.EventID; got != waiting.EventID {
				t.Fatalf("the recovered answer delivered %s, want the pending frame %s", got, waiting.EventID)
			}
			if got := itemChecks.Load(); got != 0 {
				t.Fatalf("public or unknown answers made %d item checks, want zero", got)
			}
		})
	}
}

func TestPrivacyAnswerDiagnosticsExplainFailureExpiryAndRecovery(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	storePrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
	fake := clocktest.New(time.Now())
	logs := &logtest.Buffer{}
	answer := newPrivacyAnswer(client, logging.NewWithWriter("test", logs))
	answer.clock = fake
	answer.refresh(t.Context())
	failure := errors.New("injected privacy leader read failure")
	answer.read = func(context.Context, *bus.Client) (bus.LeaderEntry, error) { return bus.LeaderEntry{}, failure }
	answer.refresh(t.Context())
	answer.refresh(t.Context())
	lines := logtest.JSONLines(t, logs.String())
	if len(lines) != 1 || lines[0]["level"] != "WARN" || !strings.Contains(fmtPrivacyLogField(lines[0], "error"), failure.Error()) {
		t.Fatalf("the first transient failure logged %v, want one WARN with its actual cause", lines)
	}
	if got := answer.current(); got != "open" {
		t.Fatalf("logging a transient failure ended the answer %q", got)
	}
	fake.Advance(30 * time.Second)
	answer.refresh(t.Context())
	answer.refresh(t.Context())
	lines = logtest.JSONLines(t, logs.String())
	if len(lines) != 2 || lines[1]["level"] != "WARN" || fmtPrivacyLogField(lines[1], "reason") == "" || fmtPrivacyLogField(lines[1], "effect") == "" || !strings.Contains(fmtPrivacyLogField(lines[1], "read_error"), failure.Error()) {
		t.Fatalf("expiry logged %v, want one age-expired WARN naming its effect and read failure", lines)
	}
	expiryReason := fmtPrivacyLogField(lines[1], "reason")
	if readReason := fmtPrivacyLogField(lines[0], "reason"); readReason == "" || readReason == expiryReason {
		t.Fatalf("read failure and age expiry logged indistinguishable causes: %v", lines)
	}
	fake.Advance(30*time.Second - time.Nanosecond)
	answer.refresh(t.Context())
	if got := len(logtest.JSONLines(t, logs.String())); got != 2 {
		t.Fatalf("before the next 30-second report there are %d log lines, want 2", got)
	}
	fake.Advance(time.Nanosecond)
	answer.refresh(t.Context())
	lines = logtest.JSONLines(t, logs.String())
	if len(lines) != 3 || lines[2]["level"] != "WARN" || fmtPrivacyLogField(lines[2], "effect") == "" {
		t.Fatalf("continued unknown state logged %v, want another effect WARN after 30 seconds", lines)
	}
	answer.read = bus.ReadPrivacyAnswer
	answer.refresh(t.Context())
	answer.refresh(t.Context())
	lines = logtest.JSONLines(t, logs.String())
	if len(lines) != 4 || lines[3]["level"] != "INFO" || answer.current() != "open" {
		t.Fatalf("recovery logged %v and reads %q, want one INFO and open", lines, answer.current())
	}
	losePrivacyAnswer(t, answer)
	lines = logtest.JSONLines(t, logs.String())
	if len(lines) != 6 || lines[4]["level"] != "WARN" || lines[5]["level"] != "WARN" || fmtPrivacyLogField(lines[5], "reason") == "" || fmtPrivacyLogField(lines[5], "reason") == expiryReason || !strings.Contains(fmtPrivacyLogField(lines[5], "error"), bus.ErrPublishDenied.Error()) {
		t.Fatalf("a new refused-read transition logged %v, want a cause WARN and an immediate unknown WARN", lines)
	}
}

func fmtPrivacyLogField(line map[string]any, field string) string {
	value, _ := line[field].(string)
	return value
}

func TestPrivacyAnswerDiagnosticsDistinguishInvalidMissingAndServerRecords(t *testing.T) {
	t.Parallel()
	reasons := make(map[string]string)
	for _, row := range []struct {
		name  string
		entry bus.LeaderEntry
	}{
		{"invalid value", bus.LeaderEntry{Kind: bus.LeaderPut, Value: []byte("do-not-log-this-value")}},
		{"server-written record", bus.LeaderEntry{Kind: bus.LeaderServerWritten}},
		{"missing answer", bus.LeaderEntry{Kind: bus.LeaderAbsent}},
		{"deleted answer", bus.LeaderEntry{Kind: bus.LeaderMarker}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := setupPublishTestClient(t)
			storePrivacyAnswer(t, client, bus.PrivacyAnswerOpen)
			logs := &logtest.Buffer{}
			answer := newPrivacyAnswer(client, logging.NewWithWriter("test", logs))
			answer.refresh(t.Context())
			answer.read = func(context.Context, *bus.Client) (bus.LeaderEntry, error) { return row.entry, nil }
			answer.refresh(t.Context())
			answer.refresh(t.Context())
			lines := logtest.JSONLines(t, logs.String())
			if answer.current() != "" || len(lines) != 2 || lines[0]["level"] != "WARN" || lines[1]["level"] != "WARN" || fmtPrivacyLogField(lines[1], "reason") == "" || fmtPrivacyLogField(lines[1], "error") == "" {
				t.Fatalf("%s reads %q and logs %v, want unknown with its own cause and one effect report", row.name, answer.current(), lines)
			}
			reasons[row.name] = fmtPrivacyLogField(lines[1], "reason")
			if strings.Contains(logs.String(), "do-not-log-this-value") {
				t.Fatal("the invalid privacy answer's value was logged")
			}
		})
	}
	if reasons["invalid value"] == reasons["server-written record"] || reasons["invalid value"] == reasons["missing answer"] || reasons["server-written record"] == reasons["missing answer"] {
		t.Fatalf("invalid, server-written and missing records logged indistinguishable causes: %v", reasons)
	}
}

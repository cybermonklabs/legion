package bus

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func servedConfig(t testing.TB, conn *nats.Conn) jetstream.StreamConfig {
	t.Helper()
	config, err := ServedStreamConfig(testnats.Context(t), conn, Stream)
	if err != nil {
		t.Fatalf("read %s as the server serves it: %v", Stream, err)
	}
	return config
}

// changeServedStream updates the stream through nats.go's jetstream package, so every field the
// server serves, allow_batched among them, stays as change leaves it.
func changeServedStream(t testing.TB, conn *nats.Conn, change func(*jetstream.StreamConfig)) {
	t.Helper()
	config := servedConfig(t, conn)
	config.Metadata = maps.Clone(config.Metadata)
	change(&config)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("update %s through nats.go's jetstream package: %v", Stream, err)
	}
}

func setStreamAllowsBatches(t testing.TB, conn *nats.Conn, allowed bool) {
	t.Helper()
	changeServedStream(t, conn, func(config *jetstream.StreamConfig) { config.AllowBatchPublish = allowed })
}

func requireAllowsBatches(t testing.TB, conn *nats.Conn, after string, want bool) jetstream.StreamConfig {
	t.Helper()
	served := servedConfig(t, conn)
	if served.AllowBatchPublish != want {
		t.Fatalf("after %s the stream serves allow_batched %t, want %t", after, served.AllowBatchPublish, want)
	}
	return served
}

func ownServer(t *testing.T) (string, *nats.Conn, nats.JetStreamContext) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return url, conn, js
}

type plainCalls struct{ nats.JetStreamContext }

func (j plainCalls) streamInfoServed(stream string, opts ...nats.JSOpt) (servedStream, error) {
	info, err := j.StreamInfo(stream, opts...)
	return servedStream{info: info}, err
}

func (j plainCalls) updateStreamServed(cfg *nats.StreamConfig, _ servedSettings, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return j.UpdateStream(cfg, opts...)
}

func createThisGenerationsStream(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	own := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	if _, err := ensureStreamWithConfig(answeredStart(t), slog.Default(), plainCalls{js}, heldNoConsumer, &own, capsAnUnsetStream, atStart); err != nil {
		t.Fatalf("create the stream at this generation: %v", err)
	}
}

func startOwning(t *testing.T, url string, options ...ConnectOption) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{url}, answered(t, options...)...)
	if err != nil {
		t.Fatalf("start owning the stream: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

func heldKeeper() (*clocktest.Fake, ConnectOption) {
	keeps := clocktest.New(time.Now())
	return keeps, WithKeepClock(keeps)
}

func controllerDeliveryGateOn() ConnectOption {
	return WithEnvironment(func(key string) (string, bool) {
		if key == ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	})
}

func firstKeeperPass(t *testing.T, client *Client, keeps *clocktest.Fake) {
	t.Helper()
	period := keeps.Now().Add(defaultKeepInterval)
	keeps.AwaitArmedAt(t, "the keeper's first period", period)
	keeps.Set(period)
	testwait.Until(t, "the keeper's first pass", func() (uint64, bool) {
		n := client.keepPasses.Load()
		return n, n >= 1
	})
}

func TestAnUpdateOfTheStreamKeepsAllowBatched(t *testing.T) {
	t.Parallel()
	url, conn, _ := ownServer(t)
	_, held := heldKeeper()
	startOwning(t, url, held)
	setStreamAllowsBatches(t, conn, true)

	startOwning(t, url, held, WithStreamMaxBytes(keeperByteLimit))

	served := requireAllowsBatches(t, conn, "a start that raised the byte limit", true)
	if served.MaxBytes != keeperByteLimit {
		t.Fatalf("the stream's byte limit is %d after the start, want it raised to %d", served.MaxBytes, keeperByteLimit)
	}
}

func TestTheKeeperKeepsAllowBatched(t *testing.T) {
	t.Parallel()
	url, conn, _ := ownServer(t)
	logs := captureLogs()
	keeps, held := heldKeeper()
	client := startOwning(t, url, held, WithLogger(logs.logger))
	changeServedStream(t, conn, func(config *jetstream.StreamConfig) {
		config.AllowBatchPublish = true
		config.MaxAge = streamCfg.MaxAge + time.Hour
	})

	firstKeeperPass(t, client, keeps)

	served := requireAllowsBatches(t, conn, "the keeper's pass", true)
	if served.MaxAge != streamCfg.MaxAge {
		t.Fatalf("the stream's age is %s after the keeper's pass, want it restored to %s", served.MaxAge, streamCfg.MaxAge)
	}
	restored := restoredLog(t, logs)
	if !strings.Contains(restored, "max_age") || strings.Contains(restored, "allow_batched") {
		t.Fatalf("the keeper restored %q, want the age and nothing of allow_batched", restored)
	}
}

func TestAReconnectsEnsureKeepsAllowBatched(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	_, held := heldKeeper()
	startOwning(t, url, held)
	admin := testnats.Connect(t, url)
	changeServedStream(t, admin, func(config *jetstream.StreamConfig) {
		config.AllowBatchPublish = true
		config.MaxAge = streamCfg.MaxAge + time.Hour
	})
	admin.Close()

	server.Stop(t)
	server.Start(t)

	checker := testnats.Connect(t, url)
	t.Cleanup(checker.Close)
	served := testwait.Until(t, "the reconnect's ensure to restore the stream's age", func() (jetstream.StreamConfig, bool) {
		config, err := ServedStreamConfig(testnats.Context(t), checker, Stream)
		return config, err == nil && config.MaxAge == streamCfg.MaxAge
	})
	if !served.AllowBatchPublish {
		t.Fatal("the reconnect's ensure turned allow_batched off, want it kept on")
	}
}

func TestAStreamOfTheGenerationBeforeKeepsAllowBatched(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		retention nats.RetentionPolicy
		options   []ConnectOption
	}{
		{name: "limits", retention: nats.LimitsPolicy},
		{name: "interest", retention: nats.InterestPolicy, options: []ConnectOption{WithInterestRetention(true)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url, conn, js := ownServer(t)
			before := parseConnectOptions([]ConnectOption(nil)).streamConfig()
			before.Retention = row.retention
			before.Metadata = map[string]string{
				streamGenerationKey: strconv.Itoa(streamConfigGeneration - 1),
				StreamIDMetadataKey: "made-by-the-generation-before",
			}
			if _, err := js.AddStream(&before); err != nil {
				t.Fatalf("make the stream as the generation before wrote it: %v", err)
			}
			previous := RetentionDurableName(streamConfigGeneration - 1)
			if row.retention == nats.InterestPolicy {
				durable := RetentionDurableConfig()
				durable.Durable = previous
				if _, err := js.AddConsumer(Stream, &durable); err != nil {
					t.Fatalf("make the generation before's retention durable %s: %v", previous, err)
				}
			}
			setStreamAllowsBatches(t, conn, true)
			made := deployedStream(t, js).Config
			written := func(after string) {
				t.Helper()
				if row.retention == nats.InterestPolicy {
					if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
						t.Fatalf("after %s the session listener's retention durable %s: %v", after, RetentionDurable, err)
					}
				}
				requireAllowsBatches(t, conn, after, true)
				got := deployedStream(t, js).Config
				got.Metadata = OwnMetadata(got.Metadata, 0)
				want := made
				want.Metadata = OwnMetadata(made.Metadata, 0)
				want.Metadata[streamGenerationKey] = strconv.Itoa(streamConfigGeneration)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("after %s the stream is %+v, want the stream the generation before made, stamped %d: %+v", after, got, streamConfigGeneration, want)
				}
			}
			keeps, held := heldKeeper()

			client := startOwning(t, url, append(slices.Clone(row.options), held)...)
			if row.retention == nats.InterestPolicy {
				client.HoldRetention()
			}
			written("the start")

			changeServedStream(t, conn, func(config *jetstream.StreamConfig) {
				config.Metadata[streamGenerationKey] = strconv.Itoa(streamConfigGeneration - 1)
			})
			firstKeeperPass(t, client, keeps)
			written("a keeper pass alone")
			if row.retention == nats.InterestPolicy {
				if _, err := js.ConsumerInfo(Stream, previous); !errors.Is(err, nats.ErrConsumerNotFound) {
					t.Fatalf("after the start and a keeper pass the generation before's retention durable %s reads %v, want it deleted", previous, err)
				}
			}
		})
	}
}

// TestAStreamEitherGenerationElevenBuildWroteTakesBothChanges holds a stream that a build of
// generation 11 wrote, with the private wake subject (PrivateLegionWakeSubjects) and no allow_atomic,
// or with allow_atomic and no wake subject, at limits or interest retention, to this build's stream
// after a start with the controller delivery gate on, and at interest retention the step that takes
// the retention durable on (HoldRetention): every carried subject, allow_batched and allow_atomic
// on, and a generation past 11. A build of generation 11 leaves only a stream of a higher
// generation alone (newerBuild), and its write drops the change that the other build of generation
// 11 made.
func TestAStreamEitherGenerationElevenBuildWroteTakesBothChanges(t *testing.T) {
	t.Parallel()
	const priorGeneration = 11
	wake := PrivateLegionWakeSubjects()
	for _, row := range []struct {
		name      string
		wake      bool
		atomic    bool
		retention nats.RetentionPolicy
	}{
		{name: "with the wake subject at limits retention", wake: true, retention: nats.LimitsPolicy},
		{name: "with allow_atomic at limits retention", atomic: true, retention: nats.LimitsPolicy},
		{name: "with the wake subject at interest retention", wake: true, retention: nats.InterestPolicy},
		{name: "with allow_atomic at interest retention", atomic: true, retention: nats.InterestPolicy},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url, conn, js := ownServer(t)
			before := parseConnectOptions([]ConnectOption(nil)).streamConfig()
			before.Retention = row.retention
			before.Subjects = slices.DeleteFunc(slices.Clone(before.Subjects), func(subject string) bool { return subject == wake && !row.wake })
			before.Metadata = map[string]string{
				streamGenerationKey: strconv.Itoa(priorGeneration),
				StreamIDMetadataKey: "made-at-generation-11",
			}
			if row.atomic {
				before.Metadata[controllerDeliveryAtomicMetadata] = "1"
			}
			if _, err := js.AddStream(&before); err != nil {
				t.Fatalf("make the stream as a build of generation %d wrote it: %v", priorGeneration, err)
			}
			changeServedStream(t, conn, func(config *jetstream.StreamConfig) {
				config.AllowBatchPublish = true
				config.AllowAtomicPublish = row.atomic
			})
			_, held := heldKeeper()
			interest := row.retention == nats.InterestPolicy
			client := startOwning(t, url, held, controllerDeliveryGateOn(), WithInterestRetention(interest))
			if interest {
				client.HoldRetention()
			}
			got := servedConfig(t, conn)
			if generation := MetadataGeneration(got.Metadata, streamGenerationKey); generation <= priorGeneration {
				t.Fatalf("after the upgrade the stream is generation %d, want past %d: a build of generation %d takes it as its own, and its write drops the other build's change",
					generation, priorGeneration, priorGeneration)
			}
			if want := slices.Sorted(slices.Values(streamCarriedSubjects)); !slices.Equal(slices.Sorted(slices.Values(got.Subjects)), want) {
				t.Fatalf("after the upgrade the stream carries %v, want %v", got.Subjects, want)
			}
			if !got.AllowBatchPublish || !got.AllowAtomicPublish || got.Metadata[controllerDeliveryAtomicMetadata] != "1" {
				t.Fatalf("after the upgrade the stream serves allow_batched %t and allow_atomic %t with the atomic mark %q, want both on and the mark 1",
					got.AllowBatchPublish, got.AllowAtomicPublish, got.Metadata[controllerDeliveryAtomicMetadata])
			}
			if interest {
				if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
					t.Fatalf("after the upgrade the retention durable %s: %v", RetentionDurable, err)
				}
			}
		})
	}
}

func TestTheSwitchOfRetentionKeepsAllowBatched(t *testing.T) {
	t.Parallel()
	url, conn, js := ownServer(t)
	createThisGenerationsStream(t, js)
	setStreamAllowsBatches(t, conn, true)
	_, held := heldKeeper()

	startOwning(t, url, WithInterestRetention(true), held).HoldRetention()

	if retention := deployedStream(t, js).Config.Retention; retention != nats.InterestPolicy {
		t.Fatalf("the start left the stream on %s retention, want it switched to %s", retention, nats.InterestPolicy)
	}
	requireAllowsBatches(t, conn, "the switch of retention", true)
}

type heldAfterFirstRead struct {
	servedJetStream
	first   sync.Once
	reach   func()
	reached <-chan struct{}
	resume  chan struct{}
}

func holdAfterFirstRead(t *testing.T, js servedJetStream) (*heldAfterFirstRead, func()) {
	t.Helper()
	reached, resume := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	return &heldAfterFirstRead{
		servedJetStream: js,
		reach:           sync.OnceFunc(func() { reached <- struct{}{} }),
		reached:         reached,
		resume:          resume,
	}, release
}

func (j *heldAfterFirstRead) hold() {
	j.reach()
	<-j.resume
}

func (j *heldAfterFirstRead) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	first := false
	j.first.Do(func() { first = true })
	if !first {
		j.hold()
	}
	info, err := j.servedJetStream.StreamInfo(stream, opts...)
	if !first || err != nil {
		return info, err
	}
	leaderless := *info
	leaderless.Cluster = nil
	return &leaderless, nil
}

func (j *heldAfterFirstRead) ConsumerInfo(stream, consumer string, opts ...nats.JSOpt) (*nats.ConsumerInfo, error) {
	j.hold()
	return j.servedJetStream.ConsumerInfo(stream, consumer, opts...)
}

func (j *heldAfterFirstRead) await(t *testing.T, call string, ended <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the wait that follows its first read of the stream", call, ended, func() (int, bool) {
		reached := len(j.reached)
		return reached, reached > 0
	})
}

func startBeforeItsSwitch(t *testing.T, options ...ConnectOption) (*Client, *nats.Conn) {
	t.Helper()
	url, conn, _ := ownServer(t)
	client := startOwning(t, url, append(options, WithInterestRetention(true))...)
	client.retention.enabled.Store(true)
	if err := client.createRetentionDurableFirst(answeredStart(t), client.servedJS()); err != nil {
		t.Fatalf("create the retention durable: %v", err)
	}
	return client, conn
}

func TestAnUpdateKeepsAllowBatchedSetAfterTheCallersRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		start func(t *testing.T, held ConnectOption) (*Client, *nats.Conn)
		run   func(ctx context.Context, client *Client, js servedJetStream) error
		wrote func(jetstream.StreamConfig) bool
	}{
		{
			name: "a start that waits for the leader",
			start: func(t *testing.T, held ConnectOption) (*Client, *nats.Conn) {
				cluster, js := startClusterJetStream(t)
				client := startOnCluster(t, cluster, answered(t, held, WithReplicas(3))...)
				testnats.AwaitSettledStream(t, js, Stream)
				return client, clusterConn(t, cluster)
			},
			run: func(ctx context.Context, client *Client, js servedJetStream) error {
				limited := *client.streamConfig
				limited.MaxBytes = keeperByteLimit
				_, err := ensureStreamWithConfig(ctx, slog.Default(), js, consumerNamesOn(client, client.Connection()), &limited, capsAnUnsetStream, atStart)
				return err
			},
			wrote: func(config jetstream.StreamConfig) bool { return config.MaxBytes == keeperByteLimit },
		},
		{
			name: "a switch of retention that reads its durable",
			start: func(t *testing.T, held ConnectOption) (*Client, *nats.Conn) {
				return startBeforeItsSwitch(t, held)
			},
			run: func(ctx context.Context, client *Client, js servedJetStream) error {
				return client.switchRetention(ctx, js, false)
			},
			wrote: func(config jetstream.StreamConfig) bool { return config.Retention == jetstream.InterestPolicy },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, held := heldKeeper()
			client, conn := row.start(t, held)
			requireAllowsBatches(t, conn, "the start that created the stream", false)
			js, release := holdAfterFirstRead(t, client.servedJS())
			ended := make(chan error, 1)
			go func() { ended <- row.run(countedReads(answeredStart(t)), client, js) }()
			js.await(t, row.name, ended)

			setStreamAllowsBatches(t, conn, true)
			release()

			if err := testwait.Receive(t, row.name+" to end", ended); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			if served := requireAllowsBatches(t, conn, row.name, true); !row.wrote(served) {
				t.Fatalf("after %s the stream is %+v, want its update on it", row.name, served)
			}
		})
	}
}

func TestASwitchOfRetentionMadeSinceItsReadIsNotLoggedAsItsOwn(t *testing.T) {
	t.Parallel()
	_, held := heldKeeper()
	logs := captureLogs()
	client, conn := startBeforeItsSwitch(t, held, WithLogger(logs.logger))
	js, release := holdAfterFirstRead(t, client.servedJS())
	ended := make(chan error, 1)
	go func() { ended <- client.switchRetention(countedReads(answeredStart(t)), js, false) }()
	js.await(t, "the switch", ended)

	changeServedStream(t, conn, func(config *jetstream.StreamConfig) { config.Retention = jetstream.InterestPolicy })
	release()

	if err := testwait.Receive(t, "the switch to end", ended); err != nil {
		t.Fatalf("a switch that finds the stream on interest retention: %v", err)
	}
	if switched := logs.recordsWithMsg(t, "envoy nats stream retention switched; the retention durable keeps the notifications to the stream's age"); len(switched) != 0 {
		t.Fatalf("a switch that another client made since its read is logged as its own: %v", switched)
	}
}

func TestAKeeperOfALowerGenerationLeavesTheStreamAlone(t *testing.T) {
	t.Parallel()
	url, conn, js := ownServer(t)
	createThisGenerationsStream(t, js)
	changeServedStream(t, conn, func(config *jetstream.StreamConfig) {
		config.AllowBatchPublish = true
		config.MaxAge = newerBuildMaxAge
		config.Metadata[streamGenerationKey] = strconv.Itoa(streamConfigGeneration + 1)
	})
	before := servedConfig(t, conn)
	keeps, held := heldKeeper()

	client := startOwning(t, url, held)
	firstKeeperPass(t, client, keeps)

	if after := servedConfig(t, conn); !reflect.DeepEqual(after, before) {
		t.Fatalf("this build's start and keeper pass changed a stream of a newer generation to %+v, want it left as %+v", after, before)
	}
}

func TestTheListenerSetsNoAllowBatchedOfItsOwn(t *testing.T) {
	t.Parallel()
	url, conn, _ := ownServer(t)
	_, held := heldKeeper()
	startOwning(t, url, held)
	requireAllowsBatches(t, conn, "the start that created the stream", false)
	aged := func(config *jetstream.StreamConfig) { config.MaxAge = streamCfg.MaxAge + time.Hour }

	changeServedStream(t, conn, aged)
	keeps, held := heldKeeper()
	client := startOwning(t, url, held, WithStreamMaxBytes(keeperByteLimit))
	if served := requireAllowsBatches(t, conn, "a start that updated the stream", false); served.MaxAge != streamCfg.MaxAge || served.MaxBytes != keeperByteLimit {
		t.Fatalf("the start left the age %s and the byte limit %d, want %s and %d", served.MaxAge, served.MaxBytes, streamCfg.MaxAge, keeperByteLimit)
	}

	changeServedStream(t, conn, aged)
	firstKeeperPass(t, client, keeps)
	if served := requireAllowsBatches(t, conn, "a keeper pass that updated the stream", false); served.MaxAge != streamCfg.MaxAge {
		t.Fatalf("the keeper left the age %s, want %s", served.MaxAge, streamCfg.MaxAge)
	}
}

func TestAServerVersionBelow214LeavesTheStreamAsTheListenerFindsIt(t *testing.T) {
	t.Parallel()
	url, conn, js := ownServer(t)
	createThisGenerationsStream(t, js)
	older := WithConnectedVersion(func(context.Context, *nats.Conn) (string, error) { return "2.10.29", nil })
	for _, row := range []struct {
		allowed  bool
		maxBytes int64
	}{
		{allowed: true, maxBytes: keeperByteLimit},
		{allowed: false, maxBytes: 2 * keeperByteLimit},
	} {
		setStreamAllowsBatches(t, conn, row.allowed)
		_, held := heldKeeper()

		client := startOwning(t, url, older, held, WithStreamMaxBytes(row.maxBytes))

		served := requireAllowsBatches(t, conn, "a start that read the server as 2.10.29", row.allowed)
		if served.MaxBytes != row.maxBytes {
			t.Fatalf("the stream's byte limit is %d after the start, want it raised to %d", served.MaxBytes, row.maxBytes)
		}
		topic := "notifications.legion.omp.version-" + strconv.FormatBool(row.allowed)
		notice := contracts.Envelope{
			EventID:        topic,
			Source:         "agent",
			SourceEventID:  topic,
			Topic:          topic,
			DedupeKey:      "version-row:" + topic,
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "published by a client that read the server as 2.10.29",
			TraceID:        topic,
		}
		if err := client.Publish(notice); err != nil {
			t.Fatalf("publish through the client that read the server as 2.10.29: %v", err)
		}
		stored, err := js.GetLastMsg(Stream, topic)
		if err != nil || !bytes.Contains(stored.Data, []byte(notice.PayloadSummary)) {
			t.Fatalf("the stream's last message on %s = %v, %v; want the client's publish", topic, stored, err)
		}
	}
}

func TestAnUpdateCarryingAllowBatchedTheServerLeavesUnansweredIsSentAgainUntilTheWaitEnds(t *testing.T) {
	t.Parallel()
	url, conn, js := ownServer(t)
	own := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	previous := own
	previous.Metadata = map[string]string{
		streamGenerationKey: strconv.Itoa(streamConfigGeneration - 1),
		StreamIDMetadataKey: "made-by-the-generation-before",
	}
	if _, err := js.AddStream(&previous); err != nil {
		t.Fatalf("make the stream as the generation before wrote it: %v", err)
	}
	setStreamAllowsBatches(t, conn, true)
	proxy := testnats.StartProxy(t, url)
	const wait = 200 * time.Millisecond
	client, err := Connect([]string{proxy.URL()}, WithName(t.Name()), WithRequestWait(wait))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	update := jsAPI("STREAM.UPDATE", Stream)
	held := proxy.Withhold(update, `"allow_batched":true`)
	t.Cleanup(held.Release)
	ended := errors.New("the row's wait for the start ended")
	ctx, end := context.WithCancelCause(t.Context())
	defer end(nil)
	started := make(chan error, 1)
	go func() {
		_, err := ensureStreamWithConfig(ctx, slog.Default(), client.servedJS(), consumerNamesOn(client, client.Connection()), &own, capsAnUnsetStream, atStart)
		started <- err
	}()
	testwait.UntilBeforeAnswer(t, "the update carrying allow_batched sent again after its first went unanswered", "the start", started, func() (int, bool) {
		sent := held.Count()
		return sent, sent >= 2
	})
	end(ended)
	if err := testwait.Receive(t, "the start to end with its wait", started); err == nil || !strings.Contains(err.Error(), "update "+Stream) || !errors.Is(err, ended) {
		t.Fatalf("a start whose update the server never answers = %v, want an error naming the update of %s and the wait's end", err, Stream)
	}
}

func TestAnOwningStartsUpdateCarryingAllowBatchedUsesItsRequestWait(t *testing.T) {
	t.Parallel()
	url, conn, js := ownServer(t)
	previous := parseConnectOptions([]ConnectOption(nil)).streamConfig()
	previous.Metadata = map[string]string{
		streamGenerationKey: strconv.Itoa(streamConfigGeneration - 1),
		StreamIDMetadataKey: "made-by-the-generation-before",
	}
	if _, err := js.AddStream(&previous); err != nil {
		t.Fatal(err)
	}
	setStreamAllowsBatches(t, conn, true)
	reads := make(chan *nats.Msg, 16)
	if _, err := conn.ChanSubscribe(jsAPI("STREAM.INFO", Stream), reads); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	proxy := testnats.StartProxy(t, url)
	held := proxy.Withhold(jsAPI("STREAM.UPDATE", Stream), `"allow_batched":true`)
	t.Cleanup(held.Release)
	const wait = 200 * time.Millisecond
	type result struct {
		client *Client
		err    error
	}
	started := make(chan result, 1)
	go func() {
		client, err := ConnectOwningStream([]string{proxy.URL()}, WithName(t.Name()),
			WithRequestWait(wait), WithStartHangGuard(20*wait))
		started <- result{client: client, err: err}
	}()
	testwait.Receive(t, "the owning start's first stream read", reads)
	testwait.Receive(t, "the read that the owning start's update makes before it is sent", reads)
	testwait.Receive(t, "the owning start's update carrying allow_batched", held.Held())
	select {
	case <-reads:
	case got := <-started:
		if got.client != nil {
			closeClient(t, got.client)
		}
		t.Fatalf("the owning start ended with %v before reading back its unanswered update: want a request timeout before the start's hang guard", got.err)
	}
	held.Release()
	got := testwait.Receive(t, "the owning start after its held update is released", started)
	if got.client != nil {
		t.Cleanup(func() { closeClient(t, got.client) })
	}
	if got.err != nil {
		t.Fatalf("the owning start after releasing its update: %v", got.err)
	}
	requireAllowsBatches(t, conn, "the owning start's retried update", true)
}

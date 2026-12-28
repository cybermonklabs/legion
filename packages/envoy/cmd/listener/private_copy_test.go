package main

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestAMissingOrRefusedBucketAfterAListingIsAFailedRead(t *testing.T) {
	t.Parallel()
	writerSeed, writerPublic := testnats.User(t)
	deniedSeed, deniedPublic := testnats.User(t)
	denied := natsgrant.Listener("private-reader")
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: writerPublic, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: deniedPublic, Publish: denied.Publish, Subscribe: denied.Subscribe},
	), []string{"-js"}, false)
	connect := func(seed string) *natsgo.Conn {
		client, err := bus.Connect([]string{uri}, bus.WithEnvironment(func(key string) (string, bool) {
			if key == bus.NkeySeedEnvVar {
				return seed, true
			}
			return "", false
		}))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client.Connection()
	}
	writer, refused := connect(writerSeed), connect(deniedSeed)
	js, err := writer.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	create := func() {
		t.Helper()
		bucket := createSyncedBucket(t, js)
		if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
			t.Fatal(err)
		}
	}
	newCopy := func(on **natsgo.Conn, clock *time.Time) *privateProjects {
		copied := newPrivateProjects(func() *natsgo.Conn { return *on }, logging.New("test"))
		copied.now = func() time.Time { return *clock }
		return copied
	}
	requireList := func(what string, copied *privateProjects, want []string) {
		t.Helper()
		projects, ok := copied.current()
		if !ok || !slices.Equal(projects, want) {
			t.Errorf("%s: the copy holds %v (a list it may act on: %t), want %v", what, projects, ok, want)
		}
	}
	requireNoList := func(what string, copied *privateProjects) {
		t.Helper()
		if projects, ok := copied.current(); ok {
			t.Errorf("%s: the copy acts on %v, want no list", what, projects)
		}
	}
	requireUnknownGauge := func(what string, copied *privateProjects) {
		t.Helper()
		if got := copied.unknown(); got != 1 {
			t.Errorf("%s: envoy_private_projects_unknown reads %d, want 1", what, got)
		}
	}

	t.Run("a copy that never listed the bucket", func(t *testing.T) {
		clock := time.Now()
		on := writer
		logs := &logtest.Buffer{}
		copied := newCopy(&on, &clock)
		copied.logger = logging.NewWithWriter("test", logs)
		copied.refresh(t.Context())
		copied.refresh(t.Context())
		requireNoList("a missing bucket", copied)
		requireUnknownGauge("a missing bucket", copied)
		if got := unknownLines(t, logs.String()); got != 1 {
			t.Errorf("two reads of a missing bucket logged the unknown state %d times, want once", got)
		}
		on = refused
		copied.refresh(t.Context())
		requireNoList("a refused read after a missing bucket", copied)
		requireUnknownGauge("a refused read after a missing bucket", copied)
		var none *natsgo.Conn
		unconnected := newCopy(&none, &clock)
		unconnected.refresh(t.Context())
		requireNoList("a read with no connection", unconnected)
		requireUnknownGauge("a read with no connection", unconnected)
		on = writer
		copied.refresh(t.Context())
		requireNoList("a bucket still missing after a refused read", copied)
		if got := unknownLines(t, logs.String()); got != 1 {
			t.Errorf("read failures in one log interval logged the unknown state %d times, want once", got)
		}
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage}); err != nil {
			t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
		}
		copied.refresh(t.Context())
		requireNoList("a bucket with no completion marker", copied)
		requireUnknownGauge("a bucket with no completion marker", copied)
		if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
			t.Fatal(err)
		}
		copied.refresh(t.Context())
		requireNoList("a bucket deleted before a synced listing", copied)
		requireUnknownGauge("a bucket deleted before a synced listing", copied)
		create()
		on = refused
		unlisted := newCopy(&on, &clock)
		unlisted.refresh(t.Context())
		requireNoList("a refused read", unlisted)
		clock = clock.Add(documentedStaleBound + time.Second)
		unlisted.refresh(t.Context())
		requireNoList("the refusal's backoff past the stale bound", unlisted)
	})
	t.Run("a refused read after a listing", func(t *testing.T) {
		clock := time.Now()
		on := writer
		copied := newCopy(&on, &clock)
		copied.refresh(t.Context())
		requireList("the listing", copied, []string{"PRIV"})
		on = refused
		copied.refresh(t.Context())
		requireNoList("a refused read after a synced listing", copied)
		requireUnknownGauge("a refused read after a synced listing", copied)
		clock = clock.Add(documentedStaleBound + time.Second)
		copied.refresh(t.Context())
		requireNoList("the refusal's backoff past the stale bound", copied)
	})
	t.Run("a missing bucket after a listing", func(t *testing.T) {
		clock := time.Now()
		on := writer
		copied := newCopy(&on, &clock)
		copied.refresh(t.Context())
		requireList("the listing", copied, []string{"PRIV"})
		if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
			t.Fatal(err)
		}
		copied.refresh(t.Context())
		requireNoList("a missing bucket after a synced listing", copied)
		requireUnknownGauge("a missing bucket after a synced listing", copied)
		clock = clock.Add(documentedStaleBound + time.Second)
		copied.refresh(t.Context())
		requireNoList("a missing bucket past the stale bound", copied)
		create()
		copied.refresh(t.Context())
		requireList("the bucket created again", copied, []string{"PRIV"})
	})
}

type blockedPrivateLog struct {
	entered chan struct{}
	release chan struct{}
}

func (w *blockedPrivateLog) Write(p []byte) (int, error) {
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.release
	return len(p), nil
}

func TestAFailedSyncedReadInvalidatesBeforeLogging(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	if err := rig.harness.client.JS().DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
		t.Fatal(err)
	}
	log := &blockedPrivateLog{entered: make(chan struct{}, 1), release: make(chan struct{})}
	rig.private.logger = logging.NewWithWriter("test", log)
	released := false
	defer func() {
		if !released {
			close(log.release)
		}
	}()
	done := make(chan struct{})
	go func() {
		rig.private.refresh(t.Context())
		close(done)
	}()
	testwait.Receive(t, "the failed-read warning to start", log.entered)
	if got := rig.private.unknown(); got != 1 {
		t.Errorf("unknown while the failed-read warning is blocked = %d, want 1", got)
	}
	close(log.release)
	released = true
	testwait.Receive(t, "the failed read to finish", done)
}

// unknownLines counts the log's WARN lines whose whole message is documentedUnknownLine, so a
// message that only contains it, or one at another level, is not counted.
func unknownLines(t *testing.T, logged string) int {
	t.Helper()
	n := 0
	for _, line := range logtest.JSONLines(t, logged) {
		if line["level"] == "WARN" && line["msg"] == documentedUnknownLine {
			n++
		}
	}
	return n
}

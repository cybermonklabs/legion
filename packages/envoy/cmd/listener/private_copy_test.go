package main

// private_copy_test.go holds what the listener's copy of the private projects (privateProjects)
// makes of an absent bucket, a missing bucket and a refused read, before and after it has listed
// the bucket.

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/logtest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
)

// Missing and unsynced buckets are absent until a synced listing has been seen.
// A refused read is unknown even before that listing, and a missing or refused read after it is
// unknown without waiting for the stale bound.
func TestAMissingOrRefusedBucketAfterAListingIsAFailedRead(t *testing.T) {
	t.Parallel()
	writerSeed, writerPublic := testnkeys.User(t)
	deniedSeed, deniedPublic := testnkeys.User(t)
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
	// newCopy is a copy reading on whichever connection *on names, on a clock the row moves.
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
	requireGauges := func(what string, copied *privateProjects, absent, unknown int64) {
		t.Helper()
		if got := copied.absent(); got != absent {
			t.Errorf("%s: envoy_private_projects_absent reads %d, want %d", what, got, absent)
		}
		if got := copied.unknown(); got != unknown {
			t.Errorf("%s: envoy_private_projects_unknown reads %d, want %d", what, got, unknown)
		}
	}

	t.Run("a copy that never listed the bucket", func(t *testing.T) {
		// The hub holds no bucket yet: no program has created it.
		clock := time.Now()
		on := writer
		logs := &logtest.Buffer{}
		copied := newCopy(&on, &clock)
		copied.logger = logging.NewWithWriter("test", logs)
		copied.refresh(t.Context())
		copied.refresh(t.Context())
		requireList("an absent bucket", copied, nil)
		requireGauges("an absent bucket", copied, 1, 0)
		if got := strings.Count(logs.String(), privateProjectsAbsentLine); got != 1 {
			t.Errorf("two reads of an absent bucket logged the absent line %d times, want once", got)
		}
		on = refused
		copied.refresh(t.Context())
		requireNoList("a refused read after an absent reading", copied)
		requireGauges("a refused read after an absent reading", copied, 0, 1)
		var none *natsgo.Conn
		unconnected := newCopy(&none, &clock)
		unconnected.refresh(t.Context())
		requireNoList("a read with no connection", unconnected)
		requireGauges("a read with no connection", unconnected, 0, 1)
		on = writer
		copied.refresh(t.Context())
		requireList("an absent bucket again", copied, nil)
		if got := strings.Count(logs.String(), privateProjectsAbsentLine); got != 2 {
			t.Errorf("the change back into the absent state logged the absent line %d times in all, want twice", got)
		}
		// The provisioned bucket has no completion marker.
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage}); err != nil {
			t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
		}
		copied.refresh(t.Context())
		requireList("a bucket with no completion marker", copied, nil)
		requireGauges("a bucket with no completion marker", copied, 1, 0)
		if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
			t.Fatal(err)
		}
		copied.refresh(t.Context())
		requireList("a bucket deleted before a synced listing", copied, nil)
		requireGauges("a bucket deleted before a synced listing", copied, 1, 0)
		create()
		on = refused
		unlisted := newCopy(&on, &clock)
		unlisted.refresh(t.Context())
		requireNoList("a refused read", unlisted)
		clock = clock.Add(privateProjectsStale + time.Second)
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
		requireGauges("a refused read after a synced listing", copied, 0, 1)
		clock = clock.Add(privateProjectsStale + time.Second)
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
		requireGauges("a missing bucket after a synced listing", copied, 0, 1)
		clock = clock.Add(privateProjectsStale + time.Second)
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

// A failed read must make the synced list unusable before its warning can block on logging.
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

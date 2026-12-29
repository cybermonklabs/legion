package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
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

func TestAPrivateProjectTheLeaderDoesNotReadIsNoPublicOne(t *testing.T) {
	t.Parallel()
	for _, unreadKey := range []string{"PRIV", bus.PrivateProjectsSyncedKey} {
		t.Run(unreadKey, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			bucket := createSyncedBucket(t, js)
			for _, key := range []string{"OTHER", "PRIV"} {
				if _, err := bucket.Put(key, []byte("private")); err != nil {
					t.Fatal(err)
				}
			}
			unread := bustest.StartUnreadableKeys(t, url, bus.PrivateProjectsBucket)
			conn := testnats.Connect(t, unread.URL())
			now := time.Now()
			newCopy := func() *privateProjects {
				copied := newPrivateProjects(func() *natsgo.Conn { return conn }, logging.New("test"))
				copied.now = func() time.Time { return now }
				copied.refresh(t.Context())
				return copied
			}
			requireList := func(what string, copied *privateProjects, want ...string) {
				t.Helper()
				if projects, ok := copied.current(); ok != (want != nil) || !slices.Equal(projects, want) {
					t.Errorf("%s: the copy holds %v (usable %t), want %v", what, projects, ok, want)
				}
			}
			listed := newCopy()
			requireList("the complete list", listed, "OTHER", "PRIV")
			fullAt := listed.view.Load().readAt
			reads := len(unread.Reads())
			unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, unreadKey), -1)
			now = now.Add(privateProjectsRefresh)
			listed.refresh(t.Context())
			if got := len(unread.Reads()); got != reads {
				t.Errorf("the 2-second shortcut read %d keys, want none", got-reads)
			}
			if got := listed.view.Load().readAt; !got.Equal(fullAt) {
				t.Errorf("the unchanged-stream shortcut moved the full-list timestamp from %s to %s", fullAt, got)
			}
			now = now.Add(privateProjectsRefresh)
			if projects, _, err := listed.read(testwait.Context(t), conn); !errors.Is(err, bus.ErrUnreadableSubject) || projects != nil {
				t.Errorf("the unchanged stream's due full list = %v (%v), want ErrUnreadableSubject and no usable list", projects, err)
			}
			if got := len(unread.Reads()); got <= reads {
				t.Error("the due full listing read no key")
			}
			for now.Sub(fullAt) <= privateProjectsStale {
				listed.refresh(t.Context())
				requireList("the last complete list before its stale bound", listed, "OTHER", "PRIV")
				if got := listed.view.Load().readAt; !got.Equal(fullAt) {
					t.Errorf("a failed refresh moved the full-list timestamp to %s", got)
				}
				now = now.Add(privateProjectsRefresh)
			}
			listed.refresh(t.Context())
			requireList("the unchanged stream past its last full list's stale bound", listed)
			hold := &privateHold{named: []string{"OWN"}, source: listed}
			if _, err := hold.refuses("OTHER"); !errors.Is(err, errPrivateProjectsUnknown) {
				t.Errorf("the stale list allowed another project: %v", err)
			}
			if hidden, err := hold.refuses("OWN"); err != nil || hidden {
				t.Errorf("the named project lost its exemption: hidden=%t error=%v", hidden, err)
			}
			requireList("a copy that never completed a list", newCopy())
			unread.Heal()
			listed.refresh(t.Context())
			requireList("the healed unchanged stream", listed, "OTHER", "PRIV")
			if got := listed.view.Load().readAt; !got.Equal(now) {
				t.Errorf("the healed full list has timestamp %s, want %s", got, now)
			}
		})
	}
}

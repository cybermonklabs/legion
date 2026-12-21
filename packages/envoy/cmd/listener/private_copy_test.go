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
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// A copy that has never seen the bucket exist reads a bucket no program created as absent: no
// project private, envoy_private_projects_absent 1 and envoy_private_projects_unknown 0, with one
// WARN for each change into that state however many reads find it. An absent reading is no list a
// failed read keeps: a refused read, a read with no connection, a bucket Dispatch's writer has not
// finished and a bucket deleted after the copy saw it each leave no list, the absent gauge 0 and the
// unknown one 1. A copy that has listed the bucket holding PRIV reads a bucket deleted since, and a
// read its grant refuses since, as failed reads: it keeps [PRIV] while that list is within the stale
// bound, and holds no list once it is older, the refusal's backoff refreshing nothing. A copy that
// never listed the bucket holds no list over a refused read, through the refusal's backoff too.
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
		// Dispatch's writer creates the bucket and has not finished its pass: no completion marker.
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: natsgo.MemoryStorage}); err != nil {
			t.Fatalf("create %s as Dispatch's writer does: %v", bus.PrivateProjectsBucket, err)
		}
		copied.refresh(t.Context())
		requireNoList("a bucket with no completion marker", copied)
		requireGauges("a bucket with no completion marker", copied, 0, 1)
		if err := js.DeleteKeyValue(bus.PrivateProjectsBucket); err != nil {
			t.Fatal(err)
		}
		copied.refresh(t.Context())
		requireNoList("a bucket deleted after the copy saw it", copied)
		requireGauges("a bucket deleted after the copy saw it", copied, 0, 1)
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
		requireList("a refused read within the stale bound", copied, []string{"PRIV"})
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
		requireList("a missing bucket within the stale bound", copied, []string{"PRIV"})
		clock = clock.Add(privateProjectsStale + time.Second)
		copied.refresh(t.Context())
		requireNoList("a missing bucket past the stale bound", copied)
		create()
		copied.refresh(t.Context())
		requireList("the bucket created again", copied, []string{"PRIV"})
	})
}

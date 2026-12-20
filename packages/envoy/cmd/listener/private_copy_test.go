package main

// private_copy_test.go holds what the listener's copy of the private projects (privateProjects)
// makes of a missing bucket and a refused read once it has listed the bucket.

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// A copy that has listed the bucket holding PRIV reads a bucket deleted since, and a read its grant
// refuses since, as failed reads: it keeps [PRIV] while that list is within the stale bound, and
// holds no list once it is older, the refusal's backoff refreshing nothing. A copy that never
// listed the bucket holds no list over either, through the refusal's backoff too.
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

	t.Run("a copy that never listed the bucket", func(t *testing.T) {
		// The hub holds no bucket yet: no program has created it.
		clock := time.Now()
		on := writer
		copied := newCopy(&on, &clock)
		copied.refresh(t.Context())
		requireNoList("a missing bucket", copied)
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

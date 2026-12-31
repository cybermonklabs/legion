//go:build natslive

package topics

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/privatelist"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
)

const (
	privateStream   = "KV_" + bus.PrivateProjectsBucket
	privateSubjects = "$KV." + bus.PrivateProjectsBucket + "."
	syncedSubject   = privateSubjects + bus.PrivateProjectsSyncedKey
)

type hub struct {
	t       *testing.T
	cluster *testnats.Cluster
	admin   *nats.Conn
}

func startHub(t *testing.T) hub {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	h := hub{t: t, cluster: cluster, admin: testnats.Connect(t, cluster.URL())}
	t.Cleanup(h.admin.Close)
	cluster.CreateStream(t, nats.StreamConfig{
		Name: privateStream, Subjects: []string{privateSubjects + ">"}, Storage: nats.FileStorage,
		Replicas: 3, MaxMsgsPerSubject: 1,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "private-a"},
	})
	cluster.AwaitBucket(t, bus.PrivateProjectsBucket)
	return h
}

func (h hub) hide(project string) {
	h.t.Helper()
	_, err := kvpublish.Put(testnats.Context(h.t), h.admin, privateSubjects+project, []byte("123 committed"))
	require.NoError(h.t, err)
}

func (h hub) finishList() {
	h.t.Helper()
	_, err := kvpublish.Update(testnats.Context(h.t), h.admin, syncedSubject, []byte("2026-12-30T00:00:00Z"),
		testnats.LastSequence(h.t, h.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey))
	require.NoError(h.t, err)
}

func (h hub) connect() *nats.Conn {
	h.t.Helper()
	conn := testnats.Connect(h.t, h.cluster.URL())
	h.t.Cleanup(conn.Close)
	return conn
}

func (h hub) awaits(private *Private, conn *nats.Conn, clock *clocktest.Fake, want visible.PrivateList, what string) {
	h.t.Helper()
	ctx := testnats.Context(h.t)
	for range 3 {
		clock.AwaitArmedAt(h.t, "the next question", clock.Now().Add(time.Second))
		clock.Advance(time.Second)
	}
	testwait.Until(h.t, what, func() (visible.PrivateList, bool) {
		got := private.List(ctx, conn).PrivateList
		return got, got.State == want.State && slices.Equal(got.Projects, want.Projects)
	})
}

func newClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC))
}

func TestEachConnectionGoesByItsOwnReading(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.hide("AA")
	h.finishList()
	private := NewPrivate(newClock(), slog.New(slog.DiscardHandler))
	first, second := h.connect(), h.connect()
	list := func(conn *nats.Conn) privatelist.List { return private.List(testnats.Context(t), conn) }
	t.Cleanup(private.Follow(first))
	require.Equal(t, whole("AA"), list(first).PrivateList)
	require.Equal(t, map[string][]string{"AA": nil}, list(first).Channels)
	require.Equal(t, privatelist.List{}, list(second), "nobody follows it")

	h.hide("BB")
	stop := private.Follow(second)
	require.Equal(t, whole("AA", "BB"), list(second).PrivateList)
	require.Equal(t, whole("AA"), list(first).PrivateList, "no second has passed here")
	stop()
	require.Equal(t, privatelist.List{}, list(second), "nobody follows it any more")
	require.Equal(t, whole("AA"), list(first).PrivateList)
}

func TestAMessageWrittenThreeSecondsAfterTheKeyIsJudgedByIt(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.finishList()
	conn, clock := h.connect(), newClock()
	private := NewPrivate(clock, slog.New(slog.DiscardHandler))
	t.Cleanup(private.Follow(conn))
	verdict := func() string {
		return outcome(judged(t, every, private.List(testnats.Context(t), conn).PrivateList, "notifications.dispatch.issue.SECRET.>"))
	}
	require.Equal(t, "followed", verdict(), "a message from before the key")
	h.hide("SECRET")
	h.awaits(private, conn, clock, whole("SECRET"), "the key to show three seconds later")
	require.Equal(t, "private_project", verdict(), "the next message of the same read")
}

func TestAKeyWrittenByHandIsLogged(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.hide("AA")
	conn, clock, logs := h.connect(), newClock(), &logtest.Buffer{}
	private := NewPrivate(clock, slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(private.Follow(conn))
	h.awaits(private, conn, clock, partial, "Dispatch has not written the list yet")
	require.Empty(t, logs.String())
	byHand := func(subject, value string, names ...string) {
		t.Helper()
		_, err := kvpublish.Put(testnats.Context(t), h.admin, subject, []byte(value))
		require.NoError(t, err)
		clock.AwaitArmedAt(t, "the next question", clock.Now().Add(time.Second))
		clock.Advance(time.Second)
		testwait.Until(t, "the line", func() (string, bool) {
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			newest := lines[len(lines)-1]
			return logs.String(), !slices.ContainsFunc(names, func(name string) bool { return !strings.Contains(newest, "the key "+name+": ") })
		})
	}
	byHand(syncedSubject, "2026-12-30T00:00:00Z", "synced")
	byHand(privateSubjects+"BB", "no entry", "synced", "BB")
	require.NotContains(t, logs.String(), "no entry")
	h.hide("BB")
	h.finishList()
	h.awaits(private, conn, clock, whole("AA", "BB"), "Dispatch has written the list")
}

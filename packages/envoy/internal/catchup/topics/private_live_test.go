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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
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

func (h hub) connect() stores.Conns {
	h.t.Helper()
	dial := func() *nats.Conn {
		conn := testnats.Connect(h.t, h.cluster.URL(), nats.ReconnectWait(10*time.Millisecond),
			func(options *nats.Options) error { options.AllowReconnect = true; return nil })
		h.t.Cleanup(conn.Close)
		return conn
	}
	return stores.Conns{Log: dial(), Native: dial()}
}

func (h hub) awaits(private *Private, conns stores.Conns, clock *clocktest.Fake, want visible.PrivateList, what string) {
	h.t.Helper()
	ctx := testnats.Context(h.t)
	for range 3 {
		clock.AwaitArmedAt(h.t, "the next question", clock.Now().Add(time.Second))
		clock.Advance(time.Second)
	}
	testwait.Until(h.t, what, func() (visible.PrivateList, bool) {
		got := private.List(ctx, conns)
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
	private, clock := NewPrivate(slog.New(slog.DiscardHandler)), newClock()
	first, second := h.connect(), h.connect()
	list := func(conns stores.Conns) visible.PrivateList { return private.List(testnats.Context(t), conns) }
	t.Cleanup(private.Follow(first, clock))
	require.Equal(t, whole("AA"), list(first))
	require.Equal(t, visible.PrivateList{}, list(second), "nobody follows it")

	h.hide("BB")
	stop := private.Follow(second, clock)
	require.Equal(t, whole("AA", "BB"), list(second))
	require.Equal(t, whole("AA"), list(first), "no second has passed here")
	require.NoError(t, first.Native.ForceReconnect())
	testwait.Until(t, "the connection to the mail to stand again", func() (uint64, bool) {
		reconnects := first.Native.Stats().Reconnects
		return reconnects, reconnects > 0 && first.Native.IsConnected()
	})
	require.Equal(t, whole("AA"), list(first), "the list does not stand there")
	stop()
	require.Equal(t, visible.PrivateList{}, list(second), "nobody follows it any more")
	require.Equal(t, whole("AA"), list(first))
}

func TestAMessageWrittenThreeSecondsAfterTheKeyIsJudgedByIt(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.finishList()
	conns, clock := h.connect(), newClock()
	private := NewPrivate(slog.New(slog.DiscardHandler))
	t.Cleanup(private.Follow(conns, clock))
	verdict := func() string {
		return outcome(judged(t, every, private.List(testnats.Context(t), conns), "notifications.dispatch.issue.SECRET.>"))
	}
	require.Equal(t, "followed", verdict(), "a message from before the key")
	h.hide("SECRET")
	h.awaits(private, conns, clock, whole("SECRET"), "the key to show three seconds later")
	require.Equal(t, "private_project", verdict(), "the next message of the same read")
}

func TestAKeyWrittenByHandIsLogged(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.hide("AA")
	conns, clock, logs := h.connect(), newClock(), &logtest.Buffer{}
	private := NewPrivate(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(private.Follow(conns, clock))
	h.awaits(private, conns, clock, partial, "Dispatch has not written the list yet")
	require.Empty(t, logs.String())
	awaitLine := func(names ...string) {
		t.Helper()
		clock.AwaitArmedAt(t, "the next question", clock.Now().Add(time.Second))
		clock.Advance(time.Second)
		testwait.Until(t, "the line", func() (string, bool) {
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			newest := lines[len(lines)-1]
			return logs.String(), !slices.ContainsFunc(names, func(name string) bool { return !strings.Contains(newest, "the key "+name+": ") })
		})
	}
	_, err := kvpublish.Put(testnats.Context(t), h.admin, syncedSubject, []byte("by hand"))
	require.NoError(t, err)
	awaitLine("synced")
	h.hide("BB")
	require.NoError(t, kvpublish.Remove(testnats.Context(t), h.admin, privateSubjects+"BB"))
	awaitLine("synced", "BB")
	require.NotContains(t, logs.String(), "by hand")
	h.hide("BB")
	h.finishList()
	h.awaits(private, conns, clock, whole("AA", "BB"), "Dispatch has written the list")
}

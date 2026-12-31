//go:build natslive

package topics

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
)

const (
	privateStream   = "KV_" + bus.PrivateProjectsBucket
	privateSubjects = "$KV." + bus.PrivateProjectsBucket + "."
)

type hub struct {
	cluster *testnats.Cluster
	admin   *nats.Conn
	places  *stores.Places
}

func startHub(t *testing.T) hub {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)
	return hub{cluster: cluster, admin: admin, places: stores.NewPlaces()}
}

func (h hub) createPrivateProjects(t *testing.T) {
	t.Helper()
	h.cluster.CreateStream(t, nats.StreamConfig{
		Name: privateStream, Subjects: []string{privateSubjects + ">"}, Storage: nats.FileStorage,
		Replicas: 3, MaxMsgsPerSubject: 1,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "private-a"},
	})
	h.cluster.AwaitBucket(t, bus.PrivateProjectsBucket)
}

func (h hub) hide(t *testing.T, project string) {
	t.Helper()
	_, err := kvpublish.Put(testnats.Context(t), h.admin, privateSubjects+project, []byte("123 committed"))
	require.NoError(t, err)
}

func (h hub) finishList(t *testing.T) {
	t.Helper()
	_, err := kvpublish.Update(testnats.Context(t), h.admin, privateSubjects+bus.PrivateProjectsSyncedKey, []byte("2026-12-30T00:00:00Z"), 0)
	require.NoError(t, err)
}

func (h hub) connect(t *testing.T, url string) (*nats.Conn, *stores.Store) {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, url, "", nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond),
		func(options *nats.Options) error { options.AllowReconnect = true; return nil })
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	store, err := stores.New(conn, h.places, stores.List)
	require.NoError(t, err)
	return conn, store
}

func TestAReadingCountsForAMinuteAndForItsConnection(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createPrivateProjects(t)
	h.hide(t, "AA")
	h.finishList(t)
	relay := testnats.StartUnansweredRelayOn(t, h.cluster.URLs()[0], "unused")
	conn, store := h.connect(t, relay.URL())
	now := clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC))
	private := NewPrivate(now, slog.New(slog.DiscardHandler))
	list := func(conn *nats.Conn, store *stores.Store) visible.PrivateList {
		return private.List(testnats.Context(t), conn, store)
	}
	require.Equal(t, whole("AA"), list(conn, store))

	h.hide(t, "BB")
	now.Advance(PrivateFor)
	require.Equal(t, whole("AA"), list(conn, store), "a reading that is one minute old")
	now.Advance(time.Nanosecond)
	require.Equal(t, whole("AA", "BB"), list(conn, store), "a reading that is older than a minute")

	h.hide(t, "CC")
	next, nextStore := h.connect(t, h.cluster.URLs()[1])
	require.Equal(t, whole("AA", "BB", "CC"), list(next, nextStore), "the first reading of another connection")

	require.Equal(t, whole("AA", "BB", "CC"), list(conn, store))
	h.hide(t, "DD")
	require.Equal(t, whole("AA", "BB", "CC"), list(conn, store), "a reading of this moment")
	relay.Drop()
	testwait.Until(t, "the storage connection to stand again", func() (uint64, bool) {
		reconnects := conn.Stats().Reconnects
		return reconnects, reconnects > 0 && conn.IsConnected()
	})
	require.Equal(t, whole("AA", "BB", "CC", "DD"), list(conn, store), "the first reading after a reconnect")
}

func TestAListThatCouldNotBeReadIsReadAgainAtTheNextCall(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	conn, store := h.connect(t, h.cluster.URL())
	private := NewPrivate(clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)), slog.New(slog.DiscardHandler))
	require.Equal(t, unread, private.List(testnats.Context(t), conn, store))
	h.createPrivateProjects(t)
	h.hide(t, "AA")
	h.finishList(t)
	require.Equal(t, whole("AA"), private.List(testnats.Context(t), conn, store))
}

func TestAListWithoutItsSyncedKeyIsPartialUntilItHasIt(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createPrivateProjects(t)
	h.hide(t, "AA")
	conn, store := h.connect(t, h.cluster.URL())
	private := NewPrivate(clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)), slog.New(slog.DiscardHandler))
	require.Equal(t, partial, private.List(testnats.Context(t), conn, store))
	h.finishList(t)
	require.Equal(t, whole("AA"), private.List(testnats.Context(t), conn, store))
}

func TestAListThatDispatchHasNotFinishedIsPartial(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write func(context.Context, *nats.Conn) error
	}{
		{"synced", func(ctx context.Context, conn *nats.Conn) error {
			_, err := kvpublish.Put(ctx, conn, privateSubjects+bus.PrivateProjectsSyncedKey, []byte("2026-12-30T00:00:00Z"))
			return err
		}},
		{"delete", func(ctx context.Context, conn *nats.Conn) error {
			return kvpublish.Remove(ctx, conn, privateSubjects+"BB")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.createPrivateProjects(t)
			h.hide(t, "AA")
			h.hide(t, "BB")
			h.finishList(t)
			require.NoError(t, row.write(testnats.Context(t), h.admin))
			conn, store := h.connect(t, h.cluster.URL())
			private := NewPrivate(clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)), slog.New(slog.DiscardHandler))
			require.Equal(t, partial, private.List(testnats.Context(t), conn, store))
		})
	}
}

func TestAListThatDispatchDidNotWriteIsLoggedOncePerFault(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createPrivateProjects(t)
	h.hide(t, "AA")
	conn, store := h.connect(t, h.cluster.URL())
	now, logs := clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)), &logtest.Buffer{}
	private := NewPrivate(now, slog.New(slog.NewTextHandler(logs, nil)))
	requireLines := func(want visible.PrivateList, lines int, when string) {
		t.Helper()
		now.Advance(PrivateFor + time.Nanosecond)
		for range 3 {
			require.Equal(t, want, private.List(testnats.Context(t), conn, store), when)
		}
		require.Equal(t, lines, strings.Count(logs.String(), "Dispatch did not write one of its keys"), "%s: %s", when, logs)
	}
	const synced = privateSubjects + bus.PrivateProjectsSyncedKey
	byHand := func() {
		t.Helper()
		_, err := kvpublish.Put(testnats.Context(t), h.admin, synced, []byte("2026-12-30T00:00:00Z"))
		require.NoError(t, err)
	}
	requireLines(partial, 0, "Dispatch has not written the list yet")
	byHand()
	requireLines(partial, 1, "a synced that somebody wrote by hand")
	_, err := kvpublish.Update(testnats.Context(t), h.admin, synced, []byte("2026-12-30T00:00:00Z"), testnats.LastSequence(t, h.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey))
	require.NoError(t, err)
	requireLines(whole("AA"), 1, "Dispatch has written the list")
	byHand()
	requireLines(partial, 2, "the same fault after a whole list")
	require.NoError(t, kvpublish.Remove(testnats.Context(t), h.admin, privateSubjects+"AA"))
	requireLines(partial, 3, "another fault")
}

func TestAReadingGoesOnWithoutTheCallThatBeganIt(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.createPrivateProjects(t)
	h.hide(t, "AA")
	h.finishList(t)
	relay := testnats.StartUnansweredRelayOn(t, h.cluster.URLs()[0], "$JS.API.STREAM.INFO."+privateStream)
	conn, store := h.connect(t, relay.URL())
	private := NewPrivate(clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)), slog.New(slog.DiscardHandler))
	release := make(chan struct{})
	relay.HoldNext(release)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	require.Equal(t, unread, private.List(ctx, conn, store))
	cancel()
	close(release)
	testwait.Receive(t, "the reading to end", private.last.ended)
	require.Equal(t, whole("AA"), private.last.list)
}

func TestTheChannelsAreThoseOfTheReadingThatGaveTheList(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	conn, store := h.connect(t, h.cluster.URL())
	now := clocktest.New(time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC))
	private := NewPrivate(now, slog.New(slog.DiscardHandler))
	look := func(want visible.PrivateList, channels map[string][]string) {
		t.Helper()
		list, got := private.Look(testnats.Context(t), conn, store)
		require.Equal(t, want, list)
		require.Equal(t, channels, got)
	}
	look(unread, nil)
	h.createPrivateProjects(t)
	h.hide(t, "AA")
	look(partial, nil)
	h.finishList(t)
	look(whole("AA"), map[string][]string{"AA": nil})

	for project, channels := range map[string][]string{"AA": {"C0123456789"}, "BB": {}} {
		value := privacyentry.Encode(privacyentry.Entry{Revision: 124, State: privacyentry.Committed, SlackChannels: channels})
		_, err := kvpublish.Put(testnats.Context(t), h.admin, privateSubjects+project, value)
		require.NoError(t, err)
	}
	now.Advance(PrivateFor)
	look(whole("AA"), map[string][]string{"AA": nil})
	now.Advance(time.Nanosecond)
	look(whole("AA", "BB"), map[string][]string{"AA": {"C0123456789"}, "BB": {}})
	require.Equal(t, whole("AA", "BB"), private.List(testnats.Context(t), conn, store))
}

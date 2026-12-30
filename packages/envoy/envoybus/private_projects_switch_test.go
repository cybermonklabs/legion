//go:build unix

package envoybus_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireConditionalPrivateProjectsMarker(t *testing.T, hub privateProjectsHub, revision uint64) {
	t.Helper()
	stored, err := hub.admin.GetMsg("KV_envoy_private_projects", revision)
	require.NoError(t, err)
	require.NotEmpty(t, stored.Header.Get(nats.ExpectedLastSubjSeqHdr))
	_, err = strconv.ParseUint(stored.Header.Get(nats.ExpectedLastSubjSeqHdr), 10, 64)
	require.NoError(t, err)
}

func TestASyncRepairsAnUnconditionalMarkerDuringRollout(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "writer")
	stands := database{"ONE": at(5, preparing)}
	_, err := hub.bucket(t).Put("ONE", []byte("5 preparing"))
	require.NoError(t, err)
	legacy, err := hub.bucket(t).Put(bus.PrivateProjectsSyncedKey, []byte("old writer"))
	require.NoError(t, err)
	for range 2 {
		result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
		require.NoError(t, err)
		require.True(t, result.Compared)
		require.Empty(t, result.Put)
		require.Greater(t, hub.marked(t), legacy)
		requireConditionalPrivateProjectsMarker(t, hub, hub.marked(t))
		_, err = writer.Sync(testnats.Context(t), stands.read, stands.prepare)
		require.NoError(t, err)
		legacy, err = hub.bucket(t).Put(bus.PrivateProjectsSyncedKey, []byte("older process still running"))
		require.NoError(t, err)
	}
}

func TestAConcurrentMarkerWriteRequiresAnotherComparison(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	stands := database{}
	fast := hub.writer(t, "fast")
	proxy := testnats.StartProxy(t, hub.server.URL())
	slow := hub.writerAt(t, "slow", proxy.URL())
	held := proxy.Withhold("$KV.envoy_private_projects.synced", "")
	type answer struct {
		result envoybus.PrivateProjectsSync
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		result, err := slow.Sync(testnats.Context(t), stands.read, stands.prepare)
		done <- answer{result, err}
	}()
	testwait.Receive(t, "the slow marker write", held.Held())
	_, err := fast.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	first := hub.marked(t)
	held.Release()
	got := testwait.Receive(t, "the slow comparison", done)
	require.NoError(t, got.err)
	require.False(t, got.result.Compared)
	require.True(t, got.result.Again)
	require.Equal(t, first, hub.marked(t))
	listed := hub.listings(t)
	result, err := slow.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	require.True(t, result.Compared)
	require.Positive(t, listed(), "the incomplete comparison reused its list")
}

func TestARecoveredPrivateProjectsListWaitsForItsOwnConfirmation(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	info, err := hub.admin.StreamInfo("KV_envoy_private_projects")
	require.NoError(t, err)
	if info.Config.Metadata == nil {
		info.Config.Metadata = map[string]string{}
	}
	info.Config.Metadata[bus.StreamIDMetadataKey] = "recovered-store"
	info.Config.Metadata["envoy_recovery.before"] = "previous-store"
	_, err = hub.admin.UpdateStream(&info.Config)
	require.NoError(t, err)
	writer := hub.writer(t, "recovered")
	stands := database{"ONE": at(5, preparing)}
	for _, confirmation := range []string{"", "other-store", "recovered-store"} {
		if confirmation != "" {
			_, err := hub.bucket(t).Put("confirmed", []byte(confirmation))
			require.NoError(t, err)
		}
		for range 10 {
			result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
			require.NoError(t, err)
			if confirmation == "recovered-store" {
				require.NotZero(t, hub.marked(t))
				require.Equal(t, "recovered-store", result.StoreID)
			} else {
				require.Zero(t, hub.marked(t))
				require.Empty(t, result.StoreID)
				require.Empty(t, result.Entries)
			}
		}
	}
	require.Equal(t, "5 preparing", hub.value(t, "ONE"))
}

func TestASyncComparesAllChannelsAndKeepsAnEqualEntry(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "channels")
	stands := database{"ONE": at(5, preparing)}
	legacy, err := hub.bucket(t).Put("ONE", []byte("5 preparing"))
	require.NoError(t, err)
	privacy := stands["ONE"]
	privacy.SlackChannels = []string{}
	stands["ONE"] = privacy
	result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	require.Equal(t, []string{"ONE"}, result.Put)
	require.Greater(t, result.Entries["ONE"].Revision, legacy)
	require.Equal(t, "5 preparing []", hub.value(t, "ONE"))
	privacy.SlackChannels = []string{"C0123456789"}
	stands["ONE"] = privacy
	result, err = writer.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	require.Equal(t, []string{"ONE"}, result.Put)
	require.Equal(t, `5 preparing ["C0123456789"]`, hub.value(t, "ONE"))
	stored := result.Entries["ONE"]
	for range 3 {
		result, err = writer.Sync(testnats.Context(t), stands.read, stands.prepare)
		require.NoError(t, err)
		require.Empty(t, result.Put, "rewriting equal channels would restart the count forever")
		require.Equal(t, stored, result.Entries["ONE"])
	}
}

func TestASyncHoldsALostCommittedEntryWithoutAPreparationImplementation(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "no-preparer")
	result, err := writer.Sync(testnats.Context(t), database{"ONE": at(5, committed)}.read)
	require.NoError(t, err)
	require.Empty(t, result.Put)
	require.True(t, result.Again)
	require.Empty(t, hub.keys(t))
	require.Zero(t, hub.marked(t))
}

func TestASyncWritesAListedDeleteMarkerInOnePublish(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	_, err := hub.bucket(t).Put("ONE", []byte("5 preparing"))
	require.NoError(t, err)
	require.NoError(t, hub.bucket(t).Delete("ONE"))
	marker, err := hub.admin.GetLastMsg("KV_envoy_private_projects", "$KV.envoy_private_projects.ONE")
	require.NoError(t, err)
	stands := database{"ONE": at(time.Now().Add(time.Hour).UnixMicro(), preparing)}
	writer := hub.writer(t, "listed-marker")
	result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	require.Equal(t, []string{"ONE"}, result.Put)
	stored, err := hub.admin.GetLastMsg("KV_envoy_private_projects", "$KV.envoy_private_projects.ONE")
	require.NoError(t, err)
	require.Equal(t, strconv.FormatUint(marker.Sequence, 10), stored.Header.Get(nats.ExpectedLastSubjSeqHdr))
}

func TestThePrivateProjectsWriteBudgetIsTwoSecondsAcrossResyncs(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	proxy := testnats.StartProxy(t, hub.server.URL())
	writer := hub.writerOn(t, "budget", proxy.URL(), hub.clock)
	stands := database{"AA": at(5, preparing), "BB": at(6, preparing)}
	held := proxy.Withhold("$KV.envoy_private_projects.AA", "")
	ctx := envoybus.WithPrivateProjectsWriteBudget(testnats.Context(t))
	type answer struct {
		result envoybus.PrivateProjectsSync
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		result, err := writer.Sync(ctx, stands.read, stands.prepare)
		done <- answer{result, err}
	}()
	testwait.Receive(t, "the first key write", held.Held())
	hub.clock.Advance(2*time.Second - time.Nanosecond)
	select {
	case early := <-done:
		t.Fatalf("the write budget ended before two seconds: %+v", early)
	default:
	}
	hub.clock.Advance(time.Nanosecond)
	got := testwait.Receive(t, "the exhausted write budget", done)
	require.Error(t, got.err)
	require.True(t, got.result.Again)
	_, err := writer.Sync(ctx, stands.read, stands.prepare)
	require.Error(t, err, "a resync received another write window")
	writer.Close()
	held.Release()
	writer = hub.writerOn(t, "budget-resumed", proxy.URL(), hub.clock)
	result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	require.False(t, result.Again)
	require.Equal(t, []string{"AA", "BB"}, hub.keys(t))
}

func TestThePrivateProjectsWriteProbeChangesNoKey(t *testing.T) {
	t.Parallel()
	for _, denied := range []bool{false, true} {
		t.Run(strconv.FormatBool(denied), func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			stands := database{"ONE": at(5, preparing)}
			writer := hub.writer(t, "probe")
			_, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
			require.NoError(t, err)
			before, err := hub.admin.StreamInfo("KV_envoy_private_projects")
			require.NoError(t, err)
			if denied {
				grant := dispatchGrant(true)
				grant.Publish.Deny = append(grant.Publish.Deny, "$KV.envoy_private_projects.synced")
				hub.server.Regrant(t, testnats.GrantedUser{Public: hub.public, Grant: grant})
				writer = hub.writer(t, "denied-probe")
			}
			ctx, cancel := clock.WithShownDeadline(t.Context())
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- writer.MayWrite(ctx) }()
			err = testwait.Receive(t, "the write probe to answer without its context ending", answered)
			require.NoError(t, ctx.Err())
			if denied {
				require.ErrorIs(t, err, envoybus.ErrRefused)
				require.ErrorIs(t, err, nats.ErrPermissionViolation)
				require.ErrorContains(t, err, `Permissions Violation for Publish to "$KV.envoy_private_projects.synced"`)
			} else {
				require.NoError(t, err)
			}
			after, err := hub.admin.StreamInfo("KV_envoy_private_projects")
			require.NoError(t, err)
			require.Equal(t, before.State.LastSeq, after.State.LastSeq)
			require.Equal(t, before.State.Msgs, after.State.Msgs)
			require.Equal(t, "5 preparing", hub.value(t, "ONE"))
		})
	}
}

//go:build unix

package envoybus_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPrivateProjectsConfirmRequiresTheExactStoredEntry(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"unchanged", "same value rewritten", "channels changed", "deleted", "store identity changed", "empty identity"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			hub := startPrivateProjectsHub(t, true)
			writer := hub.writer(t, "confirmation")
			stands := database{"ONE": at(5, preparing)}
			result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
			require.NoError(t, err)
			require.NotEmpty(t, result.StoreID)
			expected := result.Entries["ONE"]
			storeID := result.StoreID
			switch change {
			case "same value rewritten":
				_, err = hub.bucket(t).Put("ONE", []byte("5 preparing"))
				require.NoError(t, err)
			case "channels changed":
				_, err = hub.bucket(t).Put("ONE", []byte(`5 preparing ["C0123456789"]`))
				require.NoError(t, err)
			case "deleted":
				require.NoError(t, hub.bucket(t).Delete("ONE"))
			case "store identity changed":
				info, err := hub.admin.StreamInfo("KV_envoy_private_projects")
				require.NoError(t, err)
				info.Config.Metadata[bus.StreamIDMetadataKey] = "replacement-store"
				_, err = hub.admin.UpdateStream(&info.Config)
				require.NoError(t, err)
			case "empty identity":
				storeID = ""
			}
			confirmed, err := writer.Confirm(testnats.Context(t), "ONE", storeID, expected)
			require.NoError(t, err)
			require.Equal(t, change == "unchanged", confirmed)
		})
	}
}

func TestPrivateProjectsConfirmRejectsAReplacementBucketWithTheSameEntryNumber(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	writer := hub.writer(t, "recreated-store")
	stands := database{"ONE": at(5, preparing)}
	result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	before := result.Entries["ONE"]
	info, err := hub.admin.StreamInfo("KV_envoy_private_projects")
	require.NoError(t, err)
	require.NoError(t, hub.admin.DeleteStream(info.Config.Name))
	info.Config.Metadata[bus.StreamIDMetadataKey] = "a-distinct-recreated-store"
	_, err = hub.admin.AddStream(&info.Config)
	require.NoError(t, err)
	at, err := hub.bucket(t).Put("ONE", []byte("5 preparing"))
	require.NoError(t, err)
	require.Equal(t, before.Revision, at, "the test must distinguish identity even when the key revision is reused")
	confirmed, err := writer.Confirm(testnats.Context(t), "ONE", result.StoreID, before)
	require.NoError(t, err)
	require.False(t, confirmed)
}

func TestPrivateProjectsConfirmRejectsARewriteBetweenItsEntryAndFinalStoreRead(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	proxy := testnats.StartProxy(t, hub.server.URL())
	writer := hub.writerAt(t, "rewritten-during-confirmation", proxy.URL())
	stands := database{"ONE": at(5, preparing)}
	result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	entryRead := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_envoy_private_projects", "last_by_subj")
	type answer struct {
		confirmed bool
		err       error
	}
	done := make(chan answer, 1)
	go func() {
		confirmed, err := writer.Confirm(testnats.Context(t), "ONE", result.StoreID, result.Entries["ONE"])
		done <- answer{confirmed: confirmed, err: err}
	}()
	testwait.Receive(t, "the final entry read", entryRead.Held())
	storeRead := proxy.Withhold("$JS.API.STREAM.INFO.KV_envoy_private_projects", "")
	t.Cleanup(storeRead.Release)
	entryRead.Release()
	testwait.Receive(t, "the store read after the entry", storeRead.Held())
	_, err = hub.bucket(t).Put("ONE", []byte("5 preparing"))
	require.NoError(t, err)
	storeRead.Release()
	got := testwait.Receive(t, "the raced confirmation", done)
	require.NoError(t, got.err)
	require.False(t, got.confirmed, "the earlier entry read certified a newer write")
}

func TestPrivateProjectsConfirmNamesAnEntryThatTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	hub := startPrivateProjectsHub(t, true)
	unread := bustest.StartUnreadableCopies(t, hub.server.URL(), bus.PrivateProjectsBucket)
	writer := hub.writerAt(t, "unread-entry", unread.URL())
	stands := database{"ONE": at(5, preparing)}
	result, err := writer.Sync(testnats.Context(t), stands.read, stands.prepare)
	require.NoError(t, err)
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.PrivateProjectsBucket, "ONE"), -1)
	confirmed, err := writer.Confirm(testnats.Context(t), "ONE", result.StoreID, result.Entries["ONE"])
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
	require.False(t, confirmed)
	unread.Heal()
	confirmed, err = writer.Confirm(testnats.Context(t), "ONE", result.StoreID, result.Entries["ONE"])
	require.NoError(t, err)
	require.True(t, confirmed, "control: the entry stands as it was counted")
}

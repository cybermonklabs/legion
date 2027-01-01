package stores

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestRecordsWithUnsafeSettingsAreNeitherReadNorWritten(t *testing.T) {
	for _, field := range []string{"allow_rollup_hdrs", "allow_msg_ttl", "allow_atomic", "allow_direct"} {
		t.Run(field, func(t *testing.T) {
			var info map[string]any
			require.NoError(t, json.Unmarshal([]byte(recordInfo), &info))
			info["config"].(map[string]any)[field] = true
			body, err := json.Marshal(info)
			require.NoError(t, err)
			s := recordStore(t, string(body), string(body))
			_, err = s.ReadRecord(t.Context(), "session.ses_a")
			require.ErrorIs(t, err, ErrRecordsSettings)
			s = recordStore(t, string(body), string(body))
			called := false
			_, err = s.changeRecord(t.Context(), time.Millisecond, Record{Key: "session.ses_a", StoreID: "records-a"}, []byte("{}"), false, false, func(context.Context, uint64) (uint64, error) {
				called = true
				return 1, nil
			})
			require.ErrorIs(t, err, ErrRecordsSettings)
			require.False(t, called)
		})
	}
}

func TestRecordsDeclarationAcceptsTheLargestSessionValue(t *testing.T) {
	declared := topology.SessionRecords().Config()
	body, err := json.Marshal(declared)
	require.NoError(t, err)
	var config jetstream.StreamConfig
	require.NoError(t, json.Unmarshal(body, &config))
	require.NoError(t, checkRecordsSettings(config))
	for _, n := range []int{344_064, 344_065} {
		value := make([]byte, n)
		err := checkRecordSize("session.ses_a", value)
		if n == 344_064 {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}
	require.NoError(t, checkRecordSize("list.ses_a", make([]byte, 258_048)))
	require.Error(t, checkRecordSize("list.ses_a", make([]byte, 258_049)))
}

func TestAResizedRecordsStoreStillKeepsItsSafetySettings(t *testing.T) {
	body, err := json.Marshal(topology.SessionRecords().Config())
	require.NoError(t, err)
	var config jetstream.StreamConfig
	require.NoError(t, json.Unmarshal(body, &config))
	config.MaxBytes *= 2
	require.NoError(t, checkRecordsSettings(config))
	config.Discard = jetstream.DiscardOld
	require.ErrorIs(t, checkRecordsSettings(config), ErrRecordsSettings)
}

func TestRepairedSettingsDoNotStayRefusedFromACachedSnapshot(t *testing.T) {
	var info map[string]any
	require.NoError(t, json.Unmarshal([]byte(recordInfo), &info))
	info["config"].(map[string]any)["allow_direct"] = true
	unsafe, err := json.Marshal(info)
	require.NoError(t, err)
	body := `{"v":1}`
	s := recordStore(t, string(unsafe), recordInfo, storedRecord(t, body, 9), recordInfo)
	_, err = s.recordsInfo(t.Context())
	require.ErrorIs(t, err, ErrRecordsSettings)
	got, err := s.ReadRecord(t.Context(), "session.ses_a")
	require.NoError(t, err)
	require.Equal(t, []byte(body), got.Value.Data)
}

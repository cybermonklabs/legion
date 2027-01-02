package stores

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestFanoutIdentityRequiresAnAnswerFromItsLeader(t *testing.T) {
	for name, row := range map[string]struct {
		body  string
		valid bool
	}{
		"leader":           {`{"config":{"name":"KV_envoy_fanout","metadata":{"envoy_stream_id":"fanout-a"}},"state":{"first_seq":3,"last_seq":9},"cluster":{"leader":"n1","replicas":[{"name":"n2"}]}}`, true},
		"missing identity": {`{"config":{"name":"KV_envoy_fanout"},"state":{"last_seq":9},"cluster":{"leader":"n1"}}`, false},
		"follower":         {`{"config":{"name":"KV_envoy_fanout","metadata":{"envoy_stream_id":"fanout-a"}},"state":{"last_seq":9},"cluster":{"leader":"n1","replicas":[{"name":"n1"}]}}`, false},
		"missing store":    {`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			store := recordStore(t, row.body)
			got, err := store.ReadFanoutInfo(t.Context())
			if !row.valid {
				require.Error(t, err)
				require.Empty(t, got.ID)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "fanout-a", got.ID)
			require.Equal(t, uint64(3), got.State.FirstSeq)
			require.Equal(t, uint64(9), got.State.LastSeq)
		})
	}
}

func TestStorageKeysUseTheSignInAdmissionBound(t *testing.T) {
	_, err := recordKey("session", strings.Repeat("a", 200))
	require.NoError(t, err)
	for _, session := range []string{strings.Repeat("a", 201), "ses_*", "ses a", ""} {
		_, err := recordKey("session", session)
		require.Error(t, err, session)
		_, err = (&Store{}).ReadList(t.Context(), session)
		require.Error(t, err, session)
	}
}

func TestTransfersKeepTheirStoreAndSessionIdentity(t *testing.T) {
	const info = `{"config":{"name":"KV_envoy_transfers","metadata":{"envoy_stream_id":"transfers-a"}},"state":{"first_seq":1,"last_seq":3},"cluster":{"leader":"n1"}}`
	opened := time.Date(2026, 12, 29, 10, 2, 11, 0, time.UTC)
	for _, session := range []string{"ses_a", "ses_b"} {
		t.Run(session, func(t *testing.T) {
			body, err := native.EncodeTransfer(native.Transfer{
				State: native.TransferOpen, SessionID: session, TransferID: strings.Repeat("1", 32), To: native.SideNative,
				OpenedAt: opened, Run: strings.Repeat("2", 32), Log: "n7Kd2pQwZr9xLmTa",
				Step: native.TransferStepAsk, StepSince: opened, PathLink: strings.Repeat("a", 64),
				Request: &native.TransferRequest{To: native.SideNative, After: strings.Repeat("a", 64)},
			})
			require.NoError(t, err)
			answer, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "$KV.envoy_transfers.ses_a", "seq": 3, "data": body}})
			require.NoError(t, err)
			store := recordStore(t, info, string(answer), info)
			at, got, err := store.ReadTransfer(t.Context(), "ses_a")
			if session != "ses_a" {
				require.Error(t, err)
				require.Empty(t, got.SessionID)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "transfers-a", at.Info.ID)
			require.Equal(t, uint64(3), at.Value.Seq)
			require.Equal(t, "ses_a", got.SessionID)
		})
	}
}

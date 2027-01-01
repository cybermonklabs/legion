package stores

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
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

func TestTheListOfPrivateProjectsIsWholeOrNothingGoesOut(t *testing.T) {
	const info = `{"config":{"name":"KV_envoy_private_projects","metadata":{"envoy_stream_id":"private-a"}},"state":{"first_seq":1,"last_seq":3},"cluster":{"leader":"n1"}}`
	const conditional = "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 2\r\n\r\n"
	const deleted = "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: 2\r\n\r\n"
	message := func(subject string, seq int, header, data string) string {
		value := map[string]any{"subject": subject, "seq": seq, "data": []byte(data)}
		if header != "" {
			value["hdrs"] = []byte(header)
		}
		body, err := json.Marshal(map[string]any{"message": value})
		require.NoError(t, err)
		return string(body)
	}
	for name, row := range map[string]struct {
		subjects map[string]int
		messages []string
		projects []string
		valid    bool
	}{
		"plain synced put":                    {map[string]int{"$KV.envoy_private_projects.synced": 1}, []string{message("$KV.envoy_private_projects.synced", 3, "", "not a time")}, nil, false},
		"extra synced header":                 {map[string]int{"$KV.envoy_private_projects.synced": 1}, []string{message("$KV.envoy_private_projects.synced", 3, "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 2\r\nOther: 1\r\n\r\n", "")}, nil, false},
		"conditional synced put":              {map[string]int{"$KV.envoy_private_projects.synced": 1}, []string{message("$KV.envoy_private_projects.synced", 3, conditional, "not a time")}, nil, true},
		"conditional deletion and synced put": {map[string]int{"$KV.envoy_private_projects.PRJ": 1, "$KV.envoy_private_projects.synced": 1}, []string{message("$KV.envoy_private_projects.PRJ", 2, deleted, ""), message("$KV.envoy_private_projects.synced", 3, conditional, "")}, nil, true},
		"plain deletion":                      {map[string]int{"$KV.envoy_private_projects.PRJ": 1}, []string{message("$KV.envoy_private_projects.PRJ", 2, "NATS/1.0\r\nKV-Operation: DEL\r\n\r\n", "")}, nil, false},
		"private project before synced":       {map[string]int{"$KV.envoy_private_projects.PRJ": 1, "$KV.envoy_private_projects.synced": 1}, []string{message("$KV.envoy_private_projects.PRJ", 2, "", "123 preparing"), message("$KV.envoy_private_projects.synced", 3, conditional, "")}, []string{"PRJ"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			index, err := json.Marshal(map[string]any{"config": map[string]any{"name": "KV_" + bus.PrivateProjectsBucket, "metadata": map[string]string{bus.StreamIDMetadataKey: "private-a"}}, "state": map[string]any{"subjects": row.subjects, "first_seq": 1, "last_seq": 3}, "total": len(row.subjects), "cluster": map[string]any{"leader": "n1"}})
			require.NoError(t, err)
			replies := append([]string{info, string(index)}, row.messages...)
			replies = append(replies, info)
			store := recordStore(t, replies...)
			got, err := store.ReadPrivateProjects(t.Context())
			if !row.valid {
				require.ErrorIs(t, err, ErrPrivateProjectsProvenance)
				for subject := range row.subjects {
					require.ErrorContains(t, err, "the key "+strings.TrimPrefix(subject, "$KV.envoy_private_projects.")+" of the private projects")
				}
				require.Equal(t, PrivateProjects{}, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.projects, got.Projects)
			require.NotZero(t, got.Synced)
		})
	}
	for name, header := range map[string]string{
		"purge":             "NATS/1.0\r\nKV-Operation: PURGE\r\nNats-Expected-Last-Subject-Sequence: 2\r\n\r\n",
		"missing sequence":  "NATS/1.0\r\nKV-Operation: DEL\r\n\r\n",
		"repeated sequence": "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: 2\r\nNats-Expected-Last-Subject-Sequence: 3\r\n\r\n",
		"extra line":        "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: 2\r\nOther: 1\r\n\r\n",
		"bad sequence":      "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: +2\r\n\r\n",
	} {
		require.ErrorIs(t, privateProjectsProvenance(bus.StreamValue{Marker: true, Header: []byte(header)}), ErrPrivateProjectsProvenance, name)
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

func TestPrivateProjectsWithoutSyncedNeverCountAsWhole(t *testing.T) {
	const info = `{"config":{"name":"KV_envoy_private_projects","metadata":{"envoy_stream_id":"private-a"}},"state":{"first_seq":1,"last_seq":3},"cluster":{"leader":"n1"}}`
	const index = `{"config":{"name":"KV_envoy_private_projects","metadata":{"envoy_stream_id":"private-a"}},"state":{"subjects":{"$KV.envoy_private_projects.PRJ":1},"first_seq":1,"last_seq":3},"total":1,"cluster":{"leader":"n1"}}`
	answer, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "$KV.envoy_private_projects.PRJ", "seq": 3, "data": []byte("123 committed")}})
	require.NoError(t, err)
	store := recordStore(t, info, index, string(answer), info)
	got, err := store.ReadPrivateProjects(t.Context())
	require.ErrorIs(t, err, ErrPrivateProjectsUnsynced)
	require.Equal(t, PrivateProjects{}, got)
}

func TestAPrivateProjectPurgedDuringTheReadingLeavesNoShortList(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	info := string(snapshotInfo("KV_"+bus.PrivateProjectsBucket, "private-a", 9))
	store := recordStore(t, info, privateProjectsIndex(9), missing, info,
		privateProjectsMessage(t, "synced", 8, "", "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n"), info)
	got, err := store.ReadPrivateProjects(t.Context())
	require.ErrorContains(t, err, "$KV.envoy_private_projects.PRJ")
	require.Equal(t, PrivateProjects{}, got)
}

func TestPrivateProjectsNeverUseAnAnswerFromAFollower(t *testing.T) {
	const info = `{"config":{"name":"KV_envoy_private_projects","metadata":{"envoy_stream_id":"private-a"}},"state":{"first_seq":1,"last_seq":3},"cluster":{"leader":"n1","replicas":[{"name":"n1"}]}}`
	const index = `{"config":{"name":"KV_envoy_private_projects","metadata":{"envoy_stream_id":"private-a"}},"state":{"subjects":{"$KV.envoy_private_projects.synced":1},"first_seq":1,"last_seq":3},"total":1,"cluster":{"leader":"n1"}}`
	header := []byte("NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n")
	answer, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "$KV.envoy_private_projects.synced", "seq": 3, "hdrs": header}})
	require.NoError(t, err)
	store := recordStore(t, info, index, string(answer), info)
	got, err := store.ReadPrivateProjects(t.Context())
	require.Error(t, err)
	require.Equal(t, PrivateProjects{}, got)
}

//go:build natslive

package stores

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

func TestAllSixRecordKindsUseTheirOwnConditionalRevision(t *testing.T) {
	t.Parallel()
	cluster, _, _ := recordsCluster(t)
	store := connectedStore(t, cluster.URL())
	values := map[string][]byte{
		"session.ses_a":  []byte(sessionWithGaps),
		"list.ses_a":     []byte(`{"v":1,"records_id":"records-a","log_id":"l","last_count":7}`),
		"replaced.ses_a": []byte(`{"v":1,"sessions":[],"left_out":0}`),
		"look.ses_a":     []byte(`{"v":1,"for":"ses_b","since":1}`),
		"duty.lists":     []byte(`{"v":1,"holder":"11111111111111111111111111111111","since":1}`),
		"compare.lists":  []byte(`{"v":1,"session":"ses_a","list_seq":7,"since":1}`),
	}
	for key, body := range values {
		t.Run(key, func(t *testing.T) {
			at, err := store.ReadRecord(testnats.Context(t), key)
			require.NoError(t, err)
			require.Zero(t, at.Value.Seq)
			got, err := store.WriteRecord(testnats.Context(t), time.Second, at, body, false)
			require.NoError(t, err)
			require.Equal(t, Stored, got.Operation)
			current, err := store.ReadRecord(testnats.Context(t), key)
			require.NoError(t, err)
			require.Equal(t, body, current.Value.Data)
			got, err = store.WriteRecord(testnats.Context(t), time.Second, at, []byte(`{"v":1,"competitor":true}`), false)
			require.NoError(t, err)
			require.Equal(t, NotStored, got.Operation)
			require.Equal(t, body, got.Current.Value.Data)
			gone, err := store.DeleteRecord(testnats.Context(t), time.Second, current, false)
			require.NoError(t, err)
			require.Equal(t, Stored, gone.Operation)
			current, err = store.ReadRecord(testnats.Context(t), key)
			require.NoError(t, err)
			require.True(t, current.Value.Marker)
			got, err = store.WriteRecord(testnats.Context(t), time.Second, current, body, false)
			require.NoError(t, err)
			require.Equal(t, Stored, got.Operation)
		})
	}
	at, session, err := store.ReadSession(testnats.Context(t), "ses_a")
	require.NoError(t, err)
	require.Equal(t, "f", session.FanoutID)
	require.Equal(t, "log-gone", session.Place.LogID)
	session.Place.Seq, session.Place.LogSeq, session.Place.LogID = 12, 4, ""
	session.NotedLost = [][2]uint64{{15, 15}, {18, 19}}
	written, err := store.WriteSession(testnats.Context(t), time.Second, at, session, false)
	require.NoError(t, err)
	require.Equal(t, Stored, written.Operation)
	_, session, err = store.ReadSession(testnats.Context(t), "ses_a")
	require.NoError(t, err)
	require.Equal(t, uint64(12), session.Place.Seq)
	require.Equal(t, uint64(4), session.Place.LogSeq)
	require.Empty(t, session.Place.LogID)
	require.Equal(t, [][2]uint64{{15, 15}, {18, 19}}, session.NotedLost)
	require.Equal(t, openGaps, string(session.Gaps))
	require.Equal(t, `[ 1, 2 ]`, string(session.Fields["future"]))
	_, list, err := store.ReadListCopy(testnats.Context(t), "ses_a")
	require.NoError(t, err)
	require.Equal(t, uint64(7), list.LastCount)
	_, replaced, err := store.ReadReplaced(testnats.Context(t), "ses_a")
	require.NoError(t, err)
	require.Empty(t, replaced.Sessions)
	_, look, err := store.ReadLook(testnats.Context(t), "ses_a")
	require.NoError(t, err)
	require.Equal(t, "ses_b", look.For)
	_, duty, err := store.ReadDuty(testnats.Context(t), "lists")
	require.NoError(t, err)
	require.Equal(t, int64(1), duty.Since)
	_, comparison, err := store.ReadComparison(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, uint64(7), comparison.ListSeq)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = store.ReadRecord(ctx, "session.ses_a")
	require.ErrorIs(t, err, context.Canceled)
}

func TestPrivateProjectsRequireStoredConditionalWriteHeaders(t *testing.T) {
	t.Parallel()
	cluster, admin, _ := recordsCluster(t)
	const stream = "KV_" + bus.PrivateProjectsBucket
	const prefix = "$KV." + bus.PrivateProjectsBucket + "."
	createStream(t, cluster, nats.StreamConfig{
		Name: stream, Subjects: []string{prefix + ">"}, Storage: nats.FileStorage,
		Replicas: 3, MaxMsgsPerSubject: 1,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "private-a"},
	})
	store := connectedStore(t, cluster.URL())
	project, err := kvpublish.Put(testnats.Context(t), admin, prefix+"PRJ", []byte("123 preparing"))
	require.NoError(t, err)
	synced, err := kvpublish.Put(testnats.Context(t), admin, prefix+bus.PrivateProjectsSyncedKey, []byte("not a time"))
	require.NoError(t, err)
	got, err := store.ReadPrivateProjects(testnats.Context(t))
	require.ErrorIs(t, err, ErrPrivateProjectsProvenance)
	require.Equal(t, PrivateProjects{}, got)

	synced, err = kvpublish.Update(testnats.Context(t), admin, prefix+bus.PrivateProjectsSyncedKey, []byte("not a time"), synced)
	require.NoError(t, err)
	got, err = store.ReadPrivateProjects(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, []string{"PRJ"}, got.Projects)
	require.Equal(t, synced, got.Synced.Seq)

	require.NoError(t, kvpublish.Delete(testnats.Context(t), admin, prefix+"PRJ", project))
	got, err = store.ReadPrivateProjects(testnats.Context(t))
	require.NoError(t, err)
	require.Empty(t, got.Projects)

	_, err = kvpublish.Put(testnats.Context(t), admin, prefix+"PRJ", []byte("124 committed"))
	require.NoError(t, err)
	require.NoError(t, kvpublish.Remove(testnats.Context(t), admin, prefix+"PRJ"))
	got, err = store.ReadPrivateProjects(testnats.Context(t))
	require.ErrorIs(t, err, ErrPrivateProjectsProvenance)
	require.Equal(t, PrivateProjects{}, got)

	project, err = kvpublish.Put(testnats.Context(t), admin, prefix+"PRJ", []byte("125 preparing []"))
	require.NoError(t, err)
	require.NoError(t, kvpublish.Delete(testnats.Context(t), admin, prefix+"PRJ", project))
	_, err = kvpublish.UpdateHeaders(testnats.Context(t), admin, stream, prefix+bus.PrivateProjectsSyncedKey, nil, map[string][]string{"Other": {"1"}}, synced)
	require.NoError(t, err)
	got, err = store.ReadPrivateProjects(testnats.Context(t))
	require.ErrorIs(t, err, ErrPrivateProjectsProvenance)
	require.Equal(t, PrivateProjects{}, got)
}

func TestPrivateProjectsReadWhatTheirWriterStored(t *testing.T) {
	t.Parallel()
	cluster, admin, js := recordsCluster(t)
	const stream = "KV_" + bus.PrivateProjectsBucket
	const prefix = "$KV." + bus.PrivateProjectsBucket + "."
	createStream(t, cluster, logConfig("log-a"))
	for _, row := range topology.Declared() {
		if row.Name() == stream {
			config := row.Config()
			config.Metadata = map[string]string{bus.StreamIDMetadataKey: "private-a"}
			createStream(t, cluster, config)
		}
	}
	writer, err := bus.ConnectPrivateProjects(cluster.URLs(), bus.WithName("private-projects-writer"),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	require.NoError(t, err)
	t.Cleanup(writer.Close)
	store := connectedStore(t, cluster.URL())
	for _, step := range []struct {
		revision int64
		state    string
		stored   string
		projects []string
	}{
		{123, privacyentry.Preparing, "123 preparing", []string{"PRJ"}},
		{124, privacyentry.Committed, "124 committed", []string{"PRJ"}},
		{125, privacyentry.Cancelled, "", nil},
	} {
		synced, err := writer.Sync(testnats.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
			return map[string]bus.ProjectPrivacy{"PRJ": {Explained: true, Newest: step.revision, NewestState: step.state}}, nil
		})
		require.NoError(t, err, step.state)
		require.True(t, synced.Compared, step.state)
		stored, err := js.GetLastMsg(stream, prefix+"PRJ")
		require.NoError(t, err, step.state)
		require.Equal(t, step.stored, string(stored.Data), step.state)
		got, err := store.ReadPrivateProjects(testnats.Context(t))
		require.NoError(t, err, step.state)
		require.Equal(t, step.projects, got.Projects, step.state)
		require.NotZero(t, got.Synced.Seq, step.state)
	}
	for project, channels := range map[string][]string{"EMPTY": {}, "NAMED": {"C0123456789"}} {
		value := privacyentry.Encode(privacyentry.Entry{Revision: 126, State: privacyentry.Preparing, SlackChannels: channels})
		_, err := kvpublish.Update(testnats.Context(t), admin, prefix+project, value, 0)
		require.NoError(t, err)
	}
	got, err := store.ReadPrivateProjects(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, []string{"EMPTY", "NAMED"}, got.Projects)
}

func TestOneLostInfoAnswerLeavesAFiveSecondReadTimeToFinish(t *testing.T) {
	t.Parallel()
	cluster, admin, _ := recordsCluster(t)
	_, err := kvpublish.Update(testnats.Context(t), admin, recordsSubject+"session.ses_a", []byte(`{"v":1}`), 0)
	require.NoError(t, err)
	record := func(ctx context.Context, store *Store) (string, error) {
		got, err := store.ReadRecord(ctx, "session.ses_a")
		return string(got.Value.Data), err
	}
	index := func(ctx context.Context, store *Store) (string, error) {
		got, err := store.RecordKeys(ctx, "session")
		return strings.Join(got, " "), err
	}
	for _, row := range []struct {
		name   string
		passed int
		sent   int
		read   func(context.Context, *Store) (string, error)
		want   string
	}{
		{"before_the_value", 0, 3, record, `{"v":1}`},
		{"after_the_value", 1, 3, record, `{"v":1}`},
		{"the_index", 1, 4, index, "session.ses_a"},
	} {
		t.Run(row.name, func(t *testing.T) {
			relay := testnats.StartUnansweredRelayOn(t, cluster.URLs()[0], "$JS.API.STREAM.INFO."+recordsStream)
			store := connectedStore(t, relay.URL())
			relay.PassThenDrop(row.passed, 1)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			got, err := row.read(ctx, store)
			require.NoError(t, err)
			require.Equal(t, row.want, got)
			require.Equal(t, row.sent, relay.Sent())
		})
	}
}

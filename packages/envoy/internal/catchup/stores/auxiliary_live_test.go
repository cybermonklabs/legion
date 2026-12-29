//go:build natslive

package stores

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/topology"
)

func TestMarksUseTheSharedJudgementAndAccountForTheirReads(t *testing.T) {
	cluster, admin, _ := recordsCluster(t)
	row, err := topology.SessionMarks("marks-a")
	require.NoError(t, err)
	cluster.CreateStream(t, row.Config())
	store := connectedStore(t, cluster.URL())
	const owner = "runtime-a"
	key, err := native.CompleteKey(owner)
	require.NoError(t, err)
	complete, err := native.EncodeComplete(native.Complete{Store: "marks-a"})
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), admin, "$KV."+native.MarksBucket+"."+key, complete)
	require.NoError(t, err)
	reading, err := store.ReadMark(testnats.Context(t), owner, "ses_a")
	require.NoError(t, err)
	standing, _ := reading.Judge(marks.Owners{owner: {}})
	require.Equal(t, marks.Absent, standing)
	key, err = native.MarkKey(owner, "ses_a")
	require.NoError(t, err)
	body, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: "11111111111111111111111111111111", At: time.Unix(1798525300, 0).UTC(), Host: "host-a", Title: "suspended"})
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), admin, "$KV."+native.MarksBucket+"."+key, body)
	require.NoError(t, err)
	reading, err = store.ReadMark(testnats.Context(t), owner, "ses_a")
	require.NoError(t, err)
	standing, mark := reading.Judge(marks.Owners{owner: {}})
	require.Equal(t, marks.Stands, standing)
	require.Equal(t, "11111111111111111111111111111111", mark.ID)
	var held []Place
	for range ReadShares()[List] {
		place, err := store.places.Take(t.Context(), List)
		require.NoError(t, err)
		held = append(held, place)
	}
	_, err = store.ReadMark(testnats.Context(t), owner, "ses_a")
	require.ErrorIs(t, err, ErrNoPlace)
	for _, place := range held {
		place.Release()
	}
	_, err = store.ReadMark(testnats.Context(t), "bad owner", "ses_a")
	require.Error(t, err)
}

func TestAllSixRecordKindsUseTheirOwnConditionalRevision(t *testing.T) {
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

func TestFanoutAnswersAndProjectsKeepTheMarkIdentity(t *testing.T) {
	cluster, admin, _ := recordsCluster(t)
	cluster.CreateStream(t, nats.StreamConfig{Name: "KV_" + native.FanoutBucket, Subjects: []string{"$KV." + native.FanoutBucket + ".>"}, Storage: nats.FileStorage, Replicas: 3, Metadata: map[string]string{bus.StreamIDMetadataKey: "fanout-a"}})
	store := connectedStore(t, cluster.URL())
	const id = "11111111111111111111111111111111"
	key, err := native.MailKey("runtime-a", "ses_a")
	require.NoError(t, err)
	answer, err := native.EncodeAnswer(native.Answer{ID: id, State: native.AnswerStateNone})
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), admin, "$KV."+native.FanoutBucket+"."+key, answer)
	require.NoError(t, err)
	at, got, err := store.ReadFanoutAnswer(testnats.Context(t), "runtime-a", "ses_a")
	require.NoError(t, err)
	require.Equal(t, "fanout-a", at.Info.ID)
	require.Equal(t, id, got.ID)
	key, err = native.ProjectsKey("runtime-a", "ses_a")
	require.NoError(t, err)
	projects, err := native.EncodeProjects(native.Projects{ID: id, Projects: []string{"PRJ"}})
	require.NoError(t, err)
	_, err = kvpublish.Put(testnats.Context(t), admin, "$KV."+native.FanoutBucket+"."+key, projects)
	require.NoError(t, err)
	_, gotProjects, err := store.ReadFanoutProjects(testnats.Context(t), "runtime-a", "ses_a")
	require.NoError(t, err)
	require.Equal(t, id, gotProjects.ID)
	require.Equal(t, []string{"PRJ"}, gotProjects.Projects)
}

func TestPrivateProjectsRequireStoredConditionalWriteHeaders(t *testing.T) {
	cluster, admin, _ := recordsCluster(t)
	const stream = "KV_" + bus.PrivateProjectsBucket
	const prefix = "$KV." + bus.PrivateProjectsBucket + "."
	cluster.CreateStream(t, nats.StreamConfig{
		Name: stream, Subjects: []string{prefix + ">"}, Storage: nats.FileStorage,
		Replicas: 3, MaxMsgsPerSubject: 1,
		Metadata: map[string]string{bus.StreamIDMetadataKey: "private-a"},
	})
	store := connectedStore(t, cluster.URL())
	project, err := kvpublish.Put(testnats.Context(t), admin, prefix+"PRJ", []byte("private"))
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

	_, err = kvpublish.Put(testnats.Context(t), admin, prefix+"PRJ", []byte("private"))
	require.NoError(t, err)
	require.NoError(t, kvpublish.Remove(testnats.Context(t), admin, prefix+"PRJ"))
	got, err = store.ReadPrivateProjects(testnats.Context(t))
	require.ErrorIs(t, err, ErrPrivateProjectsProvenance)
	require.Equal(t, PrivateProjects{}, got)

	project, err = kvpublish.Put(testnats.Context(t), admin, prefix+"PRJ", []byte("private"))
	require.NoError(t, err)
	require.NoError(t, kvpublish.Delete(testnats.Context(t), admin, prefix+"PRJ", project))
	_, err = kvpublish.UpdateHeaders(testnats.Context(t), admin, prefix+bus.PrivateProjectsSyncedKey, nil, map[string][]string{"Other": {"1"}}, synced)
	require.NoError(t, err)
	got, err = store.ReadPrivateProjects(testnats.Context(t))
	require.ErrorIs(t, err, ErrPrivateProjectsProvenance)
	require.Equal(t, PrivateProjects{}, got)
}

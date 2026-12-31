package writerhold

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// archive is a stream's backup as STREAM.SNAPSHOT streamed it: its chunks, and the configuration
// and state the snapshot's answer stated, which a restore sends back as they came.
type archive struct {
	chunks [][]byte
	config json.RawMessage
	state  json.RawMessage
	ArchiveState
}

// snapshotStream backs stream up on nc, as envoy-infra buckets backup does through jsm.go: a
// STREAM.SNAPSHOT delivered to nc's own inbox, each chunk acknowledged on its reply, until the
// server's end-of-snapshot message.
func snapshotStream(t *testing.T, nc *nats.Conn, stream string) archive {
	t.Helper()
	inbox := nc.NewInbox()
	chunks, err := nc.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { _ = chunks.Unsubscribe() }()
	var answer struct {
		Config json.RawMessage `json:"config"`
		State  json.RawMessage `json:"state"`
	}
	request := map[string]any{"deliver_subject": inbox, "no_consumers": true}
	require.NoError(t, streams.Request(t.Context(), nc, fmt.Sprintf(natsserver.JSApiStreamSnapshotT, stream), request, &answer), "the snapshot of %s", stream)
	backup := archive{config: answer.Config, state: answer.State}
	var state struct {
		LastSeq  uint64 `json:"last_seq"`
		Messages uint64 `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(answer.State, &state))
	backup.ArchiveState = ArchiveState{LastSeq: state.LastSeq, Messages: state.Messages}
	for {
		chunk, err := chunks.NextMsg(30 * time.Second)
		require.NoError(t, err, "the snapshot's next chunk of %s", stream)
		if len(chunk.Data) == 0 {
			// The end of the snapshot: status 204 once a chunk with a reply was sent, and no
			// header at all when the whole archive was one short chunk; 408 or 500 is a failure.
			status := chunk.Header.Get("Status")
			require.Contains(t, []string{"", "204"}, status, "the snapshot of %s ended %s %q", stream, status, chunk.Header.Get("Description"))
			require.NotEmpty(t, backup.chunks, "the snapshot of %s sent no chunk", stream)
			return backup
		}
		backup.chunks = append(backup.chunks, chunk.Data)
		// The last chunk read short carries no reply (jetstream_api.go's streamSnapshot): only the
		// others take an acknowledgement.
		if chunk.Reply != "" {
			require.NoError(t, chunk.Respond(nil), "acknowledge a chunk of %s", stream)
		}
	}
}

// restoreStream restores stream from backup on nc, as envoy-infra buckets restore does through
// jsm.go: a STREAM.RESTORE, each chunk sent as a request to the subject its answer names, then
// the empty message that ends it, whose answer is the restored stream or the restore's error.
func restoreStream(t *testing.T, nc *nats.Conn, stream string, backup archive) {
	t.Helper()
	var answer struct {
		DeliverSubject string `json:"deliver_subject"`
	}
	request := map[string]json.RawMessage{"config": backup.config, "state": backup.state}
	require.NoError(t, streams.Request(t.Context(), nc, fmt.Sprintf(natsserver.JSApiStreamRestoreT, stream), request, &answer), "the restore of %s", stream)
	for _, chunk := range backup.chunks {
		reply, err := nc.Request(answer.DeliverSubject, chunk, 30*time.Second)
		require.NoError(t, err, "send a chunk of %s", stream)
		require.Empty(t, reply.Data, "the restore's answer to a chunk of %s", stream)
	}
	done, err := nc.Request(answer.DeliverSubject, nil, time.Minute)
	require.NoError(t, err, "end the restore of %s", stream)
	var restored struct {
		Error *jetstream.APIError `json:"error,omitempty"`
	}
	require.NoError(t, json.Unmarshal(done.Data, &restored))
	require.Nil(t, restored.Error, "the restore of %s", stream)
}

// deleteStream deletes stream on nc, a raw STREAM.DELETE.
func deleteStream(t *testing.T, nc *nats.Conn, stream string) {
	t.Helper()
	var answer struct {
		Success bool `json:"success"`
	}
	require.NoError(t, streams.Request(t.Context(), nc, fmt.Sprintf(natsserver.JSApiStreamDeleteT, stream), nil, &answer), "delete %s", stream)
	require.True(t, answer.Success, "delete %s", stream)
}

// createStream creates a stream of config on nc, a raw STREAM.CREATE, leaving out the server's own
// _nats. metadata that an info's configuration carries.
func createStream(t *testing.T, nc *nats.Conn, config jetstream.StreamConfig) {
	t.Helper()
	metadata := map[string]string{}
	for key, value := range config.Metadata {
		if !strings.HasPrefix(key, "_nats.") {
			metadata[key] = value
		}
	}
	config.Metadata = metadata
	require.NoError(t, streams.Request(t.Context(), nc, fmt.Sprintf(natsserver.JSApiStreamCreateT, config.Name), config, nil), "create %s", config.Name)
}

// TestHoldThePostcheck shows the postcheck per stream incarnation and per operation, its commands
// run under exactly natsgrant.Operator(OperatorPhaseHeld): a CAS write
// to the selection bucket whose answer is dropped, then read back from its record and so counted,
// passes on a kept stream; a recreated copied bucket passes with a new created and its own one
// write; and a restored one passes on the archive's last_seq and message count plus its one write
// after the restore, its created not compared. A V1 restore keeps the archive's created
// (stream.go:9622-9623); on nats-server 2.15.1 the snapshot is the V2 archive, whose restore sets a
// new created, and the row measures that. Control: a restore check that compares created stops the
// correct restore: on 2.15.1 the one that demands step 1's created, while one that demands a new
// created passes it here. Control: one write by another raw
// client, in each case, stops the command naming the stream. The row fails if the postcheck
// compares a restored stream's created, or stops comparing last_seq and the message count with
// what the command states.
func TestHoldThePostcheck(t *testing.T) {
	ctx := t.Context()
	selection := kvStreamPrefix + bus.SessionConsumersBucket
	interests := kvStreamPrefix + bus.InterestBucket
	roles := kvStreamPrefix + bus.RoleClaimBucket
	hub := startGrantHub(t)
	_, js, legacy := hub.admin(t)
	seedProtected(t, legacy)
	bucket := func(name string) nats.KeyValue {
		kv, err := legacy.KeyValue(name)
		require.NoError(t, err)
		return kv
	}
	selectionKV, interestsKV, rolesKV := bucket(bus.SessionConsumersBucket), bucket(bus.InterestBucket), bucket(bus.RoleClaimBucket)
	var expected uint64
	for _, key := range []string{"a", "b", "c"} {
		revision, err := selectionKV.PutString("session."+key, "v1")
		require.NoError(t, err)
		if key == "a" {
			expected = revision
		}
		_, err = interestsKV.PutString(key, "v1")
		require.NoError(t, err)
		_, err = rolesKV.PutString(key, "v1")
		require.NoError(t, err)
	}
	held := hub.operator(t, natsgrant.OperatorPhaseHeld)
	// The backup of the roles bucket, taken outside the hold, before step 1.
	backup := snapshotStream(t, held, roles)
	require.Equal(t, ArchiveState{LastSeq: 3, Messages: 3}, backup.ArchiveState)
	_, err := rolesKV.PutString("d", "after the backup")
	require.NoError(t, err)

	prepare := hub.operator(t, natsgrant.OperatorPhasePrepare)
	step1, err := ReadProtectedStreams(ctx, prepare, nil)
	require.NoError(t, err)
	interestsConfig, err := js.Stream(ctx, interests)
	require.NoError(t, err)

	// The command. A CAS write to the selection bucket whose answer is dropped: a publish with no
	// reply, so no answer comes. The command reads its record back, finds its own value at a
	// sequence after the expected one, and counts the write.
	record := "$KV." + bus.SessionConsumersBucket + ".session.a"
	require.NotZero(t, expected, "session.a's revision")
	cas := nats.NewMsg(record)
	cas.Header.Set(natsserver.JSExpectedLastSubjSeq, fmt.Sprint(expected))
	cas.Data = []byte("v2")
	require.NoError(t, held.PublishMsg(cas))
	var readBack struct {
		Message struct {
			Sequence uint64 `json:"seq"`
			Data     []byte `json:"data"`
		} `json:"message"`
	}
	testwait.Eventually(t, "the CAS write's record to read back", func() bool {
		err := streams.Request(ctx, held, fmt.Sprintf(natsserver.JSApiMsgGetT, selection), map[string]string{"last_by_subj": record}, &readBack)
		return err == nil && string(readBack.Message.Data) == "v2"
	})
	require.Greater(t, readBack.Message.Sequence, expected)
	// The interests bucket recreated with its configuration, and its barrier record written.
	deleteStream(t, held, interests)
	createStream(t, held, interestsConfig.CachedInfo().Config)
	holdBarrier(t, held, bus.InterestBucket)
	// The roles bucket restored from its backup, its reading taken right after the restore, and
	// its barrier record written.
	deleteStream(t, held, roles)
	restoreStream(t, held, roles, backup)
	restoredInfo, found, err := streams.StreamInfo(ctx, held, roles)
	require.NoError(t, err)
	require.True(t, found, "%s after its restore", roles)
	restored := ArchiveState{LastSeq: restoredInfo.State.LastSeq, Messages: restoredInfo.State.Msgs}
	holdBarrier(t, held, bus.RoleClaimBucket)

	changes := map[string]Change{
		selection: {Kind: ChangeKept, Writes: 1, Replaced: 1},
		interests: {Kind: ChangeRecreated, Writes: 1},
		roles:     {Kind: ChangeRestored, Writes: 1, Archive: backup.ArchiveState, Restored: restored},
	}
	after, err := Postcheck(ctx, held, step1, changes)
	require.NoError(t, err)
	require.NotEqual(t, readingOfStream(t, step1, interests).Created, readingOfStream(t, after, interests).Created, "the recreated bucket's created")
	// On 2.15.1 the restore gives the stream a new created: the snapshot is the V2 archive
	// (stream.go:9477), whose restore, stream_backup.go's RestoreStreamV2, sets no created time.
	// That is the control for comparing no created of a restored stream: a check demanding step
	// 1's created, as the kept check does, would stop this correct restore, and one demanding a new
	// created would stop the same restore on 2.10.29, whose V1 restore keeps the archive's.
	require.NotEqual(t, readingOfStream(t, step1, roles).Created, readingOfStream(t, after, roles).Created, "the restored bucket's created on 2.15.1")
	t.Logf("the postcheck passed: %s kept, last_seq %d; %s recreated, created %s, last_seq %d; %s restored, created %s (step 1's %s), last_seq %d, %d messages, from the archive's %+v",
		selection, readingOfStream(t, after, selection).LastSeq,
		interests, readingOfStream(t, after, interests).Created.Format(time.RFC3339Nano), readingOfStream(t, after, interests).LastSeq,
		roles, readingOfStream(t, after, roles).Created.Format(time.RFC3339Nano), readingOfStream(t, step1, roles).Created.Format(time.RFC3339Nano),
		readingOfStream(t, after, roles).LastSeq, readingOfStream(t, after, roles).Messages, backup.ArchiveState)

	// The hub removes a restored message that has passed the bucket's age: how many may be missing is
	// asked for the hub's own time. Control: a message is missing, and none has expired.
	restoredRoles, err := js.Stream(ctx, roles)
	require.NoError(t, err)
	require.NoError(t, restoredRoles.Purge(ctx, jetstream.WithPurgeSubject("$KV."+bus.RoleClaimBucket+".a")))
	for _, unexpired := range []uint64{2, 3} {
		var asked time.Time
		aged := maps.Clone(changes)
		change := aged[roles]
		change.Unexpired = func(at time.Time) uint64 {
			asked = at
			return unexpired
		}
		aged[roles] = change
		_, err := Postcheck(ctx, held, step1, aged)
		require.WithinDuration(t, time.Now(), asked, time.Minute, "the time at which the hub took its reading")
		if unexpired == 2 {
			require.NoError(t, err, "one restored message has expired and is gone")
			continue
		}
		requireRefusal(t, err, StepPostcheck, roles, "holds 3 messages")
	}

	// Control: one write by another raw client stops the command naming the stream, in each case,
	// taken in the reverse of the order the postcheck reads the streams, so each refusal is the
	// newest write's.
	for _, extra := range []struct {
		stream string
		kv     nats.KeyValue
		want   string
	}{
		{roles, rolesKV, "its 3 right after the restore plus the command's 1 writes after it is 4"},
		{interests, interestsKV, "the command states 1 writes to the stream it created"},
		{selection, selectionKV, "plus the command's 1 writes"},
	} {
		_, err := extra.kv.PutString("raw", "another client")
		require.NoError(t, err)
		_, err = Postcheck(ctx, held, step1, changes)
		requireRefusal(t, err, StepPostcheck, extra.stream, extra.want)
		t.Logf("control, one write by another raw client: %v", err)
	}
}

// TestHoldTheResidualByRawClients holds that the released grant reads only, so a raw client
// outside any hold writes nothing into a bucket: under exactly natsgrant.Operator(OperatorPhaseReleased),
// the grant refuses a raw client's direct publish onto $KV.envoy_sessions.redirect,
// and refuses its snapshot of KV_envoy_sessions with that deliver_subject too, so nothing lands in
// the bucket. The control is a released grant with the snapshot of KV_envoy_sessions added
// (oldReleasedGrant): there the same snapshot succeeds, since nats-server checks a snapshot's
// deliver subject against nothing but its own form, and its chunks land in the bucket as the record
// of key redirect. It fails when the released grant holds a snapshot again.
func TestHoldTheResidualByRawClients(t *testing.T) {
	ctx := t.Context()
	sessions := kvStreamPrefix + bus.SessionBucket
	redirect := "$KV." + bus.SessionBucket + ".redirect"
	hub := startGrantHub(t)
	admin, js, legacy := hub.admin(t)
	seedProtected(t, legacy)
	sessionsKV, err := legacy.KeyValue(bus.SessionBucket)
	require.NoError(t, err)
	_, err = sessionsKV.PutString("ses_live", "registered")
	require.NoError(t, err)
	refused := make(chan error, 8)
	released := hub.operator(t, natsgrant.OperatorPhaseReleased, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		refused <- err
	}))
	awaitRefusal := func(subject string) {
		t.Helper()
		select {
		case err := <-refused:
			require.True(t, errors.Is(err, nats.ErrPermissionViolation), "the refusal %v", err)
			require.Contains(t, err.Error(), subject)
			t.Logf("the released grant refuses %s: %v", subject, err)
		case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
			t.Fatal("the released grant did not refuse " + subject)
		}
	}

	// The grant holds no publish onto the bucket: the direct write is the server's permissions
	// violation, and no record lands.
	require.NoError(t, released.Publish(redirect, []byte("direct")))
	require.NoError(t, released.Flush())
	awaitRefusal(redirect)
	_, err = sessionsKV.Get("redirect")
	require.ErrorIs(t, err, nats.ErrKeyNotFound)

	// Nor a snapshot: the same snapshot request is the server's permissions violation, and the
	// bucket's last sequence does not move.
	stream, err := js.Stream(ctx, sessions)
	require.NoError(t, err)
	before := stream.CachedInfo().State.LastSeq
	snapshot := fmt.Sprintf(natsserver.JSApiStreamSnapshotT, sessions)
	request := map[string]any{"deliver_subject": redirect, "no_consumers": true}
	raw, err := json.Marshal(request)
	require.NoError(t, err)
	require.NoError(t, released.PublishRequest(snapshot, released.NewRespInbox(), raw))
	require.NoError(t, released.Flush())
	awaitRefusal(snapshot)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, before, info.State.LastSeq, "a snapshot under the released grant wrote into %s", sessions)
	_, err = sessionsKV.Get("redirect")
	require.ErrorIs(t, err, nats.ErrKeyNotFound)

	// The control: the old released grant's snapshot aimed at the same subject succeeds, and what
	// it sends is written into the bucket as the record of redirect: a chunk of the archive, then
	// the snapshot's empty end message. The bucket keeps one message a key, so the end replaces the
	// chunk; the admin's subscription to the subject shows the chunk's bytes, and the bucket's
	// sequence shows both were stored.
	old := hub.oldReleasedOperator(t)
	sent, err := admin.SubscribeSync(redirect)
	require.NoError(t, err)
	require.NoError(t, admin.Flush())
	var answer struct {
		Config *struct {
			Name string `json:"name"`
		} `json:"config"`
	}
	require.NoError(t, streams.Request(ctx, old, snapshot, request, &answer), "control: the old grant's snapshot with deliver_subject %s", redirect)
	require.NotNil(t, answer.Config)
	require.Equal(t, sessions, answer.Config.Name)
	var landed struct {
		Message struct {
			Sequence uint64 `json:"seq"`
			Header   []byte `json:"hdrs"`
		} `json:"message"`
	}
	chunk, err := sent.NextMsg(testwait.Bounded(t, time.Minute, time.Second))
	require.NoError(t, err, "control: the snapshot's first message onto %s", redirect)
	require.NotEmpty(t, chunk.Data, "control: the snapshot's first message onto %s is a chunk of the archive", redirect)
	testwait.Eventually(t, "the control snapshot's chunk and its end to land in "+sessions+" as the record of redirect", func() bool {
		err := streams.Request(ctx, admin, fmt.Sprintf(natsserver.JSApiMsgGetT, sessions), map[string]string{"last_by_subj": redirect}, &landed)
		return err == nil && landed.Message.Sequence >= before+2
	})
	t.Logf("control: the old released grant's snapshot with deliver_subject %s wrote a %d-byte chunk there, and %s stored the record of redirect at sequence %d (last_seq before %d)", redirect, len(chunk.Data), sessions, landed.Message.Sequence, before)
}

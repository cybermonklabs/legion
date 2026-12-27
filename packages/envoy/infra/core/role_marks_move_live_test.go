package core_test

import (
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const (
	movedMarks    = "KV_envoy_session_marks"
	marksSnapshot = "$JS.API.STREAM.SNAPSHOT." + movedMarks
	marksRestore  = "$JS.API.STREAM.RESTORE." + movedMarks
	marksDelete   = "$JS.API.STREAM.DELETE." + movedMarks
)

type storedMark struct {
	subject, value string
	sequence       uint64
}

type marksMove struct {
	source, destination *natsgo.Conn
	from, to            *rigClient
	clients             []*rigClient
}

func TestTheHeldOperatorsMoveTheMarksStore(t *testing.T) {
	t.Parallel()
	t.Run("first-hold", func(t *testing.T) {
		t.Parallel()
		h := newRigHub(t, natslayout.StepNone)
		global := adminIn("")
		hub := startRigServer(t, "layout-default", "", withStatic(t, h.text(t, natslayout.Layout{}), global))
		source := static(t, hub.url, global.name, global.seed).Conn
		marks := seedMarks(t, source)
		refuseMarksOutsideTheHold(t, h, hub, source, marks)

		h.startCallout(t, []string{hub.url}, string(natsgrant.OperatorPhaseHeld))
		from, err := service(t, hub.url, natsgrant.KindOperator, "", "")
		require.NoError(t, err)
		require.Equal(t, natslayout.SourceGlobal, hub.account(t, from.Conn))

		admin := adminIn(natslayout.JetStreamAccount)
		r := startStepRig(t, natslayout.StepFirstHold, nil, string(natsgrant.OperatorPhaseHeld), admin)
		move := marksMove{
			source:      source,
			destination: static(t, r.s.url, admin.name, admin.seed).Conn,
			from:        from,
			to:          marksOperatorIn(t, r.s, natslayout.JetStreamAccount),
			clients:     marksClients(t, r.hub, r.s),
		}
		move.copyStore(t, marks)
		move.retireSource(t, marks)
	})
	t.Run("containment", func(t *testing.T) {
		t.Parallel()
		h := newRigHub(t, natslayout.StepContainment)
		text := h.text(t, h.layout(t, nil))
		admins := map[string]*rigStatic{}
		for _, account := range []string{natslayout.JetStreamAccount, natslayout.StoreAccount, natslayout.LegacyAccount, natslayout.ClientsAccount} {
			admins[account] = everythingIn(account)
			text = withStatic(t, text, admins[account])
		}
		hub := startRigServer(t, "layout-containment", "", text)
		side := func(account string) *natsgo.Conn {
			return static(t, hub.url, admins[account].name, admins[account].seed).Conn
		}
		source := side(natslayout.JetStreamAccount)
		marks := seedMarks(t, source)
		refuseMarksOutsideTheHold(t, h, hub, source, marks)

		h.startCallout(t, []string{hub.url}, string(natsgrant.OperatorPhaseHeld))
		move := marksMove{
			source:      source,
			destination: side(natslayout.StoreAccount),
			from:        marksOperatorIn(t, hub, natslayout.JetStreamAccount),
			to:          marksOperatorIn(t, hub, natslayout.StoreAccount),
			clients:     marksClients(t, h, hub),
		}
		restore := move.copyStore(t, marks)

		unrestricted := side(natslayout.ClientsAccount)
		for _, call := range []string{marksSnapshot, marksRestore, marksDelete} {
			requireNoRespondersTo(t, unrestricted, call, marksRequest(call, unrestricted.NewInbox(), restore))
		}

		legacy := marksOperatorIn(t, hub, natslayout.LegacyAccount)
		requireMarksRefused(t, legacy, restore, marksSnapshot, marksRestore)
		legacyStore := side(natslayout.LegacyAccount)
		seedMarks(t, legacyStore)
		deleteMarks(t, legacy, legacyStore)
		requireAPIError(t, legacy.Conn, marksDelete, nil, natsserver.JSStreamNotFoundErr)
		requireMarks(t, source, marks)
		requireMarks(t, move.destination, marks)

		move.retireSource(t, marks)
	})
}

func (m marksMove) copyStore(t *testing.T, marks []storedMark) []byte {
	t.Helper()
	restore, chunks := snapshotMarks(t, m.from)
	requireMarksRefused(t, m.from, restore, marksRestore)
	for _, c := range m.clients {
		requireMarksRefused(t, c, restore, marksRestore)
	}
	require.NotContains(t, streamNames(t, m.destination), movedMarks, "a refused restore made the marks store")

	restoreMarks(t, m.to, restore, chunks, len(marks))
	requireMarks(t, m.destination, marks)
	requireMarksRefused(t, m.to, restore, marksSnapshot)
	for _, c := range m.clients {
		requireMarksRefused(t, c, restore, marksSnapshot, marksDelete)
	}
	requireMarks(t, m.source, marks)
	requireMarks(t, m.destination, marks)
	return restore
}

func (m marksMove) retireSource(t *testing.T, marks []storedMark) {
	t.Helper()
	deleteMarks(t, m.from, m.source)
	requireMarks(t, m.destination, marks)
}

func refuseMarksOutsideTheHold(t *testing.T, h *rigHub, hub *rigServer, source *natsgo.Conn, marks []storedMark) {
	t.Helper()
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
		t.Run(string(phase), func(t *testing.T) {
			callout := h.startCallout(t, []string{hub.url}, string(phase))
			defer callout.stop(t)
			operator, err := service(t, hub.url, natsgrant.KindOperator, "", "")
			require.NoError(t, err)
			requireMarksRefused(t, operator, nil, marksSnapshot, marksDelete)
			if h.auth.Layout != natslayout.StepNone {
				_, err := operatorUserIn(t, hub.url, natslayout.JetStreamAccount)
				requireAuthorizationViolation(t, err, "JETSTREAM's operator user while "+string(phase))
			}
			requireMarks(t, source, marks)
		})
	}
}

func marksOperatorIn(t *testing.T, hub *rigServer, account string) *rigClient {
	t.Helper()
	c, err := operatorUserIn(t, hub.url, account)
	require.NoError(t, err)
	require.Equal(t, account, hub.account(t, c.Conn))
	return c
}

func marksClients(t *testing.T, h *rigHub, hub *rigServer) []*rigClient {
	t.Helper()
	operator, err := service(t, hub.url, natsgrant.KindOperator, "", "")
	require.NoError(t, err)
	clients := []*rigClient{operator}
	for _, name := range []string{rigListener, rigDispatch} {
		clients = append(clients, static(t, hub.url, name, h.seeds[name]))
	}
	for _, c := range clients {
		require.Equal(t, natslayout.ClientsAccount, hub.account(t, c.Conn))
	}
	return clients
}

func seedMarks(t *testing.T, conn *natsgo.Conn) []storedMark {
	t.Helper()
	config := topology.SessionMarksFixedSettings().Config()
	config.Replicas = 1
	create, err := json.Marshal(config)
	require.NoError(t, err)
	requireAPIAnswer(t, conn, "$JS.API.STREAM.CREATE."+movedMarks, create)

	put := func(key string, value []byte, err error) storedMark {
		t.Helper()
		require.NoError(t, err)
		subject := "$KV.envoy_session_marks." + key
		return storedMark{subject: subject, value: string(value), sequence: storeOn(t, conn, subject, string(value))}
	}
	var marks []storedMark
	for i := range 24 {
		session := fmt.Sprintf("ses_move_%02d", i)
		digest := sha512.Sum512([]byte(session))
		title := hex.EncodeToString(digest[:])
		record, err := native.EncodeMarkRecord(native.MarkRecord{
			Owner: "theorem-session", Actor: "actor", BindingGeneration: 1, N: 7,
			PublicationID: title[:32], Lane: native.OwnerWakePrefix + "theorem-session",
			Source: native.MarkPosition{StreamID: "notifications-current", Seq: uint64(i) + 1}, MarkedAt: time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC),
			Title: &title, Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "fanout-current"},
		})
		marks = append(marks, put(native.MarkRecordKeyPrefix+session, record, err))
	}
	open, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: 3})
	put(native.ReconcileGenKey, open, err)
	ended, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: 3, Ended: true})
	marks = append(marks, put(native.ReconcileGenKey, ended, err))
	held, err := native.EncodeHeld(native.Held{})
	marks = append(marks, put(native.HeldKeyPrefix+"ses_move_00", held, err))
	requireMarks(t, conn, marks)
	return marks
}

func requireMarks(t *testing.T, conn *natsgo.Conn, marks []storedMark) {
	t.Helper()
	stream, err := rigJetStream(t, conn).Stream(rigContext(t), movedMarks)
	require.NoError(t, err)
	require.EqualValues(t, len(marks), stream.CachedInfo().State.Msgs, "the marks store's message count")
	for _, want := range marks {
		got, err := stream.GetLastMsgForSubject(rigContext(t), want.subject)
		require.NoError(t, err, "%s", want.subject)
		require.Equal(t, want, storedMark{subject: got.Subject, value: string(got.Data), sequence: got.Sequence})
	}
}

func marksRequest(call, deliver string, restore []byte) []byte {
	switch call {
	case marksSnapshot:
		return fmt.Appendf(nil, `{"deliver_subject":%q,"no_consumers":true,"chunk_size":1024,"window_size":1024}`, deliver)
	case marksRestore:
		return restore
	}
	return nil
}

func requireMarksRefused(t *testing.T, c *rigClient, restore []byte, calls ...string) {
	t.Helper()
	for _, call := range calls {
		requireRefusedPublish(t, c, call, c.NewInbox(), marksRequest(call, c.NewInbox(), restore))
	}
}

func snapshotMarks(t *testing.T, c *rigClient) (restore []byte, chunks [][]byte) {
	t.Helper()
	deliver := c.NewInbox()
	sub, err := c.SubscribeSync(deliver)
	require.NoError(t, err)
	defer func() { require.NoError(t, sub.Unsubscribe()) }()
	answer := requireAPIAnswer(t, c.Conn, marksSnapshot, marksRequest(marksSnapshot, deliver, nil))
	var described struct {
		Config json.RawMessage `json:"config"`
		State  json.RawMessage `json:"state"`
	}
	require.NoError(t, json.Unmarshal(answer.Data, &described), "%s", answer.Data)
	restore, err = json.Marshal(described)
	require.NoError(t, err)

	ctx := rigContext(t)
	acknowledged := 0
	for {
		chunk, err := sub.NextMsgWithContext(ctx)
		require.NoError(t, err, "the snapshot sent no end after %d chunks; the server sent: %s", len(chunks), c.errs)
		if len(chunk.Data) == 0 {
			require.Equal(t, "204", chunk.Header.Get("Status"), "the snapshot ended %q; the server sent: %s", chunk.Header.Get("Description"), c.errs)
			break
		}
		if chunk.Reply != "" {
			require.NoError(t, chunk.Respond(nil))
			acknowledged++
		}
		chunks = append(chunks, chunk.Data)
	}
	require.Greater(t, acknowledged, 1, "the snapshot needed no acknowledgement to go on")
	return restore, chunks
}

func restoreMarks(t *testing.T, c *rigClient, restore []byte, chunks [][]byte, messages int) {
	t.Helper()
	answer := requireAPIAnswer(t, c.Conn, marksRestore, restore)
	var started struct {
		DeliverSubject string `json:"deliver_subject"`
	}
	require.NoError(t, json.Unmarshal(answer.Data, &started), "%s", answer.Data)
	require.NotEmpty(t, started.DeliverSubject, "%s", answer.Data)
	for i, chunk := range chunks {
		require.Empty(t, requireAPIAnswer(t, c.Conn, started.DeliverSubject, chunk).Data, "the restore's answer to chunk %d", i)
	}
	finished := requireAPIAnswer(t, c.Conn, started.DeliverSubject, nil)
	var restored struct {
		State struct {
			Messages int `json:"messages"`
		} `json:"state"`
	}
	require.NoError(t, json.Unmarshal(finished.Data, &restored), "%s", finished.Data)
	require.Equal(t, messages, restored.State.Messages, "%s", finished.Data)
}

func deleteMarks(t *testing.T, c *rigClient, store *natsgo.Conn) {
	t.Helper()
	answer := requireAPIAnswer(t, c.Conn, marksDelete, nil)
	require.True(t, succeeded(t, answer), "%s", answer.Data)
	require.NotContains(t, streamNames(t, store), movedMarks, "the delete left the marks store")
}

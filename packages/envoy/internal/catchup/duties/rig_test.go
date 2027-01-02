//go:build natslive

package duties

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	recordsStream = "KV_" + topology.SessionRecordsBucket
	recordsPrefix = "$KV." + topology.SessionRecordsBucket + "."
	fanoutPrefix  = "$KV." + native.FanoutBucket + "."
)

type hub struct {
	cluster *testnats.Cluster
	admin   *nats.Conn
	js      nats.JetStreamContext
	conn    *nats.Conn
	store   *stores.Store
}

func startHub(t *testing.T) *hub {
	t.Helper()
	grant := natsgrant.CatchupStore()
	var subjects []any
	for _, words := range [][]string{grant.Publish, grant.PublishDeny, grant.Subscribe} {
		value, err := jsonobject.Value(words)
		require.NoError(t, err)
		subjects = append(subjects, value)
	}
	cluster := testnats.StartClusterConfig(t, 3, fmt.Sprintf("authorization { users: [{user: admin, password: admin}, {user: store, password: store, permissions: {publish: {allow: %s, deny: %s}, subscribe: {allow: %s}}}] }\nno_auth_user: admin\n", subjects...))
	h := &hub{cluster: cluster, admin: testnats.Connect(t, cluster.URL())}
	t.Cleanup(h.admin.Close)
	var err error
	h.js, err = h.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	h.create(t, topology.SessionRecords().Config(), "records-a")
	h.conn = h.connect(t, cluster.URL())
	h.store, err = stores.New(oneSet(h.conn), stores.NewPlaces(), stores.SignIn, new(bus.LeaderAsks))
	require.NoError(t, err)
	return h
}

func (h *hub) create(t *testing.T, config nats.StreamConfig, identity string) {
	t.Helper()
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
	h.cluster.CreateStream(t, config)
	h.cluster.AwaitStream(t, config.Name, strings.TrimSuffix(config.Subjects[0], ">")+"settled")
}

func (h *hub) createLists(t *testing.T) {
	t.Helper()
	files := func(name, subject string) nats.StreamConfig {
		return nats.StreamConfig{Name: name, Subjects: []string{subject}, Storage: nats.FileStorage, Replicas: 3}
	}
	h.create(t, files(bus.Stream, native.SessionListPrefix+">"), "log-a")
	h.create(t, files(native.MailboxStream, "mailbox.>"), "mail-a")
	fanout := files("KV_"+native.FanoutBucket, fanoutPrefix+">")
	fanout.MaxMsgsPerSubject = 1
	h.create(t, fanout, "fanout-a")
	h.lose(t, native.FanoutLossStoreLog, "1")
	h.lose(t, native.FanoutLossStoreMailboxes, "1")
	h.places(t, "1")
}

func (h *hub) connect(t *testing.T, url string) *nats.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, url, "", nats.UserInfo("store", "store"), nats.CustomInboxPrefix(natsgrant.CatchupStoreInbox), nats.ReconnectBufSize(-1))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func (h *hub) put(t *testing.T, subject string, body []byte) uint64 {
	t.Helper()
	ack, err := h.js.Publish(subject, body, nats.Context(testnats.Context(t)))
	require.NoError(t, err, subject)
	return ack.Sequence
}

func (h *hub) logLast(t *testing.T) uint64 {
	t.Helper()
	info, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	return info.State.LastSeq
}

func (h *hub) lose(t *testing.T, store, digit string) {
	t.Helper()
	streams := map[string]string{native.FanoutLossStoreLog: "log-a", native.FanoutLossStoreMailboxes: "mail-a"}
	key, err := native.FanoutLossKey(store)
	require.NoError(t, err)
	loss := native.FanoutLoss{Value: strings.Repeat(digit, 32), At: uint64(time.Now().UnixMilli()), StreamID: streams[store]}
	if digit != "1" {
		loss.Before, loss.Through = strings.Repeat("1", 32), h.logLast(t)
	}
	body, err := loss.Encode()
	require.NoError(t, err)
	h.put(t, fanoutPrefix+key, body)
}

func (h *hub) renews(t *testing.T, digit string, at int64) {
	t.Helper()
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	require.NoError(t, err)
	body, err := native.FanoutLoss{Value: strings.Repeat(digit, 32), At: uint64(at), StreamID: "log-a"}.Encode()
	require.NoError(t, err)
	h.put(t, fanoutPrefix+key, body)
}

func (h *hub) recovers(t *testing.T, stream, identity string, at int64) {
	t.Helper()
	info, err := h.js.StreamInfo(stream)
	require.NoError(t, err)
	info.Config.Metadata = map[string]string{
		bus.StreamIDMetadataKey: identity, "envoy_recovery.before": info.Config.Metadata[bus.StreamIDMetadataKey],
		"envoy_recovery.through": "7", "envoy_recovery.at": time.UnixMilli(at).UTC().Format(time.RFC3339Nano),
	}
	testnats.UpdateStream(t, h.js, info.Config)
}

func logName(digit string) string { return "log-a." + strings.Repeat(digit, 32) }

func placeSubject(t *testing.T, slice int) string {
	t.Helper()
	key, err := native.FanoutPlaceKey(slice)
	require.NoError(t, err)
	return fanoutPrefix + key
}

func (h *hub) place(t *testing.T, slice int, digit string) {
	t.Helper()
	place := native.FanoutPlace{LogID: logName(digit), LogSeq: h.logLast(t), Began: &native.FanoutBegan{LogID: logName(digit)}, MailboxID: "mail-a." + strings.Repeat("1", 32)}
	if place.LogSeq != 0 {
		place.LogAt = 1
	}
	body, err := place.Encode()
	require.NoError(t, err)
	h.put(t, placeSubject(t, slice), body)
}

func (h *hub) places(t *testing.T, digit string) {
	t.Helper()
	for slice := range native.FanoutSlices {
		h.place(t, slice, digit)
	}
}

func writeID(seq uint64) string { return fmt.Sprintf("%032x", seq) }

func (h *hub) list(t *testing.T, session string) uint64 {
	t.Helper()
	return h.entry(t, session, listBody, 0)
}

func (h *hub) entry(t *testing.T, session, body string, after uint64) uint64 {
	t.Helper()
	list, err := listentry.DecodeList([]byte(body))
	require.NoError(t, err)
	next := h.logLast(t) + 1
	entry := listentry.Entry{Write: writeID(next), Count: 1, Before: after, List: list}
	if after != 0 {
		entry.Count, entry.WriteBefore = 2, writeID(after)
	}
	header, encoded, err := listentry.Encode(entry)
	require.NoError(t, err)
	seq, err := kvpublish.UpdateHeaders(testnats.Context(t), h.admin, bus.Stream, native.SessionListPrefix+session, encoded, header, after)
	require.NoError(t, err)
	require.Equal(t, next, seq)
	return seq
}

func (h *hub) logWith(t *testing.T, change func(config *nats.StreamConfig)) {
	t.Helper()
	info, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	change(&info.Config)
	_, err = h.js.UpdateStream(&info.Config)
	require.NoError(t, err)
}

const listBody = `{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"topics":["notifications.github.>"],"list_id":"list-a","rests_on":null,"taken_off":{},"left_out":0,"sign_in":true}`

func (h *hub) row(t *testing.T, session string, seq uint64) {
	t.Helper()
	h.rowWith(t, session, seq, writeID(seq))
}

func (h *hub) rowWith(t *testing.T, session string, seq uint64, write string) {
	t.Helper()
	key, err := native.FanoutRowKey(topology.FanoutSliceOf(session), session)
	require.NoError(t, err)
	body, err := native.FanoutRow{LogID: logName("1"), List: &native.FanoutListEntry{LogSeq: seq, WriteID: write, FirstSeq: seq, StoredAt: 1, LogID: logName("1"), RecordsID: "records-a"}}.Encode()
	require.NoError(t, err)
	h.put(t, fanoutPrefix+key, body)
}

func (h *hub) fansOut(t *testing.T, through uint64) uint64 {
	t.Helper()
	last := h.logLast(t)
	for seq := through + 1; seq <= last; seq++ {
		message, err := h.js.GetMsg(bus.Stream, seq)
		require.NoError(t, err)
		entry, err := listentry.Decode(message.Header, message.Data)
		require.NoError(t, err)
		session := strings.TrimPrefix(message.Subject, native.SessionListPrefix)
		h.rowWith(t, session, seq, entry.Write)
		h.place(t, topology.FanoutSliceOf(session), "1")
	}
	return last
}

func (h *hub) lasts(t *testing.T) map[string]uint64 {
	t.Helper()
	lasts := make(map[string]uint64)
	for _, stream := range []string{bus.Stream, recordsStream} {
		info, err := h.js.StreamInfo(stream)
		require.NoError(t, err)
		lasts[stream] = info.State.LastSeq
	}
	return lasts
}

func (h *hub) drops(t *testing.T, through map[string]uint64) {
	t.Helper()
	for stream, seq := range through {
		require.NoError(t, h.js.PurgeStream(stream, &nats.StreamPurgeRequest{Sequence: seq + 1}))
	}
}

func (h *hub) copyList(t *testing.T, session string, seq uint64, wanted *stores.WholeWanted) time.Time {
	t.Helper()
	return h.copyWith(t, session, seq, listBody, stores.ListCopy{WholeWanted: wanted})
}

func (h *hub) copyWith(t *testing.T, session string, seq uint64, list string, copied stores.ListCopy) time.Time {
	t.Helper()
	copied.RecordsID, copied.LogID = "records-a", logName("1")
	copied.Newest = &stores.FinishedList{Seq: seq, FirstSeq: seq, Write: writeID(seq), FirstWrite: writeID(seq), Count: 1, List: json.RawMessage(list)}
	body, err := stores.EncodeListCopy(copied)
	require.NoError(t, err)
	h.put(t, recordsPrefix+"list."+session, body)
	stored, err := h.js.GetLastMsg(recordsStream, recordsPrefix+"list."+session)
	require.NoError(t, err)
	return stored.Time
}

func (h *hub) follow(t *testing.T, session string, wanted *stores.WholeWanted) time.Time {
	t.Helper()
	seq := h.list(t, session)
	h.row(t, session, seq)
	return h.copyList(t, session, seq, wanted)
}

func (h *hub) duty(t *testing.T, name string) (stores.Record, stores.Duty) {
	t.Helper()
	at, duty, err := h.store.ReadDuty(testnats.Context(t), name)
	require.NoError(t, err)
	return at, duty
}

type replica struct {
	clock    *clocktest.Fake
	logs     *logtest.Buffer
	settings Settings
	ran      testwait.Stream[string]

	stepped time.Duration

	mu    sync.Mutex
	conn  *nats.Conn
	turns []bool
	opens []int
}

func (h *hub) replica(t *testing.T, digit string) *replica {
	t.Helper()
	return replicaOn(h.connect(t, h.cluster.URL()), digit)
}

func oneSet(conn *nats.Conn) stores.Conns { return stores.Conns{Log: conn, Native: conn} }

func replicaOn(conn *nats.Conn, digit string) *replica {
	r := &replica{clock: clocktest.New(time.Now()), logs: &logtest.Buffer{}, conn: conn}
	r.settings = Settings{
		Clock: r.clock, Logger: slog.New(slog.NewTextHandler(r.logs, nil)), Places: stores.NewPlaces(), Holder: strings.Repeat(digit, 32),
		Hold: func() (stores.Conns, func()) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return oneSet(r.conn), func() {}
		},
		Holds: func(_ string, held bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.turns = append(r.turns, held)
		},
		Ran: r.ran.Add,
		Open: func(sessions int) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.opens = append(r.opens, sessions)
		},
		Unread: func(string, error) {},
	}
	return r
}

func (r *replica) opened() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.opens...)
}

func (r *replica) lastOpen(t *testing.T) int {
	t.Helper()
	opens := r.opened()
	require.NotEmpty(t, opens, "nobody was told how many sessions are open")
	return opens[len(opens)-1]
}

func (r *replica) keeper() *lists.Keeper {
	return lists.NewKeeper(lists.Settings{Clock: r.clock, Found: func(lists.Case, string) {}, Done: func(lists.Did) {}})
}

func (r *replica) signIn(conn *nats.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conn = conn
}

func (r *replica) held() []bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]bool(nil), r.turns...)
}

func (r *replica) start(t *testing.T, what string, call func(ctx context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		call(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, what+" to return once its context has ended", done)
	})
}

type working struct {
	ctx  context.Context
	held *Held
}

func (r *replica) keep(t *testing.T, name string) (started <-chan working, ended <-chan error) {
	t.Helper()
	starts, ends := make(chan working, 8), make(chan error, 8)
	r.start(t, "Keep", func(ctx context.Context) {
		Keep(ctx, r.settings, name, func(ctx context.Context, _ func() (*stores.Store, error), held *Held) error {
			starts <- working{ctx, held}
			<-ctx.Done()
			ends <- context.Cause(ctx)
			return nil
		})
	})
	return starts, ends
}

func (r *replica) looks(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.clock.Advance(2 * time.Second)
		r.rests(t, 2*time.Second)
	}
}

func (r *replica) rests(t *testing.T, d time.Duration) {
	t.Helper()
	r.clock.AwaitArmedAt(t, "the replica to wait for "+d.String(), r.clock.Now().Add(d-r.stepped))
}

func (r *replica) step(d time.Duration) {
	r.stepped += d
	r.clock.StepWall(d)
}

func (r *replica) writes(t *testing.T) {
	t.Helper()
	r.clock.Advance(5 * time.Second)
	r.rests(t, 8*time.Second)
	r.rests(t, 5*time.Second)
}

func (r *replica) take(t *testing.T, name string) *Held {
	t.Helper()
	held, sent := r.settings.take(testnats.Context(t), name)
	require.NotNil(t, held)
	held.end = func(err error) { t.Errorf("the duty %s ended: %v", name, err) }
	held.expires = r.clock.AfterFunc(sent.Add(8*time.Second).Sub(r.clock.Now()), func() {})
	return held
}

func (h *hub) open() (*stores.Store, error) { return h.store, nil }

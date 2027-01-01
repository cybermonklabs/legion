//go:build natslive

package lists

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	recordsSubject = "$KV." + topology.SessionRecordsBucket + "."
	fanoutSubject  = "$KV." + native.FanoutBucket + "."
	dayMS          = int64(24 * time.Hour / time.Millisecond)
)

type rig struct {
	t       *testing.T
	cluster *testnats.Cluster
	admin   *nats.Conn
	js      nats.JetStreamContext
	clock   *clocktest.Fake
	log     nats.StreamConfig
	losses  map[string]native.FanoutLoss
	strides testnats.Strides
	service
}

type service struct {
	*Keeper
	conn  *nats.Conn
	store *stores.Store
	heard *heard
}

type heard struct {
	mu     sync.Mutex
	cases  []Case
	did    []Did
	wanted int
}

func (h *heard) take() (cases []Case, did []Did, wanted int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cases, did, wanted = h.cases, h.did, h.wanted
	h.cases, h.did, h.wanted = nil, nil, 0
	return cases, did, wanted
}

func newRig(t *testing.T) *rig {
	t.Helper()
	grant := natsgrant.CatchupStore()
	allow, err := jsonobject.Value(grant.Publish)
	require.NoError(t, err)
	deny, err := jsonobject.Value(grant.PublishDeny)
	require.NoError(t, err)
	subscribe, err := jsonobject.Value(grant.Subscribe)
	require.NoError(t, err)
	r := &rig{t: t, clock: clocktest.New(time.Now()), losses: make(map[string]native.FanoutLoss)}
	r.cluster = testnats.StartClusterConfig(t, 3, fmt.Sprintf("authorization { users: [{user: admin, password: admin}, {user: store, password: store, permissions: {publish: {allow: %s, deny: %s}, subscribe: {allow: %s}}}] }\nno_auth_user: admin\n", allow, deny, subscribe))
	r.admin = testnats.Connect(t, r.cluster.URL())
	t.Cleanup(r.admin.Close)
	r.js, err = r.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	r.log = nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Replicas: 3, Metadata: map[string]string{bus.StreamIDMetadataKey: "log-a"}}
	records := topology.SessionRecords().Config()
	records.Metadata = map[string]string{bus.StreamIDMetadataKey: "records-a"}
	r.stream(records)
	r.stream(nats.StreamConfig{Name: native.MailboxStream, Subjects: []string{"mailbox.>"}, Storage: nats.FileStorage, Replicas: 3, Metadata: map[string]string{bus.StreamIDMetadataKey: "mail-a"}})
	r.stream(nats.StreamConfig{Name: "KV_" + native.FanoutBucket, Subjects: []string{fanoutSubject + ">"}, Storage: nats.FileStorage, Replicas: 3, MaxMsgsPerSubject: 1, Metadata: map[string]string{bus.StreamIDMetadataKey: "fanout-a"}})
	r.stream(r.log)
	r.draws(native.FanoutLossStoreLog, native.FanoutLoss{Value: hex32("a1"), At: uint64(time.Now().UnixMilli()), StreamID: "log-a"})
	r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: hex32("b1"), At: uint64(time.Now().UnixMilli()), StreamID: "mail-a"})
	r.places(0)
	r.service = r.replica(r.cluster.URL())
	r.compared()
	r.clock.Set(time.Now())
	return r
}

func hex32(end string) string { return strings.Repeat("0", 32-len(end)) + end }

func (r *rig) ctx() context.Context { return testnats.Context(r.t) }

func (r *rig) short() context.Context {
	ctx, cancel := context.WithTimeout(r.t.Context(), 4*time.Second)
	r.t.Cleanup(cancel)
	return ctx
}

func (r *rig) stream(config nats.StreamConfig) {
	r.t.Helper()
	subject := strings.TrimSuffix(config.Subjects[0], ">") + "settled"
	testwait.Until(r.t, "each member to forget the last stream of "+subject, func() ([]string, bool) {
		without := r.cluster.WithoutInterest(subject)
		return without, len(without) == len(r.cluster.Servers)
	})
	r.cluster.CreateStream(r.t, config)
	r.cluster.AwaitStream(r.t, config.Name, subject)
}

func (r *rig) replica(url string) service {
	r.t.Helper()
	conn, err := testnats.AwaitConnectSeed(r.t, url, "", nats.UserInfo("store", "store"), nats.CustomInboxPrefix(natsgrant.CatchupStoreInbox), nats.ReconnectBufSize(-1))
	require.NoError(r.t, err)
	r.t.Cleanup(conn.Close)
	store, err := stores.New(stores.Conns{Log: conn, Native: conn}, stores.NewPlaces(), stores.SignIn, new(bus.LeaderAsks))
	require.NoError(r.t, err)
	h := new(heard)
	return service{store: store, heard: h, Keeper: NewKeeper(Settings{
		Clock:  r.clock,
		Found:  func(c Case, _ string) { h.mu.Lock(); h.cases = append(h.cases, c); h.mu.Unlock() },
		Done:   func(d Did) { h.mu.Lock(); h.did = append(h.did, d); h.mu.Unlock() },
		Wanted: func(string) { h.mu.Lock(); h.wanted++; h.mu.Unlock() },
	}), conn: conn}
}

func (r *rig) livesByItsClock() {
	r.t.Helper()
	relay := testnats.StartUnansweredRelayOn(r.t, r.cluster.URLs()[0], "unused")
	relay.ShiftAllTimes(r.strides.At)
	r.service = r.replica(relay.URL())
}

func (r *rig) passes(d time.Duration) {
	r.clock.Advance(d)
	now := testwait.Now()
	r.strides.Take(now, r.clock.Now().Sub(now))
}

func (r *rig) losing(subject string, pass int) service {
	r.t.Helper()
	relay := testnats.StartUnansweredRelayOn(r.t, r.cluster.URLs()[0], subject)
	s := r.replica(relay.URL())
	relay.PassThenDrop(pass, 1000)
	return s
}

func (r *rig) put(subject string, body []byte) uint64 {
	r.t.Helper()
	ack, err := r.js.Publish(subject, body, nats.Context(r.ctx()))
	require.NoError(r.t, err)
	return ack.Sequence
}

func (r *rig) logID() string {
	return r.log.Metadata[bus.StreamIDMetadataKey] + "." + r.losses[native.FanoutLossStoreLog].Value
}

func (r *rig) mailID() string {
	return r.losses[native.FanoutLossStoreMailboxes].StreamID + "." + r.losses[native.FanoutLossStoreMailboxes].Value
}

func (r *rig) draws(store string, loss native.FanoutLoss) {
	r.t.Helper()
	r.losses[store] = loss
	key, err := native.FanoutLossKey(store)
	require.NoError(r.t, err)
	body, err := loss.Encode()
	require.NoError(r.t, err)
	r.put(fanoutSubject+key, body)
}

func (r *rig) places(seq uint64) {
	r.t.Helper()
	place := native.FanoutPlace{LogID: r.logID(), LogSeq: seq, Began: &native.FanoutBegan{LogID: r.logID()}, MailboxID: r.mailID()}
	if seq != 0 {
		place.LogAt = time.Now().UnixNano()
	}
	body, err := place.Encode()
	require.NoError(r.t, err)
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		require.NoError(r.t, err)
		r.put(fanoutSubject+key, body)
	}
}

func (r *rig) row(session string, seq uint64, write string) {
	r.t.Helper()
	row := native.FanoutRow{LogID: r.logID()}
	if seq != 0 {
		row.List = &native.FanoutListEntry{LogSeq: seq, WriteID: write, FirstSeq: seq, StoredAt: time.Now().UnixNano(), LogID: r.logID(), RecordsID: "records-a"}
	}
	body, err := row.Encode()
	require.NoError(r.t, err)
	key, err := native.FanoutRowKey(topology.FanoutSliceOf(session), session)
	require.NoError(r.t, err)
	r.put(fanoutSubject+key, body)
}

type logged struct {
	listentry.Entry
	seq uint64
}

func (r *rig) entries(session string) []logged {
	r.t.Helper()
	var out []logged
	info, err := r.js.StreamInfo(bus.Stream)
	require.NoError(r.t, err)
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		message, err := r.js.GetMsg(bus.Stream, seq)
		if err != nil || message.Subject != native.SessionListPrefix+session {
			continue
		}
		entry, err := listentry.Decode(message.Header, message.Data)
		require.NoError(r.t, err)
		out = append(out, logged{entry, seq})
	}
	return out
}

func (r *rig) last() uint64 {
	r.t.Helper()
	info, err := r.js.StreamInfo(bus.Stream)
	require.NoError(r.t, err)
	return info.State.LastSeq
}

func (r *rig) reads(sessions ...string) {
	r.t.Helper()
	for _, session := range sessions {
		if entries := r.entries(session); len(entries) != 0 {
			last := entries[len(entries)-1]
			r.row(session, last.seq, last.Write)
		}
	}
	r.places(r.last())
}

func (r *rig) others(n int) {
	r.t.Helper()
	for range n {
		r.put("notifications.other", []byte("{}"))
	}
}

func (r *rig) loses(through uint64, identity, value string) {
	r.t.Helper()
	var kept []*nats.RawStreamMsg
	for seq := uint64(1); seq <= through; seq++ {
		message, err := r.js.GetMsg(bus.Stream, seq)
		require.NoError(r.t, err)
		kept = append(kept, message)
	}
	require.NoError(r.t, r.js.DeleteStream(bus.Stream))
	before := r.log.Metadata[bus.StreamIDMetadataKey]
	if identity != before {
		r.log.Metadata = map[string]string{bus.StreamIDMetadataKey: identity, "envoy_recovery.before": before, "envoy_recovery.through": fmt.Sprint(through)}
	}
	r.stream(r.log)
	for _, message := range kept {
		_, err := r.js.PublishMsg(&nats.Msg{Subject: message.Subject, Data: message.Data, Header: stripped(message.Header)})
		require.NoError(r.t, err)
	}
	if identity != before {
		r.draws(native.FanoutLossStoreLog, native.FanoutLoss{Value: value, Before: r.losses[native.FanoutLossStoreLog].Value, Through: through, At: uint64(time.Now().Add(-time.Hour).UnixMilli()), StreamID: identity})
	}
}

func stripped(header nats.Header) nats.Header {
	out := make(nats.Header)
	for name, values := range header {
		if !strings.HasPrefix(name, "Nats-") {
			out[name] = values
		}
	}
	return out
}

func list(topics ...string) listentry.List {
	return listentry.List{ContextID: strings.Repeat("c", 64), Scope: json.RawMessage(`{}`), Topics: topics, ListID: "list-a", TakenOff: map[string][]string{}, SignIn: true}
}

func ownEnd() listentry.List {
	end := list()
	end.Topics, end.SignIn, end.Ended = []string{}, false, "session"
	return end
}

func (r *rig) stores(session string, topics ...string) State {
	r.t.Helper()
	at, err := r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
	require.NoError(r.t, err)
	at, err = r.Write(r.ctx(), r.store, at, Next{List: list(topics...), Kind: "list", Why: Change})
	require.NoError(r.t, err)
	return at
}

func (r *rig) copyOf(session string) (stores.Record, stores.ListCopy) {
	r.t.Helper()
	at, value, err := r.store.ReadListCopy(r.ctx(), session)
	require.NoError(r.t, err)
	return at, value
}

func (r *rig) loggedAt(session string) int64 {
	r.t.Helper()
	at, _ := r.copyOf(session)
	stored, err := stores.DecodeListCopy(at.Value.Data)
	require.NoError(r.t, err)
	return stored.Newest.LoggedAt
}

func (r *rig) takenAt(seq uint64) int64 {
	r.t.Helper()
	entry, err := r.js.GetMsg(bus.Stream, seq)
	require.NoError(r.t, err)
	return entry.Time.UnixMilli()
}

func (r *rig) limit(messages int64) {
	r.t.Helper()
	config := r.log
	config.MaxMsgs, config.Discard = messages, nats.DiscardNew
	_, err := r.js.UpdateStream(&config)
	require.NoError(r.t, err)
}

func (r *rig) recordOf(session string) (stores.Record, stores.Session, []stores.StoredGap) {
	r.t.Helper()
	at, value, err := r.store.ReadSession(r.ctx(), session)
	require.NoError(r.t, err)
	gaps, err := stores.DecodeGaps(value.Gaps)
	require.NoError(r.t, err)
	return at, value, gaps
}

func (r *rig) confirms(session string) {
	r.t.Helper()
	at, record, _ := r.recordOf(session)
	record.Gaps = nil
	delete(record.Fields, "gaps")
	got, err := r.store.WriteSession(r.ctx(), time.Second, at, record, false)
	require.NoError(r.t, err)
	require.Equal(r.t, stores.Stored, got.Operation)
}

func (r *rig) compared(open ...string) {
	r.t.Helper()
	now, first := r.present()
	r.duty(now, first, open...)
}

func (r *rig) uncopied(open ...string) {
	r.t.Helper()
	now, first := r.present()
	r.says(stores.Duty{UncopiedFor: r.encoded(now), FirstSeen: r.encoded(first), Open: open})
}

func (r *rig) present() (now, first stores.Compared) {
	r.t.Helper()
	now = stores.Compared{LogID: r.logID(), RecordsID: "records-a"}
	first = now
	first.LogLast = r.last()
	return now, first
}

func (r *rig) duty(done, first stores.Compared, open ...string) {
	r.t.Helper()
	r.says(stores.Duty{DoneFor: r.encoded(done), FirstSeen: r.encoded(first), Open: open})
}

func (r *rig) encoded(of stores.Compared) json.RawMessage {
	r.t.Helper()
	if of.LogID == "" {
		return nil
	}
	raw, err := stores.EncodeCompared(of)
	require.NoError(r.t, err)
	return raw
}

func (r *rig) says(duty stores.Duty) {
	r.t.Helper()
	duty.Holder, duty.Since = hex32("d1"), 1
	body, err := stores.EncodeDuty(duty)
	require.NoError(r.t, err)
	r.put(recordsSubject+"duty.lists", body)
}

func requireAgain(t *testing.T, err error) *TryAgain {
	t.Helper()
	var again *TryAgain
	require.ErrorAs(t, err, &again)
	return again
}

func position(at State) *mailrules.LogPosition {
	return &mailrules.LogPosition{LogID: at.Newest.LogID, LogSeq: at.Newest.Number}
}

func aListCounts(at State) bool {
	return mailrules.ClassifyListBase(mailrules.ListBaseFacts{LogID: at.Log.Name, Finished: at.Newest, WholeWanted: at.Mark}).Status != "no_list"
}

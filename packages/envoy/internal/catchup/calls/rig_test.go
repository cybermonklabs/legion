//go:build natslive

package calls

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/topics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	recordsBucket = "$KV." + topology.SessionRecordsBucket + "."
	lossValue     = "0123456789abcdef0123456789abcdef"
	recordsID     = "records-a"
	fanoutID      = "fanout-a"
	logIdentity   = "log-a." + lossValue
	mailIdentity  = "mail-a." + lossValue
)

type rig struct {
	t       *testing.T
	cluster *testnats.Cluster
	admin   *nats.Conn
	js      nats.JetStreamContext
	clock   *clocktest.Fake
	*replica

	listClock *clocktest.Fake
	replicas  []*replica

	moving sync.Mutex
	ahead  time.Duration
	heard  map[string]attendance
}

type replica struct {
	rig   *rig
	conn  stores.Conns
	store *stores.Store
	calls *Calls

	mu    sync.Mutex
	found []lists.Case
}

func startRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	grant := natsgrant.CatchupStore()
	var rules [3]string
	for i, subjects := range [][]string{grant.Publish, grant.PublishDeny, grant.Subscribe} {
		text, err := jsonobject.Value(subjects)
		require.NoError(t, err)
		rules[i] = string(text)
	}
	cluster := testnats.StartClusterConfig(t, 3, fmt.Sprintf("authorization { users: [{user: admin, password: admin}, {user: store, password: store, permissions: {publish: {allow: %s, deny: %s}, subscribe: {allow: %s}}}] }\nno_auth_user: admin\n", rules[0], rules[1], rules[2]))
	r := &rig{t: t, cluster: cluster, clock: clocktest.New(testwait.Now()), listClock: clocktest.New(testwait.Now())}
	r.connects()
	r.createStream(recordsConfig(recordsID))
	r.createStream(streamOf(bus.Stream, "notifications.>", "log-a"))
	r.createStream(streamOf(native.MailboxStream, "mailbox.>", "mail-a"))
	r.createBucket(native.FanoutBucket, fanoutID)
	r.createBucket(bus.PrivateProjectsBucket, "private-a")
	r.createBucket(native.TransfersBucket, "transfers-a")
	r.loses(native.FanoutLossStoreLog, native.FanoutLoss{Value: lossValue, At: 1, StreamID: "log-a"})
	r.loses(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: lossValue, At: 1, StreamID: "mail-a"})
	r.fanoutPasses(0)
	r.replica = r.startReplica(cluster.URL())
	r.saysCompared()
	return r
}

func (r *rig) connects() {
	r.t.Helper()
	r.admin = testnats.Connect(r.t, r.cluster.URL())
	r.t.Cleanup(r.admin.Close)
	js, err := r.admin.JetStream(testnats.MaxWait(r.t))
	require.NoError(r.t, err)
	r.js = js
}

func (r *rig) damages(text []byte) {
	r.t.Helper()
	last := r.lastNumber()
	for _, server := range r.cluster.Servers {
		r.cluster.AwaitStreamStored(r.t, "$G", bus.Stream, len(r.cluster.Servers), last)
		server.FlipStored(r.t, bus.Stream, text)
		r.cluster.AwaitReady(r.t)
	}
	r.connects()
	for stream := range r.js.StreamNames() {
		r.cluster.AwaitAgreedStreamLeader(r.t, stream)
	}
	r.replicas = nil
	r.replica = r.startReplica(r.cluster.URL())
}

func recordsConfig(identity string) nats.StreamConfig {
	config := topology.SessionRecords().Config()
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
	return config
}

func streamOf(name, subjects, identity string) nats.StreamConfig {
	return nats.StreamConfig{Name: name, Subjects: []string{subjects}, Storage: nats.FileStorage, Replicas: 3, Metadata: map[string]string{bus.StreamIDMetadataKey: identity}}
}

func (r *rig) createBucket(bucket, identity string) {
	r.t.Helper()
	config := streamOf("KV_"+bucket, "$KV."+bucket+".>", identity)
	config.MaxMsgsPerSubject = 1
	r.createStream(config)
}

func (r *rig) createStream(config nats.StreamConfig) {
	r.t.Helper()
	subject := strings.TrimSuffix(config.Subjects[0], ">") + "settled"
	testwait.Until(r.t, "each member to forget the last stream of "+subject, func() ([]string, bool) {
		without := r.cluster.WithoutInterest(subject)
		return without, len(without) == len(r.cluster.Servers)
	})
	r.cluster.CreateStream(r.t, config)
	r.cluster.AwaitStream(r.t, config.Name, subject)
}

func (r *rig) startReplica(url string) *replica {
	r.t.Helper()
	conn, err := testnats.AwaitConnectSeed(r.t, url, "", nats.UserInfo("store", "store"), nats.CustomInboxPrefix(natsgrant.CatchupStoreInbox), nats.ReconnectBufSize(-1))
	require.NoError(r.t, err)
	r.t.Cleanup(conn.Close)
	p := &replica{rig: r, conn: stores.Conns{Log: conn, Native: conn}}
	places := stores.NewPlaces()
	p.store, err = stores.New(p.conn, places, stores.Duties, new(bus.LeaderAsks))
	require.NoError(r.t, err)
	note := func(c lists.Case, _ string) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.found = append(p.found, c)
	}
	keeper := lists.NewKeeper(lists.Settings{Clock: r.clock, Found: note, Done: func(lists.Did) {}})
	private := topics.NewPrivate(slog.New(slog.DiscardHandler))
	r.t.Cleanup(private.Follow(p.conn, r.listClock))
	private.List(testnats.Context(r.t), p.conn)
	r.replicas = append(r.replicas, p)
	p.calls = New(Settings{Clock: r.clock, Places: places, Keeper: keeper, Private: private, MayFollow: []string{topics.EveryTopic}, Found: note, Seen: r.seen})
	return p
}

func (r *rig) moved(session string, move native.Transfer) {
	r.t.Helper()
	move.SessionID = session
	r.putMove(session, move)
}

func (r *rig) putMove(session string, move native.Transfer) {
	r.t.Helper()
	body, err := native.EncodeTransfer(move)
	require.NoError(r.t, err)
	r.put(moveOfSession(r.t, session), body)
}

func (r *rig) spoilsTheMove(session string) {
	r.t.Helper()
	r.put(moveOfSession(r.t, session), []byte("{}"))
}

func moveOfSession(t *testing.T, session string) string {
	t.Helper()
	subject, err := native.TransferKeySubject(session)
	require.NoError(t, err)
	return subject
}

func (r *rig) put(subject string, value []byte) uint64 {
	r.t.Helper()
	ack, err := r.js.Publish(subject, value, nats.Context(testnats.Context(r.t)))
	require.NoError(r.t, err, subject)
	return ack.Sequence
}

func (r *rig) putFanout(key string, keyErr error, encode func() ([]byte, error)) {
	r.t.Helper()
	require.NoError(r.t, keyErr)
	body, err := encode()
	require.NoError(r.t, err)
	r.put("$KV."+native.FanoutBucket+"."+key, body)
}

func (r *rig) loses(store string, value native.FanoutLoss) {
	r.t.Helper()
	key, err := native.FanoutLossKey(store)
	r.putFanout(key, err, value.Encode)
}

func (r *rig) putPlace(slice int, seq uint64) {
	r.t.Helper()
	place := native.FanoutPlace{LogID: logIdentity, LogSeq: seq, Began: &native.FanoutBegan{LogID: logIdentity}, MailboxID: mailIdentity}
	if seq != 0 {
		place.LogAt = testwait.Now().UnixNano()
	}
	key, err := native.FanoutPlaceKey(slice)
	r.putFanout(key, err, place.Encode)
}

func (r *rig) fanoutPasses(seq uint64) {
	r.t.Helper()
	for slice := range native.FanoutSlices {
		r.putPlace(slice, seq)
	}
}

func (r *rig) lastNumber() uint64 {
	r.t.Helper()
	info, err := r.js.StreamInfo(bus.Stream)
	require.NoError(r.t, err)
	return info.State.LastSeq
}

func (r *rig) putBrokenHeader(subject, body string) uint64 {
	r.t.Helper()
	before := r.lastNumber()
	testnats.PublishHeaderBlock(r.t, r.cluster.URLs()[0], "", subject, []byte("NATS/1.0\r\nName value\r\n\r\n"), []byte(body))
	testwait.Eventually(r.t, "the message is stored", func() bool { return r.lastNumber() > before })
	return before + 1
}

func (r *rig) saysCompared() {
	r.t.Helper()
	present := r.presentStores()
	r.changeDuty(func(duty *stores.Duty) { duty.DoneFor, duty.FirstSeen = present, present })
}

func (r *rig) presentStores() json.RawMessage {
	r.t.Helper()
	present, err := stores.EncodeCompared(stores.Compared{LogID: logIdentity, RecordsID: recordsID})
	require.NoError(r.t, err)
	return present
}

func (r *rig) changeDuty(change func(*stores.Duty)) {
	r.t.Helper()
	ctx := testnats.Context(r.t)
	at, duty, err := r.store.ReadDuty(ctx, "lists")
	require.NoError(r.t, err)
	duty.Holder, duty.Since = strings.Repeat("0", 32), 1
	change(&duty)
	written, err := r.store.WriteDuty(ctx, time.Second, at, duty, false)
	require.NoError(r.t, err)
	require.Equal(r.t, stores.Stored, written.Operation)
}

func (r *rig) putRow(session string, row native.FanoutRow) {
	r.t.Helper()
	key, err := native.FanoutRowKey(topology.FanoutSliceOf(session), session)
	r.putFanout(key, err, row.Encode)
}

func copied(seq, change uint64) native.FanoutRow {
	return native.FanoutRow{
		LogID: logIdentity, Copy: seq, Change: change, MailboxID: mailIdentity, MessageID: strings.Repeat("a", 64),
		StoredAt: 1, LogSeq: 1, LogTime: 1, Steps: []uint64{0},
	}
}

func (r *rig) fanoutReads(session string, row native.FanoutRow) {
	r.t.Helper()
	seq, entry := r.entry(session)
	row.LogID = logIdentity
	row.List = &native.FanoutListEntry{LogSeq: seq, WriteID: entry.Write, FirstSeq: seq, WriteBefore: entry.WriteBefore, StoredAt: 1, LogID: logIdentity, RecordsID: recordsID}
	if entry.List.FirstSeq != nil {
		row.List.FirstSeq = *entry.List.FirstSeq
	}
	r.putRow(session, row)
	r.putPlace(topology.FanoutSliceOf(session), r.lastNumber())
}

func (r *rig) plant(session string, list listentry.List) uint64 {
	r.t.Helper()
	entry := listentry.Entry{Write: newID(), Count: 1, List: list}
	before := r.copy(session).Newest
	if before != nil {
		entry.Count, entry.Before, entry.WriteBefore = before.Count+1, before.Seq, before.Write
	}
	header, body, err := listentry.Encode(entry)
	require.NoError(r.t, err)
	ack, err := r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	require.NoError(r.t, err)
	finished := &stores.FinishedList{Seq: ack.Sequence, FirstSeq: ack.Sequence, Write: entry.Write, FirstWrite: cmp.Or(list.FirstWrite, entry.Write), Count: entry.Count, List: body}
	if list.FirstSeq != nil {
		finished.FirstSeq = *list.FirstSeq
	}
	r.changeCopy(session, func(copied *stores.ListCopy) {
		*copied = stores.ListCopy{RecordsID: recordsID, LogID: logIdentity, Newest: finished, Before: before}
	})
	return ack.Sequence
}

func (r *rig) handover(session, to string, cameBy uint64) listentry.List {
	r.t.Helper()
	list := listentry.List{
		ContextID: callerOf(r.t, session, fullScope).ContextID, Scope: textOf(r.t, fullScope),
		ListID: newID(), Topics: []string{ownTopic}, TakenOff: map[string][]string{},
		Handover: &listentry.HandoverTo{To: to, Since: 1, OfList: 1, OfWrite: ownWrite},
	}
	if cameBy != 0 {
		list.CameBy = &cameBy
	}
	return list
}

func (r *rig) entry(session string) (uint64, listentry.Entry) {
	r.t.Helper()
	message, err := r.js.GetLastMsg(bus.Stream, native.SessionListPrefix+session)
	require.NoError(r.t, err)
	entry, err := listentry.Decode(message.Header, message.Data)
	require.NoError(r.t, err)
	return message.Sequence, entry
}

func (r *rig) hasEntry(session string) bool {
	r.t.Helper()
	_, err := r.js.GetLastMsg(bus.Stream, native.SessionListPrefix+session)
	if err != nil {
		require.ErrorIs(r.t, err, nats.ErrMsgNotFound)
	}
	return err == nil
}

func (r *rig) record(session string) stores.Session {
	r.t.Helper()
	_, record, err := r.store.ReadSession(testnats.Context(r.t), session)
	require.NoError(r.t, err)
	return record
}

func (r *rig) replaced(session string) stores.Replaced {
	r.t.Helper()
	_, replaced, err := r.store.ReadReplaced(testnats.Context(r.t), session)
	require.NoError(r.t, err)
	return replaced
}

func (r *rig) changeRecord(session string, change func(*stores.Session)) {
	r.t.Helper()
	ctx := testnats.Context(r.t)
	at, record, err := r.store.ReadSession(ctx, session)
	require.NoError(r.t, err)
	if at.Value.Data == nil {
		record.MailboxID, record.LogID, record.RecordsID, record.FanoutID = mailIdentity, logIdentity, recordsID, fanoutID
	}
	record.Leaving = nil
	change(&record)
	written, err := r.store.WriteSession(ctx, time.Second, at, record, false)
	require.NoError(r.t, err)
	require.Equal(r.t, stores.Stored, written.Operation)
}

func (r *rig) copy(session string) stores.ListCopy {
	r.t.Helper()
	_, copied, err := r.store.ReadListCopy(testnats.Context(r.t), session)
	require.NoError(r.t, err)
	return copied
}

func (r *rig) changeCopy(session string, change func(*stores.ListCopy)) {
	r.t.Helper()
	ctx := testnats.Context(r.t)
	at, copied, err := r.store.ReadListCopy(ctx, session)
	require.NoError(r.t, err)
	change(&copied)
	written, err := r.store.WriteListCopy(ctx, time.Second, at, copied, false)
	require.NoError(r.t, err)
	require.Equal(r.t, stores.Stored, written.Operation)
}

func (r *rig) beginsToWrite(session string, list *native.SessionList, why lists.Why) {
	r.t.Helper()
	r.changeCopy(session, func(copied *stores.ListCopy) {
		copied.Writing = &stores.WritingList{
			LogID: logIdentity, Write: ownWrite, Count: 2, After: list.ListSeq, WriteBefore: list.Write, Why: string(why), Above: list.ListSeq,
			Since: r.clock.Now().UnixMilli(), List: copied.Newest.List,
		}
	})
}

func (r *rig) beginsToLead(session string, list listentry.List, landed bool) {
	r.t.Helper()
	finished := r.copy(session).Newest
	entry := listentry.Entry{Write: newID(), Count: finished.Count + 1, Before: finished.Seq, WriteBefore: finished.Write, List: list}
	header, body, err := listentry.Encode(entry)
	require.NoError(r.t, err)
	r.changeCopy(session, func(copied *stores.ListCopy) {
		copied.Writing = &stores.WritingList{
			LogID: logIdentity, Write: entry.Write, Count: entry.Count, After: finished.Seq, WriteBefore: finished.Write, Why: string(lists.Change),
			Above: finished.Seq, Since: r.clock.Now().Add(30 * time.Second).UnixMilli(), List: body,
		}
	})
	if landed {
		_, err = r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
		require.NoError(r.t, err)
	}
}

func (r *rig) leadsNowhere(session string) listentry.List {
	r.t.Helper()
	list := r.handover(session, "", 0)
	list.Handover = nil
	return list
}

func (r *rig) gaps(session string) []stores.StoredGap {
	r.t.Helper()
	gaps, err := stores.DecodeGaps(r.record(session).Gaps)
	require.NoError(r.t, err)
	return gaps
}

func (r *rig) fill(n int) {
	r.t.Helper()
	for range n {
		r.put("notifications.github.acme.web.push", []byte("{}"))
	}
}

func (r *rig) listsPrivate(projects ...string) {
	r.t.Helper()
	for _, project := range projects {
		r.put("$KV."+bus.PrivateProjectsBucket+"."+project, []byte("123 committed"))
	}
	synced := "$KV." + bus.PrivateProjectsBucket + "." + bus.PrivateProjectsSyncedKey
	_, err := kvpublish.Update(testnats.Context(r.t), r.admin, synced, []byte("2026-12-30T00:00:00Z"), testnats.LastSequence(r.t, r.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey))
	require.NoError(r.t, err)
	r.awaitPrivate("the list to be whole", func(list visible.PrivateList) bool {
		return list.State == visible.ListWhole && !slices.ContainsFunc(projects, func(project string) bool { return !slices.Contains(list.Projects, project) })
	})
}

func (r *rig) unfinishesList() {
	r.t.Helper()
	synced := "$KV." + bus.PrivateProjectsBucket + "." + bus.PrivateProjectsSyncedKey
	require.NoError(r.t, kvpublish.Delete(testnats.Context(r.t), r.admin, synced, testnats.LastSequence(r.t, r.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)))
	r.awaitPrivate("the list without synced", func(list visible.PrivateList) bool { return list.State == visible.ListPartial })
}

func (r *rig) awaitPrivate(what string, shows func(visible.PrivateList) bool) {
	r.t.Helper()
	ctx := testnats.Context(r.t)
	for _, p := range r.replicas {
		tries := 0
		testwait.Until(r.t, what, func() (visible.PrivateList, bool) {
			list := p.calls.settings.Private.List(ctx, p.conn)
			if shows(list) {
				return list, true
			}
			if tries++; tries <= 3 || tries%100 == 0 {
				r.listClock.Advance(time.Second)
			}
			return list, false
		})
	}
}

func (r *rig) advance(d time.Duration) {
	r.moving.Lock()
	defer r.moving.Unlock()
	r.ahead += d
	r.clock.Set(testwait.Now().Add(r.ahead))
}

func (r *rig) context() context.Context {
	r.advance(0)
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	r.t.Cleanup(cancel)
	return ctx
}

func (p *replica) takesEachRead(of stores.Kind) {
	p.rig.t.Helper()
	p.takes(stores.ReadShares()[of], of, p.calls.settings.Places.Take)
}

func (p *replica) takes(places int, of stores.Kind, take func(context.Context, stores.Kind) (stores.Place, error)) {
	p.rig.t.Helper()
	ctx := p.rig.context()
	for range places {
		held, err := take(ctx, of)
		require.NoError(p.rig.t, err)
		p.rig.t.Cleanup(held.Release)
	}
}

func noPresence(context.Context) error { return nil }

func callerOf(t *testing.T, session string, scope native.CanonicalScope) Caller {
	t.Helper()
	id, err := native.ContextID(session, scope.Authority())
	require.NoError(t, err)
	return Caller{Session: session, ContextID: id, Scope: scope}
}

func (p *replica) try(session string, request native.SessionListRequest) (native.SessionListResult, error) {
	p.rig.t.Helper()
	return p.tryAs(session, fullScope, request)
}

func (p *replica) tryAs(session string, scope native.CanonicalScope, request native.SessionListRequest) (native.SessionListResult, error) {
	p.rig.t.Helper()
	ctx := p.rig.context()
	if request.Start {
		waiting, stop := p.rig.clock.WithTimeout(ctx, lists.SignInWait)
		defer stop()
		awaitGroup, err := p.calls.Queue(waiting, p.conn, session)
		if awaitGroup != nil {
			err = awaitGroup(waiting)
		}
		if err != nil {
			return native.SessionListResult{}, err
		}
	}
	return p.calls.List(ctx, p.conn, callerOf(p.rig.t, session, scope), request, noPresence)
}

func (p *replica) ask(session, status string, request native.SessionListRequest) native.SessionListResult {
	p.rig.t.Helper()
	got, err := p.try(session, request)
	require.NoError(p.rig.t, err)
	require.Equal(p.rig.t, status, got.Status)
	return got
}

func (p *replica) refuses(session string, request native.SessionListRequest) *lists.TryAgain {
	p.rig.t.Helper()
	_, err := p.try(session, request)
	var again *lists.TryAgain
	require.ErrorAs(p.rig.t, err, &again)
	return again
}

func startOn(base *native.SessionListBase) native.SessionListRequest {
	return native.SessionListRequest{Start: true, Base: base, PathChange: new(uint64(0))}
}

func wholeAfter(none native.SessionListResult, base *native.SessionListBase, topics ...string) native.SessionListRequest {
	request := startOn(base)
	request.Whole, request.Add, request.LastWrite, request.CameBy = true, topics, none.LastWrite, none.CameBy
	return request
}

func (p *replica) signIn(session string, topics ...string) *native.SessionList {
	p.rig.t.Helper()
	none := p.ask(session, native.SessionListStatusNoList, startOn(nil))
	request := wholeAfter(none, nil, topics...)
	request.NewSession = true
	return p.ask(session, native.SessionListStatusStored, request).List
}

func (p *replica) stands(session string) native.HeartbeatMail {
	p.rig.t.Helper()
	mail, read, err := p.calls.MailStands(p.rig.context(), p.conn, session)
	require.NoError(p.rig.t, err)
	require.NoError(p.rig.t, p.calls.FollowUp(p.rig.context(), p.conn, read))
	return mail
}

func (p *replica) renews(session string) uint64 {
	p.rig.t.Helper()
	ctx := p.rig.context()
	renewed, err := p.calls.settings.Keeper.Renew(ctx, p.store, session, func(context.Context, string) (lists.Attendance, error) {
		return lists.Attendance{Present: true, Last: p.rig.clock.Now()}, nil
	}, true)
	require.NoError(p.rig.t, err)
	require.NotEmpty(p.rig.t, renewed.Did)
	seq, _ := p.rig.entry(session)
	return seq
}

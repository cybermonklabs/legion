//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/duties"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/topics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/rolecaller"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	ownTopic    = "notifications.dispatch.issue.ALPHA.>"
	otherTopic  = "notifications.dispatch.issue.ALPHA-7.>"
	thirdTopic  = "notifications.dispatch.issue.ALPHA-8.>"
	publicTopic = "notifications.dispatch.issue.BETA.>"

	recordsStream = "KV_" + topology.SessionRecordsBucket
	fanoutStream  = "KV_" + native.FanoutBucket

	writerHas = 5 * time.Second
)

var fullScope = native.CanonicalScope{
	Scope: native.RoleScopePublic, Projects: []string{"ALPHA"}, Owner: "legion", OnBehalfOf: "person:alex@example.com", BindingGeneration: 1,
}

type mailHub struct {
	*hub
	log     *hub
	t       *testing.T
	members []*natsgo.Conn
	ids     map[string]string
	losses  map[string]native.FanoutLoss
	rows    map[string]native.FanoutRow
	clocks  []*clocktest.Fake
	box     *mailboxes

	fanoutDraws bool
}

func startMailHub(t *testing.T, sessions ...string) *mailHub {
	t.Helper()
	return startMailHubWith(t, natsgrant.CatchupStore(), nil, sessions...)
}

func startMailHubWith(t *testing.T, store natsgrant.Permissions, users []string, sessions ...string) *mailHub {
	t.Helper()
	t.Parallel()
	return mailHubOn(t, startHubFor(t, mailUsers(store, users, sessions...)))
}

func mailUsers(store natsgrant.Permissions, users []string, sessions ...string) string {
	for _, session := range sessions {
		users = append(users, userEntry(session, "session", mailGrant(session)))
	}
	return usersText(natsgrant.CatchupAnswer(), store, users...)
}

func mailHubOn(t *testing.T, started *hub) *mailHub {
	t.Helper()
	return mailHubOver(t, started, started)
}

func mailHubOver(t *testing.T, log, mail *hub) *mailHub {
	t.Helper()
	h := newMailHub(t, log, mail)
	mailStores(t, log, mail)
	for store, stream := range lossStores {
		h.losses[store] = native.FanoutLoss{Value: lossValue, At: 1, StreamID: h.ids[stream]}
	}
	h.compared()
	return h
}

func newMailHub(t *testing.T, log, mail *hub) *mailHub {
	t.Helper()
	h := &mailHub{
		hub: mail, log: log, t: t,
		ids:    map[string]string{bus.Stream: "log-a", native.MailboxStream: "mail-a", recordsStream: recordsID, fanoutStream: fanoutID},
		losses: map[string]native.FanoutLoss{}, rows: map[string]native.FanoutRow{}, box: &mailboxes{kept: map[string][]boxed{}},
	}
	for _, url := range h.store.URLs() {
		h.members = append(h.members, testnats.Connect(t, url))
	}
	return h
}

func (h *mailHub) staysOn(i int) {
	h.t.Helper()
	if h.log == h.hub {
		h.hub = hubOf(h.t, h.store, h.members[i])
		h.log = h.hub
	} else {
		h.hub = hubWithoutPresences(h.t, h.store, h.members[i])
	}
	h.url = h.store.URLs()[i]
}

var lossStores = map[string]string{native.FanoutLossStoreLog: bus.Stream, native.FanoutLossStoreMailboxes: native.MailboxStream}

var servedVerbs = []string{
	native.HeartbeatVerb, native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse,
	native.SessionCallVerbRead,
}

func mailGrant(session string) natsgrant.Permissions {
	grant := natsgrant.Permissions{Subscribe: []string{native.SessionInboxPrefix + session + ".*." + native.CatchupReplyToken + ".>"}}
	for _, verb := range servedVerbs {
		grant.Publish = append(grant.Publish, native.CatchupPrefix+verb+".session."+session+".*")
	}
	return grant
}

func (h *mailHub) logName() string {
	loss := h.losses[native.FanoutLossStoreLog]
	return loss.StreamID + "." + loss.Value
}

func (h *mailHub) mailName() string {
	loss := h.losses[native.FanoutLossStoreMailboxes]
	return loss.StreamID + "." + loss.Value
}

func (h *mailHub) compared() {
	h.t.Helper()
	done, err := stores.EncodeCompared(stores.Compared{LogID: h.logName(), RecordsID: h.ids[recordsStream]})
	require.NoError(h.t, err)
	body, err := stores.EncodeDuty(stores.Duty{Holder: newRequestID(), Since: 1, DoneFor: done, FirstSeen: done})
	require.NoError(h.t, err)
	h.put(h.t, recordsKey+"duty.lists", body)
}

type runsAs struct {
	url         string
	logURL      string
	mayFollow   []string
	sourceCheck bool
	duties      bool
	noOldMail   bool
	prepare     func(*catchup.Service)
	old         chains.Old
	ahead       time.Duration
	unready     bool
	oneClock    bool
}

func (h *mailHub) run(with runsAs) *replica {
	t := h.t
	t.Helper()
	c := clocktest.Held()
	for _, earlier := range h.clocks {
		with.ahead = max(with.ahead, earlier.Now().Sub(c.Now()))
	}
	c.Advance(with.ahead)
	h.clocks = append(h.clocks, c)
	r := &replica{clock: c, list: clocktest.Held(), waits: &waits{Fake: c, open: map[*wait]time.Time{}}, logs: &logtest.Buffer{}, token: tokenFile(t, serviceToken), ended: make(chan error, 1)}
	r.waits.limitBy(clock.Real())
	if with.mayFollow == nil {
		with.mayFollow = []string{topics.EveryTopic}
	}
	settings := catchup.Values{NATSURLs: strings.Split(cmp.Or(with.url, h.url), ","), TokenFile: r.token, SourceCheck: with.sourceCheck, OldMailBytes: benchOldMailBytes}
	if h.log != h.hub {
		settings.NATSURLs, settings.NativeNATSURLs = strings.Split(cmp.Or(with.logURL, h.log.url), ","), settings.NATSURLs
	}
	if with.noOldMail {
		settings.OldMailBytes = 0
	}
	r.service = catchup.NewFollowing(settings, slog.New(slog.NewJSONHandler(r.logs, nil)), r.waits, with.mayFollow)
	if !with.oneClock {
		r.service.ListPrivateBy(r.list)
	}
	r.service.EndsBy(func() (time.Duration, error) { return natsgrant.MailLoginLife, nil })
	if with.old != nil {
		r.service.ReadOldBy(with.old, with.mayFollow)
	}
	if !with.duties {
		r.service.KeepDutiesBy(func(ctx context.Context, _ duties.Settings, _ string, _ duties.Work) { <-ctx.Done() })
	}
	if with.prepare != nil {
		with.prepare(r.service)
	}
	ctx, end := context.WithCancel(context.Background())
	r.end = end
	go func() { r.ended <- r.service.Run(ctx) }()
	stop := make(chan struct{})
	var ticks sync.WaitGroup
	ticks.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				c.Advance(0)
				r.list.Advance(0)
			}
		}
	})
	t.Cleanup(func() {
		end()
		testwait.ReceiveInCleanup(t, "the replica to end", r.ended)
		close(stop)
		ticks.Wait()
		if t.Failed() {
			t.Logf("the replica's log:\n%s", r.logs)
		}
	})
	if !with.unready {
		r.awaitReady(t, http.StatusOK)
	}
	h.awaitCallsHeard()
	return r
}

func (h *mailHub) awaitCallsHeard() {
	h.t.Helper()
	for _, verb := range servedVerbs {
		subject, err := native.SessionServiceSubject(verb, "ses_any", sessionContext)
		require.NoError(h.t, err)
		h.store.AwaitInterest(h.t, subject)
	}
}

func (r *replica) knowsList(t *testing.T, state visible.ListState, projects ...string) {
	t.Helper()
	r.list.Advance(time.Second)
	testwait.Until(t, "the replica to know the list of private projects", func() (visible.PrivateList, bool) {
		list := r.service.PrivateList(testnats.Context(t))
		return list, list.State == state && slices.Equal(list.Projects, projects)
	})
}

func (r *replica) keepsItsLogins(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(r.token, []byte(tokenThatEnds(r.clock.Now())), 0o600))
}

func (r *replica) renewsItsLogins(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(r.token, []byte(serviceToken), 0o600))
}

type mailSession struct {
	h       *mailHub
	id      string
	conn    *natsgo.Conn
	scope   native.CanonicalScope
	context string
	inbox   *inbox
}

type inbox struct {
	mu      sync.Mutex
	waiting map[string]chan []byte
}

func (i *inbox) await(id string) <-chan []byte {
	i.mu.Lock()
	defer i.mu.Unlock()
	answer := make(chan []byte, 1)
	i.waiting[id] = answer
	return answer
}

func (i *inbox) receive(msg *natsgo.Msg) {
	i.mu.Lock()
	defer i.mu.Unlock()
	id := msg.Subject[strings.LastIndexByte(msg.Subject, '.')+1:]
	if waiting := i.waiting[id]; waiting != nil {
		delete(i.waiting, id)
		waiting <- msg.Data
	}
}

func (h *mailHub) session(id string) *mailSession {
	h.t.Helper()
	return h.login(id).of(id)
}

type login struct {
	h     *mailHub
	conn  *natsgo.Conn
	inbox *inbox
}

const everyone = "*"

func (h *mailHub) login(user string) *login {
	t := h.t
	t.Helper()
	l := &login{h, connectAs(t, h.url, natsgo.UserInfo(user, "session")), &inbox{waiting: map[string]chan []byte{}}}
	replies := native.SessionInboxPrefix + user + ".*." + native.CatchupReplyToken + ".*"
	_, err := l.conn.Subscribe(replies, l.inbox.receive)
	require.NoError(t, err)
	require.NoError(t, l.conn.FlushWithContext(testnats.Context(t)))
	h.store.AwaitInterest(t, strings.ReplaceAll(replies, "*", "any"))
	return l
}

func (l *login) of(id string) *mailSession {
	l.h.t.Helper()
	return mailSession{h: l.h, id: id, conn: l.conn, inbox: l.inbox}.with(fullScope)
}

func (s mailSession) with(scope native.CanonicalScope) *mailSession {
	t := s.h.t
	t.Helper()
	var err error
	s.scope = scope
	s.context, err = native.ContextID(s.id, scope.Authority())
	require.NoError(t, err)
	return &s
}

type listed = native.SessionCallAnswer[native.SessionListResult]

func (s *mailSession) sends(request native.SessionListRequest, stated native.CanonicalScope) (id string, answered <-chan []byte) {
	t := s.h.t
	t.Helper()
	request.RequestID = cmp.Or(request.RequestID, newRequestID())
	if request.Start && request.Presence == nil {
		record := presenceOf(sessionID(s.id), "instance-"+s.id)
		request.Presence = &record
	}
	body, err := native.EncodeSessionListRequest(request)
	require.NoError(t, err)
	return request.RequestID, s.publishes(native.SessionCallVerbList, request.RequestID, body, stated)
}

func (s *mailSession) publishes(verb, id string, body []byte, stated native.CanonicalScope) (answered <-chan []byte) {
	t := s.h.t
	t.Helper()
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &stated})
	require.NoError(t, err)
	subject, err := native.SessionServiceSubject(verb, s.id, s.context)
	require.NoError(t, err)
	answered = s.inbox.await(id)
	require.NoError(t, s.conn.PublishMsg(&natsgo.Msg{Subject: subject, Data: body, Header: natsgo.Header{rolecaller.AuthorityHeader: {string(authority)}}}))
	return answered
}

func (s *mailSession) reads(id string, body []byte) listed {
	s.h.t.Helper()
	got, err := native.DecodeSessionListAnswer(body)
	require.NoError(s.h.t, err)
	require.Equal(s.h.t, id, got.RequestID)
	return got
}

func (s *mailSession) send(request native.SessionListRequest, stated native.CanonicalScope) (answer func() listed) {
	s.h.t.Helper()
	id, answered := s.sends(request, stated)
	return func() listed {
		s.h.t.Helper()
		return s.reads(id, testwait.Receive(s.h.t, "the answer to a list of "+s.id, answered))
	}
}

func (s *mailSession) sendsUntilHeld(what string, held *testnats.Withheld, request native.SessionListRequest, r *replica) (answer func() listed) {
	t := s.h.t
	t.Helper()
	id, answered := s.sends(request, s.scope)
	return testwait.Until(t, what, func() (func() listed, bool) {
		select {
		case <-held.Held():
			return func() listed {
				t.Helper()
				return s.reads(id, testwait.Receive(t, "the answer to a list of "+s.id, answered))
			}, true
		case body := <-answered:
			got := s.reads(id, body)
			require.NotNil(t, got.Refusal, "%s has an answer without the write: %+v", s.id, got.Result)
			r.clock.Advance(time.Second)
			id, answered = s.sends(request, s.scope)
		default:
		}
		return nil, false
	})
}

func (h *mailHub) stopsBefore(held *testnats.Withheld, r *replica, answer func() listed) {
	h.t.Helper()
	require.NoError(h.t, r.stop(h.t))
	held.Drop()
	require.NotNil(h.t, answer().Refusal)
}

func (s *mailSession) call(request native.SessionListRequest) listed {
	s.h.t.Helper()
	return s.send(request, s.scope)()
}

func (s *mailSession) ask(status string, request native.SessionListRequest) native.SessionListResult {
	s.h.t.Helper()
	got := s.call(request)
	require.Nil(s.h.t, got.Refusal, "%+v", got.Refusal)
	require.Equal(s.h.t, status, got.Result.Status)
	return *got.Result
}

func (s *mailSession) waits(request native.SessionListRequest) native.SessionCallRefusal {
	s.h.t.Helper()
	got := s.call(request)
	require.NotNil(s.h.t, got.Refusal, "%+v", got.Result)
	require.Equal(s.h.t, native.SessionCallRefusalUnavailable, got.Refusal.Code)
	return *got.Refusal
}

func (s *mailSession) insists(status string, request native.SessionListRequest, replicas ...*replica) native.SessionListResult {
	s.h.t.Helper()
	got := s.rests(request, replicas...)
	require.Equal(s.h.t, status, got.Status)
	return got
}

func (s *mailSession) rests(request native.SessionListRequest, replicas ...*replica) native.SessionListResult {
	s.h.t.Helper()
	return testwait.Until(s.h.t, s.id+" to have another answer than \"try again\"", func() (native.SessionListResult, bool) {
		got := s.call(request)
		if got.Refusal == nil {
			return *got.Result, true
		}
		for _, r := range replicas {
			r.clock.Advance(time.Second)
		}
		return native.SessionListResult{}, false
	})
}

func startOn(base *native.SessionListBase) native.SessionListRequest {
	return native.SessionListRequest{Start: true, Base: base, PathChange: new(uint64(0))}
}

func wholeAfter(none native.SessionListResult, base *native.SessionListBase, topics ...string) native.SessionListRequest {
	request := startOn(base)
	request.Whole, request.Add, request.LastWrite, request.CameBy = true, topics, none.LastWrite, none.CameBy
	return request
}

func follows(base *native.SessionListBase, topics ...string) native.SessionListRequest {
	return native.SessionListRequest{Base: base, Add: topics}
}

func leaves(base *native.SessionListBase, topics ...string) native.SessionListRequest {
	return native.SessionListRequest{Base: base, Remove: topics}
}

func (s *mailSession) signIn(topics ...string) *native.SessionList {
	s.h.t.Helper()
	request := wholeAfter(s.ask(native.SessionListStatusNoList, startOn(nil)), nil, topics...)
	request.NewSession = true
	return s.ask(native.SessionListStatusStored, request).List
}

func (s *mailSession) beats(mail native.HeartbeatMailRequest) native.HeartbeatMail {
	s.h.t.Helper()
	return s.sendBeat(mail)()
}

func (s *mailSession) sendBeat(mail native.HeartbeatMailRequest) (answer func() native.HeartbeatMail) {
	t := s.h.t
	t.Helper()
	record := presenceOf(sessionID(s.id), "instance-"+s.id)
	id := newRequestID()
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &record, Mail: &mail})
	require.NoError(t, err)
	answered := s.sendBeatWith(id, body)
	return func() native.HeartbeatMail {
		t.Helper()
		answer := answered()
		require.Equal(t, native.HeartbeatPresenceStands, answer.Presence, "%+v", answer.Refusal)
		require.NotNil(t, answer.Mail)
		return *answer.Mail
	}
}

func (s *mailSession) beatsWith(id string, body []byte) native.HeartbeatAnswer {
	s.h.t.Helper()
	return s.sendBeatWith(id, body)()
}

func (s *mailSession) sendBeatWith(id string, body []byte) (answer func() native.HeartbeatAnswer) {
	t := s.h.t
	t.Helper()
	subject, err := native.SessionServiceSubject(native.HeartbeatVerb, s.id, s.context)
	require.NoError(t, err)
	answered := s.inbox.await(id)
	require.NoError(t, s.conn.Publish(subject, body))
	return func() native.HeartbeatAnswer {
		t.Helper()
		answer, err := native.DecodeHeartbeatAnswer(testwait.Receive(t, "the answer to a heartbeat of "+s.id, answered))
		require.NoError(t, err)
		return answer
	}
}

func (s *mailSession) posts() (id string, answer <-chan []byte) {
	t := s.h.t
	t.Helper()
	id = newRequestID()
	record := presenceOf(sessionID(s.id), "instance-"+s.id)
	record.Title = id
	body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &record, Mail: &native.HeartbeatMailRequest{}})
	require.NoError(t, err)
	subject, err := native.SessionServiceSubject(native.HeartbeatVerb, s.id, s.context)
	require.NoError(t, err)
	answer = s.inbox.await(id)
	require.NoError(t, s.conn.Publish(subject, body))
	return id, answer
}

func (s *mailSession) stands() native.HeartbeatMail {
	s.h.t.Helper()
	asked := time.Now()
	mail := s.beats(native.HeartbeatMailRequest{})
	took := time.Since(asked)
	answer, err := json.Marshal(mail)
	require.NoError(s.h.t, err)
	require.Equal(s.h.t, native.HeartbeatMailStateKnown, mail.State, "the answer after %s: %s", took, answer)
	return mail
}

func (s *mailSession) comesToStand(replicas ...*replica) native.HeartbeatMail {
	s.h.t.Helper()
	return testwait.Until(s.h.t, "the mail of "+s.id+" to be known", func() (native.HeartbeatMail, bool) {
		mail := s.beats(native.HeartbeatMailRequest{})
		if mail.State == native.HeartbeatMailStateKnown {
			return mail, true
		}
		for _, r := range replicas {
			r.clock.Advance(time.Second)
		}
		return mail, false
	})
}

func (h *mailHub) lastNumber() uint64 {
	h.t.Helper()
	info, err := h.log.stored.StreamInfo(bus.Stream)
	require.NoError(h.t, err)
	return info.State.LastSeq
}

func (h *mailHub) storedAt(number uint64) time.Time {
	h.t.Helper()
	message, err := h.stored.GetMsg(bus.Stream, number)
	require.NoError(h.t, err)
	return message.Time
}

func (h *mailHub) says(subject string) uint64 {
	h.t.Helper()
	ack, err := h.log.stored.Publish(subject, []byte("{}"))
	require.NoError(h.t, err)
	return ack.Sequence
}

type logged struct {
	listentry.Entry
	seq uint64
}

func (h *mailHub) entries(session string) (entries []logged) {
	h.t.Helper()
	messages, err := testnats.StoredMessages(h.log.stored, bus.Stream)
	require.NoError(h.t, err)
	for _, message := range messages {
		if message.Subject != native.SessionListPrefix+session {
			continue
		}
		entry, err := listentry.Decode(message.Header, message.Data)
		require.NoError(h.t, err)
		entries = append(entries, logged{entry, message.Sequence})
	}
	return entries
}

func (h *mailHub) lastEntry(session string) logged {
	h.t.Helper()
	entries := h.entries(session)
	require.NotEmpty(h.t, entries)
	return entries[len(entries)-1]
}

func (h *mailHub) delivers(session string) (copies []uint64) {
	h.t.Helper()
	messages, err := testnats.StoredMessages(h.log.stored, bus.Stream)
	require.NoError(h.t, err)
	var topics []string
	for _, message := range messages {
		if message.Subject == native.SessionListPrefix+session {
			entry, err := listentry.Decode(message.Header, message.Data)
			require.NoError(h.t, err)
			topics = nil
			if entry.Kind() == listentry.OwnList {
				topics = entry.List.Topics
			}
			continue
		}
		for _, topic := range topics {
			if contracts.FilterCovers(topic, message.Subject) {
				copies = append(copies, message.Sequence)
				break
			}
		}
	}
	return copies
}

func (h *mailHub) fanoutReads(sessions ...string) {
	h.t.Helper()
	read := h.lastNumber()
	for _, session := range sessions {
		row := h.rows[session]
		row.LogID, row.List = h.logName(), nil
		entries := slices.DeleteFunc(h.entries(session), func(entry logged) bool { return entry.seq > read })
		if len(entries) != 0 {
			last := entries[len(entries)-1]
			row.List = &native.FanoutListEntry{
				LogSeq: last.seq, WriteID: last.Write, FirstSeq: last.seq, WriteBefore: last.WriteBefore, StoredAt: 1,
				LogID: h.logName(), RecordsID: h.ids[recordsStream],
			}
			if last.List.FirstSeq != nil {
				row.List.FirstSeq = *last.List.FirstSeq
			}
		}
		h.putRow(session, row)
	}
	h.fanoutPasses(read)
}

func (h *mailHub) putRow(session string, row native.FanoutRow) {
	h.t.Helper()
	h.rows[session] = row
	h.putFanout(h.t, rowKey(h.t, session), row.Encode)
}

func (h *mailHub) fanoutPassesAll() {
	h.t.Helper()
	h.fanoutPasses(h.lastNumber())
}

func (h *mailHub) fanoutPasses(number uint64) {
	h.t.Helper()
	place := native.FanoutPlace{LogID: h.logName(), LogSeq: number, Began: &native.FanoutBegan{LogID: h.logName()}, MailboxID: h.mailName()}
	if place.LogSeq != 0 {
		place.LogAt = 1
	}
	for slice := range native.FanoutSlices {
		h.putFanout(h.t, placeKey(h.t, slice), place.Encode)
	}
}

func (h *mailHub) copies(session string, seq, change uint64) {
	h.t.Helper()
	row := h.rows[session]
	row.Change = change
	row.LogID, row.Copy, row.MailboxID, row.MessageID = h.logName(), seq, h.mailName(), strings.Repeat("a", 64)
	row.StoredAt, row.LogSeq, row.LogTime, row.Steps = 1, 1, 1, []uint64{0}
	h.putRow(session, row)
}

func (h *mailHub) value(key string) []byte {
	h.t.Helper()
	message, err := h.stored.GetLastMsg(recordsStream, recordsKey+key)
	if err != nil {
		require.ErrorIs(h.t, err, natsgo.ErrMsgNotFound)
		return nil
	}
	return message.Data
}

func (h *mailHub) copyOf(session string) stores.ListCopy {
	h.t.Helper()
	body := h.value("list." + session)
	if body == nil {
		return stores.ListCopy{}
	}
	copied, err := stores.DecodeListCopy(body)
	require.NoError(h.t, err)
	return copied
}

func (h *mailHub) recordOf(session string) stores.Session {
	h.t.Helper()
	body := h.value("session." + session)
	if body == nil {
		return stores.Session{MailboxID: h.mailName(), LogID: h.logName(), RecordsID: h.ids[recordsStream], FanoutID: h.ids[fanoutStream]}
	}
	record, err := stores.DecodeSession(body)
	require.NoError(h.t, err)
	return record
}

func (h *mailHub) changeRecord(session string, change func(*stores.Session)) {
	h.t.Helper()
	record := h.recordOf(session)
	change(&record)
	body, err := stores.EncodeSession(record)
	require.NoError(h.t, err)
	h.put(h.t, recordsKey+"session."+session, body)
}

func (h *mailHub) gaps(session string) []stores.StoredGap {
	h.t.Helper()
	gaps, err := stores.DecodeGaps(h.recordOf(session).Gaps)
	require.NoError(h.t, err)
	return gaps
}

func (h *mailHub) fillsGaps(session string) {
	h.t.Helper()
	full := make([]stores.StoredGap, native.SessionMailPageMaxGaps)
	for i := range full {
		full[i] = stores.StoredGap{ID: newRequestID(), Kind: native.SessionMailGapKindLost, Session: session, MailboxID: "mail-" + strconv.Itoa(i), Since: 1, Noted: true}
	}
	gaps, err := stores.EncodeGaps(full)
	require.NoError(h.t, err)
	h.changeRecord(session, func(record *stores.Session) { record.Gaps = gaps })
}

func (h *mailHub) plants(session string, list listentry.List) {
	h.t.Helper()
	copied := h.copyOf(session)
	before := copied.Newest
	entry := listentry.Entry{Write: newRequestID(), Count: before.Count + 1, Before: before.Seq, WriteBefore: before.Write, List: list}
	header, body, err := listentry.Encode(entry)
	require.NoError(h.t, err)
	ack, err := h.log.stored.PublishMsg(&natsgo.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	require.NoError(h.t, err)
	copied.Before = before
	firstSeq, firstWrite := ack.Sequence, entry.Write
	if list.FirstSeq != nil {
		firstSeq, firstWrite = *list.FirstSeq, list.FirstWrite
	}
	copied.Newest = &stores.FinishedList{Seq: ack.Sequence, FirstSeq: firstSeq, Write: entry.Write, FirstWrite: firstWrite, Count: entry.Count, List: body}
	value, err := stores.EncodeListCopy(copied)
	require.NoError(h.t, err)
	h.put(h.t, recordsKey+"list."+session, value)
}

func (h *mailHub) private(projects ...string) {
	h.t.Helper()
	for _, project := range projects {
		h.log.put(h.t, "$KV."+bus.PrivateProjectsBucket+"."+project, []byte("123 committed"))
	}
	synced := "$KV." + bus.PrivateProjectsBucket + "." + bus.PrivateProjectsSyncedKey
	last := testnats.LastSequence(h.t, h.log.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
	_, err := kvpublish.Update(testnats.Context(h.t), h.log.admin, synced, []byte("2026-12-30T00:00:00Z"), last)
	require.NoError(h.t, err)
}

func (h *mailHub) grows(last uint64) {
	h.t.Helper()
	for h.lastNumber() < last {
		h.says(otherMail)
	}
	require.Equal(h.t, last, h.lastNumber())
}

type backup struct {
	snapshot testnats.StreamSnapshot
	stream   string
}

func (h *mailHub) backup(stream string) backup {
	h.t.Helper()
	snapshot, err := testnats.SnapshotStream(testnats.Context(h.t), h.admin, stream)
	require.NoError(h.t, err)
	return backup{snapshot, stream}
}

func (h *mailHub) restores(from backup, identity string) {
	h.t.Helper()
	ctx := testnats.Context(h.t)
	config, err := h.stored.StreamInfo(from.stream)
	require.NoError(h.t, err)
	settled := strings.TrimSuffix(config.Config.Subjects[0], ">") + "settled"
	require.NoError(h.t, h.stored.DeleteStream(from.stream))
	testwait.Until(h.t, "each server to forget "+from.stream, func() ([]string, bool) {
		without := h.store.WithoutInterest(settled)
		return without, len(without) == len(h.store.Servers)
	})
	require.NoError(h.t, testnats.RestoreStream(ctx, h.admin, from.stream, from.snapshot, h.members...))
	h.store.AwaitStream(h.t, from.stream, settled)
	if identity == "" {
		return
	}
	h.names(from.stream, identity, true)
}

func (h *mailHub) names(stream, identity string, recovered bool) {
	h.t.Helper()
	if store, loss := h.renames(stream, identity, recovered); store != "" {
		h.draws(store, loss)
	}
}

func (h *mailHub) renames(stream, identity string, recovered bool) (store string, loss native.FanoutLoss) {
	h.t.Helper()
	info, err := h.js.Stream(testnats.Context(h.t), stream)
	require.NoError(h.t, err)
	last := info.CachedInfo().State
	if recovered {
		h.recovers(stream, identity, last.LastSeq, last.LastTime)
	} else {
		h.identifies(stream, map[string]string{bus.StreamIDMetadataKey: identity})
	}
	for store, of := range lossStores {
		if of != stream {
			continue
		}
		loss = native.FanoutLoss{Value: newRequestID(), At: uint64(time.Now().Add(-time.Minute).UnixMilli()), StreamID: identity}
		if recovered {
			loss.Before, loss.Through = h.losses[store].Value, last.LastSeq
		}
		return store, loss
	}
	return "", loss
}

func (h *mailHub) recovers(stream, identity string, through uint64, at time.Time) {
	h.t.Helper()
	h.identifies(stream, map[string]string{
		bus.StreamIDMetadataKey: identity, "envoy_recovery.before": h.ids[stream],
		"envoy_recovery.through": strconv.FormatUint(through, 10), "envoy_recovery.at": at.Format(time.RFC3339Nano),
	})
}

func (h *mailHub) identifies(stream string, values map[string]string) {
	h.t.Helper()
	h.changes(stream, func(config *jetstream.StreamConfig) {
		config.Metadata = maps.Clone(config.Metadata)
		maps.Copy(config.Metadata, values)
	})
	h.ids[stream] = values[bus.StreamIDMetadataKey]
}

func (h *mailHub) draws(store string, loss native.FanoutLoss) {
	h.t.Helper()
	if h.fanoutDraws {
		return
	}
	h.losses[store] = loss
	h.putFanout(h.t, lossKey(h.t, store), loss.Encode)
}

func (h *mailHub) anew(stream, identity string) {
	h.t.Helper()
	h.removes(stream)(identity)
}

func (h *mailHub) removes(stream string) (makes func(identity string)) {
	h.t.Helper()
	info, err := h.js.Stream(testnats.Context(h.t), stream)
	require.NoError(h.t, err)
	config := info.CachedInfo().Config
	settled := strings.TrimSuffix(config.Subjects[0], ">") + "settled"
	require.NoError(h.t, h.js.DeleteStream(testnats.Context(h.t), stream))
	testwait.Until(h.t, "each server to forget "+stream, func() ([]string, bool) {
		without := h.store.WithoutInterest(settled)
		return without, len(without) == len(h.store.Servers)
	})
	return func(identity string) {
		h.t.Helper()
		config.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
		_, err := h.js.CreateStream(testnats.Context(h.t), config)
		require.NoError(h.t, err)
		h.store.AwaitStream(h.t, stream, settled)
		h.ids[stream] = identity
		switch stream {
		case fanoutStream:
			h.rows = map[string]native.FanoutRow{}
			for store, loss := range h.losses {
				h.draws(store, loss)
			}
		case recordsStream:
		default:
			h.names(stream, identity, false)
		}
	}
}

func (h *mailHub) changes(stream string, change func(*jetstream.StreamConfig)) {
	h.t.Helper()
	ctx := testnats.Context(h.t)
	info, err := h.js.Stream(ctx, stream)
	require.NoError(h.t, err)
	config := info.CachedInfo().Config
	change(&config)
	_, err = h.js.UpdateStream(ctx, config)
	require.NoError(h.t, err)
}

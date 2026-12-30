//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/duties"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	recordsID  = "records-a"
	fanoutID   = "fanout-a"
	lossValue  = "0123456789abcdef0123456789abcdef"
	logName    = "log-a." + lossValue
	mailName   = "mail-a." + lossValue
	recordsKey = "$KV." + topology.SessionRecordsBucket + "."
	fanoutKey  = "$KV." + native.FanoutBucket + "."
	valueRead  = "$JS.API.STREAM.MSG.GET."
	streamRead = "$JS.API.STREAM.INFO."
)

// mailStores makes the stores of the session mail, each with an identity: the log, the mailboxes, the records, fan-out's
// store, the marks, the private projects and the transfers. Fan-out has read the empty log, and Dispatch has listed no
// project.
func mailStores(t *testing.T, h *hub) {
	t.Helper()
	files := func(name, subjects string, perSubject int64) natsgo.StreamConfig {
		return natsgo.StreamConfig{Name: name, Subjects: []string{subjects}, Storage: natsgo.FileStorage, Replicas: 3, MaxMsgsPerSubject: perSubject}
	}
	marks, err := topology.SessionMarks("marks-a")
	require.NoError(t, err)
	for _, made := range []struct {
		identity string
		config   natsgo.StreamConfig
	}{
		{"log-a", files(bus.Stream, "notifications.>", 0)},
		{"mail-a", files(native.MailboxStream, "mailbox.>", 0)},
		{recordsID, topology.SessionRecords().Config()},
		{fanoutID, files("KV_"+native.FanoutBucket, fanoutKey+">", 1)},
		{"marks-a", marks.Config()},
		{"private-a", files("KV_"+bus.PrivateProjectsBucket, "$KV."+bus.PrivateProjectsBucket+".>", 1)},
		{"transfers-a", files("KV_"+native.TransfersBucket, "$KV."+native.TransfersBucket+".>", 1)},
	} {
		made.config.Metadata = map[string]string{bus.StreamIDMetadataKey: made.identity}
		h.store.CreateStream(t, made.config)
		h.store.AwaitStream(t, made.config.Name, strings.TrimSuffix(made.config.Subjects[0], ">")+"settled")
	}
	for store, stream := range map[string]string{native.FanoutLossStoreLog: "log-a", native.FanoutLossStoreMailboxes: "mail-a"} {
		h.putFanout(t, lossKey(t, store), native.FanoutLoss{Value: lossValue, At: 1, StreamID: stream}.Encode)
	}
	h.fanoutPasses(t, 0)
	_, err = kvpublish.Update(testnats.Context(t), h.admin, "$KV."+bus.PrivateProjectsBucket+"."+bus.PrivateProjectsSyncedKey, []byte("2026-12-30T00:00:00Z"), 0)
	require.NoError(t, err)
}

func (h *hub) put(t *testing.T, subject string, body []byte) {
	t.Helper()
	_, err := kvpublish.Put(testnats.Context(t), h.admin, subject, body)
	require.NoError(t, err, subject)
}

func (h *hub) putFanout(t *testing.T, subject string, encode func() ([]byte, error)) {
	t.Helper()
	body, err := encode()
	require.NoError(t, err)
	h.put(t, subject, body)
}

// fanoutPasses says that fan-out has read the log up to seq for every session.
func (h *hub) fanoutPasses(t *testing.T, seq uint64) {
	t.Helper()
	place := native.FanoutPlace{LogID: logName, LogSeq: seq, MailboxID: mailName}
	if seq != 0 {
		place.LogAt = 1
	}
	for slice := range native.FanoutSlices {
		h.putFanout(t, placeKey(t, slice), place.Encode)
	}
}

func fanoutSubject(t *testing.T, key string, err error) string {
	t.Helper()
	require.NoError(t, err)
	return fanoutKey + key
}

func lossKey(t *testing.T, store string) string {
	t.Helper()
	key, err := native.FanoutLossKey(store)
	return fanoutSubject(t, key, err)
}

func placeKey(t *testing.T, slice int) string {
	t.Helper()
	key, err := native.FanoutPlaceKey(slice)
	return fanoutSubject(t, key, err)
}

func rowKey(t *testing.T, session string) string {
	t.Helper()
	key, err := native.FanoutRowKey(topology.FanoutSliceOf(session), session)
	return fanoutSubject(t, key, err)
}

func behindKey(t *testing.T, session string) string {
	t.Helper()
	key, err := native.FanoutBehindKey(topology.FanoutSliceOf(session), session)
	return fanoutSubject(t, key, err)
}

// follow gives session a list that stands in the log, in fan-out's row and in the copy, and a newest copy of the number
// newest. With to, its last entry gives its mail to that session.
func (h *hub) follow(t *testing.T, session, to string, newest uint64) {
	t.Helper()
	scope := native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{"ALPHA"}, Owner: "legion", BindingGeneration: 1, OnBehalfOf: "person:alex@example.com"}
	id, err := native.ContextID(session, scope.Authority())
	require.NoError(t, err)
	rights, err := native.EncodeTokenAnswer(scope)
	require.NoError(t, err)
	list := listentry.List{
		ContextID: id, Scope: rights, Owner: scope.Owner, ListID: newRequestID(), Topics: []string{"notifications.dispatch.issue.ALPHA.>"},
		TakenOff: map[string][]string{}, SignIn: true,
	}
	write := newRequestID()
	if to != "" {
		list.Handover = &listentry.HandoverTo{To: to, Since: 1, OfList: 1, OfWrite: newRequestID()}
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: write, Count: 1, List: list})
	require.NoError(t, err)
	seq, err := kvpublish.UpdateHeaders(testnats.Context(t), h.admin, native.SessionListPrefix+session, body, header, 0)
	require.NoError(t, err)
	copied, err := stores.EncodeListCopy(stores.ListCopy{RecordsID: recordsID, LogID: logName, Newest: &stores.FinishedList{
		Seq: seq, FirstSeq: seq, Write: write, FirstWrite: write, Count: 1, List: body,
	}})
	require.NoError(t, err)
	h.put(t, recordsKey+"list."+session, copied)
	row := native.FanoutRow{LogID: logName, List: &native.FanoutListEntry{LogSeq: seq, WriteID: write, FirstSeq: seq, StoredAt: 1, LogID: logName, RecordsID: recordsID}}
	if newest != 0 {
		row.Copy, row.MailboxID, row.MessageID, row.StoredAt = newest, mailName, strings.Repeat("a", 64), 1
		row.LogSeq, row.LogTime, row.Steps = 1, 1, []uint64{0}
	}
	h.putFanout(t, rowKey(t, session), row.Encode)
}

// startWithoutDuties is startReplica for a replica that keeps no duty, so all that it reads is for a heartbeat.
func startWithoutDuties(t *testing.T, url string) *replica {
	t.Helper()
	c := clocktest.New(time.Now())
	r := &replica{clock: c, waits: &waits{Fake: c, open: map[*wait]time.Time{}}, logs: &logtest.Buffer{}, token: tokenFile(t, serviceToken), ended: make(chan error, 1)}
	r.service = catchup.New(catchup.Values{NATSURLs: strings.Split(url, ","), TokenFile: r.token}, slog.New(slog.NewJSONHandler(r.logs, nil)), r.waits)
	r.service.KeepDutiesBy(func(ctx context.Context, _ duties.Settings, _ string, _ duties.Work) { <-ctx.Done() })
	ctx, end := context.WithCancel(context.Background())
	r.end = end
	go func() { r.ended <- r.service.Run(ctx) }()
	t.Cleanup(func() {
		end()
		testwait.ReceiveInCleanup(t, "the replica to end", r.ended)
		if t.Failed() {
			t.Logf("the replica's log:\n%s", r.logs)
		}
	})
	r.awaitReady(t, http.StatusOK)
	r.awaitAtRest(t)
	return r
}

// watchStorage hands over each request to the stores and each write of a presence. The server passes on what one login
// sends in the order in which it was sent.
func (h *hub) watchStorage(t *testing.T) <-chan *natsgo.Msg {
	t.Helper()
	wire := make(chan *natsgo.Msg, 4096)
	for _, subject := range []string{"$JS.API.>", "$KV." + native.PresenceBucket + ".>"} {
		_, err := h.admin.ChanSubscribe(subject, wire)
		require.NoError(t, err)
	}
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	return wire
}

// untilPresence is all that the storage login has asked for before it writes the presence of instance: the subject of
// each value, and how many times it asked for a stream itself.
func untilPresence(t *testing.T, wire <-chan *natsgo.Msg, instance string) (values []string, streams int) {
	t.Helper()
	for {
		msg := testwait.Receive(t, "the presence of "+instance, wire)
		switch {
		case strings.HasPrefix(msg.Subject, "$KV."):
			if bytes.Contains(msg.Data, []byte(instance)) {
				slices.Sort(values)
				return values, streams
			}
		case strings.HasPrefix(msg.Subject, streamRead):
			streams++
		case strings.HasPrefix(msg.Subject, valueRead):
			var asked struct {
				Last string `json:"last_by_subj"`
			}
			require.NoError(t, json.Unmarshal(msg.Data, &asked))
			values = append(values, asked.Last)
		default:
			values = append(values, msg.Subject)
		}
	}
}

func ofFanout(values []string) (kept []string) {
	for _, value := range values {
		if strings.HasPrefix(value, fanoutKey) {
			kept = append(kept, value)
		}
	}
	return kept
}

func TestAHeartbeatReadsSixValuesAndFiveForEachReplacedSession(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	mailStores(t, h)
	const alone, successor = string(sessionA), string(sessionB)
	replaced := []string{"ses_c", "ses_d", "ses_e"}
	h.follow(t, alone, "", 4)
	h.follow(t, successor, "", 0)
	for i, session := range replaced {
		h.follow(t, session, successor, uint64(i+1))
	}
	info, err := h.js.Stream(testnats.Context(t), bus.Stream)
	require.NoError(t, err)
	h.fanoutPasses(t, info.CachedInfo().State.LastSeq)
	record, err := stores.EncodeSession(stores.Session{
		MailboxID: mailName, LogID: logName, RecordsID: recordsID, FanoutID: fanoutID, StatedRecordsID: recordsID, Unfinished: replaced,
	})
	require.NoError(t, err)
	h.put(t, recordsKey+"session."+successor, record)

	ownReads := func(session string) []string {
		return []string{
			lossKey(t, native.FanoutLossStoreLog), lossKey(t, native.FanoutLossStoreMailboxes), placeKey(t, topology.FanoutSliceOf(session)),
			rowKey(t, session), recordsKey + "list." + session, recordsKey + "session." + session,
		}
	}
	inherited := ownReads(successor)
	for _, session := range replaced {
		inherited = append(inherited, recordsKey+"list."+session, recordsKey+"session."+session,
			placeKey(t, topology.FanoutSliceOf(session)), behindKey(t, session), rowKey(t, session))
	}
	r := startWithoutDuties(t, h.url)
	wire := h.watchStorage(t)
	for _, row := range []struct {
		sid    sessionID
		newest map[string]uint64
		reads  []string
		count  int
	}{
		{sessionA, map[string]uint64{alone: 4}, ownReads(alone), 6},
		{sessionB, map[string]uint64{successor: 0, "ses_c": 1, "ses_d": 2, "ses_e": 3}, inherited, 21},
	} {
		t.Run(string(row.sid), func(t *testing.T) {
			c := h.signIn(t, row.sid)
			beat := func(instance string) native.HeartbeatAnswer {
				presence := presenceOf(row.sid, instance)
				return c.ask(t, native.HeartbeatRequest{Presence: &presence, Mail: &native.HeartbeatMailRequest{}})
			}
			// The first heartbeat reads the private projects, which count for a minute.
			beat("first-" + string(row.sid))
			answer := beat("counted-" + string(row.sid))
			require.NotNil(t, answer.Mail)
			require.Equal(t, native.HeartbeatMailStateKnown, answer.Mail.State, "%s", r.logs)
			require.True(t, answer.Mail.ListRead)
			require.Equal(t, row.newest, answer.Mail.Newest)
			c.beat(t, "after-"+string(row.sid))

			first, _ := untilPresence(t, wire, "counted-"+string(row.sid))
			values, streams := untilPresence(t, wire, "after-"+string(row.sid))
			t.Log(fmt.Sprintf("a heartbeat of %s asked for %d values and %d times for a stream", row.sid, len(values), streams))
			slices.Sort(row.reads)
			require.Equal(t, row.reads, values)
			// What a replica reads once and then remembers shows only here.
			require.Equal(t, ofFanout(row.reads), ofFanout(first))
			require.Len(t, values, row.count)
		})
	}
}

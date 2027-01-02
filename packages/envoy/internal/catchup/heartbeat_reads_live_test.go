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

	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/duties"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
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

var followerScope = native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{"ALPHA"}, Owner: "legion", BindingGeneration: 1, OnBehalfOf: "person:alex@example.com"}

func mailStores(t *testing.T, log, mail *hub) {
	t.Helper()
	emptyStores(t, log, mail)
	for store, stream := range map[string]string{native.FanoutLossStoreLog: "log-a", native.FanoutLossStoreMailboxes: "mail-a"} {
		mail.putFanout(t, lossKey(t, store), native.FanoutLoss{Value: lossValue, At: 1, StreamID: stream}.Encode)
	}
	mail.fanoutPasses(t, 0)
}

func emptyStores(t *testing.T, log, mail *hub) {
	t.Helper()
	files := func(name string, perSubject int64, subjects ...string) natsgo.StreamConfig {
		return natsgo.StreamConfig{Name: name, Subjects: subjects, Storage: natsgo.FileStorage, Replicas: 3, MaxMsgsPerSubject: perSubject}
	}
	for _, made := range []struct {
		on       *hub
		identity string
		config   natsgo.StreamConfig
	}{
		{log, "log-a", files(bus.Stream, 0, append(bus.StreamSubjects(), native.SessionListPrefix+">", native.DeadLetterPrefix+">")...)},
		{mail, "mail-a", files(native.MailboxStream, 0, native.SessionMailboxPrefix+">")},
		{mail, recordsID, topology.SessionRecords().Config()},
		{mail, fanoutID, files("KV_"+native.FanoutBucket, 1, fanoutKey+">")},
		{log, "private-a", files("KV_"+bus.PrivateProjectsBucket, 1, "$KV."+bus.PrivateProjectsBucket+".>")},
		{log, "transfers-a", files("KV_"+native.TransfersBucket, 1, "$KV."+native.TransfersBucket+".>")},
	} {
		made.config.Metadata = map[string]string{bus.StreamIDMetadataKey: made.identity}
		testnats.CreateStreamOn(t, made.on.admin, made.config)
		made.on.store.AwaitStreamApplied(t, "$G", made.config.Name)
		made.on.store.AwaitInterest(t, strings.TrimSuffix(made.config.Subjects[0], ">")+"settled")
	}
	_, err := kvpublish.Update(testnats.Context(t), log.admin, "$KV."+bus.PrivateProjectsBucket+"."+bus.PrivateProjectsSyncedKey, []byte("2026-12-30T00:00:00Z"), 0)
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

func (h *hub) fanoutPasses(t *testing.T, seq uint64) {
	t.Helper()
	place := native.FanoutPlace{LogID: logName, LogSeq: seq, Began: &native.FanoutBegan{LogID: logName}, MailboxID: mailName}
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

func (h *hub) follow(t *testing.T, session, to string, newest uint64) {
	t.Helper()
	id, err := native.ContextID(session, followerScope.Authority())
	require.NoError(t, err)
	rights, err := native.EncodeTokenAnswer(followerScope)
	require.NoError(t, err)
	list := listentry.List{
		ContextID: id, Scope: rights, ListID: newRequestID(), Topics: []string{"notifications.dispatch.issue.ALPHA.>"},
		TakenOff: map[string][]string{}, SignIn: true,
	}
	write := newRequestID()
	if to != "" {
		list.Handover = &listentry.HandoverTo{To: to, Since: 1, OfList: 1, OfWrite: newRequestID()}
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: write, Count: 1, List: list})
	require.NoError(t, err)
	seq, err := kvpublish.UpdateHeaders(testnats.Context(t), h.admin, bus.Stream, native.SessionListPrefix+session, body, header, 0)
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

func startWithoutDuties(t *testing.T, url string) *replica {
	t.Helper()
	c := clocktest.New(time.Now())
	r := &replica{clock: c, list: clocktest.New(time.Now()), waits: &waits{Fake: c, open: map[*wait]time.Time{}}, logs: &logtest.Buffer{}, token: tokenFile(t, serviceToken), ended: make(chan error, 1)}
	r.service = catchup.New(catchup.Values{NATSURLs: strings.Split(url, ","), TokenFile: r.token}, slog.New(slog.NewJSONHandler(r.logs, nil)), r.waits)
	r.service.ListPrivateBy(r.list)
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

func TestAHeartbeatReadsOnlyWhatItNeeds(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	mailStores(t, h, h)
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
	inherited := append(ownReads(successor), recordsKey+"replaced."+successor)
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
		{sessionB, map[string]uint64{successor: 0, "ses_c": 1, "ses_d": 2, "ses_e": 3}, inherited, 22},
	} {
		t.Run(string(row.sid), func(t *testing.T) {
			c := h.signIn(t, row.sid)
			beat := func(instance string) native.HeartbeatAnswer {
				presence := presenceOf(row.sid, instance)
				return c.ask(t, native.HeartbeatRequest{Presence: &presence, Mail: &native.HeartbeatMailRequest{}})
			}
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
			require.Equal(t, ofFanout(row.reads), ofFanout(first))
			require.Len(t, values, row.count)
		})
	}
}

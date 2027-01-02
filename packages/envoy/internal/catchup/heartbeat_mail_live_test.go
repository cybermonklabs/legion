//go:build natslive && testhooks

package catchup_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func TestAFaultOfTheMailPartLeavesThePresence(t *testing.T) {
	t.Parallel()
	for _, stream := range []string{bus.Stream, native.MailboxStream, recordsStream, fanoutStream} {
		t.Run(stream, func(t *testing.T) { aFaultOfOneStoreLeavesThePresence(t, stream) })
	}
}

func aFaultOfOneStoreLeavesThePresence(t *testing.T, stream string) {
	const sessions, waves, atWork, well = 250, 5, 200, "ses_well"
	h := startMailHub(t, everyone)
	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL()})
	tryAgain(t, attendsAfter, r)
	began := h.putRecord(t, native.ReadServiceRecord{Since: time.Now().Add(-time.Hour), Previous: h.record(t).StoredAt})
	crowd := h.login(everyone)
	speaks := make([]*mailSession, sessions)
	for i := range speaks {
		speaks[i] = crowd.of(fmt.Sprintf("ses_%d", i))
	}
	alone := crowd.of(well)
	alone.signIn(ownTopic)
	working := append([]*mailSession{alone}, speaks[:atWork-1]...)

	away := []*testnats.Withheld{network.Withhold(streamRead+stream, ""), network.Withhold(valueRead+stream, "")}
	type sent struct {
		of     *mailSession
		id     string
		answer <-chan []byte
		at     time.Time
	}
	var all []sent
	beat := func(speaks []*mailSession) (beats []sent) {
		for _, s := range speaks {
			id, answer := s.posts()
			beats = append(beats, sent{s, id, answer, time.Now()})
		}
		return beats
	}
	answered := func(beats []sent) {
		t.Helper()
		for _, each := range beats {
			answer, err := native.DecodeHeartbeatAnswer(testwait.Receive(t, "the answer to a heartbeat of "+each.of.id, each.answer))
			require.NoError(t, err)
			require.Less(t, time.Since(each.at), native.HeartbeatAnswerWaitMs*time.Millisecond)
			require.Equal(t, native.HeartbeatPresenceStands, answer.Presence, "%+v", answer.Refusal)
			require.Equal(t, native.HeartbeatMailStateUnknown, answer.Mail.State)
			requireWait(t, answer.Mail.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		}
	}
	for wave := range waves {
		all = append(all, beat(speaks)...)
		testwait.Span(t, 500*time.Millisecond, "a wave has the places of the mail before the next one comes")
		if wave == 0 {
			testwait.Until(t, "each presence of the first wave to be written", func() (float64, bool) {
				writes := r.metric(t, "envoy_catchup_writes_under_way")
				return writes, writes == 0
			})
			require.Empty(t, all[0].answer, "a mail that still waits holds no place of the presences")
		}
	}
	answered(all)
	for passed := recordEvery; passed <= 6*time.Minute; passed += recordEvery {
		tryAgain(t, recordEvery, r)
		if passed%(90*time.Second) != 0 {
			continue
		}
		beats := beat(working)
		answered(beats)
		held := readPresences(t, h, working)
		for _, each := range beats {
			require.Equal(t, each.id, held[each.of.id].Entries[0].Record.Title, "the heartbeat of %s after %s does not stand", each.of.id, passed)
		}
	}
	record := h.record(t)
	require.True(t, record.StoredAt.After(began.StoredAt), "the service goes on writing its own record")
	require.True(t, began.Since.Equal(record.Since), "%+v after %+v", record, began)
	for _, w := range away {
		w.Drop()
	}
	last := all[len(all)-1]
	held, err := presence.ReadSession(testnats.Context(t), h.js, last.of.id)
	require.NoError(t, err)
	require.Equal(t, last.id, held.Entries[0].Record.Title, "the newest heartbeat is the one that stands")
	alone.comesToStand()

	t.Run("a mail of no valid form", func(t *testing.T) {
		record, copied := h.value("session."+well), h.value("list."+well)
		id := newRequestID()
		shown := presenceOf(well, "instance-of-the-bad-mail")
		body, err := native.EncodeHeartbeatRequest(native.HeartbeatRequest{RequestID: id, Presence: &shown})
		require.NoError(t, err)
		answer := alone.beatsWith(id, append(bytes.TrimSuffix(body, []byte("}")), `,"mail":{"mailbox_id":7}}`...))
		require.Nil(t, answer.Refusal)
		require.Equal(t, native.HeartbeatPresenceStands, answer.Presence)
		require.Equal(t, &native.HeartbeatMail{State: native.HeartbeatMailStateUnknown, RetryAfterMs: native.HeartbeatMailRetryMs}, answer.Mail)
		require.Contains(t, h.instances(t, well), shown.ClientInstanceID)
		require.Equal(t, record, h.value("session."+well))
		require.Equal(t, copied, h.value("list."+well))
		require.EqualValues(t, 1, r.metric(t, `envoy_catchup_heartbeat_mail_total{outcome="bad_mail"}`))
	})

	t.Run("no replica for ten minutes", func(t *testing.T) {
		require.NoError(t, r.stop(t))
		h.store.AwaitReplicated(t, presenceStream)
		record, stopped := h.record(t), time.Now()
		require.True(t, record.AbsenceKnown(stopped), "%+v", record)
		var unheard []sent
		for range 11 {
			unheard = append(unheard, beat(speaks[:100])...)
		}
		held := readPresences(t, h, append([]*mailSession{alone}, speaks[:100]...))
		for minute := range 11 {
			at := stopped.Add(time.Duration(minute) * time.Minute)
			for id, of := range held {
				if of.StateAt(at) != session.Live {
					require.False(t, record.AbsenceKnown(at), "%s counts as away %d minutes after the last replica has stopped", id, minute)
				}
			}
		}
		for _, each := range unheard {
			require.Empty(t, each.answer, "a heartbeat of %s was answered without a replica", each.of.id)
		}
		require.NotEqual(t, session.Live, held[well].StateAt(stopped.Add(10*time.Minute)), "its presence alone looks old")
	})
}

func readPresences(t *testing.T, h *mailHub, of []*mailSession) map[string]presence.SessionPresence {
	t.Helper()
	ids := make([]string, len(of))
	for i, s := range of {
		ids[i] = s.id
	}
	held, err := presence.ReadSessions(testnats.Context(t), h.js, ids)
	require.NoError(t, err)
	for _, id := range ids {
		require.NotEmpty(t, held[id].Entries, "the store holds no presence of %s", id)
	}
	return held
}

func TestARefusedBuildOrStoreStopsTheMailAlone(t *testing.T) {
	const session, fresh = "ses_a", "ses_b"
	h := startMailHub(t, session, fresh)
	first := h.run(runsAs{})
	a, b := h.session(session), h.session(fresh)
	list := a.signIn(ownTopic)
	h.fanoutReads(session)
	place := h.holds(session)
	require.Equal(t, []uint64{place.Seq}, numbersOf(a.mail(nil)))
	require.NoError(t, first.stop(t))
	stops := func(r *replica, refused string) {
		t.Helper()
		counted := fmt.Sprintf("envoy_catchup_cases_total{case=%q}", refused)
		copied, record, last, before := h.value("list."+session), h.value("session."+session), h.lastNumber(), r.metric(t, counted)
		for _, call := range []listed{
			a.call(follows(&list.SessionListBase, otherTopic)), a.call(startOn(&list.SessionListBase)), a.call(native.SessionListRequest{End: list.ListID}), b.call(startOn(nil)),
		} {
			require.Nil(t, call.Result)
			require.Equal(t, native.SessionCallRefusalUnavailable, call.Refusal.Code)
			requireWait(t, call.Refusal.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		}
		for verb, got := range map[string]*native.SessionCallRefusal{
			native.SessionCallVerbMail:    a.asksForMail(native.SessionMailRequest{})().Refusal,
			native.SessionCallVerbReceipt: a.asksToConfirm(a.upTo(place))().Refusal,
			native.SessionCallVerbRefuse:  a.asksToRefuse(session, place.Seq, native.SessionRefuseReason{})().Refusal,
		} {
			require.NotNil(t, got, verb)
			require.Equal(t, native.SessionCallRefusalUnavailable, got.Code, verb)
			requireWait(t, got.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		}
		mail := a.beats(native.HeartbeatMailRequest{})
		require.Equal(t, native.HeartbeatMailStateUnknown, mail.State)
		requireWait(t, mail.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		require.Contains(t, h.instances(t, session), "instance-"+session)
		require.Greater(t, r.metric(t, counted), before)
		require.Equal(t, last, h.lastNumber())
		require.Equal(t, copied, h.value("list."+session))
		require.Equal(t, record, h.value("session."+session))
		require.Nil(t, h.value("session."+fresh))
	}

	refused := h.run(runsAs{prepare: func(s *catchup.Service) { s.GateBy(refusesEachBuild) }, duties: true, unready: true})
	stops(refused, "build_refused")
	refused.clock.Advance(7 * time.Hour)
	renewed := testwait.Until(t, "the list that is due to be renewed on the refused build", func() (logged, bool) {
		refused.clock.Advance(time.Second)
		last := h.lastEntry(session)
		return last, last.seq > list.ListSeq
	})
	require.Equal(t, list.ListSeq, *renewed.List.FirstSeq)
	require.Equal(t, list.Write, renewed.List.FirstWrite)
	require.Equal(t, list.Topics, renewed.List.Topics)
	require.NoError(t, refused.stop(t))

	h.changes(recordsStream, func(config *jetstream.StreamConfig) { config.MaxMsgsPerSubject = 5 })
	stops(h.run(runsAs{unready: true}), "store_settings")
}

func TestSignInsAloneCountWrongSettingsOfTheRecords(t *testing.T) {
	const fresh = "ses_b"
	h := startMailHub(t, fresh)
	h.changes(recordsStream, func(config *jetstream.StreamConfig) { config.MaxMsgsPerSubject = 5 })
	r := h.run(runsAs{unready: true})
	b := h.session(fresh)
	for before := range 3 {
		refused := b.waits(startOn(nil))
		requireWait(t, refused.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		require.EqualValues(t, before+1, r.metric(t, `envoy_catchup_cases_total{case="store_settings"}`))
	}
}

func TestAHubWithoutTheSessionRecordsServesThePresencesAlone(t *testing.T) {
	const session = "ses_a"
	h := startMailHub(t, session)
	makes := h.removes(recordsStream)
	place := h.holds(session)
	last := h.lastNumber()
	r := h.run(runsAs{duties: true})
	a := h.session(session)
	base := &native.SessionListBase{LogID: h.logName(), ListSeq: 1, Write: newRequestID()}
	serves := func() {
		t.Helper()
		mail := a.beats(native.HeartbeatMailRequest{})
		require.Equal(t, native.HeartbeatMailStateUnknown, mail.State)
		requireWait(t, mail.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		require.Contains(t, h.instances(t, session), "instance-"+session)
		for _, request := range []native.SessionListRequest{startOn(nil), follows(base, ownTopic), {End: newRequestID()}} {
			a.waits(request)
		}
		requireTryAgain(h, a.asksForMail(native.SessionMailRequest{})())
		requireTryAgain(h, a.asksToConfirm(a.upTo(place))())
		requireTryAgain(h, a.asksToRefuse(session, place.Seq, native.SessionRefuseReason{})())
		stored := native.SessionReadOneRequest{LogID: h.logName(), LogSeq: 1}
		for _, request := range []native.SessionReadRequest{{Topic: ownTopic, Limit: 50}, {One: &stored}} {
			answer, err := native.DecodeSessionReadPageAnswer(a.asksRead(request))
			require.NoError(t, err)
			requireTryAgain(h, answer)
		}
		status, body := r.get("/readyz")
		require.Equal(t, http.StatusOK, status, body)
		require.Equal(t, last, h.lastNumber(), "nothing goes into the log")
	}
	serves()
	for range 3 {
		for range 20 {
			r.clock.Advance(2 * time.Second)
			testwait.Span(t, 20*time.Millisecond, "a duty looks once more after two seconds of its clock")
		}
		serves()
	}
	var troubles []string
	for line := range strings.Lines(r.logs.String()) {
		if !strings.Contains(line, `"level":"INFO"`) && !strings.Contains(line, "does not write its own record") {
			troubles = append(troubles, line)
		}
	}
	require.Len(t, troubles, 1, "one line for the whole state")
	require.Contains(t, troubles[0], recordsStream)

	makes("records-a")
	whole := wholeAfter(a.insists(native.SessionListStatusNoList, startOn(nil), r), nil, ownTopic)
	whole.NewSession = true
	list := a.insists(native.SessionListStatusStored, whole, r).List
	h.fanoutReads(session)
	require.Equal(t, list.ListSeq, *a.comesToStand(r).ListSeq)
	require.Equal(t, []string{ownTopic}, h.lastEntry(session).List.Topics)
	p := a.program(r)
	p.reads()
	require.Equal(t, []uint64{place.Seq}, p.got[session])
	require.Equal(t, place, p.handles()[session])
	require.Equal(t, native.SessionRefuseStatusNotHere, a.refuses(session, place.Seq), "the place has passed the copy")
}

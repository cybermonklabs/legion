//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var followsForms = []string{"notifications.dispatch.issue.INFRA.INFRA-12", "notifications.dispatch.issue.INFRA-12"}

func followsEndpoint(t *testing.T) string {
	t.Helper()
	subject, err := listenerwire.CatchupDispatchFollowsSubject(dispatchIdentity)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func followsRequest(forms ...string) listenerwire.CatchupDispatchFollowsRequest {
	return listenerwire.CatchupDispatchFollowsRequest{RequestID: newRequestID(), Forms: forms}
}

func followers(t *testing.T, d *dispatchCase, request listenerwire.CatchupDispatchFollowsRequest) listenerwire.CatchupDispatchFollowsAnswer {
	t.Helper()
	answer := asked[listenerwire.CatchupDispatchFollowsAnswer]{}
	ch := requestAsync[listenerwire.CatchupDispatchFollowsAnswer](t, d.dispatch, followsEndpoint(t), encode(t, request))
	if d.logs != nil {
		answer.answer = answerOf(t, d.logs, followsEndpoint(t), ch)
	} else {
		answer = testwait.Receive(t, "Dispatch's followers answer", ch)
		if answer.err != nil {
			t.Fatal(answer.err)
		}
	}
	if answer.answer.RequestID != request.RequestID {
		t.Fatalf("followers answered request %s, want %s", answer.answer.RequestID, request.RequestID)
	}
	return answer.answer
}

func followsPage(t *testing.T, answer listenerwire.CatchupDispatchFollowsAnswer) *listenerwire.CatchupDispatchFollowsPage {
	t.Helper()
	if answer.Result == nil {
		t.Fatalf("followers answered %s, want a page", encoded(answer))
	}
	return answer.Result
}

func followsUnavailable(t *testing.T, answer listenerwire.CatchupDispatchFollowsAnswer) {
	t.Helper()
	if answer.Result != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Fatalf("followers answered %s, want unavailable with retry and no list", encoded(answer))
	}
}

func writeFollowsIndexes(t *testing.T, r *rig, sid, cid string, topics ...string) {
	t.Helper()
	ckey, err := native.ContextCkey(sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range topics {
		digest, _ := native.TopicDigest(topic)
		key, _ := listenerwire.CatchupFollowerIndexKey(digest, ckey)
		body, err := listenerwire.EncodeCatchupFollowerIndex(sid, cid)
		if err != nil {
			t.Fatal(err)
		}
		r.writer.WriteKey(key, body, 0)
		if slices.Contains(strings.Split(topic, "."), "*") {
			key, _ = listenerwire.CatchupPatternIndexKey(ckey, digest)
			body, err = listenerwire.EncodeCatchupPatternIndex(sid, cid, topic)
			if err != nil {
				t.Fatal(err)
			}
			r.writer.WriteKey(key, body, 0)
		}
	}
}

func followsFixture(t *testing.T, r *rig, sid string, topics ...string) string {
	t.Helper()
	cid := newContext()
	r.writer.Register(catchuptest.Registration{SessionID: sid, ContextID: cid, Authority: native.NewContextAuthority("public", false, nil, "", 0), Topics: topics, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{At: time.Now()}}})
	h := r.writer.Head(sid, cid)
	value := *h.Value
	registrationRevision := uint64(0)
	for _, record := range r.writer.Records(sid, cid) {
		if record.Value != nil && record.Value.Registration.ID == value.Registration.ID && record.Value.Registration.Identity.Revision == nil {
			registrationRevision = record.Revision
			break
		}
	}
	if registrationRevision == 0 {
		t.Fatal("fixture registration has no own record")
	}
	value.Registration.Identity.Revision = new(registrationRevision)
	value.Change.Identity.Revision = new(registrationRevision)
	r.writer.Landed(sid, cid, r.writer.WriteHead(sid, cid, value, h.Revision))
	writeFollowsIndexes(t, r, sid, cid, topics...)
	return cid
}

func TestDispatchsFollowersReadListsEachFollowingSessionOnce(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	topics := []string{followsForms[0] + ".>", followsForms[1] + ".>", "notifications.dispatch.>", "notifications.dispatch.issue.*.INFRA-12.>"}
	for i, topic := range topics {
		followsFixture(t, d.r, fmt.Sprintf("ses_follows_%02d", i+1), topic)
	}
	followsFixture(t, d.r, "ses_follows_01", topics[0])
	for n := 5; n <= 12; n++ {
		sid := fmt.Sprintf("ses_follows_%02d", n)
		topic := topics[0]
		if n == 10 {
			topic = followsForms[0]
		}
		cid := followsFixture(t, d.r, sid, topic)
		h := d.r.writer.Head(sid, cid)
		value := *h.Value
		switch n {
		case 5, 11:
			value.Follows = []string{}
		case 6:
			value.Status = listenerwire.CatchupStatusRetired
			value.Change.Kind = listenerwire.CatchupChangeRetirement
			value.Change.Topics = []listenerwire.CatchupHeadTouch{}
		case 7:
			value.Lost = listenerwire.CatchupLostKept
		case 8:
			value.Registration.Identity = listenerwire.CatchupHeadIdentity{Origin: "excluded-generation", Revision: new(uint64(1))}
			value.Registration.ContextRetirementPair.Stream = strings.Repeat("b", 64)
			value.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: value.Registration.Identity, ContextRetirementPair: *value.Registration.ContextRetirementPair}
		case 9:
			continue
		case 12:
			ckey, _ := native.ContextCkey(sid, cid)
			digest, _ := native.TopicDigest(topic)
			key, _ := listenerwire.CatchupFollowerIndexKey(digest, ckey)
			markIndex(t, d.r, key)
			continue
		}
		rev := d.r.writer.WriteHead(sid, cid, value, h.Revision)
		d.r.writer.Landed(sid, cid, rev)
	}
	for n := range 987 {
		followsFixture(t, d.r, fmt.Sprintf("ses_noise_%03d", n%388), fmt.Sprintf("notifications.noise.t%d.>", n))
	}
	pauseHeadSource(t, d.r, 1)
	defer resumeHeadSource(t, d.r, 1)
	cid := firstFollowsContext(t, d.r, "ses_follows_09")
	h := d.r.writer.Head("ses_follows_09", cid)
	value := *h.Value
	value.Change.ID, value.Change.Kind = newChangeID(), listenerwire.CatchupChangeFollow
	d.r.writer.WriteHead("ses_follows_09", cid, value, h.Revision)
	before := d.bucketLast()
	listings := map[string]int{}
	restore := catchup.AnswerFollowsListingForTest(d.a.service, func(_ context.Context, filter string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
		listings[filter]++
		return list()
	})
	defer restore()
	page := followsPage(t, followers(t, d, followsRequest(followsForms...)))
	want := []listenerwire.CatchupDispatchFollower{
		{SessionID: "ses_follows_01", Removable: true, Topics: []string{topics[0]}},
		{SessionID: "ses_follows_02", Removable: true, Topics: []string{topics[1]}},
		{SessionID: "ses_follows_03", Topics: []string{topics[2]}},
		{SessionID: "ses_follows_04", Topics: []string{topics[3]}},
		{SessionID: "ses_follows_09", Removable: true, Topics: []string{topics[0]}},
	}
	if !reflect.DeepEqual(page.Followers, want) || page.Cursor != "" {
		t.Fatalf("followers = %+v, want %+v once in sid order", page, want)
	}
	if after := d.bucketLast(); after != before {
		t.Fatalf("followers wrote bucket revision %d after %d", after, before)
	}
	expectedTopics := []string{"notifications.>", "notifications.dispatch.>", "notifications.dispatch.issue.>", "notifications.dispatch.issue.INFRA.>", followsForms[0] + ".>", followsForms[1] + ".>"}
	expected := map[string]int{"$KV.envoy_context_records.w.>": 1}
	for _, topic := range expectedTopics {
		digest, _ := native.TopicDigest(topic)
		expected["$KV.envoy_context_records.f."+digest+".*"] = 1
	}
	if !reflect.DeepEqual(listings, expected) {
		t.Fatalf("followers listings = %v, want only filtered topic prefixes and one pattern index: %v", listings, expected)
	}
}

func markIndex(t *testing.T, r *rig, key string) {
	t.Helper()
	msg := collectionPresent(t, r, key)
	_, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: msg.Subject, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"72h"}}}, "", msg.Sequence)
	if err != nil {
		t.Fatal(err)
	}
}

func firstFollowsContext(t *testing.T, r *rig, sid string) string {
	t.Helper()
	status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+".h."+sid+".*")
	if err != nil {
		t.Fatal(err)
	}
	for subject := range status.Subjects {
		return subject[strings.LastIndexByte(subject, '.')+1:]
	}
	t.Fatal("the fixture has no template head")
	return ""
}

func TestEachUnreadableFollowsInputAnswersUnavailable(t *testing.T) {
	for _, fault := range []string{"index no message", "head no message", "listing", "bad value", "wrong ckey", "resolver"} {
		t.Run(fault, func(t *testing.T) {
			d := newDispatchCase(t, rigConfig{}, replicaConfig{})
			cid := followsFixture(t, d.r, "ses_unreadable", followsForms[0]+".>")
			ckey, _ := native.ContextCkey("ses_unreadable", cid)
			digest, _ := native.TopicDigest(followsForms[0] + ".>")
			key, _ := listenerwire.CatchupFollowerIndexKey(digest, ckey)
			subject := "$KV." + native.ContextRecordsBucket + "." + key
			var met atomic.Int64
			if fault == "listing" {
				restore := catchup.AnswerFollowsListingForTest(d.a.service, func(context.Context, string, func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
					met.Add(1)
					return bus.StreamStatus{}, errors.New("unreadable listing")
				})
				defer restore()
			} else {
				restore := answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
					if fault == "index no message" && read.Subject == subject || fault == "head no message" && read.Subject == catchuptest.HeadKey(t, "ses_unreadable", cid) {
						met.Add(1)
						return bus.SubjectMessage{}, bus.ErrNoMessage
					}
					msg, err := leader()
					if read.Subject == subject && err == nil {
						switch fault {
						case "bad value":
							msg.Data = []byte("broken")
							met.Add(1)
						case "wrong ckey":
							msg.Data = []byte("ses_other\n" + cid)
							met.Add(1)
						}
					}
					if fault == "resolver" && read.Subject == catchuptest.HeadKey(t, "ses_unreadable", cid) && err == nil {
						value, _ := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
						value.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: listenerwire.CatchupHeadIdentity{Origin: value.Registration.Identity.Origin, Revision: new(uint64(999999))}, ContextRetirementPair: *value.Registration.ContextRetirementPair}
						msg.Data = encode(t, value)
						met.Add(1)
					}
					return msg, err
				})
				defer restore()
			}
			before := d.bucketLast()
			followsUnavailable(t, followers(t, d, followsRequest(followsForms...)))
			if met.Load() == 0 {
				t.Fatal("followers did not reach the unreadable input")
			}
			if d.bucketLast() != before {
				t.Fatal("unreadable followers wrote the bucket")
			}
			if fault == "bad value" || fault == "wrong ckey" {
				if !strings.Contains(metricText(d.a.service), `envoy_catchup_follows_refusals_total{reason="bad_value"} 1`) {
					t.Fatalf("bad value was not counted: %s", metricText(d.a.service))
				}
				d.logs.mu.Lock()
				logged := d.logs.buf.Len() > 0
				d.logs.mu.Unlock()
				if !logged {
					t.Fatal("bad value was not logged")
				}
			}
		})
	}
}

func TestTenFollowersReadsOfUnprovedHeadsShareOneSync(t *testing.T) {
	sessions := make([]string, 10)
	for n := range sessions {
		sessions[n] = fmt.Sprintf("ses_quiet_%d", n)
	}
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}, sessions: sessions})
	for n := range 10 {
		c := r.contextOf(1, sessions[n], 0)
		acceptingRegistration(t, r, c, fmt.Sprintf("notifications.quiet.t%d.>", n))
		writeFollowsIndexes(t, r, c.sid, c.ctx, fmt.Sprintf("notifications.quiet.t%d.>", n))
	}
	state := resolutionState{expireThrough: r.streamInfo(bus.Stream).State.LastSeq}
	state.expireRecords(t, r)
	pauseHeadSource(t, r, 1)
	d := startDispatchCase(t, r, tailLandingConfig(catchup.Hooks{}))
	answers := make([]<-chan asked[listenerwire.CatchupDispatchFollowsAnswer], 10)
	for n := range answers {
		answers[n] = requestAsync[listenerwire.CatchupDispatchFollowsAnswer](t, d.dispatch, followsEndpoint(t), encode(t, followsRequest(fmt.Sprintf("notifications.quiet.t%d", n))))
	}
	for _, answer := range answers {
		got := testwait.Receive(t, "unproved followers answer", answer)
		if got.err != nil {
			t.Fatal(got.err)
		}
		followsUnavailable(t, got.answer)
	}
	if n := syncPuts(t, d.a); n != 1 {
		t.Fatalf("ten unproved followers reads put %d syncs, want one", n)
	}
	if put := syncPut(t, r); put == 0 {
		t.Fatal("unproved followers reads stored no shared sync")
	}
	resumeHeadSource(t, r, 1)
	awaitSyncLanded(t, r)
	for n := range answers {
		page := followsPage(t, followers(t, d, followsRequest(fmt.Sprintf("notifications.quiet.t%d", n))))
		if len(page.Followers) != 0 {
			t.Fatalf("unknown registration counted after sync: %+v", page)
		}
	}
}

func TestAFollowersReadPagesAtMost524288Bytes(t *testing.T) {
	d, forms, want := largeFollowersCase(t, replicaConfig{env: []string{catchup.FollowsRateSetting + "=1000"}})
	var got []string
	request := followsRequest(forms...)
	pages := 0
	for {
		answer := followers(t, d, request)
		page := followsPage(t, answer)
		raw := encode(t, answer)
		if len(raw) > 524288 {
			t.Fatalf("page has %d bytes, want at most 524288", len(raw))
		}
		for _, entry := range page.Followers {
			got = append(got, entry.SessionID)
		}
		pages++
		if page.Cursor == "" {
			break
		}
		next := want[len(got)]
		larger := answer
		copyPage := *page
		copyPage.Followers = append(slices.Clone(page.Followers), listenerwire.CatchupDispatchFollower{SessionID: next, Removable: true, Topics: []string{forms[0] + ".>", forms[1] + ".>"}})
		copyPage.Cursor = next
		larger.Result = &copyPage
		if raw, err := listenerwire.EncodeCatchup(larger); err == nil && len(raw) <= 524288 {
			t.Fatalf("page is not the largest prefix: another session fits in %d bytes", len(raw))
		}
		request = followsRequest(forms...)
		request.Cursor = page.Cursor
	}
	if !slices.Equal(got, want) || pages != 3 {
		t.Fatalf("%d pages listed %d sessions, want %d once across three pages", pages, len(got), len(want))
	}
}

func largeFollowersCase(t *testing.T, config replicaConfig) (*dispatchCase, []string, []string) {
	t.Helper()
	d := newDispatchCase(t, rigConfig{}, config)
	prefixes := []string{"notifications.dispatch.issue.INFRA.", "notifications.dispatch.issue."}
	forms := []string{prefixes[0] + strings.Repeat("x", 4030-len(prefixes[0])), prefixes[1] + strings.Repeat("y", 4030-len(prefixes[1]))}
	var sessions []string
	for n := range 110 {
		sid := fmt.Sprintf("ses_%04d_", n) + strings.Repeat("s", 1896)
		sessions = append(sessions, sid)
		followsFixture(t, d.r, sid, forms[0]+".>", forms[1]+".>")
	}
	return d, forms, sessions
}

func TestTheFollowsLimiterAdmitsFortyAndRefusesTheFortyFirst(t *testing.T) {
	d, forms, _ := largeFollowersCase(t, replicaConfig{})
	catchup.HoldFollowsClockForTest(d.a.service)
	for n := range 37 {
		followsFixture(t, d.r, fmt.Sprintf("ses_burst_%d", n), fmt.Sprintf("notifications.burst.t%d.>", n))
	}
	for n := range 37 {
		followsPage(t, followers(t, d, followsRequest(fmt.Sprintf("notifications.burst.t%d", n))))
	}
	requestPage := followsRequest(forms...)
	for n := range 3 {
		page := followsPage(t, followers(t, d, requestPage))
		if (page.Cursor == "") != (n == 2) {
			t.Fatalf("burst topic page %d cursor %q, want exactly three pages", n+1, page.Cursor)
		}
		requestPage = followsRequest(forms...)
		requestPage.Cursor = page.Cursor
	}
	followsUnavailable(t, followers(t, d, followsRequest("notifications.burst.last")))
	if !strings.Contains(metricText(d.a.service), `envoy_catchup_follows_refusals_total{reason="rate"} 1`) {
		t.Fatalf("41st page refusal was not counted: %s", metricText(d.a.service))
	}
	catchup.AdvanceFollowsClockForTest(d.a.service, time.Second)
	held := d.a.pinned.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, `"subjects_filter"`)
	defer held.Release()
	request := followsRequest(forms...)
	first := requestAsync[listenerwire.CatchupDispatchFollowsAnswer](t, d.dispatch, followsEndpoint(t), encode(t, request))
	testwait.Receive(t, "first followers listing", held.Held())
	followsUnavailable(t, followers(t, d, request))
	if !strings.Contains(metricText(d.a.service), `envoy_catchup_follows_refusals_total{reason="in_flight"} 1`) {
		t.Fatal("second in-flight topic was not counted")
	}
	held.Release()
	if got := testwait.Receive(t, "held followers answer", first); got.err != nil || got.answer.Result == nil {
		t.Fatalf("held followers answered %+v", got)
	}
}

func TestAFollowsRequestOutsideDispatchsReplyFamilyIsDropped(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	body := encode(t, followsRequest(followsForms...))
	before := d.bucketLast()
	mark := d.r.mark(d.a)
	inbox := natsgo.NewInbox()
	sub, err := d.r.operator.SubscribeSync(inbox)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := d.r.operator.PublishRequest(followsEndpoint(t), inbox, body); err != nil {
		t.Fatal(err)
	}
	requireDropped(t, d.r, d.logs, mark, func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream) || strings.HasPrefix(subject, "$JS.API.STREAM.MSG.GET."+catchuptest.ContextRecordsStream)
	}, sent{kind: listenerwire.CatchupDispatchKind, subject: followsEndpoint(t), reply: inbox})
	if pending, _, err := sub.Pending(); err != nil || pending != 0 {
		t.Fatalf("foreign reply received %d answers (%v)", pending, err)
	}
	if d.bucketLast() != before {
		t.Fatal("foreign reply wrote the bucket")
	}
}

func metricText(service *catchup.Service) string {
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	return recorder.Body.String()
}

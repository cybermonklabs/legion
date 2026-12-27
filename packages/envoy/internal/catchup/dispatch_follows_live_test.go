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
	"sync"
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
	r.writer.Register(catchuptest.Registration{SessionID: sid, ContextID: cid, Scope: "public", Topics: topics, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{At: time.Now()}}})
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

// Dispatch's followers read over 1,000 contexts lists each following session once, by its listings
// alone, and reads no more than it needs: each listed index key's value once, each candidate's head
// once, and once more within the one resolver read of each candidate whose head has landed (the
// evidence read's head read again). The eleventh session's follow of T was refused too_many_topics
// after its step 1 stored T's text and index keys, so its head never followed T
// (TestAFollowRefusedTooManyTopicsAfterItsStepOneLeavesNoFollowerAndItsIndexKeyIsCollected drives
// that refusal and the collection of those keys).
func TestDispatchsFollowersReadListsEachFollowingSessionOnce(t *testing.T) {
	var resolving atomic.Bool
	var mu sync.Mutex
	resolved := map[string]int{}
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{Classified: func(_ context.Context, sid, cid string, _ uint64, _ catchup.Class) {
		if resolving.Load() {
			mu.Lock()
			defer mu.Unlock()
			resolved[sid+"."+cid]++
		}
	}}})
	topics := []string{followsForms[0] + ".>", followsForms[1] + ".>", "notifications.dispatch.>", "notifications.dispatch.issue.*.INFRA-12.>"}
	type followsContext struct{ sid, cid string }
	var candidates []followsContext
	for i, topic := range topics {
		sid := fmt.Sprintf("ses_follows_%02d", i+1)
		candidates = append(candidates, followsContext{sid, followsFixture(t, d.r, sid, topic)})
	}
	candidates = append(candidates, followsContext{"ses_follows_01", followsFixture(t, d.r, "ses_follows_01", topics[0])})
	for n := 5; n <= 12; n++ {
		sid := fmt.Sprintf("ses_follows_%02d", n)
		topic := topics[0]
		switch n {
		case 10:
			topic = followsForms[0]
		case 11:
			topic = "notifications.test.follows.eleventh.>"
		}
		cid := followsFixture(t, d.r, sid, topic)
		if n != 10 && n != 12 {
			candidates = append(candidates, followsContext{sid, cid})
		}
		h := d.r.writer.Head(sid, cid)
		value := *h.Value
		switch n {
		case 5:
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
		case 11:
			digest, _ := native.TopicDigest(topics[0])
			text, _ := native.ContextTopicKey(sid, cid, digest)
			d.r.writer.WriteKey(text, []byte(topics[0]), 0)
			writeFollowsIndexes(t, d.r, sid, cid, topics[0])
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
	listed := map[string]bool{}
	restore := catchup.AnswerFollowsListingForTest(d.a.service, func(_ context.Context, filter string, list func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
		listings[filter]++
		status, err := list()
		for subject := range status.Subjects {
			listed[subject] = true
		}
		return status, err
	})
	defer restore()
	reads := map[string]int{}
	restoreReads := answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream {
			mu.Lock()
			reads[read.Subject]++
			mu.Unlock()
		}
		return leader()
	})
	resolving.Store(true)
	page := followsPage(t, followers(t, d, followsRequest(followsForms...)))
	resolving.Store(false)
	restoreReads()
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
	mu.Lock()
	defer mu.Unlock()
	prefix := "$KV." + native.ContextRecordsBucket + "."
	heads := map[string]bool{}
	for _, c := range candidates {
		head := catchuptest.HeadKey(t, c.sid, c.cid)
		heads[head] = true
		resolves := 1
		if c.sid == "ses_follows_09" {
			resolves = 0
		}
		if got := resolved[c.sid+"."+c.cid]; got != resolves {
			t.Errorf("the read made %d resolver reads of the candidate %s.%s, want %d", got, c.sid, c.cid, resolves)
		}
		if got := reads[head]; got != 1+resolves {
			t.Errorf("the read read the head of the candidate %s.%s %d times, want once and once in each of its %d resolver reads", c.sid, c.cid, got, resolves)
		}
	}
	if len(resolved) != len(candidates)-1 {
		t.Errorf("the read made resolver reads of %d contexts, want the %d landed candidates alone: %v", len(resolved), len(candidates)-1, resolved)
	}
	for subject, n := range reads {
		key := strings.TrimPrefix(subject, prefix)
		switch {
		case strings.HasPrefix(key, native.ContextHeadKeyToken+".") && !heads[subject]:
			t.Errorf("the read read the head %s of no candidate %d times", subject, n)
		case strings.HasPrefix(key, listenerwire.CatchupFollowerIndexKeyToken+".") || strings.HasPrefix(key, listenerwire.CatchupPatternIndexKeyToken+"."):
			if !listed[subject] {
				t.Errorf("the read read the index key %s, which no listing listed, %d times", subject, n)
			}
		}
	}
	for subject := range listed {
		if n := reads[subject]; n != 1 {
			t.Errorf("the read read the listed index key %s %d times, want once", subject, n)
		}
	}
}

// The eleventh session of Dispatch's followers read: a follow G of T, by a context that follows one
// topic fewer than CatchupTopicsMax, stores T's text and follower index key at its step 1 and is held
// there, on replica a, while a follow of another topic commits on replica b and takes the context's
// last place; G then resumes at its step 2 and is refused too_many_topics. The followers read lists
// no follower of T, and a collection pass more than 72 hours after deletes the index key and the
// text, which no head follows and no registration accepts.
func TestAFollowRefusedTooManyTopicsAfterItsStepOneLeavesNoFollowerAndItsIndexKeyIsCollected(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	c := r.contextOf(1, rigSession, 0)
	topic := followsForms[0] + ".>"
	text := collectionTopic(t, c.ctx, topic)
	var held atomic.Bool
	arrived, proceed := make(chan struct{}), make(chan struct{})
	clock := &collectionClock{}
	d := startDispatchCase(t, r, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketWritten: func(ctx context.Context, subject string) {
		if subject != "$KV."+native.ContextRecordsBucket+"."+text || !held.CompareAndSwap(false, true) {
			return
		}
		close(arrived)
		select {
		case <-proceed:
		case <-ctx.Done():
		}
	}}})
	c.registered(alphaTopic)
	fill := make([]string, listenerwire.CatchupTopicsMax-2)
	for i := range fill {
		fill[i] = fmt.Sprintf("notifications.test.follows.fill.%03d", i)
	}
	c.followed(fill...)
	g := newChangeID()
	following := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: g, Topics: []string{topic}}))
	testwait.Receive(t, "G's step 1 to store T's text", arrived)
	follower, _ := indexKeysOf(t, c, topic, false)
	stored := collectionPresent(t, r, follower)
	b := r.start("b", 2, replicaConfig{})
	last := newChangeID()
	commit, err := catchup.CollectionFollowForTest(testnats.Context(t), b.service, c.sid, c.ctx, last, []string{"notifications.test.follows.last"})
	for range unavailableRetries {
		if err == nil || catchup.ContextRefusalForTest(last, err).Refused != native.ContextRefusalUnavailable {
			break
		}
		commit, err = catchup.CollectionFollowForTest(testnats.Context(t), b.service, c.sid, c.ctx, last, []string{"notifications.test.follows.last"})
	}
	if err != nil || commit.Seq == 0 {
		t.Fatalf("the follow that takes the context's last place on replica b answered %+v, %v; want it stored", commit, err)
	}
	if err := b.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	close(proceed)
	got := testwait.Receive(t, "G's answer", following)
	if got.err != nil {
		t.Fatalf("G's answer: %v", got.err)
	}
	contextRefusedAs(t, "G, held while another follow took the last place", native.ContextRefusalTooManyTopics, got.answer.Result, got.answer.Refusal)
	digest, _ := native.TopicDigest(topic)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || slices.Contains(h.Value.Follows, digest) {
		t.Fatalf("the head after G's refusal is %+v, want the registration following no T", h)
	}
	if now := collectionPresent(t, r, follower); now.Sequence != stored.Sequence {
		t.Fatalf("T's follower index key is at %d after G's refusal, want G's step 1's at %d", now.Sequence, stored.Sequence)
	}
	if page := followsPage(t, followers(t, d, followsRequest(followsForms...))); len(page.Followers) != 0 {
		t.Errorf("followers of T = %+v, want none for the context whose follow of T was refused", page.Followers)
	}
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(d.a.service, catchup.CollectionAges{}))
	collectionDeleted(t, r, follower, "72h")
	collectionDeleted(t, r, text, "72h")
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

var unreadableFollowsFaults = []string{"index no message", "head no message", "listing", "bad value", "wrong ckey", "resolver"}

func TestEachUnreadableFollowsInputAnswersUnavailablePart1Of2(t *testing.T) {
	unreadableFollowsInputs(t, 1, 2)
}

func TestEachUnreadableFollowsInputAnswersUnavailablePart2Of2(t *testing.T) {
	unreadableFollowsInputs(t, 2, 2)
}

func unreadableFollowsInputs(t *testing.T, part, parts int) {
	for i, fault := range unreadableFollowsFaults {
		if i%parts == part-1 {
			t.Run(fault, func(t *testing.T) { unreadableFollowsInput(t, fault) })
		}
	}
}

func unreadableFollowsInput(t *testing.T, fault string) {
	t.Helper()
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
		if !loggedNaming(d.logs, subject) {
			t.Fatalf("no log line names the bad value of %s", subject)
		}
	}
}

func loggedNaming(logs *logLines, subject string) bool {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	for line := range strings.Lines(logs.buf.String()) {
		if strings.Contains(line, subject) {
			return true
		}
	}
	return false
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

// One followers read of ten unproved heads on one topic stores its replica's shared sync though a
// sibling candidate's failure ends the read: the sync's put is held until the read has canceled its
// candidates, the one that puts the sync among them. The read is refused unavailable, and once the
// source copies the sync the next read answers.
func TestAFollowersReadThatEndsWhileItPutsTheSharedSyncStoresIt(t *testing.T) {
	const topic = "notifications.quiet.shared"
	sessions := make([]string, 10)
	for n := range sessions {
		sessions[n] = fmt.Sprintf("ses_quiet_%d", n)
	}
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}, sessions: sessions})
	for _, sid := range sessions {
		c := r.contextOf(1, sid, 0)
		acceptingRegistration(t, r, c, topic+".>")
		writeFollowsIndexes(t, r, c.sid, c.ctx, topic+".>")
	}
	state := resolutionState{expireThrough: r.streamInfo(bus.Stream).State.LastSeq}
	state.expireRecords(t, r)
	pauseHeadSource(t, r, 1)
	var mu sync.Mutex
	var reading []context.Context
	d := startDispatchCase(t, r, tailLandingConfig(catchup.Hooks{LandingReading: func(ctx context.Context, _ string, _ uint64) {
		mu.Lock()
		defer mu.Unlock()
		reading = append(reading, ctx)
	}}))
	ended := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reading) > 1 && !slices.ContainsFunc(reading, func(ctx context.Context) bool { return ctx.Err() == nil })
	}
	var once sync.Once
	var canceled atomic.Bool
	t.Cleanup(catchup.PinnedClientForTest(d.a.service).HoldStoresForTest(func(write bus.StoredWrite) {
		if write.Subject != native.ContextSyncKeySubject {
			return
		}
		once.Do(func() { canceled.Store(testwait.HeldBeforeGiveUp(t, ended)) })
	}))
	followsUnavailable(t, followers(t, d, followsRequest(topic)))
	if !testwait.HeldBeforeGiveUp(t, canceled.Load) {
		t.Fatal("control: the followers read canceled no candidate while its shared sync was held")
	}
	if n := syncPuts(t, d.a); n > 1 {
		t.Fatalf("a followers read of ten unproved heads put %d syncs, want one", n)
	}
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return syncPut(t, r) != 0 }) {
		t.Fatal("the followers read stored no shared sync, and the replica puts no other for landing_wait")
	}
	resumeHeadSource(t, r, 1)
	awaitSyncLanded(t, r)
	followsPage(t, followers(t, d, followsRequest(topic)))
}

// A followers read of three pages names each session once, each page the largest prefix that fits,
// and a page reads the head of no session at or before its cursor. A page that holds the last
// session names no cursor.
func TestAFollowersReadPagesAtMost524288Bytes(t *testing.T) {
	d, forms, want := largeFollowersCase(t, replicaConfig{env: []string{catchup.FollowsRateSetting + "=1000"}})
	var mu sync.Mutex
	headsRead := map[string]bool{}
	headPrefix := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + "."
	answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if key, head := strings.CutPrefix(read.Subject, headPrefix); head {
			sid, _, _ := strings.Cut(key, ".")
			mu.Lock()
			headsRead[sid] = true
			mu.Unlock()
		}
		return leader()
	})
	var got []string
	var pageSessions int
	request := followsRequest(forms...)
	pages := 0
	for {
		answer := followers(t, d, request)
		page := followsPage(t, answer)
		mu.Lock()
		passed := 0
		for sid := range headsRead {
			if sid <= request.Cursor {
				passed++
			}
		}
		if passed != 0 || len(headsRead) < len(page.Followers) {
			t.Errorf("page %d of %d sessions read the heads of %d sessions, %d of them at or before its cursor, want none of those", pages+1, len(page.Followers), len(headsRead), passed)
		}
		clear(headsRead)
		mu.Unlock()
		if pages == 0 {
			pageSessions = len(page.Followers)
		}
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
	last := want[len(want)-pageSessions:]
	request = followsRequest(forms...)
	request.Cursor = want[len(want)-pageSessions-1]
	page := followsPage(t, followers(t, d, request))
	got = nil
	for _, entry := range page.Followers {
		got = append(got, entry.SessionID)
	}
	if !slices.Equal(got, last) || page.Cursor != "" {
		t.Errorf("the page of the last %d sessions named %d and the cursor %.12q, want them all and no cursor", len(last), len(got), page.Cursor)
	}
}

func largeFollowersCase(t *testing.T, config replicaConfig) (*dispatchCase, []string, []string) {
	t.Helper()
	d := newDispatchCase(t, rigConfig{}, config)
	prefixes := []string{"notifications.dispatch.issue.INFRA.INFRA-12.", "notifications.dispatch.issue.INFRA-12."}
	rest := strings.Repeat("x", 4030-len(prefixes[0]))
	forms := []string{prefixes[0] + rest, prefixes[1] + rest}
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
	requireDropped(t, d.logs, mark, func(subject string) bool {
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

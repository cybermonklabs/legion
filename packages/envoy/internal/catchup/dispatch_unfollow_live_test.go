//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// dispatchIdentity is the Dispatch identity of these tests: a dotted machine id, as a fully
// qualified host name is, in the listener's spelling, so the spelling is part of what they test.
var dispatchIdentity = bus.ListenerSpelling("dispatch.example.internal")

// dispatchPerson is the person each removal of these tests is asked by, unless a test says
// otherwise.
const dispatchPerson = "person-dispatch-test"

// issueOldForm is an issue topic in the old form, which an activation takes from a transfer's topic
// keys, and issueProjectForm its project form, the other form contracts.TopicForms gives.
const (
	issueOldForm     = "notifications.dispatch.issue.INFRA-12.>"
	issueProjectForm = "notifications.dispatch.issue.INFRA.INFRA-12.>"
)

// dispatchCase is a rig whose store account holds Dispatch's user of dispatchIdentity, one replica
// whose log it reads, and a connection of Dispatch's user.
type dispatchCase struct {
	t        *testing.T
	r        *rig
	a        *replica
	logs     *logLines
	dispatch *natsgo.Conn
}

// newDispatchCase starts the case's rig with config and its replica with replicaConfig, whose
// logger the case sets.
func newDispatchCase(t *testing.T, config rigConfig, replicaConfig replicaConfig) *dispatchCase {
	t.Helper()
	config.dispatchIdentities = append(config.dispatchIdentities, dispatchIdentity)
	r := newRig(t, config)
	return startDispatchCase(t, r, replicaConfig)
}

// startDispatchCase is newDispatchCase on a rig already made.
func startDispatchCase(t *testing.T, r *rig, replicaConfig replicaConfig) *dispatchCase {
	t.Helper()
	logs := &logLines{}
	replicaConfig.logger = slog.New(slog.NewJSONHandler(logs, nil))
	a := r.start("a", 0, replicaConfig)
	return &dispatchCase{t: t, r: r, a: a, logs: logs, dispatch: r.cluster.Connect(t, 2, r.cluster.Dispatch(t, dispatchIdentity))}
}

// endpoint is Dispatch's removal endpoint of dispatchIdentity.
func dispatchEndpoint(t *testing.T) string {
	t.Helper()
	subject, err := listenerwire.CatchupDispatchUnfollowSubject(dispatchIdentity)
	if err != nil {
		t.Fatalf("Dispatch's endpoint: %v", err)
	}
	return subject
}

// removal is Dispatch's removal of topics from session sid as change, asked by dispatchPerson.
func removal(sid, change string, topics ...string) listenerwire.CatchupDispatchUnfollowRequest {
	return listenerwire.CatchupDispatchUnfollowRequest{
		RequestID: newRequestID(),
		SessionID: sid,
		Topics:    topics,
		Change:    change,
		Asker:     listenerwire.CatchupDispatchAsker{Kind: listenerwire.CatchupAskerPerson, ID: dispatchPerson},
	}
}

// again is request sent again as Dispatch retries it: the same change under a new request id.
func again(request listenerwire.CatchupDispatchUnfollowRequest) listenerwire.CatchupDispatchUnfollowRequest {
	request.RequestID = newRequestID()
	return request
}

// send sends body as Dispatch's request, with a reply under Dispatch's reply prefix, and decodes its
// answer. A removal the replica will not answer fails the test as soon as the case's log says so
// (answerOf).
func (d *dispatchCase) send(body []byte) listenerwire.CatchupDispatchUnfollowAnswer {
	d.t.Helper()
	return answerOf(d.t, d.logs, dispatchEndpoint(d.t), d.sendAsync(body))
}

// sendAsync is send off the test's goroutine.
func (d *dispatchCase) sendAsync(body []byte) <-chan asked[listenerwire.CatchupDispatchUnfollowAnswer] {
	d.t.Helper()
	return requestAsync[listenerwire.CatchupDispatchUnfollowAnswer](d.t, d.dispatch, dispatchEndpoint(d.t), body)
}

// remove sends request and decodes its answer.
func (d *dispatchCase) remove(request listenerwire.CatchupDispatchUnfollowRequest) listenerwire.CatchupDispatchUnfollowAnswer {
	d.t.Helper()
	return d.send(encode(d.t, request))
}

// removedFrom fails t unless answer is request's result naming contexts and seq, 0 for none.
func removedFrom(t *testing.T, what string, request listenerwire.CatchupDispatchUnfollowRequest, answer listenerwire.CatchupDispatchUnfollowAnswer, contexts, seq uint64) {
	t.Helper()
	raw, _ := json.Marshal(answer)
	switch {
	case answer.RequestID != request.RequestID || answer.Result == nil:
		t.Fatalf("%s was answered %s, want a result for request %s", what, raw, request.RequestID)
	case answer.Result.Change != request.Change || answer.Result.Contexts != contexts:
		t.Errorf("%s was answered %s, want change %s and %d contexts", what, raw, request.Change, contexts)
	case seq == 0 && answer.Result.Seq != nil:
		t.Errorf("%s was answered %s, want no seq", what, raw)
	case seq != 0 && (answer.Result.Seq == nil || *answer.Result.Seq != seq):
		t.Errorf("%s was answered %s, want seq %d", what, raw, seq)
	}
}

// refusedRemoval fails t unless answer refuses request code, with the one-second retry where code is
// unavailable.
func refusedRemoval(t *testing.T, what string, requestID string, answer listenerwire.CatchupDispatchUnfollowAnswer, code listenerwire.CatchupRefusalCode) {
	t.Helper()
	retry := code == listenerwire.CatchupRefusalUnavailable
	if answer.RequestID != requestID || answer.Refusal == nil || answer.Refusal.Code != code ||
		retry != (answer.Refusal.RetryAfterMs != nil) || retry && *answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want the refusal %s of request %s", what, raw, code, requestID)
	}
}

// derivedOf is the change id a commit of Dispatch's change takes in c's context.
func derivedOf(t *testing.T, change string, c *contextClient) string {
	t.Helper()
	derived, err := listenerwire.CatchupDispatchUnfollowChangeID(change, c.ctx)
	if err != nil {
		t.Fatalf("the change id derived for %s: %v", c.ctx, err)
	}
	return derived
}

// bucketLast is the last sequence of the bucket's stream now.
func (d *dispatchCase) bucketLast() uint64 {
	d.t.Helper()
	return d.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
}

// unfollowedBy fails t unless c's head, read with the head decoder, which refuses a member it does
// not declare, holds the unfollow of topics under change as its newest change and follows only
// left, and returns the sequence of that change's commit record.
func unfollowedBy(t *testing.T, c *contextClient, change string, topics, left []string) uint64 {
	t.Helper()
	h := c.r.writer.Head(c.sid, c.ctx)
	var want []listenerwire.CatchupHeadTouch
	for _, digest := range slices.Sorted(slices.Values(topicDigests(t, topics))) {
		want = append(want, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: false}, B: true})
	}
	if h.Value == nil || h.Value.Change.ID != change || h.Value.Change.Kind != listenerwire.CatchupChangeUnfollow ||
		!slices.Equal(h.Value.Change.Topics, want) || !slices.Equal(h.Value.Follows, slices.Sorted(slices.Values(topicDigests(t, left)))) {
		raw, _ := json.Marshal(h.Value)
		t.Fatalf("the head of %s is %s, want the unfollow of %v under %s, following %v", c.ctx, raw, topics, change, left)
	}
	for _, record := range c.r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.ID == change {
			return record.Seq
		}
	}
	t.Fatalf("the head subject of %s holds no record of %s", c.ctx, change)
	return 0
}

// following reports whether c's head follows each of topics.
func following(t *testing.T, c *contextClient, topics ...string) bool {
	t.Helper()
	h := c.r.writer.Head(c.sid, c.ctx)
	if h.Value == nil {
		return false
	}
	for _, digest := range topicDigests(t, topics) {
		if !slices.Contains(h.Value.Follows, digest) {
			return false
		}
	}
	return true
}

// committedLines is the INFO line of each commit the replica logged for Dispatch's change, by
// context.
func (l *logLines) committedLines(change string) map[string][]map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string][]map[string]any{}
	for line := range strings.Lines(l.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["level"] == "INFO" && fields["change"] == change && fields["derived_change"] != nil {
			context, _ := fields["context"].(string)
			out[context] = append(out[context], fields)
		}
	}
	return out
}

// refusalLogged reports whether the replica logged a WARN line refusing Dispatch's change.
func (l *logLines) refusalLogged(change string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["level"] == "WARN" && fields["change"] == change && fields["identity"] == dispatchIdentity {
			return true
		}
	}
	return false
}

func TestDispatchsRemovalUnfollowsTheNamedTopicInEachContextThatFollowsIt(t *testing.T) {
	t.Run("two contexts follow it and a third does not", func(t *testing.T) {
		d := newDispatchCase(t, rigConfig{}, replicaConfig{})
		c1, c2, c3 := d.r.contextOf(1, rigSession, 0), d.r.contextOf(1, rigSession, 1), d.r.contextOf(1, rigSession, 2)
		c1.registered(alphaTopic, betaTopic)
		c2.registered(alphaTopic, betaTopic)
		c3.registered(betaTopic)
		third := d.r.writer.Head(c3.sid, c3.ctx)
		request := removal(rigSession, newChangeID(), alphaTopic)
		answer := d.remove(request)
		seq := uint64(0)
		for _, c := range []*contextClient{c1, c2} {
			derived := derivedOf(t, request.Change, c)
			committed := unfollowedBy(t, c, derived, []string{alphaTopic}, []string{betaTopic})
			seq = max(seq, committed)
			lines := d.logs.committedLines(request.Change)[c.ctx]
			if len(lines) == 0 {
				t.Fatalf("the replica logged no INFO line of the commit in %s", c.ctx)
			}
			for _, line := range lines {
				if line["identity"] != dispatchIdentity || line["asker_kind"] != string(listenerwire.CatchupAskerPerson) || line["asker"] != dispatchPerson ||
					line["session"] != rigSession || line["derived_change"] != derived || line["seq"] != float64(committed) {
					t.Errorf("the INFO line of the commit in %s is %v, want identity %s, a person asker %s, change %s, derived change %s and seq %d",
						c.ctx, line, dispatchIdentity, dispatchPerson, request.Change, derived, committed)
				}
			}
		}
		removedFrom(t, "the removal", request, answer, 2, seq)
		if h := d.r.writer.Head(c3.sid, c3.ctx); h.Revision != third.Revision {
			t.Errorf("the removal moved the head of C3, which follows no named topic, from %d to %d", third.Revision, h.Revision)
		}
		validation := expectRemovalValidation(t, d, 0, c1, c2, c3)
		retry := again(request)
		removedFrom(t, "the retry", retry, d.remove(retry), 2, seq)
		validation()
		for _, c := range []*contextClient{c1, c2} {
			if lines := d.logs.committedLines(request.Change)[c.ctx]; len(lines) == 0 {
				t.Errorf("after the retry the replica logged no INFO line of the commit in %s", c.ctx)
			}
		}
	})

	t.Run("a follow that has not landed", func(t *testing.T) {
		var armed atomic.Bool
		landing := make(chan string, 1)
		hooks := catchup.Hooks{LandingReading: func(_ context.Context, subject string, _ uint64) {
			if armed.CompareAndSwap(true, false) {
				landing <- subject
			}
		}, ClockSkew: new(time.Duration)}
		d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: hooks, env: []string{catchup.LandingWaitSetting + "=2s"}})
		c1, c2 := d.r.contextOf(1, rigSession, 0), d.r.contextOf(1, rigSession, 1)
		c1.registered(alphaTopic)
		c2.registered(betaTopic)
		pauseHeadSource(t, d.r, 1)
		follow := newChangeID()
		result, refusal := c2.followAs(follow, alphaTopic)
		contextRefusedAs(t, "the follow while the source is paused", native.ContextRefusalUnavailable, result, refusal)
		if h := d.r.writer.Head(c2.sid, c2.ctx); h.Value == nil || h.Value.Change.ID != follow {
			t.Fatalf("the follow while the source is paused left the head %+v, want its commit", h.Value)
		}
		request := removal(rigSession, newChangeID(), alphaTopic)
		refusedRemoval(t, "the removal while the source is paused", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
		retry := again(request)
		armed.Store(true)
		answer := d.sendAsync(encode(t, retry))
		testwait.Receive(t, "the retry's landing wait", landing)
		resumeHeadSource(t, d.r, 1)
		got := testwait.Receive(t, "the retry's answer", answer)
		if got.err != nil {
			t.Fatalf("the retry: %v", got.err)
		}
		removedFrom(t, "the retry once the source resumed", retry, got.answer, 2, max(
			unfollowedBy(t, c1, derivedOf(t, request.Change, c1), []string{alphaTopic}, nil),
			unfollowedBy(t, c2, derivedOf(t, request.Change, c2), []string{alphaTopic}, []string{betaTopic})))
	})

	t.Run("a context whose records have left", func(t *testing.T) {
		d := newDispatchCase(t, rigConfig{}, replicaConfig{})
		c4 := d.r.contextOf(1, rigSession, 0)
		c4.registered(alphaTopic, betaTopic)
		(resolutionState{c: c4, expireThrough: d.r.streamInfo(bus.Stream).State.LastSeq}).expireRecords(t, d.r)
		if records := c4.records(); len(records) != 0 {
			t.Fatalf("C4's head subject still holds %d records", len(records))
		}
		landSync(t, d.r)
		before := d.bucketLast()
		request := removal(rigSession, newChangeID(), alphaTopic)
		answer := d.remove(request)
		removedFrom(t, "the removal", request, answer, 1, unfollowedBy(t, c4, derivedOf(t, request.Change, c4), []string{alphaTopic}, []string{betaTopic}))
		if writes := bucketWritesBeforeHead(t, d, c4, before); len(writes) > 1 || len(writes) == 1 && writes[0] != native.ContextSyncKeySubject {
			t.Errorf("the removal wrote %v to the bucket before C4's commit, want at most the commit's one landing sync", writes)
		}
	})
}

// bucketWritesBeforeHead is each write the bucket's stream stored after seq and before the first
// write of c's head key: the subject of each message, or the sequence of one a later write of its
// key has removed.
func bucketWritesBeforeHead(t *testing.T, d *dispatchCase, c *contextClient, seq uint64) []string {
	t.Helper()
	head, err := native.ContextHeadKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	client := &bus.Client{Conn: d.r.operator}
	var writes []string
	for n, last := seq+1, d.bucketLast(); n <= last; n++ {
		msg, err := client.MessageAt(testnats.Context(t), catchuptest.ContextRecordsStream, n)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			writes = append(writes, fmt.Sprintf("a removed message at %d", n))
		case err != nil:
			t.Fatalf("read the bucket's message at %d: %v", n, err)
		case msg.Subject == head:
			return writes
		default:
			writes = append(writes, msg.Subject)
		}
	}
	t.Fatalf("the bucket stored no write of %s after %d", head, seq)
	return nil
}

// A lookup that cannot place a registered head by reads answers unavailable and writes nothing. With
// the source held behind C2's fresh follow of T1, the removal of T1 cannot place C2, so it commits
// no unfollow in C1 either. Where the bucket's restore began epoch 2, whose source is held, a head
// written after the restore is below the revisions of epoch 1's newest records, and no record of
// the current epoch places it.
func TestDispatchsLookupThatCannotPlaceAHeadAnswersUnavailableAndWritesNothing(t *testing.T) {
	t.Run("the source held behind a fresh head write", func(t *testing.T) {
		d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=500ms"}})
		c1, c2 := d.r.contextOf(1, rigSession, 0), d.r.contextOf(1, rigSession, 1)
		c1.registered(alphaTopic)
		c2.registered(betaTopic)
		pauseHeadSource(t, d.r, 1)
		result, refusal := c2.followAs(newChangeID(), alphaTopic)
		contextRefusedAs(t, "the follow while the source is paused", native.ContextRefusalUnavailable, result, refusal)
		before := d.bucketLast()
		request := removal(rigSession, newChangeID(), alphaTopic)
		refusedRemoval(t, "the removal while the source holds C2's follow", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
		if after := d.bucketLast(); after != before {
			t.Errorf("the removal that could not place C2 moved the bucket from %d to %d, want no write", before, after)
		}
	})
	t.Run("the newest sourced records an earlier epoch's", func(t *testing.T) {
		r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
		c := restoreHeadHistory(t, r, false)
		h := r.writer.Head(c.sid, c.ctx)
		following := *h.Value
		following.Follows = slices.Sorted(slices.Values(topicDigests(t, []string{alphaTopic})))
		r.writer.WriteHead(c.sid, c.ctx, following, h.Revision)
		d := startDispatchCase(t, r, recoveryReplicaConfig())
		before := d.bucketLast()
		request := removal(rigSession, newChangeID(), alphaTopic)
		refusedRemoval(t, "the removal whose head only the earlier epoch's records pass", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
		if after := d.bucketLast(); after != before {
			t.Errorf("the removal under the earlier epoch's records moved the bucket from %d to %d, want no write", before, after)
		}
	})
}

func TestDispatchsRemovalRefusesAnAskerOrASessionThatCannotBeNative(t *testing.T) {
	const other = "ses_dispatch_other"
	longest := "ses/=" + strings.Repeat("s", native.NativeSessionIDMaxBytes-len("ses/="))
	d := newDispatchCase(t, rigConfig{sessions: []string{other, longest}}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	o := d.r.contextOf(1, other, 0)
	o.registered(alphaTopic)
	l := d.r.contextOf(1, longest, 0)
	l.registered(alphaTopic)
	asked := func(sid string) listenerwire.CatchupDispatchUnfollowRequest {
		request := removal(sid, newChangeID(), alphaTopic)
		request.Asker = listenerwire.CatchupDispatchAsker{Kind: listenerwire.CatchupAskerSession, ID: sid}
		return request
	}
	request := asked(rigSession)
	answer := d.remove(request)
	removedFrom(t, "the removal the session asked for", request, answer, 1, unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil))

	second := d.r.contextOf(1, rigSession, 1)
	second.registered(alphaTopic)
	last, others, own := d.bucketLast(), d.r.writer.Head(o.sid, o.ctx), d.r.writer.Head(second.sid, second.ctx)
	anotherSession := removal(rigSession, newChangeID(), alphaTopic)
	anotherSession.Asker = listenerwire.CatchupDispatchAsker{Kind: listenerwire.CatchupAskerSession, ID: other}
	wildcard := removal("*", newChangeID(), alphaTopic)
	rows := []struct {
		name    string
		request listenerwire.CatchupDispatchUnfollowRequest
		code    listenerwire.CatchupRefusalCode
	}{
		{"a session asker that names another session", anotherSession, listenerwire.CatchupRefusalBadRequest},
		{"a sid of *", wildcard, listenerwire.CatchupRefusalNotNative},
		{"a sid of legion-daemon:INFRA", asked("legion-daemon:INFRA"), listenerwire.CatchupRefusalNotNative},
		{"a sid of >", removal(">", newChangeID(), alphaTopic), listenerwire.CatchupRefusalNotNative},
		{"a sid holding a dot", removal("ses.invalid", newChangeID(), alphaTopic), listenerwire.CatchupRefusalNotNative},
	}
	answers := make([]listenerwire.CatchupDispatchUnfollowAnswer, len(rows))
	for i, row := range rows {
		body, err := json.Marshal(row.request)
		if err != nil {
			t.Fatal(err)
		}
		if err := catchup.FlushForTest(testnats.Context(t), d.a.service); err != nil {
			t.Fatal(err)
		}
		before, pinnedBefore := len(d.a.subjects(t)), len(d.a.pinnedSubjects(t))
		answers[i] = d.send(body)
		removalBucketReads(t, d, before, pinnedBefore)
	}
	if after := d.bucketLast(); after != last {
		t.Errorf("the refused removals moved the bucket's last sequence from %d to %d", last, after)
	}
	if h := d.r.writer.Head(second.sid, second.ctx); h.Revision != own.Revision || !following(t, second, alphaTopic) {
		t.Errorf("the refused removals moved the session's second head from %d to %d", own.Revision, h.Revision)
	}
	if h := d.r.writer.Head(o.sid, o.ctx); h.Revision != others.Revision || !following(t, o, alphaTopic) {
		t.Errorf("the refused removals moved the other session's head from %d to %d", others.Revision, h.Revision)
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			refusedRemoval(t, row.name, row.request.RequestID, answers[i], row.code)
		})
	}

	longestRemoval := asked(longest)
	answer = d.remove(longestRemoval)
	if answer.Result == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("the removal of the longest native session's follow was answered %s, want its result", raw)
	}
	removedFrom(t, "the removal of the longest native session's follow", longestRemoval, answer, 1, unfollowedBy(t, l, derivedOf(t, longestRemoval.Change, l), []string{alphaTopic}, nil))
}

// Under the dispatch kind the replica serves Dispatch's unfollow and follows alone. Of the
// subscriptions the members list (subsz), the only subjects that take a request
// envoy.catchup.v1.<verb>.dispatch.<identity> are unfollow.dispatch.*, follows.dispatch.* and the
// stored reads' read.>, which answers a read under the kind bad_request; a follow, a registration
// and a retirement under the kind get no responder; and none of them moves the bucket.
func TestTheDispatchKindServesUnfollowAndFollows(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	d.r.cover(d.a)
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	prefix, err := listenerwire.CatchupDispatchReplyPrefix(dispatchIdentity)
	if err != nil {
		t.Fatalf("Dispatch's reply prefix: %v", err)
	}
	operator := d.r.cluster.Connect(t, 1, d.r.cluster.Operator, natsgo.CustomInboxPrefix(prefix))

	underDispatch := native.CatchupPrefix + "*." + listenerwire.CatchupDispatchKind + ".*"
	taking := map[string]bool{}
	for member := range d.r.cluster.Servers {
		for _, sub := range listedSubscriptions(t, d.r.cluster, member) {
			if natsserver.SubjectsCollide(sub.Subject, underDispatch) {
				taking[sub.Subject] = true
			}
		}
	}
	want := map[string]bool{
		listenerwire.CatchupDispatchUnfollowPattern:                        true,
		listenerwire.CatchupDispatchFollowsPattern:                         true,
		native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + ".>": true,
	}
	if !maps.Equal(taking, want) {
		t.Errorf("the subscriptions that take a request under the dispatch kind are %v, want unfollow, follows and the stored reads' read.>", slices.Sorted(maps.Keys(taking)))
	}

	last := d.bucketLast()
	for verb, body := range map[listenerwire.CatchupVerb][]byte{
		listenerwire.CatchupVerbFollow:   encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}),
		listenerwire.CatchupVerbRegister: encode(t, c.registerRequest(alphaTopic, betaTopic)),
		listenerwire.CatchupVerbRetire:   encode(t, listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: newChangeID()}),
	} {
		subject := native.CatchupPrefix + string(verb) + "." + listenerwire.CatchupDispatchKind + "." + dispatchIdentity
		if reply, err := operator.RequestWithContext(testnats.Context(t), subject, body); !errors.Is(err, natsgo.ErrNoResponders) {
			t.Errorf("a %s on %s was answered %v (%v), want no responder", verb, subject, reply, err)
		}
	}
	read := readAfter(alphaTopic, d.r.writer.NotificationsIdentity(), 0, 10)
	subject := native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + "." + listenerwire.CatchupDispatchKind + "." + dispatchIdentity
	msg, err := operator.RequestWithContext(testnats.Context(t), subject, encode(t, read))
	if err != nil {
		t.Fatalf("a stored read on %s: %v", subject, err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](msg.Data)
	if err != nil || answer.RequestID != read.RequestID {
		t.Fatalf("the stored read on %s was answered %q (%v)", subject, msg.Data, err)
	}
	refusedWith(t, "a stored read on "+subject, answer, listenerwire.CatchupRefusalBadRequest)
	if after := d.bucketLast(); after != last {
		t.Errorf("the requests under the dispatch kind moved the bucket's last sequence from %d to %d", last, after)
	}
}

// Dispatch's removal acts only on a request whose reply is under Dispatch's reply prefix of the
// subject's identity. A valid body with a reply under nats.go's _INBOX. from the operator, one a
// writer's push consumer delivers with a $JS.ACK. reply, and one Dispatch's user publishes with no
// reply each get no answer: the replica logs each refusal and publishes nothing on their replies,
// and no head and no key of the bucket moves. No subject the session account imports overlaps
// envoy.catchup.v1.*.dispatch.>.
func TestDispatchsRemovalActsOnlyOnARepliedRequestUnderItsOwnPrefix(t *testing.T) {
	for _, export := range listenerwire.CatchupSessionExports {
		if natsserver.SubjectsCollide(export.Subject, native.CatchupPrefix+"*."+listenerwire.CatchupDispatchKind+".>") {
			t.Errorf("the session export %s overlaps the dispatch kind", export.Subject)
		}
	}
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	head, last := d.r.writer.Head(c.sid, c.ctx), d.bucketLast()
	subject := dispatchEndpoint(t)
	body := encode(t, removal(rigSession, newChangeID(), alphaTopic))
	mark := d.r.mark(d.a)
	kind := listenerwire.CatchupDispatchKind
	drops := []sent{{kind, subject, "_INBOX.dispatch-test"}}
	if err := d.r.operator.PublishMsg(&natsgo.Msg{Subject: subject, Reply: drops[0].reply, Data: body}); err != nil {
		t.Fatalf("publish the removal with an _INBOX. reply: %v", err)
	}
	drops = append(drops, deliverByPushConsumer(t, d.r, kind, subject, body))
	if err := d.dispatch.Publish(subject, body); err != nil {
		t.Fatalf("publish the removal with no reply: %v", err)
	}
	if err := d.dispatch.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush Dispatch's publish: %v", err)
	}
	drops = append(drops, sent{kind, subject, ""})
	replies := repliesOf(drops)
	requireDropped(t, d.logs, mark, func(subject string) bool {
		return replies[subject] || strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".")
	}, drops...)
	if h := d.r.writer.Head(c.sid, c.ctx); h.Revision != head.Revision || !following(t, c, alphaTopic) {
		t.Errorf("the dropped removals moved the head from %d to %d", head.Revision, h.Revision)
	}
	if after := d.bucketLast(); after != last {
		t.Errorf("the dropped removals moved the bucket's last sequence from %d to %d", last, after)
	}
}

func TestDispatchsRemovalChangesNoContextInARecoveryState(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	unknown := r.contextOf(1, rigSession, 0)
	unknownRegistration(t, r, unknown, alphaTopic)
	d := startDispatchCase(t, r, replicaConfig{env: []string{catchup.ContextCapSetting + "=8"}})
	deleted, created, lost, retired := r.contextOf(1, rigSession, 1), r.contextOf(1, rigSession, 2), r.contextOf(1, rigSession, 3), r.contextOf(1, rigSession, 4)
	for _, c := range []*contextClient{deleted, created, lost, retired} {
		c.registered(alphaTopic)
	}
	head := r.writer.Head(deleted.sid, deleted.ctx)
	if _, err := r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: catchuptest.HeadKey(t, deleted.sid, deleted.ctx), Header: natsgo.Header{"KV-Operation": []string{"DEL"}}},
		jetstream.WithExpectLastSequencePerSubject(head.Revision)); err != nil {
		t.Fatalf("delete the head key of %s: %v", deleted.ctx, err)
	}
	r.writer.Landed(created.sid, created.ctx, r.writer.WriteHead(created.sid, created.ctx, listenerwire.CatchupContextCreation{Create: true}, r.writer.Head(created.sid, created.ctx).Revision))
	marked := r.writer.Head(lost.sid, lost.ctx)
	value := *marked.Value
	value.Lost = listenerwire.CatchupLostKept
	r.writer.Landed(lost.sid, lost.ctx, r.writer.WriteHead(lost.sid, lost.ctx, value, marked.Revision))
	retired.retired()
	if !following(t, retired, alphaTopic) || !following(t, lost, alphaTopic) || !following(t, unknown, alphaTopic) {
		t.Fatal("a context in a recovery state does not follow the topic its removal names")
	}

	validation := expectRemovalValidation(t, d, 0, unknown, deleted, created, lost, retired)
	removals, unknowns := fenceCounts(t, d.a.service, "dispatch_removal"), fenceCounts(t, d.a.service, "unknown")
	request := removal(rigSession, newChangeID(), alphaTopic)
	removedFrom(t, "the removal over contexts in recovery states", request, d.remove(request), 0, 0)
	validation()
	requireFenceCounts(t, d.a.service, "dispatch_removal", removals, map[string]int64{"acknowledged": 5})
	requireFenceCounts(t, d.a.service, "unknown", unknowns, nil)

	registered := r.contextOf(1, rigSession, 5)
	registered.registered(alphaTopic)
	retry := again(request)
	removedFrom(t, "the retry with one registered context that follows the topic", retry, d.remove(retry), 1,
		unfollowedBy(t, registered, derivedOf(t, request.Change, registered), []string{alphaTopic}, nil))
}

// Dispatch's removal at a full bucket answers unavailable with its retry at the bucket's refusal and
// commits nothing, since its commit is an ordinary write. Once room frees, the retry commits once.
func TestDispatchsRemovalAtAFullBucketAnswersUnavailableAndCommitsOnRetry(t *testing.T) {
	d := newDispatchCase(t, rigConfig{store: limitedContextRecords}, replicaConfig{env: []string{catchup.LandingWaitSetting + "=" + fullBucketLandingWait.String()}})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
	free := fillContextRecords(t, d.r)
	last := d.bucketLast()
	request := removal(rigSession, newChangeID(), alphaTopic)
	sent := time.Now()
	refusedRemoval(t, "the removal at a full bucket", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
	if waited := time.Since(sent); waited >= fullBucketLandingWait {
		t.Errorf("the removal at a full bucket answered unavailable after %s, want it at the bucket's refusal, before landing_wait %s", waited, fullBucketLandingWait)
	}
	if after := d.bucketLast(); after != last || !following(t, c, alphaTopic) {
		t.Errorf("the removal at a full bucket moved the bucket's last sequence from %d to %d", last, after)
	}

	free()
	writes := d.a.count(t, headKey)
	retry := again(request)
	removedFrom(t, "the retry once room freed", retry, d.remove(retry), 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil))
	if n := d.a.count(t, headKey) - writes; n != 1 {
		t.Errorf("the retry wrote the head key %d times, want its one commit", n)
	}
}

// Dispatch's removal whose one commit is refused unavailable once for a cause other than a full
// bucket, here a read of the generation key that draws no answer, so that step 2 cannot classify the
// context, answers unavailable with its retry and commits nothing, though nothing refuses the slot
// record's validation write: a removal answers success only once each following context's commit
// is done, and never takes a refused commit for a context with no follow in force. The context
// still follows the topic, and the retry commits once and names that one context.
func TestDispatchsRemovalWhoseCommitIsRefusedUnavailableAnswersUnavailableAndCommitsOnRetry(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	key, err := listenerwire.CatchupGenerationKey(d.r.writer.ContextRecordsIdentity())
	if err != nil {
		t.Fatal(err)
	}
	generation := "$KV." + native.ContextRecordsBucket + "." + key
	var refused atomic.Bool
	answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == generation && refused.CompareAndSwap(false, true) {
			return bus.SubjectMessage{}, fmt.Errorf("the read of %s drew no answer: %w", generation, context.DeadlineExceeded)
		}
		return leader()
	})
	headKey := catchuptest.HeadKey(t, c.sid, c.ctx)
	revision, before := d.r.writer.Head(c.sid, c.ctx).Revision, d.bucketLast()
	request := removal(rigSession, newChangeID(), alphaTopic)
	refusedRemoval(t, "the removal whose commit is refused unavailable", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
	if !refused.Load() {
		t.Fatal("the removal read no generation key, so nothing refused its commit")
	}
	if !following(t, c, alphaTopic) {
		t.Error("the removal whose commit is refused unavailable left the context not following T1")
	}
	committedNothing(t, d.r, c, "the removal whose commit is refused unavailable", revision, before)

	writes := d.a.count(t, headKey)
	retry := again(request)
	removedFrom(t, "the retry", retry, d.remove(retry), 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil))
	if n := d.a.count(t, headKey) - writes; n != 1 {
		t.Errorf("the retry wrote the head key %d times, want its one commit", n)
	}
}

// A writer hold and restore of envoy_context_records between one context's step 2 read and its
// commit of Dispatch's removal, on the replica's pinned connection (case 25k): the restore ends one
// revision below the head and writes its loss mark at the reused revision. The held commit ends with
// its connection, its subject crosses at most once, before the hold, the head keeps its loss mark,
// and Dispatch's retry under the same change id changes nothing in the context, which has no follow
// in force.
func TestDispatchsRemovalHeldAcrossARestoreLandsNothingAfterTheHold(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	logs := &logtest.Recorder{}
	hold := newBucketHold()
	a := r.start("a", 0, replicaConfig{hooks: holdHooks(r, 0, hold), logger: slog.New(logs)})
	t.Cleanup(hold.end)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	head := r.writer.Head(c.sid, c.ctx)
	r.writer.Landed(c.sid, c.ctx, head.Revision)
	h := &holdRun{t: t, r: r, a: a, c: c, logs: logs, hold: hold, head: head}
	d := &dispatchCase{t: t, r: r, a: a, dispatch: r.cluster.Connect(t, 2, r.cluster.Dispatch(t, dispatchIdentity))}
	h.arm(catchuptest.HeadKey(t, c.sid, c.ctx))
	request := removal(rigSession, newChangeID(), alphaTopic)
	answer := d.sendAsync(encode(t, request))
	h.writerHold()
	got := testwait.Receive(t, "the held removal's answer", answer)
	if got.err != nil {
		t.Fatalf("the held removal: %v", got.err)
	}
	refusedRemoval(t, "the held removal", request.RequestID, got.answer, listenerwire.CatchupRefusalUnavailable)
	h.ended(0, false)
	retry := again(request)
	removedFrom(t, "the retry over the lost head", retry, d.remove(retry), 0, 0)
	if after := r.writer.Head(c.sid, c.ctx); after.Revision != head.Revision || after.Value == nil || after.Value.Lost != listenerwire.CatchupLostKept {
		t.Errorf("the retry moved the lost head to %+v", after)
	}
}

func TestARetriedRemovalAfterAFollowAgainChangesNothing(t *testing.T) {
	removed := func(t *testing.T) (*dispatchCase, *contextClient, *contextClient, listenerwire.CatchupDispatchUnfollowRequest, uint64) {
		d := newDispatchCase(t, rigConfig{}, replicaConfig{})
		c1, c2 := d.r.contextOf(1, rigSession, 0), d.r.contextOf(1, rigSession, 1)
		c1.registered(alphaTopic, betaTopic)
		c2.registered(alphaTopic, betaTopic)
		request := removal(rigSession, newChangeID(), alphaTopic)
		answer := d.remove(request)
		seq := max(unfollowedBy(t, c1, derivedOf(t, request.Change, c1), []string{alphaTopic}, []string{betaTopic}),
			unfollowedBy(t, c2, derivedOf(t, request.Change, c2), []string{alphaTopic}, []string{betaTopic}))
		removedFrom(t, "the removal", request, answer, 2, seq)
		return d, c1, c2, request, seq
	}

	t.Run("the session follows the topic again", func(t *testing.T) {
		d, c1, c2, request, seq := removed(t)
		c1.followed(alphaTopic)
		validation := expectRemovalValidation(t, d, 0, c1, c2)
		retry := again(request)
		removedFrom(t, "the retry after the follow again", retry, d.remove(retry), 2, seq)
		if !following(t, c1, alphaTopic) {
			t.Error("the retry unfollowed the topic C1 follows again")
		}
		validation()
	})

	t.Run("the records of the removal have left", func(t *testing.T) {
		d, c1, c2, request, seq := removed(t)
		heads := []catchuptest.StoredHead{d.r.writer.Head(c1.sid, c1.ctx), d.r.writer.Head(c2.sid, c2.ctx)}
		(resolutionState{c: c1, expireThrough: max(seq, d.r.streamInfo(bus.Stream).State.LastSeq)}).expireRecords(t, d.r)
		validation := expectRemovalValidation(t, d, 2, c1, c2)
		retry := again(request)
		removedFrom(t, "the retry after the records left", retry, d.remove(retry), 2, 0)
		validation()
		for i, c := range []*contextClient{c1, c2} {
			if h := d.r.writer.Head(c.sid, c.ctx); h.Revision != heads[i].Revision {
				t.Errorf("the retry wrote a commit in %s: its head moved from %d to %d", c.ctx, heads[i].Revision, h.Revision)
			}
		}
	})
}

// A retried removal whose context holds its derived unfollow D as the head's newest change, under a
// later loss mark that repeats D at the very revision the mark names, as a restore of the bucket
// that reuses revisions writes it, answers D's own record's sequence: a loss mark is no change's own
// record, so its landing names no commit.
func TestARetriedRemovalUnderALossMarkAtItsRevisionAnswersItsOwnRecord(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic, betaTopic)
	request := removal(rigSession, newChangeID(), alphaTopic)
	answer := d.remove(request)
	seq := unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, []string{betaTopic})
	removedFrom(t, "the removal", request, answer, 1, seq)
	lossMarkAtItsRevision(t, d.r, c, listenerwire.CatchupLostKept)
	retry := again(request)
	removedFrom(t, "the retry under the loss mark at its revision", retry, d.remove(retry), 1, seq)
}

// Dispatch's removal matches each named topic in each of its forms (contracts.TopicForms), never as
// one string: a context activated from a transfer whose topic key names an issue topic in its old
// form follows that form, and Dispatch's removal of the topic's project form commits the context's
// unfollow of the old form and answers one context.
func TestDispatchsRemovalMatchesEachFormOfANamedTopic(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	a, histories, logs := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	c, _ := issueActivation(g)
	request := removal(rigSession, newChangeID(), issueProjectForm)
	removedFrom(t, "the removal of the project form", request, gateDispatch(g).remove(request), 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{issueOldForm}, nil))
}

func gateDispatch(g *gate) *dispatchCase {
	g.t.Helper()
	return &dispatchCase{t: g.t, r: g.r, a: g.a, logs: g.logs, dispatch: g.r.cluster.Connect(g.t, 2, g.r.cluster.Dispatch(g.t, dispatchIdentity))}
}

func issueActivation(g *gate) (*contextClient, native.Transfer) {
	g.t.Helper()
	transferID := id.New()
	g.histories.Set(g.sid, moved(g.t, transferID))
	key := g.key(native.TransferOpen, transferID, "")
	key.Commit.Topics = topicDigests(g.t, []string{issueOldForm})
	g.putFollowing(key, []string{issueOldForm})
	c, answer := g.register(0, nil)
	admitted(g.t, "the activation", answer)
	if !following(g.t, c, issueOldForm) {
		g.t.Fatalf("the activation does not follow the old form %s of its transfer's topic key", issueOldForm)
	}
	return c, key
}

func fencedOff(t *testing.T, d *dispatchCase, what string, request listenerwire.CatchupDispatchUnfollowRequest, answer listenerwire.CatchupDispatchUnfollowAnswer, c *contextClient, head catchuptest.StoredHead, last uint64, topic string) {
	t.Helper()
	if h := d.r.writer.Head(c.sid, c.ctx); h.Revision != head.Revision || !following(t, c, topic) {
		t.Errorf("%s moved the head of %s from %d to %d, want it still following %s at %d", what, c.ctx, head.Revision, h.Revision, topic, head.Revision)
	}
	if after := d.bucketLast(); after != last {
		t.Errorf("%s moved the bucket's last sequence from %d to %d, want no write", what, last, after)
	}
	refusedRemoval(t, what, request.RequestID, answer, listenerwire.CatchupRefusalUnavailable)
}

func servedAnswer(t *testing.T, what string, answer listenerwire.CatchupDispatchUnfollowAnswer) listenerwire.CatchupDispatchUnfollowAnswer {
	t.Helper()
	if answer.Result == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want its result", what, raw)
	}
	return answer
}

// (D14) Dispatch's removal of a follow of a session whose transfer key is activated reads the
// session's verified current profile, as its registrations do, and answers unavailable with its
// retry, committing nothing, where that profile is legacy, the move back's window between the
// compensating transition and aborted. S, moved under T1, activates C0 under T1's open key and,
// with T1's key then activated, registers C1, which follows beta, while native; once S's profile is
// legacy, the removal of beta answers unavailable with one warning, which names no transfer_pending
// refusal, C1 still follows beta and the bucket's stream does not move, and once T1's key is aborted
// the removal sent again is served and answers one context. A session R with no transfer key, whose
// every history read fails, has its removal served: no profile is read where the key is not
// activated.
func TestDispatchsRemovalAtAnActivatedKeyWaitsOutALegacyProfile(t *testing.T) {
	const movedSession, unkeyedSession = "ses_fence_moved", "ses_fence_unkeyed"
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}, sessions: []string{movedSession, unkeyedSession}})
	a, histories, logs := startGate(r)

	t.Run("a legacy profile at an activated key", func(t *testing.T) {
		g := &gate{t: t, r: r.on(t), a: a, histories: histories, logs: logs, sid: movedSession, keyState: native.TransferOpen}
		transferID := id.New()
		histories.Set(movedSession, moved(t, transferID))
		key := g.put(g.key(native.TransferOpen, transferID, ""))
		c0, answer := g.register(0, nil)
		g.activation(c0, answer, key)
		key.State = native.TransferActivated
		g.r.writer.Transfer(key)
		c1, answer := g.register(1, nil)
		g.ordinary(c1, answer)
		histories.Set(movedSession, movedBack(t, transferID))
		d := gateDispatch(g)
		head, last := g.r.writer.Head(c1.sid, c1.ctx), d.bucketLast()
		request := removal(movedSession, newChangeID(), betaTopic)
		warned := len(logs.naming("WARN", movedSession))
		fencedOff(t, d, "the removal at T1's activated key under a legacy profile", request, d.remove(request), c1, head, last, betaTopic)
		if lines := logs.naming("WARN", movedSession)[warned:]; len(lines) != 1 || strings.Contains(fmt.Sprint(lines[0]["error"]), string(listenerwire.CatchupRefusalTransferPending)) {
			t.Errorf("the removal at T1's activated key under a legacy profile logged %v, want one warning, naming no transfer_pending refusal", lines)
		}
		g.r.writer.Transfer(g.key(native.TransferAborted, transferID, ""))
		retry := again(request)
		what := "the removal sent again once T1's key is aborted"
		removedFrom(t, what, retry, servedAnswer(t, what, d.remove(retry)), 1,
			unfollowedBy(t, c1, derivedOf(t, request.Change, c1), []string{betaTopic}, nil))
	})

	t.Run("no transfer key while every history read fails", func(t *testing.T) {
		rt := r.on(t)
		c := rt.contextOf(1, unkeyedSession, 0)
		c.registered(alphaTopic)
		histories.Fail(unkeyedSession, errors.New("the chain's store does not answer"))
		d := &dispatchCase{t: t, r: rt, a: a, logs: logs, dispatch: rt.cluster.Connect(t, 2, rt.cluster.Dispatch(t, dispatchIdentity))}
		request := removal(unkeyedSession, newChangeID(), alphaTopic)
		what := "the removal of R, which has no transfer key"
		removedFrom(t, what, request, servedAnswer(t, what, d.remove(request)), 1,
			unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil))
	})
}

// (D14) D10 runs again at its session's activated transfer key: under a native profile the removal
// of the project form is served and answers one context, and with the profile read failing it
// answers unavailable with one warning and commits nothing. With its transfer key read failing
// through a seam of the pinned connection's reads, D10's removal answers unavailable and commits
// nothing, having read the key once and never taken the failed read as no key.
func TestDispatchsRemovalOfAMovedSessionReadsItsTransferKeyFirst(t *testing.T) {
	sessions := []string{"ses_fence_native", "ses_fence_unread", "ses_fence_key_failed"}
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}, sessions: sessions})
	a, histories, logs := startGate(r)
	activated := func(t *testing.T, sid string) (*gate, *contextClient) {
		t.Helper()
		g := &gate{t: t, r: r.on(t), a: a, histories: histories, logs: logs, sid: sid, keyState: native.TransferOpen}
		c, key := issueActivation(g)
		key.State = native.TransferActivated
		g.r.writer.Transfer(key)
		return g, c
	}

	t.Run("an activated key and a native profile", func(t *testing.T) {
		g, c := activated(t, sessions[0])
		request := removal(g.sid, newChangeID(), issueProjectForm)
		what := "the removal at an activated key under a native profile"
		removedFrom(t, what, request, servedAnswer(t, what, gateDispatch(g).remove(request)), 1,
			unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{issueOldForm}, nil))
	})

	t.Run("an activated key and a failing profile read", func(t *testing.T) {
		g, c := activated(t, sessions[1])
		histories.Fail(g.sid, errors.New("the chain's store does not answer"))
		d := gateDispatch(g)
		head, last := g.r.writer.Head(c.sid, c.ctx), d.bucketLast()
		request := removal(g.sid, newChangeID(), issueProjectForm)
		warned := len(logs.naming("WARN", g.sid))
		fencedOff(t, d, "the removal at an activated key whose profile read fails", request, d.remove(request), c, head, last, issueOldForm)
		if lines := logs.naming("WARN", g.sid)[warned:]; len(lines) != 1 {
			t.Errorf("the removal whose profile read fails logged %d warnings naming the session, want one: %v", len(lines), lines)
		}
	})

	t.Run("a failing transfer key read", func(t *testing.T) {
		g := &gate{t: t, r: r.on(t), a: a, histories: histories, logs: logs, sid: sessions[2], keyState: native.TransferOpen}
		c, _ := issueActivation(g)
		subject, err := native.TransferKeySubject(g.sid)
		if err != nil {
			t.Fatal(err)
		}
		var failed atomic.Int64
		answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Stream == "KV_"+native.TransfersBucket && read.Subject == subject {
				failed.Add(1)
				return bus.SubjectMessage{}, errors.New("the leader of envoy_transfers did not answer")
			}
			return leader()
		})
		d := gateDispatch(g)
		head, last := g.r.writer.Head(c.sid, c.ctx), d.bucketLast()
		request := removal(g.sid, newChangeID(), issueProjectForm)
		fencedOff(t, d, "the removal whose transfer key read fails", request, d.remove(request), c, head, last, issueOldForm)
		if n := failed.Load(); n != 1 {
			t.Errorf("the removal read the session's transfer key %d times, want once", n)
		}
	})
}

// (D14) Each attempt of Dispatch's removal reads the session's transfer key first, on its own
// pinned connection: S, moved under T1, activates C0 under T1's open key, and with T1's key
// activated under a native profile the removal of the project form passes its first attempt's
// fence. While that attempt validates S's slot record, S's profile turns legacy, as a move back's
// compensating transition makes it, and a write of the slot record refuses the validation. The
// attempt after it reads the key again, finds it activated under the legacy profile and answers
// unavailable with its retry, not the success of the first attempt's fence.
func TestDispatchsRemovalReadsTheTransferKeyAtEachAttempt(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	slot := slotSubject(t, rigSession)
	held, resume := make(chan struct{}), make(chan struct{})
	var armed, resumedOnce atomic.Bool
	resumed := func() {
		if resumedOnce.CompareAndSwap(false, true) {
			close(resume)
		}
	}
	histories, logs := catchuptest.NewHistories(), &logLines{}
	a := r.start("a", 0, replicaConfig{histories: histories, logger: slog.New(slog.NewJSONHandler(logs, nil)), hooks: catchup.Hooks{BucketWriting: func(ctx context.Context, subject string) {
		if subject != slot || !armed.CompareAndSwap(true, false) {
			return
		}
		close(held)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}}})
	t.Cleanup(resumed)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	_, key := issueActivation(g)
	key.State = native.TransferActivated
	r.writer.Transfer(key)
	subject, err := native.TransferKeySubject(rigSession)
	if err != nil {
		t.Fatal(err)
	}
	var keyReads atomic.Int64
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == "KV_"+native.TransfersBucket && read.Subject == subject {
			keyReads.Add(1)
		}
		return leader()
	})
	d := gateDispatch(g)
	request := removal(rigSession, newChangeID(), issueProjectForm)
	armed.Store(true)
	answer := d.sendAsync(encode(t, request))
	testwait.Receive(t, "the first attempt's validation of S's slot record", held)
	histories.Set(rigSession, movedBack(t, key.TransferID))
	slots, revision := slotRecord(t, r, rigSession)
	body, err := listenerwire.EncodeCatchup(slots)
	if err != nil {
		t.Fatal(err)
	}
	slotKey, err := native.ContextSlotKey(rigSession)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.WriteKey(slotKey, body, revision)
	resumed()
	got := testwait.Receive(t, "the removal's answer once its validation was refused", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	refusedRemoval(t, "the removal whose second attempt meets the move back", request.RequestID, got.answer, listenerwire.CatchupRefusalUnavailable)
	if n := keyReads.Load(); n != 2 {
		t.Errorf("the removal read the session's transfer key %d times, want once at each of its two attempts", n)
	}
}

// (D14) Catch-up started on a cluster with no envoy_transfers stays starting, naming the bucket,
// through two more of its reads of the missing bucket, stores no served key and subscribes no
// endpoint; once the test creates the bucket it serves. Once the test then deletes the bucket's
// stream, D10's removal answers unavailable and commits nothing: a lost bucket is a failed key read,
// never no transfer.
func TestDispatchsRemovalWaitsForEnvoyTransfersAndFailsOnceItIsLost(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	transfers := slices.IndexFunc(catchuptest.Stores(), func(store topology.Store) bool {
		return store.Bucket != nil && store.Bucket.Bucket == native.TransfersBucket
	})
	if transfers < 0 {
		t.Fatalf("the rig declares no store %s", native.TransfersBucket)
	}
	deleteTransfers := func() {
		t.Helper()
		if err := r.js.DeleteStream(testnats.Context(t), "KV_"+native.TransfersBucket); err != nil {
			t.Fatalf("delete the stream of %s: %v", native.TransfersBucket, err)
		}
	}
	deleteTransfers()
	histories, logs := catchuptest.NewHistories(), &logLines{}
	a := r.made("a", 0, replicaConfig{histories: histories, logger: slog.New(slog.NewJSONHandler(logs, nil))})
	started := launched(t, a)
	health := testwait.Until(t, "the starting replica to name "+native.TransfersBucket+", or to report healthy", func() (listenerwire.Health, bool) {
		health := a.service.Health()
		return health, health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthStarting && strings.Contains(health.Error, "bucket "+native.TransfersBucket)
	})
	if health.Status != listenerwire.HealthStarting {
		t.Fatalf("the replica started with no %s reports %+v, want it starting, naming the bucket", native.TransfersBucket, health)
	}
	testwait.Span(t, 2*catchup.RegistrationRetryWait+catchup.RegistrationRetryWait/2, "past two more reads of the missing "+native.TransfersBucket+" by the start, each of which fails; a start that gives up waiting reports no event the test could wait for")
	if health := a.service.Health(); health.Status != listenerwire.HealthStarting || !strings.Contains(health.Error, "bucket "+native.TransfersBucket) {
		t.Fatalf("after two more failed reads of %s the replica reports %+v, want it still starting, naming the bucket", native.TransfersBucket, health)
	}
	select {
	case err := <-started:
		t.Fatalf("the replica's Start returned %v while %s does not exist", err, native.TransfersBucket)
	default:
	}
	if msg := servedRecord(t, r); msg != nil {
		t.Errorf("while %s does not exist the served key holds the message at %d, want none", native.TransfersBucket, msg.Sequence)
	}
	requireNoAnswer(t, r, "while "+native.TransfersBucket+" does not exist")
	catchuptest.Create(t, r.cluster, catchuptest.Stores()[transfers])
	if err := testwait.Receive(t, "the replica's start once "+native.TransfersBucket+" exists", started); err != nil {
		t.Fatalf("the replica did not start once %s existed: %v", native.TransfersBucket, err)
	}
	testwait.Until(t, "the replica to serve its endpoints", func() (bool, bool) {
		serving := catchup.ServingForTest(a.service)
		return serving, serving
	})
	awaitServes(t, r)

	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	c, _ := issueActivation(g)
	d := gateDispatch(g)
	deleteTransfers()
	head, last := r.writer.Head(c.sid, c.ctx), d.bucketLast()
	request := removal(rigSession, newChangeID(), issueProjectForm)
	fencedOff(t, d, "the removal once "+native.TransfersBucket+" is lost", request, d.remove(request), c, head, last, issueOldForm)
}

// A removal whose read of the session's heads is partial, its read of the second context's head or
// its listing of the session's head keys held back, answers unavailable and unfollows nothing, and
// its retry once the hold ends removes the topic from both contexts. The held part ends at the
// replica's request timeout, well inside the removal's bound, so a build that went on from the heads
// it read would still write and answer its result in time.
func TestDispatchsRemovalAnswersUnavailableWhenItsHeadReadIsPartial(t *testing.T) {
	runs := []struct {
		name string
		hold func(t *testing.T, second *contextClient) (subject, contains string)
	}{
		{"the read of the second context's head", func(t *testing.T, second *contextClient) (string, string) {
			return "$JS.API.STREAM.MSG.GET." + catchuptest.ContextRecordsStream, fmt.Sprintf(`{"last_by_subj":%q}`, catchuptest.HeadKey(t, second.sid, second.ctx))
		}},
		{"the listing of the session's head keys", func(_ *testing.T, second *contextClient) (string, string) {
			filter := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + "." + second.sid + ".*"
			return "$JS.API.STREAM.INFO." + catchuptest.ContextRecordsStream, fmt.Sprintf(`"subjects_filter":%q`, filter)
		}},
	}
	var sessions []string
	for i := range runs {
		sessions = append(sessions, fmt.Sprintf("ses_partial_read_%02d", i))
	}
	config := unlandedReplicaConfig()
	config.hooks.RequestTimeout = 2 * time.Second
	d := newDispatchCase(t, rigConfig{sessions: sessions}, config)
	type partialRead struct {
		c1, c2  *contextClient
		held    *testnats.Withheld
		request listenerwire.CatchupDispatchUnfollowRequest
		answer  <-chan asked[listenerwire.CatchupDispatchUnfollowAnswer]
	}
	reads := make([]partialRead, len(runs))
	for i, run := range runs {
		p := &reads[i]
		p.c1, p.c2 = d.r.contextOf(1, sessions[i], 0), d.r.contextOf(1, sessions[i], 1)
		p.c1.registered(alphaTopic)
		p.c2.registered(alphaTopic)
		p.held = d.a.pinned.Withhold(run.hold(t, p.c2))
		t.Cleanup(p.held.Release)
	}
	last := d.bucketLast()
	for i := range reads {
		reads[i].request = removal(sessions[i], newChangeID(), alphaTopic)
		reads[i].answer = d.sendAsync(encode(t, reads[i].request))
	}
	for i, run := range runs {
		p := reads[i]
		refusedRemoval(t, "the removal whose head read is partial at "+run.name, p.request.RequestID, answerOf(t, d.logs, dispatchEndpoint(t), p.answer), listenerwire.CatchupRefusalUnavailable)
		testwait.Receive(t, "the held part of the head read, "+run.name, p.held.Held())
	}
	if after := d.bucketLast(); after != last {
		t.Errorf("the removals whose head reads are partial moved the bucket's last sequence from %d to %d", last, after)
	}
	for i, run := range runs {
		p := reads[i]
		if !following(t, p.c1, alphaTopic) || !following(t, p.c2, alphaTopic) {
			t.Errorf("the removal whose head read is partial at %s unfollowed T1", run.name)
		}
		p.held.Release()
		retry := again(p.request)
		removedFrom(t, "the retry once the hold of "+run.name+" ended", retry, d.remove(retry), 2, max(
			unfollowedBy(t, p.c1, derivedOf(t, p.request.Change, p.c1), []string{alphaTopic}, nil),
			unfollowedBy(t, p.c2, derivedOf(t, p.request.Change, p.c2), []string{alphaTopic}, nil)))
	}
}

func TestDispatchsRemovalRefusesAFoundChangeThatIsNotItsUnfollow(t *testing.T) {
	for _, run := range []struct {
		name  string
		build func(t *testing.T, c *contextClient, derived string)
	}{
		{"a follow under the derived id", func(t *testing.T, c *contextClient, derived string) {
			c.registered(betaTopic)
			result, refusal := c.followAs(derived, alphaTopic)
			stored(t, "the follow under the derived id", result, refusal)
		}},
		{"an unfollow of another topic under the derived id", func(t *testing.T, c *contextClient, derived string) {
			c.registered(alphaTopic, betaTopic)
			result, refusal := c.unfollowAs(derived, betaTopic)
			stored(t, "the unfollow of another topic under the derived id", result, refusal)
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			d := newDispatchCase(t, rigConfig{}, replicaConfig{})
			c := d.r.contextOf(1, rigSession, 0)
			request := removal(rigSession, newChangeID(), alphaTopic)
			run.build(t, c, derivedOf(t, request.Change, c))
			last := d.bucketLast()
			refusedRemoval(t, "the removal", request.RequestID, d.remove(request), listenerwire.CatchupRefusalBadRequest)
			if after := d.bucketLast(); after != last {
				t.Errorf("the refused removal moved the bucket's last sequence from %d to %d", last, after)
			}
			if !d.logs.refusalLogged(request.Change) {
				t.Error("the replica logged no refusal of the removal")
			}
			if !following(t, c, alphaTopic) {
				t.Error("after the refused removal C1 no longer follows T1")
			}
		})
	}

	t.Run("one form of an issue topic", func(t *testing.T) {
		d := newDispatchCase(t, rigConfig{}, replicaConfig{})
		c := d.r.contextOf(1, rigSession, 0)
		c.registered(issueOldForm)
		request := removal(rigSession, newChangeID(), issueProjectForm, gammaTopic)
		answer := d.remove(request)
		seq := unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{issueOldForm}, nil)
		removedFrom(t, "the removal", request, answer, 1, seq)
		validation := expectRemovalValidation(t, d, 0, c)
		retry := again(request)
		removedFrom(t, "the retry", retry, d.remove(retry), 1, seq)
		validation()
	})
}

// Dispatch's removal of a topic that a held context follows answers as the session's own unfollow
// does while the hold stands: unavailable with the hold's 10-second retry, counted once under
// reason context_held, with no write, and the context still follows the topic.
func TestDispatchsRemovalOfAHeldContextAnswersTheHoldsRetry(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	putContextHold(t, d.r, c, listenerwire.CatchupContextHold{Replica: "1111111111111111", Attempt: "2222222222222222"}, 0)
	last := d.bucketLast()
	request := removal(rigSession, newChangeID(), alphaTopic)
	answer := d.remove(request)
	if answer.RequestID != request.RequestID || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable ||
		answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != uint64(catchup.ContextHoldRenewEvery/time.Millisecond) {
		raw, _ := json.Marshal(answer)
		t.Fatalf("the removal of a held context was answered %s, want unavailable with the hold's %s retry", raw, catchup.ContextHoldRenewEvery)
	}
	if n := counter(t, d.a.service, `envoy_catchup_unavailable_answers_total{reason="context_held"}`); n != 1 {
		t.Errorf("context_held = %d, want one", n)
	}
	if after := d.bucketLast(); after != last {
		t.Errorf("the held removal moved the bucket's last sequence from %d to %d, want no write", last, after)
	}
	if !following(t, c, alphaTopic) {
		t.Error("after the held removal C1 no longer follows T1")
	}
}

func TestAFoundDispatchRemovalKeepsItsSequenceAndAuditWhenTheRegistrationIsUnknown(t *testing.T) {
	for _, later := range []bool{false, true} {
		name := "newest_change"
		if later {
			name = "later_follow"
		}
		t.Run(name, func(t *testing.T) {
			d := newDispatchCase(t, rigConfig{}, unlandedReplicaConfig())
			r := d.r
			c := r.contextOf(1, rigSession, 0)
			confirmedRegistration(t, d.a, c)
			registration := landedHead(t, r, c)
			cut := r.streamInfo(bus.Stream).State.LastSeq
			pauseHeadSource(t, r, 1)
			request := removal(c.sid, newChangeID(), alphaTopic)
			refusedRemoval(t, "the removal whose commit is waiting for the source", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil || h.Value.Change.ID != derivedOf(t, request.Change, c) {
				t.Fatalf("the timed-out removal left head %+v, want its committed derived change", h)
			}
			resumeHeadSource(t, r, 1)
			seq := r.writer.Landed(c.sid, c.ctx, h.Revision)
			if later {
				if commit, err := catchup.CollectionFollowForTest(testnats.Context(t), d.a.service, c.sid, c.ctx, newChangeID(), []string{alphaTopic}); err != nil || commit.Seq <= seq {
					t.Fatalf("the later follow answered %+v, %v, want its commit after %d", commit, err, seq)
				}
				h = r.writer.Head(c.sid, c.ctx)
			}
			ageOutThrough(t, r, cut)
			last := r.streamInfo(bus.Stream).State.LastSeq
			r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-removal-unrelated-archive", PreviousStreamID: "test-written-unrelated-archive", StreamID: "removal-unrelated-archive", RestoredThrough: last})
			catchuptest.AttachHeadSource(t, r.cluster, 2, h.Revision)
			testwait.Until(t, "the restored source to repeat the newest head", func() (uint64, bool) {
				for _, record := range r.writer.Records(c.sid, c.ctx) {
					if record.Revision == h.Revision && record.Seq > last {
						return record.Seq, true
					}
				}
				return 0, false
			})
			if resolution, err := catchup.ResolveForTest(testnats.Context(t), d.a.service, c.sid, c.ctx); err != nil || resolution.Outcome != listenerwire.CatchupResolutionUnknown {
				t.Fatalf("the registration at %d resolves %+v, %v, want unknown after its records expired under the unrelated archive", registration.Revision, resolution, err)
			}
			validation := expectRemovalValidation(t, d, 0, c)
			retry := again(request)
			removedFrom(t, "the retry whose found removal has no resolved registration pair", retry, d.remove(retry), 1, seq)
			validation()
			lines := d.logs.committedLines(request.Change)[c.ctx]
			if len(lines) == 0 {
				t.Fatal("the found committed removal has no INFO audit line")
			}
			for _, line := range lines {
				if line["identity"] != dispatchIdentity || line["asker_kind"] != string(request.Asker.Kind) || line["asker"] != request.Asker.ID ||
					line["session"] != c.sid || line["derived_change"] != derivedOf(t, request.Change, c) || line["seq"] != float64(seq) {
					t.Errorf("the found removal's audit is %+v, want its original commit %d and request identity", line, seq)
				}
			}
			if following(t, c, alphaTopic) != later {
				t.Errorf("the found removal changed the later follow: follows alpha=%v, want %v", following(t, c, alphaTopic), later)
			}
		})
	}
}

func TestAFoundDispatchRemovalRefusesAnUnavailableClassificationAfterALaterFollow(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	request := removal(c.sid, newChangeID(), alphaTopic)
	answer := d.remove(request)
	seq := unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil)
	removedFrom(t, "the removal", request, answer, 1, seq)
	c.followed(alphaTopic)
	key, err := listenerwire.CatchupGenerationKey(d.r.writer.ContextRecordsIdentity())
	if err != nil {
		t.Fatal(err)
	}
	var failed atomic.Int64
	restore := answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == "$KV."+native.ContextRecordsBucket+"."+key {
			failed.Add(1)
			return bus.SubjectMessage{}, context.DeadlineExceeded
		}
		return leader()
	})
	revision, last := d.r.writer.Head(c.sid, c.ctx).Revision, d.bucketLast()
	retry := again(request)
	refusedRemoval(t, "the found removal whose classification read failed", retry.RequestID, d.remove(retry), listenerwire.CatchupRefusalUnavailable)
	if failed.Load() == 0 {
		t.Fatal("the found removal read no failed generation key")
	}
	if after := d.bucketLast(); after != last {
		t.Errorf("the unavailable removal moved the bucket from %d to %d", last, after)
	}
	restore()
	validation := expectRemovalValidation(t, d, 0, c)
	retry = again(request)
	removedFrom(t, "the found removal once classification can read its generation key", retry, d.remove(retry), 1, seq)
	validation()
	if after := d.r.writer.Head(c.sid, c.ctx); after.Revision != revision || !following(t, c, alphaTopic) {
		t.Errorf("the found removal changed the later follow at %d: %+v", revision, after)
	}
}

func TestDispatchsRemovalRecoversAFoundCommitAfterAnInterposedRestoreInStep2(t *testing.T) {
	var armed atomic.Bool
	var target atomic.Pointer[string]
	held, resume := make(chan struct{}, 1), make(chan struct{})
	d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: catchup.Hooks{BucketWriting: func(ctx context.Context, subject string) {
		key := target.Load()
		if key == nil || subject != *key || !armed.CompareAndSwap(true, false) {
			return
		}
		held <- struct{}{}
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}}})
	defer close(resume)
	r := d.r
	c := r.contextOf(1, rigSession, 0)
	confirmedRegistration(t, d.a, c)
	h := landedHead(t, r, c)
	cut := r.streamInfo(bus.Stream).State.LastSeq
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	target.Store(&key)
	request := removal(c.sid, newChangeID(), alphaTopic)
	armed.Store(true)
	answer := d.sendAsync(encode(t, request))
	testwait.Receive(t, "the original removal after step 2 and before its conditional commit", held)
	value := *h.Value
	value.StatusBefore, value.Follows = value.Status, []string{}
	value.Change = listenerwire.CatchupHeadChange{
		ID: derivedOf(t, request.Change, c), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()},
		Kind: listenerwire.CatchupChangeUnfollow, Topics: []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: topicDigests(t, []string{alphaTopic})[0]}, B: true}},
	}
	revision := r.writer.WriteHead(c.sid, c.ctx, value, h.Revision)
	seq := r.writer.Landed(c.sid, c.ctx, revision)
	ageOutThrough(t, r, cut)
	last := r.streamInfo(bus.Stream).State.LastSeq
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-step2-unrelated-archive", PreviousStreamID: "test-written-unrelated-archive", StreamID: "step2-unrelated-archive", RestoredThrough: last})
	catchuptest.AttachHeadSource(t, r.cluster, 2, revision)
	testwait.Until(t, "the interposed restore's source to repeat the committed removal", func() (uint64, bool) {
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Revision == revision && record.Seq > last {
				return record.Seq, true
			}
		}
		return 0, false
	})
	if resolution, err := catchup.ResolveForTest(testnats.Context(t), d.a.service, c.sid, c.ctx); err != nil || resolution.Outcome != listenerwire.CatchupResolutionUnknown {
		t.Fatalf("the interposed restore resolves the registration %+v, %v, want unknown", resolution, err)
	}
	resume <- struct{}{}
	got := testwait.Receive(t, "the original removal's answer after its refused write and recovery lookup", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	removedFrom(t, "the removal that found its derived commit after the interposed restore", request, got.answer, 1, seq)
	if after := r.writer.Head(c.sid, c.ctx); after.Revision != revision {
		t.Errorf("the removal repeated its proven commit at %d with a new head revision %d", revision, after.Revision)
	}
	if lines := d.logs.committedLines(request.Change)[c.ctx]; !slices.ContainsFunc(lines, func(line map[string]any) bool {
		return line["seq"] == float64(seq) && line["derived_change"] == derivedOf(t, request.Change, c)
	}) {
		t.Errorf("the recovered commit at %d has no INFO audit line: %+v", seq, lines)
	}
}

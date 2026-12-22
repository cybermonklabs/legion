//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// Dispatch's removal unfollows the named topic in each context of the session that follows it.
// Contexts C1 and C2 follow T1 and T2, and C3 follows T2 alone: the removal of T1 for a person
// answers two contexts changed and the higher of C1's and C2's record sequences. C1 and C2 follow T2
// alone, each head's newest change is the unfollow of T1 under the change id derived from Dispatch's
// change and that context, and C3's head does not move; each commit logs one INFO line naming
// Dispatch's identity, the asker, Dispatch's change, the context, its derived change and the
// commit's seq. The retry under a new request id answers the same and writes nothing to the bucket.
// A removal while C2's follow of T1 has not landed answers unavailable, and its retry, whose landing
// wait sees the source resume, finds C2 from its head and answers both contexts. A context whose
// every record has left ENVOY_NOTIFICATIONS is found by its head key, its lookup writes nothing to
// the bucket, and its unfollow commits.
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
			if len(lines) != 1 {
				t.Fatalf("the replica logged %d INFO lines of the commit in %s, want one", len(lines), c.ctx)
			}
			line := lines[0]
			if line["identity"] != dispatchIdentity || line["asker_kind"] != string(listenerwire.CatchupAskerPerson) || line["asker"] != dispatchPerson ||
				line["session"] != rigSession || line["derived_change"] != derived || line["seq"] != float64(committed) {
				t.Errorf("the INFO line of the commit in %s is %v, want identity %s, a person asker %s, change %s, derived change %s and seq %d",
					c.ctx, line, dispatchIdentity, dispatchPerson, request.Change, derived, committed)
			}
		}
		removedFrom(t, "the removal", request, answer, 2, seq)
		if h := d.r.writer.Head(c3.sid, c3.ctx); h.Revision != third.Revision {
			t.Errorf("the removal moved the head of C3, which follows no named topic, from %d to %d", third.Revision, h.Revision)
		}
		last := d.bucketLast()
		retry := again(request)
		removedFrom(t, "the retry", retry, d.remove(retry), 2, seq)
		if after := d.bucketLast(); after != last {
			t.Errorf("the retry moved the bucket's last sequence from %d to %d", last, after)
		}
		for _, c := range []*contextClient{c1, c2} {
			if lines := d.logs.committedLines(request.Change)[c.ctx]; len(lines) != 1 {
				t.Errorf("after the retry the replica logged %d INFO lines of the commit in %s, want one", len(lines), c.ctx)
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
		d := newDispatchCase(t, rigConfig{}, replicaConfig{hooks: hooks, env: []string{catchup.LandingWaitSetting + "=5s"}})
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
		// The source runs on: a later bucket write lands, as the collector's fallback sync gives one
		// each hour, while every record of C4's own head subject has left.
		landSync(t, d.r)
		before := d.bucketLast()
		request := removal(rigSession, newChangeID(), alphaTopic)
		answer := d.remove(request)
		removedFrom(t, "the removal", request, answer, 1, unfollowedBy(t, c4, derivedOf(t, request.Change, c4), []string{alphaTopic}, []string{betaTopic}))
		// No record of C4's head is left, so the commit's own step-2 landing wait syncs once before
		// its head write; the lookup before it writes nothing.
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

// Dispatch's removal asked by the session itself names the session's own id: it commits. One whose
// session asker names another session is refused bad_request by the codec, and one whose sid is *,
// which another session's context would match, or legion-daemon:INFRA, a sid of the legacy path,
// not_native by the endpoint, each for its request id, before any read, and each writes nothing,
// although the session's second context and the other session's context each follow the topic
// they name. A native sid of NativeSessionIDMaxBytes that holds / and =, past the legacy rule's
// bound, is the endpoint's to remove: its session's context that follows the topic commits.
func TestDispatchsRemovalRefusesASessionAskerThatIsNotTheSession(t *testing.T) {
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
	}
	answers := make([]listenerwire.CatchupDispatchUnfollowAnswer, len(rows))
	for i, row := range rows {
		body, err := json.Marshal(row.request)
		if err != nil {
			t.Fatal(err)
		}
		answers[i] = d.send(body)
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

// The dispatch kind serves unfollow alone. The replica's $SRV.INFO answer lists one endpoint under
// the dispatch kind, Dispatch's removal. A valid follow, registration and retirement under
// dispatch.<identity>, each with a reply under Dispatch's reply prefix, get no responder, a stored
// read on read.dispatch.<identity> is refused bad_request by read-other-kinds, the one endpoint
// whose request count in $SRV.STATS the read raises, and none writes.
func TestTheDispatchKindServesUnfollowAlone(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	c := d.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	prefix, err := listenerwire.CatchupDispatchReplyPrefix(dispatchIdentity)
	if err != nil {
		t.Fatalf("Dispatch's reply prefix: %v", err)
	}
	operator := d.r.cluster.Connect(t, 1, d.r.cluster.Operator, natsgo.CustomInboxPrefix(prefix))

	msg, err := operator.RequestWithContext(testnats.Context(t), "$SRV.INFO."+catchup.ServiceName, nil)
	if err != nil {
		t.Fatalf("ask the replica for its $SRV.INFO: %v", err)
	}
	var info struct {
		Endpoints []struct {
			Name    string `json:"name"`
			Subject string `json:"subject"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal(msg.Data, &info); err != nil {
		t.Fatalf("decode the $SRV.INFO answer %q: %v", msg.Data, err)
	}
	var dispatchKind []string
	for _, endpoint := range info.Endpoints {
		// envoy.catchup.v1.<verb>.<kind>.<caller>: read-other-kinds' read.> names no kind of its own.
		if tokens := strings.Split(endpoint.Subject, "."); len(tokens) > 4 && tokens[4] == listenerwire.CatchupDispatchKind {
			dispatchKind = append(dispatchKind, endpoint.Subject)
		}
	}
	if !slices.Equal(dispatchKind, []string{listenerwire.CatchupDispatchUnfollowPattern}) {
		t.Errorf("the endpoints under the dispatch kind are %v, want %s alone", dispatchKind, listenerwire.CatchupDispatchUnfollowPattern)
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
	before := endpointRequests(t, operator)
	msg, err = operator.RequestWithContext(testnats.Context(t), subject, encode(t, read))
	if err != nil {
		t.Fatalf("a stored read on %s: %v", subject, err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](msg.Data)
	if err != nil || answer.RequestID != read.RequestID {
		t.Fatalf("the stored read on %s was answered %q (%v)", subject, msg.Data, err)
	}
	refusedWith(t, "a stored read on "+subject, answer, listenerwire.CatchupRefusalBadRequest)
	// NATS Services counts a request once its handler returns, and the endpoint's handler returns
	// once it has started the goroutine that answers, so the answer can come before the count.
	total := func(requests map[string]int) (n int) {
		for _, count := range requests {
			n += count
		}
		return n
	}
	counted := testwait.Until(t, "an endpoint's count of the stored read in $SRV.STATS", func() (map[string]int, bool) {
		counted := endpointRequests(t, operator)
		return counted, total(counted) > total(before)
	})
	if _, ok := counted["read-other-kinds"]; !ok {
		t.Errorf("$SRV.STATS lists the endpoints %v, and no read-other-kinds", counted)
	}
	for name, n := range counted {
		took, want := n-before[name], 0
		if name == "read-other-kinds" {
			want = 1
		}
		if took != want {
			t.Errorf("the endpoint %s took %d requests during the stored read on %s, want %d", name, took, subject, want)
		}
	}
	if after := d.bucketLast(); after != last {
		t.Errorf("the requests under the dispatch kind moved the bucket's last sequence from %d to %d", last, after)
	}
}

// endpointRequests is the request count of each endpoint, by name, in the replica's $SRV.STATS
// answer, asked as conn.
func endpointRequests(t *testing.T, conn *natsgo.Conn) map[string]int {
	t.Helper()
	msg, err := conn.RequestWithContext(testnats.Context(t), "$SRV.STATS."+catchup.ServiceName, nil)
	if err != nil {
		t.Fatalf("ask the replica for its $SRV.STATS: %v", err)
	}
	var stats struct {
		Endpoints []struct {
			Name        string `json:"name"`
			NumRequests int    `json:"num_requests"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal(msg.Data, &stats); err != nil {
		t.Fatalf("decode the $SRV.STATS answer %q: %v", msg.Data, err)
	}
	requests := make(map[string]int, len(stats.Endpoints))
	for _, endpoint := range stats.Endpoints {
		requests[endpoint.Name] = endpoint.NumRequests
	}
	return requests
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
	requireDropped(t, d.r, d.logs, mark, func(subject string) bool {
		return replies[subject] || strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".")
	}, drops...)
	if h := d.r.writer.Head(c.sid, c.ctx); h.Revision != head.Revision || !following(t, c, alphaTopic) {
		t.Errorf("the dropped removals moved the head from %d to %d", head.Revision, h.Revision)
	}
	if after := d.bucketLast(); after != last {
		t.Errorf("the dropped removals moved the bucket's last sequence from %d to %d", last, after)
	}
}

// Dispatch's removal changes nothing in a context in a recovery state, whose follow is not in force:
// a head key deleted, a creation record, a lost head, a retirement and a registration that the
// resolver gives unknown, each over a head that followed T1. The removal of T1 answers no context
// changed and no seq, and the bucket stores nothing but one read fence over each head whose unknown
// the removal's unfollow met, the lost head's and the unknown registration's (R7), each counted
// under the cause dispatch_removal and none under unknown. With one more registered context that
// follows T1, the retry answers that one context.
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

	last := d.bucketLast()
	fences := publishesOn(t, r, fenceSubject(t, rigSession))
	removals, unknowns := fenceCounts(t, d.a.service, "dispatch_removal"), fenceCounts(t, d.a.service, "unknown")
	request := removal(rigSession, newChangeID(), alphaTopic)
	removedFrom(t, "the removal over contexts in recovery states", request, d.remove(request), 0, 0)
	if after := d.bucketLast(); after != last+2 {
		t.Errorf("the removal over contexts in recovery states moved the bucket's last sequence from %d to %d, want its two read fences", last, after)
	}
	onlyLandingSyncs(t, r, "the removal over contexts in recovery states", last, fenceSubject(t, rigSession))
	if got := fences(); got != 2 {
		t.Errorf("the removal over contexts in recovery states wrote %d read fences, want 2", got)
	}
	requireFenceCounts(t, d.a.service, "dispatch_removal", removals, map[string]int64{"acknowledged": 2})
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
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: hold.writing}, logger: slog.New(logs)})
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

// A retried removal finds its own change and changes nothing more. After a removal of T1 from C1 and
// C2, the session follows T1 again in C1, with no block list in its way; the retry leaves C1
// following T1, writes no record and answers the same two contexts and seq. Where nothing changed
// either context after the removal and its two records have left ENVOY_NOTIFICATIONS, the retry
// finds each change in its head, answers two contexts and no seq, and writes no commit.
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
		d, c1, _, request, seq := removed(t)
		c1.followed(alphaTopic)
		last := d.bucketLast()
		retry := again(request)
		removedFrom(t, "the retry after the follow again", retry, d.remove(retry), 2, seq)
		if !following(t, c1, alphaTopic) {
			t.Error("the retry unfollowed the topic C1 follows again")
		}
		if after := d.bucketLast(); after != last {
			t.Errorf("the retry moved the bucket's last sequence from %d to %d", last, after)
		}
	})

	t.Run("the records of the removal have left", func(t *testing.T) {
		d, c1, c2, request, seq := removed(t)
		heads := []catchuptest.StoredHead{d.r.writer.Head(c1.sid, c1.ctx), d.r.writer.Head(c2.sid, c2.ctx)}
		(resolutionState{c: c1, expireThrough: max(seq, d.r.streamInfo(bus.Stream).State.LastSeq)}).expireRecords(t, d.r)
		retry := again(request)
		removedFrom(t, "the retry after the records left", retry, d.remove(retry), 2, 0)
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
	transferID := id.New()
	histories.Set(rigSession, moved(t, transferID))
	key := g.key(native.TransferOpen, transferID, "")
	key.Commit.Topics = topicDigests(t, []string{issueOldForm})
	g.putFollowing(key, []string{issueOldForm})
	c, answer := g.register(0, nil)
	admitted(t, "the activation", answer)
	if !following(t, c, issueOldForm) {
		t.Fatalf("the activation does not follow the old form %s of its transfer's topic key", issueOldForm)
	}
	d := &dispatchCase{t: t, r: r, a: a, logs: logs, dispatch: r.cluster.Connect(t, 2, r.cluster.Dispatch(t, dispatchIdentity))}
	request := removal(rigSession, newChangeID(), issueProjectForm)
	removedFrom(t, "the removal of the project form", request, d.remove(request), 1,
		unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{issueOldForm}, nil))
}

// Dispatch's removal partly read answers unavailable. C1 and C2 follow T1. The proxy of the
// replica's pinned connection holds back the part of the read of the session's head keys that would
// return C2's key, after the part that returns C1's, until it times out, and in a second run the
// first part: each removal answers unavailable with its retry, writes no commit and leaves the
// bucket's last sequence. Once the hold ends, the retry under the same change id commits in both.
func TestDispatchsRemovalAnswersUnavailableWhenItsHeadReadIsPartial(t *testing.T) {
	for _, run := range []struct {
		name string
		from func(first catchuptest.StoredHead) uint64
	}{
		{"the part that returns the second context", func(first catchuptest.StoredHead) uint64 { return first.Revision + 1 }},
		{"the first part", func(catchuptest.StoredHead) uint64 { return 1 }},
	} {
		t.Run(run.name, func(t *testing.T) {
			d := newDispatchCase(t, rigConfig{}, unlandedReplicaConfig())
			c1, c2 := d.r.contextOf(1, rigSession, 0), d.r.contextOf(1, rigSession, 1)
			c1.registered(alphaTopic)
			c2.registered(alphaTopic)
			first := d.r.writer.Head(c1.sid, c1.ctx)
			if second := d.r.writer.Head(c2.sid, c2.ctx); second.Revision < first.Revision {
				t.Fatalf("C2's head key is at %d, below C1's %d", second.Revision, first.Revision)
			}
			filter := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + "." + rigSession + ".*"
			held := d.a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+catchuptest.ContextRecordsStream, fmt.Sprintf(`{"seq":%d,"next_by_subj":%q}`, run.from(first), filter))
			last := d.bucketLast()
			request := removal(rigSession, newChangeID(), alphaTopic)
			refusedRemoval(t, "the removal whose head read is partial", request.RequestID, d.remove(request), listenerwire.CatchupRefusalUnavailable)
			testwait.Receive(t, "the held part of the head read", held.Held())
			if after := d.bucketLast(); after != last || !following(t, c1, alphaTopic) || !following(t, c2, alphaTopic) {
				t.Errorf("the removal whose head read is partial moved the bucket's last sequence from %d to %d", last, after)
			}
			held.Release()
			retry := again(request)
			removedFrom(t, "the retry once the hold ended", retry, d.remove(retry), 2, max(
				unfollowedBy(t, c1, derivedOf(t, request.Change, c1), []string{alphaTopic}, nil),
				unfollowedBy(t, c2, derivedOf(t, request.Change, c2), []string{alphaTopic}, nil)))
		})
	}
}

// A context that holds the change id derived from Dispatch's change under any change but Dispatch's
// removal refuses the whole removal: the session's follow of T1 in C1 under the derived id, and its
// unfollow of T2 under it, each make the removal of T1 answer bad_request, log the refusal and
// write nothing, and C1 still follows T1. A found unfollow touches only the forms its head followed:
// C1 follows one form of an issue topic and no form of T3, the removal of both commits that form's
// unfollow, and its retry finds it and answers the same count and seq, writing nothing.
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
		last := d.bucketLast()
		retry := again(request)
		removedFrom(t, "the retry", retry, d.remove(retry), 1, seq)
		if after := d.bucketLast(); after != last {
			t.Errorf("the retry moved the bucket's last sequence from %d to %d", last, after)
		}
	})
}

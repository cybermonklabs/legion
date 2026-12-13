//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// contextClient is one context of a session, connected through the session account as a native
// library connects, which sends its context's verbs through the session account's import and
// reads each answer.
type contextClient struct {
	t        *testing.T
	r        *rig
	conn     *natsgo.Conn
	sid, ctx string
	scope    string
	projects []string
}

// contextClient connects to member the context of session sid, one of the rig's sessions, whose
// token answer gave scope and projects and is not read-only: its context id is the hash of those
// (native.ContextID).
func (r *rig) contextClient(member int, sid, scope string, projects ...string) *contextClient {
	r.t.Helper()
	ctx, err := native.ContextID(sid, scope, false, projects)
	if err != nil {
		r.t.Fatalf("the context id of session %s: %v", sid, err)
	}
	conn := r.cluster.Connect(r.t, member, r.cluster.Session(r.t, sid, ctx))
	return &contextClient{t: r.t, r: r, conn: conn, sid: sid, ctx: ctx, scope: scope, projects: projects}
}

// contextOf is the context of session sid that sees catchuptest.CopyProject and the projects
// P01 to Pn, n being the context's index (contextProjects): so each index is a context of its own.
func (r *rig) contextOf(member int, sid string, index int) *contextClient {
	r.t.Helper()
	return r.contextClient(member, sid, "person", contextProjects(index)...)
}

// contextProjects are the projects of the context of index index of contextOf.
func contextProjects(index int) []string {
	projects := []string{catchuptest.CopyProject}
	for i := 1; i <= index; i++ {
		projects = append(projects, fmt.Sprintf("P%02d", i))
	}
	return projects
}

// contextIDOf is the id of the context of index index of session sid (contextOf).
func contextIDOf(t *testing.T, sid string, index int) string {
	t.Helper()
	ctx, err := native.ContextID(sid, "person", false, contextProjects(index))
	if err != nil {
		t.Fatalf("the context id of session %s: %v", sid, err)
	}
	return ctx
}

// subject is the subject of the context's verb.
func (c *contextClient) subject(verb listenerwire.CatchupVerb) string {
	c.t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), c.sid, c.ctx)
	if err != nil {
		c.t.Fatalf("the %s subject: %v", verb, err)
	}
	return subject
}

// contextSubject is the context's own record subject.
func (c *contextClient) contextSubject() string {
	c.t.Helper()
	subject, err := native.ContextSubject(c.sid, c.ctx)
	if err != nil {
		c.t.Fatalf("the context subject: %v", err)
	}
	return subject
}

// encode is v's catch-up encoding, failing t on an error.
func encode[T listenerwire.CatchupWireType](t *testing.T, v T) []byte {
	t.Helper()
	body, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	return body
}

// ask sends body on the context's verb subject through the import and decodes the answer as Ans.
func ask[Ans listenerwire.CatchupWireType](c *contextClient, verb listenerwire.CatchupVerb, body []byte) Ans {
	c.t.Helper()
	msg, err := c.conn.RequestWithContext(testnats.Context(c.t), c.subject(verb), body)
	if err != nil {
		c.t.Fatalf("send a %s request: %v", verb, err)
	}
	answer, err := listenerwire.DecodeCatchup[Ans](msg.Data)
	if err != nil {
		c.t.Fatalf("the %s answer %q does not decode: %v", verb, msg.Data, err)
	}
	return answer
}

// asked is an answer a request sent off the test's goroutine came back with.
type asked[Ans any] struct {
	answer Ans
	err    error
}

// askAsync sends body as ask does on a goroutine of its own, and delivers the answer, or why there
// is none, on the channel it returns.
func askAsync[Ans listenerwire.CatchupWireType](c *contextClient, verb listenerwire.CatchupVerb, body []byte) <-chan asked[Ans] {
	c.t.Helper()
	subject := c.subject(verb)
	ctx := testnats.Context(c.t)
	out := make(chan asked[Ans], 1)
	go func() {
		msg, err := c.conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			out <- asked[Ans]{err: err}
			return
		}
		answer, err := listenerwire.DecodeCatchup[Ans](msg.Data)
		out <- asked[Ans]{answer: answer, err: err}
	}()
	return out
}

// registerRequest is a registration of the context accepting topics, a fresh change under a fresh
// request id.
func (c *contextClient) registerRequest(topics ...string) listenerwire.CatchupRegisterRequest {
	return listenerwire.CatchupRegisterRequest{RequestID: newRequestID(), Change: newChangeID(), Scope: c.scope, Projects: c.projects, Topics: append([]string{}, topics...)}
}

// registerWith sends request and returns its answer, which must name its request id and, for a
// result, a commit answer of its change.
func (c *contextClient) registerWith(request listenerwire.CatchupRegisterRequest) listenerwire.CatchupRegisterAnswer {
	c.t.Helper()
	answer := ask[listenerwire.CatchupRegisterAnswer](c, listenerwire.CatchupVerbRegister, encode(c.t, request))
	if answer.RequestID != request.RequestID {
		c.t.Fatalf("the registration %s was answered for request %s", request.RequestID, answer.RequestID)
	}
	if answer.Result != nil && answer.Result.Commit.Change != request.Change {
		c.t.Fatalf("the registration of change %s was answered the commit answer of change %s", request.Change, answer.Result.Commit.Change)
	}
	return answer
}

// retryOf is request sent again as the library retries a change whose answer was lost: the same
// change under a fresh request id.
func retryOf(request listenerwire.CatchupRegisterRequest) listenerwire.CatchupRegisterRequest {
	request.RequestID = newRequestID()
	return request
}

// register registers the context accepting topics, and returns the answer.
func (c *contextClient) register(topics ...string) listenerwire.CatchupRegisterAnswer {
	c.t.Helper()
	return c.registerWith(c.registerRequest(topics...))
}

// registered registers the context accepting topics, and fails the test unless it is admitted.
func (c *contextClient) registered(topics ...string) listenerwire.CatchupRegisterResult {
	c.t.Helper()
	return admitted(c.t, "the registration of "+c.ctx, c.register(topics...))
}

// admitted fails t unless answer is a registration's result, and returns it.
func admitted(t *testing.T, what string, answer listenerwire.CatchupRegisterAnswer) listenerwire.CatchupRegisterResult {
	t.Helper()
	if answer.Result == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want a result", what, raw)
	}
	return *answer.Result
}

// changed fails c's test unless a change's answer, to the attempt requestID of the change change,
// names that attempt and, for a result, a commit answer of that change.
func (c *contextClient) changed(verb listenerwire.CatchupVerb, requestID, change, answeredID string, result *native.ContextCommitAnswer) {
	c.t.Helper()
	if answeredID != requestID {
		c.t.Fatalf("the %s %s was answered for request %s", verb, requestID, answeredID)
	}
	if result != nil && result.Change != change {
		c.t.Fatalf("the %s of change %s was answered the commit answer of change %s", verb, change, result.Change)
	}
}

// followAs sends a follow of topics as the change change, under a fresh request id, and returns its
// commit answer or its refusal.
func (c *contextClient) followAs(change string, topics ...string) (*native.ContextCommitAnswer, *listenerwire.CatchupRefusal) {
	c.t.Helper()
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: change, Topics: topics}
	answer := ask[listenerwire.CatchupFollowAnswer](c, listenerwire.CatchupVerbFollow, encode(c.t, request))
	c.changed(listenerwire.CatchupVerbFollow, request.RequestID, change, answer.RequestID, answer.Result)
	return answer.Result, answer.Refusal
}

// unfollowAs sends an unfollow of topics as the change change, under a fresh request id, and
// returns its commit answer or its refusal.
func (c *contextClient) unfollowAs(change string, topics ...string) (*native.ContextCommitAnswer, *listenerwire.CatchupRefusal) {
	c.t.Helper()
	request := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: change, Topics: topics}
	answer := ask[listenerwire.CatchupUnfollowAnswer](c, listenerwire.CatchupVerbUnfollow, encode(c.t, request))
	c.changed(listenerwire.CatchupVerbUnfollow, request.RequestID, change, answer.RequestID, answer.Result)
	return answer.Result, answer.Refusal
}

// retireAs sends the context's retirement as the change change, under a fresh request id, and
// returns its commit answer or its refusal.
func (c *contextClient) retireAs(change string) (*native.ContextCommitAnswer, *listenerwire.CatchupRefusal) {
	c.t.Helper()
	request := listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: change}
	answer := ask[listenerwire.CatchupRetireAnswer](c, listenerwire.CatchupVerbRetire, encode(c.t, request))
	c.changed(listenerwire.CatchupVerbRetire, request.RequestID, change, answer.RequestID, answer.Result)
	return answer.Result, answer.Refusal
}

// storedResult is the result of an operation that stores one record: a change's commit answer, or
// a dead letter's record result.
type storedResult interface {
	native.ContextCommitAnswer | listenerwire.CatchupRecordResult
}

// stored fails t unless an operation that stores one record answered a result, and returns the
// record's sequence: a commit answer's seq, or a record result's record_seq.
func stored[R storedResult](t *testing.T, what string, result *R, refusal *listenerwire.CatchupRefusal) uint64 {
	t.Helper()
	if result == nil {
		raw, _ := json.Marshal(refusal)
		t.Fatalf("%s was refused %s, want its record stored", what, raw)
	}
	switch r := any(*result).(type) {
	case native.ContextCommitAnswer:
		return r.Seq
	case listenerwire.CatchupRecordResult:
		return r.RecordSeq
	}
	t.Fatalf("%s answered the result %+v, which names no record", what, *result)
	return 0
}

// refusedAs fails t unless an operation was refused with code, and returns the refusal.
func refusedAs[R storedResult](t *testing.T, what string, code listenerwire.CatchupRefusalCode, result *R, refusal *listenerwire.CatchupRefusal) *listenerwire.CatchupRefusal {
	t.Helper()
	if refusal == nil || refusal.Code != code {
		raw, _ := json.Marshal(struct {
			Result  *R                           `json:"result"`
			Refusal *listenerwire.CatchupRefusal `json:"refusal"`
		}{result, refusal})
		t.Fatalf("%s was answered %s, want the refusal %s", what, raw, code)
	}
	return refusal
}

// followed follows topics, failing the test unless the follow is stored, and returns its sequence.
func (c *contextClient) followed(topics ...string) uint64 {
	c.t.Helper()
	result, refusal := c.followAs(newChangeID(), topics...)
	return stored(c.t, "the follow of "+strings.Join(topics, ", "), result, refusal)
}

// unfollowed unfollows topics, failing the test unless the unfollow is stored.
func (c *contextClient) unfollowed(topics ...string) uint64 {
	c.t.Helper()
	result, refusal := c.unfollowAs(newChangeID(), topics...)
	return stored(c.t, "the unfollow of "+strings.Join(topics, ", "), result, refusal)
}

// retired retires the context, failing the test unless the retirement is stored.
func (c *contextClient) retired() uint64 {
	c.t.Helper()
	result, refusal := c.retireAs(newChangeID())
	return stored(c.t, "the retirement of "+c.ctx, result, refusal)
}

// tailCheck sends the context's tail check and returns its answer.
func (c *contextClient) tailCheck() listenerwire.CatchupTailAnswer {
	c.t.Helper()
	requestID := newRequestID()
	answer := ask[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, encode(c.t, listenerwire.CatchupTailRequest{RequestID: requestID}))
	if answer.RequestID != requestID {
		c.t.Fatalf("the tail check %s was answered for request %s", requestID, answer.RequestID)
	}
	return answer
}

// storedRecord is one message of a context subject: its sequence, its record and its headers.
type storedRecord struct {
	seq    uint64
	record listenerwire.CatchupContextRecord
	header natsgo.Header
}

// records is every message the context subject of session sid's context ctx holds, in order, read
// at the stream's leader, each decoded as a context record.
func (r *rig) records(sid, ctx string) []storedRecord {
	r.t.Helper()
	subject, err := native.ContextSubject(sid, ctx)
	if err != nil {
		r.t.Fatalf("the context subject: %v", err)
	}
	var out []storedRecord
	for next := uint64(1); ; {
		msg, err := catchup.NextBySubject(testnats.Context(r.t), r.js, bus.Stream, subject, next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return out
		}
		if err != nil {
			r.t.Fatalf("read the records of %s from %d: %v", subject, next, err)
		}
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextRecord](msg.Data)
		if err != nil {
			r.t.Fatalf("the message %d of %s is no context record: %v", msg.Sequence, subject, err)
		}
		out = append(out, storedRecord{seq: msg.Sequence, record: record, header: msg.Header})
		next = msg.Sequence + 1
	}
}

// records is every record of the context's subject.
func (c *contextClient) records() []storedRecord {
	c.t.Helper()
	return c.r.records(c.sid, c.ctx)
}

// recordAt is the context's record at seq, failing the test when its subject holds none there.
func (c *contextClient) recordAt(seq uint64) storedRecord {
	c.t.Helper()
	for _, record := range c.records() {
		if record.seq == seq {
			return record
		}
	}
	c.t.Fatalf("the context subject %s holds no record at %d", c.contextSubject(), seq)
	return storedRecord{}
}

// noRecords fails t when the context's subject holds a record.
func (c *contextClient) noRecords(what string) {
	c.t.Helper()
	if records := c.records(); len(records) != 0 {
		c.t.Errorf("%s left %d records on %s, want none", what, len(records), c.contextSubject())
	}
}

// ownerRetirement is fan-out's owner retirement of a context whose state record holds, under the
// registration at registrationSeq, naming named as the record it read: a test-written record of
// fan-out's format, the parent design's "Context admission and eligibility", since no fan-out
// writes one yet. It carries the owner's term and no change id.
func ownerRetirement(record listenerwire.CatchupContextRecord, registrationSeq, named uint64) listenerwire.CatchupContextRecord {
	term := uint64(1)
	record.Kind, record.Change = listenerwire.CatchupContextOwnerRetirement, ""
	record.RegistrationSeq, record.Term, record.NamedSeq = &registrationSeq, &term, &named
	return record
}

// sameCommit reports whether two commit answers name the same change, positions, registration_stream
// and watermark.
func sameCommit(a, b native.ContextCommitAnswer) bool {
	return a.Change == b.Change && a.Seq == b.Seq && a.RegistrationSeq == b.RegistrationSeq &&
		a.RegistrationStream == b.RegistrationStream && a.Watermark.Seq == b.Watermark.Seq && a.Watermark.At.Equal(b.Watermark.At)
}

// counter is the value the service's /metrics serves for the counter name, 0 before its first
// count.
func counter(t *testing.T, service *catchup.Service, name string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), name+" "); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the counter %s reads %q: %v", name, value, err)
			}
			return n
		}
	}
	return 0
}

// A context record holds the context's whole accepted state as it stands after its operation, on
// the context's own subject, with no follow history: the registration its change, scope, projects,
// topics, kept pair and registration_stream, the SHA-256 of ENVOY_NOTIFICATIONS' identity its record
// landed under; a follow, an unfollow and the retirement their own change, the same scope, pair and
// registration_stream, the whole topic set after the change, and the registration's sequence; and
// none carries the fields of an owner's retirement or a transfer. Each change answers its commit
// answer: its change id, its record's sequence, and the registration's sequence, registration_stream
// and kept pair as watermark. So it is for a session id of native.NativeSessionIDMaxBytes, the
// longest the contracts admit, on the rig's servers, which keep nats-server's default 4,096-byte
// max_control_line: the session's request lines and subjects pass the server and the import, and
// each record is stored on its context subject, none refused for its length.
func TestAContextRecordHoldsTheWholeAcceptedState(t *testing.T) {
	longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	r := newRig(t, rigConfig{sessions: []string{longest}})
	r.start("a", 0, replicaConfig{})
	for _, sid := range []string{rigSession, longest} {
		t.Run(fmt.Sprintf("a session id of %d bytes", len(sid)), func(t *testing.T) {
			r := r.on(t)
			c := r.contextClient(1, sid, "person", catchuptest.CopyProject)
			registration := c.registered(betaTopic, alphaTopic)
			commitOf := func(what string, result *native.ContextCommitAnswer, refusal *listenerwire.CatchupRefusal) native.ContextCommitAnswer {
				stored(t, what, result, refusal)
				return *result
			}
			follow, refusal := c.followAs(newChangeID(), gammaTopic)
			followed := commitOf("the follow", follow, refusal)
			unfollow, refusal := c.unfollowAs(newChangeID(), alphaTopic)
			unfollowed := commitOf("the unfollow", unfollow, refusal)
			retirement, refusal := c.retireAs(newChangeID())
			retired := commitOf("the retirement", retirement, refusal)
			want := []struct {
				commit native.ContextCommitAnswer
				kind   listenerwire.CatchupContextRecordKind
				topics []string
			}{
				{registration.Commit, listenerwire.CatchupContextRegistration, []string{alphaTopic, betaTopic}},
				{followed, listenerwire.CatchupContextFollow, []string{alphaTopic, betaTopic, gammaTopic}},
				{unfollowed, listenerwire.CatchupContextUnfollow, []string{betaTopic, gammaTopic}},
				{retired, listenerwire.CatchupContextRetirement, []string{betaTopic, gammaTopic}},
			}
			records := c.records()
			if len(records) != len(want) {
				t.Fatalf("the context subject holds %d records, want one for each of its %d operations", len(records), len(want))
			}
			stream := r.writer.RegistrationStream()
			cut := registration.Commit.Seq
			for i, w := range want {
				got := records[i]
				record := got.record
				if got.seq != w.commit.Seq || record.Kind != w.kind || !slices.Equal(record.Topics, w.topics) {
					t.Errorf("record %d is a %s at %d with the topics %v, want a %s at %d with the whole accepted set %v", i, record.Kind, got.seq, record.Topics, w.kind, w.commit.Seq, w.topics)
				}
				if record.SessionID != sid || record.ContextID != c.ctx || record.Scope != c.scope || record.ReadOnly || !slices.Equal(record.Projects, c.projects) {
					t.Errorf("the %s record names session %s, context %s, scope %q, read_only %v and projects %v; want the context's own %s, %s, %q, false and %v",
						record.Kind, record.SessionID, record.ContextID, record.Scope, record.ReadOnly, record.Projects, sid, c.ctx, c.scope, c.projects)
				}
				watermark := registration.Commit.Watermark
				if record.MailboxStreamID != registration.MailboxStreamID || record.TailSeq != watermark.Seq || !record.TailAt.Equal(watermark.At) || record.RegistrationStream != stream {
					t.Errorf("the %s record keeps the pair %s/%d/%s under registration_stream %s, want the registration's %s/%d/%s under %s, the digest of ENVOY_NOTIFICATIONS' identity",
						record.Kind, record.MailboxStreamID, record.TailSeq, record.TailAt, record.RegistrationStream, registration.MailboxStreamID, watermark.Seq, watermark.At, stream)
				}
				wantRegistration := w.kind != listenerwire.CatchupContextRegistration
				if (record.RegistrationSeq != nil) != wantRegistration || (wantRegistration && *record.RegistrationSeq != cut) {
					t.Errorf("the %s record names the registration %v, want %d for every record after the registration and none on it", record.Kind, record.RegistrationSeq, cut)
				}
				if record.Change != w.commit.Change || record.Term != nil || record.NamedSeq != nil || record.Transfer != nil {
					t.Errorf("the %s record carries change %q, term %v, named sequence %v and transfer %v; want the change %s it answered and none of the rest", record.Kind, record.Change, record.Term, record.NamedSeq, record.Transfer, w.commit.Change)
				}
				if wantCommit := (native.ContextCommitAnswer{Change: w.commit.Change, Seq: got.seq, RegistrationSeq: cut, RegistrationStream: stream, Watermark: native.ContextWatermark{Seq: record.TailSeq, At: record.TailAt}}); !sameCommit(w.commit, wantCommit) {
					t.Errorf("the %s answered the commit answer %+v, want %+v: its record's sequence under the registration's cut, registration_stream and kept pair", record.Kind, w.commit, wantCommit)
				}
			}
		})
	}
}

// A write that races a newer record of its subject retries on it and loses no operation: while an
// unfollow of the service is between its read and its write, a test-written record lands on the
// subject, as another writer's newer record whose accepted set has one more topic; the unfollow's
// conditional write is refused, and its retry applies the unfollow to that newer record, so the
// record it stores keeps the topic the newer record added and drops the one it unfollowed.
func TestAWriteThatRacesARewriteRetriesOnTheNewerRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	// target is the subject whose writes the hook counts, and holds the first of; empty until the
	// registration is stored.
	var target atomic.Value
	target.Store("")
	var writes atomic.Int64
	arrived := make(chan struct{})
	proceed := make(chan struct{})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: func(ctx context.Context, subject string) {
		if subject != target.Load().(string) || writes.Add(1) > 1 {
			return
		}
		close(arrived)
		select {
		case <-proceed:
		case <-ctx.Done():
		}
	}}})
	c := r.contextClient(1, rigSession, "person", catchuptest.CopyProject)
	registration := c.registered(alphaTopic, betaTopic)
	subject := c.contextSubject()
	target.Store(subject)
	unfollow := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{alphaTopic}}
	answers := askAsync[listenerwire.CatchupUnfollowAnswer](c, listenerwire.CatchupVerbUnfollow, encode(t, unfollow))
	testwait.Receive(t, "the unfollow to reach its write", arrived)
	cut := registration.Commit.Seq
	newer := c.recordAt(cut).record
	newer.Kind, newer.Change, newer.Topics, newer.RegistrationSeq = listenerwire.CatchupContextFollow, newChangeID(), []string{alphaTopic, betaTopic, gammaTopic}, &cut
	newerSeq := r.writer.ContextRecord(newer)
	close(proceed)
	got := testwait.Receive(t, "the unfollow's answer", answers)
	if got.err != nil {
		t.Fatalf("the unfollow's answer: %v", got.err)
	}
	seq := stored(t, "the unfollow that raced a newer record", got.answer.Result, got.answer.Refusal)
	final := c.recordAt(seq).record
	if seq <= newerSeq || final.Kind != listenerwire.CatchupContextUnfollow || !slices.Equal(final.Topics, []string{betaTopic, gammaTopic}) || final.Change != unfollow.Change {
		t.Errorf("the unfollow stored a %s at %d with the topics %v, want an unfollow after the newer record %d with %v: the newer record's topic kept and the unfollowed one gone",
			final.Kind, seq, final.Topics, newerSeq, []string{betaTopic, gammaTopic})
	}
	if records := c.records(); len(records) != 3 {
		t.Errorf("the context subject holds %d records, want the registration, the newer record and one unfollow", len(records))
	}
	if n := writes.Load(); n < 2 {
		t.Errorf("the unfollow wrote once, want a retry after its first write was refused")
	}
}

// Topic 257 of a context is refused too_many_topics with no write: a registration of 256 topics is
// admitted with all of them; a follow of one topic more, a follow whose body asks 257 topics and a
// registration whose body asks 257 topics are each refused too_many_topics and store nothing. A
// body of 257 topics that the codec refuses for another cause as well is refused bad_request.
func Test256TopicsRegisterAnd257AnswerTooManyTopicsWithNoWrite(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	topics := make([]string, listenerwire.CatchupTopicsMax+1)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.topic%03d", i)
	}
	c := r.contextOf(1, rigSession, 0)
	registration := c.registered(topics[:listenerwire.CatchupTopicsMax]...)
	if got := c.recordAt(registration.Commit.Seq).record.Topics; len(got) != listenerwire.CatchupTopicsMax {
		t.Fatalf("the registration of %d topics stored %d", listenerwire.CatchupTopicsMax, len(got))
	}
	result, refusal := c.followAs(newChangeID(), topics[listenerwire.CatchupTopicsMax])
	refusedAs(t, "the follow of topic 257", listenerwire.CatchupRefusalTooManyTopics, result, refusal)

	// The encoder refuses 257 topics, so each such body is one of 256 topics with one more, and a
	// change of one more field where the body is to break another rule too.
	pastBound := func(request any, change map[string]any) []byte {
		t.Helper()
		var body map[string]any
		raw, err := json.Marshal(request)
		if err == nil {
			err = json.Unmarshal(raw, &body)
		}
		if err != nil {
			t.Fatalf("read the request as an object: %v", err)
		}
		body["topics"] = topics
		for name, value := range change {
			body[name] = value
		}
		if raw, err = json.Marshal(body); err != nil {
			t.Fatalf("encode the request of 257 topics: %v", err)
		}
		return raw
	}
	follow := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: topics[:1]}
	followed := ask[listenerwire.CatchupFollowAnswer](c, listenerwire.CatchupVerbFollow, pastBound(follow, nil))
	if followed.RequestID != follow.RequestID || followed.Refusal == nil || followed.Refusal.Code != listenerwire.CatchupRefusalTooManyTopics {
		t.Errorf("a follow whose body asks 257 topics was answered %s, want too_many_topics", encode(t, followed))
	}
	if records := c.records(); len(records) != 1 {
		t.Errorf("the refused follows left %d records, want the registration's alone", len(records))
	}

	wide := r.contextOf(1, rigSession, 1)
	request := wide.registerRequest(topics[:listenerwire.CatchupTopicsMax]...)
	answer := ask[listenerwire.CatchupRegisterAnswer](wide, listenerwire.CatchupVerbRegister, pastBound(request, nil))
	if answer.RequestID != request.RequestID || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalTooManyTopics {
		t.Errorf("a registration of 257 topics was answered %s, want too_many_topics", encode(t, answer))
	}
	// start comes after topics, so the codec meets the topics' bound first.
	broken := wide.registerRequest(topics[:listenerwire.CatchupTopicsMax]...)
	answer = ask[listenerwire.CatchupRegisterAnswer](wide, listenerwire.CatchupVerbRegister, pastBound(broken, map[string]any{"start": "early"}))
	if answer.RequestID != broken.RequestID || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
		t.Errorf("a registration of 257 topics whose start is no number was answered %s, want bad_request", encode(t, answer))
	}
	wide.noRecords("the registrations of 257 topics")
}

// Registrations racing for a session's last slot, held at their writes until all have read the
// session's records, take exactly the configured cap: one is admitted and the others are refused
// too_many_contexts, through two replicas. Each round fills the cap less one, then races three
// registrations; rounds go on until one has run its racers on both replicas.
func TestRacingRegistrationsOnTwoReplicasTakeExactlyTheCap(t *testing.T) {
	const rounds = 8
	const racers = 3
	var sessions []string
	for i := range rounds {
		sessions = append(sessions, fmt.Sprintf("ses_race_%d", i))
	}
	r := newRig(t, rigConfig{sessions: sessions})
	race := &barrier{}
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: race.hook("a")}})
	r.start("b", 1, replicaConfig{hooks: catchup.Hooks{RecordWriting: race.hook("b")}})
	bothReplicas := false
	for round := 0; round < rounds && !bothReplicas; round++ {
		sid := sessions[round]
		for i := range catchuptest.ContextCap - 1 {
			r.contextOf(i%3, sid, i).registered(alphaTopic)
		}
		var contexts []*contextClient
		var subjects []string
		for i := range racers {
			c := r.contextOf(i%3, sid, catchuptest.ContextCap-1+i)
			contexts = append(contexts, c)
			subjects = append(subjects, c.contextSubject())
		}
		race.arm(subjects)
		var answers []<-chan asked[listenerwire.CatchupRegisterAnswer]
		for _, c := range contexts {
			answers = append(answers, askAsync[listenerwire.CatchupRegisterAnswer](c, listenerwire.CatchupVerbRegister, encode(t, c.registerRequest(alphaTopic))))
		}
		admittedRacers, refusedRacers := 0, 0
		for i, ch := range answers {
			got := testwait.Receive(t, "a racing registration's answer", ch)
			switch {
			case got.err != nil:
				t.Fatalf("racer %d's answer: %v", i, got.err)
			case got.answer.Result != nil:
				admittedRacers++
			case got.answer.Refusal != nil && got.answer.Refusal.Code == listenerwire.CatchupRefusalTooManyContexts:
				refusedRacers++
			default:
				t.Fatalf("racer %d was answered %+v, want a result or too_many_contexts", i, got.answer)
			}
		}
		registered := 0
		for i := range catchuptest.ContextCap - 1 + racers {
			if len(r.records(sid, contextIDOf(t, sid, i))) > 0 {
				registered++
			}
		}
		if admittedRacers != 1 || refusedRacers != racers-1 || registered != catchuptest.ContextCap {
			t.Fatalf("round %d: %d racers admitted and %d refused too_many_contexts, %d contexts registered; want 1, %d and the cap %d",
				round, admittedRacers, refusedRacers, registered, racers-1, catchuptest.ContextCap)
		}
		bothReplicas = race.bothReplicas()
	}
	if !bothReplicas {
		t.Errorf("no round of %d ran its racing registrations on both replicas", rounds)
	}
}

// barrier holds the first write of each racing registration, on whichever replica runs it, until
// every racer of the round has reached its write, so every racer has read the session's records
// before any writes; a racer's later writes, after its first was refused, pass at once.
type barrier struct {
	mu       sync.Mutex
	racers   map[string]bool
	arrived  map[string]string
	complete chan struct{}
}

// arm starts a round whose racers write on subjects.
func (b *barrier) arm(subjects []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.racers, b.arrived, b.complete = map[string]bool{}, map[string]string{}, make(chan struct{})
	for _, subject := range subjects {
		b.racers[subject] = true
	}
}

// hook is the RecordWriting hook of the replica named name.
func (b *barrier) hook(name string) func(context.Context, string) {
	return func(ctx context.Context, subject string) {
		b.mu.Lock()
		if !b.racers[subject] {
			b.mu.Unlock()
			return
		}
		delete(b.racers, subject)
		b.arrived[subject] = name
		complete := b.complete
		if len(b.racers) == 0 {
			close(complete)
		}
		b.mu.Unlock()
		select {
		case <-complete:
		case <-ctx.Done():
		}
	}
}

// bothReplicas reports whether the round's racers reached their writes on two replicas.
func (b *barrier) bothReplicas() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	names := map[string]bool{}
	for _, name := range b.arrived {
		names[name] = true
	}
	return len(names) == 2
}

// No registration names another context to replace or retire: a context's registration whose
// scope hashes to another context of the session is refused scope_mismatch and stores nothing on
// either subject, and a registration whose body names another context in fields of no request
// registers its own subject's context alone, leaving the other registered as it was.
func TestARegistrationCannotNameAnotherContext(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	wider := r.contextClient(1, rigSession, "person", catchuptest.CopyProject, "OTHER")
	wider.registered(alphaTopic)
	narrower := r.contextClient(2, rigSession, "person", catchuptest.CopyProject)

	request := narrower.registerRequest(betaTopic)
	request.Projects = wider.projects
	if answer := narrower.registerWith(request); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalScopeMismatch {
		t.Errorf("a registration on %s with the scope of %s was answered %+v, want scope_mismatch", narrower.ctx, wider.ctx, answer)
	}
	narrower.noRecords("the registration with another context's scope")

	request = narrower.registerRequest(betaTopic)
	var body map[string]any
	if err := json.Unmarshal(encode(t, request), &body); err != nil {
		t.Fatalf("read the registration as an object: %v", err)
	}
	body["context_id"], body["replaces"], body["retires"] = wider.ctx, wider.ctx, wider.ctx
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the registration naming another context: %v", err)
	}
	answer := ask[listenerwire.CatchupRegisterAnswer](narrower, listenerwire.CatchupVerbRegister, raw)
	result := admitted(t, "the registration whose body names another context", answer)
	if got := narrower.recordAt(result.Commit.Seq).record; got.ContextID != narrower.ctx || !slices.Equal(got.Topics, []string{betaTopic}) {
		t.Errorf("the registration stored %+v, want its own context's with %s", got, betaTopic)
	}
	if records := wider.records(); len(records) != 1 || records[0].record.Kind != listenerwire.CatchupContextRegistration {
		t.Errorf("the other context's subject holds %d records after the registration that named it, want its own registration alone", len(records))
	}
	if tail := wider.tailCheck(); tail.Result == nil {
		t.Errorf("the other context's tail check answered %+v, want it still registered", tail)
	}
}

// A narrower context cannot retire a wider one: a retirement names no context but its request
// subject's, so the narrower context's retirement, whose body names the wider context in a field
// of no request, retires the narrower context alone, and the wider one stays registered.
func TestANarrowerContextCannotRetireAWiderContext(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	wider := r.contextClient(1, rigSession, "person", catchuptest.CopyProject, "OTHER")
	wider.registered(alphaTopic)
	narrower := r.contextClient(2, rigSession, "person", catchuptest.CopyProject)
	narrower.registered(alphaTopic)
	requestID := newRequestID()
	raw, err := json.Marshal(map[string]string{"request_id": requestID, "change": newChangeID(), "context_id": wider.ctx})
	if err != nil {
		t.Fatalf("encode the retirement naming the wider context: %v", err)
	}
	answer := ask[listenerwire.CatchupRetireAnswer](narrower, listenerwire.CatchupVerbRetire, raw)
	seq := stored(t, "the narrower context's retirement", answer.Result, answer.Refusal)
	if got := narrower.recordAt(seq).record; got.Kind != listenerwire.CatchupContextRetirement || got.ContextID != narrower.ctx {
		t.Errorf("the retirement stored %+v, want the narrower context's retirement", got)
	}
	if records := wider.records(); len(records) != 1 || records[0].record.Kind != listenerwire.CatchupContextRegistration {
		t.Errorf("the wider context's subject holds %d records, want its registration alone", len(records))
	}
	if tail := wider.tailCheck(); tail.Result == nil {
		t.Errorf("the wider context's tail check answered %+v, want it still registered", tail)
	}
	if tail := narrower.tailCheck(); tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalRetired {
		t.Errorf("the narrower context's tail check answered %+v, want retired", tail)
	}
}

// The service recomputes the context id from the scope, read_only and projects a registration
// supplies, and refuses each that does not hash to the request subject's context scope_mismatch,
// with no write; the supplied scope that does hash to it registers.
func TestASuppliedScopeThatDoesNotHashToCtxIsRefused(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextClient(1, rigSession, "person", catchuptest.CopyProject)
	for _, row := range []struct {
		name   string
		change func(*listenerwire.CatchupRegisterRequest)
	}{
		{"another scope", func(r *listenerwire.CatchupRegisterRequest) { r.Scope = "public" }},
		{"read_only", func(r *listenerwire.CatchupRegisterRequest) { r.ReadOnly = true }},
		{"one project more", func(r *listenerwire.CatchupRegisterRequest) { r.Projects = []string{catchuptest.CopyProject, "OTHER"} }},
		{"another project", func(r *listenerwire.CatchupRegisterRequest) { r.Projects = []string{"OTHER"} }},
		{"no project", func(r *listenerwire.CatchupRegisterRequest) { r.Projects = []string{} }},
	} {
		request := c.registerRequest(alphaTopic)
		row.change(&request)
		if answer := c.registerWith(request); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalScopeMismatch {
			t.Errorf("%s: the registration was answered %+v, want scope_mismatch", row.name, answer)
		}
	}
	c.noRecords("the registrations whose scope does not hash to the context")
	c.registered(alphaTopic)
}

// Each refusal of a registration names its cause and stores nothing: a topic of the CI lane, of
// Envoy's own families or of the daemon's agent-input family restricted_lane, another session's
// direct subject or a wildcard reaching one private_subject, each naming the topic; a scope that
// does not hash to the context scope_mismatch; a registration past the cap too_many_contexts; a
// session whose verified current profile is legacy transfer_pending, and one whose history read
// fails unavailable, each with its retry.
func TestEachRegistrationRefusalNamesItsCause(t *testing.T) {
	const legacySession, failingSession = "ses_refusal_legacy", "ses_refusal_failing"
	r := newRig(t, rigConfig{sessions: []string{legacySession, failingSession}})
	histories := catchuptest.NewHistories()
	histories.Set(legacySession, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}})
	histories.Fail(failingSession, errors.New("the chain's store did not answer"))
	r.start("a", 0, replicaConfig{histories: histories})
	token, err := listenerwire.LegionProjectToken(catchuptest.CopyProject)
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	input, err := native.AgentInputSubject(token, rigSession, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	for _, row := range []struct {
		topic string
		code  listenerwire.CatchupRefusalCode
	}{
		{"notifications.ci.github.run", listenerwire.CatchupRefusalRestrictedLane},
		{"notifications.envoy.context.>", listenerwire.CatchupRefusalRestrictedLane},
		{input, listenerwire.CatchupRefusalRestrictedLane},
		{contracts.AgentSubject(catchuptest.CopyProject, "ses_another_session"), listenerwire.CatchupRefusalPrivateSubject},
		{"notifications.agent.>", listenerwire.CatchupRefusalPrivateSubject},
	} {
		c := r.contextOf(1, rigSession, 0)
		answer := c.register(alphaTopic, row.topic)
		if answer.Refusal == nil || answer.Refusal.Code != row.code || answer.Refusal.Subject != row.topic {
			t.Errorf("a registration following %s was answered %+v, want %s naming it", row.topic, answer, row.code)
		}
		c.noRecords("the registration following " + row.topic)
	}

	c := r.contextOf(1, rigSession, 0)
	request := c.registerRequest(alphaTopic)
	request.Scope = "named"
	if answer := c.registerWith(request); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalScopeMismatch {
		t.Errorf("a registration whose scope does not hash to its context was answered %+v, want scope_mismatch", answer)
	}

	for i := range catchuptest.ContextCap {
		r.contextOf(1, rigSession, i).registered(alphaTopic)
	}
	past := r.contextOf(1, rigSession, catchuptest.ContextCap)
	if answer := past.register(alphaTopic); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalTooManyContexts {
		t.Errorf("a registration past the cap was answered %+v, want too_many_contexts", answer)
	}
	past.noRecords("the registration past the cap")

	for _, row := range []struct {
		sid  string
		code listenerwire.CatchupRefusalCode
	}{
		{legacySession, listenerwire.CatchupRefusalTransferPending},
		{failingSession, listenerwire.CatchupRefusalUnavailable},
	} {
		c := r.contextOf(1, row.sid, 0)
		answer := c.register(alphaTopic)
		if answer.Refusal == nil || answer.Refusal.Code != row.code || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			t.Errorf("the registration of %s was answered %+v, want %s with retry_after_ms %d", row.sid, answer, row.code, listenerwire.CatchupUnavailableRetryAfterMs)
		}
		c.noRecords("the registration of " + row.sid)
	}
}

// A follow of a subject the native path refuses is refused with its cause, naming it, and stores
// nothing; a follow or an unfollow of a context with no record is refused unknown, and of a retired
// context retired, naming its retirement.
func TestAFollowOfARefusedSubjectIsRefusedWithItsCause(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	token, err := listenerwire.LegionProjectToken(catchuptest.CopyProject)
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	input, err := native.AgentInputSubject(token, rigSession, native.AgentInputControl)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	for _, row := range []struct {
		topic string
		code  listenerwire.CatchupRefusalCode
	}{
		{"notifications.ci.>", listenerwire.CatchupRefusalRestrictedLane},
		{"notifications.envoy.deadletter.x.y", listenerwire.CatchupRefusalRestrictedLane},
		{input, listenerwire.CatchupRefusalRestrictedLane},
		{contracts.AgentSubject(catchuptest.CopyProject, "ses_another_session"), listenerwire.CatchupRefusalPrivateSubject},
		{contracts.LegacyAgentSubject("ses_another_session"), listenerwire.CatchupRefusalPrivateSubject},
		{"notifications.agent.*.*", listenerwire.CatchupRefusalPrivateSubject},
	} {
		result, refusal := c.followAs(newChangeID(), betaTopic, row.topic)
		if refusal := refusedAs(t, "the follow of "+row.topic, row.code, result, refusal); refusal.Subject != row.topic {
			t.Errorf("the follow of %s was refused naming %q, want the topic", row.topic, refusal.Subject)
		}
	}
	if records := c.records(); len(records) != 1 {
		t.Errorf("the refused follows left %d records, want the registration's alone", len(records))
	}

	unknown := r.contextOf(1, rigSession, 1)
	result, refusal := unknown.followAs(newChangeID(), betaTopic)
	refusedAs(t, "a follow of a context with no record", listenerwire.CatchupRefusalUnknown, result, refusal)
	result, refusal = unknown.unfollowAs(newChangeID(), betaTopic)
	refusedAs(t, "an unfollow of a context with no record", listenerwire.CatchupRefusalUnknown, result, refusal)
	unknown.noRecords("the follow and unfollow of a context with no record")

	retirement := c.retired()
	result, refusal = c.followAs(newChangeID(), betaTopic)
	if refusal := refusedAs(t, "a follow of a retired context", listenerwire.CatchupRefusalRetired, result, refusal); refusal.RetirementSeq == nil || *refusal.RetirementSeq != retirement {
		t.Errorf("the follow of a retired context was refused naming %v, want its retirement %d", refusal.RetirementSeq, retirement)
	}
}

// An owner's retirement that names the record just before it takes effect: the tail check answers
// retired naming it, and its context leaves admission's count, so a registration past the cap
// before it is admitted after it.
func TestAnEffectiveOwnerRetirementAnswersRetiredAndFreesItsSlot(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	var contexts []*contextClient
	var registrations []uint64
	for i := range catchuptest.ContextCap {
		c := r.contextOf(1, rigSession, i)
		contexts = append(contexts, c)
		registrations = append(registrations, c.registered(alphaTopic).Commit.Seq)
	}
	past := r.contextOf(1, rigSession, catchuptest.ContextCap)
	if answer := past.register(alphaTopic); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalTooManyContexts {
		t.Fatalf("the registration past the cap was answered %+v, want too_many_contexts", answer)
	}
	owner := r.writer.ContextRecord(ownerRetirement(contexts[0].recordAt(registrations[0]).record, registrations[0], registrations[0]))
	if tail := contexts[0].tailCheck(); tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalRetired || tail.Refusal.RetirementSeq == nil || *tail.Refusal.RetirementSeq != owner {
		t.Errorf("the tail check of the context its owner retired answered %+v, want retired naming %d", tail, owner)
	}
	past.registered(alphaTopic)
}

// An owner's retirement that names an older record than the one just before it takes no effect:
// the record before it stays in force, so the tail check answers the context's tail and not
// retired, the context stays in admission's count, and a registration past the cap is still
// refused too_many_contexts.
func TestAVoidOwnerRetirementNeitherAnswersRetiredNorLeavesTheCount(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	var contexts []*contextClient
	var registrations []uint64
	for i := range catchuptest.ContextCap {
		c := r.contextOf(1, rigSession, i)
		contexts = append(contexts, c)
		registrations = append(registrations, c.registered(alphaTopic).Commit.Seq)
	}
	follow := contexts[0].followed(betaTopic)
	r.writer.ContextRecord(ownerRetirement(contexts[0].recordAt(follow).record, registrations[0], registrations[0]))
	if tail := contexts[0].tailCheck(); tail.Result == nil {
		t.Errorf("the tail check under a void owner's retirement answered %+v, want the context's tail", tail)
	}
	past := r.contextOf(1, rigSession, catchuptest.ContextCap)
	if answer := past.register(alphaTopic); answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalTooManyContexts {
		t.Errorf("a registration past the cap under a void owner's retirement was answered %+v, want too_many_contexts", answer)
	}
	past.noRecords("the registration past the cap")
}

// A context retired by its owner's record of fan-out's format answers retired at the tail check,
// naming that record's position, and so does a context the service retired, naming its own
// retirement.
func TestAContextRetiredByAnOwnerRecordAnswersRetiredWithItsPosition(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	owned := r.contextOf(1, rigSession, 0)
	registration := owned.registered(alphaTopic).Commit.Seq
	owner := r.writer.ContextRecord(ownerRetirement(owned.recordAt(registration).record, registration, registration))
	if tail := owned.tailCheck(); tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalRetired || tail.Refusal.RetirementSeq == nil || *tail.Refusal.RetirementSeq != owner {
		t.Errorf("the tail check of the context its owner retired answered %+v, want retired naming %d", tail, owner)
	}
	self := r.contextOf(1, rigSession, 1)
	self.registered(alphaTopic)
	retirement := self.retired()
	if tail := self.tailCheck(); tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalRetired || tail.Refusal.RetirementSeq == nil || *tail.Refusal.RetirementSeq != retirement {
		t.Errorf("the tail check of the retired context answered %+v, want retired naming %d", tail, retirement)
	}
}

// A context subject with no record answers unknown at the tail check, and its retirement unknown
// too; neither stores a record.
func TestAContextSubjectWithNoRecordAnswersUnknown(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	if tail := c.tailCheck(); tail.Refusal == nil || tail.Refusal.Code != listenerwire.CatchupRefusalUnknown {
		t.Errorf("the tail check of a context with no record answered %+v, want unknown", tail)
	}
	result, refusal := c.retireAs(newChangeID())
	refusedAs(t, "the retirement of a context with no record", listenerwire.CatchupRefusalUnknown, result, refusal)
	c.noRecords("the tail check and the retirement of a context with no record")
}

// A retry of a registration whose answer was lost, the same change under a fresh request id,
// returns the registration's first commit answer and pair, not a fresh capture, and writes no second
// record; a registration of the context already registered under another change stores nothing
// either, and answers the registration in force under its own change id.
func TestARetriedRegistrationReturnsItsFirstPairAndWritesNoSecondRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	request := c.registerRequest(alphaTopic)
	first := admitted(t, "the registration", c.registerWith(request))
	later := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.ctx})
	retry := admitted(t, "the retried registration", c.registerWith(retryOf(request)))
	if !sameCommit(retry.Commit, first.Commit) || retry.MailboxStreamID != first.MailboxStreamID {
		t.Errorf("the retry answered the commit answer %+v under %s, want the first registration's %+v under %s, captured before the copy %d",
			retry.Commit, retry.MailboxStreamID, first.Commit, first.MailboxStreamID, later)
	}
	other := admitted(t, "the registration under another change", c.register(alphaTopic))
	if other.Commit.Seq != first.Commit.Seq || other.Commit.RegistrationSeq != first.Commit.RegistrationSeq ||
		other.Commit.Watermark.Seq != first.Commit.Watermark.Seq || !other.Commit.Watermark.At.Equal(first.Commit.Watermark.At) {
		t.Errorf("the registration under another change answered %+v, want the registration in force's position and pair of %+v", other.Commit, first.Commit)
	}
	if records := c.records(); len(records) != 1 {
		t.Errorf("the context subject holds %d records after the retry, want the first registration's alone", len(records))
	}
}

// A retry of a change whose answer was lost answers the same commit answer after
// ENVOY_NOTIFICATIONS' identity has changed, as a restore of the stream changes it: the
// registration's registration_stream is the SHA-256 of the identity its record landed under, which
// the retry of the registration, and of a follow under it, takes from the record and not from the
// stream's identity now, while a registration whose record lands after the change names the new
// identity's.
func TestARetryAnswersTheIdentityItsRegistrationLandedUnder(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	request := c.registerRequest(alphaTopic)
	first := admitted(t, "the registration", c.registerWith(request))
	landed := r.writer.RegistrationStream()
	if first.Commit.RegistrationStream != landed {
		t.Fatalf("the registration answered the registration_stream %s, want %s, the digest of ENVOY_NOTIFICATIONS' identity its record landed under", first.Commit.RegistrationStream, landed)
	}
	follow := newChangeID()
	followed, refusal := c.followAs(follow, betaTopic)
	stored(t, "the follow", followed, refusal)

	r.writer.SetNotificationsIdentity("an-identity-after-a-restore")
	if now := r.writer.RegistrationStream(); now == landed {
		t.Fatalf("ENVOY_NOTIFICATIONS' identity digest is still %s after the identity changed", now)
	}
	retry := admitted(t, "the retried registration", c.registerWith(retryOf(request)))
	if !sameCommit(retry.Commit, first.Commit) || retry.Commit.RegistrationStream != landed {
		t.Errorf("the retried registration answered %+v after the identity changed, want its first commit answer %+v, under the registration_stream %s its record landed under",
			retry.Commit, first.Commit, landed)
	}
	again, refusal := c.followAs(follow, betaTopic)
	stored(t, "the retried follow", again, refusal)
	if !sameCommit(*again, *followed) {
		t.Errorf("the retried follow answered %+v after the identity changed, want its first commit answer %+v", *again, *followed)
	}
	if records := c.records(); len(records) != 2 {
		t.Errorf("the context subject holds %d records after the retries, want the registration and the follow alone", len(records))
	}
	other := admitted(t, "a registration after the change", r.contextOf(1, rigSession, 1).register(alphaTopic))
	if now := r.writer.RegistrationStream(); other.Commit.RegistrationStream != now {
		t.Errorf("a registration whose record landed after the identity changed answered the registration_stream %s, want %s, the new identity's digest", other.Commit.RegistrationStream, now)
	}
}

// A registration's registration_stream is native.RegistrationStream of ENVOY_NOTIFICATIONS'
// identity, so while that identity is one native.ValidStreamID refuses (here one byte past
// native.StreamIDMaxBytes) no registration_stream names it: a registration is answered unavailable
// with its one-second retry, as one whose read of the stream failed, and stores no record. Once the
// stream holds a valid identity again, the same change registers and names that identity's digest.
func TestARegistrationUnderAnIdentityNoRegistrationStreamNamesIsAnsweredUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	restored := r.writer.NotificationsIdentity()
	r.writer.SetNotificationsIdentity(strings.Repeat("i", native.StreamIDMaxBytes+1))
	request := c.registerRequest(alphaTopic)
	answer := c.registerWith(request)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Errorf("the registration under an identity no stream identity holds was answered %s, want unavailable with retry_after_ms %d", raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	c.noRecords("the registration under an identity no stream identity holds")

	r.writer.SetNotificationsIdentity(restored)
	again := admitted(t, "the registration once the identity is valid", c.registerWith(retryOf(request)))
	if want := r.writer.RegistrationStream(); again.Commit.RegistrationStream != want {
		t.Errorf("the registration once the identity is valid answered the registration_stream %s, want %s, that identity's digest", again.Commit.RegistrationStream, want)
	}
}

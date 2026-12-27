//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// contextClient is one context of a session, connected through the session account as a native
// library connects, which sends its context's verbs through the session account's import and
// reads each answer.
type contextClient struct {
	t         *testing.T
	r         *rig
	conn      *natsgo.Conn
	sid, ctx  string
	authority native.ContextAuthority
}

// contextClient connects to member the context of session sid, one of the rig's sessions, whose
// token answer gave scope and projects, no owner and binding generation 0, and is not read-only:
// its context id is the hash of those (native.ContextID).
func (r *rig) contextClient(member int, sid, scope string, projects ...string) *contextClient {
	r.t.Helper()
	return r.contextClientOf(member, sid, native.NewContextAuthority(scope, false, projects, "", 0))
}

func (r *rig) contextClientOf(member int, sid string, a native.ContextAuthority) *contextClient {
	r.t.Helper()
	ctx, err := native.ContextID(sid, a)
	if err != nil {
		r.t.Fatalf("the context id of session %s: %v", sid, err)
	}
	conn := r.cluster.Connect(r.t, member, r.cluster.Session(r.t, sid, ctx))
	return &contextClient{t: r.t, r: r, conn: conn, sid: sid, ctx: ctx, authority: a}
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
	ctx, err := native.ContextID(sid, native.NewContextAuthority("person", false, contextProjects(index), "", 0))
	if err != nil {
		t.Fatalf("the context id of session %s: %v", sid, err)
	}
	return ctx
}

func boundContext(t *testing.T, sid, scope string, projects ...string) testnats.SessionContext {
	t.Helper()
	ctx, err := native.ContextID(sid, native.NewContextAuthority(scope, false, projects, "", 0))
	if err != nil {
		t.Fatalf("the context id of session %s: %v", sid, err)
	}
	return testnats.SessionContext{SessionID: sid, ContextID: ctx}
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
	return requestAsync[Ans](c.t, c.conn, c.subject(verb), body)
}

// requestAsync sends body on subject as conn, with a reply under conn's inbox prefix, on a goroutine
// of its own, and delivers the answer decoded as Ans, or why there is none, on the channel it
// returns.
func requestAsync[Ans listenerwire.CatchupWireType](t *testing.T, conn *natsgo.Conn, subject string, body []byte) <-chan asked[Ans] {
	t.Helper()
	ctx := testnats.Context(t)
	out := make(chan asked[Ans], 1)
	go func() {
		msg, err := conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			out <- asked[Ans]{err: err}
			return
		}
		answer, err := listenerwire.DecodeCatchup[Ans](msg.Data)
		if err != nil {
			err = fmt.Errorf("the answer %q does not decode: %w", msg.Data, err)
		}
		out <- asked[Ans]{answer: answer, err: err}
	}()
	return out
}

func (c *contextClient) withAuthority(record listenerwire.CatchupContextRecord) listenerwire.CatchupContextRecord {
	c.t.Helper()
	record.SessionID, record.ContextID = c.sid, c.ctx
	record.Scope, record.ReadOnly, record.Projects = c.authority.Scope(), c.authority.ReadOnly(), c.authority.Projects()
	record.Owner, record.BindingGeneration = c.authority.Owner(), c.authority.BindingGeneration()
	return record
}

// registerRequest is a registration of the context accepting topics, a fresh change under a fresh
// request id.
func (c *contextClient) registerRequest(topics ...string) listenerwire.CatchupRegisterRequest {
	c.t.Helper()
	request := listenerwire.CatchupRegisterRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: append([]string{}, topics...)}
	if err := request.SetAuthority(c.authority); err != nil {
		c.t.Fatal(err)
	}
	return request
}

// registerWith sends request and returns its bare answer. A refusal and a challenge name the
// request's change; a result may name the change of the registration in force in its place, as an
// equal registration's does.
func (c *contextClient) registerWith(request listenerwire.CatchupRegisterRequest) registrationReply {
	c.t.Helper()
	answer := askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(c.t, request))
	if answer.Result == nil && answer.Change != "" && answer.Change != request.Change {
		c.t.Fatalf("the registration of change %s was answered for change %s", request.Change, answer.Change)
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
func (c *contextClient) register(topics ...string) registrationReply {
	c.t.Helper()
	return c.registerWith(c.registerRequest(topics...))
}

// acknowledging is request sent again as a library sends it after its host's report of the state
// binding binds: under a new change id and a fresh request id, with acknowledges set to binding.
func acknowledging(request listenerwire.CatchupRegisterRequest, binding native.ContextBinding) listenerwire.CatchupRegisterRequest {
	request.RequestID, request.Change, request.Acknowledges = newRequestID(), newChangeID(), &binding
	return request
}

// challenged fails t unless answer is a challenge, and returns it.
func challenged(t *testing.T, what string, answer registrationReply) native.ContextChallenge {
	t.Helper()
	if answer.Challenge == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want a challenge", what, raw)
	}
	return *answer.Challenge
}

// acknowledgementRounds bounds how many challenges admit acknowledges for one registration: a
// commit refused by a write elsewhere in the bucket leaves the creation record its acknowledged
// attempt wrote, whose challenge the library acknowledges in turn.
const acknowledgementRounds = 5

// admit sends request as a library does: a context whose head holds no registration in force must
// answer a request without acknowledges with a challenge, which the library's host reports, and the
// library then sends the request again with acknowledges set to its binding (acknowledging), under a
// new change id each time it is challenged again, at most acknowledgementRounds times. A request
// that already carries acknowledges, as one that registered sends again after an unavailable answer
// does, replaces the state its binding names and so commits with no new challenge while that
// binding holds (R7). It returns the last answer and the request that drew it, which a retry sends
// again; a refusal of the first request is its answer. Where the result names the request's own
// change, it returns once the head's record has landed: the service answers a registration once the
// registration's own record has landed and does not wait for its confirmation's, and a read that
// proves the landing by its reads alone answers unavailable until that one has.
func (c *contextClient) admit(request listenerwire.CatchupRegisterRequest) (registrationReply, listenerwire.CatchupRegisterRequest) {
	c.t.Helper()
	h := c.r.writer.Head(c.sid, c.ctx)
	inForce := h.Value != nil && h.Value.Lost == "" && h.Value.Status == listenerwire.CatchupStatusRegistered
	answer := c.registerWith(request)
	if answer.Challenge == nil {
		if answer.Result != nil && !inForce && request.Acknowledges == nil {
			c.t.Fatalf("the registration of %s, whose head %+v holds no registration in force, committed with no challenge: %+v", c.ctx, h, answer.Result.Commit)
		}
		c.awaitConfirmation(answer, request)
		return answer, request
	}
	if inForce {
		raw, _ := json.Marshal(answer.Challenge)
		c.t.Fatalf("the registration of %s, whose head holds a registration in force, was challenged %s", c.ctx, raw)
	}
	for range acknowledgementRounds {
		request = acknowledging(request, answer.Challenge.Challenge)
		if answer = c.registerWith(request); answer.Challenge == nil {
			c.awaitConfirmation(answer, request)
			return answer, request
		}
	}
	raw, _ := json.Marshal(answer.Challenge)
	c.t.Fatalf("the registration of %s was still challenged %s after %d acknowledgements", c.ctx, raw, acknowledgementRounds)
	return answer, request
}

func (c *contextClient) awaitConfirmation(answer registrationReply, request listenerwire.CatchupRegisterRequest) {
	c.t.Helper()
	if answer.Result != nil && answer.Result.Commit.Change == request.Change {
		c.r.writer.LandedThrough(c.sid, c.ctx)
	}
}

// unavailableRetries bounds how many times a helper that wants an operation to succeed sends it
// again after an unavailable answer. A context operation answers unavailable with a retry interval
// when its read is inconsistent, a stored record reads as none under load, or its record has not
// landed within landing_wait, which a loaded test machine reaches; a library sends the same change
// again, and so do registered, followed, unfollowed and retired. Two keep a mutant that refuses
// every attempt, each after the operation's whole wait, failing before the test's deadline.
const unavailableRetries = 2

// registered registers the context accepting topics as admit does, and fails the test unless it is
// admitted.
func (c *contextClient) registered(topics ...string) listenerwire.CatchupRegisterResult {
	c.t.Helper()
	answer, request := c.admit(c.registerRequest(topics...))
	for range unavailableRetries {
		if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
			break
		}
		answer, request = c.admit(request)
	}
	return admitted(c.t, "the registration of "+c.ctx, answer)
}

// committed sends a change through send under one change id, again while it is refused
// unavailable, and fails the test unless it is stored; it returns the record's sequence.
func (c *contextClient) committed(what string, send func(change string) (*native.ContextCommitAnswer, *native.ContextRefusal)) uint64 {
	c.t.Helper()
	change := newChangeID()
	result, refusal := send(change)
	for range unavailableRetries {
		if refusal == nil || refusal.Refused != native.ContextRefusalUnavailable {
			break
		}
		result, refusal = send(change)
	}
	return stored(c.t, what, result, refusal)
}

// admitted fails t unless answer is a registration's result, and returns it.
func admitted(t *testing.T, what string, answer registrationReply) listenerwire.CatchupRegisterResult {
	t.Helper()
	if answer.Result == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want a result", what, raw)
	}
	return *answer.Result
}

// changed fails c's test unless a bare answer to change names that change.
func (c *contextClient) changed(verb listenerwire.CatchupVerb, change string, answer changeReply) {
	c.t.Helper()
	if answer.Change != "" && answer.Change != change {
		c.t.Fatalf("the %s of change %s was answered for change %s", verb, change, answer.Change)
	}
}

// followAs sends a follow of topics as the change change and returns its commit answer or refusal.
func (c *contextClient) followAs(change string, topics ...string) (*native.ContextCommitAnswer, *native.ContextRefusal) {
	c.t.Helper()
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: change, Topics: topics}
	answer := askContext[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(c.t, request))
	c.changed(listenerwire.CatchupVerbFollow, change, answer)
	return answer.Result, answer.Refusal
}

// unfollowAs sends an unfollow of topics as the change change and returns its commit answer or
// refusal.
func (c *contextClient) unfollowAs(change string, topics ...string) (*native.ContextCommitAnswer, *native.ContextRefusal) {
	c.t.Helper()
	request := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: change, Topics: topics}
	answer := askContext[native.ContextCommitAnswer](c, listenerwire.CatchupVerbUnfollow, encode(c.t, request))
	c.changed(listenerwire.CatchupVerbUnfollow, change, answer)
	return answer.Result, answer.Refusal
}

// retireAs sends the context's retirement as the change change and returns its commit answer or
// refusal.
func (c *contextClient) retireAs(change string) (*native.ContextCommitAnswer, *native.ContextRefusal) {
	c.t.Helper()
	request := listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: change}
	answer := askContext[native.ContextCommitAnswer](c, listenerwire.CatchupVerbRetire, encode(c.t, request))
	c.changed(listenerwire.CatchupVerbRetire, change, answer)
	return answer.Result, answer.Refusal
}

// storedResult is the result of an operation that stores one record: a change's commit answer, or
// a dead letter's record result.
type storedResult interface {
	native.ContextCommitAnswer | listenerwire.CatchupRecordResult
}

// stored fails t unless an operation that stores one record answered a result, and returns the
// record's sequence: a commit answer's seq, or a record result's record_seq.
func stored[R storedResult](t *testing.T, what string, result *R, refusal any) uint64 {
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
	return c.committed("the follow of "+strings.Join(topics, ", "), func(change string) (*native.ContextCommitAnswer, *native.ContextRefusal) {
		return c.followAs(change, topics...)
	})
}

// unfollowed unfollows topics, failing the test unless the unfollow is stored.
func (c *contextClient) unfollowed(topics ...string) uint64 {
	c.t.Helper()
	return c.committed("the unfollow of "+strings.Join(topics, ", "), func(change string) (*native.ContextCommitAnswer, *native.ContextRefusal) {
		return c.unfollowAs(change, topics...)
	})
}

// retired retires the context, failing the test unless the retirement is stored.
func (c *contextClient) retired() uint64 {
	c.t.Helper()
	return c.committed("the retirement of "+c.ctx, c.retireAs)
}

// tailCheck sends the context's tail check and returns its answer. The answer's decoder refuses a
// result that names no registration, so a registered answer without one fails the test.
func (c *contextClient) tailCheck() listenerwire.CatchupTailAnswer {
	c.t.Helper()
	return c.tailCheckLogged(nil)
}

// tailCheckLogged is tailCheck for a replica whose log is logs: a tail check the replica will not
// answer fails the test as soon as the replica logs that (answerOf).
func (c *contextClient) tailCheckLogged(logs *logLines) listenerwire.CatchupTailAnswer {
	c.t.Helper()
	requestID := newRequestID()
	answer := answerOf(c.t, logs, c.subject(listenerwire.CatchupVerbTail),
		askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, encode(c.t, listenerwire.CatchupTailRequest{RequestID: requestID})))
	if answer.RequestID != requestID {
		c.t.Fatalf("the tail check %s was answered for request %s", requestID, answer.RequestID)
	}
	return answer
}

// registeredTail fails t unless answer is a tail check's result, and returns it.
func registeredTail(t *testing.T, what string, answer listenerwire.CatchupTailAnswer) listenerwire.CatchupTailResult {
	t.Helper()
	if answer.Result == nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s answered %s, want a registered result", what, raw)
	}
	return *answer.Result
}

// tailChallenge fails t unless answer is a tail check's challenge of reason, and returns it.
func tailChallenge(t *testing.T, what, reason string, answer listenerwire.CatchupTailAnswer) native.ContextChallenge {
	t.Helper()
	if answer.Challenge == nil || answer.Challenge.Challenge.Reason != reason {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s answered %s, want the %s challenge", what, raw, reason)
	}
	return answer.Challenge.ContextChallenge
}

type storedRecord struct {
	seq      uint64
	revision uint64
	record   listenerwire.CatchupContextHead
	header   natsgo.Header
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

// noRecords fails t when the context's head key holds a message, a creation record or a marker
// included, or its subject holds a message the bucket's source stored: the head key shows a write
// whose record the source has not stored yet.
func (c *contextClient) noRecords(what string) {
	c.t.Helper()
	if revision := headRevision(c.t, c.r, c); revision != 0 {
		c.t.Errorf("%s wrote the head key of %s at %d, want no write", what, c.ctx, revision)
	}
	if records := c.r.writer.Records(c.sid, c.ctx); len(records) != 0 {
		c.t.Errorf("%s left %d records on %s, want none", what, len(records), c.contextSubject())
	}
}

func storedAuthority(t *testing.T, r *rig, sid, ctx string) native.ContextAuthority {
	t.Helper()
	head := r.writer.Head(sid, ctx)
	if head.Value == nil {
		t.Fatalf("the head of %s holds no committed value: %+v", ctx, head)
	}
	client := &bus.Client{Conn: r.operator}
	parts := make([][]byte, 0, head.Value.Parts)
	for n := range head.Value.Parts {
		key, err := native.ContextAuthorityKeySubject(sid, ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		part, err := client.LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, key)
		if err != nil {
			t.Fatalf("read the authority part %s: %v", key, err)
		}
		parts = append(parts, part.Data)
	}
	authority, err := listenerwire.DecodeCatchupAuthorityParts(sid, ctx, parts)
	if err != nil {
		t.Fatalf("the authority parts of %s: %v", ctx, err)
	}
	return authority
}

func noAuthorityParts(t *testing.T, r *rig, c *contextClient, what string) {
	t.Helper()
	first, err := native.ContextAuthorityKeySubject(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	keys := strings.TrimSuffix(first, "0") + "*"
	stream, err := r.js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatalf("read %s: %v", catchuptest.ContextRecordsStream, err)
	}
	info, err := stream.Info(testnats.Context(t), jetstream.WithSubjectFilter(keys))
	if err != nil {
		t.Fatalf("read %s's subjects under %s: %v", catchuptest.ContextRecordsStream, keys, err)
	}
	if len(info.State.Subjects) != 0 {
		t.Errorf("%s left authority keys %v of %s, want none", what, info.State.Subjects, c.ctx)
	}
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

// A context's records hold its whole accepted state and each its own change alone: the records of a
// registration, a follow, an unfollow and a retirement each carry the accepted set, the captured
// watermark and the follows after the change, and touch only the topics that change named, each
// with whether the context follows it after and followed it just before, never an earlier change's.
func TestAContextRecordHoldsTheWholeAcceptedState(t *testing.T) {
	longest := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	r := newRig(t, rigConfig{sessions: []string{longest}})
	a := r.start("a", 0, replicaConfig{})
	for _, sid := range []string{rigSession, longest} {
		t.Run(fmt.Sprintf("a session id of %d bytes", len(sid)), func(t *testing.T) {
			r := r.on(t)
			c := r.contextClient(1, sid, "person", catchuptest.CopyProject)
			registered := c.registered(betaTopic, alphaTopic)
			follow, refusal := c.followAs(newChangeID(), gammaTopic)
			stored(t, "the follow", follow, refusal)
			unfollow, refusal := c.unfollowAs(newChangeID(), alphaTopic)
			stored(t, "the unfollow", unfollow, refusal)
			retirement, refusal := c.retireAs(newChangeID())
			stored(t, "the retirement", retirement, refusal)
			digests := func(topics ...string) []string {
				t.Helper()
				out := make([]string, 0, len(topics))
				for _, topic := range topics {
					digest, err := native.TopicDigest(topic)
					if err != nil {
						t.Fatal(err)
					}
					out = append(out, digest)
				}
				slices.Sort(out)
				return out
			}
			touched := func(after, before bool, topics ...string) []listenerwire.CatchupHeadTouch {
				t.Helper()
				out := []listenerwire.CatchupHeadTouch{}
				for _, digest := range digests(topics...) {
					out = append(out, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: after}, B: before})
				}
				return out
			}
			want := []struct {
				commit  native.ContextCommitAnswer
				kind    listenerwire.CatchupContextChangeKind
				topics  []string
				status  listenerwire.CatchupContextStatus
				touched []listenerwire.CatchupHeadTouch
			}{
				{registered.Commit, listenerwire.CatchupChangeRegistration, digests(alphaTopic, betaTopic), listenerwire.CatchupStatusRegistered, touched(true, false, alphaTopic, betaTopic)},
				{*follow, listenerwire.CatchupChangeFollow, digests(alphaTopic, betaTopic, gammaTopic), listenerwire.CatchupStatusRegistered, touched(true, false, gammaTopic)},
				{*unfollow, listenerwire.CatchupChangeUnfollow, digests(betaTopic, gammaTopic), listenerwire.CatchupStatusRegistered, touched(false, true, alphaTopic)},
				{*retirement, listenerwire.CatchupChangeRetirement, digests(betaTopic, gammaTopic), listenerwire.CatchupStatusRetired, touched(false, false)},
			}
			records := r.writer.Records(sid, c.ctx)
			if len(records) != len(want)+2 || records[0].Creation == nil {
				t.Fatalf("got %d sourced records, want a creation, four commits and one confirmation: %+v", len(records), records)
			}
			confirmation := records[2].Value
			if confirmation == nil || confirmation.Registration.ContextRetirementPair == nil || confirmation.Registration.Seq != registered.Commit.Seq ||
				confirmation.Registration.Stream != registered.Commit.RegistrationStream {
				t.Fatalf("confirmation does not preserve the registration's pair: %+v", confirmation)
			}
			for i, expected := range want {
				index := i + 1
				if i > 0 {
					index++
				}
				record := records[index]
				h := record.Value
				if h == nil || record.Seq != expected.commit.Seq || h.Change.Kind != expected.kind || h.Change.ID != expected.commit.Change ||
					h.Status != expected.status || !slices.Equal(h.Follows, expected.topics) {
					t.Fatalf("record %d = %+v, want %+v", index, record, expected)
				}
				if !slices.Equal(h.Change.Topics, expected.touched) {
					t.Fatalf("record %d of the %s touches %+v, want %+v", index, expected.kind, h.Change.Topics, expected.touched)
				}
				if !slices.Equal(h.Registration.Accepted, digests(alphaTopic, betaTopic)) ||
					h.Registration.Watermark.Seq != registered.Commit.Watermark.Seq ||
					!h.Registration.Watermark.At.Equal(registered.Commit.Watermark.At) {
					t.Errorf("record %d lost the accepted set or captured watermark: %+v", index, h.Registration)
				}
				if i == 0 {
					if h.Registration.ContextRetirementPair != nil {
						t.Errorf("the registration commit guesses its position: %+v", h.Registration)
					}
				} else if h.Registration.ContextRetirementPair == nil || h.Registration.Seq != registered.Commit.Seq ||
					h.Registration.Stream != registered.Commit.RegistrationStream {
					t.Errorf("record %d lost the confirmed registration pair: %+v", index, h.Registration)
				}
				if _, present := record.Header[jetstream.MsgIDHeader]; present {
					t.Errorf("record %d carries a publication id", index)
				}
				if record.Revision == 0 || len(record.Header["Nats-Stream-Source"]) != 1 {
					t.Errorf("record %d has no sourced revision: %+v", index, record)
				}
			}
			if authority := storedAuthority(t, r, sid, c.ctx); authority.Scope() != c.authority.Scope() || authority.ReadOnly() || !slices.Equal(authority.Projects(), c.authority.Projects()) {
				t.Fatalf("authority = %q/%v/%v", authority.Scope(), authority.ReadOnly(), authority.Projects())
			}
			for _, published := range slices.Concat(a.subjects(t), a.pinnedSubjects(t)) {
				if strings.HasPrefix(published, native.ContextPrefix) {
					t.Errorf("the replica directly published a context record on %s", published)
				}
			}
		})
	}
}

// A write that races a newer record of its subject retries on it and loses no operation: while an
// unfollow of alpha by the service is between its read and its write, a test-written record lands
// on the subject, as another writer's newer record that follows gamma in place of alpha; the
// unfollow's conditional write is refused, and its retry applies the unfollow to that newer record,
// so the record it stores keeps the topic the newer record added, and its touch of alpha carries the
// flags the newer record gives: alpha not followed after the unfollow and not followed just before.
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
	c.registered(alphaTopic, betaTopic)
	subject := c.contextSubject()
	target.Store(subject)
	unfollow := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{alphaTopic}}
	answers := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbUnfollow, encode(t, unfollow))
	testwait.Receive(t, "the unfollow to reach its write", arrived)
	newerSeq := c.testChange(listenerwire.CatchupContextFollow, betaTopic, gammaTopic)
	close(proceed)
	got := testwait.Receive(t, "the unfollow's answer", answers)
	if got.err != nil {
		t.Fatalf("the unfollow's answer: %v", got.err)
	}
	seq := stored(t, "the unfollow that raced a newer record", got.answer.Result, got.answer.Refusal)
	final := c.recordAt(seq).record
	topics := r.headTopics(c.sid, c.ctx, final.Follows)
	if seq <= newerSeq || final.Change.Kind != listenerwire.CatchupChangeUnfollow || !slices.Equal(topics, []string{betaTopic, gammaTopic}) || final.Change.ID != unfollow.Change {
		t.Errorf("the unfollow stored %+v at %d with topics %v, want unfollow %s after %d keeping beta and gamma", final, seq, topics, unfollow.Change, newerSeq)
	}
	alpha, err := native.TopicDigest(alphaTopic)
	if err != nil {
		t.Fatal(err)
	}
	if want := []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: alpha, Follows: false}, B: false}}; !slices.Equal(final.Change.Topics, want) {
		t.Errorf("the unfollow retried on the newer record touches %+v, want %+v as that record gives alpha's flags", final.Change.Topics, want)
	}
	if records := c.records(); len(records) != 3 {
		t.Errorf("the context subject holds %d records, want the registration, the newer record and one unfollow", len(records))
	}
	if n := writes.Load(); n < 2 {
		t.Errorf("the unfollow wrote once, want a retry after its first write was refused")
	}
}

// Topic 257 of a context is refused too_many_topics with no write: a registration of 256 topics is
// admitted with all of them; a follow of one topic more, a follow whose body asks 257 topics, a
// registration in parts whose manifest follows 257 staged and stored topics and a registration
// whose body asks 257 topics are each refused too_many_topics and store nothing, so the follow of
// one topic more leaves the bucket's last sequence where it was and stores no text of its topic,
// and the manifest commits nothing. A body of 257 topics that the codec refuses for another cause
// as well is refused bad_request.
func Test256TopicsRegisterAnd257AnswerTooManyTopicsWithNoWrite(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	topics := make([]string, listenerwire.CatchupTopicsMax+1)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.topic%03d", i)
	}
	c := r.contextOf(1, rigSession, 0)
	registration := c.registered(topics[:listenerwire.CatchupTopicsMax]...)
	if got := c.recordAt(registration.Commit.Seq).record.Follows; len(got) != listenerwire.CatchupTopicsMax {
		t.Fatalf("the registration of %d topics stored %d", listenerwire.CatchupTopicsMax, len(got))
	}
	text := collectionTopic(t, c.ctx, topics[listenerwire.CatchupTopicsMax])
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal := c.followAs(newChangeID(), topics[listenerwire.CatchupTopicsMax])
	contextRefusedAs(t, "the follow of topic 257", native.ContextRefusalTooManyTopics, result, refusal)
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("the follow of topic 257 moved the bucket's last sequence from %d to %d, want no write", before, after)
	}
	if msg, held := collectionKey(t, r, text); held {
		t.Errorf("the follow of topic 257 stored its topic's text key %s at %d, want none", text, msg.Sequence)
	}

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
	followed := askContext[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, pastBound(follow, nil))
	if followed.Change != follow.Change || followed.Refusal == nil || followed.Refusal.Refused != native.ContextRefusalTooManyTopics {
		t.Errorf("a follow whose body asks 257 topics was answered %+v, want too_many_topics", followed)
	}
	if records := c.records(); len(records) != 1 {
		t.Errorf("the refused follows left %d records, want the registration's alone", len(records))
	}

	last, err := listenerwire.EncodeCatchupTopicText(topics[listenerwire.CatchupTopicsMax])
	if err != nil {
		t.Fatal(err)
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.authority)
	if err != nil {
		t.Fatal(err)
	}
	manifested := newChangeID()
	items := []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: last}}
	for n, part := range parts {
		items = append(items, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
	}
	sendContextPart(c, listenerwire.CatchupVerbRegister, manifested, items...)
	reply := askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifestBody(t, manifested, native.ContextChangeRegistration, uint64(len(parts)), topics...))
	if reply.Change != manifested || reply.Refusal == nil || reply.Refusal.Refused != native.ContextRefusalTooManyTopics {
		t.Errorf("a manifest that follows 257 topics was answered %+v, want too_many_topics", reply)
	}
	if records := c.records(); len(records) != 1 {
		t.Errorf("the manifest of 257 topics left %d records, want the registration's alone", len(records))
	}

	wide := r.contextOf(1, rigSession, 1)
	request := wide.registerRequest(topics[:listenerwire.CatchupTopicsMax]...)
	answer := askContext[listenerwire.CatchupRegisterResult](wide, listenerwire.CatchupVerbRegister, pastBound(request, nil))
	if answer.Change != request.Change || answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTooManyTopics {
		t.Errorf("a registration of 257 topics was answered %+v, want too_many_topics", answer)
	}
	// start comes after topics, so the codec meets the topics' bound first.
	broken := wide.registerRequest(topics[:listenerwire.CatchupTopicsMax]...)
	answer = askContext[listenerwire.CatchupRegisterResult](wide, listenerwire.CatchupVerbRegister, pastBound(broken, map[string]any{"start": "early"}))
	if answer.Error != "bad_request" || answer.Refusal != nil || answer.Result != nil {
		t.Errorf("a registration of 257 topics whose start is no number was answered %+v, want bad_request", answer)
	}
	wide.noRecords("the registrations of 257 topics")
}

// Registrations racing for a session's last slot, held at their writes until all have read the
// session's records, take exactly the configured cap: one is admitted and the others are refused
// too_many_contexts, through two replicas, and the replicas' count of such refusals rises by one for
// each. Each round fills the cap less one, then races three acknowledged registrations of new
// contexts; a racer whose commit another's write refused meets its own creation record, whose
// challenge it acknowledges again before its refusal. Rounds go on until one has run its racers on
// both replicas.
func TestRacingRegistrationsOnTwoReplicasTakeExactlyTheCap(t *testing.T) {
	const rounds = 8
	const racers = 3
	var sessions []string
	for i := range rounds {
		sessions = append(sessions, fmt.Sprintf("ses_race_%d", i))
	}
	r := newRig(t, rigConfig{sessions: sessions})
	race := &barrier{}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: race.hook("a")}})
	b := r.start("b", 1, replicaConfig{hooks: catchup.Hooks{RecordWriting: race.hook("b")}})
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
		var requests []listenerwire.CatchupRegisterRequest
		for _, c := range contexts {
			request := c.registerRequest(alphaTopic)
			challenge := challenged(t, "a racer's registration", c.registerWith(request))
			requests = append(requests, acknowledging(request, challenge.Challenge))
		}
		refusals := capRefusalsOf(t, a, b)
		race.arm(subjects)
		var answers []<-chan asked[registrationReply]
		for i, c := range contexts {
			answers = append(answers, askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, requests[i])))
		}
		admittedRacers, refusedRacers := 0, 0
		for i, ch := range answers {
			got := testwait.Receive(t, "a racing registration's answer", ch)
			if got.err == nil && got.answer.Challenge != nil {
				got.answer = contexts[i].registerWith(acknowledging(requests[i], got.answer.Challenge.Challenge))
			}
			switch {
			case got.err != nil:
				t.Fatalf("racer %d's answer: %v", i, got.err)
			case got.answer.Result != nil:
				admittedRacers++
			case got.answer.Refusal != nil && got.answer.Refusal.Refused == native.ContextRefusalTooManyContexts:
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
		if got := capRefusalsOf(t, a, b) - refusals; got != int64(refusedRacers) {
			t.Errorf("round %d: %s rose by %d, want %d, one for each refused racer", round, contextCapRefusals, got, refusedRacers)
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
// scope hashes to another context of the session is refused authority_mismatch and stores nothing on
// either subject, and a registration whose body names another context in fields of no request
// registers its own subject's context alone, leaving the other registered as it was.
func TestARegistrationCannotNameAnotherContext(t *testing.T) {
	r := newRig(t, rigConfig{bound: []testnats.SessionContext{
		boundContext(t, rigSession, "person", catchuptest.CopyProject, "OTHER"),
		boundContext(t, rigSession, "person", catchuptest.CopyProject),
	}})
	r.start("a", 0, replicaConfig{})
	wider := r.contextClient(1, rigSession, "person", catchuptest.CopyProject, "OTHER")
	wider.registered(alphaTopic)
	narrower := r.contextClient(2, rigSession, "person", catchuptest.CopyProject)

	request := narrower.registerRequest(betaTopic)
	request.Projects = wider.authority.Projects()
	if answer := narrower.registerWith(request); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalAuthorityMismatch {
		t.Errorf("a registration on %s with the scope of %s was answered %+v, want authority_mismatch", narrower.ctx, wider.ctx, answer)
	}
	narrower.noRecords("the registration with another context's scope")

	named := func(request listenerwire.CatchupRegisterRequest) []byte {
		t.Helper()
		var body map[string]any
		if err := json.Unmarshal(encode(t, request), &body); err != nil {
			t.Fatalf("read the registration as an object: %v", err)
		}
		body["context_id"], body["replaces"], body["retires"] = wider.ctx, wider.ctx, wider.ctx
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the registration naming another context: %v", err)
		}
		return raw
	}
	request = narrower.registerRequest(betaTopic)
	challenge := challenged(t, "the registration whose body names another context", askContext[listenerwire.CatchupRegisterResult](narrower, listenerwire.CatchupVerbRegister, named(request)))
	answer := askContext[listenerwire.CatchupRegisterResult](narrower, listenerwire.CatchupVerbRegister, named(acknowledging(request, challenge.Challenge)))
	result := admitted(t, "the acknowledged registration whose body names another context", answer)
	if got := narrower.recordAt(result.Commit.Seq).record; !slices.Equal(r.headTopics(narrower.sid, narrower.ctx, got.Follows), []string{betaTopic}) {
		t.Errorf("the registration stored %+v, want the beta topic alone", got)
	}
	if records := wider.records(); len(records) != 1 || records[0].record.Change.Kind != listenerwire.CatchupChangeRegistration {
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
	answer := askContext[native.ContextCommitAnswer](narrower, listenerwire.CatchupVerbRetire, raw)
	seq := stored(t, "the narrower context's retirement", answer.Result, answer.Refusal)
	if got := narrower.recordAt(seq).record; got.Change.Kind != listenerwire.CatchupChangeRetirement || got.Status != listenerwire.CatchupStatusRetired {
		t.Errorf("the retirement stored %+v, want a retired head", got)
	}
	if records := wider.records(); len(records) != 1 || records[0].record.Change.Kind != listenerwire.CatchupChangeRegistration {
		t.Errorf("the wider context's subject holds %d records, want its registration alone", len(records))
	}
	if tail := wider.tailCheck(); tail.Result == nil {
		t.Errorf("the wider context's tail check answered %+v, want it still registered", tail)
	}
	retiredTail(t, r, narrower, "the narrower context's tail check", seq)
}

// The service recomputes the context id from the scope, read_only, projects, owner and binding
// generation a registration in one message supplies, and refuses each that does not hash to the
// request subject's context authority_mismatch before any challenge, with no write: the head key
// holds no value at all and no authority key exists. The supplied authority that does hash to it
// registers.
func TestASuppliedAuthorityThatDoesNotHashToCtxIsRefused(t *testing.T) {
	r := newRig(t, rigConfig{bound: []testnats.SessionContext{boundContext(t, rigSession, "person", catchuptest.CopyProject)}})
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
		{"owner legion-a", func(r *listenerwire.CatchupRegisterRequest) { r.Owner = "legion-a" }},
		{"binding generation 3", func(r *listenerwire.CatchupRegisterRequest) { r.BindingGeneration = 3 }},
	} {
		request := c.registerRequest(alphaTopic)
		row.change(&request)
		if answer := c.registerWith(request); answer.Challenge != nil || answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalAuthorityMismatch {
			raw, _ := json.Marshal(answer)
			t.Errorf("%s: the registration was answered %s, want authority_mismatch", row.name, raw)
		}
	}
	c.noRecords("the registrations whose authority does not hash to the context")
	noAuthorityParts(t, r, c, "the registrations whose authority does not hash to the context")
	c.registered(alphaTopic)
}

func ownedAuthority() native.ContextAuthority {
	return native.NewContextAuthority("person", false, []string{catchuptest.CopyProject}, "legion-infra", 3)
}

// A registration in one message stores the owner and binding generation that the session's token
// answer names in its authority parts, which, read by key at the leader as fan-out reads them,
// decode against its context id to them: owner legion-infra and generation 3, again once retired
// and registered under acknowledges over its retired head; and, for a session with no owner, whose
// registration sends none, the empty owner and generation 0.
func TestARegistrationStoresItsOwnerAndGenerationInItsAuthorityParts(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	owned := r.contextClientOf(1, rigSession, ownedAuthority())
	owned.registered(alphaTopic)
	storedAuthority(t, r, owned.sid, owned.ctx)
	owned.retired()
	owned.registered(alphaTopic)
	storedAuthority(t, r, owned.sid, owned.ctx)

	none := r.contextOf(1, rigSession, 0)
	if body := encode(t, none.registerRequest(alphaTopic)); bytes.Contains(body, []byte(`"owner"`)) {
		t.Fatalf("the registration of no owner sends %s, want no owner", body)
	}
	none.registered(alphaTopic)
	storedAuthority(t, r, none.sid, none.ctx)
}

// A registration in one message whose text has no binding_generation is answered bad_request, as
// NATS Services' error answer with no body, and stores nothing: the head key holds no value at all
// and no authority key exists.
func TestARegistrationWithNoBindingGenerationIsABadRequestAndStoresNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	body := bytes.Replace(encode(t, c.registerRequest(alphaTopic)), []byte(`,"binding_generation":0`), nil, 1)
	if bytes.Contains(body, []byte("binding_generation")) {
		t.Fatalf("the registration %s still names binding_generation", body)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbRegister), body)
	if err != nil {
		t.Fatalf("send the registration with no binding_generation: %v", err)
	}
	if code, description := msg.Header.Get(micro.ErrorCodeHeader), msg.Header.Get(micro.ErrorHeader); code != "400" || description != string(listenerwire.CatchupRefusalBadRequest) || len(msg.Data) != 0 {
		t.Errorf("the registration with no binding_generation was answered error code %q, description %q and body %q, want NATS Services' error answer 400 %s with no body",
			code, description, msg.Data, listenerwire.CatchupRefusalBadRequest)
	}
	c.noRecords("the registration with no binding_generation")
	noAuthorityParts(t, r, c, "the registration with no binding_generation")
}

// Each refusal of a registration names its cause and stores nothing: a topic of the CI lane, of
// Envoy's own families or of the daemon's agent-input family restricted_lane, another session's
// direct subject or a wildcard reaching one private_subject, each naming the topic; a scope that
// does not hash to the context authority_mismatch; a registration past the cap too_many_contexts; a
// session whose verified current profile is legacy transfer_pending, and one whose history read
// fails unavailable, each with its retry.
func TestEachRegistrationRefusalNamesItsCause(t *testing.T) {
	const legacySession, failingSession = "ses_refusal_legacy", "ses_refusal_failing"
	var bound []testnats.SessionContext
	for i := range catchuptest.ContextCap + 1 {
		bound = append(bound, boundContext(t, rigSession, "person", contextProjects(i)...))
	}
	r := newRig(t, rigConfig{sessions: []string{legacySession, failingSession}, bound: bound})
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
		code  string
	}{
		{"notifications.ci.github.run", "restricted_lane"},
		{"notifications.envoy.context.>", "restricted_lane"},
		{input, "restricted_lane"},
		{contracts.AgentSubject(catchuptest.CopyProject, "ses_another_session"), "private_subject"},
		{"notifications.agent.>", "private_subject"},
	} {
		c := r.contextOf(1, rigSession, 0)
		answer := c.register(alphaTopic, row.topic)
		if answer.Error != row.code || answer.Refusal != nil || answer.Result != nil {
			t.Errorf("a registration following %s was answered %+v, want Services 400 %s", row.topic, answer, row.code)
		}
		c.noRecords("the registration following " + row.topic)
	}

	c := r.contextOf(1, rigSession, 0)
	request := c.registerRequest(alphaTopic)
	request.Scope = "named"
	if answer := c.registerWith(request); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalAuthorityMismatch {
		t.Errorf("a registration whose scope does not hash to its context was answered %+v, want authority_mismatch", answer)
	}

	for i := range catchuptest.ContextCap {
		r.contextOf(1, rigSession, i).registered(alphaTopic)
	}
	past := r.contextOf(1, rigSession, catchuptest.ContextCap)
	if answer, _ := past.admit(past.registerRequest(alphaTopic)); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTooManyContexts {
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
		if answer.Refusal == nil || answer.Refusal.Refused != string(row.code) || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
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
		code  string
	}{
		{"notifications.ci.>", "restricted_lane"},
		{"notifications.envoy.deadletter.x.y", "restricted_lane"},
		{input, "restricted_lane"},
		{contracts.AgentSubject(catchuptest.CopyProject, "ses_another_session"), "private_subject"},
		{contracts.LegacyAgentSubject("ses_another_session"), "private_subject"},
		{"notifications.agent.*.*", "private_subject"},
	} {
		request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic, row.topic}}
		answer := askContext[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, request))
		if answer.Error != row.code || answer.Refusal != nil || answer.Result != nil {
			t.Errorf("the follow of %s answered %+v, want Services 400 %s", row.topic, answer, row.code)
		}
	}
	if records := c.records(); len(records) != 1 {
		t.Errorf("the refused follows left %d records, want the registration's alone", len(records))
	}

	unknown := r.contextOf(1, rigSession, 1)
	result, refusal := unknown.followAs(newChangeID(), betaTopic)
	contextRefusedAs(t, "a follow of a context with no record", native.ContextRefusalUnknown, result, refusal)
	result, refusal = unknown.unfollowAs(newChangeID(), betaTopic)
	contextRefusedAs(t, "an unfollow of a context with no record", native.ContextRefusalUnknown, result, refusal)
	unknown.noRecords("the follow and unfollow of a context with no record")

	retirement := c.retired()
	result, refusal = c.followAs(newChangeID(), betaTopic)
	contextRefusedAs(t, "a follow of a retired context", native.ContextRefusalRetired, result, refusal)
	retiredTail(t, r, c, "the tail check after the retirement", retirement)
}

// An owner's retirement that names the record just before it takes effect: the tail check answers
// the retired challenge naming its record, and its context leaves admission's count, so a
// registration past the cap before it is admitted after it.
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
	if answer, _ := past.admit(past.registerRequest(alphaTopic)); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTooManyContexts {
		t.Fatalf("the registration past the cap was answered %+v, want too_many_contexts", answer)
	}
	owner := contexts[0].testOwnerRetirement(registrations[0])
	retiredTail(t, r, contexts[0], "the tail check of the context its owner retired", owner)
	past.registered(alphaTopic)
}

// An owner's retirement request through catchup-retirements that names the head revision of an
// older record than the one just before it takes no effect: the replica finds a later write over
// that revision, commits no retirement and leaves the record before it in force, so the tail check
// answers the context's tail and not retired, the context stays in admission's count, and a
// registration past the cap is still refused too_many_contexts.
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
	contexts[0].followed(betaTopic)
	followed := r.writer.Head(contexts[0].sid, contexts[0].ctx).Revision
	if owner := contexts[0].testOwnerRetirement(registrations[0]); owner != 0 {
		t.Errorf("the owner's retirement of the registration under a later follow committed a retirement at %d, want none", owner)
	}
	if h := r.writer.Head(contexts[0].sid, contexts[0].ctx); h.Revision != followed || h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRegistered {
		t.Errorf("the owner's retirement of the registration under a later follow left the head %+v, want the follow at %d in force", h, followed)
	}
	if tail := contexts[0].tailCheck(); tail.Result == nil {
		t.Errorf("the tail check under a void owner's retirement answered %+v, want the context's tail", tail)
	}
	past := r.contextOf(1, rigSession, catchuptest.ContextCap)
	if answer, _ := past.admit(past.registerRequest(alphaTopic)); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTooManyContexts {
		t.Errorf("a registration past the cap under a void owner's retirement was answered %+v, want too_many_contexts", answer)
	}
	past.noRecords("the registration past the cap")
}

// A context retired by its owner's record of fan-out's format answers the retired challenge at the
// tail check, naming that record's seq and stream and binding the retirement head, and so does a
// context the service retired, naming its own retirement's record.
func TestAContextRetiredByAnOwnerRecordAnswersRetiredWithItsPosition(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	owned := r.contextOf(1, rigSession, 0)
	registration := owned.registered(alphaTopic).Commit.Seq
	owner := owned.testOwnerRetirement(registration)
	retiredTail(t, r, owned, "the tail check of the context its owner retired", owner)
	self := r.contextOf(1, rigSession, 1)
	self.registered(alphaTopic)
	retirement := self.retired()
	retiredTail(t, r, self, "the tail check of the retired context", retirement)
}

// retiredTail fails t unless c's tail check answers the retired challenge of the retirement whose
// record landed at seq under ENVOY_NOTIFICATIONS' identity now, binding the head c's key holds.
func retiredTail(t *testing.T, r *rig, c *contextClient, what string, seq uint64) {
	t.Helper()
	from := time.Now()
	answer := c.tailCheck()
	challenge := tailChallenge(t, what, native.ContextChallengeRetired, answer)
	boundBy(t, r, c, answer.RequestID, challenge, bindingWant{reason: native.ContextChallengeRetired, retirement: &native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}}, from, time.Now())
}

func TestAContextSubjectWithNoRecordAnswersUnknown(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	from := time.Now()
	answer := c.tailCheck()
	challenge := tailChallenge(t, "the tail check of a context with no record", native.ContextChallengeUnknown, answer)
	boundBy(t, r, c, answer.RequestID, challenge, bindingWant{reason: native.ContextChallengeUnknown}, from, time.Now())
	if !challenge.GenerationSeen.IsZero() {
		t.Errorf("the tail check's challenge carries generation_seen %s, want none while the generation key does not exist", challenge.GenerationSeen)
	}
	result, refusal := c.retireAs(newChangeID())
	contextRefusedAs(t, "the retirement of a context with no record", native.ContextRefusalUnknown, result, refusal)
	text, err := listenerwire.EncodeCatchupTopicText(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	partRefused(t, c, listenerwire.CatchupVerbFollow, native.ContextPartRequest{
		Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}},
	}, native.ContextRefusalUnknown)
	c.noRecords("the tail check, retirement and follow part request of a context with no record")
}

// The third history of case (25h): while no collection pass has run, the replica's own collection
// held off by its first hour, the bucket's current generation has no generation key. A new context's
// challenge carries no generation_seen, and its registration stores no generation key. A collection
// pass then creates g.<generation> once, with an empty body, and a second new context's challenge
// carries that key's stored time, as the bucket's stream holds it, as generation_seen.
func TestAMissingHeadsChallengeCarriesTheGenerationKeysStoredTimeOnceAPassCreatedIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	key, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
	if err != nil {
		t.Fatal(err)
	}
	first := r.contextOf(1, rigSession, 0)
	if challenge := challenged(t, "the first new context's registration", first.registerWith(first.registerRequest(alphaTopic))); !challenge.GenerationSeen.IsZero() {
		t.Errorf("the challenge before any pass carries generation_seen %s, want none", challenge.GenerationSeen)
	}
	if msg, held := collectionKey(t, r, key); held {
		t.Fatalf("the registration stored the generation key: %+v", msg)
	}
	collectionPass(t, passCollector(a))
	created := collectionPresent(t, r, key)
	if len(created.Data) != 0 {
		t.Errorf("the pass stored the generation key with the body %q, want none", created.Data)
	}
	second := r.contextOf(1, rigSession, 1)
	if challenge := challenged(t, "the second new context's registration", second.registerWith(second.registerRequest(alphaTopic))); !challenge.GenerationSeen.Equal(created.Time) {
		t.Errorf("the challenge after the pass carries generation_seen %s, want the key's stored time %s", challenge.GenerationSeen, created.Time)
	}
	if msg := collectionPresent(t, r, key); msg.Sequence != created.Sequence {
		t.Errorf("a registration stored the generation key again at %d, after the pass's %d", msg.Sequence, created.Sequence)
	}
}

// restoreBucket restores envoy_context_records from a snapshot taken now, every proxy of the rig cut
// meanwhile, as a restore that starts a new generation: the restored stream names its restore in a
// recovery record, which gives it a new identity, and the next epoch's source takes its records from
// the write after the snapshot's last.
func restoreBucket(t *testing.T, r *rig) {
	t.Helper()
	ctx := testnats.Context(t)
	proxies := r.proxies()
	for _, proxy := range proxies {
		proxy.Cut()
	}
	previous := r.writer.ContextRecordsIdentity()
	boundary := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	notifications := r.streamInfo(bus.Stream).Config
	epoch := nextHeadEpoch(t, notifications.Sources)
	snapshot, err := testnats.SnapshotStream(ctx, r.operator, catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	notifications.Sources = nil
	if _, err := r.js.UpdateStream(ctx, notifications); err != nil {
		t.Fatal(err)
	}
	if err := r.js.DeleteStream(ctx, catchuptest.ContextRecordsStream); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitMetaApplied(t)
	if err := testnats.RestoreStream(ctx, r.operator, catchuptest.ContextRecordsStream, snapshot); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
	writeBucketRecovery(t, r, previous, boundary, epoch)
	catchuptest.AttachHeadSource(t, r.cluster, epoch, boundary+1)
	for _, proxy := range proxies {
		proxy.Restore()
	}
}

// The fourth history of case (25h): after a pass created the current generation's key, the bucket is
// restored from a snapshot that holds that key, which starts a new generation. A new context's
// challenge before the next pass carries no generation_seen; the next pass creates the new
// generation's key, and a challenge after it carries that key's stored time, after the restore.
// Later passes, past 72 hours, store neither generation's key again and delete neither.
func TestABucketRestoreGivesANewGenerationKeyThatLaterPassesLeaveAlone(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	collector := passCollector(a)
	collectionPass(t, collector)
	earlier, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
	if err != nil {
		t.Fatal(err)
	}
	earlierKey := collectionPresent(t, r, earlier)
	restored := time.Now()
	restoreBucket(t, r)
	awaitServing(t, r, a)
	current, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
	if err != nil || current == earlier {
		t.Fatalf("the restore left the generation key %s (%v), want a new generation's", current, err)
	}
	first := r.contextOf(1, rigSession, 0)
	if challenge := challenged(t, "the new context's registration after the restore", first.registerWith(first.registerRequest(alphaTopic))); !challenge.GenerationSeen.IsZero() {
		t.Errorf("the challenge before the next pass carries generation_seen %s, want none", challenge.GenerationSeen)
	}
	collectionPass(t, collector)
	created := collectionPresent(t, r, current)
	if !created.Time.After(restored) {
		t.Errorf("the new generation's key was stored at %s, not after the restore at %s", created.Time, restored)
	}
	second := r.contextOf(1, rigSession, 1)
	if challenge := challenged(t, "a new context's registration after the next pass", second.registerWith(second.registerRequest(alphaTopic))); !challenge.GenerationSeen.Equal(created.Time) {
		t.Errorf("the challenge after the next pass carries generation_seen %s, want the new key's stored time %s", challenge.GenerationSeen, created.Time)
	}
	for range 2 {
		clock.advance(73 * time.Hour)
		collectionPass(t, collector)
		for _, kept := range []bus.SubjectMessage{earlierKey, created} {
			key := strings.TrimPrefix(kept.Subject, "$KV."+native.ContextRecordsBucket+".")
			if msg := collectionPresent(t, r, key); msg.Sequence != kept.Sequence {
				t.Errorf("a later pass left the generation key %s at %d, want %d", key, msg.Sequence, kept.Sequence)
			}
		}
	}
}

// A retry of a registration whose answer was lost, the same change under a fresh request id,
// returns the registration's first commit answer and pair and the triple it captured, its
// mailbox_stream_id included, not a fresh capture, with seq equal to registration_seq, and writes no
// second record; a registration of the context already registered under another change stores
// nothing either, and answers the registration in force under that registration's change id.
func TestARetriedRegistrationReturnsItsFirstPairAndWritesNoSecondRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}})
	c := r.contextOf(1, rigSession, 0)
	answer, request := c.admit(c.registerRequest(alphaTopic))
	first := admitted(t, "the registration", answer)
	h := r.writer.Head(c.sid, c.ctx).Value.Registration
	if first.Commit.Seq != first.Commit.RegistrationSeq || first.MailboxStreamID != h.Watermark.MailboxStreamID ||
		first.Commit.Watermark.Seq != h.Watermark.Seq || !first.Commit.Watermark.At.Equal(h.Watermark.At) {
		t.Errorf("the registration answered %+v under %s, want seq equal to registration_seq and the triple %+v its descriptor holds", first.Commit, first.MailboxStreamID, h.Watermark)
	}
	later := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.ctx})
	retry := admitted(t, "the retried registration", c.registerWith(retryOf(request)))
	if !sameCommit(retry.Commit, first.Commit) || retry.MailboxStreamID != first.MailboxStreamID || retry.Commit.Seq != retry.Commit.RegistrationSeq {
		t.Errorf("the retry answered the commit answer %+v under %s, want the first registration's %+v under %s, captured before the copy %d",
			retry.Commit, retry.MailboxStreamID, first.Commit, first.MailboxStreamID, later)
	}
	other := admitted(t, "the registration under another change", c.register(alphaTopic))
	if other.Commit.Change != request.Change || other.Commit.Seq != first.Commit.Seq || other.Commit.RegistrationSeq != first.Commit.RegistrationSeq ||
		other.Commit.Watermark.Seq != first.Commit.Watermark.Seq || !other.Commit.Watermark.At.Equal(first.Commit.Watermark.At) || other.MailboxStreamID != first.MailboxStreamID {
		t.Errorf("the registration under another change answered %+v, want the registration in force's change, position and pair of %+v", other.Commit, first.Commit)
	}
	if records := c.records(); len(records) != 1 {
		t.Errorf("the context subject holds %d records after the retry, want the first registration's alone", len(records))
	}
}

// A change whose answer was lost and whose context took an unfollow on another replica before its
// retry answers its first commit answer and writes nothing (case 3, first run): replica a commits a
// registration R accepting alpha and beta and a follow F of gamma, whose answers the library loses;
// replica b commits an unfollow of beta and gamma, so neither R nor F is the head's newest change and
// no replica that took R or F is left; on a third replica R's retry and F's retry each find their
// change, among the head subject's records for F, and answer its first commit answer, and the
// bucket's last sequence does not move.
func TestARetryAfterAnUnfollowOnAnotherReplicaAnswersItsFirstCommitAndWritesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	answer, registration := c.admit(c.registerRequest(alphaTopic, betaTopic))
	first := admitted(t, "R", answer)
	follow := newChangeID()
	result, refusal := c.followAs(follow, gammaTopic)
	stored(t, "F", result, refusal)
	followed := *result
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	b := r.start("b", 1, replicaConfig{})
	c.unfollowed(betaTopic, gammaTopic)
	if err := b.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.start("c", 2, replicaConfig{})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	retry := admitted(t, "R's retry", c.registerWith(retryOf(registration)))
	if !sameCommit(retry.Commit, first.Commit) || retry.MailboxStreamID != first.MailboxStreamID {
		t.Errorf("R's retry after the unfollow answered %+v under %s, want R's first commit answer %+v under %s", retry.Commit, retry.MailboxStreamID, first.Commit, first.MailboxStreamID)
	}
	result, refusal = c.followAs(follow, gammaTopic)
	stored(t, "F's retry", result, refusal)
	if !sameCommit(*result, followed) {
		t.Errorf("F's retry after the unfollow answered %+v, want F's first commit answer %+v", *result, followed)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("the retries after the unfollow moved the bucket's last sequence from %d to %d, want no write", before, after)
	}
}

// A follow F of T whose answer was lost is sent again under its own id once its own record has aged
// out of ENVOY_NOTIFICATIONS, while F is still the registered head's newest change and a later record
// that only repeats F is held after it, a witness record or a confirmation as the partition owner
// writes it (case 3, fifth run). The retry is applied against the state in force: it commits a new
// head whose newest change is F with T touched, followed before and after, and answers that record's
// sequence, which is neither F's aged-out one nor the repeat's, under the registration's pair; the
// bucket stores that commit and nothing else but a landing wait's sync. A second retry under F
// answers the same commit answer and writes nothing.
func TestARetriedFollowWhoseRecordAgedOutUnderALaterRepeatCommitsAgain(t *testing.T) {
	for _, row := range []struct {
		name string
		// registered registers c and returns the registration's pair; repeat sets in v what the
		// partition owner's record writes with that pair.
		registered func(t *testing.T, r *rig, c *contextClient) native.ContextRetirementPair
		repeat     func(v *listenerwire.CatchupContextHead, pair native.ContextRetirementPair)
	}{
		{"witness_record", func(t *testing.T, r *rig, c *contextClient) native.ContextRetirementPair {
			// The partition owner's confirmation names the birth pair and no witness, which the
			// witness record then adds.
			_, revision, seq := unconfirmedRegistration(t, r, c)
			pair := native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}
			v := *r.writer.Head(c.sid, c.ctx).Value
			v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
			v.Registration.ContextRetirementPair = &pair
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, revision))
			return pair
		}, func(v *listenerwire.CatchupContextHead, pair native.ContextRetirementPair) {
			v.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: v.Registration.Identity, ContextRetirementPair: pair}
		}},
		{"confirmation", func(t *testing.T, r *rig, c *contextClient) native.ContextRetirementPair {
			commit := c.registered(alphaTopic).Commit
			return native.ContextRetirementPair{Seq: commit.RegistrationSeq, Stream: commit.RegistrationStream}
		}, func(v *listenerwire.CatchupContextHead, pair native.ContextRetirementPair) {
			v.Registration.ContextRetirementPair = &pair
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			r.start("a", 0, recoveryReplicaConfig())
			c := r.contextOf(1, rigSession, 0)
			pair := row.registered(t, r, c)
			follow := newChangeID()
			result, refusal := c.followAs(follow, betaTopic)
			lostSeq := stored(t, "F", result, refusal)
			// An age limit takes every message older than it, so the repeat is written once F's own
			// record has aged out, and lands after it.
			ageOutNotifications(t, r, lostSeq)
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil || h.Value.Change.ID != follow {
				t.Fatalf("after the age-out the head is %+v, want F %s as its newest change", h, follow)
			}
			v := *h.Value
			v.Change.Identity.Revision = new(h.Revision)
			row.repeat(&v, pair)
			repeatSeq := r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq

			result, refusal = c.followAs(follow, betaTopic)
			if got := stored(t, "F's retry", result, refusal); got == lostSeq || got == repeatSeq {
				t.Errorf("F's retry answered the sequence %d, want a new record's, neither F's aged-out %d nor the repeat's %d", got, lostSeq, repeatSeq)
			}
			digest, err := native.TopicDigest(betaTopic)
			if err != nil {
				t.Fatal(err)
			}
			committed := r.writer.Head(c.sid, c.ctx)
			touched := []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}, B: true}}
			if committed.Value == nil || committed.Value.Change.ID != follow || committed.Value.Change.Kind != listenerwire.CatchupChangeFollow || !reflect.DeepEqual(committed.Value.Change.Topics, touched) {
				t.Fatalf("F's retry left the head %+v, want a new commit of F touching %s, followed before and after", committed, betaTopic)
			}
			want := native.ContextCommitAnswer{Change: follow, Seq: r.writer.Landed(c.sid, c.ctx, committed.Revision), RegistrationSeq: pair.Seq, RegistrationStream: pair.Stream, Watermark: committed.Value.Registration.Watermark.ContextWatermark}
			if !sameCommit(*result, want) {
				t.Errorf("F's retry answered %+v, want %+v: the new record's sequence under the registration's pair", *result, want)
			}
			if after := recordsAfter(r, c, repeatSeq); len(after) != 1 || after[0].Revision != committed.Revision {
				t.Errorf("F's retry left %d records after the repeat at %d, want its commit alone", len(after), repeatSeq)
			}
			onlyLandingSyncs(t, r, "F's retry", before, catchuptest.HeadKey(t, c.sid, c.ctx))

			before = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			again, refusal := c.followAs(follow, betaTopic)
			stored(t, "F's second retry", again, refusal)
			if !sameCommit(*again, *result) {
				t.Errorf("F's second retry answered %+v, want the first retry's %+v", *again, *result)
			}
			committedNothing(t, r, c, "F's second retry", committed.Revision, before)
		})
	}
}

// landedAgain restores ENVOY_NOTIFICATIONS under a new identity that keeps every sequence, and gives
// it the next epoch's source from c's head key's revision on, which lands that head again, as a
// restore's new epoch takes again every current head. It returns the sequences of the head's first
// copy and of that later copy.
func landedAgain(t *testing.T, r *rig, c *contextClient) (first, again uint64) {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx)
	first = r.writer.Landed(c.sid, c.ctx, h.Revision)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-landed-again", PreviousStreamID: r.writer.NotificationsIdentity(), StreamID: "an-identity-whose-epoch-lands-again", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
	catchuptest.AttachHeadSource(t, r.cluster, nextHeadEpoch(t, r.streamInfo(bus.Stream).Config.Sources), h.Revision)
	again = testwait.Until(t, "the new epoch's source to land the head again", func() (uint64, bool) {
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Revision == h.Revision && record.Seq > first {
				return record.Seq, true
			}
		}
		return 0, false
	})
	return first, again
}

// resolutionHold holds back, on a replica's pinned connection, every read of the context bucket's
// state from the first classification of the armed context on until the armed send has its answer,
// so a change that resolves its registration again after its step 2 classified it waits on that read
// until its bound, and is answered unavailable.
type resolutionHold struct {
	mu       sync.Mutex
	proxy    *testnats.Proxy
	sid, cid string
	held     *testnats.Withheld
}

// config is config with h's Classified hook.
func (h *resolutionHold) config(config replicaConfig) replicaConfig {
	config.hooks.Classified = h.classified
	return config
}

func (h *resolutionHold) classified(_ context.Context, sid, cid string, _ uint64, _ catchup.Class) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.proxy != nil && h.held == nil && sid == h.sid && cid == h.cid {
		h.held = h.proxy.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, "")
	}
}

// during arms h for c on proxy, sends, and then sends on what h held back. It fails the test where
// proxy is nil: h would hold nothing back, and the send would pass as one under the hold.
func (h *resolutionHold) during(proxy *testnats.Proxy, c *contextClient, send func() (*native.ContextCommitAnswer, *native.ContextRefusal)) (*native.ContextCommitAnswer, *native.ContextRefusal) {
	c.t.Helper()
	if proxy == nil {
		c.t.Fatal("a resolution hold needs its replica's pinned proxy")
	}
	h.mu.Lock()
	h.proxy, h.sid, h.cid = proxy, c.sid, c.ctx
	h.mu.Unlock()
	result, refusal := send()
	h.mu.Lock()
	held := h.held
	h.proxy, h.held = nil, nil
	h.mu.Unlock()
	if held != nil {
		held.Release()
	}
	return result, refusal
}

// A commit answer names the change's own record, the first copy, at which the change took effect,
// never a later copy that repeats it. A restore of ENVOY_NOTIFICATIONS keeps every sequence under a
// new identity, and its new epoch's source lands the head again, later than the first copy that the
// restored stream still holds. A follow sent again under its own id, over a head that is its own
// record, and a session's own retirement under a new change id over the retirement in force each
// answer the first copy's sequence, the commit answer the change was first given, and write nothing.
// Each is sent again twice: first with every read answered, where a wait for the head's landing
// would find the later copy, then with every read of the context bucket's state on the replica's
// pinned connection held back from the context's first classification on until the answer comes
// (resolutionHold): the follow's step 2 classifies its head registered at the pair it answers, so it
// resolves that registration no second time.
func TestACommitAnswerNamesTheFirstCopyOnceANewEpochLandsTheHeadAgain(t *testing.T) {
	for _, row := range []struct {
		name string
		// commit commits a change of c and returns its commit answer and a send of the change again,
		// under its own id or a new one.
		commit func(t *testing.T, c *contextClient) (native.ContextCommitAnswer, func() (*native.ContextCommitAnswer, *native.ContextRefusal))
	}{
		{"a follow sent again under its own id", func(t *testing.T, c *contextClient) (native.ContextCommitAnswer, func() (*native.ContextCommitAnswer, *native.ContextRefusal)) {
			change := newChangeID()
			result, refusal := c.followAs(change, betaTopic)
			stored(t, "the follow", result, refusal)
			return *result, func() (*native.ContextCommitAnswer, *native.ContextRefusal) { return c.followAs(change, betaTopic) }
		}},
		{"a retirement over the retirement in force", func(t *testing.T, c *contextClient) (native.ContextCommitAnswer, func() (*native.ContextCommitAnswer, *native.ContextRefusal)) {
			result, refusal := c.retireAs(newChangeID())
			stored(t, "the retirement", result, refusal)
			return *result, func() (*native.ContextCommitAnswer, *native.ContextRefusal) { return c.retireAs(newChangeID()) }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			hold := &resolutionHold{}
			a := r.start("a", 0, hold.config(recoveryReplicaConfig()))
			c := r.contextOf(1, rigSession, 0)
			c.registered(alphaTopic)
			committed, send := row.commit(t, c)
			first, again := landedAgain(t, r, c)
			if first != committed.Seq {
				t.Fatalf("the change's own record is at %d, want its commit answer's %d", first, committed.Seq)
			}
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			for _, sent := range []struct {
				what string
				send func() (*native.ContextCommitAnswer, *native.ContextRefusal)
			}{
				{"the change sent again", send},
				{"the change sent again under the hold", func() (*native.ContextCommitAnswer, *native.ContextRefusal) { return hold.during(a.pinned, c, send) }},
			} {
				result, refusal := sent.send()
				if got := stored(t, sent.what, result, refusal); got != first {
					t.Errorf("%s answered the sequence %d, want the first copy's %d, not the later copy's %d", sent.what, got, first, again)
				}
				want := committed
				want.Change = result.Change
				if !sameCommit(*result, want) {
					t.Errorf("%s answered %+v, want the first commit answer %+v under its own change id", sent.what, *result, want)
				}
			}
			committedNothing(t, r, c, "the change sent again", revision, before)
		})
	}
}

// A retry of a change whose answer was lost answers the same commit answer after a restore of
// ENVOY_NOTIFICATIONS changes its identity: the registration's registration_stream is the SHA-256 of
// the identity its record landed under, which the recorded restore kept, so the retry of the
// registration, and of a follow under it, answers it and not the stream's identity now, while a
// registration whose record lands after the restore names the new identity's.
func TestARetryAnswersTheIdentityItsRegistrationLandedUnder(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}})
	c := r.contextOf(1, rigSession, 0)
	answer, request := c.admit(c.registerRequest(alphaTopic))
	first := admitted(t, "the registration", answer)
	landed := r.writer.RegistrationStream()
	if first.Commit.RegistrationStream != landed {
		t.Fatalf("the registration answered the registration_stream %s, want %s, the digest of ENVOY_NOTIFICATIONS' identity its record landed under", first.Commit.RegistrationStream, landed)
	}
	follow := newChangeID()
	followed, refusal := c.followAs(follow, betaTopic)
	stored(t, "the follow", followed, refusal)

	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-retry-identity", PreviousStreamID: r.writer.NotificationsIdentity(), StreamID: "an-identity-after-a-restore", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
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
	other := r.contextOf(1, rigSession, 1).registered(alphaTopic)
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
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Errorf("the registration under an identity no stream identity holds was answered %s, want unavailable with retry_after_ms %d", raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	c.noRecords("the registration under an identity no stream identity holds")

	r.writer.SetNotificationsIdentity(restored)
	retried, _ := c.admit(retryOf(request))
	again := admitted(t, "the registration once the identity is valid", retried)
	if want := r.writer.RegistrationStream(); again.Commit.RegistrationStream != want {
		t.Errorf("the registration once the identity is valid answered the registration_stream %s, want %s, that identity's digest", again.Commit.RegistrationStream, want)
	}
}

// unknownRegistration leaves c's head a registration with no lost member whose registration the
// resolver gives unknown, in the fourth unknown history of (24h): a test-written registration whose
// confirmation names its own record as its birth pair and witness, whose records then expire, and a
// restore of ENVOY_NOTIFICATIONS from an archive of an earlier identity, whose recorded restores
// reach neither pair; the new epoch's source then lands the head again. The head follows follows. It
// returns the head's revision.
func unknownRegistration(t *testing.T, r *rig, c *contextClient, follows ...string) uint64 {
	t.Helper()
	_, revision, seq := unconfirmedRegistration(t, r, c)
	v := *r.writer.Head(c.sid, c.ctx).Value
	if len(follows) != 0 {
		v.Follows = slices.Sorted(slices.Values(topicDigests(t, follows)))
	}
	v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
	stream := r.writer.RegistrationStream()
	v.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: stream}
	v.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: v.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: stream}}
	revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
	(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, revision)}).expireRecords(t, r)
	last := r.streamInfo(bus.Stream).State.LastSeq
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-unknown-registration", PreviousStreamID: "test-written-archive", StreamID: "restored-from-an-earlier-archive", RestoredThrough: last})
	catchuptest.AttachHeadSource(t, r.cluster, 2, revision)
	testwait.Until(t, "the new epoch's source to land the head again", func() (uint64, bool) {
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Revision == revision && record.Seq > last {
				return record.Seq, true
			}
		}
		return 0, false
	})
	return revision
}

// A follow and an unfollow over a registration that resolves unknown are refused unknown (case 23,
// eighth run): against the fourth unknown history of (24h) (unknownRegistration), each is refused
// with the refusal unknown (native.ContextRefusal), which carries no position, and against a
// registered head whose evidence read fails, each answers unavailable with its retry. In both, step
// 2 stores nothing but the landing wait's sync and, for an unknown answer, the read fence it waits
// for: the text of a topic not yet stored is stored once, with its follower index key, by the
// follow's step 1, which charges them once to the context's byte budget, and takes no effect: a
// collection pass past 72 hours collects the text.
func TestAFollowOverARegistrationThatResolvesUnknownIsRefusedUnknown(t *testing.T) {
	for _, row := range []struct {
		name    string
		refusal string
		build   func(t *testing.T, r *rig, c *contextClient) func()
	}{
		{"a registration that resolves unknown", native.ContextRefusalUnknown, func(t *testing.T, r *rig, c *contextClient) func() {
			unknownRegistration(t, r, c)
			return func() {}
		}},
		{"a registered head whose evidence read fails", native.ContextRefusalUnavailable, func(t *testing.T, r *rig, c *contextClient) func() {
			_, revision, seq := unconfirmedRegistration(t, r, c)
			v := *r.writer.Head(c.sid, c.ctx).Value
			v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
			v.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, revision))
			config := r.streamInfo(bus.Stream).Config
			key := listenerwire.CatchupRecoveryMetadataPrefix + "invalid"
			config.Metadata[key] = "{}"
			if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
				t.Fatal(err)
			}
			return func() {
				config := r.streamInfo(bus.Stream).Config
				delete(config.Metadata, key)
				if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			mend := row.build(t, r, c)
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			text := collectionTopic(t, c.ctx, gammaTopic)
			textStores := publishesOn(t, r, "$KV."+native.ContextRecordsBucket+"."+text)
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			result, refusal := c.followAs(newChangeID(), gammaTopic)
			follow := contextRefusedAs(t, "the follow of a topic not yet stored", row.refusal, result, refusal)
			result, refusal = c.unfollowAs(newChangeID(), alphaTopic)
			unfollow := contextRefusedAs(t, "the unfollow", row.refusal, result, refusal)
			if row.refusal == native.ContextRefusalUnavailable && (follow.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs || unfollow.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs) {
				t.Errorf("the refusals %+v and %+v carry no one-second retry", follow, unfollow)
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Revision != revision {
				t.Errorf("the refused follow and unfollow moved the head from %d to %d", revision, h.Revision)
			}
			follower, _ := indexKeysOf(t, c, gammaTopic, false)
			onlyLandingSyncs(t, r, "the refused follow and unfollow", before, "$KV."+native.ContextRecordsBucket+"."+text, "$KV."+native.ContextRecordsBucket+"."+follower, fenceSubject(t, c.sid), "$KV."+native.ContextRecordsBucket+"."+budgetKey(t, c))
			want := 0
			if row.refusal == native.ContextRefusalUnknown {
				want = 2
			}
			if got := fences(); got != want {
				t.Errorf("the refused follow and unfollow wrote %d read fences, want %d: one for each unknown answer", got, want)
			}
			if n := textStores(); n != 1 {
				t.Errorf("the refused follow and unfollow stored gamma's text %d times, want once, by the follow's step 1", n)
			}
			collectionPresent(t, r, follower)
			collectionPresent(t, r, text)
			mend()
			clock.advance(73 * time.Hour)
			collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
			collectionDeleted(t, r, text, "72h")
		})
	}
}

func publishesOn(t *testing.T, r *rig, subject string) func() int {
	t.Helper()
	r.replicas.mu.Lock()
	before := make(map[*replica]int, len(r.replicas.all))
	for _, p := range r.replicas.all {
		before[p] = p.count(t, subject)
	}
	r.replicas.mu.Unlock()
	return func() int {
		t.Helper()
		r.replicas.mu.Lock()
		defer r.replicas.mu.Unlock()
		n := 0
		for _, p := range r.replicas.all {
			n += p.count(t, subject) - before[p]
		}
		return n
	}
}

// A session's own retirement over a registration that resolves unknown is refused unknown: a
// retirement answers retired only over a registration that the resolver's first four rows resolve
// to a pair. One such registration has neither a witness nor a birth pair and its own record left
// before any confirmation, while the bucket's source holds a later sync. Its step 2 writes no
// confirmation and nothing but the landing wait's sync and the read fence its unknown answer waits
// for, so the registration stays unconfirmed.
func TestASessionsOwnRetirementOverAnUnresolvedRegistrationIsRefusedUnknown(t *testing.T) {
	for _, row := range []struct {
		name  string
		build func(t *testing.T, r *rig, c *contextClient)
	}{
		{"a registration that resolves unknown", func(t *testing.T, r *rig, c *contextClient) { unknownRegistration(t, r, c) }},
		{"a registration whose own record left before any confirmation", func(t *testing.T, r *rig, c *contextClient) {
			_, revision, _ := unconfirmedRegistration(t, r, c)
			(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, revision)}).expireRecords(t, r)
			landSync(t, r)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			row.build(t, r, c)
			r.start("a", 0, replicaConfig{})
			head, before := r.writer.Head(c.sid, c.ctx), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			result, refusal := c.retireAs(newChangeID())
			contextRefusedAs(t, "the session's own retirement", native.ContextRefusalUnknown, result, refusal)
			fencedNothing(t, r, c, "the refused retirement", head.Revision, before, fences, 1)
			if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || (h.Value.Registration.ContextRetirementPair == nil) != (head.Value.Registration.ContextRetirementPair == nil) {
				t.Errorf("the refused retirement left the head %+v, want the registration as it was", h)
			}
		})
	}
}

func TestASessionsOwnRetirementOverAnUnresolvedRegistrationPreservesItsHeadAndSourcedRecords(t *testing.T) {
	for _, row := range []struct {
		name  string
		build func(t *testing.T, r *rig, c *contextClient)
	}{
		{"a registration that resolves unknown", func(t *testing.T, r *rig, c *contextClient) { unknownRegistration(t, r, c) }},
		{"a registration whose own record left before any confirmation", func(t *testing.T, r *rig, c *contextClient) {
			_, revision, _ := unconfirmedRegistration(t, r, c)
			(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, revision)}).expireRecords(t, r)
			landSync(t, r)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c := r.contextOf(1, rigSession, 0)
			row.build(t, r, c)
			r.start("a", 0, replicaConfig{})
			head, before := r.writer.Head(c.sid, c.ctx), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			notifications := r.streamInfo(bus.Stream).State
			first := native.ContextRetirementPair{Seq: notifications.FirstSeq, Stream: r.writer.RegistrationStream()}
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			change := newChangeID()
			t.Logf("retirement change=%s initial_head_revision=%d notifications_first_pair=%+v notifications_last_seq=%d initial_head=%s", change, head.Revision, first, notifications.LastSeq, encoded(*head.Value))
			result, refusal := c.retireAs(change)
			t.Logf("retirement change=%s result=%+v refusal=%+v", change, result, refusal)
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil {
				t.Errorf("retirement change=%s left head_revision=%d with no head value: %+v", change, h.Revision, h)
			} else {
				t.Logf("retirement change=%s head_revision=%d status=%s change_kind=%s stored_change=%s head=%s", change, h.Revision, h.Value.Status, h.Value.Change.Kind, h.Value.Change.ID, encoded(*h.Value))
				if h.Revision != head.Revision {
					r.writer.Landed(c.sid, c.ctx, h.Revision)
				}
			}
			for _, record := range recordsAfter(r, c, notifications.LastSeq) {
				v := record.Value
				if v == nil {
					t.Errorf("retirement change=%s wrote source_revision=%d record_seq=%d with no head value: %+v", change, record.Revision, record.Seq, record)
					continue
				}
				t.Logf("retirement change=%s source_revision=%d record_seq=%d status=%s change_kind=%s stored_change=%s own_record=%t record=%s", change, record.Revision, record.Seq, v.Status, v.Change.Kind, v.Change.ID, contextstate.OwnRecord(v, record.Revision), encoded(*v))
				if head.Value.Registration.ContextRetirementPair == nil && v.Registration.ContextRetirementPair != nil {
					t.Errorf("retirement change=%s confirmed registration=%s at pair=%+v notifications_first_pair=%+v first_sequence_confirmation=%t source_revision=%d record_seq=%d status=%s change_kind=%s", change, v.Registration.ID, *v.Registration.ContextRetirementPair, first, *v.Registration.ContextRetirementPair == first, record.Revision, record.Seq, v.Status, v.Change.Kind)
				}
				if v.Change.ID == change && v.Change.Kind == listenerwire.CatchupChangeRetirement && v.Status == listenerwire.CatchupStatusRetired {
					t.Errorf("retirement change=%s stored a retirement at source_revision=%d record_seq=%d head_revision=%d status=%s change_kind=%s own_record=%t", change, record.Revision, record.Seq, h.Revision, v.Status, v.Change.Kind, contextstate.OwnRecord(v, record.Revision))
				} else {
					t.Errorf("retirement change=%s wrote a head record at source_revision=%d record_seq=%d status=%s change_kind=%s stored_change=%s, want no head record", change, record.Revision, record.Seq, v.Status, v.Change.Kind, v.Change.ID)
				}
			}
			fencedNothing(t, r, c, "the session's own retirement", head.Revision, before, fences, 1)
			if h.Value != nil && !reflect.DeepEqual(h.Value, head.Value) {
				t.Errorf("retirement change=%s changed the head from %s to %s", change, encoded(*head.Value), encoded(*h.Value))
			}
			if h.Value == nil || !reflect.DeepEqual(h.Value.Registration.ContextRetirementPair, head.Value.Registration.ContextRetirementPair) || !sameWitness(h.Value.Registration.Witness, head.Value.Registration.Witness) {
				t.Errorf("retirement change=%s changed the registration's confirmation or witness at head_revision=%d", change, h.Revision)
			}
			if result != nil || refusal == nil || refusal.Refused != native.ContextRefusalUnknown {
				t.Errorf("retirement change=%s answered result %+v, refusal %+v; want native refusal unknown", change, result, refusal)
			}
		})
	}
}

// A registration equal to the one in force commits nothing and answers its resolved pair (case
// 19): after a registration's record expires, a restore of ENVOY_NOTIFICATIONS that keeps its
// sequence gives the stream a new identity, and the library registers again with the same accepted
// set, under a new change id and with no acknowledges, through another replica. It writes nothing
// but the landing wait's sync, and its answer names the witness's pair, which ResolveRegistration
// returns from the descriptor, with seq equal to registration_seq, the captured triple the
// descriptor holds and the change id of the registration in force in place of the request's.
func TestARegistrationEqualToTheOneInForceCommitsNothingAndAnswersItsResolvedPair(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	answer, request := c.admit(c.registerRequest(alphaTopic))
	first := admitted(t, "the registration", answer)
	descriptor := r.writer.Head(c.sid, c.ctx).Value.Registration
	(resolutionState{c: c, expireThrough: r.streamInfo(bus.Stream).State.LastSeq}).expireRecords(t, r)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-equal-registration", PreviousStreamID: r.writer.NotificationsIdentity(), StreamID: "restored-after-the-expiry", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.start("b", 2, replicaConfig{})
	other := r.contextOf(2, rigSession, 0)
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	again := admitted(t, "the registration again", other.registerWith(other.registerRequest(alphaTopic)))
	pair := native.ContextRetirementPair{Seq: descriptor.Witness.Seq, Stream: descriptor.Witness.Stream}
	if pair.Seq < 1 || pair.Seq != first.Commit.RegistrationSeq || pair.Stream != first.Commit.RegistrationStream {
		t.Fatalf("the descriptor's witness %+v, want the registration's answered pair %d/%s", pair, first.Commit.RegistrationSeq, first.Commit.RegistrationStream)
	}
	answersPair(t, "the registration again", again, request.Change, pair)
	if again.MailboxStreamID != descriptor.Watermark.MailboxStreamID || again.Commit.Watermark.Seq != descriptor.Watermark.Seq || !again.Commit.Watermark.At.Equal(descriptor.Watermark.At) {
		t.Errorf("the registration again answered the triple %s/%+v, want the descriptor's %+v", again.MailboxStreamID, again.Commit.Watermark, descriptor.Watermark)
	}
	committedNothing(t, r, c, "the registration again", revision, before)
}

// A found change is answered only while the context classifies registered (case 3's second run and
// case 25j): a registration R1, confirmed and landed, is followed by a registration R2 with another
// position and another watermark, and R1's retry is answered with R1's own position and watermark,
// never R2's, and leaves the bucket's last sequence where it was. Once a loss mark is written over
// the head, R1's retry and R2's, each of which step 2 finds, are answered the lost head's challenge
// and commit nothing.
func TestAFoundChangeIsAnsweredOnlyWhileTheContextClassifiesRegistered(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	r.start("b", 1, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	answer, r1 := c.admit(c.registerRequest(alphaTopic))
	first := admitted(t, "R1", answer)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.ctx})
	second := r.contextOf(2, rigSession, 0).registered(betaTopic)
	if second.Commit.RegistrationSeq == first.Commit.RegistrationSeq || second.Commit.Watermark.Seq == first.Commit.Watermark.Seq {
		t.Fatalf("R2 answered %+v, want another position and watermark than R1's %+v", second.Commit, first.Commit)
	}
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	retry := admitted(t, "R1's retry", c.registerWith(retryOf(r1)))
	if !sameCommit(retry.Commit, first.Commit) || retry.MailboxStreamID != first.MailboxStreamID {
		t.Errorf("R1's retry answered %+v under %s, want R1's own %+v under %s, never R2's %+v", retry.Commit, retry.MailboxStreamID, first.Commit, first.MailboxStreamID, second.Commit)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("R1's retry moved the bucket's last sequence from %d to %d, want no write", before, after)
	}
	h := r.writer.Head(c.sid, c.ctx)
	lost := *h.Value
	lost.Lost = listenerwire.CatchupLostKept
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, lost, h.Revision))
	for _, request := range []listenerwire.CatchupRegisterRequest{retryOf(r1), registrationOf(t, r, c)} {
		challenge := challengeOf(t, r, c, "a found registration's retry over the lost head", request)
		if challenge.Challenge.Reason != native.ContextChallengeUnknown {
			t.Errorf("a found registration's retry over the lost head was challenged %+v, want unknown", challenge.Challenge)
		}
	}
}

// lostUnconfirmed writes, as a test identity, mark as the lost member of c's head over a
// registration that no reader has confirmed (unconfirmedRegistration, markedLost), and returns
// that head once its record has landed with the sequence of that record.
func lostUnconfirmed(t *testing.T, r *rig, c *contextClient, mark listenerwire.CatchupContextLossMark) (catchuptest.StoredHead, uint64) {
	t.Helper()
	unconfirmedRegistration(t, r, c)
	seq := markedLost(t, r, c, mark)
	return r.writer.Head(c.sid, c.ctx), seq
}

// keptLost fails t unless every record of c's head subject after the loss mark's record at marked
// keeps lost's mark and names its registration unconfirmed with no witness, but those of the
// registration replacement, which replaces the lost head.
func keptLost(t *testing.T, r *rig, c *contextClient, lost catchuptest.StoredHead, marked uint64, replacement string) {
	t.Helper()
	for _, record := range recordsAfter(r, c, marked) {
		v := record.Value
		if v == nil || replacement != "" && v.Registration.ID == replacement {
			continue
		}
		if v.Lost != lost.Value.Lost || v.Registration.ContextRetirementPair != nil || v.Registration.Witness != nil {
			t.Errorf("the record at %d over the lost head holds lost %q, birth pair %+v and witness %+v; want lost %q, unconfirmed, with no witness", record.Seq, v.Lost, v.Registration.ContextRetirementPair, v.Registration.Witness, lost.Value.Lost)
		}
	}
}

// No reader confirms or witnesses a lost head, and every write keeps lost (case 17): a test identity
// writes a head with the lost member over a registration that no reader has confirmed, and the
// context then takes, each in a run of its own, a follow, an unfollow, a tail check, a collection
// record, a session's own retirement, an owner's retirement, a confirmation and a witness record
// asked of it directly, and the registration again. After each run but the registration again the
// tail check answers the unknown challenge, each write keeps the lost member, and no record
// confirms the registration or names its witness: the follow and the unfollow are refused unknown
// and, with the tail check, write only the read fence over the lost head that their unknown answer
// waits for (R7), and the confirmation and witness record asked directly write nothing; the
// collection record, the session's own retirement and the owner's retirement keep lost. Only
// the acknowledged registration writes a head with no lost member, and after it the context answers
// registered. A confirmation and a witness record asked of a retirement write nothing either.
func TestNoReaderConfirmsOrWitnessesALostHeadAndEveryWriteKeepsLost(t *testing.T) {
	type run func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string
	rows := []struct {
		name   string
		writes bool
		fences int
		ownRig bool
		run    run
	}{
		{name: "a follow", fences: 1, run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			result, refusal := c.followAs(newChangeID(), alphaTopic)
			contextRefusedAs(t, "the follow of the lost head", native.ContextRefusalUnknown, result, refusal)
			return ""
		}},
		{name: "an unfollow", fences: 1, run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			result, refusal := c.unfollowAs(newChangeID(), alphaTopic)
			contextRefusedAs(t, "the unfollow of the lost head", native.ContextRefusalUnknown, result, refusal)
			return ""
		}},
		{name: "a tail check", fences: 1, run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			c.tailCheck()
			return ""
		}},
		{name: "a collection record", writes: true, ownRig: true, run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			text, err := listenerwire.EncodeCatchupTopicText(gammaTopic)
			if err != nil {
				t.Fatal(err)
			}
			key := collectionTopic(t, c.ctx, gammaTopic)
			r.writer.WriteKey(key, text, 0)
			clock.advance(73 * time.Hour)
			collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
			collectionDeleted(t, r, key, "72h")
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil || h.Value.Collect == nil || h.Value.Lost != lost.Value.Lost {
				t.Fatalf("the collection pass left the head %+v, want its collection record keeping lost %q", h, lost.Value.Lost)
			}
			r.writer.Landed(c.sid, c.ctx, h.Revision)
			return ""
		}},
		{name: "a session's own retirement", writes: true, run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			change := newChangeID()
			result, refusal := c.retireAs(change)
			stored(t, "the session's own retirement of the lost head", result, refusal)
			if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Change.ID != change || h.Value.Status != listenerwire.CatchupStatusRetired || h.Value.Lost != lost.Value.Lost {
				t.Fatalf("the session's own retirement of the lost head at %d left the head %+v, want its retirement keeping lost %q", lost.Revision, h, lost.Value.Lost)
			}
			return ""
		}},
		{name: "an owner's retirement", writes: true, run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 1, Revision: lost.Revision}
			seq := r.writer.OwnerRetirementRequest(0, encode(t, request))
			consumer, err := r.js.Consumer(testnats.Context(t), bus.Stream, topology.CatchupRetirementsDurable)
			if err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the owner's retirement request to be acknowledged", func() (uint64, bool) {
				info, err := consumer.Info(testnats.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				return info.AckFloor.Stream, info.AckFloor.Stream >= seq
			})
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired || h.Value.Retirement == nil || h.Value.Retirement.Revision != lost.Revision || h.Value.Lost != lost.Value.Lost {
				t.Fatalf("the owner's retirement over the lost head at %d left the head %+v, want a retirement keeping lost %q", lost.Revision, h, lost.Value.Lost)
			}
			r.writer.Landed(c.sid, c.ctx, h.Revision)
			return ""
		}},
		{name: "a confirmation asked of the lost head", run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			if confirmed, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx); err == nil {
				t.Errorf("a confirmation asked of the lost head wrote %+v", confirmed)
			}
			return ""
		}},
		{name: "a witness record asked of the lost head", run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			var pair native.ContextRetirementPair
			for _, record := range r.writer.Records(c.sid, c.ctx) {
				if record.Value != nil && record.Value.Change.ID == lost.Value.Registration.ID && pair.Seq == 0 {
					pair = native.ContextRetirementPair{Seq: record.Seq, Stream: r.writer.RegistrationStream()}
				}
			}
			if witnessed, err := catchup.WitnessHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx, pair); err == nil {
				t.Errorf("a witness record asked of the lost head wrote %+v", witnessed)
			}
			return ""
		}},
		{name: "the registration again", writes: true, run: func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient, lost catchuptest.StoredHead) string {
			request := c.registerRequest()
			challenge := challengeOf(t, r, c, "the registration again without acknowledges", request)
			acknowledged := acknowledging(request, challenge.Challenge)
			replacedBy(t, r, c, "the acknowledged registration", acknowledged, admitted(t, "the acknowledged registration", c.registerWith(acknowledged)))
			return acknowledged.Change
		}},
	}
	var sessions []string
	for i := range len(rows) + 1 {
		sessions = append(sessions, fmt.Sprintf("ses_lost_head_%02d", i))
	}
	shared := newRig(t, rigConfig{sessions: sessions})
	sharedClock := &collectionClock{}
	sharedReplica := shared.start("a", 0, replicaConfig{now: sharedClock.now})
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r, a, clock, sid := shared.on(t), sharedReplica, sharedClock, sessions[i]
			if row.ownRig {
				r, clock, sid = newRig(t, rigConfig{}), &collectionClock{}, rigSession
				a = r.start("a", 0, replicaConfig{now: clock.now})
			}
			c := r.contextOf(1, sid, 0)
			lost, marked := lostUnconfirmed(t, r, c, listenerwire.CatchupLostKept)
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			replacement := row.run(t, r, a, clock, c, lost)
			if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; !row.writes && after != before+uint64(row.fences) {
				t.Errorf("%s moved the bucket's last sequence from %d to %d, want %d read fences", row.name, before, after, row.fences)
			}
			if got := fences(); !row.writes && got != row.fences {
				t.Errorf("%s wrote %d read fences, want %d", row.name, got, row.fences)
			}
			keptLost(t, r, c, lost, marked, replacement)
			answer := c.tailCheck()
			if replacement != "" {
				registeredTail(t, "the tail check after the acknowledged registration", answer)
			} else {
				tailChallenge(t, "the tail check after "+row.name, native.ContextChallengeUnknown, answer)
			}
		})
	}
	t.Run("a confirmation and a witness record asked of a retirement", func(t *testing.T) {
		r, a := shared.on(t), sharedReplica
		c := r.contextOf(1, sessions[len(rows)], 0)
		_, revision, cut := unconfirmedRegistration(t, r, c)
		v := *r.writer.Head(c.sid, c.ctx).Value
		v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
		v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
		r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, revision))
		before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		if confirmed, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx); err == nil {
			t.Errorf("a confirmation asked of the retirement wrote %+v", confirmed)
		}
		if witnessed, err := catchup.WitnessHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx, native.ContextRetirementPair{Seq: cut, Stream: r.writer.RegistrationStream()}); err == nil {
			t.Errorf("a witness record asked of the retirement wrote %+v", witnessed)
		}
		if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
			t.Errorf("the confirmation and witness record asked of the retirement moved the bucket's last sequence from %d to %d", before, after)
		}
	})
}

// A found change answers the sequence of its own record, the one that committed it, never that of a
// later record that repeats its change id: a collection record repeats a retirement, and a loss mark
// repeats a follow, also one at the very revision it names, as a restore of the bucket that reuses
// revisions writes it. While the change's own record is held, the change sent again under its id
// answers that record; once that record has left ENVOY_NOTIFICATIONS, it names no repeat's
// sequence: the retirement is refused retired and the follow over the lost head is refused
// unknown, and neither writes but the read fence the unknown answer waits for.
func TestAFoundChangeAnswersItsOwnRecordAndNoRepeatOfIt(t *testing.T) {
	// repeat commits a change of c and a later record that repeats it, and returns what the change's
	// retry sends, its commit answer and the repeat's sequence.
	type repeat func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient) (func() (*native.ContextCommitAnswer, *native.ContextRefusal), native.ContextCommitAnswer, uint64)
	retirement := func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient) (func() (*native.ContextCommitAnswer, *native.ContextRefusal), native.ContextCommitAnswer, uint64) {
		change := newChangeID()
		result, refusal := c.retireAs(change)
		stored(t, "the retirement", result, refusal)
		clock.advance(73 * time.Hour)
		if err := collectionAttempt(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}), c.ctx).Collect(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value == nil || h.Value.Collect == nil || h.Value.Change.ID != change {
			t.Fatalf("the collection pass left the head %+v, want a collection record repeating %s", h, change)
		}
		return func() (*native.ContextCommitAnswer, *native.ContextRefusal) { return c.retireAs(change) }, *result, r.writer.Landed(c.sid, c.ctx, h.Revision)
	}
	follow := func(mark func(t *testing.T, r *rig, c *contextClient, mark listenerwire.CatchupContextLossMark) uint64) repeat {
		return func(t *testing.T, r *rig, a *replica, clock *collectionClock, c *contextClient) (func() (*native.ContextCommitAnswer, *native.ContextRefusal), native.ContextCommitAnswer, uint64) {
			change := newChangeID()
			result, refusal := c.followAs(change, betaTopic)
			stored(t, "the follow", result, refusal)
			return func() (*native.ContextCommitAnswer, *native.ContextRefusal) { return c.followAs(change, betaTopic) }, *result, mark(t, r, c, listenerwire.CatchupLostKept)
		}
	}
	for _, row := range []struct {
		name    string
		repeat  repeat
		left    bool
		refused string
	}{
		{"a retirement a collection record repeats", retirement, false, ""},
		{"a retirement a collection record repeats, whose own record has left", retirement, true, native.ContextRefusalRetired},
		{"a follow a loss mark repeats", follow(markedLost), false, ""},
		{"a follow a loss mark repeats, whose own record has left", follow(markedLost), true, native.ContextRefusalUnknown},
		{"a follow a loss mark at the revision it names repeats, whose own record has left", follow(lossMarkAtItsRevision), true, native.ContextRefusalUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			c.registered(alphaTopic)
			retry, commit, repeated := row.repeat(t, r, a, clock, c)
			if repeated <= commit.Seq {
				t.Fatalf("the repeat landed at %d, want after the change's own record at %d", repeated, commit.Seq)
			}
			if row.left {
				// A record leaves ENVOY_NOTIFICATIONS from its front, so the first sequence passes it:
				// one read as none above the first sequence proves nothing.
				stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
				if err != nil {
					t.Fatal(err)
				}
				if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(commit.Seq+1)); err != nil {
					t.Fatal(err)
				}
			}
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			result, refusal := retry()
			if row.left {
				contextRefusedAs(t, "the retry once its own record has left", row.refused, result, refusal)
			} else if got := stored(t, "the retry", result, refusal); got != commit.Seq || result.RegistrationSeq != commit.RegistrationSeq || result.RegistrationStream != commit.RegistrationStream {
				t.Errorf("the retry answered %+v, want its own record's answer %+v, not the repeat at %d", *result, commit, repeated)
			}
			want := 0
			if row.refused == native.ContextRefusalUnknown {
				want = 1
			}
			fencedNothing(t, r, c, "the retry", revision, before, fences, want)
		})
	}
}

// A first registration paused after its creation record lands and before its commit holds no
// registration: its context answers the unknown challenge at the tail check, and the slot record
// does not list it, so a registration that takes the cap's last slot beside it is admitted. Once
// released, its batch meets the slot record that registration moved and it is refused
// too_many_contexts, and the slot record lists the registered contexts alone.
func TestAFirstRegistrationPausedBeforeItsCommitIsNeitherRegisteredNorCounted(t *testing.T) {
	r := newRig(t, rigConfig{})
	var paused atomic.Value
	held, release := make(chan struct{}, 1), make(chan struct{})
	logs := &logLines{}
	r.start("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil)), hooks: catchup.Hooks{RecordWriting: func(ctx context.Context, subject string) {
		if subject != paused.Load() {
			return
		}
		select {
		case held <- struct{}{}:
		default:
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}}})
	var registered []*contextClient
	for i := range catchuptest.ContextCap - 1 {
		c := r.contextOf(1, rigSession, i)
		c.registered(alphaTopic)
		registered = append(registered, c)
	}
	p := r.contextOf(1, rigSession, catchuptest.ContextCap-1)
	paused.Store(p.contextSubject())
	request := p.registerRequest(alphaTopic)
	challenge := challenged(t, "the paused context's first registration", p.registerWith(request))
	sent := acknowledging(request, challenge.Challenge)
	answer := askContextAsync[listenerwire.CatchupRegisterResult](p, listenerwire.CatchupVerbRegister, encode(t, sent))
	testwait.Receive(t, "the paused registration to reach its commit", held)
	creation := r.writer.Head(p.sid, p.ctx)
	if creation.Creation == nil {
		close(release)
		t.Fatalf("the paused registration's head key holds %+v, want its creation record", creation)
	}
	r.writer.Landed(p.sid, p.ctx, creation.Revision)
	tailChallenge(t, "the tail check of the context whose first registration is paused", native.ContextChallengeUnknown, p.tailCheckLogged(logs))
	last := r.contextOf(1, rigSession, catchuptest.ContextCap)
	beside, _ := last.admit(last.registerRequest(alphaTopic))
	close(release)
	admitted(t, "the registration of the cap's last slot beside the paused context", beside)
	if admittedOrCapped(t, "the paused registration", p, sent, testwait.Receive(t, "the paused registration's answer", answer)) {
		t.Errorf("the paused registration took a slot past the cap")
	}
	listsExactly(t, r, "the registrations beside the paused one", rigSession, append(registered, last)...)
}

// With no partition owner writing, as in an outage of every owner, and ENVOY_NOTIFICATIONS'
// retention shortened below that outage, the registered contexts of a session at the cap keep their
// registration once every sourced head of theirs has expired: the first tail check meets a wildcard
// with no record, answers unavailable and puts its replica's sync, and once that sync lands each
// tail check answers from the head key that the context is registered, never unknown or retired, and
// admission's count still holds each, so a registration past the cap is refused too_many_contexts
// and stores nothing.
func TestARegisteredContextWhoseSourcedHeadsExpiredStaysRegisteredAndCounted(t *testing.T) {
	const retention = 3 * time.Second
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Stream != nil && store.Stream.Name == bus.Stream {
			store.Stream.MaxAge = retention
		}
	}})
	r.start("a", 0, replicaConfig{})
	var contexts []*contextClient
	for i := range catchuptest.ContextCap {
		c := r.contextOf(1, rigSession, i)
		c.registered(alphaTopic)
		contexts = append(contexts, c)
	}
	testwait.Until(t, "every sourced head of the session's contexts to expire", func() (bool, bool) {
		for _, c := range contexts {
			if len(r.writer.Records(c.sid, c.ctx)) != 0 {
				return false, false
			}
		}
		return true, true
	})
	tailUnavailable(t, "the first tail check once every sourced head expired", contexts[0].tailCheck())
	awaitSyncLanded(t, r)
	for _, c := range contexts {
		if tail := c.tailCheck(); tail.Result == nil {
			raw, _ := json.Marshal(tail)
			t.Errorf("the tail check of %s, whose sourced heads expired, answered %s, want the context registered", c.ctx, raw)
		}
	}
	listsExactly(t, r, "the contexts whose sourced heads expired", rigSession, contexts...)
	past := r.contextOf(1, rigSession, catchuptest.ContextCap)
	if answer, _ := past.admit(past.registerRequest(alphaTopic)); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTooManyContexts {
		raw, _ := json.Marshal(answer)
		t.Errorf("the registration past the cap of contexts whose sourced heads expired was answered %s, want too_many_contexts", raw)
	}
	past.noRecords("the registration past the cap")
}

// A head holds the accepted state and its newest change alone, not the changes that led to it:
// across 1,000 complete cycles, each a follow and an unfollow of beta, each head the cycles store
// is stored within CatchupContextHeadMaxBytes and touches beta alone, as its change does, and the
// head after the last cycle equals the head after the first in every field but its sequences and
// change ids.
func TestAThousandFollowCyclesLeaveTheHeadAsTheFirstCycleLeftIt(t *testing.T) {
	const cycles = 1000
	r := newRig(t, rigConfig{storeRoom: 56 << 20})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	// committedHead sends a change through send under one change id, again while it is refused
	// unavailable, and fails t unless the head key then holds, as stored, a head within
	// CatchupContextHeadMaxBytes whose change touches touched alone, and the change was stored; it
	// returns that head. The size is read before the answer, since a replica whose own reads refuse
	// an oversized head answers unavailable.
	committedHead := func(what string, touched listenerwire.CatchupHeadTouch, send func(change string) (*native.ContextCommitAnswer, *native.ContextRefusal)) listenerwire.CatchupContextHead {
		t.Helper()
		change := newChangeID()
		result, refusal := send(change)
		for range unavailableRetries {
			if refusal == nil || refusal.Refused != native.ContextRefusalUnavailable {
				break
			}
			result, refusal = send(change)
		}
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, key)
		if err != nil {
			t.Fatalf("read the head key after %s: %v", what, err)
		}
		if len(msg.Data) > listenerwire.CatchupContextHeadMaxBytes {
			t.Fatalf("after %s the head key holds %d bytes, past CatchupContextHeadMaxBytes %d", what, len(msg.Data), listenerwire.CatchupContextHeadMaxBytes)
		}
		stored(t, what, result, refusal)
		head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
		if err != nil {
			t.Fatalf("after %s the head key holds %q: %v", what, msg.Data, err)
		}
		if want := []listenerwire.CatchupHeadTouch{touched}; !slices.Equal(head.Change.Topics, want) {
			t.Fatalf("after %s the head touches %+v, want %+v", what, head.Change.Topics, want)
		}
		return head
	}
	digest, err := native.TopicDigest(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	var first listenerwire.CatchupContextHead
	for i := range cycles {
		committedHead("the follow of beta", listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}}, func(change string) (*native.ContextCommitAnswer, *native.ContextRefusal) {
			return c.followAs(change, betaTopic)
		})
		last := committedHead("the unfollow of beta", listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest}, B: true}, func(change string) (*native.ContextCommitAnswer, *native.ContextRefusal) {
			return c.unfollowAs(change, betaTopic)
		})
		// The change's id, its identity's revision and the head key revision the write expected,
		// sequences of the bucket's stream, name each commit, and are no part of the state.
		last.Change.ID, last.Change.Identity.Revision, last.ExpectedRevision = "", nil, 0
		switch i {
		case 0:
			first = last
		case cycles - 1:
			if !reflect.DeepEqual(last, first) {
				t.Errorf("after %d cycles the head is %+v, want the head after the first cycle %+v but for its sequences and change ids", cycles, last, first)
			}
		}
	}
}

// markedLost writes, as a test identity, mark as the lost member of c's head over the value it
// holds, and returns the sequence its record landed at. Like every rewrite of a head it writes each
// null revision as the revision it names, so it keeps each identity and is no change's own record.
func markedLost(t *testing.T, r *rig, c *contextClient, mark listenerwire.CatchupContextLossMark) uint64 {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx)
	v := *h.Value
	contextstate.NameRevisions(&v, h.Revision)
	v.Lost = mark
	return r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
}

// lossMarkAtItsRevision writes, as a test identity, mark as the lost member of c's head over the
// value it holds, in the shape a restore of the bucket gives a loss mark that it writes at the very
// revision the mark names, which the restore reuses: each null revision named, and the change's
// revision that of the mark itself. It returns the sequence the mark's record landed at.
func lossMarkAtItsRevision(t *testing.T, r *rig, c *contextClient, mark listenerwire.CatchupContextLossMark) uint64 {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx)
	v := *h.Value
	contextstate.NameRevisions(&v, h.Revision)
	next := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq + 1
	v.Change.Identity.Revision, v.Lost = new(next), mark
	if revision := r.writer.WriteHead(c.sid, c.ctx, v, h.Revision); revision != next {
		t.Fatalf("the loss mark of %s took revision %d, want %d, the revision it names", c.ctx, revision, next)
	}
	return r.writer.Landed(c.sid, c.ctx, next)
}

// A change against a head with no registration in force stores nothing (case 23, first and fourth
// runs). A follow of a topic whose text is not yet stored and an unfollow are refused retired
// against a retirement, and unknown against a retirement that carries lost, a head key that holds a
// creation record alone, no head key and a registered head that carries lost; a retirement is
// refused unknown against the first three of those four, and two retirements of the retirement in
// force, each under a new change id, answer its commit answer, watermark included, under their own
// change id. A session's own retirement of the registered head that carries lost commits a
// retirement that keeps lost, and answers its record's sequence under the registration's pair and
// watermark. A follow in parts against the retirement is refused retired at each part request. A
// retired refusal moves neither the bucket's last sequence, h.sync included, nor
// ENVOY_NOTIFICATIONS' last sequence; an unknown one stores one message alone, its read fence over
// the head it answered from (R7). So no request but that commit stores a message on the context's
// subject, a creation record included, or on any subject but the session's read-fence key.
func TestAChangeAgainstAHeadWithNoRegistrationInForceStoresNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	retired := r.contextOf(1, rigSession, 0)
	retired.registered(alphaTopic)
	retirement, refusal := retired.retireAs(newChangeID())
	retirementSeq := stored(t, "the retirement", retirement, refusal)
	lostRetirement := r.contextOf(1, rigSession, 1)
	lostRetirement.registered(alphaTopic)
	lostRetirement.retired()
	markedLost(t, r, lostRetirement, listenerwire.CatchupLostKept)
	creation := r.contextOf(1, rigSession, 2)
	r.writer.Landed(creation.sid, creation.ctx, r.writer.WriteHead(creation.sid, creation.ctx, listenerwire.CatchupContextCreation{Create: true}, 0))
	missing := r.contextOf(1, rigSession, 3)
	lostRegistration := r.contextOf(1, rigSession, 4)
	lostRegistered := lostRegistration.registered(alphaTopic)
	markedLost(t, r, lostRegistration, listenerwire.CatchupLostKept)

	for _, row := range []struct {
		name    string
		c       *contextClient
		refused string
	}{
		{"the retirement", retired, native.ContextRefusalRetired},
		{"the retirement that carries lost", lostRetirement, native.ContextRefusalUnknown},
		{"the creation record alone", creation, native.ContextRefusalUnknown},
		{"no head key", missing, native.ContextRefusalUnknown},
		{"the registered head that carries lost", lostRegistration, native.ContextRefusalUnknown},
	} {
		before, records := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq, len(r.writer.Records(row.c.sid, row.c.ctx))
		notifications := r.streamInfo(bus.Stream).State.LastSeq
		fence := fenceSubject(t, row.c.sid)
		fences, seen := publishesOn(t, r, fence), 0
		want := 0
		if row.refused == native.ContextRefusalUnknown {
			want = 1
		}
		unchanged := func(what string) {
			t.Helper()
			after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			if after != before+uint64(want) {
				t.Errorf("%s against %s moved the bucket's last sequence from %d to %d, want %d read fences", what, row.name, before, after, want)
			}
			onlyLandingSyncs(t, r, what+" against "+row.name, before, fence)
			if got := fences() - seen; got != want {
				t.Errorf("%s against %s wrote %d read fences, want %d", what, row.name, got, want)
			}
			before, seen = after, fences()
			if got := len(r.writer.Records(row.c.sid, row.c.ctx)); got != records {
				t.Errorf("%s against %s left %d records on the context's subject, want %d", what, row.name, got, records)
			}
			if after := r.streamInfo(bus.Stream).State.LastSeq; after != notifications {
				t.Errorf("%s against %s moved %s's last sequence from %d to %d", what, row.name, bus.Stream, notifications, after)
			}
		}
		result, refusal := row.c.followAs(newChangeID(), betaTopic)
		contextRefusedAs(t, "the follow against "+row.name, row.refused, result, refusal)
		unchanged("the follow")
		result, refusal = row.c.unfollowAs(newChangeID(), alphaTopic)
		contextRefusedAs(t, "the unfollow against "+row.name, row.refused, result, refusal)
		unchanged("the unfollow")
		switch row.c {
		case retired:
			for range 2 {
				change := newChangeID()
				result, refusal = retired.retireAs(change)
				stored(t, "a retirement of the retirement in force", result, refusal)
				want := *retirement
				want.Change = change
				if !sameCommit(*result, want) {
					t.Errorf("a retirement of the retirement in force answered %+v, want the commit answer %+v at %d under its own change id", *result, want, retirementSeq)
				}
				unchanged("a retirement")
			}
		case lostRegistration:
			change := newChangeID()
			result, refusal = row.c.retireAs(change)
			seq := stored(t, "the retirement against "+row.name, result, refusal)
			h := r.writer.Head(row.c.sid, row.c.ctx)
			if h.Value == nil || h.Value.Change.ID != change || h.Value.Status != listenerwire.CatchupStatusRetired || h.Value.Lost != listenerwire.CatchupLostKept {
				t.Fatalf("the retirement against %s left the head %+v, want its retirement %s keeping lost %q", row.name, h, change, listenerwire.CatchupLostKept)
			}
			want := lostRegistered.Commit
			want.Change, want.Seq = change, r.writer.Landed(row.c.sid, row.c.ctx, h.Revision)
			if !sameCommit(*result, want) {
				t.Errorf("the retirement against %s answered %+v at %d, want %+v: its record's sequence under the registration's pair and watermark", row.name, *result, seq, want)
			}
		default:
			result, refusal = row.c.retireAs(newChangeID())
			contextRefusedAs(t, "the retirement against "+row.name, native.ContextRefusalUnknown, result, refusal)
			unchanged("the retirement")
		}
	}

	text, err := listenerwire.EncodeCatchupTopicText(gammaTopic)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := listenerwire.EncodeCatchupAuthorityParts(retired.sid, retired.authority)
	if err != nil {
		t.Fatal(err)
	}
	before, notifications := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq, r.streamInfo(bus.Stream).State.LastSeq
	change := newChangeID()
	// Each order puts a text and a staged part before the other, so neither is stored ahead of the
	// refusal.
	for _, items := range [][]native.ContextPartItem{
		{{Kind: native.ContextPartTopicText, Bytes: text}, {Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}},
		{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}, {Kind: native.ContextPartTopicText, Bytes: text}},
	} {
		body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: items})
		if err != nil {
			t.Fatal(err)
		}
		msg, err := retired.conn.RequestWithContext(testnats.Context(t), retired.subject(listenerwire.CatchupVerbFollow), body)
		if err != nil {
			t.Fatal(err)
		}
		if refused, err := native.DecodeContextRefusal(msg.Data); err != nil || refused.Change != change || refused.Refused != native.ContextRefusalRetired {
			t.Errorf("a part request of a follow against the retirement answered %q (%v), want the refusal retired", msg.Data, err)
		}
		if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
			t.Errorf("a part request of a follow against the retirement moved the bucket's last sequence from %d to %d", before, after)
		}
		if after := r.streamInfo(bus.Stream).State.LastSeq; after != notifications {
			t.Errorf("a part request of a follow against the retirement moved %s's last sequence from %d to %d", bus.Stream, notifications, after)
		}
	}
}

func TestAFollowSentAgainAfterARetirementAnswersItsFirstCommit(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	idF := newChangeID()
	result, refusal := c.followAs(idF, betaTopic)
	stored(t, "F", result, refusal)
	firstF := *result
	idD := newChangeID()
	result, refusal = c.retireAs(idD)
	retirementSeq := stored(t, "D", result, refusal)

	records := r.writer.Records(c.sid, c.ctx)
	var followRecord, retirementRecord catchuptest.HeadRecord
	for _, record := range records {
		if record.Seq == firstF.Seq {
			followRecord = record
		}
		if record.Seq == retirementSeq {
			retirementRecord = record
		}
	}
	if followRecord.Value == nil || followRecord.Value.Change.ID != idF || followRecord.Value.Change.Kind != listenerwire.CatchupChangeFollow ||
		!contextstate.OwnRecord(followRecord.Value, followRecord.Revision) {
		t.Fatalf("before F's retry, the context subject holds %+v at F's sequence %d, want F's own follow record %s", followRecord, firstF.Seq, idF)
	}
	if retirementRecord.Value == nil || retirementRecord.Value.Change.ID != idD || retirementRecord.Value.Change.Kind != listenerwire.CatchupChangeRetirement ||
		!contextstate.OwnRecord(retirementRecord.Value, retirementRecord.Revision) || firstF.Seq >= retirementSeq {
		t.Fatalf("before F's retry, the context subject holds %+v at D's sequence %d, want D's own retirement record %s after F at %d", retirementRecord, retirementSeq, idD, firstF.Seq)
	}
	head := r.writer.Head(c.sid, c.ctx)
	if head.Value == nil || head.Value.Change.ID != idD || head.Value.Status != listenerwire.CatchupStatusRetired || head.Value.Lost != "" {
		t.Fatalf("before F's retry, the head is %+v, want D's nonlost retirement %s", head, idD)
	}
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	notifications := r.streamInfo(bus.Stream).State.LastSeq

	result, refusal = c.followAs(idF, betaTopic)
	stored(t, "F's retry after D", result, refusal)
	if !sameCommit(*result, firstF) {
		t.Errorf("F's retry after D answered %+v, want F's first commit answer %+v", *result, firstF)
	}
	if after := r.writer.Head(c.sid, c.ctx); after.Revision != head.Revision || after.Value == nil || after.Value.Change.ID != idD {
		t.Errorf("F's retry after D left the head %+v, want D at unchanged revision %d", after, head.Revision)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("F's retry after D moved the bucket's last sequence from %d to %d, want no write", before, after)
	}
	if after := r.streamInfo(bus.Stream).State.LastSeq; after != notifications {
		t.Errorf("F's retry after D moved %s's last sequence from %d to %d, want no write", bus.Stream, notifications, after)
	}
	if after := len(r.writer.Records(c.sid, c.ctx)); after != len(records) {
		t.Errorf("F's retry after D left %d records on the context's subject, want %d", after, len(records))
	}
}

// A session's own retirement over a registered head that carries lost commits a retirement that
// keeps lost, as an owner's retirement does (case 23, first run; case 17). Over a loss mark, kept or
// stale, that repeats a registration no reader has confirmed, the retirement answers its own record's
// sequence under the pair the resolver gives the registration from its own record and the
// registration's watermark. The head subject gains that record alone, which keeps the loss mark and
// names the registration unconfirmed with no witness, so the retirement wrote no confirmation and no
// witness record, and the bucket stored nothing else but a landing wait's sync. The tail check after
// it answers the unknown challenge.
func TestASessionsOwnRetirementOverARegisteredLostHeadCommitsAndKeepsLost(t *testing.T) {
	for _, mark := range []listenerwire.CatchupContextLossMark{listenerwire.CatchupLostKept, listenerwire.CatchupLostStale} {
		t.Run(string(mark), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			_, _, own := unconfirmedRegistration(t, r, c)
			marked := markedLost(t, r, c, mark)
			lost := r.writer.Head(c.sid, c.ctx)
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			change := newChangeID()
			result, refusal := c.retireAs(change)
			stored(t, "the session's own retirement over the lost head", result, refusal)
			h := r.writer.Head(c.sid, c.ctx)
			if h.Value == nil || h.Value.Change.ID != change || h.Value.Change.Kind != listenerwire.CatchupChangeRetirement {
				t.Fatalf("the retirement over the lost head at %d left the head %+v, want the retirement %s", lost.Revision, h, change)
			}
			if h.Value.Status != listenerwire.CatchupStatusRetired || h.Value.StatusBefore != listenerwire.CatchupStatusRegistered || h.Value.Lost != mark {
				t.Errorf("the retirement over the lost head left status %s after %s with lost %q, want retired after registered with lost %q", h.Value.Status, h.Value.StatusBefore, h.Value.Lost, mark)
			}
			want := native.ContextCommitAnswer{Change: change, Seq: r.writer.Landed(c.sid, c.ctx, h.Revision), RegistrationSeq: own, RegistrationStream: r.writer.RegistrationStream(), Watermark: lost.Value.Registration.Watermark.ContextWatermark}
			if !sameCommit(*result, want) {
				t.Errorf("the retirement over the lost head answered %+v, want %+v: its own record's sequence under the registration's own record and watermark", *result, want)
			}
			if after := recordsAfter(r, c, marked); len(after) != 1 || after[0].Revision != h.Revision {
				t.Errorf("the head subject holds %d records after the loss mark at %d, want the retirement's own alone", len(after), marked)
			}
			keptLost(t, r, c, lost, marked, "")
			onlyLandingSyncs(t, r, "the retirement over the lost head", before, catchuptest.HeadKey(t, c.sid, c.ctx))
			tailChallenge(t, "the tail check after the retirement over the lost head", native.ContextChallengeUnknown, c.tailCheck())
		})
	}
}

// A session's own retirement over a registered head that carries lost, sent again under its own
// change id, answers its commit answer at once and writes nothing: its own record keeps lost and is
// still its own record. So is it once a later loss mark that repeats the retirement is the newest
// record on the head subject: a loss mark only repeats the change, and the retry finds the
// retirement's own record before it.
func TestARetriedRetirementOverALostHeadAnswersItsOwnRecord(t *testing.T) {
	for _, row := range []struct {
		name  string
		later bool
	}{{"the retirement in force", false}, {"under a later loss mark", true}} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			lostUnconfirmed(t, r, c, listenerwire.CatchupLostKept)
			change := newChangeID()
			result, refusal := c.retireAs(change)
			stored(t, "the retirement over the lost head", result, refusal)
			committed := *result
			if row.later {
				marked := markedLost(t, r, c, listenerwire.CatchupLostStale)
				if records := r.writer.Records(c.sid, c.ctx); records[len(records)-1].Seq != marked || records[len(records)-1].Value.Change.ID != change {
					t.Fatalf("the head subject's newest record is not the loss mark at %d that repeats the retirement %s", marked, change)
				}
			}
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			result, refusal = c.retireAs(change)
			stored(t, "the retirement's retry", result, refusal)
			if !sameCommit(*result, committed) {
				t.Errorf("the retirement's retry answered %+v, want its commit answer %+v", *result, committed)
			}
			committedNothing(t, r, c, "the retirement's retry", revision, before)
		})
	}
}

// A follow and an unfollow against a retirement whose record has not landed are refused retired at
// once, with no landing wait and nothing stored, h.sync included, and a follow F2 that landed before
// the retirement answers its own commit answer at once when sent again (case 23, sixth run). The
// head source stays paused from before the retirement's write until after the three requests. The
// retirement's own answer, unavailable once landing_wait has passed, comes before them: its landing
// wait has then synced, counted itself and ended, so neither its sync nor its count falls between
// the counts the requests are checked against.
func TestAChangeAgainstAnUnlandedRetirementIsRefusedAtOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, unlandedReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	f2 := newChangeID()
	result, refusal := c.followAs(f2, betaTopic)
	f2Seq := stored(t, "F2", result, refusal)
	f2Answer := *result
	pauseHeadSource(t, r, 1)
	retirement := newChangeID()
	retiring := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbRetire, encode(t, listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: retirement}))
	testwait.Until(t, "the retirement's head write while its source is paused", func() (catchuptest.StoredHead, bool) {
		h := r.writer.Head(c.sid, c.ctx)
		return h, h.Value != nil && h.Value.Change.ID == retirement
	})
	landingUnavailable(t, "the retirement awaiting its source", testwait.Receive(t, "the retirement's answer", retiring))
	waits := landingWaitsOf(t, a, "step2")
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal = c.followAs(newChangeID(), gammaTopic)
	contextRefusedAs(t, "the follow against the unlanded retirement", native.ContextRefusalRetired, result, refusal)
	result, refusal = c.unfollowAs(newChangeID(), alphaTopic)
	contextRefusedAs(t, "the unfollow against the unlanded retirement", native.ContextRefusalRetired, result, refusal)
	result, refusal = c.followAs(f2, betaTopic)
	if got := stored(t, "F2's retry against the unlanded retirement", result, refusal); got != f2Seq || !sameCommit(*result, f2Answer) {
		t.Errorf("F2's retry against the unlanded retirement answered %+v, want F2's own commit answer %+v", *result, f2Answer)
	}
	if got := landingWaitsOf(t, a, "step2") - waits; got != 0 {
		t.Errorf("the changes against the unlanded retirement counted %d landing waits, want none", got)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("the changes against the unlanded retirement moved the bucket's last sequence from %d to %d", before, after)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Change.ID != retirement {
		t.Errorf("the head key holds %+v after the changes, want the unlanded retirement %s", h, retirement)
	}
	resumeHeadSource(t, r, 1)
}

// ageOutNotifications shortens ENVOY_NOTIFICATIONS' age limit until its message at through, and
// every message before it, has aged out, gives the stream back its limits and then stores a
// notification of no context, so the stream holds a message newer than those it lost and none that
// the bucket's source stored.
func ageOutNotifications(t *testing.T, r *rig, through uint64) {
	t.Helper()
	config := r.streamInfo(bus.Stream).Config
	age, duplicates := config.MaxAge, config.Duplicates
	config.MaxAge, config.Duplicates = 150*time.Millisecond, 100*time.Millisecond
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, fmt.Sprintf("ENVOY_NOTIFICATIONS' messages through %d to age out", through), func() (error, bool) {
		_, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, through)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
	config.MaxAge, config.Duplicates = age, duplicates
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	r.writer.Notification("notifications.github.acme.contexts.issue.1", []byte("after the age-out"))
}

// A follow and an unfollow against a retirement whose records have aged out of the head subject
// (case 23, fifth run): ENVOY_NOTIFICATIONS' age limit is shortened until the retirement's record,
// and every record the bucket's source stored before it, has aged out, and the source stores
// nothing since. Each, under a new change id, is refused at once with the native refusal naming
// retired, counts no landing wait and leaves the bucket's last sequence where it was, h.sync
// included.
func TestAChangeAgainstARetirementWhoseRecordsLeftIsRefusedAtOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	retirement := c.retired()
	ageOutNotifications(t, r, r.streamInfo(bus.Stream).State.LastSeq)
	if records := r.writer.Records(c.sid, c.ctx); len(records) != 0 {
		t.Fatalf("the head subject still holds %d records after the age-out past the retirement's record %d", len(records), retirement)
	}
	waits, before := landingWaitsOf(t, a, "step2"), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal := c.followAs(newChangeID(), gammaTopic)
	contextRefusedAs(t, "the follow against the retirement whose records aged out", native.ContextRefusalRetired, result, refusal)
	result, refusal = c.unfollowAs(newChangeID(), alphaTopic)
	contextRefusedAs(t, "the unfollow against the retirement whose records aged out", native.ContextRefusalRetired, result, refusal)
	if got := landingWaitsOf(t, a, "step2") - waits; got != 0 {
		t.Errorf("the changes against the retirement whose records aged out counted %d landing waits, want none", got)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("the changes against the retirement whose records aged out moved the bucket's last sequence from %d to %d", before, after)
	}
}

// A follow against a retirement whose own-record lookup fails answers unavailable with its retry
// and writes nothing: only a lookup that read the head subject to its end, or found it empty with
// no source progress to check, takes the change as found nowhere. The lookup's first read of
// ENVOY_NOTIFICATIONS' state is held on the pinned connection, which is then cut.
func TestAChangeAgainstARetirementWhoseOwnRecordLookupFailsAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	c.retired()
	waits, before := landingWaitsOf(t, a, "step2"), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	held := a.pinned.Withhold("$JS.API.STREAM.INFO."+bus.Stream, "")
	defer held.Release()
	following := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{gammaTopic}}))
	testwait.Receive(t, "the follow's own-record lookup to read ENVOY_NOTIFICATIONS' state", held.Held())
	a.pinned.Cut()
	got := testwait.Receive(t, "the follow's answer", following)
	if got.err != nil {
		t.Fatalf("the follow whose lookup failed: %v", got.err)
	}
	refusal := contextRefusedAs(t, "the follow whose own-record lookup failed", native.ContextRefusalUnavailable, got.answer.Result, got.answer.Refusal)
	if refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("the follow whose own-record lookup failed carries retry_after_ms %d, want %d", refusal.RetryAfterMs, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	if got := landingWaitsOf(t, a, "step2") - waits; got != 0 {
		t.Errorf("the follow whose own-record lookup failed counted %d landing waits, want none", got)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("the follow whose own-record lookup failed moved the bucket's last sequence from %d to %d", before, after)
	}
}

// A follow G held between its step 1 and its step 2 while a retirement commits is refused retired
// (case 23, third run): G's first read finds the registration in force, its step 1 charges the
// context's byte budget and then stores gamma's text with its follower index key in one batch, and G
// is held there, on replica a, before its step 2, until the retirement has committed and landed; G
// then resumes at step 2, on the retirement, and is refused with the native refusal naming retired.
// The retirement commits on replica b, since a runs at most one change of a context at a time and
// would hold the retirement in its queue until G ends. No commit of G is stored, the charge, the text
// and its index key, stored before the retirement, are the messages G adds to the bucket, and a
// collection pass past 72 hours deletes the text.
func TestAFollowHeldWhileARetirementCommitsIsRefusedRetired(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	text := collectionTopic(t, c.ctx, gammaTopic)
	var held atomic.Bool
	arrived, proceed := make(chan struct{}), make(chan struct{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{BucketWritten: func(ctx context.Context, subject string) {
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
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	g := newChangeID()
	following := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: g, Topics: []string{gammaTopic}}))
	testwait.Receive(t, "G's step 1 to store gamma's text", arrived)
	textMsg := collectionPresent(t, r, text)
	follower, _ := indexKeysOf(t, c, gammaTopic, false)
	charge := collectionPresent(t, r, budgetKey(t, c))
	if stepped, f := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq, collectionPresent(t, r, follower); stepped != before+3 || charge.Sequence != before+1 || textMsg.Sequence != before+2 || f.Sequence != before+3 {
		t.Fatalf("G's step 1 added the bucket's messages %d to %d and stored the byte budget's charge at %d, gamma's text at %d and its follower index key at %d, want the charge at %d, the text at %d and the key at %d alone", before+1, stepped, charge.Sequence, textMsg.Sequence, f.Sequence, before+1, before+2, before+3)
	}
	b := r.start("b", 2, replicaConfig{})
	retirement := native.ContextManifest{Change: newChangeID(), Kind: native.ContextChangeRetirement}
	commit, err := catchup.ContextManifestForTest(testnats.Context(t), b.service, c.sid, c.ctx, listenerwire.CatchupVerbRetire, retirement)
	for range unavailableRetries {
		if err == nil || catchup.ContextRefusalForTest(retirement.Change, err).Refused != native.ContextRefusalUnavailable {
			break
		}
		commit, err = catchup.ContextManifestForTest(testnats.Context(t), b.service, c.sid, c.ctx, listenerwire.CatchupVerbRetire, retirement)
	}
	if err != nil || commit.Seq == 0 {
		t.Fatalf("the retirement on replica b while G was held on a answered %+v, %v; want it stored", commit, err)
	}
	if err := b.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	committed := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	close(proceed)
	got := testwait.Receive(t, "G's answer", following)
	if got.err != nil {
		t.Fatalf("G's answer: %v", got.err)
	}
	contextRefusedAs(t, "G, held while the retirement committed", native.ContextRefusalRetired, got.answer.Result, got.answer.Refusal)
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.ID == g {
			t.Errorf("the head subject holds a commit of G at %d: %+v", record.Seq, record.Value)
		}
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired {
		t.Errorf("the head key holds %+v after G, want the retirement", h)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != committed {
		t.Errorf("G added the bucket's messages %d to %d after the retirement committed, want none", committed+1, after)
	}
	if now := collectionPresent(t, r, text); now.Sequence != textMsg.Sequence {
		t.Errorf("G stored gamma's text again at %d after its step 1 stored it at %d", now.Sequence, textMsg.Sequence)
	}
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
	collectionDeleted(t, r, text, "72h")
}

// A registration of a registered context whose authority does not hash to the context is refused
// authority_mismatch and writes nothing over the registration in force (case 7): neither the
// authority a request carries nor the staged parts of a registration in parts reach a key of the
// bucket, an authority part, a staged part or the head among them, and a manifest whose topics are
// the registration in force's, which would commit nothing, is refused the same way rather than
// answered as that registration; the bucket's stream stores nothing after each request but a
// landing wait's sync.
func TestAnAuthorityThatDoesNotHashToTheContextKeepsThePartsInForce(t *testing.T) {
	r := newRig(t, rigConfig{bound: []testnats.SessionContext{boundContext(t, rigSession, "person", contextProjects(0)...)}})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)

	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	request := c.registerRequest(alphaTopic, betaTopic)
	request.ReadOnly = true
	if answer := c.registerWith(request); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalAuthorityMismatch {
		t.Errorf("the registration whose authority does not hash to the context was answered %+v, want authority_mismatch", answer)
	}
	onlyLandingSyncs(t, r, "the registration whose authority does not hash to the context", before)

	staged, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, native.NewContextAuthority(c.authority.Scope(), true, c.authority.Projects(), "", 0))
	if err != nil {
		t.Fatal(err)
	}
	beta, err := listenerwire.EncodeCatchupTopicText(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	sendContextPart(c, listenerwire.CatchupVerbRegister, change,
		native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: beta},
		native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Bytes: staged[0]})
	before = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	reply := askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifestBody(t, change, native.ContextChangeRegistration, uint64(len(staged)), alphaTopic, betaTopic))
	if reply.Refusal == nil || reply.Refusal.Refused != native.ContextRefusalAuthorityMismatch {
		t.Errorf("the manifest whose staged parts do not hash to the context was answered %+v, want authority_mismatch", reply)
	}
	onlyLandingSyncs(t, r, "the manifest whose staged parts do not hash to the context", before)

	equal := newChangeID()
	sendContextPart(c, listenerwire.CatchupVerbRegister, equal, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Bytes: staged[0]})
	before = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	reply = askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifestBody(t, equal, native.ContextChangeRegistration, uint64(len(staged)), alphaTopic))
	if reply.Refusal == nil || reply.Refusal.Refused != native.ContextRefusalAuthorityMismatch {
		t.Errorf("the manifest of the topics in force whose staged parts do not hash to the context was answered %+v, want authority_mismatch", reply)
	}
	onlyLandingSyncs(t, r, "the manifest of the topics in force whose staged parts do not hash to the context", before)
}

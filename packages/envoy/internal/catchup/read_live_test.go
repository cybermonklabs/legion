//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

//ci:reads packages/envoy/scripts/fixtures/github/workflow-run-completed.json TestAnAuthorizedGitHubWorkflowCompletionIsReadWithin60Seconds passes GitHub's recorded payload through the listener's webhook handler

// readSourceLimit is the max_msg_size a read case gives ENVOY_NOTIFICATIONS, the source limit the
// replica reads its page budget from (native.StoredReadPageBudgetBytes): a page of one source at
// that limit stays below the cluster's max_payload, as the deployed reply limit stays above the
// page budget.
const readSourceLimit = 64 << 10

// The repository of the GitHub cases with test-written authority, and its subject, which no
// fan-out writes yet.
const (
	githubOwner = "acme"
	githubRepo  = "widgets"
)

var githubSubject = contracts.GithubSubject(githubOwner, githubRepo, "workflow_run.completed")

// otherProject is a project the read case's own contexts do not see unless a test says so.
const otherProject = "OPS"

// testClock is a replica's clock, which reads the wall clock until a test sets it.
type testClock struct{ at atomic.Pointer[time.Time] }

func (c *testClock) now() time.Time {
	if at := c.at.Load(); at != nil {
		return *at
	}
	return time.Now()
}

func (c *testClock) set(at time.Time) { c.at.Store(&at) }

// readCase is a stored-read case: a rig whose ENVOY_NOTIFICATIONS admits sources of at most
// readSourceLimit bytes, one replica on a clock the test may set, covering its rate slots so that
// stored reads reach it, and ENVOY_NOTIFICATIONS' identity.
type readCase struct {
	t        *testing.T
	r        *rig
	a        *replica
	clock    *testClock
	identity string
}

func newReadCase(t *testing.T, hooks catchup.Hooks) *readCase {
	t.Helper()
	return newReadCaseWith(t, replicaConfig{hooks: hooks})
}

// newReadCaseWith is newReadCase with a replica of config, on the case's clock.
func newReadCaseWith(t *testing.T, config replicaConfig) *readCase {
	t.Helper()
	return newReadCaseOn(t, config, false)
}

// newReadCaseOn is newReadCaseWith on an ENVOY_NOTIFICATIONS that denies deletes where denyDeletes
// is set, as the stream does after its held update, and allows them otherwise. Neither allows
// message TTLs.
func newReadCaseOn(t *testing.T, config replicaConfig, denyDeletes bool) *readCase {
	t.Helper()
	r := newRig(t, rigConfig{store: func(store *topology.Store) {
		if store.Stream != nil && store.Stream.Name == bus.Stream {
			store.Stream.MaxMsgSize = readSourceLimit
			store.Stream.DenyDelete = denyDeletes
		}
	}})
	rc := &readCase{t: t, r: r, clock: &testClock{}}
	config.now = rc.clock.now
	rc.a = r.start("a", 0, config)
	r.cover(rc.a)
	rc.identity = r.streamInfo(bus.Stream).Config.Metadata[bus.StreamIDMetadataKey]
	return rc
}

// registration is a registration record of the rig session's context ctx whose token answer is a
// person's that sees projects, each once and in order.
func (rc *readCase) registration(ctx string, projects ...string) listenerwire.CatchupContextRecord {
	rc.t.Helper()
	return listenerwire.CatchupContextRecord{
		SessionID:       rigSession,
		ContextID:       ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          newChangeID(),
		Scope:           oauthwire.ProjectScopePerson,
		Projects:        append([]string{}, projects...),
		Topics:          []string{},
		MailboxStreamID: rc.r.writer.MailboxIdentity(),
		TailSeq:         rc.r.writer.MailboxTail(),
		TailAt:          time.Now(),
	}
}

// reader registers a fresh context of the rig session that sees projects (registration), and
// returns its client.
func (rc *readCase) reader(projects ...string) *client {
	rc.t.Helper()
	ctx := catchuptest.ContextID(rc.t, rigSession, projects...)
	rc.r.writer.ContextRecord(rc.registration(ctx, projects...))
	return rc.r.client(1, ctx)
}

// storedAt is the time ENVOY_NOTIFICATIONS stored its message seq.
func (rc *readCase) storedAt(seq uint64) time.Time {
	rc.t.Helper()
	stream, err := rc.r.js.Stream(testnats.Context(rc.t), bus.Stream)
	if err != nil {
		rc.t.Fatalf("read %s: %v", bus.Stream, err)
	}
	msg, err := stream.GetMsg(testnats.Context(rc.t), seq)
	if err != nil {
		rc.t.Fatalf("read the message at %d of %s: %v", seq, bus.Stream, err)
	}
	return msg.Time
}

// readAfter is a stored read of subject after afterSeq, counted in identity, of at most max items,
// with no wait.
func readAfter(subject, identity string, afterSeq, max uint64) listenerwire.CatchupStoredReadRequest {
	return listenerwire.CatchupStoredReadRequest{RequestID: newRequestID(), Subject: subject, StreamID: identity, AfterSeq: &afterSeq, Max: max}
}

// readSince is a stored read of subject from the server-stored time since, of at most max items,
// with no wait.
func readSince(subject string, since time.Time, max uint64) listenerwire.CatchupStoredReadRequest {
	return listenerwire.CatchupStoredReadRequest{RequestID: newRequestID(), Subject: subject, Since: since, Max: max}
}

// waiting is request with a wait of waitMs.
func waiting(request listenerwire.CatchupStoredReadRequest, waitMs uint64) listenerwire.CatchupStoredReadRequest {
	request.WaitMs = waitMs
	return request
}

func (c *client) storedRead(request listenerwire.CatchupStoredReadRequest) listenerwire.CatchupStoredReadAnswer {
	c.t.Helper()
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		c.t.Fatalf("encode a stored read: %v", err)
	}
	answer, raw, err := c.storedReadBody(testnats.Context(c.t), body)
	if err != nil {
		c.t.Fatal(err)
	}
	if answer.RequestID != request.RequestID {
		c.t.Fatalf("the stored read %s was answered %s, for another request", request.RequestID, raw)
	}
	return answer
}

// storedReadBody sends body on the client's context's read subject, and returns the answer, as it
// decodes and as it came, or ctx's error where none has come by ctx's end.
func (c *client) storedReadBody(ctx context.Context, body []byte) (listenerwire.CatchupStoredReadAnswer, []byte, error) {
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRead), c.sid, c.ctx)
	if err != nil {
		return listenerwire.CatchupStoredReadAnswer{}, nil, fmt.Errorf("the read subject: %w", err)
	}
	msg, err := c.conn.RequestWithContext(ctx, subject, body)
	if err != nil {
		return listenerwire.CatchupStoredReadAnswer{}, nil, fmt.Errorf("send a stored read %s: %w", body, err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](msg.Data)
	if err != nil {
		return listenerwire.CatchupStoredReadAnswer{}, msg.Data, fmt.Errorf("the stored read's answer %q does not decode: %w", msg.Data, err)
	}
	return answer, msg.Data, nil
}

// storedReadLater sends request as storedRead does on a goroutine of its own, and returns the
// channel its answer, or what failed, comes on.
func (c *client) storedReadLater(request listenerwire.CatchupStoredReadRequest) <-chan readAnswer {
	c.t.Helper()
	answers := make(chan readAnswer, 1)
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		c.t.Fatalf("encode a stored read: %v", err)
	}
	go func() {
		answer, _, err := c.storedReadBody(testnats.Context(c.t), body)
		answers <- readAnswer{answer, err}
	}()
	return answers
}

type readAnswer struct {
	answer listenerwire.CatchupStoredReadAnswer
	err    error
}

// encoded is v as the catch-up codec writes it (listenerwire.EncodeCatchup), for a failure's text,
// or v as Go prints it where the codec refuses it.
func encoded[T listenerwire.CatchupWireType](v T) string {
	raw, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		return fmt.Sprintf("%+v (which the catch-up codec refuses: %v)", v, err)
	}
	return string(raw)
}

// pageOf fails t unless answer holds a page, and returns it.
func pageOf(t *testing.T, what string, answer listenerwire.CatchupStoredReadAnswer) native.StoredReadPage {
	t.Helper()
	if answer.Result == nil {
		t.Fatalf("%s was answered %s, want a page", what, encoded(answer))
	}
	return *answer.Result
}

// refusedWith fails t unless answer is the refusal code alone.
func refusedWith(t *testing.T, what string, answer listenerwire.CatchupStoredReadAnswer, code listenerwire.CatchupRefusalCode) {
	t.Helper()
	if answer.Refusal == nil || *answer.Refusal != (listenerwire.CatchupRefusal{Code: code}) {
		t.Fatalf("%s was answered %s, want the refusal %s alone", what, encoded(answer), code)
	}
}

// seqsOf is the sequence of each message of page, in order.
func seqsOf(page native.StoredReadPage) []uint64 {
	seqs := make([]uint64, len(page.Messages))
	for i, message := range page.Messages {
		seqs[i] = message.Seq
	}
	return seqs
}

// authority is a repository authority record of the GitHub cases' key that lists their repository
// alone, for projects.
func authority(projects ...string) listenerwire.CatchupRepositoryAuthorityRecord {
	return listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{
		{Owner: githubOwner, Repo: githubRepo, Projects: append([]string{}, projects...)},
	}}
}

// githubEvent is the stored envelope of a GitHub event on subject whose payload is payload, as the
// intake publishes one: its payload names the event's repository as repo.
func githubEvent(t *testing.T, subject, payload string) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]string{"topic": subject, "source": "github", "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// repositoryEvent is the stored envelope of a push of repository, owner/name, on subject.
func repositoryEvent(t *testing.T, subject, repository string) []byte {
	t.Helper()
	return githubEvent(t, subject, fmt.Sprintf(`{"kind":"push","repo":%q}`, repository))
}

// widgetsEvent is the stored envelope of an event of the GitHub cases' repository on githubSubject.
func widgetsEvent(t *testing.T) []byte {
	t.Helper()
	return repositoryEvent(t, githubSubject, githubOwner+"/"+githubRepo)
}

// githubWithheld is envoy_catchup_github_withheld_total{reason} as the service's metrics serve it.
func githubWithheld(t *testing.T, service *catchup.Service, reason string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	sample := fmt.Sprintf("%s{reason=%q} ", catchup.GitHubWithheldSeries, reason)
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), sample); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the sample %s%s is no count: %v", sample, value, err)
			}
			return n
		}
	}
	t.Fatalf("the metrics serve no sample %s", sample)
	return 0
}

// succeeded is a pass record whose read of each of projects, in order, succeeded.
func succeeded(projects ...string) listenerwire.CatchupPassRecord {
	record := listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{}}
	for _, project := range projects {
		record.Projects = append(record.Projects, listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded})
	}
	return record
}

// failed is a pass record whose read of project failed, naming the pass record at lastSucceeded as
// its last success, or none where lastSucceeded is 0.
func failed(project string, lastSucceeded uint64) listenerwire.CatchupPassRecord {
	line := listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassFailed}
	if lastSucceeded != 0 {
		line.LastSucceededSeq = &lastSucceeded
	}
	return listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line}}
}

// A stored read names exactly one start and a subject with no wildcard: a body with both starts,
// with neither, or with half of stream_id and after_seq, and a subject with a * or > token, are
// each refused bad_request for the request id they name, while the same read with one start of a
// literal subject is answered its page.
func TestAReadRefusesAnAmbiguousStartOrAWildcard(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.reader(catchuptest.CopyProject)
	stored := rc.r.writer.Notification(alphaTopic, []byte(`{"stored":1}`))
	since := rc.storedAt(stored).UTC().Format(time.RFC3339Nano)
	requestID := newRequestID()
	for _, body := range []struct{ name, fields string }{
		{"since and stream_id with after_seq", fmt.Sprintf(`"subject":%q,"since":%q,"stream_id":%q,"after_seq":0`, alphaTopic, since, rc.identity)},
		{"no start", fmt.Sprintf(`"subject":%q`, alphaTopic)},
		{"stream_id with no after_seq", fmt.Sprintf(`"subject":%q,"stream_id":%q`, alphaTopic, rc.identity)},
		{"after_seq with no stream_id", fmt.Sprintf(`"subject":%q,"after_seq":0`, alphaTopic)},
		{"a subject with a * token", fmt.Sprintf(`"subject":%q,"since":%q`, "notifications.team.*", since)},
		{"a subject ending in >", fmt.Sprintf(`"subject":%q,"since":%q`, "notifications.team.>", since)},
	} {
		raw := fmt.Sprintf(`{"request_id":%q,%s,"wait_ms":0,"max":10}`, requestID, body.fields)
		answer, encoded, err := c.storedReadBody(testnats.Context(t), []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if answer.RequestID != requestID {
			t.Fatalf("%s: answered %s, for another request than %s", body.name, encoded, requestID)
		}
		refusedWith(t, body.name, answer, listenerwire.CatchupRefusalBadRequest)
	}
	page := pageOf(t, "a since start of a literal subject", c.storedRead(readSince(alphaTopic, rc.storedAt(stored), 10)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{stored}) {
		t.Errorf("a since start of a literal subject read %v, want %d", got, stored)
	}
}

// max is at most 100 and wait_ms at most 30000: a read of max 100 and wait_ms 30000 of a subject
// holding 101 messages is answered the first 100, its cursor their last, from which the next read
// takes the 101st; a read of max 7 takes 7; max 101, max 0 and wait_ms 30001 are each refused
// bad_request; and every page names max_wait_ms 30000.
func TestMaxAndWaitBoundsAreEnforced(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.reader(catchuptest.CopyProject)
	var stored []uint64
	for i := range native.StoredReadPageMaxItems + 1 {
		stored = append(stored, rc.r.writer.Notification(betaTopic, fmt.Appendf(nil, `{"n":%d}`, i)))
	}
	first := pageOf(t, "a read of max 100 and wait_ms 30000", c.storedRead(waiting(readAfter(betaTopic, rc.identity, 0, native.StoredReadPageMaxItems), native.StoredReadMaxWaitMs)))
	if got := seqsOf(first); !slices.Equal(got, stored[:native.StoredReadPageMaxItems]) || first.NextSeq != stored[native.StoredReadPageMaxItems-1] {
		t.Errorf("a read of max 100 of 101 messages read %v with cursor %d, want the first 100 %v and the cursor of the 100th", got, first.NextSeq, stored[:native.StoredReadPageMaxItems])
	}
	rest := pageOf(t, "the read after the first 100", c.storedRead(readAfter(betaTopic, rc.identity, first.NextSeq, native.StoredReadPageMaxItems)))
	if got := seqsOf(rest); !slices.Equal(got, stored[native.StoredReadPageMaxItems:]) {
		t.Errorf("the read after the first 100 read %v, want the 101st %v", got, stored[native.StoredReadPageMaxItems:])
	}
	seven := pageOf(t, "a read of max 7", c.storedRead(readAfter(betaTopic, rc.identity, 0, 7)))
	if got := seqsOf(seven); !slices.Equal(got, stored[:7]) || seven.NextSeq != stored[6] {
		t.Errorf("a read of max 7 read %v with cursor %d, want the first 7 %v and the cursor of the 7th", got, seven.NextSeq, stored[:7])
	}
	requestID := newRequestID()
	for _, bound := range []struct{ name, fields string }{
		{"max 101", `"wait_ms":0,"max":101`},
		{"max 0", `"wait_ms":0,"max":0`},
		{"wait_ms 30001", `"wait_ms":30001,"max":100`},
	} {
		raw := fmt.Sprintf(`{"request_id":%q,"subject":%q,"stream_id":%q,"after_seq":0,%s}`, requestID, betaTopic, rc.identity, bound.fields)
		answer, _, err := c.storedReadBody(testnats.Context(t), []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		refusedWith(t, bound.name, answer, listenerwire.CatchupRefusalBadRequest)
	}
	_, encoded, err := c.storedReadBody(testnats.Context(t), must(listenerwire.EncodeCatchup(readAfter(betaTopic, rc.identity, 0, 1))))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(encoded, []byte(`"max_wait_ms":30000}`)) {
		t.Errorf("a page was answered %s, which names no max_wait_ms of 30000", encoded)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// since is compared with the time ENVOY_NOTIFICATIONS stored each message, never with the
// replica's clock, which runs an hour ahead here: from the stored time of each message of a subject
// whose messages lie among another subject's, a read starts at that message, and from one
// nanosecond later at the next. A since after every message reads none, and its cursor keeps the
// message stored after it. A waiting read's cursor passes a message stored before since during its
// wait, so a read from that cursor returns only the later message.
func TestASinceStartIsComparedWithServerStoredTime(t *testing.T) {
	waited := make(chan storedSeq, 1)
	var rc *readCase
	rc = newReadCase(t, catchup.Hooks{ReadWaits: func(ctx context.Context, subject string) {
		if subject == alphaTopic {
			waited <- rc.publish(ctx, alphaTopic, []byte(`{"before_since":true}`))
		}
	}})
	rc.clock.set(time.Now().Add(time.Hour))
	c := rc.reader(catchuptest.CopyProject)
	var stored []uint64
	for i := range 12 {
		rc.r.writer.Notification(betaTopic, fmt.Appendf(nil, `{"other":%d}`, i))
		stored = append(stored, rc.r.writer.Notification(alphaTopic, fmt.Appendf(nil, `{"n":%d}`, i)))
	}
	for k, seq := range stored {
		at := rc.storedAt(seq)
		page := pageOf(t, "a read from a stored time", c.storedRead(readSince(alphaTopic, at, 100)))
		if got := seqsOf(page); !slices.Equal(got, stored[k:]) {
			t.Errorf("a read from the stored time of %d read %v, want %v", seq, got, stored[k:])
		}
		page = pageOf(t, "a read from just after a stored time", c.storedRead(readSince(alphaTopic, at.Add(time.Nanosecond), 100)))
		if got := seqsOf(page); !slices.Equal(got, stored[k+1:]) {
			t.Errorf("a read from a nanosecond after the stored time of %d read %v, want %v", seq, got, stored[k+1:])
		}
	}
	last := stored[len(stored)-1]
	none := pageOf(t, "a read from after every message", c.storedRead(readSince(alphaTopic, rc.storedAt(last).Add(time.Nanosecond), 100)))
	if len(none.Messages) != 0 || !none.BoundEnded || none.NextSeq < last || none.Gap != nil {
		t.Fatalf("a read from after every message was answered %+v, want no message, its bound ended, no gap and a cursor at or after %d", none, last)
	}
	later := rc.r.writer.Notification(alphaTopic, []byte(`{"later":1}`))
	page := pageOf(t, "the read from that cursor", c.storedRead(readAfter(alphaTopic, rc.identity, none.NextSeq, 100)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{later}) {
		t.Errorf("the read from the cursor %d read %v, want the message stored after it, %d", none.NextSeq, got, later)
	}

	since := rc.storedAt(later).Add(time.Duration(waitedMs) * time.Millisecond)
	answers := c.storedReadLater(waiting(readSince(alphaTopic, since, 100), waitedMs))
	message := testwait.Receive(t, "the message stored as the since read began its wait", waited)
	if message.err != nil {
		t.Fatalf("store a message as the since read began its wait: %v", message.err)
	}
	if at := rc.storedAt(message.seq); !at.Before(since) {
		t.Fatalf("the message at %d was stored at %s, want before since %s", message.seq, at, since)
	}
	got := testwait.Receive(t, "the answer of the since read that waited", answers)
	if got.err != nil {
		t.Fatal(got.err)
	}
	none = pageOf(t, "the since read that waited", got.answer)
	if len(none.Messages) != 0 || !none.BoundEnded || none.Gap != nil {
		t.Errorf("the since read that waited was answered %+v, want no pre-since message, its bound ended and no gap", none)
	}
	if none.NextSeq != message.seq {
		t.Errorf("the since read that waited has cursor %d, want the skipped message at %d", none.NextSeq, message.seq)
	}
	eligible := rc.r.writer.Notification(alphaTopic, []byte(`{"after_since":true}`))
	if at := rc.storedAt(eligible); at.Before(since) {
		t.Fatalf("the later message at %d was stored at %s, want at or after since %s", eligible, at, since)
	}
	page = pageOf(t, "the read from the waiting since read's cursor", c.storedRead(readAfter(alphaTopic, none.StreamID, none.NextSeq, 100)))
	if seqs := seqsOf(page); !slices.Equal(seqs, []uint64{eligible}) || page.NextSeq != eligible {
		t.Errorf("the read from the waiting since read's cursor %d read %v with cursor %d, want only the later eligible message at %d", none.NextSeq, seqs, page.NextSeq, eligible)
	}
}

func TestASinceCursorPassesSkippedRowsOnlyOnceReadAgain(t *testing.T) {
	const paddingTopic, waitedTopic = "notifications.team.padding", "notifications.team.waited"
	var missed, skipped atomic.Uint64
	waited := make(chan [2]storedSeq, 1)
	var rc *readCase
	rc = newReadCase(t, catchup.Hooks{ReadWaits: func(ctx context.Context, subject string) {
		if subject != waitedTopic {
			return
		}
		eligible := rc.publish(ctx, subject, []byte(`{"eligible":true}`))
		steppedBack := rc.publish(ctx, subject, []byte(`{"stepped_back":true}`))
		missed.Store(eligible.seq)
		skipped.Store(steppedBack.seq)
		waited <- [2]storedSeq{eligible, steppedBack}
	}})
	c := rc.reader(catchuptest.CopyProject)
	operator := &bus.Client{Conn: rc.r.operator}
	t.Cleanup(catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err == nil && read.Stream == bus.Stream && missed.CompareAndSwap(msg.Sequence, 0) {
			msg, err = operator.NextBySubject(testnats.Context(t), bus.Stream, msg.Subject, msg.Sequence+1)
		}
		if err == nil && read.Stream == bus.Stream && msg.Sequence == skipped.Load() {
			msg.Time = msg.Time.Add(-2 * contracts.ClockSkewBound)
		}
		return msg, err
	}))
	largest, small := bytes.Repeat([]byte{0xa5}, readSourceLimit), []byte(`{"small":true}`)
	var padding uint64
	for range 8 {
		padding = rc.r.writer.Notification(paddingTopic, small)
	}
	for _, row := range []struct {
		name, subject string
		second        []byte
		missed        bool
		page          []int
		cursor        int
		next          []int
		afterNext     []int
	}{
		{"a page whose first pass returned every item", alphaTopic, small, false, []int{0, 1}, 2, []int{3}, nil},
		{"a page whose first pass missed an item that fits", betaTopic, small, true, []int{0, 1}, 2, []int{3}, nil},
		{"a page whose first pass missed an item past the byte budget", gammaTopic, largest, true, []int{0}, 0, []int{1, 2}, []int{3}},
	} {
		stored := []uint64{
			rc.r.writer.Notification(row.subject, largest),
			rc.r.writer.Notification(row.subject, row.second),
			rc.r.writer.Notification(row.subject, small),
			rc.r.writer.Notification(row.subject, largest),
		}
		at := func(rows []int) []uint64 {
			var seqs []uint64
			for _, i := range rows {
				seqs = append(seqs, stored[i])
			}
			return seqs
		}
		skipped.Store(stored[2])
		if row.missed {
			missed.Store(stored[1])
		}
		page := pageOf(t, row.name, c.storedRead(readSince(row.subject, rc.storedAt(stored[0]), 100)))
		if missed.Load() != 0 {
			t.Fatalf("%s: no pass passed over %d", row.name, stored[1])
		}
		if got := seqsOf(page); !slices.Equal(got, at(row.page)) || page.NextSeq != stored[row.cursor] || page.BoundEnded || page.Gap != nil {
			t.Errorf("%s, of %v with %d stored before since, read %v with cursor %d, bound ended %t and gap %+v, want %v with cursor %d, its bound not ended and no gap",
				row.name, stored, stored[2], got, page.NextSeq, page.BoundEnded, page.Gap, at(row.page), stored[row.cursor])
		}
		next := pageOf(t, "the read after "+row.name, c.storedRead(readAfter(row.subject, page.StreamID, page.NextSeq, 100)))
		if got := seqsOf(next); !slices.Equal(got, at(row.next)) || next.NextSeq != stored[row.next[len(row.next)-1]] || next.Gap != nil {
			t.Errorf("the read after %s, from cursor %d, read %v with cursor %d and gap %+v, want %v, the cursor of the last and no gap",
				row.name, page.NextSeq, got, next.NextSeq, next.Gap, at(row.next))
		}
		if row.afterNext != nil {
			last := pageOf(t, "the remaining read after "+row.name, c.storedRead(readAfter(row.subject, next.StreamID, next.NextSeq, 100)))
			if got := seqsOf(last); !slices.Equal(got, at(row.afterNext)) || last.NextSeq != stored[3] || last.Gap != nil {
				t.Errorf("the remaining read after %s, from cursor %d, read %v with cursor %d and gap %+v, want %v with cursor %d and no gap",
					row.name, next.NextSeq, got, last.NextSeq, last.Gap, at(row.afterNext), stored[3])
			}
		}
	}

	answers := c.storedReadLater(waiting(readSince(waitedTopic, rc.storedAt(padding), 100), waitedMs))
	messages := testwait.Receive(t, "the messages stored as the since read began its wait", waited)
	for _, message := range messages {
		if message.err != nil {
			t.Fatalf("store a message as the since read began its wait: %v", message.err)
		}
	}
	got := testwait.Receive(t, "the answer of the since read that waited", answers)
	if got.err != nil {
		t.Fatal(got.err)
	}
	page := pageOf(t, "the since read that waited", got.answer)
	if missed.Load() != 0 {
		t.Fatalf("no pass of the since read that waited passed over %d", messages[0].seq)
	}
	if seqs := seqsOf(page); !slices.Equal(seqs, []uint64{messages[0].seq}) || page.NextSeq != messages[1].seq || page.BoundEnded {
		t.Errorf("the since read that waited, whose first pass returned nothing, read %v with cursor %d and bound ended %t, want the missed %d with the cursor of the skipped %d and its bound not ended",
			seqs, page.NextSeq, page.BoundEnded, messages[0].seq, messages[1].seq)
	}
}

func TestASinceReadStartsBeforeTheRowsOfASteppedBackClock(t *testing.T) {
	const missedTopic = "notifications.team.missed"
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.reader(catchuptest.CopyProject)
	current, steppedBack := []byte(`{"current":true}`), []byte(`{"stepped_back":true}`)
	operator := &bus.Client{Conn: rc.r.operator}
	var missed atomic.Uint64
	t.Cleanup(catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err == nil && read.Stream == bus.Stream && missed.CompareAndSwap(msg.Sequence, 0) {
			msg, err = operator.NextBySubject(testnats.Context(t), bus.Stream, msg.Subject, msg.Sequence+1)
		}
		if err == nil && read.Stream == bus.Stream && bytes.Equal(msg.Data, steppedBack) {
			msg.Time = msg.Time.Add(-9 * time.Minute)
		}
		return msg, err
	}))
	store := func(subject string, rows ...[]byte) []uint64 {
		var seqs []uint64
		for _, data := range rows {
			seqs = append(seqs, rc.r.writer.Notification(subject, data))
		}
		return seqs
	}
	check := func(what, subject string, stored, want []uint64) {
		t.Helper()
		last := stored[len(stored)-1]
		page := pageOf(t, what, c.storedRead(readSince(subject, rc.storedAt(stored[0]), 100)))
		if got := seqsOf(page); !slices.Equal(got, want) || page.NextSeq != last || page.BoundEnded != (len(want) == 0) || page.Gap != nil {
			t.Errorf("%s, of %v, read %v with cursor %d, bound ended %t and gap %+v, want %v with cursor %d, bound ended %t and no gap",
				what, stored, got, page.NextSeq, page.BoundEnded, page.Gap, want, last, len(want) == 0)
		}
		next := pageOf(t, "the read after "+what, c.storedRead(readAfter(subject, page.StreamID, page.NextSeq, 100)))
		if got := seqsOf(next); len(got) != 0 || next.NextSeq != last {
			t.Errorf("the read after %s, from cursor %d, read %v with cursor %d, want nothing with cursor %d", what, page.NextSeq, got, next.NextSeq, last)
		}
	}

	newest := store(alphaTopic, current, steppedBack)
	check("a since read whose newest row is from before since", alphaTopic, newest, newest[:1])

	searched := store(betaTopic, current, steppedBack)
	for searched[len(searched)-1] <= 2*searched[0] {
		searched = append(searched, store(betaTopic, steppedBack)...)
	}
	searched = append(searched, store(betaTopic, current)...)
	check("a since read whose search first meets a row from before since", betaTopic, searched, []uint64{searched[0], searched[len(searched)-1]})

	check("a since read of rows from before since alone", gammaTopic, store(gammaTopic, steppedBack, steppedBack, steppedBack), nil)

	healed := store(missedTopic, steppedBack, current, steppedBack)
	missed.Store(healed[1])
	check("a since read whose first pass misses its one message", missedTopic, healed, healed[1:2])
	if missed.Load() != 0 {
		t.Errorf("no pass passed over %d", healed[1])
	}
}

func TestADaemonSinceCursorNeverPassesASkippedCopysGap(t *testing.T) {
	lr := newLinkRig(t, replicaConfig{})
	budget, err := native.StoredReadPageBudgetBytes(lr.r.operator.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	var skipped atomic.Uint64
	t.Cleanup(catchup.AnswerStoreReadsForTest(lr.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err == nil && read.Stream == native.MailboxStream && msg.Sequence == skipped.Load() {
			msg.Time = msg.Time.Add(-2 * contracts.ClockSkewBound)
		}
		return msg, err
	}))
	lr.linkChain(rigSession, newContext(), 8)
	for _, row := range []struct {
		name string
		size int64
	}{
		{"the daemon's since page with room for the copy after the gap", 2},
		{"the daemon's since page with no room for the copy after the gap", budget * 2 / 5},
	} {
		ctx := newContext()
		sized := func(predecessor *native.MailboxPredecessor) uint64 {
			return lr.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx, Predecessor: predecessor, Data: bytes.Repeat([]byte("c"), int(row.size))})
		}
		first := sized(nil)
		removed := lr.linkCopy(rigSession, ctx, lr.r.named(first))
		steppedBack := lr.linkCopy(rigSession, ctx, &native.MailboxPredecessor{Seq: removed, UnixMs: expiredMs()})
		last := sized(lr.r.named(steppedBack))
		lr.remove(removed)
		skipped.Store(steppedBack)
		page := daemonPage(t, row.name, lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx, Since: lr.r.storedAt(first), Max: 100}), []uint64{first})
		if page.NextSeq != first || page.Gap != nil {
			t.Errorf("%s has cursor %d and gap %+v, want cursor %d, before the skipped %d that names the expired %d, and no gap", row.name, page.NextSeq, page.Gap, first, steppedBack, removed)
		}
		after := page.NextSeq
		next := daemonPage(t, "the page after "+row.name, lr.daemon.read(infraToken, listenerwire.CatchupDaemonReadRequest{RequestID: newRequestID(), SessionID: rigSession, ContextID: ctx, StreamID: page.StreamID, AfterSeq: &after, Max: 100}), []uint64{steppedBack, last})
		if gap := next.Gap; gap == nil || gap.Kind != native.GapKindRetention || gap.FirstSeq != steppedBack {
			t.Errorf("the page after %s answered the gap %+v, want retention from %d", row.name, gap, steppedBack)
		}
	}
}

// githubDelivery is one envelope the listener's GitHub webhook handler published, as the test's
// publisher stored it in ENVOY_NOTIFICATIONS.
type githubDelivery struct {
	topic string
	seq   uint64
	data  []byte
}

// storingPublisher is the webhook handler's publisher (webhook.Publisher): it stores each envelope
// on its topic as the bus's stored publish writes one, the envelope's JSON (bus.Client's
// publishStoredEnvelope), through the test's writer.
type storingPublisher struct {
	writer *catchuptest.Writer
	stored []githubDelivery
}

func (p *storingPublisher) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	data, err := json.Marshal(item)
	if err != nil {
		return err
	}
	seq := p.writer.Notification(item.Topic, data)
	p.stored = append(p.stored, githubDelivery{topic: item.Topic, seq: seq, data: data})
	if published != nil {
		published(item.Topic, false, false)
	}
	return nil
}

// MaxPayload knows no server limit, since the writer stores each envelope itself.
func (p *storingPublisher) MaxPayload(context.Context) (int64, bool) { return 0, false }

// refusingRecorder is the webhook handler's CI recorder for a delivery that records no CI state.
type refusingRecorder struct{}

func (refusingRecorder) Record(context.Context, contracts.CIObservation) error {
	return fmt.Errorf("the delivery recorded a CI observation")
}

func (refusingRecorder) RecordSuite(context.Context, contracts.CIObservation) error {
	return fmt.Errorf("the delivery recorded a CI suite")
}

func (refusingRecorder) RecordHeld(context.Context, contracts.CIObservation) ([]contracts.CIHead, error) {
	return nil, fmt.Errorf("the delivery recorded a held CI head")
}

func (refusingRecorder) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) error {
	return fmt.Errorf("the delivery recorded a CI suite event")
}

func (refusingRecorder) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]contracts.CIHead, error) {
	return nil, fmt.Errorf("the delivery recorded a held CI suite event")
}

func (refusingRecorder) RecordStatusHeld(context.Context, contracts.StatusObservation) (int, error) {
	return 0, fmt.Errorf("the delivery recorded a held CI status")
}

// deliverGitHub hands body, a GitHub webhook payload of event, to the listener's own GitHub webhook
// handler (webhook.GitHubHandler) signed as GitHub signs it under delivery, and returns each
// envelope the handler published, as storingPublisher stored it.
func deliverGitHub(t *testing.T, writer *catchuptest.Writer, event, delivery string, body []byte) []githubDelivery {
	t.Helper()
	const secret = "catch-up stored read"
	publisher := &storingPublisher{writer: writer}
	handler := webhook.GitHubHandler(secret, "", "", publisher, refusingRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	request := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", verify.GithubSignature(secret, body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the webhook handler answered the delivery %d: %s", recorder.Code, recorder.Body)
	}
	if len(publisher.stored) == 0 {
		t.Fatalf("the webhook handler published no envelope of the %s delivery", event)
	}
	return publisher.stored
}

// A real GitHub workflow completion, stored as the listener's webhook handler publishes it, is read
// by a context whose scope sees the project its repository's set in force names, while that
// project's last successful authority read, the covered stored time of the copy that names it, is 60
// seconds before the read: each envelope comes back byte for byte, on its subject and at its
// sequence, naming the run. A context whose projects the set does not name, the
// unauthorized-repository control, is refused subject_not_visible. The authority and pass records
// are test-written records of fan-out's format, which no fan-out writes yet.
func TestAnAuthorizedGitHubWorkflowCompletionIsReadWithin60Seconds(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	// The payload GitHub sent for run 40203304600 of cybermonklabs/legion, recorded; the run reads
	// back from GitHub with
	// gh api repos/cybermonklabs/legion/actions/runs/40203304600 --jq '{id,name,event,head_sha,conclusion}'
	body, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "workflow-run-completed.json"))
	if err != nil {
		t.Fatalf("read the recorded workflow completion: %v", err)
	}
	var recorded struct {
		WorkflowRun struct {
			ID         uint64 `json:"id"`
			Name       string `json:"name"`
			Event      string `json:"event"`
			HeadSHA    string `json:"head_sha"`
			Conclusion string `json:"conclusion"`
		} `json:"workflow_run"`
		Repository struct {
			Name  string `json:"name"`
			Owner struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &recorded); err != nil {
		t.Fatalf("decode the recorded workflow completion: %v", err)
	}
	delivery := id.New()
	deliveries := deliverGitHub(t, rc.r.writer, "workflow_run", delivery, body)
	owner, repo := strings.ToLower(recorded.Repository.Owner.Login), strings.ToLower(recorded.Repository.Name)
	rc.r.writer.AuthorityRecord(owner, repo, listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{
		{Owner: owner, Repo: repo, Projects: []string{catchuptest.CopyProject}},
	}})
	rc.r.writer.PassRecord(succeeded(catchuptest.CopyProject))
	rc.clock.set(lastCoveredAt(rc.r).Add(60 * time.Second))
	authorized := rc.reader(catchuptest.CopyProject)
	unauthorized := rc.reader(otherProject)
	for _, d := range deliveries {
		page := pageOf(t, "the authorized read of "+d.topic, authorized.storedRead(readAfter(d.topic, rc.identity, d.seq-1, 1)))
		if len(page.Messages) != 1 {
			t.Fatalf("the authorized read of %s read %v, want the envelope at %d", d.topic, seqsOf(page), d.seq)
		}
		message := page.Messages[0]
		if message.Seq != d.seq || message.Subject != d.topic || !bytes.Equal(message.Envelope, d.data) || page.NextSeq != d.seq {
			t.Errorf("the authorized read of %s read %d on %s with cursor %d and envelope %s; want %d on %s with that cursor and the published envelope %s",
				d.topic, message.Seq, message.Subject, page.NextSeq, message.Envelope, d.seq, d.topic, d.data)
		}
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(message.Envelope, &envelope); err != nil {
			t.Fatalf("the envelope read on %s does not decode: %v", d.topic, err)
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
			t.Fatalf("the payload of the envelope read on %s does not decode: %v", d.topic, err)
		}
		run := recorded.WorkflowRun
		if envelope.Source != "github" || envelope.SourceEventID != delivery || payload["run_id"] != fmt.Sprint(run.ID) ||
			payload["workflow"] != run.Name || payload["event"] != run.Event || payload["head_sha"] != run.HeadSHA || payload["conclusion"] != run.Conclusion {
			t.Errorf("the envelope read on %s names source %q, delivery %q and payload %v; want github, %s and run %d (%s, %s, %s, %s)",
				d.topic, envelope.Source, envelope.SourceEventID, payload, delivery, run.ID, run.Name, run.Event, run.HeadSHA, run.Conclusion)
		}
		refusedWith(t, "the unauthorized read of "+d.topic, unauthorized.storedRead(readAfter(d.topic, rc.identity, d.seq-1, 1)), listenerwire.CatchupRefusalSubjectNotVisible)
	}
}

// A project whose last successful authority read, the covered stored time of the copy that names it,
// is 61 seconds before the read is stale, and the GitHub subject its set names is refused
// subject_not_visible; at 60 seconds it is read. The copy covers a message 10 seconds before the
// event, the newest message when it is written, so when the copy landed would count the project read
// 51 seconds before the first read.
func TestAProjectLastRead61SecondsBeforeIsRefused(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	stored := rc.r.writer.Notification(githubSubject, widgetsEvent(t))
	rc.r.writer.AuthorityRecord(githubOwner, githubRepo, authority(catchuptest.CopyProject))
	pass := succeeded(catchuptest.CopyProject)
	pass.CoveredSeq, pass.CoveredAt = 1, rc.storedAt(stored).Add(-10*time.Second)
	rc.r.writer.PassRecord(pass)
	c := rc.reader(catchuptest.CopyProject)
	rc.clock.set(pass.CoveredAt.Add(61 * time.Second))
	refusedWith(t, "a read 61 seconds after the copy's covered stored time", c.storedRead(readAfter(githubSubject, rc.identity, 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)
	rc.clock.set(pass.CoveredAt.Add(60 * time.Second))
	page := pageOf(t, "a read 60 seconds after the copy's covered stored time", c.storedRead(readAfter(githubSubject, rc.identity, 0, 10)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{stored}) {
		t.Errorf("a read 60 seconds after the copy's covered stored time read %v, want %d", got, stored)
	}
}

// A project whose read succeeded in a pass covering a message 31 seconds before the read and failed
// in the newest pass, covering one 1 second before it, is fresh: the failed pass names the successful
// one, whose covered stored time decides, so its set's subject is read. Read 61 seconds after the
// successful pass's covered stored time it is stale, though the failed pass, covering a message 31
// seconds before that read, still decides; and a newest pass whose failed read names no success
// leaves it stale. Both passes are written at once, so when the successful one landed would count
// the project read about 31 seconds before the second read.
func TestAProjectReadOkay31AndFailed1SecondBeforeIsVisible(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	stored := rc.r.writer.Notification(githubSubject, widgetsEvent(t))
	rc.r.writer.AuthorityRecord(githubOwner, githubRepo, authority(catchuptest.CopyProject))
	failedAt := rc.storedAt(stored)
	okayAt := failedAt.Add(-30 * time.Second)
	okayPass := succeeded(catchuptest.CopyProject)
	okayPass.CoveredSeq, okayPass.CoveredAt = 1, okayAt
	okay := rc.r.writer.PassRecord(okayPass)
	failedPass := failed(catchuptest.CopyProject, okay)
	failedPass.CoveredSeq, failedPass.CoveredAt = stored, failedAt
	rc.r.writer.PassRecord(failedPass)
	c := rc.reader(catchuptest.CopyProject)

	rc.clock.set(failedAt.Add(time.Second))
	page := pageOf(t, "a read 1 second after the failed pass's covered stored time", c.storedRead(readAfter(githubSubject, rc.identity, 0, 10)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{stored}) {
		t.Errorf("a read 31 seconds after the successful pass's covered stored time and 1 second after the failed one's read %v, want %d", got, stored)
	}
	rc.clock.set(okayAt.Add(61 * time.Second))
	refusedWith(t, "a read 61 seconds after the successful pass's covered stored time", c.storedRead(readAfter(githubSubject, rc.identity, 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)

	rc.r.writer.PassRecord(failed(catchuptest.CopyProject, 0))
	rc.clock.set(lastCoveredAt(rc.r).Add(time.Second))
	refusedWith(t, "a read after a failed pass naming no success", c.storedRead(readAfter(githubSubject, rc.identity, 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)
}

// A stored read takes a project's visibility from the newest copy's line, whatever that pass's
// Cipher read of the project gave: the earlier pass names H read and private, and the newest pass
// names H's Cipher read failed, with the earlier pass as H's last success, and H public. A
// public-scope context that does not list H, on a clock 30 seconds after the earlier pass's covered
// stored time, from which the repository authority's freshness comes (lastRead), reads the GitHub
// subject of a repository whose set names H alone, and a Dispatch issue subject of H's own.
func TestAStoredReadTakesTheVisibilityOfAPassWhoseCipherReadFailed(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	github := rc.r.writer.Notification(githubSubject, widgetsEvent(t))
	issue := contracts.DispatchIssueSubject(visibilityCipherFailed, visibilityCipherFailed+"-1", "comment.created")
	own := rc.r.writer.Notification(issue, []byte(`{"issue":1}`))
	rc.r.writer.AuthorityRecord(githubOwner, githubRepo, authority(visibilityCipherFailed))
	earlier := rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		{Project: visibilityCipherFailed, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPrivate},
	}})
	rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		{Project: visibilityCipherFailed, Outcome: listenerwire.CatchupPassFailed, LastSucceededSeq: &earlier, Visibility: native.ProjectVisibilityPublic},
	}})
	n := rc.r.contextClient(1, rigSession, native.ProjectScopePublic, visibilityListed).ctx
	record := rc.registration(n, visibilityListed)
	record.Scope = native.ProjectScopePublic
	rc.r.writer.ContextRecord(record)
	c := rc.r.client(1, n)
	rc.clock.set(passCoveredAt(rc.r, earlier).Add(30 * time.Second))

	page := pageOf(t, "a read of the GitHub subject of H's repository", c.storedRead(readAfter(githubSubject, rc.identity, 0, 10)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{github}) {
		t.Errorf("a public-scope read of the GitHub subject of a repository whose set names H read %v, want %d: the newest pass names H public, whatever its Cipher read of H gave", got, github)
	}
	page = pageOf(t, "a read of H's issue subject", c.storedRead(readAfter(issue, rc.identity, 0, 10)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{own}) {
		t.Errorf("a public-scope read of H's issue subject %s read %v, want %d", issue, got, own)
	}
}

// A stored read of a GitHub subject whose set names a public project P that the reader's public
// scope does not list follows the newest copy alone, each read within the 60 seconds of freshness of
// the copy's covered stored time: after a pass that names P read and public the read returns the
// subject's messages; after a newer pass that names P read with no visibility, as when the writer's
// Dispatch read of P's visibility fails, the subject is refused; and after a newer pass still, which
// names P's Cipher read failed and P private, with the earlier fresh pass that names P read and
// public as P's last success, the subject is refused too.
func TestAStoredReadOfAnUnlistedPublicProjectFollowsTheNewestPassRecord(t *testing.T) {
	const p = visibilityFresh
	rc := newReadCase(t, catchup.Hooks{})
	github := rc.r.writer.Notification(githubSubject, widgetsEvent(t))
	rc.r.writer.AuthorityRecord(githubOwner, githubRepo, authority(p))
	n := rc.r.contextClient(1, rigSession, native.ProjectScopePublic, visibilityListed).ctx
	record := rc.registration(n, visibilityListed)
	record.Scope = native.ProjectScopePublic
	rc.r.writer.ContextRecord(record)
	c := rc.r.client(1, n)
	read := func() listenerwire.CatchupStoredReadAnswer {
		return c.storedRead(readAfter(githubSubject, rc.identity, 0, 10))
	}
	pass := func(line listenerwire.CatchupPassProject) uint64 {
		seq := rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line}})
		rc.clock.set(lastCoveredAt(rc.r).Add(time.Second))
		return seq
	}

	public := pass(listenerwire.CatchupPassProject{Project: p, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPublic})
	if got := seqsOf(pageOf(t, "a read after the pass that names P public", read())); !slices.Equal(got, []uint64{github}) {
		t.Errorf("a public-scope read of the GitHub subject of a repository whose set names P read %v after a pass naming P public, want %d", got, github)
	}
	pass(listenerwire.CatchupPassProject{Project: p, Outcome: listenerwire.CatchupPassSucceeded})
	refusedWith(t, "a read after a newer pass that names no visibility for P", read(), listenerwire.CatchupRefusalSubjectNotVisible)
	pass(listenerwire.CatchupPassProject{Project: p, Outcome: listenerwire.CatchupPassFailed, LastSucceededSeq: &public, Visibility: native.ProjectVisibilityPrivate})
	if age := rc.clock.now().Sub(passCoveredAt(rc.r, public)); age >= 60*time.Second {
		t.Fatalf("the read comes %s after the pass that names P public, want within the 60 seconds of freshness", age)
	}
	refusedWith(t, "a read after a newer pass that names P's Cipher read failed and P private", read(), listenerwire.CatchupRefusalSubjectNotVisible)
}

// The set in force is the record of the repository's key that the newest pass record's authority
// index lists, wherever the newest pass lies: a set stored before the newest pass decides, and a set
// stored after it decides in its place once a later pass record names an index that lists it.
func TestASetOlderThanTheNewestPassStillDecides(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	stored := rc.r.writer.Notification(githubSubject, widgetsEvent(t))
	rc.r.writer.AuthorityRecord(githubOwner, githubRepo, authority(catchuptest.CopyProject))
	rc.r.writer.PassRecord(succeeded(catchuptest.CopyProject, otherProject))
	infra := rc.reader(catchuptest.CopyProject)
	ops := rc.reader(otherProject)
	page := pageOf(t, "a read under the set before the pass", infra.storedRead(readAfter(githubSubject, rc.identity, 0, 10)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{stored}) {
		t.Errorf("a context of the set stored before the newest pass read %v, want %d", got, stored)
	}
	refusedWith(t, "a read of a project the set before the pass does not name", ops.storedRead(readAfter(githubSubject, rc.identity, 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)

	rc.r.writer.AuthorityRecord(githubOwner, githubRepo, authority(otherProject))
	rc.r.writer.PassRecord(succeeded(catchuptest.CopyProject, otherProject))
	refusedWith(t, "a read of a project the newer set no longer names", infra.storedRead(readAfter(githubSubject, rc.identity, 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)
	page = pageOf(t, "a read under the newer set", ops.storedRead(readAfter(githubSubject, rc.identity, 0, 10)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{stored}) {
		t.Errorf("a context of the set stored after the earlier pass, which the later pass's index lists, read %v, want %d", got, stored)
	}
}

// A repository with no set in force, a key with no record and a key whose newest record names no
// project alike, is refused subject_not_visible and nothing more, whether a message is stored on
// the subject or not, so the answer says nothing of what the subject holds.
func TestAnUnknownRepositoryIsRefusedWithoutSayingWhetherAMessageExists(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	holding := contracts.GithubSubject(githubOwner, "holding", "push.branch.main")
	empty := contracts.GithubSubject(githubOwner, "empty", "push.branch.main")
	emptied := contracts.GithubSubject(githubOwner, "emptied", "push.branch.main")
	rc.r.writer.Notification(holding, repositoryEvent(t, holding, githubOwner+"/holding"))
	rc.r.writer.Notification(emptied, repositoryEvent(t, emptied, githubOwner+"/emptied"))
	rc.r.writer.AuthorityRecord(githubOwner, "emptied", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{}})
	rc.r.writer.PassRecord(succeeded(catchuptest.CopyProject))
	c := rc.reader(catchuptest.CopyProject)
	requestID := newRequestID()
	var answers []string
	for _, subject := range []string{holding, empty, emptied} {
		request := readAfter(subject, rc.identity, 0, 10)
		request.RequestID = requestID
		answer := c.storedRead(request)
		refusedWith(t, "a read of "+subject, answer, listenerwire.CatchupRefusalSubjectNotVisible)
		encoded, err := listenerwire.EncodeCatchup(answer)
		if err != nil {
			t.Fatalf("encode the answer to a read of %s: %v", subject, err)
		}
		answers = append(answers, string(encoded))
	}
	if answers[0] != answers[1] || answers[1] != answers[2] {
		t.Errorf("the reads of a repository with no set answered %q, which differ", answers)
	}
}

// The event's own repository decides a GitHub copy, not its subject's key: acme/site.io and
// acme/site_io publish on one subject and share one authority key, whose set lists acme/site_io for
// the public project INFRA and acme/site.io in no project. A stored read of that subject by a
// context that sees INFRA returns site_io's event alone, and its cursor passes every event after
// it: site.io's event and an event that names no repository are withheld and counted
// not_in_project, one whose payload names repo under two keys that differ only in case is counted
// ambiguous_key, and one whose payload holds a "__proto__" key prototype_key.
func TestAStoredGitHubReadKeepsOnlyTheEventsOfTheRepositoriesItsKeyLists(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	subject := contracts.GithubSubject("acme", "site_io", "push.branch.main")
	if other := contracts.GithubSubject("acme", "site.io", "push.branch.main"); other != subject {
		t.Fatalf("UNKNOWN: acme/site.io publishes on %s and acme/site_io on %s, not one subject", other, subject)
	}
	siteIO := rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/site_io"))
	rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/site.io"))
	rc.r.writer.Notification(subject, githubEvent(t, subject, `{"kind":"push"}`))
	rc.r.writer.Notification(subject, githubEvent(t, subject, `{"kind":"push","repo":"acme/site.io","Repo":"acme/site_io"}`))
	last := rc.r.writer.Notification(subject, githubEvent(t, subject, `{"kind":"push","repo":"acme/site_io","__proto__":{"repo":"acme/site.io"}}`))
	rc.r.writer.AuthorityRecord("acme", "site_io", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{
		{Owner: "acme", Repo: "site_io", Projects: []string{catchuptest.CopyProject}},
	}})
	rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		{Project: catchuptest.CopyProject, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPublic},
	}})
	c := rc.reader(catchuptest.CopyProject)

	page := pageOf(t, "a read of the subject acme/site.io and acme/site_io share", c.storedRead(readAfter(subject, rc.identity, 0, 10)))
	if got := seqsOf(page); !slices.Equal(got, []uint64{siteIO}) || page.NextSeq != last {
		t.Errorf("the read of %s read %v with cursor %d, want site_io's event %d alone and the cursor past the withheld events at %d", subject, got, page.NextSeq, siteIO, last)
	}
	for reason, want := range map[string]int64{"not_in_project": 2, "ambiguous_key": 1, "prototype_key": 1} {
		if got := githubWithheld(t, rc.a.service, reason); got != want {
			t.Errorf("%s{reason=%q} = %d, want %d", catchup.GitHubWithheldSeries, reason, got, want)
		}
	}
}

// indexCase is a read case whose replica tells each copy it applies, for the reads of a
// repository's set in force through the authority index that the applied copy names: the subject
// of acme/site_io's pushes, which holds one event of that repository, and the authority subject of
// its key.
type indexCase struct {
	*readCase
	passes  *passesApplied
	subject string
	key     string
	event   uint64
}

func newIndexCase(t *testing.T) *indexCase {
	t.Helper()
	return newIndexCaseOn(t, false)
}

// newIndexCaseOn is newIndexCase on an ENVOY_NOTIFICATIONS that denies deletes where denyDeletes is
// set (newReadCaseOn).
func newIndexCaseOn(t *testing.T, denyDeletes bool) *indexCase {
	t.Helper()
	return newIndexCaseWith(t, catchup.Hooks{}, denyDeletes)
}

// newIndexCaseWith is newIndexCaseOn with a replica of hooks, whose PassApplied the case takes.
func newIndexCaseWith(t *testing.T, hooks catchup.Hooks, denyDeletes bool) *indexCase {
	t.Helper()
	passes := &passesApplied{}
	hooks.PassApplied = func(identity string, seq uint64) { passes.log.add(appliedPass{"a", identity, seq}) }
	rc := newReadCaseOn(t, replicaConfig{hooks: hooks}, denyDeletes)
	key, err := native.RepositoryAuthoritySubject("acme", "site_io")
	if err != nil {
		t.Fatalf("the authority subject of acme/site_io: %v", err)
	}
	ic := &indexCase{readCase: rc, passes: passes, subject: contracts.GithubSubject("acme", "site_io", "push.branch.main"), key: key}
	ic.event = rc.r.writer.Notification(ic.subject, repositoryEvent(t, ic.subject, "acme/site_io"))
	return ic
}

// set stores an authority record of acme/site_io's key that lists acme/site_io for projects, or
// lists no repository where projects is empty, and returns its sequence.
func (ic *indexCase) set(projects ...string) uint64 {
	ic.t.Helper()
	record := listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{}}
	if len(projects) > 0 {
		record.Repositories = append(record.Repositories, listenerwire.CatchupAuthorityRepository{Owner: "acme", Repo: "site_io", Projects: projects})
	}
	return ic.r.writer.AuthorityRecord("acme", "site_io", record)
}

// listing is the authority index's entry of the key of owner/repo at seq.
func listing(t *testing.T, owner, repo string, seq uint64) listenerwire.CatchupAuthorityIndexKey {
	t.Helper()
	subject, err := native.RepositoryAuthoritySubject(owner, repo)
	if err != nil {
		t.Fatalf("the authority subject of %s/%s: %v", owner, repo, err)
	}
	return listenerwire.CatchupAuthorityIndexKey{Key: strings.TrimPrefix(subject, native.AuthorityRecordPrefix), Seq: seq}
}

// index stores an authority index that lists keys, and returns its sequence.
func (ic *indexCase) index(keys ...listenerwire.CatchupAuthorityIndexKey) uint64 {
	ic.t.Helper()
	return ic.r.writer.AuthorityIndex(listenerwire.CatchupAuthorityIndex{Keys: append([]listenerwire.CatchupAuthorityIndexKey{}, keys...)})
}

// pass stores a pass that names the authority index at index and the lines, as fan-out stores it,
// its leading copy first, and waits until the replica has applied the copy.
func (ic *indexCase) pass(index uint64, lines ...listenerwire.CatchupPassProject) {
	ic.t.Helper()
	ic.r.writer.PassRecord(listenerwire.CatchupPassRecord{AuthorityIndexSeq: index, Projects: lines})
	ic.passes.await(ic.t, "a", ic.r.writer.ControlIdentity(), ic.r.writer.LastCopy())
}

// copyAlone stores record alone as a leading copy in ENVOY_CONTROL, as fan-out stores one while its
// pass record waits, with its covered pair or, where it names none, ENVOY_NOTIFICATIONS' newest
// message, and waits until the replica has applied it.
func (ic *indexCase) copyAlone(record listenerwire.CatchupPassRecord) {
	ic.t.Helper()
	ic.passes.await(ic.t, "a", ic.r.writer.ControlIdentity(), ic.r.writer.PassCopy(record))
}

// requireNewest fails the test unless the message at seq is still the newest that
// ENVOY_NOTIFICATIONS holds: the message a copy here is judged against.
func (rc *readCase) requireNewest(seq uint64) {
	rc.t.Helper()
	msg, err := (&bus.Client{Conn: rc.r.operator}).LastBySubject(testnats.Context(rc.t), bus.Stream, bus.NotificationTopicPrefix+">")
	if err != nil || msg.Sequence != seq {
		rc.t.Fatalf("the newest message of %s is %d (%v), want %d", bus.Stream, msg.Sequence, err, seq)
	}
}

// recordStoreReads records every stream message get of the replica's storage connection, each
// answered by the stream's leader, for the rest of the test.
func (ic *indexCase) recordStoreReads() *recorder[bus.StreamRead] {
	ic.t.Helper()
	reads := &recorder[bus.StreamRead]{}
	ic.t.Cleanup(catchup.AnswerStoreReadsForTest(ic.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		reads.add(read)
		return leader()
	}))
	return reads
}

// read is c's stored read of the case's subject from its start.
func (ic *indexCase) read(c *client) listenerwire.CatchupStoredReadAnswer {
	ic.t.Helper()
	return c.storedRead(readAfter(ic.subject, ic.identity, 0, 10))
}

// served fails the test unless answer is a page that holds the case's event alone.
func (ic *indexCase) served(what string, answer listenerwire.CatchupStoredReadAnswer) {
	ic.t.Helper()
	if got := seqsOf(pageOf(ic.t, what, answer)); !slices.Equal(got, []uint64{ic.event}) {
		ic.t.Fatalf("%s read %v, want acme/site_io's event %d", what, got, ic.event)
	}
}

// publicCopy is a pass record's line that read catchuptest.CopyProject and names it public.
var publicCopy = passLine(catchuptest.CopyProject, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic)

// A stored read of a GitHub subject takes its key's set from the authority index that the
// replica's applied pass record names: index I1 names A1, which lists acme/site_io for the public
// project P that the reader's scope lists, and the read returns the subject's event. A2 of the same
// key, which lists no repository, and then I2, which names A2, change nothing while no pass record
// names I2; once a pass record that names I2 is applied, the read is refused subject_not_visible.
func TestAStoredGitHubReadTakesTheSetThatTheAppliedPassRecordsIndexNames(t *testing.T) {
	ic := newIndexCase(t)
	ic.pass(ic.index(listing(t, "acme", "site_io", ic.set(catchuptest.CopyProject))), publicCopy)
	c := ic.reader(catchuptest.CopyProject)
	ic.served("a read under the pass record that names I1", ic.read(c))

	a2 := ic.set()
	ic.served("a read after A2 is stored", ic.read(c))
	i2 := ic.index(listing(t, "acme", "site_io", a2))
	ic.served("a read after I2 is stored, which no pass record names", ic.read(c))

	ic.pass(i2, publicCopy)
	refusedWith(t, "a read under the pass record that names I2", ic.read(c), listenerwire.CatchupRefusalSubjectNotVisible)
}

// A stored read's decision of a GitHub subject's repositories takes the key's set, each project's
// visibility and each project's last read from one copy. Copy A's index lists acme/site_io for
// private project P alone; while the read's read of A's index is held, copy B, which names P public
// and whose index lists no repository for the key, is applied. A public-scope context whose token
// does not list P sees no repository: A's set with B's visibility, which neither copy permits,
// grants nothing.
func TestARepositorysSetAndItsProjectsVisibilityRestOnOneCopy(t *testing.T) {
	ic := newIndexCase(t)
	i1 := ic.index(listing(t, "acme", "site_io", ic.set(closingP)))
	ic.pass(i1, passLine(closingP, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	i2 := ic.index(listing(t, "acme", "site_io", ic.set()))
	var applied atomic.Bool
	t.Cleanup(catchup.AnswerStoreReadsForTest(ic.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && read.Subject == "" && read.Seq == i1 && applied.CompareAndSwap(false, true) {
			ic.pass(i2, passLine(closingP, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic))
		}
		return leader()
	}))
	got, err := catchup.VisibleRepositoriesForTest(testwait.Context(t), ic.a.service, native.ProjectScopePublic, []string{closingListed}, ic.subject)
	if !applied.Load() {
		t.Fatal("the read never read A's index, so copy B was not applied during it")
	}
	if err != nil || len(got) != 0 {
		t.Fatalf("with copy B applied while the read read A's index, a public-scope context whose token does not list %s sees %v (%v), want no repository", closingP, got, err)
	}
}

// A copy decides only while the replica's newest read of the copies finds ENVOY_CONTROL under the
// identity that the copy was applied under, with a copy: ENVOY_CONTROL restored empty under a new
// identity, while the applied copy's grant of acme/site_io is still fresh, leaves no copy that
// decides, so a stored read of the subject is refused subject_not_visible, though the reader's
// token lists the project the set names.
func TestAControlStreamRestoredEmptyLeavesTheOldCopyDecidingNothing(t *testing.T) {
	ic := newIndexCase(t)
	empty := controlArchive(t, ic.r)
	ic.pass(ic.index(listing(t, "acme", "site_io", ic.set(catchuptest.CopyProject))), publicCopy)
	c := ic.reader(catchuptest.CopyProject)
	ic.served("a read under the applied copy", ic.read(c))
	previous := ic.r.writer.ControlIdentity()
	restoreStreamFrom(t, ic.r, native.ControlStream, empty)
	ic.r.writer.RestoreControl(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-empty-control-restore", PreviousStreamID: previous,
		StreamID: "control-restored-empty", RestoredThrough: ic.r.streamInfo(native.ControlStream).State.LastSeq,
	})
	if last := ic.r.writer.LastCopy(); last != 0 {
		t.Fatalf("the restored %s holds the copy %d, want none", native.ControlStream, last)
	}
	refusedWith(t, "a read once ENVOY_CONTROL is restored empty", ic.read(c), listenerwire.CatchupRefusalSubjectNotVisible)
}

// caseN is the stored-read half of case (n) of the closing check: the authority record at older
// lists acme/site_io for public project A, and the newer one at current, which the index at index
// lists and the applied pass record names, lists it for private project P alone. N is a
// public-scope context whose token lists A.
func (ic *indexCase) caseN() (n *client, older, current, index uint64) {
	ic.t.Helper()
	older = ic.set(closingListed)
	current = ic.set(closingP)
	index = ic.index(listing(ic.t, "acme", "site_io", current))
	ic.pass(index,
		passLine(closingListed, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
		passLine(closingP, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	return ic.readerN(), older, current, index
}

// readerN is case (n)'s N: a public-scope context whose token lists public project A.
func (ic *indexCase) readerN() *client {
	ic.t.Helper()
	ctx, err := native.ContextID(rigSession, native.ProjectScopePublic, false, []string{closingListed})
	if err != nil {
		ic.t.Fatalf("the context id of N: %v", err)
	}
	record := ic.registration(ctx, closingListed)
	record.Scope = native.ProjectScopePublic
	ic.r.writer.ContextRecord(record)
	return ic.r.client(1, ctx)
}

// answerNewestSetWith answers each last-by-subject read of the case's authority subject on the
// replica's storage connection with the message at older, as a leader that lost its quorum or a
// copy that is behind can, and records every stream message get of that connection.
func (ic *indexCase) answerNewestSetWith(older uint64) *recorder[bus.StreamRead] {
	ic.t.Helper()
	stale, err := (&bus.Client{Conn: ic.r.operator}).MessageAt(testnats.Context(ic.t), bus.Stream, older)
	if err != nil {
		ic.t.Fatalf("read the authority record at %d: %v", older, err)
	}
	reads := &recorder[bus.StreamRead]{}
	ic.t.Cleanup(catchup.AnswerStoreReadsForTest(ic.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		reads.add(read)
		if read.Stream == bus.Stream && read.Subject == ic.key && read.Seq == 0 {
			return stale, nil
		}
		return leader()
	}))
	return reads
}

// Case (n)'s stored read: while every last-by-subject read of acme/site_io's authority subject is
// answered with the older set, which lists public project A, N's stored read of the subject takes
// the current set that the applied pass record's index names, which lists private project P alone,
// and is refused subject_not_visible.
func TestAStoredGitHubReadTakesTheIndexedRecordOverTheKeysNewestRecord(t *testing.T) {
	ic := newIndexCase(t)
	n, older, _, _ := ic.caseN()
	ic.answerNewestSetWith(older)
	refusedWith(t, "N's stored read of acme/site_io's subject", ic.read(n), listenerwire.CatchupRefusalSubjectNotVisible)
}

// On an ENVOY_NOTIFICATIONS that denies deletes and message TTLs, as after its held update, where
// the claim of an authority record that names its predecessor holds with no scan, a stored read of
// a GitHub subject reads the authority index at the sequence the applied pass record names and the
// key's authority record at the sequence the index gives, one read by sequence each, and makes no
// read of the key's authority subject.
func TestAStoredGitHubReadReadsTheIndexAndTheRecordBySequence(t *testing.T) {
	ic := newIndexCaseOn(t, true)
	n, older, current, index := ic.caseN()
	reads := ic.answerNewestSetWith(older)
	ic.read(n)
	var atIndex, atRecord, onKey int
	for _, read := range reads.all() {
		switch {
		case read.Stream != bus.Stream:
		case read.Subject == ic.key:
			onKey++
		case read.Subject == "" && read.Seq == index:
			atIndex++
		case read.Subject == "" && read.Seq == current:
			atRecord++
		}
	}
	if atIndex != 1 || atRecord != 1 || onKey != 0 {
		t.Errorf("N's stored read made %d reads at the index's sequence %d, %d at the record's sequence %d and %d of the authority subject %s; want 1, 1 and none",
			atIndex, index, atRecord, current, onKey, ic.key)
	}
}

// On an ENVOY_NOTIFICATIONS that allows deletes, the claim of the authority record that the index
// gives is settled by a complete scan of the key's authority subject, never by a last-by-subject
// read, which only shows the scan's end past the race write: a record that names the set at Q,
// public project A's, while P's private set lies between them is a race write, so N's stored read
// takes P's set and is refused subject_not_visible, though the race write lists A.
func TestAStoredGitHubReadSettlesTheIndexedRecordsClaimByAScan(t *testing.T) {
	ic := newIndexCase(t)
	named := ic.set(closingListed)
	ic.set(closingP)
	raced := ic.r.writer.AuthorityRecord("acme", "site_io", listenerwire.CatchupRepositoryAuthorityRecord{
		PredecessorSeq: named,
		Repositories:   []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "site_io", Projects: []string{closingListed}}},
	})
	ic.pass(ic.index(listing(t, "acme", "site_io", raced)),
		passLine(closingListed, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
		passLine(closingP, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate))
	n := ic.readerN()
	reads := ic.answerNewestSetWith(named)
	refusedWith(t, "N's stored read through the race write that the index gives", ic.read(n), listenerwire.CatchupRefusalSubjectNotVisible)
	var scanned, newest int
	var last uint64
	for _, read := range reads.all() {
		if read.Stream != bus.Stream || read.Subject != ic.key {
			continue
		}
		if read.Seq != 0 {
			scanned++
		} else if last != raced+1 {
			newest++
		}
		last = read.Seq
	}
	if scanned == 0 || newest != 0 {
		t.Errorf("N's stored read made %d scan reads and %d last-by-subject reads of the authority subject %s before the scan's end past %d; want a scan and none", scanned, newest, ic.key, raced)
	}
}

// A read by sequence that finds no record answers unavailable with its retry, never no set: the
// read of the authority index at the applied pass record's sequence answered "no message"; the read
// of the key's authority record at the index's sequence answered so; an applied pass record whose
// authority_index_seq names a message of another subject; and an index that names, for the key, a
// message of another subject.
func TestAnIndexOrAuthorityRecordThatItsSequenceDoesNotFindAnswersUnavailable(t *testing.T) {
	ic := newIndexCase(t)
	record := ic.set(catchuptest.CopyProject)
	index := ic.index(listing(t, "acme", "site_io", record))
	ic.pass(index, publicCopy)
	c := ic.reader(catchuptest.CopyProject)
	ic.served("a read whose index and record are found", ic.read(c))

	for _, run := range []struct {
		what string
		seq  uint64
	}{
		{"a read whose read of the index at its sequence finds no message", index},
		{"a read whose read of the authority record at its sequence finds no message", record},
	} {
		restore := catchup.AnswerStoreReadsForTest(ic.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			if read.Stream == bus.Stream && read.Subject == "" && read.Seq == run.seq {
				return bus.SubjectMessage{}, noMessage
			}
			return leader()
		})
		answer := ic.read(c)
		restore()
		readRefused(t, run.what, answer.Refusal, unavailableRead())
	}

	ic.pass(ic.event, publicCopy)
	readRefused(t, "a read under a pass record whose authority_index_seq names a message of another subject", ic.read(c).Refusal, unavailableRead())
	ic.pass(ic.index(listing(t, "acme", "site_io", ic.event)), publicCopy)
	readRefused(t, "a read under an index that names a message of another subject for the key", ic.read(c).Refusal, unavailableRead())
}

// A key that the applied index does not list has no set, whatever its authority subject holds: an
// authority record of acme/site_io lists it for the reader's project, and the index lists only
// acme/widgets' key, whose subject the reader reads. The read of acme/site_io's subject is refused
// subject_not_visible alone, the same answer as a repository whose key holds no record.
func TestAKeyTheIndexDoesNotListHasNoSet(t *testing.T) {
	ic := newIndexCase(t)
	widgets := ic.r.writer.Notification(githubSubject, widgetsEvent(t))
	unknown := contracts.GithubSubject("acme", "unknown", "push.branch.main")
	ic.r.writer.Notification(unknown, repositoryEvent(t, unknown, "acme/unknown"))
	ic.set(catchuptest.CopyProject)
	ic.pass(ic.index(listing(t, githubOwner, githubRepo, ic.r.writer.AuthorityRecord(githubOwner, githubRepo, authority(catchuptest.CopyProject)))), publicCopy)
	c := ic.reader(catchuptest.CopyProject)
	if got := seqsOf(pageOf(t, "a read of the listed key's subject", c.storedRead(readAfter(githubSubject, ic.identity, 0, 10)))); !slices.Equal(got, []uint64{widgets}) {
		t.Fatalf("a read of %s, whose key the index lists, read %v, want %d", githubSubject, got, widgets)
	}

	requestID := newRequestID()
	var answers []string
	for _, subject := range []string{ic.subject, unknown} {
		request := readAfter(subject, ic.identity, 0, 10)
		request.RequestID = requestID
		answer := c.storedRead(request)
		refusedWith(t, "a read of "+subject, answer, listenerwire.CatchupRefusalSubjectNotVisible)
		answers = append(answers, encoded(answer))
	}
	if answers[0] != answers[1] {
		t.Errorf("the read of a key the index does not list answered %s and that of a key with no record %s, which differ", answers[0], answers[1])
	}
}

// Case (t)'s stored read, by the copy's covered stored time: the applied copy names the project as
// read, its covered stored time 61 seconds before a read of acme/site_io's subject, while the copy
// landed less than 60 seconds before the read. The read is refused subject_not_visible and answers no
// event. Under a later copy whose covered stored time is 59 seconds before a read at the same time,
// the subject's event is read. Each copy is stored alone after ENVOY_NOTIFICATIONS' newest message,
// and the read runs 1 second of the service's clock after that message, so each copy covers a
// message at most 60 seconds before it and the index that it names is read.
func TestAGitHubReadUnderACopyCovered61SecondsBeforeIsRefusedThoughItLandedWithin60(t *testing.T) {
	ic := newIndexCase(t)
	index := ic.index(listing(t, "acme", "site_io", ic.set(catchuptest.CopyProject)))
	c := ic.reader(catchuptest.CopyProject)
	refusedWith(t, "a read before any copy", ic.read(c), listenerwire.CatchupRefusalSubjectNotVisible)
	newest := ic.r.writer.Notification("notifications.team.read.newest", []byte(`{"newest":1}`))
	readAt := ic.storedAt(newest).Add(time.Second)
	ic.clock.set(readAt)

	ic.copyAlone(listenerwire.CatchupPassRecord{AuthorityIndexSeq: index, CoveredSeq: 1, CoveredAt: readAt.Add(-61 * time.Second), Projects: []listenerwire.CatchupPassProject{publicCopy}})
	if landed := readAt.Sub(lastCopyAt(ic.r)); landed <= 0 || landed >= 60*time.Second {
		t.Fatalf("the copy landed %s before the read, want less than 60 seconds before it", landed)
	}
	refusedWith(t, "a read under a copy covered 61 seconds before it", ic.read(c), listenerwire.CatchupRefusalSubjectNotVisible)
	ic.requireNewest(newest)

	ic.copyAlone(listenerwire.CatchupPassRecord{AuthorityIndexSeq: index, CoveredSeq: 1, CoveredAt: readAt.Add(-59 * time.Second), Projects: []listenerwire.CatchupPassProject{publicCopy}})
	ic.served("a read under a copy covered 59 seconds before it", ic.read(c))
	ic.requireNewest(newest)
}

// Case (t)'s index under an earlier identity: once ENVOY_NOTIFICATIONS is restored in place under a
// new identity, the applied copy names an identity of it that is not current, and a stored read of
// acme/site_io's subject makes no read at the authority_index_seq that the copy names and answers no
// event, refused subject_not_visible, where before the restore the same read read the index and the
// event.
func TestAStoredGitHubReadReadsNoIndexUnderACopyOfAnEarlierNotificationsIdentity(t *testing.T) {
	ic := newIndexCase(t)
	index := ic.index(listing(t, "acme", "site_io", ic.set(catchuptest.CopyProject)))
	ic.pass(index, publicCopy)
	c := ic.reader(catchuptest.CopyProject)
	reads := ic.recordStoreReads()
	atIndex := func(reads []bus.StreamRead) bool {
		return slices.ContainsFunc(reads, func(read bus.StreamRead) bool {
			return read.Stream == bus.Stream && read.Subject == "" && read.Seq == index
		})
	}
	ic.served("a read before the restore", ic.read(c))
	if !atIndex(reads.all()) {
		t.Fatalf("the read before the restore made no read at the index's sequence %d", index)
	}

	ic.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-restore-in-place", PreviousStreamID: ic.identity,
		StreamID: "notifications-restored-in-place", RestoredThrough: ic.r.streamInfo(bus.Stream).State.LastSeq,
	})
	before := len(reads.all())
	refusedWith(t, "a read after the restore", c.storedRead(readAfter(ic.subject, ic.r.writer.NotificationsIdentity(), 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)
	if after := reads.all()[before:]; atIndex(after) {
		t.Errorf("the read after the restore read the index at %d, which the applied copy of the earlier identity %s names", index, ic.identity)
	}
}

// The stored read takes the set that the leading copy names, not ENVOY_NOTIFICATIONS' newest pass
// record: pass k, copy and pass record, names index I1, whose record lists acme/site_io for public
// project A, which N's token lists; copy k+1, stored alone in ENVOY_CONTROL while its pass record is
// held back, names index I2, whose record lists it for private project P alone. N's read of
// acme/site_io's subject is refused subject_not_visible.
func TestAStoredGitHubReadTakesTheSetThatTheLeadingCopyNames(t *testing.T) {
	ic := newIndexCase(t)
	lines := []listenerwire.CatchupPassProject{
		passLine(closingListed, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic),
		passLine(closingP, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPrivate),
	}
	i1 := ic.index(listing(t, "acme", "site_io", ic.set(closingListed)))
	ic.pass(i1, lines...)
	i2 := ic.index(listing(t, "acme", "site_io", ic.set(closingP)))
	ic.copyAlone(listenerwire.CatchupPassRecord{AuthorityIndexSeq: i2, Projects: lines})
	newestPass, err := (&bus.Client{Conn: ic.r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.AuthorityPassSubject)
	if err != nil {
		t.Fatalf("read the newest pass record of %s: %v", bus.Stream, err)
	}
	if _, passRecord := passAt(ic.r, bus.Stream, newestPass.Sequence); passRecord.AuthorityIndexSeq != i1 {
		t.Fatalf("%s's newest pass record names the index at %d, want I1 at %d", bus.Stream, passRecord.AuthorityIndexSeq, i1)
	}
	refusedWith(t, "N's read under copy k+1", ic.read(ic.readerN()), listenerwire.CatchupRefusalSubjectNotVisible)
}

// A repository authority record at or below the restored_through of ENVOY_NOTIFICATIONS's newest
// recovery record decides no authority: the record that lists acme/site_io for public project A,
// which N's token lists, is stored, then a recovery record restores the stream in place under a new
// identity with restored_through at that record, then a pass under the new identity whose index
// names it. N's read of acme/site_io's subject answers no event, refused subject_not_visible. Once a
// later record of the key, above restored_through, lists the repository for A and a pass's index
// names it, the read follows it and reads the event.
func TestAStoredGitHubReadTakesNoAuthorityRecordAtOrBelowRestoredThrough(t *testing.T) {
	ic := newIndexCase(t)
	record := ic.set(closingListed)
	ic.r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-restore-over-the-authority-record", PreviousStreamID: ic.identity,
		StreamID: "notifications-restored-over-the-record", RestoredThrough: record,
	})
	restored := ic.r.writer.NotificationsIdentity()
	public := passLine(closingListed, listenerwire.CatchupPassSucceeded, native.ProjectVisibilityPublic)
	ic.pass(ic.index(listing(t, "acme", "site_io", record)), public)
	n := ic.readerN()
	read := func() listenerwire.CatchupStoredReadAnswer {
		return n.storedRead(readAfter(ic.subject, restored, 0, 10))
	}
	refusedWith(t, "N's read under the record at restored_through", read(), listenerwire.CatchupRefusalSubjectNotVisible)

	ic.pass(ic.index(listing(t, "acme", "site_io", ic.set(closingListed))), public)
	ic.served("N's read under a record above restored_through", read())
}

// fenceCase is a stored-read case for the read's fence: context c, whose person scope lists
// catchuptest.CopyProject (P) and which the test writer registered, a record of P's on one of P's
// issue subjects, a replica whose pinned head reads stale answers once armed (staleHead), and each
// classification of c the replica makes. writing, where not nil, is the replica's BucketWriting
// hook too.
type fenceCase struct {
	*readCase
	stale      *staleHead
	classified *recorder[classifiedHead]
	c          *contextClient
	caller     *client
	subject    string
	record     uint64
}

// classifiedHead is one classification of a context: the revision of the head it classified and
// the row that decided it (catchup.Classify).
type classifiedHead struct {
	revision uint64
	row      int
}

// The rows of catchup.Classify the fence cases reach.
const (
	rowLost       = 2
	rowRetired    = 7
	rowRegistered = 8
)

func newFenceCase(t *testing.T, writing func(ctx context.Context, subject string)) *fenceCase {
	t.Helper()
	stale := &staleHead{}
	classified := &recorder[classifiedHead]{}
	contextID := catchuptest.ContextID(t, rigSession, catchuptest.CopyProject)
	rc := newReadCase(t, catchup.Hooks{
		BucketWriting: func(ctx context.Context, subject string) {
			stale.writing(ctx, subject)
			if writing != nil {
				writing(ctx, subject)
			}
		},
		EvidenceStatus: stale.status,
		Classified: func(_ context.Context, sid, cid string, revision uint64, class catchup.Class) {
			if sid == rigSession && cid == contextID {
				classified.add(classifiedHead{revision: revision, row: class.Row})
			}
		},
	})
	c := rc.r.contextOf(1, rigSession, 0)
	if c.ctx != contextID {
		t.Fatalf("the context of the rig session that lists %s is %s, want %s", catchuptest.CopyProject, c.ctx, contextID)
	}
	rc.r.writer.ContextRecord(rc.registration(c.ctx, catchuptest.CopyProject))
	subject := contracts.DispatchIssueSubject(catchuptest.CopyProject, catchuptest.CopyProject+"-1", "comment.created")
	fc := &fenceCase{readCase: rc, stale: stale, classified: classified, c: c, caller: rc.r.client(1, c.ctx), subject: subject}
	fc.record = rc.r.writer.Notification(subject, []byte(`{"issue":1}`))
	if got := seqsOf(pageOf(t, "a read of P's subject under the registration", fc.read())); !slices.Equal(got, []uint64{fc.record}) {
		t.Fatalf("a read of %s under the registration read %v, want P's record %d", subject, got, fc.record)
	}
	return fc
}

// read is the context's stored read of P's subject from its start.
func (fc *fenceCase) read() listenerwire.CatchupStoredReadAnswer {
	fc.t.Helper()
	return fc.caller.storedRead(readAfter(fc.subject, fc.identity, 0, 10))
}

// readUnder answers the stored read of P's subject made while the replica's pinned connection
// answers each read of the context's head key with older, the registration's head, and each read of
// the newest record of its head subject, which the read's landing proof makes, with older's own
// record (staleRecord), until the read sends its first fence; every read from that fence on goes to
// the store.
func (fc *fenceCase) readUnder(older bus.SubjectMessage) listenerwire.CatchupStoredReadAnswer {
	fc.t.Helper()
	answerPinnedReads(fc.t, fc.a, fc.stale.read)
	fc.stale.arm(fc.t, fc.c, 1, staleMessage(older), staleRecord(fc.t, fc.r, fc.c, staleMessage(older)))
	return fc.read()
}

// classifiedSince is each classification of the context from the from-th on.
func (fc *fenceCase) classifiedSince(from int) []classifiedHead {
	return fc.classified.all()[from:]
}

// firstClassified fails the test unless the first classification of the context from the from-th
// on is want.
func (fc *fenceCase) firstClassified(what string, from int, want classifiedHead) {
	fc.t.Helper()
	if got := fc.classifiedSince(from); len(got) == 0 || got[0] != want {
		fc.t.Fatalf("%s first classified the heads %+v (revision and row), want %+v first", what, got, want)
	}
}

// allClassified fails the test unless the classifications of the context from the from-th on are
// want, in order.
func (fc *fenceCase) allClassified(what string, from int, want ...classifiedHead) {
	fc.t.Helper()
	if got := fc.classifiedSince(from); !slices.Equal(got, want) {
		fc.t.Errorf("%s classified the heads %+v (revision and row), want %+v", what, got, want)
	}
}

// retire commits the retirement of the context, and answers the sequence its record landed at.
func (fc *fenceCase) retire() uint64 {
	fc.t.Helper()
	retirement := fc.registration(fc.c.ctx, catchuptest.CopyProject)
	retirement.Kind, retirement.Change = listenerwire.CatchupContextRetirement, newChangeID()
	return fc.r.writer.ContextRecord(retirement)
}

// refusedRetired fails t unless answer is the retired refusal at seq and holds no page.
func refusedRetired(t *testing.T, what string, answer listenerwire.CatchupStoredReadAnswer, seq uint64) {
	t.Helper()
	if answer.Result != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalRetired || answer.Refusal.RetirementSeq == nil || *answer.Refusal.RetirementSeq != seq {
		t.Fatalf("%s was answered %s, want retired at %d and no record", what, encoded(answer), seq)
	}
}

// A stored read under an older head proves it with its fence: the context's registered head,
// whose scope admits P, is replaced by a head that carries lost, and the seams answer the stored
// read's classification with the registered head (readUnder). The read classifies that head as a
// registration in force and reads P's record under it; its fence over that head is refused and
// counted refused under stored_read; it reads the head again, classifies the head that carries lost
// and answers unknown once that head's own fence under unknown is acknowledged, with no record of P.
func TestAStoredReadUnderAnOlderHeadIsRefusedThroughItsFence(t *testing.T) {
	fc := newFenceCase(t, nil)
	older := headMessage(t, fc.r, fc.c)
	h := fc.r.writer.Head(fc.c.sid, fc.c.ctx)
	lost := *h.Value
	lost.Lost = listenerwire.CatchupLostKept
	lostAt := fc.r.writer.WriteHead(fc.c.sid, fc.c.ctx, lost, h.Revision)
	fc.r.writer.Landed(fc.c.sid, fc.c.ctx, lostAt)
	stored, unknown := fenceCounts(t, fc.a.service, "stored_read"), fenceCounts(t, fc.a.service, "unknown")
	from := len(fc.classified.all())

	answer := fc.readUnder(older)
	fc.firstClassified("the stored read under the older registered head", from, classifiedHead{older.Sequence, rowRegistered})
	refusedWith(t, "the stored read under the older registered head", answer, listenerwire.CatchupRefusalUnknown)
	fc.stale.fencedThenReadAgain(t)
	requireFenceCounts(t, fc.a.service, "stored_read", stored, map[string]int64{"refused": 1})
	requireFenceCounts(t, fc.a.service, "unknown", unknown, map[string]int64{"acknowledged": 1})
	fc.allClassified("the stored read under the older registered head", from, classifiedHead{older.Sequence, rowRegistered}, classifiedHead{lostAt, rowLost})
}

// The same with a retirement at the current head in place of lost: the read classifies the older
// registered head as a registration in force and reads P's record under it, its fence is refused,
// and it reads the head again, classifies the retirement and answers retired at the retirement's
// record, with no record of P.
func TestAStoredReadOfAContextRetiredBehindAnOlderHeadAnswersRetired(t *testing.T) {
	fc := newFenceCase(t, nil)
	older := headMessage(t, fc.r, fc.c)
	retiredAt := fc.retire()
	retirement := fc.r.writer.Head(fc.c.sid, fc.c.ctx).Revision
	stored := fenceCounts(t, fc.a.service, "stored_read")
	from := len(fc.classified.all())

	answer := fc.readUnder(older)
	fc.firstClassified("the stored read under the registered head before the retirement", from, classifiedHead{older.Sequence, rowRegistered})
	refusedRetired(t, "the stored read under the registered head before the retirement", answer, retiredAt)
	fc.stale.fencedThenReadAgain(t)
	requireFenceCounts(t, fc.a.service, "stored_read", stored, map[string]int64{"refused": 1})
	fc.allClassified("the stored read under the registered head before the retirement", from, classifiedHead{older.Sequence, rowRegistered}, classifiedHead{retirement, rowRetired})
}

// A retirement committed after the stored read has read its page under the registration in force
// and before its fence is sent refuses the fence, and the read reads the head again, classifies the
// retirement and answers retired at the retirement's record, with no record of P.
func TestARetirementBetweenThePageAndTheFenceAnswersRetired(t *testing.T) {
	var armed atomic.Bool
	var retiredAt atomic.Uint64
	var fc *fenceCase
	var fence string
	fc = newFenceCase(t, func(_ context.Context, subject string) {
		if armed.Load() && subject == fence && armed.CompareAndSwap(true, false) {
			retiredAt.Store(fc.retire())
		}
	})
	fence = fenceSubject(t, fc.c.sid)
	registered := fc.r.writer.Head(fc.c.sid, fc.c.ctx).Revision
	stored := fenceCounts(t, fc.a.service, "stored_read")
	from := len(fc.classified.all())
	armed.Store(true)

	answer := fc.read()
	fc.firstClassified("the stored read whose context retired before its fence", from, classifiedHead{registered, rowRegistered})
	if armed.Load() || retiredAt.Load() == 0 {
		t.Fatal("the stored read sent no fence over the head it read its page under")
	}
	refusedRetired(t, "the stored read whose context retired before its fence", answer, retiredAt.Load())
	requireFenceCounts(t, fc.a.service, "stored_read", stored, map[string]int64{"refused": 1})
	fc.allClassified("the stored read whose context retired before its fence", from, classifiedHead{registered, rowRegistered}, classifiedHead{fc.r.writer.Head(fc.c.sid, fc.c.ctx).Revision, rowRetired})
}

// For every caller kind of the closed list, a stored read is refused restricted_lane on the CI lane
// (even of a repository whose authority would let its GitHub subjects be read), on Envoy's own
// families, and on the daemon's agent-input family, a malformed subject under its prefix included;
// another session's direct subject is refused subject_not_visible, while the caller's own is read;
// and a context whose subject holds no record is refused unknown, and a retired one retired at its
// retirement's sequence.
func TestRestrictedLanesAreRefusedForEveryCallerKind(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	rc.r.writer.AuthorityRecord(githubOwner, githubRepo, authority(catchuptest.CopyProject))
	rc.r.writer.PassRecord(succeeded(catchuptest.CopyProject))
	token, err := listenerwire.LegionProjectToken(catchuptest.CopyProject)
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	family, err := native.AgentInputSubject(token, rigSession, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	rc.r.writer.Notification(family, []byte(`{"instruction":1}`))
	own := rc.r.writer.Notification(contracts.AgentSubject(catchuptest.CopyProject, rigSession), []byte(`{"own":1}`))
	rc.r.writer.Notification(contracts.AgentSubject(catchuptest.CopyProject, "ses_catchup_another"), []byte(`{"another":1}`))
	for _, kind := range listenerwire.AllCatchupStoredReadKinds {
		switch kind {
		case listenerwire.CatchupStoredReadSession:
			c := rc.reader(catchuptest.CopyProject)
			contextSubject, err := native.ContextSubject(c.sid, c.ctx)
			if err != nil {
				t.Fatalf("the context subject: %v", err)
			}
			for _, subject := range []string{
				"notifications.ci." + githubOwner + "." + githubRepo + ".checks",
				native.AuthorityPassSubject,
				contextSubject,
				family,
				"notifications.legion." + token + ".input.v2." + rigSession + ".instruction",
			} {
				refusedWith(t, string(kind)+" read of "+subject, c.storedRead(readAfter(subject, rc.identity, 0, 10)), listenerwire.CatchupRefusalRestrictedLane)
			}
			refusedWith(t, string(kind)+" read of another session's direct subject", c.storedRead(readAfter(contracts.AgentSubject(catchuptest.CopyProject, "ses_catchup_another"), rc.identity, 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)
			page := pageOf(t, string(kind)+" read of its own direct subject", c.storedRead(readAfter(contracts.AgentSubject(catchuptest.CopyProject, rigSession), rc.identity, 0, 10)))
			if got := seqsOf(page); !slices.Equal(got, []uint64{own}) {
				t.Errorf("a %s read of its own direct subject read %v, want %d", kind, got, own)
			}
			unknown := rc.r.client(1, newContext())
			refusedWith(t, string(kind)+" read of a context whose subject holds no record", unknown.storedRead(readAfter(alphaTopic, rc.identity, 0, 10)), listenerwire.CatchupRefusalUnknown)
			retiredCtx := newContext()
			registration := rc.registration(retiredCtx, catchuptest.CopyProject)
			registered := rc.r.writer.ContextRecord(registration)
			retirement := registration
			retirement.Kind, retirement.Change, retirement.RegistrationSeq = listenerwire.CatchupContextRetirement, newChangeID(), &registered
			retiredAt := rc.r.writer.ContextRecord(retirement)
			answer := rc.r.client(1, retiredCtx).storedRead(readAfter(alphaTopic, rc.identity, 0, 10))
			if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalRetired || answer.Refusal.RetirementSeq == nil || *answer.Refusal.RetirementSeq != retiredAt {
				t.Errorf("a %s read of a retired context was answered %s, want retired at %d", kind, encoded(answer), retiredAt)
			}
		default:
			t.Fatalf("the stored-read caller kind %q has no case here: add how a caller of that kind reads", kind)
		}
	}
}

// The caller kinds of envoy.catchup.v1.read.<kind>.<caller> are a closed list: a read under a kind
// it does not hold, from a store-account identity that may send one with a reply in the kind's reply
// family where the kind has one, is refused bad_request for its request id, while each kind the
// list holds is answered a page.
func TestAnUnlistedReadKindIsRefused(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	operator := rc.r.cluster.Connect(t, 2, rc.r.cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	read := native.CatchupPrefix + string(listenerwire.CatchupVerbRead) + "."
	for _, subject := range []string{
		read + "role.ses_catchup_role",
		read + "operator.catchup-operator",
		read + "sessions." + rigSession + "." + newContext(),
	} {
		request := readAfter(alphaTopic, rc.identity, 0, 10)
		body, err := listenerwire.EncodeCatchup(request)
		if err != nil {
			t.Fatalf("encode a stored read: %v", err)
		}
		rc.r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
		msg, err := operator.RequestWithContext(testnats.Context(t), subject, body)
		if err != nil {
			t.Fatalf("send a stored read on %s: %v", subject, err)
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](msg.Data)
		if err != nil {
			t.Fatalf("the answer %q on %s does not decode: %v", msg.Data, subject, err)
		}
		if answer.RequestID != request.RequestID {
			t.Fatalf("the read on %s was answered %q, for another request than %s", subject, msg.Data, request.RequestID)
		}
		refusedWith(t, "a read on "+subject, answer, listenerwire.CatchupRefusalBadRequest)
	}
	for _, kind := range listenerwire.AllCatchupStoredReadKinds {
		switch kind {
		case listenerwire.CatchupStoredReadSession:
			c := rc.reader(catchuptest.CopyProject)
			pageOf(t, "a "+string(kind)+" read", c.storedRead(readAfter(alphaTopic, rc.identity, 0, 10)))
		default:
			t.Fatalf("the stored-read caller kind %q has no case here: add how a caller of that kind reads", kind)
		}
	}
}

// A page is bounded by the encoded bytes of the reply as well as by max: with sources at the
// stream's source limit on one subject, among small ones and another subject's, a read of max 100
// is answered a page of fewer than 100 items within the page budget, and never an empty one while
// items remain; its cursor is its last item; and reads from each cursor return every item once, in
// stored order. The test logs the encoding and the bytes of each page.
func TestALargeItemPageStaysWithinTheByteBudgetAndContinuesInOrder(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.reader(catchuptest.CopyProject)
	budget, err := native.StoredReadPageBudgetBytes(readSourceLimit)
	if err != nil {
		t.Fatalf("the page budget: %v", err)
	}
	largest := bytes.Repeat([]byte{0xa5}, readSourceLimit)
	small := []byte(`{"small":true}`)
	var stored []uint64
	for _, data := range [][]byte{largest, largest, small, largest, small, largest, largest, small, largest} {
		rc.r.writer.Notification(betaTopic, small)
		stored = append(stored, rc.r.writer.Notification(alphaTopic, data))
	}
	var read []uint64
	cursor := uint64(0)
	for pages := 0; ; pages++ {
		if pages > len(stored) {
			t.Fatalf("the reads took more pages than the %d items, reading %v", len(stored), read)
		}
		answer := c.storedRead(readAfter(alphaTopic, rc.identity, cursor, native.StoredReadPageMaxItems))
		page := pageOf(t, "a read of large items", answer)
		encoded, err := native.EncodeStoredReadPage(page)
		if err != nil {
			t.Fatalf("encode the page: %v", err)
		}
		reply, err := listenerwire.EncodeCatchup(answer)
		if err != nil {
			t.Fatalf("encode the answer: %v", err)
		}
		t.Logf("page %d after %d: %d items %v, encoded as native.EncodeStoredReadPage writes it (JSON, each envelope in standard base64) in %d bytes, in an answer of %d bytes, under a page budget of %d bytes for a source limit of %d bytes",
			pages, cursor, len(page.Messages), seqsOf(page), len(encoded), len(reply), budget, readSourceLimit)
		if int64(len(encoded)) > budget {
			t.Errorf("the page after %d encodes to %d bytes, past the page budget of %d", cursor, len(encoded), budget)
		}
		if len(page.Messages) == 0 {
			break
		}
		if len(page.Messages) >= native.StoredReadPageMaxItems {
			t.Errorf("the page after %d holds %d items, want fewer than %d", cursor, len(page.Messages), native.StoredReadPageMaxItems)
		}
		if last := page.Messages[len(page.Messages)-1].Seq; page.NextSeq != last {
			t.Errorf("the page after %d has the cursor %d, want its last item %d", cursor, page.NextSeq, last)
		}
		read = append(read, seqsOf(page)...)
		cursor = page.NextSeq
	}
	if !slices.Equal(read, stored) {
		t.Errorf("the reads returned %v, want every item once in stored order %v", read, stored)
	}
}

type pagePassed struct {
	subject  string
	firstSeq uint64
	pass     int
	short    bool
}

// recordPagePasses is a PagePassed hook that adds each pass to passes.
func recordPagePasses(passes *recorder[pagePassed]) func(context.Context, string, uint64, int, bool) {
	return func(_ context.Context, subject string, firstSeq uint64, pass int, short bool) {
		passes.add(pagePassed{subject: subject, firstSeq: firstSeq, pass: pass, short: short})
	}
}

// passesOf is each pass passes holds of a page of subject, in order.
func passesOf(passes *recorder[pagePassed], subject string) []pagePassed {
	var of []pagePassed
	for _, passed := range passes.all() {
		if passed.subject == subject {
			of = append(of, passed)
		}
	}
	return of
}

// passOver makes the replica's forward reads of subject in ENVOY_NOTIFICATIONS on its storage
// connection pass over the item at seq, as a server whose cached lookup of that item fails passes
// over it, on each read that the leader answers with it and that over reports true for, given which
// such read it is, counting from 1: that read answers the subject's next item after seq, or no
// message where none is stored. A read of the subject's newest item answers the leader's. It returns
// how many reads it passed over the item on, and the function that puts the leader's answers back.
func (rc *readCase) passOver(subject string, seq uint64, over func(n int) bool) (*atomic.Int64, func()) {
	operator := &bus.Client{Conn: rc.r.operator}
	var reads, passed atomic.Int64
	restore := catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if err != nil || read.Stream != bus.Stream || read.Subject != subject || read.Seq == 0 || msg.Sequence != seq || !over(int(reads.Add(1))) {
			return msg, err
		}
		passed.Add(1)
		return operator.NextBySubject(testnats.Context(rc.t), bus.Stream, subject, seq+1)
	})
	return &passed, restore
}

// The double read of a page of a producer subject: the page's first pass passes over one stored
// item, once, and its second pass, from the same cursor through the first pass's last item,
// returns it. The answer holds every item of the range in sequence order, its cursor passes none,
// the page took two passes, neither short, and envoy_catchup_read_misses_total{reader="page",
// outcome="healed"} is 1. A read of a subject that holds nothing takes one pass, and its cursor
// stays at its start.
func TestAPageWhoseFirstReadPassedOverAnItemIsHealedByItsSecondRead(t *testing.T) {
	passes := &recorder[pagePassed]{}
	rc := newReadCase(t, catchup.Hooks{PagePassed: recordPagePasses(passes)})
	c := rc.reader(catchuptest.CopyProject)
	var stored []uint64
	for i := range 5 {
		rc.r.writer.Notification(betaTopic, fmt.Appendf(nil, `{"other":%d}`, i))
		stored = append(stored, rc.r.writer.Notification(alphaTopic, fmt.Appendf(nil, `{"n":%d}`, i)))
	}
	passed, restore := rc.passOver(alphaTopic, stored[2], func(n int) bool { return n == 1 })
	page := pageOf(t, "the read whose first pass passed over an item", c.storedRead(readAfter(alphaTopic, rc.identity, stored[0]-1, 10)))
	restore()
	if passed.Load() != 1 {
		t.Fatalf("the read's passes passed over %d on %d reads, want its first pass's alone", stored[2], passed.Load())
	}
	if got := seqsOf(page); !slices.Equal(got, stored) || page.NextSeq != stored[len(stored)-1] {
		t.Errorf("the read whose first pass passed over %d read %v with the cursor %d, want every item %v in order and the cursor of the last", stored[2], got, page.NextSeq, stored)
	}
	if got, want := passesOf(passes, alphaTopic), []pagePassed{{alphaTopic, stored[0], 1, false}, {alphaTopic, stored[0], 2, false}}; !slices.Equal(got, want) {
		t.Errorf("the read whose first pass passed over %d took the passes %+v, want %+v", stored[2], got, want)
	}
	if healed := readMisses(t, rc.a.service, catchup.ReadMissPage, catchup.ReadMissHealed); healed != 1 {
		t.Errorf("the healed page counts %d in %s{reader=%q,outcome=%q}, want 1", healed, catchup.ReadMissesSeries, catchup.ReadMissPage, catchup.ReadMissHealed)
	}

	empty := pageOf(t, "a read of a subject holding nothing", c.storedRead(readAfter(gammaTopic, rc.identity, stored[0], 10)))
	if len(empty.Messages) != 0 || empty.NextSeq != stored[0] {
		t.Errorf("a read of %s after %d, which holds nothing, read %v with the cursor %d, want nothing and the cursor %d", gammaTopic, stored[0], seqsOf(empty), empty.NextSeq, stored[0])
	}
	if got, want := passesOf(passes, gammaTopic), []pagePassed{{gammaTopic, stored[0] + 1, 1, false}}; !slices.Equal(got, want) {
		t.Errorf("a read of %s, which holds nothing, took the passes %+v, want %+v", gammaTopic, got, want)
	}
}

// requireFullPage reads stored, every record of subject, whose first held fill a page, as a full
// page: the page's first pass passes over the interior record stored[held/2], once, and fills its
// page with held later records. The answer is the first held records of the merged order, the
// passed-over one included, its cursor the last of them, and the next page returns the rest.
func (rc *readCase) requireFullPage(c *client, subject string, stored []uint64, held int) {
	rc.t.Helper()
	interior := stored[held/2]
	passed, restore := rc.passOver(subject, interior, func(n int) bool { return n == 1 })
	page := pageOf(rc.t, "the full page", c.storedRead(readAfter(subject, rc.identity, stored[0]-1, native.StoredReadPageMaxItems)))
	restore()
	if passed.Load() != 1 {
		rc.t.Fatalf("the read's passes passed over %d on %d reads, want its first pass's alone", interior, passed.Load())
	}
	if got := seqsOf(page); !slices.Equal(got, stored[:held]) || page.NextSeq != stored[held-1] {
		rc.t.Errorf("the full page whose first pass passed over %d read %v with the cursor %d, want the first %d of the merged order %v and the cursor of the last, %d", interior, got, page.NextSeq, held, stored[:held], stored[held-1])
	}
	next := pageOf(rc.t, "the page after the full page", c.storedRead(readAfter(subject, rc.identity, page.NextSeq, native.StoredReadPageMaxItems)))
	if got := seqsOf(next); !slices.Equal(got, stored[held:]) {
		rc.t.Errorf("the page after the cursor %d read %v, want the records the full page left, %v", page.NextSeq, got, stored[held:])
	}
}

// A producer subject holds 101 small records and the read asks for at most 100: the page's first
// pass passes over the 51st and fills its page with the 100 others. The answer is the first 100
// records in sequence order, the 51st included, its cursor the 100th, and the next page returns the
// 101st.
func TestAFullPageTakesTheFirst100OfTheMergedOrder(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.reader(catchuptest.CopyProject)
	var stored []uint64
	for i := range native.StoredReadPageMaxItems + 1 {
		stored = append(stored, rc.r.writer.Notification(betaTopic, fmt.Appendf(nil, `{"n":%d}`, i)))
	}
	rc.requireFullPage(c, betaTopic, stored, native.StoredReadPageMaxItems)
}

// The same at the encoded-byte bound: a producer subject holds four records at the stream's source
// limit, and the replica's page byte bound (catchup.PageBytesSetting) holds three of them: three
// items of the largest encoded size fit it, and four of their size do not. The page's first pass
// passes over the second and fills its page with the three others. The answer is the first three
// in sequence order, the second included, its cursor the third, and the next page returns the
// fourth.
func TestAFullPageAtTheEncodedByteBoundTakesTheLargestPrefix(t *testing.T) {
	const held = 3
	item, err := native.StoredReadItemMaxBytes(readSourceLimit)
	if err != nil {
		t.Fatalf("the largest item: %v", err)
	}
	pageBytes := native.StoredReadPageMetadataMaxBytes + held*item + held - 1
	rc := newReadCaseWith(t, replicaConfig{env: []string{fmt.Sprintf("%s=%d", catchup.PageBytesSetting, pageBytes)}})
	c := rc.reader(catchuptest.CopyProject)
	largest := bytes.Repeat([]byte{0xa5}, readSourceLimit)
	var stored []uint64
	for range held + 1 {
		stored = append(stored, rc.r.writer.Notification(alphaTopic, largest))
	}
	rc.requireFullPage(c, alphaTopic, stored, held)
}

// A second pass that does not return the first pass's last item proves nothing, and the page is
// read once more. A pass falls short where the item is passed over on both reads that the bus makes
// of it (bus.Client.NextBySubject). With the last item so passed over on the second pass alone, the
// third pass returns it: the answer holds every item, the second pass alone reports itself short, and
// envoy_catchup_read_misses_total{reader="page",outcome="healed"} rises by 1. With it passed over
// on the second and the third, the read answers unavailable with its retry and no page, both
// report themselves short, and {reader="page",outcome="persisting"} rises by 1.
func TestASecondReadThatDoesNotReachTheLastItemIsMadeOnceMore(t *testing.T) {
	passes := &recorder[pagePassed]{}
	rc := newReadCase(t, catchup.Hooks{PagePassed: recordPagePasses(passes)})
	c := rc.reader(catchuptest.CopyProject)
	var stored []uint64
	for i := range 3 {
		stored = append(stored, rc.r.writer.Notification(alphaTopic, fmt.Appendf(nil, `{"n":%d}`, i)))
	}
	first, last := stored[0], stored[len(stored)-1]
	misses := func() (healed, persisting int64) {
		return readMisses(t, rc.a.service, catchup.ReadMissPage, catchup.ReadMissHealed), readMisses(t, rc.a.service, catchup.ReadMissPage, catchup.ReadMissPersisting)
	}
	read := func(over func(n int) bool) (listenerwire.CatchupStoredReadAnswer, []pagePassed) {
		from := len(passesOf(passes, alphaTopic))
		_, restore := rc.passOver(alphaTopic, last, over)
		defer restore()
		answer := c.storedRead(readAfter(alphaTopic, rc.identity, first-1, 10))
		return answer, passesOf(passes, alphaTopic)[from:]
	}

	healed, persisting := misses()
	answer, got := read(func(n int) bool { return n == 2 || n == 3 })
	page := pageOf(t, "the read whose second pass fell short", answer)
	if seqs := seqsOf(page); !slices.Equal(seqs, stored) || page.NextSeq != last {
		t.Errorf("the read whose second pass fell short read %v with the cursor %d, want every item %v and the cursor %d", seqs, page.NextSeq, stored, last)
	}
	if want := []pagePassed{{alphaTopic, first, 1, false}, {alphaTopic, first, 2, true}, {alphaTopic, first, 3, false}}; !slices.Equal(got, want) {
		t.Errorf("the read whose second pass fell short took the passes %+v, want %+v", got, want)
	}
	if nowHealed, nowPersisting := misses(); nowHealed != healed+1 || nowPersisting != persisting {
		t.Errorf("the read whose third pass healed its second counted healed %d and persisting %d, from %d and %d, want healed 1 more", nowHealed, nowPersisting, healed, persisting)
	}

	healed, persisting = misses()
	answer, got = read(func(n int) bool { return n >= 2 && n <= 5 })
	if answer.Result != nil {
		t.Errorf("the read whose second and third passes fell short was answered the page %v, want none", seqsOf(*answer.Result))
	}
	readRefused(t, "the read whose second and third passes fell short", answer.Refusal, unavailableRead())
	if want := []pagePassed{{alphaTopic, first, 1, false}, {alphaTopic, first, 2, true}, {alphaTopic, first, 3, true}}; !slices.Equal(got, want) {
		t.Errorf("the read whose second and third passes fell short took the passes %+v, want %+v", got, want)
	}
	if nowHealed, nowPersisting := misses(); nowPersisting != persisting+1 || nowHealed != healed {
		t.Errorf("the read whose second and third passes fell short counted healed %d and persisting %d, from %d and %d, want persisting 1 more", nowHealed, nowPersisting, healed, persisting)
	}
}

// A retention or stream-identity gap is explicit: a read after a sequence below the stream's first
// message reads from it with a retention gap whose first_seq is its first item, and a read after
// the sequence just before it reports none; a since start no later than the stream's first message
// reports a retention gap, and one after it none; a read naming another stream identity reads from
// the stream's first message with a stream_replaced gap, whose first_seq on a subject holding
// nothing is the stream's last sequence and one.
func TestAnExpiredStartAndAReplacedStreamAnswerGaps(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	var stored []uint64
	for i := range 4 {
		stored = append(stored, rc.r.writer.Notification(alphaTopic, fmt.Appendf(nil, `{"n":%d}`, i)))
	}
	stream, err := rc.r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(stored[2])); err != nil {
		t.Fatalf("remove the messages of %s before %d: %v", bus.Stream, stored[2], err)
	}
	kept := stored[2:]
	c := rc.reader(catchuptest.CopyProject)
	type want struct {
		seqs []uint64
		gap  *native.CatchupGap
	}
	check := func(what string, request listenerwire.CatchupStoredReadRequest, w want) {
		t.Helper()
		page := pageOf(t, what, c.storedRead(request))
		if got := seqsOf(page); !slices.Equal(got, w.seqs) || (page.Gap == nil) != (w.gap == nil) || (page.Gap != nil && *page.Gap != *w.gap) {
			t.Errorf("%s read %v with gap %+v, want %v with gap %+v", what, got, page.Gap, w.seqs, w.gap)
		}
	}
	retention := &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: kept[0]}
	check("a read after a removed sequence", readAfter(alphaTopic, rc.identity, stored[0], 10), want{kept, retention})
	check("a read after the sequence before the first message", readAfter(alphaTopic, rc.identity, stored[2]-1, 10), want{kept, nil})
	check("a since start at the first message", readSince(alphaTopic, rc.storedAt(kept[0]), 10), want{kept, retention})
	check("a since start after the first message", readSince(alphaTopic, rc.storedAt(kept[1]), 10), want{kept[1:], nil})
	check("a read of another stream identity", readAfter(alphaTopic, "replaced-"+rc.identity, stored[3], 10),
		want{kept, &native.CatchupGap{Kind: native.GapKindStreamReplaced, FirstSeq: kept[0]}})
	last := rc.r.streamInfo(bus.Stream).State.LastSeq
	check("a read of another stream identity on a subject holding nothing", readAfter(gammaTopic, "replaced-"+rc.identity, stored[3], 10),
		want{nil, &native.CatchupGap{Kind: native.GapKindStreamReplaced, FirstSeq: last + 1}})
}

// A stored read reads by leader-routed message reads alone: across reads by sequence and by time,
// refused reads and a read that waits while a message is stored, the replica sends no consumer
// create, publishes nothing on the positions bucket, and ENVOY_NOTIFICATIONS gains no consumer
// beside the durable storage provisions, catchup-retirements, and envoy_session_positions no key.
func TestAStoredReadCreatesNoConsumerAndWritesNoPosition(t *testing.T) {
	waits := make(chan struct{}, 1)
	rc := newReadCase(t, catchup.Hooks{ReadWaits: func(_ context.Context, subject string) {
		if subject == alphaTopic {
			waits <- struct{}{}
		}
	}})
	c := rc.reader(catchuptest.CopyProject)
	first := rc.r.writer.Notification(alphaTopic, []byte(`{"n":1}`))
	pageOf(t, "a read by sequence", c.storedRead(readAfter(alphaTopic, rc.identity, 0, 10)))
	pageOf(t, "a read by time", c.storedRead(readSince(alphaTopic, rc.storedAt(first), 10)))
	refusedWith(t, "a refused read", c.storedRead(readAfter(native.AuthorityPassSubject, rc.identity, 0, 10)), listenerwire.CatchupRefusalRestrictedLane)
	answers := c.storedReadLater(waiting(readAfter(alphaTopic, rc.identity, first, 10), waitedMs))
	testwait.Receive(t, "the read to wait", waits)
	second := rc.r.writer.Notification(alphaTopic, []byte(`{"n":2}`))
	got := testwait.Receive(t, "the waiting read's answer", answers)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if seqs := seqsOf(pageOf(t, "the waiting read", got.answer)); !slices.Equal(seqs, []uint64{second}) {
		t.Errorf("the waiting read read %v, want %d", seqs, second)
	}
	for _, subject := range rc.a.subjects(t) {
		if strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.") || strings.HasPrefix(subject, "$JS.API.CONSUMER.DURABLE.CREATE.") {
			t.Errorf("the replica sent the consumer create %s", subject)
		}
		if strings.HasPrefix(subject, "$KV."+native.PositionsBucket+".") {
			t.Errorf("the replica published %s, a write of a position", subject)
		}
	}
	if consumers := rc.r.consumers(bus.Stream); !slices.Equal(consumers, []string{topology.CatchupRetirementsDurable}) {
		t.Errorf("%s holds the consumers %v after the reads, want only the durable storage provisions, %s", bus.Stream, consumers, topology.CatchupRetirementsDurable)
	}
	if held := rc.r.streamInfo("KV_" + native.PositionsBucket).State.Msgs; held != 0 {
		t.Errorf("%s holds %d keys after the reads, want none", native.PositionsBucket, held)
	}
}

// answeredWithin is the margin a test gives a waiting read's answer after what should wake it: far
// under the wait's 30 seconds, so a read that wakes only as its wait ends misses it, and well over
// the scheduling of a loaded runner.
const answeredWithin = 10 * time.Second

// storedSeq is the sequence ENVOY_NOTIFICATIONS stored a message a hook published at, and when the
// hook sent it, or why its store failed.
type storedSeq struct {
	seq uint64
	at  time.Time
	err error
}

// publish stores data on subject of ENVOY_NOTIFICATIONS as the operator, under ctx, the context of
// the replica's read whose hook calls it.
func (rc *readCase) publish(ctx context.Context, subject string, data []byte) storedSeq {
	at := time.Now()
	ack, err := rc.r.js.Publish(ctx, subject, data)
	if err != nil {
		return storedSeq{at: at, err: err}
	}
	return storedSeq{seq: ack.Sequence, at: at}
}

// waitedMs is the wait_ms of a waiting read whose answer a test times: long enough that a read
// answered at once is told apart from one answered as its wait ends.
const waitedMs = 4000

// A waiting read holds no subscription and reads nothing while it waits: a read whose first read
// finds a message answers it at once, before its wait could end; a read whose first read finds
// nothing answers only as its wait of waitedMs ends, with the message stored as it began its wait,
// its bound not ended; and a read of a subject that holds nothing then answers an empty page whose
// bound ended.
func TestAWaitingReadAnswersAtOnceOrAsItsWaitEnds(t *testing.T) {
	stored := make(chan storedSeq, 1)
	var rc *readCase
	rc = newReadCase(t, catchup.Hooks{
		ReadWaits: func(ctx context.Context, subject string) {
			if subject == betaTopic {
				stored <- rc.publish(ctx, betaTopic, []byte(`{"waited":1}`))
			}
		},
	})
	c := rc.reader(catchuptest.CopyProject)
	wait := time.Duration(waitedMs) * time.Millisecond

	held := rc.r.writer.Notification(alphaTopic, []byte(`{"held":1}`))
	sent := time.Now()
	page := pageOf(t, "a read whose first read finds a message", c.storedRead(waiting(readAfter(alphaTopic, rc.identity, 0, 10), waitedMs)))
	if answered := time.Since(sent); !slices.Equal(seqsOf(page), []uint64{held}) || page.BoundEnded || answered >= wait {
		t.Errorf("a read whose first read finds a message read %v with its bound ended %v, %s after its send, want %d, its bound not ended, before its wait of %s ends",
			seqsOf(page), page.BoundEnded, answered, held, wait)
	}

	sent = time.Now()
	answers := c.storedReadLater(waiting(readAfter(betaTopic, rc.identity, 0, 10), waitedMs))
	message := testwait.Receive(t, "the message stored as the read began its wait", stored)
	if message.err != nil {
		t.Fatalf("store a message as the read began its wait: %v", message.err)
	}
	got := testwait.Receive(t, "the answer of the read that waited", answers)
	answered := time.Since(sent)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if page := pageOf(t, "the read that waited", got.answer); !slices.Equal(seqsOf(page), []uint64{message.seq}) || page.BoundEnded || answered < wait {
		t.Errorf("the read that waited read %v with its bound ended %v, %s after its send, want %d, its bound not ended, no earlier than its wait of %s ends",
			seqsOf(page), page.BoundEnded, answered, message.seq, wait)
	}

	sent = time.Now()
	page = pageOf(t, "a read of a subject that holds nothing", c.storedRead(waiting(readAfter(gammaTopic, rc.identity, 0, 10), waitedMs)))
	if answered := time.Since(sent); len(page.Messages) != 0 || !page.BoundEnded || answered < wait {
		t.Errorf("a read of a subject that holds nothing read %v with its bound ended %v, %s after its send, want no message and its bound ended, no earlier than its wait of %s ends",
			seqsOf(page), page.BoundEnded, answered, wait)
	}
}

// A read whose first read of the store outlasts its wait reads the store once more before it says
// that its bound ended. The first read, which finds nothing, is held after it took the stream's last
// sequence until its wait has ended, and a message stored meanwhile is answered, the bound not
// ended. A read of no wait that finds nothing reads the store once.
func TestAReadWhoseFirstReadOutlastsItsWaitReadsOnceMore(t *testing.T) {
	stored := make(chan storedSeq, 1)
	var held atomic.Bool
	var unwaited atomic.Int64
	var rc *readCase
	rc = newReadCase(t, catchup.Hooks{PagePassed: func(ctx context.Context, subject string, _ uint64, _ int, _ bool) {
		if subject == gammaTopic {
			unwaited.Add(1)
		}
		if subject != alphaTopic || !held.CompareAndSwap(false, true) {
			return
		}
		ended := time.NewTimer(waitedMs * time.Millisecond)
		defer ended.Stop()
		stored <- rc.publish(ctx, alphaTopic, []byte(`{"crossed":1}`))
		select {
		case <-ended.C:
		case <-ctx.Done():
		}
	}})
	c := rc.reader(catchuptest.CopyProject)
	page := pageOf(t, "the read whose first read outlasts its wait", c.storedRead(waiting(readAfter(alphaTopic, rc.identity, 0, 10), waitedMs)))
	message := testwait.Receive(t, "the message stored after the first read took the stream's last sequence", stored)
	if message.err != nil {
		t.Fatalf("store a message while the first read is held: %v", message.err)
	}
	if !slices.Equal(seqsOf(page), []uint64{message.seq}) || page.BoundEnded {
		t.Errorf("the read whose first read outlasts its wait read %v with its bound ended %v, want %d, stored before the wait's end, its bound not ended", seqsOf(page), page.BoundEnded, message.seq)
	}
	page = pageOf(t, "a read of no wait", c.storedRead(readAfter(gammaTopic, rc.identity, 0, 10)))
	if len(page.Messages) != 0 || !page.BoundEnded || unwaited.Load() != 1 {
		t.Errorf("a read of no wait of a subject that holds nothing read %v with its bound ended %v in %d reads of the store, want no message and its bound ended in one", seqsOf(page), page.BoundEnded, unwaited.Load())
	}
}

// A read whose wait reaches its bound answers a page, never a refusal: request_time is at least the
// wait bound plus landing_wait (the start rule), so the read made as the wait ends and the read
// fence after it fit inside request_time. At the bounds and request_time of shortRequestTimes, in
// the defaults' order, a read of wait_ms 30000 of a subject holding nothing is answered, within
// request_time of its send, an empty page that says its bound ended. One beside it, of a subject
// given a message as its wait begins, is answered that message by the read made as its wait ends,
// its bound not ended. The two wait at once, each on a context of its own, since a replica admits
// one stored read in flight for each session context (R3).
func TestAReadWhoseWaitEndsAtTheBoundAnswersAPage(t *testing.T) {
	late := make(chan storedSeq, 1)
	var rc *readCase
	rc = newReadCaseWith(t, replicaConfig{
		configure: shortRequestTimes,
		hooks: catchup.Hooks{
			ReadWaits: func(ctx context.Context, subject string) {
				if subject == alphaTopic {
					late <- rc.publish(ctx, alphaTopic, []byte(`{"late":1}`))
				}
			},
		},
	})
	c := rc.reader(catchuptest.CopyProject)
	beside := rc.reader(otherProject)

	sent := time.Now()
	empty := beside.storedReadLater(waiting(readAfter(gammaTopic, rc.identity, 0, 10), native.StoredReadMaxWaitMs))
	given := c.storedReadLater(waiting(readAfter(alphaTopic, rc.identity, 0, 10), native.StoredReadMaxWaitMs))
	stored := testwait.UntilBeforeAnswer(t, "the message stored as the read begins its wait", "the read given a message as its wait begins", given, func() (storedSeq, bool) {
		select {
		case s := <-late:
			return s, true
		default:
			return storedSeq{}, false
		}
	})
	if stored.err != nil {
		t.Fatalf("store a message as the read begins its wait: %v", stored.err)
	}
	got := testwait.Receive(t, "the answer of the read of a subject holding nothing", empty)
	answered := time.Since(sent)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if page := pageOf(t, "the read of a subject holding nothing whose wait reached its bound", got.answer); len(page.Messages) != 0 || !page.BoundEnded || answered >= shortRequestTime {
		t.Errorf("the read of a subject holding nothing whose wait reached its bound read %v with its bound ended %v, %s after its send, want no message and its bound ended within request_time %s", seqsOf(page), page.BoundEnded, answered, shortRequestTime)
	}
	got = testwait.Receive(t, "the answer of the read given a message as its wait begins", given)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if page := pageOf(t, "the read given a message as its wait begins", got.answer); !slices.Equal(seqsOf(page), []uint64{stored.seq}) || page.BoundEnded {
		t.Errorf("the read given a message as its wait begins read %v with its bound ended %v, want %d, read as its wait ended, its bound not ended", seqsOf(page), page.BoundEnded, stored.seq)
	}
}

// A stored read fences its head on the pinned connection that read the head: where that connection
// ends after the head's read and the replica dials its replacement before the fence, the read
// answers unavailable, and the replacement carries no write of the session's read fence.
func TestAStoredReadFencesItsHeadOnTheConnectionThatReadIt(t *testing.T) {
	paused, resume := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	rc := newReadCase(t, catchup.Hooks{PagePassed: func(_ context.Context, subject string, _ uint64, pass int, _ bool) {
		if subject == alphaTopic && pass == 1 && once.CompareAndSwap(false, true) {
			close(paused)
			<-resume
		}
	}})
	c := rc.reader(catchuptest.CopyProject)
	rc.r.writer.Notification(alphaTopic, []byte(`{"n":1}`))
	original := catchup.PinnedClientForTest(rc.a.service)
	answers := c.storedReadLater(readAfter(alphaTopic, rc.identity, 0, 10))
	testwait.Receive(t, "the read to read its page after its head", paused)
	rc.a.pinned.Cut()
	testwait.Until(t, "the pinned connection the read began on to end", func() (bool, bool) {
		ended := !original.Connected()
		return ended, ended
	})
	rc.a.pinned.Restore()
	testwait.Until(t, "the replacement pinned connection", func() (*bus.Client, bool) {
		client, err := catchup.PinnedForTest(rc.a.service)
		return client, err == nil && client != original
	})
	replaced := len(rc.a.pinnedSubjects(t))
	close(resume)
	got := testwait.Receive(t, "the read's answer", answers)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if refusal := got.answer.Refusal; got.answer.Result != nil || refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil {
		t.Fatalf("the read whose pinned connection was replaced before its fence was answered %s, want unavailable with its retry interval", encoded(got.answer))
	}
	fence := fenceSubject(t, rigSession)
	if written := slices.Index(rc.a.pinnedSubjects(t)[replaced:], fence); written >= 0 {
		t.Errorf("the replacement pinned connection wrote the read fence %s of a head the ended connection read", fence)
	}
}

func TestAStoredReadThatWaitedStoresNoFenceOnceTheHubCheckRefuses(t *testing.T) {
	var refuse, once atomic.Bool
	waits, resume := make(chan struct{}), make(chan struct{})
	r := newRig(t, rigConfig{})
	sending := testnats.StartProxy(t, r.cluster.URLs()[0], testnats.ProxyRecordSubjects())
	logs := &logLines{}
	rc := &readCase{t: t, r: r, clock: &testClock{}}
	rc.a = r.start("a", 0, replicaConfig{now: rc.clock.now, logger: slog.New(slog.NewJSONHandler(logs, nil)), hubGate: refusingHubGate(t, &refuse), hooks: catchup.Hooks{
		SendingURLs: []string{sending.URL()},
		ReadWaits: func(ctx context.Context, subject string) {
			if subject == alphaTopic && once.CompareAndSwap(false, true) {
				close(waits)
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
		},
	}})
	r.cover(rc.a)
	rc.identity = r.writer.NotificationsIdentity()
	c := rc.reader(catchuptest.CopyProject)
	subject := must(native.SessionServiceSubject("read", rigSession, c.ctx))
	answers := answerHubRequest(t, c.conn, subject, encode(t, waiting(readAfter(alphaTopic, rc.identity, 0, 10), waitedMs)))
	testwait.Receive(t, "the read to begin its wait", waits)
	refuseHub(t, rc.a, &refuse)
	published := len(rc.a.pinnedSubjects(t))
	close(resume)
	requireHubUnanswered(t, rc.a, logs, subject, answers)
	if fences := countOf(rc.a.pinnedSubjects(t)[published:], fenceSubject(t, rigSession)); fences != 0 {
		t.Errorf("the read stored %d read fences after the hub check came to refuse, want none", fences)
	}
	for _, subject := range sending.TakeSubjects(t) {
		if strings.HasPrefix(subject, listenerwire.CatchupImportReplyPrefix) {
			t.Errorf("the read published a reply while the hub check refused on %s", subject)
		}
	}
}

// A stored read holds its context in flight until its answer is decided, and gives it up before that
// answer is sent, so a caller that holds the answer can read again at once. While a read waits for a
// copy, a second read of the context is refused unavailable with a retry, counted in_flight. Once the
// first has its page, and while that page waits for its send, the context is free: a second read takes
// it, and still holds it once the first has ended, so a third is refused. The read sent as the second's
// page arrives is answered. A read refused once admitted gives the context up too: while the
// refusal of a read of a restricted lane waits for its send, the context's next read is answered.
func TestAStoredReadHoldsItsContextUntilItsAnswerIsDecided(t *testing.T) {
	page, refusal := make(chan struct{}), make(chan struct{})
	releasePage, releaseRefusal := make(chan struct{}), make(chan struct{})
	hold := func(ctx context.Context, once *atomic.Bool, held, release chan struct{}) {
		if once.CompareAndSwap(true, false) {
			close(held)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	var holdPage, holdRefusal atomic.Bool
	admitted := make(chan struct{}, 8)
	rc := newReadCase(t, catchup.Hooks{
		ReadAdmitted: func(listenerwire.CatchupStoredReadKind, []int, time.Duration, uint64) { admitted <- struct{}{} },
		HandoverHeld: func(ctx context.Context, _ bus.SubjectWrite) { hold(ctx, &holdPage, page, releasePage) },
		SendHeld: func(ctx context.Context, msg bus.SubjectWrite) {
			if bytes.Contains(msg.Data, []byte(listenerwire.CatchupRefusalRestrictedLane)) {
				hold(ctx, &holdRefusal, refusal, releaseRefusal)
			}
		},
	})
	c := rc.reader(catchuptest.CopyProject)
	inFlight := func() bool { return catchup.StoredReadInFlightForTest(rc.a.service, c.sid+"."+c.ctx) }
	first := c.storedReadLater(waiting(readAfter(alphaTopic, rc.identity, 0, 10), native.StoredReadMaxWaitMs))
	testwait.Receive(t, "the first read to be admitted", admitted)
	before, _ := storedReadRefusals(t, rc.a.service, "session", "in_flight")
	requireAdmissionRefusal(t, "the context's read while its first read waits for a copy", c.storedRead(readAfter(alphaTopic, rc.identity, 0, 10)).Refusal)
	if after, _ := storedReadRefusals(t, rc.a.service, "session", "in_flight"); after != before+1 {
		t.Errorf("envoy_catchup_stored_read_refusals_total{kind=\"session\",reason=\"in_flight\"} went from %d to %d, want one more", before, after)
	}
	holdPage.Store(true)
	stored := rc.r.writer.Notification(alphaTopic, []byte(`{"stored":1}`))
	testwait.Receive(t, "the first read's page to wait for its send", page)
	if inFlight() {
		t.Error("the context is still in flight while the first read's page waits for its send")
	}
	second := c.storedReadLater(waiting(readAfter(alphaTopic, rc.identity, stored, 10), native.StoredReadMaxWaitMs))
	testwait.Receive(t, "the second read to be admitted", admitted)
	close(releasePage)
	paged := func(what string, answer listenerwire.CatchupStoredReadAnswer, want ...uint64) {
		if seqs := seqsOf(pageOf(t, what, answer)); !slices.Equal(seqs, want) {
			t.Errorf("%s paged %v, want %v", what, seqs, want)
		}
	}
	got := testwait.Receive(t, "the first read's page", first)
	if got.err != nil {
		t.Fatal(got.err)
	}
	paged("the first read", got.answer, stored)
	testwait.Until(t, "the first read's handler to return", func() (int64, bool) {
		n := catchup.HandlersRunning(rc.a.service)
		return n, n == 1
	})
	if !inFlight() {
		t.Error("the end of the first read freed the context that the second holds")
	}
	requireAdmissionRefusal(t, "the context's third read while its second waits for a copy", c.storedRead(readAfter(alphaTopic, rc.identity, 0, 10)).Refusal)
	next := rc.r.writer.Notification(alphaTopic, []byte(`{"stored":2}`))
	got = testwait.Receive(t, "the second read's page", second)
	if got.err != nil {
		t.Fatal(got.err)
	}
	paged("the second read", got.answer, next)
	paged("the read sent as the second's page arrived", c.storedRead(readAfter(alphaTopic, rc.identity, 0, 10)), stored, next)
	holdRefusal.Store(true)
	refused := c.storedReadLater(readAfter(native.AuthorityPassSubject, rc.identity, 0, 10))
	testwait.Receive(t, "the refusal of the read of a restricted lane to wait for its send", refusal)
	pageOf(t, "the context's read while the refusal waits for its send", c.storedRead(readAfter(alphaTopic, rc.identity, 0, 10)))
	close(releaseRefusal)
	got = testwait.Receive(t, "the refusal of the read of a restricted lane", refused)
	if got.err != nil {
		t.Fatal(got.err)
	}
	refusedWith(t, "the read of a restricted lane", got.answer, listenerwire.CatchupRefusalRestrictedLane)
}

// A stored read resolves the registration and writes its witness ((24d) through the stored read):
// N's stored read of a project-less topic, the first reader after the restore, resolves new40,
// writes it as the witness and answers its page. Once every record through it has expired and a
// later sync has landed, which proves the head landed by reads alone, a fresh replica's stored read
// resolves new40 from the witness and answers its page.
func TestAStoredReadResolvesTheRegistrationAndWritesItsWitness(t *testing.T) {
	r := newRig(t, rigConfig{})
	state := testWrittenResolution(t, r, "24d")
	c := state.c
	a := r.start("a", 0, replicaConfig{})
	r.cover(a)
	reader := r.client(1, c.ctx)
	first := r.writer.Notification(alphaTopic, []byte(`{"stored":1}`))
	if got := seqsOf(pageOf(t, "the first stored read after the restore", reader.storedRead(readAfter(alphaTopic, r.writer.NotificationsIdentity(), first-1, 10)))); !slices.Equal(got, []uint64{first}) {
		t.Errorf("the first stored read after the restore paged %v, want %d", got, first)
	}
	if w := r.writer.Head(c.sid, c.ctx).Value.Registration.Witness; w == nil || w.Seq != 40 || w.Stream != r.writer.RegistrationStream() {
		t.Fatalf("the first stored read left the witness %+v, want new40 under %s", w, r.writer.RegistrationStream())
	}
	state.expireThrough = r.streamInfo(bus.Stream).State.LastSeq
	state.expireRecords(t, r)
	landSync(t, r)
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.cover(r.start("b", 2, replicaConfig{}))
	later := r.writer.Notification(alphaTopic, []byte(`{"stored":2}`))
	if got := seqsOf(pageOf(t, "the fresh replica's stored read", reader.storedRead(readAfter(alphaTopic, r.writer.NotificationsIdentity(), later-1, 10)))); !slices.Equal(got, []uint64{later}) {
		t.Errorf("the fresh replica's stored read paged %v, want %d", got, later)
	}
}

func TestAStoredReadOfAHeldContextAnswersUnavailableIn10SecondsAndWritesNothing(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	revision := putContextHold(t, rc.r, c, listenerwire.CatchupContextHold{Replica: "1111111111111111", Attempt: "2222222222222222"}, 0)
	before := len(rc.a.pinnedSubjects(t))
	after := uint64(0)
	request := listenerwire.CatchupStoredReadRequest{RequestID: newRequestID(), Subject: alphaTopic, StreamID: rc.identity, AfterSeq: &after, Max: 1}
	answer := rc.r.client(1, c.ctx).storedRead(request)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != 10000 {
		t.Fatalf("held stored read answered %+v", answer)
	}
	for _, subject := range rc.a.pinnedSubjects(t)[before:] {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".") {
			t.Errorf("held stored read wrote %s", subject)
		}
	}
	if n := counter(t, rc.a.service, `envoy_catchup_unavailable_answers_total{reason="context_held"}`); n != 1 {
		t.Errorf("context_held = %d, want one", n)
	}
	subject, _ := native.ContextHoldKeySubject(c.sid, c.ctx)
	if _, err := (&bus.Client{Conn: rc.r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: subject, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"30s"}}}, "", revision); err != nil {
		t.Fatal(err)
	}
	request.RequestID = newRequestID()
	if answer := rc.r.client(1, c.ctx).storedRead(request); answer.Refusal != nil && answer.Refusal.Code == listenerwire.CatchupRefusalUnavailable {
		t.Fatalf("stored read after hold deletion answered %+v, want it served", answer)
	}
}

func TestAStoredReadServesOnlyTheCallersOwnLanes(t *testing.T) {
	rc := newReadCase(t, catchup.Hooks{})
	c := rc.reader(closingListed)
	for _, subject := range []string{
		must(native.NoticeSubject(closingListed, rigSession)), must(native.NoticeSubject("_", rigSession)),
		must(native.BrokerWakeSubject(rigSession)),
	} {
		refusedWith(t, subject, c.storedRead(readAfter(subject, rc.identity, 0, 10)), listenerwire.CatchupRefusalRestrictedLane)
	}
	rc.r.writer.AuthorityRecord("acme", "a.b.c", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "a.b.c", Projects: []string{closingListed}}}})
	rc.r.writer.PassRecord(succeeded(closingListed))
	subject := must(native.MergeStateSubject("acme", "a.b.c", "7", "ses_other"))
	rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a.b.c"))
	refusedWith(t, "another session's merge-state lane", c.storedRead(readAfter(subject, rc.identity, 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)
}

func TestAStoredReadOfItsMergeStateFormKeepsEventsByTheirRepo(t *testing.T) {
	for _, row := range []string{"private", "w_no_line", "w_lower_revision"} {
		t.Run(row, func(t *testing.T) {
			rc := newReadCase(t, catchup.Hooks{})
			cid := must(native.ContextID(rigSession, native.ProjectScopePublic, false, []string{closingListed}))
			record := rc.registration(cid, closingListed)
			record.Scope = native.ProjectScopePublic
			rc.r.writer.ContextRecord(record)
			c := rc.r.client(1, cid)
			subject := must(native.MergeStateSubject("acme", "a.b.c", "7", rigSession))
			repos := []listenerwire.CatchupAuthorityRepository{
				{Owner: "acme", Repo: "a.b.c", Projects: []string{closingListed}},
				{Owner: "acme", Repo: "a.b_c", Projects: []string{closingP}},
			}
			if row != "private" {
				repos = append(repos, listenerwire.CatchupAuthorityRepository{Owner: "acme", Repo: "a_b_c", Projects: []string{"PROJW"}})
			}
			rc.r.writer.AuthorityRecord("acme", "a.b.c", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: repos})
			rc.r.writer.AuthorityRecord("acme", "wonly", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "wonly", Projects: []string{"PROJW"}}}})
			seq := rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a.b.c"))
			rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a_b_c"))
			rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a.b_c"))
			lines := []listenerwire.CatchupPassProject{line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 1)}
			if row == "w_lower_revision" {
				rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: append(slices.Clone(lines), line("PROJW", native.ProjectVisibilityPublic, 10))})
				requireApplied(t, rc.a, rc.r.writer.ControlIdentity(), rc.r.writer.LastCopy())
				lines = append(lines, line("PROJW", native.ProjectVisibilityPublic, 9))
			} else if row == "w_no_line" {
				lines = append(lines, listenerwire.CatchupPassProject{Project: "PROJW", Outcome: listenerwire.CatchupPassFailed})
			}
			rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: lines})
			answer := c.storedRead(readAfter(subject, rc.identity, 0, 10))
			if row == "w_lower_revision" {
				if answer.Result != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil {
					t.Fatalf("lower revision answered %s, want unavailable", encoded(answer))
				}
				return
			}
			if got := seqsOf(pageOf(t, row, answer)); !slices.Equal(got, []uint64{seq}) {
				t.Fatalf("stored merge-state read gave %v, want %d alone", got, seq)
			}
			if got := githubWithheld(t, rc.a.service, "not_in_project"); got != 2 {
				t.Fatalf("stored merge-state read counted %d withholds, want 2", got)
			}
			if row == "w_no_line" {
				subject = must(native.MergeStateSubject("acme", "wonly", "9", rigSession))
				refusedWith(t, "a key listed only under unread W", c.storedRead(readAfter(subject, rc.identity, 0, 10)), listenerwire.CatchupRefusalSubjectNotVisible)
			}
		})
	}
}

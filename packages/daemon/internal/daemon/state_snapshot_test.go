package daemon

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The ids every answer of these tests carries: the daemon run, and the store its state is counted
// in, which is the store state.json's daemon block names, so the route's observed body over that
// state counts its sequence in the store part 0 names.
const (
	snapshotTestRun   = "5f0c7a3e-2b9d-4e61-8c47-1d3a9b6e2f80"
	snapshotTestStore = "7c1e9a4d-3b52-4f08-a6d1-2e9b0c5f8a37"
)

// snapshotPublish is one publish snapshotPublisher took: its topic, its dedupe key, and the
// message's own bytes.
type snapshotPublish struct {
	topic, key string
	encoded    json.RawMessage
}

// snapshotPublisher is the listener as the answer publishes through it (notify.Publisher): it
// keeps each publish it takes, in order, and refuses one whose dedupe key fail names an error for.
type snapshotPublisher struct {
	mu        sync.Mutex
	published []snapshotPublish
	fail      func(key string) error
}

func (p *snapshotPublisher) Publish(_ context.Context, topic, _ string, payload any, key string) (string, error) {
	encoded, ok := payload.(json.RawMessage)
	if !ok {
		return "", fmt.Errorf("the answer published a %T, want the message's own bytes", payload)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		if err := p.fail(key); err != nil {
			return "", err
		}
	}
	p.published = append(p.published, snapshotPublish{topic: topic, key: key, encoded: bytes.Clone(encoded)})
	return "", nil
}

func (p *snapshotPublisher) PublishKept(context.Context, string, string, any, string) (bool, error) {
	return false, errors.New("the answer keeps no message")
}

func (p *snapshotPublisher) failing(fail func(key string) error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fail = fail
}

func (p *snapshotPublisher) all() []snapshotPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]snapshotPublish(nil), p.published...)
}

// publishedSnapshot is one published message read back as Dispatch reads it, with the bytes it
// takes as the listener carries it (stateCarried).
type publishedSnapshot struct {
	Project  string `json:"project"`
	Run      string `json:"run"`
	StateID  string `json:"stateId"`
	At       string `json:"at"`
	Snapshot struct {
		RequestID string `json:"requestId"`
		Part      *int   `json:"part"`
		Parts     int    `json:"parts"`
		Bytes     int    `json:"bytes"`
		Seq       int64  `json:"seq"`
		Gzip      string `json:"gzip"`
		Error     string `json:"error"`
	} `json:"snapshot"`
	topic   string
	carried int
}

// final is whether the message ends its answer: an error, or the last body part.
func (m publishedSnapshot) final() bool {
	return m.Snapshot.Error != "" || (m.Snapshot.Part != nil && *m.Snapshot.Part >= 1 && *m.Snapshot.Part == m.Snapshot.Parts)
}

// observedRead is a read of the observed body as the answer takes it (stateSnapshots.observed):
// api.ObservedReader's, or a stand-in's.
type observedRead func(context.Context) (api.ObservedBody, error)

// snapshotRig is an answer to snapshot requests over a store of the test's own database
// (testDSN), whose stream budget's count it keeps there, publishing to a snapshotPublisher, reading
// its body through observed, on a clock the test sets.
type snapshotRig struct {
	t         *testing.T
	dsn       string
	st        *store.Store
	publisher *snapshotPublisher
	clock     *rateClock
	snapshots *stateSnapshots
}

func newSnapshotRig(t *testing.T, observed observedRead) *snapshotRig {
	t.Helper()
	r := &snapshotRig{t: t, dsn: testDSN(t), publisher: &snapshotPublisher{},
		clock: &rateClock{at: time.Date(2026, 12, 11, 21, 4, 12, 0, time.UTC)}}
	r.st = r.openStore()
	r.snapshots = r.answer(r.st, observed)
	return r
}

// openStore opens a store over the rig's database, as a daemon's boot opens its own, closed when
// the test ends.
func (r *snapshotRig) openStore() *store.Store {
	r.t.Helper()
	st, err := store.Open(context.Background(), r.dsn)
	if err != nil {
		r.t.Fatalf("open the daemon's store: %v", err)
	}
	r.t.Cleanup(st.Close)
	return st
}

// answer is a daemon's answer to snapshot requests that counts its stream budget in st and reads
// its body through observed, as serveState makes it, whose transfers end before st closes. Its
// state lane is an outbox over st that holds no state row, so no body waits for it.
func (r *snapshotRig) answer(st *store.Store, observed observedRead) *stateSnapshots {
	lane := &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION"}
	s := &stateSnapshots{
		project: "LEGION", topic: notify.StateTopic("legion"), run: snapshotTestRun, publisher: r.publisher, lane: lane.awaitStateLane, observed: observed,
		stateID: func(context.Context) (string, error) { return snapshotTestStore, nil },
		ledger:  st, now: r.clock.now, log: quietLogger(), bound: stateMessageBound, budget: stateSnapshotBudget,
	}
	r.t.Cleanup(s.wait)
	return s
}

// request is a request of the rig's project Dispatch has just published.
func (r *snapshotRig) request() intake.StateRequest {
	return intake.StateRequest{Project: "LEGION", ID: uuid.NewString(), RequestedAt: r.clock.now(), Left: subjectforms.LegionStateRequestMaxAge}
}

// messagesOf is every message published so far that answers request, in order.
func (r *snapshotRig) messagesOf(request string) []publishedSnapshot {
	r.t.Helper()
	var messages []publishedSnapshot
	for _, published := range r.publisher.all() {
		var message publishedSnapshot
		if err := json.Unmarshal(published.encoded, &message); err != nil {
			r.t.Fatalf("decode the published message %s: %v", published.encoded, err)
		}
		if message.Snapshot.RequestID != request {
			continue
		}
		message.topic, message.carried = published.topic, stateCarried(published.encoded)
		messages = append(messages, message)
	}
	return messages
}

// answered is the whole answer to request once its last message is published and its transfer
// has ended (stateSnapshots.wait), so the next request of the test finds no answer in flight.
func (r *snapshotRig) answered(s *stateSnapshots, request string) []publishedSnapshot {
	r.t.Helper()
	messages := testwait.Until(r.t, "the answer to request "+request+" to end", func() ([]publishedSnapshot, bool) {
		messages := r.messagesOf(request)
		return messages, len(messages) > 0 && messages[len(messages)-1].final()
	})
	s.wait()
	return messages
}

// spent is what the rig's project's counted parts take, as the next answer's count finds it at
// the rig's now: the parts counted after the moment at or before which a part has surely left the
// stream.
func (r *snapshotRig) spent(st *store.Store) int64 {
	r.t.Helper()
	var spent int64
	if err := st.Pool().QueryRow(context.Background(), `select coalesce(sum(bytes), 0)::bigint from state_snapshot_parts where project = $1 and published_at > $2`,
		"LEGION", r.clock.now().Add(-stateSnapshotForgetAfter)).Scan(&spent); err != nil {
		r.t.Fatalf("read the stream budget spent: %v", err)
	}
	return spent
}

// requireAccepted fails the test unless messages open with part 0 of request, from the rig's
// project, run and store, on the project's state lane.
func requireAccepted(t *testing.T, messages []publishedSnapshot, request string) {
	t.Helper()
	if len(messages) == 0 || messages[0].Snapshot.Part == nil || *messages[0].Snapshot.Part != 0 || messages[0].Snapshot.Gzip != "" || messages[0].Snapshot.Error != "" {
		t.Fatalf("the answer to %s opens with %+v, want part 0 and nothing else", request, messages)
	}
	for _, message := range messages {
		if message.topic != notify.StateTopic("legion") || message.Project != "LEGION" || message.Run != snapshotTestRun || message.StateID != snapshotTestStore {
			t.Fatalf("a message of the answer to %s went to %s from %s, run %s, store %s; want the state lane of legion, from LEGION, run %s, store %s",
				request, message.topic, message.Project, message.Run, message.StateID, snapshotTestRun, snapshotTestStore)
		}
	}
}

// bodyOf is the body the body parts of messages carry: each part's piece decoded on its own,
// joined in part order and decompressed. Each part names the same count, length and sequence,
// and every part from 1 to the count is there, in order.
func bodyOf(t *testing.T, messages []publishedSnapshot) (body []byte, size int, seq int64) {
	t.Helper()
	var compressed []byte
	parts := messages[1:]
	for i, message := range parts {
		if message.Snapshot.Part == nil || *message.Snapshot.Part != i+1 || message.Snapshot.Parts != len(parts) {
			t.Fatalf("body part %d of %d reads part %v of %d", i+1, len(parts), message.Snapshot.Part, message.Snapshot.Parts)
		}
		if message.Snapshot.Bytes != parts[0].Snapshot.Bytes || message.Snapshot.Seq != parts[0].Snapshot.Seq {
			t.Fatalf("body part %d names %d bytes at sequence %d, and part 1 %d at %d", i+1, message.Snapshot.Bytes, message.Snapshot.Seq,
				parts[0].Snapshot.Bytes, parts[0].Snapshot.Seq)
		}
		piece, err := base64.StdEncoding.DecodeString(message.Snapshot.Gzip)
		if err != nil {
			t.Fatalf("body part %d's piece does not decode on its own: %v", i+1, err)
		}
		compressed = append(compressed, piece...)
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("the joined pieces are no gzip: %v", err)
	}
	body, err = io.ReadAll(reader)
	if err != nil {
		t.Fatalf("decompress the joined pieces: %v", err)
	}
	return body, parts[0].Snapshot.Bytes, parts[0].Snapshot.Seq
}

// servingBody is a stand-in for the state route's read that answers read every time.
func servingBody(read api.ObservedBody) observedRead {
	return func(context.Context) (api.ObservedBody, error) { return read, nil }
}

// observedBody is an observed state of the rig's store at seq, carrying pad beside its daemon
// block, as the state route's read answers it.
func observedBody(t *testing.T, seq int64, pad string) api.ObservedBody {
	t.Helper()
	body, err := json.Marshal(map[string]any{"daemon": map[string]any{"project": "LEGION", "stateSeq": seq, "stateId": snapshotTestStore}, "pad": pad})
	if err != nil {
		t.Fatalf("encode an observed body: %v", err)
	}
	return api.ObservedBody{Body: append(body, '\n'), StateSeq: seq, StateID: snapshotTestStore}
}

// randomText is size bytes of random hex, which gzip shortens by about half.
func randomText(t *testing.T, size int) string {
	t.Helper()
	raw := make([]byte, size/2)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("read random bytes: %v", err)
	}
	return hex.EncodeToString(raw)
}

// fixedObservedState is a state projection that answers state every time, for the state route's
// observed view and its whole state alike, and err for the observed view where it is set
// (api.StateSource).
type fixedObservedState struct {
	state api.State
	err   error
}

func (s fixedObservedState) State(context.Context, pgx.Tx) (api.State, []supervise.Claim, error) {
	return s.state, nil, nil
}

func (s fixedObservedState) ObservedState(context.Context, pgx.Tx) (api.State, []supervise.Claim, error) {
	if s.err != nil {
		return api.State{}, nil, s.err
	}
	return s.state, nil, nil
}

func (s fixedObservedState) Record(context.Context, pgx.Tx, string, *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	return s.state, nil, nil
}

func (fixedObservedState) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

// The parts of an answer, each piece decoded on its own, joined in part order and decompressed,
// are byte for byte what the state route serves an HTTP read of the observed view at the same
// state: the answer reads the body through the route's own typed read over the same options
// (api.ObservedReader), whose encoding the route writes. Every body part names the body's length
// and its daemon.stateSeq.
func TestTheSnapshotAnswersTheRoutesObservedBody(t *testing.T) {
	t.Parallel()
	written, err := os.ReadFile(apifixture.Path("state.json"))
	if err != nil {
		t.Fatalf("read the state fixture: %v", err)
	}
	var state api.State
	if err := json.Unmarshal(written, &state); err != nil {
		t.Fatalf("decode the state fixture: %v", err)
	}
	if state.Daemon.StateSeq == nil || state.Daemon.StateID != snapshotTestStore {
		t.Fatalf("the state fixture's daemon block names sequence %v in store %q, want a sequence in %s: the test's premise", state.Daemon.StateSeq, state.Daemon.StateID, snapshotTestStore)
	}
	r := newSnapshotRig(t, nil)
	opts := api.Options{State: fixedObservedState{state: state}, StateTransactions: r.st.Pool(), Log: quietLogger()}
	handler := api.NewServer("127.0.0.1", 0, opts).Handler
	s := r.answer(r.st, api.ObservedReader(opts))

	request := r.request()
	s.Answer(t.Context(), request)
	messages := r.answered(s, request.ID)
	requireAccepted(t, messages, request.ID)
	if len(messages) < 2 || messages[len(messages)-1].Snapshot.Error != "" {
		t.Fatalf("the answer = %+v, want part 0 and the body's parts", messages)
	}
	body, size, seq := bodyOf(t, messages)

	read := httptest.NewRecorder()
	handler.ServeHTTP(read, httptest.NewRequest(http.MethodGet, "/legion/v1/state?view=observed", nil))
	if read.Code != http.StatusOK {
		t.Fatalf("an HTTP read of the observed view answered %d: %s", read.Code, read.Body)
	}
	if !bytes.Equal(body, read.Body.Bytes()) {
		line, held, carried := testgolden.FirstDifference(read.Body.Bytes(), body)
		t.Fatalf("the snapshot's body differs from the route's at line %d: the route serves %q, the snapshot carries %q", line, held, carried)
	}
	if size != len(body) || seq != *state.Daemon.StateSeq {
		t.Fatalf("the body parts name %d bytes at sequence %d, want the body's %d at its daemon.stateSeq, %d", size, seq, len(body), *state.Daemon.StateSeq)
	}
}

// The base64 of the gzip of the body is cut into the fewest parts each of whose encoding takes at
// most the part bound as the listener carries it (stateCarried): one part for a body under the
// bound, one part for a body whose one part takes exactly the bound, two for one byte past it, and
// many, each within the bound, for a body many times it. Every row's parts carry the body whole.
func TestTheSnapshotSplitsAtThePartBound(t *testing.T) {
	t.Parallel()
	r := newSnapshotRig(t, nil)
	small := observedBody(t, 7, "small")
	medium := observedBody(t, 7, randomText(t, 4096))
	// The one part the medium body takes under a bound past any part: the bound of the rows that
	// fall exactly at it and one byte past it.
	at := r.clock.now()
	compressed, err := gzipped(medium.Body)
	if err != nil {
		t.Fatalf("gzip the medium body: %v", err)
	}
	probe := &stateSnapshots{project: "LEGION", run: snapshotTestRun, bound: 1 << 30}
	whole, err := probe.bodyParts(snapshotAnswer{request: intake.StateRequest{ID: "00000000-0000-4000-8000-000000000000"}, stateID: snapshotTestStore}, at, len(medium.Body), 7, compressed)
	if err != nil || len(whole) != 1 {
		t.Fatalf("the medium body under an unbounded part = %d parts, %v; want one", len(whole), err)
	}
	exactly := stateCarried(whole[0])

	for _, row := range []struct {
		name  string
		read  api.ObservedBody
		bound int
		parts func(int) bool
	}{
		{"a body under the bound", small, stateMessageBound, func(n int) bool { return n == 1 }},
		{"a body whose one part takes exactly the bound", medium, exactly, func(n int) bool { return n == 1 }},
		{"a body one byte past the bound", medium, exactly - 1, func(n int) bool { return n == 2 }},
		{"a body many times the bound", observedBody(t, 7, randomText(t, 4*stateMessageBound)), stateMessageBound, func(n int) bool { return n >= 3 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := r.answer(r.st, servingBody(row.read))
			s.bound = row.bound
			// Every row's request carries the probe's id, so its parts' own fields take what the
			// probe's took.
			request := r.request()
			request.ID = "00000000-0000-4000-8000-000000000000"
			r.publisher = &snapshotPublisher{}
			s.publisher = r.publisher
			s.Answer(t.Context(), request)
			messages := r.answered(s, request.ID)
			requireAccepted(t, messages, request.ID)
			if !row.parts(len(messages) - 1) {
				t.Fatalf("the body of %d bytes under a bound of %d was cut into %d parts", len(row.read.Body), row.bound, len(messages)-1)
			}
			largest := 0
			for _, message := range messages[1:] {
				if message.carried > row.bound {
					t.Fatalf("a part takes %d bytes as the listener carries it, past the bound of %d", message.carried, row.bound)
				}
				largest = max(largest, message.carried)
			}
			if row.bound == exactly && len(messages) == 2 && largest != exactly {
				t.Fatalf("the one part takes %d bytes, want exactly the bound of %d: the row's premise", largest, exactly)
			}
			if body, size, seq := bodyOf(t, messages); !bytes.Equal(body, row.read.Body) || size != len(row.read.Body) || seq != 7 {
				t.Fatalf("the parts carry %d bytes (named %d) at sequence %d, want the body's %d at 7", len(body), size, seq, len(row.read.Body))
			}
		})
	}
}

// heldBody is a stand-in for the state route's read that holds each read until release is closed:
// it sends on asked, as it is entered, how many messages the publisher had taken, then answers read.
type heldBody struct {
	read      api.ObservedBody
	publisher *snapshotPublisher
	asked     chan int
	release   chan struct{}
}

func (h *heldBody) observed(ctx context.Context) (api.ObservedBody, error) {
	h.asked <- len(h.publisher.all())
	select {
	case <-h.release:
	case <-ctx.Done():
		return api.ObservedBody{}, ctx.Err()
	}
	return h.read, nil
}

// Part 0 is published before the daemon reads its state: when the read of the observed state
// begins, part 0 of the request is already published, and the body's parts follow once the read
// answers.
func TestTheSnapshotAcceptsBeforeItReads(t *testing.T) {
	t.Parallel()
	r := newSnapshotRig(t, nil)
	held := &heldBody{read: observedBody(t, 9, "accepted"), publisher: r.publisher, asked: make(chan int, 1), release: make(chan struct{})}
	s := r.answer(r.st, held.observed)
	request := r.request()
	s.Answer(t.Context(), request)
	published := testwait.Receive(t, "the read of the observed state", held.asked)
	accepted := r.messagesOf(request.ID)
	if published != 1 || len(accepted) != 1 {
		t.Fatalf("when the read began the publisher had taken %d messages, %d of them the request's, want part 0 alone", published, len(accepted))
	}
	requireAccepted(t, accepted, request.ID)
	close(held.release)
	if messages := r.answered(s, request.ID); len(messages) != 2 || messages[1].Snapshot.Part == nil || *messages[1].Snapshot.Part != 1 {
		t.Fatalf("the answer = %+v, want part 0 and the one body part after the read", messages)
	}
}

// While one answer's body is in flight, a second request is answered `busy` and nothing else, the
// first answer goes on to its body's parts, and a request after it has ended is accepted again.
func TestASecondRequestWhileOneRunsIsAnsweredBusy(t *testing.T) {
	t.Parallel()
	r := newSnapshotRig(t, nil)
	held := &heldBody{read: observedBody(t, 11, "first"), publisher: r.publisher, asked: make(chan int, 2), release: make(chan struct{})}
	s := r.answer(r.st, held.observed)
	first, second := r.request(), r.request()
	s.Answer(t.Context(), first)
	testwait.Receive(t, "the first answer's read", held.asked)
	s.Answer(t.Context(), second)
	busy := r.messagesOf(second.ID)
	if len(busy) != 1 || busy[0].Snapshot.Error != subjectforms.LegionStateSnapshotBusy || busy[0].Snapshot.Part != nil || busy[0].StateID != snapshotTestStore {
		t.Fatalf("the second request was answered %+v, want the one error %q", busy, subjectforms.LegionStateSnapshotBusy)
	}
	close(held.release)
	if messages := r.answered(s, first.ID); len(messages) != 2 || messages[1].Snapshot.Error != "" {
		t.Fatalf("the first answer = %+v, want part 0 and its body part", messages)
	}
	third := r.request()
	s.Answer(t.Context(), third)
	if messages := r.answered(s, third.ID); len(messages) != 2 || messages[1].Snapshot.Error != "" {
		t.Fatalf("the request after the first answer ended was answered %+v, want part 0 and its body part", messages)
	}
}

// laneHeldPublisher is the listener as the daemon's outbox and its answer to snapshot requests both
// publish through it (outboxPublisher, which keeps each publish it takes, in order): while held, it
// refuses every message of the state lane's rows as a listener that cannot reach the bus does, and
// takes the answer's messages.
type laneHeldPublisher struct {
	*outboxPublisher
	held atomic.Bool
}

func (p *laneHeldPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	if p.held.Load() && !strings.HasPrefix(key, "legion-state-snapshot:") {
		return "", errors.New(`publish notice to notifications.legion.legion.state: listener returned 503 Service Unavailable: {"error":"envoy: the message bus did not answer: nats: timeout"}`)
	}
	return p.outboxPublisher.Publish(ctx, topic, message, payload, key)
}

// laneRig is the daemon's answer to snapshot requests and the options its API serves its state
// from, both built by serve's own wiring (serveState) over a stateRig's outbox, whose lane runs on
// clock: the outbox and the answer publish through listener, the answer reads its body through the
// state route's typed read over the rig's database (api.ObservedReader over opts), counts its
// stream budget there, and logs as JSON into answerLog, and opts's observed view waits for the
// rig's state lane where serveState wires it (api.Options.StateLane). Its project's state lane has
// published sequence 1, and holds sequences 2 and 3, the rows held, committed in two transactions,
// sequence 2 refused once while listener is held.
type laneRig struct {
	*stateRig
	listener  *laneHeldPublisher
	clock     *heldClock
	answer    *stateSnapshots
	answerLog *syncBuffer
	opts      api.Options
	held      []int64
}

func newLaneRig(t *testing.T) *laneRig {
	t.Helper()
	r := &laneRig{stateRig: newStateRig(t), clock: &heldClock{}, answerLog: &syncBuffer{}}
	r.listener = &laneHeldPublisher{outboxPublisher: r.publisher}
	r.runner.notices, r.runner.now = r.listener, r.clock.Now
	issue := stateIssue()
	moveTo := func(at phase.Phase) stateWrite {
		return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			issue.Phase = at
			return records.PutIssue(ctx, tx, issue)
		}
	}
	r.commit(t, r.records, moveTo(phase.Admitted))
	r.drain(t)
	r.listener.held.Store(true)
	for _, at := range []phase.Phase{phase.Planning, phase.Implementing} {
		r.held = append(r.held, r.commit(t, r.records, moveTo(at))...)
	}
	r.drain(t)
	if rows := r.stateRows(t); len(rows) != 2 || rows[0].seq != 2 || rows[0].attempts != 1 || rows[1].seq != 3 {
		t.Fatalf("the state rows after the held drain = %+v, want sequence 2 refused once and sequence 3 behind it", rows)
	}
	st, opts := r.stateOptions(t, source{runtime: "tmux", admissionCap: 1, startedAt: time.Now()})
	w := &workflowRuntime{pool: r.pool, records: r.records, outbox: r.runner, consumers: &intake.Consumers{}, projectID: "legion",
		dispatchProject: "LEGION", stateRun: stateTestRun, log: slog.New(slog.NewJSONHandler(r.answerLog, nil))}
	w.serveState(&opts, st)
	r.opts = opts
	r.answer = w.snapshots
	t.Cleanup(r.answer.wait)
	return r
}

// messagesOf is every message of the answer to request the publisher took, in order, with the
// place each holds among all the publisher took.
func (r *laneRig) messagesOf(t *testing.T, request string) (messages []publishedSnapshot, places []int) {
	t.Helper()
	for place, published := range r.listener.publishes() {
		if !strings.HasPrefix(published.key, "legion-state-snapshot:"+request+":") {
			continue
		}
		var message publishedSnapshot
		if err := json.Unmarshal(published.payload.(json.RawMessage), &message); err != nil {
			t.Fatalf("decode the published message %s: %v", published.payload, err)
		}
		messages, places = append(messages, message), append(places, place)
	}
	return messages, places
}

// publishedAt is the place among all the publisher took of the state message the outbox published
// under key, -1 where it published none.
func (r *laneRig) publishedAt(key string) int {
	return slices.IndexFunc(r.listener.publishes(), func(published outboxPublish) bool { return published.key == key })
}

// observedAnswer is one answer of the state route's observed view: its status, its Retry-After
// header and its body.
type observedAnswer struct {
	status     int
	retryAfter string
	body       []byte
}

// observedRoute serves the daemon's API over the rig's options (opts), its observed view waiting
// up to bound for the rig's state lane (api.Options.ObservedLaneBound) and logging as JSON into
// log, and answers a GET of that view, which Dispatch's address read makes, as a function that may
// run on any goroutine. Each GET goes through the server's own client and gives up with the test.
func (r *laneRig) observedRoute(t *testing.T, bound time.Duration, log *syncBuffer) func() (observedAnswer, error) {
	t.Helper()
	opts := r.opts
	opts.ObservedLaneBound, opts.Log = bound, slog.New(slog.NewJSONHandler(log, nil))
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, opts).Handler)
	t.Cleanup(server.Close)
	client := server.Client()
	return func() (observedAnswer, error) {
		ctx, cancel := replyContext(t)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/legion/v1/state?view=observed", nil)
		if err != nil {
			return observedAnswer{}, err
		}
		response, err := client.Do(request)
		if err != nil {
			return observedAnswer{}, err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return observedAnswer{status: response.StatusCode, retryAfter: response.Header.Get("Retry-After"), body: body}, err
	}
}

// observedSeqOf is the `daemon.stateSeq` an observed body names, and false for a body that names
// none, a refusal's among them.
func observedSeqOf(t *testing.T, body []byte) (int64, bool) {
	t.Helper()
	var observed struct {
		Daemon *struct {
			StateSeq *int64 `json:"stateSeq"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal(body, &observed); err != nil {
		t.Fatalf("decode the observed view's answer %s: %v", body, err)
	}
	if observed.Daemon == nil || observed.Daemon.StateSeq == nil {
		return 0, false
	}
	return *observed.Daemon.StateSeq, true
}

// The answer publishes its body parts only once the state lane has published every state row at
// or below the body's sequence, `daemon.stateSeq`, so a body never reaches the stream ahead of the
// moves it covers. With the lane holding sequences 2 and 3, a request is answered part 0, and the
// answer logs that its body, at sequence 3, waits for the lane; once the lane publishes both rows
// the body parts follow them. Where the lane does not catch up within the answer's transfer bound,
// the answer is part 0 and one error naming the row the lane still holds, and no body part.
func TestTheSnapshotsBodyWaitsForTheStateLane(t *testing.T) {
	t.Parallel()
	t.Run("the lane catches up", func(t *testing.T) {
		t.Parallel()
		r := newLaneRig(t)
		request := intake.StateRequest{Project: "LEGION", ID: uuid.NewString(), RequestedAt: time.Now(), Left: subjectforms.LegionStateRequestMaxAge}
		r.answer.Answer(t.Context(), request)
		const waits = "legion state snapshot: the body waits for the state lane to publish its rows through the body's sequence"
		reading := testwait.Until(t, "the answer to wait for the state lane or to publish its body", func() (string, bool) {
			messages, _ := r.messagesOf(t, request.ID)
			if len(messages) > 1 {
				return fmt.Sprintf("the answer %+v", messages), true
			}
			return waits, len(loggedLines(t, r.answerLog.String(), waits)) > 0
		})
		if reading != waits {
			t.Fatalf("while the state lane held sequences 2 and 3 unpublished, %s went out: a body at sequence 3 ahead of the moves it covers", reading)
		}
		line := loggedLines(t, r.answerLog.String(), waits)[0]
		if line["level"] != "INFO" || line["project"] != "LEGION" || line["request"] != request.ID || line["seq"] != float64(3) || line["unpublished"] != float64(2) {
			t.Fatalf("the wait's line = %v, want INFO naming LEGION, request %s, sequence 3 and the unpublished row at 2", line, request.ID)
		}
		if messages, _ := r.messagesOf(t, request.ID); len(messages) != 1 || messages[0].Snapshot.Part == nil || *messages[0].Snapshot.Part != 0 {
			t.Fatalf("while the answer waits it has published %+v, want part 0 alone", messages)
		}

		r.listener.held.Store(false)
		r.clock.advance(time.Minute)
		r.drain(t)
		testwait.Until(t, "the answer's last body part", func() ([]publishedSnapshot, bool) {
			messages, _ := r.messagesOf(t, request.ID)
			return messages, len(messages) > 1 && messages[len(messages)-1].final()
		})
		r.answer.wait()
		messages, places := r.messagesOf(t, request.ID)
		if messages[len(messages)-1].Snapshot.Error != "" {
			t.Fatalf("the answer = %+v, want its body parts once the lane caught up", messages)
		}
		if _, _, seq := bodyOf(t, messages); seq != 3 {
			t.Fatalf("the body parts carry sequence %d, want 3", seq)
		}
		for i, id := range r.held {
			if at := r.publishedAt(record.OutboxKey(id)); at < 0 || at > places[1] {
				t.Fatalf("the state message of sequence %d went out at place %d and the first body part at %d: want the message first", i+2, at, places[1])
			}
		}
	})

	t.Run("the lane does not catch up within the bound", func(t *testing.T) {
		t.Parallel()
		r := newLaneRig(t)
		request := intake.StateRequest{Project: "LEGION", ID: uuid.NewString(), RequestedAt: time.Now(), Left: 2 * time.Second}
		r.answer.Answer(t.Context(), request)
		messages := testwait.Until(t, "the answer's last message", func() ([]publishedSnapshot, bool) {
			messages, _ := r.messagesOf(t, request.ID)
			return messages, len(messages) > 1 && messages[len(messages)-1].final()
		})
		r.answer.wait()
		if len(messages) != 2 || messages[0].Snapshot.Part == nil || *messages[0].Snapshot.Part != 0 ||
			!strings.Contains(messages[1].Snapshot.Error, "the state lane has not published state row 2, at or below sequence 3") {
			t.Fatalf("the answer = %+v, want part 0 and one error naming the unpublished row 2, with no body part", messages)
		}
		if rows := r.stateRows(t); len(rows) != 2 {
			t.Fatalf("the state rows after the answer = %+v, want sequences 2 and 3 still held", rows)
		}
	})
}

// Dispatch reads the project's address in place of a snapshot no daemon accepted, and that read
// records no body ahead of the daemon's state lane: the observed view waits for the lane to
// publish, or drop as refused, every state row at or below the body's `daemon.stateSeq` before it
// answers the body, as the snapshot answer's body waits. The daemon's outbox and its answer publish
// through one listener client, so a listener that refuses the state rows refuses part 0 too: the
// request is answered with nothing more, and Dispatch reads the address while the lane holds the
// rows the body covers.
//
// With the lane holding sequences 2 and 3 and the listener refusing every message, a request gets
// no part 0, and a GET of the observed view is no body at sequence 3: it is refused 503, with a
// Retry-After of the bound and a sentence naming row 2, once the bound has passed. Once the
// listener takes messages again and the lane publishes both rows, the same GET answers the body at
// sequence 3. A GET made while the lane still holds the rows, under a bound longer than the test,
// waits, logs that it waits, and answers the body once the lane publishes them.
func TestTheObservedViewWaitsForTheStateLane(t *testing.T) {
	t.Parallel()
	const waits = "api: the observed view waits for the state lane to publish its rows through the body's sequence"
	t.Run("the lane does not catch up within the bound", func(t *testing.T) {
		t.Parallel()
		r := newLaneRig(t)
		down := errors.New(`publish notice to notifications.legion.legion.state: listener returned 503 Service Unavailable: {"error":"envoy: the message bus did not answer: nats: timeout"}`)
		r.publisher.refuseWith(down)
		request := intake.StateRequest{Project: "LEGION", ID: uuid.NewString(), RequestedAt: time.Now(), Left: subjectforms.LegionStateRequestMaxAge}
		r.answer.Answer(t.Context(), request)
		r.answer.wait()
		const unanswered = "legion state snapshot: part 0 could not be published, so the request is answered with nothing more"
		if lines := loggedLines(t, r.answerLog.String(), unanswered); len(lines) != 1 {
			t.Fatalf("the answer logged %v, want the one line %q: the premise, a request Dispatch then reads the address for", lines, unanswered)
		}

		const bound = 2 * time.Second
		routeLog := &syncBuffer{}
		get := r.observedRoute(t, bound, routeLog)
		began := time.Now()
		refused, err := get()
		took := time.Since(began)
		if err != nil {
			t.Fatalf("GET the observed view: %v", err)
		}
		if seq, carried := observedSeqOf(t, refused.body); carried {
			t.Fatalf("while the state lane held sequences 2 and 3 unpublished, the observed view answered %d with a body at sequence %d: a body ahead of the moves it covers", refused.status, seq)
		}
		if refused.status != http.StatusServiceUnavailable || refused.retryAfter != "2" || !strings.Contains(string(refused.body), "state row 2") || took < bound {
			t.Fatalf("the observed view answered %d, Retry-After %q, %s, after %s; want 503, Retry-After 2 and a sentence naming state row 2, once the bound of %s passed",
				refused.status, refused.retryAfter, refused.body, took, bound)
		}
		if lines := loggedLines(t, routeLog.String(), waits); len(lines) != 1 || lines[0]["seq"] != float64(3) || lines[0]["unpublished"] != float64(2) {
			t.Fatalf("the route logged %v as it waited, want one line naming sequence 3 and the unpublished row 2", lines)
		}
		if rows := r.stateRows(t); len(rows) != 2 {
			t.Fatalf("the state rows after the refusal = %+v, want sequences 2 and 3 still held", rows)
		}

		r.publisher.refuseWith(nil)
		r.listener.held.Store(false)
		r.clock.advance(time.Minute)
		r.drain(t)
		answered, err := get()
		if err != nil {
			t.Fatalf("GET the observed view: %v", err)
		}
		if seq, carried := observedSeqOf(t, answered.body); answered.status != http.StatusOK || !carried || seq != 3 {
			t.Fatalf("once the lane published sequences 2 and 3 the observed view answered %d: %s; want the body at sequence 3", answered.status, answered.body)
		}
	})

	t.Run("the lane catches up within the bound", func(t *testing.T) {
		t.Parallel()
		r := newLaneRig(t)
		routeLog := &syncBuffer{}
		get := r.observedRoute(t, time.Hour, routeLog)
		type result struct {
			answer observedAnswer
			err    error
		}
		results := make(chan result, 1)
		go func() {
			answer, err := get()
			results <- result{answer, err}
		}()
		// The wait ends at the route's line or at its answer, whichever comes first, so a route that
		// answers without waiting fails here at once, not at the test binary's deadline.
		var early *result
		testwait.Until(t, "the observed view to wait for the state lane, or to answer", func() (struct{}, bool) {
			select {
			case got := <-results:
				early = &got
				return struct{}{}, true
			default:
			}
			return struct{}{}, len(loggedLines(t, routeLog.String(), waits)) > 0
		})
		if early == nil {
			select {
			case got := <-results:
				early = &got
			default:
			}
		}
		if early != nil {
			t.Fatalf("the observed view answered %d: %s while the state lane held sequences 2 and 3, want it to wait", early.answer.status, early.answer.body)
		}
		r.listener.held.Store(false)
		r.clock.advance(time.Minute)
		r.drain(t)
		answered := testwait.Receive(t, "the observed view's answer once the lane published", results)
		if answered.err != nil {
			t.Fatalf("GET the observed view: %v", answered.err)
		}
		if seq, carried := observedSeqOf(t, answered.answer.body); answered.answer.status != http.StatusOK || !carried || seq != 3 {
			t.Fatalf("the observed view answered %d: %s once the lane published, want the body at sequence 3", answered.answer.status, answered.answer.body)
		}
		for i, id := range r.held {
			if r.publishedAt(record.OutboxKey(id)) < 0 {
				t.Fatalf("the observed view answered before the state message of sequence %d went out", i+2)
			}
		}
	})
}

// switchingBody is a stand-in for the state route's read whose answer a test changes between
// requests.
type switchingBody struct {
	mu   sync.Mutex
	read observedRead
}

func (s *switchingBody) set(read observedRead) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = read
}

func (s *switchingBody) observed(ctx context.Context) (api.ObservedBody, error) {
	s.mu.Lock()
	read := s.read
	s.mu.Unlock()
	return read(ctx)
}

// failingLedger is the stream budget's count of a store whose count of an answer's parts fails
// with err.
type failingLedger struct {
	snapshotLedger
	err error
}

func (l failingLedger) ReserveStateSnapshotParts(context.Context, store.StateSnapshotParts) (store.StateSnapshotReservation, error) {
	return store.StateSnapshotReservation{}, l.err
}

// storeFault is an error as the daemon's store gives one where its connection failed: it names the
// database's host, user and name.
var storeFault = errors.New(`failed to connect to "host=db.internal.example user=legion database=legion": dial error: connect: connection refused`)

// A snapshot that fails after part 0 is answered with one error, a reason of the daemon's own that
// names the step that failed, and with no body part after the failure; the error behind the reason
// is in the daemon's log and nowhere on the state lane, which every listener user reads. The
// steps: a read of the observed state that fails, through the state route's own read
// (api.ObservedReader); a body that names no state sequence; a body counted in another store than
// part 0 named; a read of the state lane that fails; a count of the stream budget that fails; and a
// publish that fails mid-way, after which the parts that never went out are taken off the stream
// budget's count and the one whose publish failed stays on it. (The gzip is written to memory,
// where it cannot fail.)
func TestAFailedSnapshotIsAnsweredWithAFixedReasonAndLogsItsError(t *testing.T) {
	t.Parallel()
	r := newSnapshotRig(t, nil)
	routed := &switchingBody{}
	s := r.answer(r.st, routed.observed)
	logs := &syncBuffer{}
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	lane, ledger := s.lane, s.ledger
	// requireReason fails the test unless the answer to request is part 0, published body parts
	// and one error that is reason and holds no text of source, the error behind it, and unless the
	// answer's failure line names reason, the parts published and, as its error, source.
	requireReason := func(t *testing.T, messages []publishedSnapshot, request, reason, source string, published int) {
		t.Helper()
		requireAccepted(t, messages, request)
		last := messages[len(messages)-1].Snapshot.Error
		if strings.Contains(last, source) {
			t.Fatalf("the answer's error %q holds %q, the text of the error behind it, on the state lane", last, source)
		}
		if len(messages) != published+2 || last != reason {
			t.Fatalf("the answer = %+v, want part 0, %d body parts and the one error %q", messages, published, reason)
		}
		lines := slices.DeleteFunc(loggedLines(t, logs.String(), "legion state snapshot failed, and is answered with its reason"),
			func(line map[string]any) bool { return line["request"] != request })
		if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["reason"] != reason || lines[0]["parts"] != float64(published) ||
			!strings.Contains(fmt.Sprint(lines[0]["error"]), source) {
			t.Fatalf("the answer's failure lines = %v, want one WARN naming the reason %q, %d parts published and the error behind it, which holds %q", lines, reason, published, source)
		}
	}
	unreachable := api.ObservedReader(api.Options{State: fixedObservedState{err: storeFault}, StateTransactions: r.st.Pool()})
	good := servingBody(observedBody(t, 13, "good"))
	for _, row := range []struct {
		name   string
		read   observedRead
		lane   func(ctx context.Context, seq int64, waits func(unpublished int64)) error
		ledger snapshotLedger
		reason string
		source string
	}{
		{name: "the read of the observed state fails", read: unreachable, reason: "the observed state could not be read", source: "db.internal.example"},
		{name: "the body names no state sequence", read: servingBody(api.ObservedBody{Body: []byte(`{"daemon":{"stateId":"` + snapshotTestStore + `"}}` + "\n"), StateID: snapshotTestStore}),
			reason: "the observed state names no state sequence of the store part 0 named", source: "daemon.stateSeq"},
		{name: "the body is counted in another store", read: servingBody(api.ObservedBody{Body: []byte(`{"daemon":{"stateSeq":5,"stateId":"0b7d4f3e-9c1a-4e2b-8f6d-5a4c3b2a1908"}}` + "\n"),
			StateSeq: 5, StateID: "0b7d4f3e-9c1a-4e2b-8f6d-5a4c3b2a1908"}),
			reason: "the observed state names no state sequence of the store part 0 named", source: "0b7d4f3e-9c1a-4e2b-8f6d-5a4c3b2a1908"},
		{name: "the read of the state lane fails", read: good, reason: "the state lane could not be read", source: "db.internal.example",
			lane: func(context.Context, int64, func(int64)) error {
				return fmt.Errorf("read the state lane of LEGION: %w", storeFault)
			}},
		{name: "the count of the stream budget fails", read: good, reason: "the stream budget could not be counted", source: "db.internal.example",
			ledger: failingLedger{snapshotLedger: r.st, err: storeFault}},
	} {
		t.Run(row.name, func(t *testing.T) {
			routed.set(row.read)
			s.lane, s.ledger = lane, ledger
			if row.lane != nil {
				s.lane = row.lane
			}
			if row.ledger != nil {
				s.ledger = row.ledger
			}
			before := r.spent(r.st)
			request := r.request()
			s.Answer(t.Context(), request)
			requireReason(t, r.answered(s, request.ID), request.ID, row.reason, row.source, 0)
			if spent := r.spent(r.st) - before; spent != 0 {
				t.Fatalf("the failed answer counts %d bytes against the stream budget, want none: no body part went out", spent)
			}
		})
	}
	s.lane, s.ledger = lane, ledger

	t.Run("a publish fails mid-way", func(t *testing.T) {
		read := observedBody(t, 13, randomText(t, 6000))
		body := read.Body
		routed.set(servingBody(read))
		compressed, err := gzipped(body)
		if err != nil {
			t.Fatalf("gzip the body: %v", err)
		}
		// A bound that cuts the body into three parts.
		request := r.request()
		answer := snapshotAnswer{request: request, stateID: snapshotTestStore}
		whole, err := (&stateSnapshots{project: "LEGION", run: snapshotTestRun, bound: 1 << 30}).bodyParts(answer, r.clock.now(), len(body), 13, compressed)
		if err != nil {
			t.Fatalf("cut the body into one part: %v", err)
		}
		s.bound = stateCarried(whole[0])/3 + 400
		parts, err := s.bodyParts(answer, r.clock.now(), len(body), 13, compressed)
		if err != nil || len(parts) != 3 {
			t.Fatalf("the body under a bound of %d is %d parts, %v; want three: the row's premise", s.bound, len(parts), err)
		}
		refusal := errors.New(`Post "http://listener.internal.example/v1/notices": dial tcp: lookup listener.internal.example: no such host`)
		r.publisher.failing(func(key string) error {
			if strings.HasSuffix(key, ":part-2-of-3") {
				return refusal
			}
			return nil
		})
		before := r.spent(r.st)
		s.Answer(t.Context(), request)
		messages := r.answered(s, request.ID)
		requireReason(t, messages, request.ID, "part 2 of 3 could not be published", "listener.internal.example", 1)
		if messages[1].Snapshot.Part == nil || *messages[1].Snapshot.Part != 1 {
			t.Fatalf("the answer = %+v, want part 1 before the error", messages)
		}
		if spent, want := r.spent(r.st)-before, snapshotPartStored(parts[0])+snapshotPartStored(parts[1]); spent != want {
			t.Fatalf("the failed answer counts %d bytes against the stream budget, want parts 1 and 2's %d: part 3 never went out", spent, want)
		}
	})
}

// budgetRig is a rig whose answers serve one body and whose stream budget holds one answer of it
// and not two: the answer's parts take stored on the stream (snapshotPartStored).
func budgetRig(t *testing.T) (r *snapshotRig, body []byte, stored int64) {
	t.Helper()
	read := observedBody(t, 17, randomText(t, 3000))
	body = read.Body
	r = newSnapshotRig(t, servingBody(read))
	compressed, err := gzipped(body)
	if err != nil {
		t.Fatalf("gzip the body: %v", err)
	}
	parts, err := r.snapshots.bodyParts(snapshotAnswer{request: r.request(), stateID: snapshotTestStore}, r.clock.now(), len(body), 17, compressed)
	if err != nil {
		t.Fatalf("cut the body into parts: %v", err)
	}
	for _, part := range parts {
		stored += snapshotPartStored(part)
	}
	r.snapshots.budget = stored + stored/2
	return r, body, stored
}

// requireBudgetAnswer fails the test unless request was answered part 0 and the error `budget`,
// with no body part.
func requireBudgetAnswer(t *testing.T, r *snapshotRig, s *stateSnapshots, request intake.StateRequest) {
	t.Helper()
	messages := r.answered(s, request.ID)
	requireAccepted(t, messages, request.ID)
	if len(messages) != 2 || messages[1].Snapshot.Error != subjectforms.LegionStateSnapshotBudget || messages[1].Snapshot.Part != nil {
		t.Fatalf("the answer = %+v, want part 0 and the error %q, with no body part", messages, subjectforms.LegionStateSnapshotBudget)
	}
}

// requireBodyAnswer fails the test unless request was answered part 0 and parts that carry body.
func requireBodyAnswer(t *testing.T, r *snapshotRig, s *stateSnapshots, request intake.StateRequest, body []byte) {
	t.Helper()
	messages := r.answered(s, request.ID)
	requireAccepted(t, messages, request.ID)
	if len(messages) < 2 || messages[len(messages)-1].Snapshot.Error != "" {
		t.Fatalf("the answer = %+v, want part 0 and the body's parts", messages)
	}
	if got, _, _ := bodyOf(t, messages); !bytes.Equal(got, body) {
		t.Fatalf("the answer carries %d bytes, want the body's %d", len(got), len(body))
	}
}

// An answer whose parts would take the project's snapshots past what is left of the stream budget
// is the error `budget`, with no body part, and counts nothing: the first answer fits and is
// published whole, and the second, which would pass the budget beside it, is refused.
func TestAnAnswerPastTheRemainingBudgetIsTheErrorBudget(t *testing.T) {
	t.Parallel()
	r, body, stored := budgetRig(t)
	first := r.request()
	r.snapshots.Answer(t.Context(), first)
	requireBodyAnswer(t, r, r.snapshots, first, body)
	if spent := r.spent(r.st); spent != stored {
		t.Fatalf("the stream budget spent after one answer = %d, want its parts' %d", spent, stored)
	}
	second := r.request()
	r.snapshots.Answer(t.Context(), second)
	requireBudgetAnswer(t, r, r.snapshots, second)
	if spent := r.spent(r.st); spent != stored {
		t.Fatalf("the stream budget spent after the refused answer = %d, want the first answer's %d alone", spent, stored)
	}
}

// The count of the stream budget is the daemon's store's, so it survives a restart: a daemon on a
// new store over the same database finds the parts its earlier run published and refuses an
// answer they leave no room for.
func TestTheBudgetCountSurvivesARestartOfTheDaemon(t *testing.T) {
	t.Parallel()
	r, body, _ := budgetRig(t)
	first := r.request()
	r.snapshots.Answer(t.Context(), first)
	requireBodyAnswer(t, r, r.snapshots, first, body)
	r.snapshots.wait()
	r.st.Close()

	restarted := r.openStore()
	s := r.answer(restarted, r.snapshots.observed)
	s.budget = r.snapshots.budget
	second := r.request()
	s.Answer(t.Context(), second)
	requireBudgetAnswer(t, r, s, second)
}

// A part leaves the count once the stream has surely dropped it: still counted when its window,
// the stream's 72 hours, has passed by the clock but its publish could still have landed later, and
// gone once the window and the request age after the part was counted have passed, when an answer
// it left no room for is published whole.
func TestPartsOlderThanTheBudgetWindowLeaveTheCount(t *testing.T) {
	t.Parallel()
	r, body, stored := budgetRig(t)
	counted := r.clock.now()
	first := r.request()
	r.snapshots.Answer(t.Context(), first)
	requireBodyAnswer(t, r, r.snapshots, first, body)

	r.clock.set(counted.Add(stateSnapshotBudgetWindow))
	second := r.request()
	r.snapshots.Answer(t.Context(), second)
	requireBudgetAnswer(t, r, r.snapshots, second)

	r.clock.set(counted.Add(stateSnapshotBudgetWindow + subjectforms.LegionStateRequestMaxAge + time.Second))
	third := r.request()
	r.snapshots.Answer(t.Context(), third)
	requireBodyAnswer(t, r, r.snapshots, third, body)
	if spent := r.spent(r.st); spent != stored {
		t.Fatalf("the stream budget spent once the first answer's parts left = %d, want the third answer's %d alone", spent, stored)
	}
}

// stateSnapshotGolden is the daemon-api fixture of the messages of the daemon's answers, which
// packages/contracts/src/legion-api.test.ts parses through legionStateSnapshot.
type stateSnapshotGolden struct {
	Messages []json.RawMessage `json:"messages"`
}

// The messages the daemon writes — part 0, the body's parts, and an error of each kind, the two
// words the contract names (subjectforms.LegionStateSnapshotBusy and LegionStateSnapshotBudget)
// among them — are the golden state-snapshot.json, which packages/contracts/src/legion-api.test.ts
// parses through legionStateSnapshot, a schema that refuses a member it does not name at every
// level. The golden's body is gzipped with no compression, whose bytes no release of Go's deflate
// changes, and cut into two parts.
func TestTheStateSnapshotIsTheContracts(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 11, 21, 4, 12, 345678000, time.UTC)
	s := &stateSnapshots{project: "LEGION", run: snapshotTestRun, now: func() time.Time { return at }, bound: 1 << 30}
	answer := snapshotAnswer{request: intake.StateRequest{Project: "LEGION", ID: "5b0e8c1d-2f3a-4b6c-8d9e-0a1b2c3d4e5f"}, stateID: snapshotTestStore}
	body := []byte(`{"daemon":{"project":"LEGION","stateSeq":43,"stateId":"` + snapshotTestStore + `"}}` + "\n")
	var compressed bytes.Buffer
	writer, err := gzip.NewWriterLevel(&compressed, gzip.NoCompression)
	if err != nil {
		t.Fatalf("make the golden's gzip: %v", err)
	}
	if _, err := writer.Write(body); err != nil {
		t.Fatalf("gzip the golden's body: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip the golden's body: %v", err)
	}
	whole, err := s.bodyParts(answer, at, len(body), 43, compressed.Bytes())
	if err != nil {
		t.Fatalf("cut the golden's body into one part: %v", err)
	}
	s.bound = stateCarried(whole[0]) - 8
	golden := stateSnapshotGolden{}
	accepted, err := s.encode(answer, snapshotAccept{RequestID: answer.request.ID})
	if err != nil {
		t.Fatalf("encode part 0: %v", err)
	}
	golden.Messages = append(golden.Messages, accepted)
	parts, err := s.bodyParts(answer, at, len(body), 43, compressed.Bytes())
	if err != nil || len(parts) != 2 {
		t.Fatalf("the golden's body under a bound of %d is %d parts, %v; want two", s.bound, len(parts), err)
	}
	for _, part := range parts {
		golden.Messages = append(golden.Messages, part)
	}
	for _, word := range []string{subjectforms.LegionStateSnapshotBusy, subjectforms.LegionStateSnapshotBudget, "the observed state could not be read"} {
		refused, err := s.encode(answer, snapshotRefusal{RequestID: answer.request.ID, Error: word})
		if err != nil {
			t.Fatalf("encode the error %q: %v", word, err)
		}
		golden.Messages = append(golden.Messages, refused)
	}
	testgolden.Check(t, apifixture.Path("state-snapshot.json"), golden, *updateStateFixtures, "go test ./internal/daemon/ -run '^TestTheStateSnapshotIsTheContracts$' -update")
}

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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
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

// snapshotClock is a clock a test sets, which the answer reads as its now.
type snapshotClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *snapshotClock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *snapshotClock) set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// snapshotRig is an answer to snapshot requests over a store of the test's own database
// (testDSN), whose stream budget's count it keeps there, publishing to a snapshotPublisher, reading
// its body from api, on a clock the test sets.
type snapshotRig struct {
	t         *testing.T
	dsn       string
	st        *store.Store
	publisher *snapshotPublisher
	clock     *snapshotClock
	snapshots *stateSnapshots
}

func newSnapshotRig(t *testing.T, api http.Handler) *snapshotRig {
	t.Helper()
	r := &snapshotRig{t: t, dsn: testDSN(t), publisher: &snapshotPublisher{},
		clock: &snapshotClock{now: time.Date(2026, 12, 11, 21, 4, 12, 0, time.UTC)}}
	r.st = r.openStore()
	r.snapshots = r.answer(r.st, api)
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
// its body from api, as answerStateRequests makes it, whose transfers end before st closes.
func (r *snapshotRig) answer(st *store.Store, api http.Handler) *stateSnapshots {
	s := &stateSnapshots{
		project: "LEGION", topic: notify.StateTopic("legion"), run: snapshotTestRun, publisher: r.publisher, api: api,
		stateID: func(context.Context) (string, error) { return snapshotTestStore, nil },
		ledger:  st, now: r.clock.read, log: quietLogger(), bound: stateMessageBound, budget: stateSnapshotBudget,
	}
	r.t.Cleanup(s.wait)
	return s
}

// request is a request of the rig's project Dispatch has just published.
func (r *snapshotRig) request() intake.StateRequest {
	return intake.StateRequest{Project: "LEGION", ID: uuid.NewString(), RequestedAt: r.clock.read(), Left: intake.StateRequestMaxAge}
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
// the rig's now.
func (r *snapshotRig) spent(st *store.Store) int64 {
	r.t.Helper()
	spent, err := st.StateSnapshotSpent(context.Background(), "LEGION", r.clock.read().Add(-stateSnapshotForgetAfter))
	if err != nil {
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

// servingBody is a stand-in for the daemon's API that serves body to every request, as the state
// route serves its observed view.
func servingBody(body []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
}

// observedBody is an observed state of the rig's store at seq, carrying pad beside its daemon block.
func observedBody(t *testing.T, seq int64, pad string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{"daemon": map[string]any{"project": "LEGION", "stateSeq": seq, "stateId": snapshotTestStore}, "pad": pad})
	if err != nil {
		t.Fatalf("encode an observed body: %v", err)
	}
	return append(body, '\n')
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
// observed view and its whole state alike (api.StateSource).
type fixedObservedState struct {
	state api.State
}

func (s fixedObservedState) State(context.Context, pgx.Tx) (api.State, []supervise.Claim, error) {
	return s.state, nil, nil
}

func (s fixedObservedState) ObservedState(context.Context, pgx.Tx) (api.State, []supervise.Claim, error) {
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
// state: the answer reads the body through the daemon's own API handler, whose one writer writes
// both. Every body part names the body's length and its daemon.stateSeq.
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
	handler := api.NewServer("127.0.0.1", 0, api.Options{State: fixedObservedState{state: state}, StateTransactions: r.st.Pool(), Log: quietLogger()}).Handler
	s := r.answer(r.st, handler)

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
	at := r.clock.read()
	compressed, err := gzipped(medium)
	if err != nil {
		t.Fatalf("gzip the medium body: %v", err)
	}
	probe := &stateSnapshots{project: "LEGION", run: snapshotTestRun, bound: 1 << 30}
	whole, err := probe.bodyParts(snapshotAnswer{request: intake.StateRequest{ID: "00000000-0000-4000-8000-000000000000"}, stateID: snapshotTestStore}, at, len(medium), 7, compressed)
	if err != nil || len(whole) != 1 {
		t.Fatalf("the medium body under an unbounded part = %d parts, %v; want one", len(whole), err)
	}
	exactly := stateCarried(whole[0])

	for _, row := range []struct {
		name  string
		body  []byte
		bound int
		parts func(int) bool
	}{
		{"a body under the bound", small, stateMessageBound, func(n int) bool { return n == 1 }},
		{"a body whose one part takes exactly the bound", medium, exactly, func(n int) bool { return n == 1 }},
		{"a body one byte past the bound", medium, exactly - 1, func(n int) bool { return n == 2 }},
		{"a body many times the bound", observedBody(t, 7, randomText(t, 4*stateMessageBound)), stateMessageBound, func(n int) bool { return n >= 3 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := r.answer(r.st, servingBody(row.body))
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
				t.Fatalf("the body of %d bytes under a bound of %d was cut into %d parts", len(row.body), row.bound, len(messages)-1)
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
			if body, size, seq := bodyOf(t, messages); !bytes.Equal(body, row.body) || size != len(row.body) || seq != 7 {
				t.Fatalf("the parts carry %d bytes (named %d) at sequence %d, want the body's %d at 7", len(body), size, seq, len(row.body))
			}
		})
	}
}

// heldBody is a stand-in for the daemon's API that holds each read until release is closed: it
// sends on asked, as it is entered, how many messages the publisher had taken, then serves body.
type heldBody struct {
	body      []byte
	publisher *snapshotPublisher
	asked     chan int
	release   chan struct{}
}

func (h *heldBody) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.asked <- len(h.publisher.all())
	select {
	case <-h.release:
	case <-r.Context().Done():
		http.Error(w, r.Context().Err().Error(), http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write(h.body)
}

// Part 0 is published before the daemon reads its state: when the read reaches the daemon's API,
// part 0 of the request is already published, and the body's parts follow once the read answers.
func TestTheSnapshotAcceptsBeforeItReads(t *testing.T) {
	t.Parallel()
	r := newSnapshotRig(t, nil)
	held := &heldBody{body: observedBody(t, 9, "accepted"), publisher: r.publisher, asked: make(chan int, 1), release: make(chan struct{})}
	s := r.answer(r.st, held)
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
	held := &heldBody{body: observedBody(t, 11, "first"), publisher: r.publisher, asked: make(chan int, 2), release: make(chan struct{})}
	s := r.answer(r.st, held)
	first, second := r.request(), r.request()
	s.Answer(t.Context(), first)
	testwait.Receive(t, "the first answer's read", held.asked)
	s.Answer(t.Context(), second)
	busy := r.messagesOf(second.ID)
	if len(busy) != 1 || busy[0].Snapshot.Error != stateSnapshotBusy || busy[0].Snapshot.Part != nil || busy[0].StateID != snapshotTestStore {
		t.Fatalf("the second request was answered %+v, want the one error %q", busy, stateSnapshotBusy)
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

// switchingBody is a stand-in for the daemon's API whose answer a test changes between requests.
type switchingBody struct {
	mu      sync.Mutex
	handler http.Handler
}

func (s *switchingBody) set(handler http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handler = handler
}

func (s *switchingBody) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	handler := s.handler
	s.mu.Unlock()
	handler.ServeHTTP(w, r)
}

// A snapshot that fails after part 0 is answered with one error that names its reason, and with no
// body part after the failure: a read of the state route that answers other than 200, a body that
// names no state sequence, a body counted in another store than part 0 named, and a publish that
// fails mid-way, after which the parts that never went out are taken off the stream budget's count
// and the one whose publish failed stays on it. (The gzip is written to memory, where it cannot
// fail.)
func TestAFailedSnapshotIsAnsweredWithItsReason(t *testing.T) {
	t.Parallel()
	r := newSnapshotRig(t, nil)
	routed := &switchingBody{}
	s := r.answer(r.st, routed)
	for _, row := range []struct {
		name   string
		serve  http.Handler
		reason string
	}{
		{"the state route answers 500", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"error":"the store is unreachable"}`, http.StatusInternalServerError)
		}), "500"},
		{"the body names no state sequence", servingBody([]byte(`{"daemon":{"stateId":"` + snapshotTestStore + `"}}` + "\n")), "stateSeq"},
		{"the body is counted in another store", servingBody([]byte(`{"daemon":{"stateSeq":5,"stateId":"0b7d4f3e-9c1a-4e2b-8f6d-5a4c3b2a1908"}}` + "\n")), "0b7d4f3e-9c1a-4e2b-8f6d-5a4c3b2a1908"},
	} {
		t.Run(row.name, func(t *testing.T) {
			routed.set(row.serve)
			request := r.request()
			s.Answer(t.Context(), request)
			messages := r.answered(s, request.ID)
			requireAccepted(t, messages, request.ID)
			if len(messages) != 2 || messages[1].Snapshot.Error == "" || messages[1].Snapshot.Error == stateSnapshotBusy ||
				messages[1].Snapshot.Error == stateSnapshotBudgetSpent || !strings.Contains(messages[1].Snapshot.Error, row.reason) {
				t.Fatalf("the answer = %+v, want part 0 and one error naming %q", messages, row.reason)
			}
		})
	}

	t.Run("a publish fails mid-way", func(t *testing.T) {
		body := observedBody(t, 13, randomText(t, 6000))
		routed.set(servingBody(body))
		compressed, err := gzipped(body)
		if err != nil {
			t.Fatalf("gzip the body: %v", err)
		}
		// A bound that cuts the body into three parts.
		request := r.request()
		answer := snapshotAnswer{request: request, stateID: snapshotTestStore}
		whole, err := (&stateSnapshots{project: "LEGION", run: snapshotTestRun, bound: 1 << 30}).bodyParts(answer, r.clock.read(), len(body), 13, compressed)
		if err != nil {
			t.Fatalf("cut the body into one part: %v", err)
		}
		s.bound = stateCarried(whole[0])/3 + 400
		parts, err := s.bodyParts(answer, r.clock.read(), len(body), 13, compressed)
		if err != nil || len(parts) != 3 {
			t.Fatalf("the body under a bound of %d is %d parts, %v; want three: the row's premise", s.bound, len(parts), err)
		}
		refusal := errors.New("the listener refused part 2")
		r.publisher.failing(func(key string) error {
			if strings.HasSuffix(key, ":part-2-of-3") {
				return refusal
			}
			return nil
		})
		before := r.spent(r.st)
		s.Answer(t.Context(), request)
		messages := r.answered(s, request.ID)
		requireAccepted(t, messages, request.ID)
		if len(messages) != 3 || messages[1].Snapshot.Part == nil || *messages[1].Snapshot.Part != 1 || !strings.Contains(messages[2].Snapshot.Error, refusal.Error()) {
			t.Fatalf("the answer = %+v, want part 0, part 1 and one error naming %q", messages, refusal)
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
	body = observedBody(t, 17, randomText(t, 3000))
	r = newSnapshotRig(t, servingBody(body))
	compressed, err := gzipped(body)
	if err != nil {
		t.Fatalf("gzip the body: %v", err)
	}
	parts, err := r.snapshots.bodyParts(snapshotAnswer{request: r.request(), stateID: snapshotTestStore}, r.clock.read(), len(body), 17, compressed)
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
	if len(messages) != 2 || messages[1].Snapshot.Error != stateSnapshotBudgetSpent || messages[1].Snapshot.Part != nil {
		t.Fatalf("the answer = %+v, want part 0 and the error %q, with no body part", messages, stateSnapshotBudgetSpent)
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
	s := r.answer(restarted, servingBody(body))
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
	counted := r.clock.read()
	first := r.request()
	r.snapshots.Answer(t.Context(), first)
	requireBodyAnswer(t, r, r.snapshots, first, body)

	r.clock.set(counted.Add(stateSnapshotBudgetWindow))
	second := r.request()
	r.snapshots.Answer(t.Context(), second)
	requireBudgetAnswer(t, r, r.snapshots, second)

	r.clock.set(counted.Add(stateSnapshotBudgetWindow + intake.StateRequestMaxAge + time.Second))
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

// The daemon's copies of the snapshot's error words and its messages' names are the contract's:
// the words are fixtures/legion-state-snapshot.json's, which gen-go.ts writes from
// LEGION_STATE_SNAPSHOT_BUSY and LEGION_STATE_SNAPSHOT_BUDGET, and the messages the daemon writes —
// part 0, the body's parts, and an error of each kind — are the golden state-snapshot.json, which
// packages/contracts/src/legion-api.test.ts parses through legionStateSnapshot, a schema that
// refuses a member it does not name at every level. The golden's body is gzipped with no
// compression, whose bytes no release of Go's deflate changes, and cut into two parts.
func TestTheStateSnapshotIsTheContracts(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "legion-state-snapshot.json"))
	if err != nil {
		t.Fatalf("read the snapshot fixture: %v", err)
	}
	var fixture struct {
		Errors struct {
			Busy   string `json:"busy"`
			Budget string `json:"budget"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the snapshot fixture: %v", err)
	}
	if fixture.Errors.Busy != stateSnapshotBusy || fixture.Errors.Budget != stateSnapshotBudgetSpent {
		t.Fatalf("the snapshot fixture's errors are busy %q and budget %q, want the daemon's %q and %q",
			fixture.Errors.Busy, fixture.Errors.Budget, stateSnapshotBusy, stateSnapshotBudgetSpent)
	}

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
	for _, word := range []string{stateSnapshotBusy, stateSnapshotBudgetSpent, "the state route answered 500 Internal Server Error: the store is unreachable"} {
		refused, err := s.encode(answer, snapshotRefusal{RequestID: answer.request.ID, Error: word})
		if err != nil {
			t.Fatalf("encode the error %q: %v", word, err)
		}
		golden.Messages = append(golden.Messages, refused)
	}
	testgolden.Check(t, apifixture.Path("state-snapshot.json"), golden, *updateStateFixtures, "go test ./internal/daemon/ -run '^TestTheStateSnapshotIsTheContracts$' -update")
}

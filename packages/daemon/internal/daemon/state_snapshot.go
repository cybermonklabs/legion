package daemon

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// This file answers Dispatch's snapshot requests (intake.StateRequests): the daemon publishes its
// whole observed state, the body of `GET /legion/v1/state?view=observed`, gzipped and in parts, on
// its project's state lane beside its state events (legionStateSnapshot,
// packages/contracts/src/legion-api.ts). It publishes nothing on the lane but its state events
// unless a request reached it. The two errors the contract names are
// subjectforms.LegionStateSnapshotBusy and LegionStateSnapshotBudget; every other error an answer
// ends with is the reason it failed, in words.

// stateSnapshotBudget is the stream budget: the most bytes of snapshot body parts the daemon puts
// on the notification stream for its project in any stateSnapshotBudgetWindow, the stream's own
// message age, so that no rate of requests makes the snapshots fill the stream, which refuses
// every new message once it is full. The daemon alone publishes the parts, so it alone holds the
// bound, and Dispatch only reads the error that answers in place of a body past it. Both numbers
// are the daemon's own: no other package enforces them.
const (
	stateSnapshotBudget       int64 = 128 << 20
	stateSnapshotBudgetWindow       = 72 * time.Hour
)

// stateSnapshotForgetAfter is how long after a part is counted it leaves the count: the budget's
// window, from the moment the stream stored the part. A part is counted just before its publish
// (store.Store.ReserveStateSnapshotParts), and every body part's publish ends before its request
// is the request age old (subjectforms.LegionStateRequestMaxAge), the most a publish can store the
// part after it was counted, so the count holds each part until the stream has surely dropped it.
const stateSnapshotForgetAfter = stateSnapshotBudgetWindow + subjectforms.LegionStateRequestMaxAge

// snapshotPartStoredAllowance bounds what the stream keeps of one part beside its payload: the
// listener's envelope around the payload's text (stateCarried counts that text exactly) — its
// event, source and trace ids, three UUIDs, its topic, its dedupe key and summary, which this file
// writes, a few dozen bytes each, its issue time and its keys — the Nats-Msg-Id header that carries
// the dedupe key, the subject, and the stream's own record of the message (its sequence, time,
// lengths and hash, 34 bytes in nats-server's file store). Together they take under 1 KiB; four
// make the allowance an upper bound with room.
const snapshotPartStoredAllowance = 4096

// snapshotPartStored is the most a part whose encoding is encoded takes on the notification
// stream, the size the stream budget counts it at: its payload's text as the listener's envelope
// carries it (stateCarried, the measure of stateMessageBound) and snapshotPartStoredAllowance for
// everything the stream keeps beside it. It is an upper bound of the stored size, never short of
// it, so the count of the parts never passes what the stream holds of them by being low.
func snapshotPartStored(encoded []byte) int64 {
	return int64(stateCarried(encoded) + snapshotPartStoredAllowance)
}

// observedStateTarget is what the answer reads its body with: the state route's observed view,
// which Dispatch's HTTP read asks for, with no contract header, so the route serves this daemon's
// own body (shaping.go's contractsFor) through its one writer (writeAnswerFrom).
const observedStateTarget = "/legion/v1/state?view=observed"

// snapshotReadErrorBound bounds how much of a refusal of the state route an error names.
const snapshotReadErrorBound = 512

// stateSnapshotMessage is one message of an answer, legionStateSnapshot: Project is the Dispatch
// project key, Run the id of the daemon run that answers, StateID the store the run counts its
// state's sequences in, as a state message carries them (stateMessage), At when the daemon wrote
// the message (stateAtLayout), and Snapshot part 0 (snapshotAccept), a body part (snapshotBodyPart)
// or an error (snapshotRefusal). It carries no firstSeq, seq or events, so a Dispatch of a release
// before the snapshot refuses it at decode and keeps its cursor.
type stateSnapshotMessage struct {
	Project  string `json:"project"`
	Run      string `json:"run"`
	StateID  string `json:"stateId"`
	At       string `json:"at"`
	Snapshot any    `json:"snapshot"`
}

// snapshotAccept is part 0, which accepts the request before the daemon reads its state.
type snapshotAccept struct {
	RequestID string `json:"requestId"`
	Part      int    `json:"part"`
}

// snapshotBodyPart is one of parts 1 to Parts: Gzip is the standard base64 of one piece of the
// gzip of the observed body, cut at a multiple of 4 characters so that it decodes on its own; Bytes
// is the body's length before compression and Seq its `daemon.stateSeq`, alike on every part.
type snapshotBodyPart struct {
	RequestID string `json:"requestId"`
	Part      int    `json:"part"`
	Parts     int    `json:"parts"`
	Bytes     int    `json:"bytes"`
	Seq       int64  `json:"seq"`
	Gzip      string `json:"gzip"`
}

// snapshotRefusal is the error that ends an answer: alone, where the daemon answers busy
// (subjectforms.LegionStateSnapshotBusy); after part 0, where the body parts would pass the stream
// budget (LegionStateSnapshotBudget) or the answer failed before its first body part; and after the
// body parts already published, where a publish fails part-way. Every error but those two words is
// the reason the answer failed.
type snapshotRefusal struct {
	RequestID string `json:"requestId"`
	Error     string `json:"error"`
}

// snapshotLedger is the stream budget's count as the store keeps it (store.Store): the parts of
// an answer are counted before the first is published, and those that never went out are taken
// off again.
type snapshotLedger interface {
	ReserveStateSnapshotParts(ctx context.Context, parts store.StateSnapshotParts) (store.StateSnapshotReservation, error)
	ForgetStateSnapshotParts(ctx context.Context, project, request string, after int) error
}

// stateSnapshots is the daemon's answer to Dispatch's snapshot requests (intake.StateRequests):
// project is the Dispatch project key, topic the project's state lane (notify.StateTopic), run the
// daemon run's id, publisher the listener publisher the outbox publishes the state events through,
// lane the wait for the outbox's state lane to publish every state row at or below a sequence
// (outbox.awaitStateLane), api the daemon's own API handler, stateID the read of the store the
// state's sequences are counted in, ledger the stream budget's count, now the daemon's clock, bound
// the most one part's payload may take as the listener carries it (stateMessageBound), and budget
// the stream budget (stateSnapshotBudget); a test sets the last two smaller. inFlight is whether an
// answer's body is being read or published, one at a time; transfers holds those that run.
type stateSnapshots struct {
	project   string
	topic     string
	run       string
	publisher notify.Publisher
	lane      func(ctx context.Context, seq int64, waits func(unpublished int64)) error
	api       http.Handler
	stateID   func(context.Context) (string, error)
	ledger    snapshotLedger
	now       func() time.Time
	log       *slog.Logger
	bound     int
	budget    int64

	inFlight  atomic.Bool
	transfers sync.WaitGroup
}

// stateSnapshotTransfer is how long Dispatch waits from part 0 for the last part of an answer, its
// transfer bound: the request age less the accept bound (subjectforms.LegionStateRequestMaxAge,
// LegionStateSnapshotAccept). Dispatch's wait starts once part 0 reaches it, after the daemon's
// publish of it returned, so a transfer that ends this long after that return publishes no body
// part once Dispatch has given the answer up.
const stateSnapshotTransfer = subjectforms.LegionStateRequestMaxAge - subjectforms.LegionStateSnapshotAccept

// answerStateRequests makes the answer to Dispatch's snapshot requests over api, the handler of
// the daemon's own API server, and the stream budget's count in ledger, and names it to the
// consumers, whose run hands it each request (intake.Consumers.AnswerStateRequests). serve calls it
// once the server is built and before run starts the consumers; the outbox's publisher is attach's
// and the run's id the boot's, both set by then.
func (w *workflowRuntime) answerStateRequests(api http.Handler, ledger snapshotLedger) {
	if w.consumers == nil || w.outbox == nil {
		return
	}
	w.snapshots = &stateSnapshots{
		project: w.dispatchProject, topic: notify.StateTopic(w.projectID), run: w.stateRun,
		publisher: w.outbox.notices, lane: w.outbox.awaitStateLane, api: api, stateID: w.stateStoreID, ledger: ledger, now: w.clockNow, log: w.log,
		bound: stateMessageBound, budget: stateSnapshotBudget,
	}
	w.consumers.AnswerStateRequests(w.snapshots)
}

// stateStoreID is the id of the store the project's state sequences are counted in
// (record.StatePublication.StateID), the state route's `daemon.stateId`, read in a read-only
// transaction of its own; "" while the project has no state row.
func (w *workflowRuntime) stateStoreID(ctx context.Context) (string, error) {
	return store.ReadOnly(ctx, w.pool, "read the store id of the state of "+w.dispatchProject, func(ctx context.Context, tx pgx.Tx) (string, error) {
		published, err := w.records.StatePublication(ctx, tx, w.dispatchProject)
		return published.StateID, err
	})
}

// snapshotAnswer is one request being answered and the store id part 0 named, which every later
// message of the answer names too.
type snapshotAnswer struct {
	request intake.StateRequest
	stateID string
}

// Answer answers request at once, within the time Dispatch still waits for it (request.Left): it
// reads the store id every message names; while another answer's body is in flight it publishes
// the error subjectforms.LegionStateSnapshotBusy; otherwise it publishes part 0 and hands the rest
// of the answer to a transfer of its own beside the request durable's loop (transfer), so the loop
// acknowledges the request and takes the next while the body is read and published. The transfer
// ends at the earlier of the request's end and Dispatch's transfer bound from part 0
// (stateSnapshotTransfer). A request whose store id cannot be read, or whose part 0 cannot be
// published, is logged and answered with nothing more: Dispatch finds no part 0 within its accept
// bound.
func (s *stateSnapshots) Answer(ctx context.Context, request intake.StateRequest) {
	until := time.Now().Add(request.Left)
	accepting, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	stateID, err := s.stateID(accepting)
	if err == nil && stateID == "" {
		err = errors.New("the project's state counter holds no store id")
	}
	if err != nil {
		s.log.Warn("legion state snapshot: the request is not answered: the daemon cannot read the store its state is counted in, which every part names",
			"project", s.project, "request", request.ID, "error", err)
		return
	}
	answer := snapshotAnswer{request: request, stateID: stateID}
	if !s.inFlight.CompareAndSwap(false, true) {
		if err := s.refuse(accepting, answer, subjectforms.LegionStateSnapshotBusy); err != nil {
			s.log.Warn("legion state snapshot: the request came while another answer runs, and its busy answer could not be published",
				"project", s.project, "request", request.ID, "error", err)
			return
		}
		s.log.Info("legion state snapshot: the request is answered busy: another answer runs", "project", s.project, "request", request.ID, "parts", 0, "bytes", 0)
		return
	}
	accepted, err := s.encode(answer, snapshotAccept{RequestID: request.ID})
	if err == nil {
		err = s.publish(accepting, answer, "part 0", accepted)
	}
	if err != nil {
		s.inFlight.Store(false)
		s.log.Warn("legion state snapshot: part 0 could not be published, so the request is answered with nothing more",
			"project", s.project, "request", request.ID, "error", err)
		return
	}
	ends := time.Now().Add(stateSnapshotTransfer)
	if until.Before(ends) {
		ends = until
	}
	transferring := store.ForConcurrentWorker(ctx)
	s.transfers.Go(func() {
		defer s.inFlight.Store(false)
		ctx, cancel := context.WithDeadline(transferring, ends)
		defer cancel()
		s.transfer(ctx, answer)
	})
}

// wait returns once every transfer Answer started has ended.
func (s *stateSnapshots) wait() {
	s.transfers.Wait()
}

// transfer reads the observed body through the daemon's own API handler (observedBody), waits
// for the state lane to publish every state row at or below the body's sequence (lane), gzips it,
// cuts the base64 of the gzip into parts under bound (bodyParts), counts the parts against the
// stream budget before it publishes any (snapshotLedger.ReserveStateSnapshotParts), and publishes
// them in order. The wait keeps the body off the stream until every move it covers is there:
// Dispatch records the body at its `daemon.stateSeq`, and a state message the lane published
// after it would come at or below that sequence and carry no change. Where the parts do not fit
// what is left of the budget it publishes the error subjectforms.LegionStateSnapshotBudget and no
// body part. Any other failure — a read the route did not answer 200, a body that names no state
// sequence or another store, a lane that has not caught up by the transfer's end, a gzip that
// fails, a count the store refused, a publish that failed — is answered with its reason (fail); a
// publish that failed takes the parts after the failed one off the count, since they never went
// out, and keeps the failed one counted, since the stream may have stored it. The answer's lines
// name the project, the request, the parts and the bytes: at info for an answer published whole,
// at warn otherwise; a body that waits for the lane is logged at info as it starts to wait.
func (s *stateSnapshots) transfer(ctx context.Context, answer snapshotAnswer) {
	body, err := s.observedBody(ctx)
	if err != nil {
		s.fail(ctx, answer, 0, err)
		return
	}
	seq, err := observedSeq(body, answer.stateID)
	if err != nil {
		s.fail(ctx, answer, 0, err)
		return
	}
	if err := s.lane(ctx, seq, func(unpublished int64) {
		s.log.Info("legion state snapshot: the body waits for the state lane to publish its rows through the body's sequence",
			"project", s.project, "request", answer.request.ID, "seq", seq, "unpublished", unpublished)
	}); err != nil {
		s.fail(ctx, answer, 0, err)
		return
	}
	compressed, err := gzipped(body)
	if err != nil {
		s.fail(ctx, answer, 0, fmt.Errorf("gzip the observed state: %w", err))
		return
	}
	at := s.now()
	parts, err := s.bodyParts(answer, at, len(body), seq, compressed)
	if err != nil {
		s.fail(ctx, answer, 0, err)
		return
	}
	stored := make([]int64, len(parts))
	var total int64
	for i, part := range parts {
		stored[i] = snapshotPartStored(part)
		total += stored[i]
	}
	reservation, err := s.ledger.ReserveStateSnapshotParts(ctx, store.StateSnapshotParts{
		Project: s.project, Request: answer.request.ID, Stored: stored, At: at,
		ForgetAtOrBefore: at.Add(-stateSnapshotForgetAfter), Budget: s.budget,
	})
	if err != nil {
		s.fail(ctx, answer, 0, err)
		return
	}
	if !reservation.Reserved {
		err := s.refuse(ctx, answer, subjectforms.LegionStateSnapshotBudget)
		s.log.Warn("legion state snapshot: the request is answered budget, with no body part: its parts would take the project's snapshots past their stream budget",
			"project", s.project, "request", answer.request.ID, "parts", len(parts), "bytes", len(body), "stored", total,
			"spent", reservation.Spent, "budget", s.budget, "window", stateSnapshotBudgetWindow.String(), "answered", err == nil, "error", err)
		return
	}
	for i, part := range parts {
		if err := s.publish(ctx, answer, "part "+strconv.Itoa(i+1)+" of "+strconv.Itoa(len(parts)), part); err != nil {
			forgetting, cancel := settleContext(ctx)
			if forgetErr := s.ledger.ForgetStateSnapshotParts(forgetting, s.project, answer.request.ID, i+1); forgetErr != nil {
				s.log.Warn("legion state snapshot: the parts of a stopped answer that never went out stay counted against the stream budget",
					"project", s.project, "request", answer.request.ID, "after", i+1, "error", forgetErr)
			}
			cancel()
			s.fail(ctx, answer, i, fmt.Errorf("publish part %d of %d: %w", i+1, len(parts), err))
			return
		}
	}
	s.log.Info("legion state snapshot answered", "project", s.project, "request", answer.request.ID, "parts", len(parts), "bytes", len(body),
		"gzipBytes", len(compressed), "stored", total, "seq", seq, "spent", reservation.Spent+total, "budget", s.budget)
}

// fail answers the request with the reason cause gives, once published body parts of its answer
// went out, and logs it at warn with the request and that count.
func (s *stateSnapshots) fail(ctx context.Context, answer snapshotAnswer, published int, cause error) {
	reason := cause.Error()
	err := s.refuse(ctx, answer, reason)
	s.log.Warn("legion state snapshot failed, and is answered with its reason", "project", s.project, "request", answer.request.ID,
		"parts", published, "reason", reason, "answered", err == nil, "error", err)
}

// refuse publishes the error word as the request's answer (snapshotRefusal). An error ends the
// answer however it ended, the transfer's end and the daemon's stop included, so where ctx has
// ended the publish runs on a bounded context of its own (settleContext).
func (s *stateSnapshots) refuse(ctx context.Context, answer snapshotAnswer, word string) error {
	encoded, err := s.encode(answer, snapshotRefusal{RequestID: answer.request.ID, Error: word})
	if err != nil {
		return err
	}
	publishing, cancel := settleContext(ctx)
	defer cancel()
	return s.publish(publishing, answer, "error", encoded)
}

// encode is the message of answer that carries snapshot, written now.
func (s *stateSnapshots) encode(answer snapshotAnswer, snapshot any) ([]byte, error) {
	return s.encodeAt(answer, s.now(), snapshot)
}

// encodeAt is the message of answer that carries snapshot, written at at.
func (s *stateSnapshots) encodeAt(answer snapshotAnswer, at time.Time, snapshot any) ([]byte, error) {
	encoded, err := json.Marshal(stateSnapshotMessage{Project: s.project, Run: s.run, StateID: answer.stateID,
		At: at.UTC().Format(stateAtLayout), Snapshot: snapshot})
	if err != nil {
		return nil, fmt.Errorf("encode a state snapshot message: %w", err)
	}
	return encoded, nil
}

// publish puts encoded, one message of answer, on the state lane through the listener, as the
// payload's own bytes, under a dedupe key that names the request and which message of it this is,
// so a message published again is one the stream already holds.
func (s *stateSnapshots) publish(ctx context.Context, answer snapshotAnswer, which string, encoded []byte) error {
	summary := s.project + " state snapshot " + answer.request.ID + " " + which
	key := "legion-state-snapshot:" + answer.request.ID + ":" + strings.ReplaceAll(which, " ", "-")
	_, err := s.publisher.Publish(ctx, s.topic, summary, json.RawMessage(encoded), key)
	return err
}

// observedBody is the body the daemon's own API handler serves the observed view of the state
// with (observedStateTarget), read in process: the bytes the route's one writer wrote, which an
// HTTP read of the same state reads. An answer other than 200 is an error naming its status and
// the start of its body.
func (s *stateSnapshots) observedBody(ctx context.Context) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, observedStateTarget, nil)
	if err != nil {
		return nil, fmt.Errorf("make the read of the observed state: %w", err)
	}
	read := &snapshotRead{header: http.Header{}}
	s.api.ServeHTTP(read, request)
	if read.status != http.StatusOK {
		said := read.body.Bytes()
		return nil, fmt.Errorf("the state route answered %d %s: %s", read.status, http.StatusText(read.status),
			strings.TrimSpace(string(said[:min(len(said), snapshotReadErrorBound)])))
	}
	return read.body.Bytes(), nil
}

// snapshotRead is the answer of the daemon's own API handler to the observed read, held in memory:
// its status, 200 where the handler wrote a body and no status, and its body.
type snapshotRead struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *snapshotRead) Header() http.Header { return r.header }

func (r *snapshotRead) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *snapshotRead) Write(written []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(written)
}

// observedSeq is the state sequence the observed body names (`daemon.stateSeq`), which every body
// part carries: every state event at or below it is in the body. A body that names none above 0, or
// that counts it in another store than stateID, the one part 0 named, is refused: its sequence
// would place the snapshot against the wrong events.
func observedSeq(body []byte, stateID string) (int64, error) {
	var observed struct {
		Daemon struct {
			StateSeq *int64 `json:"stateSeq"`
			StateID  string `json:"stateId"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal(body, &observed); err != nil {
		return 0, fmt.Errorf("decode the observed state: %w", err)
	}
	if seq := observed.Daemon.StateSeq; seq == nil || *seq <= 0 {
		return 0, errors.New("the observed state names no state sequence above 0 (daemon.stateSeq)")
	}
	if observed.Daemon.StateID != stateID {
		return 0, fmt.Errorf("the observed state counts its sequence in store %q, not in store %q, which part 0 named", observed.Daemon.StateID, stateID)
	}
	return *observed.Daemon.StateSeq, nil
}

// gzipped is body gzipped at the default level.
func gzipped(body []byte) ([]byte, error) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(body); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

// bodyParts is the body parts of answer, each written at at, which carry compressed, the gzip of a
// body of size bytes whose state sequence is seq: the fewest parts each of whose encoding takes at
// most bound as the listener carries it (stateCarried, the measure of the state events' messages).
// For a count of parts, each part's room is bound less what its own fields take with the count's
// own number as both part and parts, the largest a part of that count writes, cut to a multiple of
// 4 characters so each piece decodes on its own; the count is the first whose room holds the whole
// base64 text, which gives that many non-empty pieces, since a larger count leaves no more room
// for each. A bound its fields alone fill is refused.
func (s *stateSnapshots) bodyParts(answer snapshotAnswer, at time.Time, size int, seq int64, compressed []byte) ([][]byte, error) {
	text := base64.StdEncoding.EncodeToString(compressed)
	part := func(number, parts int, piece string) ([]byte, error) {
		return s.encodeAt(answer, at, snapshotBodyPart{RequestID: answer.request.ID, Part: number, Parts: parts, Bytes: size, Seq: seq, Gzip: piece})
	}
	for parts := 1; ; parts++ {
		fields, err := part(parts, parts, "")
		if err != nil {
			return nil, err
		}
		room := s.bound - stateCarried(fields)
		room -= room % 4
		if room <= 0 {
			return nil, fmt.Errorf("a body part's own fields take %d bytes of the part bound's %d", stateCarried(fields), s.bound)
		}
		if room*parts < len(text) {
			continue
		}
		written := make([][]byte, 0, parts)
		for number := 1; number <= parts; number++ {
			encoded, err := part(number, parts, text[(number-1)*room:min(number*room, len(text))])
			if err != nil {
				return nil, err
			}
			written = append(written, encoded)
		}
		return written, nil
	}
}

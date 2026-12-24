package claudebridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// HeldReason is why the bridge holds a person's Send, as Dispatch's held routes name it
// (packages/envoy/internal/dispatch/api/delivery_held.go). HeldNone clears a hold.
type HeldReason string

const (
	HeldNone            HeldReason = ""
	HeldRecordUnsaved   HeldReason = "record_unsaved"
	HeldBehindUndecided HeldReason = "behind_undecided"
	// HeldUndecidedInput is the hold of the input Claude Code has not decided itself, apart from
	// the Sends that wait behind it.
	HeldUndecidedInput HeldReason = "undecided_input"
	// HeldAwaitingTake is the hold of a Send that waits behind no undecided input and no unsaved
	// record: one that waited behind an input whose take is now durable, or that went past an input
	// undecided at its pass bound, and so waits in the bridge's own queue, behind a running turn
	// at most; a line of a client that takes no receipts, from the queue or its handover until
	// its take is durable and a sync covers its row (holdUnmarked, awaitRow); and a marked Send
	// whose durable take waits for its row's sync (awaitTake). It replaces the attempt's stale
	// HeldBehindUndecided, and no session count counts it.
	HeldAwaitingTake HeldReason = "awaiting_take"
	// HeldOutputUnsaved and HeldOutputAndMessages are valid only for the session's count: output
	// alone, and output while deliveries are held too.
	HeldOutputUnsaved     HeldReason = "output_unsaved"
	HeldOutputAndMessages HeldReason = "output_and_messages"
)

// HeldAttempt is one Dispatch delivery attempt: the message and the attempt's number.
type HeldAttempt struct {
	MessageID string
	Attempt   int
}

// HeldReporter is the bridge as the one writer of held state to Dispatch: each attempt's hold and
// the session's held count. Every method returns at once and nothing it sends changes the
// bridge's loop, its answers, its journal or what it writes to Claude Code: a report decides
// nothing about a delivery, and Dispatch writes only held_reason and held_at for it.
//
// Reports of one attempt, and of the session's count, go out one at a time in the order they
// were asked for, and a report asked for while an earlier one is in flight replaces any report
// still waiting behind it, so the newest state is always the last one sent. A report Dispatch
// gives no answer to, or refuses for a cause that can pass (heldAgain), waits to be made again
// once readBackoff has passed on the clock, until Dispatch takes it, a newer state replaces it,
// or Close; only a refusal by which it can never be taken is Dispatch's last word on it. The
// bridge clears an attempt hold only after its positive take is durable. Other settlements
// retire the bridge's local count; Dispatch clears their attempt holds in its settlement
// transaction. A session count of zero clears no attempt hold. After restart the bridge reports
// its journal's state.
//
// It is also the bridge's one reader of Dispatch's record of a Send's withdrawal (Withdrawal),
// and its one writer, with the same credential, of the error replies that claude-envoy 7.3.0 to
// 10.0.6, whose lines carry no take_receipts mark, leave unposted: the reply for a Send the bridge
// withdrew that Dispatch never heard of (WithdrawalReply), the reply for a Send the bridge gave up
// (GivenUpReply), and the cannot-tell reply for a Send the first-start rule refused
// (CannotTellReply).
type HeldReporter interface {
	Attempt(a HeldAttempt, reason HeldReason)
	Session(count int, reason HeldReason)
	Message(message string, reason HeldReason)
	Withdrawal(message, envelope string) <-chan WithdrawalRead
	WithdrawalReply(message, reason string) <-chan WithdrawalReplied
	GivenUpReply(message, drop string) <-chan WithdrawalReplied
	CannotTellReply(message string) <-chan WithdrawalReplied
	Close(bound <-chan time.Time)
}

// WithdrawalRead is what Withdrawal read: Withdrawn where Dispatch's record shows the attempt
// withdrawn, Body the message's body in that record, whole, "" where it gives none (a deleted
// message), Unreached where that record shows the attempt never reached Claude Code by Dispatch's
// account (heldThread.unreached), and Err where the record could not be read, which says nothing
// either way.
type WithdrawalRead struct {
	Withdrawn bool
	Body      string
	Unreached bool
	Err       error
}

// WithdrawalReplied is what WithdrawalReply or GivenUpReply did: Attempt is the attempt it posted
// the reply on, 0 where Dispatch's record left none to post it on, and Err why the record could not
// be read or Dispatch did not take the post, which says nothing of what Dispatch holds.
type WithdrawalReplied struct {
	Attempt int
	Err     error
}

// HeldReporterConfig is where held reports go: Dispatch, the bridge's own Claude Code session
// they are made as, the client that carries the session's credential, the bridge's log and its
// clock (Config.Clock; nil is the wall clock).
type HeldReporterConfig struct {
	DispatchURL string
	SessionID   string
	HTTP        *http.Client
	Log         *log.Logger
	Clock       Clock
}

const heldReportTimeout = 15 * time.Second

const heldCloseTimeout = 3 * time.Second

var heldCloseTimeoutBound = heldCloseTimeout

func init() {
	programbound.Register(&heldCloseTimeoutBound)
}

var (
	errHeldReportTimeout = fmt.Errorf("no answer from Dispatch within the report's bound of %s", heldReportTimeout)
	errHeldAnswerTooLong = errors.New("Dispatch's answer is longer than the bridge reads of it")
)

// NewHeldReporter is the reporter cfg describes, or a nil one, whose every method does nothing,
// where cfg names no Dispatch, no session or no client: cmd/legion's claudeBridgeHeldClient has
// logged why.
func NewHeldReporter(cfg HeldReporterConfig) HeldReporter {
	base := strings.TrimRight(cfg.DispatchURL, "/")
	if base == "" || cfg.SessionID == "" || cfg.HTTP == nil {
		return (*heldReports)(nil)
	}
	logger, clock := cfg.Log, cfg.Clock
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	if clock == nil {
		clock = wallClock{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	sessionCtx, cancelSession := context.WithCancel(context.Background())
	r := &heldReports{
		base: base, session: cfg.SessionID, client: cfg.HTTP, log: logger, clock: clock, ctx: ctx, cancel: cancel,
		sessionCtx: sessionCtx, cancelSession: cancelSession,
		chains: map[heldKey]*heldSend{}, messages: map[string]*heldMessage{}, logged: map[string]bool{},
	}
	r.idle = sync.NewCond(&r.mu)
	return r
}

type heldReports struct {
	base, session string
	client        *http.Client
	log           *log.Logger
	clock         Clock
	ctx           context.Context
	cancel        context.CancelFunc
	sessionCtx    context.Context
	cancelSession context.CancelFunc

	mu       sync.Mutex
	idle     *sync.Cond
	closed   bool
	running  int
	chains   map[heldKey]*heldSend
	messages map[string]*heldMessage
	logged   map[string]bool
}

type heldKey struct {
	attempt HeldAttempt
	session bool
}

type heldSend struct {
	route, what, kind string
	body              any
}

type heldMessage struct {
	want    HeldReason
	reading bool
	attempt *HeldAttempt
}

type heldActor struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

type heldAttemptBody struct {
	Actor  heldActor  `json:"actor"`
	Held   bool       `json:"held"`
	Reason HeldReason `json:"reason,omitempty"`
}

type heldSessionBody struct {
	Actor  heldActor  `json:"actor"`
	Count  int        `json:"count"`
	Reason HeldReason `json:"reason,omitempty"`
}

type heldReplyBody struct {
	Actor   heldActor `json:"actor"`
	Attempt int       `json:"attempt"`
	Error   string    `json:"error"`
	Reason  string    `json:"reason,omitempty"`
}

func (reason HeldReason) sessionOnly() bool {
	return reason == HeldOutputUnsaved || reason == HeldOutputAndMessages
}

func (r *heldReports) Attempt(a HeldAttempt, reason HeldReason) {
	if r == nil || reason.sessionOnly() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.attemptLocked(a, reason)
	}
}

func (r *heldReports) Session(count int, reason HeldReason) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.queueLocked(heldKey{session: true}, heldSend{
		route: "/api/v2/agents/" + url.PathEscape(r.session) + "/held-reports",
		what:  "this session's held count", kind: "session",
		body: heldSessionBody{Actor: r.actor(), Count: count, Reason: reason},
	})
}

func (r *heldReports) Message(message string, reason HeldReason) {
	if r == nil || reason.sessionOnly() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	held := r.messages[message]
	if held == nil {
		held = &heldMessage{}
		r.messages[message] = held
	}
	held.want = reason
	switch {
	case held.attempt != nil:
		r.attemptLocked(*held.attempt, reason)
		if reason == HeldNone {
			delete(r.messages, message)
		}
	case !held.reading:
		held.reading = true
		r.running++
		go r.resolve(message)
	}
}

var (
	errNoHeldDispatch = errors.New("this pane names no Dispatch to read")
	errHeldClosed     = errors.New("the bridge's reader of Dispatch is closed")
)

func (r *heldReports) Withdrawal(message, envelope string) <-chan WithdrawalRead {
	answer := make(chan WithdrawalRead, 1)
	if r == nil {
		answer <- WithdrawalRead{Err: errNoHeldDispatch}
		return answer
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		answer <- WithdrawalRead{Err: errHeldClosed}
		return answer
	}
	r.running++
	go func() {
		defer r.done()
		thread, _, err := r.readThread(message, "withdrawal")
		if err != nil {
			answer <- WithdrawalRead{Err: err}
			return
		}
		m := thread.message(message)
		read := WithdrawalRead{Unreached: thread.unreached(message, r.session, envelope)}
		if m != nil {
			read.Body = m.Body
			for _, d := range m.Deliveries {
				if d.withdrawnHere(r.session, envelope) {
					read.Withdrawn = true
				}
			}
		}
		answer <- read
	}()
	return answer
}

func (r *heldReports) WithdrawalReply(message, reason string) <-chan WithdrawalReplied {
	return r.reply(message, withdrawalReply(reason), "", "the withdrawal")
}

func (r *heldReports) GivenUpReply(message, drop string) <-chan WithdrawalReplied {
	return r.reply(message, givenUpReplies[drop], "", "the give-up")
}

func (r *heldReports) CannotTellReply(message string) <-chan WithdrawalReplied {
	return r.reply(message, cannotTellReply, replyReasonTranscriptUnread, "the cannot-tell reply")
}

func (r *heldReports) reply(message, text, reason, what string) <-chan WithdrawalReplied {
	answer := make(chan WithdrawalReplied, 1)
	if r == nil {
		answer <- WithdrawalReplied{Err: errNoHeldDispatch}
		return answer
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		answer <- WithdrawalReplied{Err: errHeldClosed}
		return answer
	}
	r.running++
	go func() {
		defer r.done()
		answer <- r.postReply(message, text, reason, what)
	}()
	return answer
}

func (r *heldReports) postReply(message, text, reason, what string) WithdrawalReplied {
	deliveries, _, err := r.readDeliveries(message, "reply")
	if err != nil {
		return WithdrawalReplied{Err: err}
	}
	var open []heldDelivery
	for _, d := range deliveries {
		switch {
		case d.SessionID != r.session:
		case d.withdrawn():
			return WithdrawalReplied{}
		case d.holds(r.session):
			open = append(open, d)
		}
	}
	if len(open) != 1 {
		r.logOnce("reply", fmt.Sprintf("open %d", min(len(open), 2)),
			"message %s has %d attempts this session accepted and nothing settled, so no reply of %s is posted", message, len(open), what)
		return WithdrawalReplied{}
	}
	if reason != "" && open[0].ReplyReason != nil {
		return WithdrawalReplied{}
	}
	body, _ := json.Marshal(heldReplyBody{Actor: r.actor(), Attempt: open[0].Attempt, Error: text, Reason: reason})
	status, answer, err := r.call(r.ctx, http.MethodPost, r.base+"/api/v1/messages/"+url.PathEscape(message)+"/reply", body, 0)
	switch {
	case err != nil:
		r.logOnce("reply", failureKind(err), "could not post %s of message %s to Dispatch: %v", what, message, err)
		return WithdrawalReplied{Err: err}
	case status/100 != 2:
		r.logOnce("reply", refusalKind(status, answer), "Dispatch refused %s of message %s: %d %s", what, message, status, strings.TrimSpace(string(answer)))
		return WithdrawalReplied{Err: fmt.Errorf("Dispatch refused the reply to message %s: %d", message, status)}
	}
	return WithdrawalReplied{Attempt: open[0].Attempt}
}

func (r *heldReports) Close(bound <-chan time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.closed = true
		r.cancel()
		if _, sending := r.chains[heldKey{session: true}]; sending {
			r.mu.Unlock()
			r.awaitSession(bound)
			r.mu.Lock()
		}
		r.cancelSession()
	}
	for r.running > 0 {
		r.idle.Wait()
	}
}

func (r *heldReports) awaitSession(bound <-chan time.Time) {
	sent := make(chan struct{})
	go func() {
		r.mu.Lock()
		for {
			if _, sending := r.chains[heldKey{session: true}]; !sending {
				break
			}
			r.idle.Wait()
		}
		r.mu.Unlock()
		close(sent)
	}()
	select {
	case <-sent:
	case <-bound:
	}
}

func (r *heldReports) actor() heldActor { return heldActor{ID: r.session, Kind: "session"} }

func (r *heldReports) attemptLocked(a HeldAttempt, reason HeldReason) {
	r.queueLocked(heldKey{attempt: a}, heldSend{
		route: "/api/v2/messages/" + url.PathEscape(a.MessageID) + "/deliveries/" + strconv.Itoa(a.Attempt) + "/held-reports",
		what:  fmt.Sprintf("the held state of attempt %d of message %s", a.Attempt, a.MessageID), kind: "attempt",
		body: heldAttemptBody{Actor: r.actor(), Held: reason != HeldNone, Reason: reason},
	})
}

func (r *heldReports) queueLocked(key heldKey, send heldSend) {
	if _, running := r.chains[key]; running {
		r.chains[key] = &send
		return
	}
	r.chains[key] = &send
	r.running++
	go r.drain(key)
}

func (r *heldReports) drain(key heldKey) {
	ctx := r.ctx
	if key.session {
		ctx = r.sessionCtx
	}
	for failed := 0; ; {
		r.mu.Lock()
		next := r.chains[key]
		if next == nil || ctx.Err() != nil {
			delete(r.chains, key)
			r.doneLocked()
			r.mu.Unlock()
			return
		}
		r.chains[key] = nil
		r.mu.Unlock()
		if !r.post(ctx, *next) {
			failed = 0
			continue
		}
		failed++
		r.mu.Lock()
		if r.chains[key] == nil {
			r.chains[key] = next
		}
		cut := r.ctx.Done()
		if key.session && r.closed {
			cut = r.sessionCtx.Done()
		}
		r.mu.Unlock()
		if ctx.Err() != nil {
			continue
		}
		select {
		case <-r.clock.After(readBackoff(failed)):
		case <-cut:
		}
	}
}

func (r *heldReports) doneLocked() {
	r.running--
	r.idle.Broadcast()
}

func (r *heldReports) done() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.doneLocked()
}

func (r *heldReports) resolve(message string) {
	defer r.done()
	var deliveries []heldDelivery
	var err error
	for failed := 1; ; failed++ {
		var again bool
		if deliveries, again, err = r.readDeliveries(message, "message"); !again {
			break
		}
		select {
		case <-r.clock.After(readBackoff(failed)):
		case <-r.ctx.Done():
			return
		}
	}
	read := err == nil
	r.mu.Lock()
	held := r.messages[message]
	if r.closed || held == nil {
		r.mu.Unlock()
		return
	}
	want := held.want
	var found []HeldAttempt
	for _, d := range deliveries {
		if want != HeldNone && d.holds(r.session) || want == HeldNone && d.heldHere(r.session) {
			found = append(found, HeldAttempt{MessageID: message, Attempt: d.Attempt})
		}
	}
	held.reading = false
	if len(found) == 1 {
		r.attemptLocked(found[0], want)
	}
	if len(found) == 1 && want != HeldNone {
		held.attempt = &found[0]
	} else {
		delete(r.messages, message)
	}
	r.mu.Unlock()
	switch {
	case !read || len(found) == 1:
	case want != HeldNone:
		r.logOnce("message", fmt.Sprintf("holds %d", min(len(found), 2)),
			"message %s has %d attempts this session accepted and nothing settled, so its hold is reported in the session's held count alone", message, len(found))
	default:
		r.logOnce("message", fmt.Sprintf("clears %d", min(len(found), 2)),
			"message %s has %d attempts this session accepted that Dispatch shows held, so no attempt's hold is cleared", message, len(found))
	}
}

func (r *heldReports) post(ctx context.Context, send heldSend) bool {
	body, _ := json.Marshal(send.body)
	status, answer, err := r.call(ctx, http.MethodPost, r.base+send.route, body, 0)
	again := heldAgain(status, answer, err)
	then := ""
	if again {
		then = "; it is sent again"
	}
	switch {
	case err != nil:
		r.logOnce(send.kind, failureKind(err), "could not report %s to Dispatch: %v%s", send.what, err, then)
	case status/100 != 2:
		r.logOnce(send.kind, refusalKind(status, answer), "Dispatch refused %s: %d %s%s", send.what, status, strings.TrimSpace(string(answer)), then)
	}
	return again
}

func heldAgain(status int, answer []byte, err error) bool {
	switch {
	case err != nil:
		return !errors.Is(err, errHeldAnswerTooLong)
	case status/100 == 2, status == http.StatusForbidden:
		return false
	}
	return refusalCode(answer) != codeMessageNotFound
}

const codeMessageNotFound = "MESSAGE_NOT_FOUND"

const (
	deliveryPending     = "pending"
	deliverySent        = "sent"
	deliveryQueued      = "queued"
	deliveryFailed      = "failed"
	writeReceiptPending = "pending"
)

type heldThread struct {
	heldThreadMessage
	Replies []heldThreadMessage `json:"replies"`
}

type heldThreadMessage struct {
	ID     string `json:"id"`
	Author struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"author"`
	Body       string         `json:"body"`
	Deliveries []heldDelivery `json:"deliveries"`
}

type heldDelivery struct {
	Attempt               int     `json:"attempt"`
	SessionID             string  `json:"session_id"`
	EnvelopeID            *string `json:"envelope_id"`
	State                 string  `json:"state"`
	Error                 *string `json:"error"`
	CreatedAt             *string `json:"created_at"`
	AcceptedAt            *string `json:"accepted_at"`
	ReplyID               *string `json:"reply_id"`
	ReplyReason           *string `json:"reply_reason"`
	WithdrawnAt           *string `json:"withdrawn_at"`
	WriteReceipt          *string `json:"write_receipt"`
	WriteReceiptExpiredAt *string `json:"write_receipt_expired_at"`
	HeldReason            *string `json:"held_reason"`
}

func (t heldThread) message(id string) *heldThreadMessage {
	if t.ID == id {
		return &t.heldThreadMessage
	}
	for i := range t.Replies {
		if t.Replies[i].ID == id {
			return &t.Replies[i]
		}
	}
	return nil
}

func (t heldThread) unreached(message, session, envelope string) bool {
	m := t.message(message)
	if m == nil || m.Author.Kind != "user" {
		return false
	}
	i := slices.IndexFunc(m.Deliveries, func(d heldDelivery) bool {
		return d.SessionID == session && d.EnvelopeID != nil && *d.EnvelopeID == envelope
	})
	if i < 0 {
		return false
	}
	d := m.Deliveries[i]
	if d.AcceptedAt == nil || d.WriteReceipt != nil || d.withdrawn() || d.ReplyReason != nil || d.State == deliveryFailed || d.CreatedAt == nil {
		return false
	}
	if opened, err := time.Parse(time.RFC3339Nano, *d.CreatedAt); err != nil || time.Since(opened) > deliveryDuplicateWindow {
		return false
	}
	if d.ReplyID == nil {
		return true
	}
	reply := t.message(*d.ReplyID)
	return reply != nil && reply.Author.Kind == "session" && reply.Author.ID == session && reply.Body == movedAcceptedSendReply
}

func (d heldDelivery) holds(session string) bool {
	switch d.State {
	case deliveryPending, deliverySent, deliveryQueued:
	default:
		return false
	}
	return d.SessionID == session && d.Attempt >= 1 && d.AcceptedAt != nil && d.ReplyID == nil && d.WithdrawnAt == nil &&
		(d.WriteReceipt == nil || *d.WriteReceipt == writeReceiptPending)
}

func (d heldDelivery) heldHere(session string) bool {
	return d.SessionID == session && d.Attempt >= 1 && d.AcceptedAt != nil && d.HeldReason != nil
}

const legacyWithdrawalRefusal = "Claude Code did not run this message: the Legion bridge withdrew it"

func withdrawalReply(reason string) string {
	return "Claude Code did not run this message: the Legion bridge withdrew it (" + reason + "). Send it again to run it."
}

var givenUpReplies = map[string]string{
	droppedByHook:        "Claude Code did not run this message: a hook in the session blocked it. Send it again to run it.",
	droppedAtPromptCheck: "Claude Code did not run this message: it refused it before the turn began. Send it again to run it.",
}

const replyReasonTranscriptUnread = "transcript_unread"

const cannotTellReply = "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice."

func (d heldDelivery) withdrawnHere(session, envelope string) bool {
	return d.SessionID == session && d.EnvelopeID != nil && *d.EnvelopeID == envelope && d.withdrawn()
}

func (d heldDelivery) withdrawn() bool {
	return d.WithdrawnAt != nil || d.State == deliveryFailed && d.WriteReceiptExpiredAt == nil && d.Error != nil &&
		strings.HasPrefix(*d.Error, legacyWithdrawalRefusal)
}

func (r *heldReports) readDeliveries(message, route string) ([]heldDelivery, bool, error) {
	thread, again, err := r.readThread(message, route)
	if err != nil {
		return nil, again, err
	}
	if m := thread.message(message); m != nil {
		return m.Deliveries, false, nil
	}
	return nil, false, nil
}

func (r *heldReports) readThread(message, route string) (heldThread, bool, error) {
	target := r.base + "/api/v2/messages/" + url.PathEscape(message) + "?session=" + url.QueryEscape(r.session)
	status, answer, err := r.call(r.ctx, http.MethodGet, target, nil, heldThreadBytes)
	switch {
	case err != nil:
		r.logOnce(route, failureKind(err), "could not read Dispatch's record of message %s: %v", message, err)
		return heldThread{}, heldAgain(status, nil, err), err
	case status/100 != 2:
		r.logOnce(route, refusalKind(status, answer), "Dispatch refused the read of message %s: %d %s", message, status, strings.TrimSpace(string(answer)))
		return heldThread{}, heldAgain(status, answer, nil), fmt.Errorf("Dispatch refused the read of message %s: %d", message, status)
	}
	var thread heldThread
	if err := json.Unmarshal(answer, &thread); err != nil {
		r.logOnce(route, "decode", "could not read Dispatch's answer for message %s: %v", message, err)
		return heldThread{}, false, fmt.Errorf("read Dispatch's answer for message %s: %w", message, err)
	}
	return thread, false, nil
}

const heldThreadBytes = 4 << 20

func (r *heldReports) call(parent context.Context, method, target string, body []byte, taken int64) (int, []byte, error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	go func() {
		select {
		case <-r.clock.After(heldReportTimeout):
			cancel(errHeldReportTimeout)
		case <-ctx.Done():
		}
	}()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, nil, redact.RequestError("Dispatch", target, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := r.client.Do(request)
	if err != nil {
		return 0, nil, heldCallError(ctx, target, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode/100 != 2 {
		refusal, _ := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes))
		return response.StatusCode, refusal, nil
	}
	if taken == 0 {
		return response.StatusCode, nil, nil
	}
	var answer bytes.Buffer
	if _, err := answer.ReadFrom(http.MaxBytesReader(nil, response.Body, taken)); err != nil {
		if tooLong := new(http.MaxBytesError); errors.As(err, &tooLong) {
			err = fmt.Errorf("%w: it reads %d bytes", errHeldAnswerTooLong, taken)
		}
		return 0, nil, heldCallError(ctx, target, err)
	}
	return response.StatusCode, answer.Bytes(), nil
}

func heldCallError(ctx context.Context, target string, err error) error {
	shown := redact.RequestError("Dispatch", target, err)
	if cause := context.Cause(ctx); errors.Is(cause, errHeldReportTimeout) {
		return fmt.Errorf("%w (%v)", cause, shown)
	}
	return shown
}

func failureKind(err error) string {
	if errors.Is(err, errHeldReportTimeout) {
		return "timeout"
	}
	return "unanswered"
}

func refusalKind(status int, answer []byte) string {
	return strconv.Itoa(status) + " " + refusalCode(answer)
}

func refusalCode(answer []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer, &refusal)
	return refusal.Code
}

func (r *heldReports) logOnce(route, kind, format string, args ...any) {
	r.mu.Lock()
	key := route + " " + kind
	if r.closed || r.logged[key] {
		r.mu.Unlock()
		return
	}
	r.logged[key] = true
	r.mu.Unlock()
	r.log.Printf(format+"; this kind of failure is not logged again", args...)
}

var heldUUIDMessage = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func heldTag(message string) string {
	if heldUUIDMessage.MatchString(message) {
		return strings.ToLower(message)
	}
	sum := sha256.Sum256([]byte(message))
	b := sum[:16]
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

const inboxAttemptMax = 0x7fffffff

func heldAttemptOf(uuid, legacyUUID, message string) (HeldAttempt, bool) {
	const low = 28
	uuid = strings.ToLower(uuid)
	if message == "" || legacyUUID != heldTag(message) || len(uuid) != len(legacyUUID) || uuid[:low] != legacyUUID[:low] {
		return HeldAttempt{}, false
	}
	row, ok := heldLowBits(uuid[low:])
	tag, _ := heldLowBits(legacyUUID[low:])
	attempt := row ^ tag
	if !ok || attempt < 1 || attempt > inboxAttemptMax {
		return HeldAttempt{}, false
	}
	return HeldAttempt{MessageID: message, Attempt: int(attempt)}, true
}

func heldLowBits(digits string) (uint32, bool) {
	if len(digits) != 8 || strings.Trim(digits, "0123456789abcdef") != "" {
		return 0, false
	}
	n, err := strconv.ParseUint(digits, 16, 32)
	return uint32(n), err == nil
}

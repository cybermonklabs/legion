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
	// Attempt reports a's hold, or clears it with HeldNone.
	Attempt(a HeldAttempt, reason HeldReason)
	// Session reports the session's held count; 0 with HeldNone clears it.
	Session(count int, reason HeldReason)
	// Message is Attempt for a line that names its Dispatch message alone, as a plugin that
	// predates attempt row ids writes it (heldAttemptOf finds no attempt): a hold reads
	// Dispatch's record of the message and holds the one attempt this session accepted that
	// nothing settled, and none where the record names none or several; a clear goes to the
	// attempt the hold found, and for a message this reporter holds nothing of, as after a
	// restart, to the one attempt this session accepted that Dispatch shows held, and to none
	// where the record shows none or several. A read of the record that may land if made again
	// (heldAgain) is made again as such a report is.
	Message(message string, reason HeldReason)
	// Withdrawal reads Dispatch's record of message and answers, once, on the channel it
	// returns, whether that record shows withdrawn the attempt of this session whose Envoy
	// envelope is envelope (withdrawnHere), or why it could not be read. It returns at once; the
	// read runs apart, within heldReportTimeout.
	Withdrawal(message, envelope string) <-chan WithdrawalRead
	// WithdrawalReply reads Dispatch's record of message, a Send of claude-envoy 7.3.0 to 10.0.6 the
	// bridge withdrew for reason, and where it shows no attempt of this session withdrawn or
	// refused (withdrawn), posts the withdrawal reply (withdrawalReply) to the reply
	// route, as this session, on the one attempt this session accepted that nothing settled
	// (holds), and on none where the record names none or several. It answers, once, on the
	// channel it returns. It returns at once; the read and the post run apart, each within
	// heldReportTimeout.
	WithdrawalReply(message, reason string) <-chan WithdrawalReplied
	// GivenUpReply is WithdrawalReply for a Send of claude-envoy 7.3.0 to 10.0.6 the bridge gave
	// up at its third lasting drop, drop (droppedByHook or droppedAtPromptCheck): it posts that
	// drop's reply (givenUpReplies), which settles the attempt failed and ends its hold.
	GivenUpReply(message, drop string) <-chan WithdrawalReplied
	// CannotTellReply is WithdrawalReply for a Send of an older plugin the first-start rule
	// refused because a row of it holds the Send's words: it posts the cannot-tell reply
	// (cannotTellReply) with reason transcript_unread, which leaves the attempt's state, expiry
	// and hold as they are, on the one attempt this session accepted that nothing settled, unless
	// that attempt carries a reply's reason already.
	CannotTellReply(message string) <-chan WithdrawalReplied
	// Close ends every attempt's and message's report in flight, drops those queued and sends
	// nothing after; the session's count in flight or queued, the newest the bridge asked for,
	// it gives until bound receives to be sent first, at once where it waits to be made again.
	// It returns once nothing of the reporter's runs.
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

// heldReportTimeout bounds one call to Dispatch, as reportTimeout bounds a turn's report: the
// call runs off the loop, so the bound is for a Dispatch that takes the request and never
// answers, which would otherwise hold that attempt's later reports for good.
const heldReportTimeout = 15 * time.Second

// heldCloseTimeout bounds Close's wait for the session's last count where the bridge was not told
// to stop, so no shim's kill is due (closeHeld): a Dispatch that never answers adds at most this
// to its shutdown.
const heldCloseTimeout = 3 * time.Second

// A released binary keeps heldCloseTimeout. A test running stand-ins gives the wait its deadline
// through programbound.
var heldCloseTimeoutBound = heldCloseTimeout

func init() {
	programbound.Register(&heldCloseTimeoutBound)
}

var (
	errHeldReportTimeout = fmt.Errorf("no answer from Dispatch within the report's bound of %s", heldReportTimeout)
	// errHeldAnswerTooLong is Dispatch's whole answer, past what the bridge reads of it: an answer
	// all the same, which a read made again would only get again.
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
	// ctx ends with Close, and with it every attempt's and message's call in flight; sessionCtx,
	// the session's, ends once Close has given its count its bound.
	ctx           context.Context
	cancel        context.CancelFunc
	sessionCtx    context.Context
	cancelSession context.CancelFunc

	mu     sync.Mutex
	idle   *sync.Cond
	closed bool
	// running counts the goroutines sending a chain or reading a message.
	running int
	// chains holds the report waiting behind each attempt's, and the session's, report in flight,
	// or waiting to be made again: a key is present while its goroutine runs, and its value is
	// nil once nothing waits.
	chains map[heldKey]*heldSend
	// messages are the holds of lines that name their message alone.
	messages map[string]*heldMessage
	logged   map[string]bool
}

// heldKey names one chain: an attempt's, or the session's where session is set.
type heldKey struct {
	attempt HeldAttempt
	session bool
}

// heldSend is one report: the route it posts to, its body, and how the log names it.
type heldSend struct {
	route, what, kind string
	body              any
}

// heldMessage is the hold of a line that names its message alone: the newest state asked for,
// whether Dispatch's record is being read, and the attempt that read found.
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

// heldReplyBody is the body of a session's error reply to one attempt of a message, and Reason
// the code of an error reply that says why (replyReasonTranscriptUnread), or none.
type heldReplyBody struct {
	Actor   heldActor `json:"actor"`
	Attempt int       `json:"attempt"`
	Error   string    `json:"error"`
	Reason  string    `json:"reason,omitempty"`
}

// sessionOnly is whether reason describes the session's output, which no attempt's report takes.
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

// errNoHeldDispatch is Withdrawal's answer from a reporter of a pane that names no Dispatch, and
// errHeldClosed its answer once the reporter is closed.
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

// reply reads Dispatch's record of message and posts text, the error reply what names, with
// reason where it is set, apart (postReply), and answers once on the channel it returns.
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

// postReply is reply's read of message and its post of text. A reply with a reason is not posted
// on an attempt that carries one already: Dispatch holds it.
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
	// The body is a struct of strings and an int, which always encodes.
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

// awaitSession waits until the session's chain has sent what it holds, or bound receives.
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

// queueLocked puts send behind key's report in flight, in place of any report already waiting
// there, or starts key's chain with it.
func (r *heldReports) queueLocked(key heldKey, send heldSend) {
	if _, running := r.chains[key]; running {
		r.chains[key] = &send
		return
	}
	r.chains[key] = &send
	r.running++
	go r.drain(key)
}

// drain sends key's reports one at a time until none waits. A report that may land if made again
// (post) waits again, unless a newer report has taken its place, and the next goes once
// readBackoff has passed on the clock for the chain's failures in a row. Close ends an attempt's
// chain, its wait included; the session's goes on under its own context (Close), its wait cut
// short by Close so the newest count goes at once.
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

// doneLocked ends one goroutine's run, and wakes every wait on the reporter's state: Close's for
// none to run, and its wait for the session's chain.
func (r *heldReports) doneLocked() {
	r.running--
	r.idle.Broadcast()
}

func (r *heldReports) done() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.doneLocked()
}

// resolve reads Dispatch's record of message and sends the newest state asked for meanwhile to
// the one attempt the record names: for a hold, the one this session accepted that nothing
// settled, remembered for the hold's clear; for a clear, the one this session accepted that
// Dispatch shows held, whatever has settled it since. None or several get nothing, and a later
// call reads the record again. Several are no answer to a hold because an earlier accepted
// attempt of the message may already have been taken, and a hold on it would show a Send as
// waiting that is not. A read that may land if made again (readDeliveries) is made again once
// readBackoff has passed on the clock, until Close; any other failed read gets nothing, as none
// does.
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

// post sends one report, and answers whether it may land if made again (heldAgain).
func (r *heldReports) post(ctx context.Context, send heldSend) bool {
	// The bodies are structs of strings, a bool and an int, which always encode.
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

// heldAgain is whether a call to Dispatch that answered status and answer, or failed with err,
// may land if made again: Dispatch gave no answer (err, the call's bound among them), or refused
// it for a cause that can pass, such as a 5xx, a 429, or an older Dispatch's 404 for a route it
// lacks or 400 for a reason or field it does not know yet, which it takes once upgraded, since
// Dispatch deploys before the bridge. Its last word on the call is an answer it took, a whole
// answer longer than the bridge reads, a 403, by which this session may never make it
// (HELD_FORBIDDEN, HELD_NOT_PROVEN, THREAD_FORBIDDEN), and codeMessageNotFound, by which no such
// message exists.
func heldAgain(status int, answer []byte, err error) bool {
	switch {
	case err != nil:
		return !errors.Is(err, errHeldAnswerTooLong)
	case status/100 == 2, status == http.StatusForbidden:
		return false
	}
	return refusalCode(answer) != codeMessageNotFound
}

// codeMessageNotFound is Dispatch's code for a refusal of a message that does not exist.
const codeMessageNotFound = "MESSAGE_NOT_FOUND"

// The words of Dispatch's record of an attempt the bridge decides by: its states
// (DELIVERY_ATTEMPT_STATES in packages/contracts), and the write receipt of an attempt whose take
// is not written yet.
const (
	deliveryPending     = "pending"
	deliverySent        = "sent"
	deliveryQueued      = "queued"
	deliveryFailed      = "failed"
	writeReceiptPending = "pending"
)

// heldThread is what GET /api/v2/messages/{id} answers that resolve reads: the thread's root
// and its replies, each with its author, its body and its delivery attempts.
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

// message is id's message in t, the root or a reply, and nil where t holds none.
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

// unreached is whether t, Dispatch's record of message, shows a person's Send whose attempt of
// session under Envoy envelope envelope never reached Claude Code by Dispatch's account, as
// claude-envoy's own recovery reads it (handledAttemptOutcome, packages/pi-shared/src/accept-user-turn.ts,
// held to it by packages/contracts/fixtures/handled-send-replies.json):
// a person wrote the message; the session accepted the attempt with no write receipt; nothing
// withdrew, failed or gave a reason for it; its one answer, if any, is the session's own moved
// Send's reply; and Dispatch opened it within Envoy's window (deliveryDuplicateWindow), so its
// frame may still come.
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

// holds is whether d is an attempt this session accepted that nothing settled, as Dispatch's
// record states it: no reply, no withdrawal, no written or unconfirmed receipt, and a state that
// is not failed. A state this bridge does not know is read as settled, since holding a settled
// attempt would show a person a Send that is not waiting.
func (d heldDelivery) holds(session string) bool {
	switch d.State {
	case deliveryPending, deliverySent, deliveryQueued:
	default:
		return false
	}
	return d.SessionID == session && d.Attempt >= 1 && d.AcceptedAt != nil && d.ReplyID == nil && d.WithdrawnAt == nil &&
		(d.WriteReceipt == nil || *d.WriteReceipt == writeReceiptPending)
}

// heldHere is whether d is an attempt this session accepted that Dispatch shows held. Only the
// attempt's own session writes its hold, so such a hold is one this bridge, or an earlier bridge
// of its session, sent.
func (d heldDelivery) heldHere(session string) bool {
	return d.SessionID == session && d.Attempt >= 1 && d.AcceptedAt != nil && d.HeldReason != nil
}

// legacyWithdrawalRefusal opens the refusal claude-envoy 7.3.0 to 10.0.6 post for a Send the bridge
// answered withdrawn that no stopped answer of its own named (bridgeWithdrew,
// src/envoy-channel-server.ts), which a failed attempt carries as its error. Those releases are
// frozen, so these words stay what they shipped.
const legacyWithdrawalRefusal = "Claude Code did not run this message: the Legion bridge withdrew it"

// withdrawalReply is the reply for a Send the bridge withdrew for reason, word for word the current
// claude-envoy's (bridgeWithdrewReply, src/user-turn-router.ts), held to it by
// packages/contracts/fixtures/handled-send-replies.json.
func withdrawalReply(reason string) string {
	return "Claude Code did not run this message: the Legion bridge withdrew it (" + reason + "). Send it again to run it."
}

// givenUpReplies is the error reply of a Send of claude-envoy 7.3.0 to 10.0.6 the bridge gave up at
// its third lasting drop, by that drop, word for word the current claude-envoy's for a Send it
// gives up (GIVEN_UP_REPLIES, src/user-turn-router.ts), which those releases never post.
var givenUpReplies = map[string]string{
	droppedByHook:        "Claude Code did not run this message: a hook in the session blocked it. Send it again to run it.",
	droppedAtPromptCheck: "Claude Code did not run this message: it refused it before the turn began. Send it again to run it.",
}

// replyReasonTranscriptUnread is the reason of an error reply that says whether the session has
// the message cannot be told: Dispatch keeps the attempt's state, expiry and hold, and stores the
// reason alone (MessageReplyInput's reason, packages/envoy/internal/dispatch/api).
const replyReasonTranscriptUnread = "transcript_unread"

// cannotTellReply is the cannot-tell reply of a Send of an older plugin the first-start rule
// refused, word for word the current claude-envoy's for a Send whose line the bridge answered
// transcript_unread (NATIVE_WRITE_UNKNOWN_REPLY, src/user-turn-router.ts), which those releases
// never post.
const cannotTellReply = "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice."

// withdrawnHere is whether d is the attempt of this session whose Envoy envelope is envelope, and
// Dispatch's record shows it withdrawn.
func (d heldDelivery) withdrawnHere(session, envelope string) bool {
	return d.SessionID == session && d.EnvelopeID != nil && *d.EnvelopeID == envelope && d.withdrawn()
}

// withdrawn is whether Dispatch's record shows d withdrawn: a stop's answer named it
// (withdrawn_at), or a plugin failed it with its reply of a Send the bridge withdrew, the refusal
// of claude-envoy 7.3.0 to 10.0.6 (legacyWithdrawalRefusal) or the current claude-envoy's
// withdrawal reply (withdrawalReply), which opens with the same words. A failed attempt carries
// that reply as the host's own outcome only where Dispatch did not expire it itself
// (write_receipt_expired_at, packages/envoy/internal/dispatch/model).
func (d heldDelivery) withdrawn() bool {
	return d.WithdrawnAt != nil || d.State == deliveryFailed && d.WriteReceiptExpiredAt == nil && d.Error != nil &&
		strings.HasPrefix(*d.Error, legacyWithdrawalRefusal)
}

// readDeliveries is every delivery attempt of message in Dispatch's record of its thread
// (readThread), and whether a read that failed may land if made again.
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

// readThread is Dispatch's record of message's thread, or why it could not be read, which it logs
// once for route and each kind of failure, and whether a read that failed may land if made again
// (heldAgain).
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

// heldThreadBytes bounds the read of a message's thread, which carries the text and attempts of
// every message in it: the bound is for an answer that never ends, not for a long thread.
const heldThreadBytes = 4 << 20

// call makes one request to Dispatch under parent and heldReportTimeout, on the bridge's clock,
// and answers its status and its body: at most maxAnswerBytes of a refusal, which is a sentence,
// and of a longer one its start, since the status is the answer; and at most taken bytes of an
// answer Dispatch took the request with, none where taken is 0, and errHeldAnswerTooLong where it
// is longer.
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

// heldCallError is err as the log names it: the bound that cut the call where it was the bound,
// and the URL never with a credential it may carry.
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

// refusalKind is a refusal's status and Dispatch's code for it, so each refusal is logged once
// whatever the attempt.
func refusalKind(status int, answer []byte) string {
	return strconv.Itoa(status) + " " + refusalCode(answer)
}

// refusalCode is Dispatch's code for a refusal, "" where its answer names none.
func refusalCode(answer []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer, &refusal)
	return refusal.Code
}

// logOnce logs a failure the first time its route meets its kind. A report or read that may land
// if made again is made again (drain, resolve), and each new state makes another, so a stalled or
// refusing Dispatch would otherwise fill the pane with one line for each. A closed reporter logs
// nothing: the calls Close ends are ended on purpose.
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

// heldUUIDMessage is inboxUserUUID's test for a message id that is its own row id
// (packages/claude-envoy/src/inbox-uuid.ts): a UUID of versions 1 to 5 and the RFC 4122 variant.
var heldUUIDMessage = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// heldTag is inboxUserUUID(message): the message's own UUID lowercased, or a version 5 UUID of
// its id's sha256 for an id that is none. It, heldAttemptOf and familyOf are held to claude-envoy's
// row ids by packages/contracts/fixtures/inbox-row-ids.json.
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

// inboxAttemptMax is the most attempts a row id holds in its low bits (ATTEMPT_MAX,
// packages/claude-envoy/src/inbox-uuid.ts).
const inboxAttemptMax = 0x7fffffff

// heldAttemptOf is the Dispatch attempt a guarded inbox line names, read back from the row ids
// inboxAttemptUUID and inboxUserUUID give it: uuid, in either case as claude-envoy's
// attemptOfInboxRow reads a row, is legacyUUID, its message's tag, with the low 32 bits XORed with
// the attempt, 1 to inboxAttemptMax, and every other character the same. A line without both, or
// whose legacy is not its message's tag, names no attempt, and nothing is reported for it as an
// attempt.
func heldAttemptOf(uuid, legacyUUID, message string) (HeldAttempt, bool) {
	const low = 28 // the last 8 hex digits of a 36-character UUID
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

// heldLowBits reads 8 lowercase hex digits, the form inboxAttemptUUID writes.
func heldLowBits(digits string) (uint32, bool) {
	if len(digits) != 8 || strings.Trim(digits, "0123456789abcdef") != "" {
		return 0, false
	}
	n, err := strconv.ParseUint(digits, 16, 32)
	return uint32(n), err == nil
}

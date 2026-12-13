//go:build envoy_observation_test

package bus

import (
	"bytes"
	"cmp"
	"encoding/json"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

// APIObservation is an event at an accounting boundary. The callback runs outside
// the bank mutex. These controls and their per-bank state exist only in test builds.
// Source and Subject name a reset request's owner (apiTraceBank); CutAt and Owned are an
// api-cut-copied report's cut timestamp (cutSeconds) and owner ledger (APIOwnedCount).
type APIObservation struct {
	Bank           *JetStreamAPIBank `json:"-"`
	Boundary       string            `json:"boundary"`
	Family         string            `json:"family,omitempty"`
	Origin         string            `json:"origin,omitempty"`
	Caller         string            `json:"caller,omitempty"`
	Kind           string            `json:"kind,omitempty"`
	Outcome        string            `json:"outcome,omitempty"`
	Offset         *int              `json:"offset,omitempty"`
	Error          string            `json:"error,omitempty"`
	Code           string            `json:"code,omitempty"`
	CallbackID     uint64            `json:"callback_id,omitempty"`
	DeliverSubject string            `json:"deliver_subject,omitempty"`
	Source         string            `json:"source,omitempty"`
	Subject        string            `json:"subject,omitempty"`
	CutAt          float64           `json:"cut_at,omitempty"`
	Owned          []APIOwnedCount   `json:"owned,omitempty"`
	// Epoch orders each count against the bank's copied cuts (apiEpochs).
	Epoch uint64 `json:"epoch,omitempty"`
	// AnsweredEpoch links an outcome to its operation's latest answer before the cut.
	AnsweredEpoch *uint64 `json:"answered_epoch,omitempty"`
}

// APIOwnedCount is one count of a bank's owner ledger at a cut, cumulative over the bank's
// lifetime: the attempts (Kind "A") or the answers (Kind "R") of the SDK requests on Subject that
// the trace of a connection whose inbox prefix is Source counted, an answer by its own Code
// (observedReplyCode) and its Status header.
type APIOwnedCount struct {
	Source  string `json:"source"`
	Subject string `json:"subject"`
	Kind    string `json:"kind"`
	Code    string `json:"code,omitempty"`
	Status  string `json:"status,omitempty"`
	N       uint64 `json:"n"`
}

// apiOwner is who counted an SDK request: the inbox prefix of the connection whose trace counted
// it (apiTraceBank) and its subject, and for an answer its code (observedReplyCode) and Status
// header. A request with no source, one counted through the bank's own SDKAttempt or SDKAnswer or
// a raw sender's boundary, has no owner.
type apiOwner struct{ source, subject, code, status string }

// apiOwnedKey is one combination the owner ledger counts.
type apiOwnedKey struct {
	source, subject string
	answer          bool
	code, status    string
}

// apiOwnerLedger counts each owned SDK attempt and answer. The bank calls it under its mutex, in
// the critical section of its own counts (countAttempt, countAnswer), so a cut of the bank and of
// the ledger is one copy, and the ledger takes no lock and calls no callback of its own.
type apiOwnerLedger struct{ counts sparseCounts[apiOwnedKey] }

// apiOwnerCut is a copy of the ledger's counts, taken under the bank's mutex.
type apiOwnerCut = sparseCut[apiOwnedKey]

func (l *apiOwnerLedger) attempt(o apiOwner) {
	if o.source != "" {
		l.counts.add(apiOwnedKey{source: o.source, subject: o.subject})
	}
}

func (l *apiOwnerLedger) answer(o apiOwner) {
	if o.source != "" {
		l.counts.add(apiOwnedKey{source: o.source, subject: o.subject, answer: true, code: o.code, status: o.status})
	}
}

func (l *apiOwnerLedger) cut() apiOwnerCut { return l.counts.cut() }

// apiTraceBank is the bank a JetStream context's trace counts in, with the inbox prefix of the
// context's connection as the owner of each SDK request it counts.
type apiTraceBank struct {
	*JetStreamAPIBank
	source string
}

// traceBank is b as the trace of a context on conn counts in it: owned by conn's inbox prefix, or
// nats.go's _INBOX for a connection with none.
func traceBank(b *JetStreamAPIBank, conn *nats.Conn) apiTraceBank {
	return apiTraceBank{JetStreamAPIBank: b, source: cmp.Or(conn.Opts.InboxPrefix, "_INBOX")}
}

// SDKAttempt counts an SDK attempt on subject, owned by the trace's source.
func (t apiTraceBank) SDKAttempt(subject string) {
	t.sdkAttempt(subject, apiOwner{source: t.source, subject: subject})
}

// SDKAnswer counts an SDK answer on subject, owned by the trace's source, with the answer's own
// code (observedReplyCode) and Status header.
func (t apiTraceBank) SDKAnswer(subject string, payload []byte, header nats.Header) {
	t.sdkAnswer(subject, payload, header, apiOwner{source: t.source, subject: subject, code: observedReplyCode(payload), status: header.Get("Status")})
}

// observedReplyCode is an answer's code as the owner ledger keeps it, by a decoding of its own and
// never the bank's (answerCode), so a reading of the ledger does not repeat the bank's reading:
// "none" for a JSON object with no top-level error, or a null one; the error's err_code in decimal;
// "missing" for an error with no err_code, or a null one; and "undecodable" for a payload that is
// no JSON object, an error that is no object, or an err_code that is no integer.
func observedReplyCode(payload []byte) string {
	var reply map[string]json.RawMessage
	if err := json.Unmarshal(payload, &reply); err != nil || reply == nil {
		return "undecodable"
	}
	rawError, ok := reply["error"]
	if !ok || string(rawError) == "null" {
		return "none"
	}
	var apiError map[string]json.RawMessage
	if err := json.Unmarshal(rawError, &apiError); err != nil || apiError == nil {
		return "undecodable"
	}
	rawCode, ok := apiError["err_code"]
	if !ok || string(rawCode) == "null" {
		return "missing"
	}
	var code int64
	if err := json.Unmarshal(rawCode, &code); err != nil {
		return "undecodable"
	}
	return strconv.FormatInt(code, 10)
}

// apiObservationCountsBuild is set to off only in the counts-off test binary.
var apiObservationCountsBuild string
var apiCallbackSeq atomic.Uint64

var apiObservation struct {
	sync.RWMutex
	hook func(APIObservation)
	off  map[*JetStreamAPIBank]bool
}

// init replaces every observation hook's normal default with this build's control.
func init() {
	apiCountsOff = apiCountsOffControl
	observeAPI = observeAPIControl
	observeAPIPage = observeAPIPageControl
	observeAPIPeriodic = observeAPIPeriodicControl
	observeAPIOperation = observeAPIOperationControl
	observeAPICutCopied = observeAPICutCopiedControl
	observeAPIOperationBeforeAccounting = observeAPIOperationBeforeAccountingControl
	observeAPIAttemptBeforeAccounting = observeAPIAttemptBeforeAccountingControl
	observeAPICutBeforeCopy = observeAPICutBeforeCopyControl
	observeCallAside = observeCallAsideControl
	observeSDKRequestBeforeAccounting = observeSDKRequestBeforeAccountingControl
	observeSDKRequestHookReturned = observeSDKRequestHookReturnedControl
}

// SetAPIObservation installs the test build's observer before clients start.
// Replacing it does not wait for callbacks already running.
func SetAPIObservation(hook func(APIObservation)) {
	apiObservation.Lock()
	apiObservation.hook = hook
	apiObservation.Unlock()
}

// SetAPIObservationCountsOff leaves the native traces and test controls installed
// while suppressing accounting in bank. Call only between completed fixture steps.
func SetAPIObservationCountsOff(bank *JetStreamAPIBank, off bool) {
	apiObservation.Lock()
	if apiObservation.off == nil {
		apiObservation.off = make(map[*JetStreamAPIBank]bool)
	}
	if off {
		apiObservation.off[bank] = true
	} else {
		delete(apiObservation.off, bank)
	}
	apiObservation.Unlock()
}

func apiCountsOffControl(bank *JetStreamAPIBank) bool {
	apiObservation.RLock()
	off := apiObservationCountsBuild == "off" || apiObservation.off[bank]
	apiObservation.RUnlock()
	return off
}

func observeAPIControl(bank *JetStreamAPIBank, boundary, subject string, family, origin uint8, caller JetStreamCaller, code uint16) {
	event := APIObservation{Bank: bank, Boundary: boundary, Family: jetStreamAPIFamilies[family], Origin: originNames[origin], Caller: callerNames[caller], Code: jetStreamAPICodes[code], Subject: subject}
	switch boundary {
	case "api-answer-before-accounting", "api-raw-refusal-before-accounting":
		reportAPI(event)
		apiEpochs.order.RLock()
		return
	case "api-attempt-recorded", "api-raw-refusal-accounted":
		event.Epoch = apiCounted(bank)
	case "api-answer-accounted":
		event.Epoch = apiAnswered(bank)
	case "api-cut-copied":
		event.Epoch = apiCopied(bank)
	}
	reportAPI(event)
}

func reportAPI(event APIObservation) {
	apiObservation.RLock()
	hook := apiObservation.hook
	apiObservation.RUnlock()
	if hook != nil {
		hook(event)
	}
}

func observeAPIOperationControl(bank *JetStreamAPIBank, key operationKey) {
	epoch, answered := apiSettled(bank)
	reportAPI(APIObservation{Bank: bank, Boundary: "api-operation-settled", Caller: callerNames[key.caller], Kind: kindNames[key.kind], Outcome: outcomeNames[key.outcome], Code: jetStreamAPICodes[key.code], Epoch: epoch, AnsweredEpoch: answered})
}

// apiEpochs orders every count of an attempt, an answer, a raw refusal and an operation's outcome
// against every cut's copy. A count holds order shared from before it takes the bank's mutex until
// it has read the bank's epoch, and a cut holds it alone from before its copy until it has moved
// the epoch on, so the epoch a count reads is the number of the bank's cuts copied before that
// count, and its event names the window between two cuts it was counted in. No hold waits while
// order is held.
//
// An outcome reports the epoch of its operation's latest answer since the operation's goroutine
// counted its last outcome, so it names the cut that answer came before. Nothing a count carries
// names its operation: the SDK trace hands the bank a request's subject, payload and header, and an
// outcome is its caller, kind and error. So the link is the goroutine. An operation counts its
// outcome on its own goroutine, and each answer of it there or on a goroutine it started for the
// call and waits for, which observeCallAside hands the operation over to (aside) until the waiting
// goroutine stops waiting (stopped). An answer is kept under its operation's goroutine (answered)
// and taken by that goroutine's next outcome. What a call counts once its waiting goroutine has
// stopped waiting for it is no operation's: its answer is kept nowhere, and its outcome (a call can
// count its own, as KeptRoleForLaneSubjectsBy's does) links no answer and takes none, since the
// answer kept under the operation's goroutine by then can be that of the goroutine's next
// operation, which that operation's outcome takes.
var apiEpochs struct {
	order sync.RWMutex
	mu    sync.Mutex
	banks map[*JetStreamAPIBank]*apiBankEpochs
	// aside is, by goroutine id, the hand-over of the call that goroutine runs.
	aside map[uint64]*apiHandOver
}

// apiHandOver is one call's hand-over of an operation, from the goroutine that waits for the call
// to the goroutine that runs it.
type apiHandOver struct {
	// op is the id of the goroutine the operation counts its outcome on.
	op uint64
	// waiter is the hand-over of the waiting goroutine when that goroutine itself runs a call
	// aside, and nil when it is the operation's own goroutine.
	waiter *apiHandOver
	// stopped says the waiting goroutine has stopped waiting for the call.
	stopped bool
}

// ended reports whether the waiting goroutine of h's call, or of a call that call runs within, has
// stopped waiting for it. The caller holds apiEpochs.mu.
func (h *apiHandOver) ended() bool {
	for ; h != nil; h = h.waiter {
		if h.stopped {
			return true
		}
	}
	return false
}

// apiBankEpochs is one bank's epoch and, by operation goroutine id, the epoch of its operation's
// latest answer since that goroutine's last outcome. A goroutine that never counts an outcome keeps
// its entry: the observation build's cost, one entry for each such goroutine.
type apiBankEpochs struct {
	epoch    uint64
	answered map[uint64]uint64
}

// bankEpochs is bank's state, made at its first use. The caller holds apiEpochs.mu.
func bankEpochs(bank *JetStreamAPIBank) *apiBankEpochs {
	if apiEpochs.banks == nil {
		apiEpochs.banks = make(map[*JetStreamAPIBank]*apiBankEpochs)
	}
	state := apiEpochs.banks[bank]
	if state == nil {
		state = &apiBankEpochs{answered: make(map[uint64]uint64)}
		apiEpochs.banks[bank] = state
	}
	return state
}

func observeAPICutBeforeCopyControl(*JetStreamAPIBank) { apiEpochs.order.Lock() }

func observeAPIOperationBeforeAccountingControl(*JetStreamAPIBank) { apiEpochs.order.RLock() }

func observeAPIAttemptBeforeAccountingControl(*JetStreamAPIBank) { apiEpochs.order.RLock() }

// apiCounted returns the number of bank's cuts copied before the attempt or raw refusal the calling
// goroutine has just counted, and lets cuts go on.
func apiCounted(bank *JetStreamAPIBank) uint64 {
	apiEpochs.mu.Lock()
	epoch := bankEpochs(bank).epoch
	apiEpochs.mu.Unlock()
	apiEpochs.order.RUnlock()
	return epoch
}

// observeCallAsideControl hands the calling goroutine's operation over to the goroutine that runs
// run, until the calling goroutine calls stopped. A goroutine that itself runs a call aside hands
// over the operation it runs that call for, and the new hand-over ends with that call's too. The
// hand-over is made here, on the waiting goroutine, so a waiter that stops before the new
// goroutine starts still ends it. stopped changes nothing a call counted before it: a call that
// ended before its waiter stopped keeps its answers and its outcome linked as they were.
func observeCallAsideControl(call func()) (run, stopped func()) {
	waiting := goroutineID()
	handOver := &apiHandOver{op: waiting}
	apiEpochs.mu.Lock()
	if waiter := apiEpochs.aside[waiting]; waiter != nil {
		handOver.op, handOver.waiter = waiter.op, waiter
	}
	apiEpochs.mu.Unlock()
	run = func() {
		self := goroutineID()
		apiEpochs.mu.Lock()
		if apiEpochs.aside == nil {
			apiEpochs.aside = make(map[uint64]*apiHandOver)
		}
		apiEpochs.aside[self] = handOver
		apiEpochs.mu.Unlock()
		defer func() {
			apiEpochs.mu.Lock()
			delete(apiEpochs.aside, self)
			apiEpochs.mu.Unlock()
		}()
		call()
	}
	stopped = func() {
		apiEpochs.mu.Lock()
		handOver.stopped = true
		apiEpochs.mu.Unlock()
	}
	return run, stopped
}

// apiCopied moves bank's epoch on once a cut is copied, lets counts go on, and returns the epoch.
func apiCopied(bank *JetStreamAPIBank) uint64 {
	apiEpochs.mu.Lock()
	state := bankEpochs(bank)
	state.epoch++
	epoch := state.epoch
	apiEpochs.mu.Unlock()
	apiEpochs.order.Unlock()
	return epoch
}

// apiAnswered keeps the epoch of the answer the calling goroutine has just counted under its
// operation's goroutine, unless the calling goroutine runs a call whose hand-over has ended, and
// returns that epoch.
func apiAnswered(bank *JetStreamAPIBank) uint64 {
	op := goroutineID()
	apiEpochs.mu.Lock()
	state := bankEpochs(bank)
	epoch := state.epoch
	ended := false
	if handOver := apiEpochs.aside[op]; handOver != nil {
		op, ended = handOver.op, handOver.ended()
	}
	if !ended {
		state.answered[op] = epoch
	}
	apiEpochs.mu.Unlock()
	apiEpochs.order.RUnlock()
	return epoch
}

// apiSettled returns the epoch of the outcome the calling goroutine has just counted, and that of
// its operation's latest answer since its last outcome, nil for none, which it forgets. An outcome
// counted on a goroutine whose hand-over has ended returns nil and forgets nothing: an answer then
// kept under the operation's goroutine belongs to that goroutine's next operation, whose outcome
// takes it.
func apiSettled(bank *JetStreamAPIBank) (uint64, *uint64) {
	op := goroutineID()
	apiEpochs.mu.Lock()
	state := bankEpochs(bank)
	epoch := state.epoch
	ended := false
	if handOver := apiEpochs.aside[op]; handOver != nil {
		op, ended = handOver.op, handOver.ended()
	}
	var answered *uint64
	if at, ok := state.answered[op]; ok && !ended {
		answered = &at
		delete(state.answered, op)
	}
	apiEpochs.mu.Unlock()
	apiEpochs.order.RUnlock()
	return epoch, answered
}

// goroutineID is the calling goroutine's id, read from the head of its stack trace,
// "goroutine 7 [running]:", as golang.org/x/net/http2 reads it: Go hands a goroutine no id of its
// own, and the head of runtime.Stack has kept that form since Go 1.
func goroutineID() uint64 {
	var buf [64]byte
	head := bytes.TrimPrefix(buf[:runtime.Stack(buf[:], false)], []byte("goroutine "))
	if end := bytes.IndexByte(head, ' '); end > 0 {
		head = head[:end]
	}
	id, _ := strconv.ParseUint(string(head), 10, 64)
	return id
}

func observeAPIPageControl(boundary string, offset int, err error) {
	event := APIObservation{Boundary: boundary, Family: "CONSUMER.NAMES", Origin: "raw", Caller: "stream_subjects", Offset: &offset}
	if err != nil {
		event.Error = err.Error()
	}
	reportAPI(event)
}

// observeAPICutCopiedControl releases the cut's ordering lock before calling the observer, which
// can hold the cut while another request counts. The owner ledger and the series share that cut.
func observeAPICutCopiedControl(bank *JetStreamAPIBank, at time.Time, owners apiOwnerCut) {
	epoch := apiCopied(bank)
	apiObservation.RLock()
	hook := apiObservation.hook
	apiObservation.RUnlock()
	if hook == nil {
		return
	}
	owned := make([]APIOwnedCount, len(owners.keys))
	for i, k := range owners.keys {
		kind := "A"
		if k.answer {
			kind = "R"
		}
		owned[i] = APIOwnedCount{Source: k.source, Subject: k.subject, Kind: kind, Code: k.code, Status: k.status, N: owners.counts[i]}
	}
	hook(APIObservation{
		Bank:     bank,
		Boundary: "api-cut-copied",
		Family:   jetStreamAPIFamilies[familyOther],
		Origin:   originNames[originSDK],
		Caller:   callerNames[callerNone],
		Code:     jetStreamAPICodes[codeNone],
		CutAt:    cutSeconds(at),
		Owned:    owned,
		Epoch:    epoch,
	})
}

func observeAPIPeriodicControl(client *Client) {
	reportAPI(APIObservation{Bank: client.apiBank(), Boundary: "api-periodic-before-work"})
}

func extractDeliverSubject(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	var req struct {
		Config struct {
			DeliverSubject string `json:"deliver_subject"`
		} `json:"config"`
	}
	if json.Unmarshal(payload, &req) != nil {
		return ""
	}
	return req.Config.DeliverSubject
}

func observeSDKRequestBeforeAccountingControl(tb apiTraceBank, subject string, payload []byte) uint64 {
	family := familyOf(subject)
	name := jetStreamAPIFamilies[family]
	if name != "CONSUMER.DELETE" && name != "CONSUMER.CREATE" && name != "CONSUMER.DURABLE.CREATE" {
		return 0
	}
	apiObservation.RLock()
	hook := apiObservation.hook
	apiObservation.RUnlock()
	if hook == nil {
		return 0
	}
	id := apiCallbackSeq.Add(1)
	hook(APIObservation{
		Bank:           tb.JetStreamAPIBank,
		Boundary:       "api-reset-request-parked",
		Family:         name,
		Origin:         originNames[originSDK],
		Caller:         callerNames[callerNone],
		CallbackID:     id,
		DeliverSubject: extractDeliverSubject(payload),
		Source:         tb.source,
		Subject:        subject,
	})
	return id
}

func observeSDKRequestHookReturnedControl(tb apiTraceBank, subject string, payload []byte, id uint64) {
	if id == 0 {
		return
	}
	reportAPI(APIObservation{
		Bank:           tb.JetStreamAPIBank,
		Boundary:       "api-reset-request-hook-returned",
		Family:         jetStreamAPIFamilies[familyOf(subject)],
		Origin:         originNames[originSDK],
		Caller:         callerNames[callerNone],
		CallbackID:     id,
		DeliverSubject: extractDeliverSubject(payload),
		Source:         tb.source,
		Subject:        subject,
	})
}

//go:build envoy_observation_test

package bus

import (
	"bytes"
	"encoding/json"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
)

// APIObservation is an event at an accounting boundary. The callback runs outside
// the bank mutex. These controls and their per-bank state exist only in test builds.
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
	// Epoch is, at api-cut-copied, the number of the bank's cuts copied so far, this one included,
	// and at api-operation-settled the number copied before the outcome was counted (apiEpochs).
	Epoch uint64 `json:"epoch,omitempty"`
	// AnsweredEpoch is, at api-operation-settled, the number of cuts copied before the latest answer
	// of the outcome's operation since its goroutine counted its last outcome, and nil for none.
	AnsweredEpoch *uint64 `json:"answered_epoch,omitempty"`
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
	observeAPIOperationBeforeAccounting = observeAPIOperationBeforeAccountingControl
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

func observeAPIControl(bank *JetStreamAPIBank, boundary string, family, origin uint8, caller JetStreamCaller, code uint16) {
	event := APIObservation{Bank: bank, Boundary: boundary, Family: jetStreamAPIFamilies[family], Origin: originNames[origin], Caller: callerNames[caller], Code: jetStreamAPICodes[code]}
	switch boundary {
	case "api-answer-before-accounting":
		reportAPI(event)
		apiEpochs.order.RLock()
		return
	case "api-answer-accounted":
		apiAnswered(bank)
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

// apiEpochs orders every count of an answer and of an operation's outcome against every cut's copy.
// A count holds order shared from before it takes the bank's mutex until it has read the bank's
// epoch, and a cut holds it alone from before its copy until it has moved the epoch on, so the epoch
// a count reads is the number of the bank's cuts copied before that count. No hold waits while
// order is held.
//
// An outcome reports the epoch of its operation's latest answer since the operation's goroutine
// counted its last outcome, so it names the cut that answer came before. Nothing a count carries
// names its operation: the SDK trace hands the bank a request's subject, payload and header, and an
// outcome is its caller, kind and error. So the link is the goroutine. An operation counts its
// outcome on its own goroutine, and each answer of it there or on a goroutine it started for the
// call and waits for, which observeCallAside hands the operation over to (aside). An answer is kept
// under its operation's goroutine (answered) and taken by that goroutine's next outcome. An answer
// a call counts once its operation's outcome is counted, a call the operation stopped waiting for,
// is no answer of an operation and is kept nowhere. An outcome such a call counts (a call can count
// its own, as KeptRoleForLaneSubjectsBy's does) links no answer and takes none: the answer kept
// under the operation's goroutine by then can be that of the goroutine's next operation, which
// that operation's outcome takes.
var apiEpochs struct {
	order sync.RWMutex
	mu    sync.Mutex
	banks map[*JetStreamAPIBank]*apiBankEpochs
	// aside is, by goroutine id, the hand-over of the operation that goroutine runs a call for.
	aside map[uint64]*apiHandOver
	// handed is, by an operation's goroutine id, the hand-overs of its calls still running.
	handed map[uint64]map[*apiHandOver]struct{}
}

// apiHandOver is one operation handed to the goroutines that run its calls aside.
type apiHandOver struct {
	// op is the id of the goroutine the operation counts its outcome on.
	op uint64
	// running is the number of goroutines that run a call of it now.
	running int
	// ended says the operation has counted its outcome since it handed the call over.
	ended bool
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

// observeCallAsideControl hands the calling goroutine's operation over to the goroutine that runs
// what it returns, for as long as call runs there. A goroutine that itself runs a call aside hands
// over the operation it runs it for. The hand-over is made here, on the waiting goroutine, so an
// outcome it counts before the new goroutine starts still ends it.
func observeCallAsideControl(call func()) func() {
	waiting := goroutineID()
	apiEpochs.mu.Lock()
	handOver := apiEpochs.aside[waiting]
	if handOver == nil {
		handOver = &apiHandOver{op: waiting}
		if apiEpochs.handed == nil {
			apiEpochs.handed = make(map[uint64]map[*apiHandOver]struct{})
		}
		if apiEpochs.handed[waiting] == nil {
			apiEpochs.handed[waiting] = make(map[*apiHandOver]struct{})
		}
		apiEpochs.handed[waiting][handOver] = struct{}{}
	}
	handOver.running++
	apiEpochs.mu.Unlock()
	return func() {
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
			handOver.running--
			if handed := apiEpochs.handed[handOver.op]; handOver.running == 0 && handed != nil {
				delete(handed, handOver)
				if len(handed) == 0 {
					delete(apiEpochs.handed, handOver.op)
				}
			}
			apiEpochs.mu.Unlock()
		}()
		call()
	}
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
// operation's goroutine, unless that operation has already counted its outcome.
func apiAnswered(bank *JetStreamAPIBank) {
	op := goroutineID()
	apiEpochs.mu.Lock()
	state := bankEpochs(bank)
	ended := false
	if handOver := apiEpochs.aside[op]; handOver != nil {
		op, ended = handOver.op, handOver.ended
	}
	if !ended {
		state.answered[op] = state.epoch
	}
	apiEpochs.mu.Unlock()
	apiEpochs.order.RUnlock()
}

// apiSettled returns the epoch of the outcome the calling goroutine has just counted, and that of
// its operation's latest answer since its last outcome, nil for none, which it forgets. An outcome
// counted on the operation's own goroutine ends the calls it still runs aside. An outcome counted
// on a goroutine whose hand-over has ended returns nil and forgets nothing: an answer then kept
// under the operation's goroutine belongs to that goroutine's next operation, whose outcome
// takes it.
func apiSettled(bank *JetStreamAPIBank) (uint64, *uint64) {
	op := goroutineID()
	apiEpochs.mu.Lock()
	state := bankEpochs(bank)
	epoch := state.epoch
	handOver := apiEpochs.aside[op]
	ended := false
	if handOver != nil {
		op, ended = handOver.op, handOver.ended
	}
	var answered *uint64
	if at, ok := state.answered[op]; ok && !ended {
		answered = &at
		delete(state.answered, op)
	}
	if handOver == nil {
		for running := range apiEpochs.handed[op] {
			running.ended = true
		}
		delete(apiEpochs.handed, op)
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

func observeSDKRequestBeforeAccountingControl(bank *JetStreamAPIBank, subject string, payload []byte) uint64 {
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
		Bank:           bank,
		Boundary:       "api-reset-request-parked",
		Family:         name,
		Origin:         originNames[originSDK],
		Caller:         callerNames[callerNone],
		CallbackID:     id,
		DeliverSubject: extractDeliverSubject(payload),
	})
	return id
}

func observeSDKRequestHookReturnedControl(bank *JetStreamAPIBank, subject string, payload []byte, id uint64) {
	if id == 0 {
		return
	}
	reportAPI(APIObservation{
		Bank:           bank,
		Boundary:       "api-reset-request-hook-returned",
		Family:         jetStreamAPIFamilies[familyOf(subject)],
		Origin:         originNames[originSDK],
		Caller:         callerNames[callerNone],
		CallbackID:     id,
		DeliverSubject: extractDeliverSubject(payload),
	})
}

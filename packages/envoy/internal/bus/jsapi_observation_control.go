//go:build envoy_observation_test

package bus

import (
	"cmp"
	"encoding/json"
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

func apiCountsOff(bank *JetStreamAPIBank) bool {
	apiObservation.RLock()
	off := apiObservationCountsBuild == "off" || apiObservation.off[bank]
	apiObservation.RUnlock()
	return off
}

func observeAPI(bank *JetStreamAPIBank, boundary string, family, origin uint8, caller JetStreamCaller, code uint16) {
	apiObservation.RLock()
	hook := apiObservation.hook
	apiObservation.RUnlock()
	if hook != nil {
		hook(APIObservation{Bank: bank, Boundary: boundary, Family: jetStreamAPIFamilies[family], Origin: originNames[origin], Caller: callerNames[caller], Code: jetStreamAPICodes[code]})
	}
}

func reportAPI(event APIObservation) {
	apiObservation.RLock()
	hook := apiObservation.hook
	apiObservation.RUnlock()
	if hook != nil {
		hook(event)
	}
}

func observeAPIOperation(bank *JetStreamAPIBank, key operationKey) {
	reportAPI(APIObservation{Bank: bank, Boundary: "api-operation-settled", Caller: callerNames[key.caller], Kind: kindNames[key.kind], Outcome: outcomeNames[key.outcome], Code: jetStreamAPICodes[key.code]})
}

// observeAPICutCopied reports the api-cut-copied boundary of the bank's cut taken at at, after the
// bank's mutex is released: the boundary's labels, the cut's timestamp as its series serves it
// (cutSeconds), and owners, the owner ledger copied in the cut's critical section. It builds the
// report only for an installed hook.
func observeAPICutCopied(bank *JetStreamAPIBank, at time.Time, owners apiOwnerCut) {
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
	})
}

func observeAPIPage(boundary string, offset int, err error) {
	event := APIObservation{Boundary: boundary, Family: "CONSUMER.NAMES", Origin: "raw", Caller: "stream_subjects", Offset: &offset}
	if err != nil {
		event.Error = err.Error()
	}
	reportAPI(event)
}

func observeAPIPeriodic(client *Client) {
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

func observeSDKRequestBeforeAccounting(tb apiTraceBank, subject string, payload []byte) uint64 {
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

func observeSDKRequestHookReturned(tb apiTraceBank, subject string, payload []byte, id uint64) {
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

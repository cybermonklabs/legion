package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/metrics"
)

// The series of the JetStream API counter bank (docs/architecture.md, "JetStream API requests",
// "JetStream API families and callers" and "The counter bank"), each written at a scrape from one
// cut of the bank (JetStreamAPIBank.Register). The four counters serve each combination of their
// labels from its first count in the process's lifetime; the balance of every family, the cut's
// timestamp and cut_valid are served from the start. The lifetime they are read with,
// metrics.LifetimeIDMetric and metrics.LifetimeStartMetric, is the process's one registration
// (metrics.RegisterProcessLifetime), never the bank's.
const (
	JetStreamAPIAttemptsMetric       = "envoy_jetstream_api_attempts_total"
	JetStreamAPIAnswersMetric        = "envoy_jetstream_api_answers_total"
	JetStreamAPIRawRefusalsMetric    = "envoy_jetstream_api_raw_refusals_total"
	JetStreamOperationOutcomesMetric = "envoy_jetstream_operation_outcomes_total"
	JetStreamAPIBalanceMetric        = "envoy_jetstream_api_unresolved_balance"
	JetStreamAPICutTimestampMetric   = "envoy_jetstream_api_cut_timestamp_seconds"
	JetStreamAPICutValidMetric       = "envoy_jetstream_api_cut_valid"
)

// jetStreamAPIPrefix begins the subject of every JetStream API request: no program of this module
// sets an API prefix or a domain of its own.
const jetStreamAPIPrefix = "$JS.API."

// apiFamily is one family of JetStream API requests: its operation, the tokens of the subject
// after jetStreamAPIPrefix, and the tokens after the operation that the pinned server's
// subscription for it takes, a stream, a consumer or a subject, which no family names.
type apiFamily struct {
	operation string
	// names is how many tokens the subscription takes after the operation, and more whether it
	// takes any number of tokens after those too (a subscription ending in `>`).
	names int
	more  bool
}

// apiFamilies is the family table: each request family nats-server v2.15.1, the module's pin,
// answers, by the subscription it answers it on (server/jetstream_api.go's subjects: the API
// handlers, the clustered meta leader's, each stream's direct get and each consumer's reset). No
// operation is the first tokens of another's, so a subject is of one family at most.
// `$JS.API.CONSUMER.MSG.NEXT.` is no API request but a pull's request for messages, which no
// observer counts (docs/architecture.md, "JetStream API requests"), so it is no family here. The
// SDK and raw observers and a reading of a recorder of `$JS.API.>` take a request's family from
// this one table (JetStreamAPIFamily).
var apiFamilies = [...]apiFamily{
	{operation: "INFO"},
	{operation: "STREAM.CREATE", names: 1},
	{operation: "STREAM.UPDATE", names: 1},
	{operation: "STREAM.NAMES"},
	{operation: "STREAM.LIST"},
	{operation: "STREAM.INFO", names: 1},
	{operation: "STREAM.DELETE", names: 1},
	{operation: "STREAM.PURGE", names: 1},
	{operation: "STREAM.SNAPSHOT", names: 1},
	{operation: "STREAM.RESTORE", names: 1},
	{operation: "STREAM.MSG.DELETE", names: 1},
	{operation: "STREAM.MSG.GET", names: 1},
	{operation: "STREAM.PEER.REMOVE", names: 1},
	{operation: "STREAM.PEER.EVACUATE", names: 1},
	{operation: "STREAM.CANCEL_MOVE", names: 1},
	{operation: "STREAM.LEADER.STEPDOWN", names: 1},
	// A direct get names its stream, and the last message of a subject also that subject.
	{operation: "DIRECT.GET", names: 1, more: true},
	// A consumer create names its stream, then its consumer and the consumer's filter subject.
	{operation: "CONSUMER.CREATE", names: 1, more: true},
	{operation: "CONSUMER.DURABLE.CREATE", names: 2},
	{operation: "CONSUMER.NAMES", names: 1},
	{operation: "CONSUMER.LIST", names: 1},
	{operation: "CONSUMER.INFO", names: 2},
	{operation: "CONSUMER.DELETE", names: 2},
	{operation: "CONSUMER.PAUSE", names: 2},
	{operation: "CONSUMER.UNPIN", names: 2},
	{operation: "CONSUMER.RESET", names: 2},
	{operation: "CONSUMER.LEADER.STEPDOWN", names: 2},
	{operation: "CONSUMER.PEER.REMOVE", names: 2},
	{operation: "CONSUMER.PEER.EVACUATE", names: 2},
	{operation: "META.LEADER.STEPDOWN"},
	{operation: "META.RESCUE"},
	{operation: "SERVER.REMOVE"},
	{operation: "SERVER.EVACUATE"},
	{operation: "ACCOUNT.PURGE", names: 1},
	{operation: "ACCOUNT.STREAM.MOVE", names: 2},
	{operation: "ACCOUNT.STREAM.CANCEL_MOVE", names: 2},
}

// familyOther is the family of a subject no family of the table takes, and familyCount the number
// of families, other among them.
const (
	familyOther = uint8(len(apiFamilies))
	familyCount = len(apiFamilies) + 1
)

// familyDirectGet is DIRECT.GET's family, whose answers take their code from a header alone.
var familyDirectGet = slices.IndexFunc(apiFamilies[:], func(f apiFamily) bool { return f.operation == "DIRECT.GET" })

// jetStreamAPIFamilies is the family label's list: each family's operation, in the table's order,
// then other.
var jetStreamAPIFamilies = func() []string {
	names := make([]string, 0, familyCount)
	for _, f := range apiFamilies {
		names = append(names, f.operation)
	}
	return append(names, metrics.Other)
}()

// JetStreamAPIFamily is the family of a request on subject, as the family label names it: the
// family whose subscription on the pinned server takes the subject, by its operation and the number
// of tokens after it, or other for a subject no family takes, one outside `$JS.API.` or a
// `$JS.API.CONSUMER.MSG.NEXT.` among them.
func JetStreamAPIFamily(subject string) string {
	return jetStreamAPIFamilies[familyOf(subject)]
}

// familyOf is the family of a request on subject (JetStreamAPIFamily), as the bank keeps it.
func familyOf(subject string) uint8 {
	rest, ok := strings.CutPrefix(subject, jetStreamAPIPrefix)
	if !ok {
		return familyOther
	}
	for i, f := range apiFamilies {
		after, ok := strings.CutPrefix(rest, f.operation)
		if !ok {
			continue
		}
		if after == "" {
			if f.names == 0 {
				return uint8(i)
			}
			return familyOther
		}
		names, ok := strings.CutPrefix(after, ".")
		if !ok {
			// The subject's token only begins with the operation's last token.
			continue
		}
		if f.names == 0 || names == "" || names[0] == '.' || strings.HasSuffix(names, ".") || strings.Contains(names, "..") {
			return familyOther
		}
		if n := strings.Count(names, ".") + 1; n == f.names || f.more && n > f.names {
			return uint8(i)
		}
		return familyOther
	}
	return familyOther
}

// JetStreamCaller is the fixed caller of a raw request or of a repository operation: each raw
// one-request sender and each operation of the inventory takes one of these values, and each
// value counts one fixed thing, never a caller a request or a goroutine carries. The one
// exception is CallerKeptLane: the listener's kept lane passes it at each of its own call sites
// (the senders' ...By forms, such as NextStoredMessageBy and PublishStoredAckKeptForBy), so each
// request and publish the kept lane makes counts under it and under no sender's own caller. An
// SDK request has no caller: its trace names none.
type JetStreamCaller uint8

// The callers of a raw request or an operation (docs/architecture.md, "JetStream API families and
// callers"). A value outside them counts as CallerOther.
const (
	CallerSessionConsumers JetStreamCaller = iota + 1
	CallerStoredPublish
	CallerAsyncPublish
	CallerKV
	CallerDurable
	CallerStreamState
	CallerStoredRead
	CallerKeptLane
	CallerCensus
	CallerSpentProofs
	CallerStreamSubjects
	CallerMCPBridge
	CallerTail
	CallerOther
)

// callerNone is the caller of every SDK request, which no raw request or operation takes.
const callerNone JetStreamCaller = 0

// callerNames is the caller label's list: none, the SDK's, then each caller of a raw request or an
// operation, ending in other.
var callerNames = [...]string{
	callerNone:             "none",
	CallerSessionConsumers: "session_consumers",
	CallerStoredPublish:    "stored_publish",
	CallerAsyncPublish:     "async_publish",
	CallerKV:               "kv",
	CallerDurable:          "durable",
	CallerStreamState:      "stream_state",
	CallerStoredRead:       "stored_read",
	CallerKeptLane:         "kept_lane",
	CallerCensus:           "census",
	CallerSpentProofs:      "spent_proofs",
	CallerStreamSubjects:   "stream_subjects",
	CallerMCPBridge:        "mcp_bridge",
	CallerTail:             "tail",
	CallerOther:            metrics.Other,
}

// raw is the caller c as a raw request or an operation counts it: CallerOther for a value outside
// the list, the SDK's none among them.
func (c JetStreamCaller) raw() JetStreamCaller {
	if c < CallerSessionConsumers || c > CallerOther {
		return CallerOther
	}
	return c
}

// The origins of a request: an SDK trace's, or a raw one-request sender's.
const (
	originSDK uint8 = iota
	originRaw
)

// originNames is the origin label's list.
var originNames = [...]string{originSDK: "sdk", originRaw: "raw", 2: metrics.Other}

// JetStreamOperationKind is what a repository operation does: an API operation, or a publish to a
// stream.
type JetStreamOperationKind uint8

// The kinds of an operation. A value outside them counts as other.
const (
	OperationAPI JetStreamOperationKind = iota
	OperationPublish
)

// kindNames is the kind label's list.
var kindNames = [...]string{OperationAPI: "api", OperationPublish: "publish", 2: metrics.Other}

// kind is k as an operation counts it, other for a value outside the list.
func (k JetStreamOperationKind) kind() uint8 {
	if int(k) >= len(kindNames)-1 {
		return uint8(len(kindNames) - 1)
	}
	return uint8(k)
}

// The outcomes of an operation, by what it returned.
const (
	outcomeSuccess uint8 = iota
	outcomeCodedError
	outcomeReturnedError
)

// outcomeNames is the outcome label's list.
var outcomeNames = [...]string{outcomeSuccess: "success", outcomeCodedError: "coded_error", outcomeReturnedError: "returned_error", 3: metrics.Other}

// The causes of a proved raw refusal: the send call's own no-publish result (refusalCause).
const (
	causeDraining uint8 = iota
	causeMaxPayload
	causeReconnectBuffer
)

// causeNames is the cause label's list.
var causeNames = [...]string{causeDraining: "draining", causeMaxPayload: "max_payload", causeReconnectBuffer: "reconnect_buffer", 3: metrics.Other}

// refusalCause is the cause sendErr, a raw request's send call's own result, proves the request
// was refused for before it was published, and whether it proves one: a draining connection, a
// payload over the server's maximum or a full reconnect buffer, each from nats.go's own error,
// however wrapped. No other result proves a refusal, a later confirmation, permission, timeout or
// decoding error among them, and none counts one.
func refusalCause(sendErr error) (uint8, bool) {
	switch {
	case errors.Is(sendErr, nats.ErrConnectionDraining):
		return causeDraining, true
	case errors.Is(sendErr, nats.ErrMaxPayload):
		return causeMaxPayload, true
	case errors.Is(sendErr, nats.ErrReconnectBufExceeded):
		return causeReconnectBuffer, true
	}
	return 0, false
}

// The code list's numeric API error codes: the err_code of every JetStream API error of
// nats-server v2.15.1's schema (server/errors.json), which are each number from firstAPIErrorCode
// to lastAPIErrorCode (testdata/jetstream-error-codes-v2.15.1.json,
// TestTheAnswerCodesAreThePinnedServersErrorCodes).
const (
	firstAPIErrorCode = 10002
	lastAPIErrorCode  = 10228
)

// directGetStatuses are the statuses of a DIRECT.GET answer's Status header that the code list
// names: no message (404), a bad request (408), a required API level (412), too many results (413)
// and a server error (500). The pinned server also answers 429 for too many requests, and 204 at
// the end of a batch, which no request of this module asks for; each counts as other.
var directGetStatuses = [...]int{404, 408, 412, 413, 500}

// The places of the code list (jetStreamAPICodes): none, each API error code in order, each
// DIRECT.GET status, then other.
const (
	codeNone        uint16 = 0
	codeFirstError  uint16 = 1
	codeFirstStatus        = codeFirstError + lastAPIErrorCode - firstAPIErrorCode + 1
	codeOther              = codeFirstStatus + uint16(len(directGetStatuses))
)

// jetStreamAPICodes is the code label's list.
var jetStreamAPICodes = func() []string {
	codes := make([]string, 0, codeOther+1)
	codes = append(codes, "none")
	for code := firstAPIErrorCode; code <= lastAPIErrorCode; code++ {
		codes = append(codes, strconv.Itoa(code))
	}
	for _, status := range directGetStatuses {
		codes = append(codes, strconv.Itoa(status))
	}
	return append(codes, metrics.Other)
}()

// errorCode is the place of an API error code n in the code list, and whether the list names it.
func errorCode(n int) (uint16, bool) {
	if n < firstAPIErrorCode || n > lastAPIErrorCode {
		return codeOther, false
	}
	return codeFirstError + uint16(n-firstAPIErrorCode), true
}

// statusCode is the place of a DIRECT.GET status n in the code list, and whether the list names it.
func statusCode(n int) (uint16, bool) {
	if i := slices.Index(directGetStatuses[:], n); i >= 0 {
		return codeFirstStatus + uint16(i), true
	}
	return codeOther, false
}

// answerCode is the code of an answer, its payload and header, to a request of family: for a
// DIRECT.GET, its Status header alone, since its body is the stored message, never read for an
// error even where it is JSON holding one; for any other, its JSON error's err_code (replyCode).
func answerCode(family uint8, payload []byte, header nats.Header) uint16 {
	if int(family) != familyDirectGet {
		return replyCode(payload)
	}
	status := header.Get("Status")
	if status == "" {
		return codeNone
	}
	n, err := strconv.Atoi(status)
	if err != nil {
		return codeOther
	}
	code, _ := statusCode(n)
	return code
}

// errorKey is the key of an API answer's error object, as its JSON writes it. An answer whose body
// does not hold it has no error object, so it is not decoded.
var errorKey = []byte(`"error"`)

// replyCode is the code of an ordinary API answer with the body payload: none for one with no
// error object, the error's err_code where the code list names it, and other for an err_code it
// does not name, an error with no err_code, or a body that holds the key and is not JSON.
func replyCode(payload []byte) uint16 {
	if !bytes.Contains(payload, errorKey) {
		return codeNone
	}
	var reply struct {
		Error *struct {
			ErrCode int `json:"err_code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &reply); err != nil {
		return codeOther
	}
	if reply.Error == nil {
		return codeNone
	}
	code, _ := errorCode(reply.Error.ErrCode)
	return code
}

// The combinations each counter of the bank counts, by the places of their labels' values.
type (
	attemptKey struct{ family, origin, caller uint8 }
	answerKey  struct {
		family, origin, caller uint8
		code                   uint16
	}
	refusalKey   struct{ family, caller, cause uint8 }
	operationKey struct {
		caller, kind, outcome uint8
		code                  uint16
	}
)

// sparseCounts is one counter's counts: each combination counted so far, in the order of its first
// count, with its count. A combination keeps its place and its key never changes, so a cut shares
// the keys counted so far and copies their counts alone.
type sparseCounts[K comparable] struct {
	index  map[K]int
	keys   []K
	counts []uint64
}

// add counts one more of k, and reports whether its count went past the largest uint64 and wrapped
// back to 0.
func (s *sparseCounts[K]) add(k K) bool {
	i, ok := s.index[k]
	if !ok {
		if s.index == nil {
			s.index = map[K]int{}
		}
		i = len(s.keys)
		s.index[k] = i
		s.keys = append(s.keys, k)
		s.counts = append(s.counts, 0)
	}
	s.counts[i]++
	return s.counts[i] == 0
}

// sparseCut is a copy of a counter's counts: the keys are shared with the counter, whose places
// below their number never change, and capped, so no later count reaches them.
type sparseCut[K comparable] struct {
	keys   []K
	counts []uint64
}

// cut copies s's counts.
func (s *sparseCounts[K]) cut() sparseCut[K] {
	return sparseCut[K]{keys: s.keys[:len(s.keys):len(s.keys)], counts: slices.Clone(s.counts)}
}

// familyTotals are one family's A, R and F: its attempts, its answers summed over their codes, and
// its proved raw refusals.
type familyTotals struct {
	attempts, answers, refusals uint64
}

// balance is the family's B = A − R − F, and whether R + F ≤ A, as a valid cut holds for every
// family. Where R + F passes A, or the largest uint64, there is no such B.
func (t familyTotals) balance() (uint64, bool) {
	resolved, carry := bits.Add64(t.answers, t.refusals, 0)
	if carry != 0 || resolved > t.attempts {
		return 0, false
	}
	return t.attempts - resolved, true
}

// JetStreamAPIBank is a process's JetStream API counter bank (docs/architecture.md, "The counter
// bank"): for each family the cumulative attempts A, answers R and proved raw refusals F, with
// their origin, caller and code subcounts, and the outcomes of the repository's operations, apart
// from every request count. Each event updates the bank under one short mutex, which no send,
// network operation, wait, trace or test gate holds: a writer reads an answer's code before it
// takes the mutex and returns as soon as it has counted. A cut (Register) copies every field, the
// wall-clock time and the process lifetime under that mutex, and its balances come from that copy.
// The observation build's owner ledger (jsapi_observation_control.go) counts each SDK request's
// source and subject in the same critical section; normal builds keep no owner, and the ledger
// field is empty.
//
// NewJetStreamAPIBank puts the bank at zero with the lifetime of the process's identity, before any
// event can arrive, so a program builds it and installs its observers before its first request and
// registers it on its registry when it has one. Nothing is kept for a request: no id, no state,
// and no caller but the fixed one its writer passes. A nil bank counts nothing, so a program, or a
// test, that installs none sends the same requests.
type JetStreamAPIBank struct {
	lifetime string
	start    time.Time
	// now is the wall clock each cut reads, under the mutex.
	now func() time.Time
	// owners is guarded by mu. It is declared before mu, never last, so its empty normal-build
	// type adds no padding to the bank.
	owners apiOwnerLedger

	mu         sync.Mutex
	attempts   sparseCounts[attemptKey]
	answers    sparseCounts[answerKey]
	refusals   sparseCounts[refusalKey]
	operations sparseCounts[operationKey]
	totals     [familyCount]familyTotals
	// overflowed holds that a count went past the largest uint64 in this lifetime, so no later
	// cut of it is valid.
	overflowed bool
}

// NewJetStreamAPIBank is the bank of the process whose one identity is process, at zero, with its
// lifetime's id and start. It registers nothing: the process registers its lifetime once
// (metrics.RegisterProcessLifetime), and the bank its own series (Register).
func NewJetStreamAPIBank(process *metrics.ProcessIdentity) *JetStreamAPIBank {
	stamp := process.Snapshot()
	return &JetStreamAPIBank{lifetime: stamp.Lifetime(), start: stamp.Start(), now: time.Now}
}

// SDKAttempt counts an attempt of an SDK request on subject, as a JetStream context's trace reports
// it (ClientTrace.RequestSent): origin sdk, caller none. It names no owner.
func (b *JetStreamAPIBank) SDKAttempt(subject string) { b.sdkAttempt(subject, apiOwner{}) }

// SDKAnswer counts an answer to an SDK request on subject, as a JetStream context's trace reports
// it (ClientTrace.ResponseReceived), by its code (answerCode). A request that gets no answer, at a
// timeout, a no-responders, a denial or a closed connection, reaches no answer and no refusal. It
// names no owner.
func (b *JetStreamAPIBank) SDKAnswer(subject string, payload []byte, header nats.Header) {
	b.sdkAnswer(subject, payload, header, apiOwner{})
}

// sdkAttempt is SDKAttempt with the owner a trace names (apiTraceBank).
func (b *JetStreamAPIBank) sdkAttempt(subject string, owner apiOwner) {
	if b == nil {
		return
	}
	b.countAttempt(subject, familyOf(subject), originSDK, callerNone, owner)
}

// sdkAnswer is SDKAnswer with the owner a trace names (apiTraceBank).
func (b *JetStreamAPIBank) sdkAnswer(subject string, payload []byte, header nats.Header, owner apiOwner) {
	if b == nil {
		return
	}
	family := familyOf(subject)
	b.countAnswer(subject, family, originSDK, callerNone, answerCode(family, payload, header), owner)
}

// RawAttempt counts the attempt of a raw request on subject that a one-request sender of this
// repository makes, at its own send boundary, under its fixed caller, and answers the attempt,
// through which the same boundary counts the request's answer or its proved refusal.
func (b *JetStreamAPIBank) RawAttempt(caller JetStreamCaller, subject string) RawAPIAttempt {
	if b == nil {
		return RawAPIAttempt{}
	}
	attempt := RawAPIAttempt{bank: b, family: familyOf(subject), caller: caller.raw()}
	b.countAttempt(subject, attempt.family, originRaw, attempt.caller, apiOwner{})
	return attempt
}

// RawAPIAttempt is a raw request's attempt that its send boundary counted (RawAttempt). Only it
// counts the request's answer or refusal, so no refusal counts against an attempt the boundary did
// not count. It holds the bank, the family and the caller, and no state of the request.
type RawAPIAttempt struct {
	bank   *JetStreamAPIBank
	family uint8
	caller JetStreamCaller
}

// Answered counts the answer the request's boundary received, its payload and header, by its code
// (answerCode).
func (a RawAPIAttempt) Answered(payload []byte, header nats.Header) {
	if a.bank == nil {
		return
	}
	a.bank.countAnswer("", a.family, originRaw, a.caller, answerCode(a.family, payload, header), apiOwner{})
}

// Refused counts the request's proved no-publish refusal, F, where sendErr, the boundary's send
// call's own result, proves one (refusalCause), and counts nothing otherwise.
func (a RawAPIAttempt) Refused(sendErr error) {
	cause, proved := refusalCause(sendErr)
	if a.bank == nil || !proved {
		return
	}
	b := a.bank
	observeAPI(b, "api-raw-refusal-before-accounting", "", a.family, originRaw, a.caller, codeNone)
	if !apiCountsOff(b) {
		b.mu.Lock()
		totals := &b.totals[a.family]
		totals.refusals++
		wrapped := b.refusals.add(refusalKey{family: a.family, caller: uint8(a.caller), cause: cause})
		b.overflowed = b.overflowed || wrapped || totals.refusals == 0
		b.mu.Unlock()
	}
	observeAPI(b, "api-raw-refusal-accounted", "", a.family, originRaw, a.caller, codeNone)
}

// OperationSucceeded counts a repository operation of caller and kind that returned no error:
// outcome success, code none.
func (b *JetStreamAPIBank) OperationSucceeded(caller JetStreamCaller, kind JetStreamOperationKind) {
	b.countOperation(caller, kind, outcomeSuccess, codeNone)
}

// OperationCodedError counts a repository operation of caller and kind that returned a coded API
// error: outcome coded_error, with the error's code, an API error code or a DIRECT.GET status, or
// other for one the code list does not name.
func (b *JetStreamAPIBank) OperationCodedError(caller JetStreamCaller, kind JetStreamOperationKind, code int) {
	listed, ok := errorCode(code)
	if !ok {
		listed, _ = statusCode(code)
	}
	b.countOperation(caller, kind, outcomeCodedError, listed)
}

// OperationReturnedError counts a repository operation of caller and kind that returned an error
// with no API code: outcome returned_error, code none.
func (b *JetStreamAPIBank) OperationReturnedError(caller JetStreamCaller, kind JetStreamOperationKind) {
	b.countOperation(caller, kind, outcomeReturnedError, codeNone)
}

// countAttempt counts an attempt on subject of family from origin and caller, and owner's attempt
// in the owner ledger in the same critical section.
func (b *JetStreamAPIBank) countAttempt(subject string, family, origin uint8, caller JetStreamCaller, owner apiOwner) {
	observeAPIAttemptBeforeAccounting(b)
	if !apiCountsOff(b) {
		b.mu.Lock()
		totals := &b.totals[family]
		totals.attempts++
		wrapped := b.attempts.add(attemptKey{family: family, origin: origin, caller: uint8(caller)})
		b.overflowed = b.overflowed || wrapped || totals.attempts == 0
		b.owners.attempt(owner)
		b.mu.Unlock()
	}
	observeAPI(b, "api-attempt-recorded", subject, family, origin, caller, codeNone)
}

// countAnswer counts an answer to a request on subject ("" where the caller has none in hand) of
// family from origin and caller, by its code, and owner's answer in the owner ledger in the same
// critical section.
func (b *JetStreamAPIBank) countAnswer(subject string, family, origin uint8, caller JetStreamCaller, code uint16, owner apiOwner) {
	observeAPI(b, "api-answer-before-accounting", subject, family, origin, caller, code)
	if !apiCountsOff(b) {
		b.mu.Lock()
		totals := &b.totals[family]
		totals.answers++
		wrapped := b.answers.add(answerKey{family: family, origin: origin, caller: uint8(caller), code: code})
		b.overflowed = b.overflowed || wrapped || totals.answers == 0
		b.owners.answer(owner)
		b.mu.Unlock()
	}
	observeAPI(b, "api-answer-accounted", subject, family, origin, caller, code)
}

// countOperation counts an operation's outcome, apart from every request count.
func (b *JetStreamAPIBank) countOperation(caller JetStreamCaller, kind JetStreamOperationKind, outcome uint8, code uint16) {
	if b == nil {
		return
	}
	key := operationKey{caller: uint8(caller.raw()), kind: kind.kind(), outcome: outcome, code: code}
	observeAPIOperationBeforeAccounting(b)
	if !apiCountsOff(b) {
		b.mu.Lock()
		wrapped := b.operations.add(key)
		b.overflowed = b.overflowed || wrapped
		b.mu.Unlock()
	}
	observeAPIOperation(b, key)
}

// jetStreamCut is one cut of a bank: a copy of every field, taken under the bank's mutex with the
// wall-clock time it read there and the process lifetime. Nothing in it changes after the cut.
type jetStreamCut struct {
	lifetime   string
	start      time.Time
	at         time.Time
	attempts   sparseCut[attemptKey]
	answers    sparseCut[answerKey]
	refusals   sparseCut[refusalKey]
	operations sparseCut[operationKey]
	totals     [familyCount]familyTotals
	overflowed bool
}

// cut is a cut of the bank, the one event-consistent copy a scrape serves. The owner ledger is cut
// under the same mutex, and reported with the cut's time once the mutex is released
// (observeAPICutCopied).
func (b *JetStreamAPIBank) cut() jetStreamCut {
	observeAPICutBeforeCopy(b)
	b.mu.Lock()
	c := jetStreamCut{
		lifetime:   b.lifetime,
		start:      b.start,
		at:         b.now(),
		attempts:   b.attempts.cut(),
		answers:    b.answers.cut(),
		refusals:   b.refusals.cut(),
		operations: b.operations.cut(),
		totals:     b.totals,
		overflowed: b.overflowed,
	}
	owners := b.owners.cut()
	b.mu.Unlock()
	observeAPICutCopied(b, c.at, owners)
	return c
}

// cutSeconds is a cut's time at as the cut's timestamp series serves it: UTC wall-clock Unix
// seconds.
func cutSeconds(at time.Time) float64 {
	return float64(at.Unix()) + float64(at.Nanosecond())/1e9
}

// valid reports whether a reading may take the cut: no count of its lifetime went past the largest
// uint64, its time is not before the lifetime's start, and every family's R + F is at most its A.
func (c *jetStreamCut) valid() bool {
	if c.overflowed || c.at.Before(c.start) {
		return false
	}
	for _, t := range c.totals {
		if _, ok := t.balance(); !ok {
			return false
		}
	}
	return true
}

// Register registers the bank's series on r, each written at a scrape from one cut: the four
// counters, each combination served from its first count (metrics.NewSparseSnapshotCounter), and
// from the start the balance of every family, the cut's timestamp and cut_valid. A cut that is not
// valid is served as the bank holds it, never clamped or repaired: a balance below 0 as that
// negative number, a wrapped count as its wrapped value, and the time the clock read, with
// cut_valid 0. It registers no lifetime series.
func (b *JetStreamAPIBank) Register(r *metrics.Registry) {
	family := metrics.Label{Name: "family", Values: jetStreamAPIFamilies}
	origin := metrics.Label{Name: "origin", Values: originNames[:]}
	sdkOrRawCaller := metrics.Label{Name: "caller", Values: callerNames[:]}
	rawCaller := metrics.Label{Name: "caller", Values: callerNames[CallerSessionConsumers:]}
	code := metrics.Label{Name: "code", Values: jetStreamAPICodes}
	attempts := metrics.NewSparseSnapshotCounter(JetStreamAPIAttemptsMetric,
		"JetStream API request attempts, A of the counter bank: each SDK trace's RequestSent (origin sdk, caller none) and each raw sender's send (origin raw, its fixed caller), each combination served from its first count in the process lifetime",
		family, origin, sdkOrRawCaller)
	answers := metrics.NewSparseSnapshotCounter(JetStreamAPIAnswersMetric,
		"Answers to counted JetStream API attempts, R of the counter bank summed over code: an answer's JSON error err_code, none with no error, a DIRECT.GET answer's Status header alone, each combination served from its first count in the process lifetime",
		family, origin, sdkOrRawCaller, code)
	refusals := metrics.NewSparseSnapshotCounter(JetStreamAPIRawRefusalsMetric,
		"Proved no-publish refusals of counted raw JetStream API attempts, F of the counter bank, by the send call's own result, each combination served from its first count in the process lifetime",
		family, rawCaller, metrics.Label{Name: "cause", Values: causeNames[:]})
	operations := metrics.NewSparseSnapshotCounter(JetStreamOperationOutcomesMetric,
		"Final returned outcomes of this repository's inventoried JetStream operations, once each, apart from every request count; code describes the returned value; each combination served from its first count in the process lifetime",
		rawCaller, metrics.Label{Name: "kind", Values: kindNames[:]}, metrics.Label{Name: "outcome", Values: outcomeNames[:]}, code)
	balance := metrics.NewSnapshotGauge(JetStreamAPIBalanceMetric,
		"B = A - R - F of each family at the counter bank's cut: unresolved observation evidence, never requests in flight",
		family)
	timestamp := metrics.NewSnapshotGauge(JetStreamAPICutTimestampMetric,
		"The UTC wall-clock time, in Unix seconds, of the counter bank's cut this scrape's JetStream API series were copied at")
	valid := metrics.NewSnapshotGauge(JetStreamAPICutValidMetric,
		"1 for a coherent cut of the counter bank; 0 for a cut with R + F > A for a family, an overflowed counter or an invalid timestamp, which a reading takes as no cut")

	r.NewSnapshotCollector(func(s *metrics.SnapshotSamples) {
		c := b.cut()
		for i, k := range c.attempts.keys {
			s.Uint(attempts, c.attempts.counts[i], jetStreamAPIFamilies[k.family], originNames[k.origin], callerNames[k.caller])
		}
		for i, k := range c.answers.keys {
			s.Uint(answers, c.answers.counts[i], jetStreamAPIFamilies[k.family], originNames[k.origin], callerNames[k.caller], jetStreamAPICodes[k.code])
		}
		for i, k := range c.refusals.keys {
			s.Uint(refusals, c.refusals.counts[i], jetStreamAPIFamilies[k.family], callerNames[k.caller], causeNames[k.cause])
		}
		for i, k := range c.operations.keys {
			s.Uint(operations, c.operations.counts[i], callerNames[k.caller], kindNames[k.kind], outcomeNames[k.outcome], jetStreamAPICodes[k.code])
		}
		for f, t := range c.totals {
			if v, ok := t.balance(); ok {
				s.Uint(balance, v, jetStreamAPIFamilies[f])
			} else {
				s.Float(balance, float64(t.attempts)-float64(t.answers)-float64(t.refusals), jetStreamAPIFamilies[f])
			}
		}
		s.Float(timestamp, cutSeconds(c.at))
		cutValid := uint64(0)
		if c.valid() {
			cutValid = 1
		}
		s.Uint(valid, cutValid)
	}, attempts, answers, refusals, operations, balance, timestamp, valid)
}

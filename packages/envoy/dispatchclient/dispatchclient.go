// Package dispatchclient is the one Dispatch client of the Go dispatch command and of Legion's
// launcher. It sends the declared requests of dispatchwire/tools with their dispatchwire types, checks
// each route against the OpenAPI document that lists it, fixes the write mode once, and keeps one
// retry rule: reads and keyed writes go again after the fixed pauses of 1, 2, 4 and 8 seconds, with
// the same key and the same credential, honouring Retry-After, under one deadline for the whole call.
// It imports no package that assembles the server.
package dispatchclient

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Doer sends one HTTP exchange with the caller's credential attached, and never sends it again by
// itself. The command and the launcher send through the same Doer.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Clock gives the time and the timers of every deadline and pause, so tests move time themselves.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// Mode is the write mode that a command fixes once, before its first write, from the server's
// declaration x-dispatch-invocations in the public document.
type Mode string

const (
	// Keyed sends each write with an Idempotency-Key of its own and no invocation headers.
	Keyed Mode = "keyed"
	// Invocations sends each write of a call with the invocation's id and digest and a step key
	// derived from the invocation id and the step's name.
	Invocations Mode = "invocations"
)

// Invocation is one call of a command that makes several writes: its id and the digest of its
// canonical command and parsed input, file bytes included (parent R11, spec R26).
type Invocation struct {
	ID     string
	Digest string
}

// Request is one request of a declared step. Route comes from the step's declaration. Path fills
// the route's {name} parameters and Query holds the query keys. Body takes Multipart, *Multipart,
// a dispatchwire value encoded as JSON, or nil. Key is the Idempotency-Key of a write and
// Invocation adds its invocation headers. Keyless writes send neither and get one attempt.
// Recipients asks a write for its recipients with the Prefer value dispatchwire.RecipientPreference;
// an answer that applies it holds the written value in its value member, which Send decodes into
// answer, and Answer.Body keeps the whole answer with its write_recipients member.
// RetryTokenNotChecked lets a keyed write repeat a token check refusal at the server's Retry-After
// or after one second if it supplies no usable wait. RetryDeadlineMargin is the end of the call's
// deadline in which no retry starts: a wait that would end inside it, or a timer that wakes inside
// it, returns the last answer instead.
type Request struct {
	Route                tools.Route
	Path                 map[string]string
	Query                url.Values
	Body                 any
	Key                  string
	Keyless              bool
	Recipients           bool
	Invocation           *Invocation
	RetryTokenNotChecked bool
	RetryDeadlineMargin  time.Duration
}

// ResultRecordBound is the one bound of `dispatch result record --project`, the command that a CI
// job runs to record a spec check's result: each call that the command makes ends within it.
const ResultRecordBound = contracts.SpecCheckResultBound

// ResultRecordReserve is the end of ResultRecordBound in which `dispatch result record --project`
// starts no retry, its RetryDeadlineMargin: two waits of the server's token check of 5 seconds
// each, one wait of its proof spend of 2 seconds and a margin of 2 seconds.
const ResultRecordReserve = 14 * time.Second

// Answer is the server's answer to one request: its status, its headers and its body as sent.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// Outcome is what a write did, as a step reports it (spec R26): yes, answer_lost, no, unknown or
// conflict.
type Outcome string

const (
	// Applied means that the write landed and its answer was read.
	Applied Outcome = "yes"
	// AnswerLost means that the write landed and its answer was lost.
	AnswerLost Outcome = "answer_lost"
	// NotApplied means that the server refused the write and nothing changed.
	NotApplied Outcome = "no"
	// Unknown means that no answer settled whether the write landed.
	Unknown Outcome = "unknown"
	// Conflict means that the key or the invocation holds another input, or a read that builds the
	// step changed, and the step did not run.
	Conflict Outcome = "conflict"
)

// Error is a failed request. Problem is the server's RFC 9457 problem, or one that the client
// made, such as SERVER_LACKS_OPERATION after a fresh read of the document. Outcome says what a
// write did. Sent is false when the request reached no Dispatch server. Body holds the server's
// refusal bytes, including operation-specific fields. Airlock holds details of an egress proxy
// refusal if the proxy itself answered.
type Error struct {
	Problem dispatchwire.Problem
	Body    []byte
	Outcome Outcome
	Sent    bool
	Airlock *AirlockRefusal
}

func (e *Error) Error() string { return e.Problem.Detail }

// Client sends declared and raw requests. Send checks req.Route against Index, sends under the one
// retry rule and, on a success, decodes the body into answer, a pointer to a dispatchwire type, when
// answer is not nil; a failure is an *Error. Raw sends the caller's bytes to the caller's route with
// no skew check and no invocation, and sends again only once, after a 401 BROKER_TOKEN_NOT_ACTIVE.
// Mode reads the write mode once and keeps it for the call: it takes the public document that the
// client's Index read from the server in the call, and reads that document itself only when the
// Index read none.
type Client interface {
	Send(ctx context.Context, req Request, answer any) (Answer, error)
	Raw(ctx context.Context, method, path string, header http.Header, body []byte) (Answer, error)
	Mode(ctx context.Context) (Mode, error)
}

// Index is the kept route index of the public and the internal OpenAPI documents (parent R10).
// Check returns nil when the document that lists route holds it with queryKeys and bodyMembers. A
// miss in a kept copy reads that document again; only a miss in the fresh copy refuses, with
// SERVER_LACKS_OPERATION or SERVER_REFUSED_FLAG and nothing sent. A server with no public document
// is not checked, and a 404 of the internal document lets the call go as today.
type Index interface {
	Check(ctx context.Context, route tools.Route, queryKeys, bodyMembers []string) error
}

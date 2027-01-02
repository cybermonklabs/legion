//go:build linux

package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Log is what the harness writes for an executor on a log link: the executor's log and its
// registration's renewal and owed stops. *sessionlog.PG implements it.
type Log interface {
	executor.Log
	RenewExecutor(ctx context.Context, id string, incarnation uuid.UUID) error
	ExecutorStops(ctx context.Context, id string, incarnation uuid.UUID) ([]sessionlog.ExecutorStop, error)
	FinishExecutorStop(ctx context.Context, reporter sessionlog.ExecutorCredential, stop sessionlog.ExecutorStop) error
}

// Registrar registers the executor of one accepted log link, under the identity that link proved.
//
// Register records the executor's registration and answers the credential. The harness's own ID,
// URL and token stand in what it records. Its host reference is the accepted link's pod,
// "pod:<uid>", and its pod placement is the Registrar's own record of the claim's start for that
// pod: LogHandler sets the first and clears the second before it calls Register, so nothing the
// request says about where the pod is reaches the registry.
//
// Resume answers the credential of the executor's live registration at incarnation. LogHandler
// calls it on every call of the link, so it must refuse a registration that has expired or been
// replaced, with a *Refusal with CodeIncarnation.
type Registrar interface {
	Register(ctx context.Context, peer Peer, r sessionlog.Registration) (sessionlog.ExecutorCredential, error)
	Resume(ctx context.Context, peer Peer, incarnation uuid.UUID) (sessionlog.ExecutorCredential, error)
}

// LogPath is the prefix of the log link's routes; each method is POST LogPath+<method>.
const LogPath = "/legion/v1/log/"

const (
	methodRegister       = "register"
	methodRenew          = "renew"
	methodStops          = "stops"
	methodFinishStop     = "finish-stop"
	methodWrite          = "write"
	methodAppendResult   = "append-result"
	methodFullChunks     = "full-chunks"
	methodHead           = "head"
	methodCanStop        = "can-stop"
	methodReserve        = "reserve"
	methodConsume        = "consume"
	methodAbort          = "abort"
	methodHandoff        = "handoff"
	methodStopStatus     = "stop-status"
	methodConfirmDrained = "confirm-drained"
	methodAppendEvidence = "append-evidence"
)

// maxLogBody bounds one request or answer of the log link. The largest call is a batch of 16 output
// chunks of executor.ChunkSize, 64 KiB each, which base64 in JSON keeps under 2 MiB.
const maxLogBody = 4 << 20

// The errors an executor tells apart by errors.Is keep their identity across the link.
var logErrors = []struct {
	code string
	err  error
}{
	{"stale-generation", sessionlog.ErrStaleGeneration},
	{"no-session", sessionlog.ErrNoSession},
	{"started", sessionlog.ErrStarted},
	{"attempt-conflict", sessionlog.ErrAttemptConflict},
	{"launch-conflict", sessionlog.ErrLaunchConflict},
	{"fenced", sessionlog.ErrFenced},
	{"held", sessionlog.ErrHeld},
	{"not-planned", sessionlog.ErrNotPlanned},
	{"result-exists", sessionlog.ErrResultExists},
	{"forbidden", sessionlog.ErrForbidden},
	{"cgroup-retired", sessionlog.ErrCgroupRetired},
	{"writer", sessionlog.ErrWriter},
	{"no-executor", sessionlog.ErrNoExecutor},
	{"stopping", sessionlog.ErrStopping},
	{"cancelled", sessionlog.ErrCancelled},
	{"no-ticket", sessionlog.ErrNoTicket},
	{"no-drain", sessionlog.ErrNoDrain},
	{"not-drained", sessionlog.ErrNotDrained},
	{"stale-report", sessionlog.ErrStaleReport},
	{"directory-retiring", sessionlog.ErrDirectoryRetiring},
	{"incarnation-taken", sessionlog.ErrIncarnationTaken},
	{"bad-registration", sessionlog.ErrBadRegistration},
	{"commit-outcome-unknown", sessionlog.ErrCommitOutcomeUnknown},
}

// Codes of the link itself, beside the log's own errors.
const (
	codeUnregistered = "unregistered"
	codeOtherSession = "other-session"
	codeBadRequest   = "bad-request"
	codeInternal     = "internal"
	// codeNotExecutorEvent refuses an event the executor does not author through this link.
	codeNotExecutorEvent = "not-executor-event"
)

// ErrOtherSession is a call about a session whose workspace is not this executor's.
var ErrOtherSession = errors.New("tunnel: the session's workspace is another executor's")

// ErrUnregistered is a log call on a link that has not registered or resumed.
var ErrUnregistered = errors.New("tunnel: the log link has no registration")

type logFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// LogError is a log link's refusal that maps to no sentinel error.
type LogError struct {
	Status  int
	Code    string
	Message string
}

func (e *LogError) Error() string {
	return fmt.Sprintf("tunnel: the harness answered %d (%s): %s", e.Status, e.Code, e.Message)
}

func failureOf(err error) (int, logFailure) {
	var refusal *Refusal
	var logErr *LogError
	switch {
	case errors.As(err, &logErr):
		return logErr.Status, logFailure{Code: logErr.Code, Message: logErr.Message}
	case errors.As(err, &refusal):
		return http.StatusConflict, logFailure{Code: refusal.Code, Message: refusal.Reason}
	case errors.Is(err, ErrOtherSession):
		return http.StatusForbidden, logFailure{Code: codeOtherSession, Message: err.Error()}
	case errors.Is(err, ErrUnregistered):
		return http.StatusConflict, logFailure{Code: codeUnregistered, Message: err.Error()}
	}
	for _, known := range logErrors {
		if errors.Is(err, known.err) {
			return http.StatusConflict, logFailure{Code: known.code, Message: known.err.Error()}
		}
	}
	// The pod learns that the call failed inside the harness, not what the harness's own
	// connection, database or host is called.
	return http.StatusInternalServerError, logFailure{Code: codeInternal, Message: "the harness could not answer this call"}
}

func errorOf(status int, f logFailure) error {
	for _, known := range logErrors {
		if f.Code == known.code {
			return fmt.Errorf("%w (the harness: %s)", known.err, f.Message)
		}
	}
	switch f.Code {
	case codeOtherSession:
		return fmt.Errorf("%w (the harness: %s)", ErrOtherSession, f.Message)
	case codeUnregistered:
		return fmt.Errorf("%w (the harness: %s)", ErrUnregistered, f.Message)
	case CodeIncarnation:
		return &Refusal{Code: f.Code, Reason: f.Message}
	}
	return &LogError{Status: status, Code: f.Code, Message: f.Message}
}

// The bodies of the log link's routes. A reporter is never sent: the harness uses the
// credential of the link's registration.
type (
	registerRequest struct {
		Registration sessionlog.Registration `json:"registration"`
	}
	registerAnswer struct {
		ExecutorID  string    `json:"executorId"`
		Incarnation uuid.UUID `json:"incarnation"`
		Token       string    `json:"token"`
	}
	sessionRequest struct {
		Session uuid.UUID `json:"session"`
	}
	writeRequest struct {
		Session uuid.UUID     `json:"session"`
		Epoch   int64         `json:"epoch"`
		Events  []event.Event `json:"events"`
	}
	seqsAnswer struct {
		Seqs []int64 `json:"seqs"`
	}
	fullChunksRequest struct {
		Session uuid.UUID `json:"session"`
		Call    string    `json:"call"`
		Size    int       `json:"size"`
	}
	countAnswer struct {
		N int `json:"n"`
	}
	epochRequest struct {
		Session uuid.UUID `json:"session"`
		Epoch   int64     `json:"epoch"`
	}
	okAnswer struct {
		OK bool `json:"ok"`
	}
	reserveRequest struct {
		Session uuid.UUID                `json:"session"`
		Epoch   int64                    `json:"epoch"`
		Request sessionlog.LaunchRequest `json:"request"`
	}
	ticketRequest struct {
		Session  uuid.UUID          `json:"session"`
		Attempt  uuid.UUID          `json:"attempt"`
		Launcher uuid.UUID          `json:"launcher"`
		Forker   *sessionlog.Forker `json:"forker,omitempty"`
		Proof    string             `json:"proof,omitempty"`
		Detail   string             `json:"detail,omitempty"`
	}
	drainRequest struct {
		Session uuid.UUID               `json:"session"`
		Request sessionlog.DrainRequest `json:"request"`
	}
	evidenceRequest struct {
		Session uuid.UUID   `json:"session"`
		Event   event.Event `json:"event"`
	}
	seqAnswer struct {
		Seq int64 `json:"seq"`
	}
	stopsAnswer struct {
		Stops []sessionlog.ExecutorStop `json:"stops"`
	}
	finishStopRequest struct {
		Stop sessionlog.ExecutorStop `json:"stop"`
	}
	empty struct{}
)

// LogHandler serves one accepted log link. A link whose hello named no incarnation may register
// once; a link that named one resumes that registration on its first call. Every call that
// reports for the executor uses the registration's credential, and every call about a session
// reads that session's workspace again: a session the executor no longer owns is refused, so a
// link that outlives a workspace's move writes nothing more. The write route carries only the
// one event an executor authors through it.
//
// logf receives the cause of each call that failed inside the harness, which the pod is not told;
// nil drops it. Mount the handler on an http2.Server whose MaxConcurrentStreams bounds what one
// link can hold at once: each stream may buffer a whole request.
func LogHandler(log Log, registrar Registrar, peer Peer, logf func(format string, args ...any)) http.Handler {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	h := &logHandler{log: log, registrar: registrar, peer: peer, logf: logf}
	mux := http.NewServeMux()
	route := func(method string, serve func(*http.Request, []byte) (any, error)) {
		mux.HandleFunc("POST "+LogPath+method, h.serve(serve))
	}
	route(methodRegister, h.register)
	route(methodRenew, h.renew)
	route(methodStops, h.stops)
	route(methodFinishStop, h.finishStop)
	route(methodWrite, h.write)
	route(methodAppendResult, h.appendResult)
	route(methodFullChunks, h.fullChunks)
	route(methodHead, h.head)
	route(methodCanStop, h.canStop)
	route(methodReserve, h.reserve)
	route(methodConsume, h.consume)
	route(methodAbort, h.abort)
	route(methodHandoff, h.handoff)
	route(methodStopStatus, h.stopStatus)
	route(methodConfirmDrained, h.confirmDrained)
	route(methodAppendEvidence, h.appendEvidence)
	return mux
}

type logHandler struct {
	log       Log
	registrar Registrar
	peer      Peer
	logf      func(format string, args ...any)

	mu         sync.Mutex
	credential sessionlog.ExecutorCredential
	registered bool
}

func (h *logHandler) serve(do func(*http.Request, []byte) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxLogBody))
		if err != nil {
			reply(w, http.StatusRequestEntityTooLarge, logFailure{Code: codeBadRequest, Message: err.Error()})
			return
		}
		out, err := do(r, body)
		if err != nil {
			status, failure := failureOf(err)
			if failure.Code == codeInternal {
				h.logf("tunnel: executor %s: %s %s: %v", h.peer.ExecutorID, r.Method, r.URL.Path, err)
			}
			reply(w, status, failure)
			return
		}
		reply(w, http.StatusOK, out)
	}
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func decode[T any](body []byte) (T, error) {
	var v T
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, &LogError{Status: http.StatusBadRequest, Code: codeBadRequest, Message: err.Error()}
	}
	return v, nil
}

// reporter answers the link's credential as the registrar holds it now: the registration this
// link made or resumed, refused once it has expired or been replaced. Only the store's own checks
// stand between a cached credential and a report, and some calls pass the store no credential.
func (h *logHandler) reporter(ctx context.Context) (sessionlog.ExecutorCredential, error) {
	h.mu.Lock()
	incarnation, registered, held := h.peer.Incarnation, h.registered, h.credential
	h.mu.Unlock()
	if registered {
		incarnation = held.Incarnation
	}
	if incarnation == uuid.Nil {
		return sessionlog.ExecutorCredential{}, ErrUnregistered
	}
	credential, err := h.registrar.Resume(ctx, h.peer, incarnation)
	if err != nil {
		return sessionlog.ExecutorCredential{}, err
	}
	if err := h.check(credential); err != nil {
		return sessionlog.ExecutorCredential{}, err
	}
	if credential.Incarnation != incarnation || registered && credential != held {
		return sessionlog.ExecutorCredential{}, refuse(CodeIncarnation, "the registration of this link is not the live one")
	}
	h.mu.Lock()
	h.credential, h.registered = credential, true
	h.mu.Unlock()
	return credential, nil
}

func (h *logHandler) check(c sessionlog.ExecutorCredential) error {
	if c.ExecutorID != h.peer.ExecutorID || c.Incarnation == uuid.Nil || c.Token == "" {
		return fmt.Errorf("tunnel: the registrar answered a credential of executor %q at %s, not of %q", c.ExecutorID, c.Incarnation, h.peer.ExecutorID)
	}
	return nil
}

// session checks that sid's workspace is this executor's now, and answers the credential. The
// answer is not kept: a workspace moves to the executor of a newer generation while this link is
// open, and the link must stop writing at that moment.
func (h *logHandler) session(ctx context.Context, sid uuid.UUID) (sessionlog.ExecutorCredential, error) {
	credential, err := h.reporter(ctx)
	if err != nil {
		return credential, err
	}
	head, err := h.log.Head(ctx, sid)
	if err != nil {
		return credential, err
	}
	if head.Spec.Workspace == nil || head.Spec.Workspace.ExecutorID != h.peer.ExecutorID {
		return credential, fmt.Errorf("%w: session %s", ErrOtherSession, sid)
	}
	return credential, nil
}

func (h *logHandler) register(r *http.Request, body []byte) (any, error) {
	req, err := decode[registerRequest](body)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.registered || h.peer.Incarnation != uuid.Nil {
		return nil, refuse(CodeIncarnation, "this link already has a registration")
	}
	// The pod says where its records are; where the pod itself is, the proof says. A fencer
	// reads this reference to decide whether the executor's processes can still run, so a pod
	// that could name another pod could have itself fenced in its place.
	registration := req.Registration
	registration.HostRef, registration.Pod = "pod:"+h.peer.PodUID, nil
	credential, err := h.registrar.Register(r.Context(), h.peer, registration)
	if err != nil {
		return nil, err
	}
	if err := h.check(credential); err != nil {
		return nil, err
	}
	h.credential, h.registered = credential, true
	return registerAnswer{ExecutorID: credential.ExecutorID, Incarnation: credential.Incarnation, Token: credential.Token}, nil
}

func (h *logHandler) renew(r *http.Request, body []byte) (any, error) {
	if _, err := decode[empty](body); err != nil {
		return nil, err
	}
	c, err := h.reporter(r.Context())
	if err != nil {
		return nil, err
	}
	return empty{}, h.log.RenewExecutor(r.Context(), c.ExecutorID, c.Incarnation)
}

func (h *logHandler) stops(r *http.Request, body []byte) (any, error) {
	if _, err := decode[empty](body); err != nil {
		return nil, err
	}
	c, err := h.reporter(r.Context())
	if err != nil {
		return nil, err
	}
	stops, err := h.log.ExecutorStops(r.Context(), c.ExecutorID, c.Incarnation)
	return stopsAnswer{Stops: stops}, err
}

func (h *logHandler) finishStop(r *http.Request, body []byte) (any, error) {
	req, err := decode[finishStopRequest](body)
	if err != nil {
		return nil, err
	}
	// A stop is owed by the incarnation that started the call, also after the session's workspace
	// moved on; the log checks the live registration and the stop's executor, session and call.
	c, err := h.reporter(r.Context())
	if err != nil {
		return nil, err
	}
	return empty{}, h.log.FinishExecutorStop(r.Context(), c, req.Stop)
}

// write is the executor's fenced tool_started, the one event an executor writes through this
// route. The log admits a driver-authored event here as well, so the route, not the log, is what
// keeps a pod from authoring the session's conversation.
func (h *logHandler) write(r *http.Request, body []byte) (any, error) {
	req, err := decode[writeRequest](body)
	if err != nil {
		return nil, err
	}
	credential, err := h.session(r.Context(), req.Session)
	if err != nil {
		return nil, err
	}
	if err := h.startsOwnTool(credential, req.Events); err != nil {
		return nil, err
	}
	seqs, err := h.log.Write(r.Context(), req.Session, req.Epoch, req.Events...)
	return seqsAnswer{Seqs: seqs}, err
}

// startsOwnTool refuses every event but this executor's own tool_started.
func (h *logHandler) startsOwnTool(credential sessionlog.ExecutorCredential, evs []event.Event) error {
	if len(evs) != 1 {
		return notExecutorEvent("the write route carries one tool_started, not %d events", len(evs))
	}
	if err := authoredByExecutor(evs, event.KindToolStarted); err != nil {
		return err
	}
	started, err := event.Decode[event.ToolStarted](evs[0].Body)
	if err != nil {
		return notExecutorEvent("the tool_started does not decode")
	}
	if started.ExecutorID != credential.ExecutorID || started.ExecutorIncarnation != credential.Incarnation.String() {
		return notExecutorEvent("the tool_started names executor %q at %q, not this link's registration",
			started.ExecutorID, started.ExecutorIncarnation)
	}
	return nil
}

// authoredByExecutor refuses an event that is not the executor's own, or not of one of kinds: the
// log admits other authors through some of these doors, and the pod may author none of them.
func authoredByExecutor(evs []event.Event, kinds ...event.Kind) error {
	for _, ev := range evs {
		if ev.Author != event.AuthorExecutor || !slices.Contains(kinds, ev.Kind) {
			return notExecutorEvent("this route carries the executor's own %v, not %s by %s", kinds, ev.Kind, ev.Author)
		}
	}
	return nil
}

func notExecutorEvent(format string, args ...any) error {
	return &LogError{Status: http.StatusForbidden, Code: codeNotExecutorEvent, Message: fmt.Sprintf(format, args...)}
}

func (h *logHandler) appendResult(r *http.Request, body []byte) (any, error) {
	req, err := decode[writeRequest](body)
	if err != nil {
		return nil, err
	}
	if _, err := h.session(r.Context(), req.Session); err != nil {
		return nil, err
	}
	if err := authoredByExecutor(req.Events, event.KindToolResult, event.KindOutputChunk); err != nil {
		return nil, err
	}
	seqs, err := h.log.AppendResult(r.Context(), req.Session, req.Events...)
	return seqsAnswer{Seqs: seqs}, err
}

func (h *logHandler) fullChunks(r *http.Request, body []byte) (any, error) {
	req, err := decode[fullChunksRequest](body)
	if err != nil {
		return nil, err
	}
	if _, err := h.session(r.Context(), req.Session); err != nil {
		return nil, err
	}
	n, err := h.log.FullChunks(r.Context(), req.Session, req.Call, req.Size)
	return countAnswer{N: n}, err
}

func (h *logHandler) head(r *http.Request, body []byte) (any, error) {
	req, err := decode[sessionRequest](body)
	if err != nil {
		return nil, err
	}
	if _, err := h.session(r.Context(), req.Session); err != nil {
		return nil, err
	}
	return h.log.Head(r.Context(), req.Session)
}

func (h *logHandler) canStop(r *http.Request, body []byte) (any, error) {
	req, err := decode[epochRequest](body)
	if err != nil {
		return nil, err
	}
	if _, err := h.session(r.Context(), req.Session); err != nil {
		return nil, err
	}
	ok, err := h.log.CanStopToolSession(r.Context(), req.Session, req.Epoch)
	return okAnswer{OK: ok}, err
}

func (h *logHandler) reserve(r *http.Request, body []byte) (any, error) {
	req, err := decode[reserveRequest](body)
	if err != nil {
		return nil, err
	}
	c, err := h.session(r.Context(), req.Session)
	if err != nil {
		return nil, err
	}
	return h.log.ReserveToolAttempt(r.Context(), req.Session, c, req.Epoch, req.Request)
}

func (h *logHandler) consume(r *http.Request, body []byte) (any, error) {
	req, err := decode[ticketRequest](body)
	if err != nil {
		return nil, err
	}
	if req.Forker == nil {
		return nil, &LogError{Status: http.StatusBadRequest, Code: codeBadRequest, Message: "consume needs the forker"}
	}
	c, err := h.session(r.Context(), req.Session)
	if err != nil {
		return nil, err
	}
	granted, err := h.log.ConsumeLaunchTicket(r.Context(), req.Session, c, req.Attempt, req.Launcher, *req.Forker)
	return okAnswer{OK: granted}, err
}

func (h *logHandler) abort(r *http.Request, body []byte) (any, error) {
	req, err := decode[ticketRequest](body)
	if err != nil {
		return nil, err
	}
	c, err := h.session(r.Context(), req.Session)
	if err != nil {
		return nil, err
	}
	return empty{}, h.log.AbortLaunchTicket(r.Context(), req.Session, c, req.Attempt, req.Launcher, req.Proof)
}

func (h *logHandler) handoff(r *http.Request, body []byte) (any, error) {
	req, err := decode[ticketRequest](body)
	if err != nil {
		return nil, err
	}
	if req.Forker == nil {
		return nil, &LogError{Status: http.StatusBadRequest, Code: codeBadRequest, Message: "handoff needs the child"}
	}
	c, err := h.session(r.Context(), req.Session)
	if err != nil {
		return nil, err
	}
	return empty{}, h.log.HandoffLaunchTicket(r.Context(), req.Session, c, req.Attempt, req.Launcher, req.Detail, *req.Forker)
}

func (h *logHandler) stopStatus(r *http.Request, body []byte) (any, error) {
	req, err := decode[sessionRequest](body)
	if err != nil {
		return nil, err
	}
	if _, err := h.session(r.Context(), req.Session); err != nil {
		return nil, err
	}
	return h.log.StopStatus(r.Context(), req.Session)
}

func (h *logHandler) confirmDrained(r *http.Request, body []byte) (any, error) {
	req, err := decode[drainRequest](body)
	if err != nil {
		return nil, err
	}
	c, err := h.session(r.Context(), req.Session)
	if err != nil {
		return nil, err
	}
	return h.log.ConfirmDrained(r.Context(), req.Session, c, req.Request)
}

func (h *logHandler) appendEvidence(r *http.Request, body []byte) (any, error) {
	req, err := decode[evidenceRequest](body)
	if err != nil {
		return nil, err
	}
	c, err := h.session(r.Context(), req.Session)
	if err != nil {
		return nil, err
	}
	if err := authoredByExecutor([]event.Event{req.Event}, event.KindProcessesEnded, event.KindProcessesLost, event.KindCgroupRetired); err != nil {
		return nil, err
	}
	seq, err := h.log.AppendEvidence(r.Context(), req.Session, c, req.Event)
	return seqAnswer{Seq: seq}, err
}

// LogClient is the executor's log over a log link. It implements executor.Log, and the
// registration calls the executor service makes. The reporter arguments it is given are not
// sent: the harness reports with the registration's credential.
type LogClient struct {
	// HTTP reaches the harness's log link: its transport opens log links (OpenLog).
	HTTP *http.Client
}

var _ executor.Log = (*LogClient)(nil)

func (c *LogClient) call(ctx context.Context, method string, in, out any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://harness"+LogPath+method, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("tunnel: %s: %w", method, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxLogBody+1))
	if err != nil {
		return fmt.Errorf("tunnel: read the answer to %s: %w", method, err)
	}
	if len(answer) > maxLogBody {
		return fmt.Errorf("tunnel: the answer to %s is longer than %d bytes", method, maxLogBody)
	}
	if resp.StatusCode != http.StatusOK {
		var failure logFailure
		if err := json.Unmarshal(answer, &failure); err != nil || failure.Code == "" {
			return &LogError{Status: resp.StatusCode, Code: codeInternal, Message: strings.TrimSpace(string(answer))}
		}
		return errorOf(resp.StatusCode, failure)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("tunnel: the answer to %s: %w", method, err)
	}
	return nil
}

// Register registers the executor's prepared registration and answers the credential the harness
// gave it: the incarnation, and the token the serve link's handler checks.
func (c *LogClient) Register(ctx context.Context, r sessionlog.Registration) (sessionlog.ExecutorCredential, error) {
	var out registerAnswer
	if err := c.call(ctx, methodRegister, registerRequest{Registration: r}, &out); err != nil {
		return sessionlog.ExecutorCredential{}, err
	}
	if out.ExecutorID == "" || out.Incarnation == uuid.Nil || out.Token == "" {
		return sessionlog.ExecutorCredential{}, errors.New("tunnel: the harness registered the executor with no id, incarnation or token")
	}
	return sessionlog.ExecutorCredential{ExecutorID: out.ExecutorID, Incarnation: out.Incarnation, Token: out.Token}, nil
}

// RenewExecutor renews the link's registration; id and incarnation are the harness's to check.
func (c *LogClient) RenewExecutor(ctx context.Context, _ string, _ uuid.UUID) error {
	return c.call(ctx, methodRenew, empty{}, nil)
}

func (c *LogClient) ExecutorStops(ctx context.Context, _ string, _ uuid.UUID) ([]sessionlog.ExecutorStop, error) {
	var out stopsAnswer
	err := c.call(ctx, methodStops, empty{}, &out)
	return out.Stops, err
}

func (c *LogClient) FinishExecutorStop(ctx context.Context, _ sessionlog.ExecutorCredential, stop sessionlog.ExecutorStop) error {
	return c.call(ctx, methodFinishStop, finishStopRequest{Stop: stop}, nil)
}

func (c *LogClient) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	var out seqsAnswer
	err := c.call(ctx, methodWrite, writeRequest{Session: sid, Epoch: epoch, Events: evs}, &out)
	return out.Seqs, err
}

func (c *LogClient) AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	var out seqsAnswer
	err := c.call(ctx, methodAppendResult, writeRequest{Session: sid, Events: evs}, &out)
	return out.Seqs, err
}

func (c *LogClient) FullChunks(ctx context.Context, sid uuid.UUID, callID string, size int) (int, error) {
	var out countAnswer
	err := c.call(ctx, methodFullChunks, fullChunksRequest{Session: sid, Call: callID, Size: size}, &out)
	return out.N, err
}

func (c *LogClient) Head(ctx context.Context, sid uuid.UUID) (sessionlog.Head, error) {
	var out sessionlog.Head
	err := c.call(ctx, methodHead, sessionRequest{Session: sid}, &out)
	return out, err
}

func (c *LogClient) CanStopToolSession(ctx context.Context, sid uuid.UUID, epoch int64) (bool, error) {
	var out okAnswer
	err := c.call(ctx, methodCanStop, epochRequest{Session: sid, Epoch: epoch}, &out)
	return out.OK, err
}

func (c *LogClient) ReserveToolAttempt(ctx context.Context, sid uuid.UUID, _ sessionlog.ExecutorCredential, epoch int64, req sessionlog.LaunchRequest) (sessionlog.LaunchTicket, error) {
	var out sessionlog.LaunchTicket
	err := c.call(ctx, methodReserve, reserveRequest{Session: sid, Epoch: epoch, Request: req}, &out)
	return out, err
}

func (c *LogClient) ConsumeLaunchTicket(ctx context.Context, sid uuid.UUID, _ sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, f sessionlog.Forker) (bool, error) {
	var out okAnswer
	err := c.call(ctx, methodConsume, ticketRequest{Session: sid, Attempt: attemptID, Launcher: launcherID, Forker: &f}, &out)
	return out.OK, err
}

func (c *LogClient) AbortLaunchTicket(ctx context.Context, sid uuid.UUID, _ sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, proof string) error {
	return c.call(ctx, methodAbort, ticketRequest{Session: sid, Attempt: attemptID, Launcher: launcherID, Proof: proof}, nil)
}

func (c *LogClient) HandoffLaunchTicket(ctx context.Context, sid uuid.UUID, _ sessionlog.ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, child sessionlog.Forker) error {
	return c.call(ctx, methodHandoff, ticketRequest{Session: sid, Attempt: attemptID, Launcher: launcherID, Detail: detail, Forker: &child}, nil)
}

func (c *LogClient) StopStatus(ctx context.Context, sid uuid.UUID) (sessionlog.StopStatus, error) {
	var out sessionlog.StopStatus
	err := c.call(ctx, methodStopStatus, sessionRequest{Session: sid}, &out)
	return out, err
}

func (c *LogClient) ConfirmDrained(ctx context.Context, sid uuid.UUID, _ sessionlog.ExecutorCredential, req sessionlog.DrainRequest) (sessionlog.Drain, error) {
	var out sessionlog.Drain
	err := c.call(ctx, methodConfirmDrained, drainRequest{Session: sid, Request: req}, &out)
	return out, err
}

func (c *LogClient) AppendEvidence(ctx context.Context, sid uuid.UUID, _ sessionlog.ExecutorCredential, ev event.Event) (int64, error) {
	var out seqAnswer
	err := c.call(ctx, methodAppendEvidence, evidenceRequest{Session: sid, Event: ev}, &out)
	return out.Seq, err
}

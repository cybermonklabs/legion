package answer

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// PolicyCompletedMessage is the message of the one line, at INFO, that each policy-sensitive
// answer of the API port, of the edge and of the airlock's proxy port writes once it is complete. A production
// check counts these lines on each cluster around a policy activation, so the message and the
// field names are a contract with that check (PolicyAnswer.log).
const PolicyCompletedMessage = "broker: policy request completed"

// PolicyEndedMessage is the message of the one line, at INFO, that a process writes at its clean stop,
// after its last numbered line (PolicyCompletions.LogEnded). The same check reads it.
const PolicyEndedMessage = "broker: policy requests ended"

const (
	policyAnswered = "answered"
	policyRefused  = "refused"
)

// policyStaleCode is the code a policy.ErrPolicyStale is counted by: the one both ports answer it with,
// and the one its line names on a route whose answer has no code for it (NoteUndecided). The process
// decided nothing under any revision, so the line of such a refusal names none.
const policyStaleCode = "POLICY_STALE"

// PolicyCompletions is what every policy-sensitive answer's line takes from the process that
// writes it. cmd/cipherd builds one and gives it to both ports (api.Deps, proxy.Options), so the
// lines of the two name one process. The zero value writes each line with the process, the pod and
// every revision empty.
type PolicyCompletions struct {
	// Process is the UUID this process is registered under in the policy replica inventory.
	Process string
	// Pod is the pod this process runs in: its HOSTNAME.
	Pod string
	// Head is the committed head of the policy this process publishes now (policy.Set.Head). It is
	// read three times for each answer, so it must cost no query. Nil names no revision.
	Head func() policyrev.Head
	// Clock is the clock each answer's start is read on; nil is clock.Real().
	Clock clock.Clock
	// Numbers numbers the lines this process writes, over every port, from 1 and with no gap: each
	// completion line, and each line that says a policy ended a call after its completion line was
	// written (EndFields). So a check that has read each number up to the last one (LogEnded) has
	// missed no line. Nil numbers none.
	Numbers *atomic.Int64
}

func (c PolicyCompletions) head() policyrev.Head {
	if c.Head == nil {
		return policyrev.Head{}
	}
	return c.Head()
}

// numbered is fields with the next number of the process's lines, where they are numbered.
func (c PolicyCompletions) numbered(fields []any) []any {
	if c.Numbers == nil {
		return fields
	}
	return append(fields, "number", strconv.FormatInt(c.Numbers.Add(1), 10))
}

// EndFields is what the line of a call's end names beside the call, where the call's completion line
// can have been written before the end: the process, and the line's own number.
func (c PolicyCompletions) EndFields() []any {
	return c.numbered([]any{"process", c.Process})
}

// LogEnded writes the line that says which number this process's last numbered line had. all is
// whether every handler had returned by then: where it is false, a line with a later number can
// follow, and the answers of the handlers that still ran are unknown.
func (c PolicyCompletions) LogEnded(log *slog.Logger, all bool) {
	var last int64
	if c.Numbers != nil {
		last = c.Numbers.Load()
	}
	log.Info(PolicyEndedMessage, "process", c.Process, "pod", c.Pod, "last_number", strconv.FormatInt(last, 10), "all_ended", all)
}

// PolicyAnswer is one policy-sensitive answer, from before anything of it reads the policy until
// its line is written. Every method takes a nil one, the answer of a route the policy cannot
// change, and does nothing for it.
type PolicyAnswer struct {
	from    PolicyCompletions
	route   string
	request string
	started time.Time
	// published is the head the process published as the answer started, which its line names
	// whatever became of the answer; began and under are what Deciding and Decided read.
	published, began, under policyrev.Head
	// cut is the code NoteCut noted, nil for an answer that nothing cut.
	cut atomic.Pointer[string]
	// undecided is whether NoteUndecided was called.
	undecided bool
}

// Answer starts the answer of the route named route, a fixed name or pattern and never a path a
// caller wrote. The port calls it before it authenticates the caller or reads its grant, so the
// start its line names is before anything that can wait, and a check that knows when an activation
// committed can tell the requests already under way from the ones that came after.
func (c PolicyCompletions) Answer(route string) *PolicyAnswer {
	clk := c.Clock
	if clk == nil {
		clk = clock.Real()
	}
	return &PolicyAnswer{from: c, route: route, started: clk.Now(), published: c.head()}
}

// NoteRequest names the secret request the answer is about.
func (a *PolicyAnswer) NoteRequest(id string) {
	if a != nil {
		a.request = id
	}
}

// NoteUndecided says that the answer refuses because this process cannot use the committed policy
// (policy.ErrPolicyStale), on a route whose answer names another code for that. The line then names
// POLICY_STALE, as it does on a route that answers it, so a count of these refusals misses none.
func (a *PolicyAnswer) NoteUndecided() {
	if a != nil {
		a.undecided = true
	}
}

// NoteCut names, by the code of a refusal, why the broker ended a call it was carrying. The line then
// says so in its cut field, since its outcome is of the answer the call had begun with. What ends a
// call runs beside its handler, so it is noted before the call is ended.
func (a *PolicyAnswer) NoteCut(code string) {
	if a != nil {
		a.cut.Store(&code)
	}
}

// Deciding marks the moment before the first read of the policy the answer rests on.
func (a *PolicyAnswer) Deciding() {
	if a != nil {
		a.began = a.from.head()
	}
}

// Decided marks the moment after the last such read. Published revisions only grow, so where the
// process publishes the revision it published at Deciding, every read between the two read that
// one. Where the revision moved meanwhile, nothing here can tell which of them the answer was
// decided under, and an answer refused before Deciding was decided under none: either names no
// revision, rather than one that may be wrong.
func (a *PolicyAnswer) Decided() {
	if a == nil {
		return
	}
	a.under = policyrev.Head{}
	if now := a.from.head(); now.Revision == a.began.Revision {
		a.under = now
	}
}

// LogAnswered writes the line of an answer that refused nothing.
func (a *PolicyAnswer) LogAnswered(log *slog.Logger) {
	if a != nil {
		a.log(log, policyAnswered, "")
	}
}

// LogRefused writes the line of a refusal of status naming code, or HTTP_<status> where code is no
// code, as the refusal's line and its count name it, and POLICY_STALE for one NoteUndecided noted.
func (a *PolicyAnswer) LogRefused(log *slog.Logger, status int, code string) {
	switch {
	case a == nil:
	case a.undecided:
		a.log(log, policyRefused, policyStaleCode)
	default:
		a.log(log, policyRefused, countedCode(status, code))
	}
}

func (a *PolicyAnswer) log(log *slog.Logger, outcome, code string) {
	var revision, generation, published string
	if a.under.Revision != 0 && code != policyStaleCode {
		revision, generation = a.under.RevisionString(), strconv.FormatInt(a.under.ProfileGeneration, 10)
	}
	if a.published.Revision != 0 {
		published = a.published.RevisionString()
	}
	fields := []any{
		"route", a.route,
		"outcome", outcome,
		"code", code,
		"policy_revision", revision,
		"generation", generation,
		"process", a.from.Process,
		"pod", a.from.Pod,
		"started_at", a.started.UTC().Format(time.RFC3339Nano),
		"started_policy_revision", published,
	}
	if a.request != "" {
		fields = append(fields, "request_id", a.request)
	}
	if cut := a.cut.Load(); cut != nil {
		fields = append(fields, "cut", *cut)
	}
	log.Info(PolicyCompletedMessage, a.from.numbered(fields)...)
}

// Record serves next, the handler of the API port's policy-sensitive route named route, and writes
// each answer's line once next returns or panics. It runs inside Middleware, whose Recorder holds
// what the handler noted of the answer: a page's code, which its HTML body does not name, and
// whether the answer is one the broker carried.
func (c PolicyCompletions) Record(route string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := &policyWriter{ResponseWriter: w, answer: c.Answer(route)}
		defer rec.log()
		next(rec, r)
		rec.decided(http.StatusOK)
	}
}

// PolicyAnswerOf is the answer w writes, for its handler to note, and nil for a writer Record did
// not make.
func PolicyAnswerOf(w http.ResponseWriter) *PolicyAnswer {
	for {
		switch writer := w.(type) {
		case *policyWriter:
			return writer.answer
		case interface{ Unwrap() http.ResponseWriter }:
			w = writer.Unwrap()
		default:
			return nil
		}
	}
}

// policyWriter reads the status and the code of one answer as its handler writes it. It changes
// nothing of the answer.
type policyWriter struct {
	http.ResponseWriter
	answer *PolicyAnswer
	status int
	// refusal is the members of a refusal's JSON body, which name its code: every such body is
	// encoded in one write.
	refusal map[string]json.RawMessage
}

func (w *policyWriter) decided(status int) {
	if w.status != 0 || status < http.StatusOK {
		return
	}
	w.status = status
	w.answer.Decided()
}

func (w *policyWriter) WriteHeader(status int) {
	w.decided(status)
	w.ResponseWriter.WriteHeader(status)
}

func (w *policyWriter) Write(body []byte) (int, error) {
	w.decided(http.StatusOK)
	if w.status >= http.StatusBadRequest && w.refusal == nil {
		w.refusal = jsonObject(w.Header(), body)
	}
	return w.ResponseWriter.Write(body)
}

func (w *policyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// log writes the answer's line. A handler that panicked before it wrote a status is counted a 500
// (middleware), and its line says the same. An answer the broker carried is the upstream's, and
// refuses nothing whatever its status.
func (w *policyWriter) log() {
	status := w.status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	noted, carried := FromWriter(w.ResponseWriter).noted()
	if carried || status < http.StatusBadRequest {
		w.answer.LogAnswered(slog.Default())
		return
	}
	w.answer.LogRefused(slog.Default(), status, refusalCode(status, w.refusal, noted))
}

// noted is the code the handler noted (NoteCode), "" for none, and whether it noted the answer as
// carried (NoteCarried).
func (rec *Recorder) noted() (code string, carried bool) {
	if rec == nil {
		return "", false
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.code, rec.carried
}

package core

import (
	"bytes"
	"context"

	"encoding/json"

	"fmt"

	"log/slog"
	"maps"

	"net/http"

	"slices"
	"strconv"

	"strings"

	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type KeyedReplay func(w http.ResponseWriter, r *http.Request, held HeldRequestKey, stored []byte)

type KeyedRoute struct {
	Replay  KeyedReplay `json:"-" dispatch:"private"`
	Resumes bool        `json:"-" dispatch:"private"`
	// A mode with its own replay must reach its handler to check current authority.
	Unkeyed                bool                                                             `json:"-" dispatch:"private"`
	Refuse                 func(http.ResponseWriter, *http.Request, error, json.RawMessage) `json:"-" dispatch:"private"`
	Reread                 keyedReread                                                      `json:"-" dispatch:"private"`
	ReadsRow               func(w http.ResponseWriter, r *http.Request) bool                `json:"-" dispatch:"private"`
	authorizeStoredSuccess func(http.ResponseWriter, *http.Request, []byte) ([]byte, bool)
	withholdsStoredSuccess func(*http.Request, []byte) (bool, error)
	ReplayBeforeClaim      func(http.ResponseWriter, *http.Request, string, string, string) bool `json:"-" dispatch:"private"`
}

func (row RouteRow) Keyed() KeyedRoute {
	keyed := row.Recovery.Keyed
	keyed.Resumes = keyed.Resumes || row.Resumes
	keyed.Reread, keyed.authorizeStoredSuccess = row.Reread, row.AuthorizeStoredSuccess
	keyed.withholdsStoredSuccess = row.WithholdsStoredSuccess
	return keyed
}

// ReleasesRefusals is whether the route withholds a kept success from a caller who may not read
// what it names, and so its request key keeps no 4xx answer, since a refusal can name such a node
// too: a repeat of a refused request runs again as its own caller's. Such a route also releases a 4xx
// that an earlier build kept under the key for the same method and path, where that request has no
// commit mark and no recovery point; any other kept 4xx stays.
func (row RouteRow) ReleasesRefusals() bool {
	return row.WithholdsStoredSuccess != nil
}

// JudgingKeptSuccess is route with judge deciding who gets a kept success and what, as a row's
// AuthorizeStoredSuccess does.
func (route KeyedRoute) JudgingKeptSuccess(judge func(http.ResponseWriter, *http.Request, []byte) ([]byte, bool)) KeyedRoute {
	route.authorizeStoredSuccess = judge
	return route
}

// JudgesStoredSuccess is whether the route itself decides who gets this kept success.
func (route KeyedRoute) JudgesStoredSuccess(held HeldRequestKey) bool {
	return route.authorizeStoredSuccess != nil && held.Kept && held.Succeeded()
}

func (s *Server) RefuseKeyed(w http.ResponseWriter, r *http.Request, route KeyedRoute, err error, recovery json.RawMessage) {
	if route.Refuse != nil {
		route.Refuse(w, r, err, recovery)
		return
	}
	s.WriteHandlerError(w, r, err)
}

type keyedReread func(s *Server, w http.ResponseWriter, r *http.Request, id string, status int, stored []byte)

func (s *Server) WriteRefreshed(w http.ResponseWriter, r *http.Request, status int, stored []byte, fresh any) {
	encoded, err := json.Marshal(fresh)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("encode a replayed resource: %w", err))
		return
	}
	var current map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &current); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read a replayed resource: %w", err))
		return
	}
	var answer map[string]json.RawMessage
	if len(stored) > 0 && json.Unmarshal(stored, &answer) == nil {
		for _, name := range replayKeptMembers {
			if value, kept := answer[name]; kept {
				if _, fresher := current[name]; !fresher {
					current[name] = value
				}
			}
		}
	}
	if r != nil && s.Deps.Store != nil {
		var previous struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		var recipients *model.WriteRecipients
		if json.Unmarshal(stored, &previous) == nil && previous.Recipients != nil {
			recipients = s.replayedWriteRecipients(r.Context(), previous.Recipients)
		} else {
			recipients = s.recoveredPostRecipients(r.Context(), fresh, current)
		}
		if recipients != nil {
			current["write_recipients"], _ = json.Marshal(recipients)
		}
	}
	routing.WriteJSON(w, status, current)
}

// ReplayedRefusal marks the refusal of a repeat as replayed where the repeat names something Hidden from its caller. A
// failure of the server is no answer to the repeat, so it isn't marked.
type ReplayedRefusal struct {
	http.ResponseWriter
	Hidden bool
}

func (w *ReplayedRefusal) WriteHeader(status int) {
	if w.Hidden && status < http.StatusInternalServerError {
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		mergeWriteVary(w.Header(), nil)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *ReplayedRefusal) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func RequestKeyHeader(r *http.Request) (key ParsedRequestKey, present bool, err error) {
	values := r.Header.Values(contracts.IdempotencyKeyHeader)
	if len(values) == 0 {
		return key, false, nil
	}
	invalid := Errorf(apicode.KeyInvalid,
		"%s must be sent once, as 1 to %d letters, digits, '.', '_', ':' or '-', bare or in double quotes",
		contracts.IdempotencyKeyHeader, contracts.IdempotencyKeyMax)
	if len(values) != 1 {
		return key, true, invalid
	}
	key.Wire = values[0]
	if RequestAPIVersion(r) == ApiV2 {
		key.Logical = strings.Trim(key.Wire, " \t")
	} else {
		key.Logical = strings.TrimSpace(key.Wire)
	}
	if len(key.Logical) >= 2 && key.Logical[0] == '"' && key.Logical[len(key.Logical)-1] == '"' {
		key.Logical = key.Logical[1 : len(key.Logical)-1]
	}
	if !RequestKeyPattern.MatchString(key.Logical) {
		return ParsedRequestKey{}, true, invalid
	}
	if RequestAPIVersion(r) != ApiV2 {
		key.Wire = key.Logical
	}
	return key, true, nil
}

type HeldRequestKey struct {
	Digest           string                            `json:"-" dispatch:"private"`
	Method           string                            `json:"-" dispatch:"private"`
	Path             string                            `json:"-" dispatch:"private"`
	Attempt          int                               `json:"-" dispatch:"private"`
	CreatedAt        time.Time                         `json:"-" dispatch:"private"`
	Status           *int                              `json:"-" dispatch:"private"`
	Headers          http.Header                       `json:"-" dispatch:"private"`
	LinkValues       map[string][]string               `json:"-" dispatch:"private"`
	FilePickerUpload FilePickerUpload                  `json:"-" dispatch:"private"`
	Recipients       *model.WriteRecipients            `json:"-" dispatch:"private"`
	Response         []byte                            `json:"-" dispatch:"private"`
	OwnRefusal       bool                              `json:"-" dispatch:"private"`
	Problem          *apirefusal.ProblemRepresentation `json:"-" dispatch:"private"`
	Kept             bool                              `json:"-" dispatch:"private"`
	Recovery         json.RawMessage                   `json:"-" dispatch:"private"`
	Finished         bool                              `json:"-" dispatch:"private"`
	Committed        bool                              `json:"-" dispatch:"private"`
	Lapsed           bool                              `json:"-" dispatch:"private"`
	Expired          bool                              `json:"-" dispatch:"private"`
	ChargedSession   string                            `json:"-" dispatch:"private"`
	Writer           string                            `json:"-" dispatch:"private"`
	AnswerForm       string                            `json:"-" dispatch:"private"`

	// Unread is whether no row that the server serves reads the kept answer, since none has its form.
	Unread bool `json:"-" dispatch:"private"`

	// AnsweredBeforeReadCheck is whether the answer went to somebody who had not been let through to the row of the
	// path, or from whom the gate had marked it as hidden, so that it tells nothing of that row.
	AnsweredBeforeReadCheck bool `json:"-" dispatch:"private"`
}

// WithoutAnswer is held, and its state for a repeat, where no row reads its answer. A state in which the repeat would
// get that answer becomes the one in which it is told that the answer is not kept.
func (held HeldRequestKey) WithoutAnswer(state KeyState) (HeldRequestKey, KeyState) {
	held.Kept, held.Response, held.Unread = false, nil, true
	switch {
	case state != KeyRecovered:
		return held, state
	case held.Status == nil:
		return held, KeyCommitted
	}
	return held, KeyAnswered
}

func (held HeldRequestKey) State(digest string, route KeyedRoute) KeyState {
	switch {
	case held.Expired:
		return KeyExpired
	case held.Digest != digest:
		return KeyReused
	case held.Problem != nil && held.atSuccessStatus():
		return KeyAnswered
	case route.Resumes:
		return held.resumedState()
	case held.Recovery != nil && route.Replay != nil && (held.Status != nil || held.Lapsed):
		return KeyRecovered
	case held.Status != nil:
		return KeyAnswered
	case !held.Lapsed:
		return KeyInFlight
	case held.Committed || held.Recovery != nil:
		return KeyCommitted
	default:
		return KeyAbandoned
	}
}

func (held HeldRequestKey) resumedState() KeyState {
	switch {
	case held.Status != nil && held.Recovery != nil && *held.Status >= 200 && *held.Status <= 299:
		return KeyRecovered
	case held.Status != nil:
		return KeyAnswered
	case !held.Lapsed:
		return KeyInFlight
	case held.Finished:
		return KeyRecovered
	default:
		return KeyAbandoned
	}
}

func (held HeldRequestKey) atSuccessStatus() bool {
	return held.Status != nil && *held.Status/100 == 2
}

func (held HeldRequestKey) Succeeded() bool {
	return held.atSuccessStatus() && held.Problem == nil
}

func (held HeldRequestKey) keptForm() refusalform.Form {
	if held.Problem != nil || refusalform.IsProblem(held.Headers) {
		return refusalform.V2Problem
	}
	return refusalform.V2
}

func (held HeldRequestKey) StoredSuccess() []byte {
	if !held.Kept || !held.Succeeded() {
		return nil
	}
	return held.Response
}

func (held HeldRequestKey) NoteChargedSession(ctx context.Context) {
	if held.ChargedSession != "" {
		accesslog.NoteActingSession(ctx, held.ChargedSession)
	}
}

// ReplayStoredAnswer answers a repeat with its kept answer, or the refusal of it. On a route that declares
// WithholdsStoredSuccess, a kept success goes only to a caller who may read now each node of the graph that it names,
// and any other caller gets ANSWER_NOT_KEPT at the kept status. Where the route judges a kept success itself
// (AuthorizeStoredSuccess), its hook returns the answer that this caller gets, the kept one or a cut of it, which goes
// back as every other repeat does; or it writes the answer itself and returns false, a refusal or an answer of its own,
// as the repeat of a thread's follow does for a title its caller may no longer see and the repeat of a run's stop does
// with a fresh read of the run where its caller's sight can hide a row. A kept 4xx is replayed as a kept refusal is on
// any route; RouteRow.ReleasesRefusals says which 4xx such a route keeps.
func (s *Server) ReplayStoredAnswer(w http.ResponseWriter, r *http.Request, route KeyedRoute, held HeldRequestKey, ended bool) {
	if held.Kept && !ended && held.Succeeded() && route.withholdsStoredSuccess != nil && s.withheldKeptSuccess(w, r, route, held) {
		return
	}
	if held.Kept && !ended {
		kept := held.Response
		if route.JudgesStoredSuccess(held) {
			judged, allowed := route.authorizeStoredSuccess(w, r, held.Response)
			if !allowed {
				return
			}
			kept = KeptCut(held.Response, judged)
		}
		body, err := ProjectKeptIssueAnswer(r.Context(), s.Deps.Store.Pool, r.PathValue("key"), *held.Status, kept, held.keptForm())
		if err == nil {
			body, err = s.projectKeptRefusal(r.Context(), *held.Status, body)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		headers := held.Headers
		body = s.RefreshWriteRecipients(r.Context(), body)
		if *held.Status >= http.StatusBadRequest {
			body, err = s.withoutHiddenHolder(r, body)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		form := RequestRefusalForm(r)
		replayed := body
		if held.Problem != nil {
			replayed, err = held.Problem.Restore(*held.Status, body)
			if err != nil {
				s.WriteHandlerError(w, r, fmt.Errorf("restore a kept problem: %w", err))
				return
			}
			form = refusalform.V2Problem
		} else if !held.OwnRefusal {
			replayed = ReplayedBody(form, *held.Status, body)
		}
		if !bytes.Equal(replayed, body) {
			headers = headers.Clone()
			headers.Del("Content-Length")
			headers.Set("Content-Type", form.ContentType())
		}
		body = replayed
		if s.NameSteps != nil && *held.Status >= http.StatusBadRequest {
			if refusal, named := s.NameSteps(r, headers, body); named {
				body = refusal
			}
		}
		if !held.Succeeded() {
			apirefusal.NoteBodyCode(w, body)
		}
		if headers.Get("Content-Length") != "" {
			headers = headers.Clone()
			headers.Set("Content-Length", strconv.Itoa(len(body)))
		}
		recipients := held.Recipients
		if recipients != nil && wantsWriteRecipients(r) {
			recipients = s.replayedWriteRecipients(r.Context(), recipients)
		}
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
		RecordStoredSuccessorValues(r, held.LinkValues)
		if err := deliverWriteAnswer(w, r, *held.Status, headers, body, recipients); err == nil && held.FilePickerUpload.ArtifactID != "" {
			accesslog.NoteFilePickerUpload(r.Context(), held.FilePickerUpload.ArtifactID, held.FilePickerUpload.Version)
		}
		return
	}
	cause := fmt.Sprintf("it was larger than the %d bytes a key keeps", KeyedAnswerKept)
	switch {
	case held.Unread:
		cause = "Dispatch no longer answers in the form that it has"
	case ended:
		cause = "it holds a comment or a message that was deleted, or a document version name a delete replaced"
	}
	s.RefuseAnswerNotKept(w, r, route, held, cause)
}

func (s *Server) withheldKeptSuccess(w http.ResponseWriter, r *http.Request, route KeyedRoute, held HeldRequestKey) bool {
	withheld, err := route.withholdsStoredSuccess(r, held.Response)
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case withheld:
		s.Hooks.RunAfterKeptSuccessWithheld(r)
		s.RefuseAnswerSaying(w, r, route, held, fmt.Sprintf(
			"Dispatch ran this request and answered %d, but that answer is not replayed, since it names a node of the graph that can't be read now", *held.Status))
	}
	return err != nil || withheld
}

// RefuseAnswerNotKept answers a repeat whose first answer isn't given back, for cause, and says whether the request
// wrote.
func (s *Server) RefuseAnswerNotKept(w http.ResponseWriter, r *http.Request, route KeyedRoute, held HeldRequestKey, cause string) {
	if held.Committed {
		message := fmt.Sprintf("Dispatch ran this request and answered %d, but that answer is not replayed, since %s: read what the request wrote to see it", *held.Status, cause)
		s.RefuseAnswerSaying(w, r, route, held, message)
		return
	}
	message := fmt.Sprintf("Dispatch answered %d to this request, but that answer is not kept, since %s: the request wrote nothing, so it may be sent again under a new %s", *held.Status, cause, contracts.IdempotencyKeyHeader)
	s.RefuseAnswerSaying(w, r, route, held, message)
}

// RefuseAnswerSaying refuses a repeat with ANSWER_NOT_KEPT and the first answer's status.
func (s *Server) RefuseAnswerSaying(w http.ResponseWriter, r *http.Request, route KeyedRoute, held HeldRequestKey, message string) {
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	if route.Refuse == nil {
		writeErrorAt(w, r, apicode.AnswerNotKept, *held.Status, message)
		return
	}
	err := Errorf(apicode.AnswerNotKept, "%s", message)
	err.StatusOverride = *held.Status
	s.RefuseKeyed(w, r, route, err, held.Recovery)
}

type KeyedAnswer struct {
	HeldRefusal `dispatch:"private"`
	W           http.ResponseWriter `json:"-" dispatch:"private"`
	Request     *http.Request       `json:"-" dispatch:"private"`
	header      http.Header
	status      int
	Body        bytes.Buffer `json:"-" dispatch:"private"`
	Passed      bool         `json:"-" dispatch:"private"`
	passedCode  string
	Recipients  *model.WriteRecipients `json:"-" dispatch:"private"`
	Unkeyed     bool                   `json:"-" dispatch:"private"`
}

// RefusalCode is the code that a refusal's body states, "" where it states none. Of a refusal too
// long to keep it is "" too, unless the write that passed the limit completed the body.
func (a *KeyedAnswer) RefusalCode() string {
	if a.Passed {
		return a.passedCode
	}
	return keptRefusalCode(a.Body.Bytes())
}

func (a *KeyedAnswer) Header() http.Header {
	if a.header == nil {
		a.header = a.W.Header().Clone()
	}
	return a.header
}

func (a *KeyedAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *KeyedAnswer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.Passed {
		return a.W.Write(p)
	}
	if a.Body.Len()+len(p) <= KeyedAnswerKept {
		return a.Body.Write(p)
	}
	a.Passed = true
	if a.status >= http.StatusBadRequest {
		a.passedCode = keptRefusalCode(slices.Concat(a.Body.Bytes(), p))
	}
	a.NoteRefusal(a.W)
	if a.Recipients != nil {
		body := append(a.Body.Bytes(), p...)
		err := deliverWriteAnswer(a.W, a.Request, a.FinalStatus(), a.Header(), body, a.Recipients)
		a.Body = bytes.Buffer{}
		return len(p), err
	}
	a.writeHeader()
	if _, err := a.W.Write(a.Body.Bytes()); err != nil {
		return 0, err
	}
	a.Body = bytes.Buffer{}
	return a.W.Write(p)
}

func (a *KeyedAnswer) ReplaceBody(body []byte) {
	a.Body = *bytes.NewBuffer(body)
	a.Header().Set("Content-Length", strconv.Itoa(len(body)))
}

func (a *KeyedAnswer) writeHeader() {
	if a.Unkeyed {
		header := a.Header()
		clear(a.W.Header())
		maps.Copy(a.W.Header(), header)
		a.W.WriteHeader(a.FinalStatus())
		return
	}
	for key, values := range a.header {
		if strings.EqualFold(key, "Vary") {
			mergeWriteVary(a.W.Header(), values)
		} else {
			a.W.Header()[key] = values
		}
	}
	a.W.WriteHeader(a.FinalStatus())
}

func (a *KeyedAnswer) FinalStatus() int {
	if a.status == 0 {
		return http.StatusOK
	}
	return a.status
}

func (a *KeyedAnswer) Deliver() {
	if a.Passed {
		return
	}
	a.NoteRefusal(a.W)
	if a.Unkeyed {
		a.writeHeader()
		if a.Body.Len() > 0 {
			if _, err := a.W.Write(a.Body.Bytes()); err != nil {
				slog.Warn("dispatch: write json failed", "error", err)
			}
		}
		return
	}
	_ = deliverWriteAnswer(a.W, a.Request, a.FinalStatus(), a.Header(), a.Body.Bytes(), a.Recipients)
}

func (s *Server) BeforeOutsideWrite(ctx context.Context) error {
	if err := s.storePointOutside(ctx); err != nil {
		return err
	}
	store.AttemptFrom(ctx).RecordDurable("a write outside the database starts")
	return nil
}

func (s *Server) storePointOutside(ctx context.Context) error {
	claim, keyed := ctx.Value(RequestKeyClaimKey{}).(RequestKeyClaim)
	if !keyed || claim.Generation == "" {
		return nil
	}
	tx, err := s.Begin(withKeyRecord(ctx))
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		update request_keys set recovery = coalesce(recovery, jsonb_build_object('`+PointOutside+`', attempt))
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
	`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
	if err != nil {
		return fmt.Errorf("store the recovery point of a write outside the database: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRequestKeyTakenOver
	}
	return tx.Commit(ctx)
}

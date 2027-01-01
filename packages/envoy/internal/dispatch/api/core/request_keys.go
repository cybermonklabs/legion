package core

import (
	"bytes"
	"context"

	"encoding/json"

	"fmt"

	"io"

	"net/http"

	"os"
	"regexp"
	"slices"
	"strconv"

	"strings"

	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	KeyedAnswerKept = 1 << 20

	KeyedBodyMax     = MaxArtifactBlobSize + 1<<20
	KeyedBookkeeping = 10 * time.Second
)

var RequestKeyPattern = regexp.MustCompile(contracts.IdempotencyKeyPattern)

var ErrRequestKeyTakenOver = Errorf(apicode.KeyInFlight,
	"another attempt under this %s took the request over; this attempt was not run: ask again under the same key",
	contracts.IdempotencyKeyHeader)

type KeyedReplay func(w http.ResponseWriter, r *http.Request, held HeldRequestKey, stored []byte)

type KeyedRoute struct {
	Replay  KeyedReplay `json:"-" dispatch:"private"`
	Resumes bool        `json:"-" dispatch:"private"`
	// A mode with its own replay must reach its handler to check current authority.
	Unkeyed                bool                                                                      `json:"-" dispatch:"private"`
	Refuse                 func(*Server, http.ResponseWriter, *http.Request, error, json.RawMessage) `json:"-" dispatch:"private"`
	Reread                 keyedReread                                                               `json:"-" dispatch:"private"`
	ReadsRow               func(w http.ResponseWriter, r *http.Request) bool                         `json:"-" dispatch:"private"`
	AuthorizeStoredSuccess func(http.ResponseWriter, *http.Request, []byte) ([]byte, bool)           `json:"-" dispatch:"private"`
	withholdsStoredSuccess func(*http.Request, []byte) (bool, error)
	ReplayBeforeClaim      func(http.ResponseWriter, *http.Request, string, string, string) bool `json:"-" dispatch:"private"`
}

func (row RouteRow) Keyed() KeyedRoute {
	return KeyedRoute{
		Replay: row.Replay, Resumes: row.Resumes, Reread: row.Reread, Refuse: row.RefuseKey,
		AuthorizeStoredSuccess: row.AuthorizeStoredSuccess, withholdsStoredSuccess: row.WithholdsStoredSuccess,
	}
}

// ReleasesRefusals is whether the route withholds a kept success from a caller who may not read
// what it names, and so its request key keeps no 4xx answer, since a refusal can name such a node
// too: a repeat of a refused request runs again as its own caller's. Such a route also releases a 4xx
// that an earlier build kept under the key for the same method and path, where that request has no
// commit mark and no recovery point; any other kept 4xx stays.
func (row RouteRow) ReleasesRefusals() bool {
	return row.WithholdsStoredSuccess != nil
}

// JudgesStoredSuccess is whether the route itself decides who gets this kept success.
func (route KeyedRoute) JudgesStoredSuccess(held HeldRequestKey) bool {
	return route.AuthorizeStoredSuccess != nil && held.Kept && held.Succeeded()
}

func (s *Server) RefuseKeyed(w http.ResponseWriter, r *http.Request, route KeyedRoute, err error, recovery json.RawMessage) {
	if route.Refuse != nil {
		route.Refuse(s, w, r, err, recovery)
		return
	}
	s.WriteHandlerError(w, r, err)
}

type keyedReread func(s *Server, w http.ResponseWriter, r *http.Request, id string, status int, stored []byte)

var replayKeptMembers = []string{"advice", "ask_waiting_on", "lost", "duplicate", "people", "under"}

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
	WriteJSON(w, status, current)
}

type RequestKeyClaim struct {
	Login      string    `json:"-" dispatch:"private"`
	Key        string    `json:"-" dispatch:"private"`
	Logical    string    `json:"-" dispatch:"private"`
	Generation string    `json:"-" dispatch:"private"`
	Attempt    int       `json:"-" dispatch:"private"`
	CreatedAt  time.Time `json:"-" dispatch:"private"`
}

type RequestKeyClaimKey struct{}

type DropKeyedAnswerKey struct{}

func DropKeyedAnswer(ctx context.Context) {
	if drop, ok := ctx.Value(DropKeyedAnswerKey{}).(*atomic.Bool); ok {
		drop.Store(true)
	}
}

type ReadCheckPassedKey struct{}

// MarkReadCheckPassed records that the request may see the resource its answer describes.
func MarkReadCheckPassed(ctx context.Context) {
	if passed, ok := ctx.Value(ReadCheckPassedKey{}).(*atomic.Bool); ok {
		passed.Store(true)
	}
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

type ResolvedCallerKey struct{}

type ResolvedCaller struct {
	Actor model.Actor `json:"-" dispatch:"private"`
	Human bool        `json:"-" dispatch:"private"`
	Err   error       `json:"-" dispatch:"private"`
}

func resolvedActor(ctx context.Context) (model.Actor, bool) {
	caller, found := ctx.Value(ResolvedCallerKey{}).(ResolvedCaller)
	return caller.Actor, found && caller.Err == nil
}

func ResolvedCredential(ctx context.Context) *model.Credential {
	actor, ok := resolvedActor(ctx)
	if !ok {
		return nil
	}
	return actor.Credential
}

type ParsedRequestKey struct {
	Logical string `json:"-" dispatch:"private"`
	wire    string
}

func (key ParsedRequestKey) Echo(w http.ResponseWriter) {
	w.Header().Set(contracts.IdempotencyKeyHeader, key.wire)
}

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
	key.wire = values[0]
	if RequestAPIVersion(r) == ApiV2 {
		key.Logical = strings.Trim(key.wire, " \t")
	} else {
		key.Logical = strings.TrimSpace(key.wire)
	}
	if len(key.Logical) >= 2 && key.Logical[0] == '"' && key.Logical[len(key.Logical)-1] == '"' {
		key.Logical = key.Logical[1 : len(key.Logical)-1]
	}
	if !RequestKeyPattern.MatchString(key.Logical) {
		return ParsedRequestKey{}, true, invalid
	}
	if RequestAPIVersion(r) != ApiV2 {
		key.wire = key.Logical
	}
	return key, true, nil
}

const (
	ServiceLoginPrefix = "service:"
)

func PatternWildcards(pattern string) []string {
	var names []string
	for segment := range strings.SplitSeq(pattern, "/") {
		if len(segment) < 3 || segment[0] != '{' || segment[len(segment)-1] != '}' {
			continue
		}
		if name := strings.TrimSuffix(segment[1:len(segment)-1], "..."); name != "$" {
			names = append(names, name)
		}
	}
	return names
}

type KeyedBody struct {
	Head  []byte   `json:"-" dispatch:"private"`
	Spill *os.File `json:"-" dispatch:"private"`
	Size  int64    `json:"-" dispatch:"private"`
}

func (b *KeyedBody) Reader() (io.Reader, error) {
	if b.Spill == nil {
		return bytes.NewReader(b.Head), nil
	}
	if _, err := b.Spill.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.MultiReader(bytes.NewReader(b.Head), b.Spill), nil
}

func (b *KeyedBody) Close() {
	if b == nil || b.Spill == nil {
		return
	}
	name := b.Spill.Name()
	_ = b.Spill.Close()
	_ = os.Remove(name)
}

type FilePickerUpload struct {
	ArtifactID string `json:"-" dispatch:"private"`
	Version    int    `json:"-" dispatch:"private"`
}

// NameSteps adds the invocation's other steps to a refusal's body.
type NameSteps func(*http.Request, http.Header, []byte) ([]byte, bool)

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

	// AnsweredBeforeReadCheck is whether the answer went to somebody who had not been let through to the row of the
	// path, or from whom the gate had marked it as hidden, so that it tells nothing of that row.
	AnsweredBeforeReadCheck bool `json:"-" dispatch:"private"`
}

type KeyState int

const (
	KeyExpired KeyState = iota
	KeyReused
	KeyRecovered
	KeyAnswered
	KeyInFlight
	KeyCommitted
	KeyAbandoned
)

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

func (held HeldRequestKey) keptForm() apirefusal.Form {
	if held.Problem != nil || apirefusal.IsProblem(held.Headers) {
		return apirefusal.V2Problem
	}
	return apirefusal.V2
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
			judged, allowed := route.AuthorizeStoredSuccess(w, r, held.Response)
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
			if !held.OwnRefusal {
				replayed = ReplayedBody(form.Names(), *held.Status, replayed)
			}
			replayed, err = held.Problem.Restore(*held.Status, replayed)
			if err != nil {
				s.WriteHandlerError(w, r, fmt.Errorf("restore a kept problem: %w", err))
				return
			}
			form = apirefusal.V2Problem
		} else if !held.OwnRefusal {
			replayed = ReplayedBody(form, *held.Status, replayed)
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
	if ended {
		cause = "it holds a comment or a message that was deleted, or a document version name a delete replaced"
	}
	s.RefuseAnswerNotKept(w, r, route, held, cause)
}

// KeptCut is the answer that a repeat gives where a cut of the kept answer stored gives cut: cut, and then what stored
// holds behind its last brace, which the encoder of a cut leaves out, so that the repeat's end does not tell that it was
// cut.
func KeptCut(stored, cut []byte) []byte {
	if bytes.Equal(cut, stored) {
		return cut
	}
	return slices.Concat(cut, stored[bytes.LastIndexByte(stored, '}')+1:])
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

// OutlivingTheClient is a context that a caller who leaves doesn't end. It ends where the server
// refused the request's body.
func OutlivingTheClient(r *http.Request) context.Context {
	if _, keyed := r.Context().Value(RequestKeyClaimKey{}).(RequestKeyClaim); keyed {
		return r.Context()
	}
	if BodyRefused(context.Cause(r.Context())) {
		return r.Context()
	}
	return context.WithoutCancel(r.Context())
}

type RecoveryPoint interface {
	MessageRecovery | BroadcastRecovery | CommentRecovery | StatusChangeRecovery | IssueStateRecovery | UploadRecovery | DefinitionRecovery | OutageRecovery | RunReportRecovery | IssueAdmissionRecovery |
		NodeOperationsRecovery | AskRecovery
}

const requestKeyRecoveryUpdate = `
	update request_keys set recovery = $4
	where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $5 and status is null and recovery is null
`

func requestKeyRecoveryArgs[T RecoveryPoint](ctx context.Context, point T) (args []any, keyed bool, err error) {
	claim, ok := ctx.Value(RequestKeyClaimKey{}).(RequestKeyClaim)
	if !ok {
		return nil, false, nil
	}
	encoded, err := json.Marshal(point)
	if err != nil {
		return nil, false, fmt.Errorf("encode a recovery point: %w", err)
	}
	return []any{claim.Login, claim.Key, claim.Attempt, encoded, claim.CreatedAt}, true, nil
}

func BindRequestKeyRecovery[T RecoveryPoint](ctx context.Context, tx pgx.Tx, point T) error {
	args, keyed, err := requestKeyRecoveryArgs(ctx, point)
	if err != nil || !keyed {
		return err
	}
	tag, err := tx.Exec(ctx, requestKeyRecoveryUpdate, args...)
	if err != nil {
		return fmt.Errorf("commit a recovery point: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRequestKeyTakenOver
	}
	return nil
}

func QueueRequestKeyRecovery[T RecoveryPoint](ctx context.Context, b *store.WriteBatch, point T) error {
	args, keyed, err := requestKeyRecoveryArgs(ctx, point)
	if err != nil || !keyed {
		return err
	}
	b.Queue("commit a recovery point", requestKeyRecoveryUpdate, args...).Exec(func(tag pgconn.CommandTag) error {
		if tag.RowsAffected() == 0 {
			return ErrRequestKeyTakenOver
		}
		return nil
	})
	return nil
}

func ReplayRecovered[T RecoveryPoint](
	s *Server, replay func(w http.ResponseWriter, r *http.Request, point T, stored []byte),
) KeyedReplay {
	return func(w http.ResponseWriter, r *http.Request, held HeldRequestKey, stored []byte) {
		if held.Recovery == nil {
			s.ReplayStoredAnswer(w, r, KeyedRoute{}, held, false)
			return
		}
		var point T
		if err := json.Unmarshal(held.Recovery, &point); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read a recovery point: %w", err))
			return
		}
		if route, mounted := MountedRoute(r.Context()); mounted && route.NoWriteRecipients {
			replay(w, r, point, stored)
			return
		}
		var previous struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		_ = json.Unmarshal(stored, &previous)
		s.NameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
			replay(w, r, point, stored)
		}, previous.Recipients)(w, r)
	}
}

func ReplayKeptOrRecovered[T RecoveryPoint](
	s *Server, replay func(w http.ResponseWriter, r *http.Request, point T, stored []byte),
) KeyedReplay {
	recover := ReplayRecovered(s, replay)
	return func(w http.ResponseWriter, r *http.Request, held HeldRequestKey, stored []byte) {
		if stored != nil {
			s.ReplayStoredAnswer(w, r, KeyedRoute{}, held, false)
			return
		}
		recover(w, r, held, nil)
	}
}

type HeldRefusal struct {
	refusal string
}

// HoldRefusal keeps the refusal's name until the buffered answer is sent to the request's log.
func (a *HeldRefusal) HoldRefusal(name string) { a.refusal = name }

func (a *HeldRefusal) NoteRefusal(w http.ResponseWriter) {
	if a.refusal != "" {
		accesslog.NoteRefusal(w, a.refusal)
	}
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
}

// RefusalCode is the code that a refusal's body states, "" where it states none. Of a refusal too
// long to keep it is "" too, unless the write that passed the limit completed the body.
func (a *KeyedAnswer) RefusalCode() string {
	if a.Passed {
		return a.passedCode
	}
	return keptRefusalCode(a.Body.Bytes())
}

func keptRefusalCode(body []byte) string {
	var refusal ErrorBody
	if json.Unmarshal(body, &refusal) != nil {
		return ""
	}
	return refusal.Code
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
	_ = deliverWriteAnswer(a.W, a.Request, a.FinalStatus(), a.Header(), a.Body.Bytes(), a.Recipients)
}

const requestKeyAgentToken = "agent-token"

type OutsideWriteMayStandKey struct{}

func OutsideWriteMayStand(ctx context.Context) {
	if stands, ok := ctx.Value(OutsideWriteMayStandKey{}).(*atomic.Bool); ok {
		stands.Store(true)
	}
}

const PointOutside = "outside"

func (s *Server) BeforeOutsideWrite(ctx context.Context) error {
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

func RequestKeyLogin(actor model.Actor, human bool) string {
	switch {
	case human:
		return model.CanonicalLogin(actor.ID)
	case actor.Credential != nil && actor.Credential.Delegated:
		return "delegation:" + strconv.Quote(actor.Credential.Session) + ":" + strconv.Quote(actor.Credential.ActingSession)
	case actor.Credential != nil && actor.Credential.ResultsOnly && actor.Credential.CI != nil:
		return "ci-run:" + actor.Credential.CI.Repository + "#" + strconv.FormatInt(actor.Credential.CI.CheckRun, 10)
	case actor.Owner != nil:
		return model.CanonicalLogin(*actor.Owner)
	case actor.Service != nil:
		return ServiceLoginPrefix + *actor.Service
	default:
		return requestKeyAgentToken
	}
}

const StoredOwnRefusal = StoredSuccessorValue + "own refusal"

const StoredWriter = StoredSuccessorValue + "writer"

type KeySettlement struct {
	KeepsAnswer, AnsweredBeforeReadCheck, OutsideMayStand bool
}

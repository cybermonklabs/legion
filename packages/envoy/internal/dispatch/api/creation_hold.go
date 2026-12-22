package api

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// creationHeldMessage is the words of every 409 CREATION_HELD.
const creationHeldMessage = "Lists wait until every server and every named Legion daemon reads them; try again in a few minutes."

// creationHoldAnswer is the creation hold's tagged form as an answer carries it
// (creationhold.Shown, whose MarshalJSON writes it): the read route's body and a CREATION_HELD
// conflict's held.
type creationHoldAnswer struct {
	creationhold.Shown
}

// JSONSchemaBytes is the schema the OpenAPI emitter writes for the tagged form, which Shown's
// MarshalJSON, not its fields, decides: one arm for each state. The bytes are built per call, since
// the emitter writes on the schema it takes.
func (creationHoldAnswer) JSONSchemaBytes() ([]byte, error) {
	state := func(value string) map[string]any {
		return map[string]any{"type": "string", "enum": []any{value}}
	}
	daemon := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"project":  map[string]any{"type": "string", "description": "the project whose Legion daemon holds creation"},
			"cause":    map[string]any{"type": "string", "enum": []any{"none", "below", "lapsed"}},
			"declared": map[string]any{"type": "integer", "description": "the contract the daemon declared, present only for below"},
		},
		"required":             []any{"project", "cause"},
		"additionalProperties": false,
	}
	return json.Marshal(map[string]any{
		"oneOf": []any{
			map[string]any{"type": "object", "properties": map[string]any{"state": state("allowed")},
				"required": []any{"state"}, "additionalProperties": false},
			map[string]any{"type": "object", "properties": map[string]any{"state": state("unread")},
				"required": []any{"state"}, "additionalProperties": false},
			map[string]any{"type": "object", "properties": map[string]any{
				"state":   state("held"),
				"roll":    map[string]any{"type": "boolean"},
				"daemons": map[string]any{"type": "array", "items": daemon},
				"hidden":  map[string]any{"type": "boolean"},
			}, "required": []any{"state", "roll", "daemons", "hidden"}, "additionalProperties": false},
		},
		"description": "whether a document's first widened content may be created now, and why not: allowed; " +
			"unread, a hold that could not be read, which holds creation as held does; or held, where roll says a " +
			"live server process reads below this release's block schema, daemons names each holding Legion " +
			"daemon of a project the caller sees, and hidden says a daemon of a project the caller does not see " +
			"holds creation too. @legion/contracts names it CreationHoldShown",
	})
}

// InlineJSONSchema marks the schema to be written where it stands rather than declared under a
// name of its own: the name a client imports is @legion/contracts' hand-written CreationHoldShown
// (dispatch-api-limits.ts), which this schema matches.
func (creationHoldAnswer) InlineJSONSchema() {}

// creationHeldError is the 409 CREATION_HELD body: held is the hold the write met, as its caller
// is shown it.
type creationHeldError struct {
	Code  string             `json:"code"`
	Error string             `json:"error"`
	Held  creationHoldAnswer `json:"held"`
}

// creationHeldRefusal is the conflict of a write that would give a document its first widened
// content while the creation hold holds it or cannot be read, whose body is creationHeldError.
var (
	creationHeldRefusal       = apicode.Refusal{Condition: apicode.FirstWidenedContentHeld, Code: apicode.CreationHeld}
	creationHeldRefusalAnswer = routeAnswer{Status: http.StatusConflict, Body: creationHeldError{}}
)

// writeCreationHeld answers err, a document write's refusal by the creation hold
// (creationhold.ErrHeld) or its failed read (creationhold.ErrUnread), as 409 CREATION_HELD: the
// hold as the request's caller is shown it (creationHoldViewer), or unread.
func (s *server) writeCreationHeld(w http.ResponseWriter, r *http.Request, err error) {
	shown := creationhold.Unread()
	var held *creationhold.HeldError
	if errors.As(err, &held) {
		shown = held.For(s.creationHoldViewer(r, err))
	}
	code, status := refusalPair(r, apicode.CreationHeld)
	WriteJSON(w, status, creationHeldError{Code: code, Error: creationHeldMessage, Held: creationHoldAnswer{shown}})
}

// creationHoldViewer is the projects the caller of r reads, for a hold that refused its write:
// as callerViewer reads them, or, where that read fails because the request still holds its
// connection of the pool in the refused writer's transaction (a second is refused), as that
// transaction reads them (docs.CreationHeldError). The caller itself is the one r carries
// (withCallerDecided), since a sign-in's caller is read from the store too. A caller whose projects
// neither can read is shown no daemon's project.
func (s *server) creationHoldViewer(r *http.Request, err error) model.Viewer {
	viewer, viewerErr := s.callerViewer(r)
	var refused *docs.CreationHeldError
	if viewerErr != nil && errors.As(err, &refused) {
		var caller model.Actor
		if caller, _, viewerErr = s.optionalActor(r.WithContext(accesslog.Detached(r.Context()))); viewerErr == nil {
			viewer, viewerErr = access.Resolve(asof.WithoutCut(r.Context()), refused.Through, caller)
		}
	}
	if viewerErr != nil {
		return model.Viewer{}
	}
	return viewer
}

// withCallerDecided is r carrying its caller as optionalActor resolves it (withResolvedCaller),
// unless a layer before the handler decided it already. A handler whose document write can meet
// the creation hold, and whose caller no layer before it decides, calls it first, before anything
// resolves its caller: the hold's refusal is written while the write's transaction holds the
// request's connection of the pool, and names the hold as that caller is shown it
// (creationHoldViewer), which a caller that only the store can resolve, a person's sign-in among
// them, could no longer be resolved for then.
func (s *server) withCallerDecided(r *http.Request) *http.Request {
	if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); decided {
		return r
	}
	return s.withResolvedCaller(r)
}

// getCreationHold answers GET /api/v2/block-schema/creation: one read of the creation hold, as the
// caller is shown it, and unread where the read failed.
func (s *server) getCreationHold(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	shown := creationhold.Unread()
	if hold, err := creationhold.Read(r.Context(), pool, pmdoc.SchemaVersion(), s.clock().Now()); err == nil {
		viewer, err := s.callerViewer(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		shown = hold.For(viewer)
	}
	WriteJSON(w, http.StatusOK, creationHoldAnswer{shown})
}

// legionDaemonContractHeader names the daemon API contract a Legion daemon's request declares
// (packages/daemon's daemonContractHeader), which Dispatch cannot import.
const legionDaemonContractHeader = "Legion-Daemon-Contract"

// recordDaemonDeclaration is the layer every route of the table runs behind once its broker token
// is decided (decideBrokerToken): a request that its project's Legion daemon made with its own
// broker token (decidedProjectDaemon, for the project the token names) records the contract its
// Legion-Daemon-Contract header declares as that daemon's latest declaration (creationhold.Record)
// and notes it on the access line (accesslog.NoteDaemon). No other request records anything,
// whatever header or session its body names. A record that fails is logged and the request goes on.
func (s *server) recordDaemonDeclaration(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if project, named := s.callerProject(r); named && s.decidedProjectDaemon(r, project) {
			contract := declaredContract(r.Header.Get(legionDaemonContractHeader))
			pool, err := s.readyPool()
			if err == nil {
				err = creationhold.Record(r.Context(), pool, cmp.Or(s.deps.DeclarationLog, s.log()), cmp.Or(s.deps.BuildCommit, buildversion.String()), project, contract, s.clock().Now())
			}
			if err != nil {
				s.log().Warn("dispatch: record a Legion daemon's declared contract", "project", project, "error", err)
			}
			accesslog.NoteDaemon(r.Context(), legionDaemonSessionOf(project), contract)
		}
		handler(w, r)
	}
}

// decidedProjectDaemon is callerIsProjectDaemon read from the caller as its authentication decided
// it, not through the request's writer: the writer notes the caller on the access line as the
// session it records, and this layer runs before every route, whose own caller must keep the kind
// its authentication noted, such as a broker token's.
func (s *server) decidedProjectDaemon(r *http.Request, project string) bool {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		return false
	}
	return issueWriter{actor: caller.Recorded(), credential: caller.Credential, callerProject: project}.provesProjectDaemon(project)
}

// declaredContract is the contract a Legion-Daemon-Contract header declares: a non-negative whole
// number the store's integer column holds, and nil for an absent header or one that is no such
// number, which counts as a daemon that declared none.
func declaredContract(header string) *int {
	contract, err := strconv.ParseInt(strings.TrimSpace(header), 10, 32)
	if err != nil || contract < 0 {
		return nil
	}
	return new(int(contract))
}

// creationHoldReads names, for POST /api/v1/_test/creation-hold/fail, each read of the creation
// hold a test can fail, in the order creationhold.Read makes them.
var creationHoldReads = map[string]docs.CreationHoldRead{
	"fleet":           docs.CreationHoldFleetRead,
	"declarations":    docs.CreationHoldDeclarationsRead,
	"legion_settings": docs.CreationHoldSettingsRead,
}

// creationHoldFailInput is the body of POST /api/v1/_test/creation-hold/fail.
type creationHoldFailInput struct {
	Read string `json:"read" enum:"fleet,declarations,legion_settings" required:"true"`
}

// failCreationHoldRead arms this process's document service to fail its next read of the creation
// hold at the read the body names (docs.Service.FailCreationHoldRead).
func (s *server) failCreationHoldRead(w http.ResponseWriter, r *http.Request) {
	hooks, ok := s.requireDocumentTestHooks(w, r)
	if !ok {
		return
	}
	var input creationHoldFailInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read, known := creationHoldReads[input.Read]
	if !known {
		writeError(w, r, apicode.InvalidBody, `read must be "fleet", "declarations" or "legion_settings"`)
		return
	}
	if err := hooks.FailCreationHoldRead(read); err != nil {
		writeDocumentTestHookError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// creationHoldAgeInput is the body of POST /api/v1/_test/creation-hold/age.
type creationHoldAgeInput struct {
	Project string `json:"project" required:"true"`
	AgeMS   *int64 `json:"age_ms" required:"true"`
}

// ageDaemonDeclaration moves the renewed_at of one Legion daemon's recorded declaration back by
// the body's span, so a test judges a lapsed record without waiting two declaration periods.
func (s *server) ageDaemonDeclaration(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input creationHoldAgeInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Project == "" || input.AgeMS == nil || *input.AgeMS < 0 {
		writeError(w, r, apicode.InvalidBody, "supply the project and a non-negative age_ms")
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	tag, err := tx.Exec(r.Context(), `
		update legion_daemon_declarations set renewed_at = renewed_at - ($2::double precision / 1000) * interval '1 second'
		where project = $1`, input.Project, *input.AgeMS)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, r, apicode.NothingToAge, "no Legion daemon of that project has a recorded declaration")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

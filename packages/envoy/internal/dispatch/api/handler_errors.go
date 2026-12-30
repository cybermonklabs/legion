package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func documentErrorCode(err error) (apicode.Code, bool) {
	switch {
	case errors.Is(err, docs.ErrServiceUnavailable):
		return apicode.DocServiceUnavailable, true
	case errors.Is(err, docs.ErrDocumentUnloadable):
		return apicode.DocumentUnloadable, true
	case errors.Is(err, docs.ErrDocNewerContent):
		return apicode.DocNewerContent, true
	case errors.Is(err, docs.ErrDocSchema):
		return apicode.DocSchema, true
	}
	return apicode.InternalError, false
}

type editPreconditionCurrent struct {
	Blocks   []model.EditBlockPrecondition `json:"blocks"`
	Document string                        `json:"document"`
	Version  *int                          `json:"version,omitempty"`
}

type editPreconditionError struct {
	Code            string                           `json:"code"`
	Current         editPreconditionCurrent          `json:"current"`
	Error           string                           `json:"error"`
	Mismatches      []model.EditPreconditionMismatch `json:"mismatches"`
	UnguardedBlocks []model.EditBlockPrecondition    `json:"unguarded_blocks,omitempty"`
}

func editPreconditionBody(r *http.Request, failed *docs.ErrPreconditionFailed) (editPreconditionError, int) {
	body, status := preconditionBody(r, failed.CurrentDocument, failed.Mismatches, failed.Error())
	body.UnguardedBlocks = failed.Unguarded
	return body, status
}

func preconditionBody(r *http.Request, currentDocument string, mismatches []model.EditPreconditionMismatch, message string) (editPreconditionError, int) {
	currentBlocks := make([]model.EditBlockPrecondition, 0)
	for _, mismatch := range mismatches {
		if mismatch.Scope == "block" && mismatch.Current != nil {
			currentBlocks = append(currentBlocks, model.EditBlockPrecondition{
				ID: mismatch.BlockID, Token: *mismatch.Current,
			})
		}
	}
	code, status := refusalPair(r, apicode.PreconditionFailed)
	return editPreconditionError{
		Code:       code,
		Current:    editPreconditionCurrent{Blocks: currentBlocks, Document: currentDocument},
		Error:      message,
		Mismatches: mismatches,
	}, status
}

type editLostError struct {
	Code         string        `json:"code"`
	Error        string        `json:"error"`
	LostOps      *[]int        `json:"lost_ops,omitempty"`
	Participants []model.Actor `json:"participants"`
	Suggestion   *string       `json:"suggestion,omitempty"`
}

func (s *server) visibleLostEdit(r *http.Request, original *docs.ErrEditLost) *docs.ErrEditLost {
	if r == nil || len(original.Participants) == 0 {
		return original
	}
	ctx := r.Context()
	viewer, limited := restrictedPersonViewer(ctx)
	if !limited {
		named := *original
		named.Participants = s.namedParticipants(ctx, original.Participants)
		return &named
	}
	filtered := *original
	filtered.Participants = nil
	if original.ArtifactID == "" {
		return &filtered
	}
	pool := s.deps.Store.Pool
	project, _, err := graphstore.ScopeOf(ctx, pool, nil, &original.ArtifactID)
	if err != nil {
		slog.Warn("dispatch: read the project of a concurrent edit refusal", "error", err)
		return &filtered
	}
	if project == "" || !viewerReads(viewer, project) {
		return &filtered
	}
	candidates := make([]string, 0, len(original.Participants))
	for _, participant := range original.Participants {
		if login, ok := actorPerson(participant); ok {
			candidates = append(candidates, login)
		}
	}
	if len(candidates) == 0 {
		return &filtered
	}
	names, err := projectNamedPeople(ctx, pool, viewer, project, candidates)
	if err != nil {
		slog.Warn("dispatch: read visible participants of a concurrent edit refusal", "error", err)
		return &filtered
	}
	slices.Sort(names)
	var visible []model.Actor
	for _, participant := range original.Participants {
		if login, ok := actorPerson(participant); ok {
			if _, named := slices.BinarySearch(names, login); named {
				visible = append(visible, participant)
			}
		}
	}
	filtered.Participants = s.namedParticipants(ctx, visible)
	return &filtered
}

func (s *server) namedParticipants(ctx context.Context, participants []model.Actor) []model.Actor {
	var named []model.Actor
	for _, participant := range participants {
		shown, err := s.namedActor(ctx, participant)
		if err != nil {
			slog.Warn("dispatch: read which participants of a concurrent edit the caller sees", "error", err)
			return nil
		}
		named = append(named, shown)
	}
	return named
}

func deletedPostError(kind refs.ItemKind) *apiError {
	return errorf(apicode.PostDeleted, "this %s is deleted", kind)
}

const sessionProjectHiddenText = "This session was placed in, or has used, a project that its credential does not reach. Start a new session."

func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	if r != nil && startsAgain(r.Context()) {
		return
	}
	err = s.uploadRefusal(err)
	if store.ReadSQLState(err).Is(store.SessionProjectHiddenState) {
		err = errorf(apicode.SessionProjectHidden, sessionProjectHiddenText)
	}
	closed := accesslog.ClosedByClient(w, err)
	var formRefusal *specFormRefusal
	if errors.As(err, &formRefusal) {
		code, status := refusalPair(r, apicode.SpecForm)
		WriteJSON(w, status, formRefusal.body(code))
		return
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		if apiErr.retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(apiErr.retryAfter))
		}
		if apiErr.scope != "" {
			w.Header().Set("WWW-Authenticate", insufficientScopeChallenge(apiErr.scope))
		}
		if apiErr.statusOverride != 0 {
			writeErrorAt(w, r, apiErr.code, apiErr.statusOverride, apiErr.message)
			return
		}
		writeError(w, r, apiErr.code, apiErr.message)
		if name, status, _ := codePair(requestAPIVersion(r), apiErr.code); status == http.StatusInternalServerError && !closed {
			s.logHandlerError(r, slog.LevelError, "dispatch: API handler failed", err, "code", name)
		}
		return
	}
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		code, status := refusalPair(r, apicode.ParentStatusConflict)
		WriteJSON(w, status, conflict.body(code))
		return
	}
	var deleted *artifactDeletedRefusal
	if errors.As(err, &deleted) {
		code, status := refusalPair(r, apicode.ArtifactDeleted)
		w.Header().Set("Cache-Control", "no-store")
		WriteJSON(w, status, s.deletedArtifactBody(refusalContext(r), deleted, code))
		return
	}
	// (refuseOpenForeignChildren in issue_parent.go).
	var open openForeignChildrenError
	if errors.As(err, &open) {
		code, status := refusalPair(r, apicode.ForeignChildOpen)
		WriteJSON(w, status, open.body(code))
		return
	}
	documentCode, documentError := documentErrorCode(err)
	switch {
	case documentError && documentCode == apicode.DocServiceUnavailable:
		writeError(w, r, documentCode, docs.ErrServiceUnavailable.Error())
		return
	case documentError && documentCode == apicode.DocumentUnloadable:
		writeError(w, r, documentCode, docs.ErrDocumentUnloadable.Error())
		s.logHandlerError(r, slog.LevelWarn, "dispatch: API document history cannot load", err)
		return
	case documentError && documentCode == apicode.DocNewerContent:
		var newer *docs.NewerContentError
		message := docs.ErrDocNewerContent.Error()
		var elements []string
		if errors.As(err, &newer) {
			message = newer.Error()
			elements = newer.Elements
		}
		writeError(w, r, documentCode, message)
		s.log().Warn("dispatch: API document holds an element this build cannot read", "elements", elements)
		return
	}
	var ambiguousQuote *docs.ErrAnchorAmbiguous
	if errors.As(err, &ambiguousQuote) {
		writeAmbiguousTarget(w, r, ambiguousQuote.Error(), ambiguousQuote.Candidates)
		return
	}
	var ambiguous *pmdoc.ErrTargetAmbiguous
	if errors.As(err, &ambiguous) {
		writeAmbiguousTarget(w, r, ambiguous.Error(), ambiguous.Candidates)
		return
	}

	var preconditionFailed *docs.ErrPreconditionFailed
	if errors.As(err, &preconditionFailed) {
		body, status := editPreconditionBody(r, preconditionFailed)
		WriteJSON(w, status, body)
		return
	}
	var lostEdit *docs.ErrEditLost
	if errors.As(err, &lostEdit) {
		lostEdit = s.visibleLostEdit(r, lostEdit)
		code, status := refusalPair(r, apicode.EditLostToConcurrentChange)
		body := editLostError{
			Code:         code,
			Error:        lostEdit.Error(),
			Participants: participantsOrEmpty(lostEdit.Participants),
		}
		if lostEdit.Suggestion != "" {
			body.Suggestion = &lostEdit.Suggestion
		} else {
			body.LostOps = &lostEdit.Ops
		}
		WriteJSON(w, status, body)
		return
	}
	var invalidPrecondition *docs.ErrInvalidPrecondition
	if errors.As(err, &invalidPrecondition) {
		writeError(w, r, apicode.InvalidPrecondition, invalidPrecondition.Error())
		return
	}
	if errors.Is(err, docs.ErrPreconditionBusy) {
		writeError(w, r, apicode.EditQueueFull, docs.ErrPreconditionBusy.Error())
		return
	}
	var answeredAskKept *docs.ErrAnsweredAskKept
	if errors.As(err, &answeredAskKept) {
		writeError(w, r, apicode.AnsweredAskKept, answeredAskKept.Error())
		return
	}
	var invalidAskBlock *docs.ErrInvalidAskBlock
	if errors.As(err, &invalidAskBlock) {
		writeError(w, r, apicode.InvalidAskBlock, invalidAskBlock.Error())
		return
	}
	var invalidCICheck *docs.ErrInvalidCICheck
	if errors.As(err, &invalidCICheck) {
		writeError(w, r, apicode.InvalidCICheck, invalidCICheck.Error())
		return
	}
	var invalidCheckBranches *docs.ErrInvalidCheckBranches
	if errors.As(err, &invalidCheckBranches) {
		writeError(w, r, apicode.InvalidCheckBranches, invalidCheckBranches.Error())
		return
	}
	if message, refused := refusalWords[*graphstore.InvalidAttributeValueError](err, graphstore.ErrInvalidAttributeValue); refused {
		writeError(w, r, apicode.InvalidAttributeValue, message)
		return
	}
	if errors.Is(err, graphstore.ErrAuthorNamesNobody) {
		writeError(w, r, apicode.AuthorNamesNobody, graphstore.ErrAuthorNamesNobody.Error())
		return
	}
	if message, refused := refusalWords[*graphstore.VisibilityNotAdmittedError](err, graphstore.ErrVisibilityNotAdmitted); refused {
		writeError(w, r, apicode.VisibilityNotAdmitted, message)
		return
	}
	if message, refused := refusalWords[*graphstore.SupertagNotHeldError](err, graphstore.ErrSupertagNotHeld); refused {
		writeError(w, r, apicode.SupertagNotHeld, message)
		return
	}
	if message, refused := refusalWords[*graphstore.InvalidPointerError](err, graphstore.ErrInvalidPointer); refused {
		writeError(w, r, apicode.InvalidPointer, message)
		return
	}
	if message, refused := widerThanParentWords(err); refused {
		writeError(w, r, apicode.VisibilityWiderThanParent, message)
		return
	}
	if message, refused := refusalWords[*graphstore.PointerAlreadyAssertedError](err, graphstore.ErrPointerAlreadyAsserted); refused {
		writeError(w, r, apicode.PointerAlreadyAsserted, message)
		return
	}
	if errors.Is(err, graphstore.ErrPointerNotHeld) {
		writeError(w, r, apicode.NotFound, graphstore.ErrPointerNotHeld.Error())
		return
	}
	var unrepresentableAsk *docs.ErrAskBlockUnrepresentable
	if errors.As(err, &unrepresentableAsk) {
		writeError(w, r, apicode.AskBlockText, unrepresentableAsk.Error())
		return
	}
	var invalidOp *docs.ErrInvalidOp
	if errors.As(err, &invalidOp) {
		writeError(w, r, apicode.InvalidOp, invalidOp.Error())
		return
	}
	if errors.Is(err, pmdoc.ErrTargetSpansBlocks) {
		writeError(w, r, apicode.TargetSpansBlocks, err.Error())
		return
	}
	var crossed *docs.ErrFindCrossesSpan
	if errors.As(err, &crossed) {
		writeError(w, r, apicode.FindCrossesSpan, crossed.Error())
		return
	}
	var doesNotFit *docs.ErrInsertDoesNotFit
	if errors.As(err, &doesNotFit) {
		writeError(w, r, apicode.InsertDoesNotFit, doesNotFit.Error())
		return
	}
	if errors.Is(err, pmdoc.ErrTableWidth) {
		writeError(w, r, apicode.TableWidth, err.Error())
		return
	}
	if errors.Is(err, docs.ErrAnchorMissing) {
		writeError(w, r, apicode.AnchorMissing, err.Error())
		return
	}
	if errors.Is(err, docs.ErrAnchorOrphaned) {
		writeError(w, r, apicode.AnchorOrphaned, err.Error())
		return
	}
	if errors.Is(err, pmdoc.ErrTargetNotFound) {
		writeError(w, r, apicode.TargetNotFound, err.Error())
		return
	}
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) {
		writeError(w, r, apicode.InvalidMarkdown, err.Error())
		return
	}
	if docs.IsTooLarge(err) {
		writeError(w, r, apicode.CapExceededTooLarge, err.Error())
		s.logHandlerError(r, slog.LevelWarn, "dispatch: API refused a document too large to store", err)
		return
	}
	if documentError && documentCode == apicode.DocSchema {
		var outside *docs.OutsideSchemaError
		if errors.As(err, &outside) {
			writeError(w, r, apicode.DocSchema, outside.Error())
			s.logHandlerError(r, slog.LevelWarn, "dispatch: API document outside Proof schema", err)
			return
		}
		writeError(w, r, apicode.DocSchemaInternal, err.Error())
		s.logHandlerError(r, slog.LevelError, "dispatch: API document outside Proof schema", err)
		return
	}
	if errors.Is(err, docs.ErrIssueClosed) {
		writeError(w, r, apicode.IssueClosed, err.Error())
		return
	}
	if errors.Is(err, docs.ErrEarlierPageRefused) {
		writeError(w, r, apicode.EarlierPageRefused, docs.EarlierPageRefusedMessage)
		return
	}
	if errors.Is(err, docs.ErrDocumentDeletedSinceRead) {
		writeError(w, r, apicode.DocumentDeletedSinceRead, docs.DocumentDeletedSinceReadMessage)
		return
	}
	var retired *docs.RetiredDocumentError
	if errors.As(err, &retired) {
		artifact := model.Artifact{ID: retired.ID, IssueKey: retired.IssueKey, Name: retired.Name, Slug: retired.Slug}
		s.writeHandlerError(w, r, retiredDocumentRefusal(artifact, retired.Name, func() (int, error) { return retired.LatestVersion, nil }))
		return
	}
	if refusal := transactionTimeoutError(r, err); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if code, noun, lost := s.lostPathRow(r); lost {
			writeError(w, r, code, noun+" not found")
			return
		}
		writeError(w, r, apicode.NotFound, "not found")
		return
	}
	refused, policy := privilegeRefusal(err)
	if policy {
		code, noun := apicode.NotFound, "row"
		if route, mounted := mountedRoute(refusalContext(r)); mounted {
			code, noun = sightNotFound(*route)
		}
		writeError(w, r, code, noun+" not found")
		return
	}
	writeError(w, r, apicode.InternalError, "internal server error")
	if refused != nil {
		s.log().Error("dispatch: the request role lacks a privilege", "table", refusedTable(refused))
		return
	}
	if !closed {
		s.logHandlerError(r, slog.LevelError, "dispatch: API handler failed", err)
	}
}

func refusalContext(r *http.Request) context.Context {
	if r == nil {
		return context.Background()
	}
	return r.Context()
}

func privilegeRefusal(err error) (refused *pgconn.PgError, policy bool) {
	if !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
		return nil, false
	}
	return refused, strings.Contains(refused.Message, "row-level security policy")
}

func refusedTable(refused *pgconn.PgError) string {
	if refused.TableName != "" {
		return refused.TableName
	}
	if rest, ok := strings.CutPrefix(refused.Message, "permission denied for column "); ok {
		if _, table, found := strings.Cut(rest, " of relation "); found {
			return strings.Trim(table, `"`)
		}
	}
	for _, prefix := range []string{
		"permission denied for table ",
		"permission denied for view ",
		"permission denied for materialized view ",
		"permission denied for relation ",
		"permission denied for sequence ",
	} {
		if table, ok := strings.CutPrefix(refused.Message, prefix); ok {
			return table
		}
	}
	return ""
}

func (s *server) logHandlerError(r *http.Request, level slog.Level, message string, err error, args ...any) {
	args = append(args, "error", docs.LoggedFault(err))
	if site := handlerSite(); site != "" {
		args = append(args, "site", site)
	}
	if r != nil {
		if route := accesslog.RouteOf(r.Context()); route != "" {
			args = append(args, "route", route)
		}
	}
	s.log().Log(context.Background(), level, message, args...)
}

var handlerErrorWriters = map[string]bool{}

func init() {
	for _, writer := range []any{
		(*server).writeHandlerError,
		(*server).writeAuthenticationError,
		(*server).writeClaimError,
		(*server).writeEnvoyError,
		(*server).writeIDPrefixError,
		(*server).writeUploadDocumentError,
		(*server).writeTextRefusal,
		(*server).writeBrokerLookupError,
		(*server).writeV2DecodeError,
		(*server).writeUploadNoTokenError,
		(*server).writeStatusChangeRefusal,
		(*server).writeRoundTrip,
		(*server).refuseStatusChangeKey,
		(*server).refuseKeyed,
		(*server).refusePriorityWrite,
	} {
		handlerErrorWriters[runtime.FuncForPC(reflect.ValueOf(writer).Pointer()).Name()] = true
	}
}

func handlerSite() string {
	var callers [32]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers[:])])
	writing := false
	for {
		frame, more := frames.Next()
		switch {
		case handlerErrorWriters[frame.Function]:
			writing = true
		case writing:
			function := frame.Function[strings.LastIndexByte(frame.Function, '/')+1:]
			return function + ":" + strconv.Itoa(frame.Line)
		}
		if !more {
			return ""
		}
	}
}

func refusalWords[T error](err, sentinel error) (string, bool) {
	if !errors.Is(err, sentinel) {
		return "", false
	}
	var refusal T
	if errors.As(err, &refusal) {
		return refusal.Error(), true
	}
	return sentinel.Error(), true
}

type errorAnswer struct {
	outer  http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *errorAnswer) Header() http.Header         { return a.header }
func (a *errorAnswer) Write(p []byte) (int, error) { return a.body.Write(p) }
func (a *errorAnswer) WriteHeader(status int)      { a.status = status }

func (a *errorAnswer) Unwrap() http.ResponseWriter { return a.outer }

type ambiguousTargetError struct {
	Candidates []pmdoc.Candidate `json:"candidates"`
	Code       string            `json:"code"`
	Error      string            `json:"error"`
}

func writeAmbiguousTarget(w http.ResponseWriter, r *http.Request, message string, candidates []pmdoc.Candidate) {
	code, status := refusalPair(r, apicode.TargetAmbiguous)
	WriteJSON(w, status, ambiguousTargetError{
		Candidates: candidates,
		Code:       code,
		Error:      message,
	})
}

type ambiguousIDError struct {
	Candidates []refs.Candidate `json:"candidates"`
	Code       string           `json:"code"`
	Error      string           `json:"error"`
}

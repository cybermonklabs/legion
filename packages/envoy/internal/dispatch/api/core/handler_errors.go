package core

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

type EditPreconditionError struct {
	Code            string                           `json:"code"`
	Current         editPreconditionCurrent          `json:"current"`
	Error           string                           `json:"error"`
	Mismatches      []model.EditPreconditionMismatch `json:"mismatches"`
	UnguardedBlocks []model.EditBlockPrecondition    `json:"unguarded_blocks,omitempty"`
}

func editPreconditionBody(failed *docs.ErrPreconditionFailed) EditPreconditionError {
	body := preconditionBody(failed.CurrentDocument, failed.Mismatches, failed.Error())
	body.UnguardedBlocks = failed.Unguarded
	return body
}

func preconditionBody(currentDocument string, mismatches []model.EditPreconditionMismatch, message string) EditPreconditionError {
	currentBlocks := make([]model.EditBlockPrecondition, 0)
	for _, mismatch := range mismatches {
		if mismatch.Scope == "block" && mismatch.Current != nil {
			currentBlocks = append(currentBlocks, model.EditBlockPrecondition{
				ID: mismatch.BlockID, Token: *mismatch.Current,
			})
		}
	}
	return EditPreconditionError{
		Current:    editPreconditionCurrent{Blocks: currentBlocks, Document: currentDocument},
		Error:      message,
		Mismatches: mismatches,
	}
}

func writeEditPrecondition(w http.ResponseWriter, r *http.Request, body EditPreconditionError) {
	WriteBody(w, r, apicode.PreconditionFailed, 0, func(name string) any {
		body.Code = name
		return body
	})
}

type EditLostError struct {
	Code         string        `json:"code"`
	Error        string        `json:"error"`
	LostOps      *[]int        `json:"lost_ops,omitempty"`
	Participants []model.Actor `json:"participants"`
	Suggestion   *string       `json:"suggestion,omitempty"`
}

func (s *Server) visibleLostEdit(r *http.Request, original *docs.ErrEditLost) *docs.ErrEditLost {
	if r == nil || len(original.Participants) == 0 {
		return original
	}
	ctx := r.Context()
	viewer, limited := RestrictedPersonViewer(ctx)
	if !limited {
		return original
	}
	filtered := *original
	filtered.Participants = nil
	if original.ArtifactID == "" {
		return &filtered
	}
	pool := s.Deps.Store.Pool
	project, _, err := graphstore.ScopeOf(ctx, pool, nil, &original.ArtifactID)
	if err != nil {
		slog.Warn("dispatch: read the project of a concurrent edit refusal", "error", err)
		return &filtered
	}
	if project == "" || !ViewerReads(viewer, project) {
		return &filtered
	}
	candidates := make([]string, 0, len(original.Participants))
	for _, participant := range original.Participants {
		if login, ok := ActorPerson(participant); ok {
			candidates = append(candidates, login)
		}
	}
	if len(candidates) == 0 {
		return &filtered
	}
	names, err := ProjectNamedPeople(ctx, pool, viewer, project, candidates)
	if err != nil {
		slog.Warn("dispatch: read visible participants of a concurrent edit refusal", "error", err)
		return &filtered
	}
	slices.Sort(names)
	for _, participant := range original.Participants {
		if login, ok := ActorPerson(participant); ok {
			if _, visible := slices.BinarySearch(names, login); visible {
				filtered.Participants = append(filtered.Participants, participant)
			}
		}
	}
	return &filtered
}

func DeletedPostError(kind refs.ItemKind) *ApiError {
	return Errorf(apicode.PostDeleted, "this %s is deleted", kind)
}

func (s *Server) WriteHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	err = s.uploadRefusal(err)
	closed := accesslog.ClosedByClient(w, err)
	// with. refuseSpecForm held it to what r's caller sees (specFormRefusal.heldTo) on the
	var formRefusal *specFormRefusal
	if errors.As(err, &formRefusal) {
		WriteBody(w, r, apicode.SpecForm, 0, func(name string) any {
			return formRefusal.body(name)
		})
		return
	}
	var apiErr *ApiError
	if errors.As(err, &apiErr) {
		if apiErr.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(apiErr.RetryAfter))
		}
		if apiErr.scope != "" {
			w.Header().Set("WWW-Authenticate", insufficientScopeChallenge(apiErr.scope))
		}
		if apiErr.statusOverride != 0 {
			WriteErrorAt(w, r, apiErr.Code, apiErr.statusOverride, apiErr.Message)
			return
		}
		WriteError(w, r, apiErr.Code, apiErr.Message)
		if name, status, _ := apirefusal.VersionPair(RequestRefusalForm(r), apiErr.Code); status == http.StatusInternalServerError && !closed {
			s.LogHandlerError(r, slog.LevelError, "dispatch: API handler failed", err, "code", name)
		}
		return
	}
	var conflict *ParentStatusConflict
	if errors.As(err, &conflict) {
		WriteBody(w, r, apicode.ParentStatusConflict, 0, func(name string) any {
			return conflict.Body(name)
		})
		return
	}
	var fileBase *fileBaseMismatch
	if errors.As(err, &fileBase) {
		writeEditPrecondition(w, r, fileUploadPreconditionBody(fileBase.kind, fileBase.name, fileBase.named, fileBase.standing))
		return
	}
	var deleted *ArtifactDeletedRefusal
	if errors.As(err, &deleted) {
		w.Header().Set("Cache-Control", "no-store")
		WriteBody(w, r, apicode.ArtifactDeleted, 0, func(name string) any {
			return deleted.body(name)
		})
		return
	}
	// (refuseOpenForeignChildren in issue_parent.go).
	var open openForeignChildrenError
	if errors.As(err, &open) {
		WriteBody(w, r, apicode.ForeignChildOpen, 0, func(name string) any {
			return open.body(name)
		})
		return
	}
	documentCode, documentError := documentErrorCode(err)
	switch {
	case documentError && documentCode == apicode.DocServiceUnavailable:
		WriteError(w, r, documentCode, docs.ErrServiceUnavailable.Error())
		return
	case documentError && documentCode == apicode.DocumentUnloadable:
		WriteError(w, r, documentCode, docs.ErrDocumentUnloadable.Error())
		s.LogHandlerError(r, slog.LevelWarn, "dispatch: API document history cannot load", err)
		return
	case documentError && documentCode == apicode.DocNewerContent:
		var newer *docs.NewerContentError
		message := docs.ErrDocNewerContent.Error()
		var elements []string
		if errors.As(err, &newer) {
			message = newer.Error()
			elements = newer.Elements
		}
		WriteError(w, r, documentCode, message)
		s.Log().Warn("dispatch: API document holds an element this build cannot read", "elements", elements)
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
		writeEditPrecondition(w, r, editPreconditionBody(preconditionFailed))
		return
	}
	var lostEdit *docs.ErrEditLost
	if errors.As(err, &lostEdit) {
		lostEdit = s.visibleLostEdit(r, lostEdit)
		WriteBody(w, r, apicode.EditLostToConcurrentChange, 0, func(name string) any {
			body := EditLostError{
				Code:         name,
				Error:        lostEdit.Error(),
				Participants: participantsOrEmpty(lostEdit.Participants),
			}
			if lostEdit.Suggestion != "" {
				body.Suggestion = &lostEdit.Suggestion
			} else {
				body.LostOps = &lostEdit.Ops
			}
			return body
		})
		return
	}
	var invalidPrecondition *docs.ErrInvalidPrecondition
	if errors.As(err, &invalidPrecondition) {
		WriteError(w, r, apicode.InvalidPrecondition, invalidPrecondition.Error())
		return
	}
	if errors.Is(err, docs.ErrPreconditionBusy) {
		WriteError(w, r, apicode.EditQueueFull, docs.ErrPreconditionBusy.Error())
		return
	}
	var answeredAskKept *docs.ErrAnsweredAskKept
	if errors.As(err, &answeredAskKept) {
		WriteError(w, r, apicode.AnsweredAskKept, answeredAskKept.Error())
		return
	}
	var invalidAskBlock *docs.ErrInvalidAskBlock
	if errors.As(err, &invalidAskBlock) {
		WriteError(w, r, apicode.InvalidAskBlock, invalidAskBlock.Error())
		return
	}
	var invalidCICheck *docs.ErrInvalidCICheck
	if errors.As(err, &invalidCICheck) {
		WriteError(w, r, apicode.InvalidCICheck, invalidCICheck.Error())
		return
	}
	var invalidCheckBranches *docs.ErrInvalidCheckBranches
	if errors.As(err, &invalidCheckBranches) {
		WriteError(w, r, apicode.InvalidCheckBranches, invalidCheckBranches.Error())
		return
	}
	if message, refused := refusalWords[*graphstore.InvalidAttributeValueError](err, graphstore.ErrInvalidAttributeValue); refused {
		WriteError(w, r, apicode.InvalidAttributeValue, message)
		return
	}
	if errors.Is(err, graphstore.ErrAuthorNamesNobody) {
		WriteError(w, r, apicode.AuthorNamesNobody, graphstore.ErrAuthorNamesNobody.Error())
		return
	}
	if message, refused := refusalWords[*graphstore.VisibilityNotAdmittedError](err, graphstore.ErrVisibilityNotAdmitted); refused {
		WriteError(w, r, apicode.VisibilityNotAdmitted, message)
		return
	}
	if message, refused := refusalWords[*graphstore.SupertagNotHeldError](err, graphstore.ErrSupertagNotHeld); refused {
		WriteError(w, r, apicode.SupertagNotHeld, message)
		return
	}
	if message, refused := refusalWords[*graphstore.InvalidPointerError](err, graphstore.ErrInvalidPointer); refused {
		WriteError(w, r, apicode.InvalidPointer, message)
		return
	}
	if message, refused := widerThanParentWords(err); refused {
		WriteError(w, r, apicode.VisibilityWiderThanParent, message)
		return
	}
	if message, refused := refusalWords[*graphstore.PointerAlreadyAssertedError](err, graphstore.ErrPointerAlreadyAsserted); refused {
		WriteError(w, r, apicode.PointerAlreadyAsserted, message)
		return
	}
	if errors.Is(err, graphstore.ErrPointerNotHeld) {
		WriteError(w, r, apicode.NotFound, graphstore.ErrPointerNotHeld.Error())
		return
	}
	var unrepresentableAsk *docs.ErrAskBlockUnrepresentable
	if errors.As(err, &unrepresentableAsk) {
		WriteError(w, r, apicode.AskBlockText, unrepresentableAsk.Error())
		return
	}
	var invalidOp *docs.ErrInvalidOp
	if errors.As(err, &invalidOp) {
		WriteError(w, r, apicode.InvalidOp, invalidOp.Error())
		return
	}
	if errors.Is(err, pmdoc.ErrTargetSpansBlocks) {
		WriteError(w, r, apicode.TargetSpansBlocks, err.Error())
		return
	}
	var crossed *docs.ErrFindCrossesSpan
	if errors.As(err, &crossed) {
		WriteError(w, r, apicode.FindCrossesSpan, crossed.Error())
		return
	}
	var doesNotFit *docs.ErrInsertDoesNotFit
	if errors.As(err, &doesNotFit) {
		WriteError(w, r, apicode.InsertDoesNotFit, doesNotFit.Error())
		return
	}
	if errors.Is(err, pmdoc.ErrTableWidth) {
		WriteError(w, r, apicode.TableWidth, err.Error())
		return
	}
	if errors.Is(err, docs.ErrAnchorMissing) {
		WriteError(w, r, apicode.AnchorMissing, err.Error())
		return
	}
	if errors.Is(err, docs.ErrAnchorOrphaned) {
		WriteError(w, r, apicode.AnchorOrphaned, err.Error())
		return
	}
	if errors.Is(err, pmdoc.ErrTargetNotFound) {
		WriteError(w, r, apicode.TargetNotFound, err.Error())
		return
	}
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) {
		WriteError(w, r, apicode.InvalidMarkdown, err.Error())
		return
	}
	if docs.IsTooLarge(err) {
		WriteError(w, r, apicode.CapExceededTooLarge, err.Error())
		s.LogHandlerError(r, slog.LevelWarn, "dispatch: API refused a document too large to store", err)
		return
	}
	if documentError && documentCode == apicode.DocSchema {
		var outside *docs.OutsideSchemaError
		if errors.As(err, &outside) {
			WriteError(w, r, apicode.DocSchema, outside.Error())
			s.LogHandlerError(r, slog.LevelWarn, "dispatch: API document outside Proof schema", err)
			return
		}
		WriteError(w, r, apicode.DocSchemaInternal, err.Error())
		s.LogHandlerError(r, slog.LevelError, "dispatch: API document outside Proof schema", err)
		return
	}
	if errors.Is(err, docs.ErrIssueClosed) {
		WriteError(w, r, apicode.IssueClosed, err.Error())
		return
	}
	if errors.Is(err, docs.ErrEarlierPageRefused) {
		WriteError(w, r, apicode.EarlierPageRefused, docs.EarlierPageRefusedMessage)
		return
	}
	if errors.Is(err, docs.ErrDocumentDeletedSinceRead) {
		WriteError(w, r, apicode.DocumentDeletedSinceRead, docs.DocumentDeletedSinceReadMessage)
		return
	}
	var retired *docs.RetiredDocumentError
	if errors.As(err, &retired) {
		artifact := model.Artifact{ID: retired.ID, IssueKey: retired.IssueKey, Name: retired.Name, Slug: retired.Slug}
		s.WriteHandlerError(w, r, retiredDocumentRefusal(artifact, retired.Name, func() (int, error) { return retired.LatestVersion, nil }))
		return
	}
	if refusal := transactionTimeoutError(r, err); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		WriteError(w, r, apicode.NotFound, "not found")
		return
	}
	WriteError(w, r, apicode.InternalError, "internal server error")
	if !closed {
		s.LogHandlerError(r, slog.LevelError, "dispatch: API handler failed", err)
	}
}

func (s *Server) LogHandlerError(r *http.Request, level slog.Level, message string, err error, args ...any) {
	args = append(args, "error", docs.LoggedFault(err))
	if frame, ok := apirefusal.CallerFrame(); ok {
		args = append(args, "site", handlerSite(frame))
	}
	if r != nil {
		if route := accesslog.RouteOf(r.Context()); route != "" {
			args = append(args, "route", route)
		}
	}
	s.Log().Log(context.Background(), level, message, args...)
}

func init() {
	apirefusal.Forwards(
		(*Server).WriteHandlerError,
		(*Server).LogHandlerError,
		(*Server).WriteAuthenticationError,
		(*Server).WriteEnvoyError,
		(*Server).WriteIDPrefixError,
		(*Server).WriteUploadDocumentError,
		(*Server).WriteTextRefusal,
		(*Server).WriteUploadNoTokenError,
		(*Server).WriteRoundTrip,
		(*Server).RefuseKeyed,
		WriteError,
		WriteErrorAt,
		WriteBody,
		(*Server).GoingAgentFailed,
		(*Server).GoingWorkerError,
		GoingAgentRefusal,
	)
}

func handlerSite(frame runtime.Frame) string {
	return frame.Function[strings.LastIndexByte(frame.Function, '/')+1:] + ":" + strconv.Itoa(frame.Line)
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

type ErrorAnswer struct {
	Outer        http.ResponseWriter `json:"-" dispatch:"private"`
	HeaderForAPI http.Header         `json:"-" dispatch:"private"`
	Status       int                 `json:"-" dispatch:"private"`
	Body         bytes.Buffer        `json:"-" dispatch:"private"`
	Code         apicode.Code        `json:"-" dispatch:"private"`
	CallStatus   int                 `json:"-" dispatch:"private"`
}

func (a *ErrorAnswer) Header() http.Header         { return a.HeaderForAPI }
func (a *ErrorAnswer) Write(p []byte) (int, error) { return a.Body.Write(p) }
func (a *ErrorAnswer) WriteHeader(status int)      { a.Status = status }

func (a *ErrorAnswer) RecordRefusalCode(code apicode.Code, callStatus int) {
	a.Code, a.CallStatus = code, callStatus
}

func (a *ErrorAnswer) Unwrap() http.ResponseWriter { return a.Outer }

type AmbiguousTargetError struct {
	Candidates []pmdoc.Candidate `json:"candidates"`
	Code       string            `json:"code"`
	Error      string            `json:"error"`
}

func writeAmbiguousTarget(w http.ResponseWriter, r *http.Request, message string, candidates []pmdoc.Candidate) {
	WriteBody(w, r, apicode.TargetAmbiguous, 0, func(name string) any {
		return AmbiguousTargetError{
			Candidates: candidates,
			Code:       name,
			Error:      message,
		}
	})
}

type ambiguousIDError struct {
	Candidates []refs.Candidate `json:"candidates"`
	Code       string           `json:"code"`
	Error      string           `json:"error"`
}

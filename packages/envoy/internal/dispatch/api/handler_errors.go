package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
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

type editPreconditionError struct {
	Code            string                           `json:"code"`
	Current         editPreconditionCurrent          `json:"current"`
	Error           string                           `json:"error"`
	Mismatches      []model.EditPreconditionMismatch `json:"mismatches"`
	UnguardedBlocks []model.EditBlockPrecondition    `json:"unguarded_blocks,omitempty"`
}

func editPreconditionBody(failed *docs.ErrPreconditionFailed) editPreconditionError {
	body := preconditionBody(failed.CurrentDocument, failed.Mismatches, failed.Error())
	body.UnguardedBlocks = failed.Unguarded
	return body
}

func preconditionBody(currentDocument string, mismatches []model.EditPreconditionMismatch, message string) editPreconditionError {
	currentBlocks := make([]model.EditBlockPrecondition, 0)
	for _, mismatch := range mismatches {
		if mismatch.Scope == "block" && mismatch.Current != nil {
			currentBlocks = append(currentBlocks, model.EditBlockPrecondition{
				ID: mismatch.BlockID, Token: *mismatch.Current,
			})
		}
	}
	return editPreconditionError{
		Current:    editPreconditionCurrent{Blocks: currentBlocks, Document: currentDocument},
		Error:      message,
		Mismatches: mismatches,
	}
}

// writeEditPrecondition answers r with the 409 PRECONDITION_FAILED body, named and given its
// status as r's version answers PRECONDITION_FAILED.
func writeEditPrecondition(w http.ResponseWriter, r *http.Request, body editPreconditionError) {
	writeBody(w, r, apicode.PreconditionFailed, 0, func(name string) any {
		body.Code = name
		return body
	})
}

type editLostError struct {
	Code         string        `json:"code"`
	Error        string        `json:"error"`
	LostOps      *[]int        `json:"lost_ops,omitempty"`
	Participants []model.Actor `json:"participants"`
	Suggestion   *string       `json:"suggestion,omitempty"`
}

func deletedPostError(kind refs.ItemKind) *apiError {
	return errorf(apicode.PostDeleted, "this %s is deleted", kind)
}

// writeHandlerError answers err for r, as one function every route's error goes through.
func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errDatabaseUnavailable) {
		writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
		return
	}
	err = s.uploadRefusal(err)
	closed := accesslog.ClosedByClient(w, err)
	// with. refuseSpecForm held it to what r's caller sees (specFormRefusal.heldTo) on the
	var formRefusal *specFormRefusal
	if errors.As(err, &formRefusal) {
		writeBody(w, r, apicode.SpecForm, 0, func(name string) any {
			return formRefusal.body(name)
		})
		return
	}
	// The URL another issue holds is read here, where the patch's transaction, which the unique
	// violation aborted, has ended (externalLinkTakenError).
	var takenLink *externalLinkTakenError
	if errors.As(err, &takenLink) {
		writeError(w, r, apicode.ExternalLinkTaken,
			fmt.Sprintf("%s is already linked from another issue", s.takenExternalLink(r.Context(), takenLink)))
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
		if name, status, _ := apirefusal.VersionPair(requestRefusalForm(r), apiErr.code); status == http.StatusInternalServerError && !closed {
			s.logHandlerError(r, slog.LevelError, "dispatch: API handler failed", err, "code", name)
		}
		return
	}
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		writeBody(w, r, apicode.ParentStatusConflict, 0, func(name string) any {
			return conflict.body(name)
		})
		return
	}
	var deleted *artifactDeletedRefusal
	if errors.As(err, &deleted) {
		w.Header().Set("Cache-Control", "no-store")
		writeBody(w, r, apicode.ArtifactDeleted, 0, func(name string) any {
			return deleted.body(name)
		})
		return
	}
	// (refuseOpenForeignChildren in issue_parent.go).
	var open openForeignChildrenError
	if errors.As(err, &open) {
		writeBody(w, r, apicode.ForeignChildOpen, 0, func(name string) any {
			return open.body(name)
		})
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
		writeEditPrecondition(w, r, editPreconditionBody(preconditionFailed))
		return
	}
	var lostEdit *docs.ErrEditLost
	if errors.As(err, &lostEdit) {
		writeBody(w, r, apicode.EditLostToConcurrentChange, 0, func(name string) any {
			body := editLostError{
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
	var retired *docs.RetiredDocumentError
	if errors.As(err, &retired) {
		artifact := model.Artifact{ID: retired.ID, IssueKey: retired.IssueKey, Name: retired.Name, Slug: retired.Slug}
		s.writeHandlerError(w, r, retiredDocumentRefusal(artifact, retired.Name, func() (int, error) { return retired.LatestVersion, nil }))
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NotFound, "not found")
		return
	}
	writeError(w, r, apicode.InternalError, "internal server error")
	if !closed {
		s.logHandlerError(r, slog.LevelError, "dispatch: API handler failed", err)
	}
}

func (s *server) logHandlerError(r *http.Request, level slog.Level, message string, err error, args ...any) {
	args = append(args, "error", docs.LoggedFault(err))
	if frame, ok := apirefusal.CallerFrame(); ok {
		args = append(args, "site", handlerSite(frame))
	}
	if r != nil {
		if route := accesslog.RouteOf(r.Context()); route != "" {
			args = append(args, "route", route)
		}
	}
	s.log().Log(context.Background(), level, message, args...)
}

func init() {
	// The functions that answer a refusal or a handler's error, or log one, for their caller, so
	// the site each log line names is that caller: a refusal's (apirefusal.CallerSite) and a
	// handler error's (handlerSite).
	apirefusal.Forwards(
		(*server).writeHandlerError,
		(*server).logHandlerError,
		(*server).writeAuthenticationError,
		(*server).writeClaimError,
		(*server).writeEnvoyError,
		(*server).writeIDPrefixError,
		(*server).writeSessionGroupError,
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
		writeError,
		writeErrorAt,
		writeBody,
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

type errorAnswer struct {
	outer  http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
	// code and callStatus are the refusal the writer rendered into this answer
	// (RecordRefusalCode), which a caller that answers it again writes as it was.
	code       apicode.Code
	callStatus int
}

func (a *errorAnswer) Header() http.Header         { return a.header }
func (a *errorAnswer) Write(p []byte) (int, error) { return a.body.Write(p) }
func (a *errorAnswer) WriteHeader(status int)      { a.status = status }

// RecordRefusalCode keeps the code and the call status apirefusal rendered into the answer, so
// that it implements apirefusal.CodeRecorder.
func (a *errorAnswer) RecordRefusalCode(code apicode.Code, callStatus int) {
	a.code, a.callStatus = code, callStatus
}

// Unwrap is the request's writer (outer), nil where errorAnswer answers for no request.
func (a *errorAnswer) Unwrap() http.ResponseWriter { return a.outer }

type ambiguousTargetError struct {
	Candidates []pmdoc.Candidate `json:"candidates"`
	Code       string            `json:"code"`
	Error      string            `json:"error"`
}

func writeAmbiguousTarget(w http.ResponseWriter, r *http.Request, message string, candidates []pmdoc.Candidate) {
	writeBody(w, r, apicode.TargetAmbiguous, 0, func(name string) any {
		return ambiguousTargetError{
			Candidates: candidates,
			Code:       name,
			Error:      message,
		}
	})
}

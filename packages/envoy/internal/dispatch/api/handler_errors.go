package api

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"runtime"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// How a handler's error becomes a response: one function, writeHandlerError, that every route's
// error goes through, so one failure reads the same whichever route met it.

// documentErrorCode names an error a document operation returns when it could not read or serve
// the document, and reports false for any other error. writeHandlerError and anchorBlock both
// name a document error by it, and both in one order, so the two cannot name one error
// differently.
//
// A room or store that could not serve the document is DOC_SERVICE_UNAVAILABLE whatever failed it,
// so both take that code before any branch that reads the error's cause. A failed room carries the
// error another operation failed it with - settlement's schema refusal, a settlement that failed
// three times (its warm-up refused because the issue had closed, among others), a writer's commit
// that failed or its client cancelled, a store write or load that failed, a history that did not
// decode - and that error says nothing of this request: the caller retries once the room is
// evicted, and its retry meets the document itself.
//
// A stored history this request itself could not decode is DOCUMENT_UNLOADABLE, the state a
// rebuild repairs. A tree holding an element this build does not know is DOC_NEWER_CONTENT: a
// newer build wrote it while two builds serve one database, so the caller tries again later,
// perhaps on that build, and no repair applies. A tree outside the schema is DOC_SCHEMA, which both
// take only after the branches that name the caller's own input or a block the document does not
// hold, so a refusal whose reason the renderer gave (an ask block that cannot render) stays that
// refusal; writeHandlerError answers it DocSchema or DocSchemaInternal by whose fault it is.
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

// editPreconditionCurrent is the `current` object of editPreconditionError: the document token
// and the block tokens the write found, which a caller re-reads its precondition from, and the
// number of the version the document stands at, which a refusal whose caller read it beside the
// write carries (an upload). An edit refuses without reading the version rows and names none,
// which is what the omitted field says.
type editPreconditionCurrent struct {
	Blocks   []model.EditBlockPrecondition `json:"blocks"`
	Document string                        `json:"document"`
	Version  *int                          `json:"version,omitempty"`
}

// editPreconditionError is the 409 PRECONDITION_FAILED body every document write answers a
// precondition the document no longer meets. UnguardedBlocks is, for an edit under a block guard
// that would remove blocks the guard does not cover, each of them with the token it carries now
// (docs.ErrPreconditionFailed.Unguarded): a token to compare with the token the caller's own read
// listed, never one to send, and Error says how to answer it (docs.unguardedReason). It is absent
// from every other refusal.
type editPreconditionError struct {
	Code            string                           `json:"code"`
	Current         editPreconditionCurrent          `json:"current"`
	Error           string                           `json:"error"`
	Mismatches      []model.EditPreconditionMismatch `json:"mismatches"`
	UnguardedBlocks []model.EditBlockPrecondition    `json:"unguarded_blocks,omitempty"`
}

// editPreconditionBody reads that body off the refusal, with the name and status r's version
// answers PRECONDITION_FAILED with: the live document token, the block tokens the write found,
// the mismatches that named them, and, as UnguardedBlocks, the blocks the edit would remove that
// its guard does not cover (docs.ErrPreconditionFailed.Unguarded). The version is the caller's to
// fill in, since the write reads no version rows: an edit's refusal names none, and an upload's
// names the number it read beside its write and adds the sentence saying where a current token is
// printed (writeUploadDocumentError).
func editPreconditionBody(r *http.Request, failed *docs.ErrPreconditionFailed) (editPreconditionError, int) {
	body, status := preconditionBody(r, failed.CurrentDocument, failed.Mismatches, failed.Error())
	body.UnguardedBlocks = failed.Unguarded
	return body, status
}

// preconditionBody is the versioned answer shared by document edits and file uploads.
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

// editLostError is the 409 EDIT_LOST_TO_CONCURRENT_CHANGE body a document write answers when a
// concurrent browser change removed its text before it could be versioned. An accept or a reject
// of a suggestion names that suggestion in Suggestion and no operation index; any other write
// names the operations in LostOps.
type editLostError struct {
	Code         string        `json:"code"`
	Error        string        `json:"error"`
	LostOps      *[]int        `json:"lost_ops,omitempty"`
	Participants []model.Actor `json:"participants"`
	Suggestion   *string       `json:"suggestion,omitempty"`
}

// deletedPostError is the 409 every write that would put text on a post its author withdrew
// answers, and the one place that names that refusal's code and its words: a reply under the
// post, an edit or a delete of it, an accept or a reject of its suggestion, a send or a reply
// of a delivery of it, in either version. kind names the post in the message, as the route's
// caller met it ("this comment is deleted"). A deleted post keeps its row and its place, so a
// write that moves no text - a resolve, a reopen - takes it and meets this refusal nowhere.
func deletedPostError(kind refs.ItemKind) *apiError {
	return errorf(apicode.PostDeleted, "this %s is deleted", kind)
}

func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	// The refusal of an upload past what Dispatch takes says what to do with the file.
	err = s.uploadRefusal(err)
	var ownConflict bool
	if r != nil {
		if answer, _ := r.Context().Value(answeredWriteErrorKey{}).(*answeredWriteError); answer != nil {
			ownConflict = store.AttemptFrom(r.Context()).RefusedWith(err)
			w = errorStatusWriter{ResponseWriter: w, answer: answer, err: err, ownConflict: ownConflict}
		}
	}
	// Only what the operator reads changes for a request its own client closed: its line says
	// 499 and no ERROR line calls it a server fault (accesslog.ClosedByClient).
	closed := accesslog.ClosedByClient(w, err)
	// A refusal of the form of The Spec carries every finding beside its words, so it is written
	// whole, at 409 SPEC_FORM (spec_form.go), under the name and the status r's version answers it
	// with. refuseSpecForm held it to what r's caller sees (specFormRefusal.heldTo) on the
	// request's own transaction, which stands open while this writes it.
	var formRefusal *specFormRefusal
	if errors.As(err, &formRefusal) {
		code, status := refusalPair(r, apicode.SpecForm)
		WriteJSON(w, status, formRefusal.body(code))
		return
	}
	// A daemon's write whose transaction the Legion fence's step refused before its COMMIT, the
	// fence standing above the write's epoch (legion.TransactionStep): the transaction's Commit
	// rolled it back and returned the step's error, which errors.As finds, so the write answers 409
	// STALE_EPOCH as the fence's first check answers one of an older epoch, once: it is no conflict
	// PostgreSQL returned, so the write attempts do not run the handler again. One that wrote at
	// another isolation level than read committed, where the step cannot hold, is the server's own
	// fault: 500. The step logs each refusal, the stale epoch through the count the API hands it
	// (legion.TransactionStep, judgedTransaction), so nothing read out of err, whose text a
	// caller's input can reach, is logged here. A refused commit can fail a document room (the
	// ledger's failStarted, a settlement's abandon), which then hands that refusal, as the cause of
	// docs.ErrServiceUnavailable, to each operation in a transaction, and each that does not wait for
	// recovery, that meets the room while it stays failed (awaitRoomRecovery): such a request
	// answers the room's 503 DOC_SERVICE_UNAVAILABLE below, but where the refusal names the
	// request's own project and epoch (staleAtOwnEpoch), as one of its own settlements can, the
	// fence stands above the request's epoch too, and it answers 409.
	roomFailed := errors.Is(err, docs.ErrServiceUnavailable)
	var staleEpoch *legion.StaleEpochError
	if errors.As(err, &staleEpoch) && (!roomFailed || staleAtOwnEpoch(r, staleEpoch)) {
		writeError(w, r, apicode.StaleEpoch, staleEpoch.Error()+"; this write's transaction rolled back")
		return
	}
	if !roomFailed && errors.Is(err, legion.ErrFenceIsolation) {
		writeError(w, r, apicode.InternalError, "internal server error")
		return
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		if apiErr.retryAfter > 0 {
			// Before the body: writeError writes the status and the headers go with it.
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
		// A 500 the handler named is a server fault like any other, so the operator's log shows it.
		if name, status, _ := codePair(requestAPIVersion(r), apiErr.code); status == http.StatusInternalServerError && !closed && !ownConflict {
			s.logHandlerError(r, slog.LevelError, "dispatch: API handler failed", err, "code", name)
		}
		return
	}
	// A write that R24 refuses names each issue that holds the rule (parent_status_rule.go).
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		code, status := refusalPair(r, apicode.ParentStatusConflict)
		WriteJSON(w, status, conflict.body(code))
		return
	}
	// A request refused for a deleted document names who deleted it and when
	// (artifactDeletedError, artifact_removal.go). A browser keeps a 410 that carries no
	// Cache-Control as fresh for ever, so without no-store a restored document would keep reading
	// deleted in that browser.
	var deleted *artifactDeletedRefusal
	if errors.As(err, &deleted) {
		code, status := refusalPair(r, apicode.ArtifactDeleted)
		w.Header().Set("Cache-Control", "no-store")
		WriteJSON(w, status, deleted.body(code))
		return
	}
	// An acceptance write refused for an open child of another project names each such child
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
		// The message is the document's own (docs.NewerContentError), the same on every route.
		var newer *docs.NewerContentError
		message := docs.ErrDocNewerContent.Error()
		var elements []string
		if errors.As(err, &newer) {
			message = newer.Error()
			elements = newer.Elements
		}
		writeError(w, r, documentCode, message)
		// The operator's line names the elements the document holds and nothing taken from the
		// error: its chain carries whatever the request wrapped it in, the caller's own identity
		// among it, which no log of ours writes (CodeQL go/clear-text-logging).
		s.log().Warn("dispatch: API document holds an element this build cannot read", "elements", elements)
		return
	}
	// The edit route's own ambiguity error names the operation and the quote; the bare pmdoc one
	// still serves every other caller of FindQuote.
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
	// A write that states a node's state or visibility at a value that attribute does not take.
	// The message is the refusal's own, which names the attribute, the value and the values it
	// takes, whatever the route wrapped it in, as DOC_NEWER_CONTENT's is.
	if message, refused := refusalWords[*graphstore.InvalidAttributeValueError](err, graphstore.ErrInvalidAttributeValue); refused {
		writeError(w, r, apicode.InvalidAttributeValue, message)
		return
	}
	// A node reserved for its author asked for on a credential that proves none
	// (graphstore.VisibilityFor). The going POST refuses such an asker before it reaches here,
	// with its own GOING_ASKER_NAMES_NOBODY; both decide by graphstore.ProvesAuthor.
	if errors.Is(err, graphstore.ErrAuthorNamesNobody) {
		writeError(w, r, apicode.AuthorNamesNobody, graphstore.ErrAuthorNamesNobody.Error())
		return
	}
	// A node reserved for its author whose kind takes no such node (graphstore's AdmitAuthorOnly):
	// the refusal's own words name the kind, so a comment asked for `author` reads as one.
	if message, refused := refusalWords[*graphstore.VisibilityNotAdmittedError](err, graphstore.ErrVisibilityNotAdmitted); refused {
		writeError(w, r, apicode.VisibilityNotAdmitted, message)
		return
	}
	// A node of a type the store holds no supertag row of (graphstore's queueSupertagCheck): the
	// refusal's own words name each type, and nothing of the write was stored.
	if message, refused := refusalWords[*graphstore.SupertagNotHeldError](err, graphstore.ErrSupertagNotHeld); refused {
		writeError(w, r, apicode.SupertagNotHeld, message)
		return
	}
	// A pointer tuple at a node its type rule does not allow (graphstore's pointerRules): the
	// refusal's own words name the tuple kind, the far end's kind and the kinds the rule allows.
	if message, refused := refusalWords[*graphstore.InvalidPointerError](err, graphstore.ErrInvalidPointer); refused {
		writeError(w, r, apicode.InvalidPointer, message)
		return
	}
	// A node every reader may see placed under or on one reserved for its author (graphstore's
	// pointerCheck): the words name both nodes by address, and nothing was stored.
	if message, refused := widerThanParentWords(err); refused {
		writeError(w, r, apicode.VisibilityWiderThanParent, message)
		return
	}
	// A second has_kind of a lens, or a pre-mortem's retargeted away from pre-mortem: one body
	// for each, whatever hangs under the lens.
	if message, refused := refusalWords[*graphstore.PointerAlreadyAssertedError](err, graphstore.ErrPointerAlreadyAsserted); refused {
		writeError(w, r, apicode.PointerAlreadyAsserted, message)
		return
	}
	// A retarget of a pointer the node does not hold answers as a pointer that does not exist.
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
	// A block pointer refused on any route but the edit route (which answers INVALID_OP) is the
	// caller's markdown to fix, as a schema refusal of it is.
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) {
		writeError(w, r, apicode.InvalidMarkdown, err.Error())
		return
	}
	if docs.IsTooLarge(err) {
		writeError(w, r, apicode.CapExceededTooLarge, err.Error())
		s.logHandlerError(r, slog.LevelWarn, "dispatch: API refused a document too large to store", err)
		return
	}
	// A tree outside the schema that the document holds answers 409 with its one message, the same
	// on every route whatever the route wrapped it in (docs.OutsideSchemaError). Any other schema
	// refusal is a tree an operation produced, which is the server's fault.
	if documentError && documentCode == apicode.DocSchema {
		var outside *docs.OutsideSchemaError
		if errors.As(err, &outside) {
			writeError(w, r, apicode.DocSchema, outside.Error())
			s.logHandlerError(r, slog.LevelWarn, "dispatch: API document outside Proof schema", err)
			return
		}
		writeError(w, r, apicode.DocSchemaInternal, err.Error())
		if !ownConflict {
			s.logHandlerError(r, slog.LevelError, "dispatch: API document outside Proof schema", err)
		}
		return
	}
	if errors.Is(err, docs.ErrIssueClosed) {
		writeError(w, r, apicode.IssueClosed, err.Error())
		return
	}
	// A write the document service refused under the document owner's lock because the document
	// is retired (docs.RetiredDocumentError): a write api did not test the row for itself - a
	// comment's mark, an ask block, a named version, a rebuild - is refused as an edit or an upload
	// of the retired document is (retiredDocumentRefusal): 409 DOCUMENT_RETIRED, naming the latest
	// version the document service read, or 409 DECISIONS_ARE_NODES for an issue's decisions
	// document, not 500.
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
	if !closed && !ownConflict {
		s.logHandlerError(r, slog.LevelError, "dispatch: API handler failed", err)
	}
}

// logHandlerError records only a fault's classes, Go types, code site and registered route.
// An error's message can quote document text even when its unwrap chain no longer identifies it.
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

// handlerErrorWriters are forwarding helpers handlerSite reads past to find the handler's call.
// Method expressions keep this list checked by the compiler; init avoids an initialization cycle.
var handlerErrorWriters = map[string]bool{}

func init() {
	for _, writer := range []any{
		(*server).writeHandlerError,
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
	} {
		handlerErrorWriters[runtime.FuncForPC(reflect.ValueOf(writer).Pointer()).Name()] = true
	}
}

// handlerSite returns the function and line that handed an error to the forwarding helpers.
// It names this build's code, never anything a request carried.
func handlerSite() string {
	var callers [32]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers[:])])
	var previousFunction string
	writing := false
	for {
		frame, more := frames.Next()
		switch {
		case handlerErrorWriters[frame.Function]:
			writing = true
		case writing &&
			strings.HasSuffix(previousFunction, ".(*server).refuseStatusChangeKey") &&
			strings.Contains(frame.Function, ".bindRecoveryRoute["):
			// bindRecoveryRoute's adapter passes refuseKeyed's refusal to refuseStatusChangeKey.
		case writing:
			function := frame.Function[strings.LastIndexByte(frame.Function, '/')+1:]
			return function + ":" + strconv.Itoa(frame.Line)
		}
		previousFunction = frame.Function
		if !more {
			return ""
		}
	}
}

// refusalWords is whether err is the store's refusal sentinel and, where it is, the words a
// caller reads: those of the typed refusal T err carries, which name what was refused, or the
// sentinel's own where it carries none, whatever the route wrapped the refusal in.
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

// errorAnswer records what an error writer (writeHandlerError, writeAuthenticationError) writes:
// its status, its headers and its body, for a caller that answers it in a form of its own. A test
// hook sends it as a process's acknowledgement (runTestHook), and the status-change route answers
// it with the entries of the steps that committed (writeStatusChangeRefusal). outer is the writer
// of the request it answers for, where there is one: Unwrap hands it to the walk of
// accesslog.MarkClosedByClient, so a request its client closed is logged 499 with no ERROR line
// through this writer too.
type errorAnswer struct {
	outer  http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *errorAnswer) Header() http.Header         { return a.header }
func (a *errorAnswer) Write(p []byte) (int, error) { return a.body.Write(p) }
func (a *errorAnswer) WriteHeader(status int)      { a.status = status }

// Unwrap is the request's writer (outer), nil where errorAnswer answers for no request.
func (a *errorAnswer) Unwrap() http.ResponseWriter { return a.outer }

// ambiguousTargetError is the 409 TARGET_AMBIGUOUS body a write answers a quote or heading
// anchor that resolved in several places.
type ambiguousTargetError struct {
	Candidates []pmdoc.Candidate `json:"candidates"`
	Code       string            `json:"code"`
	Error      string            `json:"error"`
}

// writeAmbiguousTarget serves a quote that resolved in several places: the caller picks one by
// the candidates' positions, or narrows the quote.
func writeAmbiguousTarget(w http.ResponseWriter, r *http.Request, message string, candidates []pmdoc.Candidate) {
	code, status := refusalPair(r, apicode.TargetAmbiguous)
	WriteJSON(w, status, ambiguousTargetError{
		Candidates: candidates,
		Code:       code,
		Error:      message,
	})
}

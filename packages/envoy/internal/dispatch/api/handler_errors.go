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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

func editPreconditionBody(ctx context.Context, failed *docs.ErrPreconditionFailed) (editPreconditionError, int) {
	body, status := preconditionBody(ctx, failed.CurrentDocument, failed.Mismatches, failed.Error())
	body.UnguardedBlocks = failed.Unguarded
	return body, status
}

func preconditionBody(ctx context.Context, currentDocument string, mismatches []model.EditPreconditionMismatch, message string) (editPreconditionError, int) {
	currentBlocks := make([]model.EditBlockPrecondition, 0)
	for _, mismatch := range mismatches {
		if mismatch.Scope == "block" && mismatch.Current != nil {
			currentBlocks = append(currentBlocks, model.EditBlockPrecondition{
				ID: mismatch.BlockID, Token: *mismatch.Current,
			})
		}
	}
	code, status := contextRefusalPair(ctx, apicode.PreconditionFailed)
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

func (s *server) visibleLostEdit(ctx context.Context, original *docs.ErrEditLost) *docs.ErrEditLost {
	if len(original.Participants) == 0 {
		return original
	}
	viewer, limited := restrictedPersonViewer(ctx)
	if !limited {
		return original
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
	for _, participant := range original.Participants {
		if login, ok := actorPerson(participant); ok {
			if _, visible := slices.BinarySearch(names, login); visible {
				filtered.Participants = append(filtered.Participants, participant)
			}
		}
	}
	return &filtered
}

func deletedPostError(kind refs.ItemKind) *apiError {
	return errorf(apicode.PostDeleted, "this %s is deleted", kind)
}

func (s *server) writeHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	writeProblem(w, handlerProblem(requestContext(r), s.problemFacts(), "", accesslog.ClosedByClient(w, err), err))
}

// codedRefusal is the coded refusal err holds, a module's (routing.CodeError) or this package's
// own (apiError), as one type, so the mapping answers both alike.
func codedRefusal(err error) (*routing.CodeError, bool) {
	var refusal *routing.CodeError
	if errors.As(err, &refusal) {
		return refusal, true
	}
	var own *apiError
	if errors.As(err, &own) {
		return &routing.CodeError{
			Code: own.code, Message: own.message, StatusOverride: own.statusOverride,
			RetryAfter: own.retryAfter, Scope: own.scope,
		}, true
	}
	return nil, false
}

// handlerProblem is writeHandlerError's mapping of err to its refusal, which writes its error
// line where the refusal is a server fault, unless the request's client closed it (closed).
func handlerProblem(ctx context.Context, facts problemFacts, operation string, closed bool, err error) *routing.Problem {
	err = largeUploadRefusal(facts.largeFileStorage, err)
	var formRefusal *specFormRefusal
	if errors.As(err, &formRefusal) {
		code, status := contextRefusalPair(ctx, apicode.SpecForm)
		return routing.NewProblem(status, code, formRefusal.Error(), formRefusal.body(code), nil)
	}
	if refusal, coded := codedRefusal(err); coded {
		header := http.Header{}
		if refusal.RetryAfter > 0 {
			header.Set("Retry-After", strconv.Itoa(refusal.RetryAfter))
		}
		if refusal.Scope != "" {
			header.Set("WWW-Authenticate", insufficientScopeChallenge(refusal.Scope))
		}
		if refusal.StatusOverride != 0 {
			return codeProblem(ctx, refusal.Code, refusal.StatusOverride, refusal.Message, header)
		}
		problem := codeProblem(ctx, refusal.Code, 0, refusal.Message, header)
		if name, status, _ := codePair(contextAPIVersion(ctx), refusal.Code); status == http.StatusInternalServerError && !closed {
			logProblem(ctx, facts, operation, slog.LevelError, "dispatch: API handler failed", err, "code", name)
		}
		return problem
	}
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		code, status := contextRefusalPair(ctx, apicode.ParentStatusConflict)
		return routing.NewProblem(status, code, conflict.Error(), conflict.body(code), nil)
	}
	var fileBase *fileBaseMismatch
	if errors.As(err, &fileBase) {
		body, status := fileUploadPreconditionBody(ctx, fileBase.kind, fileBase.name, fileBase.named, fileBase.standing)
		return routing.NewProblem(status, body.Code, body.Error, body, nil)
	}
	var deleted *artifactDeletedRefusal
	if errors.As(err, &deleted) {
		code, status := contextRefusalPair(ctx, apicode.ArtifactDeleted)
		return routing.NewProblem(status, code, deleted.Error(), deleted.body(code), http.Header{"Cache-Control": {"no-store"}})
	}
	var open openForeignChildrenError
	if errors.As(err, &open) {
		code, status := contextRefusalPair(ctx, apicode.ForeignChildOpen)
		return routing.NewProblem(status, code, open.Error(), open.body(code), nil)
	}
	documentCode, documentError := documentErrorCode(err)
	switch {
	case documentError && documentCode == apicode.DocServiceUnavailable:
		return codeProblem(ctx, documentCode, 0, docs.ErrServiceUnavailable.Error(), nil)
	case documentError && documentCode == apicode.DocumentUnloadable:
		problem := codeProblem(ctx, documentCode, 0, docs.ErrDocumentUnloadable.Error(), nil)
		logProblem(ctx, facts, operation, slog.LevelWarn, "dispatch: API document history cannot load", err)
		return problem
	case documentError && documentCode == apicode.DocNewerContent:
		var newer *docs.NewerContentError
		message := docs.ErrDocNewerContent.Error()
		var elements []string
		if errors.As(err, &newer) {
			message = newer.Error()
			elements = newer.Elements
		}
		problem := codeProblem(ctx, documentCode, 0, message, nil)
		facts.log.Warn("dispatch: API document holds an element this build cannot read", "elements", elements)
		return problem
	}
	var ambiguousQuote *docs.ErrAnchorAmbiguous
	if errors.As(err, &ambiguousQuote) {
		return ambiguousTargetProblem(ctx, ambiguousQuote.Error(), ambiguousQuote.Candidates)
	}
	var ambiguous *pmdoc.ErrTargetAmbiguous
	if errors.As(err, &ambiguous) {
		return ambiguousTargetProblem(ctx, ambiguous.Error(), ambiguous.Candidates)
	}

	var preconditionFailed *docs.ErrPreconditionFailed
	if errors.As(err, &preconditionFailed) {
		body, status := editPreconditionBody(ctx, preconditionFailed)
		return routing.NewProblem(status, body.Code, body.Error, body, nil)
	}
	var lostEdit *docs.ErrEditLost
	if errors.As(err, &lostEdit) {
		lostEdit = facts.visibleLostEdit(ctx, lostEdit)
		code, status := contextRefusalPair(ctx, apicode.EditLostToConcurrentChange)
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
		return routing.NewProblem(status, code, body.Error, body, nil)
	}
	var invalidPrecondition *docs.ErrInvalidPrecondition
	if errors.As(err, &invalidPrecondition) {
		return codeProblem(ctx, apicode.InvalidPrecondition, 0, invalidPrecondition.Error(), nil)
	}
	if errors.Is(err, docs.ErrPreconditionBusy) {
		return codeProblem(ctx, apicode.EditQueueFull, 0, docs.ErrPreconditionBusy.Error(), nil)
	}
	var answeredAskKept *docs.ErrAnsweredAskKept
	if errors.As(err, &answeredAskKept) {
		return codeProblem(ctx, apicode.AnsweredAskKept, 0, answeredAskKept.Error(), nil)
	}
	var invalidAskBlock *docs.ErrInvalidAskBlock
	if errors.As(err, &invalidAskBlock) {
		return codeProblem(ctx, apicode.InvalidAskBlock, 0, invalidAskBlock.Error(), nil)
	}
	var invalidCICheck *docs.ErrInvalidCICheck
	if errors.As(err, &invalidCICheck) {
		return codeProblem(ctx, apicode.InvalidCICheck, 0, invalidCICheck.Error(), nil)
	}
	var invalidCheckBranches *docs.ErrInvalidCheckBranches
	if errors.As(err, &invalidCheckBranches) {
		return codeProblem(ctx, apicode.InvalidCheckBranches, 0, invalidCheckBranches.Error(), nil)
	}
	if message, refused := refusalWords[*graphstore.InvalidAttributeValueError](err, graphstore.ErrInvalidAttributeValue); refused {
		return codeProblem(ctx, apicode.InvalidAttributeValue, 0, message, nil)
	}
	if errors.Is(err, graphstore.ErrAuthorNamesNobody) {
		return codeProblem(ctx, apicode.AuthorNamesNobody, 0, graphstore.ErrAuthorNamesNobody.Error(), nil)
	}
	if message, refused := refusalWords[*graphstore.VisibilityNotAdmittedError](err, graphstore.ErrVisibilityNotAdmitted); refused {
		return codeProblem(ctx, apicode.VisibilityNotAdmitted, 0, message, nil)
	}
	if message, refused := refusalWords[*graphstore.SupertagNotHeldError](err, graphstore.ErrSupertagNotHeld); refused {
		return codeProblem(ctx, apicode.SupertagNotHeld, 0, message, nil)
	}
	if message, refused := refusalWords[*graphstore.InvalidPointerError](err, graphstore.ErrInvalidPointer); refused {
		return codeProblem(ctx, apicode.InvalidPointer, 0, message, nil)
	}
	if message, refused := widerThanParentWords(err); refused {
		return codeProblem(ctx, apicode.VisibilityWiderThanParent, 0, message, nil)
	}
	if message, refused := refusalWords[*graphstore.PointerAlreadyAssertedError](err, graphstore.ErrPointerAlreadyAsserted); refused {
		return codeProblem(ctx, apicode.PointerAlreadyAsserted, 0, message, nil)
	}
	if errors.Is(err, graphstore.ErrPointerNotHeld) {
		return codeProblem(ctx, apicode.NotFound, 0, graphstore.ErrPointerNotHeld.Error(), nil)
	}
	var unrepresentableAsk *docs.ErrAskBlockUnrepresentable
	if errors.As(err, &unrepresentableAsk) {
		return codeProblem(ctx, apicode.AskBlockText, 0, unrepresentableAsk.Error(), nil)
	}
	var invalidOp *docs.ErrInvalidOp
	if errors.As(err, &invalidOp) {
		return codeProblem(ctx, apicode.InvalidOp, 0, invalidOp.Error(), nil)
	}
	if errors.Is(err, pmdoc.ErrTargetSpansBlocks) {
		return codeProblem(ctx, apicode.TargetSpansBlocks, 0, err.Error(), nil)
	}
	var crossed *docs.ErrFindCrossesSpan
	if errors.As(err, &crossed) {
		return codeProblem(ctx, apicode.FindCrossesSpan, 0, crossed.Error(), nil)
	}
	var doesNotFit *docs.ErrInsertDoesNotFit
	if errors.As(err, &doesNotFit) {
		return codeProblem(ctx, apicode.InsertDoesNotFit, 0, doesNotFit.Error(), nil)
	}
	if errors.Is(err, pmdoc.ErrTableWidth) {
		return codeProblem(ctx, apicode.TableWidth, 0, err.Error(), nil)
	}
	if errors.Is(err, docs.ErrAnchorMissing) {
		return codeProblem(ctx, apicode.AnchorMissing, 0, err.Error(), nil)
	}
	if errors.Is(err, docs.ErrAnchorOrphaned) {
		return codeProblem(ctx, apicode.AnchorOrphaned, 0, err.Error(), nil)
	}
	if errors.Is(err, pmdoc.ErrTargetNotFound) {
		return codeProblem(ctx, apicode.TargetNotFound, 0, err.Error(), nil)
	}
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) {
		return codeProblem(ctx, apicode.InvalidMarkdown, 0, err.Error(), nil)
	}
	if docs.IsTooLarge(err) {
		problem := codeProblem(ctx, apicode.CapExceededTooLarge, 0, err.Error(), nil)
		logProblem(ctx, facts, operation, slog.LevelWarn, "dispatch: API refused a document too large to store", err)
		return problem
	}
	if documentError && documentCode == apicode.DocSchema {
		var outside *docs.OutsideSchemaError
		if errors.As(err, &outside) {
			problem := codeProblem(ctx, apicode.DocSchema, 0, outside.Error(), nil)
			logProblem(ctx, facts, operation, slog.LevelWarn, "dispatch: API document outside Proof schema", err)
			return problem
		}
		problem := codeProblem(ctx, apicode.DocSchemaInternal, 0, err.Error(), nil)
		logProblem(ctx, facts, operation, slog.LevelError, "dispatch: API document outside Proof schema", err)
		return problem
	}
	if errors.Is(err, docs.ErrIssueClosed) {
		return codeProblem(ctx, apicode.IssueClosed, 0, err.Error(), nil)
	}
	if errors.Is(err, docs.ErrEarlierPageRefused) {
		return codeProblem(ctx, apicode.EarlierPageRefused, 0, docs.EarlierPageRefusedMessage, nil)
	}
	if errors.Is(err, docs.ErrDocumentDeletedSinceRead) {
		return codeProblem(ctx, apicode.DocumentDeletedSinceRead, 0, docs.DocumentDeletedSinceReadMessage, nil)
	}
	var retired *docs.RetiredDocumentError
	if errors.As(err, &retired) {
		artifact := model.Artifact{ID: retired.ID, IssueKey: retired.IssueKey, Name: retired.Name, Slug: retired.Slug}
		return handlerProblem(ctx, facts, operation, false, retiredDocumentRefusal(artifact, retired.Name, func() (int, error) { return retired.LatestVersion, nil }))
	}
	if refusal := transactionTimeoutError(ctx, err); refusal != nil {
		return handlerProblem(ctx, facts, operation, false, refusal)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return codeProblem(ctx, apicode.NotFound, 0, "not found", nil)
	}
	problem := codeProblem(ctx, apicode.InternalError, 0, "internal server error", nil)
	if !closed {
		logProblem(ctx, facts, operation, slog.LevelError, "dispatch: API handler failed", err)
	}
	return problem
}

func (s *server) logHandlerError(r *http.Request, level slog.Level, message string, err error, args ...any) {
	logProblem(requestContext(r), s.problemFacts(), "", level, message, err, args...)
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
		routing.WriteError,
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

func ambiguousTargetProblem(ctx context.Context, message string, candidates []pmdoc.Candidate) *routing.Problem {
	code, status := contextRefusalPair(ctx, apicode.TargetAmbiguous)
	return routing.NewProblem(status, code, message, ambiguousTargetError{
		Candidates: candidates,
		Code:       code,
		Error:      message,
	}, nil)
}

type ambiguousIDError struct {
	Candidates []refs.Candidate `json:"candidates"`
	Code       string           `json:"code"`
	Error      string           `json:"error"`
}

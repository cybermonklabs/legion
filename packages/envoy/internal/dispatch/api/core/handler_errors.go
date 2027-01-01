package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func EditPreconditionBody(failed *docs.ErrPreconditionFailed) EditPreconditionError {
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

func WriteEditPrecondition(w http.ResponseWriter, r *http.Request, body EditPreconditionError) {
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
	names, err := s.participantsSeen(ctx, viewer, original)
	if err != nil {
		slog.Warn("dispatch: read whom a concurrent edit refusal may name", apirefusal.LogFields(err)...)
		return &filtered
	}
	for _, participant := range original.Participants {
		if login, ok := ActorPerson(participant); ok {
			if _, visible := slices.BinarySearch(names, login); visible {
				filtered.Participants = append(filtered.Participants, participant)
			}
		}
	}
	return &filtered
}

func (s *Server) participantsSeen(ctx context.Context, viewer model.Viewer, lost *docs.ErrEditLost) ([]string, error) {
	defer AuthTimeOf(ctx).Span()()
	pool := s.Deps.Store.Pool
	project, _, err := graphstore.ScopeOf(ctx, pool, nil, &lost.ArtifactID)
	if err != nil {
		return nil, fmt.Errorf("read the project of its document: %w", err)
	}
	if project == "" || !viewer.Reads(project) {
		return nil, nil
	}
	candidates := make([]string, 0, len(lost.Participants))
	for _, participant := range lost.Participants {
		if login, ok := ActorPerson(participant); ok {
			candidates = append(candidates, login)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	names, err := ProjectNamedPeople(ctx, pool, viewer, project, candidates)
	if err != nil {
		return nil, fmt.Errorf("read its visible participants: %w", err)
	}
	slices.Sort(names)
	return names, nil
}

func refuseFullQueue(w http.ResponseWriter, r *http.Request, refusal error) {
	code, _, _, _ := apirefusal.RenderCode(RequestRefusalForm(r), apicode.EditQueueFull, 0)
	if r != nil {
		accesslog.NoteOverloadRefusal(r.Context(), code)
	}
	w.Header().Set("Retry-After", strconv.Itoa(1+rand.IntN(3)))
	WriteError(w, r, apicode.EditQueueFull, refusal.Error())
}

func shownTurnRefusal(r *http.Request, refused *store.TurnRefusedError) *store.TurnRefusedError {
	busy := refused.Owner
	if r == nil || busy.Kind == store.OwnerProject && ProjectSeen(r.Context())(busy.Key) ||
		busy.Kind == store.OwnerIssue && IssueKeySeen(r.Context())(busy.Key) || busy.Kind == store.OwnerArtifact {
		return refused
	}
	shown := *refused
	shown.Owner = store.Owner{}
	return &shown
}

func DeletedPostError(kind refs.ItemKind) *apicode.Refused {
	return Errorf(apicode.PostDeleted, "this %s is deleted", kind)
}

// indexedBytes is how many bytes of a value each index holds however little they compress. An index
// row takes 2,704 bytes of a value once it has compressed it, so only the write of a longer value
// finds out whether its index holds it.
const indexedBytes = 2500

// recipientBytes is indexedBytes for the session id of a direct message. Its index holds the
// author's login in the same row, an email address of at most 254 bytes.
const recipientBytes = 2000

func tooLongToIndex(err error) bool {
	state := store.ReadSQLState(err)
	return state.Is(pgerrcode.ProgramLimitExceeded) && strings.HasPrefix(state.PgError().Message, "index row ")
}

type longValue struct {
	Name string       `json:"-" dispatch:"private"`
	Code apicode.Code `json:"-" dispatch:"private"`
}

// longValueOf names the value of the request that an index may refuse, since PostgreSQL names the
// index only for a row of less than 8,192 bytes. human says the caller is a person, whose write
// stores no actor of the body.
func longValueOf(pattern string, path PathValues, body any, human bool) *longValue {
	if actor := bodyField[*model.Actor](body, "Actor"); !human && actor != nil && len(actor.ID) > indexedBytes {
		return &longValue{"actor.id", apicode.ActorKind}
	}
	if pattern == http.MethodPost+" /api/v2/agents/{session_id}/messages" && len(path.PathValue("session_id")) > recipientBytes {
		return &longValue{"the session id", apicode.MessageInput}
	}
	if message, ok := body.(CreateMessageInput); ok && message.Target != nil && len(*message.Target) > indexedBytes {
		return &longValue{"target", apicode.MessageInput}
	}
	if longInLowerCase(bodyField[string](body, "External")) {
		return &longValue{"external", apicode.InvalidIssueRef}
	}
	links := bodyField[*[]model.ExternalLink](body, "ExternalLinks")
	if links != nil && slices.ContainsFunc(*links, func(link model.ExternalLink) bool { return longInLowerCase(link.URL) }) {
		return &longValue{"a link of external_links", apicode.InvalidURL}
	}
	if comment, ok := body.(CommentInput); ok {
		for _, mention := range comment.Mentions {
			if len(mention.Target) > indexedBytes {
				return &longValue{"a target of mentions", apicode.MentionInput}
			}
		}
	}
	return nil
}

// longInLowerCase says that value may take more than indexedBytes in an index of lower(value).
// PostgreSQL's lower() makes three bytes of a few letters of two, and five under Lithuanian rules.
// Which letters depends on the database's collation, so strings.ToLower does not give the length.
func longInLowerCase(value string) bool {
	size := len(value)
	if strings.ContainsFunc(value, func(letter rune) bool { return letter > unicode.MaxASCII }) {
		size += size * 3 / 2
	}
	return size > indexedBytes
}

func bodyField[T any](body any, name string) (value T) {
	if held := reflect.Indirect(reflect.ValueOf(body)); held.Kind() == reflect.Struct {
		if field := held.FieldByName(name); field.IsValid() {
			value, _ = field.Interface().(T)
		}
	}
	return value
}

func refusedLongValue(r *http.Request, err error) *longValue {
	if r == nil || !tooLongToIndex(err) {
		return nil
	}
	decoded, ok := DecodedV2(r)
	if !ok {
		return nil
	}
	_, human, _ := AdmittedCallerOf(r)
	return longValueOf(r.Pattern, r, decoded.Body, human)
}

// DependencyRefusal returns refusal, the answer to a request that err kept a dependency from serving, once warn has logged
// the failure. warn is nil at a site that logs none. Where err is the request's own client leaving (store.EndedByClient),
// nothing is logged and refusal carries err as its Cause: the client is sent the same answer, and the request's line says
// 499 (accesslog.ClosedByClient).
func DependencyRefusal(ctx context.Context, err error, refusal *apicode.Refused, warn func()) *apicode.Refused {
	if store.EndedByClient(ctx, err) {
		refusal.Cause = err
		return refusal
	}
	if warn != nil {
		warn()
	}
	return refusal
}

func (s *Server) WriteHandlerError(w http.ResponseWriter, r *http.Request, err error) {
	var credentialRefusal *WriteCredentialRefusal
	if errors.As(err, &credentialRefusal) {
		docs.EndWrite(r.Context())
		ForgetEndedCaller(r.Context(), w.Header(), credentialRefusal.Err)
		s.WriteAuthenticationError(w, r, credentialRefusal.Err)
		return
	}
	err = s.uploadRefusal(err)
	conflicted := AnswersConflict(r, err)
	if conflicted {
		err = answeredConflictOf(r).refusal()
	}
	if r != nil {
		err = s.RefuseWriteConflict(r.Context(), err)
	}
	if value := refusedLongValue(r, err); value != nil {
		WriteError(w, r, value.Code, value.Name+" is too long to store")
		s.LogHandlerError(r, slog.LevelWarn, "dispatch: an index refused a value that the request names", err)
		return
	}
	unlogged := accesslog.ClosedByClient(w, err) || callerLogsFailure(w) || conflicted
	var formRefusal *specFormRefusal
	if errors.As(err, &formRefusal) {
		WriteBody(w, r, apicode.SpecForm, 0, func(name string) any {
			return formRefusal.body(name)
		})
		return
	}
	roomFailed := errors.Is(err, docs.ErrServiceUnavailable)
	var staleEpoch *legion.StaleEpochError
	if errors.As(err, &staleEpoch) && (!roomFailed || staleAtOwnEpoch(r, staleEpoch)) {
		WriteError(w, r, apicode.StaleEpoch, staleTransactionMessage(staleEpoch))
		return
	}
	if !roomFailed && errors.Is(err, legion.ErrFenceIsolation) {
		WriteError(w, r, apicode.InternalError, "internal server error")
		return
	}
	var apiErr *apicode.Refused
	if errors.As(err, &apiErr) {
		if apiErr.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(apiErr.RetryAfter))
		}
		if apiErr.Scope != "" {
			w.Header().Set("WWW-Authenticate", insufficientScopeChallenge(apiErr.Scope))
		}
		if apiErr.StatusOverride != 0 {
			writeErrorAt(w, r, apiErr.Code, apiErr.StatusOverride, apiErr.Message)
			return
		}
		WriteError(w, r, apiErr.Code, apiErr.Message)
		if name, status, _ := apirefusal.VersionPair(RequestRefusalForm(r), apiErr.Code); status == http.StatusInternalServerError && !unlogged {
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
	var claimed *ClaimConflict
	if errors.As(err, &claimed) {
		holder, hidden := s.holderInAnswer(r, claimed.Claim.Actor)
		WriteBody(w, r, apicode.IssueClaimed, 0, func(name string) any {
			return IssueClaimedError{Claim: &claimed.Claim, Code: name, Error: claimed.said(holder, hidden)}
		})
		return
	}
	var fileBase *FileBaseMismatch
	if errors.As(err, &fileBase) {
		WriteEditPrecondition(w, r, fileUploadPreconditionBody(fileBase.Kind, fileBase.Name, fileBase.Named, fileBase.Standing))
		return
	}
	var nodeRefusal *conversationnodes.Refusal
	if errors.As(err, &nodeRefusal) {
		writeNodeRefusal(w, r, nodeRefusal)
		return
	}
	var wordsChanged *refs.WordsChanged
	if errors.As(err, &wordsChanged) {
		WriteBody(w, r, apicode.NodeChanged, 0, func(name string) any {
			return WordsChangedBody{Code: name, Error: wordsChanged.Error(), Node: wordsChanged.Node, CurrentWordsRevision: wordsChanged.Current}
		})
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
	var open OpenForeignChildrenError
	if errors.As(err, &open) {
		WriteBody(w, r, apicode.ForeignChildOpen, 0, func(name string) any {
			return open.body(name)
		})
		return
	}
	if docs.IsTransactionSchemaChanged(err) {
		WriteError(w, r, apicode.DocServiceUnavailable, docs.ErrServiceUnavailable.Error())
		return
	}
	var ambiguousID *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguousID) {
		writeAmbiguousID(w, r, ambiguousID)
		return
	}
	documentCode, documentError := docs.RefusalCode(err)
	switch {
	case documentError && documentCode == apicode.DocServiceUnavailable:
		WriteError(w, r, documentCode, UnreadableDocumentWords(err))
		return
	case documentError && documentCode == apicode.DocumentUnloadable:
		WriteError(w, r, documentCode, UnreadableDocumentWords(err))
		s.LogHandlerError(r, slog.LevelWarn, "dispatch: API document history cannot load", err)
		return
	case documentError && documentCode == apicode.DocNewerContent:
		var newer *docs.NewerContentError
		var elements []string
		if errors.As(err, &newer) {
			elements = newer.Elements
		}
		WriteError(w, r, documentCode, UnreadableDocumentWords(err))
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
		WriteEditPrecondition(w, r, EditPreconditionBody(preconditionFailed))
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
	var missingPrecondition *docs.ErrPreconditionMissing
	if errors.As(err, &missingPrecondition) {
		WriteError(w, r, apicode.PreconditionRequired, missingPreconditionText(missingPrecondition))
		return
	}
	var turn *store.TurnRefusedError
	if errors.As(err, &turn) {
		refuseFullQueue(w, r, shownTurnRefusal(r, turn))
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
	var takesNoMark *docs.ErrQuoteTakesNoMark
	if errors.As(err, &takesNoMark) {
		WriteError(w, r, apicode.InvalidAnchor, takesNoMark.Error())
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
	var indexOwed *docs.BlockIndexOwedError
	if errors.As(err, &indexOwed) {
		s.WriteHandlerError(w, r, BlockIndexOwed(r.Context(), indexOwed.Document, indexOwed.Block, indexOwed.Version))
		return
	}
	if errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, pmdoc.ErrBlockPointer) {
		WriteError(w, r, apicode.InvalidMarkdown, err.Error())
		return
	}
	if errors.Is(err, docs.ErrDocumentLive) {
		WriteError(w, r, apicode.DocumentLive, err.Error())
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
	var notRead *docs.DeleteCountNotReadError
	if errors.As(err, &notRead) {
		WriteError(w, r, apicode.DeleteCountNotRead, notRead.Message())
		return
	}
	if errors.Is(err, docs.ErrDocumentDeletedSinceRead) {
		WriteError(w, r, apicode.DocumentDeletedSinceRead, docs.DocumentDeletedSinceReadMessage)
		return
	}
	var retired *docs.RetiredDocumentError
	if errors.As(err, &retired) {
		artifact := model.Artifact{ID: retired.ID, IssueKey: retired.IssueKey, Name: retired.Name, Slug: retired.Slug}
		s.WriteHandlerError(w, r, RetiredDocumentRefusal(artifact, retired.Name, func() (int, error) { return retired.LatestVersion, nil }))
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
	if writeSignInUnavailable(w, r, err) {
		return
	}
	WriteError(w, r, apicode.InternalError, "internal server error")
	if !unlogged {
		s.LogHandlerError(r, slog.LevelError, "dispatch: API handler failed", err)
	}
}

type errorSiteKey struct{}

// WithErrorSite is ctx with site as the place that the server's error line names, for an error that
// the server writes once no frame of its handler is left on the stack.
func WithErrorSite(ctx context.Context, site string) context.Context {
	return context.WithValue(ctx, errorSiteKey{}, site)
}

func (s *Server) LogHandlerError(r *http.Request, level slog.Level, message string, err error, args ...any) {
	args = append(args, "error", docs.LoggedFault(err))
	site := ""
	if r != nil {
		site, _ = r.Context().Value(errorSiteKey{}).(string)
	}
	if frame, ok := apirefusal.CallerFrame(); site == "" && ok {
		site = handlerSite(frame)
	}
	if site != "" {
		args = append(args, "site", site)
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
		writeSignInUnavailable,
		WriteSignInRefusal,
		(*Server).WriteEnvoyError,
		(*Server).WriteMissingMessage,
		(*Server).RefuseKeyed,
		RecoverableWrite[StatusChangeRecovery].refuseKeyed,
		RefusalConversionFields,
		refuseFullQueue,
		WriteError,
		writeErrorAt,
		WriteBody,
		writeNodeRefusal,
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
	CallerLogs   bool                `json:"-" dispatch:"private"`
}

func callerLogsFailure(w http.ResponseWriter) bool {
	answer, ok := w.(*ErrorAnswer)
	return ok && answer.CallerLogs
}

func (a *ErrorAnswer) Header() http.Header { return a.HeaderForAPI }

func (a *ErrorAnswer) Write(p []byte) (int, error) { return a.Body.Write(p) }

func (a *ErrorAnswer) WriteHeader(status int) { a.Status = status }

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

func missingPreconditionText(missing *docs.ErrPreconditionMissing) string {
	text := missing.Error() + " Read the document with dispatch doc-read or GET /api/v2/artifacts/{id}?include=text, check what the " +
		"operation removes, and send the edit again with the document token of that read in precondition.document."
	switch {
	case !missing.Tokenless:
		return text + " Or send in precondition.blocks the token of each block that the edit names, removes, rewrites or quotes text in, " +
			"once you have looked at that block's present text. GET /api/v2/artifacts/{id}?include=text,blocks gives the text and " +
			"these tokens in one read. dispatch doc-read --blocks gives the tokens with only the opening words of each block, so run " +
			"it first and dispatch doc-read, which gives the text, after it."
	case missing.Item != "":
		return text + " A list item has no token of its own."
	}
	return text + fmt.Sprintf(" Block %q has no token of its own.", missing.Block)
}

func UnreadableDocumentWords(err error) string {
	var newer *docs.NewerContentError
	var outside *docs.OutsideSchemaError
	switch code, _ := docs.RefusalCode(err); {
	case code == apicode.DocNewerContent && errors.As(err, &newer):
		return newer.Error()
	case code == apicode.DocSchema && errors.As(err, &outside):
		return outside.Error()
	}
	for _, own := range []error{
		docs.ErrServiceUnavailable, docs.ErrDocumentUnloadable, docs.ErrDocNewerContent, docs.ErrDocSchema,
	} {
		if errors.Is(err, own) {
			return own.Error()
		}
	}
	return ""
}

package core

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"hash"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"runtime"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// These names go when their last user names them in core/wirekit.
type (
	AmbiguousTargetError    = wirekit.AmbiguousTargetError
	ApiVersion              = wirekit.ApiVersion
	AsOfQuery               = wirekit.AsOfQuery
	BodyReadFailure         = wirekit.BodyReadFailure
	BroadcastExclusion      = wirekit.BroadcastExclusion
	BroadcastRecovery       = wirekit.BroadcastRecovery
	CommentInput            = wirekit.CommentInput
	CommentRecovery         = wirekit.CommentRecovery
	CommitPastBoundError    = wirekit.CommitPastBoundError
	CreateMessageInput      = wirekit.CreateMessageInput
	DefinitionRecovery      = wirekit.DefinitionRecovery
	DropKeyedAnswerKey      = wirekit.DropKeyedAnswerKey
	EditLostError           = wirekit.EditLostError
	EditPreconditionError   = wirekit.EditPreconditionError
	ErrorAnswer             = wirekit.ErrorAnswer
	EventListQuery          = wirekit.EventListQuery
	FilePickerUpload        = wirekit.FilePickerUpload
	HeldRefusal             = wirekit.HeldRefusal
	IssueAdmissionRecovery  = wirekit.IssueAdmissionRecovery
	IssueStateRecovery      = wirekit.IssueStateRecovery
	IssueWriteFence         = wirekit.IssueWriteFence
	ItemReads               = wirekit.ItemReads
	KeySettlement           = wirekit.KeySettlement
	KeyState                = wirekit.KeyState
	KeyedBody               = wirekit.KeyedBody
	LargeBodies             = wirekit.LargeBodies
	LegionOutageRecord      = wirekit.LegionOutageRecord
	LinkPart                = wirekit.LinkPart
	ListAnswerBytes         = wirekit.ListAnswerBytes
	ListAnswerCache         = wirekit.ListAnswerCache
	ListAnswerKey           = wirekit.ListAnswerKey
	ListReadBegun           = wirekit.ListReadBegun
	LogPage[T any]          = wirekit.LogPage[T]
	LoneCRWarner            = wirekit.LoneCRWarner
	MessageRecovery         = wirekit.MessageRecovery
	MountKey                = wirekit.MountKey
	NameSteps               = wirekit.NameSteps
	NodeOperationWritten    = wirekit.NodeOperationWritten
	NodeOperationsRecovery  = wirekit.NodeOperationsRecovery
	NodeOperationsWritten   = wirekit.NodeOperationsWritten
	OutageRecovery          = wirekit.OutageRecovery
	OutsideWriteMayStandKey = wirekit.OutsideWriteMayStandKey
	Page[T any]             = wirekit.Page[T]
	PageQuery               = wirekit.PageQuery
	ParsedRequestKey        = wirekit.ParsedRequestKey
	PathValues              = wirekit.PathValues
	PointIssue              = wirekit.PointIssue
	Queryer                 = wirekit.Queryer
	QuestionMapCopyDoc      = wirekit.QuestionMapCopyDoc
	QuestionMapETagSeal     = wirekit.QuestionMapETagSeal
	QuestionMapTagState     = wirekit.QuestionMapTagState
	ReadCheckPassedKey      = wirekit.ReadCheckPassedKey
	ReceivingBodies         = wirekit.ReceivingBodies
	ReceivingKey            = wirekit.ReceivingKey
	RefusedBodyError        = wirekit.RefusedBodyError
	RequestKeyClaim         = wirekit.RequestKeyClaim
	RequestKeyClaimKey      = wirekit.RequestKeyClaimKey
	ResolvedCaller          = wirekit.ResolvedCaller
	ResolvedCallerKey       = wirekit.ResolvedCallerKey
	RouteIndexEntry         = wirekit.RouteIndexEntry
	RouteShape              = wirekit.RouteShape
	RunReportRecovery       = wirekit.RunReportRecovery
	SchemaAnswer            = wirekit.SchemaAnswer
	ShapedMessage           = wirekit.ShapedMessage
	StatusChangeAnswer      = wirekit.StatusChangeAnswer
	StatusChangeEntry       = wirekit.StatusChangeEntry
	StatusChangeMove        = wirekit.StatusChangeMove
	StatusChangeRecovery    = wirekit.StatusChangeRecovery
	StepPath                = wirekit.StepPath
	Successor               = wirekit.Successor
	SuccessorLink           = wirekit.SuccessorLink
	SuccessorValues         = wirekit.SuccessorValues
	SuccessorValuesKey      = wirekit.SuccessorValuesKey
	TransactionBound        = wirekit.TransactionBound
	TreeLockSeries          = wirekit.TreeLockSeries
	UploadRecovery          = wirekit.UploadRecovery
	V2Request               = wirekit.V2Request
	V2RequestKey            = wirekit.V2RequestKey
	WindowBound             = wirekit.WindowBound
	WriteOnly               = wirekit.WriteOnly
	WriteQueue              = wirekit.WriteQueue
	ambiguousIDError        = wirekit.AmbiguousIDError
	decodedWriteSchemaKey   = wirekit.DecodedWriteSchemaKey
	longValue               = wirekit.LongValue
	turnBoundKey            = wirekit.TurnBoundKey
)

const (
	AnswerCompressionLevel      = wirekit.AnswerCompressionLevel
	ApiV1                       = wirekit.ApiV1
	ApiV2                       = wirekit.ApiV2
	AsOfCommentListAtACut       = wirekit.AsOfCommentListAtACut
	AsOfDeletedCommentAtACut    = wirekit.AsOfDeletedCommentAtACut
	AsOfEventLogAtACut          = wirekit.AsOfEventLogAtACut
	AsOfRemovedDocumentAtACut   = wirekit.AsOfRemovedDocumentAtACut
	AsOfThreadPageAtACut        = wirekit.AsOfThreadPageAtACut
	AsOfTypelessVersionAtACut   = wirekit.AsOfTypelessVersionAtACut
	BlockIndexOwedResolved      = wirekit.BlockIndexOwedResolved
	BlockIndexOwedRetryAfter    = wirekit.BlockIndexOwedRetryAfter
	BlockRangeAnchorDescription = wirekit.BlockRangeAnchorDescription
	CommentPartiesDescription   = wirekit.CommentPartiesDescription
	CompressedEncoding          = wirekit.CompressedEncoding
	CompressibleMinimum         = wirekit.CompressibleMinimum
	DocsCompactionNote          = wirekit.DocsCompactionNote
	DuplicateCutScoreBound      = wirekit.DuplicateCutScoreBound
	EventDocumentsText          = wirekit.EventDocumentsText
	FileOpenReadBound           = wirekit.FileOpenReadBound
	FromHandler                 = wirekit.FromHandler
	FromPath                    = wirekit.FromPath
	FromQuery                   = wirekit.FromQuery
	KeyAbandoned                = wirekit.KeyAbandoned
	KeyAnswered                 = wirekit.KeyAnswered
	KeyCommitted                = wirekit.KeyCommitted
	KeyExpired                  = wirekit.KeyExpired
	KeyInFlight                 = wirekit.KeyInFlight
	KeyRecovered                = wirekit.KeyRecovered
	KeyReused                   = wirekit.KeyReused
	KeyedAnswerKept             = wirekit.KeyedAnswerKept
	KeyedBodyMax                = wirekit.KeyedBodyMax
	KeyedBookkeeping            = wirekit.KeyedBookkeeping
	LargeBodyBytes              = wirekit.LargeBodyBytes
	LargeBodyRoom               = wirekit.LargeBodyRoom
	MaxArtifactBlobSize         = wirekit.MaxArtifactBlobSize
	MaxJSONRequestBytes         = wirekit.MaxJSONRequestBytes
	OptionUnlinkChildren        = wirekit.OptionUnlinkChildren
	PodViewReadBound            = wirekit.PodViewReadBound
	PointOutside                = wirekit.PointOutside
	QuestionMapETagPrefix       = wirekit.QuestionMapETagPrefix
	RelatedVectorArmsLead       = wirekit.RelatedVectorArmsLead
	SearchVectorArmsLead        = wirekit.SearchVectorArmsLead
	ServerTransactionBound      = wirekit.ServerTransactionBound
	ServiceLoginPrefix          = wirekit.ServiceLoginPrefix
	StoredOwnRefusal            = wirekit.StoredOwnRefusal
	StoredSuccessorValue        = wirekit.StoredSuccessorValue
	StoredWriter                = wirekit.StoredWriter
	SuccessorRel                = wirekit.SuccessorRel
	largeBodiesKept             = wirekit.LargeBodiesKept
	largeBodyWait               = wirekit.LargeBodyWait
	requestKeyRecoveryUpdate    = wirekit.RequestKeyRecoveryUpdate
	storeTreesTimeout           = wirekit.StoreTreesTimeout
)

var (
	ActingSessionMismatchRefusal   = wirekit.ActingSessionMismatchRefusal
	AnchorBlockChangedRefusal      = wirekit.AnchorBlockChangedRefusal
	AnchorDocumentMissingRefusal   = wirekit.AnchorDocumentMissingRefusal
	AnchorInvalidRefusal           = wirekit.AnchorInvalidRefusal
	AnsweredAskKeptRefusal         = wirekit.AnsweredAskKeptRefusal
	ArtifactNotDocumentRefusal     = wirekit.ArtifactNotDocumentRefusal
	AskBlockRefusedRefusal         = wirekit.AskBlockRefusedRefusal
	AssigneeNotSignedInRefusal     = wirekit.AssigneeNotSignedInRefusal
	BearerNamesNoSessionRefusal    = wirekit.BearerNamesNoSessionRefusal
	CheckBranchesInvalidRefusal    = wirekit.CheckBranchesInvalidRefusal
	CiCheckRuleBrokenRefusal       = wirekit.CiCheckRuleBrokenRefusal
	DocumentDeletedRefusal         = wirekit.DocumentDeletedRefusal
	DocumentMissingRefusal         = wirekit.DocumentMissingRefusal
	DocumentNewerContentRefusal    = wirekit.DocumentNewerContentRefusal
	DocumentPastSizeBoundRefusal   = wirekit.DocumentPastSizeBoundRefusal
	DocumentPointerBrokenRefusal   = wirekit.DocumentPointerBrokenRefusal
	DocumentServiceDownRefusal     = wirekit.DocumentServiceDownRefusal
	EditLostRefusal                = wirekit.EditLostRefusal
	EnvoyUnreachableRefusal        = wirekit.EnvoyUnreachableRefusal
	ErrJSONTooLarge                = wirekit.ErrJSONTooLarge
	ErrRequestBodiesBusy           = wirekit.ErrRequestBodiesBusy
	ErrRequestBodyStopped          = wirekit.ErrRequestBodyStopped
	ErrRequestKeyTakenOver         = wirekit.ErrRequestKeyTakenOver
	ErrTransactionPastBound        = wirekit.ErrTransactionPastBound
	ErrUploadTooLarge              = wirekit.ErrUploadTooLarge
	FormNotServedAtACutRefusal     = wirekit.FormNotServedAtACutRefusal
	GitHubReadFailedRefusal        = wirekit.GitHubReadFailedRefusal
	HandlerJSONBodyRefusals        = wirekit.HandlerJSONBodyRefusals
	IssueClosedRefusal             = wirekit.IssueClosedRefusal
	IssueStatusInvalidRefusal      = wirekit.IssueStatusInvalidRefusal
	JSONBodyInvalidRefusal         = wirekit.JSONBodyInvalidRefusal
	OwnerBusyRefusal               = wirekit.OwnerBusyRefusal
	PointerIndexOwedDescription    = wirekit.PointerIndexOwedDescription
	PointerIndexOwedRefusal        = wirekit.PointerIndexOwedRefusal
	PostDeletedRefusal             = wirekit.PostDeletedRefusal
	ProjectNotCoveredRefusal       = wirekit.ProjectNotCoveredRefusal
	QueryProjectMalformedRefusal   = wirekit.QueryProjectMalformedRefusal
	QuoteAmbiguousRefusal          = wirekit.QuoteAmbiguousRefusal
	ReadNoHistory                  = wirekit.ReadNoHistory
	ReasonMissingRefusal           = wirekit.ReasonMissingRefusal
	RefPrefixAmbiguousRefusal      = wirekit.RefPrefixAmbiguousRefusal
	RequestKeyPattern              = wirekit.RequestKeyPattern
	RetiredDecisionsWrittenRefusal = wirekit.RetiredDecisionsWrittenRefusal
	RetiredDocumentWrittenRefusal  = wirekit.RetiredDocumentWrittenRefusal
	RouteDescriptionNumbers        = wirekit.RouteDescriptionNumbers
	SessionIDMalformedRefusal      = wirekit.SessionIDMalformedRefusal
	SettingsScope                  = wirekit.SettingsScope
	TargetMissingRefusal           = wirekit.TargetMissingRefusal
	UploadBodyLimit                = wirekit.UploadBodyLimit
	V2PersonScope                  = wirekit.V2PersonScope
	V2SettlesScope                 = wirekit.V2SettlesScope
	ValueInvalidRefusal            = wirekit.ValueInvalidRefusal
	ValuePastBoundRefusal          = wirekit.ValuePastBoundRefusal
	jsonBodyLimit                  = wirekit.JsonBodyLimit
	replayKeptMembers              = wirekit.ReplayKeptMembers
)

func AcceptsEncoding(header string, coding string) bool {
	return wirekit.AcceptsEncoding(header, coding)
}

func AcquireGzip(w io.Writer) *gzip.Writer {
	return wirekit.AcquireGzip(w)
}

func AnchorRefusalAnswers() []routing.StatusBody {
	return wirekit.AnchorRefusalAnswers()
}

func AnchorRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.AnchorRefusals(more...)
}

func AnswerNamesNoType(header http.Header, status int) bool {
	return wirekit.AnswerNamesNoType(header, status)
}

func AnswersAtACut(read routing.Read, atACut string) routing.Read {
	return wirekit.AnswersAtACut(read, atACut)
}

func AppendedEvents(events ...*model.Event) []model.Event {
	return wirekit.AppendedEvents(events...)
}

func AskRewriteBound() time.Duration {
	return wirekit.AskRewriteBound()
}

func BlockIndexOwedDescription(what string, naming string) string {
	return wirekit.BlockIndexOwedDescription(what, naming)
}

func BodyLimitOf(bytes int64, tooLarge *apicode.Refused) routing.BodyLimit {
	return wirekit.BodyLimitOf(bytes, tooLarge)
}

func BodyLimitRefusal(limit routing.BodyLimit) *apicode.Refused {
	return wirekit.BodyLimitRefusal(limit)
}

func BodyRefused(err error) bool {
	return wirekit.BodyRefused(err)
}

func BoundedTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	return wirekit.BoundedTransaction(ctx)
}

func CommentQuoteDescription() string {
	return wirekit.CommentQuoteDescription()
}

func CompileV2Query(query any) (routing.QuerySchema, error) {
	return wirekit.CompileV2Query(query)
}

func CountInWords(n int, unit string) string {
	return wirekit.CountInWords(n, unit)
}

func CountWord(n int) string {
	return wirekit.CountWord(n)
}

func DeclareReadBoundAtCut(w http.ResponseWriter, r *http.Request, bound time.Duration) bool {
	return wirekit.DeclareReadBoundAtCut(w, r, bound)
}

func DeclaresMember(declared map[string]struct{}, member string) bool {
	return wirekit.DeclaresMember(declared, member)
}

func DecodedV2(r *http.Request) (*wirekit.V2Request, bool) {
	return wirekit.DecodedV2(r)
}

func DecodedWriteSchema(r *http.Request) bool {
	return wirekit.DecodedWriteSchema(r)
}

func DeletedFor(method string, target string, bindings ...string) wirekit.Successor {
	return wirekit.DeletedFor(method, target, bindings...)
}

func DeletedPostError(kind refs.ItemKind) *apicode.Refused {
	return wirekit.DeletedPostError(kind)
}

func DependencyRefusal(ctx context.Context, err error, refusal *apicode.Refused, warn func()) *apicode.Refused {
	return wirekit.DependencyRefusal(ctx, err, refusal, warn)
}

func DocumentContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.DocumentContentRefusals(more...)
}

func DocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.DocumentRefusals(more...)
}

func DropKeyedAnswer(ctx context.Context) {
	wirekit.DropKeyedAnswer(ctx)
}

func EachDeclaredMember(t reflect.Type, visit func(string, reflect.Type)) {
	wirekit.EachDeclaredMember(t, visit)
}

func EditPreconditionBody(failed *docs.ErrPreconditionFailed) wirekit.EditPreconditionError {
	return wirekit.EditPreconditionBody(failed)
}

func EndedAtBound(ctx context.Context, err error) bool {
	return wirekit.EndedAtBound(ctx, err)
}

func EnvoyListenerRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.EnvoyListenerRefusals(more...)
}

func ErrIssueChanged() error {
	return wirekit.ErrIssueChanged()
}

func Errorf(code apicode.Code, format string, args ...any) *apicode.Refused {
	return wirekit.Errorf(code, format, args...)
}

func FirstAnswer[T any](ctx context.Context, key any, read func() (T, error)) (T, error) {
	return wirekit.FirstAnswer[T](ctx, key, read)
}

func HoldAnswer(w http.ResponseWriter) *wirekit.HeldAnswer {
	return wirekit.HoldAnswer(w)
}

func IfNoneMatchMatches(values []string, tag string) bool {
	return wirekit.IfNoneMatchMatches(values, tag)
}

func IncludedPageLimitText(bounds routing.ListBounds, query any) string {
	return wirekit.IncludedPageLimitText(bounds, query)
}

func InputErrorf(input string, code apicode.Code, format string, args ...any) *apicode.Refused {
	return wirekit.InputErrorf(input, code, format, args...)
}

func IssueBelowForComment(commentProject string, key string) string {
	return wirekit.IssueBelowForComment(commentProject, key)
}

func JSONFaultText(err error) string {
	return wirekit.JSONFaultText(err)
}

func JsonContentTypeRefusal(r *http.Request) *apicode.Refused {
	return wirekit.JsonContentTypeRefusal(r)
}

func KeptCut(stored []byte, cut []byte) []byte {
	return wirekit.KeptCut(stored, cut)
}

func LegionProjectOf(key string) string {
	return wirekit.LegionProjectOf(key)
}

func LineFeedsOf(text *string) *string {
	return wirekit.LineFeedsOf(text)
}

func LogUndeclaredMembers(r *http.Request, value any, body []byte) {
	wirekit.LogUndeclaredMembers(r, value, body)
}

func MarkReadCheckPassed(ctx context.Context) {
	wirekit.MarkReadCheckPassed(ctx)
}

func MarkdownWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.MarkdownWriteRefusals(more...)
}

func MemberValue(raw json.RawMessage) string {
	return wirekit.MemberValue(raw)
}

func MembersDeclaredBy(t reflect.Type) map[string]struct{} {
	return wirekit.MembersDeclaredBy(t)
}

func MissingRowV1(arg0 string) error {
	return wirekit.MissingRowV1(arg0)
}

func NewPage[T any](items []T, total int, query wirekit.PageQuery) wirekit.Page[T] {
	return wirekit.NewPage[T](items, total, query)
}

func OutlivingTheClient(r *http.Request) context.Context {
	return wirekit.OutlivingTheClient(r)
}

func OutsideWriteMayStand(ctx context.Context) {
	wirekit.OutsideWriteMayStand(ctx)
}

func PageOf[T any](items []T, query wirekit.PageQuery) wirekit.Page[T] {
	return wirekit.PageOf[T](items, query)
}

func ParseOptionalRFC3339(query url.Values, name string, fallback time.Time) (time.Time, error) {
	return wirekit.ParseOptionalRFC3339(query, name, fallback)
}

func ParseOptionalWindow(query url.Values) (*time.Time, *time.Time, error) {
	return wirekit.ParseOptionalWindow(query)
}

func ParseWindow(sinceBound wirekit.WindowBound, untilBound wirekit.WindowBound) (*time.Time, *time.Time, error) {
	return wirekit.ParseWindow(sinceBound, untilBound)
}

func PlanDocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.PlanDocumentWriteRefusals(more...)
}

func PossibleDuplicateText(candidate model.DuplicateCandidate) string {
	return wirekit.PossibleDuplicateText(candidate)
}

func ProjectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.ProjectDocumentRefusals(more...)
}

func QueueExec(queue wirekit.WriteQueue, sql string, args ...any) error {
	return wirekit.QueueExec(queue, sql, args...)
}

func QuotedTag(sum []byte) string {
	return wirekit.QuotedTag(sum)
}

func ReadNoHistoryNoted(note string) routing.Read {
	return wirekit.ReadNoHistoryNoted(note)
}

func ReaderCredential(who model.Actor) string {
	return wirekit.ReaderCredential(who)
}

func RecordStoredSuccessorValues(r *http.Request, values map[string][]string) {
	wirekit.RecordStoredSuccessorValues(r, values)
}

func ReleaseGzip(writer *gzip.Writer) {
	wirekit.ReleaseGzip(writer)
}

func ReplayedBody(form refusalform.Form, status int, stored []byte) []byte {
	return wirekit.ReplayedBody(form, status, stored)
}

func ReplyQuoteDescription(field string, code string) string {
	return wirekit.ReplyQuoteDescription(field, code)
}

func RequestKeyLogin(actor model.Actor, human bool) string {
	return wirekit.RequestKeyLogin(actor, human)
}

func RequestSession(r *http.Request) string {
	return wirekit.RequestSession(r)
}

func RequestSessionSent(r *http.Request) string {
	return wirekit.RequestSessionSent(r)
}

func ResolvedCredential(ctx context.Context) *model.Credential {
	return wirekit.ResolvedCredential(ctx)
}

func Resolves(route routing.IDRoute) bool {
	return wirekit.Resolves(route)
}

func RetiredWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.RetiredWriteRefusals(more...)
}

func SearchUnindexedSlotDescription(kind string) string {
	return wirekit.SearchUnindexedSlotDescription(kind)
}

func SelectedPlanRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.SelectedPlanRefusals(more...)
}

func SentQuery(r *http.Request) url.Values {
	return wirekit.SentQuery(r)
}

func StoredVersionRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.StoredVersionRefusals(more...)
}

func SuccessorIs(method string, target string, bindings ...string) wirekit.Successor {
	return wirekit.SuccessorIs(method, target, bindings...)
}

func SuccessorValue(r *http.Request, name string, value string) {
	wirekit.SuccessorValue(r, name, value)
}

func ThreadPageDescription(entries string, filters string) string {
	return wirekit.ThreadPageDescription(entries, filters)
}

func UndeclaredMembers(value any, body []byte) []string {
	return wirekit.UndeclaredMembers(value, body)
}

func UnreadableDocumentWords(err error) string {
	return wirekit.UnreadableDocumentWords(err)
}

func UnstorableJSON(prefix string, data []byte) *apicode.Refused {
	return wirekit.UnstorableJSON(prefix, data)
}

func UnstorableText(field string, value string) *apicode.Refused {
	return wirekit.UnstorableText(field, value)
}

func UnstorableTextReader(field string, value interface {
	io.RuneScanner
	io.ByteReader
}) (*apicode.Refused, error) {
	return wirekit.UnstorableTextReader(field, value)
}

func UnsubscribeRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return wirekit.UnsubscribeRefusals(more...)
}

func UploadTooLarge(storage string) *apicode.Refused {
	return wirekit.UploadTooLarge(storage)
}

func V2Body[T any](r *http.Request) T {
	return wirekit.V2Body[T](r)
}

func V2BodyArm(r *http.Request) any {
	return wirekit.V2BodyArm(r)
}

func V2BodyBytes(r *http.Request) []byte {
	return wirekit.V2BodyBytes(r)
}

func V2Query[T any](r *http.Request) T {
	return wirekit.V2Query[T](r)
}

func V2QuerySchemaFor(typ reflect.Type) (routing.QuerySchema, error) {
	return wirekit.V2QuerySchemaFor(typ)
}

func VersionPrefix(version wirekit.ApiVersion) string {
	return wirekit.VersionPrefix(version)
}

func WholeDurationUnits(d time.Duration, unit time.Duration) int {
	return wirekit.WholeDurationUnits(d, unit)
}

func WithCutParameters(r *http.Request, cut url.Values) *http.Request {
	return wirekit.WithCutParameters(r, cut)
}

func WithTransactionBound(ctx context.Context) (context.Context, *wirekit.TransactionBound) {
	return wirekit.WithTransactionBound(ctx)
}

func WriteConflictRefusal(message string) *apicode.Refused {
	return wirekit.WriteConflictRefusal(message)
}

func WriteReader(hash hash.Hash, who model.Actor) {
	wirekit.WriteReader(hash, who)
}

func bodyField[T any](body any, name string) T {
	return wirekit.BodyField[T](body, name)
}

func callerLogsFailure(w http.ResponseWriter) bool {
	return wirekit.CallerLogsFailure(w)
}

func dropFirstAnswers(ctx context.Context) {
	wirekit.DropFirstAnswers(ctx)
}

func encodeJSONLine(out io.Writer, body any) error {
	return wirekit.EncodeJSONLine(out, body)
}

func encodeListAnswer(list any, compress bool) (wirekit.ListAnswerBytes, bool, error) {
	return wirekit.EncodeListAnswer(list, compress)
}

func handlerSite(frame runtime.Frame) string {
	return wirekit.HandlerSite(frame)
}

func keptRefusalCode(body []byte) string {
	return wirekit.KeptRefusalCode(body)
}

func keptSentences(kept []string) string {
	return wirekit.KeptSentences(kept)
}

func limitToTransactionBound(ctx context.Context, tx pgx.Tx) error {
	return wirekit.LimitToTransactionBound(ctx, tx)
}

func missingPreconditionText(missing *docs.ErrPreconditionMissing) string {
	return wirekit.MissingPreconditionText(missing)
}

func newReaderSQL(render func(string) string) *wirekit.ReaderSQL {
	return wirekit.NewReaderSQL(render)
}

func patternThenMethod(leftPattern string, leftMethod string, rightPattern string, rightMethod string) int {
	return wirekit.PatternThenMethod(leftPattern, leftMethod, rightPattern, rightMethod)
}

func planHeldReferences(ctx context.Context, tx pgx.Tx, held []refs.Target, fromKind string, fromID string, found []text.Ref, moved []refs.Target) (refs.Replacement, model.ReferenceChanges, error) {
	return wirekit.PlanHeldReferences(ctx, tx, held, fromKind, fromID, found, moved)
}

func preconditionBody(currentDocument string, mismatches []model.EditPreconditionMismatch, message string) wirekit.EditPreconditionError {
	return wirekit.PreconditionBody(currentDocument, mismatches, message)
}

func refusalWords[T error](err error, sentinel error) (string, bool) {
	return wirekit.RefusalWords[T](err, sentinel)
}

func resolvedActor(ctx context.Context) (model.Actor, bool) {
	return wirekit.ResolvedActor(ctx)
}

func stoppedBeforeCommit(ctx context.Context, err error) bool {
	return wirekit.StoppedBeforeCommit(ctx, err)
}

func tooLongToIndex(err error) bool {
	return wirekit.TooLongToIndex(err)
}

func transactionTimeoutError(r *http.Request, err error) error {
	return wirekit.TransactionTimeoutError(r, err)
}

func underTransactionBound(ctx context.Context) bool {
	return wirekit.UnderTransactionBound(ctx)
}

func v2AsOf(entry routing.Read) routing.Read {
	return wirekit.V2AsOf(entry)
}

func withFirstAnswers(ctx context.Context) context.Context {
	return wirekit.WithFirstAnswers(ctx)
}

func writeListAnswerBytes(w http.ResponseWriter, gzipped bool, body wirekit.ListAnswerBytes) {
	wirekit.WriteListAnswerBytes(w, gzipped, body)
}

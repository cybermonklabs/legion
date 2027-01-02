package core

import (
	"context"
	"net/http"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// These names go when their last user names them in core/sightkit.
type (
	AgentResponse               = sightkit.AgentResponse
	AgentStatesQuery            = sightkit.AgentStatesQuery
	ArtifactDeletedBody         = sightkit.ArtifactDeletedBody
	ArtifactDeletedRefusal      = sightkit.ArtifactDeletedRefusal
	ArtifactTarget              = sightkit.ArtifactTarget
	AuthTime                    = sightkit.AuthTime
	AuthTimeKey                 = sightkit.AuthTimeKey
	BrokerSocketKept            = sightkit.BrokerSocketKept
	BrokerSocketKeptKey         = sightkit.BrokerSocketKeptKey
	ClosedWrite                 = sightkit.ClosedWrite
	DeletedDocument             = sightkit.DeletedDocument
	FencedWrite                 = sightkit.FencedWrite
	FencedWriteKey              = sightkit.FencedWriteKey
	HandedAnswer                = sightkit.HandedAnswer
	HandedAnswerKey             = sightkit.HandedAnswerKey
	HeldCaller                  = sightkit.HeldCaller
	HeldCallerKey               = sightkit.HeldCallerKey
	HeldMessages                = sightkit.HeldMessages
	InternalAddress             = sightkit.InternalAddress
	KeyRecordKey                = sightkit.KeyRecordKey
	KeyedAnswer                 = sightkit.KeyedAnswer
	LazyViewer                  = sightkit.LazyViewer
	Owner                       = sightkit.Owner
	OwnerRead                   = sightkit.OwnerRead
	PodReader                   = sightkit.PodReader
	PrivacyStores               = sightkit.PrivacyStores
	Program                     = sightkit.Program
	ProjectPath                 = sightkit.ProjectPath
	ProjectResolver             = sightkit.ProjectResolver
	ProjectTie                  = sightkit.ProjectTie
	RecipientJSON               = sightkit.RecipientJSON
	RefusalScope                = sightkit.RefusalScope
	RefusalScopeKey             = sightkit.RefusalScopeKey
	RefusedQueryer              = sightkit.RefusedQueryer
	RefusedRow                  = sightkit.RefusedRow
	ReplayedRefusal             = sightkit.ReplayedRefusal
	RequestViewerKey            = sightkit.RequestViewerKey
	RowAddress                  = sightkit.RowAddress
	ServiceList                 = sightkit.ServiceList
	ServiceSubject              = sightkit.ServiceSubject
	SessionListQuery            = sightkit.SessionListQuery
	SessionMoveLegacy           = sightkit.SessionMoveLegacy
	SessionPosition             = sightkit.SessionPosition
	TaskApprovalBasis           = sightkit.TaskApprovalBasis
	TaskApprovalReadinessChange = sightkit.TaskApprovalReadinessChange
	TaskPlanHolder              = sightkit.TaskPlanHolder
	WriteCaptureKey             = sightkit.WriteCaptureKey
	WriteCredential             = sightkit.WriteCredential
	WriteCredentialKey          = sightkit.WriteCredentialKey
	WriteCredentialRefusal      = sightkit.WriteCredentialRefusal
	WriteEventCapture           = sightkit.WriteEventCapture
	borrowedToken               = sightkit.BorrowedToken
	borrowedTokenKey            = sightkit.BorrowedTokenKey
	credentialKind              = sightkit.CredentialKind
	gatheredRecipient           = sightkit.GatheredRecipient
	serviceSubjectLists         = sightkit.ServiceSubjectLists
	sessionRecord               = sightkit.SessionRecord
	sessionRecords              = sightkit.SessionRecords
	writeEmptyResponse          = sightkit.WriteEmptyResponse
	writeRecipientFields        = sightkit.WriteRecipientFields
	writeValueResponse          = sightkit.WriteValueResponse
)

const (
	AgentFromRecordText                 = sightkit.AgentFromRecordText
	AgentRosterScope                    = sightkit.AgentRosterScope
	AnyProgram                          = sightkit.AnyProgram
	CommitAnswerBound                   = sightkit.CommitAnswerBound
	CommitWithoutAnswer                 = sightkit.CommitWithoutAnswer
	CredentialBrokerToken               = sightkit.CredentialBrokerToken
	CredentialPersonalToken             = sightkit.CredentialPersonalToken
	CredentialServiceToken              = sightkit.CredentialServiceToken
	CredentialSignIn                    = sightkit.CredentialSignIn
	InAskedProjects                     = sightkit.InAskedProjects
	InternalPrefix                      = sightkit.InternalPrefix
	IssueHeldQuery                      = sightkit.IssueHeldQuery
	KnownSessionIDMax                   = sightkit.KnownSessionIDMax
	LaterAnswer                         = sightkit.LaterAnswer
	LaterDeliveries                     = sightkit.LaterDeliveries
	LaterEvents                         = sightkit.LaterEvents
	LegionDaemon                        = sightkit.LegionDaemon
	LegionDaemonSessionPrefix           = sightkit.LegionDaemonSessionPrefix
	LegionTool                          = sightkit.LegionTool
	LegionWorker                        = sightkit.LegionWorker
	PrivacyStore                        = sightkit.PrivacyStore
	ProjectPathArtifact                 = sightkit.ProjectPathArtifact
	ProjectPathArtifactForAPI           = sightkit.ProjectPathArtifactForAPI
	ProjectPathIssueForAPI              = sightkit.ProjectPathIssueForAPI
	ReadsDeleted                        = sightkit.ReadsDeleted
	RefusedWhenClosed                   = sightkit.RefusedWhenClosed
	RefusesDeleted                      = sightkit.RefusesDeleted
	ResolutionAttempts                  = sightkit.ResolutionAttempts
	ServiceDescRel                      = sightkit.ServiceDescRel
	SessionHeldText                     = sightkit.SessionHeldText
	SessionOrderText                    = sightkit.SessionOrderText
	StoredWriteRecipients               = sightkit.StoredWriteRecipients
	TokenExpiresHeader                  = sightkit.TokenExpiresHeader
	WebPage                             = sightkit.WebPage
	agentTokenUse                       = sightkit.AgentTokenUse
	credentialNoBearer                  = sightkit.CredentialNoBearer
	credentialSharedToken               = sightkit.CredentialSharedToken
	ownedPodSessionsStatement           = sightkit.OwnedPodSessionsStatement
	serviceListAccessAccounts           = sightkit.ServiceListAccessAccounts
	serviceListNone                     = sightkit.ServiceListNone
	serviceListPrivacyStores            = sightkit.ServiceListPrivacyStores
	serviceListProjectRepositoryReaders = sightkit.ServiceListProjectRepositoryReaders
	serviceListSessionMoveConsumers     = sightkit.ServiceListSessionMoveConsumers
	sessionUseSettings                  = sightkit.SessionUseSettings
	sessionUseTimeout                   = sightkit.SessionUseTimeout
	writeRecipientsWait                 = sightkit.WriteRecipientsWait
	writeSubjectsAtOnce                 = sightkit.WriteSubjectsAtOnce
)

var (
	ErrWriteAfterAnswer           = sightkit.ErrWriteAfterAnswer
	ErrIssueClosed                = sightkit.ErrIssueClosed
	ErrNoAdmittedCaller           = sightkit.ErrNoAdmittedCaller
	ErrServiceTokenOffItsRoute    = sightkit.ErrServiceTokenOffItsRoute
	ErrStaleResolution            = sightkit.ErrStaleResolution
	OwnMessageMarkAtStart         = sightkit.OwnMessageMarkAtStart
	OwnMessageMarkPrior           = sightkit.OwnMessageMarkPrior
	PersonCredential              = sightkit.PersonCredential
	PersonNodeKindsBesideComments = sightkit.PersonNodeKindsBesideComments
	PersonNodeProof               = sightkit.PersonNodeProof
	ServiceCallerRefusal          = sightkit.ServiceCallerRefusal
	SessionPositionRefusal        = sightkit.SessionPositionRefusal
	SightRows                     = sightkit.SightRows
	errNotPlanArchitect           = sightkit.ErrNotPlanArchitect
	inboxRecipientPersonQuery     = sightkit.InboxRecipientPersonQuery
	inboxRecipientVisibleQuery    = sightkit.InboxRecipientVisibleQuery
	seenAskStatement              = sightkit.SeenAskStatement
)

func NewHandedAnswer(w http.ResponseWriter, r *http.Request) *sightkit.HandedAnswer {
	return sightkit.NewHandedAnswer(w, r)
}

func ActiveTaskTeamRun(ctx context.Context, q store.Queryer, issue string, project string, run string) (string, error) {
	return sightkit.ActiveTaskTeamRun(ctx, q, issue, project, run)
}

func ActorToldTo(viewer model.Viewer, kind string, id string) (string, string) {
	return sightkit.ActorToldTo(viewer, kind, id)
}

func ActsForAnySession(caller model.Actor, human bool) bool {
	return sightkit.ActsForAnySession(caller, human)
}

func Addresses(pattern string, prefix string) bool {
	return sightkit.Addresses(pattern, prefix)
}

func AdminReachesCaller(viewer model.Viewer, caller model.Actor, ownSignIn bool, key string, admins []string) bool {
	return sightkit.AdminReachesCaller(viewer, caller, ownSignIn, key, admins)
}

func Administers(viewer model.Viewer, admins []string) bool {
	return sightkit.Administers(viewer, admins)
}

func AdmitCaller(r *http.Request, caller wirekit.ResolvedCaller) *http.Request {
	return sightkit.AdmitCaller(r, caller)
}

func AdmittedCallerIn(ctx context.Context) (model.Actor, bool, bool) {
	return sightkit.AdmittedCallerIn(ctx)
}

func AdmittedCallerOf(r *http.Request) (model.Actor, bool, bool) {
	return sightkit.AdmittedCallerOf(r)
}

func AdvanceTaskApprovalBasis(ctx context.Context, tx pgx.Tx, artifact string, change sightkit.TaskApprovalReadinessChange) error {
	return sightkit.AdvanceTaskApprovalBasis(ctx, tx, artifact, change)
}

func AgentConversationRootClause(alias string, sessionExpr string, viewerParam string) string {
	return sightkit.AgentConversationRootClause(alias, sessionExpr, viewerParam)
}

func AgentsHiddenFrom(viewer model.Viewer, seen map[string]bool) func(contracts.DispatchWorkflowActor) bool {
	return sightkit.AgentsHiddenFrom(viewer, seen)
}

func AgentsToAskFor(viewer model.Viewer, agents []contracts.DispatchWorkflowActor) []string {
	return sightkit.AgentsToAskFor(viewer, agents)
}

func ArtifactDeletedError(artifact model.Artifact) error {
	return sightkit.ArtifactDeletedError(artifact)
}

func AuthTimeOf(ctx context.Context) *sightkit.AuthTime {
	return sightkit.AuthTimeOf(ctx)
}

func BearerRefusal(rule routing.Caller) error {
	return sightkit.BearerRefusal(rule)
}

func BearerRefusalMessage(refusal apicode.Code) (string, bool) {
	return sightkit.BearerRefusalMessage(refusal)
}

func BrokerSessionActor(caller ciphertoken.Caller) model.Actor {
	return sightkit.BrokerSessionActor(caller)
}

func CallerAtOwnSignIn(ctx context.Context) bool {
	return sightkit.CallerAtOwnSignIn(ctx)
}

func CallerMissesProject(ctx context.Context, q store.Queryer) (bool, error) {
	return sightkit.CallerMissesProject(ctx, q)
}

func CheckAgentStatesQuery(query sightkit.AgentStatesQuery) error {
	return sightkit.CheckAgentStatesQuery(query)
}

func CheckBrokerAuthority(fresh model.Actor, judged model.Actor) error {
	return sightkit.CheckBrokerAuthority(fresh, judged)
}

func CheckBrokerSessionAssignment(ctx context.Context, q wirekit.Queryer, caller ciphertoken.Caller) error {
	return sightkit.CheckBrokerSessionAssignment(ctx, q, caller)
}

func CheckIssueProject(ctx context.Context, q wirekit.Queryer, caller sightkit.ProjectTie, checkIssue string) (string, bool, error) {
	return sightkit.CheckIssueProject(ctx, q, caller, checkIssue)
}

func CheckNamedAgents(idKey string, ids []string, roles []string, invalid apicode.Code, pastBound apicode.Code) error {
	return sightkit.CheckNamedAgents(idKey, ids, roles, invalid, pastBound)
}

func ClaimCommented(tx pgx.Tx, comment model.Comment) error {
	return sightkit.ClaimCommented(tx, comment)
}

func ClaimDocument(tx pgx.Tx, artifact model.Artifact) error {
	return sightkit.ClaimDocument(tx, artifact)
}

func CopyAnswerHeaders(to http.Header, answer http.Header) {
	sightkit.CopyAnswerHeaders(to, answer)
}

func CredentialArgumentIn(ctx context.Context) ([]byte, error) {
	return sightkit.CredentialArgumentIn(ctx)
}

func CurrentSessionMove(ctx context.Context, q store.Queryer, session string) (sightkit.SessionMoveCurrent, error) {
	return sightkit.CurrentSessionMove(ctx, q, session)
}

func CredentialEnded(refusal error) bool {
	return sightkit.CredentialEnded(refusal)
}

func CurrentTaskArchitect(ctx context.Context, q store.Queryer, issue string) (string, error) {
	return sightkit.CurrentTaskArchitect(ctx, q, issue)
}

func Deref(value *string) string {
	return sightkit.Deref(value)
}

func DocumentOwner(artifactID string) sightkit.Owner {
	return sightkit.DocumentOwner(artifactID)
}

func ErrNoBrokerConfigured() *apicode.Refused {
	return sightkit.ErrNoBrokerConfigured()
}

func ErrProjectNotFound() error {
	return sightkit.ErrProjectNotFound()
}

func ForgetEndedCaller(ctx context.Context, header http.Header, refusal error) {
	sightkit.ForgetEndedCaller(ctx, header, refusal)
}

func FullMemberRefusal(message string, viewer model.Viewer) error {
	return sightkit.FullMemberRefusal(message, viewer)
}

func HasCapability(capabilities []string, value string) bool {
	return sightkit.HasCapability(capabilities, value)
}

func HeldCallerOf(ctx context.Context) *sightkit.HeldCaller {
	return sightkit.HeldCallerOf(ctx)
}

func HeldStatement(ctx context.Context, every string, held string, args ...any) (string, []any) {
	return sightkit.HeldStatement(ctx, every, held, args...)
}

func HiddenIssueKeys(ctx context.Context, q store.Queryer, keys []string) (map[string]bool, error) {
	return sightkit.HiddenIssueKeys(ctx, q, keys)
}

func HoldCaller(ctx context.Context, actor model.Actor, human bool) {
	sightkit.HoldCaller(ctx, actor, human)
}

func HoldListed(lazy *sightkit.LazyViewer, token *model.Credential, viewer model.Viewer, listed string) {
	sightkit.HoldListed(lazy, token, viewer, listed)
}

func HoldOwner(ctx context.Context, tx pgx.Tx, owner sightkit.Owner, deleted sightkit.DeletedDocument) (store.OwnerLock, *string, bool, error) {
	return sightkit.HoldOwner(ctx, tx, owner, deleted)
}

func HoldOwnerForWrite(ctx context.Context, tx pgx.Tx, owner sightkit.Owner, write sightkit.ClosedWrite) (store.OwnerLock, *string, error) {
	return sightkit.HoldOwnerForWrite(ctx, tx, owner, write)
}

func HoldSignedInPerson(ctx context.Context, login string) {
	sightkit.HoldSignedInPerson(ctx, login)
}

func HoldsPersonalToken(caller model.Actor) bool {
	return sightkit.HoldsPersonalToken(caller)
}

func IssueKeySeen(ctx context.Context) func(string) bool {
	return sightkit.IssueKeySeen(ctx)
}

func IssueNotFoundOf(err error, key string) error {
	return sightkit.IssueNotFoundOf(err, key)
}

func IssueNotFoundV2(key string) error {
	return sightkit.IssueNotFoundV2(key)
}

func IssueOwner(key string) sightkit.Owner {
	return sightkit.IssueOwner(key)
}

func IssueProject(ctx context.Context, q wirekit.Queryer, key string) (string, bool, error) {
	return sightkit.IssueProject(ctx, q, key)
}

func IssueStatus(ctx context.Context, key string, read sightkit.OwnerRead) (string, bool, error) {
	return sightkit.IssueStatus(ctx, key, read)
}

func JudgeCalls(ctx context.Context) bool {
	return sightkit.JudgeCalls(ctx)
}

func JudgeRefusal() *apicode.Refused {
	return sightkit.JudgeRefusal()
}

func LegionWaitsSeen(ctx context.Context, q store.Queryer, reader model.Viewer, waits []*legion.WaitDetail) (func(*legion.WaitDetail) bool, error) {
	return sightkit.LegionWaitsSeen(ctx, q, reader, waits)
}

func ListAnswerSight(ctx context.Context) string {
	return sightkit.ListAnswerSight(ctx)
}

func ListedCredential(ctx context.Context, caller sightkit.ProjectTie) access.Credential {
	return sightkit.ListedCredential(ctx, caller)
}

func LockedOwnerRead(tx pgx.Tx) sightkit.OwnerRead {
	return sightkit.LockedOwnerRead(tx)
}

func MissesProject(ctx context.Context, q store.Queryer, reader model.Viewer) (bool, error) {
	return sightkit.MissesProject(ctx, q, reader)
}

func NamesDaemonTo(viewer model.Viewer) func(string) bool {
	return sightkit.NamesDaemonTo(viewer)
}

func NamesHiddenIssue(ctx context.Context, q store.Queryer, viewer model.Viewer, title string, branch string) (bool, error) {
	return sightkit.NamesHiddenIssue(ctx, q, viewer, title, branch)
}

func NoteLimitedCaller(r *http.Request) {
	sightkit.NoteLimitedCaller(r)
}

func ObserveAndClearAuthTime(r *http.Request) *http.Request {
	return sightkit.ObserveAndClearAuthTime(r)
}

func OpenOwnerRefusal(ctx context.Context, q wirekit.Queryer, owner sightkit.Owner, write sightkit.ClosedWrite) error {
	return sightkit.OpenOwnerRefusal(ctx, q, owner, write)
}

func OrderedSessionPage[T any](rows []T, position sightkit.SessionPosition, sessionID func(T) string) wirekit.Page[T] {
	return sightkit.OrderedSessionPage[T](rows, position, sessionID)
}

func OutsideProjectScopeError(covers sightkit.ProjectTie) *apicode.Refused {
	return sightkit.OutsideProjectScopeError(covers)
}

func OwnAgentReplyMarks(viewer string) string {
	return sightkit.OwnAgentReplyMarks(viewer)
}

func OwnerForArtifact(artifact model.Artifact) sightkit.Owner {
	return sightkit.OwnerForArtifact(artifact)
}

func OwnerOf(issueKey *string, artifactID *string) sightkit.Owner {
	return sightkit.OwnerOf(issueKey, artifactID)
}

func OwnerStatus(ctx context.Context, owner sightkit.Owner, read sightkit.OwnerRead, deleted sightkit.DeletedDocument) (*string, bool, error) {
	return sightkit.OwnerStatus(ctx, owner, read, deleted)
}

func PersonMentionRefusal(unknown *string) error {
	return sightkit.PersonMentionRefusal(unknown)
}

func PersonalTokenCredential(token identity.KeptToken) *model.Credential {
	return sightkit.PersonalTokenCredential(token)
}

func PersonalTokenStands(ctx context.Context, q wirekit.Queryer, plaintext string) error {
	return sightkit.PersonalTokenStands(ctx, q, plaintext)
}

func PooledOwnerRead(q wirekit.Queryer) sightkit.OwnerRead {
	return sightkit.PooledOwnerRead(q)
}

func ProjectOfCaller(r *http.Request, actor model.Actor) sightkit.ProjectTie {
	return sightkit.ProjectOfCaller(r, actor)
}

func ProjectPathOf(stated routing.ProjectPath, pattern string) routing.ProjectPath {
	return sightkit.ProjectPathOf(stated, pattern)
}

func ProjectRowsSeen(ctx context.Context, column string) (string, []any) {
	return sightkit.ProjectRowsSeen(ctx, column)
}

func ProjectSeen(ctx context.Context) func(string) bool {
	return sightkit.ProjectSeen(ctx)
}

func ProjectVisibility(ctx context.Context, q wirekit.Queryer, key string) (bool, bool, error) {
	return sightkit.ProjectVisibility(ctx, q, key)
}

func ProvesResultsToken(credential *model.Credential) bool {
	return sightkit.ProvesResultsToken(credential)
}

func PullRequestSights(ctx context.Context, q store.Queryer, viewer model.Viewer, pulls []delivery.PullRequestKey) (map[delivery.PullRequestKey]sightkit.PullRequestSight, error) {
	return sightkit.PullRequestSights(ctx, q, viewer, pulls)
}

func QueueSightNow(ctx context.Context, b *pgx.Batch, of sightkit.ProjectPathForAPI, path wirekit.PathValues, answer func(model.Viewer, bool, bool) error) error {
	return sightkit.QueueSightNow(ctx, b, of, path, answer)
}

func ReadActiveTaskTeamRun(ctx context.Context, q store.Queryer, issue string, project string, run string) (string, error) {
	return sightkit.ReadActiveTaskTeamRun(ctx, q, issue, project, run)
}

func ReadCallerRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, path wirekit.PathValues, viewer model.Viewer) (bool, bool, error) {
	return sightkit.ReadCallerRow(ctx, q, of, path, viewer)
}

func ReadExactTaskApprovalBasis(ctx context.Context, q store.Queryer, artifact string, version int) (sightkit.TaskApprovalBasis, error) {
	return sightkit.ReadExactTaskApprovalBasis(ctx, q, artifact, version)
}

func ReadProvenSessionsShared(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	return sightkit.ReadProvenSessionsShared(ctx, tx, project)
}

func ReadSightRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, path wirekit.PathValues, viewer model.Viewer) (bool, bool, error) {
	return sightkit.ReadSightRow(ctx, q, of, path, viewer)
}

func ReadTaskApprovalBasis(ctx context.Context, q store.Queryer, artifact string) (sightkit.TaskApprovalBasis, error) {
	return sightkit.ReadTaskApprovalBasis(ctx, q, artifact)
}

func ReadTaskPlanHolder(ctx context.Context, q store.Queryer, issue string) (sightkit.TaskPlanHolder, error) {
	return sightkit.ReadTaskPlanHolder(ctx, q, issue)
}

func ReadTaskSpecCitations(ctx context.Context, q store.Queryer, document workflowstore.PlanDocument) (map[string][]text.Ref, error) {
	return sightkit.ReadTaskSpecCitations(ctx, q, document)
}

func RecordedTaskArchitect(ctx context.Context, q store.Queryer, issue string) (string, bool, error) {
	return sightkit.RecordedTaskArchitect(ctx, q, issue)
}

func ReferenceSeen(ctx context.Context) func(string) bool {
	return sightkit.ReferenceSeen(ctx)
}

func RefuseClosed(open bool, write sightkit.ClosedWrite) error {
	return sightkit.RefuseClosed(open, write)
}

func RefuseMissingIssue(ctx context.Context, q wirekit.Queryer, key string) error {
	return sightkit.RefuseMissingIssue(ctx, q, key)
}

func RefuseNoProjectDocument(version wirekit.ApiVersion, artifact model.Artifact) error {
	return sightkit.RefuseNoProjectDocument(version, artifact)
}

func RefuseWrite(ctx context.Context, held *sightkit.WriteCredential, refusal error) error {
	return sightkit.RefuseWrite(ctx, held, refusal)
}

func RefusesAnotherPerson(err error) bool {
	return sightkit.RefusesAnotherPerson(err)
}

func RepositoryPullRequestSights(ctx context.Context, q store.Queryer, viewer model.Viewer, repository string, numbers []int) (map[int]sightkit.PullRequestSight, error) {
	return sightkit.RepositoryPullRequestSights(ctx, q, viewer, repository, numbers)
}

func RequestSessionID(path wirekit.PathValues) (string, error) {
	return sightkit.RequestSessionID(path)
}

func RequireActiveTaskIssue(ctx context.Context, q store.Queryer, issue string) error {
	return sightkit.RequireActiveTaskIssue(ctx, q, issue)
}

func RequireSameBrokerActor(caller ciphertoken.Caller, admitted model.Actor) error {
	return sightkit.RequireSameBrokerActor(caller, admitted)
}

func ResolveThenLock[R any, T any](ctx context.Context, resolve func(context.Context) (R, error), write func(context.Context, R) (T, error), stale error) (T, error) {
	return sightkit.ResolveThenLock[R, T](ctx, resolve, write, stale)
}

func ScanProjectKey(row pgx.Row) (string, bool, error) {
	return sightkit.ScanProjectKey(row)
}

func ScanSeen(row pgx.Row, what string) (bool, bool, error) {
	return sightkit.ScanSeen(row, what)
}

func SeenIssueKeys(ctx context.Context, q store.Queryer, keys []string) ([]string, error) {
	return sightkit.SeenIssueKeys(ctx, q, keys)
}

func SeenIssues(ctx context.Context, q store.Queryer, keys []string) (map[string]bool, error) {
	return sightkit.SeenIssues(ctx, q, keys)
}

func SeenProjects(ctx context.Context, named []string) []string {
	return sightkit.SeenProjects(ctx, named)
}

func ServiceSubjectOf(caller model.Actor) (sightkit.ServiceSubject, bool) {
	return sightkit.ServiceSubjectOf(caller)
}

func SessionPage[T any](newestFirst []T, position sightkit.SessionPosition, sessionID func(T) string) wirekit.Page[T] {
	return sightkit.SessionPage[T](newestFirst, position, sessionID)
}

func SetTokenExpiryHeader(w http.ResponseWriter, r *http.Request) string {
	return sightkit.SetTokenExpiryHeader(w, r)
}

func ShownIssueKey(ctx context.Context, key *string) *string {
	return sightkit.ShownIssueKey(ctx, key)
}

func SightedTag(ctx context.Context, etag string) string {
	return sightkit.SightedTag(ctx, etag)
}

func SignInRefusal(actor model.Actor, broker bool) error {
	return sightkit.SignInRefusal(actor, broker)
}

func StatusProjectSeen(ctx context.Context) func(string) bool {
	return sightkit.StatusProjectSeen(ctx)
}

func TaskApprovalReviewChanged(ctx context.Context, tx pgx.Tx, artifact string, version int, state string, requested bool) error {
	return sightkit.TaskApprovalReviewChanged(ctx, tx, artifact, version, state, requested)
}

func TaskPlanHasCustody(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	return sightkit.TaskPlanHasCustody(ctx, q, issue)
}

func TaskRunAuthority(ctx context.Context, q store.Queryer, issue string, run string) (string, string, error) {
	return sightkit.TaskRunAuthority(ctx, q, issue, run)
}

func TieOf(actor model.Actor) sightkit.ProjectTie {
	return sightkit.TieOf(actor)
}

func TiedTo(project string) sightkit.ProjectTie {
	return sightkit.TiedTo(project)
}

func TimePrincipal(principals identity.PrincipalIdentity, r *http.Request, email string) (auth.Principal, bool, error) {
	return sightkit.TimePrincipal(principals, r, email)
}

func TopLevelMember(body []byte, name string) (int, int, bool) {
	return sightkit.TopLevelMember(body, name)
}

func Unaddressed(err error) bool {
	return sightkit.Unaddressed(err)
}

func ViewerFrom(ctx context.Context) (model.Viewer, bool) {
	return sightkit.ViewerFrom(ctx)
}

func ViewerHidesRows(ctx context.Context) bool {
	return sightkit.ViewerHidesRows(ctx)
}

func ViewerReadRefusal(err error) error {
	return sightkit.ViewerReadRefusal(err)
}

func WithProtectedProjects(frame []byte, protected access.ProtectedProjects) ([]byte, error) {
	return sightkit.WithProtectedProjects(frame, protected)
}

func leaveOut(ctx context.Context, events ...model.Event) { sightkit.LeaveOut(ctx, events...) }

func WithholdWriteRecipients(ctx context.Context) {
	sightkit.WithholdWriteRecipients(ctx)
}

func WithoutAuthTime(ctx context.Context) context.Context {
	return sightkit.WithoutAuthTime(ctx)
}

func WithoutResolvedCaller(r *http.Request) *http.Request {
	return sightkit.WithoutResolvedCaller(r)
}

func WriteCredentialOf(ctx context.Context) *sightkit.WriteCredential {
	return sightkit.WriteCredentialOf(ctx)
}

func cachedViewerFrom(ctx context.Context, includeWriteScope bool) (model.Viewer, bool) {
	return sightkit.CachedViewerFrom(ctx, includeWriteScope)
}

func deliverWriteAnswer(w http.ResponseWriter, r *http.Request, status int, headers http.Header, body []byte, recipients *model.WriteRecipients) error {
	return sightkit.DeliverWriteAnswer(w, r, status, headers, body, recipients)
}

func hasDispatchJudgeShape(credential *model.Credential) bool {
	return sightkit.HasDispatchJudgeShape(credential)
}

func isDispatchJudge(actor model.Actor) bool {
	return sightkit.IsDispatchJudge(actor)
}

func judgeAdmits(admission *routing.JudgeAdmission, method string, path wirekit.PathValues) bool {
	return sightkit.JudgeAdmits(admission, method, path)
}

func mergeWriteRecipientAttempts(existing []model.WriteRecipientAttempt, incoming []model.WriteRecipientAttempt) []model.WriteRecipientAttempt {
	return sightkit.MergeWriteRecipientAttempts(existing, incoming)
}

func mergeWriteVary(header http.Header, lines []string) {
	sightkit.MergeWriteVary(header, lines)
}

func missedRecordReason(err error) string {
	return sightkit.MissedRecordReason(err)
}

func nameTokenExpiry(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	return sightkit.NameTokenExpiry(w, r)
}

func namedSessionUse(caller model.Actor, session string) store.SessionUse {
	return sightkit.NamedSessionUse(caller, session)
}

func namesHiddenDaemon(viewer model.Viewer, id string) bool {
	return sightkit.NamesHiddenDaemon(viewer, id)
}

func noteBrokerCaller(ctx context.Context, caller ciphertoken.Caller, credential *model.Credential) {
	sightkit.NoteBrokerCaller(ctx, caller, credential)
}

func notedSession(session string, credential *model.Credential) string {
	return sightkit.NotedSession(session, credential)
}

func proofStoreFault(ctx context.Context, err error) string {
	return sightkit.ProofStoreFault(ctx, err)
}

func provesBoxSession(actor model.Actor) bool {
	return sightkit.ProvesBoxSession(actor)
}

func provesServiceAlone(caller model.Actor) bool {
	return sightkit.ProvesServiceAlone(caller)
}

func requestNativeSessionID(r *http.Request) (string, error) {
	return sightkit.RequestNativeSessionID(r)
}

func servesServiceToken(served sightkit.ServiceList, lists sightkit.ServiceSubjectLists, issuer string, subject string) bool {
	return sightkit.ServesServiceToken(served, lists, issuer, subject)
}

func signedInPerson(login string) model.Actor {
	return sightkit.SignedInPerson(login)
}

func startedOnce(ctx context.Context, limit time.Duration) (func() context.Context, func()) {
	return sightkit.StartedOnce(ctx, limit)
}

func tokenEnded(revoked bool, expired bool, expiresAt time.Time) error {
	return sightkit.TokenEnded(revoked, expired, expiresAt)
}

func wantsWriteRecipients(r *http.Request) bool {
	return sightkit.WantsWriteRecipients(r)
}

func withKeyRecord(ctx context.Context) context.Context {
	return sightkit.WithKeyRecord(ctx)
}

func writeSessionTie(ctx context.Context, pool *store.Pool, settings string, session string, person string, proof access.SessionProof) (bool, error) {
	return sightkit.WriteSessionTie(ctx, pool, settings, session, person, proof)
}

package core

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/resultkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/workkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/labelfold"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// These names go when their last user names them in core/workkit.
type (
	AdmittedIssueClose        = workkit.AdmittedIssueClose
	AdmittedIssueCloseKey     = workkit.AdmittedIssueCloseKey
	AdmittedPlanBodyKey       = workkit.AdmittedPlanBodyKey
	ChildStatusScope          = workkit.ChildStatusScope
	ClaimAnswer               = workkit.ClaimAnswer
	ClaimConflict             = workkit.ClaimConflict
	CloseDeliveryJoin         = workkit.CloseDeliveryJoin
	CloseDeliveryReason       = workkit.CloseDeliveryReason
	CloseReasonDetail         = workkit.CloseReasonDetail
	ClosedIssueFields         = workkit.ClosedIssueFields
	ComponentsInput           = workkit.ComponentsInput
	ControllerFeed            = workkit.ControllerFeed
	FirstIssueRead            = workkit.FirstIssueRead
	ForeignChildOpen          = workkit.ForeignChildOpen
	ForeignChildOpenError     = workkit.ForeignChildOpenError
	GatesOpen                 = workkit.GatesOpen
	IssueClaimedError         = workkit.IssueClaimedError
	IssueCloseInput           = workkit.IssueCloseInput
	IssueCloseRecord          = workkit.IssueCloseRecord
	IssueCloseRequest         = workkit.IssueCloseRequest
	IssueDependencyMembers    = workkit.IssueDependencyMembers
	IssueDesignGate           = workkit.IssueDesignGate
	IssueFold                 = workkit.IssueFold
	IssueNeedsChange          = workkit.IssueNeedsChange
	IssuePatchAnswer          = workkit.IssuePatchAnswer
	IssueWaitsInput           = workkit.IssueWaitsInput
	IssueWriteRead            = workkit.IssueWriteRead
	IssueWriteRow             = workkit.IssueWriteRow
	IssueWriteStep            = workkit.IssueWriteStep
	IssueWriter               = workkit.IssueWriter
	LabelLimit                = workkit.LabelLimit
	NodeChangedBody           = workkit.NodeChangedBody
	OpenForeignChildrenError  = workkit.OpenForeignChildrenError
	P0Write                   = workkit.P0Write
	ParentStatusConflict      = workkit.ParentStatusConflict
	ParentStatusConflictBody  = workkit.ParentStatusConflictBody
	ParentStatusConflictIssue = workkit.ParentStatusConflictIssue
	PatchReopenDecision       = workkit.PatchReopenDecision
	ProjectControllerInput    = workkit.ProjectControllerInput
	PutLegionFenceInput       = workkit.PutLegionFenceInput
	RankInput                 = workkit.RankInput
	RepoScan                  = workkit.RepoScan
	RequirementHasChecksBody  = workkit.RequirementHasChecksBody
	RosterCache               = workkit.RosterCache
	RouteAndClaim             = workkit.RouteAndClaim
	RouteRoster               = workkit.RouteRoster
	RuleCaller                = workkit.RuleCaller
	RuleIssue                 = workkit.RuleIssue
	RunReportRead             = workkit.RunReportRead
	RunReportTarget           = workkit.RunReportTarget
	StatusChange              = workkit.StatusChange
	StatusChangeConflict      = workkit.StatusChangeConflict
	StatusChangeOptions       = workkit.StatusChangeOptions
	StatusChangeRead          = workkit.StatusChangeRead
	StatusChangeRefusal       = workkit.StatusChangeRefusal
	StatusChangeStep          = workkit.StatusChangeStep
	TaskDecision              = workkit.TaskDecision
	UpdateIssueInput          = workkit.UpdateIssueInput
	keptIssueSight            = workkit.KeptIssueSight
	rosterFetch               = workkit.RosterFetch
	rosterStorage             = workkit.RosterStorage
	sightQuestion             = workkit.SightQuestion
	staleEpochAnsweredKey     = workkit.StaleEpochAnsweredKey
	storedRosterRead          = workkit.StoredRosterRead
)

const (
	BlockedByMember               = workkit.BlockedByMember
	CheckDefectNoticeKeyPrefix    = workkit.CheckDefectNoticeKeyPrefix
	CloseRecordColumns            = workkit.CloseRecordColumns
	ClosedLabelRemoval            = workkit.ClosedLabelRemoval
	ClosedOther                   = workkit.ClosedOther
	ClosedSidecar                 = workkit.ClosedSidecar
	ClosedStatus                  = workkit.ClosedStatus
	ControllerPublicationRefusal  = workkit.ControllerPublicationRefusal
	ControllerRoleName            = workkit.ControllerRoleName
	ControllerStatusSessionSelect = workkit.ControllerStatusSessionSelect
	GroupDone                     = workkit.GroupDone
	HiddenAncestor                = workkit.HiddenAncestor
	HiddenLinkHolder              = workkit.HiddenLinkHolder
	IssueComponentsJoin           = workkit.IssueComponentsJoin
	IssueComponentsMemberArrays   = workkit.IssueComponentsMemberArrays
	IssueComponentsModelJoin      = workkit.IssueComponentsModelJoin
	IssueCreateNeitherScopeText   = workkit.IssueCreateNeitherScopeText
	IssueDesignGatesStatement     = workkit.IssueDesignGatesStatement
	IssueListProjectsFilter       = workkit.IssueListProjectsFilter
	OptionIncludeChildren         = workkit.OptionIncludeChildren
	ParentNotFoundText            = workkit.ParentNotFoundText
	RelationDescendant            = workkit.RelationDescendant
	RelationParent                = workkit.RelationParent
	ReopenAsController            = workkit.ReopenAsController
	ReopenUndoKept                = workkit.ReopenUndoKept
	RepoLabelPrefix               = workkit.RepoLabelPrefix
	ReportDaemonRefusal           = workkit.ReportDaemonRefusal
	RouteRosterQuery              = workkit.RouteRosterQuery
	RouteRosterSilenceTTL         = workkit.RouteRosterSilenceTTL
	RouteRosterTTL                = workkit.RouteRosterTTL
	RouteRosterTimeout            = workkit.RouteRosterTimeout
	SpecWriterArchitectRole       = workkit.SpecWriterArchitectRole
	TesterVerdictNotice           = workkit.TesterVerdictNotice
	keptRefusalText               = workkit.KeptRefusalText
	legionFenceRaiseMessage       = workkit.LegionFenceRaiseMessage
	raiseOutcomeInput             = workkit.RaiseOutcomeInput
	raiseOutcomeRefused           = workkit.RaiseOutcomeRefused
	reopenNoCheck                 = workkit.ReopenNoCheck
	reportSessionRefusal          = workkit.ReportSessionRefusal
	routeRosterStateQuery         = workkit.RouteRosterStateQuery
	routeRosterStoreTimeout       = workkit.RouteRosterStoreTimeout
	storeRouteRosterQuery         = workkit.StoreRouteRosterQuery
)

var (
	ErrReportSession            = workkit.ErrReportSession
	ErrReportStale              = workkit.ErrReportStale
	HolderRefusals              = workkit.HolderRefusals
	IssueComponentsTerms        = workkit.IssueComponentsTerms
	IssueComponentsWalk         = workkit.IssueComponentsWalk
	IssueKeyInText              = workkit.IssueKeyInText
	LabelsInvalidRefusal        = workkit.LabelsInvalidRefusal
	LegionManagedStatusOfRowSQL = workkit.LegionManagedStatusOfRowSQL
	LegionManagedStatusSQL      = workkit.LegionManagedStatusSQL
	ParentDepthCapSQL           = workkit.ParentDepthCapSQL
	ParentStatusRuleActor       = workkit.ParentStatusRuleActor
	RunReportNoSessionRefusal   = workkit.RunReportNoSessionRefusal
	waitedIssueNotFound         = workkit.WaitedIssueNotFound
)

func AdmitIssueClose(ctx context.Context, q wirekit.Queryer, key string, input workkit.IssueCloseInput, writer workkit.IssueWriter) (*workkit.IssueCloseRequest, error) {
	return workkit.AdmitIssueClose(ctx, q, key, input, writer)
}

func AllowedLogin(ctx context.Context, q wirekit.Queryer, login string) (string, error) {
	return workkit.AllowedLogin(ctx, q, login)
}

func AmbiguousIssueRef(ref string, named []string) error {
	return workkit.AmbiguousIssueRef(ref, named)
}

func AuthorizeTaskWorker(writer workkit.IssueWriter, project string, session string, key *string) error {
	return workkit.AuthorizeTaskWorker(writer, project, session, key)
}

func BelowHiddenIssues(ctx context.Context, q store.Queryer, named string) (map[string]bool, error) {
	return workkit.BelowHiddenIssues(ctx, q, named)
}

func CarriesLegion(labels []string) bool {
	return workkit.CarriesLegion(labels)
}

func CheckIssueRepository(ctx context.Context, q store.Queryer, issueKey string) resultkit.RepositoryAnswer {
	return workkit.CheckIssueRepository(ctx, q, issueKey)
}

func ClaimHolder(actor model.Actor, liveTitle string) string {
	return workkit.ClaimHolder(actor, liveTitle)
}

func CloseChildReason(issue string, children []workkit.CloseReasonDetail, sees func(string) bool) (string, []string) {
	return workkit.CloseChildReason(issue, children, sees)
}

func CloseDefectReason(issue string, defects []workkit.CloseReasonDetail, sees func(string) bool) (string, []string) {
	return workkit.CloseDefectReason(issue, defects, sees)
}

func CloseRevisionStaleReason(before model.Issue, expected int64) string {
	return workkit.CloseRevisionStaleReason(before, expected)
}

func CloseSight(ctx context.Context) func(string) bool {
	return workkit.CloseSight(ctx)
}

func ClosesAsItsPerson(human bool, caller model.Actor) bool {
	return workkit.ClosesAsItsPerson(human, caller)
}

func CollectDefectsAsOwner(ctx context.Context, q wirekit.Queryer, sql string, args ...any) ([]workkit.CloseReasonDetail, error) {
	return workkit.CollectDefectsAsOwner(ctx, q, sql, args...)
}

func CommentMarkKind(input wirekit.CommentInput) docs.MarkKind {
	return workkit.CommentMarkKind(input)
}

func ControllerRole(ctx context.Context, q wirekit.Queryer, writer workkit.IssueWriter, project string) (string, error) {
	return workkit.ControllerRole(ctx, q, writer, project)
}

func ControllerSessions(r *http.Request, input workkit.ProjectControllerInput) (*string, *string, string) {
	return workkit.ControllerSessions(r, input)
}

func DaemonWriteProject(actor model.Actor) (string, bool) {
	return workkit.DaemonWriteProject(actor)
}

func DecodeIssueWaits(members workkit.IssueDependencyMembers, body []byte) (workkit.IssueWaitsInput, error) {
	return workkit.DecodeIssueWaits(members, body)
}

func DependencySight(ctx context.Context, caller sightkit.ProjectTie) (func(workkit.DependencyKey) bool, error) {
	return workkit.DependencySight(ctx, caller)
}

func FenceRefusal(ctx context.Context) error {
	return workkit.FenceRefusal(ctx)
}

func FirstDependencyFault(members workkit.IssueDependencyMembers, body []byte, decodeErr error) error {
	return workkit.FirstDependencyFault(members, body, decodeErr)
}

func GatedStepsWithout(steps []string) []string {
	return workkit.GatedStepsWithout(steps)
}

func IsPriorityZero(priority *int) bool {
	return workkit.IsPriorityZero(priority)
}

func IsWriteID(value string) bool {
	return workkit.IsWriteID(value)
}

func IssueChainSQL(start string) string {
	return workkit.IssueChainSQL(start)
}

func IssueCloserRefuses(caller workkit.RuleCaller, key string) bool {
	return workkit.IssueCloserRefuses(caller, key)
}

func IssueCreateScopeRefusal(message string) *apicode.Refused {
	return workkit.IssueCreateScopeRefusal(message)
}

func IssueDaemonText(record string, key string) string {
	return workkit.IssueDaemonText(record, key)
}

func IssuesVisibleTo(ctx context.Context, q wirekit.Queryer, caller sightkit.ProjectTie, keys []string) (map[string]bool, error) {
	return workkit.IssuesVisibleTo(ctx, q, caller, keys)
}

func JudgeClaim(state string, lastSeenMilli int64, now time.Time) workkit.ClaimTakeability {
	return workkit.JudgeClaim(state, lastSeenMilli, now)
}

func KeepFenceRefusal(ctx context.Context, refused *legion.StaleEpochError) {
	workkit.KeepFenceRefusal(ctx, refused)
}

func LabelFilter(values []string) (labelfold.Picks, error) {
	return workkit.LabelFilter(values)
}

func LegionDaemonSessionOf(key string) string {
	return workkit.LegionDaemonSessionOf(key)
}

func LegionManagedStatus(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	return workkit.LegionManagedStatus(ctx, tx, key)
}

func LegionManagedStatusBy(ctx context.Context, tx pgx.Tx, walk string, key string) (bool, error) {
	return workkit.LegionManagedStatusBy(ctx, tx, walk, key)
}

func LockProjectP0ControllerMatch(ctx context.Context, q wirekit.Queryer, project string, session string) (bool, error) {
	return workkit.LockProjectP0ControllerMatch(ctx, q, project, session)
}

func NormalizeLabels(values []string, limit workkit.LabelLimit) ([]string, error) {
	return workkit.NormalizeLabels(values, limit)
}

func OwnDaemonCaller(caller model.Actor, daemon string) bool {
	return workkit.OwnDaemonCaller(caller, daemon)
}

func ParentSeen(ctx context.Context, parent *string) bool {
	return workkit.ParentSeen(ctx, parent)
}

func ParseIssueRepo(raw json.RawMessage, member string, code apicode.Code) (*string, bool, error) {
	return workkit.ParseIssueRepo(raw, member, code)
}

func ParseRepeatedIssueFilter(values []string) []string {
	return workkit.ParseRepeatedIssueFilter(values)
}

func PersonOrStatusRepair(writer workkit.IssueWriter) bool {
	return workkit.PersonOrStatusRepair(writer)
}

func PlanRecord(plan workflowstore.Plan) model.PlanRecord {
	return workkit.PlanRecord(plan)
}

func ProjectControllerMatches(ctx context.Context, q wirekit.Queryer, writer workkit.IssueWriter, project string, statement string) (bool, error) {
	return workkit.ProjectControllerMatches(ctx, q, writer, project, statement)
}

func ProjectKeptPlan(ctx context.Context, q store.Queryer, body []byte) ([]byte, error) {
	return workkit.ProjectKeptPlan(ctx, q, body)
}

func ProjectStatusControllerMatches(ctx context.Context, q wirekit.Queryer, writer workkit.IssueWriter, project string) (bool, error) {
	return workkit.ProjectStatusControllerMatches(ctx, q, writer, project)
}

func ProvenFoldActor(writer workkit.IssueWriter) bool {
	return workkit.ProvenFoldActor(writer)
}

func ReadChildStatusScope(ctx context.Context, q wirekit.Queryer, key string, parent *string, labels *[]string, session string, provenSessions bool) (workkit.ChildStatusScope, error) {
	return workkit.ReadChildStatusScope(ctx, q, key, parent, labels, session, provenSessions)
}

func ReadCommittedCloseMark(ctx context.Context, q wirekit.Queryer, key string) (model.IssueCloseMark, int64, error) {
	return workkit.ReadCommittedCloseMark(ctx, q, key)
}

func ReadDependencyKeys(ctx context.Context, q wirekit.Queryer, keys []string) ([]workkit.DependencyKey, error) {
	return workkit.ReadDependencyKeys(ctx, q, keys)
}

func ReadFinishedTaskWindow(ctx context.Context, q store.Queryer, viewer model.Viewer, project string, asOf time.Time) ([]workkit.FinishedTask, error) {
	return workkit.ReadFinishedTaskWindow(ctx, q, viewer, project, asOf)
}

func ReaderCloseRecord(ctx context.Context, q wirekit.Queryer, record workkit.IssueCloseRecord) (workkit.IssueCloseRecord, error) {
	return workkit.ReaderCloseRecord(ctx, q, record)
}

func RedactVisiblePlanReferences(ctx context.Context, q store.Queryer, tasks []*workflowstore.PlanTask) (bool, error) {
	return workkit.RedactVisiblePlanReferences(ctx, q, tasks)
}

func RefuseIssueCreateWithoutScope(on bool, writer workkit.IssueWriter, project string, gated bool, outage bool, granted bool) error {
	return workkit.RefuseIssueCreateWithoutScope(on, writer, project, gated, outage, granted)
}

func RequireChildReopenController(matches bool, err error) error {
	return workkit.RequireChildReopenController(matches, err)
}

func RequireCreateProject(ctx context.Context, q wirekit.Queryer, caller workkit.IssueWriter, project string) error {
	return workkit.RequireCreateProject(ctx, q, caller, project)
}

func RequireTaskPlanSelection(ctx context.Context, q wirekit.Queryer, writer workkit.IssueWriter, issue string, project string, planAttempt string, architectSession string) error {
	return workkit.RequireTaskPlanSelection(ctx, q, writer, issue, project, planAttempt, architectSession)
}

func RequireTaskPlanVersion(ctx context.Context, q wirekit.Queryer, writer workkit.IssueWriter, issue string, project string, planAttempt string, architectSession string, tasks []workflowstore.PlanTask) error {
	return workkit.RequireTaskPlanVersion(ctx, q, writer, issue, project, planAttempt, architectSession, tasks)
}

func RetainedCheckDefects(ctx context.Context, q wirekit.Queryer, issue string, named []string, includeRetracted bool) ([]workkit.CloseReasonDetail, error) {
	return workkit.RetainedCheckDefects(ctx, q, issue, named, includeRetracted)
}

func RouteRosterOrUnknown(ctx context.Context, roster workkit.RouteRoster, err error) workkit.RouteRoster {
	return workkit.RouteRosterOrUnknown(ctx, roster, err)
}

func RunReportTargetNaming(r *http.Request, receipt string) (workkit.RunReportTarget, error) {
	return workkit.RunReportTargetNaming(r, receipt)
}

func RunReportTargetOf(r *http.Request) (workkit.RunReportTarget, error) {
	return workkit.RunReportTargetOf(r)
}

func RunReportUUID(name string, value string) (string, error) {
	return workkit.RunReportUUID(name, value)
}

func ScanCloseRecord(row pgx.Row) (workkit.IssueCloseRecord, error) {
	return workkit.ScanCloseRecord(row)
}

func ScanIssueDesignGates(rows pgx.Rows) ([]workkit.IssueDesignGate, error) {
	return workkit.ScanIssueDesignGates(rows)
}

func SideQuestionWriter(ctx context.Context, q wirekit.Queryer, id string, viewer model.Viewer) (string, bool, error) {
	return workkit.SideQuestionWriter(ctx, q, id, viewer)
}

func StatusGroup(status string) workkit.Group {
	return workkit.StatusGroup(status)
}

func StatusWriteRefusal(reason string) error {
	return workkit.StatusWriteRefusal(reason)
}

func StringPointersEqual(left *string, right *string) bool {
	return workkit.StringPointersEqual(left, right)
}

func TaskSourceScope(ctx context.Context, q wirekit.Queryer, writer workkit.IssueWriter, issue string) error {
	return workkit.TaskSourceScope(ctx, q, writer, issue)
}

func VisibleBlockers(ctx context.Context, q wirekit.Queryer, caller sightkit.ProjectTie, keys []string) ([]string, error) {
	return workkit.VisibleBlockers(ctx, q, caller, keys)
}

func VisibleCharacter(character rune) bool {
	return workkit.VisibleCharacter(character)
}

func WarnRoutesUnknown(ctx context.Context, err error) {
	workkit.WarnRoutesUnknown(ctx, err)
}

func WithStaleEpochAnswered(ctx context.Context) (context.Context, *atomic.Bool) {
	return workkit.WithStaleEpochAnswered(ctx)
}

func WithholdPriorities(ctx context.Context, advances *[]model.IssueAdvance, revision *int64) {
	workkit.WithholdPriorities(ctx, advances, revision)
}

func WorkflowPeopleSession(caller model.Actor) string {
	return workkit.WorkflowPeopleSession(caller)
}

func answersIssue(shape wirekit.RouteShape) bool {
	return workkit.AnswersIssue(shape)
}

func architectSelectsUntakenPlan(ctx context.Context, q wirekit.Queryer, writer workkit.IssueWriter, issue string, project string) (bool, error) {
	return workkit.ArchitectSelectsUntakenPlan(ctx, q, writer, issue, project)
}

func buildRouteRoster(listed []envoy.Session) workkit.RouteRoster {
	return workkit.BuildRouteRoster(listed)
}

func controllerClears(r *http.Request, input workkit.ProjectControllerInput) bool {
	return workkit.ControllerClears(r, input)
}

func hiddenHolder(viewer model.Viewer, holder model.Actor) model.Actor {
	return workkit.HiddenHolder(viewer, holder)
}

func issueCloserAdmits(person bool, writer workkit.IssueWriter, project string) bool {
	return workkit.IssueCloserAdmits(person, writer, project)
}

func readKeptRefusalDetails(body []byte, kept refusalform.Form) (workkit.KeptRefusalDetails, error) {
	return workkit.ReadKeptRefusalDetails(body, kept)
}

func refusesOverIssues(shape wirekit.RouteShape, status int) bool {
	return workkit.RefusesOverIssues(shape, status)
}

func replaceMember(object []byte, name string, rewrite func([]byte) ([]byte, error)) ([]byte, error) {
	return workkit.ReplaceMember(object, name, rewrite)
}

func rewriteKeptIssues(body []byte, rewrite func([]byte) ([]byte, error)) ([]byte, error) {
	return workkit.RewriteKeptIssues(body, rewrite)
}

func staleAtOwnEpoch(r *http.Request, stale *legion.StaleEpochError) bool {
	return workkit.StaleAtOwnEpoch(r, stale)
}

func staleTransactionMessage(stale error) string {
	return workkit.StaleTransactionMessage(stale)
}

func storedRosterFailure(reason string, retryAfter string) workkit.RouteRoster {
	return workkit.StoredRosterFailure(reason, retryAfter)
}

func withoutIssuePriorities(issue []byte) ([]byte, error) {
	return workkit.WithoutIssuePriorities(issue)
}

func withoutReason(body []byte, kept refusalform.Form) ([]byte, error) {
	return workkit.WithoutReason(body, kept)
}

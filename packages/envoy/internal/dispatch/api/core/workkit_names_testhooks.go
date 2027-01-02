//go:build testhooks

package core

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/workkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These names go when their last user names them in core/workkit.
type (
	ClaimAnswerForTest                     = workkit.ClaimAnswerForTest
	ComponentsInputForTest                 = workkit.ComponentsInputForTest
	FinishedTask                           = workkit.FinishedTask
	ForeignChildOpenErrorForTest           = workkit.ForeignChildOpenErrorForTest
	ForeignChildOpenForTest                = workkit.ForeignChildOpenForTest
	GroupForTest                           = workkit.GroupForTest
	IssueCloseActorForTest                 = workkit.IssueCloseActorForTest
	IssueCloseRecordForTest                = workkit.IssueCloseRecordForTest
	IssueDesignGateForTest                 = workkit.IssueDesignGateForTest
	IssueWaitsInputFieldsForTest           = workkit.IssueWaitsInputFieldsForTest
	IssueWriterFieldsForTest               = workkit.IssueWriterFieldsForTest
	ParentStatusConflictBodyForTest        = workkit.ParentStatusConflictBodyForTest
	ParentStatusConflictFieldsForTest      = workkit.ParentStatusConflictFieldsForTest
	ParentStatusConflictForTest            = workkit.ParentStatusConflictForTest
	ParentStatusConflictIssueFieldsForTest = workkit.ParentStatusConflictIssueFieldsForTest
	ParentStatusConflictIssueForTest       = workkit.ParentStatusConflictIssueForTest
	RepoScanForTest                        = workkit.RepoScanForTest
	RosterCacheForTest                     = workkit.RosterCacheForTest
	RosterFetchForTest                     = workkit.RosterFetchForTest
	RouteRosterFieldsForTest               = workkit.RouteRosterFieldsForTest
	RouteRosterForTest                     = workkit.RouteRosterForTest
	RuleCallerFieldsForTest                = workkit.RuleCallerFieldsForTest
	RuleCallerForTest                      = workkit.RuleCallerForTest
	StatusChangeRefusalForTest             = workkit.StatusChangeRefusalForTest
	TreeArchitect                          = workkit.TreeArchitect
	UpdateIssueInputForTest                = workkit.UpdateIssueInputForTest
)

const (
	BlockedByMemberForTest         = workkit.BlockedByMemberForTest
	CloseOutcomeClosedForTest      = workkit.CloseOutcomeClosedForTest
	CloseOutcomeRefusedForTest     = workkit.CloseOutcomeRefusedForTest
	ControllerP0SessionSelect      = workkit.ControllerP0SessionSelect
	ControllerRoleNameForTest      = workkit.ControllerRoleNameForTest
	GroupDoneForTest               = workkit.GroupDoneForTest
	GroupInWorkForTest             = workkit.GroupInWorkForTest
	GroupNotStartedForTest         = workkit.GroupNotStartedForTest
	KeptRefusalTextForTest         = workkit.KeptRefusalTextForTest
	OptionIncludeChildrenForTest   = workkit.OptionIncludeChildrenForTest
	RaiseOutcomeInputForTest       = workkit.RaiseOutcomeInputForTest
	RaiseOutcomeRefusedForTest     = workkit.RaiseOutcomeRefusedForTest
	RelationParentForTest          = workkit.RelationParentForTest
	ReportSessionRefusalForTest    = workkit.ReportSessionRefusalForTest
	RouteRosterQueryForTest        = workkit.RouteRosterQueryForTest
	RouteRosterStateQueryForTest   = workkit.RouteRosterStateQueryForTest
	RouteRosterStoreTimeoutForTest = workkit.RouteRosterStoreTimeoutForTest
	RouteRosterTimeoutForTest      = workkit.RouteRosterTimeoutForTest
	StoreRouteRosterQueryForTest   = workkit.StoreRouteRosterQueryForTest
)

var (
	BuildRouteRosterForTest                = workkit.BuildRouteRosterForTest
	CarriesLegionForTest                   = workkit.CarriesLegionForTest
	ErrListenerSilenceForTest              = workkit.ErrListenerSilenceForTest
	ErrReportStaleForTest                  = workkit.ErrReportStaleForTest
	LegionDaemonSessionOfForTest           = workkit.LegionDaemonSessionOfForTest
	LegionManagedStatusForTest             = workkit.LegionManagedStatusForTest
	LegionManagedStatusSQLForTest          = workkit.LegionManagedStatusSQLForTest
	ParentDepthCapSQLForTest               = workkit.ParentDepthCapSQLForTest
	ParentStatusConflictBodyForTest2       = workkit.ParentStatusConflictBodyForTest2
	ParentStatusRuleActorForTest           = workkit.ParentStatusRuleActorForTest
	ParseIssueRepoForTest                  = workkit.ParseIssueRepoForTest
	RepoScanResolveForTest                 = workkit.RepoScanResolveForTest
	RepoScanTargetsForTest                 = workkit.RepoScanTargetsForTest
	RosterCacheKeepForTest                 = workkit.RosterCacheKeepForTest
	RosterCacheRememberForTest             = workkit.RosterCacheRememberForTest
	RouteRosterBlockingClaimHoldersForTest = workkit.RouteRosterBlockingClaimHoldersForTest
	RouteRosterClaimLivenessForTest        = workkit.RouteRosterClaimLivenessForTest
	RouteRosterJudgeForTest                = workkit.RouteRosterJudgeForTest
	RouteRosterReachForTest                = workkit.RouteRosterReachForTest
	RouteRosterStateForTest                = workkit.RouteRosterStateForTest
	RuleCallerWithViewerForTest            = workkit.RuleCallerWithViewerForTest
	StatusGroupForTest                     = workkit.StatusGroupForTest
	StringPointersEqualForTest             = workkit.StringPointersEqualForTest
)

func IssueWaitsInputTargetsForTest(v *workkit.IssueWaitsInput) []string {
	return workkit.IssueWaitsInputTargetsForTest(v)
}

func NewIssueWaitsInputForTest(f workkit.IssueWaitsInputFieldsForTest) *workkit.IssueWaitsInput {
	return workkit.NewIssueWaitsInputForTest(f)
}

func NewIssueWriterForTest(f workkit.IssueWriterFieldsForTest) *workkit.IssueWriter {
	return workkit.NewIssueWriterForTest(f)
}

func NewParentStatusConflictForTest(f workkit.ParentStatusConflictFieldsForTest) *workkit.ParentStatusConflict {
	return workkit.NewParentStatusConflictForTest(f)
}

func NewParentStatusConflictIssueForTest(f workkit.ParentStatusConflictIssueFieldsForTest) *workkit.ParentStatusConflictIssue {
	return workkit.NewParentStatusConflictIssueForTest(f)
}

func NewRouteRosterForTest(f workkit.RouteRosterFieldsForTest) *workkit.RouteRoster {
	return workkit.NewRouteRosterForTest(f)
}

func NewRuleCallerForTest(f workkit.RuleCallerFieldsForTest) *workkit.RuleCaller {
	return workkit.NewRuleCallerForTest(f)
}

func ReadTreeArchitects(ctx context.Context, q wirekit.Queryer, issue string) ([]workkit.TreeArchitect, error) {
	return workkit.ReadTreeArchitects(ctx, q, issue)
}

func RosterCacheBuiltForTest(v *workkit.RosterCache) *workkit.RouteRoster {
	return workkit.RosterCacheBuiltForTest(v)
}

func RosterCacheFetchForTest(v *workkit.RosterCache) *workkit.RosterFetch {
	return workkit.RosterCacheFetchForTest(v)
}

func RosterCacheFetchedForTest(v *workkit.RosterCache) *workkit.RouteRoster {
	return workkit.RosterCacheFetchedForTest(v)
}

func RosterCacheForgetForTest(v *workkit.RosterCache) {
	workkit.RosterCacheForgetForTest(v)
}

func RosterCacheMuForTest(v *workkit.RosterCache) *sync.Mutex {
	return workkit.RosterCacheMuForTest(v)
}

func RosterCacheSetTookForTest(v *workkit.RosterCache, took time.Duration) {
	workkit.RosterCacheSetTookForTest(v, took)
}

func RosterCacheSilenceTTLForTest(v *workkit.RosterCache) *time.Duration {
	return workkit.RosterCacheSilenceTTLForTest(v)
}

func RosterCacheStorageForTest(v *workkit.RosterCache) (*workkit.RosterStorage, *workkit.RosterStorage) {
	return workkit.RosterCacheStorageForTest(v)
}

func RosterCacheTimeoutForTest(v *workkit.RosterCache) *time.Duration {
	return workkit.RosterCacheTimeoutForTest(v)
}

func RosterCacheTtlForTest(v *workkit.RosterCache) *time.Duration {
	return workkit.RosterCacheTtlForTest(v)
}

func RosterFetchAheadForTest(v *workkit.RosterFetch) time.Time {
	return workkit.RosterFetchAheadForTest(v)
}

func RosterFetchRosterForTest(v *workkit.RosterFetch) workkit.RouteRoster {
	return workkit.RosterFetchRosterForTest(v)
}

func RosterFetchStoredForTest(v *workkit.RosterFetch) <-chan struct{} {
	return workkit.RosterFetchStoredForTest(v)
}

func RosterStorageRosterForTest(v *workkit.RosterStorage) workkit.RouteRoster {
	return workkit.RosterStorageRosterForTest(v)
}

func RosterStorageStoredForTest(v *workkit.RosterStorage) <-chan struct{} {
	return workkit.RosterStorageStoredForTest(v)
}

func RouteRosterAnsweredForTest(v *workkit.RouteRoster) bool {
	return workkit.RouteRosterAnsweredForTest(v)
}

func RouteRosterAnsweredOfForTest(v workkit.RouteRoster) bool {
	return workkit.RouteRosterAnsweredOfForTest(v)
}

func RouteRosterErrForTest(v *workkit.RouteRoster) error {
	return workkit.RouteRosterErrForTest(v)
}

func RouteRosterReasonForTest(v *workkit.RouteRoster) string {
	return workkit.RouteRosterReasonForTest(v)
}

func RouteRosterSentAtForTest(v workkit.RouteRoster, sent time.Time) workkit.RouteRoster {
	return workkit.RouteRosterSentAtForTest(v, sent)
}

func RouteRosterSentForTest(v workkit.RouteRoster) time.Time {
	return workkit.RouteRosterSentForTest(v)
}

func RouteRosterSessionsForTest(v *workkit.RouteRoster) []envoy.Session {
	return workkit.RouteRosterSessionsForTest(v)
}

func RuleCallerCredentialForTest(v *workkit.RuleCaller) *model.Credential {
	return workkit.RuleCallerCredentialForTest(v)
}

func RuleCallerSessionForTest(v *workkit.RuleCaller) string {
	return workkit.RuleCallerSessionForTest(v)
}

func RuleCallerViewerForTest(v *workkit.RuleCaller) model.Viewer {
	return workkit.RuleCallerViewerForTest(v)
}

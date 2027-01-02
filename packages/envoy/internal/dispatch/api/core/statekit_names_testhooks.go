//go:build testhooks

package core

import (
	"context"
	"sync"
	"time"

	semaphore "golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/statekit"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// These names go when their last user names them in core/statekit.
type (
	CheckStatesHooksFieldsForTest      = statekit.CheckStatesHooksFieldsForTest
	CheckStatesHooksForTest            = statekit.CheckStatesHooksForTest
	CheckStatesScheduleFieldsForTest   = statekit.CheckStatesScheduleFieldsForTest
	GitHubSnippetFiles                 = statekit.GitHubSnippetFiles
	MeaningConnStateFieldsForTest      = statekit.MeaningConnStateFieldsForTest
	MeaningFilteredBudgetFieldsForTest = statekit.MeaningFilteredBudgetFieldsForTest
	MeaningFilteredEvent               = statekit.MeaningFilteredEvent
	MeaningItemSeen                    = statekit.MeaningItemSeen
	MeaningSettingFieldsForTest        = statekit.MeaningSettingFieldsForTest
	PrioritySide                       = statekit.PrioritySide
	PrioritySideForTest                = statekit.PrioritySideForTest
	RelatedMeaningSlotFieldsForTest    = statekit.RelatedMeaningSlotFieldsForTest
)

const (
	DefaultStreamHeartbeatForTest        = statekit.DefaultStreamHeartbeatForTest
	LiveSocketPatternForTest             = statekit.LiveSocketPatternForTest
	PrioritySideDropForTest              = statekit.PrioritySideDropForTest
	PrioritySideKeepForTest              = statekit.PrioritySideKeepForTest
	PrioritySideOfStatisticsForTest      = statekit.PrioritySideOfStatisticsForTest
	ResultsComputationConcurrencyForTest = statekit.ResultsComputationConcurrencyForTest
)

var (
	GitHubCommitRefForTest        = statekit.GitHubCommitRefForTest
	GitHubSnippetFilesInitForTest = statekit.GitHubSnippetFilesInitForTest
)

func CheckStatesHooksAfterComputeForTest(v *statekit.CheckStatesHooks) *func(string) {
	return statekit.CheckStatesHooksAfterComputeForTest(v)
}

func CheckStatesHooksAfterMarksForTest(v *statekit.CheckStatesHooks) *func(string) {
	return statekit.CheckStatesHooksAfterMarksForTest(v)
}

func CheckStatesHooksAfterPartForTest(v *statekit.CheckStatesHooks) *func(string) {
	return statekit.CheckStatesHooksAfterPartForTest(v)
}

func CheckStatesHooksWaitingForTest(v *statekit.CheckStatesHooks) *func(time.Time, bool) {
	return statekit.CheckStatesHooksWaitingForTest(v)
}

func CheckStatesScheduleMinGapForTest(v *statekit.CheckStatesSchedule) time.Duration {
	return statekit.CheckStatesScheduleMinGapForTest(v)
}

func CheckStatesSchedulePartForTest(v *statekit.CheckStatesSchedule) *int {
	return statekit.CheckStatesSchedulePartForTest(v)
}

func CheckStatesScheduleRetryForTest(v *statekit.CheckStatesSchedule) *time.Duration {
	return statekit.CheckStatesScheduleRetryForTest(v)
}

func CheckStatesScheduleRoundsForTest(v *statekit.CheckStatesSchedule) *int {
	return statekit.CheckStatesScheduleRoundsForTest(v)
}

func GitHubSnippetFilesBranchesForTest(v *statekit.GitHubSnippetFiles) map[string]statekit.GitHubSnippetBranch {
	return statekit.GitHubSnippetFilesBranchesForTest(v)
}

func GitHubSnippetFilesFilesForTest(v *statekit.GitHubSnippetFiles) *bytelru.Cache[string, string] {
	return statekit.GitHubSnippetFilesFilesForTest(v)
}

func GitHubSnippetFilesGenerationsForTest(v *statekit.GitHubSnippetFiles) map[string]int64 {
	return statekit.GitHubSnippetFilesGenerationsForTest(v)
}

func GitHubSnippetFilesMuForTest(v *statekit.GitHubSnippetFiles) *sync.Mutex {
	return statekit.GitHubSnippetFilesMuForTest(v)
}

func GitHubSnippetFilesNowForTest(v *statekit.GitHubSnippetFiles) *func() time.Time {
	return statekit.GitHubSnippetFilesNowForTest(v)
}

func GitHubSnippetFilesUndrawableForTest(v *statekit.GitHubSnippetFiles) *bytelru.Cache[string, string] {
	return statekit.GitHubSnippetFilesUndrawableForTest(v)
}

func MeaningFilteredBudgetAllowanceForTest(v *statekit.MeaningFilteredBudget) *time.Duration {
	return statekit.MeaningFilteredBudgetAllowanceForTest(v)
}

func MeaningFilteredBudgetExactWindowsForTest(v *statekit.MeaningFilteredBudget) *int64 {
	return statekit.MeaningFilteredBudgetExactWindowsForTest(v)
}

func MeaningFilteredBudgetPassFractionForTest(v *statekit.MeaningFilteredBudget) *float64 {
	return statekit.MeaningFilteredBudgetPassFractionForTest(v)
}

func MeaningFilteredBudgetPassRowsForTest(v *statekit.MeaningFilteredBudget) *int64 {
	return statekit.MeaningFilteredBudgetPassRowsForTest(v)
}

func MeaningFilteredEventGraphForTest(v *statekit.MeaningFilteredEvent) string {
	return statekit.MeaningFilteredEventGraphForTest(v)
}

func MeaningFilteredEventOutcomeForTest(v *statekit.MeaningFilteredEvent) statekit.MeaningFilteredOutcome {
	return statekit.MeaningFilteredEventOutcomeForTest(v)
}

func MeaningFilteredEventPathForTest(v *statekit.MeaningFilteredEvent) statekit.MeaningFilteredPath {
	return statekit.MeaningFilteredEventPathForTest(v)
}

func MeaningFilteredEventPreparationForTest(v *statekit.MeaningFilteredEvent) time.Duration {
	return statekit.MeaningFilteredEventPreparationForTest(v)
}

func MeaningFilteredEventProjectForTest(v *statekit.MeaningFilteredEvent) string {
	return statekit.MeaningFilteredEventProjectForTest(v)
}

func MeaningFilteredEventStartedForTest(v *statekit.MeaningFilteredEvent) bool {
	return statekit.MeaningFilteredEventStartedForTest(v)
}

func MeaningItemSeenColdForTest(v *statekit.MeaningItemSeen) bool {
	return statekit.MeaningItemSeenColdForTest(v)
}

func MeaningItemSeenConnForTest(v *statekit.MeaningItemSeen) int {
	return statekit.MeaningItemSeenConnForTest(v)
}

func MeaningItemSeenFilteredForTest(v *statekit.MeaningItemSeen) statekit.MeaningFilteredPath {
	return statekit.MeaningItemSeenFilteredForTest(v)
}

func MeaningItemSeenGraphForTest(v *statekit.MeaningItemSeen) string {
	return statekit.MeaningItemSeenGraphForTest(v)
}

func MeaningItemSeenKindForTest(v *statekit.MeaningItemSeen) statekit.MeaningItemKind {
	return statekit.MeaningItemSeenKindForTest(v)
}

func MeaningItemSeenProjectsForTest(v *statekit.MeaningItemSeen) []string {
	return statekit.MeaningItemSeenProjectsForTest(v)
}

func MeaningItemSeenRoleForTest(v *statekit.MeaningItemSeen) statekit.MeaningRole {
	return statekit.MeaningItemSeenRoleForTest(v)
}

func MeaningItemSeenShareForTest(v *statekit.MeaningItemSeen) time.Duration {
	return statekit.MeaningItemSeenShareForTest(v)
}

func MeaningSlotsRelatedWorkForTest(v *statekit.MeaningSlots) *semaphore.Weighted {
	return statekit.MeaningSlotsRelatedWorkForTest(v)
}

func MeaningSlotsRelatedWorkOfForTest(v statekit.MeaningSlots) *semaphore.Weighted {
	return statekit.MeaningSlotsRelatedWorkOfForTest(v)
}

func MeaningSlotsSharedForTest(v *statekit.MeaningSlots) *semaphore.Weighted {
	return statekit.MeaningSlotsSharedForTest(v)
}

func MeaningSlotsSharedOfForTest(v statekit.MeaningSlots) *semaphore.Weighted {
	return statekit.MeaningSlotsSharedOfForTest(v)
}

func NewCheckStatesHooksForTest(f statekit.CheckStatesHooksFieldsForTest) *statekit.CheckStatesHooks {
	return statekit.NewCheckStatesHooksForTest(f)
}

func NewCheckStatesScheduleForTest(f statekit.CheckStatesScheduleFieldsForTest) *statekit.CheckStatesSchedule {
	return statekit.NewCheckStatesScheduleForTest(f)
}

func NewMeaningFilteredBudgetForTest(f statekit.MeaningFilteredBudgetFieldsForTest) *statekit.MeaningFilteredBudget {
	return statekit.NewMeaningFilteredBudgetForTest(f)
}

func NewMeaningSettingForTest(f statekit.MeaningSettingFieldsForTest) *statekit.MeaningSetting {
	return statekit.NewMeaningSettingForTest(f)
}

func RefuseUndeclaredMembers(value any, body []byte) error {
	return statekit.RefuseUndeclaredMembers(value, body)
}

func WithRestoredAsks(ctx context.Context, restored *[]string) context.Context {
	return statekit.WithRestoredAsks(ctx, restored)
}

//go:build testhooks

package core

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ArtifactVersionsStatementForTest = artifactVersionsStatement

var BuildRouteRosterForTest = buildRouteRoster

var CardWaitingForTest = cardWaiting

var CarriesLegionForTest = CarriesLegion

type ClaimAnswerForTest = ClaimAnswer

// CloseDeploySampleForTest is what the read of a close holds of one repository's deploys.
type CloseDeploySampleForTest struct {
	Held, Implicit bool
	Deploys        []model.Deploy
}

func CloseDeploySampleForTestForAPI(reads CloseDeployReads, repo string) CloseDeploySampleForTest {
	read, held := reads[repo]
	return CloseDeploySampleForTest{Held: held, Implicit: read.Implicit, Deploys: read.Before}
}

func CloseDeploysForTest(read *CloseCheckRead, repo string) CloseDeploySampleForTest {
	return CloseDeploySampleForTestForAPI(read.Comparisons.Deploys, repo)
}

// CloseReadOfDeploysForTest is a passing close check read that holds samples by repository, where a
// sample that is not implicit names the program of each of its deploys.
func CloseReadOfDeploysForTest(samples map[string]CloseDeploySampleForTest) *CloseCheckRead {
	deploys := make(CloseDeployReads, len(samples))
	for repo, sample := range samples {
		read := closeDeployRead{Implicit: sample.Implicit, Before: sample.Deploys}
		if !sample.Implicit {
			for _, deploy := range sample.Deploys {
				read.Programs = append(read.Programs, deploy.Program)
			}
		}
		deploys[repo] = read
	}
	return &CloseCheckRead{Comparisons: CloseCheckComparisons{Deploys: deploys}}
}

const ControllerRoleNameForTest = ControllerRoleName

var DeliveryComponentKeyForTest = deliveryComponentKey

func DeliveryIssueComponentsForTest(v *deliveryIssue) []string { return v.components }

var ErrListenerSilenceForTest = errListenerSilence

var EventPayloadJSONForTest = eventPayloadJSON

const GroupDoneForTest = GroupDone

type GroupForTest = group

const GroupInWorkForTest = groupInWork

const GroupNotStartedForTest = groupNotStarted

type HolderLivenessFieldsForTest struct {
	Fetched bool
	Holder  *envoy.Session
}

type IssueCloseActorForTest = issueCloseActor

type IssueCommentFieldsForTest struct {
	Author model.Actor
	Words  func(before model.Issue) string
}

func IssueWaitsInputTargetsForTest(v *IssueWaitsInput) []string { return v.Targets }

type IssueWriteCallFieldsForTest struct {
	AdviceRoute string
	Comment     *IssueComment
	Fields      UpdateIssueInput
	Key         string
	Outliving   context.Context
	Writer      IssueWriter
}

type IssueWriterFieldsForTest struct {
	Actor model.Actor
}

const KeptRefusalTextForTest = keptRefusalText

func KeyedRouteReplayForTest(v *KeyedRoute) KeyedReplay { return v.Replay }

type LegionBoardIssueFieldsForTest struct {
	Key   string
	State legion.IssueState
}

var LegionBoardPopulationCardForTest = (*legionBoardPopulation).card

type LegionBoardPopulationForTest = legionBoardPopulation

var LegionIssueStateOfForTest = legionIssueStateOf

type LogPageForTest[T any] = LogPage[T]

func NewIssueCommentForTest(f IssueCommentFieldsForTest) *IssueComment {
	return &IssueComment{Author: f.Author, Words: f.Words}
}

type NewIssueSettingsForTest = NewIssueSettings

func NewIssueWriteCallForTest(f IssueWriteCallFieldsForTest) *IssueWriteCall {
	return &IssueWriteCall{AdviceRoute: f.AdviceRoute, Comment: f.Comment, Fields: f.Fields, Key: f.Key, Outliving: f.Outliving, Writer: f.Writer}
}

func NewIssueWriterForTest(f IssueWriterFieldsForTest) *IssueWriter {
	return &IssueWriter{Actor: f.Actor}
}

func NewLegionBoardIssueForTest(f LegionBoardIssueFieldsForTest) *legionBoardIssue {
	return &legionBoardIssue{key: f.Key, state: f.State}
}

func NewRecoverableWriteForTest(f RecoverableWriteFieldsForTest) *RecoverableWrite[StatusChangeRecovery] {
	return &RecoverableWrite[StatusChangeRecovery]{Replay: f.Replay}
}

func NewRouteRosterForTest(f RouteRosterFieldsForTest) *RouteRoster {
	return &RouteRoster{Reason: f.Reason}
}

func NewServiceSubjectListForTest(f ServiceSubjectListFieldsForTest) *serviceSubjectList {
	return &serviceSubjectList{entries: f.Entries}
}

func NewStreamOriginsForTest(viewer model.Viewer, seen map[string]bool) *StreamOrigins {
	return &StreamOrigins{viewer: viewer, seen: seen}
}

func PageOfForTest[T any](items []T, query PageQuery) Page[T] { return PageOf[T](items, query) }

var ParentDepthCapSQLForTest = ParentDepthCapSQL

type ParentStatusConflictForTest = ParentStatusConflict

type PersonRuleFieldsForTest struct {
	Forcible bool
	Override bool
}

var QueuedRouteRosterFinishForTest = (*QueuedRouteRoster).Finish

type QueuedRouteRosterForTest = QueuedRouteRoster

func QueuedRouteRosterNowForTest(v *QueuedRouteRoster) time.Time { return v.now }

func QueuedRouteRosterSentForTest(v *QueuedRouteRoster) time.Time { return v.sent }

func QueuedRouteRosterSetNowForTest(v *QueuedRouteRoster, now time.Time) { v.now = now }

var ReadOutageItemForTest = ReadOutageItem

type RecoverableWriteFieldsForTest struct {
	Replay func(http.ResponseWriter, *http.Request, StatusChangeRecovery, []byte)
}

var RecoveryHandleDecodeForTest = RecoveryHandle[StatusChangeRecovery].decode

const RecoveryPointReadForTest = RecoveryPointRead

func RecoveryRouteKeyedForTest(v *RecoveryRoute) *KeyedRoute { return &v.Keyed }

type RepoScanForTest = RepoScan

var RepoScanResolveForTest = (*RepoScan).Resolve

var RepoScanTargetsForTest = (*RepoScan).Targets

func RosterCacheBuiltSentForTest(v *RosterCache) *time.Time { return &v.built.sent }

func RosterCacheFetchedForTest(v *RosterCache) *RouteRoster { return &v.fetched }

func RosterCacheFetchForTest(v *RosterCache) *rosterFetch { return v.fetch }

func RosterCacheForgetForTest(v *RosterCache) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.fetched, v.built.sent = RouteRoster{}, time.Time{}
}

type RosterCacheForTest = RosterCache

var RosterCacheKeepForTest = (*RosterCache).keep

var RosterCacheRememberForTest = (*RosterCache).remember

func RosterCacheSetTookForTest(v *RosterCache, took time.Duration) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.took = took
}

func RosterCacheStorageForTest(v *RosterCache) (storing, pending *rosterStorage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.storing, v.pending
}

func RosterCacheWaitingForTest(v *RosterCache) *atomic.Int32 { return &v.Hooks.waiting }

func RosterFetchAheadForTest(v *rosterFetch) time.Time { return v.ahead }

type RosterFetchForTest = rosterFetch

func RosterFetchRosterForTest(v *rosterFetch) RouteRoster { return v.roster }

func RosterFetchStoredForTest(v *rosterFetch) <-chan struct{} { return v.stored }

func RosterStorageRosterForTest(v *rosterStorage) RouteRoster { return v.roster }

func RosterStorageStoredForTest(v *rosterStorage) <-chan struct{} { return v.stored }

func RouteRosterAnsweredForTest(v *RouteRoster) bool { return v.Answered }

func RouteRosterAnsweredOfForTest(v RouteRoster) bool { return v.Answered }

var RouteRosterBlockingClaimHoldersForTest = RouteRoster.BlockingClaimHolders

var RouteRosterClaimLivenessForTest = RouteRoster.ClaimLiveness

func RouteRosterErrForTest(v *RouteRoster) error { return v.Err }

type RouteRosterFieldsForTest struct {
	Reason string
}

type RouteRosterForTest = RouteRoster

var RouteRosterJudgeForTest = RouteRoster.Judge

var RouteRosterReachForTest = RouteRoster.Reach

func RouteRosterReasonForTest(v *RouteRoster) string { return v.Reason }

func RouteRosterSentAtForTest(v RouteRoster, sent time.Time) RouteRoster {
	v.sent = sent
	return v
}

func RouteRosterSentForTest(v RouteRoster) time.Time { return v.sent }

var RouteRosterStateForTest = RouteRoster.state

const RouteRosterStateQueryForTest = routeRosterStateQuery

const RouteRosterStoreTimeoutForTest = routeRosterStoreTimeout

const RouteRosterTimeoutForTest = RouteRosterTimeout

var ServerSendRouteRosterForTest = (*Server).sendRouteRoster

var ServerStoreRouteRosterForTest = (*Server).storeRouteRoster

var ServesServiceTokenForTest = servesServiceToken

const ServiceListAccessAccountsForTest = serviceListAccessAccounts

type ServiceListForTest = ServiceList

const ServiceListNoneForTest = serviceListNone

const ServiceListProjectRepositoryReadersForTest = serviceListProjectRepositoryReaders

type ServiceSubjectListFieldsForTest struct {
	Entries []ServiceSubject
}

type ServiceSubjectListsForTest = serviceSubjectLists

var SettingsScopeForTest = SettingsScope

type StatusChangeMoveForTest = StatusChangeMove

var StatusGroupForTest = StatusGroup

const StoreRouteRosterQueryForTest = storeRouteRosterQuery

type UpdateIssueInputForTest = UpdateIssueInput

var V2PersonScopeForTest = V2PersonScope

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

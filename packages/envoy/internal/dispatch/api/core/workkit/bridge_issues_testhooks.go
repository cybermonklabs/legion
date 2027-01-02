//go:build testhooks

package workkit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BuildRouteRosterForTest = BuildRouteRoster

var CarriesLegionForTest = CarriesLegion

type ClaimAnswerForTest = ClaimAnswer

const ControllerRoleNameForTest = ControllerRoleName

var ErrListenerSilenceForTest = errListenerSilence

const GroupDoneForTest = GroupDone

type GroupForTest = Group

const GroupInWorkForTest = groupInWork

const GroupNotStartedForTest = groupNotStarted

type IssueCloseActorForTest = issueCloseActor

func IssueWaitsInputTargetsForTest(v *IssueWaitsInput) []string { return v.Targets }

type IssueWriterFieldsForTest struct {
	Actor model.Actor
}

const KeptRefusalTextForTest = KeptRefusalText

func NewIssueWriterForTest(f IssueWriterFieldsForTest) *IssueWriter {
	return &IssueWriter{Actor: f.Actor}
}

func NewRouteRosterForTest(f RouteRosterFieldsForTest) *RouteRoster {
	return &RouteRoster{Reason: f.Reason}
}

var ParentDepthCapSQLForTest = ParentDepthCapSQL

type ParentStatusConflictForTest = ParentStatusConflict

type RepoScanForTest = RepoScan

var RepoScanResolveForTest = (*RepoScan).Resolve

var RepoScanTargetsForTest = (*RepoScan).Targets

func RosterCacheFetchedForTest(v *RosterCache) *RouteRoster { return &v.Fetched }

func RosterCacheFetchForTest(v *RosterCache) *RosterFetch { return v.Fetch }

type RosterCacheForTest = RosterCache

var RosterCacheKeepForTest = (*RosterCache).Keep

var RosterCacheRememberForTest = (*RosterCache).remember

func RosterCacheSetTookForTest(v *RosterCache, took time.Duration) {
	v.Mu.Lock()
	defer v.Mu.Unlock()
	v.Took = took
}

func RosterCacheStorageForTest(v *RosterCache) (storing, pending *RosterStorage) {
	v.Mu.Lock()
	defer v.Mu.Unlock()
	return v.Storing, v.Pending
}

func RosterFetchAheadForTest(v *RosterFetch) time.Time { return v.Ahead }

type RosterFetchForTest = RosterFetch

func RosterFetchRosterForTest(v *RosterFetch) RouteRoster { return v.Roster }

func RosterFetchStoredForTest(v *RosterFetch) <-chan struct{} { return v.Stored }

func RosterStorageRosterForTest(v *RosterStorage) RouteRoster { return v.Roster }

func RosterStorageStoredForTest(v *RosterStorage) <-chan struct{} { return v.Stored }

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
	v.Sent = sent
	return v
}

func RouteRosterSentForTest(v RouteRoster) time.Time { return v.Sent }

var RouteRosterStateForTest = RouteRoster.state

const RouteRosterStateQueryForTest = RouteRosterStateQuery

const RouteRosterStoreTimeoutForTest = RouteRosterStoreTimeout

const RouteRosterTimeoutForTest = RouteRosterTimeout

var StatusGroupForTest = StatusGroup

const StoreRouteRosterQueryForTest = StoreRouteRosterQuery

type UpdateIssueInputForTest = UpdateIssueInput

func RosterCacheForgetForTest(v *RosterCache) {
	v.Mu.Lock()
	defer v.Mu.Unlock()
	v.Fetched, v.Built.Sent = RouteRoster{}, time.Time{}
}

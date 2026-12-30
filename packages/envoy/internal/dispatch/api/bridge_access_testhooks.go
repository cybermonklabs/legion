//go:build testhooks

package api

import (
	"context"

	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AuthSecondsMetricForTest = authSecondsMetric

var BrokerCallsForTest = brokerCalls

func CheckStatesSettlerRunFuncForTest(v *checkStatesSettler) func(ctx context.Context, wake <-chan struct{}) {
	return v.run
}

func DocumentSocketReaderActorForTest(v *documentSocketReader) model.Actor { return v.actor }

type DocumentSocketReaderForTest = documentSocketReader

type DocumentSocketReaderKeyForTest = documentSocketReaderKey

const MeInboxChunkEntriesForTest = meInboxChunkEntries

type MeInboxCountsForTest = meInboxCounts

type MeInboxEntryForTest = meInboxEntry

type MeInboxPriorityRankForTest = meInboxPriorityRank

var MountedPolicyForTest = mountedPolicy

var PointerEndForTest = pointerEnd

type PremortemCheckForTest = premortemCheck

func PremortemCheckNodeOfForTest(v premortemCheck) model.GraphNode { return v.node }

var PremortemChecksForTest = premortemChecks

var RefuseRetractionOfUncoveredCheckForTest = refuseRetractionOfUncoveredCheck

var RefuseUncoveredCheckForTest = refuseUncoveredCheck

var RegisterAuthSecondsForTest = registerAuthSeconds

var ReplayedBrokerBodyForTest = replayedBrokerBody

var RouteFactsOfForTest = routeFactsOf

var ServerAllowedProjectLoginForTest = (*server).AllowedProjectLogin

func ServerBetweenPersonPageReadsForTest(v *server) *func() { return &v.BetweenPersonPageReads }

var ServerBrokerReplayForTest = (*server).brokerReplay

func ServerBrokerRoutesForTest(v *server) *map[string]bool { return &v.BrokerRoutes }

var ServerChangeIssueStatusForTest = (*server).changeIssueStatus

var ServerDecideBrokerTokenForTest = (*server).decideBrokerToken

var ServerDocumentSocketStillReadsRoomForTest = (*server).documentSocketStillReadsRoom

var ServerDrainBeforeAnswerForTest = (*server).drainBeforeAnswer

var ServerHiddenDocumentAnswerForTest = (*server).hiddenDocumentAnswer

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.LiveChecksAwaitingUpgrade
}

func ServerLoneCRCallersForTest(v *server) *auth.CallerLog { return &v.LoneCRCallers }

var ServerMountBrokerReplaysForTest = (*server).mountBrokerReplays

var ServerRefuseLimitedTokenForTest = (*server).RefuseLimitedToken

var ServerRelayBrokerRefusalV2ForTest = (*server).RelayBrokerRefusalV2

var ServerRelayBrokerResponseForTest = (*server).relayBrokerResponse

func ServerSearchLogKeyForTest(v *server) []byte { return v.SearchLogKey }

var ServerSignInLoginForTest = (*server).SignInLogin

var ServerTimeAuthForTest = (*server).timeAuth

var ServerWhileCallerResolvesForTest = (*server).whileCallerResolves

var ServerWriteBrokerUnansweredForTest = (*server).WriteBrokerUnanswered

var ServerWriteMeInboxForTest = (*server).writeMeInbox

type SessionMoveAnswerForTest = sessionMoveAnswer

type SessionMoveConsumedForTest = sessionMoveConsumed

var SightClassRefusalsForTest = sightClassRefusals

const SightUnsetForTest = sightUnset

const StoredFilePickerUploadForTest = storedFilePickerUpload

const StoredOwnRefusalForTest = storedOwnRefusal

const TextNotFoundMessageForTest = textNotFoundMessage

var TokenScopesForTest = tokenScopes

var VaryOnDisplayTreesForTest = varyOnDisplayTrees

var WithDocumentSocketCallerForTest = withDocumentSocketCaller

//go:build testhooks

package api

import (
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AuthSecondsMetricForTest = authSecondsMetric

var CheckStatesSettlerRunForTest = (*checkStatesSettler).run

func DocumentSocketReaderActorForTest(v *documentSocketReader) model.Actor { return v.actor }

type DocumentSocketReaderForTest = documentSocketReader

type DocumentSocketReaderKeyForTest = documentSocketReaderKey

var LoadCommentDeliveryForTest = loadCommentDelivery

const MaxTokenProjectsForTest = maxTokenProjects

const MeInboxChunkEntriesForTest = meInboxChunkEntries

type MeInboxCountsForTest = meInboxCounts

type MeInboxEntryForTest = meInboxEntry

type MeInboxPriorityRankForTest = meInboxPriorityRank

var MountedPolicyForTest = mountedPolicy

var PointerEndForTest = pointerEnd

type PremortemCheckForTest = premortemCheck

func PremortemCheckNodeOfForTest(v premortemCheck) model.GraphNode { return v.node }

var PremortemChecksForTest = premortemChecks

type ProjectV2ForTest = projectV2

var RefuseRetractionOfUncoveredCheckForTest = refuseRetractionOfUncoveredCheck

var RefuseUncoveredCheckForTest = refuseUncoveredCheck

var RegisterAuthSecondsForTest = registerAuthSeconds

var RouteFactsOfForTest = routeFactsOf

var ServerAgentOpenAskCountsForTest = (*server).agentOpenAskCounts

var ServerAllowedProjectLoginForTest = (*server).AllowedProjectLogin

func ServerBetweenPersonPageReadsForTest(v *server) *func() { return &v.BetweenPersonPageReads }

var ServerChangeIssueStatusForTest = (*server).changeIssueStatus

var ServerDecideBrokerTokenForTest = (*server).decideBrokerToken

var ServerDocumentSocketStillReadsRoomForTest = (*server).documentSocketStillReadsRoom

var ServerDrainBeforeAnswerForTest = (*server).drainBeforeAnswer

var ServerHiddenDocumentAnswerForTest = (*server).hiddenDocumentAnswer

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.LiveChecksAwaitingUpgrade
}

func ServerLoneCRCallersForTest(v *server) *auth.CallerLog { return &v.LoneCRCallers }

var ServerRecordSessionTokenForTest = (*server).RecordSessionToken

var ServerRefuseLimitedTokenForTest = (*server).RefuseLimitedToken

func ServerSearchLogKeyForTest(v *server) []byte { return v.SearchLogKey }

func ServerSessionRecordsForTest(v *server) *core.SessionRecords { return &v.SessionRecords }

var ServerSignInLoginForTest = (*server).SignInLogin

var ServerTimeAuthForTest = (*server).timeAuth

var ServerWhileCallerResolvesForTest = (*server).whileCallerResolves

var ServerWriteMeInboxForTest = (*server).writeMeInbox

var ServerWriteRecipientsForTest = (*server).WriteRecipients

type SessionMoveAnswerForTest = sessionMoveAnswer

type SessionMoveConsumedForTest = sessionMoveConsumed

var SightClassRefusalsForTest = sightClassRefusals

const SightUnsetForTest = sightUnset

const StoredFilePickerUploadForTest = storedFilePickerUpload

const TextNotFoundMessageForTest = textNotFoundMessage

var TokenScopesForTest = tokenScopes

var VaryOnDisplayTreesForTest = varyOnDisplayTrees

var WithDocumentSocketCallerForTest = withDocumentSocketCaller

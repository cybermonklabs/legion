//go:build testhooks

package api

import (
	"context"

	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CheckStatesSettlerRunFuncForTest(v *checkStatesSettler) func(ctx context.Context, wake <-chan struct{}) {
	return v.run
}

type DefineInputForTest = defineInput

func DocumentSocketReaderActorForTest(v *documentSocketReader) model.Actor { return v.actor }

type DocumentSocketReaderForTest = documentSocketReader

type DocumentSocketReaderKeyForTest = documentSocketReaderKey

var FindWrittenNodeForTest = findWrittenNode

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

var RouteFactsOfForTest = routeFactsOf

var ServerAllowedProjectLoginForTest = (*server).AllowedProjectLogin

func ServerAuthSecondsForTest(v *server) **metrics.Histogram { return &v.AuthSeconds }

func ServerBetweenPersonPageReadsForTest(v *server) *func() { return &v.BetweenPersonPageReads }

var ServerChangeIssueStatusForTest = (*server).changeIssueStatus

var ServerDecideBrokerTokenForTest = (*server).decideBrokerToken

var ServerDefineSubjectForTest = (*server).defineSubject

var ServerDocumentSocketStillReadsRoomForTest = (*server).documentSocketStillReadsRoom

var ServerDrainBeforeAnswerForTest = (*server).drainBeforeAnswer

var ServerHiddenDocumentAnswerForTest = (*server).hiddenDocumentAnswer

var ServerLeaveOutPastWaitingOnForTest = (*server).LeaveOutPastWaitingOn

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.LiveChecksAwaitingUpgrade
}

func ServerLoneCRCallersForTest(v *server) *auth.CallerLog { return &v.LoneCRCallers }

var ServerRefuseLimitedTokenForTest = (*server).RefuseLimitedToken

func ServerSearchLogKeyForTest(v *server) []byte { return v.SearchLogKey }

var ServerSignInLoginForTest = (*server).SignInLogin

var ServerWhileCallerResolvesForTest = (*server).whileCallerResolves

var ServerWriteMeInboxForTest = (*server).writeMeInbox

type SessionMoveAnswerForTest = sessionMoveAnswer

type SessionMoveConsumedForTest = sessionMoveConsumed

var SightClassRefusalsForTest = sightClassRefusals

const SightUnsetForTest = sightUnset

const StoredFilePickerUploadForTest = storedFilePickerUpload

const TextNotFoundMessageForTest = textNotFoundMessage

var TokenScopesForTest = tokenScopes

var VaryOnDisplayTreesForTest = varyOnDisplayTrees

var WithDocumentSocketCallerForTest = withDocumentSocketCaller

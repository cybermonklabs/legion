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

const AnswerEndedQueryForTest = answerEndedQuery

func CheckStatesSettlerRunFuncForTest(v *checkStatesSettler) func(ctx context.Context, wake <-chan struct{}) {
	return v.run
}

type DefineInputForTest = defineInput

var DeploysOnlyRefusalForTest = deploysOnlyRefusal

func DocumentSocketReaderActorForTest(v *documentSocketReader) model.Actor { return v.actor }

type DocumentSocketReaderForTest = documentSocketReader

type DocumentSocketReaderKeyForTest = documentSocketReaderKey

var FindWrittenNodeForTest = findWrittenNode

const KeyedClaimTriesForTest = keyedClaimTries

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

func ServerAuthSecondsForTest(v *server) **metrics.Histogram { return &v.AuthSeconds }
func ServerBetweenPersonPageReadsForTest(v *server) *func()  { return &v.BetweenPersonPageReads }

var ServerChangeIssueStatusForTest = (*server).changeIssueStatus

var ServerDefineSubjectForTest = (*server).defineSubject
var ServerDocumentSocketStillReadsRoomForTest = (*server).documentSocketStillReadsRoom

var ServerHiddenDocumentAnswerForTest = (*server).hiddenDocumentAnswer

var ServerJudgeSignInForTest = (*server).judgeSignIn

var ServerJudgeV2AuthoritiesForTest = (*server).judgeV2Authorities

var ServerJudgeV2BodyForTest = (*server).judgeV2Body

var ServerListSessionAnswersForTest = (*server).listSessionAnswers

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.LiveChecksAwaitingUpgrade
}

func ServerLoneCRCallersForTest(v *server) *auth.CallerLog { return &v.LoneCRCallers }

func ServerSearchLogKeyForTest(v *server) []byte { return v.SearchLogKey }

var ServerRecheckBrokerWriterForTest = (*server).recheckBrokerWriter

var ServerSignInLoginForTest = (*server).SignInLogin

var ServerWhileCallerResolvesForTest = (*server).whileCallerResolves

var ServerWriteMeInboxForTest = (*server).writeMeInbox

var ServerWriteMemberOwnsForTest = (*server).writeMemberOwns

type SessionMoveAnswerForTest = sessionMoveAnswer

type SessionMoveConsumedForTest = sessionMoveConsumed

var SightClassRefusalsForTest = sightClassRefusals

const SightUnsetForTest = sightUnset

const StoredFilePickerUploadForTest = storedFilePickerUpload

const TextNotFoundMessageForTest = textNotFoundMessage

var TokenScopesForTest = tokenScopes

var WithDocumentSocketCallerForTest = withDocumentSocketCaller

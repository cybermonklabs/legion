//go:build testhooks

package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const BodyDrainLimitForTest = bodyDrainLimit

var JudgeSuggestionPageInTransactionForTest = judgeSuggestionPageInTransaction

var MarkRequestKeyCommittedForTest = markRequestKeyCommitted

func ServerBeforeTreeStoreForTest(v *server) *func() { return &v.Hooks.BeforeTreeStore }

var ServerCommentEventPayloadForTest = (*server).CommentEventPayload

var ServerDocumentSocketStillResolvesForTest = func(apiMoveServer *server, arg0 *http.Request) error {
	return (&documents.Server{Server: apiMoveServer.Server}).DocumentSocketStillResolves(arg0)
}

var ServerDrainBeforeAnswerForTest = (*server).drainBeforeAnswer

var ServerFindArtifactByNameOrSlugForTest = (*server).FindArtifactByNameOrSlug

var ServerJudgeDocumentRestoreForTest = (*server).judgeDocumentRestore

var ServerLimitedTokenMessagesForTest = (*server).LimitedTokenMessages

var ServerLoadAnchorArtifactForTest = (*server).LoadAnchorArtifact

var ServerLoadArtifactAtSlugForTest = (*server).LoadArtifactAtSlug

var ServerMultipartArtifactUploadForTest = (*server).MultipartArtifactUpload

var ServerReadForForTest = (*server).readFor

var ServerReadHeldRequestKeyForTest = (*server).readHeldRequestKey

var ServerResolveSuggestionProjectForTest = (*server).ResolveSuggestionProject

var ServerStoreBodyDisplayTreesForTest = (*server).StoreBodyDisplayTrees

var ServerStoreEventDisplayTreesForTest = (*server).StoreEventDisplayTrees

var ServerVerificationDocumentOfReadForTest = (*server).VerificationDocumentOfRead

var SuggestionOutcomePassForTest = suggestionOutcomePass

func SuggestionScheduleSettleForTest(v *suggestionSchedule) *time.Duration { return &v.settle }

var SweepSuggestionOutcomePagesForTest = sweepSuggestionOutcomePages

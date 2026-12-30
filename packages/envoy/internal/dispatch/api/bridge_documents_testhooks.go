//go:build testhooks

package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AskRewriteInputForTest = askRewriteInput

const BodyDrainLimitForTest = bodyDrainLimit

var JudgeSuggestionPageForTest = judgeSuggestionPage

var JudgeSuggestionPageInTransactionForTest = judgeSuggestionPageInTransaction

var MarkRequestKeyCommittedForTest = markRequestKeyCommitted

const ReadSuggestionPageForTest = readSuggestionPage

func ServerBeforeTreeStoreForTest(v *server) *func() { return &v.BeforeTreeStore }

var ServerCommentEventPayloadForTest = (*server).CommentEventPayload

var ServerDocumentSocketStillResolvesForTest = func(apiMoveServer *server, arg0 *http.Request) error {
	return (&documents.Server{Server: apiMoveServer.Server}).DocumentSocketStillResolves(arg0)
}

var ServerFindArtifactByNameOrSlugForTest = (*server).FindArtifactByNameOrSlug

var ServerLimitedTokenMessagesForTest = (*server).LimitedTokenMessages

var ServerLoadAnchorArtifactForTest = (*server).LoadAnchorArtifact

var ServerLoadArtifactAtSlugForTest = (*server).LoadArtifactAtSlug

var ServerLoadAskAnchorArtifactForTest = (*server).LoadAskAnchorArtifact

var ServerMultipartArtifactUploadForTest = (*server).MultipartArtifactUpload

var ServerReadHeldRequestKeyForTest = (*server).readHeldRequestKey

var ServerResolveSuggestionProjectForTest = (*server).ResolveSuggestionProject

var ServerStoreBodyDisplayTreesForTest = (*server).StoreBodyDisplayTrees

var ServerStoreEventDisplayTreesForTest = (*server).StoreEventDisplayTrees

var ServerVerificationDocumentOfReadForTest = (*server).VerificationDocumentOfRead

var SuggestionOutcomePassForTest = suggestionOutcomePass

func SuggestionScheduleSettleForTest(v *suggestionSchedule) *time.Duration { return &v.settle }

var SweepSuggestionOutcomePagesForTest = sweepSuggestionOutcomePages

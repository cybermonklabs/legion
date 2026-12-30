//go:build testhooks

package api

import (
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AnswerEndedQueryForTest = answerEndedQuery

const AuthSecondsMetricForTest = authSecondsMetric

var DeploysOnlyRefusalForTest = deploysOnlyRefusal

const KeyedClaimTriesForTest = keyedClaimTries

var MountedPolicyForTest = mountedPolicy

var RegisterAuthSecondsForTest = registerAuthSeconds

var RouteFactsOfForTest = routeFactsOf

func ServerBetweenPersonPageReadsForTest(v *server) *func() { return &v.BetweenPersonPageReads }

var ServerChangeIssueStatusForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&apiissues.Server{Server: apiMoveServer.Server}).ChangeIssueStatus(arg0, arg1)
}

var ServerDocumentSocketStillReadsRoomForTest = func(apiMoveServer *server, arg0 *http.Request) error {
	return (&documents.Server{Server: apiMoveServer.Server}).DocumentSocketStillReadsRoom(arg0)
}

var ServerHiddenDocumentAnswerForTest = (*server).hiddenDocumentAnswer

var ServerJudgeSignInForTest = (*server).judgeSignIn

var ServerJudgeV2AuthoritiesForTest = (*server).judgeV2Authorities

var ServerJudgeV2BodyForTest = (*server).judgeV2Body

var ServerListSessionAnswersForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&conversations.Server{Server: apiMoveServer.Server}).ListSessionAnswers(arg0, arg1)
}

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.LiveChecksAwaitingUpgrade
}

func ServerLoneCRCallersForTest(v *server) *auth.CallerLog { return &v.LoneCRCallers }

func ServerSearchLogKeyForTest(v *server) []byte { return v.SearchLogKey }

var ServerSignInLoginForTest = (*server).SignInLogin

var ServerTimeAuthForTest = (*server).timeAuth

var ServerWhileCallerResolvesForTest = (*server).whileCallerResolves

var ServerWriteMeInboxForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 apiinbox.MeInbox) {
	(&apiinbox.Server{Server: apiMoveServer.Server}).WriteMeInbox(arg0, arg1, arg2)
}

var ServerWriteMemberOwnsForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 *access.MemberOwns) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).WriteMemberOwns(arg0, arg1, arg2)
}

var SightClassRefusalsForTest = sightClassRefusals

const SightUnsetForTest = sightUnset

const StoredFilePickerUploadForTest = storedFilePickerUpload

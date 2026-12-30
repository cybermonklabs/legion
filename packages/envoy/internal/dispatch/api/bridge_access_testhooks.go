//go:build testhooks

package api

import (
	"net/http"
	"sync/atomic"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AuthSecondsMetricForTest = authSecondsMetric

var MountedPolicyForTest = mountedPolicy

var RegisterAuthSecondsForTest = registerAuthSeconds

var RouteFactsOfForTest = routeFactsOf

func ServerBetweenPersonPageReadsForTest(v *server) *func() { return &v.BetweenPersonPageReads }

var ServerChangeIssueStatusForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&issues.Server{Server: apiMoveServer.Server}).ChangeIssueStatus(arg0, arg1)
}

var ServerDocumentSocketStillReadsRoomForTest = func(apiMoveServer *server, arg0 *http.Request) error {
	return (&documents.Server{Server: apiMoveServer.Server}).DocumentSocketStillReadsRoom(arg0)
}

var ServerHiddenDocumentAnswerForTest = (*server).hiddenDocumentAnswer

var ServerJudgeSignInForTest = (*server).judgeSignIn

var ServerJudgeV2AuthoritiesForTest = (*server).judgeV2Authorities

var ServerJudgeV2BodyForTest = (*server).judgeV2Body

var ServerListSessionAnswersForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).ListSessionAnswers(arg0, arg1)
}

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.LiveChecksAwaitingUpgrade
}

func ServerSearchLogKeyForTest(v *server) []byte { return v.SearchLogKey }

var ServerSignInLoginForTest = (*server).SignInLogin

var ServerTimeAuthForTest = (*server).timeAuth

var ServerWhileCallerResolvesForTest = (*server).whileCallerResolves

var ServerWriteMeInboxForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 apiaccess.MeInbox) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).WriteMeInbox(arg0, arg1, arg2)
}

var SightClassRefusalsForTest = sightClassRefusals

const SightUnsetForTest = sightUnset

const StoredFilePickerUploadForTest = storedFilePickerUpload

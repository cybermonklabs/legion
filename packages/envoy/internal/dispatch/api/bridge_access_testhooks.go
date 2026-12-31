//go:build testhooks

package api

import (
	"encoding/json"
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AnswerEndedQueryForTest = answerEndedQuery

var DeploysOnlyRefusalForTest = deploysOnlyRefusal

const KeyedClaimTriesForTest = keyedClaimTries

var MountedPolicyForTest = mountedPolicy

var RegisterAuthSecondsForTest = registerAuthSeconds

var ReplayedBrokerBodyForTest = replayedBrokerBody

var RouteFactsOfForTest = routeFactsOf

func ServerAuthSecondsForTest(v *server) **metrics.Histogram { return &v.AuthSeconds }
func ServerBetweenPersonPageReadsForTest(v *server) *func()  { return &v.BetweenPersonPageReads }

var ServerBrokerReplayForTest = (*server).brokerReplay

func ServerBrokerRoutesForTest(v *server) *map[string]bool { return &v.BrokerRoutes }

var ServerChangeIssueStatusForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&apiissues.Server{Server: s.Server}).ChangeIssueStatus(arg0, arg1)
}

var ServerDefineSubjectForTest = (*server).DefineSubject
var ServerDocumentSocketStillReadsRoomForTest = func(s *server, arg0 *http.Request) error {
	return (&documents.Server{Server: s.Server}).DocumentSocketStillReadsRoom(arg0)
}

var ServerHiddenDocumentAnswerForTest = (*server).hiddenDocumentAnswer

var ServerJudgeSignInForTest = (*server).judgeSignIn

var ServerJudgeV2AuthoritiesForTest = (*server).judgeV2Authorities

var ServerJudgeV2BodyForTest = (*server).judgeV2Body

var ServerListSessionAnswersForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&conversations.Server{Server: s.Server}).ListSessionAnswers(arg0, arg1)
}

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.LiveChecksAwaitingUpgrade
}

var ServerMountBrokerReplaysForTest = (*server).mountBrokerReplays

var ServerRelayBrokerRefusalV2ForTest = (*server).RelayBrokerRefusalV2

var ServerRelayBrokerResponseForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 json.RawMessage, arg3 error) {
	(&apiaccess.Server{Server: s.Server}).RelayBrokerResponse(arg0, arg1, arg2, arg3)
}

func ServerSearchLogKeyForTest(v *server) []byte { return v.SearchLogKey }

var ServerRecheckBrokerWriterForTest = func(s *server, arg0 *http.Request, arg1 core.Queryer, arg2 model.Actor) error {
	return (&apiissues.Server{Server: s.Server}).RecheckBrokerWriter(arg0, arg1, arg2)
}

var ServerSignInLoginForTest = (*server).SignInLogin

var ServerWhileCallerResolvesForTest = (*server).whileCallerResolves

var ServerWriteBrokerUnansweredForTest = (*server).WriteBrokerUnanswered

var ServerWriteMeInboxForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 apiinbox.MeInbox) {
	(&apiinbox.Server{Server: s.Server}).WriteMeInbox(arg0, arg1, arg2)
}

var ServerWriteMemberOwnsForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 *access.MemberOwns) {
	(&apiaccess.Server{Server: s.Server}).WriteMemberOwns(arg0, arg1, arg2)
}

var SightClassRefusalsForTest = sightClassRefusals

const SightUnsetForTest = sightUnset

const StoredFilePickerUploadForTest = storedFilePickerUpload

const StoredOwnRefusalForTest = storedOwnRefusal

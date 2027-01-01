//go:build testhooks

package api

import (
	"context"
	apicontext "context"
	"encoding/json"
	"net/http"
	apihttp "net/http"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	apiaccess2 "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apicore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	apiinbox "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	apiMoveModel "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswersDeliveriesForTest = answersDeliveries

var DeploysOnlyRefusalForTest = deploysOnlyRefusal

func ServerBetweenPersonPageReadsForTest(v *server) *func() { return &v.Hooks.BetweenPersonPageReads }

var ServerBrokerReplayForTest = func(s *server, codes []apicode.Code, recover apicore.KeyedReplay) apicore.KeyedReplay {
	return apiaccess2.Of(s.Server).BrokerReplay(codes, recover)
}

func ServerBrokerRoutesForTest(v *server) *map[string]bool { return &v.BrokerRoutes }

var ServerChangeIssueStatusForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&apiissues.Server{Server: apiMoveServer.Server}).ChangeIssueStatus(arg0, arg1)
}

var ServerDefineSubjectForTest = func(s *server, ctx context.Context, input graphkit.DefineInput, person string, words []string) (graphkit.DefineSubject, error) {
	return graphkit.Of(s.Server).DefineSubject(ctx, input, person, words)
}
var ServerDocumentSocketStillReadsRoomForTest = func(apiMoveServer *server, arg0 *http.Request) error {
	return (&documents.Server{Server: apiMoveServer.Server}).DocumentSocketStillReadsRoom(arg0)
}

var ServerHiddenDocumentAnswerForTest = func(s *server, route apicore.ApiRoute, of apicore.ProjectPathForAPI, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).HiddenDocumentAnswer(route, of, handler)
}

var ServerJudgeSignInForTest = func(s *server, arg0 apicontext.Context, arg1 apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
	return requestkit.Of(s.Server).JudgeSignIn(arg0, arg1, caller, step, arg4)
}

var ServerJudgeV2AuthoritiesForTest = func(s *server, ctx apicontext.Context, q apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
	return usecases.Of(s.Server).JudgeV2Authorities(ctx, q, caller, step, arg4)
}

var ServerJudgeV2BodyForTest = func(s *server, arg0 apicontext.Context, arg1 apicore.Queryer, arg2 apicore.RuleCaller, step *apicore.RuleStep, body []byte) (requestkit.LayerJudgement, error) {
	return usecases.Of(s.Server).JudgeV2Body(arg0, arg1, arg2, step, body)
}

var ServerListSessionAnswersForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request) {
	(&conversations.Server{Server: apiMoveServer.Server}).ListSessionAnswers(arg0, arg1)
}

func ServerLiveChecksAwaitingUpgradeForTest(v *server) *atomic.Int64 {
	return &v.Hooks.LiveChecksAwaitingUpgrade
}

var ServerMountBrokerReplaysForTest = (*server).mountBrokerReplays

var ServerRelayBrokerRefusalV2ForTest = func(s *server, w http.ResponseWriter, r *http.Request, err error, call apiaccess.BrokerCall) {
	apiaccess.Of(s.Server).RelayBrokerRefusalV2(w, r, err, call)
}

var ServerRelayBrokerResponseForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 json.RawMessage, arg3 error) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).RelayBrokerResponse(arg0, arg1, arg2, arg3)
}

func ServerSearchLogKeyForTest(v *server) []byte { return v.SearchLogKey }

var ServerRecheckBrokerWriterForTest = func(apiMoveServer *server, arg0 *http.Request, arg1 core.Queryer, arg2 apiMoveModel.Actor) error {
	return (&apiissues.Server{Server: apiMoveServer.Server}).RecheckBrokerWriter(arg0, arg1, arg2)
}

var ServerSignInLoginForTest = (*server).SignInLogin

var ServerWhileCallerResolvesForTest = func(s *server, stillResolves func(*apihttp.Request) error, readsRoom func(*apihttp.Request) error, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).WhileCallerResolves(stillResolves, readsRoom, handler)
}

var ServerWriteBrokerUnansweredForTest = func(s *server, w http.ResponseWriter, r *http.Request, err error) {
	apiaccess.Of(s.Server).WriteBrokerUnanswered(w, r, err)
}

var ServerWriteMeInboxForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 apiinbox.MeInbox) {
	(&apiinbox.Server{Server: apiMoveServer.Server}).WriteMeInbox(arg0, arg1, arg2)
}

var ServerWriteMemberOwnsForTest = func(apiMoveServer *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 *access.MemberOwns) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).WriteMemberOwns(arg0, arg1, arg2)
}

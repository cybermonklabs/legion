//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type UnreadableRowWrite struct {
	Route           string
	Method, Path    string
	Body            map[string]any
	RefusedBody     map[string]any
	namesSession    bool
	PersonScope     bool
	bodyPersonScope bool
	delegation      bool
	approveOnly     bool
	PodDecision     bool
	restrictedLogin bool
	Missing         apicode.Code
	Seed            func(t *testing.T, place apitest.UnreadableRowPlace) (id, ifMatch string)
}

func (write UnreadableRowWrite) V1() bool {
	return strings.HasPrefix(write.Path, "/api/v1/")
}

func (write UnreadableRowWrite) CodeName(code apicode.Code) string {
	if write.V1() {
		return code.V1Name()
	}
	return code.Name()
}

func (write UnreadableRowWrite) Check() (tool, target string, policy map[string]any, mapped bool) {
	route, _, _ := strings.Cut(write.Route, ", ")
	switch route {
	case "PATCH /api/v2/comments/{id}":
		return "dispatch_edit_comment", "comment", map[string]any{"body": write.Body["body"]}, true
	case "DELETE /api/v2/comments/{id}":
		return "dispatch_delete_comment", "comment", map[string]any{}, true
	case "PUT /api/v2/comments/{id}/state resolved":
		return "dispatch_resolve_comment", "comment", map[string]any{}, true
	case "PATCH /api/v2/messages/{id}":
		return "dispatch_edit_message", "message", map[string]any{"body": write.Body["body"]}, true
	case "DELETE /api/v2/messages/{id}":
		return "dispatch_delete_message", "message", map[string]any{}, true
	case "PATCH /api/v2/asks/{id} question":
		return "dispatch_edit_ask", "ask", map[string]any{"question": write.Body["question"]}, true
	case "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted":
		return "dispatch_resolve_ask", "ask", map[string]any{"kind": write.Body["state"], "reason": write.Body["reason"]}, true
	case "PUT /api/v2/results/{id}/state retracted":
		return "dispatch_result", "retract", map[string]any{"reason": write.Body["reason"]}, true
	}
	return "", "", nil, false
}

func (write UnreadableRowWrite) MissingAnswer(caller apitest.UnreadableRowCaller) (status int, code, message string) {
	switch {
	case caller.OffRoute:
		return http.StatusUnauthorized, write.CodeName(apicode.Unauthorized), ""
	case caller.Delegated && !write.delegation:
		refusal := core.DelegationRefusalForTest("this route is not a session read or a permitted text answer operation")
		return http.StatusForbidden, write.CodeName(core.ApiErrorCodeForTest(refusal)), core.ApiErrorMessageForTest(refusal)
	case caller.Delegated:
		refusal := core.DelegationRefusalForTest("this write does not resolve within the delegated project")
		return http.StatusForbidden, write.CodeName(core.ApiErrorCodeForTest(refusal)), core.ApiErrorMessageForTest(refusal)
	case caller.Names != "" && write.PersonScope:
		return http.StatusForbidden, write.CodeName(apicode.OAuthScopeRequired), ""
	case caller.Names != "":
		refusal := core.OutsideProjectScopeErrorForTest(caller.Names)
		return http.StatusForbidden, write.CodeName(core.ApiErrorCodeForTest(refusal)), core.ApiErrorMessageForTest(refusal)
	case caller.ApproveOnly && !write.approveOnly:
		return http.StatusForbidden, write.CodeName(apicode.ApproveOnlyToken), ""
	case caller.PersonPod && write.PodDecision:
		return http.StatusForbidden, write.CodeName(apicode.PersonPodToken), ""
	case caller.Scopeless && (write.PersonScope || write.bodyPersonScope):
		return http.StatusForbidden, write.CodeName(apicode.OAuthScopeRequired), ""
	case caller.Restricted && write.restrictedLogin:
		return http.StatusBadRequest, write.CodeName(apicode.AssigneeNotAllowed), ""
	}
	return http.StatusNotFound, write.CodeName(write.Missing), ""
}

func UnreadableStatePresenting(caller *BrokerCaller, token string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, token, body)
	}
}

//go:build testhooks

package testserver

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type UnreadableRowWrite struct {
	Route           string
	row             string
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

// Row is the TableName of the row that the write is for, in core.RoutesAndEntries.
func (write UnreadableRowWrite) Row() string {
	return cmp.Or(write.row, write.Method+" "+write.Path)
}

// UnreadableRowFormsOf is writes, and those of an old route again for each of rows that answers in
// another form than it.
func UnreadableRowFormsOf(rows []core.ApiRouteForTest, writes []UnreadableRowWrite) []UnreadableRowWrite {
	writes = slices.Clone(writes)
	for index := range writes {
		writes[index].row = writes[index].Row()
	}
	return apitest.WithOtherForms(rows, writes, func(write *UnreadableRowWrite) *string { return &write.row })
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

func (write UnreadableRowWrite) MissingAnswer(caller apitest.UnreadableRowCaller) (status int, code, message string) {
	switch {
	case caller.Delegated && !write.delegation:
		refusal := core.DelegationRefusalForTest("this route is not a session read or a permitted text answer operation")
		return http.StatusForbidden, write.CodeName(refusal.Code), refusal.Message
	case caller.Delegated:
		refusal := core.DelegationRefusalForTest("this write does not resolve within the delegated project")
		return http.StatusForbidden, write.CodeName(refusal.Code), refusal.Message
	case caller.Names != "" && write.PersonScope:
		return http.StatusForbidden, write.CodeName(apicode.OAuthScopeRequired), ""
	case caller.Names != "":
		refusal := core.OutsideProjectScopeErrorForTest(caller.Names)
		return http.StatusForbidden, write.CodeName(refusal.Code), refusal.Message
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

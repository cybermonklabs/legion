//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

func (rig RuleRig) RequireIssue(t *testing.T, key, status, parent string) {
	t.Helper()
	gotStatus, gotParent := rig.Issue(t, key)
	if got := documentkit.DerefForTest(gotParent); gotStatus != status || got != parent {
		t.Errorf("%s is %s under %q, want %s under %q", key, gotStatus, got, status, parent)
	}
}

func ChangedOf(t *testing.T, response *httptest.ResponseRecorder) []string {
	t.Helper()
	answer := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, response)
	listed := make([]string, 0, len(answer.Changed))
	for _, entry := range answer.Changed {
		listed = append(listed, entry.Key+" "+entry.Status+" under "+documentkit.DerefForTest(entry.Parent))
	}
	return listed
}

func (rig RuleRig) KeyedStatusChange(t *testing.T, write apitest.RuleWrite, key string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, rig.Handler, write.Method, write.Path, write.Body, "alice", key)
}

func (rig RuleRig) StatesOf(t *testing.T, keys ...string) map[string]apitest.RuleState {
	t.Helper()
	states := make(map[string]apitest.RuleState, len(keys))
	for _, key := range keys {
		status, parent := rig.Issue(t, key)
		states[key] = apitest.RuleState{Status: status, Parent: parent}
	}
	return states
}

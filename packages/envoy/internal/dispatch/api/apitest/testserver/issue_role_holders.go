//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ClaimTokenOf(issueKey, role string) string {
	return "legion-" + strings.ToLower(core.LegionProjectOfForTest(issueKey)) + "-" + strings.ToLower(issueKey) + "-" + role
}

func PublishRoleHolders(t *testing.T, handler http.Handler, issueKey string, holders []issues.IssueRoleHolderForTest) issues.IssueRoleHoldersForTest {
	t.Helper()
	response := apitest.PutRoleHoldersAs(t, handler, issueKey, map[string]any{"holders": holders, "actor": apitest.DaemonSessionOf(core.LegionProjectOfForTest(issueKey))})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", holders, issueKey, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, response)
}

func ReadRoleHolders(t *testing.T, handler http.Handler, issueKey string) issues.IssueRoleHoldersForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/role-holders", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the role holders of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, response)
}

func RequireHeldRole(t *testing.T, database *store.Store, issueKey, session, want string) {
	t.Helper()
	got, err := legionkit.ReadIssueActorRoleForTest(context.Background(), database.Pool, issueKey, model.Actor{Kind: "session", ID: session, Proven: true})
	if err != nil {
		t.Fatalf("read the role %s holds on %s: %v", session, issueKey, err)
	}
	if legionkit.IssueActorRoleRoleForTest(&got) != want {
		t.Fatalf("session %q holds %q on %s, want %q", session, legionkit.IssueActorRoleRoleForTest(&got), issueKey, want)
	}
}

func RoleHolderIssue(t *testing.T, handler http.Handler) string {
	t.Helper()
	apitest.CreateAdviceProject(t, handler, "ACME")
	return CreateAdviceIssue(t, handler, "ACME", "Role holders", nil).Key
}

func RequireStoredRoleHolders(t *testing.T, stored []apitest.StoredRoleHolder, want []issues.IssueRoleHolderForTest, daemonProven bool) {
	t.Helper()
	matches := len(stored) == len(want)
	for _, pair := range want {
		matches = matches && slices.ContainsFunc(stored, func(holder apitest.StoredRoleHolder) bool {
			return holder.Role == pair.Role && holder.Session == pair.Session && holder.DaemonProven == daemonProven
		})
	}
	if !matches {
		t.Errorf("the stored set is %+v, want %v with daemon_proven %t on each pair", stored, want, daemonProven)
	}
}

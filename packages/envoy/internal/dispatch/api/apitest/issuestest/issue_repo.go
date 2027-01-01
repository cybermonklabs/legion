//go:build testhooks

package issuestest

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func CreateChain(t *testing.T, handler http.Handler, project, parent string, length int) []string {
	t.Helper()
	keys := make([]string, 0, length)
	for index := range length {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": fmt.Sprintf("%s link %d", parent, index+1), "parent": parent, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create link %d under %s: status=%d body=%s", index+1, parent, response.Code, response.Body.String())
		}
		parent = apitest.DecodeBody[model.Issue](t, response).Key
		keys = append(keys, parent)
	}
	return keys
}

func WithIssueFixtureTriggers(ctx context.Context, tx pgx.Tx, extraTriggers []string, beforeRestore, afterRestore func(exec func(string, ...any))) error {
	triggers := append([]string{"issues_priority_members_insert", "issues_issue_resolved_insert"}, extraTriggers...)
	alterTriggers := func(action string) string {
		clause := action + " trigger "
		return "alter table issues " + clause + strings.Join(triggers, ", "+clause)
	}
	var err error
	exec := func(statement string, args ...any) {
		if err == nil {
			if _, err = tx.Exec(ctx, statement, args...); err != nil {
				err = fmt.Errorf("%.80s: %w", strings.TrimSpace(statement), err)
			}
		}
	}
	exec(alterTriggers("disable"))
	beforeRestore(exec)
	exec("set constraints all immediate; " + alterTriggers("enable"))
	if afterRestore != nil {
		afterRestore(exec)
	}
	return err
}

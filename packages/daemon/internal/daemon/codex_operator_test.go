package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestScopedOperatorSpawnDistinguishesAdmissionConflictFromReadFailure(t *testing.T) {
	t.Parallel()
	const project, selected, otherTree = "legion", "LEGION-377", "LEGION-378"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	claims := openClaimsStore(t, pool)
	if _, err := claims.OpenTreeLifecycle(ctx, project, otherTree, treelifecycle.AuthorityOperator); err != nil {
		t.Fatal(err)
	}
	policy, err := readCodexIssuePolicy(ctx, config.Config{Project: "LEGION", CodexIssues: []string{selected}}, pool)
	if err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, project, t.TempDir())
	onTheClaimsStore(sup, claims, false)
	sup.deps.Store = launchGatedStore{Store: claims, release: &projectRelease{}, codexIssues: policy}
	records := record.NewStore()
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: sup, Project: project, DispatchProject: "LEGION", OperatorToken: testOperatorToken,
		Pool: pool, Record: records, Log: quietLogger(),
		Trees: codexOperatorTrees{TreeLifecycles: claims, policy: policy},
	}).Handler

	check := func(t *testing.T, wantStatus int, wantMessage string) {
		t.Helper()
		for _, row := range []struct {
			name string
			tree string
			role claim.Role
		}{
			{"open_tree", selected, claim.RoleArchitect},
			{"admit_claim", otherTree, claim.RoleImplementer},
		} {
			t.Run(row.name, func(t *testing.T) {
				body, err := json.Marshal(api.SpawnRequest{Tree: row.tree, Issue: selected, Role: row.role})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/legion/v1/operator/claims", bytes.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+testOperatorToken)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				var refusal claim.Refusal
				if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
					t.Fatalf("parse the operator answer: %v, body %s", err, response.Body)
				}
				if response.Code != wantStatus || !strings.Contains(refusal.Message, wantMessage) {
					t.Errorf("operator refused with %d and %q, want %d and %q", response.Code, refusal.Message, wantStatus, wantMessage)
				}
				token := mustClaimToken(t, selected, row.role)
				if c, found, err := claims.ReadClaim(t.Context(), token); err != nil || found {
					t.Errorf("read the refused claim %s: found %t, value %+v, error %v", token, found, c, err)
				}
			})
		}
	}
	t.Run("selection_conflict", func(t *testing.T) {
		check(t, http.StatusConflict, "remove its key")
	})
	t.Run("unread_admission", func(t *testing.T) {
		if _, err := pool.Exec(ctx, "alter table processed_events rename to processed_events_unreadable"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(ctx, "alter table processed_events_unreadable rename to processed_events"); err != nil {
				t.Fatal(err)
			}
		})
		check(t, http.StatusInternalServerError, `"processed_events"`)
	})
	kept, err := store.ReadOnly(ctx, pool, "read the blocked operator tree", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		_, found, err := records.TreeLifecycle(ctx, tx, project, selected)
		return found, err
	})
	if err != nil || kept || len(rt.Calls()) != 0 {
		t.Errorf("refused requests kept a tree %t, runtime calls %v, error %v", kept, rt.Calls(), err)
	}
}

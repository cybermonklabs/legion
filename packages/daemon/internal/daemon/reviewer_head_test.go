package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func planRolesFixture(issue string, planned map[claim.Role]stepplan.Type, unread *error) (stepplan.Deployment, planRoleReader) {
	deployment := config.Config{}.Deployment()
	return deployment, func(_ context.Context, asked string, role claim.Role) (record.PlanRole, bool, error) {
		if unread != nil && *unread != nil {
			return record.PlanRole{}, false, *unread
		}
		typ, defined := planned[role]
		if asked != issue || !defined {
			return record.PlanRole{}, false, nil
		}
		return record.PlanRole{Issue: issue, Role: string(role), Type: typ, Prompt: "# " + string(role)}, true, nil
	}
}

func reviewsOf(t *testing.T, sup *supervisor, issue string, role claim.Role) bool {
	t.Helper()
	var commits stepplan.RoleCommits
	if sup != nil {
		commits = sup.deps.RoleCommits
	}
	reviews, err := commits.ReviewsRecordedHead(t.Context(), issue, role)
	if err != nil {
		t.Fatalf("read whether the %s of %s reviews a recorded head: %v", role, issue, err)
	}
	return reviews
}

func seedRoleStep(t *testing.T, pool *store.Pool, records record.Store, role claim.Role, typ stepplan.Type) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: "LEGION-208", Generation: 1, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "plan-artifact", GivenBy: mustClaimToken(t, "LEGION-208", claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: "LEGION-208", Generation: 1, Task: "a", PlanVersion: 1, State: record.TaskWaiting}
		steps := []record.PlanStep{{Issue: "LEGION-208", Generation: 1, Task: "a", Position: 1, Role: string(role), Type: typ}}
		return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the %s's plan: %v", role, err)
	}
}

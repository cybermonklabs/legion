package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestRetroLeaseFollowsTheRecordedIssueMode(t *testing.T) {
	t.Parallel()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	repo := ghrepo.MustParse("legion/widgets")
	bundles := appauth.GitHubBundles(outboxTokens{}, func(r ghrepo.Repository) bool { return r == repo },
		ghrepo.Renames{}, nil, nil, leaseRoleApps(pool), quietLogger())
	for _, row := range []struct {
		issue, mode, wantToken string
		wantApp                appauth.AppRole
		planDefinesRetro       bool
	}{
		{"LEGION-301", "a1", "outbox-token", appauth.Implement, true},
		{"LEGION-302", "a2", "outbox-token-read", appauth.Review, true},
		{"LEGION-303", "a2", "outbox-token-read", appauth.Review, false},
		{"LEGION-304", "a1", "", "", false},
	} {
		t.Run(row.issue, func(t *testing.T) {
			putOutboxIssue(t, pool, records, record.Issue{Key: row.issue, Project: "LEGION", Tree: row.issue,
				Repo: repo.String(), GitHubRepo: repo.String(), DefaultBranch: "main", Title: "retro lease",
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A"})
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: row.issue, Project: "LEGION",
					Status: "in_progress", Mode: row.mode, RunEpoch: 1, ModeEpoch: 1, Revision: 1, AppliedEventSeq: 1}); err != nil || !row.planDefinesRetro {
					return err
				}
				version := record.PlanVersion{Issue: row.issue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, row.issue, claim.RoleArchitect), GivenAt: time.Now().UTC()}
				if err := records.PutPlan(ctx, tx, version, nil, nil); err != nil {
					return err
				}
				return records.PutPlanRoles(ctx, tx, row.issue, 1, 1, []record.PlanRole{{Issue: row.issue, Generation: 1,
					PlanVersion: 1, Role: string(claim.RoleRetro), Type: stepplan.TypeImplementation, Prompt: "# Plan-defined retro"}})
			}); err != nil {
				t.Fatal(err)
			}
			bundle, err := bundles().Bundle(t.Context(), row.issue, claim.RoleRetro, repo)
			if row.wantApp == "" {
				if !errors.Is(err, appauth.ErrRoleNotDefined) {
					t.Errorf("undeclared A1 retro returned %v, want ErrRoleNotDefined", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			dir := bundle.Dirs[repo.Owner()]
			lease, err := ghconfig.TokenFromHosts([]byte(dir.Hosts))
			if err != nil || lease != row.wantToken || dir.App != string(row.wantApp) {
				t.Errorf("retro on %s received app %q and expected lease %t (parse error %v); want %q with expected lease", row.mode, dir.App, lease == row.wantToken, err, row.wantApp)
			}
		})
	}
}

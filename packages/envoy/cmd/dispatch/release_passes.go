package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type releasePass struct {
	Name      string
	DoneCheck string // The durable state readiness reads after this pass.
	Run       func(ctx context.Context, env releasePassEnv) error
}

type releasePassEnv struct {
	Database             *store.Store
	Build                string
	HoldDecisionsStep    bool
	DecisionStep         *docs.DecisionStep
	ParentStatusRule     bool
	ParentStatusDeps     api.Deps
	ParentStatusLeases   duty.Leases
	ProjectOwnerFallback string
	WebDistDir           string
	DashboardTimeout     time.Duration
	DashboardPublished   *dashboard.Published // Optional result for the server's build registry.
	FailOnPruneError     bool
}

// releasePasses lists the passes a release must complete before it serves. Other boot passes
// and background work do not gate release readiness.
var releasePasses = []releasePass{
	{
		Name:      readiness.PassDocumentSearchFill,
		DoneCheck: "document_search_backfill records done",
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillDocumentSearch(ctx)
			if err == nil && filled > 0 {
				slog.Info("dispatch: filled document_search for the documents stored before this release", "rows", filled)
			}
			return err
		},
	},
	{
		Name:      readiness.PassSessionTitlesFill,
		DoneCheck: "session_titles_backfill is empty",
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillSessionTitles(ctx)
			if err == nil && filled > 0 {
				slog.Info("dispatch: filled session_titles for the events stored before this release", "rows", filled)
			}
			return err
		},
	},
	{
		Name:      readiness.PassDecisionsPhase1,
		DoneCheck: "release_pass_receipts records completion for this release build, unless the decisions step is held",
		Run: func(ctx context.Context, env releasePassEnv) error {
			if env.HoldDecisionsStep {
				return nil
			}
			if err := env.DecisionStep.Boot(ctx); err != nil {
				return err
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassDecisionsPhase1, env.Build)
		},
	},
	{
		Name:      readiness.PassParentStatusFix,
		DoneCheck: "parent_status_fix has a record when the parent status rule is on",
		Run: func(ctx context.Context, env releasePassEnv) error {
			return api.RunParentStatusFix(store.WithTransactionTracking(ctx), env.ParentStatusDeps, env.ParentStatusLeases, env.ParentStatusRule)
		},
	},
	{
		Name:      readiness.PassProjectOwners,
		DoneCheck: "no project has a null owner",
		Run: func(ctx context.Context, env releasePassEnv) error {
			return store.EnsureProjectOwners(store.WithTransactionTracking(ctx), env.Database.Pool, env.ProjectOwnerFallback, giveOwnerlessProject)
		},
	},
	{
		Name:      readiness.PassDashboardAssets,
		DoneCheck: "the dashboard build and every link to its assets are stored when the dist holds index.html",
		Run:       runReleaseDashboard,
	},
}

func runReleaseDashboard(ctx context.Context, env releasePassEnv) error {
	ctx, cancel := context.WithTimeout(store.WithTransactionTracking(ctx), env.DashboardTimeout)
	defer cancel()
	pool := env.Database.Pool
	published, err := dashboard.Publish(ctx, pool, env.WebDistDir, buildCommit)
	switch {
	case errors.Is(err, dashboard.ErrNoBuild):
		slog.Info("dispatch: no dashboard build to publish: the web dist holds no index.html", "dir", env.WebDistDir)
	case err != nil:
		return err
	default:
		slog.Info("dispatch: published dashboard assets", "build", published.Build, "entry", published.Entry,
			"assets", published.Assets, "written", published.Written)
	}
	if env.DashboardPublished != nil {
		*env.DashboardPublished = published
	}

	// Keep the builds still served by live processes. The build just published is among the
	// newest because Publish renewed its last_started_at; this process is not registered yet.
	pruned, err := pruneReleaseDashboard(ctx, pool)
	if err != nil {
		if env.FailOnPruneError {
			return fmt.Errorf("prune dashboard builds: %w", err)
		}
		slog.Error("dispatch: prune dashboard builds", "error", err)
		return nil
	}
	slog.Info("dispatch: pruned dashboard builds", "builds", pruned.Builds, "assets", pruned.Assets)
	return nil
}

func pruneReleaseDashboard(ctx context.Context, pool *store.Pool) (dashboard.Pruned, error) {
	live, err := api.LiveDashboardBuilds(ctx, pool)
	if err != nil {
		return dashboard.Pruned{}, err
	}
	return dashboard.Prune(ctx, pool, live)
}

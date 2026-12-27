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
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/projectowners"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

type releasePass struct {
	Name string
	Run  func(ctx context.Context, env releasePassEnv) error
}

func (p releasePass) run(ctx context.Context, env releasePassEnv) error {
	return p.Run(ctx, env)
}

type releasePassEnv struct {
	Database             *store.Store
	Build                string
	HoldDecisionsStep    bool
	DecisionStep         *docs.DecisionStep
	ParentStatusDeps     api.Deps
	ProjectOwnerFallback string
	WebDistDir           string
	DashboardTimeout     time.Duration
	FailOnPruneError     bool
}

const (
	documentSearchReleasePass = iota
	sessionTitlesReleasePass
	issueLastEventReleasePass
	versionCountsReleasePass
	taskRunStartsReleasePass
	issueSessionsReleasePass
	agentProjectionReleasePass
	userAgentUnreadReleasePass
	commentAnchorArtifactsReleasePass
	commentScopeFactsReleasePass
	decisionsReleasePass
	parentStatusReleasePass
	projectOwnersReleasePass
	dashboardReleasePass
)

var releasePasses = [...]releasePass{
	documentSearchReleasePass: {
		Name: readiness.PassDocumentSearchFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillDocumentSearch(ctx, dispatchversions.HeadForm)
			if err == nil && filled > 0 {
				slog.Info("dispatch: filled document_search for the documents stored before this release", "rows", filled)
			}
			return err
		},
	},
	sessionTitlesReleasePass: {
		Name: readiness.PassSessionTitlesFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillSessionTitles(ctx)
			if err == nil && filled > 0 {
				slog.Info("dispatch: filled session_titles for the events stored before this release", "rows", filled)
			}
			return err
		},
	},
	issueLastEventReleasePass: {
		Name: readiness.PassIssueLastEventFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillIssueLastEventIDs(ctx)
			if err != nil {
				return err
			}
			if filled > 0 {
				slog.Info("dispatch: filled issue_last_event for the events stored before this release", "rows", filled)
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassIssueLastEventFill, env.Build)
		},
	},
	versionCountsReleasePass: {
		Name: readiness.PassVersionCountsFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := store.FillVersionCounts(ctx, env.Database.Pool)
			if err != nil {
				return err
			}
			if filled > 0 {
				slog.Info("dispatch: filled artifact_version_counts for the artifacts stored before this release", "rows", filled)
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassVersionCountsFill, env.Build)
		},
	},
	taskRunStartsReleasePass: {
		Name: readiness.PassTaskRunStartsFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := store.FillReadableTaskRunStarts(poolguard.WithTransactionTracking(ctx), env.Database.Pool)
			if err != nil {
				return err
			}
			if filled > 0 {
				slog.Info("dispatch: filled task run starts for stored document versions", "rows", filled)
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassTaskRunStartsFill, env.Build)
		},
	},
	issueSessionsReleasePass: {
		Name: readiness.PassIssueSessionsFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillIssueSessions(ctx)
			if err == nil && filled > 0 {
				slog.Info("dispatch: filled issue_sessions", "rows", filled)
			}
			return err
		},
	},
	agentProjectionReleasePass: {
		Name: readiness.PassAgentProjectionFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillAgentProjection(ctx)
			if err != nil {
				return err
			}
			if filled > 0 {
				slog.Info("dispatch: filled agent_activity for the sessions stored before this release", "sessions", filled)
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassAgentProjectionFill, env.Build)
		},
	},
	userAgentUnreadReleasePass: {
		Name: readiness.PassUserAgentUnreadFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillUserAgentUnread(ctx)
			if err != nil {
				return err
			}
			if filled > 0 {
				slog.Info("dispatch: filled user_agent_unread for the direct conversations stored before this release", "pairs", filled)
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassUserAgentUnreadFill, env.Build)
		},
	},
	commentAnchorArtifactsReleasePass: {
		Name: readiness.PassCommentAnchorArtifactsFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			passed, err := env.Database.FillCommentAnchorArtifacts(ctx)
			if err != nil {
				return err
			}
			if passed > 0 {
				slog.Info("dispatch: filled comment_anchor_artifacts for the comments stored before this release", "comments", passed)
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassCommentAnchorArtifactsFill, env.Build)
		},
	},
	commentScopeFactsReleasePass: {
		Name: readiness.PassCommentScopeFactsFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			passed, err := env.Database.FillCommentScopeFacts(ctx)
			if err != nil {
				return err
			}
			if passed > 0 {
				slog.Info("dispatch: filled comment_scope_facts for the comments stored before this release", "comments", passed)
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassCommentScopeFactsFill, env.Build)
		},
	},
	decisionsReleasePass: {
		Name: readiness.PassDecisionsPhase1,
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
	parentStatusReleasePass: {
		Name: readiness.PassParentStatusRepair,
		Run: func(ctx context.Context, env releasePassEnv) error {
			if !env.ParentStatusDeps.ParentStatusRule.On() {
				return nil
			}
			if err := api.RunParentStatusRepairAtBoot(poolguard.WithTransactionTracking(ctx), env.ParentStatusDeps); err != nil {
				return err
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassParentStatusRepair, env.Build)
		},
	},
	projectOwnersReleasePass: {
		Name: readiness.PassProjectOwners,
		Run: func(ctx context.Context, env releasePassEnv) error {
			return projectowners.EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), env.Database.Pool, env.ProjectOwnerFallback, giveOwnerlessProject)
		},
	},
	dashboardReleasePass: {
		Name: readiness.PassDashboardAssets,
		Run:  runReleaseDashboard,
	},
}

func runReleaseDashboard(ctx context.Context, env releasePassEnv) error {
	ctx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(ctx), env.DashboardTimeout)
	defer cancel()
	pool := env.Database.Pool
	published, err := dashboard.Publish(ctx, pool, env.WebDistDir)
	switch {
	case errors.Is(err, dashboard.ErrNoBuild):
		slog.Info("dispatch: no dashboard build to publish: the web dist holds no index.html", "dir", env.WebDistDir)
	case err != nil:
		return err
	default:
		slog.Info("dispatch: published dashboard assets", "build", published.Build, "entry", published.Entry,
			"assets", published.Assets, "written", published.Written)
	}

	pruned, err := dashboard.Prune(ctx, pool)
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

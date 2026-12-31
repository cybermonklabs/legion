package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/projectowners"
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
	ParentStatusDeps     core.Deps
	ProjectOwnerFallback string
	Events               *events.Broker
	WebDistDir           string
	DashboardTimeout     time.Duration
	FailOnPruneError     bool
}

const (
	issueLastEventReleasePass = iota
	versionCountsReleasePass
	agentProjectionReleasePass
	userAgentUnreadReleasePass
	personAnswersReleasePass
	workflowStepOrderReleasePass
	workflowTaskAttemptKeysReleasePass
	decisionsReleasePass
	parentStatusReleasePass
	projectOwnersReleasePass
	dashboardReleasePass
)

var releasePasses = [...]releasePass{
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
	personAnswersReleasePass: {
		Name: readiness.PassPersonAnswersFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := store.FillPersonAnswers(ctx, env.Database.Pool)
			if err != nil {
				return err
			}
			if filled > 0 {
				slog.Info("dispatch: filled person_answers for the answers and replies stored before this release", "rows", filled)
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassPersonAnswersFill, env.Build)
		},
	},
	workflowStepOrderReleasePass: {
		Name: readiness.PassWorkflowStepOrderFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			return env.Database.FillWorkflowStepOrder(ctx)
		},
	},
	workflowTaskAttemptKeysReleasePass: {
		Name: readiness.PassWorkflowTaskAttemptKeysFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			return env.Database.FillWorkflowTaskAttemptKeys(ctx)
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
			if err := usecases.RunParentStatusRepairAtBoot(poolguard.WithTransactionTracking(ctx), env.ParentStatusDeps); err != nil {
				return err
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassParentStatusRepair, env.Build)
		},
	},
	projectOwnersReleasePass: {
		Name: readiness.PassProjectOwners,
		Run: func(ctx context.Context, env releasePassEnv) error {
			return projectowners.EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), env.Database.Pool, env.ProjectOwnerFallback, giveOwnerlessProject(env.Events))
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

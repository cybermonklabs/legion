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
	ParentStatusDeps     core.Deps
	ProjectOwnerFallback string
	Events               *events.Broker
	WebDistDir           string
	DashboardTimeout     time.Duration
	FailOnPruneError     bool
}

const (
	movedPostsCopyReleasePass = iota
	movedPostWritersReleasePass
	attemptSendsReleasePass
	workflowStepOrderReleasePass
	workflowTaskAttemptKeysReleasePass
	personNodesReleasePass
	parentStatusReleasePass
	projectOwnersReleasePass
	dashboardReleasePass
)

var releasePasses = [...]releasePass{
	movedPostsCopyReleasePass: {
		Name: readiness.PassMovedPostsCopy,
		Run: func(ctx context.Context, env releasePassEnv) error {
			return copyMovedPosts(ctx, env.Database)
		},
	},
	movedPostWritersReleasePass: {
		Name: readiness.PassMovedPostWritersCopy,
		Run: func(ctx context.Context, env releasePassEnv) error {
			done, err := store.CopyMovedPostWriters(ctx, env.Database.Pool)
			if err != nil {
				return err
			}
			if !done.Whole {
				slog.Warn("dispatch: the pass left comments or attempts without what their messages say about their writers, and the next release runs it again",
					"pass", readiness.PassMovedPostWritersCopy, "rows", done.Copied, "stopped_at", done.Stuck)
				return nil
			}
			if err := readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassMovedPostWritersCopy, env.Build); err != nil {
				return err
			}
			slog.Info("dispatch: every comment and attempt has what its message says about its writer, and the pass has its receipt",
				"pass", readiness.PassMovedPostWritersCopy, "rows", done.Copied)
			return nil
		},
	},
	attemptSendsReleasePass: {
		Name: readiness.PassAttemptSendsCopy,
		Run: func(ctx context.Context, env releasePassEnv) error {
			ended, err := readiness.PassEnded(ctx, env.Database.Pool, readiness.PassAttemptSendsCopy)
			if err != nil || ended {
				return err
			}
			started := time.Now()
			copied, err := store.CopyAttemptSends(ctx, env.Database.Pool)
			if err != nil {
				return err
			}
			if err := readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassAttemptSendsCopy, env.Build); err != nil {
				return err
			}
			slog.Info("dispatch: every attempt has its place in the queue and the ends of its kept copies, and the pass has its receipt",
				"pass", readiness.PassAttemptSendsCopy, "attempts", copied.Queued, "attempts_with_ended_copies", copied.Ended, "duration", time.Since(started))
			return nil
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
	personNodesReleasePass: {
		Name: readiness.PassPersonNodesFromRecords,
		Run: func(ctx context.Context, env releasePassEnv) error {
			ended, err := readiness.PassEnded(ctx, env.Database.Pool, readiness.PassPersonNodesFromRecords)
			if err != nil {
				return err
			}
			if !ended {
				filled, err := store.FillPersonNodes(ctx, env.Database.Pool)
				if err != nil {
					return err
				}
				slog.Info("dispatch: gave the older attempts the time at which they reached their sessions", "pass", readiness.PassPersonNodesFromRecords, "attempts", filled.Attempts)
				for rank, person := range filled.People {
					level := slog.LevelInfo
					if person.Left > 0 {
						level = slog.LevelWarn
					}
					slog.Log(ctx, level, "dispatch: compared the person_nodes of one person with what says whom each comment reached",
						"pass", readiness.PassPersonNodesFromRecords, "rank", rank+1, "rows", person.Rows, "added", person.Added, "changed", person.Changed,
						"removed", person.Removed, "removed_direct_posts", person.Direct, "still_differ", person.Left)
				}
			}
			return readiness.RecordPassReceipt(ctx, env.Database.Pool, readiness.PassPersonNodesFromRecords, env.Build)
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

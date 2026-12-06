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
	Name string
	Run  func(ctx context.Context, env releasePassEnv) error
}

// run executes a pass that opens and finishes its own transactions before returning. It is the
// named function that internal/dispatch/api's copy-lock guard lists in ownTransactionFunctions:
// the passes are function literals, so a call of Run itself would read to the guard as one
// transaction with its caller's later passes.
func (p releasePass) run(ctx context.Context, env releasePassEnv) error {
	return p.Run(ctx, env)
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
	FailOnPruneError     bool
}

const (
	documentSearchReleasePass = iota
	sessionTitlesReleasePass
	issueSessionsReleasePass
	decisionsReleasePass
	parentStatusReleasePass
	projectOwnersReleasePass
	dashboardReleasePass
)

// releasePasses lists the passes a release must complete before it serves: `envoy-dispatch
// migrate` runs each in this order, and a step-off boot runs each before it listens.
// readiness.Check keeps one done read per readiness.Pass* name for `migrate wait` and /readyz.
// TestMigrateWaitTimesOutNamingEveryMissingPrerequisite cross-checks the two lists.
// Other boot passes and background work do not gate release readiness.
var releasePasses = [...]releasePass{
	// document_search (migration 20261101182447) holds each document's latest search vector,
	// 20261101182454's trigger keeps it in step from the deploy on, and this fills it for the
	// documents stored before that, in committed batches, rather than as migration
	// 20261101182501: one transaction over artifact_versions measured 35.5 s on a
	// production-shaped database, and the trigger makes every concurrent version write to a
	// document the pass has already written wait that whole transaction out. A failure fails the
	// release: this release's search reads document_search alone, so a process that served with
	// the table unfilled would answer a search with documents missing, while the release before
	// it keeps serving. The fill is done when document_search_backfill records done.
	documentSearchReleasePass: {
		Name: readiness.PassDocumentSearchFill,
		Run: func(ctx context.Context, env releasePassEnv) error {
			filled, err := env.Database.FillDocumentSearch(ctx)
			if err == nil && filled > 0 {
				slog.Info("dispatch: filled document_search for the documents stored before this release", "rows", filled)
			}
			return err
		},
	},
	// session_titles (migration 20261117100008) holds each session's newest stamped title,
	// 20261117100015's trigger keeps it in step from the deploy on, and this fills it for the
	// events stored before that, in committed batches, for document_search's reason above
	// (20261117100016's comment). The release before reads titles from events, and the trigger
	// stores the titles its processes write, so they serve while this runs. A failure fails the
	// release: with the table unfilled, delivery.ResolveSessionTitles would name every earlier
	// session by its id. The fill is done when session_titles_backfill is empty.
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
	// issue_sessions (migration 20261204124950) holds each (issue, session) pair named by a
	// session event with its earliest created_at, 20261204124951's triggers keep it in step from
	// the deploy on, and this fills it for the events stored before that, in committed batches
	// (20261204124952's comment). Its two readers are the Legion facts consumer (legionfacts.Run)
	// and the Legion board's PhaseWorkOf, so it must finish before either starts. A step-off boot
	// runs this pass before it starts the consumer or listens. A step-on boot waits on
	// gate.prerequisites in main before constructing the application or starting the consumer:
	// readiness.Check requires issue_sessions_fill to be empty, even with no dashboard index.
	// The release before reads events and never issue_sessions, so it serves while this runs.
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
	// The decisions step's first phase (docs.DecisionStep.Boot): every asks and ask_followers row
	// the release before wrote is stated on its ask's node and marked, in committed batches. A
	// reading's check of its ask takes the answer from the node, which reads an ask the backfill
	// has not stated as open, so a failure fails the release. The pass then records its end for
	// this release build (release_pass_receipts), which readiness reads rather than
	// graphcensus.AsksOwed: a process of an older build keeps writing rows AsksOwed counts, and a
	// row written after the receipt is the work of the serving process's decisionStep.Run tick.
	// The receipt marks completion. Under the test hold (DISPATCH_TEST_HOLD_DECISIONS_STEP)
	// nothing runs or is recorded, and readiness does not check for the receipt.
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
	// R25's one-time fix, with DISPATCH_PARENT_STATUS_RULE on: one process unlinks each open issue
	// from its done parent and moves each not-started ancestor of an issue in work to in_progress,
	// under the lease parent-status-fix, and records that it ran. It runs before any write a server
	// of this release takes. The row in parent_status_fix marks completion; with the setting off
	// the pass reads and writes nothing, and readiness does not check for the row.
	parentStatusReleasePass: {
		Name: readiness.PassParentStatusFix,
		Run: func(ctx context.Context, env releasePassEnv) error {
			return api.RunParentStatusFix(store.WithTransactionTracking(ctx), env.ParentStatusDeps, env.ParentStatusLeases, env.ParentStatusRule)
		},
	},
	// Every project has an owner: a project the access migration left with none is given to
	// DISPATCH_PROJECT_OWNER_FALLBACK's full member, recorded as an operator's grant is
	// (giveOwnerlessProject), and while one still has none the pass fails, naming each project and
	// both repairs. The grant appends events, so it runs after the parent status fix.
	projectOwnersReleasePass: {
		Name: readiness.PassProjectOwners,
		Run: func(ctx context.Context, env releasePassEnv) error {
			return store.EnsureProjectOwners(store.WithTransactionTracking(ctx), env.Database.Pool, env.ProjectOwnerFallback, giveOwnerlessProject)
		},
	},
	// The build's assets are in the database before any process of this build serves, so a page
	// of this build that another process serves, during a rolling update or a rollback, finds its
	// chunks there (dashboard.Store). The pass is done when the build and every asset link are
	// stored, or when the dist has no index.html. runReleaseDashboard says what a failed prune does.
	dashboardReleasePass: {
		Name: readiness.PassDashboardAssets,
		Run:  runReleaseDashboard,
	},
}

func runReleaseDashboard(ctx context.Context, env releasePassEnv) error {
	ctx, cancel := context.WithTimeout(store.WithTransactionTracking(ctx), env.DashboardTimeout)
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

	// Keep the builds still served by live processes. The build just published is among the
	// newest because Publish renewed its last_started_at; this process is not registered yet.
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

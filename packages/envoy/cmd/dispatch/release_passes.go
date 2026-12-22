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

// run executes a pass that opens and finishes its own transactions before returning. It is the
// named function that the copy-lock analyzer lists in copylockorder.OwnTransactionFunctions:
// the passes are function literals, so a call of Run itself would read to the guard as one
// transaction with its caller's later passes.
func (p releasePass) run(ctx context.Context, env releasePassEnv) error {
	return p.Run(ctx, env)
}

type releasePassEnv struct {
	Database          *store.Store
	Build             string
	HoldDecisionsStep bool
	DecisionStep      *docs.DecisionStep
	// ParentStatusDeps is the API dependencies the parent status repair writes through, with the
	// rule (api.NewParentStatusRule) it repairs for; the zero value lists no project.
	ParentStatusDeps     api.Deps
	ProjectOwnerFallback string
	WebDistDir           string
	DashboardTimeout     time.Duration
	FailOnPruneError     bool
}

const (
	documentSearchReleasePass = iota
	sessionTitlesReleasePass
	versionCountsReleasePass
	issueSessionsReleasePass
	agentProjectionReleasePass
	userAgentUnreadReleasePass
	commentAnchorArtifactsReleasePass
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
			filled, err := env.Database.FillDocumentSearch(ctx, dispatchversions.HeadForm)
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
	// artifact_version_counts (migration 20261203071000) holds each artifact's version count, kept
	// by 20261203071001's database triggers from the deploy on, so processes of the release before
	// keep it while this runs, and this stores a row for each artifact that has none, in committed
	// batches: one whose versions were all written before the triggers, or one with no version
	// written since its creation, an artifact made after the triggers that has no version yet among
	// them. An artifact with no row is counted by each reader with count(*), so the fill moves no
	// answer, but it is finished before this build serves and its failure fails the release, which
	// leaves the release before serving. No read of the tables can say the fill is done, since an
	// artifact made after the fill with no version yet has no row, so the pass records its end for
	// this release build (release_pass_receipts), which readiness reads.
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
	// issue_sessions (migration 20261204124950) holds each (issue, session) pair named by a
	// session event with its earliest created_at, 20261204124951's triggers keep it in step from
	// the deploy on, and this fills it for the events stored before that, in committed batches
	// (20261204124952's comment). Its two readers are the Legion facts consumer (legionfacts.Run)
	// and the Legion board's PhaseWorkOf, so it must finish before either starts. A step-off boot
	// runs this pass before it starts the consumer or listens.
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
	// agent_activity and agent_roster (migrations 20261218171501 and 20261218171505) hold each
	// session's open asks and newest activity and the stored roster's sessions, the agents lists'
	// reads; their triggers keep them in step from the deploy on, and this fills them for the
	// events, asks and roster row stored before, in committed batches, for document_search's reason
	// above. A failure fails the release, which leaves the release before serving: it reads the live
	// counts, while with the tables unfilled both versions of the agents list would answer every
	// earlier session with no open ask and no activity. The pass records its end for this release
	// build (release_pass_receipts), which readiness reads.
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
	// user_agent_unread (migration 20261218171506) holds each person's kept count of each session's
	// unread direct replies, read by GET /api/v1/me/agents/state and GET /api/v2/me/marks; its
	// triggers keep it in step from the deploy on, and this fills it for the direct conversations
	// stored before, in committed batches, for document_search's reason above. A failure fails the
	// release, which leaves the release before serving: it runs the live walk, while with the table
	// unfilled both endpoints would answer zero unread replies for every earlier conversation. The
	// pass records its end for this release build (release_pass_receipts), which readiness reads.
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
	// comment_anchor_artifacts (migration 20261218171513) holds the document each anchored comment of
	// an issue is anchored in, read by GET /api/v2/issues/{key}/comments?artifact= through its index;
	// its triggers keep it on every write of a comment from the deploy on, and this fills it for the
	// comments stored before, in committed batches, for document_search's reason above. A failure
	// fails the release, which leaves the release before serving: it reads the anchor itself, while
	// with the table unfilled the list would answer none of the earlier comments. The pass records
	// its end for this release build (release_pass_receipts), which readiness reads.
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
	// The parent status repair (api.RunParentStatusRepairAtBoot), with projects in
	// DISPATCH_PARENT_STATUS_RULE_PROJECTS: each closed issue of a listed project with an open
	// issue below it is reopened through the PATCH's write core, as a person's reopen is, before
	// any process of this release serves. It runs on every run, also where this build's receipt is
	// recorded already: what it finds was left by a process of an older build, or of a build a
	// rollback restored, and a roll forward to a build whose receipt stands must still repair it.
	// Two runs at once are safe, since each reopen checks the issue again under its owner lock. It
	// then records its end for this release build (release_pass_receipts), which readiness reads
	// while a project is listed. With no project listed it reads, writes and records nothing.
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
	// Every project has an owner: a project the access migration left with none is given to
	// DISPATCH_PROJECT_OWNER_FALLBACK's full member, recorded as an operator's grant is
	// (giveOwnerlessProject), and while one still has none the pass fails, naming each project and
	// both repairs. The grant appends events, so it runs after the parent status repair, which can
	// take the copy lock.
	projectOwnersReleasePass: {
		Name: readiness.PassProjectOwners,
		Run: func(ctx context.Context, env releasePassEnv) error {
			return projectowners.EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), env.Database.Pool, env.ProjectOwnerFallback, giveOwnerlessProject)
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

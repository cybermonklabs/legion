package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const migrateUsage = "Usage: envoy-dispatch migrate [--help] | migrate wait [--timeout <duration>]"

func migrateCommand(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	wait := len(args) > 0 && args[0] == "wait"
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		if !printCommandOutput(stdout, "%s\n", migrateUsage) {
			return 1
		}
		return 0
	}
	timeout := 30 * time.Minute
	if wait {
		flags := flag.NewFlagSet("migrate wait", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		flags.DurationVar(&timeout, "timeout", timeout, "how long to wait for the release prerequisites")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || timeout <= 0 {
			printCommandOutput(stderr, "%s\n", migrateUsage)
			return 2
		}
	} else if len(args) != 0 {
		printCommandOutput(stderr, "%s\n", migrateUsage)
		return 2
	}
	if wait {
		return migrateWait(ctx, env, timeout, stderr)
	}
	boot, cfg, problems := collectConfig(env, processEnvironNames())
	if !printConfigCheck(problems, stdout, stderr) {
		return 1
	}
	serverURL := ""
	if cfg.Dispatch != nil {
		serverURL = cfg.Dispatch.ServerURL
	}
	if err := migrateRelease(ctx, boot, serverURL, stdout); err != nil {
		printCommandOutput(stderr, "migrate: %v\n", err)
		return 1
	}
	return 0
}

// migrateRelease runs release work without starting any part of the serving process.
func migrateRelease(ctx context.Context, boot bootConfig, serverURL string, stdout io.Writer) error {
	database, err := store.Open(ctx, boot.DatabaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", explainMigrateError(err))
	}
	ensureMovedCommentVectorPartitions(ctx, database)
	// A text_trees a rollback left plain under recorded partitioning migrations fails the step, so
	// the rollout stops before any pod of this build starts; the error names the recovery.
	if err := store.CheckTextTreesPartitioned(ctx, database.Pool, buildCommit); err != nil {
		return err
	}
	// This build's display-tree partition is made before its pods serve, since a step-on process runs
	// no ensure at boot. A failure only logs: a step-off boot tries again, and in a step-on
	// process the first store at the version makes a missing partition, whenever that store comes,
	// and the display tree fill, once the process is ready, repairs a pending one.
	if err := ensureTextTreePartitionAtBoot(ctx, database.Pool, pmdoc.DisplayTreeVersionNow(), textTreePartitionBootWindow); err != nil {
		slog.Error(textTreePartitionBootFailedLine, "error", err, "version", pmdoc.DisplayTreeVersionNow())
	}
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		return fmt.Errorf("install the block schema from the store: %w", err)
	}
	build, err := releaseBuild()
	if err != nil {
		return err
	}
	env := releasePassEnv{
		Database: database, Build: build,
		HoldDecisionsStep: boot.HoldDecisionsStep, DecisionStep: docs.NewDecisionStep(database, buildCommit, nil),
		ProjectOwnerFallback: boot.ProjectOwnerFallback,
		DashboardTimeout:     dashboardPublishTimeout, FailOnPruneError: true,
	}
	// A key that no project has refuses the run before any pass, as it refuses a server's start.
	rule, err := api.NewParentStatusRule(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ParentStatusRuleProjects)
	if err != nil {
		return fmt.Errorf("%s: %w", readiness.PassParentStatusRepair, err)
	}
	if rule.On() {
		// Each reopen of the repair restores asks as a person's reopen does, so it writes with
		// what that path reads of the serving process's API dependencies: the document service,
		// the broker, the server's origins, by which a restored ask's references are read, and
		// The Spec's form, by which a restored approval request is judged.
		broker := events.NewBroker()
		documents, origins := newDocumentService(boot, serverURL, docs.Deps{
			Store: database, Events: broker, BuildCommit: buildCommit,
		})
		defer func() { _ = documents.Shutdown(context.Background()) }()
		form, err := api.NewSpecForm(boot.SpecRoots, origins, documents)
		if err != nil {
			return fmt.Errorf("%s: read the roots of The Spec: %w", readiness.PassParentStatusRepair, err)
		}
		env.ParentStatusDeps = api.Deps{
			Store: database, Docs: documents, Events: broker, ParentStatusRule: rule,
			Origins: origins, SpecForm: form, TestHooksEnabled: boot.TestHooksEnabled,
		}
	}
	for _, pass := range releasePasses {
		if pass.Name == readiness.PassDashboardAssets {
			outside, err := database.AsksOutsideAnchorArtifactIndex(ctx)
			if err != nil {
				return fmt.Errorf("AsksOutsideAnchorArtifactIndex: %w", err)
			}
			if _, err := fmt.Fprintf(stdout, "migrate: AsksOutsideAnchorArtifactIndex count=%d\n", outside); err != nil {
				return fmt.Errorf("write the AsksOutsideAnchorArtifactIndex count: %w", err)
			}
			env.WebDistDir, err = defaultWebDistDir(boot.WebDist)
			if err != nil {
				return fmt.Errorf("%s: resolve dashboard directory: %w", pass.Name, err)
			}
		}
		if err := pass.run(ctx, env); err != nil {
			return fmt.Errorf("%s: %w", pass.Name, err)
		}
	}
	// The search indexes, which a step-on process builds none of before it is ready, are built
	// here where search_items is small, so its processes answer a search of the present from their
	// first request, and past searchIndexSyncLimit are left to the serving processes, which build
	// them in the background once they are ready. They are built after the release passes, so
	// neither `migrate wait` nor /readyz, which read the record the passes write, waits for them,
	// and their outcome never fails the step (buildSearchIndexesWhereSmall).
	buildSearchIndexesWhereSmall(ctx, database, boot.SearchIndexBackground, searchIndexLines{
		built: searchIndexesMigrateBuiltLine, background: searchIndexesMigrateBackgroundLine,
		readFailed: searchIndexesMigrateReadFailedLine,
		sizeFailed: searchIndexesMigrateSizeFailedLine, buildFailed: searchIndexesMigrateBuildFailedLine,
	})
	if _, err := fmt.Fprintf(stdout, "migrate: completed release build %s\n", build); err != nil {
		return fmt.Errorf("write the release completion message: %w", err)
	}
	return nil
}

// copiedBlockTextsBudget bounds the drain to a share of the migrate Job's deadline (infra's
// migrateDeadlineSeconds), which also covers the migrations and the release passes while this
// build's pods wait for the Job. The drain only shortens how long a base process reads a copied
// post's blocks with no text, and release 1's texts arm records whatever it leaves.
const copiedBlockTextsBudget = 5 * time.Minute

// copyMovedPosts is the copy's release pass: the copy of the moved posts (store.CopyMovedPosts),
// then the drain of the block texts it queued (docs.DrainCopiedBlockTexts) for budget at most, then
// the copy's done mark, which readiness reads, so no process of this build serves before the drain
// ends or gives up. A failed or cut drain is logged and the pass goes on: release 1's texts arm, in
// the moved posts' tick, records the revisions left. A copy already done costs the one read of its
// record and sends no other statement, on a message table or on the drain's queue, so the pass runs
// on a schema that has dropped either.
func copyMovedPosts(ctx context.Context, database *store.Store, budget time.Duration) error {
	done, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{})
	if err != nil || done {
		return err
	}
	drain, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if drained, err := docs.DrainCopiedBlockTexts(drain, database.Pool); err != nil {
		slog.Error("dispatch: record the block texts the copy queued; the moved posts' tick records the ones left",
			"drained", drained, "error", err)
	}
	return store.MarkMovedPostsCopyDone(ctx, database.Pool)
}

func migrateWait(ctx context.Context, env settingValues, timeout time.Duration, stderr io.Writer) int {
	boot, err := resolveBootConfig(env)
	if err != nil {
		printCommandOutput(stderr, "migrate wait: resolve boot config: %v\n", err)
		return 1
	}
	build, err := readinessBuild(boot)
	if err != nil {
		printCommandOutput(stderr, "migrate wait: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var database *store.Store
	defer func() {
		if database != nil {
			database.Pool.Close()
		}
	}()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	databaseMissing := []string{"database"}
	missing := databaseMissing
	for ctx.Err() == nil {
		if database == nil {
			database, err = store.Open(ctx, boot.DatabaseURL)
		}
		var report readiness.Report
		if database != nil {
			report, err = readiness.Check(ctx, database.Pool, build)
		}
		if err == nil {
			if report.Ready() {
				return 0
			}
			missing = report.Missing
		} else if ctx.Err() == nil {
			// A read cancelled by the wait's deadline is not a new readiness report.
			missing = databaseMissing
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	for _, name := range missing {
		if !printCommandOutput(stderr, "migrate wait: missing %s\n", name) {
			break
		}
	}
	return 1
}

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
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
	problems = slices.DeleteFunc(problems, func(problem settingProblem) bool {
		if problem.Class != "unknown" {
			return false
		}
		slog.Warn("dispatch: migrate goes on past a setting this build does not know", "setting", problem.Name)
		return true
	})
	if !printConfigCheck(problems, stdout, stderr) {
		return 1
	}
	serverURL := ""
	if cfg.Dispatch != nil {
		serverURL = cfg.Dispatch.ServerURL
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := migrateRelease(ctx, boot, serverURL, stdout); err != nil {
		printCommandOutput(stderr, "migrate: %s\n", withPostgresHint(err))
		return 1
	}
	return 0
}

func migrateRelease(ctx context.Context, boot bootConfig, serverURL string, stdout io.Writer) error {
	codec, err := documentCodec(boot.EditorCode)
	if err != nil {
		return err
	}
	database, err := openConfiguredStore(ctx, boot, storeOpenOptions(boot)...)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	applyMigrateRetryBudget(database, boot)
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", explainMigrateError(err))
	}
	if err := events.RaiseIDs(ctx, database.Pool); err != nil {
		return fmt.Errorf("raise event ids: %w", err)
	}
	if err := store.CheckTextTreesPartitioned(ctx, database.Pool); err != nil {
		return err
	}
	if err := ensureTextTreePartitionAtBoot(ctx, database.Pool, pmdoc.DisplayTreeVersionNow(), textTreePartitionBootWindow); err != nil {
		slog.Error(textTreePartitionBootFailedLine, "error", err, "version", pmdoc.DisplayTreeVersionNow())
	}
	pmdoc.CreateHeldPlanFields(boot.CreateHeldPlanFields)
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		return fmt.Errorf("install the block schema from the store: %w", err)
	}
	build, err := releaseBuild()
	if err != nil {
		return err
	}
	broker := newBroker(boot.RecipientsByLookup)
	env := releasePassEnv{
		Database: database, Build: build,
		ProjectOwnerFallback: boot.ProjectOwnerFallback,
		Events:               broker,
		DashboardTimeout:     dashboardPublishTimeout,
	}
	rule, err := issues.NewParentStatusRule(poolguard.WithTransactionTracking(ctx), database.Pool, boot.ParentStatusRuleProjects)
	if err != nil {
		return fmt.Errorf("%s: %w", readiness.PassParentStatusRepair, err)
	}
	if rule.On() {
		documents, origins := newDocumentService(boot, serverURL, codec, docs.Deps{
			Store: database, Events: broker, BuildCommit: buildCommit,
		})
		defer func() { _ = documents.Shutdown(context.Background()) }()
		form, err := apidocuments.NewSpecForm(boot.SpecRoots, origins, documents)
		if err != nil {
			return fmt.Errorf("%s: read the roots of The Spec: %w", readiness.PassParentStatusRepair, err)
		}
		env.ParentStatusDeps = core.Deps{
			Store: database, Docs: documents, Events: broker, ParentStatusRule: rule,
			Origins: origins, SpecForm: form, Text: documents.Codec(),
		}
		repairTestHooks(&env.ParentStatusDeps)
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
	buildSearchIndexesWhereSmall(ctx, database, boot, searchIndexLines{
		built: searchIndexesMigrateBuiltLine, background: searchIndexesMigrateBackgroundLine, deferred: searchIndexesMigrateDeferredLine,
		readFailed: searchIndexesMigrateReadFailedLine,
		sizeFailed: searchIndexesMigrateSizeFailedLine, buildFailed: searchIndexesMigrateBuildFailedLine,
	})
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("stopped before the release build %s was complete: %w", build, err)
	}
	if _, err := fmt.Fprintf(stdout, "migrate: completed release build %s\n", build); err != nil {
		return fmt.Errorf("write the release completion message: %w", err)
	}
	return nil
}

func copyMovedPosts(ctx context.Context, database *store.Store) error {
	done, err := store.CopyMovedPosts(ctx, database.Pool, store.MovedPostsCopy{})
	if err != nil || done {
		return err
	}
	if _, err := docs.DrainCopiedBlockTexts(ctx, database.Pool); err != nil {
		return err
	}
	if _, err := database.FileMovedPosts(ctx); err != nil {
		return err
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
	ctx, cancel := context.WithTimeout(ctx, boot.migrateWaitLimit(timeout))
	defer cancel()
	var database *store.Store
	defer func() {
		if database != nil {
			database.Pool.Close()
		}
	}()
	databaseMissing := []string{"database"}
	missing := databaseMissing
	for ctx.Err() == nil {
		if database == nil {
			database, err = openConfiguredStore(ctx, boot)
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
			missing = databaseMissing
		}
		boot.afterMigrateWaitPass(cancel)
		_ = clock.Real().Sleep(ctx, 2*time.Second)
	}
	for _, name := range missing {
		if !printCommandOutput(stderr, "migrate wait: missing %s\n", name) {
			break
		}
	}
	return 1
}

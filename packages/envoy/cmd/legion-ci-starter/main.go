package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const owner, repo = "cybermonklabs", "legion"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("Legion CI starter", "error", err)
		os.Exit(1)
	}
}

const defaultReconcileInterval = 30 * time.Second

func run(ctx context.Context) error {
	stateDir := flag.String("state-dir", "", "private persistent attempt state directory")
	worker := flag.String("worker", "", "absolute path to the immutable native worker adapter")
	recipe := flag.String("recipe-sha", "", "protected main commit supplying the CI recipe")
	appFile := flag.String("github-app-file", "", "protected GitHub App configuration file")
	bucket := flag.String("evidence-bucket", "", "private bucket holding original CI archives")
	prefix := flag.String("evidence-prefix", "", "private object prefix holding original CI archives")
	stagingActor := flag.Int64("staging-actor", 0, "GitHub numeric account ID of the authorized merge bot")
	stagingOrigin := flag.String("staging-journal-origin", "", "protected Dispatch API origin for the authorized staging journal")
	stagingCredential := flag.String("staging-journal-token-file", "", "absolute path to the scoped staging journal reader credential")
	exactActors := flag.String("exact-target-actors", "", "comma-separated numeric GitHub IDs of the authorized exact-target callers")
	interval := flag.Duration("interval", defaultReconcileInterval, "interval between reconciliation passes, or zero for one pass")
	flag.Parse()
	if !filepath.IsAbs(*stateDir) || !filepath.IsAbs(*worker) || !filepath.IsAbs(*appFile) ||
		*recipe == "" || *bucket == "" || *prefix == "" || *interval < 0 || flag.NArg() != 0 {
		return errors.New("starter requires absolute state, worker and App file paths, an exact recipe, and a private evidence bucket and prefix")
	}
	actors, err := parseActors(*exactActors)
	if err != nil {
		return err
	}
	var stagingBase stagingBaseReader
	if *stagingOrigin != "" || *stagingCredential != "" {
		if *stagingActor <= 0 || !filepath.IsAbs(*stagingCredential) {
			return errors.New("staging journal requires the merge bot identity and an absolute reader credential path")
		}
		stagingBase, err = openStagingJournal(*stagingOrigin, *stagingCredential)
		if err != nil {
			return err
		}
	}
	app, err := auth.ReadApp(*appFile)
	if err != nil || app == nil || app.ID <= 0 || app.PEM == "" {
		return errors.New("read the configured protected GitHub App identity")
	}
	github, err := githubapp.New(app, "", githubapp.WithConditionalReads(githubapp.NewConditionalReads()))
	if err != nil {
		return err
	}
	if err := delivery.VerifyServiceCIRecipe(ctx, github, *recipe); err != nil {
		return err
	}
	evidence, err := files.NewGCS(ctx, *bucket)
	if err != nil {
		return err
	}
	readEvidence, err := evidence.ArchiveReader(*prefix)
	if err != nil {
		return err
	}
	journal, unlock, err := openJournal(*stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	observers := newAllocationObservers(*worker)
	defer observers.close()
	ctrl := controller{
		journal: journal, worker: execWorker(*worker), observers: observers,
		github: githubBoundary{client: github, appID: app.ID, stagingBase: stagingBase}, readEvidence: readEvidence,
		now: time.Now,
	}
	policy := delivery.ServiceCIPolicy{RecipeSHA: *recipe, StagingActor: *stagingActor, StagingBase: stagingBase, ExactActors: actors}
	for ctx.Err() == nil {
		if err := reconcilePass(ctx, &ctrl, github, policy); err != nil {
			slog.Warn("Legion CI reconciliation incomplete", "error", err)
			if *interval == 0 {
				return err
			}
		}
		if *interval == 0 {
			return nil
		}
		if err := clock.Real().Sleep(ctx, *interval); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func parseActors(values string) ([]int64, error) {
	if values == "" {
		return nil, nil
	}
	var ids []int64
	for _, value := range strings.Split(values, ",") {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("authorized exact-target actors must be positive numeric GitHub IDs")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func reconcilePass(ctx context.Context, ctrl *controller, github *githubapp.Client, policy delivery.ServiceCIPolicy) error {
	entries, err := ctrl.journal.entries()
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(entries))
	var problems []error
	for i := range entries {
		entry := &entries[i]
		seen[entry.AttemptID] = true
		if !entry.needsReconciliation() {
			continue
		}
		if err := ctrl.reconcile(ctx, entry); err != nil {
			problems = append(problems, err)
		}
	}
	hints, err := delivery.ActiveServiceCIAttempts(ctx, clock.Real(), github)
	if err != nil {
		problems = append(problems, err)
	}
	for _, hint := range hints {
		id := attemptID(hint.RunID, hint.Attempt, hint.JobID)
		if seen[id] {
			continue
		}
		request, labels, err := delivery.ReadServiceCIAttempt(ctx, clock.Real(), github, policy, hint)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		entry, err := ctrl.admit(request, labels)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		seen[id] = true
		if err := ctrl.reconcile(ctx, &entry); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

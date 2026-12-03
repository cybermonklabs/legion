package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	boundBatchSize            = 64
	boundRequestsAtOnce       = 4
	boundTargetWindow         = 300 * time.Second
	boundHTTPTimeout          = 60 * time.Minute
	boundProgressEveryBatches = 50
)

type boundSetupStats struct {
	Questions   int     `json:"questions"`
	Answered    int     `json:"answered"`
	Errors      int     `json:"errors"`
	WallSeconds float64 `json:"wall_seconds"`
}

type boundTargetStats struct {
	Questions           int     `json:"questions"`
	Answered            int     `json:"answered"`
	Errors              int     `json:"errors"`
	Clean               int     `json:"clean"`
	Conflict            int     `json:"conflict"`
	ChangeConflictsBase int     `json:"change_conflicts_base"`
	AnsweredWithin300s  int     `json:"answered_within_300s"`
	WallSeconds         float64 `json:"wall_seconds"`
	Within300s          bool    `json:"within_300s"`
}

type boundColdTargetStats struct {
	boundTargetStats
	PassesNeeded int `json:"passes_needed"`
}

type boundOutput struct {
	Repo       string               `json:"repo"`
	CPU        int                  `json:"cpu"`
	Replicas   int                  `json:"replicas"`
	TotalCPU   int                  `json:"total_cpu"`
	WarmSetup  boundSetupStats      `json:"warm_setup"`
	WarmTarget boundTargetStats     `json:"warm_target"`
	ColdTarget boundColdTargetStats `json:"cold_target"`
}

type workerPool struct {
	root      string
	servers   []*httptest.Server
	clients   []*conflicts.Client
	transport *http.Transport
	closed    bool
}

func startWorkerPool(originURL string, cpu, replicas int) (*workerPool, error) {
	root, err := os.MkdirTemp("", "mwr-bound-*")
	if err != nil {
		return nil, fmt.Errorf("create temp worker pool dir: %w", err)
	}

	transport := &http.Transport{
		MaxIdleConns:        max(64, replicas*16),
		MaxIdleConnsPerHost: 16,
	}
	httpClient := &http.Client{
		Timeout:   boundHTTPTimeout,
		Transport: transport,
	}

	p := &workerPool{
		root:      root,
		servers:   make([]*httptest.Server, 0, replicas),
		clients:   make([]*conflicts.Client, 0, replicas),
		transport: transport,
	}
	for i := range replicas {
		gitDir := filepath.Join(root, fmt.Sprintf("replica-%d", i))
		srv := httptest.NewServer(conflicts.NewHandler(gitDir, originURL, cpu))
		p.servers = append(p.servers, srv)
		p.clients = append(p.clients, conflicts.NewClient(srv.URL, httpClient))
	}
	return p, nil
}

func (p *workerPool) close() {
	if p == nil || p.closed {
		return
	}
	p.closed = true
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
	for _, srv := range p.servers {
		srv.Close()
	}
	if p.root != "" {
		_ = os.RemoveAll(p.root)
	}
}

func runBound(ctx context.Context, args []string, log *slog.Logger, stdout io.Writer) error {
	fs := flag.NewFlagSet("bound", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	repoFlag := fs.String("repo", "", "expected owner/name repository")
	gitPath := fs.String("git", "", "path to local git clone (bare, regular, or worktree)")
	questionsPath := fs.String("questions", "", "path to questions JSON or JSON.gz file")
	cpu := fs.Int("cpu", 2, "CPUs per worker replica (parallel)")
	replicas := fs.Int("replicas", 1, "number of independent worker replicas")
	outPath := fs.String("out", "", "path to output JSON file")

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse bound flags: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("bound takes no positional arguments (got %d)", fs.NArg())
	}
	if *gitPath == "" {
		return errors.New("bound: --git is required")
	}
	if *questionsPath == "" {
		return errors.New("bound: --questions is required")
	}
	if *outPath == "" {
		return errors.New("bound: --out is required")
	}
	if *cpu <= 0 {
		return errors.New("bound: --cpu must be > 0")
	}
	if *replicas <= 0 {
		return errors.New("bound: --replicas must be > 0")
	}

	needed, inputBytes, err := loadQuestions(*questionsPath, *repoFlag)
	if err != nil {
		return fmt.Errorf("bound: %w", err)
	}

	var warmBase *neededBase
	targetBase := needed.Bases[len(needed.Bases)-1]
	if len(needed.Bases) >= 2 {
		warmBase = &needed.Bases[0]
	}

	origin, err := setupReadOnlyOrigin(ctx, *gitPath, needed.Repo)
	if err != nil {
		return fmt.Errorf("bound: %w", err)
	}
	defer origin.close()

	warmQuestions := 0
	if warmBase != nil {
		warmQuestions = len(warmBase.Questions)
	}
	log.Info("bound started",
		"repo", needed.Repo,
		"bases", len(needed.Bases),
		"warm_setup_questions", warmQuestions,
		"target_questions", len(targetBase.Questions),
		"input_bytes", inputBytes,
		"cpu", *cpu,
		"replicas", *replicas,
		"total_cpu", *cpu**replicas,
	)

	out := boundOutput{
		Repo:     needed.Repo,
		CPU:      *cpu,
		Replicas: *replicas,
		TotalCPU: *cpu * *replicas,
	}

	// Warm run: optional warmBase setup followed by targetBase on the same workers.
	warmPool, err := startWorkerPool(origin.url, *cpu, *replicas)
	if err != nil {
		return fmt.Errorf("bound: start warm workers: %w", err)
	}
	defer warmPool.close()

	if warmBase != nil {
		setupStats, err := runBoundPass(ctx, warmPool, needed.Repo, *warmBase, "warm_setup", log)
		if err != nil {
			return fmt.Errorf("bound: warm setup pass: %w", err)
		}
		out.WarmSetup = boundSetupStats{
			Questions:   setupStats.Questions,
			Answered:    setupStats.Answered,
			Errors:      setupStats.Errors,
			WallSeconds: setupStats.WallSeconds,
		}
		log.Info("bound warm setup complete",
			"questions", out.WarmSetup.Questions,
			"answered", out.WarmSetup.Answered,
			"errors", out.WarmSetup.Errors,
			"wall_seconds", out.WarmSetup.WallSeconds,
		)
	}

	warmTargetStats, err := runBoundPass(ctx, warmPool, needed.Repo, targetBase, "warm_target", log)
	if err != nil {
		return fmt.Errorf("bound: warm target pass: %w", err)
	}
	out.WarmTarget = warmTargetStats
	log.Info("bound warm target complete",
		"questions", out.WarmTarget.Questions,
		"answered", out.WarmTarget.Answered,
		"errors", out.WarmTarget.Errors,
		"clean", out.WarmTarget.Clean,
		"conflict", out.WarmTarget.Conflict,
		"change_conflicts_base", out.WarmTarget.ChangeConflictsBase,
		"answered_within_300s", out.WarmTarget.AnsweredWithin300s,
		"wall_seconds", out.WarmTarget.WallSeconds,
		"within_300s", out.WarmTarget.Within300s,
	)

	// Shut down warm workers and delete their temp dirs before starting the cold run.
	warmPool.close()

	// Cold run: brand-new workers with empty git directories and empty caches.
	coldPool, err := startWorkerPool(origin.url, *cpu, *replicas)
	if err != nil {
		return fmt.Errorf("bound: start cold workers: %w", err)
	}
	defer coldPool.close()

	coldTargetStats, err := runBoundPass(ctx, coldPool, needed.Repo, targetBase, "cold_target", log)
	if err != nil {
		return fmt.Errorf("bound: cold target pass: %w", err)
	}
	passesNeeded := max(1, int(math.Ceil(coldTargetStats.WallSeconds/boundTargetWindow.Seconds())))
	out.ColdTarget = boundColdTargetStats{
		boundTargetStats: coldTargetStats,
		PassesNeeded:     passesNeeded,
	}
	coldPool.close()

	outBytes, err := writeJSONFile(*outPath, out)
	if err != nil {
		return fmt.Errorf("bound: %w", err)
	}

	log.Info("bound complete",
		"repo", out.Repo,
		"cpu", out.CPU,
		"replicas", out.Replicas,
		"total_cpu", out.TotalCPU,
		"warm_setup_seconds", out.WarmSetup.WallSeconds,
		"warm_target_seconds", out.WarmTarget.WallSeconds,
		"warm_within_300s", out.WarmTarget.Within300s,
		"cold_target_seconds", out.ColdTarget.WallSeconds,
		"cold_within_300s", out.ColdTarget.Within300s,
		"cold_passes_needed", out.ColdTarget.PassesNeeded,
		"output_bytes", outBytes,
	)

	fmt.Fprintf(stdout,
		"bound: cpu=%d replicas=%d total_cpu=%d warm_setup=%.3fs warm_target=%.3fs (within_300s=%t answered=%d/%d) cold_target=%.3fs (within_300s=%t passes_needed=%d answered=%d/%d)\n",
		out.CPU,
		out.Replicas,
		out.TotalCPU,
		out.WarmSetup.WallSeconds,
		out.WarmTarget.WallSeconds,
		out.WarmTarget.Within300s,
		out.WarmTarget.Answered,
		out.WarmTarget.Questions,
		out.ColdTarget.WallSeconds,
		out.ColdTarget.Within300s,
		out.ColdTarget.PassesNeeded,
		out.ColdTarget.Answered,
		out.ColdTarget.Questions,
	)

	return nil
}

func runBoundPass(ctx context.Context, pool *workerPool, repo string, base neededBase, phase string, log *slog.Logger) (boundTargetStats, error) {
	stats := boundTargetStats{
		Questions: len(base.Questions),
	}
	started := time.Now()
	if len(base.Questions) == 0 {
		stats.WallSeconds = time.Since(started).Seconds()
		stats.Within300s = true
		return stats, nil
	}

	slots := make(chan struct{}, boundRequestsAtOnce)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failedBatches int
	var completedBatches int
	totalBatches := (len(base.Questions) + boundBatchSize - 1) / boundBatchSize

	batchIdx := 0
	for batch := range slices.Chunk(base.Questions, boundBatchSize) {
		if ctx.Err() != nil {
			break
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}

		client := pool.clients[batchIdx%len(pool.clients)]
		batchIdx++
		req := conflicts.Request{
			Repo:      repo,
			Base:      base.Base,
			Questions: batch,
		}

		wg.Go(func() {
			defer func() { <-slots }()
			res, err := client.Conflicts(ctx, req)
			elapsed := time.Since(started)

			var logProgress bool
			var batchesDone, answered, clean, conflict, changeConflictsBase, errs int
			mu.Lock()
			if err != nil {
				failedBatches++
				stats.Errors += len(batch)
			} else {
				batchAnswered := 0
				for _, a := range res.Answers {
					switch a.Verdict {
					case conflicts.VerdictClean:
						stats.Clean++
						stats.Answered++
						batchAnswered++
					case conflicts.VerdictConflict:
						stats.Conflict++
						stats.Answered++
						batchAnswered++
					case conflicts.VerdictChangeConflictsBase:
						stats.ChangeConflictsBase++
						stats.Answered++
						batchAnswered++
					default:
						stats.Errors++
					}
				}
				if elapsed <= boundTargetWindow {
					stats.AnsweredWithin300s += batchAnswered
				}
			}
			completedBatches++
			if log != nil && completedBatches%boundProgressEveryBatches == 0 {
				logProgress = true
				batchesDone = completedBatches
				answered = stats.Answered
				clean = stats.Clean
				conflict = stats.Conflict
				changeConflictsBase = stats.ChangeConflictsBase
				errs = stats.Errors
			}
			mu.Unlock()
			if logProgress {
				log.Info("bound progress",
					"phase", phase,
					"batches_done", batchesDone,
					"batches_total", totalBatches,
					"answered", answered,
					"clean", clean,
					"conflict", conflict,
					"change_conflicts_base", changeConflictsBase,
					"errors", errs,
					"wall_seconds", time.Since(started).Seconds(),
				)
			}
		})
	}
	wg.Wait()

	if ctx.Err() != nil {
		return boundTargetStats{}, ctx.Err()
	}
	if failedBatches > 0 {
		return boundTargetStats{}, fmt.Errorf("%d worker request batches failed", failedBatches)
	}

	wall := time.Since(started)
	stats.WallSeconds = wall.Seconds()
	stats.Within300s = stats.Errors == 0 && stats.Answered == stats.Questions && wall <= boundTargetWindow
	return stats, nil
}

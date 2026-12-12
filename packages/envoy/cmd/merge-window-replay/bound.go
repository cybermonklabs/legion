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
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	boundBatchSize            = conflicts.MaxBatchSize
	boundRequestsAtOnce       = 4
	boundTargetWindow         = 300 * time.Second
	boundHTTPTimeout          = 60 * time.Minute
	boundProgressEveryBatches = 50
)

// boundPhaseStats is what the workers' git did during one phase, summed over the replicas: the
// calls and wall time of each git subcommand, the maintenance passes and the base moves that
// started in the phase. A pass that ends after the phase is waited for and counted whole in it,
// its git calls included; the phase's wall_seconds stays the time its questions took. A replica's
// first request at a newer base moves its base, so a phase at a new base shows that hold at its
// start.
type boundPhaseStats struct {
	Git                       map[string]conflicts.GitCommandStats `json:"git"`
	Maintenance               []boundMaintenancePass               `json:"maintenance"`
	MaintenanceHeldSecondsMax float64                              `json:"maintenance_held_seconds_max"`
	BaseMoves                 []boundBaseMove                      `json:"base_moves"`
	BaseMoveHeldSecondsMax    float64                              `json:"base_move_held_seconds_max"`
}

// boundMaintenancePass is one maintenance pass: how long it held the questions off and how long
// it ran. Failed stands for the pass's error, whose text names the worker's paths and refs, so the
// output never holds it.
type boundMaintenancePass struct {
	HeldSeconds  float64 `json:"held_seconds"`
	TotalSeconds float64 `json:"total_seconds"`
	Failed       bool    `json:"failed,omitempty"`
}

// boundBaseMove is one base move: how long it held the questions off while it cleared the old
// base's kept results and moved their loose objects aside. Failed stands for the move's error,
// whose text names the worker's paths, so the output never holds it.
type boundBaseMove struct {
	HeldSeconds float64 `json:"held_seconds"`
	Failed      bool    `json:"failed,omitempty"`
}

// noPhaseStats is the stats of a phase that ran no git: an empty map and lists, not null, in JSON.
func noPhaseStats() boundPhaseStats {
	return boundPhaseStats{Git: map[string]conflicts.GitCommandStats{}, Maintenance: []boundMaintenancePass{}, BaseMoves: []boundBaseMove{}}
}

type boundSetupStats struct {
	Questions   int     `json:"questions"`
	Answered    int     `json:"answered"`
	Errors      int     `json:"errors"`
	WallSeconds float64 `json:"wall_seconds"`
	boundPhaseStats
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
	boundPhaseStats
}

type boundColdTargetStats struct {
	boundTargetStats
	PassesNeeded int `json:"passes_needed"`
}

type boundOutput struct {
	Repo       string               `json:"repo"`
	Origin     string               `json:"origin"`
	CPU        int                  `json:"cpu"`
	Replicas   int                  `json:"replicas"`
	TotalCPU   int                  `json:"total_cpu"`
	WarmSetup  boundSetupStats      `json:"warm_setup"`
	WarmTarget boundTargetStats     `json:"warm_target"`
	ColdTarget boundColdTargetStats `json:"cold_target"`
}

type workerPool struct {
	root      string
	handlers  []http.Handler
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
		handlers:  make([]http.Handler, 0, replicas),
		servers:   make([]*httptest.Server, 0, replicas),
		clients:   make([]*conflicts.Client, 0, replicas),
		transport: transport,
	}
	for i := range replicas {
		gitDir := filepath.Join(root, fmt.Sprintf("replica-%d", i))
		h := conflicts.NewHandler(gitDir, originURL, cpu)
		srv := httptest.NewServer(h)
		p.handlers = append(p.handlers, h)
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
	// The servers answer no request now; a pass still running would write into the directories
	// RemoveAll deletes.
	p.waitMaintenance()
	if p.root != "" {
		_ = os.RemoveAll(p.root)
	}
}

// waitMaintenance waits for the maintenance passes running in every replica. The pool's caller
// calls it while no request is in flight.
func (p *workerPool) waitMaintenance() {
	for _, h := range p.handlers {
		conflicts.WaitMaintenance(h)
	}
}

// repoStats answers each replica's stats of repo, the zero stats for a replica that holds none yet.
func (p *workerPool) repoStats(repo string) []conflicts.RepositoryStats {
	all := make([]conflicts.RepositoryStats, len(p.handlers))
	for i, h := range p.handlers {
		all[i], _ = conflicts.Stats(h, repo)
	}
	return all
}

// replicaShares answers how many of n questions runBoundPass sends each of replicas workers: it
// deals the batches of boundBatchSize round robin, the last batch short.
func replicaShares(n, replicas int) []int {
	shares := make([]int, replicas)
	for k, start := 0, 0; start < n; k, start = k+1, start+boundBatchSize {
		shares[k%replicas] += min(boundBatchSize, n-start)
	}
	return shares
}

// placeMaintenance places one maintenance pass inside the target phase of each replica that will
// judge some of the target's n questions: after fraction of that replica's share of them, and at
// least one unit of work. A replica the warm setup sent no question holds no repository yet, and
// gets no pass.
func placeMaintenance(pool *workerPool, repo string, n int, fraction float64, log *slog.Logger) error {
	var placed, idle, unheld int
	for i, share := range replicaShares(n, len(pool.handlers)) {
		h := pool.handlers[i]
		if share == 0 {
			idle++
			continue
		}
		if _, ok := conflicts.Stats(h, repo); !ok {
			unheld++
			continue
		}
		units := max(1, int64(math.Round(fraction*float64(share))))
		if err := conflicts.MaintainAfter(h, repo, units); err != nil {
			return err
		}
		placed++
	}
	log.Info("bound placed maintenance passes",
		"maintain_at", fraction,
		"replicas_placed", placed,
		"replicas_without_target_questions", idle,
		"replicas_without_repository", unheld,
	)
	return nil
}

// phaseStats answers what the replicas did between before and after, two snapshots of
// workerPool.repoStats, with the maintenance passes and the base moves that started between
// started and ended.
func phaseStats(before, after []conflicts.RepositoryStats, started, ended time.Time) boundPhaseStats {
	stats := noPhaseStats()
	within := func(t time.Time) bool { return !t.Before(started) && !t.After(ended) }
	var passes []conflicts.MaintenancePass
	var moves []conflicts.BaseMove
	for i, a := range after {
		for sub, c := range a.Git {
			b := before[i].Git[sub]
			if c.Calls == b.Calls {
				continue
			}
			sum := stats.Git[sub]
			sum.Calls += c.Calls - b.Calls
			sum.Seconds += c.Seconds - b.Seconds
			stats.Git[sub] = sum
		}
		for _, pass := range a.Maintenance {
			if within(pass.Started) {
				passes = append(passes, pass)
			}
		}
		for _, move := range a.BaseMoves {
			if within(move.Started) {
				moves = append(moves, move)
			}
		}
	}
	slices.SortFunc(passes, func(a, b conflicts.MaintenancePass) int { return a.Started.Compare(b.Started) })
	for _, pass := range passes {
		stats.Maintenance = append(stats.Maintenance, boundMaintenancePass{
			HeldSeconds:  pass.HeldSeconds,
			TotalSeconds: pass.TotalSeconds,
			Failed:       pass.Error != "",
		})
		stats.MaintenanceHeldSecondsMax = max(stats.MaintenanceHeldSecondsMax, pass.HeldSeconds)
	}
	slices.SortFunc(moves, func(a, b conflicts.BaseMove) int { return a.Started.Compare(b.Started) })
	for _, move := range moves {
		stats.BaseMoves = append(stats.BaseMoves, boundBaseMove{HeldSeconds: move.HeldSeconds, Failed: move.Error != ""})
		stats.BaseMoveHeldSecondsMax = max(stats.BaseMoveHeldSecondsMax, move.HeldSeconds)
	}
	return stats
}

// parseOrigin answers raw as the base URL the workers fetch from: an https:// URL with a host and
// no path, query or user info, as production's https://github.com. Its error never echoes raw,
// which may carry a credential.
func parseOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("bound: --origin must be an https:// URL with a host and no path, query or user info, such as https://github.com")
	}
	return "https://" + u.Host, nil
}

// runBound measures the workers' warm and cold throughput over the questions of a questions
// file's Bases, its last base the target and its first the warm base. It keeps its meaning for the
// entry-base family: it reads Bases alone, ignores Listing, and refuses a file that holds no Bases.
func runBound(ctx context.Context, args []string, log *slog.Logger, stdout io.Writer) error {
	fs := flag.NewFlagSet("bound", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	repoFlag := fs.String("repo", "", "expected owner/name repository")
	gitPath := fs.String("git", "", "path to local git clone (bare, regular, or worktree) the workers fetch from; exclusive with --origin")
	originFlag := fs.String("origin", "", "https:// base URL the workers fetch <owner>/<name>.git from, such as https://github.com; exclusive with --git")
	questionsPath := fs.String("questions", "", "path to questions JSON or JSON.gz file")
	cpu := fs.Int("cpu", 2, "CPUs per worker replica (parallel)")
	replicas := fs.Int("replicas", 1, "number of independent worker replicas")
	maintainAt := fs.Float64("maintain-at", 0.5, "fraction of each replica's warm target questions after which one maintenance pass starts (0 places none)")
	outPath := fs.String("out", "", "path to output JSON file")

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse bound flags: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("bound takes no positional arguments (got %d)", fs.NArg())
	}
	switch {
	case *gitPath == "" && *originFlag == "":
		return errors.New("bound: --git or --origin is required")
	case *gitPath != "" && *originFlag != "":
		return errors.New("bound: give --git or --origin, not both")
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
	if !(*maintainAt >= 0 && *maintainAt <= 1) {
		return errors.New("bound: --maintain-at must be between 0 and 1")
	}
	originKind := "file"
	var originURL string
	if *originFlag != "" {
		var err error
		if originURL, err = parseOrigin(*originFlag); err != nil {
			return err
		}
		originKind = "https"
	}

	needed, inputBytes, err := loadQuestions(*questionsPath, *repoFlag)
	if err != nil {
		return fmt.Errorf("bound: %w", err)
	}

	if len(needed.Bases) == 0 {
		return errors.New("bound: the questions file holds no Bases, and bound reads them and ignores Listing")
	}
	var warmBase *neededBase
	targetBase := needed.Bases[len(needed.Bases)-1]
	if len(needed.Bases) >= 2 {
		warmBase = &needed.Bases[0]
	}
	if len(targetBase.Questions) == 0 {
		return errors.New("bound: the target base (the questions file's last base) holds no question")
	}
	// A warm phase over no question would report a held base the workers never answered.
	if warmBase != nil && len(warmBase.Questions) == 0 {
		return errors.New("bound: the warm base (the questions file's first base) holds no question")
	}

	if *gitPath != "" {
		origin, err := conflicts.OpenReadOnlyOrigin(ctx, *gitPath, needed.Repo, "")
		if err != nil {
			return fmt.Errorf("bound: %w", err)
		}
		defer origin.Close()
		originURL = origin.URL()
	}

	warmQuestions := 0
	if warmBase != nil {
		warmQuestions = len(warmBase.Questions)
	}
	log.Info("bound started",
		"repo", needed.Repo,
		"origin", originKind,
		"bases", len(needed.Bases),
		"warm_setup_questions", warmQuestions,
		"target_questions", len(targetBase.Questions),
		"input_bytes", inputBytes,
		"cpu", *cpu,
		"replicas", *replicas,
		"total_cpu", *cpu**replicas,
		"maintain_at", *maintainAt,
	)

	out := boundOutput{
		Repo:      needed.Repo,
		Origin:    originKind,
		CPU:       *cpu,
		Replicas:  *replicas,
		TotalCPU:  *cpu * *replicas,
		WarmSetup: boundSetupStats{boundPhaseStats: noPhaseStats()},
	}

	// Warm run: optional warmBase setup followed by targetBase on the same workers.
	warmPool, err := startWorkerPool(originURL, *cpu, *replicas)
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
			Questions:       setupStats.Questions,
			Answered:        setupStats.Answered,
			Errors:          setupStats.Errors,
			WallSeconds:     setupStats.WallSeconds,
			boundPhaseStats: setupStats.boundPhaseStats,
		}
		log.Info("bound warm setup complete",
			"questions", out.WarmSetup.Questions,
			"answered", out.WarmSetup.Answered,
			"errors", out.WarmSetup.Errors,
			"wall_seconds", out.WarmSetup.WallSeconds,
			"maintenance_passes", len(out.WarmSetup.Maintenance),
			"base_moves", len(out.WarmSetup.BaseMoves),
		)
	}

	switch {
	case *maintainAt == 0:
		log.Info("bound places no maintenance pass", "reason", "--maintain-at is 0")
	case warmBase == nil:
		log.Info("bound places no maintenance pass", "reason", "a single base: no warm setup makes the repository before the target phase")
	default:
		if err := placeMaintenance(warmPool, needed.Repo, len(targetBase.Questions), *maintainAt, log); err != nil {
			return fmt.Errorf("bound: place maintenance: %w", err)
		}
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
		"maintenance_passes", len(out.WarmTarget.Maintenance),
		"maintenance_held_seconds_max", out.WarmTarget.MaintenanceHeldSecondsMax,
		"base_moves", len(out.WarmTarget.BaseMoves),
		"base_move_held_seconds_max", out.WarmTarget.BaseMoveHeldSecondsMax,
	)

	// Shut down warm workers and delete their temp dirs before starting the cold run.
	warmPool.close()

	// Cold run: brand-new workers with empty git directories and empty caches.
	coldPool, err := startWorkerPool(originURL, *cpu, *replicas)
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
		"origin", out.Origin,
		"cpu", out.CPU,
		"replicas", out.Replicas,
		"total_cpu", out.TotalCPU,
		"warm_setup_seconds", out.WarmSetup.WallSeconds,
		"warm_setup_maintenance_passes", len(out.WarmSetup.Maintenance),
		"warm_target_seconds", out.WarmTarget.WallSeconds,
		"warm_within_300s", out.WarmTarget.Within300s,
		"warm_target_maintenance_passes", len(out.WarmTarget.Maintenance),
		"warm_target_maintenance_held_seconds_max", out.WarmTarget.MaintenanceHeldSecondsMax,
		"warm_target_base_moves", len(out.WarmTarget.BaseMoves),
		"warm_target_base_move_held_seconds_max", out.WarmTarget.BaseMoveHeldSecondsMax,
		"cold_target_seconds", out.ColdTarget.WallSeconds,
		"cold_within_300s", out.ColdTarget.Within300s,
		"cold_passes_needed", out.ColdTarget.PassesNeeded,
		"cold_target_maintenance_passes", len(out.ColdTarget.Maintenance),
		"cold_target_maintenance_held_seconds_max", out.ColdTarget.MaintenanceHeldSecondsMax,
		"cold_target_base_moves", len(out.ColdTarget.BaseMoves),
		"cold_target_base_move_held_seconds_max", out.ColdTarget.BaseMoveHeldSecondsMax,
		"output_bytes", outBytes,
	)

	fmt.Fprintf(stdout,
		"bound: cpu=%d replicas=%d total_cpu=%d warm_setup=%.3fs (maintenance=%d) warm_target=%.3fs (within_300s=%t answered=%d/%d maintenance=%d held_max=%.3fs base_moves=%d base_move_held_max=%.3fs) cold_target=%.3fs (within_300s=%t passes_needed=%d answered=%d/%d maintenance=%d held_max=%.3fs base_moves=%d base_move_held_max=%.3fs)\n",
		out.CPU,
		out.Replicas,
		out.TotalCPU,
		out.WarmSetup.WallSeconds,
		len(out.WarmSetup.Maintenance),
		out.WarmTarget.WallSeconds,
		out.WarmTarget.Within300s,
		out.WarmTarget.Answered,
		out.WarmTarget.Questions,
		len(out.WarmTarget.Maintenance),
		out.WarmTarget.MaintenanceHeldSecondsMax,
		len(out.WarmTarget.BaseMoves),
		out.WarmTarget.BaseMoveHeldSecondsMax,
		out.ColdTarget.WallSeconds,
		out.ColdTarget.Within300s,
		out.ColdTarget.PassesNeeded,
		out.ColdTarget.Answered,
		out.ColdTarget.Questions,
		len(out.ColdTarget.Maintenance),
		out.ColdTarget.MaintenanceHeldSecondsMax,
		len(out.ColdTarget.BaseMoves),
		out.ColdTarget.BaseMoveHeldSecondsMax,
	)

	return nil
}

// runBoundPass asks pool every question of base and answers the phase's counts, its wall time,
// and what the workers' git did meanwhile (boundPhaseStats). It waits for the maintenance passes
// the phase started to end, after timing the phase.
func runBoundPass(ctx context.Context, pool *workerPool, repo string, base neededBase, phase string, log *slog.Logger) (boundTargetStats, error) {
	stats := boundTargetStats{
		Questions: len(base.Questions),
	}
	before := pool.repoStats(repo)
	started := time.Now()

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
	ended := time.Now()

	if ctx.Err() != nil {
		return boundTargetStats{}, ctx.Err()
	}
	if failedBatches > 0 {
		return boundTargetStats{}, fmt.Errorf("%d worker request batches failed", failedBatches)
	}

	wall := ended.Sub(started)
	stats.WallSeconds = wall.Seconds()
	stats.Within300s = stats.Errors == 0 && stats.Answered == stats.Questions && wall <= boundTargetWindow
	// A pass the phase started may outlast it; it is no answered work, so the phase's wall time
	// ends before it, and its stats are read once it ends.
	pool.waitMaintenance()
	stats.boundPhaseStats = phaseStats(before, pool.repoStats(repo), started, ended)
	return stats, nil
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	sampleBatchSize   = conflicts.MaxBatchSize
	sampleWaveBatches = 4
	sampleHTTPTimeout = 60 * time.Minute
)

type sampleOutput struct {
	Repo                string  `json:"repo"`
	Seed                int64   `json:"seed"`
	CleanTarget         int     `json:"clean_target"`
	ConflictingTarget   int     `json:"conflicting_target"`
	PoolQuestions       int     `json:"pool_questions"`
	SampledQuestions    int     `json:"sampled_questions"`
	Clean               int     `json:"clean"`
	Conflicting         int     `json:"conflicting"`
	Conflict            int     `json:"conflict"`
	ChangeConflictsBase int     `json:"change_conflicts_base"`
	StaleStacks         int     `json:"stale_stacks"`
	Errors              int     `json:"errors"`
	Agreements          int     `json:"agreements"`
	Disagreements       int     `json:"disagreements"`
	ElapsedSeconds      float64 `json:"elapsed_seconds"`
}

// runSample compares the changed and unchanged conflict workers on a seeded sample of the
// questions of the last of a questions file's Bases. It keeps its meaning for the entry-base
// family: it reads Bases alone, ignores Listing, and refuses a file that holds no Bases.
func runSample(ctx context.Context, args []string, log *slog.Logger, stdout io.Writer) error {
	fs := flag.NewFlagSet("sample", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	repoFlag := fs.String("repo", "", "expected owner/name repository")
	gitPath := fs.String("git", "", "path to local git clone (bare, regular, or worktree)")
	questionsPath := fs.String("questions", "", "path to questions JSON or JSON.gz file")
	cleanTarget := fs.Int("clean", 500, "target count of unchanged clean answers")
	conflictingTarget := fs.Int("conflicting", 100, "target count of unchanged conflicting answers")
	seed := fs.Int64("seed", 1, "deterministic shuffle seed (>= 0)")
	parallel := fs.Int("parallel", 0, "worker parallelism (0 uses GOMAXPROCS)")
	outPath := fs.String("out", "", "path to output JSON file")

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse sample flags: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("sample takes no positional arguments (got %d)", fs.NArg())
	}
	if *gitPath == "" {
		return errors.New("sample: --git is required")
	}
	if *questionsPath == "" {
		return errors.New("sample: --questions is required")
	}
	if *outPath == "" {
		return errors.New("sample: --out is required")
	}
	if *cleanTarget <= 0 {
		return errors.New("sample: --clean must be > 0")
	}
	if *conflictingTarget <= 0 {
		return errors.New("sample: --conflicting must be > 0")
	}
	if *seed < 0 {
		return errors.New("sample: --seed must be >= 0")
	}
	if *parallel < 0 {
		return errors.New("sample: --parallel must be >= 0")
	}

	effectiveParallel := *parallel
	if effectiveParallel == 0 {
		effectiveParallel = runtime.GOMAXPROCS(0)
	}

	needed, inputBytes, err := loadQuestions(*questionsPath, *repoFlag)
	if err != nil {
		return fmt.Errorf("sample: %w", err)
	}

	if len(needed.Bases) == 0 {
		return errors.New("sample: the questions file holds no Bases, and sample reads the last of them and ignores Listing")
	}
	baseEntry := needed.Bases[len(needed.Bases)-1]
	if len(baseEntry.Questions) == 0 {
		return errors.New("sample: the target base (the questions file's last base) holds no question")
	}

	origin, err := conflicts.OpenReadOnlyOrigin(ctx, *gitPath, needed.Repo, "")
	if err != nil {
		return fmt.Errorf("sample: %w", err)
	}
	defer origin.Close()

	workRoot, err := os.MkdirTemp("", "mwr-sample-*")
	if err != nil {
		return fmt.Errorf("sample: create temp worker dir: %w", err)
	}
	defer os.RemoveAll(workRoot)

	changedDir := filepath.Join(workRoot, "changed")
	unchangedDir := filepath.Join(workRoot, "unchanged")

	changed := conflicts.NewHandler(changedDir, origin.URL(), effectiveParallel)
	changedSrv := httptest.NewServer(changed)
	defer func() {
		changedSrv.Close()
		conflicts.WaitMaintenance(changed)
	}()
	unchanged := conflicts.NewUnchangedHandler(unchangedDir, origin.URL(), effectiveParallel)
	unchangedSrv := httptest.NewServer(unchanged)
	defer func() {
		unchangedSrv.Close()
		conflicts.WaitMaintenance(unchanged)
	}()

	transport := &http.Transport{
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 16,
	}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{
		Timeout:   sampleHTTPTimeout,
		Transport: transport,
	}

	changedClient := conflicts.NewClient(changedSrv.URL, httpClient)
	unchangedClient := conflicts.NewClient(unchangedSrv.URL, httpClient)

	pool := slices.Clone(baseEntry.Questions)
	rng := rand.New(rand.NewPCG(uint64(*seed), uint64(*seed)^0x9e3779b97f4a7c15))
	rng.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })

	log.Info("sample started",
		"repo", needed.Repo,
		"bases", len(needed.Bases),
		"pool_questions", len(pool),
		"input_bytes", inputBytes,
		"clean_target", *cleanTarget,
		"conflicting_target", *conflictingTarget,
		"seed", *seed,
		"parallel", effectiveParallel,
	)

	out := sampleOutput{
		Repo:              needed.Repo,
		Seed:              *seed,
		CleanTarget:       *cleanTarget,
		ConflictingTarget: *conflictingTarget,
		PoolQuestions:     len(pool),
	}

	started := time.Now()
	waveSize := sampleBatchSize * sampleWaveBatches

	for offset := 0; offset < len(pool); offset += waveSize {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		end := min(offset+waveSize, len(pool))
		waveQuestions := pool[offset:end]

		batches := slices.Collect(slices.Chunk(waveQuestions, sampleBatchSize))

		unchangedRes := make([]conflicts.Response, len(batches))
		changedRes := make([]conflicts.Response, len(batches))
		unchangedErr := make([]error, len(batches))
		changedErr := make([]error, len(batches))

		var wg sync.WaitGroup
		for i, batch := range batches {
			req := conflicts.Request{
				Repo:      needed.Repo,
				Base:      baseEntry.Base,
				Questions: batch,
			}
			wg.Go(func() {
				unchangedRes[i], unchangedErr[i] = unchangedClient.Conflicts(ctx, req)
			})
			wg.Go(func() {
				changedRes[i], changedErr[i] = changedClient.Conflicts(ctx, req)
			})
		}
		wg.Wait()

		for i := range batches {
			if unchangedErr[i] != nil {
				return fmt.Errorf("sample: unchanged worker request failed at wave batch %d", i)
			}
			if changedErr[i] != nil {
				return fmt.Errorf("sample: changed worker request failed at wave batch %d", i)
			}
		}

		for i, batch := range batches {
			for j := range batch {
				u := unchangedRes[i].Answers[j]
				c := changedRes[i].Answers[j]
				out.SampledQuestions++
				switch {
				case u.Verdict == conflicts.VerdictClean:
					out.Clean++
				case u.Verdict == conflicts.VerdictConflict:
					out.Conflict++
				case u.Verdict == conflicts.VerdictChangeConflictsBase:
					out.ChangeConflictsBase++
				case u.Verdict == conflicts.VerdictError && strings.HasPrefix(u.Error, conflicts.StackNotUpToDatePrefix):
					out.StaleStacks++
				default:
					out.Errors++
				}
				if answersEqual(u, c) {
					out.Agreements++
				} else {
					out.Disagreements++
				}
			}
		}

		out.Conflicting = out.Conflict + out.ChangeConflictsBase
		if out.Clean >= *cleanTarget && out.Conflicting >= *conflictingTarget {
			break
		}
	}

	out.ElapsedSeconds = time.Since(started).Seconds()

	outBytes, err := writeJSONFile(*outPath, out)
	if err != nil {
		return fmt.Errorf("sample: %w", err)
	}

	log.Info("sample complete",
		"repo", out.Repo,
		"seed", out.Seed,
		"pool_questions", out.PoolQuestions,
		"sampled_questions", out.SampledQuestions,
		"clean", out.Clean,
		"conflicting", out.Conflicting,
		"conflict", out.Conflict,
		"change_conflicts_base", out.ChangeConflictsBase,
		"stale_stacks", out.StaleStacks,
		"errors", out.Errors,
		"agreements", out.Agreements,
		"disagreements", out.Disagreements,
		"elapsed_seconds", out.ElapsedSeconds,
		"output_bytes", outBytes,
	)

	fmt.Fprintf(stdout,
		"sample: sampled=%d/%d clean=%d conflicting=%d (conflict=%d change_conflicts_base=%d) stale_stacks=%d errors=%d agreements=%d disagreements=%d elapsed=%.3fs\n",
		out.SampledQuestions,
		out.PoolQuestions,
		out.Clean,
		out.Conflicting,
		out.Conflict,
		out.ChangeConflictsBase,
		out.StaleStacks,
		out.Errors,
		out.Agreements,
		out.Disagreements,
		out.ElapsedSeconds,
	)

	if out.Disagreements > 0 {
		return fmt.Errorf("sample: found %d disagreements out of %d sampled questions", out.Disagreements, out.SampledQuestions)
	}
	// An error answer other than a stale stack is a question the worker could not judge (an
	// unread commit, a git without the method's options), so the sample proves nothing about it.
	if out.Errors > 0 {
		return fmt.Errorf("sample: the unchanged worker could not judge %d of %d sampled questions", out.Errors, out.SampledQuestions)
	}
	return nil
}

func answersEqual(a, b conflicts.Answer) bool {
	return a.Question == b.Question &&
		a.Verdict == b.Verdict &&
		slices.Equal(a.Files, b.Files) &&
		a.FileCount == b.FileCount &&
		a.Error == b.Error &&
		a.Method == b.Method
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/mergewindowreplay"
)

// answerBatchSize is the most questions one executor call carries: the worker's MaxBatchSize,
// which a test of this package lowers.
var answerBatchSize = mergewindowreplay.MaxBatchSize

// answerProgressEveryBatches is how many executor calls answer makes between two progress lines.
const answerProgressEveryBatches = 50

// answerSummary is the one JSON object answer prints: counts, times and sizes, and no commit,
// path or question. ListingQuestions counts the merge lister's questions (Listing), apart from
// the entry-base ConflictQuestions. Answered counts every answer the file holds; ErrorAnswers
// counts those of them with an error: the conflict and listing answers of verdict error (a stack
// not up to date among them) and the carry answers with an error. The CPU times are what this
// process and its waited-for children (the worker's git) spent during the run. MaxRSSKiB is this
// process's peak resident set as getrusage(2) gives it, which is KiB on Linux; it leaves out the
// git children.
type answerSummary struct {
	Repo                 string  `json:"repo"`
	ConflictQuestions    int     `json:"conflictQuestions"`
	CarryQuestions       int     `json:"carryQuestions"`
	ListingQuestions     int     `json:"listingQuestions"`
	Answered             int     `json:"answered"`
	ErrorAnswers         int     `json:"errorAnswers"`
	Batches              int     `json:"batches"`
	WallSeconds          float64 `json:"wallSeconds"`
	CPUUserSeconds       float64 `json:"cpuUserSeconds"`
	CPUSystemSeconds     float64 `json:"cpuSystemSeconds"`
	WallSecondsPerAnswer float64 `json:"wallSecondsPerAnswer"`
	CPUSecondsPerAnswer  float64 `json:"cpuSecondsPerAnswer"`
	OutputBytes          int64   `json:"outputBytes"`
	MaxRSSKiB            int64   `json:"maxRssKiB"`
}

// runAnswer answers every question of a questions file (mergewindowreplay.QuestionFile) with the
// canonical local executor over --git, a full clone of the file's repository, and writes the
// answers file (mergewindowreplay.AnswerFile) that legion-sim run --answers reads in place of a
// clone. It asks the conflict questions of each base, in the file's order, in calls of at most
// MaxBatchSize, then the merge lister's questions (Listing) likewise, then the carry questions
// grouped by base in calls of at most MaxBatchSize, and puts each answer at its question's place
// in the file: a conflict answer in Conflicts, a listing answer in Listing. An error answer to one
// question is the worker's answer: the file keeps it and the summary counts it. A call the worker
// refuses whole, and a cancelled run, fail the command and write no file. The executor's scratch is
// a fresh directory under the system temporary directory, removed on success and on error.
//
// The answers stay in memory until WriteAnswerFile writes them all, beside the questions: at most
// mergewindowreplay.MaxFileEntries (5,000,000) questions and as many answers, which is the most
// one file holds.
//
// It prints one JSON object, answerSummary, to stdout, and logs one progress line every
// answerProgressEveryBatches calls, with counts only: neither names a commit, a path or a
// question.
func runAnswer(ctx context.Context, args []string, log *slog.Logger, stdout io.Writer) (err error) {
	fs := flag.NewFlagSet("answer", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	questionsPath := fs.String("questions", "", "path to a questions file, plain or gzipped")
	gitPath := fs.String("git", "", "path to a full clone (bare, regular, or worktree) of the questions file's repository")
	outPath := fs.String("out", "", "path to the new answers file, gzipped where it ends in .gz (an existing path is refused)")
	parallel := fs.Int("parallel", 0, "worker parallelism (0 uses GOMAXPROCS)")

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse answer flags: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("answer takes no positional arguments (got %d)", fs.NArg())
	}
	if *questionsPath == "" {
		return errors.New("answer: --questions is required")
	}
	if *gitPath == "" {
		return errors.New("answer: --git is required")
	}
	if *outPath == "" {
		return errors.New("answer: --out is required")
	}
	if *parallel < 0 {
		return errors.New("answer: --parallel must be >= 0")
	}
	// WriteAnswerFile refuses an existing path too, but only once every question is answered.
	if _, err := os.Lstat(*outPath); err == nil {
		return errors.New("answer: --out exists already, and an answers file is never overwritten")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("answer: check --out: %w", err)
	}

	started := time.Now()
	usageBefore, err := readProcessUsage()
	if err != nil {
		return fmt.Errorf("answer: %w", err)
	}
	questions, err := mergewindowreplay.ReadQuestionFile(*questionsPath)
	if err != nil {
		return fmt.Errorf("answer: read the questions file: %w", err)
	}
	conflictQuestions, carryQuestions, listingQuestions := 0, len(questions.Carries), 0
	for _, base := range questions.Bases {
		conflictQuestions += len(base.Questions)
	}
	for _, base := range questions.Listing {
		listingQuestions += len(base.Questions)
	}
	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		return fmt.Errorf("answer: create the output directory: %w", err)
	}

	scratch, err := os.MkdirTemp("", "mwr-answer-*")
	if err != nil {
		return fmt.Errorf("answer: create scratch: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	executor, err := mergewindowreplay.NewLocalExecutor(ctx, *gitPath, questions.Repo, scratch, *parallel)
	if err != nil {
		return fmt.Errorf("answer: %w", err)
	}
	// Deferred after the scratch's removal, so it runs before it: Close waits for the worker's
	// maintenance, then removes the executor's own directories.
	defer func() { err = errors.Join(err, executor.Close()) }()

	log.Info("answer started",
		"bases", len(questions.Bases),
		"conflict_questions", conflictQuestions,
		"listing_questions", listingQuestions,
		"carry_questions", carryQuestions,
		"parallel", *parallel,
	)

	answers := mergewindowreplay.AnswerFile{
		Repo:      questions.Repo,
		Method:    mergewindowreplay.MethodVersion,
		Conflicts: make([]mergewindowreplay.BaseAnswer, 0, conflictQuestions),
		Carries:   make([]mergewindowreplay.BaseCarryAnswer, carryQuestions),
	}
	if listingQuestions > 0 {
		answers.Listing = make([]mergewindowreplay.BaseAnswer, 0, listingQuestions)
	}
	var batches, answered, errorAnswers int
	counted := func(n, errs int) {
		batches++
		answered += n
		errorAnswers += errs
		if batches%answerProgressEveryBatches == 0 {
			log.Info("answer progress",
				"batches", batches,
				"answered", answered,
				"questions", conflictQuestions+listingQuestions+carryQuestions,
				"error_answers", errorAnswers,
			)
		}
	}

	// askBases asks each family's questions at each of its bases in the file's order, and
	// appends each answer, in its question's order, to the family's answers.
	askBases := func(family string, bases []mergewindowreplay.BaseQuestions, into *[]mergewindowreplay.BaseAnswer) error {
		for _, base := range bases {
			for batch := range slices.Chunk(base.Questions, answerBatchSize) {
				response, err := executor.Conflicts(ctx, base.Base, batch)
				if err != nil {
					return fmt.Errorf("answer: ask a batch of %d %s questions: %w", len(batch), family, err)
				}
				if len(response.Answers) != len(batch) {
					return fmt.Errorf("answer: the worker gave %d answers to a batch of %d %s questions", len(response.Answers), len(batch), family)
				}
				errs := 0
				for _, a := range response.Answers {
					if a.Verdict == mergewindowreplay.VerdictError {
						errs++
					}
					*into = append(*into, mergewindowreplay.BaseAnswer{Base: base.Base, Answer: a})
				}
				counted(len(batch), errs)
			}
		}
		return nil
	}
	if err := askBases("conflict", questions.Bases, &answers.Conflicts); err != nil {
		return err
	}
	if err := askBases("listing", questions.Listing, &answers.Listing); err != nil {
		return err
	}

	// The carry questions go to the worker by base, the bases in the order the file first names
	// them, and each answer goes back to its question's place in the file.
	var carryBases []string
	carriesAt := make(map[string][]int)
	for i, carry := range questions.Carries {
		if _, named := carriesAt[carry.Base]; !named {
			carryBases = append(carryBases, carry.Base)
		}
		carriesAt[carry.Base] = append(carriesAt[carry.Base], i)
	}
	pairs := make([]mergewindowreplay.ForwardMergePair, 0, answerBatchSize)
	for _, base := range carryBases {
		for batch := range slices.Chunk(carriesAt[base], answerBatchSize) {
			pairs = pairs[:0]
			for _, i := range batch {
				pairs = append(pairs, mergewindowreplay.ForwardMergePair{From: questions.Carries[i].From, To: questions.Carries[i].To})
			}
			response, err := executor.ForwardMerges(ctx, base, pairs)
			if err != nil {
				return fmt.Errorf("answer: ask a batch of %d carry questions: %w", len(batch), err)
			}
			if len(response.Answers) != len(batch) {
				return fmt.Errorf("answer: the worker gave %d answers to a batch of %d carry questions", len(response.Answers), len(batch))
			}
			errs := 0
			for k, a := range response.Answers {
				if a.Error != "" {
					errs++
				}
				answers.Carries[batch[k]] = mergewindowreplay.BaseCarryAnswer{Base: base, Answer: a}
			}
			counted(len(batch), errs)
		}
	}

	// The executor and its scratch go before the file is written, so a run that writes the file
	// has nothing left to fail at.
	if err := executor.Close(); err != nil {
		return fmt.Errorf("answer: close the executor: %w", err)
	}
	if err := os.RemoveAll(scratch); err != nil {
		return fmt.Errorf("answer: remove scratch: %w", err)
	}
	// A run cancelled after its last call writes no file either.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("answer: %w", err)
	}
	if err := mergewindowreplay.WriteAnswerFile(*outPath, answers); err != nil {
		return fmt.Errorf("answer: %w", err)
	}
	info, err := os.Stat(*outPath)
	if err != nil {
		return fmt.Errorf("answer: read the answers file's size: %w", err)
	}
	usageAfter, err := readProcessUsage()
	if err != nil {
		return fmt.Errorf("answer: %w", err)
	}

	wall := time.Since(started).Seconds()
	summary := answerSummary{
		Repo:              questions.Repo,
		ConflictQuestions: conflictQuestions,
		CarryQuestions:    carryQuestions,
		ListingQuestions:  listingQuestions,
		Answered:          answered,
		ErrorAnswers:      errorAnswers,
		Batches:           batches,
		WallSeconds:       wall,
		CPUUserSeconds:    (usageAfter.user - usageBefore.user).Seconds(),
		CPUSystemSeconds:  (usageAfter.system - usageBefore.system).Seconds(),
		OutputBytes:       info.Size(),
		MaxRSSKiB:         usageAfter.maxRSS,
	}
	if answered > 0 {
		summary.WallSecondsPerAnswer = wall / float64(answered)
		summary.CPUSecondsPerAnswer = (summary.CPUUserSeconds + summary.CPUSystemSeconds) / float64(answered)
	}

	log.Info("answer complete",
		"repo", summary.Repo,
		"conflict_questions", summary.ConflictQuestions,
		"listing_questions", summary.ListingQuestions,
		"carry_questions", summary.CarryQuestions,
		"answered", summary.Answered,
		"error_answers", summary.ErrorAnswers,
		"batches", summary.Batches,
		"wall_seconds", summary.WallSeconds,
		"output_bytes", summary.OutputBytes,
	)
	if err := json.NewEncoder(stdout).Encode(summary); err != nil {
		return fmt.Errorf("answer: write the summary: %w", err)
	}
	return nil
}

// processUsage is the CPU time this process and its waited-for children have spent, and this
// process's peak resident set in getrusage(2)'s unit, which is KiB on Linux.
type processUsage struct {
	user, system time.Duration
	maxRSS       int64
}

func readProcessUsage() (processUsage, error) {
	var self, children syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &self); err != nil {
		return processUsage{}, fmt.Errorf("getrusage(RUSAGE_SELF): %w", err)
	}
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children); err != nil {
		return processUsage{}, fmt.Errorf("getrusage(RUSAGE_CHILDREN): %w", err)
	}
	return processUsage{
		user:   time.Duration(self.Utime.Nano() + children.Utime.Nano()),
		system: time.Duration(self.Stime.Nano() + children.Stime.Nano()),
		maxRSS: int64(self.Maxrss),
	}, nil
}

// Command merge-window-replay records, answers, folds, and replays one past window of a
// repository's GitHub and Dispatch history through the merge window's evaluator and judge.
//
// Subcommands:
//
//	record   --repo <owner/name> --from <RFC3339> --to <RFC3339> --out <file.json.gz>
//	         [--reserve 0.4] [--gh-owners-dir <dir>] [--concurrency 8] [--dispatch-concurrency 2]
//	         [--dispatch-pace 250ms] [--read-timeout 2m] [--cache <dir>]
//	collect  --record <file> --database <url> --out <needed.json.gz>
//	commits  --questions <needed.json.gz> --out <file> [--shard i/n]
//	answer   [--repo <owner/name>] (--git <clone> | --origin <url>) --questions <needed.json.gz>
//	         --out <answers.json.gz> [--shard i/n] [--parallel GOMAXPROCS] [--requests 4]
//	fold     --record <file> --answers <file>... --out <file>
//	replay   --record <file> --database <url> [--report <file>] [--window <from>/<to>]
//	sample   --git <clone> --questions <file> --out <file> [--repo <owner/name>] [--clean 500]
//	         [--conflicting 100] [--seed 1] [--parallel GOMAXPROCS]
//	bound    (--git <clone> | --origin <url>) --questions <file> --out <file> [--repo <owner/name>]
//	         [--cpu 2] [--replicas 1] [--maintain-at 0.5]
//
// sample compares the changed and unchanged conflict methods on a seeded sample of questions from
// the last base of a question set, and bound measures the warm and cold throughput of a worker
// size over a question set, with one maintenance pass of each worker inside the warm target base.
//
// A record's questions are found in rounds. A collect over a record that holds no answers answers
// each question clean, so it lists only the questions the evaluator and the judge reach on clean
// answers; once the real answers are folded in, they reach further questions. Repeat collect,
// answer and fold until collect lists no conflict question and no forward-merge pair, then
// replay. replay.Collect gives the rounds measured on one day of a repository.
//
// The answer subcommand records the 40-hex cybermonklabs/legion commit of its own build
// (buildversion.ConnectionBuild with its "legion@" prefix removed) in the answers file, and
// refuses to run when the build names no commit; no flag overrides it. The fold subcommand merges
// answer files into the record and appends one AnswerSet per file naming its commit, conflict
// method, shard, and bases.
//
// No token is ever read, printed, or put on a command line by this command. Progress output prints
// counts and elapsed times only, never a commit, path, or question.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/replay"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/pgdsn"
)

const usageText = `Usage: merge-window-replay <subcommand> [flags]

Subcommands:
  record   --repo <owner/name> --from <RFC3339> --to <RFC3339> --out <file.json.gz> [--reserve 0.4] [--gh-owners-dir <dir>] [--concurrency 8] [--dispatch-concurrency 2] [--dispatch-pace 250ms] [--read-timeout 2m] [--cache <dir>]
  collect  --record <file> --database <url> --out <needed.json.gz>
  commits  --questions <needed.json.gz> --out <file> [--shard i/n]
  answer   [--repo <owner/name>] (--git <clone> | --origin <url>) --questions <needed.json.gz> --out <answers.json.gz> [--shard i/n] [--parallel GOMAXPROCS] [--requests 4]
  fold     --record <file> --answers <file>... --out <file>
  replay   --record <file> --database <url> [--report <file>] [--window <from>/<to>]
  sample   --git <clone> --questions <file> --out <file> [--repo <owner/name>] [--clean 500] [--conflicting 100] [--seed 1] [--parallel GOMAXPROCS]
  bound    (--git <clone> | --origin <url>) --questions <file> --out <file> [--repo <owner/name>] [--cpu 2] [--replicas 1] [--maintain-at 0.5]
`

// buildCommit returns the 40-hex cybermonklabs/legion commit of this binary's build, or "" when
// the build names none. Tests replace it to supply a commit without stamping the test binary.
var buildCommit = func() string {
	commit, ok := strings.CutPrefix(buildversion.ConnectionBuild(), "legion@")
	if !ok {
		return ""
	}
	return commit
}

func main() {
	// Discard slog.Default() so libraries that log through the default logger (such as
	// conflicts.NewHandler) never write commits, paths, or error text to stdout or stderr.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	log := slog.New(logging.NewCloudHandler(os.Stderr))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, log))
}

// run executes one CLI invocation and returns the process exit status (0 or 1).
func run(ctx context.Context, args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintf(stderr, "missing subcommand\n%s", usageText)
		return 1
	}
	sub := args[0]
	rest := args[1:]
	if sub == "-h" || sub == "--help" || sub == "help" {
		_, _ = io.WriteString(stdout, usageText)
		return 0
	}

	var code int
	var err error
	switch sub {
	case "record":
		err = runRecord(ctx, rest, stdout, log)
	case "collect":
		err = runCollect(ctx, rest, stdout, log)
	case "commits":
		err = runCommits(ctx, rest, stdout)
	case "answer":
		err = runAnswer(ctx, rest, stdout, log)
	case "fold":
		err = runFold(ctx, rest, stdout)
	case "replay":
		code, err = runReplay(ctx, rest, stdout, stderr, log)
	case "sample":
		err = runSample(ctx, rest, log, stdout)
	case "bound":
		err = runBound(ctx, rest, log, stdout)
	default:
		if flagNameShape.MatchString(sub) {
			_, _ = fmt.Fprintf(stderr, "unknown subcommand %q\n%s", sub, usageText)
		} else {
			_, _ = fmt.Fprintf(stderr, "unknown subcommand (the argument is not printed)\n%s", usageText)
		}
		return 1
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		log.Error("merge-window-replay failed", "subcommand", sub, "error", err)
		_, _ = fmt.Fprintf(stderr, "merge-window-replay %s: %v\n", sub, err)
		return 1
	}
	return code
}

// parseFlags parses args into fs without echoing raw arguments on error: Go's flag package quotes
// the argument it refuses (`bad flag syntax: ---database=<dsn>`, `invalid value "--database=<dsn>"
// for flag -parallel`), which would print a PostgreSQL URL and its password to stderr and logs. On
// -h / --help it prints the subcommand's usage to stdout and returns flag.ErrHelp so run exits 0.
func parseFlags(fs *flag.FlagSet, args []string, stdout io.Writer) error {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintf(stdout, "Usage: merge-window-replay %s [flags]\n", fs.Name())
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return flag.ErrHelp
		}
		return fmt.Errorf("%s; the argument is not printed, since it can hold a database URL and its password", flagRefusal(fs.Name(), err))
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%d unexpected argument(s), not printed, since one can be a database URL and its password", fs.NArg())
	}
	return nil
}

// flagRefusal is err, a parse error of Go's flag package for sub, in words that name the flag and
// never the argument it refused, which can be a database URL given to another flag or misspelt
// (`---database=<dsn>`). A name is printed only in a flag name's shape (flagNameShape): a misspelt
// flag can be the URL itself (`-postgres://<user>:<password>@…`).
func flagRefusal(sub string, err error) string {
	text := err.Error()
	if strings.HasPrefix(text, "invalid value ") || strings.HasPrefix(text, "invalid boolean value ") {
		// `invalid value "<value>" for flag -<name>: <why>`, `invalid boolean value "<value>" for -<name>: <why>`
		at := strings.LastIndex(text, " for flag -")
		skip := len(" for flag -")
		if at < 0 {
			at, skip = strings.LastIndex(text, " for -"), len(" for -")
		}
		if at >= 0 {
			name, _, _ := strings.Cut(text[at+skip:], ":")
			if flagNameShape.MatchString(name) {
				return "-" + name + " was given a value it cannot read"
			}
		}
		return "a flag was given a value it cannot read"
	}
	for _, rule := range []struct{ prefix, why string }{
		{"flag needs an argument: ", "needs a value, and none follows it"},
		{"flag provided but not defined: ", "is no flag " + sub + " takes"},
		{"bad flag syntax: ", "has no flag's syntax"},
	} {
		if word, ok := strings.CutPrefix(text, rule.prefix); ok {
			dashes := word[:len(word)-len(strings.TrimLeft(word, "-"))]
			name, _, _ := strings.Cut(strings.TrimLeft(word, "-"), "=")
			if flagNameShape.MatchString(name) {
				return fmt.Sprintf("%q %s", dashes+name, rule.why)
			}
			return `an argument beginning with "-" ` + rule.why
		}
	}
	return "an argument cannot be read as a flag"
}

// flagNameShape is the shape of a flag's name: a letter, then letters, digits and "-".
var flagNameShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

func runRecord(ctx context.Context, args []string, stdout io.Writer, log *slog.Logger) error {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	var repo, fromRaw, toRaw, outPath, ghOwnersDir, cacheDir string
	var reserve float64
	var concurrency, dispatchConcurrency int
	var readTimeout, dispatchPace time.Duration
	fs.StringVar(&repo, "repo", "", "repository as owner/name (required)")
	fs.StringVar(&fromRaw, "from", "", "window start in RFC3339 (required)")
	fs.StringVar(&toRaw, "to", "", "window end in RFC3339 (required)")
	fs.StringVar(&outPath, "out", "", "output record path, .json or .json.gz (required)")
	fs.Float64Var(&reserve, "reserve", 0.4, "fraction of GraphQL rate limit kept in reserve, in (0, 1)")
	fs.StringVar(&ghOwnersDir, "gh-owners-dir", "", "directory holding per-owner gh config subdirectories")
	fs.IntVar(&concurrency, "concurrency", 8, "maximum independent GitHub reads in flight")
	fs.IntVar(&dispatchConcurrency, "dispatch-concurrency", 2, "maximum Dispatch reads in flight")
	fs.DurationVar(&dispatchPace, "dispatch-pace", 250*time.Millisecond, "least time between the starts of two Dispatch reads, 0 for none")
	fs.DurationVar(&readTimeout, "read-timeout", defaultReadTimeout, "deadline for each gh or dispatch read call")
	fs.StringVar(&cacheDir, "cache", "", "directory caching successful reads so a failed run resumes; holds the repository's history (0700/0600) and stays on this machine")
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if repo == "" || fromRaw == "" || toRaw == "" || outPath == "" {
		return errors.New("record requires --repo, --from, --to, and --out")
	}
	if reserve <= 0 || reserve >= 1 || math.IsNaN(reserve) {
		return fmt.Errorf("--reserve must be between 0 and 1, got %v", reserve)
	}
	if concurrency < 1 {
		return fmt.Errorf("--concurrency must be >= 1, got %d", concurrency)
	}
	if dispatchConcurrency < 1 {
		return fmt.Errorf("--dispatch-concurrency must be >= 1, got %d", dispatchConcurrency)
	}
	if dispatchPace < 0 {
		return fmt.Errorf("--dispatch-pace must be >= 0, got %s", dispatchPace)
	}
	if readTimeout <= 0 {
		return fmt.Errorf("--read-timeout must be > 0, got %s", readTimeout)
	}
	from, err := time.Parse(time.RFC3339Nano, fromRaw)
	if err != nil {
		return fmt.Errorf("parse --from: %w", err)
	}
	to, err := time.Parse(time.RFC3339Nano, toRaw)
	if err != nil {
		return fmt.Errorf("parse --to: %w", err)
	}

	rawGH := newGHGitHubReader(repo, ghOwnersDir)
	rawGH.readTimeout = readTimeout
	rawGH.log = log
	rawD := &dispatchCLIReader{readTimeout: readTimeout}
	var gh replay.GitHubReader = rawGH
	var d replay.DispatchReader = rawD
	if cacheDir != "" {
		cache, err := newReadCache(cacheDir, log)
		if err != nil {
			return err
		}
		gh = &cachedGitHubReader{inner: rawGH, cache: cache}
		d = &cachedDispatchReader{inner: rawD, cache: cache}
	}
	opt := replay.RecordOptions{
		ReserveFraction:     reserve,
		Concurrency:         concurrency,
		DispatchConcurrency: dispatchConcurrency,
		DispatchPace:        dispatchPace,
		Log:                 log,
	}
	started := time.Now()
	rec, err := replay.RecordWindow(ctx, gh, d, repo, from, to, opt)
	if err != nil {
		return err
	}
	if err := ensureParentDir(outPath); err != nil {
		return err
	}
	if err := replay.WriteRecord(outPath, rec); err != nil {
		return err
	}

	var heads, reviews int
	for _, p := range rec.Pulls {
		heads += len(p.Heads)
		reviews += len(p.Reviews)
	}
	unreadByKind := map[string]int{}
	for _, u := range rec.Unread {
		unreadByKind[u.Kind]++
	}
	kinds := slices.Sorted(maps.Keys(unreadByKind))
	unreadSummary := "none"
	if len(kinds) > 0 {
		parts := make([]string, len(kinds))
		for i, k := range kinds {
			parts[i] = fmt.Sprintf("%s %d", k, unreadByKind[k])
		}
		unreadSummary = strings.Join(parts, ", ")
	}

	elapsed := time.Since(started).Round(time.Millisecond)
	_, _ = fmt.Fprintf(stdout, "Recorded %s, from %s to %s (elapsed %s)\n",
		rec.Repo, rec.From.UTC().Format(time.RFC3339), rec.To.UTC().Format(time.RFC3339), elapsed)
	_, _ = fmt.Fprintf(stdout, "Pull requests: %d; heads: %d; reviews: %d; issues: %d\n",
		len(rec.Pulls), heads, reviews, len(rec.Issues))
	_, _ = fmt.Fprintf(stdout, "Unread facts: %d (%s)\n", len(rec.Unread), unreadSummary)
	_, _ = fmt.Fprintf(stdout, "Notes: %d\n", len(rec.Notes))
	_, _ = fmt.Fprintf(stdout, "GraphQL points spent: %d\n", rawGH.Points())
	return nil
}

func runCollect(ctx context.Context, args []string, stdout io.Writer, log *slog.Logger) error {
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	var recordPath, databaseURL, outPath string
	fs.StringVar(&recordPath, "record", "", "input record path (required)")
	fs.StringVar(&databaseURL, "database", "", "PostgreSQL server URL (required)")
	fs.StringVar(&outPath, "out", "", "output needed-questions path (required)")
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if recordPath == "" || databaseURL == "" || outPath == "" {
		return errors.New("collect requires --record, --database, and --out")
	}

	started := time.Now()
	rec, err := replay.ReadRecord(recordPath)
	if err != nil {
		return err
	}

	var needed *replay.Needed
	if err := withTempDatabase(ctx, databaseURL, log, func(st *store.Store) error {
		var collectErr error
		needed, _, collectErr = replay.Collect(ctx, st, rec, replay.Options{Log: log})
		return collectErr
	}); err != nil {
		return err
	}

	if err := ensureParentDir(outPath); err != nil {
		return err
	}
	if err := replay.WriteNeeded(outPath, needed); err != nil {
		return err
	}

	var totalQuestions, totalPairs int
	for _, b := range needed.Bases {
		totalQuestions += len(b.Questions)
		totalPairs += len(b.Pairs)
	}
	elapsed := time.Since(started).Round(time.Millisecond)
	_, _ = fmt.Fprintf(stdout, "Collected for %s (elapsed %s): %d bases, %d conflict questions, %d forward-merge pairs\n",
		needed.Repo, elapsed, len(needed.Bases), totalQuestions, totalPairs)
	for i, b := range needed.Bases {
		_, _ = fmt.Fprintf(stdout, "  base %d: %d conflict questions, %d forward-merge pairs\n",
			i+1, len(b.Questions), len(b.Pairs))
	}
	return nil
}

func runCommits(ctx context.Context, args []string, stdout io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fs := flag.NewFlagSet("commits", flag.ContinueOnError)
	var questionsPath, outPath, shardRaw string
	fs.StringVar(&questionsPath, "questions", "", "input needed-questions path (required)")
	fs.StringVar(&outPath, "out", "", "output commit list path (required)")
	fs.StringVar(&shardRaw, "shard", "", "shard slice i/n (0 <= i < n)")
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if questionsPath == "" || outPath == "" {
		return errors.New("commits requires --questions and --out")
	}
	shard, err := replay.ParseShard(shardRaw)
	if err != nil {
		return fmt.Errorf("parse --shard: %w", err)
	}

	needed, err := replay.ReadNeeded(questionsPath)
	if err != nil {
		return err
	}

	seen := map[string]struct{}{}
	for i, b := range needed.Bases {
		if !shard.Includes(i) {
			continue
		}
		seen[b.Base] = struct{}{}
		for _, q := range b.Questions {
			if q.Below != "" {
				seen[q.Below] = struct{}{}
			}
			seen[q.Head] = struct{}{}
			seen[q.Protected] = struct{}{}
		}
		for _, p := range b.Pairs {
			seen[p.From] = struct{}{}
			seen[p.To] = struct{}{}
		}
	}
	commits := slices.Sorted(maps.Keys(seen))

	var buf strings.Builder
	buf.Grow(len(commits) * 41)
	for _, c := range commits {
		buf.WriteString(c)
		buf.WriteByte('\n')
	}
	if err := writeFileAtomic(outPath, []byte(buf.String())); err != nil {
		return fmt.Errorf("write commits %s: %w", outPath, err)
	}

	shardLabel := shard.String()
	if shardLabel == "" {
		shardLabel = "all"
	}
	_, _ = fmt.Fprintf(stdout, "Wrote %d commits for %s (shard %s)\n", len(commits), needed.Repo, shardLabel)
	return nil
}

func runAnswer(ctx context.Context, args []string, stdout io.Writer, log *slog.Logger) error {
	fs := flag.NewFlagSet("answer", flag.ContinueOnError)
	var repo, gitDir, origin, questionsPath, shardRaw, outPath string
	var parallel, requests int
	fs.StringVar(&repo, "repo", "", "repository as owner/name (optional; must match questions file when set)")
	fs.StringVar(&gitDir, "git", "", "local git clone (bare, regular, or worktree); mutually exclusive with --origin")
	fs.StringVar(&origin, "origin", "", "origin server URL (e.g. https://github.com); mutually exclusive with --git")
	fs.StringVar(&questionsPath, "questions", "", "input needed-questions path (required)")
	fs.StringVar(&shardRaw, "shard", "", "shard slice i/n (0 <= i < n)")
	fs.StringVar(&outPath, "out", "", "output answers path (required)")
	fs.IntVar(&parallel, "parallel", 0, "parallel git comparisons (0 uses GOMAXPROCS)")
	fs.IntVar(&requests, "requests", 4, "concurrent 64-question worker requests")
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if questionsPath == "" || outPath == "" {
		return errors.New("answer requires --questions and --out")
	}
	if (gitDir == "") == (origin == "") {
		return errors.New("answer requires exactly one of --git and --origin")
	}
	if parallel < 0 {
		return fmt.Errorf("--parallel must be non-negative, got %d", parallel)
	}
	if requests <= 0 {
		return fmt.Errorf("--requests must be positive, got %d", requests)
	}
	shard, err := replay.ParseShard(shardRaw)
	if err != nil {
		return fmt.Errorf("parse --shard: %w", err)
	}

	started := time.Now()
	needed, err := replay.ReadNeeded(questionsPath)
	if err != nil {
		return err
	}
	if repo != "" && repo != needed.Repo {
		return fmt.Errorf("--repo %q does not match the questions file's repository %q", repo, needed.Repo)
	}
	commit := buildCommit()
	if commit == "" {
		return errors.New(`this binary names no build commit; build from a checkout with no change or stamp one with -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=<40-hex commit>"`)
	}

	prevDefault := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(prevDefault)

	answers, err := replay.AnswerNeeded(ctx, needed, replay.AnswerOptions{
		Commit:   commit,
		GitDir:   gitDir,
		Origin:   origin,
		Parallel: parallel,
		Requests: requests,
		Shard:    shard,
		Log:      log,
	})
	if err != nil {
		return err
	}

	if err := ensureParentDir(outPath); err != nil {
		return err
	}
	if err := replay.WriteAnswers(outPath, answers); err != nil {
		return err
	}

	var conflictCount, conflictErrors, pairCount, pairErrors int
	for _, b := range answers.Bases {
		conflictCount += len(b.Answers)
		for _, a := range b.Answers {
			if a.Verdict == conflicts.VerdictError {
				conflictErrors++
			}
		}
		pairCount += len(b.Pairs)
		for _, p := range b.Pairs {
			if p.Error != "" {
				pairErrors++
			}
		}
	}
	shardLabel := shard.String()
	if shardLabel == "" {
		shardLabel = "all"
	}
	elapsed := time.Since(started).Round(time.Millisecond)
	_, _ = fmt.Fprintf(stdout, "Answered for %s (shard %s, elapsed %s): %d bases, %d conflict answers (%d errors), %d forward-merge answers (%d errors)\n",
		answers.Repo, shardLabel, elapsed, len(answers.Bases), conflictCount, conflictErrors, pairCount, pairErrors)
	return nil
}

type stringListFlag []string

func (f *stringListFlag) String() string { return strings.Join(*f, ",") }
func (f *stringListFlag) Set(v string) error {
	if v == "" {
		return errors.New("empty path")
	}
	*f = append(*f, v)
	return nil
}

// expandMultiValueFlag rewrites `--answers a b c --out x` (e.g. from shell globbing) into
// `--answers a --answers b --answers c --out x` while preserving repeated `--answers` flags.
func expandMultiValueFlag(args []string, name string) []string {
	longForm := "--" + name
	shortForm := "-" + name
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			out = append(out, args[i:]...)
			break
		}
		if arg == longForm || arg == shortForm {
			if i+1 >= len(args) {
				out = append(out, arg)
				continue
			}
			out = append(out, arg, args[i+1])
			i++
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				out = append(out, arg, args[i])
			}
			continue
		}
		out = append(out, arg)
	}
	return out
}

func runFold(ctx context.Context, args []string, stdout io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fs := flag.NewFlagSet("fold", flag.ContinueOnError)
	var recordPath, outPath string
	var answerPaths stringListFlag
	fs.StringVar(&recordPath, "record", "", "input record path (required)")
	fs.Var(&answerPaths, "answers", "answers file path; may be repeated or given multiple paths (required)")
	fs.StringVar(&outPath, "out", "", "output folded record path (required)")
	if err := parseFlags(fs, expandMultiValueFlag(args, "answers"), stdout); err != nil {
		return err
	}
	if recordPath == "" || len(answerPaths) == 0 || outPath == "" {
		return errors.New("fold requires --record, --answers, and --out")
	}

	started := time.Now()
	rec, err := replay.ReadRecord(recordPath)
	if err != nil {
		return err
	}
	allAnswers := make([]*replay.Answers, 0, len(answerPaths))
	for _, p := range answerPaths {
		a, err := replay.ReadAnswers(p)
		if err != nil {
			return err
		}
		allAnswers = append(allAnswers, a)
	}
	if err := replay.Fold(rec, allAnswers...); err != nil {
		return err
	}
	if err := ensureParentDir(outPath); err != nil {
		return err
	}
	if err := replay.WriteRecord(outPath, rec); err != nil {
		return err
	}

	elapsed := time.Since(started).Round(time.Millisecond)
	_, _ = fmt.Fprintf(stdout, "Folded %d answer files into %s (elapsed %s): %d bases, %d commits, %d paths, %d forward-merge answers\n",
		len(allAnswers), rec.Repo, elapsed, len(rec.Answers), len(rec.Commits), len(rec.Paths), len(rec.ForwardMerges))
	return nil
}

// runReplay replays the record at --record through the evaluator in a database of its own, prints
// the report (replay.Report.String) to stdout and to --report where set, and returns the exit
// status replay.ExitCode gives it, with each of the report's reasons on stderr where it is 1: a
// verdict that breaks a rule, an unchecked item that names no unread fact of the record or whose
// verdict posts a new success, a question the record holds no answer for, or a request the fakes
// do not serve. An unchecked item that names an unread fact of the record fails nothing (R3).
func runReplay(ctx context.Context, args []string, stdout, stderr io.Writer, log *slog.Logger) (int, error) {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	var recordPath, databaseURL, reportPath, windowRaw string
	fs.StringVar(&recordPath, "record", "", "input record path (required)")
	fs.StringVar(&databaseURL, "database", "", "PostgreSQL server URL (required)")
	fs.StringVar(&reportPath, "report", "", "optional path to also write the report")
	fs.StringVar(&windowRaw, "window", "", "optional window span <from>/<to> in RFC3339 the record must cover")
	if err := parseFlags(fs, args, stdout); err != nil {
		return 1, err
	}
	if recordPath == "" || databaseURL == "" {
		return 1, errors.New("replay requires --record and --database")
	}

	var winFrom, winTo time.Time
	hasWindow := windowRaw != ""
	if hasWindow {
		var err error
		winFrom, winTo, err = parseWindowSpan(windowRaw)
		if err != nil {
			return 1, err
		}
	}

	rec, err := replay.ReadRecord(recordPath)
	if err != nil {
		return 1, err
	}
	if hasWindow && (rec.From.After(winFrom) || rec.To.Before(winTo)) {
		return 1, fmt.Errorf("record window %s/%s does not cover requested --window %s/%s",
			rec.From.UTC().Format(time.RFC3339), rec.To.UTC().Format(time.RFC3339),
			winFrom.UTC().Format(time.RFC3339), winTo.UTC().Format(time.RFC3339))
	}

	var res *replay.Result
	if err := withTempDatabase(ctx, databaseURL, log, func(st *store.Store) error {
		var runErr error
		res, runErr = replay.Run(ctx, st, rec, replay.Options{Log: log})
		return runErr
	}); err != nil {
		return 1, err
	}

	judgement := replay.Judge(rec, res)
	merges := replay.Merges(rec, res)
	report := replay.NewReport(rec, res, judgement, merges)
	text := report.String()
	_, _ = io.WriteString(stdout, text)
	if reportPath != "" {
		if err := ensureParentDir(reportPath); err != nil {
			return 1, err
		}
		if err := os.WriteFile(reportPath, []byte(text), 0o644); err != nil {
			return 1, fmt.Errorf("write report %s: %w", reportPath, err)
		}
	}

	code := replay.ExitCode(report)
	if code != 0 {
		_, _ = fmt.Fprintf(stderr, "merge-window-replay replay: NOT OK (%s)\n", strings.Join(report.Reasons(), ", "))
	}
	return code, nil
}

func parseWindowSpan(raw string) (time.Time, time.Time, error) {
	fromRaw, toRaw, ok := strings.Cut(raw, "/")
	if !ok || strings.Contains(toRaw, "/") || fromRaw == "" || toRaw == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("--window must be <from>/<to> in RFC3339, got %q", raw)
	}
	from, err := time.Parse(time.RFC3339Nano, fromRaw)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse --window start: %w", err)
	}
	to, err := time.Parse(time.RFC3339Nano, toRaw)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse --window end: %w", err)
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, fmt.Errorf("--window start %s is not before end %s",
			from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	}
	return from.UTC(), to.UTC(), nil
}

func ensureParentDir(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	return os.MkdirAll(dir, 0o755)
}

func writeFileAtomic(path string, data []byte) (retErr error) {
	if err := ensureParentDir(path); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".merge-window-replay-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if retErr != nil {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

var lastDBStamp atomic.Int64

func nextDatabaseName() string {
	for {
		now := time.Now().UnixNano()
		prev := lastDBStamp.Load()
		next := now
		if next <= prev {
			next = prev + 1
		}
		if lastDBStamp.CompareAndSwap(prev, next) {
			return fmt.Sprintf("mwr_%d", next)
		}
	}
}

// WithoutJIT returns the SQL statement that disables PostgreSQL LLVM JIT for the named database,
// matching production Dispatch's database settings.
func WithoutJIT(name string) string {
	return "alter database " + name + " set jit = off"
}

// withTempDatabase creates a fresh database (mwr_<unix nanos>) on the server named by rawURL,
// disables JIT on it, opens and migrates it with store.Open and Migrate, invokes fn, and closes
// and drops the database before returning. Never uses rawURL's own database and never prints
// credentials from rawURL.
func withTempDatabase(ctx context.Context, rawURL string, log *slog.Logger, fn func(*store.Store) error) (retErr error) {
	if err := pgdsn.Refusal("--database", rawURL); err != nil {
		return err
	}
	if !strings.HasPrefix(rawURL, "postgres://") && !strings.HasPrefix(rawURL, "postgresql://") {
		return errors.New("--database must be a postgres:// or postgresql:// URL")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("--database URL does not parse")
	}

	adminURL := withDatabase(*parsed, "postgres")
	dbName := nextDatabaseName()
	dbURL := withDatabase(*parsed, dbName)

	adminConn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return pgdsn.ConnectError("--database", rawURL, err)
	}
	if _, err := adminConn.Exec(ctx, "create database "+dbName+" strategy file_copy"); err != nil {
		_ = adminConn.Close(ctx)
		return fmt.Errorf("create temporary database %s: %w", dbName, err)
	}
	defer func() {
		dropErr := dropTempDatabase(adminURL, rawURL, dbName)
		if dropErr != nil {
			log.Warn("failed to drop temporary replay database", "database", dbName, "error", dropErr)
			if retErr == nil {
				retErr = dropErr
			}
		}
	}()
	if _, err := adminConn.Exec(ctx, WithoutJIT(dbName)); err != nil {
		_ = adminConn.Close(ctx)
		return fmt.Errorf("configure temporary database %s: %w", dbName, err)
	}
	_ = adminConn.Close(ctx)

	st, err := store.Open(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("open temporary database %s: %w", dbName, err)
	}
	defer st.Pool.Close()

	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate temporary database %s: %w", dbName, err)
	}
	return fn(st)
}

func dropTempDatabase(adminURL, rawURL, dbName string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		return fmt.Errorf("connect to drop temporary database %s: %w", dbName, pgdsn.ConnectError("--database", rawURL, err))
	}
	defer func() { _ = conn.Close(ctx) }()

	// Retry plain drop briefly while PostgreSQL finishes tearing down the closed pool's backends,
	// falling back to WITH (FORCE) if connections remain.
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, err = conn.Exec(ctx, "drop database if exists "+dbName)
		if err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55006" || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, forceErr := conn.Exec(ctx, "drop database if exists "+dbName+" with (force)"); forceErr != nil {
		return fmt.Errorf("drop temporary database %s: %w", dbName, forceErr)
	}
	return nil
}

// withDatabase returns server with its database path set to database and any dbname/database query
// parameters removed, keeping all other query parameters byte-for-byte.
func withDatabase(server url.URL, database string) string {
	server.Path, server.RawPath = "/"+database, ""
	var kept []string
	for pair := range strings.SplitSeq(server.RawQuery, "&") {
		if pair == "" {
			continue
		}
		key, _, _ := strings.Cut(pair, "=")
		if name, err := url.PathUnescape(key); err == nil && (name == "dbname" || name == "database") {
			continue
		}
		kept = append(kept, pair)
	}
	server.RawQuery = strings.Join(kept, "&")
	return server.String()
}

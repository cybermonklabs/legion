package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim/collect"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// collectFlags is what `legion-sim collect` and `legion-sim collect git-wants` are told: the
// window, where each system is read from, the files and clones an operator gathered, and what
// the raw directory records beside its inputs. Both commands take the same flags, since
// git-wants reads the same window to say which commits a clone still needs.
type collectFlags struct {
	project       string
	from, to      string
	before, after time.Duration

	dispatchURL   string
	tokenFile     string
	concurrency   int
	githubAPI     string
	githubTokenIn string
	reserve       int
	rate          float64

	logs      []string
	launcher  []string
	provider  string
	manifests []string

	gitDirs   []string
	memoryCap int64

	skip []string

	tickInterval    time.Duration
	gateSteps       []string
	defaultAssignee string
	parts           []string
	collector       string

	out string
}

// bind gives flags to the command every collection takes them from.
func (f *collectFlags) bind(cmd *cobra.Command) {
	set := cmd.PersistentFlags()
	set.StringVar(&f.project, "project", "", "the Dispatch project key of the daemon whose window is collected")
	set.StringVar(&f.from, "from", "", "the start of the window, as a time (2026-11-16T22:50:00Z)")
	set.StringVar(&f.to, "to", "", "the end of the window, as a time")
	set.DurationVar(&f.before, "before", 0, "how far before the window its inputs reach")
	set.DurationVar(&f.after, "after", 0, "how far past the window its inputs reach, the run-out")
	set.StringVar(&f.dispatchURL, "dispatch-url", os.Getenv("DISPATCH_URL"), "the base URL of Dispatch (DISPATCH_URL)")
	set.StringVar(&f.tokenFile, "dispatch-token-file", os.Getenv("DISPATCH_TOKEN_FILE"),
		"the file holding the Dispatch token (DISPATCH_TOKEN_FILE)")
	set.IntVar(&f.concurrency, "concurrency", 0, "how many issues are read from Dispatch at once (0 for the default)")
	set.StringVar(&f.githubAPI, "github-api", collect.DefaultGitHubAPI, "the base URL of GitHub's REST API")
	set.StringVar(&f.githubTokenIn, "github-token-env", "", "the name of the environment variable holding the GitHub token")
	set.IntVar(&f.reserve, "github-reserve", collect.DefaultGitHubReserve,
		"how many requests of GitHub's quota the collection leaves the daemon and the other roles (0 for no reserve)")
	set.Float64Var(&f.rate, "github-rate", collect.DefaultGitHubRate,
		"the most requests a second the collection sends GitHub (0 for no pacing)")
	set.StringArrayVar(&f.logs, "log", nil, "a file or directory of the daemon's lines (repeatable)")
	set.StringArrayVar(&f.launcher, "launcher-log", nil, "a file or directory of the launcher's lines (repeatable)")
	set.StringVar(&f.provider, "provider", "", "the file of the deployment's record of the model provider")
	set.StringArrayVar(&f.manifests, "log-manifest", nil,
		"a file of sha256 digests of the gathered files, as sha256sum writes them (repeatable)")
	set.StringArrayVar(&f.gitDirs, "git-dir", nil, "a local clone, as <owner>/<repo>=<path> (repeatable)")
	set.Int64Var(&f.memoryCap, "git-memory-cap", 0, "the memory guard's cap on git's processes, in bytes (0 for the default)")
	set.StringArrayVar(&f.skip, "skip-repository", nil,
		"a repository the collection reads nothing of, as <owner>/<repo> (repeatable)")
	set.DurationVar(&f.tickInterval, "tick-interval", 0, "the deployment's controller wake interval")
	set.StringArrayVar(&f.gateSteps, "gate-step", nil, "a step of the deployment's design gate (repeatable)")
	set.StringVar(&f.defaultAssignee, "default-assignee", "", "the project's default assignee at the start of the inputs' reach")
	set.StringArrayVar(&f.parts, "part", nil,
		"a part of the window, as <start>,<release>,<commit>,<rule> (repeatable)")
	set.StringVar(&f.collector, "collector", "", "the commit of the repository the collection runs from")
	set.StringVar(&f.out, "out", "", "the raw directory to write, which must be missing or empty")
}

// config is the collection the flags name. It refuses a flag no collection can run with, and
// reads the Dispatch token from the file and the GitHub token from the environment variable the
// flags name, neither of which it prints anywhere.
func (f *collectFlags) config(needsOut bool) (collect.Config, error) {
	cfg := collect.Config{
		Project: f.project, Before: f.before, After: f.after,
		DispatchURL: f.dispatchURL, Concurrency: f.concurrency,
		GitHubAPI: f.githubAPI, Reserve: f.reserve, Rate: f.rate,
		Logs: f.logs, LauncherLogs: f.launcher, Provider: f.provider, Manifests: f.manifests,
		MemoryCap: f.memoryCap, SkipRepositories: f.skip,
		TickInterval: f.tickInterval, GateSteps: f.gateSteps, DefaultAssignee: f.defaultAssignee,
		Collector: f.collector, Out: f.out,
	}
	var err error
	if cfg.From, err = readTime("--from", f.from); err != nil {
		return collect.Config{}, err
	}
	if cfg.To, err = readTime("--to", f.to); err != nil {
		return collect.Config{}, err
	}
	switch {
	case f.tokenFile == "":
		return collect.Config{}, usageError{errors.New("--dispatch-token-file is required, or DISPATCH_TOKEN_FILE in the environment")}
	case f.githubTokenIn == "":
		return collect.Config{}, usageError{errors.New("--github-token-env is required: the name of the variable holding the GitHub token")}
	case needsOut && f.out == "":
		return collect.Config{}, usageError{errors.New("--out is required")}
	case f.project == "":
		return collect.Config{}, usageError{errors.New("--project is required")}
	case len(f.logs) == 0:
		return collect.Config{}, usageError{errors.New("--log is required: a file or directory of the daemon's lines")}
	case f.tickInterval <= 0:
		return collect.Config{}, usageError{errors.New("--tick-interval is required: the deployment's controller wake interval")}
	case f.collector == "":
		return collect.Config{}, usageError{errors.New("--collector is required: the commit the collection runs from")}
	}
	token, err := os.ReadFile(f.tokenFile)
	if err != nil {
		return collect.Config{}, fmt.Errorf("read the Dispatch token: %w", err)
	}
	if cfg.DispatchToken = strings.TrimSpace(string(token)); cfg.DispatchToken == "" {
		return collect.Config{}, fmt.Errorf("the Dispatch token file %s is empty", f.tokenFile)
	}
	if cfg.GitHubToken = os.Getenv(f.githubTokenIn); cfg.GitHubToken == "" {
		return collect.Config{}, fmt.Errorf("the environment variable %s, which --github-token-env names, holds no GitHub token",
			f.githubTokenIn)
	}
	if cfg.GitDirs, err = readGitDirs(f.gitDirs); err != nil {
		return collect.Config{}, err
	}
	if cfg.Parts, err = readParts(f.parts); err != nil {
		return collect.Config{}, err
	}
	return cfg, nil
}

// readTime is a flag's value as a time.
func readTime(flag, value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, usageError{fmt.Errorf("%s is required", flag)}
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, usageError{fmt.Errorf("%s %q is no time (2026-11-16T22:50:00Z)", flag, value)}
	}
	return at.UTC(), nil
}

// readGitDirs is the clones the --git-dir flags name, by repository.
func readGitDirs(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	dirs := make(map[string]string, len(values))
	for _, value := range values {
		repo, dir, found := strings.Cut(value, "=")
		if !found || repo == "" || dir == "" {
			return nil, usageError{fmt.Errorf("--git-dir %q is no <owner>/<repo>=<path>", value)}
		}
		if held, taken := dirs[repo]; taken && held != dir {
			return nil, usageError{fmt.Errorf("--git-dir names two clones of %s: %s and %s", repo, held, dir)}
		}
		dirs[repo] = dir
	}
	return dirs, nil
}

// readParts is the parts the --part flags name: each one's start, release, commit and rule.
func readParts(values []string) ([]raw.RawPart, error) {
	parts := make([]raw.RawPart, 0, len(values))
	for _, value := range values {
		fields := strings.Split(value, ",")
		if len(fields) != 4 {
			return nil, usageError{fmt.Errorf("--part %q is no <start>,<release>,<commit>,<rule>", value)}
		}
		start, err := readTime("--part", strings.TrimSpace(fields[0]))
		if err != nil {
			return nil, err
		}
		part := raw.RawPart{
			Start:   start,
			Release: strings.TrimSpace(fields[1]),
			Commit:  strings.TrimSpace(fields[2]),
			Rule:    strings.TrimSpace(fields[3]),
		}
		if part.Rule == "" {
			return nil, usageError{fmt.Errorf("--part %q names no rule", value)}
		}
		parts = append(parts, part)
	}
	return parts, nil
}

// newCollectCommand is `legion-sim collect`, which reads a recorded window into a raw directory,
// and `legion-sim collect git-wants`, which prints the commits that window needs and no clone
// given holds, so an operator fetches them before the collection runs.
func newCollectCommand(stdout io.Writer) *cobra.Command {
	flags := &collectFlags{}
	cmd := &cobra.Command{
		Use:   "collect",
		Short: "read a recorded window from Dispatch, GitHub, the gathered logs and the given clones into a raw directory",
		Long: "Read a recorded window into a raw directory, which `legion-sim build` turns into a window file.\n" +
			"Every request it sends Dispatch and GitHub is a GET, and every git command reads a clone the caller gives\n" +
			"with no transport at all, so the collection only reads. The daemon's and the launcher's lines, the\n" +
			"provider's minutes and git's objects are gathered outside it, which the simulator's page says how to do.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := flags.config(true)
			if err != nil {
				return err
			}
			cfg.Stderr = cmd.ErrOrStderr()
			collected, err := collect.Collect(cmd.Context(), cfg)
			if err != nil {
				return err
			}
			printCollected(stdout, cfg.Out, collected)
			return nil
		},
	}
	flags.bind(cmd)
	wants := &cobra.Command{
		Use:   "git-wants",
		Short: "print the commits the window needs that no clone given holds",
		Long: "Print one line for each commit the window needs that no clone given with --git-dir holds:\n" +
			"the repository, the commit, and the pull request whose head it is. It writes nothing and takes no --out.",
		Args: noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := flags.config(false)
			if err != nil {
				return err
			}
			cfg.Stderr = cmd.ErrOrStderr()
			wanted, err := collect.GitWants(cmd.Context(), cfg)
			if err != nil {
				return err
			}
			for _, want := range wanted {
				if want.PR > 0 {
					fmt.Fprintf(stdout, "%s %s #%d\n", want.Repo, want.SHA, want.PR)
					continue
				}
				fmt.Fprintf(stdout, "%s %s\n", want.Repo, want.SHA)
			}
			return nil
		},
	}
	return holdsCommands(cmd, wants)
}

// printCollected tells what a collection read and wrote, in the raw directory out.
func printCollected(stdout io.Writer, out string, collected collect.Collected) {
	fmt.Fprintf(stdout, "raw directory: %s\n", out)
	fmt.Fprintf(stdout, "files: %d\n", len(collected.Files))
	fmt.Fprintf(stdout, "daemon lines: %d; launcher lines: %d; provider minutes: %d\n",
		collected.LogLines, collected.LauncherLines, collected.ProviderMinutes)
	fmt.Fprintf(stdout, "issues: %d; Dispatch has no %d of them\n", collected.Issues, len(collected.Missing))
	if len(collected.MissingAncestors) > 0 {
		fmt.Fprintf(stdout, "ancestors Dispatch does not have: %s\n", strings.Join(collected.MissingAncestors, ", "))
	}
	fmt.Fprintf(stdout, "repositories: %s\n", strings.Join(collected.Repositories, ", "))
	fmt.Fprintf(stdout, "pull requests: %d; heads: %d; verdicts: %d, of which conflicts: %d\n",
		collected.PullRequests, collected.Heads, collected.Verdicts, collected.Conflicts)
	fmt.Fprintf(stdout, "pairs merged: %d, of which conflicts: %d\n", collected.Pairs, collected.PairConflicts)
	for _, skipped := range collected.Skipped {
		named := "no issue of the window names it"
		if len(skipped.Issues) > 0 {
			named = "named by " + strings.Join(skipped.Issues, ", ")
		}
		fmt.Fprintf(stdout, "skipped: %s (%s)\n", skipped.Repo, named)
	}
	fmt.Fprintf(stdout, "inputs the window lacks: %d\n", len(collected.Unread))
	fmt.Fprintf(stdout, "reads: %d of Dispatch, %d of GitHub; git held at most %d bytes\n",
		collected.DispatchReads, collected.GitHubReads, collected.PeakMemory)
}

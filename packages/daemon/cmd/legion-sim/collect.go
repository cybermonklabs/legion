package main

import (
	"cmp"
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
// git-wants reads the same window to say what the clones given do not answer; both take
// --merges besides, which merges the git phase makes and git-wants names; collect takes
// --resume, which carries on the raw directory it writes, and --refresh-logs, which has that
// resume read the gathered logs again for the lines of a pod's start, teardown or absence; and
// git-wants takes --raw, the raw directory it reads and never writes, and --merges-left, what the
// git phase of that directory has left to merge.
type collectFlags struct {
	project       string
	from, to      string
	before, after time.Duration

	dispatchURL   string
	tokenFile     string
	proxySocket   string
	concurrency   int
	githubAPI     string
	githubTokenIn []string
	adminTokenIn  []string
	reserve       int
	rate          float64

	logs      []string
	launcher  []string
	provider  string
	manifests []string

	gitDirs      []string
	memoryCap    int64
	verdictsFrom []string

	skip []string

	tickInterval    time.Duration
	gateSteps       []string
	defaultAssignee string
	parts           []string
	collector       string

	out         string
	resume      bool
	refreshLogs bool
	merges      string
	raw         string
	mergesLeft  bool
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
	set.StringVar(&f.proxySocket, "dispatch-proxy-socket", os.Getenv("DISPATCH_PROXY_SOCKET"),
		"the unix socket of a dispatch proxy, which reads Dispatch with its session's broker token; where it is set, "+
			"--dispatch-url and --dispatch-token-file are not read (DISPATCH_PROXY_SOCKET)")
	set.IntVar(&f.concurrency, "concurrency", 0, "how many issues are read from Dispatch at once (0 for the default)")
	set.StringVar(&f.githubAPI, "github-api", collect.DefaultGitHubAPI, "the base URL of GitHub's REST API")
	set.StringArrayVar(&f.githubTokenIn, "github-token-env", nil,
		"the environment variable holding a GitHub token, as <owner>=<VARIABLE> for the repositories of that owner "+
			"or <VARIABLE> for those of every owner no other names (repeatable)")
	set.StringArrayVar(&f.adminTokenIn, "github-admin-token-env", nil,
		"the environment variable holding an owner's GitHub admin read token, as <owner>=<VARIABLE>, which the reads "+
			"of that owner's rulesets, branch protection, grants and audit log carry; an owner no flag names is read of "+
			"none of them, and the window names what they give unread (repeatable)")
	set.IntVar(&f.reserve, "github-reserve", collect.DefaultGitHubReserve,
		"how many requests of GitHub's quota the collection leaves the daemon and the other roles (0 for no reserve)")
	set.Float64Var(&f.rate, "github-rate", collect.DefaultGitHubRate,
		"the most requests a second the collection sends GitHub (0 for no pacing)")
	set.StringArrayVar(&f.logs, "log", nil, "a file or directory of the daemon's lines (repeatable)")
	set.StringArrayVar(&f.launcher, "launcher-log", nil, "a file or directory of the launcher's lines (repeatable)")
	set.StringVar(&f.provider, "provider", "", "the file of the deployment's record of the model provider")
	set.StringArrayVar(&f.manifests, "log-manifest", nil,
		"a file of sha256 digests of the gathered files, as sha256sum writes them, each name a path from the "+
			"manifest's own directory (repeatable)")
	set.StringArrayVar(&f.gitDirs, "git-dir", nil, "a local clone, as <owner>/<repo>=<path> (repeatable)")
	set.Int64Var(&f.memoryCap, "git-memory-cap", 0, "the memory guard's cap on git's processes, in bytes (0 for the default)")
	set.StringArrayVar(&f.verdictsFrom, "verdicts-from", nil,
		"the raw directory of another collection whose git verdicts this one takes in place of merging them again: "+
			"a pair of commits it holds git's verdict of is merged no more here, and the directory is only read "+
			"(repeatable)")
	set.StringArrayVar(&f.skip, "skip-repository", nil,
		"a repository the collection reads nothing of, as <owner>/<repo> (repeatable)")
	set.DurationVar(&f.tickInterval, "tick-interval", 0, "the deployment's controller wake interval")
	set.StringArrayVar(&f.gateSteps, "gate-step", nil, "a step of the deployment's design gate (repeatable)")
	set.StringVar(&f.defaultAssignee, "default-assignee", "", "the project's default assignee at the start of the inputs' reach")
	set.StringArrayVar(&f.parts, "part", nil,
		"a part of the window, as <start>,<release>,<commit>,<rule> (repeatable)")
	set.StringVar(&f.collector, "collector", "", "the commit of the repository the collection runs from")
	set.StringVar(&f.out, "out", "", "the raw directory to write, which must be missing or empty unless --resume")
}

// config is the collection the flags name. It refuses a flag no collection can run with, and
// reads a GitHub token from each environment variable the flags name and, where no proxy socket
// is named, the Dispatch token from its file, none of which it prints anywhere. A socket named
// beside a token file is what Dispatch is read through, and the file is not read: `dispatch proxy`
// starts its command with its own environment, so a collection it runs inherits the file's path.
func (f *collectFlags) config(needsOut bool) (collect.Config, error) {
	cfg := collect.Config{
		Project: f.project, Before: f.before, After: f.after,
		DispatchURL: f.dispatchURL, DispatchProxySocket: f.proxySocket, Concurrency: f.concurrency,
		GitHubAPI: f.githubAPI, Reserve: f.reserve, Rate: f.rate,
		Logs: f.logs, LauncherLogs: f.launcher, Provider: f.provider, Manifests: f.manifests,
		MemoryCap: f.memoryCap, VerdictsFrom: f.verdictsFrom, SkipRepositories: f.skip,
		TickInterval: f.tickInterval, GateSteps: f.gateSteps, DefaultAssignee: f.defaultAssignee,
		Collector: f.collector, Out: f.out, Resume: f.resume, RefreshLogs: f.refreshLogs, Merges: f.merges, Raw: f.raw,
		MergesLeft: f.mergesLeft,
	}
	var err error
	if cfg.From, err = readTime("--from", f.from); err != nil {
		return collect.Config{}, err
	}
	if cfg.To, err = readTime("--to", f.to); err != nil {
		return collect.Config{}, err
	}
	switch {
	case f.tokenFile == "" && f.proxySocket == "":
		return collect.Config{}, usageError{errors.New("--dispatch-token-file is required, or DISPATCH_TOKEN_FILE in " +
			"the environment; or else --dispatch-proxy-socket, or DISPATCH_PROXY_SOCKET in the environment, which " +
			"`dispatch proxy --socket <path> -- legion-sim collect ...` sets where the secrets broker holds the " +
			"Dispatch credential")}
	case len(f.githubTokenIn) == 0:
		return collect.Config{}, usageError{errors.New(
			"--github-token-env is required: the variable holding a GitHub token, as <owner>=<VARIABLE> or <VARIABLE>")}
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
	if f.proxySocket == "" {
		token, err := os.ReadFile(f.tokenFile)
		if err != nil {
			return collect.Config{}, fmt.Errorf("read the Dispatch token: %w", err)
		}
		if cfg.DispatchToken = strings.TrimSpace(string(token)); cfg.DispatchToken == "" {
			return collect.Config{}, fmt.Errorf("the Dispatch token file %s is empty", f.tokenFile)
		}
	}
	if cfg.GitHubTokens, err = readGitHubTokens(f.githubTokenIn); err != nil {
		return collect.Config{}, err
	}
	if cfg.GitHubAdminTokens, err = readGitHubAdminTokens(f.adminTokenIn); err != nil {
		return collect.Config{}, err
	}
	if cfg.GitDirs, err = readRepoPaths("--git-dir", "clones", f.gitDirs); err != nil {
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

// readRepoPaths is the path each of the named flags gives a repository, as <owner>/<repo>=<path>,
// by repository; what names what the paths are in the refusal of two for one repository.
func readRepoPaths(flag, what string, values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	paths := make(map[string]string, len(values))
	for _, value := range values {
		repo, path, found := strings.Cut(value, "=")
		if !found || repo == "" || path == "" {
			return nil, usageError{fmt.Errorf("%s %q is no <owner>/<repo>=<path>", flag, value)}
		}
		if held, taken := paths[repo]; taken && held != path {
			return nil, usageError{fmt.Errorf("%s names two %s of %s: %s and %s", flag, what, repo, held, path)}
		}
		paths[repo] = path
	}
	return paths, nil
}

// readGitHubTokens is the GitHub token of each owner the --github-token-env flags name, by
// owner: <owner>=<VARIABLE> is the token of that owner's repositories, and a bare <VARIABLE>
// the token of every owner no other flag names, which the empty owner holds. A deployment's
// broker releases the token of one owner a run, so a window whose pull requests lie in the
// repositories of several owners takes a flag an owner. It prints no variable's value.
func readGitHubTokens(values []string) (map[string]string, error) {
	tokens := make(map[string]string, len(values))
	for _, value := range values {
		owner, name, found := strings.Cut(value, "=")
		if !found {
			owner, name = "", value
		}
		if (found && owner == "") || name == "" {
			return nil, usageError{fmt.Errorf("--github-token-env %q is no <owner>=<VARIABLE> and no <VARIABLE>", value)}
		}
		named := "every owner no other names"
		if owner != "" {
			named = owner
		}
		if _, taken := tokens[owner]; taken {
			return nil, usageError{fmt.Errorf("--github-token-env names two variables for %s", named)}
		}
		token := os.Getenv(name)
		if token == "" {
			return nil, fmt.Errorf("the environment variable %s, which --github-token-env names for %s, holds no GitHub token",
				name, named)
		}
		tokens[owner] = token
	}
	return tokens, nil
}

// readGitHubAdminTokens is the admin read token of each owner the --github-admin-token-env flags
// name, by owner: <owner>=<VARIABLE>, the owner always named, since an admin read token is one
// owner's own. It prints no variable's value.
func readGitHubAdminTokens(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	tokens := make(map[string]string, len(values))
	for _, value := range values {
		owner, name, found := strings.Cut(value, "=")
		if !found || owner == "" || name == "" {
			return nil, usageError{fmt.Errorf("--github-admin-token-env %q is no <owner>=<VARIABLE>", value)}
		}
		if _, taken := tokens[owner]; taken {
			return nil, usageError{fmt.Errorf("--github-admin-token-env names two variables for %s", owner)}
		}
		token := os.Getenv(name)
		if token == "" {
			return nil, fmt.Errorf("the environment variable %s, which --github-admin-token-env names for %s, holds no "+
				"GitHub token", name, owner)
		}
		tokens[owner] = token
	}
	return tokens, nil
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
// and `legion-sim collect git-wants`, which prints what that window needs of git and the clones
// given do not answer, so an operator clones and fetches it before the collection runs.
func newCollectCommand(stdout io.Writer) *cobra.Command {
	flags := &collectFlags{}
	cmd := &cobra.Command{
		Use:   "collect",
		Short: "read a recorded window from Dispatch, GitHub, the gathered logs and the given clones into a raw directory",
		Long: "Read a recorded window into a raw directory, which `legion-sim build` turns into a window file.\n" +
			"Every request it sends Dispatch and GitHub is a GET, but the POST of a GraphQL query to GitHub's\n" +
			"/graphql, whose body it refuses to send where it holds a mutation or a subscription; and every git\n" +
			"command reads a clone the caller gives with no transport at all, so the collection only reads. The\n" +
			"daemon's and the launcher's lines, the provider's minutes and git's objects are gathered outside it,\n" +
			"which the simulator's page says how to do.\n" +
			"It spends at most half of any GitHub rate limit in one hour: before a request that would spend more it\n" +
			"stops, names the limit, what it spent and the reset, and exits 3, and --resume after that reset\n" +
			"carries the collection on.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := flags.config(true)
			if err != nil {
				return err
			}
			cfg.Stderr = cmd.ErrOrStderr()
			collected, err := collect.Collect(cmd.Context(), cfg)
			if err != nil {
				return budgetStopped(cmd.ErrOrStderr(), err)
			}
			printCollected(stdout, cfg.Out, collected)
			return nil
		},
	}
	flags.bind(cmd)
	cmd.Flags().BoolVar(&flags.resume, "resume", false,
		"carry on the collection --out holds, finished or not: every file of it that is whole is reused, and "+
			"the answers of its walk of the base branches and the blocks of each repository's git readings and pair "+
			"verdicts with them, and no request is sent and no merge made again for what one of them holds; the "+
			"merge queue's settings of each base branch are read again. What git failed to give, each merge a "+
			"collection run with --merges none or a smaller --merges cap left, each commit the clone did not hold "+
			"and holds now, and each repository a clone is given for now, is read again. The --collector of the run "+
			"that stopped may differ, and a clone may be added; every other flag it was run with must be the same, "+
			"but the gathered logs and their manifests under --refresh-logs")
	cmd.Flags().BoolVar(&flags.refreshLogs, "refresh-logs", false,
		"with --resume, read the daemon and launcher files and their manifests again. "+
			"Within the log reach, add and correct pod starts, teardowns and UID-specific replacement or absence observations. "+
			"Keep every other log line unchanged. Refuse files whose other lines differ, or whose pod lines change the "+
			"issues named by the log. A refusal leaves the log and collect.json unchanged. "+
			"Also recompute outstanding pre-reach slot grants and carry earlier gate registrations and changes in separate files. "+
			"They change no git want. "+
			"Write the launcher lines again. Keep the provider record, cached Dispatch and GitHub answers and git verdicts")
	cmd.Flags().StringVar(&flags.merges, "merges", collect.MergesAll,
		"which merges the git phase makes: all of them; none, under which each head a run reads the merge "+
			"state at is read with the paths it changes, its merge base and its tip, and every merge left is an "+
			"input the window lacks of the reason merge-deferred; or a whole number N, under which each such head "+
			"is merged with at most N base commits of its chain, every read of it first with the last base touching "+
			"it at or before the commit its branch stood at, the earliest read first, then each read in turn with "+
			"its next nearest, and every merge past them is an input the window lacks of the reason merge-capped. "+
			"The merges of a pair of heads take no cap. The window is built and run while the merges left are made "+
			"beside it, each read that wants one decided by the model, and a resume with more of them on makes them")
	wants := &cobra.Command{
		Use:   "git-wants",
		Short: "print what the window needs of git that the clones given do not answer",
		Long: "Print one line for each repository, commit and merge the window needs that the clones given with\n" +
			"--git-dir do not answer:\n" +
			"  clone <owner>/<repo>            a repository whose pull requests the window names and no clone holds\n" +
			"  <owner>/<repo> <commit>         a base commit the clone of that repository does not hold\n" +
			"  <owner>/<repo> <commit> #<n>    a commit of the pull request <n> that clone does not hold: a head,\n" +
			"                                  or the commit GitHub records it merged as, whose first parent is its tip\n" +
			"  merge <owner>/<repo> <a> <b>    a merge the collection will make in a clone made without file\n" +
			"                                  contents, whose blobs the fetch before the collection brings in\n" +
			"The merges are named only for a clone made without file contents, and they rest on the window's own\n" +
			"reading of the work the record holds, which --raw is read for. With --merges-left they are named for\n" +
			"every clone given, and counted by repository on standard error: the merges the git phase of --raw\n" +
			"still has to make, which are the merges a resume of it runs. Under --merges it names the merges a\n" +
			"collection given that value makes, so a cap is counted before it is chosen. It makes no merge,\n" +
			"writes nothing anywhere, and takes no --out.",
		Args: noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := flags.config(false)
			if err != nil {
				return err
			}
			cfg.Stderr = cmd.ErrOrStderr()
			wanted, err := collect.GitWants(cmd.Context(), cfg)
			if err != nil {
				return budgetStopped(cmd.ErrOrStderr(), err)
			}
			for _, want := range wanted {
				switch {
				case want.SHA == "":
					fmt.Fprintf(stdout, "clone %s\n", want.Repo)
				case want.With != "":
					fmt.Fprintf(stdout, "merge %s %s %s\n", want.Repo, want.SHA, want.With)
				case want.PR > 0:
					fmt.Fprintf(stdout, "%s %s #%d\n", want.Repo, want.SHA, want.PR)
				default:
					fmt.Fprintf(stdout, "%s %s\n", want.Repo, want.SHA)
				}
			}
			return nil
		},
	}
	wants.Flags().StringVar(&flags.raw, "raw", "",
		"the raw directory of a collection of this window, which git-wants reads and never writes: it takes from "+
			"it every file that collection wrote whole, so it sends no request for one of them, and the reading of "+
			"the work it recorded, which names the merges the collection's git phase will make")
	wants.Flags().StringVar(&flags.merges, "merges", collect.MergesAll,
		"the merges of the collection whose merges are named, as collect --merges takes them: all of them, none, "+
			"or a whole number N, the most merges of each head that collection makes")
	wants.Flags().BoolVar(&flags.mergesLeft, "merges-left", false,
		"name every merge the git phase of --raw still has to make, in each clone given, one holding its file "+
			"contents and one made without them alike, and count them on standard error by repository: the merges "+
			"a resume of that directory runs, which are the work of its git phase that is left")
	return holdsCommands(cmd, wants)
}

// printCollected tells what a collection read and wrote, in the raw directory out.
func printCollected(stdout io.Writer, out string, collected collect.Collected) {
	fmt.Fprintf(stdout, "raw directory: %s\n", out)
	fmt.Fprintf(stdout, "files: %d, of which reused from the collection before this one: %d\n",
		len(collected.Files), collected.Reused)
	fmt.Fprintf(stdout, "daemon lines: %d; launcher lines: %d; provider minutes: %d\n",
		collected.LogLines, collected.LauncherLines, collected.ProviderMinutes)
	if collected.IssueTotalsUnavailable {
		fmt.Fprintln(stdout, "issues: unavailable; missing issues: unavailable (no first-read issue records)")
	} else {
		fmt.Fprintf(stdout, "issues: %d; Dispatch has no %d of them\n", collected.Issues, len(collected.Missing))
	}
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
	for _, unread := range collected.Unread {
		switch unread.Reason {
		case collect.ReasonNoToken:
			fmt.Fprintf(stdout, "not read: %s (%s)\n", unread.Subject, unread.Detail)
		case collect.ReasonNoAdminGrant:
			fmt.Fprintf(stdout, "not read: %s of %s (%s)\n", unread.Kind, cmp.Or(unread.Repo, unread.Owner), unread.Detail)
		}
	}
	fmt.Fprintf(stdout, "inputs the window lacks: %d\n", len(collected.Unread))
	for _, recorded := range collected.Recorded {
		fmt.Fprintf(stdout, "recorded: %s of %s, %s to %s\n", recorded.Kind, cmp.Or(recorded.Repo, recorded.Owner),
			recorded.From.UTC().Format(time.RFC3339), recorded.To.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(stdout, "reads: %d of Dispatch; git held at most %d bytes\n", collected.DispatchReads, collected.PeakMemory)
	printSpending(stdout, collected.GitHubSpend)
}

// printSpending tells what a collection spent of each GitHub rate limit: the requests of each
// kind it sent with each token, and the units it counts against the limit in the window of the
// last answer, with that limit and its reset where GitHub named them.
func printSpending(out io.Writer, spending []collect.GitHubSpend) {
	if len(spending) == 0 {
		fmt.Fprintln(out, "GitHub reads: none")
	}
	for _, spent := range spending {
		kind := spent.Kind
		if spent.Resource != "" && spent.Resource != spent.Kind {
			kind += " (" + spent.Resource + ")"
		}
		units := "requests"
		if spent.Kind == collect.SpendGraphQL {
			units = "points"
		}
		if spent.Limit <= 0 || spent.Reset.IsZero() {
			fmt.Fprintf(out, "GitHub reads, %s with %s: %d requests; GitHub named no rate limit of them\n",
				kind, spent.Grant, spent.Requests)
			continue
		}
		fmt.Fprintf(out, "GitHub reads, %s with %s: %d requests; %d of the %d %s an hour until %s, of which a collection "+
			"spends at most %d\n", kind, spent.Grant, spent.Requests, spent.Spent, spent.Limit, units,
			spent.Reset.UTC().Format(time.RFC3339), spent.Limit/2)
	}
}

// budgetStopStatus is the exit status of a collection that stopped before it spent more than half
// of a GitHub rate limit in one hour: neither a failure (1) nor a usage error (2), since a resume
// after the limit's reset carries it on.
const budgetStopStatus = 3

// budgetStopped is err, where it is no stop of the collection's GitHub budget; a stop it prints
// on stderr, with what the collection spent of each limit, and ends with budgetStopStatus.
func budgetStopped(stderr io.Writer, err error) error {
	var stop *collect.BudgetStop
	if !errors.As(err, &stop) {
		return err
	}
	fmt.Fprintf(stderr, "legion-sim collect: %v\n", stop)
	printSpending(stderr, stop.Spending)
	fmt.Fprintf(stderr, "legion-sim collect: exit status %d\n", budgetStopStatus)
	return exitCode(budgetStopStatus)
}

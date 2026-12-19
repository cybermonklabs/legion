// Command merge-bot-check checks staging runs, GitHub merge groups, required
// checks, queue writers, the cutover's handover and landing goals. Each command reads live API facts or
// --from-file JSON. --record keeps those same facts for a reproducible check.
//
// Exit 0 means PASS, 1 means FAIL, 2 means invalid arguments, and 3 means UNKNOWN.
// An unreadable input or an empty enumeration is UNKNOWN, never a pass.
// staging, required-set, writer and goal only read. github-groups creates pull
// requests, a staging ref and check runs, and merges pull requests, only in an
// explicitly named scratch repository. handover creates pull requests and check runs,
// enters the queue, merges pull requests and writes its ruleset and workflows, only in an
// explicitly named scratch repository. Both refuse cybermonklabs/legion.
// success-window opens, pushes and merges pull requests and posts check runs,
// with two tokens, only in an explicitly named scratch repository, and refuses
// cybermonklabs/legion too.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

type options struct {
	repo, fromFile, record, githubAPI, day, from, sha, base, head, fault string
	run, self                                                            int64
	members, days                                                        int
	staging, keepSuccess, oldHead                                        bool
	// order is the control order handover plays, empty for the handover itself.
	order string
	// githubTokenCommand is goal's --github-token-command, empty for GH_TOKEN.
	githubTokenCommand string
	// jobMinutesFile is goal's --job-minutes-file, job-minutes.sh's file, empty for none.
	jobMinutesFile string
	// mainRef is goal's --main-ref, the ref of main whose first-parent history counts the merges
	// into main.
	mainRef string
}

type result struct{ failures, unknown, summary []string }

func (r *result) fail(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}
func (r *result) unread(format string, args ...any) {
	r.unknown = append(r.unknown, fmt.Sprintf(format, args...))
}

type subcommand struct {
	name        string
	description string
	newRecord   func() any
	collect     func(context.Context, *apiClient, options, any) error
	check       func(any, options) result
}

// newSubcommand pairs a record type with its collector and checker. The record each subcommand
// decodes and checks is the one its newRecord made, so the assertions below cannot fail.
func newSubcommand[R any](name, description string, collect func(context.Context, *apiClient, options, *R) error, check func(*R, options) result) subcommand {
	return subcommand{
		name:        name,
		description: description,
		newRecord:   func() any { return new(R) },
		collect: func(ctx context.Context, c *apiClient, o options, data any) error {
			return collect(ctx, c, o, data.(*R))
		},
		check: func(data any, o options) result { return check(data.(*R), o) },
	}
}

const usage = "usage: merge-bot-check <staging|github-groups|handover|required-set|writer|goal|private-names|untouched|success-window|failed-targets> [flags]"
const exitHelp = "Exit status: 0 PASS, 1 FAIL, 2 invalid arguments, 3 UNKNOWN (unreadable or empty evidence)."

var subcommands = []subcommand{
	newSubcommand("required-set", "Checks the cutover's required checks, bypass list and merge queue in ruleset 12331919 and in the rules GitHub applies to main, main's classic branch protection, and the triggers of ci.yaml on main.\nThe ruleset is active, lets only the repository Admin role bypass it, through a pull request, and requires exactly pr-title from App 15368 and merge-bot from App 5341240, with Legion verification from App 5341240 once it is required; any other check, ci-ok among them, or a check from another App fails.\nThe bypass list passes empty or with only RepositoryRole 5 entries (actor_type RepositoryRole, actor_id 5) in bypass_mode pull_request; any other actor type, id or mode fails, and a null or missing list is UNKNOWN.\nmain's rules must hold a merge_queue rule from ruleset 12331919; a required check from any other ruleset or a workflows rule fails.\nmain's classic branch protection must require no status check; a 404 \"Branch not protected\" or a disabled protection is none, and any other answer but a 200 is UNKNOWN.\nci.yaml fails while it has a merge_group trigger, aliases resolved, or when the record holds another file or ref, or text whose git blob hash is not its sha; a live read whose text and sha differ is UNKNOWN, and so is a file that is not one YAML document, repeats a key, uses a merge key or names an empty or block-scalar event.\nEvidence: the GitHub ruleset, main's rules, main's classic branch protection and ci.yaml on main, live or recorded JSON.",
		collectRequiredSet, checkRequiredSet),
	newSubcommand("staging", "Checks a staging run's SHA, ref, required work and shared cache.\nEvidence: attempt-1 jobs, the selection, each leg's attempt identity, job logs and ordinary Bazel invocation options for native cache writes.",
		collectStaging, checkStaging),
	newSubcommand("github-groups", "Runs the no-queue landing route as the bot in a scratch repository: each of --members pull requests merges by App 5341240, main holds one squash commit with one parent for each, main's tree is the staging tree, GitHub built no merge group, and the last merge comes at most 5 minutes after the staging run's pass.\nThe route: it opens one-file pull requests on main, pushes their staging ref automation/merge-bot/<group>/1, waits for the repository's own workflow to post ci-ok on that commit and posts merge-bot there; then for each member it reads main, which must be the staging base or the commit of its last merge, posts merge-bot on the head after that read, and merges at once with squash and the tested head pinned. A changed main or a refused merge stops the group, and merge-bot goes to failure where its success stands unmerged.\nBefore any write it refuses cybermonklabs/legion by GitHub's name or id and a redirected write, and requires an active ruleset with required_linear_history, squash alone, no merge_queue rule and merge-bot from App 5341240 alone. The bot's token must read current_user_can_bypass never on that ruleset, and the rules GitHub applies to main must hold its linear history, squash alone and merge-bot from App 5341240, with no merge_queue rule from any ruleset. A main without the checker's workflows gets them through one setup pull request landed by the same route.\nUNKNOWN: an unreadable main history, check runs or workflow-run list, or a staging ref that started no workflow run.\n--fault plants one of c-github-groups' arms in a live run, alone: other-app-success, merge-commit, wrong-staging, post-before-read, untested-order. Under other-app-success GitHub must refuse the planted head with a 405 that names merge-bot: a merge of the planted head reads UNKNOWN.\nEvidence: the ruleset with current_user_can_bypass, the rules GitHub applies to main, the workflows on main, each pull request, the staging commit with its run, jobs and check runs, each read of main with its time, each merge-bot post and merge call with GitHub's answer, main's first-parent history and tree, the repository's workflow-run list over the run's window and each member's merge-queue timeline.\nWrites to the scratch repository.",
		collectGithubGroups, checkGithubGroups),
	newSubcommand("handover", "Checks the cutover's one ruleset write and the rollback's one write back, with other pull requests open: the queue holds no entry when the write removes the merge_queue rule and adds merge-bot from App 5341240, changing no other rule; ci-ok and pr-title stay required at each moment; the bot merges nothing and posts no merge-bot before that write; before the rollback a pending merge-async call reads merged or failed, then each standing merge-bot success fails; the rollback returns the captured rules, merge_queue with each captured parameter; a merge group after it reports ci-ok and pr-title; no workflow file changes.\nEvidence: every call of the run (a recording client), the captured ruleset and each write read back, queue reads and entries, open pull requests, main's workflows, merge-async results, and each merge group's check runs and merge_group workflow runs. An unreadable ruleset or workflow-run listing is UNKNOWN.\nWrites pull requests, check runs, queue entries, merges, workflows and the ruleset to the scratch repository: GH_TOKEN (App 5341240), GH_RULESET_TOKEN (the ruleset alone) and GH_AGENT_TOKEN (a role's token with no checks write).",
		collectHandover, checkHandover),
	newSubcommand("writer", "Checks queue entry and removal records against the journal, and the ruleset's bypass list as required-set does: empty, or only RepositoryRole 5 in mode pull_request.\nEvidence: GitHub timelines, the ruleset, recorded queue reads and the bot journal.",
		collectWriter, checkWriter),
	newSubcommand("goal", "Checks R10 over the days from the cutover: the top-ranked 10% of ready pull requests wait at most 2 hours at the median and 4 hours at each hourly reading, merges a day hold their floor, no more are ready and not merged at the end than at the start, under 20% of group runs are cancelled, and no commit the bot merged adds a failed test.\nEvidence: main's own first-parent history at --main-ref (run goal in a fetched checkout of the repository), which counts the merges into main, each commit's merged pull request read through GitHub's commits/pulls; Dispatch's recorded groups, stagings and merge journal back to each pull request's creation, GitHub's merged pull requests of the window and of the week before the cutover with their stacks, group runs, each landed staging's exact-tree job artifacts and the main record at its last merge. The runner job-minutes of both weeks, which gate nothing, come from --job-minutes-file, the file cmd/merge-bot-check/job-minutes.sh writes from the spend dataset for the same --from and --days.",
		collectGoal, checkGoal),
	newSubcommand("private-names", "Checks whether private-names caused incorrect omissions from the day's recorded groups.\nEvidence: Dispatch groups, GitHub base-change and force-push timelines and check runs at each omitted head. An unchanged omission is also judged at the next recorded group; unrecorded passes are not judged.",
		collectPrivateNames, checkPrivateNames),
	newSubcommand("untouched", "Checks, from ci-ok on a merge group or the merge bot's staging run, that every failed job is a test leg whose failed-target file explains it and that the group's change reaches none of its failed targets (mergebot.FindCause), so ci-ok may pass the run.\nEvidence: the run's attempt-1 jobs and steps, leaving out ci-ok's own job, the run's artifacts, each failed leg's failed-target file and the group's change, git diff from the comparison base to the tested commit.",
		collectUntouched, checkUntouched),
	newSubcommand("success-window", "Measures, in a scratch repository with legion's rules after the cutover, what an agent's token can do with a merge-bot success: with no merge-bot the agent's merge is refused; right after the bot's success the agent merges at once and GitHub takes it, the known limit, which the bot counts as a merge found done; on a two-layer stack the agent merges the lower layer while the bot's merge-async call is in flight, and the bot counts the upper layer if the call reads merged, or posts failure on it alone if it reads failed; after the bot's stop with a failure, and at a new head the author pushes, the agent's merge is refused.\nEvidence: each token's identity, read first (GH_TOKEN acts as the bot, App 5341240 with checks write; GH_AGENT_TOKEN as an agent, App 5341240 with no checks write); the scratch ruleset (no merge_queue rule, squash alone, required_linear_history, strict off, merge-bot from App 5341240 alone, active), current_user_can_bypass never on it for the bot's token, and the rules GitHub applies to main, which must hold its linear history, squash alone and merge-bot from App 5341240, with no merge_queue rule from any ruleset; each merge-bot post, each merge call with merge-bot's check runs at its head before it and the pull request after it, main before and after each case, the merge-async call read pending just before the agent's merge of the lower layer, and its result, read only after GitHub answers that merge; and the time from each post to each merge.\nA known-limit merge GitHub refuses, a token of another App, a merge-async call not shown in flight at the agent's merge, or an unreadable check-run or merge read is UNKNOWN. Writes to the scratch repository. --keep-success leaves the success standing after the stop, and --old-head leaves it on an earlier head the author pushes back: a run with either must FAIL.",
		collectSuccessWindow, checkSuccessWindow),
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if args[0] == "--help" || args[0] == "-h" {
		_, _ = fmt.Fprintln(stderr, usage+"\n\nSubcommands:")
		for _, command := range subcommands {
			description, _, _ := strings.Cut(command.description, "\n")
			_, _ = fmt.Fprintf(stderr, "  %-14s %s\n", command.name, description)
		}
		_, _ = fmt.Fprintf(stderr, "  %-14s %s\n", "failed-targets", failedTargetsSummary)
		_, _ = fmt.Fprintln(stderr, "\n"+exitHelp)
		return 0
	}
	if args[0] == "failed-targets" {
		return runFailedTargets(args[1:], stdout, stderr)
	}
	i := slices.IndexFunc(subcommands, func(command subcommand) bool { return command.name == args[0] })
	if i < 0 {
		_, _ = fmt.Fprintf(stderr, "unknown subcommand %q\n", args[0])
		return 2
	}
	command := &subcommands[i]
	fs := flag.NewFlagSet(command.name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "usage: merge-bot-check %s [flags]\n\n%s\n\n%s\n\nFlags:\n", command.name, command.description, exitHelp)
		fs.PrintDefaults()
	}
	var o options
	fs.StringVar(&o.repo, "repo", "cybermonklabs/legion", "GitHub owner/repository")
	fs.StringVar(&o.fromFile, "from-file", "", "read recorded JSON instead of live APIs")
	fs.StringVar(&o.record, "record", "", "write the input JSON, including inputs that fail")
	fs.StringVar(&o.githubAPI, "github-api", "https://api.github.com", "GitHub REST API base URL")
	switch command.name {
	case "staging":
		fs.Int64Var(&o.run, "run", 0, "staging workflow run id")
		fs.StringVar(&o.sha, "sha", "", "expected staging commit SHA")
	case "github-groups":
		fs.IntVar(&o.members, "members", 8, "number of one-file pull requests in the group")
		fs.StringVar(&o.fault, "fault", "", "plant one fault, run alone: "+strings.Join(groupsFaults, ", "))
	case "handover":
		for _, order := range handoverOrders {
			fs.BoolFunc(order.name, order.help, func(value string) error {
				if set, err := strconv.ParseBool(value); err != nil || !set {
					return err
				}
				if o.order != "" {
					return fmt.Errorf("--%s and --%s are separate runs", o.order, order.name)
				}
				o.order = order.name
				return nil
			})
		}
	case "writer", "private-names":
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
	case "goal":
		fs.StringVar(&o.from, "from", "", "the cutover's time, RFC 3339 (2026-12-09T05:00:00Z); the window starts there")
		fs.IntVar(&o.days, "days", 7, "number of days")
		fs.StringVar(&o.githubTokenCommand, "github-token-command", "", "a shell command that prints a GitHub token, run in place of GH_TOKEN for the first token and again after a wait for a rate-limit reset and on a 401; what it prints is never shown or recorded")
		fs.StringVar(&o.jobMinutesFile, "job-minutes-file", "", "the file job-minutes.sh writes for the same --from and --days: each week's runner job-minutes, recorded with the rest; without it they are UNKNOWN")
		fs.StringVar(&o.mainRef, "main-ref", "origin/main", "the ref of main, in the checkout goal runs in, whose first-parent history counts the merges into main; fetch it first")
	case "untouched":
		fs.Int64Var(&o.run, "run", 0, "the merge-group or staging workflow run id")
		fs.Int64Var(&o.self, "self", 0, "ci-ok's own check run id (job.check_run_id), left out of the run's jobs")
		fs.StringVar(&o.base, "base", "", "the comparison base the run's targets job wrote to base.txt")
		fs.StringVar(&o.head, "head", "HEAD", "the tested commit")
		fs.BoolVar(&o.staging, "staging", false, "the run is the merge bot's staging dispatch, whose verdict is ci-ok (dispatch)")
	case "success-window":
		fs.BoolVar(&o.keepSuccess, "keep-success", false, "fault: leave the bot's success standing after after-stop's stop")
		fs.BoolVar(&o.oldHead, "old-head", false, "fault: leave the bot's success on new-head's earlier head, which the author pushes back")
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if !repoName.MatchString(o.repo) {
		_, _ = fmt.Fprintln(stderr, "--repo must name owner/repository")
		return 2
	}
	if command.name == "success-window" {
		usageError := ""
		switch {
		case o.keepSuccess && o.oldHead:
			usageError = "--keep-success and --old-head each plant a fault: give at most one fault"
		case o.fromFile != "" && (o.keepSuccess || o.oldHead):
			usageError = "a fault applies to a live run, not to --from-file"
		case o.fromFile == "" && (strings.EqualFold(o.repo, productionRepo) || !explicitFlag(args[1:], "repo")):
			usageError = "success-window requires --repo naming a scratch repository, not cybermonklabs/legion"
		}
		if usageError != "" {
			_, _ = fmt.Fprintln(stderr, usageError)
			return 2
		}
	}
	if command.name == "github-groups" && (o.members < 1 || o.members > 50 || o.fault == "untested-order" && o.members < 2) {
		_, _ = fmt.Fprintln(stderr, "--members must be from 1 through 50, and at least 2 for untested-order")
		return 2
	}
	if o.fault != "" && !slices.Contains(groupsFaults, o.fault) {
		_, _ = fmt.Fprintf(stderr, "--fault must be one of %s\n", strings.Join(groupsFaults, ", "))
		return 2
	}
	if o.fault != "" && o.fromFile != "" {
		_, _ = fmt.Fprintln(stderr, "a fault applies to a live run, not to --from-file: the record names its own fault")
		return 2
	}
	if command.name == "goal" && o.days < 1 {
		_, _ = fmt.Fprintln(stderr, "--days must be positive")
		return 2
	}
	if o.fromFile == "" {
		if (command.name == "staging" || command.name == "untouched") && o.run <= 0 {
			_, _ = fmt.Fprintln(stderr, "--run is required")
			return 2
		}
		if command.name == "untouched" && (o.self <= 0 || o.base == "") {
			_, _ = fmt.Fprintln(stderr, "untouched requires --self and --base")
			return 2
		}
		dateFlag, date := "", ""
		switch command.name {
		case "writer", "private-names":
			dateFlag, date = "day", o.day
		}
		if _, err := time.Parse(time.DateOnly, date); dateFlag != "" && err != nil {
			_, _ = fmt.Fprintf(stderr, "--%s must be YYYY-MM-DD\n", dateFlag)
			return 2
		}
		if _, err := time.Parse(time.RFC3339, o.from); command.name == "goal" && err != nil {
			_, _ = fmt.Fprintln(stderr, "--from must be the cutover's time, RFC 3339 (2026-12-09T05:00:00Z)")
			return 2
		}
		if (command.name == "github-groups" || command.name == "handover") && (strings.EqualFold(o.repo, "cybermonklabs/legion") || !explicitFlag(args[1:], "repo")) {
			_, _ = fmt.Fprintf(stderr, "%s requires --repo naming a scratch repository, not cybermonklabs/legion\n", command.name)
			return 2
		}
	}
	data := command.newRecord()
	var collection struct {
		ReadError string `json:"read_error,omitempty"`
	}
	if o.fromFile != "" {
		b, err := os.ReadFile(o.fromFile)
		if err == nil {
			err = json.Unmarshal(b, data)
			if err == nil {
				err = json.Unmarshal(b, &collection)
			}
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "UNKNOWN: cannot read recorded input: %v\n", err)
			return 3
		}
	} else {
		client := &apiClient{http: &http.Client{Timeout: 2 * time.Minute}, github: strings.TrimRight(o.githubAPI, "/"), githubToken: os.Getenv("GH_TOKEN"), dispatch: strings.TrimRight(os.Getenv("DISPATCH_URL"), "/"), dispatchToken: os.Getenv("DISPATCH_TOKEN")}
		if err := command.collect(ctx, client, o, data); err != nil {
			collection.ReadError = err.Error()
		}
	}
	if o.record != "" {
		b, err := json.MarshalIndent(data, "", "  ")
		if err == nil && collection.ReadError != "" {
			var fields map[string]json.RawMessage
			err = json.Unmarshal(b, &fields)
			if err == nil {
				fields["read_error"], err = json.Marshal(collection.ReadError)
			}
			if err == nil {
				b, err = json.MarshalIndent(fields, "", "  ")
			}
		}
		if err == nil {
			err = os.WriteFile(o.record, append(b, '\n'), 0600)
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "UNKNOWN: cannot write recording: %v\n", err)
			return 3
		}
	}
	if collection.ReadError != "" {
		_, _ = fmt.Fprintln(stderr, "UNKNOWN: "+collection.ReadError)
		return 3
	}
	r := command.check(data, o)
	for _, summary := range r.summary {
		_, _ = fmt.Fprintln(stdout, summary)
	}
	for _, failure := range r.failures {
		_, _ = fmt.Fprintln(stderr, "FAIL: "+failure)
	}
	for _, unknown := range r.unknown {
		_, _ = fmt.Fprintln(stderr, "UNKNOWN: "+unknown)
	}
	if command.name == "private-names" && len(r.failures) > 0 {
		return 1
	}
	if len(r.unknown) > 0 {
		return 3
	}
	if len(r.failures) > 0 {
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "PASS: "+command.name)
	return 0
}

func explicitFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--"+name || strings.HasPrefix(arg, "--"+name+"=") {
			return true
		}
	}
	return false
}

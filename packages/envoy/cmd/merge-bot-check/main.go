// Command merge-bot-check checks staging runs, GitHub merge groups, required
// checks, queue writers and landing goals. Each command reads live API facts or
// --from-file JSON. --record keeps those same facts for a reproducible check.
//
// Exit 0 means PASS, 1 means FAIL, 2 means invalid arguments, and 3 means UNKNOWN.
// An unreadable input or an empty enumeration is UNKNOWN, never a pass.
// staging, required-set, queue-settings, writer and goal only read. github-groups creates pull
// requests and check runs, and enters the queue, only in an explicitly named
// scratch repository. It refuses cybermonklabs/legion.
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
	"strings"
	"syscall"
	"time"
)

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

type options struct {
	repo, fromFile, record, githubAPI, day, from, sha, base, head string
	run, self                                                     int64
	entries, days                                                 int
	lastGroupDiffers, staging                                     bool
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

const usage = "usage: merge-bot-check <staging|github-groups|required-set|queue-settings|writer|goal|private-names|untouched|failed-targets> [flags]"
const exitHelp = "Exit status: 0 PASS, 1 FAIL, 2 invalid arguments, 3 UNKNOWN (unreadable or empty evidence)."

var subcommands = []subcommand{
	newSubcommand("required-set", "Checks the cutover's required checks, bypass list and merge queue in ruleset 12331919 and in the rules GitHub applies to main, main's classic branch protection, and the triggers of ci.yaml on main.\nThe ruleset is active, lets only the repository Admin role bypass it, through a pull request, and requires exactly pr-title from App 15368 and merge-bot from App 5341240, with Legion verification from App 5341240 once it is required; any other check, ci-ok among them, or a check from another App fails.\nThe bypass list passes empty or with only RepositoryRole 5 entries (actor_type RepositoryRole, actor_id 5) in bypass_mode pull_request; any other actor type, id or mode fails, and a null or missing list is UNKNOWN.\nmain's rules must hold a merge_queue rule from ruleset 12331919; a required check from any other ruleset or a workflows rule fails.\nmain's classic branch protection must require no status check; a 404 \"Branch not protected\" or a disabled protection is none, and any other answer but a 200 is UNKNOWN.\nci.yaml fails while it has a merge_group trigger, aliases resolved, or when the record holds another file or ref, or text whose git blob hash is not its sha; a live read whose text and sha differ is UNKNOWN, and so is a file that is not one YAML document, repeats a key, uses a merge key or names an empty or block-scalar event.\nThe cutover's write, the latest version in the ruleset's history that made merge-bot required, fails when it changed any merge-queue setting or leaves other than 5 entries to build and 10 to merge; a history GitHub refuses, one whose newest version holds other rules than the ruleset, and one that no longer holds the version before the cutover's write are UNKNOWN.\nEvidence: the GitHub ruleset and its history, main's rules, main's classic branch protection and ci.yaml on main, live or recorded JSON.",
		collectRequiredSet, checkRequiredSet),
	newSubcommand("queue-settings", "Checks ruleset 12331919's queue settings from the cutover on: the cutover's write leaves the merge queue's settings unchanged, at 5 entries to build and 10 to merge; after it, a write may only raise max_entries_to_build from 5 to 50 or max_entries_to_merge from 10 to 50, one setting alone, or return a setting whose raise read worse, and no write changes another merge-queue setting; the first raise of max_entries_to_build comes after the first watched group merged, and max_entries_to_merge rises after it; each raise has an R1 reading whose window lies between the previous write of the ruleset and the raise, and readings whose windows lie between the raise and the next write; and a setting whose after reading is worse stands back at its earlier value.\nThe first watched group is the first group the merge bot recorded in land mode whose members all merged, at the group's heads, since the cutover's write.\nAn after reading is worse when merges per hour fall, or the median from last enqueue to merge rises, by more than 10%; a reading of fewer than 100 merges or without those numbers is UNKNOWN. A history GitHub refuses, one with no write since --from, one that does not hold the cutover's write with the version before it, and groups or pull requests that cannot be read are UNKNOWN.\nEvidence: the ruleset's history and each version since --from, the merge bot's groups up to the first raise (Dispatch) and their pull requests, and the documents of INFRA-6469 that name a window as R1's reading does (Dispatch).",
		collectQueueSettings, checkQueueSettings),
	newSubcommand("staging", "Checks a staging run's SHA, ref, required work and shared cache.\nEvidence: attempt-1 jobs, the selection, each leg's attempt identity, job logs and ordinary Bazel invocation options for native cache writes.",
		collectStaging, checkStaging),
	newSubcommand("github-groups", "Checks that a tested group merges together after earlier groups fail.\nEvidence: scratch queue settings, merge-group trees, checks, timeline events and merge times.\nWrites to the scratch repository.",
		collectGithubGroups, checkGithubGroups),
	newSubcommand("writer", "Checks queue entry and removal records against the journal, and the ruleset's bypass list as required-set does: empty, or only RepositoryRole 5 in mode pull_request.\nEvidence: GitHub timelines, the ruleset, recorded queue reads and the bot journal.",
		collectWriter, checkWriter),
	newSubcommand("goal", "Checks readiness-to-merge time, cancellations and new failures on landed trees.\nEvidence: historical groups and runs, exact-tree job artifacts and the main record at merge time.",
		collectGoal, checkGoal),
	newSubcommand("private-names", "Checks whether private-names caused incorrect omissions from the day's recorded groups.\nEvidence: Dispatch groups, GitHub base-change and force-push timelines and check runs at each omitted head. An unchanged omission is also judged at the next recorded group; unrecorded passes are not judged.",
		collectPrivateNames, checkPrivateNames),
	newSubcommand("untouched", "Checks, from ci-ok on a merge group or the merge bot's staging run, that every failed job is a test leg whose failed-target file explains it and that the group's change reaches none of its failed targets (mergebot.FindCause), so ci-ok may pass the run.\nEvidence: the run's attempt-1 jobs and steps, leaving out ci-ok's own job, the run's artifacts, each failed leg's failed-target file and the group's change, git diff from the comparison base to the tested commit.",
		collectUntouched, checkUntouched),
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
		fs.IntVar(&o.entries, "entries", 10, "number of one-file pull requests")
		fs.BoolVar(&o.lastGroupDiffers, "last-group-differs", false, "make the final group differ from the tested tree")
	case "writer", "private-names":
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
	case "goal":
		fs.StringVar(&o.from, "from", "", "first UTC date, YYYY-MM-DD")
		fs.IntVar(&o.days, "days", 7, "number of days")
	case "queue-settings":
		fs.StringVar(&o.from, "from", "", "the cutover's time, RFC 3339 (2026-12-18T05:00:00Z): the history is read from then on")
	case "untouched":
		fs.Int64Var(&o.run, "run", 0, "the merge-group or staging workflow run id")
		fs.Int64Var(&o.self, "self", 0, "ci-ok's own check run id (job.check_run_id), left out of the run's jobs")
		fs.StringVar(&o.base, "base", "", "the comparison base the run's targets job wrote to base.txt")
		fs.StringVar(&o.head, "head", "HEAD", "the tested commit")
		fs.BoolVar(&o.staging, "staging", false, "the run is the merge bot's staging dispatch, whose verdict is ci-ok (dispatch)")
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
	if o.entries < 0 || o.entries > 50 || (command.name == "github-groups" && o.entries == 0) {
		_, _ = fmt.Fprintln(stderr, "--entries must be from 1 through 50")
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
		case "goal":
			dateFlag, date = "from", o.from
		}
		if _, err := time.Parse(time.DateOnly, date); dateFlag != "" && err != nil {
			_, _ = fmt.Fprintf(stderr, "--%s must be YYYY-MM-DD\n", dateFlag)
			return 2
		}
		if _, err := time.Parse(time.RFC3339, o.from); command.name == "queue-settings" && err != nil {
			_, _ = fmt.Fprintln(stderr, "--from must be the cutover's time, RFC 3339 (2026-12-18T05:00:00Z)")
			return 2
		}
		if command.name == "github-groups" && (strings.EqualFold(o.repo, "cybermonklabs/legion") || !explicitFlag(args[1:], "repo")) {
			_, _ = fmt.Fprintln(stderr, "github-groups requires --repo naming a scratch repository, not cybermonklabs/legion")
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

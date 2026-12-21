// Command merge-bot-check checks staging runs, required checks, queue writers
// and landing goals. Each command reads live API facts or --from-file JSON.
// --record keeps those same facts for a reproducible check.
//
// Exit 0 means PASS, 1 means FAIL, 2 means invalid arguments, and 3 means UNKNOWN.
// An unreadable input or an empty enumeration is UNKNOWN, never a pass.
// staging, required-set, writer and goal only read. github-stack creates pull
// requests, stacks, reviews and check runs, and merges them, only in an
// explicitly named scratch repository. It refuses cybermonklabs/legion.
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
	repo, fromFile, record, githubAPI, day, from, sha, base, head, fault string
	run, self                                                            int64
	days, layers                                                         int
	staging                                                              bool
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

const usage = "usage: merge-bot-check <staging|github-stack|required-set|writer|goal|private-names|untouched|failed-targets> [flags]"
const exitHelp = "Exit status: 0 PASS, 1 FAIL, 2 invalid arguments, 3 UNKNOWN (unreadable or empty evidence)."

var subcommands = []subcommand{
	newSubcommand("required-set", "Checks the cutover's required checks, bypass list, merge settings and absent merge queue in ruleset 12331919 and in the rules GitHub applies to main, main's classic branch protection, and the triggers of ci.yaml on main.\nThe ruleset is active, lets only the repository Admin role bypass it, through a pull request, and requires exactly ci-ok, pr-title and private-names from App 15368 and merge-bot from App 5341240, with Legion verification from App 5341240 once it is required; any other check, or a check from another App or from any App, fails.\nThe ruleset has no merge_queue rule, a strict_required_status_checks_policy of false, a required_linear_history rule, and a pull_request rule whose allowed_merge_methods is squash alone and whose required_approving_review_count is at least 1 while Legion verification is not required; a missing pull_request rule fails, and a record without the policy, the merge methods or the review count is UNKNOWN.\nThe bypass list passes empty or with only RepositoryRole 5 entries (actor_type RepositoryRole, actor_id 5) in bypass_mode pull_request; any other actor type, id or mode fails, and a null or missing list is UNKNOWN.\nmain's rules hold the same required checks; a required check from any other ruleset, a merge_queue rule or a workflows rule from any ruleset fails.\nmain's classic branch protection must require no status check; a 404 \"Branch not protected\" or a disabled protection is none, and any other answer but a 200 is UNKNOWN.\nci.yaml, aliases resolved, fails without a merge_group trigger, which the rollback needs, or when the record holds another file or ref, or text whose git blob hash is not its sha; a live read whose text and sha differ is UNKNOWN, and so is a file that is not one YAML document, repeats a key, uses a merge key or names an empty or block-scalar event.\nEvidence: the GitHub ruleset, main's rules, main's classic branch protection and ci.yaml on main, live or recorded JSON.",
		collectRequiredSet, checkRequiredSet),
	newSubcommand("staging", "Checks the merge bot's staging push run of .github/workflows/ci.yaml: its SHA, bot ref, push event, actor, ci-ok verdict and shared cache.\nThe run's actor and attempt 1's triggering actor must be App 5341240's bot user, legion-implementer[bot]; another identity fails.\nEvidence: the attempt-1 run with its actor and triggering actor, and its jobs, the run's latest attempt, and each test leg's bazel-bep artifact: its listed run and head, and the Bazel invocation options of its ordinary/bep.json for native cache writes.",
		collectStaging, checkStaging),
	newSubcommand("github-stack", "Checks that the bot lands a group of one plain pull request and a native GitHub stack, as three identities: an agent profile's token of an App other than App 5341240 opens every pull request, App 5341240 approves each at its tested head through its GITHUB_LEGION_REVIEWER profile, and App 5341240 then, after a read of main, posts merge-bot on the plain pull request's head and squash-merges it at that head, and posts merge-bot on every layer's head and makes one merge-async call on the top layer with merge_method squash and sha at its tested head. It passes when main took the plain pull request's squash commit, then one squash commit per layer in stack order, each with one parent and the first on the tested main, every pull request was opened by another login than App 5341240's and reads merged by that App with its approval at its merged head from before its merge call, GitHub closed the stack, and main's tree is the staging tree, and when GitHub refuses each negative case, each on its own two-layer stack: a call with no merge_method (or one that leaves no merge commit), a lower layer without merge-bot, and a top head moved after its test, refused by the pinned sha.\nRules: main's rules must be the route's: linear history, squash as the one merge method, no merge_queue rule, no requirement that branches be up to date, merge-bot required from App 5341240, and exactly one approving review with a code owner's review (required_approving_review_count 1, require_code_owner_review true), as ruleset 12331919 holds, with no CODEOWNERS line that owns the run's files; anything else refuses the run before its first write.\nFaults: --no-merge-method, --lower-unposted, --moved-layer or --wrong-staging plants one fault in a live run's group, alone, and opens no negative case: the group's call names no merge_method, the lowest layer gets no merge-bot, the top layer's head moves after its test and before the call (GitHub's 400 or 409 for that stale sha refuses the call), or the staging holds a file no pull request holds. The check must then fail; a record that names a fault it does not show is UNKNOWN.\nTokens: GH_AUTHOR_TOKEN holds the agent profile's token, GH_REVIEWER_TOKEN App 5341240's reviewer-profile token, and GH_TOKEN App 5341240's installation token; the run refuses before any write when one is empty, and no flag takes them. Before any write, GH_TOKEN must read current_user_can_bypass never on each ruleset that applies main's linear history, pull_request or required-check rule; any other value, or none, is UNKNOWN, since a token that may bypass a ruleset merges past its rules.\nEvidence: the repository's name as GitHub answers it, the rules GitHub applies to main, current_user_can_bypass on each of their rulesets as GH_TOKEN reads it, the read of CODEOWNERS at main's head, the App's login from its own check run, each pull request's author, each layer's stack object, the staging commit, each approval, every read of main and every post, the merge answers and results, each pull request's merge with its commit's parents, the stack's open, main's head and tree at the end, and every write the run sent.\nWrites to the scratch repository.",
		collectGithubStack, checkGithubStack),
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
	case "github-stack":
		fs.IntVar(&o.layers, "layers", 3, "number of stack layers, 2 through 30")
		for _, fault := range stackFaults {
			fs.BoolFunc(fault, "plant the fault "+fault+" in a live run's group, alone; the check must then fail", func(string) error {
				if o.fault != "" && o.fault != fault {
					return fmt.Errorf("a run plants one fault at most, and --%s is set", o.fault)
				}
				o.fault = fault
				return nil
			})
		}
	case "writer", "private-names":
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
	case "goal":
		fs.StringVar(&o.from, "from", "", "first UTC date, YYYY-MM-DD")
		fs.IntVar(&o.days, "days", 7, "number of days")
	case "untouched":
		fs.Int64Var(&o.run, "run", 0, "the merge-group or staging workflow run id")
		fs.Int64Var(&o.self, "self", 0, "ci-ok's own check run id (job.check_run_id), left out of the run's jobs")
		fs.StringVar(&o.base, "base", "", "the comparison base the run's targets job wrote to base.txt")
		fs.StringVar(&o.head, "head", "HEAD", "the tested commit")
		fs.BoolVar(&o.staging, "staging", false, "the run is the merge bot's staging push, whose verdict is ci-ok")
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
	if command.name == "goal" && o.days < 1 {
		_, _ = fmt.Fprintln(stderr, "--days must be positive")
		return 2
	}
	if command.name == "github-stack" && (o.layers < 2 || o.layers > 30) {
		_, _ = fmt.Fprintln(stderr, "--layers must be from 2 through 30: a stack has two layers or more, and the merge window walks at most 30 (mergewindow.maxChain)")
		return 2
	}
	if o.fault != "" && o.fromFile != "" {
		_, _ = fmt.Fprintln(stderr, "a fault applies to a live run, not to --from-file: the record names its own fault")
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
		repoNamed := false
		fs.Visit(func(f *flag.Flag) { repoNamed = repoNamed || f.Name == "repo" })
		if command.name == "github-stack" && (strings.EqualFold(o.repo, productionRepo) || !repoNamed) {
			_, _ = fmt.Fprintln(stderr, "github-stack requires --repo naming a scratch repository, not cybermonklabs/legion")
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

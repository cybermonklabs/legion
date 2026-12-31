package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const buildShadowDescription = `Checks the bot's rehearsal on the build service: in stage mode, the group of the largest size (--group) gives the verdict of the train's full run of the same pull requests, and the group with the planted break (--planted) is refused, with the bot naming the failed test.
Evidence: Dispatch's stagings of the 14 UTC days that end on the day of the read, kept at the --group and --planted staging commits; for each kept staging's base, GitHub's committer date of the base commit, and the runs of main at the base that any staging of those days lists, or any staging that ended on a UTC day from that date's through the read's (the staging that landed the base ends at or after its merge); Dispatch's groups of each staging's start day and the day before, with each group's mode, size, members and left-out pull requests; the merge journal from the day before the earlier start through the day of the read; the cluster's audit log of the Job creates of each push; the group.exit, part.json, bep.json, test.xml and failed-targets.json objects of each accepted run under --objects, and of the one accepted run of main at each base; the base commit's files in the checkout; the bazel query of //... at each staging commit, the --group commit's too, in --query-dir; Dispatch's target reports at each staging commit; GitHub's Actions runs on each push's branch, every Actions run created from the earlier start to the read, and the merge-bot check runs at each member's head; each run-record.json that --train-run names (one for each part of the train's full run), with the artifacts archive its evidence names, whose ordinary/bep.json gives the part's results and whose test.log of each failed test gives its failure records; and the comments of --issue (default INFRA-7964).
Rules: for both stagings, 1. The build service tested it (tester build), and Dispatch's groups give its group stage mode. 2. No merge journal entry and no merge-bot post names its group; an audit row shows --principal created each Job; each accepted run's parts tested the staging commit on its base, with one shared remote cache across both groups; the first run covers each target of //...; each member has a result for each test target the run owed; no Actions run ran on a test branch. 3. The first run is the first push with an accepted result that names no target and whose reason is not second_run. Its failed tests (a status other than PASSED and FLAKY, or a target Bazel did not build) form the target set, less each test whose failure matches the failure records of the one accepted run of main at the base: the test FAILED in both runs' BEPs, each entry of the test in the base's failed-targets.json files is FAILED with the same records, and the first run's records are not empty and each one among the base's. A failed-targets.json entry whose status differs from its part's BEP is unread, and the BEP's status counts. With no such run of main, or two or more (the bot takes exactly one), every failed test stays in the set. When that one run has no readable part, a part Job with no read result, or a part that tested another commit, the base's failure records are unknown, and so are the target set and the train's new failures. 4. A failed first run with a target set gets a second run: a push, whatever its reason, that names targets (named) of the first run (named_of). Every such push names each target once, and the same targets of the same push; the targets are exactly the target set; exactly one such push has an accepted result (the bot runs the failed tests once more), and it tested exactly them, each with a result. A second run with an empty target set is a fault, and so is a push with reason second_run that names no target after a first run that left an empty set; after a first run that left a target set, or an unread one, such a push is unread. 5. The bot's verdict is the staging's: passed or lands is passed, leaves or splits is failed. A staging that has not ended, or that ended with another verdict, has no verdict to compare and is unread; one that ended with no accepted result is a fault.
For --group: 6. It holds as many members as its group's size, or fewer when every ready pull request is in it: no left-out pull request beyond its size and no member of the group outside the staging. 7. Each part of the train's full run tested the --group staging commit and names only tests of //... at it (the runner takes exact test labels), each part's BEP gives a result for each test it names and for no other label, and together the parts give each test of //... a result, each in one part. A part's exit 0 is passed and 1 or 3 failed, and must agree with its BEP; any other exit, or a BEP that is not whole, is no result. A test with status FAILED has the failure records of the test.log of each of its results whose status is FAILED, of any shard, run or attempt (an earlier attempt's log under test_attempts/ too), as its BEP's testActionOutput names them, joined: the logs the bot's failed-targets.json takes. A result of another status adds no record, and a FAILED result with no log in the archive is unread. The train's new failures are its failed tests less those that match the base's failure records; the train's verdict is passed when there are none. The bot's verdict equals the train's, and the tests left failed after the second run equal the train's new failures.
For --planted: 8. The bot failed the group, with exactly one member that left for its own failure, a member of the staging at its head, and that member's failed test as a full label, a test that failed in the second run. 9. A comment on --issue (its issue key), written before the planted group started, not deleted and not edited at or after the start, names that member as #N and that test as a whole label. #N starts at the start of the text, after whitespace, a backtick, '(' or '[', and ends at the end of the text, whitespace, a backtick or one of . , ; : ! ? ) ]; a digit or a letter after it makes another token. A Bazel target name can hold most punctuation, so a label starts only at the start of the text, after whitespace or after a backtick, and ends only at the end of the text, whitespace or a backtick; one full stop just before whitespace or the end is the sentence's own.
FAIL is a fault in any rule. UNKNOWN is a staging commit that is not listed exactly once in the 14 UTC days, or evidence a rule needs that was not read.`

var dispatchIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[1-9][0-9]*$`)

// stagingCommit reports whether value is a full commit as the stagings name it: 40 lowercase hex.
func stagingCommit(value string) bool {
	if len(value) != 40 {
		return false
	}
	for i := range len(value) {
		if c := value[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validTrainRun reports whether value is the gs:// URL of a run-record.json.
func validTrainRun(value string) bool {
	u, err := url.Parse(value)
	return err == nil && validBuildObjects(value) && strings.HasSuffix(u.Path, "/run-record.json")
}

func buildShadowCommand() subcommand {
	command := newSubcommand("build-shadow", buildShadowDescription, collectBuildShadow, checkBuildShadow)
	command.flags = func(fs *flag.FlagSet, o *options) {
		buildManagerFlags(fs, o)
		fs.StringVar(&o.shadowGroup, "group", "", "the staging commit of the group of the largest size, 40 hex")
		fs.StringVar(&o.shadowPlanted, "planted", "", "the staging commit of the group with the planted break, 40 hex")
		fs.Var((*stringsFlag)(&o.trainRuns), "train-run", "the gs:// URL of the run-record.json of a part of the train's full run of --group's pull requests; give it once for each part")
		fs.StringVar(&o.shadowIssue, "issue", "INFRA-7964", "the Dispatch issue whose comment names the planted break before the planted group starts")
		fs.StringVar(&o.objects, "objects", "", "the gs:// prefix of the Job objects")
		fs.StringVar(&o.queryDir, "query-dir", "", "directory that holds, for each staging commit, <commit>.jsonl from bazel query --output=streamed_jsonproto //... at it and <commit>.json with that query's commit, exit and target count")
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "branch prefix of the build tester, without refs/heads/; without it, the prefix that the journal's build-service push refs share")
	}
	command.liveOnlyFlags = []string{"train-run", "query-dir", "issue"}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		switch {
		case !stagingCommit(o.shadowGroup):
			return errors.New("--group must be a 40-hex staging commit: the staging commit of the group of the largest size")
		case !stagingCommit(o.shadowPlanted):
			return errors.New("--planted must be a 40-hex staging commit: the staging commit of the group with the planted break")
		case o.shadowGroup == o.shadowPlanted:
			return errors.New("--group and --planted must name two different staging commits")
		case len(o.trainRuns) == 0:
			return errors.New("build-shadow requires --train-run, the gs:// URL of a run-record.json of the train's full run")
		}
		for i, run := range o.trainRuns {
			switch {
			case !validTrainRun(run):
				return errors.New("--train-run must be the gs:// URL of a run-record.json")
			case slices.Contains(o.trainRuns[:i], run):
				return fmt.Errorf("--train-run names %s twice", run)
			}
		}
		switch {
		case !validBuildObjects(o.objects):
			return errors.New("--objects must be the gs:// prefix of the Jobs' objects")
		case strings.TrimSpace(o.queryDir) == "":
			return errors.New("build-shadow requires --query-dir, the bazel query of //... at each staging commit")
		case !dispatchIssueKey.MatchString(o.shadowIssue):
			return errors.New("--issue must name a Dispatch issue, such as INFRA-7964")
		case o.refPrefix != "" && !validStagingPrefix(o.refPrefix):
			return errors.New("--ref-prefix must name the build tester branch prefix, without refs/heads/, and end in /")
		}
		return requireBuildManager("build-shadow", o)
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		if err := validateReplayArguments(fs,
			replayArgument{"group", stagingCommit(o.shadowGroup), "be a 40-hex staging commit"},
			replayArgument{"planted", stagingCommit(o.shadowPlanted), "be a 40-hex staging commit"},
			replayArgument{"objects", validBuildObjects(o.objects), "be the gs:// prefix of the Jobs' objects"},
			replayArgument{"ref-prefix", validStagingPrefix(o.refPrefix), "name the build tester branch prefix, without refs/heads/, and end in /"},
		); err != nil {
			return err
		}
		return validateBuildManagerReplay(o, fs)
	}
	command.decodeReplay = decodeBuildReplay[buildShadowRecord]
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*buildShadowRecord)
		return prepareBuildReplay(o, fs, map[string]*string{
			"repo": &r.Repo, "group": &r.Group, "planted": &r.Planted, "objects": &r.Objects, "ref-prefix": &r.RefPrefix,
			"cluster": &r.Cluster, "project": &r.Project, "namespace": &r.Namespace, "principal": &r.Principal,
		})
	}
	return failingFirst(command)
}

// stringsFlag is a flag given once for each value.
type stringsFlag []string

func (f *stringsFlag) String() string { return strings.Join(*f, ",") }

func (f *stringsFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}

// shadowStaging is a staging as the build-service readers read it, with the members that left it
// and the bot's group it stages.
type shadowStaging struct {
	buildStaging
	GroupID string                `json:"group_id"`
	Left    []dispatchStagingLeft `json:"left"`
}

// shadowGroup is a group of the bot as Dispatch's groups give it: the pass that formed it, the
// mode the bot admitted it in, its size, its members and the ready pull requests it left out.
type shadowGroup struct {
	ID      string        `json:"id"`
	PassAt  time.Time     `json:"pass_at"`
	Mode    string        `json:"mode,omitempty"`
	Size    *int          `json:"size,omitempty"`
	Members []goalMember  `json:"members"`
	LeftOut []goalLeftOut `json:"left_out"`
}

type shadowCheckRun struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	HeadSHA   string    `json:"head_sha"`
	StartedAt time.Time `json:"started_at"`
	// ExternalID names what the bot posted the run for: merge-bot-merge-<journal entry> or
	// merge-bot-sweep-<pull request>.
	ExternalID *string `json:"external_id,omitempty"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

// shadowWindowRun is a GitHub Actions run created from the earlier start to the read, as
// build-shadow keeps it. GitHub gives a run of no branch a null head_branch.
type shadowWindowRun struct {
	ID         int64   `json:"id"`
	Path       string  `json:"path"`
	HeadBranch *string `json:"head_branch"`
}

// shadowFailedTarget is a target of a part's failed-targets.json as build-shadow keeps it: its
// label, its status and its failure records.
type shadowFailedTarget struct {
	Label   string   `json:"label"`
	Status  string   `json:"status"`
	Records []string `json:"records,omitempty"`
}

// shadowPushRead is the evidence of one push of a staging. A push with no accepted result holds
// its audit rows and Actions runs alone. FailedTargets holds the failed-targets.json of each
// failed part that lists one, by the part's Job. ReadError names what was not read.
type shadowPushRead struct {
	Staging       string                          `json:"staging"`
	Push          int                             `json:"push"`
	Evidence      *buildEvidence                  `json:"evidence"`
	BaseFiles     map[string]string               `json:"base_files"`
	Query         []queryTarget                   `json:"query"`
	QueryRun      *queryRun                       `json:"query_run"`
	Batches       []targetReportBatch             `json:"batches"`
	Actions       []workflowRun                   `json:"actions_runs"`
	FailedTargets map[string][]shadowFailedTarget `json:"failed_targets,omitempty"`
	ReadError     string                          `json:"read_error,omitempty"`
}

// shadowBaseCommitRead is the read of the runs of main at a base: the base commit's committer date,
// and the UTC days, from that date's through the read's, whose ended stagings were read. ReadError
// names what was not read.
type shadowBaseCommitRead struct {
	Commit      string     `json:"commit"`
	CommittedAt *time.Time `json:"committed_at"`
	Days        []string   `json:"days"`
	ReadError   string     `json:"read_error,omitempty"`
}

// shadowMainRun is a run of main that a staging lists, at the base of a kept staging.
type shadowMainRun struct {
	Staging string        `json:"staging"`
	Run     buildMainRead `json:"run"`
}

// shadowBaseRead is the evidence of the one accepted run of main at a base commit: its parts and
// the failed-targets.json of each failed part. ReadError names what was not read.
type shadowBaseRead struct {
	Commit        string                          `json:"commit"`
	Parts         []buildPartRead                 `json:"parts"`
	FailedTargets map[string][]shadowFailedTarget `json:"failed_targets,omitempty"`
	ReadError     string                          `json:"read_error,omitempty"`
}

// shadowTrainPart is a part of the train's full run: its run-record.json and its archive's BEP
// and the failure records of each failed test, from its final test.log files. ReadError names
// what was not read.
type shadowTrainPart struct {
	URL    string   `json:"url"`
	Commit string   `json:"commit,omitempty"`
	Exit   *int     `json:"exit,omitempty"`
	Labels []string `json:"labels,omitempty"`
	Object string   `json:"object,omitempty"`
	SHA256 string   `json:"sha256,omitempty"`
	BEP    *bepRead `json:"bep,omitempty"`
	// Logs are the archive members read as each failed test's final test.log files, and Records
	// the failure records they give, joined. A failed test with no such log has neither.
	Logs      map[string][]string `json:"logs,omitempty"`
	Records   map[string][]string `json:"records,omitempty"`
	ReadError string              `json:"read_error,omitempty"`
}

// shadowComment is a Dispatch comment: its issue, its times, its author and its body.
type shadowComment struct {
	ID        string       `json:"id"`
	IssueKey  *string      `json:"issue_key"`
	CreatedAt time.Time    `json:"created_at"`
	EditedAt  *time.Time   `json:"edited_at"`
	DeletedAt *time.Time   `json:"deleted_at"`
	Author    shadowAuthor `json:"author"`
	Body      string       `json:"body"`
}

// shadowAuthor is the actor that wrote a comment. Dispatch leaves proven out when it is false.
type shadowAuthor struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Proven bool   `json:"proven" strict:"optional"`
}

type buildShadowRecord struct {
	Repo      string    `json:"repo"`
	Group     string    `json:"group"`
	Planted   string    `json:"planted"`
	Issue     string    `json:"issue"`
	ReadAt    time.Time `json:"read_at"`
	Objects   string    `json:"objects,omitempty"`
	Principal string    `json:"principal"`
	RefPrefix string    `json:"ref_prefix"`
	Cluster   string    `json:"cluster"`
	Project   string    `json:"project"`
	Namespace string    `json:"namespace"`
	// StagingDays are the UTC days whose stagings were read, newest first.
	StagingDays []string `json:"staging_days"`
	// Stagings are the stagings at the --group and --planted commits.
	Stagings []shadowStaging `json:"stagings"`
	// BaseCommits are the reads of the runs of main at each base of a kept staging.
	BaseCommits []shadowBaseCommitRead `json:"base_commits"`
	// MainRuns are the runs of main at a kept staging's base that a staging of StagingDays lists,
	// or a staging that ended on a day of the base's BaseCommits read.
	MainRuns []shadowMainRun             `json:"main_runs"`
	Groups   []shadowGroup               `json:"groups"`
	Journal  []dispatchJournalEntry      `json:"journal"`
	Checks   map[string][]shadowCheckRun `json:"merge_bot_checks"`
	// ChecksErrors names, by member head, why GitHub's merge-bot check runs there were not read.
	ChecksErrors      map[string]string `json:"merge_bot_checks_errors,omitempty"`
	Pushes            []shadowPushRead  `json:"pushes"`
	BaseRuns          []shadowBaseRead  `json:"base_runs"`
	WindowActionsRuns []shadowWindowRun `json:"window_actions_runs"`
	// WindowActionsError names why the Actions runs from the earlier start to the read were not read.
	WindowActionsError string `json:"window_actions_error,omitempty"`
	// GroupQuery is the list of //... at the --group commit from --query-dir; nil where it has none.
	GroupQuery    []queryTarget     `json:"group_query"`
	Train         []shadowTrainPart `json:"train"`
	Comments      []shadowComment   `json:"comments"`
	CommentsError string            `json:"comments_error,omitempty"`
}

// shadowDays is the number of UTC days whose stagings build-shadow reads, ending on the day of the read.
const shadowDays = 14

func utcDay(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }

// buildStagings are the kept stagings the build service tested, in the record's order.
func (r *buildShadowRecord) buildStagings() []shadowStaging {
	return slices.DeleteFunc(slices.Clone(r.Stagings), func(s shadowStaging) bool { return s.Tester != "build" })
}

// stagingsAt are the kept stagings at commit.
func (r *buildShadowRecord) stagingsAt(commit string) []shadowStaging {
	return slices.DeleteFunc(slices.Clone(r.Stagings), func(s shadowStaging) bool { return s.SHA != commit })
}

func collectBuildShadow(ctx context.Context, c *apiClient, o options, r *buildShadowRecord) error {
	cmd := o.runner()
	now := clock.Real().Now()
	if c.clock != nil {
		now = c.clock.Now()
	}
	r.Repo, r.Group, r.Planted, r.Issue, r.ReadAt = o.repo, o.shadowGroup, o.shadowPlanted, o.shadowIssue, now.UTC()
	r.Objects, r.Principal, r.RefPrefix = o.objects, o.principal, o.refPrefix
	r.Cluster, r.Project, r.Namespace = o.cluster, o.project, o.namespace
	listed, err := c.shadowStagings(ctx, r)
	if err != nil {
		return err
	}
	r.BaseCommits, r.MainRuns = []shadowBaseCommitRead{}, []shadowMainRun{}
	// A commit with no staging, or with two, is UNKNOWN: no rule reads further evidence.
	if len(r.stagingsAt(r.Group)) != 1 || len(r.stagingsAt(r.Planted)) != 1 {
		return nil
	}
	stagings := r.buildStagings()
	c.shadowMainRuns(ctx, r, listed)
	if r.Groups, err = c.shadowGroups(ctx, r.Repo, stagings); err != nil {
		return err
	}
	earliest := r.ReadAt
	for _, s := range stagings {
		if s.StartedAt.Before(earliest) {
			earliest = s.StartedAt
		}
	}
	if r.Journal, err = c.shadowJournal(ctx, r.Repo, utcDay(earliest).AddDate(0, 0, -1), utcDay(r.ReadAt)); err != nil {
		return err
	}
	r.Checks, r.ChecksErrors, r.Pushes = map[string][]shadowCheckRun{}, map[string]string{}, []shadowPushRead{}
	reports := map[string][]targetReportBatch{}
	for _, s := range stagings {
		for _, m := range s.Members {
			if _, read := r.Checks[m.Head]; read {
				continue
			}
			// A GitHub read that fails is recorded with its error, and the other rules still run.
			runs, err := c.mergeBotRuns(ctx, r.Repo, m.Head)
			if err != nil {
				r.ChecksErrors[m.Head], runs = err.Error(), nil
			} else if runs == nil {
				runs = []shadowCheckRun{}
			}
			r.Checks[m.Head] = runs
		}
		for _, p := range s.Pushes {
			if p.Build == nil {
				continue
			}
			// A push read that fails is recorded with its error, and the other rules still run.
			read, err := c.readShadowPush(ctx, cmd, o, s, p, reports)
			if err != nil {
				read.ReadError = err.Error()
			}
			r.Pushes = append(r.Pushes, read)
		}
	}
	r.BaseRuns = readShadowBases(ctx, cmd, o, r, stagings)
	if r.WindowActionsRuns, err = c.windowActionsRuns(ctx, r.Repo, earliest, r.ReadAt); err != nil {
		r.WindowActionsError, r.WindowActionsRuns = err.Error(), nil
	} else if r.WindowActionsRuns == nil {
		r.WindowActionsRuns = []shadowWindowRun{}
	}
	if r.GroupQuery, _, err = readShadowQuery(o.queryDir, r.Group); err != nil {
		return err
	}
	r.Train = []shadowTrainPart{}
	for _, u := range o.trainRuns {
		r.Train = append(r.Train, readTrainPart(ctx, cmd, u, r.GroupQuery))
	}
	comments, err := c.shadowComments(ctx, r.Issue)
	if err != nil {
		r.CommentsError = err.Error()
		return nil
	}
	planted := r.stagingsAt(r.Planted)[0]
	r.Comments = []shadowComment{}
	for _, comment := range comments {
		if comment.CreatedAt.Before(planted.StartedAt) && plantedCommentCandidate(comment.Body, planted) {
			r.Comments = append(r.Comments, comment)
		}
	}
	return nil
}

// plantedCommentCandidate reports whether a comment's body names a member of the planted staging,
// a member that left it, or the test a member left for: the comments the planted-break rule can
// judge, or name as near misses.
func plantedCommentCandidate(body string, planted shadowStaging) bool {
	for _, m := range planted.Members {
		if shadowNamesMember(body, m.Number) {
			return true
		}
	}
	for _, l := range planted.Left {
		if shadowNamesMember(body, l.Number) || l.Test != "" && shadowNamesWord(body, l.Test) {
			return true
		}
	}
	return false
}

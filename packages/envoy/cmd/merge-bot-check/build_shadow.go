package main

import (
	"cmp"
	"context"
	"encoding/json"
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
Rules: for both stagings, 1. The build service tested it (tester build; a row with no tester is github's), and Dispatch's groups give its group stage mode. Rules 2 to 4 read the build service's runs, so they judge only a staging it tested; rule 5 and the rules of --group and --planted judge both. 2. No merge journal entry and no merge-bot post names its group; an audit row shows --principal created each Job; each accepted run's parts tested the staging commit on its base, with one shared remote cache across both groups; the first run covers each target of //...; each member has a result for each test target the run owed; no Actions run ran on a test branch. 3. The first run is the one push with an accepted result that names no target and whose reason is not second_run; a second such push is a fault. Its failed tests (a test status other than PASSED, FLAKY too in a part that exits 1 or 3, or a target Bazel did not build) form the target set, less each test whose failure matches the failure records of the one run of main at the base that Dispatch accepted by the time the bot computed the set (the second run's intent, or else the staging's end): the test FAILED in both runs' BEPs, every entry of the test in the base's failed-targets.json files is FAILED with the same records, and every entry of it in the first run's file is FAILED with records, each one among the base's. The bot compares a first-run file with the base only at version 2 with no infrastructure mark other than the build service's own, and takes base files only from a failed run of main whose every part Job completed, where each failed part has a version 2 file that is not targets_only, names its Bazel options, marks no other infrastructure fault and gives each target a Bazel exit below 128, and only the base files with the first-run file's Bazel options; otherwise the base gives no record. A failed-targets.json entry whose status differs from its part's BEP is unread, and the BEP's status counts. With no such run of main, or two or more (the bot takes exactly one), every failed test stays in the set. When that one run has a part that was not read whole, whose exits disagree or that tested another commit, or its result has no time, the base's failure records are unknown, and so are the target set and the train's new failures. A failed test whose summary counts more runs than the results its BEP holds leaves the set unknown. 4. A failed first run with a target set gets a second run: a push after it, whatever its reason, that names targets (named) of the first run (named_of); a push that names targets and no first run is unread. Every such push names each target once, and the same targets of the same push; the targets are exactly the target set; exactly one such push has an accepted result (the bot runs the failed tests once more), and it tested exactly them, each with a result (a target that is not a test in the list of //... at the staging commit has its build as its result). A second run with an empty target set is a fault, and so is a push with reason second_run that names no target after a first run that left an empty set; after a first run that left a target set, or an unread one, such a push is unread. 5. The bot's verdict is the staging's: passed or lands is passed, leaves or splits is failed. A staging that has not ended, or that ended with another verdict, has no verdict to compare and is unread; one the build service tested that ended with no accepted result is a fault.
For --group: 6. It holds as many members as its group's size, or fewer when every ready pull request is in it: no left-out pull request beyond its size and no member of the group outside the staging. 7. Each part of the train's full run tested the --group staging commit and names only tests of //... at it (the runner takes exact test labels), each part's BEP gives a result for each test it names and for no other label, and together the parts give each test of //... a result, each in one part. A part's exit 0 is passed and 1 or 3 failed, and must agree with its BEP's own exit and its results; any other exit, or a BEP that is not whole, is no result. A FLAKY result counts as failed in a part that exits 1 or 3; in a train part that exits 0 it counts as passed, and a part of the bot's run that exits 0 beside it has no result. A test of //... that no read part tested is unread, as a --train-run may be missing. A test with status FAILED has the failure records of the test.log of each of its results whose status is FAILED, of any shard, run or attempt (an earlier attempt's log under test_attempts/ too), as its BEP's testActionOutput names them, joined: the logs the bot's failed-targets.json takes, read as the bot's writer reads them, with the workspace the BEP names and Biome's records for a test tagged biome-output. A failed test whose summary counts more runs than the results its BEP holds has no records. A result of another status adds no record, and a FAILED result with no log in the archive is unread. The train's new failures are its failed tests less those that match the base's failure records; the train's verdict is passed when there are none. The bot's verdict equals the train's, and the tests left failed after the second run equal the train's new failures.
For --planted: 8. The bot failed the group, with exactly one member that left for its own failure, a member of the staging at its head, and that member's failed test as a full label, a test that failed in the second run. 9. A comment on --issue (its issue key), written before the planted group started, not deleted and not edited at or after the start, names that member as #N and that test as a whole label. #N starts at the start of the text, after whitespace, a backtick, '(' or '[', and ends at the end of the text, whitespace, a backtick or one of . , ; : ! ? ) ]; a digit or a letter after it makes another token. A Bazel target name can hold most punctuation, so a label starts only at the start of the text, after whitespace or after a backtick, and ends only at the end of the text, whitespace or a backtick; one full stop just before whitespace or the end is the sentence's own.
FAIL is a fault in any rule. UNKNOWN is a staging commit that is not listed exactly once in the 14 UTC days, a day whose stagings were not read, or evidence a rule needs that was not read. A read that fails stops only the rules that need it.`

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
	command.decodeReplay = decodeShadowReplay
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
// label, its status, its failure records, and the class, infrastructure mark and Bazel exit of a
// target that failed to build.
type shadowFailedTarget struct {
	Label          string   `json:"label"`
	Status         string   `json:"status"`
	Records        []string `json:"records,omitempty"`
	Class          string   `json:"class,omitempty"`
	Infrastructure bool     `json:"infrastructure,omitempty"`
	Exit           int32    `json:"exit,omitempty"`
}

// shadowFailedFile is a part's failed-targets.json as build-shadow keeps it: the fields the bot
// reads to decide whether it compares the file with the base, and its targets.
type shadowFailedFile struct {
	Version            int                  `json:"version"`
	TargetsOnly        bool                 `json:"targets_only,omitempty"`
	Infrastructure     string               `json:"infrastructure,omitempty"`
	InfrastructureExit int32                `json:"infrastructure_exit,omitempty"`
	BazelOptions       []string             `json:"bazel_options,omitempty"`
	Targets            []shadowFailedTarget `json:"targets"`
}

// shadowPushRead is the evidence of one push of a staging. A push with no accepted result holds
// its audit rows and Actions runs alone. FailedTargets holds the failed-targets.json of each
// failed part that lists one, by the part's Job. Each witness is read on its own: ReadError names
// what of the parts, their failed-targets.json files and the base files was not read, and each
// other error what of its own witness was not read.
type shadowPushRead struct {
	Staging       string                      `json:"staging"`
	Push          int                         `json:"push"`
	Evidence      *buildEvidence              `json:"evidence"`
	BaseFiles     map[string]string           `json:"base_files,omitzero" strict:"optional"`
	Query         []queryTarget               `json:"query,omitzero" strict:"optional"`
	QueryRun      *queryRun                   `json:"query_run"`
	Batches       []targetReportBatch         `json:"batches,omitzero" strict:"optional"`
	Actions       []workflowRun               `json:"actions_runs,omitzero" strict:"optional"`
	FailedTargets map[string]shadowFailedFile `json:"failed_targets,omitempty"`
	ReadError     string                      `json:"read_error,omitempty"`
	AuditError    string                      `json:"audit_error,omitempty"`
	ActionsError  string                      `json:"actions_error,omitempty"`
	QueryError    string                      `json:"query_error,omitempty"`
	BatchesError  string                      `json:"batches_error,omitempty"`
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

// shadowBaseRead is the evidence of an accepted run of main at a base commit, named by its first
// Job: its parts and the failed-targets.json of each failed part. ReadError names what was not read.
type shadowBaseRead struct {
	Commit        string                      `json:"commit"`
	Run           string                      `json:"run"`
	Parts         []buildPartRead             `json:"parts,omitzero" strict:"optional"`
	FailedTargets map[string]shadowFailedFile `json:"failed_targets,omitempty"`
	ReadError     string                      `json:"read_error,omitempty"`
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
	// Workspace is the workspace directory the BEP's started event names.
	Workspace string `json:"workspace,omitempty"`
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
	// StagingDays are the UTC days whose stagings were read, newest first, and StagingDayErrors
	// name, by day, why a day's stagings were not read.
	StagingDays      []string          `json:"staging_days"`
	StagingDayErrors map[string]string `json:"staging_day_errors,omitempty"`
	// Stagings are the stagings at the --group and --planted commits.
	Stagings []shadowStaging `json:"stagings"`
	// BaseCommits are the reads of the runs of main at each base of a kept staging.
	BaseCommits []shadowBaseCommitRead `json:"base_commits"`
	// MainRuns are the runs of main at a kept staging's base that a staging of StagingDays lists,
	// or a staging that ended on a day of the base's BaseCommits read.
	MainRuns     []shadowMainRun             `json:"main_runs"`
	Groups       []shadowGroup               `json:"groups,omitzero" strict:"optional"`
	GroupsError  string                      `json:"groups_error,omitempty"`
	Journal      []dispatchJournalEntry      `json:"journal,omitzero" strict:"optional"`
	JournalError string                      `json:"journal_error,omitempty"`
	Checks       map[string][]shadowCheckRun `json:"merge_bot_checks,omitzero" strict:"optional"`
	// ChecksErrors names, by member head, why GitHub's merge-bot check runs there were not read.
	ChecksErrors      map[string]string `json:"merge_bot_checks_errors,omitempty"`
	Pushes            []shadowPushRead  `json:"pushes,omitzero" strict:"optional"`
	BaseRuns          []shadowBaseRead  `json:"base_runs,omitzero" strict:"optional"`
	WindowActionsRuns []shadowWindowRun `json:"window_actions_runs,omitzero" strict:"optional"`
	// WindowActionsError names why the Actions runs from the earlier start to the read were not read.
	WindowActionsError string `json:"window_actions_error,omitempty"`
	// GroupQuery is the list of //... at the --group commit from --query-dir, and GroupQueryRun the
	// record of the query that listed it; both are nil where the directory has none.
	GroupQuery      []queryTarget     `json:"group_query,omitzero" strict:"optional"`
	GroupQueryRun   *queryRun         `json:"group_query_run,omitempty"`
	GroupQueryError string            `json:"group_query_error,omitempty"`
	Train           []shadowTrainPart `json:"train,omitzero" strict:"optional"`
	Comments        []shadowComment   `json:"comments,omitzero" strict:"optional"`
	CommentsError   string            `json:"comments_error,omitempty"`
}

// decodeShadowReplay reads a build-shadow recording as strictly as the live reads: a key the
// record's types hold without omitempty or strict:"optional" must be present, and a null is read
// only into a pointer.
func decodeShadowReplay(raw []byte, data any) (string, error) {
	var envelope struct {
		ReadError string `json:"read_error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", err
	}
	r, g := decodeStrict[buildShadowRecord]("the recording", raw, false)
	if len(g) != 0 {
		return "", buildReadError(g)
	}
	*data.(*buildShadowRecord) = r
	return envelope.ReadError, nil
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

// collectBuildShadow reads the evidence of each rule. A read that fails is recorded with its error
// beside what was read, and the check judges each rule on the evidence it needs.
func collectBuildShadow(ctx context.Context, c *apiClient, o options, r *buildShadowRecord) error {
	cmd := o.runner()
	now := cmp.Or(c.clock, clock.Real()).Now()
	r.Repo, r.Group, r.Planted, r.Issue, r.ReadAt = o.repo, o.shadowGroup, o.shadowPlanted, o.shadowIssue, now.UTC()
	r.Objects, r.Principal, r.RefPrefix = o.objects, o.principal, o.refPrefix
	r.Cluster, r.Project, r.Namespace = o.cluster, o.project, o.namespace
	listed := c.shadowStagings(ctx, r)
	r.BaseCommits, r.MainRuns = []shadowBaseCommitRead{}, []shadowMainRun{}
	// A commit with no staging, or with two, is UNKNOWN: no rule reads further evidence.
	if len(r.stagingsAt(r.Group)) != 1 || len(r.stagingsAt(r.Planted)) != 1 {
		return nil
	}
	stagings := r.buildStagings()
	c.shadowMainRuns(ctx, r, listed)
	var err error
	if r.Groups, err = c.shadowGroups(ctx, r.Repo, r.Stagings); err != nil {
		r.Groups, r.GroupsError = nil, err.Error()
	}
	earliest := r.ReadAt
	for _, s := range stagings {
		if s.StartedAt.Before(earliest) {
			earliest = s.StartedAt
		}
	}
	if r.Journal, err = c.shadowJournal(ctx, r.Repo, utcDay(earliest).AddDate(0, 0, -1), utcDay(r.ReadAt)); err != nil {
		r.Journal, r.JournalError = nil, err.Error()
	}
	r.Checks, r.ChecksErrors, r.Pushes = map[string][]shadowCheckRun{}, map[string]string{}, []shadowPushRead{}
	queries, reports := shadowQueries{}, map[string][]targetReportBatch{}
	for _, s := range stagings {
		for _, m := range s.Members {
			if _, read := r.Checks[m.Head]; read || r.ChecksErrors[m.Head] != "" {
				continue
			}
			runs, err := c.mergeBotRuns(ctx, r.Repo, m.Head)
			switch {
			case err != nil:
				r.ChecksErrors[m.Head] = err.Error()
			case runs == nil:
				r.Checks[m.Head] = []shadowCheckRun{}
			default:
				r.Checks[m.Head] = runs
			}
		}
		for _, p := range s.Pushes {
			if p.Build != nil {
				r.Pushes = append(r.Pushes, c.readShadowPush(ctx, cmd, o, s, p, queries, reports))
			}
		}
	}
	r.BaseRuns = readShadowBases(ctx, cmd, o, r, r.Stagings)
	if r.WindowActionsRuns, err = c.windowActionsRuns(ctx, r.Repo, earliest, r.ReadAt); err != nil {
		r.WindowActionsError, r.WindowActionsRuns = err.Error(), nil
	} else if r.WindowActionsRuns == nil {
		r.WindowActionsRuns = []shadowWindowRun{}
	}
	if r.GroupQuery, r.GroupQueryRun, err = queries.read(o.queryDir, r.Group); err != nil {
		r.GroupQuery, r.GroupQueryRun, r.GroupQueryError = nil, nil, err.Error()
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

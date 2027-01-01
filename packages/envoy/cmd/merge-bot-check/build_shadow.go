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

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/clock"
)

const buildShadowDescription = `Checks the bot's rehearsal on the build service: in stage mode, the group of the largest size (--group) gives the verdict of the train's full run of the same pull requests, and the group with the planted break (--planted) is refused, with the bot naming the failed test.
Evidence: Dispatch's stagings of the 14 UTC days that end on the day of the read, kept at the --group and --planted staging commits and those --group-staging and --planted-staging name; for each kept staging's base, GitHub's committer date of the base commit, and the runs of main at the base that any staging of those days lists, or any staging that ended on a UTC day from that date's through the read's (the staging that landed the base ends at or after its merge); Dispatch's groups of each staging's start day and the day before, with each group's mode, size, members and left-out pull requests, read day by day; the merge journal from the day before the earlier start through the day of the read, read day by day; the cluster's audit log of the Job creates of each push; the group.exit, part.json, bep.json, test.xml and failed-targets.json objects of each accepted run under --objects, and of the one accepted run of main at each base; the base commit's files in the checkout; the bazel query of //... at each staging commit, the --group commit's too, in --query-dir; Dispatch's target reports at each staging commit; GitHub's Actions runs on each push's branch, every Actions run created from the earlier start to the read, and the merge-bot check runs at each member's head; each run-record.json that --train-run names (one for each part of the train's full run), with the artifacts archive its evidence names, whose ordinary/bep.json gives the part's results and whose test.log of each failed test gives its failure records; and the comments of --issue (default INFRA-7964).
Rules: for both stagings, 1. The build service tested it (tester build; a row with no tester is github's), and Dispatch's groups give its group stage mode; it holds each pull request once. Rules 2 to 4 read the build service's runs, so they judge only a staging it tested (with no staging it tested, they judge nothing, which is unread), except that no merge and no post judge both; rule 5 and the rules of --group and --planted judge both. 2. No merge journal entry and no merge-bot post names its group; an audit row shows --principal created each Job; each accepted run's parts tested the staging commit on its base, with one shared remote cache across both groups; the first run covers each target of //...; each member has a result for each test target the run owed; no Actions run ran on a test branch. A part the bot gave no target (an empty share in its part.json) runs no Bazel: with exit 4 and a bep.json of 0 bytes it is read whole, holds no result and names no remote cache; a bep.json of 0 bytes of a part with a share, or whose part.json names no share, is not read whole. 3. The first run is the one push with an accepted result that is not a second run (rule 4): it names no target and no first run (named_of), and its reason is not second_run; a second such push is a fault. Its failed tests (a test status other than PASSED, FLAKY too in a part that exits 1 or 3, or a target Bazel did not build) form the target set, less each test whose failure matches the failure records of the one run of main at the base that Dispatch accepted by the time the bot computed the set (the second run's intent, or else the staging's end): the test FAILED in both runs' BEPs, every entry of the test in the base's failed-targets.json files is FAILED with the same records, and every entry of it in the first run's file is FAILED with records, each one among the base's. The bot compares a first-run file with the base only at version 2, not targets_only, with its packages and global files named, with no infrastructure mark other than the build service's own, and listing each target that failed in its part (a test whose summary is not PASSED, or a target whose build failed; a target Bazel only aborted need not be listed); otherwise each failure of its part stays in the set. It takes base files only from a failed run of main that lists a part Job and whose every part Job completed, where each failed part has a version 2 file that is not targets_only, names its Bazel options, names its packages and global files (the graph the bot needs), marks no other infrastructure fault, gives each target a Bazel exit below 128 and lists each target that failed in its part, and where each test with a result has a whole test.xml output (else the bot reads missing test output), and only the base files with the first-run file's Bazel options; otherwise the base gives no record. A file that leaves out only a test Bazel halted before testing and aborted, in a part that exited 1 beside a target whose build failed, is unread: the bot uses it only when the part failed in build setup alone, which the check does not read. A failed-targets.json entry whose status differs from its part's BEP is unread, and the BEP's status counts. With no such run of main, or two or more (the bot takes exactly one), every failed test stays in the set. When that one run has a part that was not read whole, whose exits disagree, that lacks its group.exit or its BEP's exit, or that tested another commit, or its result has no time, the base's failure records are unknown, and so are the target set and the train's new failures. A test's status joins its summaries and attempts in every configuration as the bot's writer does: TIMEOUT, then REMOTE_FAILURE, then FLAKY (also a passing summary with a failed attempt), then FAILED. As the bot's writer does, a failed test has no failure records when its BEP reports an attempt twice or at a run, shard or attempt below 1, repeats the test's summary or build result in one configuration, or when, in a configuration where the test built or ran, it has no summary or a number of distinct attempts (run, shard and attempt) other than its first summary's run count: such a test in the first run stays in the set, and at the base it removes nothing. A failed test whose recorded BEP holds no attempts in any configuration is unread, in the first run, at the base and in the train. 4. A failed first run with a target set gets a second run: a push after it that names targets (named), names the first run (named_of), or has reason second_run; a second run that names no first run is unread. Every such push names each target once, and the same targets of the same push, and exactly one such push has an accepted result (the bot runs the failed tests once more). A second run that names targets names exactly the target set, and it tested exactly them, each with a result (a target that is not a test in the list of //... at the staging commit has its build as its result). The bot's second run names no target and repeats the whole run, which must cover each target of //... as the first run does, when a test of the first run outside the target set has no output, or when the names of the set do not fit in its command: for each architecture and role, RT_CMD=, the command and a newline stay below 128 KiB, with the names sorted, one to a line, gzipped and in base64. The check counts the lines of that command that it knows, with the names: at 128 KiB or more the names do not fit; when they leave more than 64 KiB for the bot's scripts and settings, which the check does not read, the names fit and such a second run is a fault; between the two it is unread. A second run after a first run that left an empty target set is a fault. 5. The bot's verdict is the staging's: passed or lands is passed, leaves or splits is failed. A staging that has not ended has no verdict to compare and is unread. One that ended with another verdict, which gives its group no pass or fail verdict, is a fault, as is one the build service tested that ended with no accepted result.
For --group: 6. It holds as many members as its group's size, or fewer when every ready pull request is in it: no left-out pull request beyond its size and no member of the group outside the staging. 7. Each part of the train's full run, whether or not its archive was read, tested the --group staging commit and names only tests of //... at it (the runner takes exact test labels), each part's BEP gives a result for each test it names and for no other label, and together the parts give each test of //... a result, each in one part; results of one test in two parts are a fault. A part's exit 0 is passed and 1 or 3 failed, and must agree with its BEP's own exit and its results; any other exit, or a BEP that is not whole, is no result. A FLAKY result counts as failed in a part that exits 1 or 3; in a train part that exits 0 it counts as passed, and a part of the bot's run that exits 0 beside it has no result. A test of //... that no read part tested is unread, as a --train-run may be missing. A test with status FAILED has the failure records of the test.log of each of its results whose status is FAILED, of any shard, run or attempt (an earlier attempt's log under test_attempts/ too), as its BEP's testActionOutput names them, joined: the logs the bot's failed-targets.json takes, read as the bot's writer reads them, with the workspace the BEP names and Biome's records for a test tagged biome-output. A failed test that, as in rule 3, the bot's writer gives no failure records has none and stays a new failure. A result of another status adds no record, and a FAILED result with no log in the archive is unread. The train's new failures are its failed tests less those that match the base's failure records; the train's verdict is passed when there are none. A train with no failed test passes whatever the base holds, so it needs no base. The base is the one accepted run of main at the staging's base that ended before the bot decided; with none, with more than one, or with a failed one whose failure records the bot could not use, the train's new failures are unknown, though the set rule still judges the set the bot computed without base records. The bot's verdict equals the train's, and the tests left failed after the second run equal the train's new failures; as the bot does, the check leaves out of the second run's failed tests each one that matches the base as in rule 3, through the second run's own files.
For --planted: 8. The staging holds at least two different pull requests, so that the bot shows which member broke the group, and the bot failed the group, with exactly one member that left for its own failure, a member of the staging at its head, and that member's failed test as a full label, a test that failed in the second run. 9. A comment on --issue (its issue key), written before the planted group started, not deleted and not edited at or after the start, names that member as #N and that test as a whole label. #N starts at the start of the text, after whitespace, a backtick, '(' or '[', and ends at the end of the text, whitespace, a backtick or one of . , ; : ! ? ) ]; a digit or a letter after it makes another token. A Bazel target name can hold most punctuation, so a label starts only at the start of the text, after whitespace or after a backtick, and ends only at the end of the text, whitespace or a backtick; one full stop just before whitespace or the end is the sentence's own.
For --group and for --planted, the check takes the staging that --group-staging or --planted-staging names, or with no id, the one staging at the commit, since one commit can have more than one staging. FAIL is a fault in any rule, or a named staging at another commit. UNKNOWN is a staging commit with no staging in the 14 UTC days, or with more than one and no id, a named staging that is not listed in them, a day whose stagings were not read, or evidence a rule needs that was not read. Each of the two stagings is judged on its own evidence: a read that fails stops only the rules that need it, and the other rules still judge what was read, such as a part.json or a run record read beside an unread object, or, beside an unread test.xml, the first run's coverage of //... when every part's BEP was read whole and each member's result in Dispatch's target reports.`

var dispatchIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[1-9][0-9]*$`)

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

// stagingID reports whether value is a staging's journal id as Dispatch writes it: a UUIDv7 in
// lower case.
func stagingID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.Version() == 7 && id.String() == value
}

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
		fs.StringVar(&o.shadowGroupStaging, "group-staging", "", "the Dispatch journal id of the --group staging, a UUIDv7; with it, the check takes that staging, since one commit can have more than one staging")
		fs.StringVar(&o.shadowPlantedStaging, "planted-staging", "", "the Dispatch journal id of the --planted staging, a UUIDv7; with it, the check takes that staging, since one commit can have more than one staging")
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
		case o.shadowGroupStaging != "" && !stagingID(o.shadowGroupStaging):
			return errors.New("--group-staging must be the journal id of a staging, a UUIDv7")
		case o.shadowPlantedStaging != "" && !stagingID(o.shadowPlantedStaging):
			return errors.New("--planted-staging must be the journal id of a staging, a UUIDv7")
		case o.shadowGroupStaging != "" && o.shadowGroupStaging == o.shadowPlantedStaging:
			return errors.New("--group-staging and --planted-staging must name two different stagings")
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
			replayArgument{"group-staging", stagingID(o.shadowGroupStaging), "be the journal id of a staging, a UUIDv7"},
			replayArgument{"planted-staging", stagingID(o.shadowPlantedStaging), "be the journal id of a staging, a UUIDv7"},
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
		if err := prepareBuildReplay(o, fs, map[string]*string{
			"repo": &r.Repo, "group": &r.Group, "planted": &r.Planted, "objects": &r.Objects, "ref-prefix": &r.RefPrefix,
			"cluster": &r.Cluster, "project": &r.Project, "namespace": &r.Namespace, "principal": &r.Principal,
		}); err != nil || o.fromFile == "" {
			return err
		}
		// A staging id must equal the recorded one, even where the record names none: an id the
		// live run did not take would choose evidence the live run did not read.
		for _, id := range []struct{ name, recorded string }{{"group-staging", r.GroupStaging}, {"planted-staging", r.PlantedStaging}} {
			if supplied := fs.Lookup(id.name).Value.String(); suppliedFlag(fs, id.name) && supplied != id.recorded {
				return fmt.Errorf("--%s %q differs from the recorded %s %q", id.name, supplied, id.name, id.recorded)
			}
		}
		return nil
	}
	return failingFirst(command)
}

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

type shadowWindowRun struct {
	ID         int64   `json:"id"`
	Path       string  `json:"path"`
	HeadBranch *string `json:"head_branch"`
}

type shadowFailedTarget struct {
	Label          string   `json:"label"`
	Status         string   `json:"status"`
	Records        []string `json:"records,omitempty"`
	Class          string   `json:"class,omitempty"`
	Infrastructure bool     `json:"infrastructure,omitempty"`
	Exit           int32    `json:"exit,omitempty"`
}

type shadowFailedFile struct {
	Version            int                  `json:"version"`
	TargetsOnly        bool                 `json:"targets_only,omitempty"`
	Infrastructure     string               `json:"infrastructure,omitempty"`
	InfrastructureExit int32                `json:"infrastructure_exit,omitempty"`
	BazelOptions       []string             `json:"bazel_options,omitempty"`
	Packages           []string             `json:"packages,omitempty"`
	GlobalNames        []string             `json:"global_names,omitempty"`
	Targets            []shadowFailedTarget `json:"targets"`
}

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

type shadowBaseCommitRead struct {
	Commit      string     `json:"commit"`
	CommittedAt *time.Time `json:"committed_at"`
	Days        []string   `json:"days"`
	ReadError   string     `json:"read_error,omitempty"`
}

type shadowMainRun struct {
	Staging string        `json:"staging"`
	Run     buildMainRead `json:"run"`
}

type shadowBaseRead struct {
	Commit        string                      `json:"commit"`
	Run           string                      `json:"run"`
	Parts         []buildPartRead             `json:"parts,omitzero" strict:"optional"`
	FailedTargets map[string]shadowFailedFile `json:"failed_targets,omitempty"`
	ReadError     string                      `json:"read_error,omitempty"`
}

type shadowTrainPart struct {
	URL       string              `json:"url"`
	Commit    string              `json:"commit,omitempty"`
	Exit      *int                `json:"exit,omitempty"`
	Labels    []string            `json:"labels,omitempty"`
	Object    string              `json:"object,omitempty"`
	SHA256    string              `json:"sha256,omitempty"`
	BEP       *bepRead            `json:"bep,omitempty"`
	Workspace string              `json:"workspace,omitempty"`
	Logs      map[string][]string `json:"logs,omitempty"`
	Records   map[string][]string `json:"records,omitempty"`
	ReadError string              `json:"read_error,omitempty"`
}

type shadowComment struct {
	ID        string       `json:"id"`
	IssueKey  *string      `json:"issue_key"`
	CreatedAt time.Time    `json:"created_at"`
	EditedAt  *time.Time   `json:"edited_at"`
	DeletedAt *time.Time   `json:"deleted_at"`
	Author    shadowAuthor `json:"author"`
	Body      string       `json:"body"`
}

type shadowAuthor struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Proven bool   `json:"proven" strict:"optional"`
}

type buildShadowRecord struct {
	Repo               string                      `json:"repo"`
	Group              string                      `json:"group"`
	Planted            string                      `json:"planted"`
	GroupStaging       string                      `json:"group_staging,omitempty"`
	PlantedStaging     string                      `json:"planted_staging,omitempty"`
	Issue              string                      `json:"issue"`
	ReadAt             time.Time                   `json:"read_at"`
	Objects            string                      `json:"objects,omitempty"`
	Principal          string                      `json:"principal"`
	RefPrefix          string                      `json:"ref_prefix"`
	Cluster            string                      `json:"cluster"`
	Project            string                      `json:"project"`
	Namespace          string                      `json:"namespace"`
	StagingDays        []string                    `json:"staging_days"`
	StagingDayErrors   map[string]string           `json:"staging_day_errors,omitempty"`
	Stagings           []shadowStaging             `json:"stagings"`
	BaseCommits        []shadowBaseCommitRead      `json:"base_commits"`
	MainRuns           []shadowMainRun             `json:"main_runs"`
	Groups             []shadowGroup               `json:"groups,omitzero" strict:"optional"`
	GroupDays          []string                    `json:"group_days"`
	GroupDayErrors     map[string]string           `json:"group_day_errors,omitempty"`
	Journal            []dispatchJournalEntry      `json:"journal,omitzero" strict:"optional"`
	JournalDays        []string                    `json:"journal_days"`
	JournalDayErrors   map[string]string           `json:"journal_day_errors,omitempty"`
	Checks             map[string][]shadowCheckRun `json:"merge_bot_checks,omitzero" strict:"optional"`
	ChecksErrors       map[string]string           `json:"merge_bot_checks_errors,omitempty"`
	Pushes             []shadowPushRead            `json:"pushes,omitzero" strict:"optional"`
	BaseRuns           []shadowBaseRead            `json:"base_runs,omitzero" strict:"optional"`
	WindowActionsRuns  []shadowWindowRun           `json:"window_actions_runs,omitzero" strict:"optional"`
	WindowActionsError string                      `json:"window_actions_error,omitempty"`
	GroupQuery         []queryTarget               `json:"group_query,omitzero" strict:"optional"`
	GroupQueryRun      *queryRun                   `json:"group_query_run,omitempty"`
	GroupQueryError    string                      `json:"group_query_error,omitempty"`
	Train              []shadowTrainPart           `json:"train,omitzero" strict:"optional"`
	Comments           []shadowComment             `json:"comments,omitzero" strict:"optional"`
	CommentsError      string                      `json:"comments_error,omitempty"`
}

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

const shadowDays = 14

func utcDay(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }

// shadowSelection is how the check takes the staging of --group or --planted: the staging of its
// journal id when one is given, or else the one staging at its commit.
type shadowSelection struct {
	flag, idFlag, commit, id string
}

func (r *buildShadowRecord) selections() [2]shadowSelection {
	return [2]shadowSelection{
		{"--group", "--group-staging", r.Group, r.GroupStaging},
		{"--planted", "--planted-staging", r.Planted, r.PlantedStaging},
	}
}

// candidates returns the stagings the record holds for a selection: those of its id, or with no
// id, those at its commit.
func (r *buildShadowRecord) candidates(sel shadowSelection) []shadowStaging {
	if sel.id == "" {
		return r.stagingsAt(sel.commit)
	}
	return slices.DeleteFunc(slices.Clone(r.Stagings), func(s shadowStaging) bool { return s.ID != sel.id })
}

// selected returns the staging a selection judges: its one candidate, when that is at its commit.
func (r *buildShadowRecord) selected(sel shadowSelection) (shadowStaging, bool) {
	at := r.candidates(sel)
	if len(at) != 1 || at[0].SHA != sel.commit {
		return shadowStaging{}, false
	}
	return at[0], true
}

func (r *buildShadowRecord) judgedStagings() []shadowStaging {
	var judged []shadowStaging
	for _, sel := range r.selections() {
		if s, ok := r.selected(sel); ok {
			judged = append(judged, s)
		}
	}
	return judged
}

func (r *buildShadowRecord) buildStagings() []shadowStaging {
	return slices.DeleteFunc(r.judgedStagings(), func(s shadowStaging) bool { return s.Tester != "build" })
}

func (r *buildShadowRecord) groupDays() []string {
	var days []string
	for _, s := range r.judgedStagings() {
		days = append(days, shadowGroupDays(s)...)
	}
	slices.Sort(days)
	return slices.Compact(days)
}

func (r *buildShadowRecord) earliestStart(stagings []shadowStaging) time.Time {
	earliest := r.ReadAt
	for _, s := range stagings {
		if s.StartedAt.Before(earliest) {
			earliest = s.StartedAt
		}
	}
	return earliest
}

func (r *buildShadowRecord) journalDays() []string {
	var days []string
	for d := utcDay(r.earliestStart(r.judgedStagings())).AddDate(0, 0, -1); !d.After(utcDay(r.ReadAt)); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(time.DateOnly))
	}
	return days
}

func (r *buildShadowRecord) stagingsAt(commit string) []shadowStaging {
	return slices.DeleteFunc(slices.Clone(r.Stagings), func(s shadowStaging) bool { return s.SHA != commit })
}

func collectBuildShadow(ctx context.Context, c *apiClient, o options, r *buildShadowRecord) error {
	cmd := o.runner()
	now := cmp.Or(c.clock, clock.Real()).Now()
	r.Repo, r.Group, r.Planted, r.Issue, r.ReadAt = o.repo, o.shadowGroup, o.shadowPlanted, o.shadowIssue, now.UTC()
	r.GroupStaging, r.PlantedStaging = o.shadowGroupStaging, o.shadowPlantedStaging
	r.Objects, r.Principal, r.RefPrefix = o.objects, o.principal, o.refPrefix
	r.Cluster, r.Project, r.Namespace = o.cluster, o.project, o.namespace
	listed := c.shadowStagings(ctx, r)
	r.BaseCommits, r.MainRuns = []shadowBaseCommitRead{}, []shadowMainRun{}
	judged := r.judgedStagings()
	c.shadowMainRuns(ctx, r, listed)
	r.Groups, r.GroupDays, r.GroupDayErrors = readShadowDays(ctx, r.Repo, r.groupDays(), c.shadowGroupDay, func(g shadowGroup) string { return g.ID })
	r.Journal, r.JournalDays, r.JournalDayErrors = readShadowDays(ctx, r.Repo, r.journalDays(), c.shadowJournalDay, nil)
	earliest := r.earliestStart(r.buildStagings())
	var err error
	r.Checks, r.ChecksErrors, r.Pushes = map[string][]shadowCheckRun{}, map[string]string{}, []shadowPushRead{}
	queries, reports := shadowQueries{}, map[string][]targetReportBatch{}
	for _, s := range judged {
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
		if s.Tester != "build" {
			continue
		}
		for _, p := range s.Pushes {
			if p.Build != nil {
				r.Pushes = append(r.Pushes, c.readShadowPush(ctx, cmd, o, s, p, queries, reports))
			}
		}
	}
	r.BaseRuns = readShadowBases(ctx, cmd, o, r, judged)
	if r.WindowActionsRuns, err = c.windowActionsRuns(ctx, r.Repo, earliest, r.ReadAt); err != nil {
		r.WindowActionsError, r.WindowActionsRuns = err.Error(), nil
	} else if r.WindowActionsRuns == nil {
		r.WindowActionsRuns = []shadowWindowRun{}
	}
	selections := r.selections()
	if _, ok := r.selected(selections[0]); ok {
		if r.GroupQuery, r.GroupQueryRun, err = queries.read(o.queryDir, r.Group); err != nil {
			r.GroupQuery, r.GroupQueryRun, r.GroupQueryError = nil, nil, err.Error()
		}
		r.Train = []shadowTrainPart{}
		for _, u := range o.trainRuns {
			r.Train = append(r.Train, readTrainPart(ctx, cmd, u, r.GroupQuery))
		}
	}
	planted, ok := r.selected(selections[1])
	if !ok {
		return nil
	}
	comments, err := c.shadowComments(ctx, r.Issue)
	if err != nil {
		r.CommentsError = err.Error()
		return nil
	}
	r.Comments = []shadowComment{}
	for _, comment := range comments {
		if comment.CreatedAt.Before(planted.StartedAt) && plantedCommentCandidate(comment.Body, planted) {
			r.Comments = append(r.Comments, comment)
		}
	}
	return nil
}

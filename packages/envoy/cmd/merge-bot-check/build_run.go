package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

type commandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

func execOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args[:min(len(args), 2)], " "), err)
	}
	return out, nil
}

func (o options) runner() commandRunner {
	run := execOutput
	if o.command != nil {
		run = o.command
	}
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		bounded, cancel := context.WithTimeout(ctx, requestTimeout)
		defer cancel()
		out, err := run(bounded, name, args...)
		if err != nil && errors.Is(bounded.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s %s gave no answer within %s", name, strings.Join(args[:min(len(args), 2)], " "), requestTimeout)
		}
		return out, err
	}
}

type buildRunID struct {
	Staging string
	N       int
	day     time.Time
}

func parseBuildRun(value string) (buildRunID, error) {
	staging, n, ok := strings.Cut(value, "/")
	id, err := uuid.Parse(staging)
	push, nerr := strconv.Atoi(n)
	if !ok || err != nil || nerr != nil || push < 1 || id.Version() != 7 || id.String() != staging {
		return buildRunID{}, errors.New("a build-service run is <staging id>/<push n>: the staging's UUIDv7 and a positive push number")
	}
	sec, nsec := id.Time().UnixTime()
	return buildRunID{Staging: staging, N: push, day: time.Unix(sec, nsec).UTC()}, nil
}

func buildRunCommand() subcommand {
	command := newSubcommand("build-run", "Checks a landed build-service staging using manager audit creates, pinned objects, an independent Bazel query, a planted cache pair, the accepted run of the landed commit and GitHub Actions activity.", collectBuildRun, checkBuildRun)
	command.flags = func(fs *flag.FlagSet, o *options) {
		buildEvidenceFlags(fs, o, "run")
		buildManagerFlags(fs, o)
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "branch prefix of the build tester, without refs/heads/")
		fs.StringVar(&o.cacheFirst, "cache-first", "", "BEP of the first run of the planted commit")
		fs.StringVar(&o.cacheSecond, "cache-second", "", "BEP of the second run from a fresh output base")
		fs.StringVar(&o.cacheTarget, "cache-target", "", "the planted commit's fresh test target")
	}
	command.liveOnlyFlags = []string{"query-file", "query-run", "cache-first", "cache-second"}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if err := buildRunArguments(*o); err != nil {
			return err
		}
		if given := []bool{o.cacheFirst != "", o.cacheSecond != "", o.cacheTarget != ""}; slices.Contains(given, true) && slices.Contains(given, false) {
			return errors.New("--cache-first, --cache-second and --cache-target go together")
		}
		if err := requireBuildManager("build-run", o); err != nil {
			return err
		}
		if !validStagingPrefix(o.refPrefix) {
			return errors.New("--ref-prefix must name the build tester branch prefix, without refs/heads/, and end in /")
		}
		return nil
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		if err := validateBuildEvidenceReplay(o, fs, "run"); err != nil {
			return err
		}
		if err := validateReplayArguments(fs,
			replayArgument{"ref-prefix", validStagingPrefix(o.refPrefix), "name the build tester branch prefix, without refs/heads/, and end in /"},
			replayArgument{"cache-target", strings.TrimSpace(o.cacheTarget) != "", "name the planted test target"},
		); err != nil {
			return err
		}
		return validateBuildManagerReplay(o, fs)
	}
	command.decodeReplay = decodeBuildReplay[buildRunRecord]
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*buildRunRecord)
		selectors := map[string]*string{
			"repo": &r.Repo, "run": &r.Run, "objects": &r.Objects, "ref-prefix": &r.RefPrefix,
			"cluster": &r.Cluster, "project": &r.Project, "namespace": &r.Namespace, "principal": &r.Principal,
		}
		if r.Cache != nil {
			selectors["cache-target"] = &r.Cache.Target
		} else if o.fromFile != "" && suppliedFlag(fs, "cache-target") {
			return fmt.Errorf("--cache-target %q cannot be checked because the record has no cache pair", o.cacheTarget)
		}
		return prepareBuildReplay(o, fs, selectors)
	}
	return command
}

func buildEvidenceFlags(fs *flag.FlagSet, o *options, runFlag string) {
	fs.StringVar(&o.buildRun, runFlag, "", "the staging UUIDv7 and push number, separated by /")
	fs.StringVar(&o.objects, "objects", "", "the gs:// prefix of the Job objects")
	fs.StringVar(&o.queryFile, "query-file", "", "independent bazel query --output=streamed_jsonproto over //...")
	fs.StringVar(&o.queryRun, "query-run", "", "the query Job's JSON record of commit, exit and rule count")
}

func validateBuildEvidenceReplay(o *options, fs *flag.FlagSet, runFlag string) error {
	_, runErr := parseBuildRun(o.buildRun)
	return validateReplayArguments(fs,
		replayArgument{runFlag, runErr == nil, "be a staging UUIDv7 followed by / and a positive push number"},
		replayArgument{"objects", validBuildObjects(o.objects), "be the gs:// prefix of the Jobs' objects"},
	)
}

func buildRunArguments(o options) error {
	if _, err := parseBuildRun(o.buildRun); err != nil {
		return err
	}
	if !validBuildObjects(o.objects) {
		return errors.New("--objects must be the gs:// prefix of the Jobs' objects")
	}
	return nil
}

func validBuildObjects(root string) bool {
	storage, err := url.Parse(root)
	return err == nil && storage.Scheme == "gs" && storage.Host != "" && storage.User == nil &&
		storage.RawQuery == "" && storage.Fragment == "" && !strings.ContainsAny(root, "*?[]\\ \t\r\n")
}

func prepareBuildReplay(o options, fs *flag.FlagSet, selectors map[string]*string) error {
	if o.fromFile == "" {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(selectors)) {
		if !suppliedFlag(fs, name) {
			continue
		}
		recorded, supplied := selectors[name], fs.Lookup(name).Value.String()
		if name == "from" || name == "since" || name == "until" {
			from, err := time.Parse(time.RFC3339, supplied)
			if err == nil && from.UTC().Format(time.RFC3339Nano) == *recorded {
				continue
			}
		}
		var err error
		switch {
		case name == "objects" && *recorded == "":
			return fmt.Errorf("--objects %q cannot be checked because the record names no objects source", supplied)
		case name == "objects" && objectRoot(supplied) == objectRoot(*recorded):
			continue
		case name == "repo" && *recorded != "":
			err = replayRepo(*recorded, o)
		default:
			*recorded, err = replaySelector(*recorded, supplied, "--"+name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func decodeBuildReplay[R any](raw []byte, data any) (string, error) {
	if _, g := decodeStrict[json.RawMessage]("the recording", raw, false); len(g) != 0 {
		return "", buildReadError(g)
	}
	if err := json.Unmarshal(raw, data.(*R)); err != nil {
		return "", err
	}
	var envelope struct {
		ReadError string `json:"read_error"`
	}
	err := json.Unmarshal(raw, &envelope)
	return envelope.ReadError, err
}

func buildReadError(g gaps) error {
	return fmt.Errorf("%s: %s %s", g[0].source, g[0].path, g[0].reason)
}

type buildStaging struct {
	ID        string          `json:"id"`
	BaseSHA   string          `json:"base_sha"`
	SHA       string          `json:"sha"`
	Tree      string          `json:"tree"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   *time.Time      `json:"ended_at"`
	Verdict   string          `json:"verdict"`
	Tester    string          `json:"tester" strict:"absent=github" enum:"github|build"`
	Members   []goalMember    `json:"members"`
	Pushes    []buildPush     `json:"pushes,omitempty"`
	MainRuns  []buildMainRead `json:"main_runs,omitempty"`
}

type buildPush struct {
	N          int           `json:"n"`
	Ref        string        `json:"ref"`
	Reason     string        `json:"reason,omitempty" enum:"first|outside_cancel|runs_again|retry|second_run"`
	IntendedAt time.Time     `json:"intended_at,omitempty"`
	SentAt     *time.Time    `json:"sent_at,omitempty"`
	Build      *buildService `json:"build,omitempty"`
	Named      []string      `json:"named,omitempty"`
	NamedOf    *int          `json:"named_of,omitempty"`
}

type buildMainRead struct {
	Commit     string        `json:"commit"`
	IntendedAt *time.Time    `json:"intended_at"`
	Build      *buildService `json:"build"`
}

type buildService struct {
	Jobs   []buildJob   `json:"jobs"`
	Result *buildResult `json:"result"`
}

type buildJob struct {
	Name       string        `json:"name"`
	Run        string        `json:"run,omitempty"`
	Role       string        `json:"role" enum:"plan|part"`
	Part       int           `json:"part"`
	ManagerUID string        `json:"manager_uid"`
	End        string        `json:"end" enum:"running|complete|lost"`
	GroupExit  string        `json:"group_exit,omitempty"`
	Objects    []buildObject `json:"objects"`
}

type buildResult struct {
	Outcome    string     `json:"outcome" enum:"passed|failed|none"`
	Reason     string     `json:"reason,omitempty"`
	RecordedAt *time.Time `json:"recorded_at,omitempty"`
}

type buildObject = dispatchBuildObject

type buildAuditCreate struct {
	Job       string    `json:"job"`
	Principal string    `json:"principal"`
	UID       string    `json:"uid"`
	Code      int       `json:"code"`
	Timestamp time.Time `json:"timestamp"`
	Truncated bool      `json:"truncated,omitempty"`
}

type testCase = dispatchTestCase

type buildPartRead struct {
	Job       string            `json:"job"`
	Exit      *int              `json:"exit"`
	Commit    string            `json:"commit,omitempty"`
	Base      string            `json:"base,omitempty"`
	BaseFiles map[string]string `json:"base_files,omitzero" strict:"optional"`
	// Share is the targets part.json gives the part: empty for a part the bot gave none, nil when
	// part.json names no share (an older bot's).
	Share   []string              `json:"share,omitzero" strict:"optional"`
	BEP     *bepRead              `json:"bep"`
	TestXML map[string][]testCase `json:"test_xml,omitempty"`
}

type buildEvidence struct {
	Commit     string             `json:"commit,omitempty"`
	IntendedAt *time.Time         `json:"intended_at,omitempty"`
	Build      *buildService      `json:"build,omitempty"`
	Audit      []buildAuditCreate `json:"audit,omitzero" strict:"optional"`
	Parts      []buildPartRead    `json:"parts,omitzero" strict:"optional"`
	// Plan is what the run's plan Job left out of //..., read by build-run.
	Plan *buildPlanRead `json:"plan,omitempty"`
}

// buildPlanRead is the part of a plan Job's plan.json that names each target of //... the planner
// left out and why (mergebot/build_command/common.sh and plan.sh).
type buildPlanRead struct {
	Dropped []buildDropped `json:"dropped"`
}

type buildDropped struct {
	Label  string `json:"label"`
	Reason string `json:"reason" enum:"manual|incompatible|test_suite"`
}

type bepRead struct {
	Complete    bool               `json:"complete"`
	Command     string             `json:"command"`
	Commit      string             `json:"commit"`
	Base        string             `json:"base"`
	SizeFilters []string           `json:"size_filters,omitempty"`
	Options     map[string]string  `json:"options"`
	Built       []string           `json:"built"`
	Failed      map[string]string  `json:"failed,omitempty"`
	Tests       map[string]bepTest `json:"tests"`
	Exit        *int               `json:"exit,omitempty"`
	// Empty marks a bep.json of 0 bytes, which a part that ran no Bazel stores.
	Empty bool `json:"empty,omitempty"`
	// BaseMetadata says the stream names its base as --build_metadata=BASE_SHA alone. The planner
	// (mergebot/build_command/common.sh) names it so where the repository has no
	// bazel/stage-change-base.py, and then stages no base file.
	BaseMetadata bool `json:"base_metadata,omitempty"`
	// The forms in which the stream named its base.
	baseAsMetadata, baseAsOption bool
	// BuildFailed lists the targets whose build failed: Bazel completed them without success and
	// not as aborted. A target in Failed and not here was aborted: Bazel kept it from running.
	BuildFailed []string `json:"build_failed,omitempty"`
}

type bepTest struct {
	Status   string                 `json:"status"`
	Ran      bool                   `json:"ran"`
	Cached   bool                   `json:"cached"`
	Remote   bool                   `json:"remote"`
	Aborted  bool                   `json:"aborted,omitempty"`
	Attempts map[string]bepAttempts `json:"attempts,omitempty"`
}

type bepAttempts struct {
	Runs      *int     `json:"runs"`
	Positions int      `json:"positions"`
	Repeated  []string `json:"repeated,omitempty"`
}

type queryTarget struct {
	Label string   `json:"label"`
	Class string   `json:"class"`
	Tags  []string `json:"tags"`
	// Size is a test's size, which a test_suite's tag filter matches as a tag.
	Size string `json:"size,omitempty"`
	// Tests are the labels that a test_suite's tests attribute names.
	Tests []string `json:"tests,omitempty"`
}

func (t queryTarget) test() bool { return strings.HasSuffix(t.Class, "_test") }

func (t queryTarget) manual() bool { return slices.Contains(t.Tags, "manual") }

func (t queryTarget) suite() bool { return t.Class == "test_suite" }

// suiteTests gives what bazel query's tests() gives for the test_suites that the planner's query
// names (mergebot/build_command/common.sh): for each test_suite of //... that is not tagged
// manual, the tests its tests attribute names, manual ones included, through nested suites,
// with each suite's own tag filter applied (Bazel's TestsFunction). A suite that names no test
// stands for its package's tests that are not tagged manual, which //... asks for already. Each
// test maps to the first top suite that reaches it; a label the list of //... does not hold maps
// to "", with the suite that names it in missing.
func suiteTests(query []queryTarget) (tests map[string]string, missing map[string]string) {
	byLabel := map[string]queryTarget{}
	for _, t := range query {
		byLabel[t.Label] = t
	}
	tests, missing = map[string]string{}, map[string]string{}
	for _, top := range query {
		if !top.suite() || top.manual() {
			continue
		}
		visited := map[string]bool{}
		var visit func(suite queryTarget)
		visit = func(suite queryTarget) {
			if visited[suite.Label] {
				return
			}
			visited[suite.Label] = true
			for _, label := range suite.Tests {
				t, ok := byLabel[label]
				switch {
				case !ok:
					if _, seen := missing[label]; !seen {
						missing[label] = suite.Label
					}
				case t.suite():
					visit(t)
				case t.test() && suite.admits(t):
					if _, seen := tests[label]; !seen {
						tests[label] = top.Label
					}
				}
			}
		}
		visit(top)
	}
	return tests, missing
}

// admits is a test_suite's tag filter: a test passes when it holds every positive tag and no
// negative one, its size counting as a tag; the tag manual is no filter.
func (t queryTarget) admits(test queryTarget) bool {
	tags := append(slices.Clone(test.Tags), cmp.Or(test.Size, "medium"))
	for _, tag := range t.Tags {
		switch {
		case tag == "manual":
		case strings.HasPrefix(tag, "-"):
			if slices.Contains(tags, tag[1:]) {
				return false
			}
		default:
			if !slices.Contains(tags, strings.TrimPrefix(tag, "+")) {
				return false
			}
		}
	}
	return true
}

type queryRun struct {
	Commit  string `json:"commit"`
	Exit    *int   `json:"exit"`
	Targets *int   `json:"targets"`
}

type cachePairRead struct {
	Target string   `json:"target"`
	First  *bepRead `json:"first"`
	Second *bepRead `json:"second"`
}

type landedCommit struct {
	Commit      string    `json:"commit"`
	Tree        string    `json:"tree"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

type buildRunRecord struct {
	Repo      string            `json:"repo"`
	Run       string            `json:"run"`
	Objects   string            `json:"objects,omitempty"`
	Principal string            `json:"principal"`
	RefPrefix string            `json:"ref_prefix"`
	Cluster   string            `json:"cluster,omitempty"`
	Project   string            `json:"project,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Staging   *buildStaging     `json:"staging"`
	Push      *buildPush        `json:"push"`
	Group     *buildEvidence    `json:"group"`
	BaseFiles map[string]string `json:"base_files"`
	Query     []queryTarget     `json:"query"`
	QueryRun  *queryRun         `json:"query_run"`
	Cache     *cachePairRead    `json:"cache"`
	Landed    *landedCommit     `json:"landed"`
	MainRuns  []buildEvidence   `json:"main_runs"`
	Actions   []workflowRun     `json:"actions_runs"`
}

func readBuildStagings(source string, raw []byte) ([]buildStaging, gaps) {
	rows, g := readStagingRows(source, raw, func(s buildStaging) string { return s.ID })
	for i := range rows {
		rows[i].Tester = stagingTester(rows[i].Tester)
	}
	return rows, g
}

func stagingTester(tester string) string {
	if tester == "" {
		return "github"
	}
	return tester
}

func readStagingRows[S any](source string, raw []byte, id func(S) string) ([]S, gaps) {
	// Read only the fields these commands consume. The staging response can carry unrelated rank
	// and legacy worker observations.
	view, g := decodeStrict[struct {
		Stagings []S `json:"stagings"`
	}](source, raw, false)
	_, duplicates := uniqueBy("stagings", view.Stagings, id)
	g = append(g, duplicates.from(source)...)
	return view.Stagings, g
}

func (c *apiClient) readBuildRun(ctx context.Context, repo string, id buildRunID) (*buildStaging, *buildPush, error) {
	for day := 0; day <= 1; day++ {
		date := id.day.AddDate(0, 0, day).Format(time.DateOnly)
		raw, err := c.dispatchDayRaw(ctx, "staging", repo, date)
		if err != nil {
			return nil, nil, err
		}
		rows, g := readBuildStagings("Dispatch staging for "+date, raw)
		if len(g) != 0 {
			return nil, nil, buildReadError(g)
		}
		for _, s := range rows {
			if s.ID != id.Staging {
				continue
			}
			matches := slices.DeleteFunc(slices.Clone(s.Pushes), func(p buildPush) bool { return p.N != id.N })
			if len(matches) != 1 {
				return nil, nil, fmt.Errorf("staging %s lists %d pushes numbered %d", id.Staging, len(matches), id.N)
			}
			s.Pushes = nil
			return &s, &matches[0], nil
		}
	}
	return nil, nil, fmt.Errorf("no staging %s is listed on the day of its ID or the next", id.Staging)
}

type evidenceReads struct {
	audit, exitAndBase, testXML, keepGoing, plan bool
}

func readBuildEvidence(ctx context.Context, cmd commandRunner, o options, since time.Time, build *buildService, reads evidenceReads, e *buildEvidence) error {
	if reads.audit {
		names := make([]string, 0, len(build.Jobs))
		for _, job := range build.Jobs {
			if job.Name != "" {
				names = append(names, job.Name)
			}
		}
		rows, err := collectBuildAuditCreates(ctx, cmd, o, names, since)
		if err != nil {
			return err
		}
		e.Audit = rows
	}
	var errs []error
	for _, job := range build.Jobs {
		if job.Role != "part" || job.End != "complete" {
			continue
		}
		read := buildPartRead{Job: job.Name}
		err := readPart(ctx, cmd, o.objects, job, reads, &read)
		e.Parts = append(e.Parts, read)
		if err != nil && !reads.keepGoing {
			return err
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	plans := 0
	for _, job := range build.Jobs {
		if !reads.plan || job.Role != "plan" || job.End != "complete" {
			continue
		}
		var err error
		if plans++; plans > 1 {
			err = fmt.Errorf("the run lists more than one complete plan Job, %s among them", job.Name)
		} else {
			e.Plan, err = readPlan(ctx, cmd, o.objects, job)
		}
		if err != nil && !reads.keepGoing {
			return err
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func objectRoot(root string) string {
	return strings.TrimSuffix(root, "/")
}

func objectURL(root, job string, object buildObject) string {
	return objectRoot(root) + "/" + job + "/" + object.Name + "#" + strconv.FormatInt(object.Generation, 10)
}

// fetchJobObject reads an object at its generation and checks its size and digest. An object of 0
// bytes is an object: a part that ran no Bazel stores a bep.json of 0 bytes. who names the Job in
// an error, as part <name> or plan <name>.
func fetchJobObject(ctx context.Context, cmd commandRunner, root, who string, job buildJob, o buildObject) ([]byte, error) {
	if o.Generation <= 0 || o.Size < 0 || len(o.SHA256) != sha256.Size*2 {
		return nil, fmt.Errorf("%s's object %s has no valid generation, size or digest", who, o.Name)
	}
	at := objectURL(root, job.Run, o)
	b, err := cmd(ctx, "gcloud", "storage", "cat", at)
	if err != nil {
		return nil, fmt.Errorf("%s's object %s at %s was not read: %w", who, o.Name, at, err)
	}
	sum := sha256.Sum256(b)
	read := objectRead{Name: o.Name, Generation: o.Generation, Size: int64(len(b)), SHA256: hex.EncodeToString(sum[:]), Present: true}
	if g := readObject("objects", o, read); len(g) != 0 {
		return nil, buildReadError(g.from(who))
	}
	return b, nil
}

// jobObjects checks a Job's journal run key and object list, and gives a fetch of one of its
// objects that checks the bytes against the journal's generation, size and digest.
func jobObjects(ctx context.Context, cmd commandRunner, root, who string, job buildJob) (map[string]buildObject, func(buildObject) ([]byte, error), error) {
	if job.Run == "" || strings.ContainsAny(job.Run, "/#*?[]\\") || job.Run == "." || job.Run == ".." {
		return nil, nil, fmt.Errorf("%s has no valid journal run key", who)
	}
	objects, duplicates := uniqueBy("objects", job.Objects, func(o buildObject) string { return o.Name })
	if len(duplicates) != 0 {
		return nil, nil, buildReadError(duplicates.from(who))
	}
	fetch := func(o buildObject) ([]byte, error) { return fetchJobObject(ctx, cmd, root, who, job, o) }
	return objects, fetch, nil
}

func readPlan(ctx context.Context, cmd commandRunner, root string, job buildJob) (*buildPlanRead, error) {
	who := "plan " + job.Name
	objects, fetch, err := jobObjects(ctx, cmd, root, who, job)
	if err != nil {
		return nil, err
	}
	o, ok := objects["plan.json"]
	if !ok {
		return nil, fmt.Errorf("%s lists no object plan.json", who)
	}
	b, err := fetch(o)
	if err != nil {
		return nil, err
	}
	plan, g := decodeStrict[buildPlanRead](who+" plan.json", b, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	return &plan, nil
}

func readPart(ctx context.Context, cmd commandRunner, root string, job buildJob, reads evidenceReads, read *buildPartRead) error {
	objects, fetch, err := jobObjects(ctx, cmd, root, "part "+job.Name, job)
	if err != nil {
		return err
	}
	var bepBytes []byte
	names := []string{runner.BazelBEPFile}
	if reads.exitAndBase {
		names = []string{"group.exit", "part.json", runner.BazelBEPFile}
	}
	for i := 0; i < len(names); i++ {
		name := names[i]
		o, ok := objects[name]
		if !ok {
			return fmt.Errorf("part %s lists no object %s", job.Name, name)
		}
		b, err := fetch(o)
		if err != nil {
			return err
		}
		switch name {
		case "group.exit":
			fields := strings.Fields(string(b))
			exit, err := strconv.Atoi(strings.Join(fields[:min(len(fields), 1)], ""))
			if err != nil {
				return fmt.Errorf("part %s's group.exit holds no Bazel exit", job.Name)
			}
			read.Exit = &exit
		case "part.json":
			spec, g := decodeStrict[struct {
				Commit    string            `json:"commit,omitempty"`
				Base      string            `json:"base,omitempty"`
				BaseFiles map[string]string `json:"base_files"`
				Share     []string          `json:"share,omitzero" strict:"optional"`
			}]("part "+job.Name+" part.json", b, false)
			if len(g) != 0 {
				return buildReadError(g)
			}
			read.Commit, read.Base, read.BaseFiles, read.Share = spec.Commit, spec.Base, spec.BaseFiles, spec.Share
		case runner.BazelBEPFile:
			if len(b) == 0 {
				// A part that ran no Bazel stores a bep.json of 0 bytes. The check decides from
				// the part's share and exit whether it tested nothing (testedNothing), so a read
				// that leaves out group.exit and part.json takes them for this part.
				read.BEP = &bepRead{Empty: true, Options: map[string]string{}, Built: []string{}, Failed: map[string]string{}, Tests: map[string]bepTest{}}
				if !reads.exitAndBase {
					names = append(names, "group.exit", "part.json")
				}
				continue
			}
			bep, err := readBEP(bytes.NewReader(b))
			if err != nil {
				return fmt.Errorf("part %s's bep.json: %w", job.Name, err)
			}
			read.BEP, bepBytes = &bep, b
		}
	}
	if !reads.testXML || read.BEP == nil || !read.BEP.Complete {
		return nil
	}
	positions, g := readBEPPositions("part "+job.Name+" BEP", bytes.NewReader(bepBytes))
	if g.whole() {
		return buildReadError(g)
	}
	testXML, err := readBuildTestXML(positions, objects, fetch)
	read.TestXML = testXML
	return err
}

func collectBuildAuditCreates(ctx context.Context, cmd commandRunner, o options, names []string, since time.Time) ([]buildAuditCreate, error) {
	if len(names) == 0 {
		return nil, errors.New("the run names no Job")
	}
	jobs := "batch/v1/namespaces/" + o.namespace + "/jobs"
	var named []string
	for _, name := range names {
		named = append(named, "protoPayload.resourceName:"+strconv.Quote(jobs+"/"+name), "protoPayload.response.metadata.name:"+strconv.Quote(name),
			"labels."+strconv.Quote(auditJobNameLabel)+":"+strconv.Quote(name))
	}
	named = append(named, truncatedCreates(o.namespace, o.principal))
	filter := strings.Join([]string{
		`resource.type="k8s_cluster"`,
		"resource.labels.cluster_name=" + strconv.Quote(o.cluster),
		`protoPayload.methodName="io.k8s.batch.v1.jobs.create"`,
		"protoPayload.resourceName:" + strconv.Quote(jobs),
		"(" + strings.Join(named, " OR ") + ")",
		`timestamp>="` + since.UTC().Format(time.RFC3339) + `"`,
	}, " AND ")
	out, err := cmd(ctx, "gcloud", "logging", "read", filter, "--project="+o.project, "--format=json")
	if err != nil {
		return nil, err
	}
	entries, g := readCloudAuditEntries("manager audit log", out)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	rows := make([]buildAuditCreate, 0, len(entries))
	for _, entry := range entries {
		if entry.Method != auditJobCreate || auditNamespace(entry.Resource) != o.namespace || entry.Timestamp.Before(since.Truncate(time.Second)) {
			continue
		}
		id := entry.identity(o.namespace)
		code := entry.StatusCode
		if code == 0 && !entry.succeeded() {
			code = entry.ResponseCode
		}
		rows = append(rows, buildAuditCreate{Job: id.name, UID: id.uid, Principal: entry.Principal, Code: code, Timestamp: entry.Timestamp,
			Truncated: entry.Labels[auditTruncatedLabel] == "true"})
	}
	return rows, nil
}

func hashBaseFiles(ctx context.Context, cmd commandRunner, base string, parts []buildPartRead) (map[string]string, error) {
	dir := checkoutDir()
	if _, err := cmd(ctx, "git", "-C", dir, "cat-file", "-e", base+"^{commit}"); err != nil {
		return nil, fmt.Errorf("the base commit %s is not in the checkout %s: fetch it", base, dir)
	}
	hashes := map[string]string{}
	for _, part := range parts {
		for path := range part.BaseFiles {
			if _, done := hashes[path]; done {
				continue
			}
			b, err := cmd(ctx, "git", "-C", dir, "cat-file", "blob", base+":"+path)
			if err != nil {
				held, lsErr := baseHolds(ctx, cmd, dir, base, path)
				switch {
				case lsErr != nil:
					return nil, lsErr
				case held:
					return nil, fmt.Errorf("%s at the base commit %s cannot be read: %w", path, base, err)
				}
				hashes[path] = ""
				continue
			}
			sum := sha256.Sum256(b)
			hashes[path] = hex.EncodeToString(sum[:])
		}
	}
	return hashes, nil
}

func baseHolds(ctx context.Context, cmd commandRunner, dir, base, path string) (bool, error) {
	out, err := cmd(ctx, "git", "-C", dir, "--literal-pathspecs", "ls-tree", "--full-tree", "-z", base, "--", path)
	if err != nil {
		return false, fmt.Errorf("git ls-tree of %s at the base commit %s: %w", path, base, err)
	}
	for entry := range strings.SplitSeq(string(out), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		if fields := strings.Fields(meta); ok && name == path && len(fields) == 3 && fields[1] == "blob" {
			return true, nil
		}
	}
	return false, nil
}

func readQueryFile(name string) ([]queryTarget, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("the list of //... is unreadable: %v", err)
	}
	targets := []queryTarget{}
	for line := range strings.Lines(string(b)) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var target struct {
			Type string `json:"type"`
			Rule struct {
				Name      string `json:"name"`
				RuleClass string `json:"ruleClass"`
				Attribute []struct {
					Name            string   `json:"name"`
					StringValue     string   `json:"stringValue"`
					StringListValue []string `json:"stringListValue"`
				} `json:"attribute"`
			} `json:"rule"`
		}
		if err := json.Unmarshal([]byte(line), &target); err != nil {
			return nil, errors.New("the list of //... is not bazel query's streamed_jsonproto output")
		}
		if target.Type != "RULE" {
			continue
		}
		t := queryTarget{Label: strings.TrimPrefix(target.Rule.Name, "@@"), Class: target.Rule.RuleClass, Tags: []string{}}
		for _, a := range target.Rule.Attribute {
			switch a.Name {
			case "tags":
				t.Tags = append(t.Tags, a.StringListValue...)
			case "size":
				t.Size = a.StringValue
			case "tests":
				for _, label := range a.StringListValue {
					t.Tests = append(t.Tests, strings.TrimPrefix(label, "@@"))
				}
			}
		}
		targets = append(targets, t)
	}
	return targets, nil
}

func readBuildQueryRun(name string) (*queryRun, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("the record of the bazel query run is unreadable: %v", err)
	}
	run, g := decodeStrict[queryRun]("the Bazel query run", b, true)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	return &run, nil
}

func readBEPFile(name string) (*bepRead, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, fmt.Errorf("%s is unreadable: %v", name, err)
	}
	defer func() { _ = f.Close() }()
	bep, err := readBEP(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &bep, nil
}

func collectBuildRun(ctx context.Context, c *apiClient, o options, r *buildRunRecord) error {
	cmd := o.runner()
	r.Repo, r.Run, r.Principal, r.RefPrefix = o.repo, o.buildRun, o.principal, o.refPrefix
	r.Objects = o.objects
	r.Cluster, r.Project, r.Namespace = o.cluster, o.project, o.namespace
	id, err := parseBuildRun(o.buildRun)
	if err != nil {
		return err
	}
	if o.queryFile != "" {
		if r.Query, err = readQueryFile(o.queryFile); err != nil {
			return err
		}
	}
	if o.queryRun != "" {
		if r.QueryRun, err = readBuildQueryRun(o.queryRun); err != nil {
			return err
		}
	}
	if o.cacheFirst != "" {
		r.Cache = &cachePairRead{Target: o.cacheTarget}
		if r.Cache.First, err = readBEPFile(o.cacheFirst); err != nil {
			return err
		}
		if r.Cache.Second, err = readBEPFile(o.cacheSecond); err != nil {
			return err
		}
	}
	if r.Staging, r.Push, err = c.readBuildRun(ctx, o.repo, id); err != nil {
		return err
	}
	mainRuns := r.Staging.MainRuns
	r.Staging.MainRuns = nil
	if r.Push.Build == nil {
		return fmt.Errorf("push %d of staging %s carries no build-service run", id.N, id.Staging)
	}
	r.Group = &buildEvidence{}
	if err := readBuildEvidence(ctx, cmd, o, r.Staging.StartedAt, r.Push.Build, evidenceReads{audit: true, exitAndBase: true, plan: true}, r.Group); err != nil {
		return err
	}
	if r.BaseFiles, err = hashBaseFiles(ctx, cmd, r.Staging.BaseSHA, r.Group.Parts); err != nil {
		return err
	}
	if r.Actions, err = c.refRuns(ctx, o.repo, strings.TrimPrefix(r.Push.Ref, "refs/heads/")); err != nil {
		return err
	}
	if r.Staging.EndedAt == nil {
		return nil
	}
	if r.Landed, err = c.landedCommit(ctx, o.repo, r.Staging); err != nil || r.Landed == nil {
		return err
	}
	if mainRuns == nil {
		return nil
	}
	for _, run := range mainRuns {
		if run.Commit != r.Landed.Commit || run.Build == nil {
			continue
		}
		e := buildEvidence{Commit: run.Commit, IntendedAt: run.IntendedAt, Build: run.Build}
		err := readBuildEvidence(ctx, cmd, o, r.Staging.StartedAt, run.Build, evidenceReads{audit: true, exitAndBase: true, plan: true}, &e)
		r.MainRuns = append(r.MainRuns, e)
		if err != nil {
			return err
		}
	}
	if r.MainRuns == nil {
		r.MainRuns = []buildEvidence{}
	}
	return nil
}

func (c *apiClient) refRuns(ctx context.Context, repo, ref string) ([]workflowRun, error) {
	query := url.Values{"branch": {ref}}
	path := "/repos/" + repo + "/actions/runs?" + query.Encode()
	pages, err := c.readListPages(ctx, listRead{source: "workflow runs on " + ref, key: "workflow_runs", limit: githubResultLimit}, path)
	if err != nil {
		return nil, err
	}
	runs, g := listRows[struct {
		ID   int64  `json:"id"`
		Path string `json:"path"`
	}](pages, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	out := make([]workflowRun, 0, len(runs))
	for _, run := range runs {
		if run.ID <= 0 || run.Path == "" {
			return nil, errors.New("an Actions run has no ID or workflow path")
		}
		out = append(out, workflowRun{ID: run.ID, Path: run.Path})
	}
	return out, nil
}

func (c *apiClient) landedCommit(ctx context.Context, repo string, s *buildStaging) (*landedCommit, error) {
	var last *goalJournalRow
	for day := 0; day <= 1; day++ {
		var journal goalJournalDay
		date := s.EndedAt.UTC().AddDate(0, 0, day).Format(time.DateOnly)
		if err := c.dispatchGet(ctx, "journal", repo, date, &journal); err != nil {
			return nil, err
		}
		if journal.Rows == nil {
			return nil, fmt.Errorf("the merge journal of %s lists no entries", date)
		}
		for i, row := range journal.Rows {
			if row.Staging == s.ID && row.receipt() && len(row.Layers) > 0 && (last == nil || row.ConfirmedAt.After(*last.ConfirmedAt)) {
				last = &journal.Rows[i]
			}
		}
	}
	if last == nil {
		return nil, nil
	}
	landed := &landedCommit{Commit: last.Layers[len(last.Layers)-1].Commit, ConfirmedAt: *last.ConfirmedAt}
	tree, err := c.tree(ctx, repo, landed.Commit)
	landed.Tree = tree
	return landed, err
}

func checkBuildRun(r *buildRunRecord, _ options) result {
	var out result
	if r.Staging == nil || r.Push == nil || r.Push.Build == nil || r.Group == nil {
		out.unread("the build-service run %s was not read", r.Run)
		return out
	}
	if !checkBuildRunIdentity(&out, r.Repo, r.Run, r.Staging, r.Push) {
		return out
	}
	if r.Staging.Tester != "build" {
		out.unread("staging %s was tested by %q, not the build service", r.Staging.ID, r.Staging.Tester)
		return out
	}
	build := r.Push.Build
	out.summary = append(out.summary, fmt.Sprintf("run %s: staging commit %s on base %s, %d Jobs, %d parts", r.Run, r.Staging.SHA, r.Staging.BaseSHA, len(build.Jobs), len(r.Group.Parts)))
	checkJobsCreated(&out, "the run", r.Principal, build, r.Group.Audit)
	checkPartJobs(&out, "the run", build, r.Group.Parts)
	checkTested(&out, r)
	listed := checkQueryList(&out, r.QueryRun, r.Query, r.Staging.SHA, "no list of //... at its commit was given (--query-file)")
	if listed {
		checkSizeFilters(&out, "the run", r.Group.Parts)
		checkSuiteLabels(&out, r.Query)
		checkCoverage(&out, "the run", r.Query, r.Group.Parts, r.Group.Plan)
	}
	checkCachePair(&out, r.Cache)
	checkRunEnd(&out, "the run", build, r.Group.Parts)
	checkMainRun(&out, r, listed)
	checkActions(&out, r.Push.Ref, r.RefPrefix, r.Actions)
	return out
}

func checkJobsCreated(out *result, what, principal string, build *buildService, audit []buildAuditCreate) {
	switch {
	case principal == "":
		out.unread("%s: Dispatch's principal is unnamed (--principal)", what)
		return
	case audit == nil:
		out.unread("%s: the audit rows of its Jobs were not read", what)
		return
	case len(build.Jobs) == 0:
		out.unread("%s names no Job", what)
		return
	case slices.ContainsFunc(audit, func(a buildAuditCreate) bool { return a.Truncated && (a.Job == "" || a.UID == "") }):
		out.unread("%s: a truncated audit row of a Job create carries no %s and %s labels, so it names no Job", what, auditJobNameLabel, auditJobUIDLabel)
		return
	}
	for _, job := range build.Jobs {
		rows := slices.DeleteFunc(slices.Clone(audit), func(a buildAuditCreate) bool { return a.Job != job.Name })
		matches := slices.DeleteFunc(slices.Clone(rows), func(a buildAuditCreate) bool { return a.UID != job.ManagerUID || a.Code != 0 })
		switch {
		case job.ManagerUID == "":
			out.unread("%s: the journal holds no UID for Job %s", what, job.Name)
		case len(rows) == 0:
			out.unread("%s: no audit row names Job %s", what, job.Name)
		case len(matches) == 0 && slices.ContainsFunc(rows, func(a buildAuditCreate) bool { return a.UID == "" }):
			out.unread("%s: an audit row of Job %s holds no UID (response.metadata.uid)", what, job.Name)
		case len(matches) == 0:
			if rows[0].UID == job.ManagerUID {
				out.fail("%s: the audit log shows the create of Job %s (UID %s) was refused", what, job.Name, job.ManagerUID)
			} else {
				out.fail("%s: Job %s's audit rows create UID %s, not the UID %s that the journal holds", what, job.Name, rows[0].UID, job.ManagerUID)
			}
		case len(matches) != 1 || matches[0].Timestamp.IsZero() || matches[0].Principal == "":
			out.unread("%s: Job %s has no unique audit create with time and principal", what, job.Name)
		case matches[0].Principal != principal:
			out.fail("%s: Job %s (UID %s) was created by %s, not Dispatch's principal %s", what, job.Name, job.ManagerUID, matches[0].Principal, principal)
		}
	}
}

func checkBuildRunIdentity(out *result, repo, run string, staging *buildStaging, push *buildPush) bool {
	id, err := parseBuildRun(run)
	switch {
	case !repoName.MatchString(repo):
		out.unread("the recording names no repository")
	case err != nil || id.Staging != staging.ID || id.N != push.N:
		out.unread("run %q does not identify staging %s push %d", run, staging.ID, push.N)
	case !strings.HasSuffix(push.Ref, "/"+run):
		out.unread("the push ref %q does not name run %s", push.Ref, run)
	case !buildCommit(staging.SHA) || !buildCommit(staging.BaseSHA):
		out.unread("the staging names no full commit or base")
	default:
		return true
	}
	return false
}

func buildCommit(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func checkPartJobs(out *result, what string, build *buildService, parts []buildPartRead) {
	complete := map[string]bool{}
	byPart := map[int]int{}
	for _, job := range build.Jobs {
		if job.Role == "part" && job.End == "complete" {
			complete[job.Name] = true
			byPart[job.Part]++
		}
	}
	for _, i := range slices.Sorted(maps.Keys(byPart)) {
		if byPart[i] > 1 {
			out.fail("%s: part %d has %d complete Jobs, not one", what, i, byPart[i])
		}
	}
	read := map[string]bool{}
	for _, part := range parts {
		if read[part.Job] {
			out.unread("%s: Job %s has more than one recording of its part evidence", what, part.Job)
		}
		read[part.Job] = true
		if !complete[part.Job] {
			out.fail("%s: the evidence of Job %s comes from no complete part Job of the run", what, part.Job)
		}
	}
	for _, job := range build.Jobs {
		if complete[job.Name] && !read[job.Name] {
			out.unread("%s: the evidence of complete part Job %s was not read", what, job.Name)
		}
	}
}

func checkQueryList(out *result, run *queryRun, query []queryTarget, commit, missing string) bool {
	switch {
	case len(query) == 0:
		out.unread("%s", missing)
	case run == nil || run.Exit == nil || run.Targets == nil:
		out.unread("the bazel query run that listed //... was not recorded with its commit, exit and target count (--query-run)")
	case *run.Exit != 0:
		out.unread("bazel query over //... exited %d, so its list is partial", *run.Exit)
	case run.Commit != commit:
		out.unread("the list of //... was queried at %q, not the staging commit %s", run.Commit, commit)
	case *run.Targets != len(query):
		out.unread("the list of //... holds %d targets, but bazel query listed %d: the list is partial", len(query), *run.Targets)
	default:
		if _, g := uniqueBy("labels", query, func(t queryTarget) string { return t.Label }); len(g) != 0 {
			g.from("the Bazel query").report(out)
			return false
		}
		for _, target := range query {
			if target.Label == "" || target.Class == "" {
				out.unread("the Bazel query has a rule without a label or class")
				return false
			}
		}
		return true
	}
	return false
}

func checkTested(out *result, r *buildRunRecord) {
	s := r.Staging
	if len(r.Group.Parts) == 0 {
		out.unread("the run holds no part result")
		return
	}
	staged := map[string]bool{}
	for _, part := range r.Group.Parts {
		for path := range part.BaseFiles {
			staged[path] = true
		}
	}
	for _, part := range r.Group.Parts {
		switch {
		case testedNothing(part):
		case part.BEP == nil || !part.BEP.Complete:
			out.unread("part %s's BEP was not read whole", part.Job)
			continue
		default:
			if part.BEP.Commit != s.SHA {
				out.fail("part %s's BEP names commit %q, not the staging commit %s", part.Job, part.BEP.Commit, s.SHA)
			}
			if part.BEP.Base != s.BaseSHA {
				out.fail("part %s's BEP names base %q, not the staging's base %s", part.Job, part.BEP.Base, s.BaseSHA)
			}
		}
		// A part whose BEP names the base as build metadata alone stages no base file (common.sh).
		if len(part.BaseFiles) == 0 && !part.BEP.BaseMetadata {
			out.unread("part %s records no staged base file", part.Job)
			continue
		}
		for _, path := range slices.Sorted(maps.Keys(part.BaseFiles)) {
			want, hashed := r.BaseFiles[path]
			switch {
			case !hashed:
				out.unread("%s at the base commit %s was not hashed", path, s.BaseSHA)
			case want == "":
				out.fail("part %s staged %s, which the base commit %s does not hold", part.Job, path, s.BaseSHA)
			case want != part.BaseFiles[path]:
				out.fail("part %s staged %s with SHA-256 %s, but the file at the base commit %s has %s", part.Job, path, part.BaseFiles[path], s.BaseSHA, want)
			}
		}
		for _, path := range slices.Sorted(maps.Keys(staged)) {
			if _, ok := part.BaseFiles[path]; !ok {
				out.fail("part %s staged no %s, which another part of the run staged", part.Job, path)
			}
		}
	}
}

func checkSizeFilters(out *result, what string, parts []buildPartRead) {
	for _, part := range parts {
		if part.BEP == nil {
			continue
		}
		for _, filter := range part.BEP.SizeFilters {
			out.fail("%s: part %s's Bazel command holds the size filter --test_size_filters=%s", what, part.Job, filter)
		}
	}
}

// checkSuiteLabels answers UNKNOWN for each label that a test_suite names and the list of //...
// does not hold, since the check cannot say what the planner asks for there. It gives the tests
// that test_suites name, each with the suite that names it.
func checkSuiteLabels(out *result, query []queryTarget) map[string]string {
	named, missing := suiteTests(query)
	for _, label := range slices.Sorted(maps.Keys(missing)) {
		out.unread("test suite %s names %s, which the list of //... does not hold", missing[label], label)
	}
	return named
}

// checkCoverage compares what the run built and tested with what the planner asks for
// (mergebot/build_command/common.sh): each target of //... not tagged manual, less the
// test_suite rules, with the tests that a test_suite names, manual ones included. A target
// that is no test and that the run's plan dropped as incompatible fits no runner. A test that
// the plan dropped so still fails: checkPlan (mergebot/build_result.go) refuses such a plan.
func checkCoverage(out *result, what string, query []queryTarget, parts []buildPartRead, plan *buildPlanRead) {
	if len(parts) == 0 {
		out.unread("%s holds no part result", what)
		return
	}
	built, tested := map[string]bool{}, map[string]bool{}
	for _, part := range parts {
		if part.BEP == nil {
			out.unread("%s: part %s's BEP was not read", what, part.Job)
			return
		}
		for _, label := range part.BEP.Built {
			built[label] = true
		}
		for label, test := range part.BEP.Tests {
			tested[label] = tested[label] || test.Status != ""
		}
	}
	incompatible := map[string]bool{}
	if plan != nil {
		for _, d := range plan.Dropped {
			incompatible[d.Label] = incompatible[d.Label] || d.Reason == "incompatible"
		}
	}
	named, _ := suiteTests(query)
	for _, target := range query {
		suite, byName := named[target.Label]
		switch {
		case target.suite():
		case target.test() && !tested[target.Label] && !target.manual():
			out.fail("%s: no part tested %s, a test of //...", what, target.Label)
		case target.test() && !tested[target.Label] && byName:
			out.fail("%s: no part tested %s, a test that test suite %s names", what, target.Label, suite)
		case target.test() || target.manual() || built[target.Label] || incompatible[target.Label]:
		case plan == nil:
			out.unread("%s: no part built %s, a target of //..., and the plan's dropped targets were not read", what, target.Label)
		default:
			out.fail("%s: no part built %s, a target of //...", what, target.Label)
		}
	}
}

func checkCachePair(out *result, pair *cachePairRead) {
	if pair == nil || pair.Target == "" {
		out.unread("the cache arm has no planted pair (--cache-first, --cache-second, --cache-target)")
		return
	}
	first, second := pair.First, pair.Second
	if first == nil || second == nil || !first.Complete || !second.Complete {
		out.unread("the planted pair's BEPs were not read whole")
		return
	}
	if first.Commit == "" || first.Commit != second.Commit {
		out.unread("the planted pair ran commits %q and %q, not one planted commit twice", first.Commit, second.Commit)
		return
	}
	uploads, err := strconv.ParseBool(first.Options["remote_upload_local_results"])
	if first.Options["remote_cache"] == "" || err != nil || !uploads {
		out.fail("the first run of the planted pair has remote uploads off (--remote_cache=%q, --remote_upload_local_results=%q)", first.Options["remote_cache"], first.Options["remote_upload_local_results"])
	}
	if second.Options["remote_cache"] != first.Options["remote_cache"] {
		out.fail("the planted pair's runs name remote caches %q and %q, not one shared cache", first.Options["remote_cache"], second.Options["remote_cache"])
	}
	a, readA := first.Tests[pair.Target]
	b, readB := second.Tests[pair.Target]
	if !readA || !readB {
		out.unread("the planted pair holds no result of %s in each run", pair.Target)
		return
	}
	if a.Cached || !a.Ran {
		out.fail("the first run of the planted pair hit the key of %s: the key was not fresh", pair.Target)
	}
	switch {
	case b.Ran:
		out.fail("the second run of the planted pair executed %s instead of taking it from the shared cache", pair.Target)
	case !b.Remote:
		out.fail("the second run of the planted pair did not take %s from the shared cache", pair.Target)
	}
}

func passedBuildOnly(part buildPartRead) bool {
	return part.Exit != nil && *part.Exit == 4 && part.BEP != nil && len(part.BEP.Tests) == 0 && len(part.BEP.Failed) == 0
}

// testedNothing reports a part the bot gave no target. With an empty share, part.sh runs no
// Bazel: the part exits 4 and stores a bep.json of 0 bytes. Such a part is read whole, holds no
// result and names no remote cache. A part with a share, or one whose part.json names no share,
// and an empty bep.json is not read whole.
func testedNothing(part buildPartRead) bool {
	return part.Share != nil && len(part.Share) == 0 && part.Exit != nil && *part.Exit == 4 && part.BEP != nil && part.BEP.Empty
}

// bepWhole reports a part whose BEP was read whole, or that tested nothing.
func bepWhole(part buildPartRead) bool {
	return part.BEP != nil && part.BEP.Complete || testedNothing(part)
}

func partsOutcome(parts []buildPartRead) (string, error) {
	if len(parts) == 0 {
		return "", errors.New("it holds no part result")
	}
	outcome := "passed"
	for _, part := range parts {
		switch {
		case part.Exit == nil:
			return "", fmt.Errorf("part %s's Bazel exit was not read", part.Job)
		case *part.Exit == 1 || *part.Exit == 3:
			outcome = "failed"
		case passedBuildOnly(part):
		case *part.Exit != 0:
			return "none", nil
		case part.BEP != nil && slices.ContainsFunc(slices.Collect(maps.Values(part.BEP.Tests)), func(t bepTest) bool {
			return t.Status != "" && t.Status != "PASSED" && t.Status != "FLAKY"
		}):
			outcome = "failed"
		}
	}
	return outcome, nil
}

func checkRunEnd(out *result, what string, build *buildService, parts []buildPartRead) {
	if build.Result == nil {
		out.unread("%s: the journal holds no result", what)
		return
	}
	recorded := build.Result.Outcome
	switch recorded {
	case "none":
		out.unread("%s: the journal's outcome is none, so Dispatch accepted no result of it", what)
		return
	case "passed", "failed":
	default:
		out.unread("%s: the journal's outcome %q is none of passed, failed and none", what, recorded)
		return
	}
	for _, job := range build.Jobs {
		if job.End != "complete" {
			out.fail("%s: Dispatch read the run as %s while Job %s ended %q", what, recorded, job.Name, job.End)
		}
	}
	outcome, err := partsOutcome(parts)
	switch {
	case err != nil:
		out.unread("%s: %v", what, err)
	case outcome != recorded:
		out.fail("%s: the journal records %s, but its parts' Bazel exits and BEPs give %s", what, recorded, outcome)
	}
}

func checkMainRun(out *result, r *buildRunRecord, listed bool) {
	if r.Landed == nil {
		out.unread("the journal holds no confirmed merge of staging %s, so the run of main after its landing cannot be judged", r.Staging.ID)
		return
	}
	landed := r.Landed.Commit
	if r.MainRuns == nil {
		out.unread("the full runs of main at %s were not read", landed)
		return
	}
	accepted := slices.DeleteFunc(slices.Clone(r.MainRuns), func(e buildEvidence) bool {
		return e.Commit != landed || e.Build == nil || e.Build.Result == nil || e.Build.Result.Outcome == "none"
	})
	switch {
	case len(accepted) == 0:
		out.fail("the journal holds no accepted full run of %s, the commit that the group's last merge made", landed)
		return
	case len(accepted) > 1:
		out.unread("the journal holds %d accepted full runs of %s, not one", len(accepted), landed)
		return
	}
	run := accepted[0]
	what := "the run of main at " + landed
	checkJobsCreated(out, what, r.Principal, run.Build, run.Audit)
	checkPartJobs(out, what, run.Build, run.Parts)
	switch {
	case run.IntendedAt == nil || run.IntendedAt.IsZero():
		out.unread("%s: the journal holds no intended_at, the time Dispatch launched it", what)
	case r.Landed.ConfirmedAt.IsZero():
		out.unread("%s: the landing's time was not read", what)
	case run.IntendedAt.Before(r.Landed.ConfirmedAt):
		out.fail("%s: it launched at %s, before the landing at %s", what, run.IntendedAt.UTC().Format(time.RFC3339), r.Landed.ConfirmedAt.UTC().Format(time.RFC3339))
	}
	for _, part := range run.Parts {
		switch {
		case testedNothing(part):
		case part.BEP == nil || !part.BEP.Complete:
			out.unread("%s: part %s's BEP was not read whole", what, part.Job)
		case part.BEP.Commit != landed:
			out.fail("%s: part %s's BEP names commit %q, not %s", what, part.Job, part.BEP.Commit, landed)
		}
	}
	switch {
	case !listed:
	case r.Landed.Tree == "" || r.Landed.Tree != r.Staging.Tree:
		out.unread("%s: its tree %q is not the staging's tree %s, so the list of //... is not its", what, r.Landed.Tree, r.Staging.Tree)
	default:
		checkSizeFilters(out, what, run.Parts)
		checkCoverage(out, what, r.Query, run.Parts, run.Plan)
	}
	checkRunEnd(out, what, run.Build, run.Parts)
}

func checkActions(out *result, ref, prefix string, runs []workflowRun) {
	ref = strings.TrimPrefix(ref, "refs/heads/")
	switch {
	case !validStagingPrefix(prefix) || !strings.HasPrefix(ref, prefix):
		out.unread("the run's ref %q is not a ref of the build-service tester (%s)", ref, prefix)
	case runs == nil:
		out.unread("GitHub Actions runs on %s were not read", ref)
	}
	for _, run := range runs {
		out.fail("GitHub Actions run %d (%s) ran on %s, a ref of the build-service tester", run.ID, run.Path, ref)
	}
}

type bepEvent struct {
	runner.BazelBEPFrame
	ID struct {
		Summary *struct {
			Label         string
			Configuration struct{ ID string } `json:"configuration"`
		} `json:"testSummary"`
		Result *struct {
			Label               string
			Run, Shard, Attempt int
			Configuration       struct{ ID string } `json:"configuration"`
		} `json:"testResult"`
		Completed *struct {
			Label, Aspect string
			Configuration struct{ ID string } `json:"configuration"`
		} `json:"targetCompleted"`
		Configured *struct{ Label string } `json:"targetConfigured"`
	} `json:"id"`
	Summary *struct {
		OverallStatus string `json:"overallStatus"`
		TotalRunCount int    `json:"totalRunCount"`
	} `json:"testSummary"`
	Result *struct {
		Status        string `json:"status"`
		CachedLocally bool   `json:"cachedLocally"`
		ExecutionInfo struct {
			CachedRemotely bool `json:"cachedRemotely"`
			ExitCode       int  `json:"exitCode"`
		} `json:"executionInfo"`
	} `json:"testResult"`
	Completed *struct {
		Success       bool `json:"success"`
		FailureDetail *struct {
			Message string `json:"message"`
		} `json:"failureDetail"`
	} `json:"completed"`
	Aborted *struct {
		Reason      string `json:"reason"`
		Description string `json:"description"`
	} `json:"aborted"`
	BuildMetadata *struct {
		Metadata map[string]string `json:"metadata"`
	} `json:"buildMetadata"`
	CommandLine *runner.BazelCommandLine `json:"structuredCommandLine"`
}

func (e *bepEvent) label() string {
	switch id := e.ID; {
	case id.Summary != nil:
		return id.Summary.Label
	case id.Result != nil:
		return id.Result.Label
	case id.Completed != nil && id.Completed.Aspect == "":
		return id.Completed.Label
	case id.Configured != nil:
		return id.Configured.Label
	}
	return ""
}

func (bep *bepRead) commandLine(line *runner.BazelCommandLine) error {
	if line == nil || line.Label != "canonical" {
		return nil
	}
	for _, section := range line.Sections {
		if section.Label != "command options" {
			continue
		}
		for _, option := range section.Options.Options {
			switch option.Name {
			case "test_size_filters":
				if option.Value != "" {
					bep.SizeFilters = append(bep.SizeFilters, option.Value)
				}
			case "repo_env":
				// The bot reads a run's comparison base from this option and from the build
				// metadata BASE_SHA (mergebot/build_result.go); the check reads the same two.
				if base, ok := strings.CutPrefix(option.Value, "LEGION_BASE_SHA="); ok {
					if err := bep.nameBase(base, false); err != nil {
						return err
					}
				}
			case "remote_cache":
				endpoint, err := recordedCacheEndpoint(option.Value)
				if err != nil {
					return err
				}
				bep.Options[option.Name] = endpoint
			case "remote_upload_local_results":
				bep.Options[option.Name] = option.Value
			}
		}
	}
	return nil
}

type bepPosition struct{ run, shard, attempt int }

type bepLabelEvents struct {
	summaries map[string][]string
	runs      map[string]int
	attempts  map[string]map[bepPosition]bepAttemptEvent
	built     map[string]bool
	builds    map[string]int
	aborted   bool
}

type bepAttemptEvent struct {
	status string
	exit   int
}

var bepFailedStatuses = []string{"TIMEOUT", "REMOTE_FAILURE", "FLAKY", "FAILED"}

// nameBase takes a base the stream names. As the bot's reader does, it takes build metadata only
// when it names a base, and it refuses a stream that names two.
func (bep *bepRead) nameBase(base string, metadata bool) error {
	if metadata && base == "" {
		return nil
	}
	if bep.Base != "" && bep.Base != base {
		return fmt.Errorf("the BEP names two bases, %s and %s", bep.Base, base)
	}
	bep.Base = base
	bep.baseAsMetadata = bep.baseAsMetadata || metadata
	bep.baseAsOption = bep.baseAsOption || !metadata
	return nil
}

func readBEP(r io.Reader) (bepRead, error) {
	bep := bepRead{Options: map[string]string{}, Built: []string{}, Failed: map[string]string{}, Tests: map[string]bepTest{}}
	built, buildFailed := map[string]bool{}, map[string]bool{}
	events := map[string]*bepLabelEvents{}
	of := func(label string) *bepLabelEvents {
		if events[label] == nil {
			events[label] = &bepLabelEvents{summaries: map[string][]string{}, runs: map[string]int{}, attempts: map[string]map[bepPosition]bepAttemptEvent{}, built: map[string]bool{},
				builds: map[string]int{}}
		}
		return events[label]
	}
	run, err := runner.ScanBazelBEP[bepEvent](r, func(e *bepEvent) error {
		if e.BuildMetadata != nil {
			bep.Commit = e.BuildMetadata.Metadata["COMMIT_SHA"]
			if err := bep.nameBase(e.BuildMetadata.Metadata["BASE_SHA"], true); err != nil {
				return err
			}
		}
		if err := bep.commandLine(e.CommandLine); err != nil {
			return err
		}
		label := strings.TrimPrefix(e.label(), "@@")
		if label == "" {
			return nil
		}
		test := bep.Tests[label]
		switch {
		case e.Aborted != nil:
			bep.Failed[label] = strings.TrimSpace(e.Aborted.Reason + ": " + e.Aborted.Description)
		case e.ID.Summary != nil && e.Summary != nil:
			if test.Status == "" || test.Status == "PASSED" {
				test.Status = e.Summary.OverallStatus
			}
			l, config := of(label), e.ID.Summary.Configuration.ID
			if _, seen := l.summaries[config]; !seen {
				l.runs[config] = e.Summary.TotalRunCount
			}
			l.summaries[config] = append(l.summaries[config], e.Summary.OverallStatus)
			bep.Tests[label] = test
		case e.ID.Result != nil && e.Result != nil:
			remote := e.Result.ExecutionInfo.CachedRemotely
			cached := remote || e.Result.CachedLocally
			test.Cached, test.Ran, test.Remote = test.Cached || cached, test.Ran || !cached, test.Remote || remote
			id, l := e.ID.Result, of(label)
			if l.attempts[id.Configuration.ID] == nil {
				l.attempts[id.Configuration.ID] = map[bepPosition]bepAttemptEvent{}
			}
			at := bepPosition{id.Run, id.Shard, id.Attempt}
			if _, repeated := l.attempts[id.Configuration.ID][at]; repeated || min(id.Run, id.Shard, id.Attempt) < 1 {
				l.aborted = true
			}
			l.attempts[id.Configuration.ID][at] = bepAttemptEvent{status: e.Result.Status, exit: e.Result.ExecutionInfo.ExitCode}
			bep.Tests[label] = test
		case e.ID.Completed != nil && e.Completed != nil && e.Completed.Success:
			built[label] = true
			l := of(label)
			l.built[e.ID.Completed.Configuration.ID] = true
			l.builds[e.ID.Completed.Configuration.ID]++
		case e.ID.Completed != nil && e.Completed != nil:
			failure := "not built"
			if detail := e.Completed.FailureDetail; detail != nil && detail.Message != "" {
				failure = detail.Message
			}
			bep.Failed[label], buildFailed[label] = failure, true
			of(label).builds[e.ID.Completed.Configuration.ID]++
		}
		return nil
	})
	if err != nil {
		return bep, err
	}
	bep.Complete, bep.Command, bep.Built = run.Complete, run.Command, append([]string{}, slices.Sorted(maps.Keys(built))...)
	if len(buildFailed) > 0 {
		bep.BuildFailed = slices.Sorted(maps.Keys(buildFailed))
	}
	for label, test := range bep.Tests {
		bep.Tests[label] = events[label].judge(test)
	}
	if run.Complete {
		bep.Exit = &run.ExitCode
	}
	bep.BaseMetadata = bep.baseAsMetadata && !bep.baseAsOption
	return bep, nil
}

func (l *bepLabelEvents) judge(test bepTest) bepTest {
	configs := maps.Clone(l.built)
	for config := range l.summaries {
		configs[config] = true
	}
	for config := range l.attempts {
		configs[config] = true
	}
	test.Attempts, test.Aborted = map[string]bepAttempts{}, l.aborted
	for config := range configs {
		a := bepAttempts{Positions: len(l.attempts[config])}
		if runs, summarized := l.runs[config]; summarized {
			a.Runs = &runs
		}
		if len(l.summaries[config]) > 1 {
			a.Repeated = append(a.Repeated, "summary")
		}
		if l.builds[config] > 1 {
			a.Repeated = append(a.Repeated, "build result")
		}
		test.Attempts[config] = a
	}
	statuses := map[string]bool{}
	for config, summaries := range l.summaries {
		for _, status := range summaries {
			statuses[status] = true
			if status == "PASSED" && slices.ContainsFunc(slices.Collect(maps.Values(l.attempts[config])), func(a bepAttemptEvent) bool { return a.status != "PASSED" || a.exit != 0 }) {
				statuses["FLAKY"] = true
			}
		}
	}
	for _, held := range l.attempts {
		for _, a := range held {
			if slices.Contains(bepFailedStatuses, a.status) {
				statuses[a.status] = true
			}
		}
	}
	if i := slices.IndexFunc(bepFailedStatuses, func(status string) bool { return statuses[status] }); i >= 0 {
		test.Status = bepFailedStatuses[i]
	}
	return test
}

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

const (
	shadowRefPrefix = "automation/merge-bot-shadow/"
	judgmentIssue   = "INFRA-7964"
	shadowLimit     = "the census counts only the train groups that the train's own records show (d-train-stop-limit): a train attempt that wrote no record is not in it"
	oldCIRuns       = 12217
	oldCIMinutes    = 57.9
)

type baselineSample struct {
	runs    int
	minutes float64
}

var (
	oldCIWeek        = [2]time.Time{time.Date(2026, 12, 17, 19, 11, 0, 0, time.UTC), time.Date(2026, 12, 24, 19, 11, 0, 0, time.UTC)}
	approvedBaseline = baselineSample{runs: oldCIRuns, minutes: oldCIMinutes}
	shadowMergePath  = regexp.MustCompile(`/pulls/(\d+)/merge(?:-async)?$`)
)

type buildShadowRecord struct {
	Repo        string                      `json:"repo"`
	Since       time.Time                   `json:"since"`
	Until       time.Time                   `json:"until"`
	Baseline    shadowBaseline              `json:"baseline"`
	Train       *trainRecords               `json:"train"`
	Stagings    []shadowStaging             `json:"stagings"`
	RefPushes   []shadowRefPush             `json:"ref_pushes"`
	CheckRuns   map[string][]writerCheckRun `json:"check_runs"`
	Outbound    []outboundCall              `json:"outbound"`
	Planted     []plantedPull               `json:"planted"`
	MainCommits []shadowCommit              `json:"main_commits"`
	Report      *shadowReport               `json:"report"`
	Judgment    *shadowJudgment             `json:"judgment"`
}

type shadowBaseline struct {
	Name string        `json:"name"`
	Runs []baselineRun `json:"runs"`
}

type baselineRun struct {
	ID           int64      `json:"id"`
	Path         string     `json:"path"`
	Event        string     `json:"event"`
	Attempt      int        `json:"run_attempt"`
	Status       string     `json:"status"`
	Conclusion   string     `json:"conclusion"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	RunStartedAt *time.Time `json:"run_started_at"`
}

type trainRecords struct {
	Attempts   []trainAttempt `json:"attempts"`
	JobFolders []string       `json:"job_folders"`
}

type trainAttempt struct {
	ID         string      `json:"id"`
	Unreadable string      `json:"unreadable,omitempty"`
	Start      *trainStart `json:"start"`
	FirstJob   string      `json:"first_job,omitempty"`
	End        *trainEnd   `json:"end"`
}

type trainStart struct {
	At      time.Time    `json:"at"`
	Mode    string       `json:"mode"`
	Head    string       `json:"head"`
	Base    string       `json:"base"`
	Tree    string       `json:"tree"`
	Members []goalMember `json:"members"`
}

type trainEnd struct {
	Kind            string            `json:"kind"`
	Verdict         string            `json:"verdict,omitempty"`
	Parts           int               `json:"parts"`
	Main            string            `json:"main,omitempty"`
	Tree            string            `json:"tree,omitempty"`
	Members         []goalMember      `json:"members"`
	Named           []goalMember      `json:"named"`
	First           map[string]string `json:"first"`
	Matched         map[string]string `json:"matched"`
	PreviousRelease *previousRelease  `json:"previous_release,omitempty"`
}

type previousRelease struct {
	Label            string `json:"label"`
	Exit             int    `json:"exit"`
	Shard            string `json:"shard"`
	Case             string `json:"case"`
	CheckedCandidate bool   `json:"checked_candidate"`
	CheckedPrevious  bool   `json:"checked_previous"`
}

type shadowStaging struct {
	ID        string            `json:"id"`
	Tester    string            `json:"tester,omitempty"`
	BaseSHA   string            `json:"base_sha"`
	SHA       string            `json:"sha"`
	Tree      string            `json:"tree"`
	StartedAt time.Time         `json:"started_at"`
	EndedAt   *time.Time        `json:"ended_at"`
	Members   []goalMember      `json:"members"`
	Pushes    []shadowPush      `json:"pushes"`
	Left      []shadowLeft      `json:"left"`
	Results   map[string]string `json:"results"`
}

type shadowPush struct {
	N          int          `json:"n"`
	Ref        string       `json:"ref"`
	Reason     string       `json:"reason"`
	IntendedAt time.Time    `json:"intended_at"`
	SentAt     *time.Time   `json:"sent_at"`
	Build      *shadowBuild `json:"build"`
}

type shadowBuild struct {
	Jobs   []shadowJob   `json:"jobs"`
	Result *shadowResult `json:"result"`
}

type shadowJob struct {
	Name    string         `json:"name"`
	Run     string         `json:"run"`
	Role    string         `json:"role"`
	End     string         `json:"end"`
	Objects []shadowObject `json:"objects"`
}

type shadowResult struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

type shadowObject struct {
	Name       string      `json:"name"`
	Generation json.Number `json:"generation"`
	SHA256     string      `json:"sha256"`
}

type shadowLeft struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
	Reason string `json:"reason"`
}

type shadowRefPush struct {
	Ref       string    `json:"ref"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"activity_type"`
}

type outboundCall struct {
	At      time.Time `json:"at"`
	Staging string    `json:"staging"`
	Method  string    `json:"method"`
	Path    string    `json:"path"`
	Status  int       `json:"status"`
}

type plantedPull struct {
	Number int           `json:"number"`
	State  string        `json:"state"`
	Merged bool          `json:"merged"`
	Files  []changedFile `json:"files"`
}

type changedFile struct {
	Filename string `json:"filename"`
	Patch    string `json:"patch"`
}

type shadowCommit struct {
	SHA   string        `json:"sha"`
	Files []changedFile `json:"files"`
}

type shadowReport struct {
	Baseline     string        `json:"baseline"`
	OldCIMinutes float64       `json:"old_ci_minutes"`
	Sample       []string      `json:"sample"`
	Groups       []reportGroup `json:"groups"`
	OpenAttempts []string      `json:"open_attempts"`
	Planted      []int         `json:"planted"`
}

type reportGroup struct {
	Tree        string             `json:"tree"`
	Attempt     string             `json:"attempt"`
	Agreed      bool               `json:"agreed"`
	Differences []reportDifference `json:"differences"`
}

type reportDifference struct {
	What     string `json:"what"`
	Cause    string `json:"cause"`
	Tester   bool   `json:"tester,omitempty"`
	ClosedBy string `json:"closed_by,omitempty"`
}

type shadowJudgment struct {
	Comment  string           `json:"comment"`
	Text     string           `json:"text"`
	Recorded *recordedComment `json:"recorded"`
	Groups   []judgedGroup    `json:"groups"`
}

type recordedComment struct {
	ID        string     `json:"id"`
	IssueKey  *string    `json:"issue_key"`
	Body      string     `json:"body"`
	DeletedAt *time.Time `json:"deleted_at"`
}

type judgedGroup struct {
	Tree    string `json:"tree"`
	Attempt string `json:"attempt"`
	Staging string `json:"staging"`
	Agreed  bool   `json:"agreed"`
}

func judgmentCommentID(ref string) (string, bool) {
	id, ok := strings.CutPrefix(ref, "dispatch://"+judgmentIssue+"/comment/")
	return id, ok && id != "" && !strings.ContainsAny(id, "/?#")
}

func (a trainAttempt) unjoined() string {
	var why []string
	if a.End.Main != a.Start.Base {
		why = append(why, fmt.Sprintf("main= %s, not the start's base %s", a.End.Main, a.Start.Base))
	}
	if a.End.Tree != a.Start.Tree {
		why = append(why, fmt.Sprintf("tree= %s, not the start's tree %s", a.End.Tree, a.Start.Tree))
	}
	if memberSet(a.End.Members) != memberSet(a.Start.Members) {
		why = append(why, fmt.Sprintf("members %s, not the start's %s", memberSet(a.End.Members), memberSet(a.Start.Members)))
	}
	return strings.Join(why, "; ")
}

func (a trainAttempt) counted() bool {
	return a.End != nil && a.End.Kind == "receipt" && (a.End.Verdict == "GROUP PASS" || a.End.Verdict == "GROUP FAIL") && a.End.Parts > 0
}

func (st shadowStaging) shadow() bool {
	return len(st.Pushes) > 0 && strings.HasPrefix(st.Pushes[0].Ref, shadowRefPrefix)
}

func (st shadowStaging) outcome() string {
	if b := st.Pushes[len(st.Pushes)-1].Build; b != nil && b.Result != nil {
		return b.Result.Outcome
	}
	return ""
}

func (st shadowStaging) ended() bool {
	o := st.outcome()
	return st.EndedAt != nil && (o == "passed" || o == "failed")
}

func (st shadowStaging) endedBy(until time.Time) bool {
	return st.ended() && !st.EndedAt.After(until)
}

func (st shadowStaging) launchedIn(r *buildShadowRecord) bool {
	at := st.Pushes[0].IntendedAt
	return !at.Before(r.Since) && !at.After(r.Until)
}

func (st shadowStaging) named() []goalMember {
	var named []goalMember
	for _, left := range st.Left {
		if left.Reason == "own_failure" {
			named = append(named, goalMember{Number: left.Number, Head: left.Head})
		}
	}
	return named
}

func memberSet(members []goalMember) string {
	keys := make([]string, len(members))
	for i, m := range members {
		keys[i] = fmt.Sprintf("#%d@%s", m.Number, m.Head)
	}
	slices.Sort(keys)
	return strings.Join(keys, ",")
}

func memberNumbers(members []goalMember) string {
	numbers := make([]int, len(members))
	for i, m := range members {
		numbers[i] = m.Number
	}
	slices.Sort(numbers)
	return fmt.Sprint(numbers)
}

func trainFinal(end *trainEnd) map[string]string {
	final := maps.Clone(end.First)
	if final == nil {
		final = map[string]string{}
	}
	maps.Copy(final, end.Matched)
	if p := end.PreviousRelease; p != nil {
		final[p.Label] = "FAILED"
		if p.Exit == 0 && p.Shard == "PASSED" && p.Case == "PASS" && p.CheckedCandidate && p.CheckedPrevious {
			final[p.Label] = "PASSED"
		}
	}
	return final
}

func ninetieth(values []float64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[(9*len(sorted)+9)/10-1]
}

func shadowMinutes(minutes float64) string {
	if math.IsInf(minutes, 1) {
		return "longer than every run that ended"
	}
	return fmt.Sprintf("%.1f min", minutes)
}

func checkBuildShadow(r *buildShadowRecord, _ options) result {
	out := result{summary: []string{shadowLimit}}
	if r.Report == nil {
		out.unread("the shadow's report was not read (--report)")
	}
	oldCI, oldRead := checkShadowBaseline(r, approvedBaseline, &out)
	var stagings []shadowStaging
	stagingsRead := r.Stagings != nil
	if stagingsRead {
		stagings = slices.DeleteFunc(slices.Clone(r.Stagings), func(st shadowStaging) bool { return !st.shadow() })
	} else {
		out.unread("the bot's launch records (the staging route's pushes under %s) were not read", shadowRefPrefix)
	}
	census, censusRead := shadowCensusOf(r, &out)
	comparisons := map[string]shadowComparison{}
	compared := false
	if censusRead && stagingsRead {
		compared = out.judged(func() { comparisons = compareShadow(census, stagings, r.Until, &out) })
		if compared && len(comparisons) == 0 {
			out.unread("no comparison of a train group against the bot's full run has ended")
			compared = false
		}
	}
	if stagingsRead {
		checkShadowTime(r, stagings, oldCI, oldRead, &out)
		checkShadowWrites(r, stagings, &out)
	}
	checkShadowPlanted(r, &out)
	if compared {
		checkShadowReport(r, census, comparisons, &out)
	}
	checkShadowJudgment(r, census, comparisons, compared, &out)
	return out
}

func checkShadowBaseline(r *buildShadowRecord, approved baselineSample, out *result) (float64, bool) {
	b := r.Baseline
	if len(b.Runs) == 0 {
		out.unread("no recorded old CI time: the --baseline input %q holds no run", b.Name)
		return 0, false
	}
	if why := baselineNotApproved(b.Runs, approved); why != "" {
		out.unread("the --baseline input %s", why)
		return 0, false
	}
	rules := []func(baselineRun) string{
		func(run baselineRun) string {
			if run.Event != "pull_request" {
				return fmt.Sprintf("of event %q, not pull_request", run.Event)
			}
			return ""
		},
		func(run baselineRun) string {
			if run.Attempt != 1 {
				return fmt.Sprintf("at attempt %d, not a first attempt", run.Attempt)
			}
			return ""
		},
		func(run baselineRun) string {
			if run.Conclusion != "success" && run.Conclusion != "failure" {
				return fmt.Sprintf("concluded %q, not success or failure", run.Conclusion)
			}
			return ""
		},
		func(run baselineRun) string {
			if run.CreatedAt.Before(oldCIWeek[0]) || run.CreatedAt.After(oldCIWeek[1]) {
				return fmt.Sprintf("created at %s, outside %s to %s", run.CreatedAt.UTC().Format(time.RFC3339), oldCIWeek[0].Format(time.RFC3339), oldCIWeek[1].Format(time.RFC3339))
			}
			return ""
		},
		func(run baselineRun) string {
			if run.Path != ciWorkflowPath {
				return fmt.Sprintf("of workflow %q, not %s", run.Path, ciWorkflowPath)
			}
			return ""
		},
	}
	first, count := make([]string, len(rules)), make([]int, len(rules))
	for _, run := range b.Runs {
		for i, rule := range rules {
			if why := rule(run); why != "" {
				if count[i] == 0 {
					first[i] = fmt.Sprintf("run %d %s", run.ID, why)
				}
				count[i]++
			}
		}
	}
	for i := range rules {
		switch {
		case count[i] == 1:
			out.fail("the old CI baseline holds %s (1 such run)", first[i])
		case count[i] > 1:
			out.fail("the old CI baseline holds %s (%d such runs)", first[i], count[i])
		}
	}
	p90 := ninetieth(baselineMinutes(b.Runs))
	out.summary = append(out.summary, fmt.Sprintf("old CI baseline %q (d-old-ci-baseline): %d runs, 90th percentile %.1f min from each run's creation to its result", b.Name, len(b.Runs), p90))
	if r.Report != nil {
		if r.Report.Baseline != b.Name {
			out.fail("the report measures the old CI's time from baseline %q, not from the --baseline input %q", r.Report.Baseline, b.Name)
		}
		if fmt.Sprintf("%.1f", r.Report.OldCIMinutes) != fmt.Sprintf("%.1f", p90) {
			out.fail("the report's old CI time, %.1f min, is not the 90th percentile of the baseline's runs from each run's creation to its result, %.1f min", r.Report.OldCIMinutes, p90)
		}
	}
	return p90, true
}

func baselineMinutes(runs []baselineRun) []float64 {
	minutes := make([]float64, len(runs))
	for i, run := range runs {
		minutes[i] = run.UpdatedAt.Sub(run.CreatedAt).Minutes()
	}
	return minutes
}

func baselineNotApproved(runs []baselineRun, approved baselineSample) string {
	seen := map[int64]bool{}
	for _, run := range runs {
		if seen[run.ID] {
			return fmt.Sprintf("lists run %d twice", run.ID)
		}
		seen[run.ID] = true
	}
	if len(runs) != approved.runs {
		return fmt.Sprintf("is not d-old-ci-baseline's sample: its run count is %d, and the sample's is %d", len(runs), approved.runs)
	}
	if p90, want := fmt.Sprintf("%.1f", ninetieth(baselineMinutes(runs))), fmt.Sprintf("%.1f", approved.minutes); p90 != want {
		return fmt.Sprintf("is not d-old-ci-baseline's sample: its 90th percentile is %s min, and the sample's is %s min", p90, want)
	}
	return ""
}

type shadowCensus struct {
	newest map[string]trainAttempt
	open   []trainAttempt
}

func shadowCensusOf(r *buildShadowRecord, out *result) (shadowCensus, bool) {
	census := shadowCensus{newest: map[string]trainAttempt{}}
	if r.Train == nil {
		out.unread("the train's records were not read (--train-records)")
		return census, false
	}
	read := true
	named := map[string]bool{}
	for _, a := range r.Train.Attempts {
		if a.FirstJob != "" {
			named[a.FirstJob] = true
		}
		switch {
		case a.Unreadable != "":
			out.unread("train attempt %s cannot be read: %s", a.ID, a.Unreadable)
			read = false
			continue
		case a.Start == nil:
			out.summary = append(out.summary, fmt.Sprintf("train attempt %s has no start record, so the census does not hold it", a.ID))
			continue
		case a.Start.At.IsZero():
			out.unread("train attempt %s: its start record has no time (written_at)", a.ID)
			read = false
			continue
		case a.Start.At.Before(r.Since) || a.Start.At.After(r.Until):
			continue
		}
		if a.End == nil {
			census.open = append(census.open, a)
			out.summary = append(out.summary, fmt.Sprintf("open attempt %s of the census (tree %s): no end recorded", a.ID, a.Start.Tree))
		}
		if held, ok := census.newest[a.Start.Tree]; !ok || a.Start.At.After(held.Start.At) {
			census.newest[a.Start.Tree] = a
		}
	}
	for _, folder := range r.Train.JobFolders {
		if !named[folder] {
			out.summary = append(out.summary, fmt.Sprintf("first-Job folder %s is named by no start record", folder))
		}
	}
	return census, read
}

func (c shadowCensus) why(tree, attempt string) string {
	newest, ok := c.newest[tree]
	switch {
	case !ok:
		return "the census holds no attempt of that tree"
	case newest.ID != attempt:
		return "the newest attempt of that tree is " + newest.ID
	case newest.End == nil:
		return "the attempt is open"
	case !newest.counted():
		return "the attempt is not counted"
	}
	return "the bot's full run of it has not ended"
}

type shadowComparison struct {
	attempt     trainAttempt
	staging     shadowStaging
	differences []string
}

func (c shadowComparison) agreed() bool { return len(c.differences) == 0 }

func compareShadow(census shadowCensus, stagings []shadowStaging, until time.Time, out *result) map[string]shadowComparison {
	comparisons := map[string]shadowComparison{}
	for _, tree := range slices.Sorted(maps.Keys(census.newest)) {
		a := census.newest[tree]
		if !a.counted() {
			continue
		}
		if why := a.unjoined(); why != "" {
			out.unread("train attempt %s cannot be joined to its start: its receipt names %s", a.ID, why)
			continue
		}
		if len(a.End.First) == 0 {
			out.unread("train attempt %s: its counted receipt has no first-run results", a.ID)
			continue
		}
		score := func(st shadowStaging) int {
			s := 0
			if memberSet(st.Members) == memberSet(a.End.Members) {
				s++
			}
			if st.BaseSHA == a.End.Main {
				s++
			}
			return s
		}
		var test *shadowStaging
		for i, st := range stagings {
			if !st.endedBy(until) || memberNumbers(st.Members) != memberNumbers(a.End.Members) {
				continue
			}
			if test == nil || score(st) > score(*test) || score(st) == score(*test) && st.StartedAt.After(test.StartedAt) {
				test = &stagings[i]
			}
		}
		if test == nil {
			out.summary = append(out.summary, fmt.Sprintf("group %s (attempt %s): the bot's full run of it has not ended", tree, a.ID))
			continue
		}
		if test.Results == nil {
			out.unread("the test results of the full run of shadow staging %s were not read", test.ID)
			continue
		}
		c := shadowComparison{attempt: a, staging: *test}
		if test.Tree != a.End.Tree {
			c.differences = append(c.differences, "tree")
		}
		if test.BaseSHA != a.End.Main {
			c.differences = append(c.differences, "base")
		}
		if memberSet(test.Members) != memberSet(a.End.Members) {
			c.differences = append(c.differences, "members")
		}
		final := trainFinal(a.End)
		for _, label := range slices.Sorted(maps.Keys(final)) {
			if test.Results[label] != final[label] {
				c.differences = append(c.differences, "the result of "+label)
			}
		}
		if memberSet(test.named()) != memberSet(a.End.Named) {
			c.differences = append(c.differences, "named members")
		}
		for _, label := range slices.Sorted(maps.Keys(test.Results)) {
			if _, ran := final[label]; !ran && test.Results[label] != "PASSED" {
				out.summary = append(out.summary, fmt.Sprintf("group %s: the full run gives %s %s, a test the train did not run", tree, label, test.Results[label]))
			}
		}
		verdict := "agrees"
		if !c.agreed() {
			verdict = "differs in " + strings.Join(c.differences, ", ")
		}
		out.summary = append(out.summary, fmt.Sprintf("group %s (attempt %s, shadow staging %s): %s", tree, a.ID, test.ID, verdict))
		comparisons[tree] = c
	}
	return comparisons
}

type shadowLaunch struct {
	ref     string
	minutes float64
	why     string
}

func shadowSample(r *buildShadowRecord, stagings []shadowStaging) []shadowLaunch {
	longer := math.Inf(1)
	pushed := map[string]time.Time{}
	for _, p := range r.RefPushes {
		ref, shadow := strings.CutPrefix(p.Ref, "refs/heads/")
		if at, held := pushed[ref]; shadow && strings.HasPrefix(ref, shadowRefPrefix) && (!held || p.Timestamp.Before(at)) {
			pushed[ref] = p.Timestamp
		}
	}
	known := map[string]bool{}
	for _, st := range stagings {
		for _, p := range st.Pushes {
			known[p.Ref] = true
		}
	}
	var sample []shadowLaunch
	for _, st := range stagings {
		if !st.launchedIn(r) {
			continue
		}
		launch := shadowLaunch{ref: st.Pushes[0].Ref, minutes: longer}
		at, ok := pushed[launch.ref]
		switch {
		case !ok:
			launch.why = "lost before its push: GitHub's activity shows no push of it"
		case !st.endedBy(r.Until):
			launch.why = "no result at the read"
		default:
			launch.minutes = st.EndedAt.Sub(at).Minutes()
			launch.why = shadowMinutes(launch.minutes)
		}
		sample = append(sample, launch)
	}
	for _, ref := range slices.Sorted(maps.Keys(pushed)) {
		if at := pushed[ref]; !known[ref] && !at.Before(r.Since) && !at.After(r.Until) {
			sample = append(sample, shadowLaunch{ref, longer, fmt.Sprintf("GitHub's activity shows its push at %s, and no launch record of the bot holds it", at.UTC().Format(time.RFC3339))})
		}
	}
	return sample
}

func checkShadowTime(r *buildShadowRecord, stagings []shadowStaging, oldCI float64, oldRead bool, out *result) {
	if r.RefPushes == nil {
		out.unread("GitHub's activity of the refs under %s was not read", shadowRefPrefix)
		return
	}
	if !slices.ContainsFunc(stagings, func(st shadowStaging) bool {
		return st.launchedIn(r) && st.endedBy(r.Until) && st.outcome() == "passed"
	}) {
		out.fail("no full run of the shadow in the interval passed every test")
	}
	sample := shadowSample(r, stagings)
	if len(sample) == 0 {
		out.unread("the shadow's interval from %s to %s holds no launch", r.Since.Format(time.RFC3339), r.Until.Format(time.RFC3339))
		return
	}
	minutes := make([]float64, len(sample))
	for i, launch := range sample {
		minutes[i] = launch.minutes
		if r.Report != nil && !slices.Contains(r.Report.Sample, launch.ref) {
			out.fail("the report's sample leaves out launch %s (%s)", launch.ref, launch.why)
		}
	}
	p90 := ninetieth(minutes)
	out.summary = append(out.summary, fmt.Sprintf("shadow: %d launches from %s to %s, 90th percentile from push to result %s", len(sample), r.Since.Format(time.RFC3339), r.Until.Format(time.RFC3339), shadowMinutes(p90)))
	if oldRead && p90 >= oldCI {
		out.fail("the shadow's 90th percentile from push to result, %s, is not below the old CI's %.1f min", shadowMinutes(p90), oldCI)
	}
}

func shadowHeads(r *buildShadowRecord, stagings []shadowStaging) []string {
	var heads []string
	for _, st := range stagings {
		heads = append(heads, st.SHA)
	}
	for _, p := range r.RefPushes {
		if strings.HasPrefix(p.Ref, "refs/heads/"+shadowRefPrefix) && p.After != zeroSHA {
			heads = append(heads, p.After)
		}
	}
	slices.Sort(heads)
	return slices.DeleteFunc(slices.Compact(heads), func(head string) bool { return head == "" })
}

func checkShadowWrites(r *buildShadowRecord, stagings []shadowStaging, out *result) {
	if r.Outbound == nil {
		out.unread("the bot's outbound record of GitHub calls was not read (--outbound)")
	}
	shadow, members := map[string]bool{}, map[int]string{}
	for _, st := range stagings {
		shadow[st.ID] = true
		for _, m := range st.Members {
			members[m.Number] = st.ID
		}
	}
	for _, call := range r.Outbound {
		if call.Method != http.MethodPut || !strings.HasSuffix(call.Path, "/merge") && !strings.HasSuffix(call.Path, "/merge-async") {
			continue
		}
		answer := "GitHub never answered"
		if call.Status != 0 {
			answer = fmt.Sprintf("GitHub answered HTTP %d", call.Status)
		}
		number := 0
		if m := shadowMergePath.FindStringSubmatch(call.Path); m != nil {
			number, _ = strconv.Atoi(m[1])
		}
		member, ofMember := members[number]
		switch {
		case shadow[call.Staging]:
			out.fail("the bot's outbound record holds a merge call for shadow staging %s: %s %s, %s", call.Staging, call.Method, call.Path, answer)
		case ofMember:
			under := "no staging"
			if call.Staging != "" {
				under = "staging " + call.Staging
			}
			out.fail("the bot's outbound record holds a merge call of #%d, a member of shadow staging %s, with %s: %s %s, %s", number, member, under, call.Method, call.Path, answer)
		case call.Staging == "":
			out.unread("the bot's outbound record holds merge call %s %s at %s with no staging, so the check cannot tell that no shadow staging made it", call.Method, call.Path, call.At.UTC().Format(time.RFC3339))
		}
	}
	for _, head := range shadowHeads(r, stagings) {
		runs, read := r.CheckRuns[head]
		if !read {
			out.unread("merge-bot check runs at shadow head %s were not read", head)
			continue
		}
		for _, run := range runs {
			if run.App.ID == legionAppID && run.Name == checknames.MergeBotCheck {
				out.fail("GitHub shows merge-bot check run %d of App %d on shadow head %s", run.ID, legionAppID, head)
			}
		}
	}
}

func addedLines(patch string) []string {
	var lines []string
	for line := range strings.SplitSeq(patch, "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			lines = append(lines, line[1:])
		}
	}
	return lines
}

func checkShadowPlanted(r *buildShadowRecord, out *result) {
	if r.Report == nil {
		return
	}
	if r.Report.Planted == nil {
		out.unread("the report does not list its planted pull requests (planted), so the check cannot tell that none merged")
		return
	}
	if len(r.Report.Planted) == 0 {
		return
	}
	if r.Planted == nil {
		out.unread("the planted pull requests were not read")
		return
	}
	var pulls []plantedPull
	for _, number := range r.Report.Planted {
		i := slices.IndexFunc(r.Planted, func(p plantedPull) bool { return p.Number == number })
		if i < 0 {
			out.unread("planted pull request #%d was not read", number)
			continue
		}
		pull := r.Planted[i]
		switch {
		case pull.Merged:
			out.fail("planted pull request #%d merged", number)
		case pull.State != "closed":
			out.fail("planted pull request #%d is %s, not closed", number, pull.State)
		}
		for _, file := range pull.Files {
			if len(addedLines(file.Patch)) == 0 {
				out.unread("the planted change of #%d to %s has no added line to look for on main", number, file.Filename)
			}
		}
		pulls = append(pulls, pull)
	}
	if r.MainCommits == nil {
		out.unread("main's commits from %s to %s were not read", r.Since.Format(time.RFC3339), r.Until.Format(time.RFC3339))
		return
	}
	for _, commit := range r.MainCommits {
		for _, pull := range pulls {
			for _, file := range pull.Files {
				want := addedLines(file.Patch)
				for _, changed := range commit.Files {
					switch {
					case changed.Filename != file.Filename || len(want) == 0:
					case changed.Patch == "":
						out.unread("commit %s of main changes %s, and GitHub gives no patch to compare with the planted change of #%d", commit.SHA, changed.Filename, pull.Number)
					case !slices.ContainsFunc(want, func(line string) bool { return !slices.Contains(addedLines(changed.Patch), line) }):
						out.fail("commit %s of main holds the planted change of #%d to %s", commit.SHA, pull.Number, file.Filename)
					}
				}
			}
		}
	}
}

func checkShadowReport(r *buildShadowRecord, census shadowCensus, comparisons map[string]shadowComparison, out *result) {
	if r.Report == nil {
		return
	}
	held := map[string]string{}
	for _, group := range r.Report.Groups {
		if first, twice := held[group.Tree]; twice {
			out.fail("the report counts attempts %s and %s of tree %s as two groups", first, group.Attempt, group.Tree)
			continue
		}
		held[group.Tree] = group.Attempt
		c, ok := comparisons[group.Tree]
		if !ok || c.attempt.ID != group.Attempt {
			out.fail("the report holds group %s (attempt %s), which is not a compared group: %s", group.Tree, group.Attempt, census.why(group.Tree, group.Attempt))
			continue
		}
		switch {
		case group.Agreed && !c.agreed():
			out.fail("the report calls group %s agreeing, where it differs in %s", group.Tree, strings.Join(c.differences, ", "))
		case !group.Agreed && c.agreed():
			out.fail("the report calls group %s differing, where it agrees", group.Tree)
		}
		for _, what := range c.differences {
			i := slices.IndexFunc(group.Differences, func(d reportDifference) bool { return d.What == what })
			if i < 0 || group.Differences[i].Cause == "" {
				out.fail("the report gives no cause for the difference in %s of group %s", what, group.Tree)
				continue
			}
			d := group.Differences[i]
			out.summary = append(out.summary, fmt.Sprintf("group %s differs in %s: %s", group.Tree, what, d.Cause))
			if later, ok := comparisons[d.ClosedBy]; d.Tester && (!ok || !later.agreed() || !later.staging.StartedAt.After(c.staging.StartedAt)) {
				out.fail("the difference in %s of group %s is the bot's tester's, and no later shadow test agrees", what, group.Tree)
			}
		}
	}
	for _, tree := range slices.Sorted(maps.Keys(comparisons)) {
		if _, ok := held[tree]; !ok {
			out.fail("the report leaves out compared group %s (attempt %s)", tree, comparisons[tree].attempt.ID)
		}
	}
	for _, a := range census.open {
		if !slices.Contains(r.Report.OpenAttempts, a.ID) {
			out.fail("the report leaves out open attempt %s of the census", a.ID)
		}
	}
}

func checkShadowJudgment(r *buildShadowRecord, census shadowCensus, comparisons map[string]shadowComparison, compared bool, out *result) {
	j := r.Judgment
	if j == nil {
		out.unread("the merge-bot session's judgment on INFRA-7964 was not read (--judgment)")
		return
	}
	if j.Comment == "" {
		out.fail("no judgment of the merge-bot session is recorded on INFRA-7964")
		return
	}
	id, ok := judgmentCommentID(j.Comment)
	if !ok {
		out.fail("the judgment's comment %s is not a comment on %s", j.Comment, judgmentIssue)
		return
	}
	recorded := j.Recorded
	if recorded == nil {
		out.unread("comment %s was not read from Dispatch", id)
		return
	}
	unrecorded := "no judgment of the merge-bot session is recorded on INFRA-7964: comment " + id
	switch {
	case recorded.ID != id:
		out.fail("%s was answered by comment %s", unrecorded, recorded.ID)
		return
	case recorded.DeletedAt != nil:
		out.fail("%s was deleted", unrecorded)
		return
	case recorded.IssueKey == nil || *recorded.IssueKey != judgmentIssue:
		issue := "on no issue"
		if recorded.IssueKey != nil {
			issue = "on " + *recorded.IssueKey
		}
		out.fail("%s is %s", unrecorded, issue)
		return
	case recorded.Body != j.Text:
		out.fail("the judgment's text is not the text of comment %s on Dispatch", id)
		return
	case !compared || r.Report == nil:
		return
	}
	reported := map[string]string{}
	for _, group := range r.Report.Groups {
		if _, held := reported[group.Tree]; !held {
			reported[group.Tree] = group.Attempt
		}
	}
	named := map[string]string{}
	for _, group := range j.Groups {
		if slices.ContainsFunc(census.open, func(a trainAttempt) bool { return a.ID == group.Attempt }) {
			out.fail("the judgment counts open attempt %s (tree %s) as a compared group", group.Attempt, group.Tree)
		}
		if first, twice := named[group.Tree]; twice {
			out.fail("the judgment counts attempts %s and %s of tree %s as two groups", first, group.Attempt, group.Tree)
			continue
		}
		named[group.Tree] = group.Attempt
		attempt, held := reported[group.Tree]
		if !held {
			out.fail("the judgment names group %s, which the report does not hold", group.Tree)
		}
		c, ok := comparisons[group.Tree]
		switch {
		case held && group.Attempt != attempt:
			out.fail("the judgment names group %s by attempt %s, where the report holds attempt %s", group.Tree, group.Attempt, attempt)
		case !ok:
			continue
		case group.Attempt != c.attempt.ID || group.Staging != c.staging.ID:
			out.fail("the judgment names group %s by attempt %s and shadow staging %s, where its comparison is attempt %s against shadow staging %s", group.Tree, group.Attempt, group.Staging, c.attempt.ID, c.staging.ID)
		case !strings.Contains(recorded.Body, c.attempt.ID) || !strings.Contains(recorded.Body, c.staging.ID):
			out.fail("comment %s does not name attempt %s and shadow staging %s of group %s", id, c.attempt.ID, c.staging.ID, group.Tree)
		}
		if ok && group.Agreed && !c.agreed() {
			out.fail("the judgment calls group %s agreeing, where it differs in %s", group.Tree, strings.Join(c.differences, ", "))
		}
	}
	for _, tree := range slices.Sorted(maps.Keys(reported)) {
		if _, ok := named[tree]; !ok {
			out.fail("the judgment leaves out group %s, which the report holds", tree)
		}
	}
}

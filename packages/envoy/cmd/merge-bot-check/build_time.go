package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func buildTimeCommand() subcommand {
	command := newSubcommand("build-time", "Checks that a build-service group run takes at most 10 minutes at the 90th percentile over --days days from --from. It reconciles the launch and result records with GitHub ref activity and the build manager's audit log. The sample spans each first push through its accepted result, retries included.", collectBuildTime, checkBuildTime)
	command.flags = func(fs *flag.FlagSet, o *options) {
		buildManagerFlags(fs, o)
		jobPrefixFlag(fs, o, "the journal's build-service Job names")
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "branch prefix of the build tester, without refs/heads/")
		fs.StringVar(&o.from, "from", "", "the cutover's time in RFC 3339")
		fs.IntVar(&o.days, "days", 7, "number of days")
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		if _, err := time.Parse(time.RFC3339, o.from); err != nil {
			return errors.New("--from must be the cutover's time, RFC 3339")
		}
		if o.days < 1 || o.days > int((1<<63-1)/(24*time.Hour)) {
			return errors.New("--days must be positive")
		}
		if !validStagingPrefix(o.refPrefix) {
			return errors.New("--ref-prefix must name the build tester branch prefix, without refs/heads/, and end in /")
		}
		if err := requireBuildManager("build-time", o); err != nil {
			return err
		}
		return validateReplayArguments(fs, jobPrefixArgument(o))
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		if err := validateReplayArguments(fs,
			replayArgument{"from", validReplayTime(o.from, time.RFC3339), "be the cutover's time, RFC 3339"},
			replayArgument{"days", o.days > 0 && o.days <= int((1<<63-1)/(24*time.Hour)), "be a positive number of days within the supported duration"},
			replayArgument{"ref-prefix", validStagingPrefix(o.refPrefix), "name the build tester branch prefix, without refs/heads/, and end in /"},
			jobPrefixArgument(o),
		); err != nil {
			return err
		}
		return validateBuildManagerReplay(o, fs)
	}
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*buildTimeRecord)
		var from, days string
		if !r.From.IsZero() {
			from = r.From.UTC().Format(time.RFC3339Nano)
		}
		if r.Days != 0 {
			days = strconv.Itoa(r.Days)
		}
		if err := prepareBuildReplay(o, fs, map[string]*string{
			"repo": &r.Repo, "from": &from, "days": &days, "ref-prefix": &r.RefPrefix, "job-prefix": &r.JobPrefix,
			"cluster": &r.Cluster, "project": &r.Project, "namespace": &r.Namespace, "principal": &r.Principal,
		}); err != nil {
			return err
		}
		if r.From.IsZero() && from != "" {
			start, err := time.Parse(time.RFC3339, from)
			if err != nil {
				return fmt.Errorf("--from %q must be an RFC 3339 time", from)
			}
			r.From = start.UTC()
		}
		if r.Days == 0 && days != "" {
			r.Days = o.days
		}
		return nil
	}
	return command
}

const (
	groupRunLimit = 10 * time.Minute
)

type buildTimeRecord struct {
	Repo      string            `json:"repo"`
	From      time.Time         `json:"from"`
	Days      int               `json:"days"`
	Cluster   string            `json:"cluster"`
	Project   string            `json:"project"`
	Namespace string            `json:"namespace"`
	Principal string            `json:"principal"`
	RefPrefix string            `json:"ref_prefix"`
	JobPrefix string            `json:"job_prefix,omitempty"`
	Stagings  []json.RawMessage `json:"stagings"`
	Activity  []json.RawMessage `json:"activity"`
	PlanJobs  []json.RawMessage `json:"plan_jobs"`
	// ReadAt is when the collection began: a read before the window's end may miss its last runs.
	ReadAt time.Time `json:"read_at"`
}

type timeStaging struct {
	ID        string     `json:"id"`
	Tester    string     `json:"tester"`
	SHA       string     `json:"sha" strict:"optional"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Verdict   string     `json:"verdict"`
	Pushes    []timePush `json:"pushes"`
	// MainRuns are advanceMainBuild's runs of main after the staging landed: launches of the
	// journal under Dispatch's principal, and no group run.
	MainRuns []timeMainRun `json:"main_runs"`
}

type timePush struct {
	N          int          `json:"n"`
	Ref        string       `json:"ref"`
	Reason     string       `json:"reason" enum:"first|outside_cancel|runs_again|retry"`
	IntendedAt time.Time    `json:"intended_at"`
	SentAt     *time.Time   `json:"sent_at"`
	Build      *buildLaunch `json:"build,omitempty"`
}

type timeMainRun struct {
	Commit     string      `json:"commit"`
	IntendedAt time.Time   `json:"intended_at"`
	Build      buildLaunch `json:"build"`
}

type buildLaunch struct {
	Jobs   []timeJob   `json:"jobs"`
	Result *timeResult `json:"result"`
}

type timeJob struct {
	Name       string  `json:"name"`
	Run        string  `json:"run,omitempty"`
	ManagerUID *string `json:"manager_uid,omitempty"`
	Role       string  `json:"role" enum:"plan|part"`
	Part       int     `json:"part"`
	End        string  `json:"end" enum:"running|complete|lost"`
}

// namedByTheService says whether the launch's Job is one the build service names by its scheme:
// named matches the scheme under the week's Job prefix, and prefix is that prefix. A create the
// manager never answered names no Job; it is left out, and so is a Job named outside the scheme,
// which leaves the record unread.
func (job timeJob) namedByTheService(where string, named func(string) bool, prefix string, out *result) bool {
	if job.Name == "" && job.ManagerUID != nil && *job.ManagerUID == "" && job.Run != "" {
		return false
	}
	if !named(job.Name) || (job.Role == "plan") != planJobName.MatchString(job.Name) {
		out.unread("%s names Job %q, which is not named as the build service names its Jobs, %s", where, job.Name, buildJobScheme(prefix))
		return false
	}
	return true
}

// plan is the plan Job keyed as the audit log's create binds it: by name and manager UID, or by
// name alone in a recording that names no manager UIDs.
func (job timeJob) plan(where string, out *result) (dispatchBuildJob, bool) {
	plan := dispatchBuildJob{Name: job.Name, Run: job.Name}
	if job.ManagerUID != nil {
		plan.ManagerUID = *job.ManagerUID
		if plan.ManagerUID == "" {
			out.unread("plan Job %s of %s has no confirmed manager UID", job.Name, where)
			return plan, false
		}
		plan.Run += "/" + plan.ManagerUID
	}
	return plan, true
}

type timeResult struct {
	Outcome    string     `json:"outcome"`
	Reason     string     `json:"reason"`
	RecordedAt *time.Time `json:"recorded_at" strict:"optional"`
}

func timeStagingOf(s buildStaging) timeStaging {
	out := timeStaging{ID: s.ID, Tester: s.Tester, SHA: s.SHA, StartedAt: s.StartedAt, EndedAt: s.EndedAt,
		Verdict: s.Verdict, Pushes: make([]timePush, 0, len(s.Pushes))}
	for _, p := range s.Pushes {
		push := timePush{N: p.N, Ref: p.Ref, Reason: p.Reason, IntendedAt: p.IntendedAt, SentAt: p.SentAt}
		if p.Build != nil {
			launch := timeLaunchOf(*p.Build)
			push.Build = &launch
		}
		out.Pushes = append(out.Pushes, push)
	}
	if s.MainRuns != nil {
		out.MainRuns = make([]timeMainRun, 0, len(s.MainRuns))
	}
	for _, m := range s.MainRuns {
		run := timeMainRun{Commit: m.Commit}
		if m.IntendedAt != nil {
			run.IntendedAt = *m.IntendedAt
		}
		if m.Build != nil {
			run.Build = timeLaunchOf(*m.Build)
		}
		out.MainRuns = append(out.MainRuns, run)
	}
	return out
}

func timeLaunchOf(b buildService) buildLaunch {
	launch := buildLaunch{Jobs: make([]timeJob, 0, len(b.Jobs))}
	for _, job := range b.Jobs {
		uid := job.ManagerUID
		launch.Jobs = append(launch.Jobs, timeJob{Name: job.Name, Run: job.Run, ManagerUID: &uid,
			Role: job.Role, Part: job.Part, End: job.End})
	}
	if res := b.Result; res != nil {
		launch.Result = &timeResult{Outcome: res.Outcome, Reason: res.Reason, RecordedAt: res.RecordedAt}
	}
	return launch
}

func (r *buildTimeRecord) end() time.Time { return r.From.Add(time.Duration(r.Days) * 24 * time.Hour) }

func (p timePush) pushedAt(activity map[string]repoActivity) time.Time {
	if p.SentAt == nil {
		return time.Time{}
	}
	if a, ok := activity[strings.TrimPrefix(p.Ref, "refs/heads/")]; ok && a.Timestamp.Before(*p.SentAt) {
		return a.Timestamp
	}
	return *p.SentAt
}

type refPush struct {
	staging, commit string
	push            timePush
}

func (p refPush) ref() string { return strings.TrimPrefix(p.push.Ref, "refs/heads/") }

func (p refPush) made(a repoActivity) bool {
	switch a.ActivityType {
	case "branch_creation", "push", "force_push":
		return a.After == p.commit && !a.Timestamp.Before(p.push.IntendedAt.Truncate(time.Second)) &&
			!a.Timestamp.After(p.push.SentAt.Add(time.Second))
	default:
		return false
	}
}

func collectBuildTime(ctx context.Context, c *apiClient, o options, r *buildTimeRecord) error {
	from, _ := time.Parse(time.RFC3339, o.from)
	r.ReadAt = c.clock.Now().UTC()
	r.Repo, r.From, r.Days = o.repo, from.UTC(), o.days
	r.Cluster, r.Project, r.Namespace, r.Principal, r.RefPrefix, r.JobPrefix = o.cluster, o.project, o.namespace, o.principal, o.refPrefix, o.jobPrefix
	end := r.end()
	day := func(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }
	stagings := []json.RawMessage{}
	for d := day(r.From).AddDate(0, 0, -1); !d.After(day(end)); d = d.AddDate(0, 0, 1) {
		raw, err := c.dispatchDayRaw(ctx, "staging", r.Repo, d.Format(time.DateOnly))
		if err != nil {
			return err
		}
		source := "Dispatch staging for " + d.Format(time.DateOnly)
		read, g := readBuildStagings(source, raw)
		if len(g) != 0 {
			return fmt.Errorf("%s: %s %s", source, g[0].path, g[0].reason)
		}
		for _, staging := range read {
			row, err := json.Marshal(timeStagingOf(staging))
			if err != nil {
				return err
			}
			stagings = append(stagings, row)
		}
	}
	r.Stagings = stagings
	activity, err := c.readBuildActivitySince(ctx, r.Repo, r.From)
	if err != nil {
		return err
	}
	r.Activity = []json.RawMessage{}
	for _, raw := range activity.Rows {
		type activityPosition struct {
			Ref       string    `json:"ref"`
			Timestamp time.Time `json:"timestamp"`
		}
		a, g := decodeStrict[activityPosition](activity.Source, raw, false)
		if len(g) != 0 || a.Ref == "" || a.Timestamp.IsZero() {
			return fmt.Errorf("%s: a row names no readable ref or timestamp", activity.Source)
		}
		if strings.HasPrefix(strings.TrimPrefix(a.Ref, "refs/heads/"), r.RefPrefix) && within(a.Timestamp, r.From, end) {
			event, g := decodeStrict[repoActivity](activity.Source, raw, false)
			if len(g) != 0 {
				return fmt.Errorf("%s: activity for %s has an unread %s", activity.Source, a.Ref, g[0].path)
			}
			row, err := json.Marshal(event)
			if err != nil {
				return err
			}
			r.Activity = append(r.Activity, row)
		}
	}
	filter := strings.Join([]string{
		`resource.type="k8s_cluster"`,
		"resource.labels.cluster_name=" + strconv.Quote(r.Cluster),
		"protoPayload.methodName=" + strconv.Quote(auditJobCreate),
		"(protoPayload.resourceName=~" + strconv.Quote("^"+regexp.QuoteMeta(jobResource(r.Namespace, ""))+"[^/]+-plan(-[a-z0-9]{5})?$") + " OR " + truncatedCreates(r.Namespace, r.Principal) + ")",
		"timestamp>=" + strconv.Quote(r.From.Format(time.RFC3339)),
		"timestamp<" + strconv.Quote(end.Format(time.RFC3339)),
	}, "\n")
	entries, err := collectAuditEntries(ctx, r.Project, filter)
	if err != nil {
		return err
	}
	r.PlanJobs = entries
	return nil
}

type sampleKind int

const (
	sampleResult sampleKind = iota
	sampleNoResult
	sampleOpenOver
	sampleOpen
)

type buildSample struct {
	kind    sampleKind
	took    time.Duration
	staging string
}

func checkBuildTime(r *buildTimeRecord, _ options) result {
	var out result
	if r.From.IsZero() || r.Days < 1 || r.Days > int((1<<63-1)/(24*time.Hour)) || r.Namespace == "" || !validStagingPrefix(r.RefPrefix) || !repoName.MatchString(r.Repo) {
		out.unread("the record names no week, repository, ref prefix or namespace: from %s, %d days, namespace %q", r.From.Format(time.RFC3339), r.Days, r.Namespace)
		return out
	}
	// As writer, goal and verdict-time do: a window read before its end is not yet whole.
	switch end := r.end(); {
	case r.ReadAt.IsZero():
		out.unread("the record holds no time at which its reading began, so it may have read the window before its end %s", end.Format(time.RFC3339))
		return out
	case r.ReadAt.Before(end):
		out.unread("the reading began at %s, before the window's end %s", r.ReadAt.UTC().Format(time.RFC3339), end.Format(time.RFC3339))
		return out
	}
	for _, read := range []struct {
		missing bool
		source  string
	}{{r.Stagings == nil, "the bot's stagings"}, {r.Activity == nil, "GitHub's repository activity"}, {r.PlanJobs == nil, "the manager's audit log"}} {
		if read.missing {
			out.unread("the record holds no read of %s", read.source)
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	build := readTimeStagings(r.Stagings, r.RefPrefix, &out)
	if len(out.unknown) != 0 {
		return out
	}
	end := r.end()
	var pushes []refPush
	for _, s := range build {
		for _, p := range s.Pushes {
			if p.SentAt != nil {
				pushes = append(pushes, refPush{s.ID, s.SHA, p})
			}
		}
	}
	githubAt := r.bindActivity(pushes, end, &out)
	if len(out.unknown)+len(out.failures) != 0 {
		return out
	}
	var plans, inWeek []dispatchBuildJob
	planned := map[string]bool{}
	var names []string
	for _, s := range build {
		for _, p := range s.Pushes {
			for _, job := range p.Build.Jobs {
				names = append(names, job.Name)
			}
		}
		for _, run := range s.MainRuns {
			for _, job := range run.Build.Jobs {
				names = append(names, job.Name)
			}
		}
	}
	prefix, ok := buildJobPrefix(r.JobPrefix, names, &out)
	if !ok {
		return out
	}
	named := buildJobNamed(prefix)
	for _, s := range build {
		for _, p := range s.Pushes {
			at := p.pushedAt(githubAt)
			for _, job := range p.Build.Jobs {
				if !job.namedByTheService(fmt.Sprintf("push %d of staging %s", p.N, s.ID), named, prefix, &out) ||
					job.Role != "plan" || at.IsZero() || !at.Before(end) {
					continue
				}
				plan, ok := job.plan("staging "+s.ID, &out)
				if !ok {
					continue
				}
				plans = append(plans, plan)
				if within(at, r.From, end) {
					inWeek, planned[s.ID] = append(inWeek, plan), true
				}
			}
		}
		// advanceMainBuild's runs of main are launches under Dispatch's principal, and no group
		// run: their plan Jobs bind the audit log's creates and time nothing.
		for _, run := range s.MainRuns {
			where := fmt.Sprintf("the run of main at %s of staging %s", run.Commit, s.ID)
			for _, job := range run.Build.Jobs {
				if !job.namedByTheService(where, named, prefix, &out) || job.Role != "plan" {
					continue
				}
				if plan, ok := job.plan(where, &out); ok {
					plans = append(plans, plan)
				}
			}
		}
	}
	if len(out.unknown) != 0 {
		return out
	}
	r.checkPlanJobs(plans, inWeek, end, &out)
	if len(out.unknown)+len(out.failures) != 0 {
		return out
	}
	samples, listed := r.samples(build, githubAt, end)
	out.summary = append(out.summary, listed...)
	// A timed run of the build service has a plan Job, so a run the journal binds to none is
	// unread: without this, one staging's missing Job and audit row leave the run in the
	// percentile, and matching empty inventories read as a sound week.
	for _, sample := range samples {
		if !planned[sample.staging] {
			out.unread("the week's group run of staging %s names no plan Job of a launch pushed in the week, so it is bound to no Job the build service created", sample.staging)
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	judgeGroupRuns(samples, r.From, end, &out)
	return out
}

func readTimeStagings(rows []json.RawMessage, prefix string, out *result) []timeStaging {
	var build []timeStaging
	var ids []string
	for i, row := range rows {
		source := fmt.Sprintf("the bot's stagings[%d]", i)
		type header struct {
			ID     string `json:"id"`
			Tester string `json:"tester" strict:"optional"`
		}
		h, g := decodeStrict[header](source, row, false)
		if len(g) != 0 {
			g.report(out)
			continue
		}
		if h.ID == "" {
			out.unread("%s names no staging ID", source)
			continue
		}
		ids = append(ids, h.ID)
		switch h.Tester {
		case "build":
			s, g := decodeStrict[timeStaging](source, row, false)
			if len(g) != 0 {
				g.report(out)
				continue
			}
			s.validate(prefix, out)
			build = append(build, s)
		case "github":
		case "":
			out.unread("staging %s names no tester", h.ID)
		default:
			out.unread("staging %s names tester %q, neither github nor build", h.ID, h.Tester)
		}
	}
	if _, duplicates := uniqueBy("stagings", ids, func(id string) string { return id }); len(duplicates) > 0 {
		duplicates[:1].from("the bot's journal").report(out)
	}
	return build
}

func (s timeStaging) validate(prefix string, out *result) {
	if s.SHA == "" {
		out.unread("build-service staging %s names no commit", s.ID)
	}
	_, duplicates := uniqueBy("pushes", s.Pushes, func(p timePush) int { return p.N })
	duplicates.from("staging " + s.ID).report(out)
	for _, p := range s.Pushes {
		switch {
		case p.Build == nil:
			out.unread("push %d of build-service staging %s carries no build record", p.N, s.ID)
		case p.N < 1 || !strings.HasPrefix(strings.TrimPrefix(p.Ref, "refs/heads/"), prefix) || p.IntendedAt.IsZero():
			out.unread("push %d of staging %s names no valid launch number, build ref or intended time", p.N, s.ID)
		case p.SentAt != nil && p.SentAt.Before(p.IntendedAt):
			out.unread("push %d of staging %s was sent before its intended time", p.N, s.ID)
		default:
			if res := p.Build.Result; res != nil {
				switch {
				case res.Outcome != "passed" && res.Outcome != "failed" && res.Outcome != "none":
					out.unread("push %d of staging %s has a result of outcome %q, which is not passed, failed or none", p.N, s.ID, res.Outcome)
				case res.RecordedAt == nil || res.RecordedAt.IsZero():
					out.unread("push %d of staging %s has a %s result with no time", p.N, s.ID, res.Outcome)
				case p.SentAt != nil && res.RecordedAt.Before(*p.SentAt):
					out.unread("push %d of staging %s has a %s result recorded at %s, before its push at %s",
						p.N, s.ID, res.Outcome, res.RecordedAt.UTC().Format(time.RFC3339Nano), p.SentAt.UTC().Format(time.RFC3339Nano))
				}
			}
		}
	}
}

func (r *buildTimeRecord) bindActivity(pushes []refPush, end time.Time, out *result) map[string]repoActivity {
	byRef, repeated := uniqueBy("pushes", pushes, refPush.ref)
	repeated.from("the bot's journal").report(out)
	activity, g := listRows[repoActivity](listPages{Source: "GitHub's repository activity", Rows: r.Activity}, false)
	g.report(out)
	if len(out.unknown) != 0 {
		return nil
	}
	var matched []repoActivity
	seen, contradicted := map[int64]bool{}, map[string]bool{}
	for _, a := range activity {
		ref := strings.TrimPrefix(a.Ref, "refs/heads/")
		if a.Ref == "" || a.Timestamp.IsZero() || a.ID <= 0 || a.ActivityType == "" {
			out.unread("GitHub activity %d for %q names no valid activity ID, ref, type or time", a.ID, ref)
			continue
		}
		if !strings.HasPrefix(ref, r.RefPrefix) || !within(a.Timestamp, r.From, end) || a.ActivityType == "branch_deletion" {
			continue
		}
		p, found := byRef[ref]
		switch {
		case seen[a.ID]:
			out.fail("GitHub's activity repeats activity %d at %s", a.ID, ref)
		case !found:
			out.fail("GitHub's activity shows %s pushed at %s (activity %d), and no launch in the journal pushed it", ref, a.Timestamp.UTC().Format(time.RFC3339), a.ID)
		case !p.made(a):
			out.fail("GitHub's activity shows %s pushed with commit %s at %s (activity %d), not as launch %d of staging %s pushed it: commit %s, between %s and %s",
				ref, a.After, a.Timestamp.UTC().Format(time.RFC3339), a.ID, p.push.N, p.staging, p.commit,
				p.push.IntendedAt.UTC().Format(time.RFC3339Nano), p.push.SentAt.UTC().Format(time.RFC3339Nano))
		default:
			matched = append(matched, a)
			seen[a.ID] = true
			continue
		}
		seen[a.ID] = true
		contradicted[ref] = true
	}
	if len(out.unknown) != 0 {
		return nil
	}
	counts := map[string]int{}
	for _, a := range matched {
		counts[strings.TrimPrefix(a.Ref, "refs/heads/")]++
	}
	var subjects []refPush
	for _, p := range pushes {
		ref := p.ref()
		if !contradicted[ref] && (counts[ref] > 0 || within(*p.push.SentAt, r.From, end)) {
			subjects = append(subjects, p)
		}
	}
	bound, binding := bindOne("pushes", subjects, refPush.ref, matched, func(a repoActivity) string {
		return strings.TrimPrefix(a.Ref, "refs/heads/")
	})
	for _, gap := range binding {
		if counts[gap.scope] > 1 {
			out.fail("GitHub's activity has %d pushes that match one journal launch at %s", counts[gap.scope], gap.scope)
		} else {
			gaps{gap}.from("GitHub's repository activity").report(out)
		}
	}
	for _, p := range subjects {
		if a, ok := bound[p.ref()]; ok && a.Timestamp.After(*p.push.SentAt) {
			out.unread("GitHub activity %d for %s is within one second after the journal's sent_at, so the push time is ambiguous", a.ID, p.ref())
		}
	}
	return bound
}

func (r *buildTimeRecord) checkPlanJobs(plans, inWeek []dispatchBuildJob, end time.Time, out *result) {
	byKey, repeated := uniqueBy("plan Jobs", plans, func(p dispatchBuildJob) string { return p.Run })
	repeated.from("the bot's journal").report(out)
	entries, g := readAuditEntries("the manager's audit log", r.PlanJobs)
	g.report(out)
	if len(g)+len(repeated) > 0 {
		return
	}
	byName := map[string][]dispatchBuildJob{}
	for _, p := range plans {
		byName[p.Name] = append(byName[p.Name], p)
	}
	for _, p := range plans {
		if p.ManagerUID == "" && len(byName[p.Name]) > 1 {
			out.unread("the journal repeats plan Job name %s without a manager UID for each instance", p.Name)
			return
		}
	}
	var created []auditCreate
	var unattributed []auditEntry
	principals := map[string]bool{}
	for _, e := range entries {
		if e.Method != auditJobCreate || !e.succeeded() || auditNamespace(e.Resource) != r.Namespace ||
			!e.Timestamp.IsZero() && !within(e.Timestamp, r.From, end) {
			continue
		}
		a := e.create(r.Namespace)
		if a.Name == "" && e.Labels[auditTruncatedLabel] == "true" {
			unattributed = append(unattributed, e)
			continue
		}
		if !planJobName.MatchString(a.Name) {
			continue
		}
		created = append(created, a)
		_, exact := byKey[a.Name+"/"+a.UID]
		_, legacy := byKey[a.Name]
		if (exact || legacy) && a.Principal != "" && a.UID != "" {
			principals[a.Principal] = true
		}
	}
	dispatch := r.Principal
	if dispatch == "" && len(principals) == 1 {
		for principal := range principals {
			dispatch = principal
		}
	}
	if dispatch == "" && len(created) != 0 {
		out.unread("the audit log shows %d plan Jobs and the journal does not identify a single creator, so Dispatch's principal is unread", len(created))
		return
	}
	read := auditReads{}
	missing := map[string]bool{}
	for _, e := range unattributed {
		if e.Principal == dispatch || e.Principal == "" {
			out.unread("%s", e.unattributedCreate())
			return
		}
	}
	for _, a := range created {
		if a.Principal != dispatch && a.Principal != "" {
			continue
		}
		if a.At.IsZero() || a.UID == "" || a.Principal == "" {
			out.unread("the audit log's create of plan Job %s names no time, Job UID or principal", a.Name)
			missing[a.Name] = true
			continue
		}
		read.Creates = append(read.Creates, a)
	}
	if len(created) == 0 && len(inWeek) != 0 {
		out.unread("the audit log shows no plan Job created in the week, and the journal records %d plan Jobs of launches pushed in it", len(inWeek))
		return
	}
	inJournal := map[jobIdentity]bool{}
	needed := map[string]bool{}
	for _, p := range inWeek {
		needed[p.Run] = true
	}
	bound, binding := bindAudit("plan Jobs", plans, read)
	for _, a := range bound {
		inJournal[jobIdentity{a.Name, a.UID}] = true
	}
	unmatched := map[string]bool{}
	for _, a := range read.Creates {
		if inJournal[jobIdentity{a.Name, a.UID}] {
			continue
		}
		p, exact := byKey[a.Name+"/"+a.UID]
		if !exact {
			p, exact = byKey[a.Name]
		}
		switch candidates := byName[a.Name]; {
		case exact:
			needed[p.Run] = true
		case len(candidates) == 0:
			out.fail("the audit log shows Dispatch's principal %s creating plan Job %s at %s, and no launch in the journal sent it", dispatch, a.Name, a.At.UTC().Format(time.RFC3339))
		default:
			out.fail("the audit log shows Dispatch's principal %s creating plan Job %s with Job UID %s, and no launch in the journal sent it with that UID", dispatch, a.Name, a.UID)
			if len(candidates) == 1 && len(binding.reaching(candidates[0].Run)) > 0 {
				unmatched[candidates[0].Run] = true
			}
		}
	}
	for _, p := range plans {
		if needed[p.Run] && !missing[p.Name] && !unmatched[p.Run] {
			binding.about(p.Run).from("the manager's audit log").report(out)
		}
	}
}

func (r *buildTimeRecord) samples(build []timeStaging, githubAt map[string]repoActivity, end time.Time) ([]buildSample, []string) {
	var samples []buildSample
	var listed []string
	for _, s := range build {
		var first time.Time
		var last *timePush
		for i, p := range s.Pushes {
			at := p.pushedAt(githubAt)
			switch {
			case at.IsZero():
				if within(p.IntendedAt, r.From, end) {
					listed = append(listed, fmt.Sprintf("launch %d of staging %s never pushed (intended at %s); it is out of the samples",
						p.N, s.ID, p.IntendedAt.UTC().Format(time.RFC3339)))
				}
			case at.Before(end):
				if first.IsZero() || at.Before(first) {
					first = at
				}
				if last == nil || p.N > last.N {
					last = &s.Pushes[i]
				}
			}
		}
		if last == nil || !within(first, r.From, end) {
			continue
		}
		sample := buildSample{kind: sampleOpen, took: end.Sub(first), staging: s.ID}
		res := last.Build.Result
		switch {
		case res != nil && (res.Outcome == "passed" || res.Outcome == "failed"):
			if !res.RecordedAt.After(end) {
				sample.kind, sample.took = sampleResult, res.RecordedAt.Sub(first)
			}
		case s.EndedAt != nil && !s.EndedAt.After(end):
			sample.kind = sampleNoResult
		}
		if sample.kind == sampleOpen && sample.took >= groupRunLimit {
			sample.kind = sampleOpenOver
		}
		samples = append(samples, sample)
	}
	return samples, listed
}

func judgeGroupRuns(samples []buildSample, from, end time.Time, out *result) {
	n := len(samples)
	if n == 0 {
		out.unread("the week holds no full run: no build-service staging pushed between %s and %s", from.Format(time.RFC3339), end.Format(time.RFC3339))
		return
	}
	need := (9*n + 9) / 10
	var results []time.Duration
	counts := map[sampleKind]int{}
	fast := 0
	for _, s := range samples {
		counts[s.kind]++
		if s.kind == sampleResult {
			results = append(results, s.took)
			if s.took <= groupRunLimit {
				fast++
			}
		}
	}
	slices.Sort(results)
	out.summary = append(out.summary, fmt.Sprintf("%d group runs from %s to %s: %d ended at a result (%d in at most 10 minutes), %d ended with no result, %d ran over 10 minutes with no end at the week's end, %d had run under 10 minutes then",
		n, from.Format(time.RFC3339), end.Format(time.RFC3339), len(results), fast, counts[sampleNoResult], counts[sampleOpenOver], counts[sampleOpen]))
	is := "is"
	if counts[sampleOpen] > 0 {
		is = "is at most"
	}
	switch {
	case fast >= need:
		out.summary = append(out.summary, fmt.Sprintf("the 90th percentile of the week's %d group runs %s %s, at most 10 minutes", n, is, results[need-1]))
	case fast+counts[sampleOpen] >= need:
		out.unread("runs open under 10 minutes at the week's end could move the 90th percentile across 10 minutes (runs %d, at most 10 minutes %d, open %d, needed %d)",
			n, fast, counts[sampleOpen], need)
	case counts[sampleOpen] > 0:
		out.fail("the 90th percentile of the week's %d group runs is over 10 minutes: at most %d of them took 10 minutes or less, and %d must", n, fast+counts[sampleOpen], need)
	case need <= len(results):
		out.fail("the 90th percentile of the week's %d group runs is %s, over 10 minutes", n, results[need-1])
	default:
		out.fail("the 90th percentile of the week's %d group runs is a run that ended with no result or ran over 10 minutes open, over 10 minutes", n)
	}
}

func (c *apiClient) readBuildActivitySince(ctx context.Context, repo string, since time.Time) (listPages, error) {
	source := "GitHub " + repo + " activity"
	var cutoffErr error
	covered := false
	read, err := c.readListPages(ctx, listRead{source: source, stopAfterPage: func(rows []json.RawMessage) bool {
		if len(rows) == 0 {
			return false
		}
		type activityTime struct {
			Timestamp time.Time `json:"timestamp"`
		}
		tail, g := decodeStrict[activityTime](source, rows[len(rows)-1], false)
		if len(g) != 0 {
			cutoffErr = fmt.Errorf("%s: the last row on a page has no readable timestamp", source)
			return true
		}
		covered = !tail.Timestamp.IsZero() && tail.Timestamp.Before(since)
		return covered
	}}, "/repos/"+repo+"/activity")
	if err != nil {
		return listPages{}, err
	}
	if cutoffErr != nil {
		return listPages{}, cutoffErr
	}
	if !covered {
		return listPages{}, fmt.Errorf("%s ends before %s", source, since.Format(time.RFC3339))
	}
	return read, nil
}

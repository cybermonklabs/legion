package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func buildTimeCommand() subcommand {
	command := newSubcommand("build-time", "Checks that a build-service group run takes at most 10 minutes at the 90th percentile over --days days from --from. It reconciles the launch and result records with GitHub ref activity and the build manager's audit log. The sample spans each first push through its accepted result, retries included.", collectBuildTime, checkBuildTime)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.from, "from", "", "the cutover's time in RFC 3339")
		fs.IntVar(&o.days, "days", 7, "number of days")
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if _, err := time.Parse(time.RFC3339, o.from); err != nil {
			return errors.New("--from must be the cutover's time, RFC 3339")
		}
		if o.days < 1 {
			return errors.New("--days must be positive")
		}
		return buildManagerEnvironment("build-time", o)
	}
	return command
}

const (
	buildRefPrefix = "automation/merge-bot-build/"
	groupRunLimit  = 10 * time.Minute
)

type buildTimeRecord struct {
	Repo      string         `json:"repo"`
	From      time.Time      `json:"from"`
	Days      int            `json:"days"`
	Cluster   string         `json:"cluster"`
	Project   string         `json:"project"`
	Namespace string         `json:"namespace"`
	Stagings  []timeStaging  `json:"stagings"`
	Activity  []repoActivity `json:"activity"`
	PlanJobs  []auditEntry   `json:"plan_jobs"`
}

type timeStaging struct {
	ID        string     `json:"id"`
	Tester    string     `json:"tester"`
	SHA       string     `json:"sha"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Verdict   string     `json:"verdict"`
	Pushes    []timePush `json:"pushes"`
}

type timePush struct {
	N          int          `json:"n"`
	Ref        string       `json:"ref"`
	Reason     string       `json:"reason"`
	IntendedAt time.Time    `json:"intended_at"`
	SentAt     *time.Time   `json:"sent_at"`
	Build      *buildLaunch `json:"build,omitempty"`
}

type buildLaunch struct {
	Jobs   []timeJob   `json:"jobs"`
	Result *timeResult `json:"result"`
}

type timeJob struct {
	Name string `json:"name"`
	Role string `json:"role"`
	Part int    `json:"part"`
	End  string `json:"end"`
}

type timeResult struct {
	Outcome    string     `json:"outcome"`
	Reason     string     `json:"reason"`
	RecordedAt *time.Time `json:"recorded_at"`
}

func (r *buildTimeRecord) end() time.Time { return r.From.Add(time.Duration(r.Days) * 24 * time.Hour) }

func (p timePush) pushedBy(end time.Time) bool {
	return p.Build != nil && p.SentAt != nil && p.SentAt.Before(end)
}

type refPush struct {
	staging, commit string
	push            timePush
}

func (p refPush) made(a repoActivity) bool {
	return a.After == p.commit && !a.Timestamp.Before(p.push.IntendedAt.Truncate(time.Second)) && !a.Timestamp.After(*p.push.SentAt)
}

func collectBuildTime(ctx context.Context, c *apiClient, o options, r *buildTimeRecord) error {
	from, _ := time.Parse(time.RFC3339, o.from)
	r.Repo, r.From, r.Days = o.repo, from.UTC(), o.days
	r.Cluster, r.Project, r.Namespace = o.cluster, o.project, o.namespace
	end := r.end()
	day := func(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }
	stagings := []timeStaging{}
	for d := day(r.From).AddDate(0, 0, -1); !d.After(day(end)); d = d.AddDate(0, 0, 1) {
		list, err := dispatchList[timeStaging](ctx, c, "merge-bot/staging", url.Values{"repo": {r.Repo}, "day": {d.Format(time.DateOnly)}}, "stagings")
		if err != nil {
			return err
		}
		stagings = append(stagings, list...)
	}
	r.Stagings = stagings
	activity, err := c.activitySince(ctx, r.Repo, r.From)
	if err != nil {
		return err
	}
	r.Activity = []repoActivity{}
	for _, a := range activity {
		if strings.HasPrefix(strings.TrimPrefix(a.Ref, "refs/heads/"), buildRefPrefix) && within(a.Timestamp, r.From, end) {
			r.Activity = append(r.Activity, a)
		}
	}
	filter := strings.Join([]string{
		`resource.type="k8s_cluster"`,
		"resource.labels.cluster_name=" + strconv.Quote(r.Cluster),
		"protoPayload.methodName=" + strconv.Quote(jobCreate),
		"(protoPayload.resourceName=~" + strconv.Quote("^"+regexp.QuoteMeta(jobResource(r.Namespace, ""))+"[^/]+-plan(-[a-z0-9]{5})?$") + " OR " + truncatedCreates(r.Namespace) + ")",
		"timestamp>=" + strconv.Quote(r.From.Format(time.RFC3339)),
		"timestamp<" + strconv.Quote(end.Format(time.RFC3339)),
	}, "\n")
	entries, err := readAuditLog(ctx, r.Project, filter)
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
	kind sampleKind
	took time.Duration
}

func checkBuildTime(r *buildTimeRecord, _ options) result {
	var out result
	if r.From.IsZero() || r.Days < 1 || r.Namespace == "" {
		out.unread("the record names no week and namespace: from %s, %d days, namespace %q", r.From.Format(time.RFC3339), r.Days, r.Namespace)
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
	end := r.end()
	var build []timeStaging
	for _, s := range r.Stagings {
		switch s.Tester {
		case "build":
			build = append(build, s)
		case "github":
		case "":
			out.unread("staging %s names no tester", s.ID)
		default:
			out.unread("staging %s names tester %q, neither github nor build", s.ID, s.Tester)
		}
	}
	pushedRefs, sent, planned := map[string][]refPush{}, map[string]bool{}, 0
	for _, s := range build {
		if s.SHA == "" {
			out.unread("build-service staging %s names no commit", s.ID)
		}
		for _, p := range s.Pushes {
			if p.Build == nil {
				out.unread("push %d of build-service staging %s carries no build record", p.N, s.ID)
				continue
			}
			if p.SentAt != nil {
				ref := strings.TrimPrefix(p.Ref, "refs/heads/")
				pushedRefs[ref] = append(pushedRefs[ref], refPush{s.ID, s.SHA, p})
			}
			for _, job := range p.Build.Jobs {
				if !buildJobName.MatchString(job.Name) {
					out.unread("push %d of staging %s names Job %q, which is not named as the build service names its Jobs, %s", p.N, s.ID, job.Name, buildJobScheme)
				}
				sent[job.Name] = true
				if planJobName.MatchString(job.Name) && p.pushedBy(end) && within(*p.SentAt, r.From, end) {
					planned++
				}
			}
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	githubAt := map[string]time.Time{}
	for _, a := range r.Activity {
		ref := strings.TrimPrefix(a.Ref, "refs/heads/")
		if !strings.HasPrefix(ref, buildRefPrefix) || !within(a.Timestamp, r.From, end) || a.ActivityType == "branch_deletion" {
			continue
		}
		launches := pushedRefs[ref]
		switch {
		case len(launches) == 0:
			out.fail("GitHub's activity shows %s pushed at %s (activity %d), and no launch in the journal pushed it", ref, a.Timestamp.UTC().Format(time.RFC3339), a.ID)
		case !slices.ContainsFunc(launches, func(p refPush) bool { return p.made(a) }):
			p := launches[0]
			out.fail("GitHub's activity shows %s pushed with commit %s at %s (activity %d), not as launch %d of staging %s pushed it: commit %s, between %s and %s",
				ref, a.After, a.Timestamp.UTC().Format(time.RFC3339), a.ID, p.push.N, p.staging, p.commit,
				p.push.IntendedAt.UTC().Format(time.RFC3339Nano), p.push.SentAt.UTC().Format(time.RFC3339Nano))
		default:
			if at, ok := githubAt[ref]; !ok || a.Timestamp.Before(at) {
				githubAt[ref] = a.Timestamp
			}
		}
	}
	r.checkPlanJobs(sent, planned, end, &out)
	samples, listed := r.samples(build, githubAt, end, &out)
	out.summary = append(out.summary, listed...)
	if len(out.unknown) > 0 {
		return out
	}
	judgeGroupRuns(samples, r.From, end, &out)
	return out
}

func (r *buildTimeRecord) checkPlanJobs(sent map[string]bool, planned int, end time.Time, out *result) {
	prefix := jobResource(r.Namespace, "")
	var dispatch []string
	var created []auditEntry
	var entries []auditEntry
	if !out.judged(func() { entries = jobRows(r.PlanJobs, r.Namespace, out) }) {
		return
	}
	for _, e := range entries {
		job, ok := strings.CutPrefix(e.Resource, prefix)
		if e.Method != jobCreate || !ok || !planJobName.MatchString(job) || !e.succeeded() {
			continue
		}
		if sent[job] && !slices.Contains(dispatch, e.Principal) {
			dispatch = append(dispatch, e.Principal)
		}
		if within(e.Timestamp, r.From, end) {
			created = append(created, e)
		}
	}
	switch {
	case len(created) == 0 && planned == 0:
		return
	case len(created) == 0:
		out.unread("the audit log shows no plan Job created in the week, and the journal records %d plan Jobs of launches pushed in it", planned)
		return
	case len(dispatch) == 0:
		out.unread("the audit log shows %d plan Jobs created in the week and no create of a Job the journal names, so Dispatch's principal is unread", len(created))
		return
	case len(dispatch) > 1:
		out.unread("the Jobs the journal names were created by %s, so Dispatch's principal is unread", strings.Join(dispatch, " and "))
		return
	}
	for _, e := range created {
		if job := strings.TrimPrefix(e.Resource, prefix); e.Principal == dispatch[0] && !sent[job] {
			out.fail("the audit log shows Dispatch's principal %s creating plan Job %s at %s, and no launch in the journal sent it", dispatch[0], job, e.Timestamp.UTC().Format(time.RFC3339))
		}
	}
}

func (r *buildTimeRecord) samples(build []timeStaging, githubAt map[string]time.Time, end time.Time, out *result) ([]buildSample, []string) {
	var samples []buildSample
	var listed []string
	for _, s := range build {
		var first time.Time
		var last *timePush
		for i, p := range s.Pushes {
			switch {
			case p.Build == nil:
			case p.SentAt == nil:
				if within(p.IntendedAt, r.From, end) {
					listed = append(listed, fmt.Sprintf("launch %d of staging %s never pushed (intended at %s); it is out of the samples",
						p.N, s.ID, p.IntendedAt.UTC().Format(time.RFC3339)))
				}
			case p.pushedBy(end):
				if res := p.Build.Result; res != nil && res.RecordedAt != nil && res.RecordedAt.Before(*p.SentAt) {
					out.unread("push %d of staging %s has a %s result recorded at %s, before its push at %s",
						p.N, s.ID, res.Outcome, res.RecordedAt.UTC().Format(time.RFC3339Nano), p.SentAt.UTC().Format(time.RFC3339Nano))
				}
				at := *p.SentAt
				if pushed, ok := githubAt[strings.TrimPrefix(p.Ref, "refs/heads/")]; ok && pushed.Before(at) {
					at = pushed
				}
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
		sample := buildSample{kind: sampleOpen, took: end.Sub(first)}
		res := last.Build.Result
		switch {
		case res != nil && (res.Outcome == "passed" || res.Outcome == "failed"):
			if res.RecordedAt == nil {
				out.unread("push %d of staging %s has a %s result with no time", last.N, s.ID, res.Outcome)
				continue
			}
			if res.RecordedAt.Before(*last.SentAt) {
				continue
			}
			if !res.RecordedAt.After(end) {
				sample.kind, sample.took = sampleResult, res.RecordedAt.Sub(first)
			}
		case res != nil && res.Outcome != "none":
			out.unread("push %d of staging %s has a result of outcome %q, which is not passed, failed or none", last.N, s.ID, res.Outcome)
			continue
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

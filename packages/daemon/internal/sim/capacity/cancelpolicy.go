package capacity

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The acts a cancellation policy knows beside the three whose job's log names the runs they
// cancel (raw.CancelActs): GitHub's own cancel of a run a newer run of its concurrency group
// replaces, and Dispatch's merge-group webhook canceller (cybermonklabs/legion#7310).
const (
	ActConcurrency = "github_concurrency"
	ActWebhook     = "dispatch_webhook_canceller"
)

// CancelActDefinition is what a cancellation policy says of an act whatever the record holds: what
// triggers it, who makes it, where its request time comes from, what its effective stop is, where
// its API calls come from, and when a stopped job's runner is released.
type CancelActDefinition struct {
	Name                string
	Trigger             string
	Actor               string
	RequestTimeSource   string
	EffectiveStopSource string
	APICallSource       string
	Release             string
}

const (
	scriptActRequestTime = "the start of the actor job's step that made the act, the step whose recorded interval holds the log line naming the target: " +
		"the earlier end of the interval, so the delay to the stop is the longer, an upper bound and no measured request"
	startedActRequestTime = "the force-cancel call's own time where the trace manifest holds the cancel-started job's source_job trace: the collected " +
		"started_at of the job its inventory_job_id names plus the call's offset_ns; else, for an unbounded trace, a binding that names no job or no trace, " +
		scriptActRequestTime
	effectiveStop   = "the target job's recorded completed_at, for a job that ran (a runner named, steps listed) and concluded cancelled; a job cancelled while queued gives none"
	scriptActCalls  = "the actor job's own trace (task cr-requests); the policy's attempts keep each call its log shows, accepted, refused or unanswered, a 409 among them"
	concurrencyNote = "GitHub cancels the run itself: no call of an installation's"
)

var cancelActDefinitions = map[string]CancelActDefinition{
	raw.StartedAct.Name: {Name: raw.StartedAct.Name,
		Trigger: "a merge_group run's first attempt starts: its cancel-started job force-cancels the unfinished runs of the groups of the same pull request the queue replaced (merge-group-cancels.sh)",
		Actor:   raw.StartedAct.Workflow + "#" + raw.StartedAct.Job, RequestTimeSource: startedActRequestTime, EffectiveStopSource: effectiveStop, APICallSource: scriptActCalls,
		Release: ReleaseAtEffectiveEnd},
	raw.RemovalAct.Name: {Name: raw.RemovalAct.Name,
		Trigger: "the merge queue deletes a group's branch (delete): the cancel-removed-group job force-cancels that group's unfinished ci.yaml run",
		Actor:   raw.RemovalAct.Workflow + "#" + raw.RemovalAct.Job, RequestTimeSource: scriptActRequestTime, EffectiveStopSource: effectiveStop, APICallSource: scriptActCalls,
		Release: ReleaseAtEffectiveEnd},
	raw.DequeuedAct.Name: {Name: raw.DequeuedAct.Name,
		Trigger: "a pull request leaves the merge queue (pull_request_target dequeued): the cancel-dequeued job force-cancels its group's unfinished ci.yaml merge-group run, " +
			"until commit 2f88cf67c0 (#6266) deleted the workflow on 2026-11-29",
		Actor: raw.DequeuedAct.Workflow + "#" + raw.DequeuedAct.Job, RequestTimeSource: scriptActRequestTime, EffectiveStopSource: effectiveStop, APICallSource: scriptActCalls,
		Release: ReleaseAtEffectiveEnd},
	ActConcurrency: {Name: ActConcurrency,
		Trigger: "a newer run is created in a run's or job's concurrency group: GitHub cancels the group's pending run, and its run in progress where cancel-in-progress is true",
		Actor:   "GitHub Actions' concurrency groups", RequestTimeSource: "the newer run's created_at",
		EffectiveStopSource: effectiveStop, APICallSource: concurrencyNote, Release: ReleaseAtEffectiveEnd},
	ActWebhook: {Name: ActWebhook,
		Trigger: "GitHub's merge_group webhook reaches Dispatch: checks_requested for a group that replaces another, destroyed for a removed group",
		Actor:   "Dispatch's merge-group webhook canceller (cybermonklabs/legion#7310), App installation 177587268",
		RequestTimeSource: "its own per-call records, a caller of the background manifest (API-contract v18); with no such caller, unknown, " +
			"and the replay cancels by the fallback act's measured timing, since the canceller keeps CI's acts as the fallback",
		EffectiveStopSource: effectiveStop,
		APICallSource: "the per-event bound of cybermonklabs/legion#7310, whether or not the background manifest holds the canceller's caller, since " +
			WebhookCallsBasis + "; those records stay that caller's recorded-load observations",
		Release: ReleaseAtEffectiveEnd},
}

// CancelActDefinitionOf is the definition of the act named name.
func CancelActDefinitionOf(name string) (CancelActDefinition, bool) {
	d, known := cancelActDefinitions[name]
	return d, known
}

// ScriptCancelAct is the act a workflow's job makes, by the workflow's path and the job's key
// (raw.CancelActs): a step that calls GitHub's cancel or force-cancel of a run in any other job is
// an act this build does not know, and is refused.
func ScriptCancelAct(workflow, job string) (CancelActDefinition, error) {
	for _, act := range raw.CancelActs {
		if act.Workflow == workflow && act.Job == job {
			return cancelActDefinitions[act.Name], nil
		}
	}
	return CancelActDefinition{}, fmt.Errorf("%s#%s cancels runs by no act a cancellation policy knows", workflow, job)
}

// webhookBound is cybermonklabs/legion#7310's per-event bound of the webhook canceller's calls,
// from its stand-in over every case of the shared table: its R6 "Shared table, most attempts" at
// head 4796bf3ccf720c8cc9752508be091a05473c513b, read with `gh api repos/cybermonklabs/legion/pulls/7310`
// on 2026-12-07. It states no count of content-creating calls, so that count is unknown.
var webhookBound = CallBound{
	PerEvent: []EventBound{
		{AppJWTCalls: 3, Calls: 12, CoreCalls: 9, Event: "merge_group destroyed"},
		{AppJWTCalls: 3, Calls: 16, CoreCalls: 13, Event: "merge_group checks_requested"},
	},
	Source: "cybermonklabs/legion#7310 at 4796bf3ccf720c8cc9752508be091a05473c513b, R6 \"calls per event\": the shared table's most attempts of one event, " +
		"read 2026-12-07; it states no count of content-creating calls",
}

// WebhookCallsBasis is why the webhook canceller's calls are a per-event bound, marked bounded,
// whether or not the background manifest holds its caller: the per-call records do not say which
// calls one cancel made.
const WebhookCallsBasis = "v9 per-call records carry no per-cancel grouping"

// The states of a policy's parts.
const (
	TimingMeasured = "measured"
	TimingUnknown  = "unknown"

	CallsTraced  = "traced"
	CallsBounded = "bounded"
	CallsNone    = "none"

	JoinJoined    = "joined"
	JoinAmbiguous = "ambiguous"
	JoinUnjoined  = "unjoined"

	AttemptAccepted      = "accepted"
	AttemptRefused       = "refused"
	AttemptUnanswered    = "unanswered"
	AttemptNoCall        = "no_call"
	AttemptContradictory = "contradictory"
)

// The reasons a cancelled job of a joined run gives no delay.
const (
	reasonQueued        = "cancelled while queued: no runner and no steps, so it took no slot and gives no delay"
	reasonNoStop        = "no recorded completed_at"
	reasonBeforeRequest = "stopped before the act's request, so the act did not stop it"
)

// CancellationPolicy is the cancellation policy of a workload: each act with its definition, its
// measured request-to-stop delays and its calls (Acts); each act present at each workload revision
// (Revisions); each call an actor's log shows on each target, accepted, refused or unanswered
// (Attempts); and each cancelled run with the acts the record's direct evidence joins to it
// (Targets). RecordFrom and RecordEnd are the span of the capacity input the delays were measured
// in. Decisions, accepted calls, refusals and stops are kept apart: an accepted call proves no
// stop, a refused one (a 409 among them) is a call and no stop, and a run two acts' evidence names
// is joined to neither. CancellerCaller is the background manifest's caller whose per-call records
// give the webhook canceller's request times (`--canceller-caller`), null where none was named;
// the trace digests are those of the trace manifest and its bindings file the started act's call
// times were read from (`--traces`, `--trace-bindings`), null where none was read.
type CancellationPolicy struct {
	Acts                []CancelActPolicy `json:"acts"`
	Attempts            []CancelAttempt   `json:"attempts"`
	BackgroundDigest    *string           `json:"background_digest"`
	CancellerCaller     *string           `json:"canceller_caller"`
	CapacityInputDigest string            `json:"capacity_input_digest"`
	Incomplete          []PolicyGap       `json:"incomplete"`
	ProducerRevision    string            `json:"producer_revision"`
	RecordEnd           time.Time         `json:"record_end"`
	RecordFrom          time.Time         `json:"record_from"`
	Revisions           []RevisionActs    `json:"revisions"`
	SchemaVersion       int               `json:"schema_version"`
	Status              string            `json:"status"`
	Targets             []CancelTarget    `json:"targets"`
	TraceBindingsDigest *string           `json:"trace_bindings_digest"`
	TraceManifestDigest *string           `json:"trace_manifest_digest"`
	Workload            string            `json:"workload"`
	WorkloadRevisions   []string          `json:"workload_revisions"`
}

// PolicyInputs is what a cancellation policy reads beside the capacity input: the background
// manifest with its digest (nil where none was given), the caller of it whose per-call records
// give the webhook canceller's request times ("" for none), and the trace set the started act's
// call times come from (nil for none).
type PolicyInputs struct {
	Background       *BackgroundManifest
	BackgroundDigest *string
	CancellerCaller  string
	Traces           *TraceSet
}

// CancelActPolicy is one act: its definition, its delays, measured where it has one observation or
// more and else unknown, its calls, and the release of a stopped job's slot at its effective end.
type CancelActPolicy struct {
	Act                 string            `json:"act"`
	Actor               string            `json:"actor"`
	APICalls            CancelCalls       `json:"api_calls"`
	EffectiveStopSource string            `json:"effective_stop_source"`
	Observations        []StopObservation `json:"observations"`
	Release             string            `json:"release"`
	RequestTimeSource   string            `json:"request_time_source"`
	Timing              string            `json:"timing"`
	Trigger             string            `json:"trigger"`
}

// CancelCalls is where an act's API calls come from: traced (its actor job's own trace), bounded
// (a per-event bound, which is no record of calls) or none.
type CancelCalls struct {
	Bound  *CallBound `json:"bound"`
	Source string     `json:"source"`
	Status string     `json:"status"`
}

// CallBound is a per-event bound of an act's calls, with its source; ContentCount is the count of
// content-creating calls, null where no evidence states it.
type CallBound struct {
	ContentCount *int         `json:"content_count"`
	PerEvent     []EventBound `json:"per_event"`
	Source       string       `json:"source"`
}

// EventBound is the most calls of one event: on the installation's core budget and on the App's
// own (App-JWT), and both.
type EventBound struct {
	AppJWTCalls int    `json:"app_jwt_calls"`
	Calls       int    `json:"calls"`
	CoreCalls   int    `json:"core_calls"`
	Event       string `json:"event"`
}

// StopObservation is one measured request-to-stop delay: a target job that ran and concluded
// cancelled, the act's request time, the job's completed_at, and the actor (its run, and its job
// where an actor job made the act).
type StopObservation struct {
	ActorJobID    *int64    `json:"actor_job_id"`
	ActorRunID    int64     `json:"actor_run_id"`
	DelaySeconds  int64     `json:"delay_seconds"`
	Repository    string    `json:"repository"`
	RequestAt     time.Time `json:"request_at"`
	StoppedAt     time.Time `json:"stopped_at"`
	TargetJobID   int64     `json:"target_job_id"`
	TargetAttempt int       `json:"target_run_attempt"`
	TargetRunID   int64     `json:"target_run_id"`
}

// CancelAttempt is what one actor job's log shows of its act on one run: the line of its decision,
// of its call (inferred from the decision where the act writes none), of GitHub's acceptance and
// of each refusal, each by its number in the whole log, with the log's digest.
type CancelAttempt struct {
	Accepted    *CancelLineRef  `json:"accepted"`
	Act         string          `json:"act"`
	ActorJobID  int64           `json:"actor_job_id"`
	ActorRunID  int64           `json:"actor_run_id"`
	Call        *CancelLineRef  `json:"call"`
	Decision    *CancelLineRef  `json:"decision"`
	LogDigest   string          `json:"log_digest"`
	Outcome     string          `json:"outcome"`
	Refusals    []CancelLineRef `json:"refusals"`
	Repository  string          `json:"repository"`
	TargetRunID int64           `json:"target_run_id"`
}

// CancelLineRef is a line of an actor job's log: its number, whether it is a call inferred from a
// decision, and the HTTP status a refusal names.
type CancelLineRef struct {
	HTTPStatus *int `json:"http_status"`
	Inferred   bool `json:"inferred"`
	Number     int  `json:"line_number"`
}

// CancelTarget is a run an act cancelled or the record shows cancelled: each act the record's
// direct evidence joins to it, joined where exactly one does; the delays its jobs gave
// (Observations) and each cancelled job that gave none, with why; and why the run gives no delay
// at all, where it gives none.
type CancelTarget struct {
	Join          string       `json:"join"`
	Joins         []TargetJoin `json:"joins"`
	NoObservation []JobGap     `json:"no_observation"`
	Observations  int          `json:"observations"`
	Reason        string       `json:"reason"`
	Repository    string       `json:"repository"`
	RunAttempt    int          `json:"run_attempt"`
	RunID         int64        `json:"run_id"`
	Workflow      string       `json:"workflow"`
}

// TargetJoin is one act's direct evidence on a target: the actor, the evidence, and the request
// time it gives, null where the record does not place it.
type TargetJoin struct {
	Act        string     `json:"act"`
	ActorJobID *int64     `json:"actor_job_id"`
	ActorRunID int64      `json:"actor_run_id"`
	Evidence   string     `json:"evidence"`
	RequestAt  *time.Time `json:"request_at"`
}

// JobGap is a cancelled job that gave no delay, and why.
type JobGap struct {
	JobID  int64  `json:"job_id"`
	Reason string `json:"reason"`
}

// RevisionActs is the acts a workload revision holds, each with the evidence it is held, and each
// act the input cannot say it holds or lacks, with why. ListingDigest is the SHA-256 of the
// revision's workflow listing the entry read (selection.WorkflowListing), null where the input holds
// none.
type RevisionActs struct {
	Acts          []ActPresence `json:"acts"`
	ListingDigest *string       `json:"listing_digest"`
	Repository    string        `json:"repository"`
	Revision      string        `json:"revision"`
	Unknown       []ActGap      `json:"unknown"`
}

// ActPresence is an act a revision holds and the evidence.
type ActPresence struct {
	Act      string `json:"act"`
	Evidence string `json:"evidence"`
}

// ActGap is an act whose presence at a revision is unknown, and why.
type ActGap struct {
	Act    string `json:"act"`
	Reason string `json:"reason"`
}

// BuildCancellationPolicy writes the cancellation policy of workload from in, whose file's digest
// is inputDigest, what extra holds beside it (PolicyInputs), and producer, the commit of the build.
// It reads no network. Its delays are only those the record's direct evidence gives: a target run
// joined to exactly one act (the started or dequeued act's unrefused decision naming it in a step
// that succeeded, the removal act's `cancelled <id>` line, or a concurrency diagnostic naming the
// run's group with a newer run of that group created before the stop), and of it each job that ran
// and concluded cancelled. The started act's request is the force-cancel call's own time where the
// trace set holds the cancel-started job's bound source_job trace (TraceSet.CancelCallTime), and else
// the start of its step. The webhook canceller's calls are #7310's per-event bound, marked
// bounded since v9 per-call records carry no per-cancel grouping, whether or not a canceller
// caller is named; a caller named must be one the background manifest holds, and its per-call
// records give the canceller's request times and stay that caller's recorded-load observations.
func BuildCancellationPolicy(in Inputs, inputDigest string, extra PolicyInputs, workload, producer string) (CancellationPolicy, error) {
	placement, err := placeWorkload(in, workload)
	if err != nil {
		return CancellationPolicy{}, err
	}
	p := CancellationPolicy{Acts: []CancelActPolicy{}, Attempts: []CancelAttempt{}, BackgroundDigest: extra.BackgroundDigest, CapacityInputDigest: inputDigest,
		Incomplete: []PolicyGap{}, ProducerRevision: producer, RecordEnd: in.End.UTC(), RecordFrom: in.From.UTC(), Revisions: []RevisionActs{},
		SchemaVersion: CancellationPolicyVersion, Targets: []CancelTarget{}, Workload: workload, WorkloadRevisions: placement.revisions}
	if extra.CancellerCaller != "" {
		if extra.Background == nil {
			return CancellationPolicy{}, fmt.Errorf("cancellation policy: the canceller caller %s is named with no background manifest to hold it", extra.CancellerCaller)
		}
		if _, held := extra.Background.Caller(extra.CancellerCaller); !held {
			return CancellationPolicy{}, fmt.Errorf("cancellation policy: the background manifest holds no caller %s to be the webhook canceller", extra.CancellerCaller)
		}
		caller := extra.CancellerCaller
		p.CancellerCaller = &caller
	}
	if t := extra.Traces; t != nil {
		manifest, bindings := t.ManifestDigest, t.BindingsDigest
		p.TraceManifestDigest, p.TraceBindingsDigest = &manifest, &bindings
	}
	observations := map[string][]StopObservation{}
	acting := map[string]bool{}
	for _, repo := range projectRepositories(in) {
		c := newCancelRecord(repo, in.Repositories[repo], in.Selection[repo], placement)
		c.traces = extra.Traces
		c.gatherAttempts(&p)
		c.gatherConcurrency()
		c.gatherTargets(&p, observations)
		c.revisionActs(&p, placement)
		for act := range c.acting {
			acting[act] = true
		}
	}
	present := map[string]bool{}
	for _, revision := range p.Revisions {
		for _, act := range revision.Acts {
			present[act.Act] = true
		}
	}
	for act := range observations {
		acting[act] = true
	}
	for _, name := range slices.Sorted(maps.Keys(cancelActDefinitions)) {
		if !present[name] && !acting[name] {
			continue
		}
		d := cancelActDefinitions[name]
		ap := CancelActPolicy{Act: name, Actor: d.Actor, EffectiveStopSource: d.EffectiveStopSource, Observations: observations[name], Release: d.Release,
			RequestTimeSource: d.RequestTimeSource, Timing: TimingMeasured, Trigger: d.Trigger}
		switch name {
		case ActConcurrency:
			ap.APICalls = CancelCalls{Source: d.APICallSource, Status: CallsNone}
		case ActWebhook:
			bound := webhookBound
			bound.PerEvent = slices.Clone(webhookBound.PerEvent)
			source := WebhookCallsBasis + ", so they are the per-event bound of cybermonklabs/legion#7310, which is no record of calls"
			if p.CancellerCaller != nil {
				source += "; the per-call records of the background manifest's caller " + *p.CancellerCaller + " give its request times and stay that " +
					"caller's recorded-load observations, which the background combination skips in a simulated mode"
			} else {
				source += "; no canceller caller of the background manifest was named (--canceller-caller)"
			}
			ap.APICalls = CancelCalls{Bound: &bound, Source: source, Status: CallsBounded}
		default:
			ap.APICalls = CancelCalls{Source: d.APICallSource, Status: CallsTraced}
		}
		if len(ap.Observations) == 0 {
			ap.Observations, ap.Timing = []StopObservation{}, TimingUnknown
			if present[name] {
				p.Incomplete = append(p.Incomplete, PolicyGap{Reason: "the record gives it no observation, so its timing is unknown and a run it would cancel makes a result incomplete",
					Subject: "act " + name + " timing"})
			}
		}
		slices.SortFunc(ap.Observations, compareObservations)
		p.Acts = append(p.Acts, ap)
	}
	slices.SortFunc(p.Incomplete, comparePolicyGaps)
	p.Incomplete = slices.Compact(p.Incomplete)
	p.Status = PolicyComplete
	if len(p.Incomplete) > 0 || slices.ContainsFunc(p.Revisions, func(r RevisionActs) bool { return len(r.Unknown) > 0 }) {
		p.Status = PolicyIncomplete
	}
	return p, p.validate()
}

func compareObservations(a, b StopObservation) int {
	return cmp.Or(strings.Compare(a.Repository, b.Repository), cmp.Compare(a.TargetRunID, b.TargetRunID), cmp.Compare(a.TargetAttempt, b.TargetAttempt),
		cmp.Compare(a.TargetJobID, b.TargetJobID))
}

func compareAttempts(a, b CancelAttempt) int {
	return cmp.Or(strings.Compare(a.Repository, b.Repository), cmp.Compare(a.ActorJobID, b.ActorJobID), cmp.Compare(a.TargetRunID, b.TargetRunID))
}

// cancelRecord is one project repository's record as the policy reads it, with its prepared
// selection facts (nil where the input holds none).
type cancelRecord struct {
	repo     string
	r        *raw.CapacityRepository
	facts    *selection.Facts
	placed   map[int64]string
	unplaced map[int64]string
	attempts map[int64][]raw.Run
	joins    map[int64][]TargetJoin
	refused  map[int64][]string
	acting   map[string]bool
	relevant map[int64]bool
	groups   map[int64]evaluatedGroup
	traces   *TraceSet
}

func newCancelRecord(repo string, r *raw.CapacityRepository, facts *selection.Facts, placement workloadPlacement) *cancelRecord {
	c := &cancelRecord{repo: repo, r: r, facts: facts, placed: placement.placed[repo], unplaced: placement.unplaced[repo], attempts: map[int64][]raw.Run{},
		joins: map[int64][]TargetJoin{}, refused: map[int64][]string{}, acting: map[string]bool{}, relevant: map[int64]bool{},
		groups: map[int64]evaluatedGroup{}}
	for _, run := range r.Runs {
		c.attempts[run.ID] = append(c.attempts[run.ID], run)
	}
	for _, runs := range c.attempts {
		slices.SortFunc(runs, func(a, b raw.Run) int { return a.Attempt - b.Attempt })
	}
	return c
}

// jobsOf is the jobs of run's attempt.
func (c *cancelRecord) jobsOf(run raw.Run) []raw.Job {
	var jobs []raw.Job
	for _, job := range c.r.Jobs[run.ID] {
		if job.Attempt == run.Attempt {
			jobs = append(jobs, job)
		}
	}
	return jobs
}

// cancelled is the run's latest attempt that concluded cancelled.
func (c *cancelRecord) cancelled(id int64) (raw.Run, bool) {
	runs := c.attempts[id]
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Conclusion == "cancelled" {
			return runs[i], true
		}
	}
	return raw.Run{}, false
}

// gatherAttempts reads each actor job's log into its attempts, one for each run its lines name,
// and the joins of those that are an act's direct evidence; it names each actor job that ran whose
// log the input does not hold.
func (c *cancelRecord) gatherAttempts(p *CancellationPolicy) {
	for _, run := range c.r.Runs {
		for _, job := range c.jobsOf(run) {
			if _, actor := raw.CancelActOf(run, job); !actor || !job.Ran() {
				continue
			}
			c.relevant[run.ID] = true
			subject := fmt.Sprintf("job %d cancellation log", job.ID)
			if log, held := c.r.CancelLogs[job.ID]; !held {
				p.Incomplete = append(p.Incomplete, PolicyGap{Reason: "not collected: which runs its act cancelled is not known", Repository: c.repo, Subject: subject})
			} else if log.Unavailable != "" {
				p.Incomplete = append(p.Incomplete, PolicyGap{Reason: log.Unavailable + ": which runs its act cancelled is not known", Repository: c.repo, Subject: subject})
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(c.r.CancelLogs)) {
		log := c.r.CancelLogs[id]
		if log.Unavailable != "" {
			continue
		}
		c.acting[log.Act.Name] = true
		byTarget, order := map[int64]*CancelAttempt{}, []int64{}
		texts := map[int]string{}
		var lastCall int64
		for _, line := range log.Lines {
			target := line.Run
			if line.Kind == raw.CancelRefused && target == 0 {
				target = lastCall
			}
			if target == 0 {
				p.Incomplete = append(p.Incomplete, PolicyGap{Reason: fmt.Sprintf("line %d refuses a call no earlier line names", line.Number),
					Repository: c.repo, Subject: fmt.Sprintf("job %d cancellation log", log.JobID)})
				continue
			}
			a := byTarget[target]
			if a == nil {
				a = &CancelAttempt{Act: log.Act.Name, ActorJobID: log.JobID, ActorRunID: log.RunID, LogDigest: log.Digest, Refusals: []CancelLineRef{},
					Repository: c.repo, TargetRunID: target}
				byTarget[target], order = a, append(order, target)
			}
			ref := CancelLineRef{Inferred: line.Inferred, Number: line.Number}
			if line.Status != 0 {
				status := line.Status
				ref.HTTPStatus = &status
			}
			switch line.Kind {
			case raw.CancelDecision:
				if a.Decision == nil {
					a.Decision, texts[line.Number] = &ref, line.Text
				}
			case raw.CancelCall:
				if a.Call == nil {
					a.Call = &ref
				}
				lastCall = target
			case raw.CancelAccepted:
				if a.Accepted == nil {
					a.Accepted, texts[line.Number] = &ref, line.Text
				}
			case raw.CancelRefused:
				a.Refusals = append(a.Refusals, ref)
			}
		}
		actor, held := c.job(log.RunID, log.JobID)
		for _, target := range order {
			a := byTarget[target]
			switch {
			case a.Accepted != nil && len(a.Refusals) > 0:
				a.Outcome = AttemptContradictory
			case a.Accepted != nil:
				a.Outcome = AttemptAccepted
			case len(a.Refusals) > 0:
				a.Outcome = AttemptRefused
			case a.Call != nil:
				a.Outcome = AttemptUnanswered
			default:
				a.Outcome = AttemptNoCall
			}
			p.Attempts = append(p.Attempts, *a)
			c.relevant[target] = true
			if a.Outcome == AttemptRefused {
				c.refused[target] = append(c.refused[target], fmt.Sprintf("job %d's %s call was refused (%s)", log.JobID, a.Act, refusalStatuses(a.Refusals)))
			}
			if join, ok := c.scriptJoin(*a, texts, actor, held); ok {
				c.joins[target] = append(c.joins[target], join)
			}
		}
	}
}

func refusalStatuses(refusals []CancelLineRef) string {
	var statuses []string
	for _, r := range refusals {
		if r.HTTPStatus != nil {
			statuses = append(statuses, fmt.Sprintf("HTTP %d", *r.HTTPStatus))
		}
	}
	if len(statuses) == 0 {
		return "no status named"
	}
	return strings.Join(slices.Compact(statuses), ", ")
}

func (c *cancelRecord) job(run, id int64) (raw.Job, bool) {
	for _, job := range c.r.Jobs[run] {
		if job.ID == id {
			return job, true
		}
	}
	return raw.Job{}, false
}

// scriptJoin is the join an attempt is direct evidence of, if any: the removal act's acceptance,
// or the started or dequeued act's decision followed by a call no line refuses, made in a step that
// succeeded, since those acts write nothing when GitHub accepts. Its request is the start of the
// act's step, the step that wrote the attempt's first line, where the actor job's steps place it;
// the started act's is the force-cancel call's own time where the trace set gives it.
func (c *cancelRecord) scriptJoin(a CancelAttempt, texts map[int]string, actor raw.Job, held bool) (TargetJoin, bool) {
	var line *CancelLineRef
	silent := a.Act == raw.StartedAct.Name || a.Act == raw.DequeuedAct.Name
	switch {
	case a.Act == raw.RemovalAct.Name && a.Outcome == AttemptAccepted:
		line = a.Accepted
	case silent && a.Decision != nil && a.Outcome == AttemptUnanswered:
		line = a.Decision
	default:
		return TargetJoin{}, false
	}
	first := line
	if a.Decision != nil {
		first = a.Decision
	}
	actorJob := a.ActorJobID
	join := TargetJoin{Act: a.Act, ActorJobID: &actorJob, ActorRunID: a.ActorRunID}
	step, found := raw.Step{}, false
	if held {
		step, found = actStep(actor, texts[first.Number])
	}
	if silent && found && (step.Conclusion == nil || *step.Conclusion != "success") {
		return TargetJoin{}, false
	}
	join.Evidence = fmt.Sprintf("job %d's log line %d names the run", a.ActorJobID, line.Number)
	if silent {
		join.Evidence += " in its decision, and no line refuses its call"
	} else {
		join.Evidence += " as cancelled once GitHub accepted the call"
	}
	traced := false
	if a.Act == raw.StartedAct.Name && c.traces != nil && held {
		at, how, given := c.traces.CancelCallTime(c.repo, actor, a.TargetRunID)
		if given {
			join.RequestAt, traced = &at, true
			join.Evidence += "; the request is " + how
		} else {
			join.Evidence += "; the trace manifest gives no call time (" + how + ")"
		}
	}
	switch {
	case traced:
	case found:
		start := step.Started.UTC()
		join.RequestAt = &start
		join.Evidence += fmt.Sprintf("; the request is the start of its step %q, which wrote line %d", step.Name, first.Number)
	default:
		join.Evidence += fmt.Sprintf("; no one recorded step of the actor job holds line %d's time, so its request time is unknown", first.Number)
	}
	return join, true
}

// actStep is the step of an actor job that wrote a line of its log, the step that made the act:
// the one step of the job's own that started at or before the line's time and completed in or after
// the line's second, GitHub recording a step's times in whole seconds. The runner's own steps (Set
// up job, Complete job, and each Post step of an action) run no step's script and are passed over.
// A line no step holds, or two steps hold, places no step.
func actStep(job raw.Job, text string) (raw.Step, bool) {
	stamp, _, _ := strings.Cut(strings.TrimPrefix(text, "\uFEFF"), " ")
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return raw.Step{}, false
	}
	var held []raw.Step
	for _, step := range job.Steps {
		if step.Name == "Set up job" || step.Name == "Complete job" || strings.HasPrefix(step.Name, "Post ") {
			continue
		}
		if step.Timed() && !step.Started.After(at) && at.Before(step.Completed.Add(time.Second)) {
			held = append(held, step)
		}
	}
	if len(held) != 1 {
		return raw.Step{}, false
	}
	return held[0], true
}

// gatherConcurrency joins each cancelled run whose diagnostic names the concurrency group a newer
// run waits in to the newer run of that group that made the request (newerRunOfGroup).
func (c *cancelRecord) gatherConcurrency() {
	for _, id := range slices.Sorted(maps.Keys(c.r.CancelDiagnostics)) {
		d := c.r.CancelDiagnostics[id]
		target, cancelled := c.cancelled(id)
		if d.Unavailable != "" || !cancelled || d.Attempt != target.Attempt {
			continue
		}
		var groups []string
		for _, annotation := range d.Annotations {
			if annotation.Kind == raw.CancelConcurrency && !slices.Contains(groups, annotation.Group) {
				groups = append(groups, annotation.Group)
			}
		}
		if len(groups) == 0 {
			continue
		}
		c.acting[ActConcurrency] = true
		limit, running := target.Updated, false
		for _, job := range c.jobsOf(target) {
			if job.Ran() && job.Conclusion != nil && *job.Conclusion == "cancelled" && job.Completed != nil {
				running = true
				if job.Completed.Before(limit) {
					limit = *job.Completed
				}
			}
		}
		for _, group := range groups {
			newer, reason, found := c.newerRunOfGroup(target, group, limit, running)
			if !found {
				c.refused[id] = append(c.refused[id], fmt.Sprintf("its diagnostic names concurrency group %s, but %s", group, reason))
				continue
			}
			created := newer.Created.UTC()
			c.relevant[newer.ID] = true
			c.joins[id] = append(c.joins[id], TargetJoin{Act: ActConcurrency, ActorRunID: newer.ID, RequestAt: &created,
				Evidence: fmt.Sprintf("job %d's check run names concurrency group %s, and run %d of %s, whose group at its proven revision %s evaluates to it, "+
					"was created at %s, before the stop", d.JobID, group, newer.ID, newer.Path, c.placed[newer.ID], created.Format(time.RFC3339))})
		}
	}
}

// evaluatedGroup is a run's concurrency group as its own workflow puts it, or why the record does
// not prove it.
type evaluatedGroup struct {
	group *selection.Group
	err   error
}

// groupOf is the concurrency group a run's own workflow puts it in, nil where that workflow declares
// none (selection.RunGroup over the input's selection facts), each run evaluated once.
func (c *cancelRecord) groupOf(run raw.Run) (*selection.Group, error) {
	if g, done := c.groups[run.ID]; done {
		return g.group, g.err
	}
	group, err := selection.RunGroup(c.repo, c.r, c.facts, run)
	c.groups[run.ID] = evaluatedGroup{group: group, err: err}
	return group, err
}

// newerRunOfGroup is the newer run of group that requested target's cancel. A run is in the group
// where its own workflow's group, evaluated at its own exact proven revision (groupOf), is the group
// string the target's annotation names; a run of the record created after the target and no later
// than its first stop (limit) is a candidate. The plan's rule is GitHub's: a new run in a group that
// holds a run in progress cancels that run at the new run's creation, so of the candidates in the
// group the earliest created made the request, and the later ones found it already made. Two created
// in the same second are ambiguous, and neither is chosen. A candidate whose group the record does
// not prove, created no later than the earliest in the group, may have made the request itself, so
// no run is chosen; and where none is in the group, such a candidate leaves the join unknown. Where
// a job of the target ran (running), the run chosen must cancel runs in progress.
func (c *cancelRecord) newerRunOfGroup(target raw.Run, group string, limit time.Time, running bool) (raw.Run, string, bool) {
	var members, unproven []raw.Run
	var why []string
	for _, id := range slices.Sorted(maps.Keys(c.attempts)) {
		run := c.attempts[id][0]
		if run.ID == target.ID || !run.Created.After(target.Created) || run.Created.After(limit) {
			continue
		}
		g, err := c.groupOf(run)
		switch {
		case err != nil:
			unproven, why = append(unproven, run), append(why, fmt.Sprintf("run %d's group is not proven: %v", run.ID, err))
		case g != nil && g.Group == group:
			members = append(members, run)
		}
	}
	slices.SortStableFunc(members, func(a, b raw.Run) int { return a.Created.Compare(b.Created) })
	if len(members) == 0 {
		if len(unproven) > 0 {
			return raw.Run{}, "no run created after it and before its stop is proven in that group: " + strings.Join(why, "; "), false
		}
		return raw.Run{}, "no run of the record created after it and before its stop is in that group", false
	}
	first := members[0]
	if len(members) > 1 && members[1].Created.Equal(first.Created) {
		return raw.Run{}, fmt.Sprintf("runs %d and %d of the group were created in the same second, so which made the request is not known", first.ID, members[1].ID), false
	}
	for i, run := range unproven {
		if !run.Created.After(first.Created) {
			return raw.Run{}, fmt.Sprintf("run %d, created no later than run %d of the group, may have made the request: %s", run.ID, first.ID, why[i]), false
		}
	}
	if g, _ := c.groupOf(first); running && !g.CancelInProgress {
		return raw.Run{}, fmt.Sprintf("run %d's group does not cancel a run in progress, though jobs of this run ran", first.ID), false
	}
	return first, "", true
}

// gatherTargets writes each run the record shows cancelled, an attempt names or an act joins, with
// its joins, and the delays of a run joined to exactly one act whose request the record places. A
// cancelled run joined to no act or to more than one, a joined run whose request is not placed, and
// a run the record does not hold are each a gap; a refused or unanswered call on a run that did not
// conclude cancelled is none.
func (c *cancelRecord) gatherTargets(p *CancellationPolicy, observations map[string][]StopObservation) {
	ids := map[int64]bool{}
	for id := range c.attempts {
		if _, cancelled := c.cancelled(id); cancelled {
			ids[id] = true
		}
	}
	for _, a := range p.Attempts {
		if a.Repository == c.repo {
			ids[a.TargetRunID] = true
		}
	}
	for id := range c.joins {
		ids[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		joins := slices.Clone(c.joins[id])
		slices.SortFunc(joins, func(a, b TargetJoin) int {
			return cmp.Or(strings.Compare(a.Act, b.Act), cmp.Compare(a.ActorRunID, b.ActorRunID))
		})
		t := CancelTarget{Joins: joins, NoObservation: []JobGap{}, Repository: c.repo, RunID: id}
		if t.Joins == nil {
			t.Joins = []TargetJoin{}
		}
		var reasons []string
		switch len(joins) {
		case 0:
			t.Join = JoinUnjoined
			reasons = append(reasons, "no act's direct evidence names the run: no accepted removal, no unrefused decision of a started or dequeued act "+
				"in a step that succeeded, and no concurrency diagnostic with a newer run of its group")
		case 1:
			t.Join = JoinJoined
		default:
			acts := make([]string, len(joins))
			for i, join := range joins {
				acts[i] = join.Act
			}
			t.Join = JoinAmbiguous
			reasons = append(reasons, fmt.Sprintf("the direct evidence of %d acts names the run (%s), so no one act's stop is known", len(joins), strings.Join(acts, ", ")))
		}
		if t.Join != JoinJoined {
			reasons = append(reasons, c.refused[id]...)
		}
		gap := t.Join != JoinJoined
		run, cancelled := c.cancelled(id)
		runs, recorded := c.attempts[id]
		switch {
		case !recorded:
			reasons, gap = append(reasons, fmt.Sprintf("the record holds no run %d", id)), true
		case !cancelled:
			last := runs[len(runs)-1]
			t.RunAttempt, t.Workflow = last.Attempt, last.Path
			reasons, gap = append(reasons, fmt.Sprintf("the run concluded %q, not cancelled, so it gives no stop", last.Conclusion)), false
		case t.Join != JoinJoined:
			t.RunAttempt, t.Workflow = run.Attempt, run.Path
			if _, held := c.r.CancelDiagnostics[id]; !held {
				reasons = append(reasons, "its cancel diagnostics were not collected")
			}
		case joins[0].RequestAt == nil:
			t.RunAttempt, t.Workflow = run.Attempt, run.Path
			reasons, gap = append(reasons, "its join places no request time: "+joins[0].Evidence), true
		default:
			t.RunAttempt, t.Workflow = run.Attempt, run.Path
			got, gaps := stopObservations(c.repo, run, c.jobsOf(run), joins[0])
			t.Observations, t.NoObservation = len(got), gaps
			observations[joins[0].Act] = append(observations[joins[0].Act], got...)
		}
		t.Reason = strings.Join(reasons, "; ")
		if gap {
			p.Incomplete = append(p.Incomplete, PolicyGap{Reason: t.Reason, Repository: c.repo, Subject: fmt.Sprintf("run %d cancel", id)})
		}
		p.Targets = append(p.Targets, t)
		if recorded {
			c.relevant[id] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(c.relevant)) {
		if reason, unplaced := c.unplaced[id]; unplaced {
			p.Incomplete = append(p.Incomplete, PolicyGap{Reason: reason, Repository: c.repo, Subject: fmt.Sprintf("run %d workflow revision", id)})
		}
	}
	slices.SortFunc(p.Attempts, compareAttempts)
}

// stopObservations is the delays of run's jobs under join: one for each job that ran and concluded
// cancelled, its completed_at less the join's request; and each other cancelled job, with why it
// gives none.
func stopObservations(repo string, run raw.Run, jobs []raw.Job, join TargetJoin) ([]StopObservation, []JobGap) {
	got, gaps := []StopObservation{}, []JobGap{}
	request := join.RequestAt.UTC()
	for _, job := range jobs {
		if job.Attempt != run.Attempt || job.Conclusion == nil || *job.Conclusion != "cancelled" {
			continue
		}
		switch {
		case !job.Ran():
			gaps = append(gaps, JobGap{JobID: job.ID, Reason: reasonQueued})
		case job.Completed == nil:
			gaps = append(gaps, JobGap{JobID: job.ID, Reason: reasonNoStop})
		case job.Completed.Before(request):
			gaps = append(gaps, JobGap{JobID: job.ID, Reason: reasonBeforeRequest})
		default:
			stop := job.Completed.UTC()
			got = append(got, StopObservation{ActorJobID: join.ActorJobID, ActorRunID: join.ActorRunID, DelaySeconds: int64(stop.Sub(request) / time.Second),
				Repository: repo, RequestAt: request, StoppedAt: stop, TargetJobID: job.ID, TargetAttempt: run.Attempt, TargetRunID: run.ID})
		}
	}
	slices.SortFunc(got, compareObservations)
	slices.SortFunc(gaps, func(a, b JobGap) int { return cmp.Compare(a.JobID, b.JobID) })
	return got, gaps
}

// revisionActs writes the acts each workload revision of the repository holds. A script act is held
// where the input holds its workflow at the revision (as a source file, or as the bytes of the blob
// the revision's workflow listing names) with the act's job, where the revision's workflow listing
// (selection.WorkflowListing) holds the act's own workflow file (ownWorkflowActs), or where a run of
// its workflow there ran the act's job; it is not held where the file is held without the job, the
// listing lacks the file, GitHub answered 404 for it, or the revision is the candidate's whose
// workflows the input holds whole. So a revision before commit 2f88cf67 (#6266) whose listing holds
// dequeued.yaml holds the dequeued act, and one after it holds merge-group-removed.yaml's removal
// act. GitHub's concurrency cancel is held where a workflow the input holds at the revision declares
// a concurrency group, or a run there was cancelled for one, and not held where every workflow of
// the revision's listing is held and declares none. The webhook canceller is the candidate
// workload's. Every other act is unknown at the revision, with why. Each entry names the digest of
// the listing it read, null where the input holds none.
func (c *cancelRecord) revisionActs(p *CancellationPolicy, placement workloadPlacement) {
	revisions := map[string]bool{}
	if placement.candidate {
		revisions[placement.revisions[0]] = true
	}
	for _, revision := range c.placed {
		if !placement.candidate {
			revisions[revision] = true
		}
	}
	at := newRevisionEvidence(c, placement)
	for _, revision := range slices.Sorted(maps.Keys(revisions)) {
		entry := RevisionActs{Acts: []ActPresence{}, ListingDigest: at.listingDigest(revision), Repository: c.repo, Revision: revision, Unknown: []ActGap{}}
		for _, act := range raw.CancelActs {
			present, evidence := at.scriptAct(revision, act)
			switch present {
			case actHeld:
				entry.Acts = append(entry.Acts, ActPresence{Act: act.Name, Evidence: evidence})
			case actUnknown:
				entry.Unknown = append(entry.Unknown, ActGap{Act: act.Name, Reason: evidence})
			}
		}
		switch present, evidence := at.concurrency(revision); present {
		case actHeld:
			entry.Acts = append(entry.Acts, ActPresence{Act: ActConcurrency, Evidence: evidence})
		case actUnknown:
			entry.Unknown = append(entry.Unknown, ActGap{Act: ActConcurrency, Reason: evidence})
		}
		if placement.candidate {
			entry.Acts = append(entry.Acts, ActPresence{Act: ActWebhook,
				Evidence: "a candidate workload is replayed with Dispatch's merge-group webhook canceller beside CI's acts, which it keeps as the fallback"})
		}
		slices.SortFunc(entry.Acts, func(a, b ActPresence) int { return strings.Compare(a.Act, b.Act) })
		slices.SortFunc(entry.Unknown, func(a, b ActGap) int { return strings.Compare(a.Act, b.Act) })
		p.Revisions = append(p.Revisions, entry)
	}
}

type presence int

const (
	actAbsent presence = iota
	actHeld
	actListed
	actUnknown
)

// revisionEvidence is what the input holds of one repository at its revisions: its workflow files,
// each parsed once, by revision and path and by blob; each revision's workflow listing; its runs by
// the revision they ran; and the candidate revision whose workflows it holds whole.
type revisionEvidence struct {
	c         *cancelRecord
	sources   map[[2]string]raw.SourceFile
	blobs     map[string]string
	paths     map[string][]string
	listings  map[string]selection.WorkflowListing
	parsed    map[string]*selection.Workflow
	failed    map[string]error
	runsAt    map[string][]raw.Run
	candidate string
}

func newRevisionEvidence(c *cancelRecord, placement workloadPlacement) *revisionEvidence {
	e := &revisionEvidence{c: c, sources: map[[2]string]raw.SourceFile{}, blobs: map[string]string{}, paths: map[string][]string{},
		listings: map[string]selection.WorkflowListing{}, parsed: map[string]*selection.Workflow{}, failed: map[string]error{}, runsAt: map[string][]raw.Run{}}
	for _, file := range c.r.Sources {
		if file.Repository != c.repo || !strings.HasPrefix(file.Path, selection.WorkflowsDir) {
			continue
		}
		e.sources[[2]string{file.Revision, file.Path}] = file
		if file.Content != nil {
			e.paths[file.Revision] = append(e.paths[file.Revision], file.Path)
			e.blobs[file.BlobSHA] = *file.Content
		}
	}
	if c.facts != nil {
		for _, listing := range c.facts.WorkflowListings {
			e.listings[listing.Revision] = listing
		}
	}
	for _, run := range c.r.Runs {
		if revision, placed := c.placed[run.ID]; placed {
			e.runsAt[revision] = append(e.runsAt[revision], run)
		}
	}
	if placement.candidate && c.r.Coverage.CandidateRevision == placement.revisions[0] && len(e.paths[placement.revisions[0]]) > 0 {
		e.candidate = placement.revisions[0]
	}
	return e
}

// listingDigest is the SHA-256 of the canonical JSON of the revision's workflow listing, null where
// the input holds no listing of it.
func (e *revisionEvidence) listingDigest(revision string) *string {
	listing, held := e.listings[revision]
	if !held {
		return nil
	}
	data, err := json.Marshal(listing)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	return &digest
}

// parse is the workflow at path with content, parsed once by key.
func (e *revisionEvidence) parse(key, path, content string) (*selection.Workflow, error) {
	if _, done := e.parsed[key]; !done && e.failed[key] == nil {
		e.parsed[key], e.failed[key] = selection.ParseWorkflow(path, []byte(content))
	}
	return e.parsed[key], e.failed[key]
}

// workflow is the workflow at revision and path: held and parsed (from its source file, or from the
// bytes of the blob the revision's listing names for it); listed, where the listing holds the file
// and the input not its bytes; absent (no file of the revision's listing, GitHub's 404, or no file
// of the candidate's whole workflows); or unknown, with why. The note names the listing's blob.
func (e *revisionEvidence) workflow(revision, path string) (*selection.Workflow, presence, string) {
	file, read := e.sources[[2]string{revision, path}]
	if read && file.Content != nil {
		w, err := e.parse(revision+"\x00"+path, path, *file.Content)
		if err != nil {
			return nil, actUnknown, fmt.Sprintf("the input's %s at this revision is unreadable: %v", path, err)
		}
		return w, actHeld, fmt.Sprintf("the input holds %s at this revision", path)
	}
	if listing, listed := e.listings[revision]; listed && listing.Unavailable == "" {
		i := slices.IndexFunc(listing.Files, func(f selection.TreeFile) bool { return f.Path == path })
		if i < 0 {
			return nil, actAbsent, ""
		}
		blob := listing.Files[i].Blob
		content, held := e.blobs[blob]
		if !held {
			return nil, actListed, fmt.Sprintf("the workflow listing of this revision holds %s (blob %s)", path, blob)
		}
		w, err := e.parse("blob\x00"+blob, path, content)
		if err != nil {
			return nil, actUnknown, fmt.Sprintf("%s (blob %s), which the workflow listing of this revision holds, is unreadable: %v", path, blob, err)
		}
		return w, actHeld, fmt.Sprintf("the workflow listing of this revision holds %s (blob %s), whose bytes the input holds", path, blob)
	}
	switch {
	case read && file.Unavailable == "http-404":
		return nil, actAbsent, ""
	case read:
		return nil, actUnknown, fmt.Sprintf("the input could not read %s at this revision (%s)", path, file.Unavailable)
	case revision == e.candidate:
		return nil, actAbsent, ""
	}
	if listing, listed := e.listings[revision]; listed {
		return nil, actUnknown, fmt.Sprintf("the input holds no %s at this revision, and the clone could not list it: %s", path, listing.Unavailable)
	}
	return nil, actUnknown, fmt.Sprintf("the input holds no %s at this revision, nor a workflow listing of it", path)
}

// ownWorkflowActs are the acts whose workflow is the act's own, which holds no other job: the
// removal act's merge-group-removed.yaml and the dequeued act's dequeued.yaml. A revision whose
// workflow listing holds the file holds the act, though the input holds not the file's bytes. The
// started act's ci.yaml holds every CI job, so its listing alone says nothing of cancel-started.
var ownWorkflowActs = []string{raw.RemovalAct.Name, raw.DequeuedAct.Name}

func (e *revisionEvidence) scriptAct(revision string, act raw.CancelAct) (presence, string) {
	w, state, note := e.workflow(revision, act.Workflow)
	switch state {
	case actHeld:
		if w.Job(act.Job) == nil {
			return actAbsent, ""
		}
		return actHeld, fmt.Sprintf("%s, whose job %s makes the act", note, act.Job)
	case actListed:
		if slices.Contains(ownWorkflowActs, act.Name) {
			return actHeld, note + ", the act's own workflow"
		}
		note += ", whose bytes the input does not hold"
	case actAbsent:
		return actAbsent, ""
	}
	for _, run := range e.runsAt[revision] {
		if run.Path != act.Workflow {
			continue
		}
		for _, job := range e.c.jobsOf(run) {
			if job.Name == act.Job && job.Ran() {
				return actHeld, fmt.Sprintf("run %d of %s at this revision ran job %s", run.ID, act.Workflow, act.Job)
			}
		}
	}
	return actUnknown, note + ", and no run of it here ran job " + act.Job
}

func (e *revisionEvidence) concurrency(revision string) (presence, string) {
	paths := slices.Clone(e.paths[revision])
	listing, listed := e.listings[revision]
	listed = listed && listing.Unavailable == ""
	if listed {
		for _, file := range listing.Files {
			if !slices.Contains(paths, file.Path) {
				paths = append(paths, file.Path)
			}
		}
	}
	slices.Sort(paths)
	var unread []string
	for _, path := range paths {
		w, state, note := e.workflow(revision, path)
		if state != actHeld {
			unread = append(unread, path)
			continue
		}
		declares := w.Concurrency != nil
		for _, job := range w.Jobs {
			declares = declares || job.Concurrency != nil
		}
		if declares {
			return actHeld, note + ", which declares a concurrency group"
		}
	}
	for _, run := range e.runsAt[revision] {
		d, read := e.c.r.CancelDiagnostics[run.ID]
		if !read || d.Attempt != run.Attempt {
			continue
		}
		for _, annotation := range d.Annotations {
			if annotation.Kind == raw.CancelConcurrency {
				return actHeld, fmt.Sprintf("run %d at this revision was cancelled for concurrency group %s", run.ID, annotation.Group)
			}
		}
	}
	switch {
	case listed && len(unread) == 0, !listed && revision == e.candidate:
		return actAbsent, ""
	case listed:
		return actUnknown, fmt.Sprintf("no workflow the input holds at this revision declares a concurrency group, and it holds not the bytes of %d its listing holds: %s",
			len(unread), strings.Join(unread, ", "))
	}
	return actUnknown, "the input holds no workflow at this revision that declares a concurrency group, nor a run here such a group cancelled"
}

// validate holds a cancellation policy to its version, its inputs' digests and producer, its span
// and workload, each act to its definition, its timing to its observations and its calls to their
// source, each observation's delay to its request and stop, each attempt's outcome to its lines,
// each target's join to its joins and its count to the observations it gave, each revision to the
// workload and the known acts, and its status to its gaps and unknowns.
func (p CancellationPolicy) validate() error {
	if p.SchemaVersion != CancellationPolicyVersion {
		return fmt.Errorf("cancellation policy: schema_version %d, want %d", p.SchemaVersion, CancellationPolicyVersion)
	}
	if !validDigests(p.CapacityInputDigest, p.BackgroundDigest) || p.ProducerRevision == "" || !isUTC(p.RecordFrom) || !isUTC(p.RecordEnd) || !p.RecordFrom.Before(p.RecordEnd) {
		return errors.New("cancellation policy: no digest of its capacity input, an invalid background digest, no producer revision or no span")
	}
	if p.CancellerCaller != nil && (*p.CancellerCaller == "" || p.BackgroundDigest == nil) {
		return errors.New("cancellation policy: a canceller caller with no id, or of no background manifest it read")
	}
	if (p.TraceManifestDigest == nil) != (p.TraceBindingsDigest == nil) || p.TraceManifestDigest != nil && (!inputDigest(*p.TraceManifestDigest) || !inputDigest(*p.TraceBindingsDigest)) {
		return errors.New("cancellation policy: a trace manifest's digest without its bindings file's, or one that is no SHA-256")
	}
	for _, act := range p.Acts {
		if bounded := act.APICalls.Status == CallsBounded; bounded != (act.Act == ActWebhook) {
			return fmt.Errorf("cancellation policy: act %s's calls are %s; only the webhook canceller's are bounded, and always", act.Act, act.APICalls.Status)
		}
	}
	if !validWorkload(p.Workload, p.WorkloadRevisions) {
		return errors.New("cancellation policy: no workload revision, or revisions its workload does not have, sorted and each once")
	}
	if !validGaps(p.Incomplete) {
		return errors.New("cancellation policy: a gap without its subject or reason, or gaps out of their order")
	}
	if !ascending(p.Acts, func(a, b CancelActPolicy) int { return strings.Compare(a.Act, b.Act) }) {
		return errors.New("cancellation policy: acts out of their order, or one named twice")
	}
	given := map[[2]any]int{}
	for _, act := range p.Acts {
		if err := act.validate(); err != nil {
			return fmt.Errorf("cancellation policy: %w", err)
		}
		for _, o := range act.Observations {
			given[[2]any{o.Repository, o.TargetRunID}]++
		}
	}
	if !ascending(p.Attempts, compareAttempts) {
		return errors.New("cancellation policy: attempts out of their order, or one named twice")
	}
	for _, a := range p.Attempts {
		if err := a.validate(); err != nil {
			return fmt.Errorf("cancellation policy: %w", err)
		}
	}
	if !ascending(p.Targets, func(a, b CancelTarget) int {
		return cmp.Or(strings.Compare(a.Repository, b.Repository), cmp.Compare(a.RunID, b.RunID))
	}) {
		return errors.New("cancellation policy: targets out of their order, or one named twice")
	}
	for _, t := range p.Targets {
		want := map[int]string{0: JoinUnjoined, 1: JoinJoined}[min(len(t.Joins), 2)]
		if want == "" {
			want = JoinAmbiguous
		}
		if t.Join != want || t.RunID < 1 || !raw.IsRepositoryName(t.Repository) || t.Observations != given[[2]any{t.Repository, t.RunID}] ||
			t.Observations > 0 && t.Join != JoinJoined || t.Join != JoinJoined && t.Reason == "" {
			return fmt.Errorf("cancellation policy: run %d's join is not what its joins give, or its observations are not those its acts list", t.RunID)
		}
		for _, join := range t.Joins {
			if _, known := cancelActDefinitions[join.Act]; !known || join.ActorRunID < 1 || join.Evidence == "" || join.RequestAt != nil && !isUTC(*join.RequestAt) {
				return fmt.Errorf("cancellation policy: run %d has a join of no known act, actor or evidence", t.RunID)
			}
		}
		if !ascending(t.NoObservation, func(a, b JobGap) int { return cmp.Compare(a.JobID, b.JobID) }) ||
			slices.ContainsFunc(t.NoObservation, func(g JobGap) bool { return g.Reason == "" }) {
			return fmt.Errorf("cancellation policy: run %d's jobs with no observation are out of their order or name no reason", t.RunID)
		}
	}
	unknowns := false
	if !ascending(p.Revisions, func(a, b RevisionActs) int {
		return cmp.Or(strings.Compare(a.Repository, b.Repository), strings.Compare(a.Revision, b.Revision))
	}) {
		return errors.New("cancellation policy: revisions out of their order, or one named twice")
	}
	for _, r := range p.Revisions {
		if !slices.Contains(p.WorkloadRevisions, r.Revision) || !raw.IsRepositoryName(r.Repository) || r.ListingDigest != nil && !inputDigest(*r.ListingDigest) {
			return fmt.Errorf("cancellation policy: revision %s is no workload revision, or names no listing digest", r.Revision)
		}
		if !ascending(r.Acts, func(a, b ActPresence) int { return strings.Compare(a.Act, b.Act) }) ||
			!ascending(r.Unknown, func(a, b ActGap) int { return strings.Compare(a.Act, b.Act) }) {
			return fmt.Errorf("cancellation policy: revision %s's acts are out of their order", r.Revision)
		}
		for _, a := range r.Acts {
			if _, known := cancelActDefinitions[a.Act]; !known || a.Evidence == "" || slices.ContainsFunc(r.Unknown, func(g ActGap) bool { return g.Act == a.Act }) ||
				!slices.ContainsFunc(p.Acts, func(act CancelActPolicy) bool { return act.Act == a.Act }) {
				return fmt.Errorf("cancellation policy: revision %s holds act %q with no evidence, no entry of its own, or also as unknown", r.Revision, a.Act)
			}
		}
		for _, g := range r.Unknown {
			if _, known := cancelActDefinitions[g.Act]; !known || g.Reason == "" {
				return fmt.Errorf("cancellation policy: revision %s names an unknown act %q with no reason", r.Revision, g.Act)
			}
		}
		unknowns = unknowns || len(r.Unknown) > 0
	}
	if want := map[bool]string{true: PolicyIncomplete, false: PolicyComplete}[len(p.Incomplete) > 0 || unknowns]; p.Status != want {
		return fmt.Errorf("cancellation policy: status %q, but its gaps and unknown acts make it %s", p.Status, want)
	}
	return nil
}

func (a CancelActPolicy) validate() error {
	d, known := cancelActDefinitions[a.Act]
	if !known || a.Actor != d.Actor || a.Trigger != d.Trigger || a.RequestTimeSource != d.RequestTimeSource || a.EffectiveStopSource != d.EffectiveStopSource ||
		a.Release != d.Release || d.Release != ReleaseAtEffectiveEnd {
		return fmt.Errorf("act %q is no act this build knows as it is written, or releases a slot before the effective end", a.Act)
	}
	if a.Timing != map[bool]string{true: TimingMeasured, false: TimingUnknown}[len(a.Observations) > 0] {
		return fmt.Errorf("act %s's timing is %q, but it has %d observations", a.Act, a.Timing, len(a.Observations))
	}
	if !ascending(a.Observations, compareObservations) {
		return fmt.Errorf("act %s's observations are out of their order, or one is given twice", a.Act)
	}
	for _, o := range a.Observations {
		if !raw.IsRepositoryName(o.Repository) || o.ActorRunID < 1 || o.ActorJobID != nil && *o.ActorJobID < 1 || o.TargetRunID < 1 || o.TargetJobID < 1 ||
			o.TargetAttempt < 1 || !isUTC(o.RequestAt) || !isUTC(o.StoppedAt) || o.StoppedAt.Before(o.RequestAt) ||
			o.DelaySeconds != int64(o.StoppedAt.Sub(o.RequestAt)/time.Second) {
			return fmt.Errorf("act %s's observation of job %d is not its stop less its request", a.Act, o.TargetJobID)
		}
	}
	c := a.APICalls
	switch {
	case c.Source == "" || !slices.Contains([]string{CallsTraced, CallsBounded, CallsNone}, c.Status):
		return fmt.Errorf("act %s's calls name no source or no known status", a.Act)
	case (c.Status == CallsBounded) != (c.Bound != nil):
		return fmt.Errorf("act %s's calls are %s, with a bound only where bounded", a.Act, c.Status)
	case c.Bound != nil && (c.Bound.Source == "" || len(c.Bound.PerEvent) == 0 || c.Bound.ContentCount != nil && *c.Bound.ContentCount < 0 ||
		slices.ContainsFunc(c.Bound.PerEvent, func(e EventBound) bool {
			return e.Event == "" || e.Calls != e.CoreCalls+e.AppJWTCalls || e.CoreCalls < 0 || e.AppJWTCalls < 0
		})):
		return fmt.Errorf("act %s's bound names no source or event, or its calls are not its core and App calls", a.Act)
	}
	return nil
}

func (a CancelAttempt) validate() error {
	if _, known := cancelActDefinitions[a.Act]; !known || a.Act == ActConcurrency || a.Act == ActWebhook || a.ActorJobID < 1 || a.ActorRunID < 1 || a.TargetRunID < 1 ||
		!raw.IsRepositoryName(a.Repository) || !inputDigest(a.LogDigest) || a.Refusals == nil {
		return fmt.Errorf("an attempt on run %d names no act of an actor job's log, no actor or no log digest", a.TargetRunID)
	}
	want := AttemptNoCall
	switch {
	case a.Accepted != nil && len(a.Refusals) > 0:
		want = AttemptContradictory
	case a.Accepted != nil:
		want = AttemptAccepted
	case len(a.Refusals) > 0:
		want = AttemptRefused
	case a.Call != nil:
		want = AttemptUnanswered
	}
	if a.Outcome != want {
		return fmt.Errorf("job %d's attempt on run %d is %q, but its lines make it %s", a.ActorJobID, a.TargetRunID, a.Outcome, want)
	}
	return nil
}

// WriteCancellationPolicy writes p to path in canonical JSON, through window.WriteFile's atomic
// replacement, and answers its SHA-256, the run header's cancellation_policy_digest, and its size.
func WriteCancellationPolicy(path string, p CancellationPolicy) (string, int64, error) {
	if err := p.validate(); err != nil {
		return "", 0, err
	}
	return WriteDocument("cancellation policy", path, p)
}

// ReadCancellationPolicy reads the cancellation policy path holds, strictly (readDocument), and
// answers it with its SHA-256. It refuses an unknown or a missing member, a null where a value is
// due, a policy with no workload revision, and parts that disagree with each other (validate).
func ReadCancellationPolicy(path string) (CancellationPolicy, string, error) {
	var p CancellationPolicy
	digest, err := readDocument("cancellation policy", path, &p)
	if err != nil {
		return CancellationPolicy{}, "", err
	}
	if err := p.validate(); err != nil {
		return CancellationPolicy{}, "", err
	}
	return p, digest, nil
}

// JobOutcomes is what the merge-group jobs of one recorded job name concluded, the counts an outcome
// rate is fitted from, among the jobs that ran: success, failure, other conclusions, and three kinds
// of cancel kept apart. A replacement cancel stopped a run the cancellation policy joins to an act,
// which the simulated queue makes again, so it is no outcome of the job; an unknown cancel is of a
// cancelled run the policy joins to no act, or to more than one, or a stop before the act's request;
// an independent cancel is a cancelled job of a run that did not conclude cancelled, such as one
// its own timeout-minutes cut off. Only an independent cancel is the job's own cancel rate.
type JobOutcomes struct {
	Repository         string
	Workflow           string
	Job                string
	Success            int
	Failure            int
	Other              int
	IndependentCancels int
	ReplacementCancels int
	UnknownCancels     int
}

// OutcomeCounts is the outcomes of the recorded merge-group jobs of in's project repositories that
// ran, by repository, workflow and job name, with the cancels policy's targets join to an act left
// out of the independent cancels (JobOutcomes).
func OutcomeCounts(in Inputs, policy CancellationPolicy) []JobOutcomes {
	targets := map[[2]any]CancelTarget{}
	for _, t := range policy.Targets {
		targets[[2]any{t.Repository, t.RunID}] = t
	}
	counts := map[[3]string]*JobOutcomes{}
	for _, repo := range projectRepositories(in) {
		r := in.Repositories[repo]
		for _, run := range r.Runs {
			if run.Event != "merge_group" {
				continue
			}
			target, named := targets[[2]any{repo, run.ID}]
			joined := named && target.Join == JoinJoined && target.RunAttempt == run.Attempt
			for _, job := range r.Jobs[run.ID] {
				if job.Attempt != run.Attempt || !job.Ran() || job.Conclusion == nil {
					continue
				}
				key := [3]string{repo, run.Path, job.Name}
				o := counts[key]
				if o == nil {
					o = &JobOutcomes{Repository: repo, Workflow: run.Path, Job: job.Name}
					counts[key] = o
				}
				switch *job.Conclusion {
				case "success":
					o.Success++
				case "failure":
					o.Failure++
				case "cancelled":
					switch {
					case joined && !slices.ContainsFunc(target.NoObservation, func(g JobGap) bool { return g.JobID == job.ID && g.Reason == reasonBeforeRequest }):
						o.ReplacementCancels++
					case run.Conclusion == "cancelled" || joined:
						o.UnknownCancels++
					default:
						o.IndependentCancels++
					}
				default:
					o.Other++
				}
			}
		}
	}
	out := make([]JobOutcomes, 0, len(counts))
	for _, key := range slices.SortedFunc(maps.Keys(counts), func(a, b [3]string) int {
		return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1]), strings.Compare(a[2], b[2]))
	}) {
		out = append(out, *counts[key])
	}
	return out
}

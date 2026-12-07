package capacity

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// `legion-sim capacity sources` writes API-contract v18's event-source manifest (EventSources): where
// each recorded event of the replayed span comes from, and how it scales when the arrival manifest's
// copies replace the recorded ready pull requests. Its wire is v18's exactly: the document holds
// schema_version, source_digest (the capacity input's SHA-256), producer_revision and sources, and a
// source holds source_id, source_kind, event_name, workflow_paths, source_event_ids, scaling_rule,
// rule_parameters, evidence_ref, recorded_count and coverage_complete. v18 leaves rule_parameters'
// shape open, so it carries the rest: the source's repository, the other inputs' digests and the
// span, the rule's basis, an explicit bound, a selected pull request's offsets, a class's triggers,
// what the candidate workload makes of the class, and each fact the source lacks. It is one JSON
// object in canonical key order (document.go) whose SHA-256 is the run header's
// event_source_manifest_digest (event contract v19). Each recorded (workflow, event) class of each
// project repository becomes one source for each way its runs are played, so the sources of a class
// hold its every recorded run once; each recorded queue-settings change and each jump the record's
// exit order shows is a queue source; a class the candidate adds is a source of no recorded run, and
// a class no rule knows stays a source whose kind is unknown. No class silently disappears.

// EventSourcesVersion is the event-source manifest's schema_version, API-contract v18's for every
// replay input document.
const EventSourcesVersion = 1

// The source kinds of API-contract v18's event-source manifest.
const (
	SourceSelectedPR    = "selected_pr"
	SourceOutsidePR     = "outside_pr"
	SourceBranchPush    = "branch_push"
	SourceSchedule      = "schedule"
	SourceManual        = "manual"
	SourceWorkflowChain = "workflow_chain"
	SourceQueue         = "queue"
	SourceCarryIn       = "carry_in"
)

// The scaling rules of API-contract v18's event-source manifest.
const (
	ScaleArrivalCopy        = "arrival_copy"
	ScaleOnceAtRecordedTime = "once_at_recorded_time"
	ScaleParentCompletion   = "parent_completion"
	ScaleSimulatedQueue     = "simulated_queue"
	ScaleExplicitBound      = "explicit_bound"
)

// The events of the queue sources, which are no workflow's: a recorded change of a queue's settings
// and a jump the record's exit order shows, as event contract v19 names their records.
const (
	EventSettingsChanged = "settings_changed"
	EventJump            = "jump"
)

// The capacity modes a source plays in, as event contract v19's header names them.
const (
	modeCandidate           = "candidate"
	modeRecordedSchedule    = "recorded_schedule"
	modeSimulatedHistorical = "simulated_historical"
)

var everyMode = []string{modeCandidate, modeRecordedSchedule, modeSimulatedHistorical}

// The states of a class's trigger at a workload revision: the revision's workflow holds it, does
// not hold it (or the workflow), or the input cannot say.
const (
	TriggerHeld    = "held"
	TriggerAbsent  = "absent"
	TriggerUnknown = "unknown"
)

// What the candidate workload's workflows make of a class: they keep it, remove it, add it (a class
// no recorded run is of), or the input cannot say.
const (
	ClassKept    = "kept"
	ClassRemoved = "removed"
	ClassAdded   = "added"
	ClassUnknown = "unknown"
)

// The artifacts an evidence_ref names for the three local inputs of the manifest, none of them yet
// a published Dispatch artifact: each is named by its kind, its own format version, and its SHA-256.
const (
	artifactArrivalManifest = "arrival-manifest"
	artifactCapacityInput   = "capacity-input"
	artifactWindow          = "window"
)

// unclassifiedKind stands in a source_id for the kind of a class no rule knows.
const unclassifiedKind = "unclassified"

// callerTrigger is the trigger of a reusable workflow: it makes no run of its own, and its jobs run
// in the run of the workflow that calls it, whose class they take.
const callerTrigger = "workflow_call"

// activityMergeQueueMerge is the activity type GitHub records for a merge queue's push to its base.
const activityMergeQueueMerge = "merge_queue_merge"

// queueBranchPrefix is the prefix of the branches GitHub's merge queue builds its groups on.
const queueBranchPrefix = "gh-readonly-queue/"

// SourceRule is one way a recorded event is played: its source kind, its scaling rule, and the
// basis of the rule, which is the evidence once_at_recorded_time needs that the event is
// independent of the target arrivals.
type SourceRule struct {
	Kind    string
	Scaling string
	Basis   string
}

// The rules a recorded event is classified by (classifyRun, queueSources). Each (kind, scaling)
// pair is one rule.
var (
	ruleSelectedPR = SourceRule{SourceSelectedPR, ScaleArrivalCopy,
		"a selected pull request's event follows each of its copies, at its recorded offset from the pull request's ready second"}
	ruleOutsidePR = SourceRule{SourceOutsidePR, ScaleExplicitBound,
		"the run is of no selected pull request, so no copy repeats it, and the record does not show whether the target arrivals change its pull request's events"}
	ruleCarryIn = SourceRule{SourceCarryIn, ScaleOnceAtRecordedTime,
		"the run was created before simulation_from: it is the record's state at the start, which no arrival of the span changes"}
	rulePushByQueue = SourceRule{SourceBranchPush, ScaleSimulatedQueue,
		"a push the merge queue made, to a gh-readonly-queue branch or to the default branch as a merge queue merge, is the simulated queue's"}
	ruleCopiedPush = SourceRule{SourceBranchPush, ScaleArrivalCopy,
		"a push to a selected pull request's head branch follows each of its copies, at its recorded offset from the pull request's ready second"}
	ruleIndependentPush = SourceRule{SourceBranchPush, ScaleOnceAtRecordedTime,
		"the push is to a branch that is no open pull request's head, no merge group's and not the default branch: neither a copy nor the simulated queue pushes to it"}
	ruleBoundedPush = SourceRule{SourceBranchPush, ScaleExplicitBound,
		"the record does not show whether the target arrivals change the push"}
	ruleSchedule = SourceRule{SourceSchedule, ScaleOnceAtRecordedTime,
		"GitHub starts a scheduled run from its cron at calendar times, whatever the arrivals: a historical run stands at its recorded time, and the cron strings at each workload revision give a candidate's"}
	ruleManual = SourceRule{SourceManual, ScaleExplicitBound,
		"the record keeps no actor or cause of a dispatch, so whether the target arrivals change it is not known"}
	ruleChain = SourceRule{SourceWorkflowChain, ScaleParentCompletion,
		"a workflow_run run starts once, at the replayed completion of the parent run its trigger names"}
	ruleMergeGroup = SourceRule{SourceQueue, ScaleSimulatedQueue,
		"a merge group's run is the simulated queue's, which builds each group"}
	ruleQueueDelete = SourceRule{SourceQueue, ScaleSimulatedQueue,
		"the deletion of a gh-readonly-queue branch is the simulated queue's, which removes each group"}
	ruleBoundedDelete = SourceRule{SourceBranchPush, ScaleExplicitBound,
		"the record does not show whether the target arrivals change the deletion"}
	ruleSettings = SourceRule{SourceQueue, ScaleOnceAtRecordedTime,
		"a queue settings change is the repository's own act, at the time its settings history records, whatever the arrivals"}
	ruleJump = SourceRule{SourceQueue, ScaleOnceAtRecordedTime,
		"a jump is read from the record's exit order, a stay that left ahead of an entry standing before it, and plays at its recorded time in recorded_schedule mode alone, under the fifo order with no fitted models: the simulated modes record jump inference as disabled"}
)

var pullRequestRules = []SourceRule{ruleSelectedPR, ruleOutsidePR, ruleCarryIn}

// eventRules is every rule an event of each name may be classified by: each workflow event's, and
// the two queue events' of the window.
var eventRules = map[string][]SourceRule{
	"pull_request":        pullRequestRules,
	"pull_request_review": pullRequestRules,
	"pull_request_target": pullRequestRules,
	"push":                {ruleCopiedPush, ruleIndependentPush, rulePushByQueue, ruleBoundedPush, ruleCarryIn},
	"schedule":            {ruleSchedule, ruleCarryIn},
	"workflow_dispatch":   {ruleManual, ruleCarryIn},
	"workflow_run":        {ruleChain, ruleCarryIn},
	"merge_group":         {ruleMergeGroup, ruleCarryIn},
	"delete":              {ruleQueueDelete, ruleBoundedDelete, ruleCarryIn},
	EventSettingsChanged:  {ruleSettings},
	EventJump:             {ruleJump},
}

// addedRules is the rule of a class the candidate adds, of which the record holds no run: its runs
// are the candidate's selection over the span's events of its name, which come from these sources.
var addedRules = map[string]SourceRule{
	"pull_request":        ruleSelectedPR,
	"pull_request_review": ruleSelectedPR,
	"pull_request_target": ruleSelectedPR,
	"push":                ruleCopiedPush,
	"schedule":            ruleSchedule,
	"workflow_dispatch":   ruleManual,
	"workflow_run":        ruleChain,
	"merge_group":         ruleMergeGroup,
	"delete":              ruleQueueDelete,
}

// EventSourceRules is every rule by which an event of the name is played, the rules
// BuildEventSources classifies each recorded event of it by; callerClass says the event is
// workflow_call, which makes no run of its own and takes its caller's class. An event no rule knows
// is refused: its runs are unclassified, and the source that holds them is incomplete.
func EventSourceRules(event string) (rules []SourceRule, callerClass bool, err error) {
	if event == callerTrigger {
		return nil, true, nil
	}
	rules, known := eventRules[event]
	if !known {
		return nil, false, fmt.Errorf("no source rule knows the event %q", event)
	}
	return slices.Clone(rules), false, nil
}

// EventSources is API-contract v18's event-source manifest: the SHA-256 of the capacity input its
// sources were classified from (SourceDigest), the build's commit, and each source.
type EventSources struct {
	ProducerRevision string        `json:"producer_revision"`
	SchemaVersion    int           `json:"schema_version"`
	SourceDigest     string        `json:"source_digest"`
	Sources          []EventSource `json:"sources"`
}

// EventSource is one source of API-contract v18's sources array: the recorded events of one class
// of one repository that are played by one rule, by their ids. A workflow class is one workflow
// path and one event; a queue class is one of the queue events, of no workflow. SourceKind is null
// for a class no rule knows. CoverageComplete says the record holds every event of the source over
// the span and every fact its rule reads (RuleParameters.Incomplete names each it lacks).
type EventSource struct {
	CoverageComplete bool           `json:"coverage_complete"`
	EventName        string         `json:"event_name"`
	EvidenceRef      EvidenceRef    `json:"evidence_ref"`
	RecordedCount    int            `json:"recorded_count"`
	RuleParameters   RuleParameters `json:"rule_parameters"`
	ScalingRule      string         `json:"scaling_rule"`
	SourceEventIDs   []string       `json:"source_event_ids"`
	SourceID         string         `json:"source_id"`
	SourceKind       *string        `json:"source_kind"`
	WorkflowPaths    []string       `json:"workflow_paths"`
}

// EvidenceRef is API-contract v18's evidence_ref: the files the evidence is in, each an artifact at a
// fixed version with its sha256: digest, and Digest, sha256: over the RFC 8785 canonical JSON of the
// files array.
type EvidenceRef struct {
	Digest string         `json:"digest"`
	Files  []EvidenceFile `json:"files"`
}

// EvidenceFile is one file of an evidence_ref.
type EvidenceFile struct {
	Artifact string `json:"artifact"`
	Digest   string `json:"digest"`
	Version  string `json:"version"`
}

// RuleParameters is what a source's rule reads beside its events, the members API-contract v18
// leaves to rule_parameters: the source's repository; the digests of the window and the arrival
// manifest it was written with (the capacity input's is the document's source_digest) and the span
// [SimulationFrom, SimulationEnd), the window's [from, to + after); the capacity modes it plays in;
// the rule's basis; an explicit bound (null for any other rule, and for a class the candidate adds,
// whose bound the record cannot give); each recorded run of a selected pull request with its offset
// from the ready second (arrival_copy); the class's trigger at each workload revision (a schedule's
// crons, a workflow_run chain's parent workflows and types); each queue event with its time; what
// the candidate's workflows make of a workflow class (null for a queue class, and where the input
// names no candidate head); and each fact the source lacks.
type RuleParameters struct {
	ArrivalManifestDigest string          `json:"arrival_manifest_digest"`
	Basis                 string          `json:"basis"`
	Bound                 *SourceBound    `json:"bound"`
	Candidate             *CandidateClass `json:"candidate"`
	Copies                []CopiedEvent   `json:"copies"`
	Incomplete            []string        `json:"incomplete"`
	Modes                 []string        `json:"modes"`
	QueueEvents           []QueueEvent    `json:"queue_events"`
	Repository            string          `json:"repository"`
	SimulationEnd         time.Time       `json:"simulation_end"`
	SimulationFrom        time.Time       `json:"simulation_from"`
	Triggers              []TriggerAt     `json:"triggers"`
	WindowDigest          string          `json:"window_digest"`
}

// SourceBound is an explicit conservative bound, in the shape of API-contract v18's bounded
// contribution: at most Value runs over Interval, never zero, with the justification of the bound
// and how it is reckoned.
type SourceBound struct {
	Interval      Interval `json:"interval"`
	Justification string   `json:"justification"`
	Value         int      `json:"value"`
}

// Interval is a half-open UTC interval [Start, End).
type Interval struct {
	End   time.Time `json:"end"`
	Start time.Time `json:"start"`
}

// CopiedEvent is one recorded run of a selected pull request: its creation, the pull request's ready
// second, and the offset between them (signed nanoseconds), at which it follows each copy's arrival.
type CopiedEvent struct {
	CreatedAt   time.Time `json:"created_at"`
	OffsetNS    int64     `json:"offset_ns"`
	PullRequest string    `json:"pull_request"`
	ReadyAt     time.Time `json:"ready_at"`
	RunID       string    `json:"run_id"`
}

// TriggerAt is a class's trigger at one workload revision: each historical revision its runs stood
// at, and the candidate's (Candidate), held with its cron strings or its parent workflows and
// activity types, absent, or unknown with why.
type TriggerAt struct {
	Candidate bool     `json:"candidate"`
	Crons     []string `json:"crons"`
	Evidence  string   `json:"evidence"`
	Revision  string   `json:"revision"`
	Status    string   `json:"status"`
	Types     []string `json:"types"`
	Workflows []string `json:"workflows"`
}

// QueueEvent is one event of a queue source: its id, as source_event_ids names it, and its time.
type QueueEvent struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

// CandidateClass is what the candidate head's workflows make of a workflow class: kept, removed or
// added, or unknown, with the evidence; and, where the input does not hold the candidate's whole set
// of workflows, why, since a class they add is then not known (UnknownAdditions, empty where it
// holds them).
type CandidateClass struct {
	Change           string `json:"change"`
	Evidence         string `json:"evidence"`
	Revision         string `json:"revision"`
	UnknownAdditions string `json:"unknown_additions"`
}

// eventSourceID is the identity of the source of a class's events under one rule: the repository,
// the workflow path and the event (the event alone for a queue class), the kind and the scaling.
func eventSourceID(repository, path, event, kind, scaling string) string {
	class := path + "#" + event
	if path == "" {
		class = event
	}
	return repository + ":" + class + ":" + kind + ":" + scaling
}

// newEvidenceRef is the evidence_ref of files, in artifact order, with its digest.
func newEvidenceRef(files ...EvidenceFile) EvidenceRef {
	slices.SortFunc(files, func(a, b EvidenceFile) int { return strings.Compare(a.Artifact, b.Artifact) })
	return EvidenceRef{Digest: evidenceDigest(files), Files: files}
}

// localEvidence names a local input that is not yet a published artifact: its kind, its own format
// version and its SHA-256.
func localEvidence(artifact string, version int, digest string) EvidenceFile {
	return EvidenceFile{Artifact: artifact, Digest: "sha256:" + digest, Version: strconv.Itoa(version)}
}

// evidenceDigest is sha256: over the RFC 8785 canonical JSON of files: an array of objects, each with
// its members in code-point order and no white space.
func evidenceDigest(files []EvidenceFile) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, f := range files {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"artifact":`)
		writeCanonicalString(&b, f.Artifact)
		b.WriteString(`,"digest":`)
		writeCanonicalString(&b, f.Digest)
		b.WriteString(`,"version":`)
		writeCanonicalString(&b, f.Version)
		b.WriteByte('}')
	}
	b.WriteByte(']')
	sum := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// writeCanonicalString writes s as RFC 8785 serializes a string, as ECMAScript's JSON.stringify
// does: `"` and `\` escaped, U+0008, U+0009, U+000A, U+000C and U+000D as \b, \t, \n, \f and \r,
// every other character below U+0020 as \u00xx in lower-case hex, and every other one as itself.
func writeCanonicalString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20:
			fmt.Fprintf(b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// validate holds an evidence_ref this build writes to v18's shape (check), with its files in artifact
// order, each named once.
func (e EvidenceRef) validate() error {
	if !ascending(e.Files, func(a, b EvidenceFile) int { return strings.Compare(a.Artifact, b.Artifact) }) {
		return errors.New("its evidence_ref's files are out of their order")
	}
	return e.check()
}

// check holds an evidence_ref to v18's shape, as every reader of one does: one file or more, each an
// artifact at a fixed version with its sha256: digest, and a digest that is the RFC 8785 digest of
// its files as they stand, computed again here. A file with no version, or a null one, never reaches
// it: the strict decode refuses that member.
func (e EvidenceRef) check() error {
	if len(e.Files) == 0 {
		return errors.New("its evidence_ref names no file")
	}
	for _, f := range e.Files {
		digest, sha := strings.CutPrefix(f.Digest, "sha256:")
		if f.Artifact == "" || f.Version == "" || !sha || !inputDigest(digest) || strings.ToLower(digest) != digest {
			return fmt.Errorf("its evidence_ref's file %q has no fixed version or no sha256: digest", f.Artifact)
		}
	}
	if e.Digest != evidenceDigest(e.Files) {
		return errors.New("its evidence_ref's digest is not that of its files")
	}
	return nil
}

// spanRuns is each recorded run of r created in [from, end), once, as its first attempt, in id
// order: a re-run attempt is the same event's run, and a run created outside the span is no event
// of it.
func spanRuns(r *raw.CapacityRepository, from, end time.Time) []raw.Run {
	first := map[int64]raw.Run{}
	for _, run := range r.Runs {
		if held, seen := first[run.ID]; !seen || run.Attempt < held.Attempt {
			first[run.ID] = run
		}
	}
	runs := []raw.Run{}
	for _, id := range slices.Sorted(maps.Keys(first)) {
		if run := first[id]; !run.Created.Before(from) && run.Created.Before(end) {
			runs = append(runs, run)
		}
	}
	return runs
}

// classKey is one recorded (workflow, event) class of a repository.
type classKey struct{ repository, path, event string }

func compareClasses(a, b classKey) int {
	return cmp.Or(strings.Compare(a.repository, b.repository), strings.Compare(a.path, b.path), strings.Compare(a.event, b.event))
}

// classifiedRun is a recorded run with its rule, the selected pull request whose copies it follows
// (arrival_copy), and why its dependence on the arrivals is not known (explicit_bound).
type classifiedRun struct {
	run    raw.Run
	rule   SourceRule
	source *ManifestSource
	cause  string
}

// sourcesBuilder is what writing the sources reads: the span, the three inputs' digests, the
// arrival manifest's repository and its sources by number, and the arrival multiplicity an explicit
// bound scales by.
type sourcesBuilder struct {
	from, end      time.Time
	inputDigest    string
	windowDigest   string
	manifestDigest string
	repository     string
	selected       map[int]ManifestSource
	multiplicity   int
	target, n      int
}

// selectedOf is the selected pull request whose copies a run of repository follows: the earliest
// arriving of the manifest's sources the run names.
func (b *sourcesBuilder) selectedOf(repository string, run raw.Run) (ManifestSource, bool) {
	var best ManifestSource
	found := false
	if repository != b.repository {
		return best, false
	}
	for _, number := range run.PullRequests {
		if s, held := b.selected[number]; held && (!found || compareArrivals(s, best) < 0) {
			best, found = s, true
		}
	}
	return best, found
}

// classifyRun is the rule a recorded run of repository is played by. A run created before
// simulation_from is carry-in, whatever its event. A pull request event of a selected pull request
// follows its copies, and one of any other pull request takes a bound. A push the merge queue made
// is the simulated queue's, a push to a selected pull request's head follows its copies, a push to a
// branch no open pull request heads, no group's and not the default branch is independent, and any
// other push takes a bound. A schedule stands at its recorded time, a dispatch takes a bound, a
// workflow_run run follows its parent, and a merge group's run and the deletion of a group's branch
// are the simulated queue's. An event no rule knows is refused.
func (b *sourcesBuilder) classifyRun(repository string, r *raw.CapacityRepository, run raw.Run) (classifiedRun, error) {
	c := classifiedRun{run: run}
	if _, _, err := EventSourceRules(run.Event); err != nil {
		return c, err
	}
	if run.Created.Before(b.from) {
		c.rule = ruleCarryIn
		return c, nil
	}
	switch run.Event {
	case "pull_request", "pull_request_review", "pull_request_target":
		if s, held := b.selectedOf(repository, run); held {
			c.rule, c.source = ruleSelectedPR, &s
		} else if len(run.PullRequests) > 0 {
			c.rule, c.cause = ruleOutsidePR, "of a pull request outside the ready population"
		} else {
			c.rule, c.cause = ruleOutsidePR, "naming no pull request"
		}
	case "push":
		base := r.DefaultBranch
		if base == "" {
			base = "main"
		}
		s, selected := b.selectedOf(repository, run)
		switch {
		case run.HeadBranch == base:
			i := slices.IndexFunc(r.Activity, func(a raw.Activity) bool { return a.Ref == "refs/heads/"+base && a.After == run.HeadSHA })
			switch {
			case i >= 0 && r.Activity[i].Type == activityMergeQueueMerge:
				c.rule = rulePushByQueue
			case i >= 0:
				c.rule, c.cause = ruleBoundedPush, "of a push to the default branch that its activity record names a "+r.Activity[i].Type+", not a merge queue merge"
			default:
				c.rule, c.cause = ruleBoundedPush, "of a push to the default branch that no entry of its activity record names"
			}
		case strings.HasPrefix(run.HeadBranch, queueBranchPrefix):
			c.rule = rulePushByQueue
		case selected:
			c.rule, c.source = ruleCopiedPush, &s
		case len(run.PullRequests) > 0:
			c.rule, c.cause = ruleBoundedPush, "of a push to the head branch of a pull request outside the ready population"
		default:
			c.rule = ruleIndependentPush
		}
	case "schedule":
		c.rule = ruleSchedule
	case "workflow_dispatch":
		c.rule, c.cause = ruleManual, "dispatched with no actor or cause the record keeps"
	case "workflow_run":
		c.rule = ruleChain
	case "merge_group":
		c.rule = ruleMergeGroup
	case "delete":
		if strings.HasPrefix(run.DisplayTitle, queueBranchPrefix) {
			c.rule = ruleQueueDelete
		} else {
			c.rule, c.cause = ruleBoundedDelete, "of the deletion of a branch the record does not name as a merge group's"
		}
	}
	if !slices.Contains(eventRules[run.Event], c.rule) {
		return c, fmt.Errorf("run %d: the rule %s/%s is none of the %s event's", run.ID, c.rule.Kind, c.rule.Scaling, run.Event)
	}
	return c, nil
}

// bound is the explicit bound of runs whose dependence on the arrivals is not known: as many as if
// each run scaled with the arrivals, its count times ⌈target/N⌉, the most copies a source has, over
// the span, with each run's cause counted.
func (b *sourcesBuilder) bound(runs []classifiedRun) *SourceBound {
	causes := map[string]int{}
	for _, run := range runs {
		causes[run.cause]++
	}
	var parts []string
	for _, cause := range slices.Sorted(maps.Keys(causes)) {
		parts = append(parts, fmt.Sprintf("%d %s %s", causes[cause], map[bool]string{true: "run", false: "runs"}[causes[cause] == 1], cause))
	}
	value := len(runs) * b.multiplicity
	return &SourceBound{Interval: Interval{End: b.end, Start: b.from}, Value: value,
		Justification: fmt.Sprintf("whether the target arrivals change these runs is not known (%s), so they are bounded as if each scaled with the arrivals: %d × ⌈%d/%d⌉ = %d runs over the span",
			strings.Join(parts, ", "), len(runs), b.target, b.n, value)}
}

// params is the rule parameters every source of repository starts from under rule.
func (b *sourcesBuilder) params(repository, basis string) RuleParameters {
	return RuleParameters{ArrivalManifestDigest: b.manifestDigest, Basis: basis, Copies: []CopiedEvent{}, Incomplete: []string{},
		Modes: slices.Clone(everyMode), QueueEvents: []QueueEvent{}, Repository: repository, SimulationEnd: b.end, SimulationFrom: b.from,
		Triggers: []TriggerAt{}, WindowDigest: b.windowDigest}
}

// runEvidence is the evidence_ref of a workflow class's source: its runs are the capacity input's,
// classified by the arrival manifest's selection over the window's span.
func (b *sourcesBuilder) runEvidence() EvidenceRef {
	return newEvidenceRef(localEvidence(artifactArrivalManifest, ManifestVersion, b.manifestDigest),
		localEvidence(artifactCapacityInput, InputVersion, b.inputDigest), localEvidence(artifactWindow, window.Format, b.windowDigest))
}

// BuildEventSources writes the event-source manifest of the window w (whose file's digest is
// windowDigest), the capacity input in (inputDigest) and the arrival manifest m (manifestDigest),
// recording producer, the build's commit. It refuses inputs that do not belong together: a capacity
// input or a manifest of another window, an input whose reach is not the window's, a cohort outside
// the span, a manifest of a repository whose project runs the input does not hold or that is not the
// input's census repository, and a repository whose capacity reads did not finish, since its classes
// are not known. Each run of each project repository created in the input's reach [from − before,
// to + after) is classified (classifyRun); a class's runs are one source for each rule they take, and
// a class no rule knows is one source of unknown kind. A schedule's and a workflow_run chain's
// trigger is read at each revision its runs stood at and at the candidate's; each class says what
// the candidate's workflows make of it, and each class they add is a source of no recorded run. Each
// queue settings change and each jump the window's record shows in the span is a queue source
// (queueSources). A fact the input lacks is named in the source that reads it; none is filled.
func BuildEventSources(w window.Window, windowDigest string, in Inputs, inputDigest string, m Manifest, manifestDigest, producer string) (EventSources, error) {
	from, end := w.From.UTC(), w.End().UTC()
	switch {
	case in.WindowDigest != windowDigest:
		return EventSources{}, fmt.Errorf("the capacity input was built from the window %s, not this one (%s)", in.WindowDigest, windowDigest)
	case m.WindowDigest != windowDigest:
		return EventSources{}, fmt.Errorf("the arrival manifest was drawn from the window %s, not this one (%s)", m.WindowDigest, windowDigest)
	case !in.From.Equal(w.From.Add(-time.Duration(w.Before))) || !in.End.Equal(end):
		return EventSources{}, fmt.Errorf("the capacity input reaches [%s, %s), which is not the window's reach", in.From.Format(time.RFC3339), in.End.Format(time.RFC3339))
	case m.CohortFrom.Before(from) || m.CohortEnd.After(end):
		return EventSources{}, fmt.Errorf("the arrival manifest's cohort [%s, %s) is not inside the span [%s, %s)", m.CohortFrom.Format(time.RFC3339),
			m.CohortEnd.Format(time.RFC3339), from.Format(time.RFC3339), end.Format(time.RFC3339))
	}
	projects := projectRepositories(in)
	b := &sourcesBuilder{from: from, end: end, inputDigest: inputDigest, windowDigest: windowDigest, manifestDigest: manifestDigest,
		repository: m.Sources[0].Repository, selected: map[int]ManifestSource{}, multiplicity: (m.Target + m.N - 1) / m.N, target: m.Target, n: m.N}
	switch {
	case !slices.Contains(projects, b.repository):
		return EventSources{}, fmt.Errorf("the arrival manifest's sources are of %s, whose runs the capacity input does not hold as a project's", b.repository)
	case in.CensusRepository != "" && in.CensusRepository != b.repository:
		return EventSources{}, fmt.Errorf("the arrival manifest's sources are of %s, and the capacity input's census repository is %s", b.repository, in.CensusRepository)
	}
	for _, repo := range slices.Sorted(maps.Keys(in.Repositories)) {
		occupancy := slices.ContainsFunc(in.OccupancyRepositories, func(o raw.OccupancyRepository) bool { return o.Repository == repo })
		if r := in.Repositories[repo]; r != nil && r.Coverage == nil && !occupancy {
			return EventSources{}, fmt.Errorf("the capacity reads of %s did not finish, so its recorded classes are not known, and a manifest without them would drop them", repo)
		}
	}
	for _, s := range m.Sources {
		b.selected[s.Number] = s
	}
	s := EventSources{ProducerRevision: producer, SchemaVersion: EventSourcesVersion, SourceDigest: inputDigest, Sources: []EventSource{}}
	placement, err := placeWorkload(in, selection.WorkloadHistorical)
	if err != nil {
		placement = workloadPlacement{placed: map[string]map[int64]string{}, unplaced: map[string]map[int64]string{}}
	}
	for _, repo := range projects {
		r := in.Repositories[repo]
		candidate := r.Coverage.CandidateRevision
		if !raw.IsCommitSHA(candidate) {
			candidate = ""
		}
		at := newRevisionEvidence(newCancelRecord(repo, r, in.Selection[repo], placement),
			workloadPlacement{candidate: candidate != "", revisions: []string{candidate}})
		classes := map[classKey][]classifiedRun{}
		for _, run := range spanRuns(r, in.From, end) {
			key := classKey{repo, run.Path, run.Event}
			if _, _, err := EventSourceRules(run.Event); err != nil {
				classes[key] = append(classes[key], classifiedRun{run: run, cause: err.Error()})
				continue
			}
			c, err := b.classifyRun(repo, r, run)
			if err != nil {
				return EventSources{}, err
			}
			classes[key] = append(classes[key], c)
		}
		keys := slices.SortedFunc(maps.Keys(classes), compareClasses)
		reading := readCandidate(at, repo, candidate, keys)
		for _, key := range keys {
			runs := classes[key]
			if runs[0].rule == (SourceRule{}) {
				s.Sources = append(s.Sources, b.unclassified(key, runs, reading.class(key)))
				continue
			}
			byRule := map[SourceRule][]classifiedRun{}
			for _, c := range runs {
				byRule[c.rule] = append(byRule[c.rule], c)
			}
			for rule, ruled := range byRule {
				s.Sources = append(s.Sources, b.source(at, placement, key, rule, ruled, candidate, reading.class(key)))
			}
		}
		if reading != nil {
			for _, added := range reading.added {
				s.Sources = append(s.Sources, b.added(at, added, candidate, reading.addedClass(added)))
			}
		}
		s.Sources = append(s.Sources, b.queueSources(w, repo)...)
	}
	slices.SortFunc(s.Sources, func(a, b EventSource) int { return strings.Compare(a.SourceID, b.SourceID) })
	if err := s.validate(); err != nil {
		return EventSources{}, err
	}
	return s, s.AccountsFor(w, windowDigest, in, inputDigest)
}

// source is the source of a workflow class's runs under one rule.
func (b *sourcesBuilder) source(at *revisionEvidence, placement workloadPlacement, key classKey, rule SourceRule, runs []classifiedRun, candidate string,
	class *CandidateClass) EventSource {
	src := EventSource{CoverageComplete: true, EventName: key.event, EvidenceRef: b.runEvidence(), RecordedCount: len(runs), ScalingRule: rule.Scaling,
		SourceEventIDs: []string{}, SourceID: eventSourceID(key.repository, key.path, key.event, rule.Kind, rule.Scaling), SourceKind: &rule.Kind,
		WorkflowPaths: []string{key.path}, RuleParameters: b.params(key.repository, rule.Basis)}
	params := &src.RuleParameters
	params.Candidate = class
	for _, c := range runs {
		src.SourceEventIDs = append(src.SourceEventIDs, strconv.FormatInt(c.run.ID, 10))
		if c.source != nil {
			params.Copies = append(params.Copies, CopiedEvent{CreatedAt: c.run.Created.UTC(), OffsetNS: int64(c.run.Created.Sub(c.source.ReadyAt)),
				PullRequest: c.source.ID(), ReadyAt: c.source.ReadyAt.UTC(), RunID: strconv.FormatInt(c.run.ID, 10)})
		}
	}
	slices.SortFunc(src.SourceEventIDs, compareDecimalIDs)
	slices.SortFunc(params.Copies, compareCopies)
	if rule.Scaling == ScaleExplicitBound {
		params.Bound = b.bound(runs)
	}
	if rule.Kind == SourceSchedule || rule.Kind == SourceWorkflowChain {
		revisions := map[string]bool{}
		for _, c := range runs {
			if revision, placed := placement.placed[key.repository][c.run.ID]; placed {
				revisions[revision] = true
				continue
			}
			reason := placement.unplaced[key.repository][c.run.ID]
			if reason == "" {
				reason = "no recorded run of the capacity input stands at a known workflow revision"
			}
			params.Incomplete = append(params.Incomplete, fmt.Sprintf("run %d's workflow revision is not known, so its trigger is not read: %s", c.run.ID, reason))
		}
		params.Triggers = triggersAt(at, key, slices.Sorted(maps.Keys(revisions)), candidate)
	}
	b.complete(&src)
	return src
}

// triggersAt is a class's trigger at each historical revision, in revision order, and at the
// candidate's, last.
func triggersAt(at *revisionEvidence, key classKey, revisions []string, candidate string) []TriggerAt {
	triggers := []TriggerAt{}
	for _, revision := range revisions {
		triggers = append(triggers, triggerAt(at, key.path, key.event, revision))
	}
	if candidate != "" {
		t := triggerAt(at, key.path, key.event, candidate)
		t.Candidate = true
		triggers = append(triggers, t)
	}
	return triggers
}

// complete names each trigger the source reads that is unknown, and a schedule or chain that reads
// none, among the facts it lacks, and sets its coverage from them.
func (b *sourcesBuilder) complete(src *EventSource) {
	params := &src.RuleParameters
	for _, t := range params.Triggers {
		if t.Status == TriggerUnknown {
			params.Incomplete = append(params.Incomplete, fmt.Sprintf("its trigger at %s is not known: %s", t.Revision, t.Evidence))
		}
	}
	if kind := src.SourceKind; kind != nil && (*kind == SourceSchedule || *kind == SourceWorkflowChain) && len(params.Triggers) == 0 {
		params.Incomplete = append(params.Incomplete, "it reads its trigger at no revision")
	}
	slices.Sort(params.Incomplete)
	params.Incomplete = slices.Compact(params.Incomplete)
	src.CoverageComplete = len(params.Incomplete) == 0
}

// unclassified is the source of a class of an event no rule knows: no kind, and the conservative
// bound of runs whose dependence on the arrivals is not known, incomplete with why.
func (b *sourcesBuilder) unclassified(key classKey, runs []classifiedRun, class *CandidateClass) EventSource {
	src := EventSource{EventName: key.event, EvidenceRef: b.runEvidence(), RecordedCount: len(runs), ScalingRule: ScaleExplicitBound,
		SourceEventIDs: []string{}, SourceID: eventSourceID(key.repository, key.path, key.event, unclassifiedKind, ScaleExplicitBound),
		WorkflowPaths:  []string{key.path},
		RuleParameters: b.params(key.repository, "no source rule knows the event, so the class's runs are bounded as runs whose dependence on the arrivals is not known")}
	for _, c := range runs {
		src.SourceEventIDs = append(src.SourceEventIDs, strconv.FormatInt(c.run.ID, 10))
	}
	slices.SortFunc(src.SourceEventIDs, compareDecimalIDs)
	src.RuleParameters.Candidate = class
	src.RuleParameters.Bound = b.bound(runs)
	src.RuleParameters.Incomplete = append(src.RuleParameters.Incomplete, runs[0].cause+": its runs are unclassified")
	b.complete(&src)
	return src
}

// added is the source of a class the candidate's workflows add, of which the record holds no run:
// the rule of its event (addedRules), with the candidate's trigger where its kind reads one. A class
// whose runs the simulated queue, the calendar or a parent makes is complete; one whose runs are the
// candidate's selection over the span's events of its name is not counted here and is incomplete,
// and a dispatch, or an event no rule knows, has no bound the record can give.
func (b *sourcesBuilder) added(at *revisionEvidence, key classKey, candidate string, class *CandidateClass) EventSource {
	rule, known := addedRules[key.event]
	if !known {
		rule = SourceRule{Kind: unclassifiedKind, Scaling: ScaleExplicitBound, Basis: "no source rule knows the event of the class the candidate adds"}
	}
	src := EventSource{EventName: key.event, EvidenceRef: b.runEvidence(), ScalingRule: rule.Scaling, SourceEventIDs: []string{},
		SourceID: eventSourceID(key.repository, key.path, key.event, rule.Kind, rule.Scaling), WorkflowPaths: []string{key.path},
		RuleParameters: b.params(key.repository, rule.Basis)}
	params := &src.RuleParameters
	params.Candidate = class
	if known {
		src.SourceKind = &rule.Kind
	}
	switch {
	case !known:
		params.Incomplete = append(params.Incomplete, fmt.Sprintf("no source rule knows the event %q, which the candidate adds", key.event))
	case rule.Kind == SourceSchedule || rule.Kind == SourceWorkflowChain:
		params.Triggers = triggersAt(at, key, nil, candidate)
	case rule.Scaling != ScaleSimulatedQueue:
		params.Incomplete = append(params.Incomplete, fmt.Sprintf("the record holds no run of a class the candidate adds: its runs are the candidate's selection over the span's %s events, which this source does not count", key.event))
	}
	b.complete(&src)
	return src
}

// queueSources is repository's queue sources of the window: one holding each change of its queues'
// settings in the span (settingsChanges), and one holding each jump its record's exit order shows
// in the span (inferredJumps), the latter played in recorded_schedule mode alone.
func (b *sourcesBuilder) queueSources(w window.Window, repository string) []EventSource {
	var sources []EventSource
	for _, q := range []struct {
		event  string
		rule   SourceRule
		events []QueueEvent
		modes  []string
	}{
		{EventSettingsChanged, ruleSettings, settingsChanges(w, repository, b.from, b.end), everyMode},
		{EventJump, ruleJump, inferredJumps(w, repository, b.from, b.end), []string{modeRecordedSchedule}},
	} {
		if len(q.events) == 0 {
			continue
		}
		src := EventSource{CoverageComplete: true, EventName: q.event, EvidenceRef: newEvidenceRef(localEvidence(artifactWindow, window.Format, b.windowDigest)),
			RecordedCount: len(q.events), ScalingRule: q.rule.Scaling, SourceEventIDs: []string{},
			SourceID: eventSourceID(repository, "", q.event, q.rule.Kind, q.rule.Scaling), SourceKind: &q.rule.Kind, WorkflowPaths: []string{},
			RuleParameters: b.params(repository, q.rule.Basis)}
		src.RuleParameters.Modes = slices.Clone(q.modes)
		src.RuleParameters.QueueEvents = q.events
		for _, e := range q.events {
			src.SourceEventIDs = append(src.SourceEventIDs, e.ID)
		}
		sources = append(sources, src)
	}
	return sources
}

// queueBranch is the base branch a repository's queue entry or settings are of: the one named, else
// the repository's base branch, else main.
func queueBranch(r *window.Repository, branch string) string {
	return cmp.Or(branch, r.BaseBranch, "main")
}

func compareQueueEvents(a, b QueueEvent) int {
	return cmp.Or(a.At.Compare(b.At), strings.Compare(a.ID, b.ID))
}

// settingsChanges is each change of the settings of repository's queues that the window's record
// shows in [from, end): a settings entry whose own time falls there. An entry with no time, or one
// before from, is the settings in force at the start, no change of the span. Its id is
// <repository>:<branch>@<time>.
func settingsChanges(w window.Window, repository string, from, end time.Time) []QueueEvent {
	r := w.Repositories[repository]
	if r == nil {
		return nil
	}
	var events []QueueEvent
	for _, settings := range r.QueueSettings {
		if settings.From.IsZero() || settings.From.Before(from) || !settings.From.Before(end) {
			continue
		}
		at := settings.From.UTC()
		events = append(events, QueueEvent{At: at, ID: repository + ":" + queueBranch(r, settings.Branch) + "@" + at.Format(time.RFC3339Nano)})
	}
	slices.SortFunc(events, compareQueueEvents)
	return slices.CompactFunc(events, func(a, b QueueEvent) bool { return a.ID == b.ID })
}

// inferredJumps is each jump repository's record shows in [from, end), as GitHub's queue rule reads
// one from the recorded exit order: a stay of this project that entered in the span and left, ahead
// of a stay of this project of the same base branch that entered before it, still stood when it
// entered, and left after it or never. Another project's entry is read over by no jump. Its id is
// <repository>#<number>@<entry>, and its time the stay's entry.
func inferredJumps(w window.Window, repository string, from, end time.Time) []QueueEvent {
	r := w.Repositories[repository]
	if r == nil {
		return nil
	}
	type stay struct {
		number          int
		branch          string
		entered, exited time.Time
	}
	var stays []stay
	for _, pull := range r.PullRequests {
		if pull.OtherProject {
			continue
		}
		for _, s := range pull.QueueStays {
			stays = append(stays, stay{pull.Number, queueBranch(r, pull.Base), s.Entered, s.Exited})
		}
	}
	var events []QueueEvent
	for _, s := range stays {
		if s.entered.IsZero() || s.exited.IsZero() || s.entered.Before(from) || !s.entered.Before(end) {
			continue
		}
		if slices.ContainsFunc(stays, func(e stay) bool {
			return e.number != s.number && e.branch == s.branch && !e.entered.IsZero() && e.entered.Before(s.entered) &&
				(e.exited.IsZero() || s.exited.Before(e.exited))
		}) {
			at := s.entered.UTC()
			events = append(events, QueueEvent{At: at, ID: repository + "#" + strconv.Itoa(s.number) + "@" + at.Format(time.RFC3339Nano)})
		}
	}
	slices.SortFunc(events, compareQueueEvents)
	return slices.CompactFunc(events, func(a, b QueueEvent) bool { return a.ID == b.ID })
}

// triggerAt is a class's trigger at revision, read from the workflow the input holds there: a
// schedule's crons, a workflow_run trigger's parent workflows and activity types, absent where the
// revision's workflows lack the file or the file the trigger, and unknown where the input cannot say.
func triggerAt(at *revisionEvidence, path, event, revision string) TriggerAt {
	t := TriggerAt{Crons: []string{}, Revision: revision, Types: []string{}, Workflows: []string{}}
	w, state, note := at.workflow(revision, path)
	switch state {
	case actHeld:
		trigger := w.Trigger(event)
		if trigger == nil {
			t.Status, t.Evidence = TriggerAbsent, fmt.Sprintf("%s, which has no %s trigger", note, event)
			return t
		}
		t.Status, t.Evidence = TriggerHeld, note
		switch event {
		case "schedule":
			t.Crons = append(t.Crons, trigger.Crons...)
			if len(t.Crons) == 0 {
				t.Status, t.Evidence = TriggerUnknown, note+", whose schedule names no cron"
			}
		case "workflow_run":
			t.Workflows = append(t.Workflows, trigger.Filters["workflows"]...)
			t.Types = append(t.Types, trigger.ActivityTypes()...)
			if len(t.Workflows) == 0 {
				t.Status, t.Evidence = TriggerUnknown, note+", whose workflow_run trigger names no workflow"
			}
		}
	case actAbsent:
		t.Status, t.Evidence = TriggerAbsent, fmt.Sprintf("the revision's workflows do not hold %s", path)
	case actListed:
		t.Status, t.Evidence = TriggerUnknown, note+", whose bytes the input does not hold"
	default:
		t.Status, t.Evidence = TriggerUnknown, note
	}
	return t
}

// candidateReading is what the candidate head's workflows make of a repository's classes: each
// recorded class's change, the classes they add, and, where the input does not hold their whole
// set, why not. It is nil where the input names no candidate head.
type candidateReading struct {
	revision string
	classes  map[classKey]CandidateClass
	added    []classKey
	evidence map[classKey]string
	unknown  string
}

func (c *candidateReading) class(key classKey) *CandidateClass {
	if c == nil {
		return nil
	}
	class := c.classes[key]
	return &class
}

func (c *candidateReading) addedClass(key classKey) *CandidateClass {
	return &CandidateClass{Change: ClassAdded, Evidence: c.evidence[key], Revision: c.revision, UnknownAdditions: c.unknown}
}

// readCandidate reads repository's candidate workflows at candidate for the recorded classes keys: a
// class whose workflow the candidate holds with its trigger is kept, one whose workflow or trigger it
// does not hold is removed, and one whose workflow the input cannot read there is unknown; each
// trigger of a workflow of the candidate's listing (or of its whole workflows) that no recorded run
// is of is added. A file of the candidate the input cannot read leaves the classes it adds unknown.
func readCandidate(at *revisionEvidence, repository, candidate string, keys []classKey) *candidateReading {
	if candidate == "" {
		return nil
	}
	c := &candidateReading{revision: candidate, classes: map[classKey]CandidateClass{}, evidence: map[classKey]string{}}
	var unknown []string
	var files []string
	if listing, listed := at.listings[candidate]; listed && listing.Unavailable == "" {
		for _, file := range listing.Files {
			files = append(files, file.Path)
		}
	} else if candidate == at.candidate {
		files = slices.Clone(at.paths[candidate])
	} else if listed {
		unknown = append(unknown, "the clone could not list the candidate's workflows: "+listing.Unavailable)
	} else {
		unknown = append(unknown, "the input holds no workflow listing of the candidate, nor its workflows whole")
	}
	recorded := map[classKey]bool{}
	for _, key := range keys {
		recorded[key] = true
	}
	slices.Sort(files)
	for _, path := range slices.Compact(files) {
		w, state, note := at.workflow(candidate, path)
		switch state {
		case actHeld:
			for _, trigger := range w.Triggers {
				key := classKey{repository, path, trigger.Event}
				if trigger.Event == callerTrigger || recorded[key] || c.evidence[key] != "" {
					continue
				}
				c.added = append(c.added, key)
				c.evidence[key] = fmt.Sprintf("%s, whose %s trigger no recorded run is of", note, trigger.Event)
			}
		case actAbsent:
		case actListed:
			unknown = append(unknown, fmt.Sprintf("%s, whose bytes the input does not hold", note))
		default:
			unknown = append(unknown, note)
		}
	}
	c.unknown = strings.Join(unknown, "; ")
	for _, key := range keys {
		class := CandidateClass{Revision: candidate, UnknownAdditions: c.unknown}
		w, state, note := at.workflow(candidate, key.path)
		switch {
		case state == actHeld && w.Trigger(key.event) != nil:
			class.Change, class.Evidence = ClassKept, fmt.Sprintf("%s, which holds the %s trigger", note, key.event)
		case state == actHeld:
			class.Change, class.Evidence = ClassRemoved, fmt.Sprintf("%s, which has no %s trigger", note, key.event)
		case state == actAbsent:
			class.Change, class.Evidence = ClassRemoved, "the candidate's workflows do not hold "+key.path
		case state == actListed:
			class.Change, class.Evidence = ClassUnknown, note+", whose bytes the input does not hold"
		default:
			class.Change, class.Evidence = ClassUnknown, note
		}
		c.classes[key] = class
	}
	slices.SortFunc(c.added, compareClasses)
	return c
}

func compareCopies(a, b CopiedEvent) int {
	return cmp.Or(a.ReadyAt.Compare(b.ReadyAt), strings.Compare(a.PullRequest, b.PullRequest), cmp.Compare(a.OffsetNS, b.OffsetNS),
		compareDecimalIDs(a.RunID, b.RunID))
}

// validCron says whether cron is a cron string of GitHub's schedule: five fields.
func validCron(cron string) bool { return len(strings.Fields(cron)) == 5 }

// validate holds an event-source manifest to v18's shape: its schema_version, its source_digest and
// producer_revision, and its sources in id order, each named once and each valid; every source names
// the same window, arrival manifest and span.
func (s EventSources) validate() error {
	if s.SchemaVersion != EventSourcesVersion {
		return fmt.Errorf("event-source manifest: schema_version %d, want %d", s.SchemaVersion, EventSourcesVersion)
	}
	if !inputDigest(s.SourceDigest) || s.ProducerRevision == "" {
		return errors.New("event-source manifest: source_digest must be a SHA-256, and producer_revision is empty")
	}
	if !ascending(s.Sources, func(a, b EventSource) int { return strings.Compare(a.SourceID, b.SourceID) }) {
		return errors.New("event-source manifest: sources out of their order, or one named twice")
	}
	for i, src := range s.Sources {
		if err := src.validate(); err != nil {
			return fmt.Errorf("event-source manifest: source %s: %w", src.SourceID, err)
		}
		first, params := s.Sources[0].RuleParameters, src.RuleParameters
		if i > 0 && (params.WindowDigest != first.WindowDigest || params.ArrivalManifestDigest != first.ArrivalManifestDigest ||
			!params.SimulationFrom.Equal(first.SimulationFrom) || !params.SimulationEnd.Equal(first.SimulationEnd)) {
			return fmt.Errorf("event-source manifest: source %s names another window, arrival manifest or span than %s", src.SourceID, s.Sources[0].SourceID)
		}
	}
	return nil
}

// validate holds a source to v18's kinds and scaling rules, to one of its event's rules
// (EventSourceRules) or, for an event no rule knows, to no kind and a bound; to its events
// (recorded_count of them, each once, in their order); to its rule's parameters (a selected pull
// request's copies at their offsets, an explicit bound of one run or more and no fewer than its runs
// over the span, a schedule's crons and a chain's parents at each revision, a queue source's events);
// to the candidate's change of its class; and its coverage to the facts it lacks.
func (src EventSource) validate() error {
	params := src.RuleParameters
	if !raw.IsRepositoryName(params.Repository) || !inputDigest(params.WindowDigest) || !inputDigest(params.ArrivalManifestDigest) || params.Basis == "" ||
		!isUTC(params.SimulationFrom) || !isUTC(params.SimulationEnd) || !params.SimulationFrom.Before(params.SimulationEnd) {
		return errors.New("its rule_parameters name no repository, input digests, basis or UTC span")
	}
	if err := src.EvidenceRef.validate(); err != nil {
		return err
	}
	if src.EventName == "" || slices.Contains(params.Incomplete, "") || !ascending(params.Incomplete, strings.Compare) || src.CoverageComplete != (len(params.Incomplete) == 0) {
		return errors.New("no event, or its coverage is not complete exactly where it lacks no fact, each named once in order")
	}
	queue := src.EventName == EventSettingsChanged || src.EventName == EventJump
	kind := unclassifiedKind
	rules, _, err := EventSourceRules(src.EventName)
	switch {
	case err != nil && (src.SourceKind != nil || src.ScalingRule != ScaleExplicitBound || src.CoverageComplete):
		return fmt.Errorf("%w, so it has no kind, takes explicit_bound and is incomplete", err)
	case err != nil:
	case src.SourceKind == nil:
		return errors.New("no source kind")
	case !slices.ContainsFunc(rules, func(r SourceRule) bool { return r.Kind == *src.SourceKind && r.Scaling == src.ScalingRule }):
		return fmt.Errorf("%s/%s is no rule of the %s event", *src.SourceKind, src.ScalingRule, src.EventName)
	default:
		kind = *src.SourceKind
	}
	path := ""
	if queue {
		if len(src.WorkflowPaths) != 0 || params.Candidate != nil {
			return errors.New("a queue source names a workflow or a candidate's change")
		}
	} else if len(src.WorkflowPaths) != 1 || src.WorkflowPaths[0] == "" {
		return errors.New("a workflow class names no one workflow path")
	} else {
		path = src.WorkflowPaths[0]
	}
	if src.SourceID != eventSourceID(params.Repository, path, src.EventName, kind, src.ScalingRule) {
		return errors.New("its source_id is not its class's and rule's")
	}
	added := params.Candidate != nil && params.Candidate.Change == ClassAdded
	if len(src.SourceEventIDs) != src.RecordedCount || (src.RecordedCount == 0) != added {
		return errors.New("recorded_count is not the count of its events, or none where its class is not one the candidate adds")
	}
	if err := src.validateEvents(queue); err != nil {
		return err
	}
	if c := params.Candidate; c != nil && (!slices.Contains([]string{ClassKept, ClassRemoved, ClassAdded, ClassUnknown}, c.Change) || !raw.IsCommitSHA(c.Revision) || c.Evidence == "") {
		return errors.New("its candidate change is no kept, removed, added or unknown class at a revision, with its evidence")
	}
	switch b := params.Bound; {
	case (src.ScalingRule == ScaleExplicitBound) != (b != nil) && !(added && b == nil && !src.CoverageComplete):
		return errors.New("a bound is given exactly where its rule is explicit_bound, but for a class the candidate adds, whose bound is unknown")
	case b != nil && (b.Value < src.RecordedCount || b.Value < 1 || b.Justification == "" || !b.Interval.Start.Equal(params.SimulationFrom) || !b.Interval.End.Equal(params.SimulationEnd)):
		return errors.New("its bound is below its recorded runs, zero, without its justification, or not over the span")
	}
	jump := src.EventName == EventJump
	if !slices.Equal(params.Modes, map[bool][]string{true: {modeRecordedSchedule}, false: everyMode}[jump]) {
		return errors.New("its modes are not every capacity mode, or recorded_schedule alone for a jump")
	}
	return src.validateTriggers(kind)
}

// validateEvents holds a source's events to its rule: a workflow class's run ids, decimal and in id
// order, its copies exactly where it copies a selected pull request's runs, at their offsets; a queue
// source's events, in time order, its ids.
func (src EventSource) validateEvents(queue bool) error {
	params := src.RuleParameters
	if queue {
		ids := make([]string, 0, len(params.QueueEvents))
		for _, e := range params.QueueEvents {
			if !isUTC(e.At) || e.ID == "" {
				return errors.New("a queue event has no id or UTC time")
			}
			ids = append(ids, e.ID)
		}
		if !ascending(params.QueueEvents, compareQueueEvents) || !slices.Equal(ids, src.SourceEventIDs) || len(params.Copies) > 0 {
			return errors.New("its queue events are not its event ids, in their order")
		}
		return nil
	}
	if len(params.QueueEvents) > 0 || !ascending(src.SourceEventIDs, compareDecimalIDs) || slices.ContainsFunc(src.SourceEventIDs, func(id string) bool { return !isDecimalID(id) }) {
		return errors.New("its run ids are not decimal ids, each once in id order")
	}
	copied := src.ScalingRule == ScaleArrivalCopy && src.RecordedCount > 0
	if copied != (len(params.Copies) > 0) || !slices.IsSortedFunc(params.Copies, compareCopies) {
		return errors.New("copies are given exactly where its rule copies recorded runs, in their order")
	}
	if !copied {
		return nil
	}
	ids := make([]string, 0, len(params.Copies))
	for _, c := range params.Copies {
		if !isUTC(c.CreatedAt) || !isUTC(c.ReadyAt) || c.OffsetNS != int64(c.CreatedAt.Sub(c.ReadyAt)) || !strings.HasPrefix(c.PullRequest, params.Repository+"#") {
			return fmt.Errorf("copied run %s is not at its offset from its pull request's ready second", c.RunID)
		}
		ids = append(ids, c.RunID)
	}
	slices.SortFunc(ids, compareDecimalIDs)
	if !slices.Equal(ids, src.SourceEventIDs) {
		return errors.New("its copies are not its runs, each once")
	}
	return nil
}

// validateTriggers holds a source's triggers to its kind: a schedule's crons or a chain's parent
// workflows at each revision, in revision order with the candidate's last, and none for another
// kind; an unknown trigger leaves the source incomplete.
func (src EventSource) validateTriggers(kind string) error {
	params := src.RuleParameters
	triggered := kind == SourceSchedule || kind == SourceWorkflowChain
	if !triggered && len(params.Triggers) > 0 {
		return errors.New("triggers are given where its kind is neither schedule nor workflow_chain")
	}
	for i, t := range params.Triggers {
		last := i == len(params.Triggers)-1
		if !raw.IsCommitSHA(t.Revision) || t.Evidence == "" || t.Candidate && !last ||
			!t.Candidate && i > 0 && params.Triggers[i-1].Revision >= t.Revision {
			return fmt.Errorf("its trigger at %q is no revision in its order, with its evidence and the candidate's last", t.Revision)
		}
		held := t.Status == TriggerHeld
		switch {
		case t.Status != TriggerHeld && t.Status != TriggerAbsent && t.Status != TriggerUnknown:
			return fmt.Errorf("its trigger at %s is %q", t.Revision, t.Status)
		case !held && (len(t.Crons) > 0 || len(t.Workflows) > 0 || len(t.Types) > 0):
			return fmt.Errorf("its trigger at %s is %s, and names crons, workflows or types", t.Revision, t.Status)
		case held && kind == SourceSchedule && (len(t.Crons) == 0 || len(t.Workflows) > 0 || len(t.Types) > 0 ||
			slices.ContainsFunc(t.Crons, func(cron string) bool { return !validCron(cron) })):
			return fmt.Errorf("its schedule at %s holds no cron, or one that is no cron string", t.Revision)
		case held && kind == SourceWorkflowChain && (len(t.Workflows) == 0 || len(t.Crons) > 0):
			return fmt.Errorf("its workflow_run trigger at %s names no parent workflow", t.Revision)
		case t.Status == TriggerUnknown && src.CoverageComplete:
			return fmt.Errorf("its coverage is complete, but its trigger at %s is unknown", t.Revision)
		}
	}
	return nil
}

// AccountsFor says whether s accounts for every recorded event of the window w (windowDigest) and the
// capacity input in (inputDigest) it was written from: each run of each project repository created in
// the input's reach is in exactly one source of its own class, each settings change and each jump
// the window shows in the span is in its repository's queue source, and no source names an event the
// inputs do not hold.
func (s EventSources) AccountsFor(w window.Window, windowDigest string, in Inputs, inputDigest string) error {
	if s.SourceDigest != inputDigest {
		return fmt.Errorf("event-source manifest: written from the capacity input %s, not this one (%s)", s.SourceDigest, inputDigest)
	}
	from, end := w.From.UTC(), w.End().UTC()
	recorded := map[classKey]map[string]bool{}
	add := func(key classKey, id string) {
		if recorded[key] == nil {
			recorded[key] = map[string]bool{}
		}
		recorded[key][id] = true
	}
	for _, repo := range projectRepositories(in) {
		for _, run := range spanRuns(in.Repositories[repo], in.From, end) {
			add(classKey{repo, run.Path, run.Event}, strconv.FormatInt(run.ID, 10))
		}
		for _, e := range settingsChanges(w, repo, from, end) {
			add(classKey{repo, "", EventSettingsChanged}, e.ID)
		}
		for _, e := range inferredJumps(w, repo, from, end) {
			add(classKey{repo, "", EventJump}, e.ID)
		}
	}
	named := map[classKey]map[string]bool{}
	for _, src := range s.Sources {
		params := src.RuleParameters
		if params.WindowDigest != windowDigest || !params.SimulationFrom.Equal(from) || !params.SimulationEnd.Equal(end) {
			return fmt.Errorf("event-source manifest: source %s was written with another window or span", src.SourceID)
		}
		key := classKey{repository: params.Repository, event: src.EventName}
		if len(src.WorkflowPaths) > 0 {
			key.path = src.WorkflowPaths[0]
		}
		if named[key] == nil {
			named[key] = map[string]bool{}
		}
		for _, id := range src.SourceEventIDs {
			if !recorded[key][id] {
				return fmt.Errorf("event-source manifest: source %s names %s, which is no recorded event of its class", src.SourceID, id)
			}
			if named[key][id] {
				return fmt.Errorf("event-source manifest: %s is in two sources of its class", id)
			}
			named[key][id] = true
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(recorded), compareClasses) {
		if len(named[key]) != len(recorded[key]) {
			class := key.path + " on " + key.event
			if key.path == "" {
				class = key.event
			}
			return fmt.Errorf("event-source manifest: its sources hold %d of the %d recorded events of %s's %s", len(named[key]), len(recorded[key]), key.repository, class)
		}
	}
	return nil
}

// Gaps is each fact the manifest lacks, by its repository and the source it is of: each fact a
// source names among its incomplete ones, each class whose change at the candidate is unknown, the
// classes a candidate adds where the input does not hold its whole set of workflows, and a
// repository whose input names no candidate head.
func (s EventSources) Gaps() []PolicyGap {
	gaps := []PolicyGap{}
	for _, src := range s.Sources {
		params := src.RuleParameters
		for _, reason := range params.Incomplete {
			gaps = append(gaps, PolicyGap{Reason: reason, Repository: params.Repository, Subject: src.SourceID})
		}
		switch c := params.Candidate; {
		case c != nil && c.Change == ClassUnknown:
			gaps = append(gaps, PolicyGap{Reason: c.Evidence, Repository: params.Repository, Subject: src.SourceID + " at the candidate"})
		case c == nil && len(src.WorkflowPaths) > 0:
			gaps = append(gaps, PolicyGap{Reason: "the capacity input names no candidate head, so the classes a candidate's workflows add or remove are not known",
				Repository: params.Repository, Subject: "candidate revision"})
		}
		if c := params.Candidate; c != nil && c.UnknownAdditions != "" {
			gaps = append(gaps, PolicyGap{Reason: c.UnknownAdditions, Repository: params.Repository, Subject: "classes the candidate adds"})
		}
	}
	slices.SortFunc(gaps, comparePolicyGaps)
	return slices.Compact(gaps)
}

// Status is complete where the manifest lacks no fact (Gaps), else incomplete.
func (s EventSources) Status() string {
	if len(s.Gaps()) > 0 {
		return PolicyIncomplete
	}
	return PolicyComplete
}

// WriteEventSources writes s to path in canonical JSON, through window.WriteFile's atomic
// replacement, and answers its SHA-256, the run header's event_source_manifest_digest, and its size.
func WriteEventSources(path string, s EventSources) (string, int64, error) {
	if err := s.validate(); err != nil {
		return "", 0, err
	}
	return WriteDocument("event-source manifest", path, s)
}

// ReadEventSources reads the event-source manifest path holds, strictly (readDocument), and answers
// it with its SHA-256. It refuses an unknown or a missing member at any level, a null where a value
// is due, and parts that disagree with each other (validate); AccountsFor holds it to its inputs.
func ReadEventSources(path string) (EventSources, string, error) {
	var s EventSources
	digest, err := readDocument("event-source manifest", path, &s)
	if err != nil {
		return EventSources{}, "", err
	}
	if err := s.validate(); err != nil {
		return EventSources{}, "", err
	}
	return s, digest, nil
}

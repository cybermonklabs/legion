package sim

import (
	"errors"
	"fmt"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds what a run takes and answers under capacity mode (Options.Capacity): the
// merge queue run again with copies of the ready pull requests of a recorded cohort, as the
// capacity replay's event contract says. A run given no capacity input reads none of it, and
// every other mode keeps its behaviour.

// CapacityMode is the workload a capacity run models, as the event contract's header names it.
type CapacityMode string

const (
	// ModeRecordedSchedule plays each copy's recorded queue stays and groups at the moments the
	// record gives them: accounting reconstruction, not proof of the simulated queue.
	ModeRecordedSchedule CapacityMode = "recorded_schedule"
	// ModeSimulatedHistorical runs the simulated queue over the historical workflows.
	ModeSimulatedHistorical CapacityMode = "simulated_historical"
	// ModeCandidate runs the simulated queue over the final implementation's workload.
	ModeCandidate CapacityMode = "candidate"
)

// SourceClass is the class of a copy's source pull request, read from the original record's
// OtherProject flag: this_project for false and rest for true. It is the copy's provenance and the
// key of its re-entry fit, and never its queue state: no copy is another project's entry.
type SourceClass string

const (
	SourceThisProject SourceClass = "this_project"
	SourceRest        SourceClass = "rest"
)

// sourceClassOf is the source class of an original pull request.
func sourceClassOf(pull *window.PullRequest) SourceClass {
	if pull.OtherProject {
		return SourceRest
	}
	return SourceThisProject
}

// CopyScenario is what a capacity run answers the conflict question between two copies of one
// source with: the fitted model for distinct pull requests, or either bound. Every other pair is
// answered alike under the three.
type CopyScenario string

const (
	CopyScenarioFitted      CopyScenario = "fitted"
	CopyScenarioAllConflict CopyScenario = "all_conflict"
	CopyScenarioNoConflict  CopyScenario = "no_conflict"
)

// CapacityArrival is one arrival copy of a ready pull request: its identity, unique in the run,
// the source pull request it copies by repository and number, the source's frozen head, and the
// head's ready second, at which the copy arrives on the run's clock. An arrival before the
// window's start is carried in: it stands at the start, in the opening snapshot.
type CapacityArrival struct {
	ID          string
	Repo        string
	PullRequest int
	Head        string
	ReadyAt     time.Time
}

// CapacityOptions is a run's capacity input: the mode, the arrival copies, the scenario the
// conflict between two copies of one source takes, and the models the run draws from in place of
// the forecast's lengths (Options.Lengths), which a capacity run never takes. ReEntry is each
// repository's original re-entry waits (FitReEntry), Conflicts the fitted conflict model a
// question the record holds no verdict of is drawn from, and Jobs the model of the jobs whose
// reports end each group the queue builds. A recorded_schedule run plays the record's own stays
// and groups, so it reads neither Conflicts nor Jobs.
type CapacityOptions struct {
	Mode      CapacityMode
	Arrivals  []CapacityArrival
	Scenario  CopyScenario
	ReEntry   ReEntryFits
	Conflicts *ConflictModel
	Jobs      JobModel
}

// reEntryFloor is the fewest original waits of one removal class a source class's fit draws
// from; a class with fewer draws from the pool of its source class.
const reEntryFloor = 30

// ReEntryFits is each repository's original re-entry waits: for each source class and each
// removal class, how long each original pull request of that class took from a removal of that
// class to its next entry into the queue, in the record's order.
type ReEntryFits map[string]map[SourceClass]map[raw.RemovalClass][]time.Duration

// reEntryClasses is every removal class a wait is fitted under, in the order a source class's
// pool takes them in.
var reEntryClasses = []raw.RemovalClass{
	raw.RemovalFailedChecks, raw.RemovalConflict, raw.RemovalHeadPushed, raw.RemovalDequeued, raw.RemovalUnknown,
}

// FitReEntry reads the re-entry waits of every repository of w from the record's own stays:
// for each removal that a later stay of the same pull request follows, the gap from the removal to
// that entry, under the removal's class and the pull request's source class. It reads original
// pull requests alone, since a window holds no copy.
func FitReEntry(w window.Window) ReEntryFits {
	fits := ReEntryFits{}
	for name, repo := range w.Repositories {
		for i := range repo.PullRequests {
			pull := &repo.PullRequests[i]
			for at, stay := range pull.QueueStays {
				removal := removalClass(stay.ExitCause)
				if stay.Merged || removal == raw.RemovalMerged || stay.Exited.IsZero() || at+1 >= len(pull.QueueStays) {
					continue
				}
				wait := pull.QueueStays[at+1].Entered.Sub(stay.Exited)
				if wait < 0 {
					continue
				}
				if fits[name] == nil {
					fits[name] = map[SourceClass]map[raw.RemovalClass][]time.Duration{}
				}
				class := sourceClassOf(pull)
				if fits[name][class] == nil {
					fits[name][class] = map[raw.RemovalClass][]time.Duration{}
				}
				fits[name][class][removal] = append(fits[name][class][removal], wait)
			}
		}
	}
	return fits
}

// removalClass is the class a stay's exit cause names, RemovalUnknown for a word no class has.
func removalClass(cause string) raw.RemovalClass {
	class := raw.RemovalClass(cause)
	switch class {
	case raw.RemovalMerged, raw.RemovalFailedChecks, raw.RemovalConflict, raw.RemovalHeadPushed, raw.RemovalDequeued:
		return class
	}
	return raw.RemovalUnknown
}

// JobModel is the model of the jobs a capacity run's groups run: the runner, workflow and
// check-report model the capacity replay's job task gives. The run tells it each group the queue
// creates and each group the queue ends, and wakes it at each moment it asks for, on the run's own
// clock; the model answers each group's resolution through the clock (JobClock.Resolve). No group
// of a simulated capacity run ends any other way: the queue asks no length or failure bit of a
// group (Queue.Run).
type JobModel interface {
	// GroupCreated starts the work of a group the queue created at the clock's moment.
	GroupCreated(group JobGroup, clock JobClock)
	// GroupEnded tells the model the queue ended the group at the clock's moment, with why: it
	// merged, the queue replaced it, or its entry left the queue. The model applies its
	// cancellation policy to the work still running.
	GroupEnded(group string, reason string, clock JobClock)
	// Wake runs the model at a moment it asked for.
	Wake(clock JobClock)
}

// JobClock is the run as a job model reads and moves it at one moment.
type JobClock interface {
	// Now is the run's moment.
	Now() time.Time
	// WakeAt asks the run to wake the model at at, on the run's own clock.
	WakeAt(at time.Time)
	// Resolve gives the group's resolution at the run's moment. The first resolution of a group
	// stands; a resolution of a group the queue already ended, or resolved, is stale and the run
	// counts it and changes nothing.
	Resolve(group string, resolution GroupResolution)
	// Draw is the source of one job's outcome draw, keyed by the job's identity alone, so every
	// conflict scenario and every load of one seed draws the same outcome for a job they share.
	Draw(key JobKey) *rand.Rand
}

// JobKey is one job's identity in a capacity run: the copy, the group, the workflow, the job and
// the attempt.
type JobKey struct {
	Copy     string
	Group    string
	Workflow string
	Job      string
	Attempt  int
}

// JobGroup is one group a capacity run's queue created: its identity, its repository, the copy it
// was built for and that copy's stay, its members in order (the entries ahead, then its own copy),
// the moment it was created and the queue settings in force then.
type JobGroup struct {
	ID       string
	Repo     string
	Copy     string
	Stay     string
	Members  []string
	Created  time.Time
	Settings window.QueueParams
}

// GroupResolution is a group's resolution as its jobs give it: passed, or failed, with TimedOut
// set where its checks' deadline failed it.
type GroupResolution struct {
	Passed   bool
	TimedOut bool
}

// QueueCapacity is what a merge rule reads of a queue under capacity mode beside the queue's own
// facts: the mode, each copy a source push or a source's recorded dequeue removes since the
// rule's last step, each group resolution the job model gave since then, and the run's answer to
// each conflict question of a copy.
type QueueCapacity struct {
	Mode        CapacityMode
	Removals    []CopyRemoval
	Resolutions []GroupResolved
	Conflicts   CopyConflicts
}

// CopyRemoval is one removal of a copy the run's clock brings to its queue: the copy's handle
// (QueueEntry.PullRequest) and the cause.
type CopyRemoval struct {
	PullRequest int
	Cause       raw.RemovalClass
}

// GroupResolved is one group's resolution, by the group's identity.
type GroupResolved struct {
	Group    string
	Passed   bool
	TimedOut bool
}

// CopyConflicts answers the conflict questions of a queue's copies.
type CopyConflicts interface {
	// Conflicts answers whether the question's subject conflicts with what it is asked against.
	Conflicts(question ConflictQuestion) bool
}

// ConflictPoint is where a conflict question is asked: as a group is built, or as the base moves
// under a building group.
type ConflictPoint string

const (
	PointGroupBuild ConflictPoint = "group_build"
	PointBaseMove   ConflictPoint = "base_move"
)

// ConflictQuestion is one conflict question of a copy: the group being built or rechecked, the
// copy whose group it is (the subject), what it is asked against — an entry standing ahead, an
// entry merged since the copy's arrival, or, where Opposing names no pull request (0), the base
// in force at the copy's arrival — and where it is asked.
type ConflictQuestion struct {
	Group    string
	Subject  QueueEntry
	Opposing QueueEntry
	Point    ConflictPoint
}

// GroupChange is one change a step of a capacity run's queue made to its groups: a group
// created, replaced, removed with its entry, or merged, as the event kinds name them. PullRequest
// is the handle of the entry the group is of, Ahead the entries a created group stands on,
// Replaces the group a created one replaces, and Reason why a group was replaced or removed.
type GroupChange struct {
	Kind        CapacityEventKind
	Group       string
	PullRequest int
	Ahead       []int
	Replaces    string
	Reason      string
	At          time.Time
}

// InferredJump is one jump a step read from the record's exit order: the entry, the moment it
// entered, the place it would have taken at the tail and the place it took, and each entry
// standing ahead of it that the record shows leaving after it, or never.
type InferredJump struct {
	PullRequest int
	At          time.Time
	From, To    int
	Over        []JumpedOver
}

// JumpedOver is one entry a jump went ahead of, with the stay the record shows of it.
type JumpedOver struct {
	PullRequest     int
	Copy            string
	RecordedEntered time.Time
	RecordedExited  time.Time
}

// CapacityRule is a merge rule that runs a capacity run's copies: GitHub's merge queue.
type CapacityRule interface {
	MergeRule
	// JumpInference answers whether the rule reads jumps from the record's exit order under the
	// mode given, and why it does not where it does not.
	JumpInference(mode CapacityMode) (bool, string)
}

// CapacityEventKind is the kind of one record of a capacity run, as the event contract names it.
type CapacityEventKind string

const (
	EventOpeningSnapshot      CapacityEventKind = "opening_snapshot"
	EventReadyArrival         CapacityEventKind = "ready_arrival"
	EventQueueEntered         CapacityEventKind = "queue_entered"
	EventQueueStayEnded       CapacityEventKind = "queue_stay_ended"
	EventCopyOutcome          CapacityEventKind = "copy_outcome"
	EventGroupCreated         CapacityEventKind = "group_created"
	EventGroupReplaced        CapacityEventKind = "group_replaced"
	EventGroupRemoved         CapacityEventKind = "group_removed"
	EventGroupMerged          CapacityEventKind = "group_merged"
	EventGroupChecksCompleted CapacityEventKind = "group_checks_completed"
	EventJump                 CapacityEventKind = "jump"
	EventConflictEvaluated    CapacityEventKind = "conflict_evaluated"
)

// The provenance of a record: a fact of the record, a transition the run made, or the state at a
// boundary of the run.
const (
	ProvenanceRecorded  = "recorded"
	ProvenanceSimulated = "simulated"
	ProvenanceBoundary  = "boundary"
)

// CapacityEvent is one record of a capacity run, in the order the run made it at the moment of
// the transition it records: its kind, its moment on the run's clock, the recorded moment of the
// fact it copies (zero for a generated transition, which the contract writes as null), its
// provenance, the repository and the copy it is of, and the payload of its kind.
type CapacityEvent struct {
	Kind       CapacityEventKind
	At         time.Time
	RecordedAt time.Time
	Provenance string
	Repo       string
	Copy       string
	Arrival    *ArrivalRecord
	Snapshot   *SnapshotRecord
	Stay       *StayRecord
	Outcome    *OutcomeRecord
	Group      *GroupRecord
	Jump       *JumpRecord
	Conflict   *ConflictRecord
}

// ArrivalRecord is a copy's ready arrival.
type ArrivalRecord struct {
	SourcePR      string
	SourceHead    string
	SourceClass   SourceClass
	ReadyAt       time.Time
	ManifestEntry string
}

// SnapshotRecord is what stands at the run's start: the copies carried in, and the recorded stays
// of pull requests outside the copies standing in a queue then.
type SnapshotRecord struct {
	Copies []string
	Stays  []string
}

// StayRecord is one queue stay of a copy as it began (queue_entered) or ended (queue_stay_ended).
// An ended stay names how it ended (Reason: merged or removed), the removal's ordinal among the
// copy's removals, the cause the run's transition gave it (RunCause), the source's own removal
// of the same ordinal (its recorded cause, class and identity, none where the source has no such
// removal), whether the two match, the source's terminal state and its moment as of the window's
// end, whether the source was censored there, how the copy re-enters (ReEntryOrigin: recorded,
// drawn, abandoned or incomplete) with its delay, the fit a drawn wait came from with its sample
// count and any fallback reason, whether the copy re-enters, and the stay it re-enters as.
type StayRecord struct {
	Stay                 string
	SourcePR             string
	SourceHead           string
	SourceClass          SourceClass
	SettingsFrom         time.Time
	Reason               string
	RemovalIndex         int
	RunCause             raw.RemovalClass
	SourceRecordedCause  string
	SourceCauseClass     raw.RemovalClass
	SourceRemovalID      string
	Matched              bool
	SourceTerminalState  string
	SourceTerminalAt     time.Time
	SourceCensored       bool
	ReEntryOrigin        string
	ReEntryDelay         time.Duration
	FitScope             string
	ClassWaitSampleCount int
	FallbackReason       string
	ReEntryAllowed       bool
	ReplacementStay      string
}

// The ways a copy re-enters the queue after a removal (StayRecord.ReEntryOrigin).
const (
	ReEntryRecorded   = "recorded"
	ReEntryDrawn      = "drawn"
	ReEntryAbandoned  = "abandoned"
	ReEntryIncomplete = "incomplete"
)

// The fits a drawn re-entry wait comes from (StayRecord.FitScope).
const (
	FitSourceClassRemoval = "source_class_removal"
	FitSourceClassPooled  = "source_class_pooled"
)

// The terminal states of a source pull request at the window's end, by its record's timestamps.
const (
	TerminalMerged  = "merged"
	TerminalClosed  = "closed"
	TerminalOpen    = "open"
	TerminalUnknown = "unknown"
)

// The terminal outcomes of a copy (OutcomeRecord.Outcome).
const (
	OutcomeMerged    = "merged"
	OutcomeAbandoned = "permanently_abandoned"
	OutcomeOpen      = "open_at_boundary"
)

// OutcomeRecord is a copy's one terminal outcome, with the source's terminal evidence where the
// copy was abandoned and the reason where it stood open for want of an input.
type OutcomeRecord struct {
	Outcome       string
	Reason        string
	TerminalState string
	TerminalAt    time.Time
}

// GroupRecord is one change of a group of a copy: its identity, the copy and stay it was built
// for, its members in order, the group it replaces or the one that replaced it, why it was
// replaced or removed, the settings frozen at its creation, its outcome and whether a timeout gave
// it, the copies it merged and the branch, and, for a group of the record, the timing quality of
// its recorded start.
type GroupRecord struct {
	Group        string
	Stay         string
	Members      []string
	Replaces     string
	Replacement  string
	Reason       string
	Settings     window.QueueParams
	Outcome      string
	TimedOut     bool
	Merged       []string
	TargetBranch string
	Timing       string
}

// JumpRecord is one jump: the copy's stay, the jump's source (inferred, where the record's exit
// order gives it), its actor and recorded moment, each nil where the record holds none, which is
// every inferred jump, the places it moved from and to, and its evidence: the jumping stay's
// recorded entry and exit and each entry it went ahead of.
type JumpRecord struct {
	Stay        string
	Source      string
	Actor       *string
	RecordedAt  *time.Time
	From, To    int
	StayEntered time.Time
	StayExited  time.Time
	Evidence    []JumpedOver
}

// ConflictRecord is one conflict question of a copy: its identity, the group, the subject copy
// and what it was asked against (a copy, a pull request, or "" for the base at the copy's
// arrival), the simulated and source heads of each, the base commit where it is the base's
// question, where it was asked, the answer, how it was reached and why, and, for an answer given
// again, the question it reuses.
type ConflictRecord struct {
	Question           string
	Group              string
	Subject            string
	Opposing           string
	SubjectHead        string
	OpposingHead       string
	SubjectSourceHead  string
	OpposingSourceHead string
	InitialBase        string
	Point              ConflictPoint
	Conflict           bool
	Source             ConflictSource
	Reason             string
	Detail             string
	Reused             bool
	Original           string
}

// The named reasons a copy's conflict question takes the model.
const (
	ReasonMissingBaseVerdict = "missing_base_verdict"
	ReasonMissingPairVerdict = "missing_pair_verdict"
	ReasonSameSourceCopy     = "same_source_copy_model"
)

// CapacityReport is what a capacity run answers beside its issues: its mode and copy scenario,
// whether it read jumps from the record and why not, the predecessor links its copies dropped,
// each recorded stay outside its copies it kept in a queue, its records in order, the counts of
// its conflict questions and re-entries, its timeouts, the resolutions it took as stale, each
// input it lacked, and the distributions it drew from.
type CapacityReport struct {
	Mode                    CapacityMode
	Scenario                CopyScenario
	JumpInference           JumpInference
	DroppedPredecessorLinks int
	RetainedStays           []RetainedStay
	Events                  []CapacityEvent
	Conflicts               CopyConflictCounts
	ReEntry                 ReEntryCounts
	Timeouts                int
	StaleResolutions        int
	Incomplete              []string
	Distributions           []Distribution
}

// JumpInference says whether a run read jumps from the record's exit order, and why not.
type JumpInference struct {
	Enabled bool
	Reason  string
}

// RetainedStay is one recorded stay of a pull request no copy is of that a capacity run kept in
// its queue, played as the record shows it.
type RetainedStay struct {
	Repo        string
	PullRequest int
	Entered     time.Time
	Exited      time.Time
}

// CopyConflictCounts is the count of a capacity run's conflict questions: those it decided,
// those it answered again, those of the base at a copy's arrival, the decisions of each named
// reason and of each source, and the pairs of copies of one source it decided.
type CopyConflictCounts struct {
	Evaluated       int
	Reused          int
	InitialBase     int
	ByReason        map[string]int
	BySource        map[ConflictSource]int
	SameSourcePairs int
}

// ReEntryCounts is the count of a capacity run's removals of copies and how each re-entered:
// matched and unmatched against the source's removal of the same ordinal, recorded, drawn,
// abandoned or incomplete, the draws a censored source required, the draws that fell back to a
// source class's pool, and the original waits of each repository's fits by source class and
// removal class.
type ReEntryCounts struct {
	Removals   int
	Matched    int
	Unmatched  int
	Recorded   int
	Drawn      int
	Abandoned  int
	Incomplete int
	Censored   int
	Fallback   int
	Originals  map[string]map[SourceClass]map[raw.RemovalClass]int
}

// readCapacity checks a run's capacity input against its window and merge rule: no forecast
// lengths beside it, GitHub's merge queue, a known mode and scenario, the job model and a fitted
// conflict model for a simulated mode, and at least one copy, each of a unique identity, of a
// pull request and head the window holds, with a ready second.
func readCapacity(w window.Window, opts Options, merge MergeRule) error {
	c := opts.Capacity
	if opts.Lengths != nil {
		return errors.New("sim: capacity mode takes its own models (Options.Capacity) and no forecast lengths, but the options carry both")
	}
	if _, runs := merge.(CapacityRule); !runs {
		return fmt.Errorf("sim: capacity mode runs GitHub's merge queue, not the merge rule %q", opts.Merge)
	}
	modes := []CapacityMode{ModeRecordedSchedule, ModeSimulatedHistorical, ModeCandidate}
	if !slices.Contains(modes, c.Mode) {
		return fmt.Errorf("sim: capacity mode %q is none of %s, %s and %s", c.Mode, modes[0], modes[1], modes[2])
	}
	scenarios := []CopyScenario{CopyScenarioFitted, CopyScenarioAllConflict, CopyScenarioNoConflict}
	if !slices.Contains(scenarios, c.Scenario) {
		return fmt.Errorf("sim: the copy conflict scenario %q is none of %s, %s and %s", c.Scenario, scenarios[0], scenarios[1], scenarios[2])
	}
	if c.Mode != ModeRecordedSchedule {
		if c.Jobs == nil {
			return fmt.Errorf("sim: capacity mode %s ends each group by its jobs, and the options carry no job model", c.Mode)
		}
		if c.Conflicts == nil || c.Conflicts.Stretches == 0 {
			return fmt.Errorf("sim: capacity mode %s needs the copy conflict model, fitted on recorded stretches", c.Mode)
		}
	}
	if len(c.Arrivals) == 0 {
		return errors.New("sim: capacity mode needs at least one arrival copy")
	}
	seen := make(map[string]bool, len(c.Arrivals))
	for _, arrival := range c.Arrivals {
		switch {
		case arrival.ID == "":
			return errors.New("sim: an arrival copy has no identity")
		case seen[arrival.ID]:
			return fmt.Errorf("sim: two arrival copies are both %s", arrival.ID)
		case arrival.ReadyAt.IsZero():
			return fmt.Errorf("sim: the arrival copy %s has no ready second", arrival.ID)
		}
		seen[arrival.ID] = true
		source := sourceOf(w, arrival)
		if source == nil {
			return fmt.Errorf("sim: the arrival copy %s is of %s#%d, which the window holds no record of", arrival.ID, arrival.Repo, arrival.PullRequest)
		}
		if headRead(source, arrival.Head) == nil {
			return fmt.Errorf("sim: the arrival copy %s stands on %q, which is no head the window records of %s#%d", arrival.ID, arrival.Head, arrival.Repo, arrival.PullRequest)
		}
	}
	return nil
}

// sourceOf is the pull request an arrival copies, nil where the window holds none: the first the
// record holds of that number, as the run reads a number (run.pullOf).
func sourceOf(w window.Window, arrival CapacityArrival) *window.PullRequest {
	repo := w.Repositories[arrival.Repo]
	if repo == nil || arrival.PullRequest <= 0 {
		return nil
	}
	for i := range repo.PullRequests {
		if repo.PullRequests[i].Number == arrival.PullRequest {
			return &repo.PullRequests[i]
		}
	}
	return nil
}

// sourceTerminal is the source's terminal state at the window's end by its record's timestamps:
// merged or closed before end, with that moment; open where neither falls before end and the
// record shows it open or a close after end; and unknown where the record gives neither a close
// nor an open state.
func sourceTerminal(pull *window.PullRequest, end time.Time) (string, time.Time) {
	switch {
	case !pull.Merged.IsZero() && pull.Merged.Before(end):
		return TerminalMerged, pull.Merged
	case !pull.Closed.IsZero() && pull.Closed.Before(end):
		return TerminalClosed, pull.Closed
	case pull.Merged.IsZero() && pull.Closed.IsZero() && !strings.EqualFold(pull.State, "open"):
		return TerminalUnknown, time.Time{}
	}
	return TerminalOpen, time.Time{}
}

// keyedDraw is the source of one question's draw: the run's seed and the question's own
// identity, so a question draws the same value in every run of that seed that asks it, whatever
// else the run asks and in whatever order: each conflict scenario and each load of one seed. The
// identity is the FNV-1a hash of its parts, each followed by a zero byte, which is the PCG's
// stream.
func keyedDraw(seed uint64, parts ...string) *rand.Rand {
	return rand.New(rand.NewPCG(seed, foldParts(fnvOffset, parts)))
}

// keyedKindDraw is keyedDraw of one question of kind: its identity is the letters of kind's
// stream word, then the question's own stable logical identity, such as a job instance's copy,
// group, workflow, job and attempt. No two kinds share a stream word, and the re-entry, conflict
// and job questions of a capacity run begin with no stream word, so a question of one kind never
// draws as a question of another kind does, nor as those questions do, and none of them moves a
// kind's stream (draws.of). The identity is the question's alone: an artifact's digest, a file's
// path or a run's digest names no question and is never part of it. A kind with no stream is a
// mistake of this package's own, which every run asking it would meet, so it stops the program.
func keyedKindDraw(seed uint64, kind DrawKind, identity ...string) *rand.Rand {
	stream, held := streams[kind]
	if !held {
		panic(fmt.Sprintf("sim: the draw kind %q has no stream", kind))
	}
	key := uint64(fnvOffset)
	for shift := 56 - bits.LeadingZeros64(stream)/8*8; shift >= 0; shift -= 8 {
		key = (key ^ stream>>shift&0xff) * fnvPrime
	}
	return rand.New(rand.NewPCG(seed, foldParts(key*fnvPrime, identity)))
}

// The FNV-1a hash's offset basis and prime, of 64 bits.
const fnvOffset, fnvPrime = 14695981039346656037, 1099511628211

// foldParts is the FNV-1a hash key with each of parts' bytes folded in, each part followed by a
// zero byte.
func foldParts(key uint64, parts []string) uint64 {
	for _, part := range parts {
		for i := range len(part) {
			key = (key ^ uint64(part[i])) * fnvPrime
		}
		key *= fnvPrime
	}
	return key
}

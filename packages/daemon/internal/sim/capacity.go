package sim

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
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
// and groups, so it reads no Conflicts, and its Jobs, where given, is the playback of the record's
// own runs and jobs, told of no group. Coverage is each competitor whose contribution must span
// the run's whole execution span [Window.From, Window.End). Events is each reader of the run's
// records, which takes each record as the run makes it (EventSink); the run keeps none of them.
type CapacityOptions struct {
	Mode      CapacityMode
	Arrivals  []CapacityArrival
	Scenario  CopyScenario
	ReEntry   ReEntryFits
	Conflicts *ConflictModel
	Jobs      JobModel
	Coverage  []CompetitorCoverage
	Events    []EventSink
}

// EventSink is a reader of a capacity run's records: the event stream's writer, and each reader
// that reads what the stream holds, such as the comparison's. The run calls Begin once, before its
// first record, with what its start fixes, and then Event with each record in the order it made
// them, numbered (CapacityEvent.Seq) as it made them. A record whose payload a later transition
// completes (a replaced group's replacement) reaches the readers once it is complete, and every
// record made after it waits behind it, so each reader takes them in their order.
type EventSink interface {
	Begin(start CapacityStart)
	Event(ev CapacityEvent)
}

// CapacityStart is what a capacity run's start fixes before its first record: whether it reads
// jumps from the record and why not, the predecessor links its copies drop, and the queue settings
// in force at the window's start in each queue it plays.
type CapacityStart struct {
	JumpInference           JumpInference
	DroppedPredecessorLinks int
	InitialSettings         []InitialSettings
}

// InitialSettings is the version of a queue's settings in force at a capacity run's start: the
// repository, its base branch, the version's identity ("" where none is in force) and its
// parameters, nil where it holds none.
type InitialSettings struct {
	Repository string
	BaseBranch string
	Version    string
	Params     *window.QueueParams
}

// EventLog is an EventSink that keeps every record it is given, for a reader that reads them
// whole after the run, such as a test of a small run.
type EventLog struct {
	Start  CapacityStart
	Events []CapacityEvent
}

// Begin keeps the run's start.
func (l *EventLog) Begin(start CapacityStart) { l.Start = start }

// Event keeps one record.
func (l *EventLog) Event(ev CapacityEvent) { l.Events = append(l.Events, ev) }

// CompetitorCoverage is one competitor of a capacity run's runners or budgets whose record the run
// reads over its execution span: its identity, its kind (occupancy, schedule, background caller or
// another project's queue entries), the span [From, End) its record covers, From and End both zero
// where it covers none, and the explicit conservative bound its source supplies for what its record
// leaves uncovered, nil where it supplies none. A part of the span the record leaves uncovered is an
// unknown contribution, which makes the result incomplete, unless the bound covers it.
type CompetitorCoverage struct {
	Competitor string
	Kind       string
	From, End  time.Time
	Bound      *ContributionBound
}

// ContributionBound is an explicit conservative bound of a competitor's contribution over an
// interval its record leaves uncovered: at most Value of Unit (runner slots held, runs, requests)
// over the interval, with its justification.
type ContributionBound struct {
	Value         int
	Unit          string
	Justification string
}

// The kinds of a competitor (CompetitorCoverage.Kind), as the event contract names the coverage
// the whole execution span needs.
const (
	CompetitorOccupancy    = "occupancy"
	CompetitorSchedule     = "schedule"
	CompetitorBackground   = "background_caller"
	CompetitorQueueEntries = "queue_entries"
)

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
// check-report model the capacity replay's job task gives. The run tells it its own start, each
// group the queue creates, each group that becomes the front of its queue and each group the
// queue ends, and wakes it at each moment it asks for and at each group's check deadline, on the
// run's own clock; the model answers each group's resolution through the clock (JobClock.Resolve).
// No group of a simulated capacity run ends any other way: the queue asks no length or failure
// bit of a group (Queue.Run).
type JobModel interface {
	// Begin starts the work that stands apart from the groups, at the run's start: the runner
	// slots competing repositories hold, and the runs a copy's own events start.
	Begin(clock JobClock)
	// GroupCreated starts the work of a group the queue created at the clock's moment, and
	// answers the group's required checks as it froze them there: their version, each check's
	// mapping to the group's jobs, and the check deadline, the zero time where the model sets
	// none. The run writes them into the group's creation record and wakes the model at the
	// deadline (Deadline).
	GroupCreated(group JobGroup, clock JobClock) GroupChecks
	// GroupAtFront tells the model that the group has become the front of its queue at the
	// clock's moment: no group stands ahead of it, so the queue's branch is at the group's base.
	// A group stays the front until the queue ends it. event is the place of the record of the
	// queue's change that made it the front.
	GroupAtFront(group string, event int, clock JobClock)
	// GroupEnded tells the model the queue ended the group at the clock's moment, with why, the
	// kind of the queue's change: it merged (EventGroupMerged), the queue replaced it
	// (EventGroupReplaced), or its entry left the queue (EventGroupRemoved), and event, the place
	// of that change's record. The model applies its cancellation policy to the work still
	// running.
	GroupEnded(group string, reason string, event int, clock JobClock)
	// Wake runs the model at a moment it asked for.
	Wake(clock JobClock)
	// Deadline runs the model at the check deadline of a group the queue still holds unresolved.
	// The run takes each job wake of that instant first, so a check concluded at the deadline
	// instant is read before the deadline decides anything; a group the queue replaced or removed
	// since, or resolved, gets no deadline.
	Deadline(group string, clock JobClock)
}

// JobBoundary is a job model that names the work it holds open at the run's end, which the run's
// boundary snapshot keeps instead of inferring its completion: each workflow attempt not
// completed, and each job instance not ended, with the bound of what it still holds.
type JobBoundary interface {
	Open(end time.Time) OpenWork
}

// OpenWork is the work a job model holds open at the run's end.
type OpenWork struct {
	Attempts []string
	Jobs     []OpenJob
	Requests []OpenRequest
}

// OpenRequest is one API request started before the run's end whose response falls at or after the
// end, or is unknown.
type OpenRequest struct {
	Instance   string
	RequestSeq int64
	TraceID    string
	StartedAt  time.Time
	ResponseAt time.Time
}

// OpenJob is one job instance open at the run's end: its identity, its state (waiting for its
// needs, ready for a slot, or running), the pool and slot it holds, the moment its run's clock has
// it end at, the zero time where that moment is not set yet, and the bound of the runner time it
// still takes after the end: the rest of its intrinsic work and the limit of each wait it still
// stands in.
type OpenJob struct {
	Instance  string
	State     string
	Pool      string
	Slot      string
	Until     time.Time
	Remaining time.Duration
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
	// DrawOf is the source of one draw of kind for a job, keyed by kind and the job's identity
	// alone (keyedKindDraw), so a draw of one kind never moves a draw of another.
	DrawOf(kind DrawKind, key JobKey) *rand.Rand
	// Emit keeps one record of the model's at the run's moment, in the order the run makes its
	// records, and answers its place among them.
	Emit(ev CapacityEvent) int
	// Incomplete names an input the run lacked, which makes its result incomplete.
	Incomplete(reason string)
	// RequestIncomplete names a traced request the run could not play whole, which makes its
	// result incomplete as Incomplete does. The request's trace contribution names the same gap
	// with the request's budget key (capacity.ContributionGap), so the run's accounting takes it
	// from there, never as a gap of the whole run (CapacityReport.RunGaps).
	RequestIncomplete(reason string)
}

// JobKey is one job's identity in a capacity run: the copy, the group (or, for a run a copy's own
// event started, that event's identity), the workflow, the job and the attempt.
type JobKey struct {
	Copy     string
	Group    string
	Workflow string
	Job      string
	Attempt  int
}

// JobGroup is one group a capacity run's queue created: its identity, its repository, the copy it
// was built for and that copy's stay, its members in order (the entries ahead, then its own copy),
// the moment it was created, the queue settings in force then with that version's identity, and
// the place of its creation record (group_created), the cause of the runs its event starts.
type JobGroup struct {
	ID              string
	Repo            string
	Copy            string
	Stay            string
	Members         []string
	Created         time.Time
	Settings        window.QueueParams
	SettingsVersion string
	Event           int
}

// GroupChecks is a group's required checks as the job model froze them at its creation: the
// version of the required-check course in force then and the course's digest, both "" where the
// course was not collected, each required check with its mapping to the group's jobs, the
// queue's check response timeout in force then, and the check deadline it gives, the zero time
// where the model sets none.
type GroupChecks struct {
	Version        string
	Digest         string
	Checks         []RequiredCheckState
	TimeoutMinutes int
	Deadline       time.Time
}

// The observed states of a required check (RequiredCheckState.State): concluded; pending, a job
// that will report it is mapped to it; and missing, no job of the group with an attempt is mapped
// to it, because none matches it, more than one does, or the one that does has no attempt.
const (
	CheckConcluded = "concluded"
	CheckPending   = "pending"
	CheckMissing   = "missing"
)

// RequiredCheckState is one required check of a group at a moment: its context and the App it
// must come from (0 for any), the workflow attempts and job instances it maps to (one, or each of
// the several an ambiguous context matches, none chosen), its observed state, and, once concluded,
// its conclusion, its moment and the place of the check_reported record that concluded it.
type RequiredCheckState struct {
	Context     string
	AppID       int64
	Attempts    []string
	Jobs        []string
	Ambiguous   bool
	State       string
	Conclusion  string
	ConcludedAt time.Time
	Report      int
}

// GroupResolution is a group's resolution as its jobs give it: passed, or failed, with TimedOut
// set where its checks' deadline failed it; each required check's observed state at the
// resolution, the place of the check_reported record that resolved it, -1 where the group's
// creation or its deadline did, and the place of the record whose transition resolved it, which
// is that check_reported record or, for a resolution at the group's creation or at its deadline,
// which the creation set, the group's creation record.
type GroupResolution struct {
	Passed         bool
	TimedOut       bool
	Checks         []RequiredCheckState
	ResolvingEvent int
	Cause          *int
}

// QueueCapacity is what a merge rule reads of a queue under capacity mode beside the queue's own
// facts: the mode, each copy a source push or a source's recorded dequeue removes since the
// rule's last step, each group resolution the job model gave since then, whether the queue's
// settings changed since then (its next decision reads the settings in force after the change at
// once), and the run's answer to each conflict question of a copy.
type QueueCapacity struct {
	Mode            CapacityMode
	Removals        []CopyRemoval
	Resolutions     []GroupResolved
	SettingsChanged bool
	Conflicts       CopyConflicts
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
// in force at the copy's arrival — where it is asked, and how many changes to the groups the
// rule's step had made before it asked (MergeStep.Groups), which places the question's record
// among the records of those changes: a base move's question follows the merge that moved it.
type ConflictQuestion struct {
	Group    string
	Subject  QueueEntry
	Opposing QueueEntry
	Point    ConflictPoint
	After    int
}

// GroupChange is one change a step of a capacity run's queue made to its groups: a group
// created, replaced, removed with its entry, or merged, as the event kinds name them. PullRequest
// is the handle of the entry the group is of, Ahead the entries a created group stands on,
// Replaces the group a created one replaces, and Reason why a group was replaced or removed. By
// is the handle of the entry whose own transition made the change: 0 for the change's own entry,
// another entry's for a group replaced because an entry ahead of it left or jumped and for a group
// merged because the group of an entry behind it passed for it, and UnattributedChange where the
// rule cannot name one.
type GroupChange struct {
	Kind        CapacityEventKind
	Group       string
	PullRequest int
	Ahead       []int
	Replaces    string
	Reason      string
	By          int
	At          time.Time
}

// UnattributedChange is GroupChange.By for a change whose cause the rule cannot name: no handle
// of an entry is this value, a pull request's being above zero and a copy's below.
const UnattributedChange = math.MinInt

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
	EventOpeningSnapshot       CapacityEventKind = "opening_snapshot"
	EventReadyArrival          CapacityEventKind = "ready_arrival"
	EventQueueEntered          CapacityEventKind = "queue_entered"
	EventQueueStayEnded        CapacityEventKind = "queue_stay_ended"
	EventCopyOutcome           CapacityEventKind = "copy_outcome"
	EventGroupCreated          CapacityEventKind = "group_created"
	EventGroupReplaced         CapacityEventKind = "group_replaced"
	EventGroupRemoved          CapacityEventKind = "group_removed"
	EventGroupMerged           CapacityEventKind = "group_merged"
	EventGroupChecksCompleted  CapacityEventKind = "group_checks_completed"
	EventJump                  CapacityEventKind = "jump"
	EventConflictEvaluated     CapacityEventKind = "conflict_evaluated"
	EventWorkflowCreated       CapacityEventKind = "workflow_created"
	EventAttemptStarted        CapacityEventKind = "attempt_started"
	EventRunCompleted          CapacityEventKind = "run_completed"
	EventJobReady              CapacityEventKind = "job_ready"
	EventJobStarted            CapacityEventKind = "job_started"
	EventJobEnded              CapacityEventKind = "job_ended"
	EventJobWaitChanged        CapacityEventKind = "job_wait_changed"
	EventCheckReported         CapacityEventKind = "check_reported"
	EventPREvent               CapacityEventKind = "pr_event"
	EventSettingsChanged       CapacityEventKind = "settings_changed"
	EventRunCancelRequested    CapacityEventKind = "run_cancel_requested"
	EventJobCancelRequested    CapacityEventKind = "job_cancel_requested"
	EventRequestStarted        CapacityEventKind = "request_started"
	EventResponseReceived      CapacityEventKind = "response_received"
	EventBackgroundAPIActivity CapacityEventKind = "background_api_activity"
	EventBoundarySnapshot      CapacityEventKind = "boundary_snapshot"
)

// The reasons a run's cancel is requested (CancelRecord.Reason): the queue replaced the group whose
// event started it, the group's entry left the queue, or a newer run of its concurrency group
// cancels it.
const (
	CancelGroupReplaced = "group_replaced"
	CancelGroupRemoved  = "group_removed"
	CancelConcurrency   = "concurrency"
)

// The states of a competitor's contribution over an interval its record leaves uncovered
// (Contribution.Status): bounded by its source's explicit bound, or unknown.
const (
	ContributionBounded = "bounded"
	ContributionUnknown = "unknown"
)

// The timing qualities of a settings change (SettingsRecord.TimingQuality), as the event contract
// names them.
const (
	TimingExact         = "exact"
	TimingInterval      = "interval"
	TimingWindowAssumed = "window_assumed"
	TimingUnknown       = "unknown"
)

// The provenance of a record: a fact of the record, a transition the run made, or the state at a
// boundary of the run.
const (
	ProvenanceRecorded  = "recorded"
	ProvenanceSimulated = "simulated"
	ProvenanceBoundary  = "boundary"
)

// CapacityEvent is one record of a capacity run, in the order the run made it at the moment of
// the transition it records: its place among the run's records (Seq, from 0, which the run sets
// as it makes it: the stream's sequence less one), its kind, its moment on the run's clock, the
// recorded moment of the fact it copies (zero for a generated transition, which the contract
// writes as null), its provenance, the repository and the copy it is of, the place of the record
// whose transition made it (Cause, nil for a recorded input root and for a boundary record), the
// immutable identity of the recorded fact it copies or of the declared input source it roots in
// (Source, "" for a generated transition), and the payload of its kind.
type CapacityEvent struct {
	Seq        int
	Kind       CapacityEventKind
	At         time.Time
	RecordedAt time.Time
	Provenance string
	Repo       string
	Copy       string
	Cause      *int
	Source     string
	Arrival    *ArrivalRecord
	Snapshot   *SnapshotRecord
	Stay       *StayRecord
	Outcome    *OutcomeRecord
	Group      *GroupRecord
	Jump       *JumpRecord
	Conflict   *ConflictRecord
	Run        *RunRecord
	Job        *JobRecord
	Wait       *WaitRecord
	Check      *CheckRecord
	PR         *PRRecord
	Settings   *SettingsRecord
	Cancel     *CancelRecord
	Request    *RequestRecord
	Background *BackgroundAPIRecord
	Boundary   *BoundaryRecord
}

// RequestRecord is one traced API request played on the run's clock (request_started and
// response_received): the job instance and trace, its sequence and exact signed offsets, method,
// normalized route, shared budget owner and resource, request count, charge class, units or bound,
// GraphQL cost, content classification, limit-evidence reference and segment part.
type RequestRecord struct {
	Instance         string
	RequestSeq       int64
	TraceID          string
	OffsetNS         int64
	ResponseOffsetNS *int64
	APIHost          string
	Method           string
	Route            string
	BudgetOwnerKind  string
	BudgetOwnerID    string
	RateResource     *string
	RequestCount     int
	ChargeClass      string
	ChargedUnits     *int64
	ChargeUpperBound *int64
	ChargeBasis      *string
	GraphQLCost      *int64
	RateLimit        *int64
	RateReset        *int64
	ContentCreation  *bool
	LimitEvidenceRef string
	Part             string
}

// BackgroundAPIRecord is one background caller's API activity (background_api_activity): either a
// point observation at PointAt or an interval-bounded target-load contribution over
// [IntervalStart, IntervalEnd), with its source manifest digest, shared budget owner and resource,
// counts, charge bound, content classification (and explicit content_creating_units for
// interval-bounded target-load activity), and evidence.
type BackgroundAPIRecord struct {
	CallerID             string
	SourceManifestDigest string
	PointAt              time.Time
	IntervalStart        time.Time
	IntervalEnd          time.Time
	BudgetOwnerKind      string
	BudgetOwnerID        string
	RateResource         *string
	RawCount             int64
	FreeCount            int64
	ChargedCount         int64
	ChargedUnits         *int64
	GraphQLPoints        *int64
	ChargeBound          *int64
	ChargeClass          string
	ContentCreation      *bool
	ContentCreatingUnits *int64
	Evidence             string
}

// PRRecord is one event of a copy's source pull request played on the copy's clock (pr_event): the
// source pull request, the event's name and the activity type the record gives it ("" where it
// gives none), the head the source stood on, the event source whose rule played it, and the
// recorded run it copies (0 for an event the run plays from no recorded run).
type PRRecord struct {
	SourcePR   string
	Event      string
	Action     string
	SourceHead string
	Rule       string
	SourceRun  int64
}

// The rules of the run's own by which a copy's source's recorded facts move the copy (PRRecord.Rule):
// a push of the source after its ready second gives the copy that head and removes it from the
// queue, and the source's recorded dequeue of the copy's removal ordinal removes it.
const (
	copySourcePush    = "copy_source_push"
	copySourceDequeue = "copy_source_dequeue"
)

// SettingsRecord is one change of a queue's settings (settings_changed): the base branch, the
// identity of the version that comes into force, the settings in force before it and after it,
// whole, each nil where none are (a version with no parameters clears them), the moment the run
// applies it, how precisely its historical moment is known, the interval that moment is known to
// fall in (both zero where none is known), and the read, unchanged-since moment and source the
// record gives it.
type SettingsRecord struct {
	BaseBranch     string
	Version        string
	Old, New       *window.QueueParams
	AppliedAt      time.Time
	TimingQuality  string
	KnownFrom      time.Time
	KnownTo        time.Time
	SourceReadAt   time.Time
	UnchangedSince time.Time
	Source         string
}

// CancelRecord is one cancel request: of a workflow attempt (run_cancel_requested), with why, the
// group whose change made it ("" for a concurrency cancel of a run no group started) and the
// cancelling act of the cancellation policy that makes it; or of one job instance of that attempt
// (job_cancel_requested), with its cause. RequestAt is the request's moment, and StopAt the
// effective stop it gives a job that runs, the zero time for a job it stops before it starts.
type CancelRecord struct {
	Attempt   string
	Instance  string
	Reason    string
	Group     string
	Rule      string
	RequestAt time.Time
	StopAt    time.Time
}

// BoundaryRecord is what stands open at the run's end (boundary_snapshot): each copy with no
// terminal outcome, each queue stay and group still standing, each workflow attempt not completed
// and job instance not ended with the bound of what it still holds, and each competitor's
// contribution over a part of the span its record leaves uncovered.
type BoundaryRecord struct {
	Copies        []string
	Stays         []string
	Groups        []string
	Attempts      []string
	Jobs          []OpenJob
	Requests      []OpenRequest
	Contributions []Contribution
}

// Contribution is one competitor's contribution over an interval [From, To) of the span its
// record leaves uncovered: bounded by the explicit bound its source supplies, or unknown.
type Contribution struct {
	Competitor string
	Kind       string
	Status     string
	From, To   time.Time
	Bound      *ContributionBound
}

// RunRecord is one workflow run a capacity run's job model started, as it was created
// (workflow_created), as its attempt started (attempt_started) and as that attempt completed
// (run_completed): its identity and its attempt's, the attempt's number, the group whose event
// started it ("" for a copy's own event), the event, the workflow's path, the revision the run's
// mode chose for it with that revision's status, the recorded run whose template it follows (0
// for none) with that run's attempt and the revision and revision status the record gives it,
// which stay its source evidence and never the run's own, and, once completed, its outcome.
type RunRecord struct {
	Run              string
	Attempt          string
	Number           int
	Group            string
	Event            string
	Workflow         string
	Revision         string
	RevisionStatus   string
	RevisionProof    *selection.Proof
	SourceRun        int64
	SourceAttempt    int
	TemplateRevision string
	TemplateStatus   string
	TemplateProof    *selection.Proof
	Outcome          string
}

// JobSource is the recorded source job a job instance's intrinsic duration came from: its run,
// the run's attempt and the job, as GitHub numbered them.
type JobSource struct {
	RunID      int64
	RunAttempt int
	JobID      int64
}

// MatrixValue is one value of a job's matrix leg, in GitHub's axis order, as text.
type MatrixValue struct {
	Key   string
	Value string
}

// JobRecord is one job instance a capacity run's job model ran, as it became ready (job_ready),
// took a runner slot (job_started) and reached its effective end (job_ended): its identity, its
// workflow attempt's and its group's, its workflow and job key, its check name and matrix leg, the
// instances it needs, the runner label it asks for, the pool and slot it ran in, the moments it
// became ready, started and ended, its intrinsic duration and where that came from (the recorded
// source job of a template), its outcome with the fit it came from and each cause of a failure,
// the class of a cancel, and whether its end released a slot. A competing repository's recorded
// job that holds a slot of a pool is recorded the same way, with provenance recorded, its
// recorded job as its source and no attempt.
type JobRecord struct {
	Instance       string
	Attempt        string
	Group          string
	Workflow       string
	Key            string
	Name           string
	Matrix         []MatrixValue
	Needs          []string
	RunnerLabel    string
	Pool           string
	Slot           string
	ReadyAt        time.Time
	StartedAt      time.Time
	EndedAt        time.Time
	Intrinsic      time.Duration
	DurationSource string
	Source         *JobSource
	Outcome        string
	OutcomeFit     string
	FailureCauses  []string
	CancelClass    string
	SlotReleased   bool
}

// WaitRecord is one change of a job instance's state-dependent wait (job_wait_changed): the
// instance, the step that waits, written <workflow path>#<job key>#<step name>, the state that
// controls the wait at this change, whether the wait goes on after it, and, for a wait that reads
// the state it waits on, the ordinal of the read this change is (0 for a wait that reads none).
type WaitRecord struct {
	Instance string
	Reason   string
	State    string
	Waiting  bool
	Read     int
}

// CheckRecord is one check report (check_reported): the group whose required checks it reports
// to ("" for a run a copy's own event started) with that group's head (GroupHead), the context and
// the App it came from, the workflow attempt and job instance that posted it with that instance's
// recorded source job, its state and conclusion, and the policy that posted it: a job's own end,
// the early post of a job's last step, or the end of a hold.
type CheckRecord struct {
	Group      string
	Head       string
	Context    string
	AppID      int64
	Attempt    string
	Instance   string
	Source     *JobSource
	State      string
	Conclusion string
	Policy     string
}

// GroupHead is the identity of the head of a simulated group: the commit GitHub's merge queue
// builds for the group, on the queue's branch, in a namespace of groups apart from every pull
// request's and copy's head.
func GroupHead(group string) string { return "group:" + group }

// ArrivalRecord is a copy's ready arrival.
type ArrivalRecord struct {
	SourcePR      string
	SourceHead    string
	SourceClass   SourceClass
	ReadyAt       time.Time
	ManifestEntry string
}

// SnapshotRecord is what stands at the run's start: the copies carried in, each with its source,
// and the recorded stays of pull requests outside the copies standing in a queue then. The run
// holds no group, no workflow attempt and no runner slot of its own before its first record; a
// competing repository's recorded job running at the start takes its slot in its own job_started
// record at the start.
type SnapshotRecord struct {
	Copies []SnapshotCopy
	Stays  []RetainedStay
}

// SnapshotCopy is one copy carried into a capacity run's start: its identity, the source pull
// request it copies with the head it stands on and its source class, and its ready second.
type SnapshotCopy struct {
	Copy        string
	SourcePR    string
	SourceHead  string
	SourceClass SourceClass
	ReadyAt     time.Time
}

// StayRecord is one queue stay of a copy as it began (queue_entered) or ended (queue_stay_ended).
// A stay begins with the priority the copy entered at (EntryPriority: the run enqueues each copy
// at the tail of its queue, and a jump, its one other place, is a record of its own) under the
// version of the queue's settings in force then, from SettingsFrom, named SettingsVersion.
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
	Priority             string
	SettingsFrom         time.Time
	SettingsVersion      string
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

// EntryPriority is the priority of a copy's queue entry (StayRecord.Priority): each copy enters at
// the tail of its queue, as a pull request enqueued without a jump does.
const EntryPriority = "normal"

// GroupRecord is one change of a group of a copy: its identity, the copy and stay it was built
// for, its members in order, the group it replaces or the one that replaced it, why it was
// replaced or removed, the settings frozen at its creation with the identity of their version, its
// outcome and whether a timeout gave it, the copies it merged and the branch, and, for a group of
// the record, the timing quality of its recorded start. A simulated group's creation names its
// head (GroupHead) and its base, the tip of the queue's branch it was built on: the last merge the
// run made in the queue, or the recorded base commit at the window's start before any; its merge
// names the merge it made, which is its head. A simulated group's creation and its checks'
// completion also carry its required checks as the job model froze them (GroupChecks): the
// course's version and digest, each check with its mapping and, at the completion, its observed
// state, the check response timeout and the deadline it gives, and, at the completion, the place
// of the check_reported record that resolved the group, -1 where its creation or its deadline did.
type GroupRecord struct {
	Group           string
	Stay            string
	Members         []string
	Head            string
	Base            string
	Replaces        string
	Replacement     string
	Reason          string
	Settings        window.QueueParams
	SettingsVersion string
	Outcome         string
	TimedOut        bool
	Merged          []string
	Merge           string
	TargetBranch    string
	Timing          string
	ChecksVersion   string
	ChecksDigest    string
	Checks          []RequiredCheckState
	TimeoutMinutes  int
	CheckDeadline   time.Time
	ResolvingEvent  int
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
// each recorded stay outside its copies it kept in a queue, each copy whose ready second falls at
// or after the run's end and so outside its span, how many records it made (each went to the
// run's readers as it made it, CapacityOptions.Events, and the report keeps none), the counts of
// its conflict questions and re-entries, its timeouts, the resolutions it took as stale, each
// input it lacked, and the distributions it drew from. requestGaps is the place in Incomplete of
// each reason JobClock.RequestIncomplete named, in order; it is no member of the report's JSON, so
// a report read back holds none.
type CapacityReport struct {
	Mode                    CapacityMode
	Scenario                CopyScenario
	JumpInference           JumpInference
	DroppedPredecessorLinks int
	RetainedStays           []RetainedStay
	OutsideSpan             []string
	Records                 int
	Conflicts               CopyConflictCounts
	ReEntry                 ReEntryCounts
	Timeouts                int
	StaleResolutions        int
	Incomplete              []string
	Distributions           []Distribution
	requestGaps             []int
}

// RunGaps is each reason of Incomplete that leaves the run's whole accounting incomplete: each but
// those JobClock.RequestIncomplete named, which the run's trace contributions carry to the budgets
// their requests may have charged. A reason added to Incomplete after the run, and each reason of
// a report the run did not make (read back, or built field by field), is a gap of the whole run.
func (r *CapacityReport) RunGaps() []string {
	var out []string
	next := 0
	for i, reason := range r.Incomplete {
		if next < len(r.requestGaps) && r.requestGaps[next] == i {
			next++
			continue
		}
		out = append(out, reason)
	}
	return out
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

package raw

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

const (
	passMovedSlotsMsg = "admission: a pass moved slots"
	gateOpenedMsg     = "workflow: design gate opened"
	gateClosedMsg     = "workflow: design gate closed"
	// operatorRetryReason is the reason the daemon writes when it releases a phase's hold for the
	// operator's retry of that phase's worker (workflow's retryPhase).
	operatorRetryReason = "the operator retried this phase's worker"
	firstBootStage      = "prompts"
	messageCreatedType  = "message.created"
)

var (
	mergerMoveBackRe  = regexp.MustCompile(`(?s)Legion moved this issue from merging back to (\S+) at the merger's request: (.*)`)
	conflictWordRe    = regexp.MustCompile(`(?i)\bconflict`)
	pullRequestLinkRe = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/pull/([0-9]+)/?$`)
)

// ruleSpec holds the slot-keeping properties of a recorded release rule needed during trace
// building (slot inference and worker start determination). personWaitGivesBack: a root waiting
// on a person gives its slot back even where every other phase keeps one. rootsOnly: the rule's
// waiting line holds only tree roots, so a member of another issue's tree holds no slot in any
// phase; every tagged release and HEAD hold a child in the line as a root does ("so a child waits
// in this line as a root does", record/project.go at e9be5bb3 :621-622, 9542c6fb :631-632, 52b3cf5c
// :928-929, 958173da :929-930, bafd3618 and 2d3d7333 :931-932, HEAD :1522-1523).
type ruleSpec struct {
	keepsAllPhases        bool
	readsReadyMark        bool
	linkWaitGivesBack     bool
	childrenWaitGivesBack bool
	personWaitGivesBack   bool
	rootsOnly             bool
	// keptPhases is an immutable build's eligibility list, nil for the older
	// rules above. bindsPastReview additionally needs persisted approval state.
	keptPhases        []Phase
	bindsPastReview   bool
	rootWaitKeepsSlot bool
}

var (
	// keptToReadyMark is legion-v19.57.3's: an issue keeps its slot in every phase until the
	// merger's ready mark, which no wait gives back (record.KeepsSlot, 9542c6fb
	// record/project.go:564-566).
	keptToReadyMark = ruleSpec{keepsAllPhases: true, readsReadyMark: true}
	// keptThroughReview is every other name's, `main` among them: the daemon's own rule, whose
	// phases are record.MainRule.KeepsSlotIn: admitted, awaiting_person, the worker phases through
	// reviewing, step, and held.
	keptThroughReview = ruleSpec{linkWaitGivesBack: true, childrenWaitGivesBack: true}
	// keptUntilDone is untagged 9689e2c5's, read from its source: its one slot release
	// (admit/admit.go:1033-1047, releaseSlots :1059-1078, the only caller of ReleaseSlot,
	// record/store.go:1465-1470) gives a slot back at done, out of the workflow, or for a root in
	// awaiting_person (record/record.go:268), and in no other phase or wait, so the ready mark and
	// a link or children wait give nothing back. Only a root enters awaiting_person
	// (workflow/awaiting_reconcile.go:46,139,387), and no source of the build names
	// awaiting_children. Its promote gives slots to the waiting line alone (admit/admit.go:1086),
	// which holds only tree roots (record/project.go:94, claim.IsTreeRoot, claim/tree.go:5): "a
	// child's tree holds its place, so a child needs none" (record/project.go:39). Eleven untagged
	// builds share it (historicalReleases).
	keptUntilDone = ruleSpec{keepsAllPhases: true, personWaitGivesBack: true, rootsOnly: true}
	// keptToDone is e614c109's, 59214edf's, 7d025708's and 3bab1a8a's: an issue keeps its slot in
	// every phase of its build but done, and gives it back there or out of the workflow, for no wait
	// and at no ready mark (historicalReleases). None of the four has awaiting_person, so the rule
	// answers nothing of a wait on a person. Each one's waiting line holds only tree roots
	// (record/project.go:43, claim.IsTreeRoot).
	keptToDone = ruleSpec{keepsAllPhases: true, rootsOnly: true}
)

// ruleSpecFor is the slot-keeping properties of the release rule name, with any `+` parameters.
// Each named release is as its own tag ran; every other name, `main` among them, is the daemon's
// own rule (keptThroughReview).
func ruleSpecFor(name string) ruleSpec {
	name, _, _ = strings.Cut(name, "+")
	switch name {
	case "legion-v19.57.3":
		return keptToReadyMark
	case "legion-v26.39.2":
		return candidateEarlySlots
	case "legion-v26.108.2":
		return candidateStepSlots
	case "legion-v26.112.0", "legion-v26.134.1":
		return candidateBoundSlots
	default:
		return keptThroughReview
	}
}

func (r ruleSpec) phaseKeepsSlot(p Phase) bool {
	if r.keptPhases != nil {
		return slices.Contains(r.keptPhases, p)
	}
	if p == PhaseAwaitingPerson && r.personWaitGivesBack {
		return false
	}
	if r.keepsAllPhases {
		return p != PhaseDone && p != PhaseAwaitingChildren
	}
	switch p {
	case PhaseAdmitted, PhasePlanning, PhaseImplementing, PhaseTesting, PhaseReviewing, PhaseStep,
		PhaseAwaitingPerson, PhaseHeld:
		return true
	default:
		return false
	}
}

type slotMove struct {
	at     time.Time
	issue  string
	given  bool
	kind   string
	reason string
}

type visit struct {
	phase       Phase
	enter, exit time.Time
	before      bool
	in, out     *move
	left        bool
	workerStart time.Time
	// startUnread is why no build in force can say whether the run had started by workerStart,
	// "" where one can (workerStart): the segment stays, and its start is an unreadable input.
	// startRests is every reason that start rested on, one for each unproved visit of the run, the
	// first of them startUnread.
	startUnread string
	startRests  []string
	segment     *window.WorkSegment
	workerless  bool
	merge       *move
}

type move struct {
	at                       time.Time
	from, to                 Phase
	recordedFrom, recordedTo Phase
	trigger                  Trigger
	cause                    string
	drop                     string
	// task is the task the move's `workflow: phase changed` line names, "" where it names none, as a
	// plan of one task and a run with no plan rows do, and the task of the PhaseEntryConflict line
	// paired with it (readDecisionLines), which agrees with a task the move's own line names.
	// conflictEntry is the entry the paired line names: the conflict state of that task's pull
	// request, or an entry of no pull request where the task has none (NoPullRequest). It is nil
	// where no line pairs.
	task          string
	conflictEntry *window.ConflictEntry
}

type launch struct {
	at        time.Time
	role      Role
	resumed   bool
	endedHold bool
	turns     int
}

type issueTrace struct {
	key, project       string
	repo               string
	dispatch           []DispatchEvent
	entries            []window.Entry
	visits             []visit
	slots              []window.SlotSpan
	waits              []window.Wait
	turns              []window.Turn
	turnClaims         []ClaimRef
	pods               []window.PodSpan
	gates              []window.GateEvent
	children           []window.ChildFiling
	leaves             []window.Leave
	lingers            []window.Linger
	ready              []time.Time
	queueDrops         []window.QueueDrop
	mergeForwards      []window.MergeForwardRound
	mergeStateReads    []window.MergeStateRead
	freshRetries       []window.FreshRetry
	queuedDecisions    []window.QueuedDecision
	queued             []time.Time
	workflow           []window.WorkflowSpan
	launches           []launch
	linkedPullRequests map[string]int
	attributions       []DispatchAttribution
	// podUID is the UID of the pod of the last of pods, as a launch in it named it; "" where only
	// a pod's start line named that pod (podStarted).
	podUID string

	handovers []window.RootHandover
	// initialPhase is the sourced pre-reach observation, not an executable visit transition.
	initialPhase *PhaseChanged
	retroLines   []window.RunRetroLine
	taskMoves    []window.TaskPhaseMove
	// taskWork proves startedness at a native task move, independently of whether the
	// aggregate moved. It supplies no anchor before that observation.
	taskWork []time.Time
	// named is each tree a daemon line names the issue under, in line order. An entry's
	// tree can be inferred from Dispatch; only these observations show the daemon's record.
	named []window.TreeAt
	// leftTrees is the tree each native leave line names at its instant: the daemon's record of
	// the issue's tree then. It is kept apart from the entries' trees, which Dispatch parents can
	// give, and serves only as a later orphan's former tree (leftTree).
	leftTrees []window.TreeAt
	// carriedWork is each instant the history carry shows physical work of the issue before the
	// reach: a phase move that proves its run had started (provesStartAt) or a first-phase grant
	// (readHistoryLine). It bounds a run's start from above (workflowHistory); it is no visit and no
	// first-run anchor.
	carriedWork []time.Time
	// linkUnread is why each link wait whose stretch of flight starts on a reading the reader cannot
	// read rests on that reading, by the wait's start (linkWaits); a slot reading takes no answer
	// from such a wait (slotReading.givesBack).
	linkUnread map[time.Time]string
	// Slot evidence is kept per issue so admission notices never scan the project's history.
	slotObservedAt time.Time
	// conflictRules is each ConflictRuleEvaluated line of the issue at a read of GitHub's merge
	// state, and phaseEntries each PhaseEntryConflict line of it, in log order; readDecisionLines
	// gives each to the read or the move it names.
	conflictRules []ConflictRuleEvaluated
	phaseEntries  []PhaseEntryConflict
}

type traceResult struct {
	project   string
	from      time.Time
	start     time.Time
	gateLines bool
	gateSteps []string
	issues    map[string]*issueTrace
	slots     []slotMove
	caps      []window.CapAt
	boots     []window.Boot
	downSpans []window.Span
	pauses    []window.PauseSpan
	// rankReads is each delivery-rank state the daemon's rank lines of the project name, in time
	// order (rankStateAt), the last one open while no later line or process start has ended it.
	rankReads []window.RankRead
	unplaced  []window.UnreadableInput
	// agreedReadings is how many readings two or more candidate builds decided by agreeing on the
	// answer (reentryHistory.agree).
	agreedReadings int
	// stoppedSpanLines counts the native lines inside the record's stopped spans readings asked a
	// rule of (reentryHistory.stoppedLines).
	stoppedSpanLines window.StoppedSpanLines
}

// slotCandidate is a build in force at an instant with the slot rule the reader holds for it: its
// name, its rule, and the phases of its code, about each of which alone it answers a question, nil
// for a part's rule, which its name gives for every phase (ruleSpecFor).
type slotCandidate struct {
	name, commit string
	rule         ruleSpec
	phases       []Phase
}

// slotCandidatesAt is each build in force at at (inForceAt) with its slot rule, and why one cannot
// be read, "" where each can: from the window's first part on the part's rule by name, and before
// that part, before the reach or inside it, each candidate build the release record names there with
// its frozen slot rule (historicalRule.slot). The first part is never extended back. A missing
// release, a stopped or unknown daemon, an unread build and a read build with no frozen slot rule
// leave the instant with none, so a rule is never guessed; inside a stopped span, an instant a
// native line falls at (nativeAt: a move, a ready mark or a wait a native line opens) takes the
// builds of the processes that may have written it, while an instant no native line falls at, such
// as a Dispatch event's, does not.
func (b *traceBuilder) slotCandidatesAt(at time.Time) ([]slotCandidate, string) {
	builds, part, reason := b.history.inForceAt(at, b.history.nativeAt(at))
	switch {
	case part != nil:
		return []slotCandidate{{name: part.Rule, rule: ruleSpecFor(part.Rule)}}, ""
	case reason != "":
		return nil, reason
	}
	candidates := make([]slotCandidate, len(builds))
	for i, build := range builds {
		if build.rule.slot == nil {
			return nil, "no frozen slot rule reads build " + build.name + " in force at " + at.Format(time.RFC3339Nano)
		}
		candidates[i] = slotCandidate{name: build.name, commit: cmp.Or(build.commit, build.name), rule: *build.rule.slot, phases: build.rule.phases}
	}
	return candidates, ""
}

// anySlot is what some frozen slot rule keeps: a slot in every phase one of them keeps it in, given
// back for no wait and at no ready mark. So a slot reading that reads it where a rule cannot be read
// infers each slot some rule would infer, and gives it back only where every rule would (slotReading).
var anySlot = ruleSpec{keepsAllPhases: true}

// slotQuestion is one question a slot reading asks at an instant (slotReading.ask): what it asks,
// the phase a build's code must have to answer it, "" where every build's can, each rule's answer,
// and anySlot's, which a reading that cannot read the answer takes.
type slotQuestion struct {
	what   string
	phase  Phase
	answer func(ruleSpec) bool
	// fact names a missing runtime input, not an unread source predicate.
	fact   func(ruleSpec) string
	unread bool
}

// slotReading reads each answer one inference of iss's slot needs: the answer every build in force
// at the instant gives (ask), and anySlot's wherever they give none. It records an answer it cannot
// read as one unreadable input of iss naming the instant and why, once for each issue and reason,
// and keeps in reasons each such reason it met, in order, and in added each whose input it was the
// first to record; an answer resting on another reading that could not be read stays unread with
// that reading's reason (carry). A give-back read where the answer is read ends the slot whatever it
// held before, so the slot's end is decided wherever such an answer or anySlot gives it back. A slot
// inferred under a reading with reasons is one no rule the reader reads decides (unknownSlot).
type slotReading struct {
	b              *traceBuilder
	iss            *issueTrace
	reasons, added []string
}

// ask poses q to every build in force at at (slotCandidatesAt), each with the same inputs, and reads
// the answer where each holds a rule the reader holds, each one's code has the phase q asks about,
// and all give the same answer, whether or not their whole rules agree; where two or more build gave
// it, it is a reading decided by agreement (reentryHistory.agree). Elsewhere it takes anySlot's
// answer, with an unreadable input naming the instant and why: no rule held, a build with no such
// phase, or builds that answer differently.
func (r *slotReading) ask(at time.Time, q slotQuestion) bool {
	candidates, reason := r.b.slotCandidatesAt(at)
	var answer bool
	for i, c := range candidates {
		if q.phase != "" && c.phases != nil && !slices.Contains(c.phases, q.phase) {
			reason = "build " + c.name + " in force at " + at.Format(time.RFC3339Nano) + " has no " + string(q.phase) + " phase to answer " + q.what
			break
		}
		if q.fact != nil {
			if why := q.fact(c.rule); why != "" {
				reason = c.name + ": " + why
				break
			}
		}
		if got := q.answer(c.rule); i == 0 {
			answer = got
		} else if got != answer {
			names := make([]string, len(candidates))
			for j, c := range candidates {
				names[j] = c.name
			}
			reason = "candidate builds in force at " + at.Format(time.RFC3339Nano) + " disagree on " + q.what + ": " + strings.Join(names, ", ")
			break
		}
	}
	if reason != "" {
		reason = "slot rule unread: " + reason
		if r.b.history.stoppedAt(at) {
			r.b.stoppedSlots = append(r.b.stoppedSlots, stoppedSlot{issue: r.iss.key, reason: reason, at: at})
		}
		if seen := [2]string{r.iss.key, reason}; !r.b.slotUnread[seen] {
			r.b.slotUnread[seen] = true
			r.b.unplaced("slot", r.iss.key, "%s", reason)
			r.added = append(r.added, reason)
		}
		r.carry(reason)
		return q.unread
	}
	commits := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		commits[c.commit] = true
	}
	r.b.history.answerStopped(at)
	r.b.history.agree(r.iss.key, at, q.what, len(commits))
	return answer
}

// carry keeps reason, why an answer the reading needs cannot be read, among its reasons.
func (r *slotReading) carry(reason string) {
	if !slices.Contains(r.reasons, reason) {
		r.reasons = append(r.reasons, reason)
	}
}

// keeps says whether the slot stays in phase p at at. Where the issue stands in another issue's
// tree at at (treeOf), it asks of a member: a rule whose waiting line holds only tree roots
// (ruleSpec.rootsOnly) gives a member no slot in any phase, so none stays.
func (r *slotReading) keeps(at time.Time, p Phase) bool {
	what := "whether a slot stays in " + string(p)
	member := treeOf(r.iss, at) != r.iss.key
	if member {
		what = "whether a slot of a member of " + treeOf(r.iss, at) + "'s tree stays in " + string(p)
	}
	return r.ask(at, slotQuestion{what: what, phase: p,
		answer: func(rule ruleSpec) bool { return rule.phaseKeepsSlot(p) && !(member && rule.rootsOnly) },
		fact:   func(rule ruleSpec) string { return r.candidateSlotFact(at, p, rule) },
		unread: anySlot.phaseKeepsSlot(p)})
}

// keepsStanding says whether an already-held slot stays in phase p at a later completed-boot
// checkpoint at at. Unlike keeps, it does not apply ruleSpec.rootsOnly: no roots-only build's boot
// reconcile releases an already-held slot merely because its issue is a tree member
// (9689e2c5 admit/admit.go:460,503,1037-1047; e614c109 admit/admit.go:277,319,696-700).
func (r *slotReading) keepsStanding(at time.Time, p Phase) bool {
	return r.ask(at, slotQuestion{what: "whether a slot stays in " + string(p), phase: p,
		answer: func(rule ruleSpec) bool { return rule.phaseKeepsSlot(p) },
		fact:   func(rule ruleSpec) string { return r.candidateSlotFact(at, p, rule) },
		unread: anySlot.phaseKeepsSlot(p)})
}

// readsMark says whether the slot goes back at a merger's ready mark at at.
func (r *slotReading) readsMark(at time.Time) bool {
	return r.ask(at, slotQuestion{what: "whether the slot goes back at a merger's ready mark", phase: PhaseMerging,
		answer: func(rule ruleSpec) bool { return rule.readsReadyMark }})
}

// givesBack says whether the slot goes back at at for w (givesBackFor): a wait on a person asks of
// awaiting_person, and a hold of held. A link wait whose start rests on a work start the reader
// cannot read (issueTrace.linkUnread) is no input to read it from, so the answer stays unread with
// that start's reason, as anySlot's.
func (r *slotReading) givesBack(at time.Time, w window.Wait) bool {
	if reason := r.iss.linkUnread[w.Start]; w.Kind == window.WaitLink && reason != "" {
		r.carry(reason)
		return false
	}
	var phase Phase
	switch w.Kind {
	case window.WaitPerson:
		phase = PhaseAwaitingPerson
	case window.WaitHeld:
		phase = PhaseHeld
	}
	excluded := false
	return r.ask(at, slotQuestion{what: "whether the slot goes back for a " + w.Kind + " wait", phase: phase,
		answer: func(rule ruleSpec) bool { return !excluded && givesBackFor(w, rule) },
		fact: func(rule ruleSpec) string {
			var reason string
			excluded, reason = r.candidateWaitFact(at, w, rule)
			return reason
		}})
}

// forgetSlotUnreads drops the unreadable input of issue for each reason in added, the inputs some
// readings recorded first, that needed lacks, the reasons the outcome of those readings rests on:
// no slot inference needs it any longer, so a later reading that does records it again.
func (b *traceBuilder) forgetSlotUnreads(issue string, added, needed []string) {
	for _, reason := range added {
		if slices.Contains(needed, reason) {
			continue
		}
		delete(b.slotUnread, [2]string{issue, reason})
		b.t.unplaced = slices.DeleteFunc(b.t.unplaced, func(u window.UnreadableInput) bool {
			return u.Kind == window.UnplacedSlotInput && u.Subject == issue && u.Reason == reason
		})
	}
}

// unknownSlot is span, inferred under a reading that could not read every rule it needed, as a
// slot no rule the reader reads decides (window.SlotSpan.Unknown): from its start until the end the
// reading gave it (slotEnd), where it gave one, or the issue's next slot line, leave or move into
// done, whichever comes first, open where none comes, with reason naming the instant and why.
func unknownSlot(iss *issueTrace, span window.SlotSpan, reason string) window.SlotSpan {
	span.Unknown, span.Reason = true, reason
	end := func(at time.Time) {
		if at.After(span.Start) && (span.End.IsZero() || at.Before(span.End)) {
			span.End = at
		}
	}
	for _, s := range iss.slots {
		end(s.Start)
	}
	for _, leave := range iss.leaves {
		end(leave.At)
	}
	for _, v := range iss.visits {
		if v.out != nil && v.out.to == PhaseDone {
			end(v.out.at)
		}
	}
	return span
}

type readEvent struct {
	event DispatchEvent
	// repo is the repository an issue event's payload names and linked the pull request of
	// each repository its external links name (readIssueExtra); conflictPost says the event
	// is the merger's own post of a move a conflict made (mergerConflictPost). Each is read
	// as the line is read, so that no raw line is held until the window is built.
	repo         string
	linked       map[string]int
	conflictPost bool
	// applyAt differs only for explicitly recorded stopped-daemon catch-up.
	// event.At keeps Dispatch's original timestamp in the published history.
	applyAt    time.Time
	historical bool
	snapshot   bool
	ignored    bool
	incomplete string
}

func (e readEvent) at() time.Time {
	if !e.applyAt.IsZero() {
		return e.applyAt
	}
	return e.event.At
}

type turnAt struct {
	issue string
	index int
}

type entryRef struct {
	issue string
	index int
}

type awaitedLeave struct {
	todo   DispatchEvent
	status string
}

type reentry struct {
	event DispatchEvent
	after time.Time
}

type shownStates struct {
	at     []time.Time
	states []*DispatchIssueState
}

func shownOf(iss *issueTrace) shownStates {
	var s shownStates
	for _, ev := range iss.dispatch {
		if ev.Issue != nil {
			s.at = append(s.at, ev.At)
			s.states = append(s.states, ev.Issue)
		}
	}
	return s
}

func (s shownStates) stateAt(at time.Time) *DispatchIssueState {
	i := sort.Search(len(s.at), func(i int) bool { return s.at[i].After(at) })
	if i == 0 {
		return nil
	}
	return s.states[i-1]
}

type traceBuilder struct {
	t             *traceResult
	recordLines   bool
	turns         map[string]turnAt
	buffered      []slotMove
	backKind      map[string]string
	starting      bool
	last          time.Time
	children      map[string][]string
	treeEntered   map[string]bool
	named         map[entryRef]bool
	parked        map[string]uint64
	awaitingLeave map[string]awaitedLeave
	reentering    map[string]reentry
	shown         map[string]shownStates
	posts         map[string][]time.Time
	history       *reentryHistory
	// unknownEnds is the unreadable input of each turn a production check's close left with an
	// unknown end (window.Turn.EndUnknown), kept until the trace's end: the turn's own end line
	// shows its end, and drops its entry (turnEnds).
	unknownEnds map[turnAt]window.UnreadableInput
	// slotUnread is each issue and reason a slot reading has recorded as an unreadable input
	// (slotReading), so each unread slot rule is one unreadable input of its issue.
	slotUnread map[[2]string]bool
	// reachAdded is the reasons whose unreadable input the first inference of each issue's slot from
	// the reach recorded (inferSlots); its second inference drops each it no longer needs
	// (endReachSlotsAtWaits).
	reachAdded map[string][]string
	// stoppedSlots is each slot rule a reading left unread at a native line inside a stopped span:
	// its issue, its reason and its instant. The instant counts as unread only where the window
	// keeps that reason's unreadable input (unreadStoppedReadings), never where forgetSlotUnreads
	// dropped it with a discarded reading.
	stoppedSlots []stoppedSlot
}

// stoppedSlot is one slot rule a reading left unread at a native line inside a stopped span.
type stoppedSlot struct {
	issue, reason string
	at            time.Time
}

// unreadStoppedReadings marks unread each stopped-span instant where the window keeps an unreadable
// input carrying a reading's reason there (reentryHistory.unreadStopped): a slot reason the window
// still holds, and a production check role's reason a kept turn-end input gives. A run start's
// reasons are marked where its workflow-start input is kept (segments), and a role an exit's
// contrary-activity input rests on where that input is raised (keepRoleUnread). A reason no kept
// input carries marks nothing.
func (b *traceBuilder) unreadStoppedReadings() {
	for _, slot := range b.stoppedSlots {
		if b.slotUnread[[2]string{slot.issue, slot.reason}] {
			b.history.unreadStopped(slot.at)
		}
	}
	for _, read := range b.history.stoppedReadings {
		if read.role && slices.ContainsFunc(b.t.unplaced, func(u window.UnreadableInput) bool {
			return u.Kind == window.TurnEndInput && u.Reason == "unread production-check role: "+read.reason
		}) {
			b.history.unreadStopped(read.at)
		}
	}
}

// buildTrace reads the window's parts, data's daemon lines, carries and each issue's Dispatch
// events into one trace, in the order of time, reading the release record's builds before the
// window's first part. data's events are the trace's to take: the events of each issue are merged
// into one list and the issue's own list is released as it is merged, so that the events of a
// window of any size are held once and not twice.
func buildTrace(data *rawDirData, parts []window.Part, releaseRecord []ReleaseSpan, releaseBoots ...time.Time) traceResult {
	manifest, lines, carried, slots, phases, carry, rawEvents := data.manifest, data.logLines, data.carriedGates,
		data.carriedSlots, data.carriedPhases, data.history, data.events
	start := manifest.From.Add(-time.Duration(manifest.Before))
	history := newReentryHistory(manifest, parts, rawEvents, lines, carried, slots, phases, carry, releaseRecord, releaseBoots)
	// Catch-up can defer an issue's first saved observation until after the
	// reach. It still identifies the issue whose earlier physical state is
	// carried; deferring its status must not discard that state.
	var deferredPhaseProjects map[string]string
	for _, phase := range phases {
		for _, read := range rawEvents[phase.Issue] {
			if read.event.Issue == nil || read.ignored {
				continue
			}
			if read.historical && read.at().After(start) {
				if deferredPhaseProjects == nil {
					deferredPhaseProjects = make(map[string]string)
				}
				deferredPhaseProjects[phase.Issue] = read.event.Project
			}
			break
		}
	}

	held := make(map[string]bool)
	if len(manifest.Lines) > 0 {
		for _, msg := range manifest.Lines {
			held[msg] = true
		}
	} else {
		for _, line := range lines {
			held[line.Head().Msg] = true
		}
		for _, line := range carried {
			held[line.Head().Msg] = true
		}
	}

	var filteredLines []LogLine
	for _, line := range lines {
		if held[line.Head().Msg] {
			filteredLines = append(filteredLines, line)
		}
	}
	slices.SortStableFunc(filteredLines, func(a, b LogLine) int { return a.Head().Time.Compare(b.Head().Time) })

	read := 0
	for _, evs := range rawEvents {
		read += len(evs)
	}
	events := make([]readEvent, 0, read)
	for _, key := range slices.Sorted(maps.Keys(rawEvents)) {
		var last time.Time
		for _, ev := range rawEvents[key] {
			if ev.event.At.Before(last) {
				ev.event.At = last
			}
			last = ev.event.At
			events = append(events, ev)
		}
		delete(rawEvents, key)
	}
	slices.SortStableFunc(events, func(a, b readEvent) int {
		if order := a.at().Compare(b.at()); order != 0 {
			return order
		}
		if a.at().Before(start) || a.historical || b.historical {
			return 0 // stable merge retains each issue's Dispatch sequence.
		}
		return cmp.Compare(a.event.ID, b.event.ID)
	})

	b := traceBuilder{
		t: &traceResult{
			project:   manifest.Project,
			from:      manifest.From.UTC(),
			start:     start.UTC(),
			gateLines: held[gateOpenedMsg] || held[gateClosedMsg],
			gateSteps: manifest.GateSteps,
			issues:    make(map[string]*issueTrace),
		},
		recordLines:   held[passMovedSlotsMsg],
		turns:         make(map[string]turnAt),
		backKind:      make(map[string]string),
		treeEntered:   make(map[string]bool),
		named:         make(map[entryRef]bool),
		parked:        make(map[string]uint64),
		awaitingLeave: make(map[string]awaitedLeave),
		reentering:    make(map[string]reentry),
		posts:         make(map[string][]time.Time),
		history:       history,
		unknownEnds:   make(map[turnAt]window.UnreadableInput),
		slotUnread:    make(map[[2]string]bool),
		reachAdded:    make(map[string][]string),
	}
	for key, project := range deferredPhaseProjects {
		b.issue(key).project = project
	}
	for _, line := range carried {
		if held[line.Head().Msg] {
			b.gateLine(line)
		}
	}

	seeded := len(phases) == 0
	for i, j, k := 0, 0, 0; i < len(events) || j < len(filteredLines) || k < len(carry.lines); {
		// A carried line before the reach falls among the saved Dispatch events in time order,
		// after an event of its own instant: a leave follows the status write it applies.
		if k < len(carry.lines) {
			at := carry.lines[k].Head().Time
			if (i == len(events) || at.Before(events[i].at())) && (j == len(filteredLines) || at.Before(filteredLines[j].Head().Time)) {
				b.readHistoryLine(carry.lines[k])
				k++
				continue
			}
		}
		if !seeded && (i == len(events) || events[i].at().After(start)) &&
			(j == len(filteredLines) || !filteredLines[j].Head().Time.Before(start)) {
			b.seedCarriedPhases(phases)
			seeded = true
		}
		if i < len(events) && (j == len(filteredLines) || !events[i].at().After(filteredLines[j].Head().Time)) {
			b.onEvent(events[i])
			i++
			continue
		}
		b.onLine(filteredLines[j])
		j++
	}
	if !seeded {
		b.seedCarriedPhases(phases)
	}
	b.seedCarriedSlots(slots)
	b.finish()
	b.unreadGateHistory()
	b.unreadHandoverHistory()
	b.t.agreedReadings = len(b.history.agreed)
	b.unreadStoppedReadings()
	b.t.stoppedSpanLines = b.history.stoppedLines()
	return *b.t
}

// unreadHandoverHistory keeps a missing initial HandedOverFrom clear visible in the input.
// A historical holder may have been promoted without another slot grant. A later native
// phase move proves only an upper bound, so it cannot fill the earlier interval by inference.
func (b *traceBuilder) unreadHandoverHistory() {
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		iss := b.t.issues[key]
		entry := iss.entryAt(b.t.from)
		if entry == nil || entry.TreeAt(b.t.from) != key || iss.leftAt(b.t.from) {
			continue
		}
		if !iss.holdsSlotAt(b.t.from) {
			continue
		}
		var handover window.RootHandover
		for _, fact := range iss.handovers {
			if !fact.At.After(b.t.from) {
				handover = fact
			}
		}
		evidenced := !handover.At.IsZero()
		if !evidenced {
			handover = iss.ownershipHandover(entry, b.t.from)
		}
		// A mark at the window's start is the run's own to promote.
		if handover.At.IsZero() || evidenced && !handover.At.Before(b.t.from) {
			continue
		}
		if window.HandoverCleared(key, handover, iss.entries, iss.slots, b.t.from) {
			continue
		}
		// readmit itself writes todo and HandedOver. Only a later Dispatch observation
		// can refute those writes; an older in_progress echo cannot do so.
		refuted := false
		for _, ev := range slices.Backward(iss.dispatch) {
			if ev.Issue != nil && !ev.At.After(b.t.from) {
				refuted = ev.At.After(handover.At) && (ev.Issue.Status != "todo" || !hasLegionLabel(ev.Issue.Labels))
				break
			}
		}
		if refuted {
			continue
		}
		b.t.unplaced = append(b.t.unplaced, window.UnknownInitialHandover(key, handover.At, b.t.from))
	}
}

// ownershipHandover identifies a possible legacy handover without inventing a mark fact.
// A later own-tree phase move can prove promotion; ownership alone cannot say when it happened.
func (iss *issueTrace) ownershipHandover(entry *window.Entry, until time.Time) window.RootHandover {
	handover := window.OwnershipHandover(iss.key, iss.entries, entry, until)
	if initial := iss.initialPhase; !handover.At.IsZero() && initial != nil &&
		!initial.Time.Before(handover.At) && !initial.Time.After(until) && iss.ownTreePhase(initial.Tree, initial.PhysicalPhase()) {
		return window.RootHandover{}
	}
	for _, visit := range iss.visits {
		if move := visit.out; !handover.At.IsZero() && move != nil && !move.at.Before(handover.At) && !move.at.After(until) &&
			iss.ownTreePhase(treeOf(iss, move.at), move.to) {
			return window.RootHandover{}
		}
	}
	return handover
}

// handedOver applies a native readmission (admit's readmit) or first admission as a root
// (putNewRoot), which share the orphan line. readmit writes HandedOverFrom only where the tree
// the record named is not the issue's own. A fresh record and a root re-admitting itself write
// none; a re-admitted root keeps a mark its earlier handover left. The hand-over line names the
// tree the record named; the orphan line names only the Dispatch parent, so its former tree is
// the issue's own earlier membership.
func (b *traceBuilder) handedOver(iss *issueTrace, l RootHandedOver, at time.Time) {
	entry := iss.entryAt(at)
	if entry == nil {
		if l.From != iss.key {
			// A hand-over line names its tree; only an orphan line's missing entry leaves the
			// former tree unknown. Each prefix lets the census count its kind apart.
			prefix := "orphan former tree incomplete"
			if l.Msg == "admission hand-over" {
				prefix = "hand-over incomplete"
			}
			b.unplaced(window.QueuedRootInput, iss.key, "%s: %s at %s has no generation entry of the issue", prefix, l.Msg, at.Format(time.RFC3339Nano))
		}
		return
	}
	from, source, reason := l.From, "native-handover", ""
	newEntry := false
	if from == "" {
		from, newEntry, source, reason = b.formerTree(iss, entry, at)
	} else if from == iss.key {
		_, newEntry, _, _ = b.formerTree(iss, entry, at)
	}
	if reason != "" {
		b.unplaced(window.QueuedRootInput, iss.key, "orphan former tree incomplete: %s at %s: %s",
			l.Msg, at.Format(time.RFC3339Nano), reason)
		return
	}
	if newEntry {
		// enter inferred this generation's tree from Dispatch. Native root admission
		// records its own tree, not that parent guess; this is no membership transfer.
		entry.Tree = iss.key
		if from == "" {
			// putNewRoot starts at one, not at the Dispatch parent's generation.
			entry.Generation = 1
		}
	}
	if from != "" && from != iss.key {
		iss.handovers = append(iss.handovers, window.RootHandover{At: at, From: from, Source: source})
	}
	if !newEntry && from != "" && from != iss.key {
		b.generationMoved(iss, iss.key, at, 0, false)
	} else {
		iss.movedInto(iss.key, at)
	}
}

// formerTree reads membership before this native admission. A native leave resolves a conflicting
// parent-derived entry only inside leftTree's fences. Otherwise the fallback is the release's
// stored tree, proved from its recording and subsequent events (storedTree), never today's parent.
// newEntry identifies a Dispatch-inferred entry opened by this admission's observation.
func (b *traceBuilder) formerTree(iss *issueTrace, entry *window.Entry, at time.Time) (tree string, newEntry bool, source, reason string) {
	within := func(when time.Time) bool { return !when.Before(entry.At) && !when.After(at) }
	recorded := within(iss.slotObservedAt) ||
		slices.ContainsFunc(iss.named, func(named window.TreeAt) bool { return within(named.At) }) ||
		slices.ContainsFunc(iss.visits, func(v visit) bool { return v.before && within(v.enter) })
	var lastNamed time.Time
	for _, named := range slices.Backward(iss.named) {
		if named.At.After(at) {
			continue
		}
		lastNamed = named.At
		if named.Tree != iss.key {
			earlier := iss.entryAt(named.At)
			if earlier == nil || earlier.TreeAt(named.At) != named.Tree {
				if left, ok := iss.leftTree(entry, at); ok && !recorded && left == named.Tree {
					return left, true, "native-leave", ""
				}
				return "", false, "", "native line names another tree with no entry or generation-fenced leave of it"
			}
		}
		break
	}
	// The orphan line resolves the observation that handed it over, not an earlier possible
	// readmission. Later native membership can resolve that observation already.
	until := at
	if trigger := handedAt(iss, at); !trigger.IsZero() && !lastNamed.After(trigger) {
		until = trigger
	}
	if lastNamed.IsZero() && len(iss.entries) == 1 && entry.At.Equal(until) &&
		len(iss.dispatch) > 0 && iss.dispatch[0].Seq == 1 {
		// The first observation itself produced this native orphan line: putNewRoot,
		// not readmit of a previously recorded child (v22.14.1 admit.go:955-985), where no
		// earlier todo may have recorded the child first (unrecordedBefore).
		if reason := unrecordedBefore(iss, entry.At); reason != "" {
			return "", false, "", reason
		}
		return "", true, "stored-tree", ""
	}
	tree, reason = b.storedTree(iss, until, nil)
	if reason != "" {
		return "", false, "", reason
	}
	newEntry = !recorded && entry.At.Equal(until) && window.PreviousEntry(iss.entries, entry.At) != nil
	source = "stored-tree"
	if !lastNamed.IsZero() {
		source = "native-line"
	}
	if left, ok := iss.leftTree(entry, at); ok && left == tree {
		source = "native-leave"
	}
	return tree, newEntry, source, ""
}

// leftTree is the former tree a native leave gives an orphan at at whose entry is entry. The leave
// line names the record's tree at its instant (leave, v22.14.1 workflow/linger.go:70-71, given the
// record dispatchIssue read, workflow/engine.go:326 and :455). Before the orphan reads that tree
// (admit/admit.go:1226-1242, :1318, :1340-1342), only readmit (:1336) and adoption
// (workflow/adopt.go:255-277) change it: ReenterChild keeps it (workflow/engine.go:722-756, :785),
// and an observation never changes it (admit/admit.go:1262-1265). So the leave stands only for the
// run it ended: the latest leave at or before at, in the entry directly before entry, where the
// observation that brought the issue back opened entry and handed it over (returnHandsOver), and
// no membership move of either entry follows the leave. Elsewhere it gives no former tree: a
// re-entry between, an observation whose labels are missing, or an adoption since.
func (iss *issueTrace) leftTree(entry *window.Entry, at time.Time) (string, bool) {
	var left window.TreeAt
	for _, each := range iss.leftTrees {
		if !each.At.After(at) {
			left = each
		}
	}
	run := iss.entryAt(left.At)
	if left.At.IsZero() || run == nil || run == entry || window.PreviousEntry(iss.entries, entry.At) != run || !returnHandsOver(iss, at) {
		return "", false
	}
	for _, e := range []*window.Entry{run, entry} {
		if slices.ContainsFunc(e.Trees, func(moved window.TreeAt) bool { return moved.At.After(left.At) && !moved.At.After(at) }) {
			return "", false
		}
	}
	return left.Tree, true
}

// returnHandsOver says whether the observation that brought iss back after its last exit at or
// before at, its first todo since, is the latest that hands it to Legion (handedAt).
func returnHandsOver(iss *issueTrace, at time.Time) bool {
	var back time.Time
	exited := false
	for _, ev := range iss.dispatch {
		if ev.Issue == nil {
			continue
		}
		if ev.At.After(at) {
			break
		}
		if OutOfWorkflow(ev.Issue.Status) {
			exited, back = true, time.Time{}
		} else if exited && back.IsZero() && ev.Issue.Status == "todo" {
			back = ev.At
		}
	}
	return !back.IsZero() && handedAt(iss, at).Equal(back)
}

// handedAt is the time of iss's latest Dispatch observation at or before at that hands it to
// Legion: a todo with the legion label after an observation that was not both, the change admit's
// orphan acts on (v22.14.1 admit/admit.go:1151, :1220-1229). A todo with the label after one is no
// change there (:1227) and keeps it. It is zero where none does, or where an observation since
// lacks the labels that would decide it.
func handedAt(iss *issueTrace, at time.Time) time.Time {
	var handed time.Time
	var prev *DispatchIssueState
	for _, ev := range iss.dispatch {
		if ev.Issue == nil {
			continue
		}
		if ev.At.After(at) {
			break
		}
		switch now := ev.Issue; {
		case now.LabelsMissing:
			handed = time.Time{}
		case now.Status != "todo" || !hasLegionLabel(now.Labels):
		case prev == nil || prev.Status != "todo" || !prev.LabelsMissing && !hasLegionLabel(prev.Labels):
			handed = ev.At
		case prev.LabelsMissing: // a todo whose labels are missing came before this one
			handed = time.Time{}
		}
		prev = ev.Issue
	}
	return handed
}

func (b *traceBuilder) issue(key string) *issueTrace {
	iss, ok := b.t.Issues(key)
	if !ok {
		project, _, _ := strings.Cut(key, "-")
		if issueKey.MatchString(key) && b.t.project != "" && strings.EqualFold(project, b.t.project) {
			project = b.t.project
		}
		iss = &issueTrace{key: key, project: project}
		b.t.issues[key] = iss
	}
	return iss
}

func (t *traceResult) Issues(key string) (*issueTrace, bool) {
	iss, ok := t.issues[key]
	return iss, ok
}

// canonicalRepos gives each issue of the trace the canonical name of the repository its events
// name and of the repository each of its reads of a merge state and its conflict lines name: a
// repository GitHub renamed is one repository, and every reading of the window names it by the
// name it has now.
func (t *traceResult) canonicalRepos(renames repoRenames) {
	for _, iss := range t.issues {
		iss.repo = renames.canonical(iss.repo)
		for i := range iss.mergeStateReads {
			iss.mergeStateReads[i].Repo = renames.canonical(iss.mergeStateReads[i].Repo)
		}
		for i := range iss.conflictRules {
			if pr := iss.conflictRules[i].PullRequest; pr != nil {
				pr.Repo = renames.canonical(pr.Repo)
			}
		}
		for i := range iss.phaseEntries {
			if pr := iss.phaseEntries[i].PullRequest; pr != nil {
				pr.Repo = renames.canonical(pr.Repo)
			}
		}
	}
}

// readDecisionLines gives each of iss's conflict lines to the one read of a merge state or the
// one phase move of iss it names, and to no other (pairLines): a ConflictRuleEvaluated line of a
// merge-state read fills the Conflict of the read of the same pull request, head, base commit and
// read time, at the issue's generation there, and sets the read's Task to the line's; a
// PhaseEntryConflict line fills the conflictEntry of the move of the same commit moment, into the
// phase the line names, of the task the move's own line names where it names one, at the issue's
// generation there, and gives the move the line's task, which agrees with any its own line names.
// A line whose entered task has no pull request gives the move an entry that says so
// (NoPullRequest): the frozen builds' mergeForwardOnEntry reads nothing at such an entry, which a
// move no line pairs with does not establish. A line that names no read or move, or more
// than one, or one another line names too, fills nothing: the read keeps no task, and the move
// the task its own line names.
func (iss *issueTrace) readDecisionLines() {
	reads := iss.mergeStateReads
	for at, line := range pairLines(len(iss.conflictRules), len(reads), func(line, read int) bool {
		return iss.conflictRules[line].names(&reads[read], iss.entries)
	}) {
		if line >= 0 {
			rule := &iss.conflictRules[line]
			reads[at].Task, reads[at].Conflict = rule.Task, rule.conflictRead()
		}
	}
	var moves []*move
	for i := range iss.visits {
		if out := iss.visits[i].out; out != nil {
			moves = append(moves, out)
		}
	}
	for at, line := range pairLines(len(iss.phaseEntries), len(moves), func(line, m int) bool {
		return iss.phaseEntries[line].enters(moves[m], iss.entries)
	}) {
		if line >= 0 {
			entry := &iss.phaseEntries[line]
			moves[at].task, moves[at].conflictEntry = entry.Task, entry.conflictEntry(moves[at])
		}
	}
}

// pairLines is, for each of targets targets (reads or moves), the line of lines lines that names it
// (by names), or -1. A target no line names, a target two lines name and a target whose one line
// names another target too pair with nothing, so a line is never given to a read or a move it
// cannot tell from another.
func pairLines(lines, targets int, names func(line, target int) bool) []int {
	paired, namedBy := make([]int, targets), make([]int, targets)
	for target := range paired {
		paired[target] = -1
	}
	for line := range lines {
		only, count := -1, 0
		for target := range targets {
			if names(line, target) {
				namedBy[target]++
				only, count = target, count+1
			}
		}
		if count == 1 {
			paired[only] = line
		}
	}
	for target, count := range namedBy {
		if count != 1 {
			paired[target] = -1
		}
	}
	return paired
}

// names says whether l is the evaluation of read: the same pull request, the head GitHub answered
// for, the base commit it named and the moment its answer was read, each of which the line must
// name, at the issue's generation at the read.
func (l *ConflictRuleEvaluated) names(read *window.MergeStateRead, entries []window.Entry) bool {
	answer, pr := l.Read, l.PullRequest
	return answer.Head != "" && answer.BaseSHA != "" && !answer.ReadAt.IsZero() &&
		read.Repo == pr.Repo && read.PullRequest == pr.Number && read.HeadSHA == answer.Head && read.BaseSHA == answer.BaseSHA &&
		read.ReadAt.Equal(answer.ReadAt) && atGeneration(entries, read.At, l.Generation)
}

// enters says whether l is the conflict state at m: the same commit moment, which the daemon
// stamps on both lines, into the phase the line names as the reader folds phases, of the task m's
// own line names where it names one, at the issue's generation at the move.
func (l *PhaseEntryConflict) enters(m *move, entries []window.Entry) bool {
	return m.at.Equal(l.Time) && m.to == foldPhase(l.Phase) && (m.task == "" || m.task == l.Task) &&
		atGeneration(entries, m.at, l.Generation)
}

// atGeneration says whether the issue's run, by entries, stands at generation at at: an entry
// stands then and its generation there is known and is that one.
func atGeneration(entries []window.Entry, at time.Time, generation uint64) bool {
	entry := window.EntryAt(entries, at)
	return entry != nil && entry.GenerationAt(at) != 0 && entry.GenerationAt(at) == generation
}

// conflictRead is the native input of the evaluation l names, as a read of the window holds it
// (window.ConflictRead): the answer's head, base commit and read time, the rules as passed, the
// head's rollup, its green contexts and the contexts with a result at the pull request's head, the
// conflict state, the reviewer's row and the hold. Those contexts are classify's
// hasCheckResultAtHead's: the name of each check run whose head is the pull request's, and the
// context of each commit status stamped with that head. Every list is present, empty where the line
// names none, so that the window keeps each as a fact the line established.
func (l *ConflictRuleEvaluated) conflictRead() *window.ConflictRead {
	head := l.PullRequest.Head
	headChecks, green, results := l.HeadChecks, append([]string{}, l.Green...), []string{}
	for _, run := range l.CheckRuns {
		if run.Head == head {
			results = append(results, run.Name)
		}
	}
	for _, status := range l.Statuses {
		if status.Head != "" && status.Head == head {
			results = append(results, status.Context)
		}
	}
	return &window.ConflictRead{Evidence: "native: " + l.Msg, ReadAt: l.Read.ReadAt, HeadSHA: l.Read.Head, BaseSHA: l.Read.BaseSHA,
		Rules: l.Rules, HeadChecks: &headChecks, Green: &green, Results: &results, State: l.state(), Reviewer: l.Reviewer,
		HeldFrom: string(l.HeldFrom), HeldForChildren: l.HeldForChildren}
}

// conflictEntry is the native entry l names at m (window.ConflictEntry). Where the entered task has
// no pull request while another task has one, the entry says so (NoPullRequest) and names no pull
// request or state: the daemon reads only the entered task's pull request there, and does nothing.
func (l *PhaseEntryConflict) conflictEntry(m *move) *window.ConflictEntry {
	entry := &window.ConflictEntry{Evidence: "native: " + l.Msg, At: m.at, Phase: string(m.to)}
	pr := l.PullRequest
	if pr == nil {
		entry.NoPullRequest = true
		return entry
	}
	entry.Repo, entry.PullRequest, entry.State = pr.Repo, pr.Number, l.state()
	entry.HeldFrom, entry.HeldForChildren = string(l.HeldFrom), l.HeldForChildren
	return entry
}

// state is the conflict state s names (window.ConflictState), of a subject that names its pull
// request. A task that stands at no act has no place on the line, which the window holds as a place
// of no kind, and the task's line is present, empty where the line names none.
func (s *ConflictSubject) state() *window.ConflictState {
	pr, lingers, place := s.PullRequest, s.TreeLingers, s.Place
	if place == nil {
		place = &window.ConflictPlace{}
	}
	return &window.ConflictState{Issue: s.Issue, Generation: s.Generation, Task: s.Task, CurrentHead: pr.Head, Base: pr.Base,
		PullState: pr.State, ConflictHead: pr.ConflictingHead, First: pr.ConflictRead, Ask: pr.MergeForward, StateReadAt: pr.StateReadAt,
		TaskLine: append([]string{}, s.Line...), Place: place, Lingers: &lingers}
}

func (b *traceBuilder) unplaced(kind, issue, format string, args ...any) {
	b.t.unplaced = append(b.t.unplaced, window.UnreadableInput{
		Kind:    "unplaced-" + kind,
		Subject: issue,
		Reason:  fmt.Sprintf(format, args...),
	})
}

func (iss *issueTrace) openVisit() *visit {
	if n := len(iss.visits); n > 0 && iss.visits[n-1].exit.IsZero() {
		return &iss.visits[n-1]
	}
	return nil
}

func (iss *issueTrace) entry() *window.Entry {
	if n := len(iss.entries); n > 0 {
		return &iss.entries[n-1]
	}
	return nil
}

func (iss *issueTrace) generation() uint64 {
	if e := iss.entry(); e != nil {
		if len(e.Trees) > 0 {
			return e.GenerationAt(e.Trees[len(e.Trees)-1].At)
		}
		return e.Generation
	}
	return 0
}

func (iss *issueTrace) openWait(kind string) *window.Wait {
	for i := len(iss.waits) - 1; i >= 0; i-- {
		if iss.waits[i].Kind == kind && iss.waits[i].End.IsZero() && iss.waits[i].EndedBy == "" {
			return &iss.waits[i]
		}
	}
	return nil
}

func (iss *issueTrace) entryAt(at time.Time) *window.Entry {
	return window.EntryAt(iss.entries, at)
}

func (iss *issueTrace) visitAt(at time.Time) *visit {
	for i := range iss.visits {
		v := &iss.visits[i]
		if !v.enter.After(at) && (v.exit.IsZero() || v.exit.After(at)) {
			return v
		}
	}
	return nil
}

func (iss *issueTrace) visitExitAfter(at time.Time) (time.Time, bool) {
	if v := iss.visitAt(at); v != nil {
		return v.exit, v.left
	}
	return time.Time{}, false
}

func (iss *issueTrace) nextWaitStart(w *window.Wait) time.Time {
	for _, other := range iss.waits {
		if other.Kind == w.Kind && other.Start.After(w.Start) {
			return other.Start
		}
	}
	return time.Time{}
}

// holdsSlotAt says whether a slot the record establishes stands at at: a slot no rule decides
// (window.SlotSpan.Unknown) is not held.
func (iss *issueTrace) holdsSlotAt(at time.Time) bool {
	return slices.ContainsFunc(iss.slots, func(s window.SlotSpan) bool {
		return !s.Unknown && !s.Start.After(at) && (s.End.IsZero() || s.End.After(at))
	})
}

// unknownSlotIn is where a slot no rule decides (window.SlotSpan.Unknown) first stands in v, at
// its entry or from inside it, and why no rule decides it; the zero time where none does.
func (iss *issueTrace) unknownSlotIn(v *visit) (time.Time, string) {
	for _, s := range iss.slots {
		if s.Unknown && (s.End.IsZero() || s.End.After(v.enter)) && (v.exit.IsZero() || s.Start.Before(v.exit)) {
			return maxTime(s.Start, v.enter), s.Reason
		}
	}
	return time.Time{}, ""
}

// openPod is the lifetime of the issue's pod that stands open, nil where none does.
// A teardown, UID-specific proof of absence or replacement, a launch in another pod,
// or the issue's leave ends it. Suspending the roles alone does not end their pod.
func (iss *issueTrace) openPod() *window.PodSpan {
	if n := len(iss.pods); n > 0 && iss.pods[n-1].End.IsZero() {
		return &iss.pods[n-1]
	}
	return nil
}

// podLaunched reads a role's launch at at in the pod of UID uid: a launch in the pod whose
// lifetime stands open is one more role of that pod, a launch in another pod ends that lifetime,
// the daemon having replaced its pod, and starts the new pod's, and a launch with no lifetime
// open starts one. A lifetime a pod's start line opened, which names the pod by its name alone,
// is the pod of the launch that names its UID.
func (iss *issueTrace) podLaunched(at time.Time, uid string) {
	switch open := iss.openPod(); {
	case open != nil && iss.podUID == uid:
		return
	case open != nil && iss.podUID == "":
		open.Pod, iss.podUID = uid, uid
		return
	case open != nil:
		open.End = at
	}
	iss.pods = append(iss.pods, window.PodSpan{Pod: uid, Start: at})
	iss.podUID = uid
}

// podStarted reads the start line of a role's process at at in the issue's pod, which names the
// pod by its name pod: with a lifetime open it is a start in that pod, and with none it starts a
// lifetime, whose UID the launch of the same process names (podLaunched).
func (iss *issueTrace) podStarted(at time.Time, pod string) {
	if iss.openPod() == nil {
		iss.pods = append(iss.pods, window.PodSpan{Pod: pod, Start: at})
		iss.podUID = ""
	}
}

// inWindow says whether the window holds a fact of iss of its own: a Dispatch event of it, or a
// line of the daemon's about it. An issue it holds nothing of but the filing of a child under it
// is an ancestor above its reach, which the window lists among its missing ancestors alone.
func (iss *issueTrace) inWindow() bool {
	return len(iss.dispatch) > 0 || len(iss.visits) > 0 || len(iss.entries) > 0 || len(iss.slots) > 0 ||
		len(iss.waits) > 0 || len(iss.turns) > 0 || len(iss.pods) > 0 || len(iss.gates) > 0 ||
		len(iss.leaves) > 0 || len(iss.lingers) > 0 || len(iss.ready) > 0 || len(iss.queueDrops) > 0 ||
		len(iss.mergeForwards) > 0 || len(iss.mergeStateReads) > 0 || len(iss.freshRetries) > 0
}

// workFlight starts at the first work segment of each entry, even without a slot.
// Its leave boundaries are the daemon's leaves and done moves, with Dispatch's
// out-of-workflow statuses as the fallback when the daemon logged no leave.
func (b *traceBuilder) workFlight(iss *issueTrace) [][2]time.Time {
	stretches, _ := b.workFlightRead(iss)
	return stretches
}

// workFlightRead is workFlight with, for each stretch, why its start rests on a reading the reader
// cannot read (workerStart), "" where it does not.
func (b *traceBuilder) workFlightRead(iss *issueTrace) ([][2]time.Time, []string) {
	var leaves, starts []time.Time
	var startUnread []string
	for _, leave := range iss.leaves {
		leaves = append(leaves, leave.At)
	}
	for _, v := range iss.visits {
		if v.out != nil && v.out.to == PhaseDone {
			leaves = append(leaves, v.out.at)
		}
	}
	if len(iss.leaves) == 0 {
		for _, ev := range iss.dispatch {
			if ev.Issue != nil && OutOfWorkflow(ev.Issue.Status) {
				leaves = append(leaves, ev.At)
			}
		}
	}
	slices.SortFunc(leaves, time.Time.Compare)
	var first time.Time
	var firstUnread string
	entry := 0
	for i := range iss.visits {
		start, unread := b.workerStart(iss, &iss.visits[i])
		if start.IsZero() {
			continue
		}
		for entry+1 < len(iss.entries) && !iss.entries[entry+1].At.After(start) {
			if !first.IsZero() {
				starts, startUnread = append(starts, first), append(startUnread, firstUnread)
				first = time.Time{}
			}
			entry++
		}
		if first.IsZero() || start.Before(first) {
			first, firstUnread = start, unread
		}
	}
	if !first.IsZero() {
		starts, startUnread = append(starts, first), append(startUnread, firstUnread)
	}
	var stretches [][2]time.Time
	var unread []string
	next := 0
	for i, start := range starts {
		if n := len(stretches); n > 0 && (stretches[n-1][1].IsZero() || start.Before(stretches[n-1][1])) {
			continue
		}
		for next < len(leaves) && leaves[next].Before(start) {
			next++
		}
		var end time.Time
		if next < len(leaves) {
			end = leaves[next]
			next++
			if !end.After(start) {
				continue
			}
		}
		stretches, unread = append(stretches, [2]time.Time{start, end}), append(unread, startUnread[i])
	}
	return stretches, unread
}

func withinStretches(stretches [][2]time.Time, at time.Time) bool {
	return slices.ContainsFunc(stretches, func(s [2]time.Time) bool { return standsAt(s[0], s[1], at) })
}

func standsAt(start, end, at time.Time) bool {
	return !start.After(at) && (end.IsZero() || end.After(at))
}

// minTime and maxTime are the earlier and the later of two moments.
func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (b *traceBuilder) onEvent(read readEvent) {
	ev := read.event
	iss := b.issue(ev.Key)
	b.reenter(iss)
	iss.project = ev.Project
	iss.dispatch = append(iss.dispatch, ev)
	ev.At = read.at()
	if read.snapshot {
		ev.Actor = Actor{Kind: "system", ID: "boot-listing"}
	}
	switch {
	case ev.Issue != nil:
		if iss.repo == "" && read.repo != "" {
			iss.repo = read.repo
		}
		for r, n := range read.linked {
			if iss.linkedPullRequests == nil {
				iss.linkedPullRequests = make(map[string]int)
			}
			iss.linkedPullRequests[r] = n
		}
		if !read.ignored && !read.snapshot && b.matchedNextChangeWrite(iss, ev) {
			b.history.previous[iss.key] = ev
			return
		}
		b.childFiled(iss, ev)
		if !b.beforeReach(iss, ev, read) {
			b.maybeEnter(iss, ev)
		} else if !read.ignored && !b.history.setBack[historicalEvent{iss.key, ev.Seq}] {
			// A pre-reach inference never displaces the old native leave
			// resolution path. A delayed native leave can still confirm this
			// todo after its Dispatch write, at the daemon's application time.
			if ev.Issue.Status != "todo" {
				delete(b.awaitingLeave, iss.key)
			} else if iss.openVisit() != nil && iss.entry() != nil && !iss.entry().At.Equal(ev.At) {
				if status, out := takenOutBefore(iss); out {
					b.awaitingLeave[iss.key] = awaitedLeave{todo: ev, status: status}
				}
			}
		}
	case ev.Attribution != nil:
		iss.attributions = append(iss.attributions, *ev.Attribution)
	// The post is the merger's own, of a move a conflict made: the line it was read from
	// said so (readEvent).
	case read.conflictPost:
		b.posts[ev.Key] = append(b.posts[ev.Key], ev.At)
	case ev.Verdict != nil:
		kind := "approved"
		if ev.Type == "artifact.changes_requested" {
			kind = "changes_requested"
		}
		iss.gates = append(iss.gates, window.GateEvent{
			At: ev.At, Kind: kind, Artifact: ev.Verdict.Artifact, Version: ev.Verdict.Version, Seq: ev.Seq,
		})
	}
}

func readIssueExtra(raw json.RawMessage) (repo string, linked map[string]int) {
	var p struct {
		Payload struct {
			Repo          *string           `json:"repo"`
			ResolvedRepo  *string           `json:"resolved_repo"`
			ExternalLinks []json.RawMessage `json:"external_links"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return "", nil
	}
	switch {
	case p.Payload.ResolvedRepo != nil && *p.Payload.ResolvedRepo != "":
		repo = *p.Payload.ResolvedRepo
	case p.Payload.Repo != nil:
		repo = *p.Payload.Repo
	}
	for _, link := range p.Payload.ExternalLinks {
		var url string
		if json.Unmarshal(link, &url) != nil {
			var obj struct {
				URL string `json:"url"`
			}
			if json.Unmarshal(link, &obj) != nil {
				continue
			}
			url = obj.URL
		}
		m := pullRequestLinkRe.FindStringSubmatch(url)
		if m == nil {
			continue
		}
		n, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		if linked == nil {
			linked = make(map[string]int)
		}
		linked[strings.ToLower(m[1])] = n
	}
	return repo, linked
}

func mergerConflictPost(raw json.RawMessage) bool {
	var ev struct {
		Payload struct {
			Body string `json:"body"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return false
	}
	m := mergerMoveBackRe.FindStringSubmatch(ev.Payload.Body)
	return m != nil && conflictWordRe.MatchString(m[2])
}

// daemonWrote says whether actor is the project's own daemon session, which writes the posts and
// the status changes the daemon makes of itself (the daemon's dispatch.DaemonSession).
func daemonWrote(actor Actor, key string) bool {
	project, _, _ := strings.Cut(key, "-")
	return actor.Kind == "session" && actor.ID == "legion-daemon:"+project
}

func (b *traceBuilder) childFiled(iss *issueTrace, ev DispatchEvent) {
	parent := ev.Issue.Parent
	if parent == "" {
		return
	}
	moved := ev.Type != "issue.created"
	if moved {
		var prev *DispatchIssueState
		for i := len(iss.dispatch) - 2; i >= 0; i-- {
			if iss.dispatch[i].Issue != nil {
				prev = iss.dispatch[i].Issue
				break
			}
		}
		if prev != nil && prev.Parent == parent {
			return
		}
	}
	under := b.issue(parent)
	under.children = append(under.children, window.ChildFiling{Child: iss.key, At: ev.At, Moved: moved})
}

func (b *traceBuilder) maybeEnter(iss *issueTrace, ev DispatchEvent) {
	if iss.project != b.t.project {
		return
	}
	switch {
	case ev.Issue.Status != "todo":
		delete(b.awaitingLeave, iss.key)
	case iss.openVisit() == nil:
		b.enter(iss, ev, ev.At)
	default:
		if status, out := takenOutBefore(iss); out {
			b.awaitingLeave[iss.key] = awaitedLeave{todo: ev, status: status}
		}
	}
}

func takenOutBefore(iss *issueTrace) (string, bool) {
	seen := false
	for _, ev := range slices.Backward(iss.dispatch) {
		if ev.Issue == nil {
			continue
		}
		if seen {
			return ev.Issue.Status, OutOfWorkflow(ev.Issue.Status)
		}
		seen = true
	}
	return "", false
}

func (b *traceBuilder) enter(iss *issueTrace, ev DispatchEvent, at time.Time) {
	tree := ""
	parent, filed := b.t.issues[ev.Issue.Parent]
	if filed {
		b.reenter(parent)
	}
	// An open parent entry stays authoritative even with an empty tree. Only
	// lifecycle cleanup permits a labelled child to fall back to its own tree.
	inherits := filed && parent.openVisit() != nil && parent.entry() != nil
	if inherits {
		tree = parent.entry().TreeAt(at)
		if b.history != nil {
			builds, _, reason := b.history.inForceAt(at, false)
			if reason == "" && slices.ContainsFunc(builds, func(build buildInForce) bool { return build.rule.lifecycleLiveness }) {
				live, why := b.storedTreeLiveAt(iss.key, tree, at)
				if why != "" {
					b.unreadReentry(iss, at, why+"; lifecycle authority/cleanup or queued-root/person-wait facts are missing")
					return
				}
				if !live {
					inherits = false
				}
			}
		}
	}
	if !inherits {
		if !hasLegionLabel(ev.Issue.Labels) {
			return
		}
		tree = iss.key
	}
	if tree == "" {
		return
	}
	gen := iss.generation() + 1
	if root, ok := b.t.issues[tree]; ok && tree != iss.key && len(iss.entries) == 0 {
		gen = max(root.generation(), 1)
		b.treeEntered[iss.key] = true
	}
	parked, adopted := b.parked[iss.key]
	if adopted {
		gen = parked + 1
		delete(b.parked, iss.key)
	}
	iss.entries = append(iss.entries, window.Entry{At: at, Tree: tree, Generation: gen, Reopen: len(iss.entries) > 0})
	iss.visits = append(iss.visits, visit{phase: PhaseAdmitted, enter: at})
	iss.endLinger(at)
	if adopted {
		b.named[entryRef{issue: iss.key, index: len(iss.entries) - 1}] = true
	}
}

// endLinger ends at at the linger of the issue's tree that stands then, as the issue enters the
// workflow again: the recorded releases' readmit of a root reopened while its tree lingers clears
// the linger and writes no `workflow: linger closed the tree`.
func (iss *issueTrace) endLinger(at time.Time) {
	if n := len(iss.lingers); n > 0 && iss.lingers[n-1].Closed.IsZero() && !iss.lingers[n-1].At.After(at) {
		iss.lingers[n-1].Closed = at
	}
}

func (b *traceBuilder) leaveGoesOn(key string, at time.Time) {
	if r, due := b.reentering[key]; due {
		r.after = maxTime(r.after, at)
		b.reentering[key] = r
	}
}

func (b *traceBuilder) reenter(iss *issueTrace) {
	r, due := b.reentering[iss.key]
	if !due {
		return
	}
	delete(b.reentering, iss.key)
	if iss.openVisit() == nil {
		b.enter(iss, r.event, r.after)
	}
}

func (b *traceBuilder) noteCap(at time.Time, cap int) {
	if cap <= 0 {
		return
	}
	if len(b.t.caps) == 0 || b.t.caps[len(b.t.caps)-1].Cap != cap {
		b.t.caps = append(b.t.caps, window.CapAt{At: at, Cap: cap})
	}
}

func (b *traceBuilder) boot(at time.Time) {
	if n := len(b.t.boots); n > 0 && !b.last.IsZero() && b.last.Before(at) {
		from := b.last
		if stopped := b.t.boots[n-1].Stopped; !stopped.IsZero() && stopped.Before(from) {
			from = stopped
		}
		b.t.downSpans = append(b.t.downSpans, window.Span{From: from, To: at})
	}
	b.t.boots = append(b.t.boots, window.Boot{At: at})
	b.endRankState(at)
}

// rankStateAt reads one delivery-rank line of project at at, the moment its state began, from msg:
// it ends the state standing (endRankState) and starts read there, where read is not nil. A line of
// another project changes nothing.
func (b *traceBuilder) rankStateAt(project string, at time.Time, msg string, read *window.RankRead) {
	if project != b.t.project {
		return
	}
	b.endRankState(at)
	if read != nil {
		read.From, read.Evidence = at, "native: "+msg
		b.t.rankReads = append(b.t.rankReads, *read)
	}
}

// endRankState ends at at the delivery-rank state standing, the last one while it has no end: a
// later rank line ends it, and so does the start of the next daemon process (boot), whose own start
// line names the state anew and whose build may write no rank line at all. A state that would end
// at or before its own start covers no moment, and is dropped.
func (b *traceBuilder) endRankState(at time.Time) {
	n := len(b.t.rankReads)
	if n == 0 || !b.t.rankReads[n-1].To.IsZero() {
		return
	}
	if !b.t.rankReads[n-1].From.Before(at) {
		b.t.rankReads = b.t.rankReads[:n-1]
		return
	}
	b.t.rankReads[n-1].To = at
}

// readBoot is the shared reading of a process's start and readiness. A zero trace start leaves
// Boot.At zero when the log holds no process-start marker, so a parts reader can use readiness
// instead of the trace's inferred beginning of reach.
func (b *traceBuilder) readBoot(line LogLine) {
	switch line.(type) {
	// An observation of an unkept line is no process's own line: it moves no boot (b.last,
	// b.starting), so it changes no down span or collapsed start marker.
	case StartFailure, GuardKill, MergeStateRead, NativeRunObservation:
		return
	}
	at := line.Head().Time
	starts := false
	switch l := line.(type) {
	case ProcessStart:
		starts = true
	case BootStage:
		starts = l.Stage == firstBootStage
	}
	switch {
	case starts && (!b.starting || len(b.t.boots) == 0):
		b.boot(at)
	case !starts && len(b.t.boots) == 0:
		b.boot(b.t.start)
	}
	b.starting = starts
	b.last = at
	if _, ready := line.(DaemonStarted); ready {
		b.t.boots[len(b.t.boots)-1].Started = at
	}
}

func (b *traceBuilder) onLine(line LogLine) {
	at := line.Head().Time
	if _, ok := line.(StartFailure); ok {
		return
	}
	if _, ok := line.(GuardKill); ok {
		return
	}
	if read, ok := line.(MergeStateRead); ok {
		iss := b.issue(read.Issue)
		iss.mergeStateReads = append(iss.mergeStateReads, window.MergeStateRead{
			At: at, ReadAt: read.ReadAt, Repo: read.Repo, PullRequest: read.PullRequest,
			HeadSHA: read.HeadSHA, RecordedHead: read.RecordedHead, Base: read.Base,
			BaseSHA: read.BaseSHA, Mergeable: read.Mergeable, MergeState: read.MergeState,
		})
		return
	}

	b.readBoot(line)

	switch l := line.(type) {
	case DaemonStarted:
		b.noteCap(at, l.AdmissionCap)
	case ProcessStop:
		if boot := &b.t.boots[len(b.t.boots)-1]; boot.Stopped.IsZero() {
			boot.Stopped = at
		}
	case ReconcileHolding:
		if boot := &b.t.boots[len(b.t.boots)-1]; boot.Holding.IsZero() {
			boot.Holding = at
		}
	case ConsumerCaughtUp:
		if boot := &b.t.boots[len(b.t.boots)-1]; !boot.Holding.IsZero() && boot.CaughtUp.IsZero() {
			boot.CaughtUp = at
		} else {
			b.unplaced("boot", "", "%s at %s releases a hold no boot holds", l.Msg, at.Format(time.RFC3339Nano))
		}
	case PauseBegan:
		b.t.pauses = append(b.t.pauses, window.PauseSpan{Pause: l.Pause, Reason: l.Reason, From: at})
	case PauseEnded:
		if n := len(b.t.pauses); n > 0 && b.t.pauses[n-1].To.IsZero() && b.t.pauses[n-1].Pause == l.Pause {
			b.t.pauses[n-1].To = at
		} else {
			b.unplaced("pause", "", "%s ends pause %d which is not open", l.Msg, l.Pause)
		}
	case PhaseChanged:
		b.moved(l)
	case SlotTaken:
		b.noteCap(at, l.Cap)
		b.reenter(b.issue(l.Issue))
		kind := b.backKind[l.Issue]
		delete(b.backKind, l.Issue)
		if kind == "" {
			b.promoted(l.Issue, at)
		}
		b.slotMoved(slotMove{at: at, issue: l.Issue, given: true, kind: kind})
	case SlotReleased:
		b.noteCap(at, l.Cap)
		b.leaveGoesOn(l.Issue, at)
		b.slotMoved(slotMove{at: at, issue: l.Issue})
	case PassMovedSlots:
		b.noteCap(at, l.Cap)
		for _, taken := range l.Taken {
			b.leaveGoesOn(taken.Issue, at)
		}
		for _, given := range l.Given {
			b.reenter(b.issue(given.Issue))
			if given.Kind == "queued_root" {
				b.promoted(given.Issue, at)
			}
		}
		b.passMoved(l)
	case SlotBackWorkReturned:
		b.backKind[l.Issue] = "returning"
	case SlotBackWaitEnded:
		b.backKind[l.Issue] = "waiting_on_issue"
	case RootJoined:
		b.adopted(l, at, false)
	case RootHandedOver:
		b.handedOver(b.issue(l.Issue), l, at)
	case QueuedDecision:
		root := b.issue(l.Root)
		root.queued = append(root.queued, at)
		root.queuedDecisions = append(root.queuedDecisions, window.QueuedDecision{
			At: at, Issue: l.Issue, Root: l.Root, Ask: l.Ask,
			Decision: l.Decision, Ref: l.Ref, Actor: l.Actor,
		})
	case WaitsOnIssues:
		b.issue(l.Issue)
	case WaitsForChildren:
		iss := b.issue(l.Issue)
		b.reenter(iss)
		if e := iss.entry(); e != nil && (at.Before(e.At) ||
			l.Generation > 0 && l.Generation < e.Generation && l.Tree != e.TreeAt(at)) {
			break
		}
		b.generationIs(iss, l.Generation)
		iss.movedInto(l.Tree, at)
		iss.waits = append(iss.waits, window.Wait{Kind: window.WaitChildren, Start: at, Told: true})
	case WaitsOnPerson:
		iss := b.issue(l.Issue)
		b.reenter(iss)
		iss.movedInto(l.Tree, at)
		wait := window.Wait{Kind: window.WaitPerson, Start: at, SinceSeq: l.SinceSeq, Reason: l.Reason}
		wait.Ask, wait.Version = personWaitSubject(l.Reason)
		if wait.Version > 0 {
			wait.Artifact = latestArtifact(iss, at)
		}
		iss.waits = append(iss.waits, wait)
	case GateRegistered, GateOpened, GateClosed:
		b.gateLine(line)
	case HoldReleased:
		iss := b.issue(l.Issue)
		switch w := iss.openWait(window.WaitHeld); {
		case w != nil:
			w.End, w.EndedBy = at, "released"
		case l.Reason == operatorRetryReason:
			b.freshRetried(iss, at, l.Phase)
		default:
			b.unplaced("hold", l.Issue, "%s releases a hold that is not standing", l.Msg)
		}
	case ClaimFailed:
		b.turnEnds(l.Claim, at, "claim_failed", false)
		if l.Claim.Issue != "" {
			iss := b.issue(l.Claim.Issue)
			if v := iss.openVisit(); v != nil && l.Claim.Role != "architect" && phaseRole(v.phase) == l.Claim.Role {
				b.holdBegins(iss, at, v.phase, l.Claim.Role, l.Cause)
			}
		}
	case LeftWorkflow:
		iss := b.issue(l.Issue)
		iss.noteTree(l.Tree, at)
		if l.Tree != "" {
			iss.leftTrees = append(iss.leftTrees, window.TreeAt{At: at, Tree: l.Tree})
		}
		b.left(iss, at, l.Status)
	case TreeLingers:
		b.leaveGoesOn(l.Tree, at)
		root := b.issue(l.Tree)
		b.generationIs(root, l.Generation)
		b.history.closed[l.Tree] = true
		root.lingers = append(root.lingers, window.Linger{At: at, Until: l.Until})
	case LingerClosed:
		root := b.issue(l.Tree)
		b.history.closed[l.Tree] = true
		b.generationIs(root, l.Generation)
		if n := len(root.lingers); n > 0 && root.lingers[n-1].Closed.IsZero() {
			root.lingers[n-1].Closed = at
		} else if from, ok := b.lingeredFrom(root, at); ok {
			// The linger's own line, its deadline and the root's leave that began it fall before
			// the reach, so the root's open visit ends where the linger stands from.
			root.lingers = append(root.lingers, window.Linger{At: from, Closed: at})
			if v := root.openVisit(); v != nil && !v.enter.After(from) {
				v.exit, v.left = from, true
			}
		} else {
			b.unplaced("linger", l.Tree, "%s closes a linger that is not standing", l.Msg)
		}
	case TurnStarted:
		b.turnStarts(l)
	case TurnEnded:
		if !l.Outcome {
			b.turnEnds(l.Claim, at, "ended", true)
		}
	case Suspended:
		b.turnEnds(l.Claim, at, "suspended", false)
	case ProcessEnded:
		b.turnEnds(l.Claim, at, string(l.By), false)
	case CheckClosed:
		b.checkClosed(b.issue(l.Issue), at, l.MergeCommit)
	case QueueLeftNothingRead:
		iss := b.issue(l.Issue)
		iss.queueDrops = append(iss.queueDrops, window.QueueDrop{At: at, Line: l.Msg, Why: l.Why})
	case QueueLeftReadOnce:
		iss := b.issue(l.Issue)
		iss.queueDrops = append(iss.queueDrops, window.QueueDrop{At: at, Line: l.Msg})
	case MergeForwardAsked:
		iss := b.issue(l.Issue)
		if n := len(iss.mergeForwards); n == 0 || !iss.mergeForwards[n-1].End.IsZero() {
			iss.mergeForwards = append(iss.mergeForwards, window.MergeForwardRound{Start: at, Phase: string(l.Phase)})
		}
	case MergeForwardLanded:
		iss := b.issue(l.Issue)
		if n := len(iss.mergeForwards); n > 0 && iss.mergeForwards[n-1].End.IsZero() {
			iss.mergeForwards[n-1].End = at
		}
	case MergedCloseWaits:
		b.mergeWaits(l)
	case PodStarted:
		if l.Claim.Issue != "" {
			b.issue(l.Claim.Issue).podStarted(at, l.Pod)
		}
	case PodReleased:
		b.numberRun(b.issue(l.Issue), l.Generation, at)
		if open := b.issue(l.Issue).openPod(); open != nil {
			open.End, open.Released = at, true
		}
	case PodGone:
		if iss := b.t.issues[l.Issue]; iss != nil && l.Pod != "" && iss.podUID == l.Pod {
			if open := iss.openPod(); open != nil {
				open.End = at
			}
		}
	case Launched:
		if iss, ok := b.t.issues[l.Claim.Issue]; ok && l.Claim.Issue != "" {
			ended := b.holdWentOn(iss, at, l.Claim.Role)
			iss.launches = append(iss.launches, launch{at: at, role: l.Claim.Role, resumed: l.Resumed, endedHold: ended, turns: len(iss.turns)})
		}
		if uid := l.PodUID(); uid != "" && l.Claim.Issue != "" {
			b.issue(l.Claim.Issue).podLaunched(at, uid)
		}
	case ProcessStart, BootStage:
	case ConflictRuleEvaluated:
		// A phase entry's evaluation reads no merge state, and no frozen policy reads a fact of
		// it that the entry's own conflict state does not name (PhaseEntryConflict).
		if l.Site == conflictSiteMergeStateRead {
			iss := b.issue(l.Issue)
			iss.conflictRules = append(iss.conflictRules, l)
		}
	case PhaseEntryConflict:
		iss := b.issue(l.Issue)
		iss.phaseEntries = append(iss.phaseEntries, l)
	case RankTaken:
		decision := l.Decision
		b.rankStateAt(l.Project, l.TakenAt, l.Msg, &window.RankRead{Decision: &decision})
	case RankUnread:
		if l.Written {
			b.rankStateAt(l.Project, l.At, l.Msg, &window.RankRead{Unread: l.Reason})
		}
	case RankAtStart:
		var read *window.RankRead
		switch {
		case l.Decision != nil:
			read = &window.RankRead{Decision: l.Decision}
		case l.Unread != "":
			read = &window.RankRead{Unread: l.Unread}
		}
		b.rankStateAt(l.Project, l.At, l.Msg, read)
	case NativeRunObservation:
		b.candidateObservation(b.issue(l.Issue), l)
	}
}

func (b *traceBuilder) generationIs(iss *issueTrace, generation uint64) {
	b.numberRun(iss, generation, b.last)
}

func (iss *issueTrace) ownTreePhase(tree string, to Phase) bool {
	return tree == iss.key && to != PhaseAdmitted && to != PhaseDone
}

// observePhase records native membership and an own-tree phase's promotion proof.
// The observation bounds the clear; it never timestamps the earlier promotion itself.
func (iss *issueTrace) observePhase(l PhaseChanged) {
	iss.movedInto(l.Tree, l.Time)
	if !iss.ownTreePhase(l.Tree, l.To) {
		return
	}
	if n := len(iss.handovers); n > 0 {
		// The mark survives a root's re-admission of itself, so any later own-tree move
		// proves it was cleared by then.
		if handover := &iss.handovers[n-1]; !handover.At.After(l.Time) && handover.RunningBy.IsZero() {
			handover.RunningBy = l.Time
		}
	}
}

func (b *traceBuilder) moved(l PhaseChanged) {
	at := l.Time
	iss := b.issue(l.Issue)
	b.reenter(iss)
	delete(b.awaitingLeave, iss.key)
	b.holdWentOn(iss, at, "")
	taskFrom, taskTo := foldPhase(l.From), foldPhase(l.To)
	var applies bool
	l, applies = b.aggregateMove(iss, l)
	if !applies {
		return
	}
	from, to := foldPhase(l.From), foldPhase(l.To)
	if !isKnownTrigger(l.Trigger) {
		b.unplaced("move", l.Issue, "unknown trigger %q on move from %s to %s", l.Trigger, l.From, l.To)
	}
	v := iss.openVisit()
	switch {
	case v == nil && len(iss.entries) == 0:
		enter, before := b.t.start, true
		if len(iss.dispatch) > 0 && iss.dispatch[0].At.After(b.t.start) {
			enter, before = iss.dispatch[0].At, false
			b.unplaced("entry", l.Issue, "moved out of %s without an entry event", l.From)
		}
		iss.entries = append(iss.entries, window.Entry{At: enter, Tree: l.Tree, Generation: 1})
		iss.visits = append(iss.visits, visit{phase: from, enter: enter, before: before})
	case v == nil:
		b.unplaced("move", l.Issue, "moved out of %s while standing in no phase", l.From)
		iss.entries = append(iss.entries, window.Entry{At: at, Tree: l.Tree, Generation: iss.generation() + 1, Reopen: true})
		iss.visits = append(iss.visits, visit{phase: from, enter: at})
		iss.endLinger(at)
	case v.phase != from && v.enter.Before(b.t.start):
		v.exit = b.t.start
		iss.visits = append(iss.visits, visit{phase: from, enter: b.t.start, before: true})
	case v.phase != from:
		b.unplaced("move", l.Issue, "moved out of %s while standing in %s", l.From, v.phase)
		v.exit = at
		iss.visits = append(iss.visits, visit{phase: from, enter: at})
	}
	v = iss.openVisit()
	iss.observePhase(l)
	if from == to {
		iss.ready = append(iss.ready, at)
		return
	}
	m := move{at: at, from: from, to: to, recordedFrom: l.From, recordedTo: l.To, trigger: l.Trigger, task: l.Task}
	if from == PhaseMerging {
		for _, drop := range slices.Backward(iss.queueDrops) {
			if !drop.At.Before(v.enter) && !drop.At.After(at) {
				m.drop = drop.Line
				break
			}
		}
	}
	causeFrom, causeTo := from, to
	if l.Task != "" {
		causeFrom, causeTo = taskFrom, taskTo
	}
	if movesBack(causeFrom, causeTo) {
		if cause, ok := causeOf(l.Trigger, causeFrom, causeTo, m.drop); ok {
			m.cause = cause
		} else {
			b.unplaced("move", l.Issue, "move back from %s to %s by %s has no cause", causeFrom, causeTo, l.Trigger)
		}
	}
	out := m
	v.exit, v.out = at, &out
	if to != PhaseDone {
		in := m
		iss.visits = append(iss.visits, visit{phase: to, enter: at, in: &in})
	}
	if l.Trigger == TriggerChildrenOpen {
		iss.waits = append(iss.waits, window.Wait{Kind: window.WaitChildren, Start: at})
	}
}

func (b *traceBuilder) mergeWaits(l MergedCloseWaits) {
	at := l.Time
	iss := b.issue(l.Issue)
	v := iss.openVisit()
	if v == nil || v.phase != PhaseMerging {
		b.unplaced("move", l.Issue, "merged close waits while not in merging")
		return
	}
	if v.merge == nil {
		v.merge = &move{
			at: at, from: PhaseMerging, to: PhaseDone,
			recordedFrom: PhaseMerging, recordedTo: PhaseDone, trigger: TriggerPullRequestMerged,
		}
	}
}

func (b *traceBuilder) slotMoved(m slotMove) {
	b.noteSlot(m.issue, m.at)
	if b.recordLines {
		b.buffered = append(b.buffered, m)
		return
	}
	b.t.slots = append(b.t.slots, m)
}

// passMoved takes the slots one pass moved from its record line: each slot it took back, with the
// reason that took it, and each slot it gave out, with the kind of entry its issue stood as, in
// the pass's own order, the releases first. A release is a release whatever took it, the slots of
// a tree whose own root is admitted again (root_readmitted) among them. The candidates the pass
// passed over took no slot and gave none back — one the P0 bound held (p0_bound) waited in the
// line as one the cap or a signal held does — so the line's third list moves nothing here.
func (b *traceBuilder) passMoved(l PassMovedSlots) {
	consume := func(issue string, given bool) {
		if i := slices.IndexFunc(b.buffered, func(m slotMove) bool { return m.issue == issue && m.given == given }); i >= 0 {
			b.buffered = slices.Delete(b.buffered, i, i+1)
		}
	}
	for _, taken := range l.Taken {
		consume(taken.Issue, false)
	}
	for _, given := range l.Given {
		consume(given.Issue, true)
	}
	b.t.slots = append(b.t.slots, b.buffered...)
	b.buffered = b.buffered[:0]
	for _, taken := range l.Taken {
		b.noteSlot(taken.Issue, l.Time)
		b.t.slots = append(b.t.slots, slotMove{at: l.Time, issue: taken.Issue, reason: taken.Reason})
	}
	for _, given := range l.Given {
		b.noteSlot(given.Issue, l.Time)
		b.t.slots = append(b.t.slots, slotMove{at: l.Time, issue: given.Issue, given: true, kind: given.Kind})
	}
	for _, passed := range l.Passed {
		if passed.Kind == "queued_root" {
			iss := b.issue(passed.Issue)
			iss.queued = append(iss.queued, l.Time)
		}
	}
}

func personWaitSubject(reason string) (ask string, version int) {
	var q string
	if _, err := fmt.Sscanf(reason, "question %s is awaiting an answer", &q); err == nil {
		return q, 0
	}
	if _, err := fmt.Sscanf(reason, "spec version %d is awaiting a person's review", &version); err == nil {
		return "", version
	}
	return "", 0
}

func latestArtifact(iss *issueTrace, at time.Time) string {
	for _, g := range slices.Backward(iss.gates) {
		if g.Kind == "registered" && !g.At.After(at) {
			return g.Artifact
		}
	}
	return ""
}

func (b *traceBuilder) holdBegins(iss *issueTrace, at time.Time, from Phase, role Role, reason string) {
	if w := iss.openWait(window.WaitHeld); w != nil {
		w.Reason = reason
		return
	}
	iss.waits = append(iss.waits, window.Wait{Kind: window.WaitHeld, Start: at, From: string(from), Role: string(role), Reason: reason})
}

func (b *traceBuilder) holdWentOn(iss *issueTrace, at time.Time, role Role) bool {
	w := iss.openWait(window.WaitHeld)
	if w == nil || (role != "" && w.Role != string(role)) {
		return false
	}
	w.End, w.EndedBy = at, "went_on"
	return true
}

func (b *traceBuilder) freshRetried(iss *issueTrace, at time.Time, in Phase) {
	retried := foldPhase(in)
	role := phaseRole(retried)
	v := iss.openVisit()
	if role == "" || v == nil || v.phase != retried {
		return
	}
	for _, l := range slices.Backward(iss.launches) {
		if l.at.Before(v.enter) {
			return
		}
		if l.role != role {
			continue
		}
		if !l.resumed && !l.endedHold && !slices.ContainsFunc(iss.turns[l.turns:], func(t window.Turn) bool {
			return t.Role == string(role)
		}) {
			iss.freshRetries = append(iss.freshRetries, window.FreshRetry{At: at, Phase: string(retried), Role: string(role)})
		}
		return
	}
}

func (b *traceBuilder) left(iss *issueTrace, at time.Time, status string) {
	b.reenter(iss)
	iss.leaves = append(iss.leaves, window.Leave{At: at, Status: status})
	if v := iss.openVisit(); v != nil {
		v.exit, v.left = at, true
	}
	if w := iss.openWait(window.WaitHeld); w != nil {
		w.End, w.EndedBy = at, window.EndedByLeftWorkflow
	}
	if n := len(iss.mergeForwards); n > 0 && iss.mergeForwards[n-1].End.IsZero() {
		iss.mergeForwards[n-1].End = at
	}
	if open := iss.openPod(); open != nil {
		open.End = at
	}
	for _, open := range b.turns {
		if open.issue == iss.key {
			b.turnEnds(iss.turnClaims[open.index], at, "left", false)
		}
	}
	if waiting, waits := b.awaitingLeave[iss.key]; waits {
		delete(b.awaitingLeave, iss.key)
		if waiting.status == status {
			b.reentering[iss.key] = reentry{event: waiting.todo, after: at}
		}
	}
}

// checkClosed ends what a production check's close retires: each open turn of the left issue whose
// role is the one the builds in force start the check's looks as, asked of that turn's role at the
// close (checkCausedAt). Where that cannot be read, the turn may be the check's and so may end
// here, or may run on: its end is unknown (window.Turn.EndUnknown) unless the turn's own end line
// follows (turnEnds), and the trace reports it. A turn every build reads as no check's stays open.
func (b *traceBuilder) checkClosed(iss *issueTrace, at time.Time, merge string) {
	if iss.openVisit() != nil {
		return
	}
	for _, open := range b.turns {
		if open.issue != iss.key {
			continue
		}
		claim := iss.turnClaims[open.index]
		turn := &iss.turns[open.index]
		retires, unread := b.history.checkCausedAtClose(iss.key, turn.Start, at, claim.Role, merge)
		if retires && unread == "" {
			unread = b.history.checkClaimHeld(iss.key, at, claim.Role, merge)
			retires = unread == ""
		}
		switch {
		case unread == "" && retires:
			b.turnEnds(claim, at, "retired", false)
		case unread != "":
			turn.EndUnknown = true
			if _, marked := b.unknownEnds[open]; !marked {
				b.unknownEnds[open] = window.UnreadableInput{Kind: window.TurnEndInput, Subject: iss.key,
					Reason: "unread production-check role: " + unread,
					Detail: fmt.Sprintf("the %s turn from %s stood open at the check's close at %s", turn.Role,
						turn.Start.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))}
			}
		}
	}
}

func (b *traceBuilder) turnStarts(l TurnStarted) {
	if open, isOpen := b.turns[l.Claim.Token]; isOpen {
		// A turn whose end a check's close left unknown may have been retired there, so a new
		// turn on its claim is no anomaly; it only bounds the earlier end (turnEnds).
		if open.issue == "" || !b.t.issues[open.issue].turns[open.index].EndUnknown {
			b.unplaced("turn", l.Claim.Issue, "%s starts a turn while one is open", l.Claim.Token)
		}
		b.turnEnds(l.Claim, l.Time, "ended", false)
	}
	if l.Claim.Issue == "" {
		b.turns[l.Claim.Token] = turnAt{}
		return
	}
	iss := b.issue(l.Claim.Issue)
	iss.turns = append(iss.turns, window.Turn{Role: string(l.Claim.Role), Generation: l.Generation, Start: l.Time})
	iss.turnClaims = append(iss.turnClaims, l.Claim)
	b.turns[l.Claim.Token] = turnAt{issue: iss.key, index: len(iss.turns) - 1}
}

// turnEnds ends the open turn of ref's claim at at, by, and frees the claim. ownLine says the line
// is the turn's own end (`supervise: a turn ended`). Any other line, a leave, a new turn on the
// claim, a suspend, a process end, a claim failure or a check's close, shows only that the turn
// had ended by then, so a turn whose end is unknown (Turn.EndUnknown) keeps it unknown.
func (b *traceBuilder) turnEnds(ref ClaimRef, at time.Time, by string, ownLine bool) {
	open, ok := b.turns[ref.Token]
	if !ok {
		if ownLine {
			b.unplaced("turn", ref.Issue, "%s ends a turn with none open", ref.Token)
		}
		return
	}
	delete(b.turns, ref.Token)
	if open.issue == "" {
		return
	}
	turns := b.t.issues[open.issue].turns
	if turns[open.index].EndUnknown && !ownLine {
		return
	}
	turns[open.index].End, turns[open.index].EndedBy, turns[open.index].EndUnknown = at, by, false
	delete(b.unknownEnds, open)
}

func (b *traceBuilder) finish() {
	// The carried gate lines entered before every other fact, and a child's children wait reads
	// its root's gates, whose key can sort after the child's: every issue's gates are in time
	// order before any reader below takes them.
	for _, iss := range b.t.issues {
		slices.SortStableFunc(iss.gates, func(x, y window.GateEvent) int { return x.At.Compare(y.At) })
	}
	for _, key := range slices.Sorted(maps.Keys(b.reentering)) {
		b.reenter(b.t.issues[key])
	}
	b.childGenerations()
	b.reconcileRunNumbers()
	b.t.slots = append(b.t.slots, b.buffered...)
	b.buffered = nil
	slices.SortStableFunc(b.t.slots, func(x, y slotMove) int { return x.at.Compare(y.at) })
	b.spans()
	b.inferSlots()
	keys := slices.Sorted(maps.Keys(b.t.issues))
	for _, key := range keys {
		iss := b.t.issues[key]
		if len(iss.visits) > 0 && len(iss.dispatch) == 0 {
			b.unplaced("entry", key, "%s runs in the workflow with no Dispatch events", key)
		}
		b.mergerConflicts(iss)
		b.linkWaits(iss)
		b.childrenWaitEnds(iss)
		b.personWaitEnds(iss)
	}
	b.endReachSlotsAtWaits()
	b.inferStartSlots()
	for _, key := range keys {
		iss := b.t.issues[key]
		slices.SortStableFunc(iss.waits, func(x, y window.Wait) int { return x.Start.Compare(y.Start) })
		for i := range iss.waits {
			if iss.waits[i].EndedBy == "" {
				iss.waits[i].EndedBy = "open"
			}
		}
		for i := range iss.turns {
			if iss.turns[i].EndedBy == "" {
				iss.turns[i].EndedBy = "open"
			}
			if iss.turns[i].EndUnknown {
				b.t.unplaced = append(b.t.unplaced, b.unknownEnds[turnAt{issue: key, index: i}])
			}
		}
		b.forWait(iss)
		b.segments(iss)
		b.workflowHistory(iss)
		b.unreadRunInterval(iss)
	}
}

func (b *traceBuilder) childGenerations() {
	for _, key := range slices.Sorted(maps.Keys(b.treeEntered)) {
		iss := b.t.issues[key]
		for i := range iss.entries {
			e := &iss.entries[i]
			switch {
			case b.named[entryRef{issue: key, index: i}]:
			case i > 0:
				e.Generation = iss.entries[i-1].Generation + 1
			default:
				if root, ok := b.t.issues[e.Tree]; ok && e.Tree != key {
					if at := root.entryAt(e.At); at != nil {
						e.Generation = max(at.Generation, 1)
					}
				}
			}
		}
	}
}

func (b *traceBuilder) spans() {
	for _, m := range b.t.slots {
		iss := b.issue(m.issue)
		n := len(iss.slots)
		holding := n > 0 && iss.slots[n-1].End.IsZero()
		switch {
		case m.given && holding:
			b.unplaced("slot", m.issue, "%s takes a slot while holding one", m.issue)
			iss.slots[n-1].End = m.at
			iss.slots = append(iss.slots, window.SlotSpan{Start: m.at, Kind: m.kind})
		case m.given:
			iss.slots = append(iss.slots, window.SlotSpan{Start: m.at, Kind: m.kind})
		case holding:
			iss.slots[n-1].End, iss.slots[n-1].Reason = m.at, m.reason
		default:
			iss.slots = append(iss.slots, window.SlotSpan{Start: b.t.start, End: m.at, Before: true, Reason: m.reason})
		}
	}
}

// inferSlots reconstructs slot holdings at the reach when no slot lines exist,
// asking the builds in force at each step of the slot's run (slotReading), until
// the slot goes back (slotEnd): one that goes back at the reach leaves no slot,
// whatever the answers before that give-back, so the reading leaves no unreadable
// input either (forgetSlotUnreads). Where an answer it needs cannot be read, the
// slot some rule would infer is kept unknown (unknownSlot), with an unreadable
// input (slotReading). A link wait is read in flight alone, after this inference,
// so endReachSlotsAtWaits infers these spans again then.
func (b *traceBuilder) inferSlots() {
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		iss := b.t.issues[key]
		first := b.reachVisit(iss)
		if len(iss.slots) > 0 || first < 0 {
			continue
		}
		standing := iss.visits[first]
		if shown := standing.before || standing.out != nil; !shown || standing.phase == PhaseAdmitted {
			continue
		}
		read := slotReading{b: b, iss: iss}
		span, held := b.reachSlot(&read, first)
		if !held {
			b.forgetSlotUnreads(key, read.added, nil)
			continue
		}
		iss.slots = append(iss.slots, span)
		b.reachAdded[key] = read.added
	}
}

// reachVisit is the index of the visit of iss that stands at the reach, -1 where none does.
func (b *traceBuilder) reachVisit(iss *issueTrace) int {
	return slices.IndexFunc(iss.visits, func(v visit) bool {
		return !v.enter.After(b.t.start) && (v.exit.IsZero() || v.exit.After(b.t.start))
	})
}

// reachSlot is the slot read.iss holds from the reach in its visit at first, read afresh with read
// (slotEnd), and whether it holds one: none where a rule gives it back at the reach.
func (b *traceBuilder) reachSlot(read *slotReading, first int) (window.SlotSpan, bool) {
	end, _ := b.slotEnd(read, b.t.start, first, false)
	span := window.SlotSpan{Start: b.t.start, Before: true, Inferred: true, End: end}
	if !end.IsZero() && !end.After(span.Start) {
		return span, false
	}
	if len(read.reasons) > 0 {
		span = unknownSlot(read.iss, span, read.reasons[0])
	}
	return span, true
}

// endReachSlotsAtWaits infers the slot inferSlots inferred for an issue again, now that its link
// waits are read, so it ends at the first that gives it back, and it is unknown only where a rule
// it still needs cannot be read; an unreadable input the first inference recorded for a rule this
// one does not read is dropped (forgetSlotUnreads), and so is every input either recorded where
// this one finds the slot given back at the reach, as in inferSlots. A link wait stands in the
// issue's flight, which begins at its work's start; a slot cut after such a wait begins changes no
// work start before it, so it moves no flight and no link wait, and a flight it does move has its
// link waits read again.
func (b *traceBuilder) endReachSlotsAtWaits() {
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		iss := b.t.issues[key]
		first := b.reachVisit(iss)
		if len(iss.slots) != 1 || !iss.slots[0].Inferred || !iss.slots[0].Before || first < 0 {
			continue
		}
		before := b.workFlight(iss)
		read := slotReading{b: b, iss: iss}
		var needed []string
		if span, held := b.reachSlot(&read, first); held {
			iss.slots[0], needed = span, read.reasons
		} else {
			iss.slots = iss.slots[:0]
		}
		b.forgetSlotUnreads(key, slices.Concat(b.reachAdded[key], read.added), needed)
		if !slices.Equal(before, b.workFlight(iss)) {
			b.readLinkWaitsAgain(iss)
		}
	}
}

// pausedAt says whether a recorded project pause (traceResult.pauses) stands at at.
func (b *traceBuilder) pausedAt(at time.Time) bool {
	return slices.ContainsFunc(b.t.pauses, func(p window.PauseSpan) bool {
		return !p.From.After(at) && (p.To.IsZero() || p.To.After(at))
	})
}

// slotEnd is where the slot its issue holds from start, in its visit at from, goes back, and from
// when the issue can hold one again after that, zero where nothing shows it can. It reads the
// slot's give-backs in time order, each asked of the builds in force at its instant (read), and
// stops at the first: a move into a phase the slot does not stay in (read.keeps), or a later
// completed-boot checkpoint whose build does not keep that standing phase (read.keepsStanding); a
// merger's ready mark the slot goes back at (read.readsMark), after which the issue holds none
// until its visit to merging ends; or a wait the slot goes back for (read.givesBack), after which
// it holds none until the wait ends; and failing those, the end of that run of moves. So it reads
// no answer the slot would need only after it went back. The run of moves is the visit at from and
// each the issue moves into after it, up to the first it reaches by no move, and its marks and
// waits count from start on: a ready mark its visit to merging still holds at start, and a wait
// that stands there, each from before start, are asked at start, of the builds in force there,
// since the slot that start opens meets them there. A slot read again from the end of an earlier
// one (inferStartSlot), such as the issue's own native release, so meets the mark that release
// gave it back at under the build that wrote the release. Only a wait some frozen rule gives a
// slot back for (everyGiveBack) is asked. Where taken, the slot is taken at start, so whether it
// stays in the phase of the visit at from is asked at start too, where start is after that visit's
// entry. Every standing phase, standing merger ready mark and standing wait is also rechecked
// while it continues (up to its exit or end, bounded by the window's horizon when open) at each
// completed-boot checkpoint after its own instant (reentryHistory.inForceCheckpoints), because the
// new build's boot admission reconcile completes before `legion daemon started` and releases any
// standing slot it does not keep; crossing an unknown daemon span or uncovered gap before the
// first part still records its unread reason unless a later unambiguous give-back ends the slot
// before the window's start.
func (b *traceBuilder) slotEnd(read *slotReading, start time.Time, from int, taken bool) (end, resume time.Time) {
	const (
		moveIn = iota
		readyMark
		wait
	)
	type giveBack struct {
		at      time.Time
		kind    int
		recheck bool
		visit   *visit
		wait    *window.Wait
	}
	iss := read.iss
	last := from
	for !iss.visits[last].exit.IsZero() && last+1 < len(iss.visits) && iss.visits[last+1].in != nil {
		last++
	}
	runEnd := iss.visits[last].exit
	earliest := iss.visits[from].enter
	if taken {
		earliest = maxTime(earliest, start)
	}
	limit := b.history.end
	if !runEnd.IsZero() && runEnd.Before(limit) {
		limit = runEnd
	}
	checkpoints := b.history.inForceCheckpoints(earliest, limit, b.pausedAt)
	continuing := func(until, cp time.Time) bool {
		if !until.IsZero() && !cp.Before(until) {
			return false
		}
		if !runEnd.IsZero() && !cp.Before(runEnd) {
			return false
		}
		return !cp.After(b.history.end)
	}
	var steps []giveBack
	for i := from; i <= last; i++ {
		v := &iss.visits[i]
		at := v.enter
		if i == from && taken {
			at = maxTime(at, start)
		}
		steps = append(steps, giveBack{at: at, kind: moveIn, visit: v})
		for _, cp := range checkpoints {
			if cp.After(at) && continuing(v.exit, cp) {
				steps = append(steps, giveBack{at: cp, kind: moveIn, recheck: true, visit: v})
			}
		}
	}
	standing := false
	var markedVisits []*visit
	markAt := make(map[*visit]time.Time)
	for _, mark := range iss.ready {
		v := iss.visitAt(mark)
		if v == nil || v.phase != PhaseMerging {
			continue
		}
		at := mark
		if mark.Before(start) {
			if standing || !standsAt(v.enter, v.exit, start) {
				continue
			}
			at, standing = start, true
		}
		if standsAt(start, runEnd, at) {
			steps = append(steps, giveBack{at: at, kind: readyMark, visit: v})
			if _, seen := markAt[v]; !seen {
				markAt[v] = at
				markedVisits = append(markedVisits, v)
			}
		}
	}
	for _, v := range markedVisits {
		at := markAt[v]
		for _, cp := range checkpoints {
			if cp.After(at) && continuing(v.exit, cp) {
				steps = append(steps, giveBack{at: cp, kind: readyMark, visit: v})
			}
		}
	}
	for i := range iss.waits {
		w := &iss.waits[i]
		at := maxTime(w.Start, start)
		if givesBackFor(*w, everyGiveBack) && (w.End.IsZero() || w.End.After(at)) && (runEnd.IsZero() || at.Before(runEnd)) {
			steps = append(steps, giveBack{at: at, kind: wait, wait: w})
			for _, cp := range checkpoints {
				if cp.After(at) && continuing(w.End, cp) {
					steps = append(steps, giveBack{at: cp, kind: wait, wait: w})
				}
			}
		}
	}
	slices.SortStableFunc(steps, func(x, y giveBack) int { return cmp.Or(x.at.Compare(y.at), x.kind-y.kind) })
	for _, step := range steps {
		switch {
		case step.kind == moveIn && !step.recheck && !read.keeps(step.at, step.visit.phase):
			return step.at, time.Time{}
		case step.kind == moveIn && step.recheck && !read.keepsStanding(step.at, step.visit.phase):
			return step.at, step.visit.exit
		case step.kind == readyMark && read.readsMark(step.at):
			return step.at, step.visit.exit
		case step.kind == wait && read.givesBack(step.at, *step.wait):
			return step.at, step.wait.End
		}
	}
	return runEnd, time.Time{}
}

// inferStartSlots gives each issue that stands at the window's start in a phase its rule keeps a
// slot in, and that holds none there by the slot lines, the slot it held from its last entry into
// that run of phases (inferStartSlot). An unreadable input its readings recorded stays only where
// the outcome rests on the rule it names (forgetSlotUnreads): where the issue holds the slot, or
// goes without it for a slot line inside the slot's read end. Where a rule the reader reads, or
// every rule, leaves no slot, none stays.
func (b *traceBuilder) inferStartSlots() {
	for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
		iss := b.t.issues[key]
		r := startReading{pre: slotReading{b: b, iss: iss}}
		var needed []string
		if b.inferStartSlot(iss, &r) {
			needed = slices.Concat(r.pre.reasons, r.final.reasons)
		}
		b.forgetSlotUnreads(key, slices.Concat(r.pre.added, r.discarded, r.final.added), needed)
	}
}

// startReading is the readings of one issue's slot at the window's start (inferStartSlot): pre for
// the checks before its start is known, final for the slot from that start, and discarded the
// reasons whose input each earlier reading from a start a give-back replaced, or the walk back to
// that start, recorded first.
type startReading struct {
	pre, final slotReading
	discarded  []string
}

// inferStartSlot gives iss, where it stands at the window's start in a phase its rule keeps a slot
// in and holds none there by the slot lines, the slot it held from its last entry into that run of
// phases: its last slot went back before the start, or no line names one, and it took one again by
// a way the window holds no slot line of. It says whether that outcome rests on r's readings: true
// where it gives the slot, or a slot line inside the slot's read end leaves it without one. The
// issue holds no slot span that stands at the start; no wait of it stands there that the slot goes
// back for (slotReading.givesBack), asked only of a wait some frozen rule gives a slot back for
// (everyGiveBack); and a worker of the run started in it after its last slot went back and before
// the start, which is the record's sight of the slot, since the daemon starts the worker of a phase
// that keeps a slot only once its issue holds one. An architect's turn starts on no slot, so it
// gives none. The slot runs from the later of the run's entry and the end of the issue's last slot
// until a rule gives it back (slotEnd), a merger's ready mark among those give-backs: a mark gives
// the slot back only under a build that reads marks, asked where the slot meets it, at the mark or
// at a take after it, so a mark under such a build stops no slot a later build takes again. A slot
// that starts after a visit's entry, from the end of the issue's last slot, is a take at that
// instant: whether it stays in that visit's phase is asked there, of the builds in force there, the
// check that the issue stands in a phase its rule keeps a slot in among them, and the walk back to
// the run's entry stops at that visit, so no question is asked at an entry before the take. The walk
// back's readings decide only where the slot starts, which the final reading reads again from there,
// so an input only they recorded first is one a reading from a start a give-back replaced recorded
// (r.discarded). Where a rule gives it back before the window's start, at a ready mark or a wait,
// the issue holds a slot again only from the end of that visit to merging or of that wait, so the
// slot is read again from there, and a worker's turn must start after it; one given back by the
// window's start with no such end before it, or with no turn after that end, is no slot at it.
// Where an answer it needs cannot be read, it reads anySlot's there, and the slot some rule would
// infer is kept unknown (unknownSlot), with an unreadable input (slotReading): an answer the checks
// before its start read (r.pre) as well as one its final reading reads, since each decides whether
// the slot stands at the window's start or where it starts, but not one read only by a reading a
// give-back before the slot's final start replaced. A slot line after the start that gives the
// issue a slot before the slot's end, the end the reading gives it, shows it held none, and leaves
// it without, known or unknown. An issue whose flight the slot changes has its link waits read
// again, since they are read in flight alone, and one of them that stands at the start takes the
// slot away again where the slot goes back for that wait, and makes it unknown where that answer
// cannot be read; a wait whose start rests on the unknown slot itself is no input to that answer
// (slotReading.givesBack), so it leaves the slot unknown.
func (b *traceBuilder) inferStartSlot(iss *issueTrace, r *startReading) bool {
	from := b.t.from
	at := slices.IndexFunc(iss.visits, func(v visit) bool { return standsAt(v.enter, v.exit, from) })
	if at < 0 || slotStandsAt(iss, from) {
		return false
	}
	// lastEnd is the end of the issue's last slot before the window's start, zero where none ended
	// before it: a slot taken again is taken no earlier, so each visit's question is asked at the
	// later of its entry and lastEnd (takenIn).
	var lastEnd time.Time
	for _, span := range iss.slots {
		if !span.End.IsZero() && span.End.Before(from) && span.End.After(lastEnd) {
			lastEnd = span.End
		}
	}
	takenIn := func(v visit) time.Time { return maxTime(v.enter, lastEnd) }
	walk := slotReading{b: b, iss: iss}
	if !walk.keeps(takenIn(iss.visits[at]), iss.visits[at].phase) {
		r.discarded = append(r.discarded, walk.added...)
		return false
	}
	waitGivesBack := func() bool {
		return slices.ContainsFunc(iss.waits, func(w window.Wait) bool {
			return standsAt(w.Start, w.End, from) && givesBackFor(w, everyGiveBack) && r.pre.givesBack(from, w)
		})
	}
	if waitGivesBack() {
		r.discarded = append(r.discarded, walk.added...)
		return false
	}
	first := at
	for first > 0 && lastEnd.Before(iss.visits[first].enter) {
		v, before := iss.visits[first], iss.visits[first-1]
		if v.in == nil || !before.exit.Equal(v.enter) || before.phase == PhaseAdmitted ||
			!walk.keeps(takenIn(before), before.phase) {
			break
		}
		first--
	}
	r.discarded = append(r.discarded, walk.added...)
	start := takenIn(iss.visits[first])
	started := func(start time.Time) bool {
		return slices.ContainsFunc(iss.turns, func(t window.Turn) bool {
			if t.Start.Before(start) || !t.Start.Before(from) {
				return false
			}
			v := iss.visitAt(t.Start)
			return v != nil && workerPhase(v.phase) && t.Role == string(phaseRole(v.phase))
		})
	}
	var end time.Time
	for {
		s := slices.IndexFunc(iss.visits, func(v visit) bool { return standsAt(v.enter, v.exit, start) })
		if s < 0 || !started(start) {
			return false
		}
		r.discarded = append(r.discarded, r.final.added...)
		r.final = slotReading{b: b, iss: iss}
		var resume time.Time
		if end, resume = b.slotEnd(&r.final, start, s, true); end.IsZero() || end.After(from) {
			break
		}
		if resume.IsZero() || !resume.Before(from) || !resume.After(start) {
			return false
		}
		start = resume
	}
	span := window.SlotSpan{Start: start, Inferred: true, End: end}
	if slices.ContainsFunc(iss.slots, func(given window.SlotSpan) bool {
		return given.Start.After(from) && (span.End.IsZero() || given.Start.Before(span.End))
	}) {
		return true
	}
	if reasons := slices.Concat(r.pre.reasons, r.final.reasons); len(reasons) > 0 {
		span = unknownSlot(iss, span, reasons[0])
	}
	before := b.workFlight(iss)
	place := len(iss.slots)
	for place > 0 && iss.slots[place-1].Start.After(span.Start) {
		place--
	}
	iss.slots = slices.Insert(iss.slots, place, span)
	if slices.Equal(before, b.workFlight(iss)) {
		return true
	}
	b.readLinkWaitsAgain(iss)
	if waitGivesBack() {
		iss.slots = slices.Delete(iss.slots, place, place+1)
		b.readLinkWaitsAgain(iss)
		return false
	}
	if !span.Unknown && len(r.pre.reasons) > 0 {
		// The answer at the window's start for a wait the slot's flight brought there cannot be read;
		// under anySlot that wait gives nothing back, so no later wait takes the slot away.
		// The flight stays: before the slot the window's start stood in no flight, so no visit the slot
		// covers proves its work started, and each starts its work at the same instant whether the slot
		// is known or not (workerStart).
		iss.slots[place] = unknownSlot(iss, span, r.pre.reasons[0])
	}
	return true
}

// slotStandsAt says whether a slot span of iss stands at at: begun at or before it and not ended
// before it.
func slotStandsAt(iss *issueTrace, at time.Time) bool {
	return slices.ContainsFunc(iss.slots, func(s window.SlotSpan) bool {
		return !s.Start.After(at) && (s.End.IsZero() || !s.End.Before(at))
	})
}

// everyGiveBack gives a slot back for every wait some frozen slot rule gives one back for: a link,
// children or person wait. No frozen rule gives a slot back for a hold.
var everyGiveBack = ruleSpec{linkWaitGivesBack: true, childrenWaitGivesBack: true, personWaitGivesBack: true}

// givesBackFor says whether rule gives an issue's slot back for w: a link or children wait where
// the rule gives the slot back for it, a wait on a person where the rule keeps no slot awaiting
// one, a hold where it keeps none held.
func givesBackFor(w window.Wait, rule ruleSpec) bool {
	switch w.Kind {
	case window.WaitLink:
		return rule.linkWaitGivesBack
	case window.WaitChildren:
		return rule.childrenWaitGivesBack
	case window.WaitPerson:
		return !rule.phaseKeepsSlot(PhaseAwaitingPerson)
	case window.WaitHeld:
		return !rule.phaseKeepsSlot(PhaseHeld)
	}
	return false
}

// readLinkWaitsAgain reads the waits again after slot inference changes a work-start boundary.
func (b *traceBuilder) readLinkWaitsAgain(iss *issueTrace) {
	iss.waits = slices.DeleteFunc(iss.waits, func(w window.Wait) bool { return w.Kind == window.WaitLink })
	b.linkWaits(iss)
}

func (b *traceBuilder) mergerConflicts(iss *issueTrace) {
	for _, at := range b.posts[iss.key] {
		last := -1
		for i := range iss.visits {
			if out := iss.visits[i].out; out != nil && !out.at.After(at) && out.from == PhaseMerging && movesBack(out.from, out.to) {
				last = i
			}
		}
		if last < 0 {
			continue
		}
		out := iss.visits[last].out
		if out.trigger != TriggerBackward || out.cause != CauseSendBack {
			continue
		}
		out.cause = CauseConflict
		if next := last + 1; next < len(iss.visits) && iss.visits[next].in != nil && iss.visits[next].in.at.Equal(out.at) {
			iss.visits[next].in.cause = CauseConflict
		}
	}
}

func (b *traceBuilder) dispatchStateAt(iss *issueTrace, at time.Time) *DispatchIssueState {
	if b.shown == nil {
		b.shown = make(map[string]shownStates)
	}
	s, ok := b.shown[iss.key]
	if !ok {
		s = shownOf(iss)
		b.shown[iss.key] = s
	}
	return s.stateAt(at)
}

// linkWaits reads iss's link waits in its work flight (workFlightRead), and keeps in
// issueTrace.linkUnread why each one in a stretch whose start rests on a reading the reader cannot
// read itself rests on that reading.
func (b *traceBuilder) linkWaits(iss *issueTrace) {
	clear(iss.linkUnread)
	stretches, unread := b.workFlightRead(iss)
	if len(stretches) == 0 {
		return
	}
	named := make(map[string]bool)
	var moments []time.Time
	for _, ev := range iss.dispatch {
		if ev.Issue == nil {
			continue
		}
		moments = append(moments, ev.At)
		for _, k := range ev.Issue.BlockedBy {
			named[k] = true
		}
	}
	if len(named) == 0 {
		return
	}
	for k := range named {
		if blocker, ok := b.t.issues[k]; ok {
			for _, ev := range blocker.dispatch {
				moments = append(moments, ev.At)
			}
		}
	}
	for _, s := range stretches {
		moments = append(moments, s[0])
		if !s[1].IsZero() {
			moments = append(moments, s[1])
		}
	}
	for _, v := range iss.visits {
		moments = append(moments, v.enter)
	}
	slices.SortFunc(moments, time.Time.Compare)
	moments = slices.CompactFunc(moments, time.Time.Equal)

	unfinished := func(at time.Time) []string {
		st := b.dispatchStateAt(iss, at)
		if st == nil {
			return nil
		}
		var open []string
		for _, k := range st.BlockedBy {
			blocker, ok := b.t.issues[k]
			if !ok {
				open = append(open, k)
				continue
			}
			if shown := b.dispatchStateAt(blocker, at); shown == nil || shown.Status != "done" {
				open = append(open, k)
			}
		}
		return open
	}

	var waiting *window.Wait
	var before []string
	for _, at := range moments {
		open := unfinished(at)
		flying := withinStretches(stretches, at)
		if waiting != nil {
			switch {
			case !flying:
				waiting.End, waiting.EndedBy = at, window.EndedByLeftWorkflow
			case len(open) == 0:
				waiting.End, waiting.EndedBy = at, window.EndedByBlockerDone
				if st := b.dispatchStateAt(iss, at); st != nil {
					for _, k := range before {
						if !slices.Contains(st.BlockedBy, k) {
							waiting.EndedBy = window.EndedByLinkRemoved
						}
					}
				}
			}
			if !waiting.End.IsZero() {
				iss.waits = append(iss.waits, *waiting)
				waiting = nil
			}
		}
		if waiting == nil && flying && len(open) > 0 {
			if v := iss.visitAt(at); v != nil && MeasuredPhase(v.phase) {
				waiting = &window.Wait{Kind: window.WaitLink, Start: at, On: open}
				if s := slices.IndexFunc(stretches, func(s [2]time.Time) bool { return standsAt(s[0], s[1], at) }); unread[s] != "" {
					if iss.linkUnread == nil {
						iss.linkUnread = make(map[time.Time]string)
					}
					iss.linkUnread[at] = unread[s]
				}
			}
		}
		before = open
	}
	if waiting != nil {
		iss.waits = append(iss.waits, *waiting)
	}
}

func (b *traceBuilder) childrenOf(parent string) []string {
	if b.children == nil {
		b.children = make(map[string][]string)
		for _, key := range slices.Sorted(maps.Keys(b.t.issues)) {
			for _, ev := range b.t.issues[key].dispatch {
				if ev.Issue != nil && ev.Issue.Parent != "" && ev.Issue.Parent != key &&
					!slices.Contains(b.children[ev.Issue.Parent], key) {
					b.children[ev.Issue.Parent] = append(b.children[ev.Issue.Parent], key)
				}
			}
		}
	}
	return b.children[parent]
}

func (b *traceBuilder) childrenAt(parent string, candidates []string, at time.Time) []string {
	var open []string
	for _, key := range candidates {
		child := b.t.issues[key]
		st := b.dispatchStateAt(child, at)
		if st == nil || st.Parent != parent {
			continue
		}
		if st.Status == "done" || st.Status == "icebox" {
			continue
		}
		// Phase moves establish an entry, but a leave also proves a daemon record where
		// admission predates the reach. A Dispatch-only backlog child still holds its parent.
		entry := child.entryAt(at)
		if entry != nil && entry.TreeAt(at) == key || st.Status == "backlog" || st.Status == "triage" {
			recorded := entry != nil || slices.ContainsFunc(child.leaves, func(l window.Leave) bool { return !l.At.After(at) })
			if recorded && (entry == nil || child.leftAt(at)) {
				continue
			}
		}
		open = append(open, key)
	}
	return open
}

// treeOf is the tree iss stood in at at: the tree its latest entry at or before it stood in then
// (window.Entry.TreeAt), or its own where it had entered none.
func treeOf(iss *issueTrace, at time.Time) string {
	if e := iss.entryAt(at); e != nil {
		return e.TreeAt(at)
	}
	return iss.key
}

// movedInto records that a daemon line names tree as the tree iss stands in at at: where its
// latest entry stood in another then, the entry keeps the tree it named and moves into tree
// from at (window.Entry.Trees), so that no work of the entry before at reads the tree it moved
// into. A line that names no tree, or an issue with no entry yet, records nothing. An older line
// cannot change the ownership of a later entry.
func (iss *issueTrace) movedInto(tree string, at time.Time) {
	iss.noteTree(tree, at)
	if e := iss.entry(); e != nil && !at.Before(e.At) && tree != "" && e.TreeAt(at) != tree {
		e.Trees = append(e.Trees, window.TreeAt{At: at, Tree: tree})
	}
}

func (b *traceBuilder) personWaitEnds(iss *issueTrace) {
	for i := range iss.waits {
		w := &iss.waits[i]
		if w.Kind != window.WaitPerson || w.EndedBy != "" {
			continue
		}
		for _, ev := range iss.dispatch {
			if ev.Seq <= w.SinceSeq || ev.At.Before(w.Start) {
				continue
			}
			person := ev.Actor.Kind == "user" && (ev.Ask != nil && ev.Type != "ask.opened" || ev.Verdict != nil)
			if person || (w.Version > 0 && ev.Type == "artifact.version") {
				w.End, w.EndedBy = ev.At, "answered"
				break
			}
		}
		if exit, left := iss.visitExitAfter(w.Start); !exit.IsZero() && (w.End.IsZero() || exit.Before(w.End)) {
			w.End, w.EndedBy = exit, window.EndedByMovedOn
			if left {
				w.EndedBy = window.EndedByLeftWorkflow
			}
		}
		if next := iss.nextWaitStart(w); !next.IsZero() && (w.End.IsZero() || next.Before(w.End)) {
			w.End, w.EndedBy = next, window.EndedByMovedOn
		}
	}
}

// forWait marks each slot the record took back for a wait of its issue on another issue, which a
// rule gives back only where its waits say so. The pass line's reason says it where the line
// gives one: a link or a children wait, and the idle return of the releases that wrote one. Every
// other reason took the slot for something else and leaves the slot unmarked — a phase that keeps
// none past the review, work out of the workflow, a tree left lingering, or a tree whose own root
// is admitted again and gives back every slot of its generation before (root_readmitted). A slot
// an older line took back with no reason is read from the waits of the issue standing at its end.
func (b *traceBuilder) forWait(iss *issueTrace) {
	for i := range iss.slots {
		s := &iss.slots[i]
		if s.End.IsZero() || s.Inferred {
			continue
		}
		switch s.Reason {
		case "link_wait", "children_wait", "idle_return":
			s.ForWait = true
		case "":
			s.ForWait = slices.ContainsFunc(iss.waits, func(w window.Wait) bool {
				return (w.Kind == window.WaitLink || w.Kind == window.WaitChildren) && !w.Start.After(s.End) &&
					(w.End.IsZero() || w.End.After(s.End))
			})
		}
	}
}

func (b *traceBuilder) segments(iss *issueTrace) {
	for i := range iss.visits {
		v := &iss.visits[i]
		v.workerStart, v.startUnread = b.workerStart(iss, v)
		if v.startUnread != "" {
			b.t.unplaced = append(b.t.unplaced, window.UnreadableInput{Kind: "workflow-start", Subject: iss.key, Reason: "unread-build",
				Detail: fmt.Sprintf("whether the run had started by the %s work at %s: %s", v.phase, v.workerStart.Format(time.RFC3339Nano), v.startUnread)})
			// The input rests on every unproved visit of the run, not only the first it names.
			for _, reason := range v.startRests {
				b.history.keepStartUnread(reason)
			}
		}
		if v.workerStart.IsZero() {
			continue
		}
		role := phaseRole(v.phase)
		v.workerless = workerPhase(v.phase) && v.workerStart.Equal(v.enter) && !iss.workerShownIn(v)
		seg := &window.WorkSegment{
			Phase:      string(v.phase),
			Role:       string(role),
			Start:      v.workerStart,
			EndedBy:    "open",
			Workerless: v.workerless,
		}
		switch {
		case v.merge != nil && !v.merge.at.Before(v.workerStart):
			seg.End, seg.EndedBy, seg.Outcome = v.merge.at, "held_merge", string(v.merge.trigger)
		case v.out != nil && v.out.trigger == TriggerSignOff && b.memberLeftAt(iss, v.out.at):
			seg.End, seg.EndedBy, seg.Outcome = v.out.at, "move", string(v.out.trigger)
			if end := lastTurnEnd(iss, v.workerStart, v.exit); !end.IsZero() && end.Before(v.out.at) {
				seg.End, seg.EndedBy = end, "held_sign_off"
			}
		case v.out != nil && !isPassMove(v.out.trigger):
			seg.End, seg.EndedBy, seg.Outcome = v.out.at, "move", string(v.out.trigger)
		case v.out != nil:
			seg.Outcome = string(v.out.trigger)
			for _, g := range iss.gates {
				if g.Kind == "registered" && !g.At.Before(v.workerStart) && !g.At.After(v.exit) {
					seg.End, seg.EndedBy = g.At, "registration"
				}
			}
			if seg.End.IsZero() {
				if end := lastTurnEnd(iss, v.workerStart, v.exit); !end.IsZero() {
					seg.End, seg.EndedBy = end, "turn"
				}
			}
			// A visit no registration and no turn of its worker ended inside, such as an
			// admitted visit the gate opened, ends at its exit: the record shows the issue
			// leaving the phase there, so the segment is none the window's end cut.
			if seg.End.IsZero() {
				seg.End, seg.EndedBy = v.out.at, "move"
			}
		case v.left:
			seg.End, seg.EndedBy = v.exit, "left"
		}
		v.segment = seg
	}
}

func (iss *issueTrace) workerShownIn(v *visit) bool {
	role := phaseRole(v.phase)
	inside := func(at time.Time) bool {
		return !at.Before(v.enter) && (v.exit.IsZero() || at.Before(v.exit))
	}
	return slices.ContainsFunc(iss.launches, func(l launch) bool { return l.role == role && inside(l.at) }) ||
		slices.ContainsFunc(iss.turns, func(t window.Turn) bool { return t.Role == string(role) && inside(t.Start) }) ||
		slices.ContainsFunc(iss.waits, func(w window.Wait) bool {
			return w.Kind == window.WaitHeld && w.Role == string(role) && inside(w.Start)
		})
}

func lastTurnEnd(iss *issueTrace, from, to time.Time) time.Time {
	var last time.Time
	for _, t := range iss.turns {
		if !t.Start.Before(from) && t.Start.Before(to) && !t.End.IsZero() && !t.End.After(to) && t.End.After(last) {
			last = t.End
		}
	}
	return last
}

func (b *traceBuilder) memberLeftAt(iss *issueTrace, at time.Time) bool {
	e := iss.entryAt(at)
	if e == nil {
		return false
	}
	for k, member := range b.t.issues {
		if k == iss.key || !slices.ContainsFunc(member.leaves, func(l window.Leave) bool { return l.At.Equal(at) }) {
			continue
		}
		if me := member.entryAt(at); me != nil && me.TreeAt(at) == e.TreeAt(at) {
			return true
		}
	}
	return false
}

// workerStart is the instant v's work begins, and why no build can say whether its run had
// started by then, "" where one can: a work start under an unreadable build keeps its segment,
// and its start is an unreadable input (visit.startUnread), neither dropped nor proved. A slot no
// rule decides (window.SlotSpan.Unknown) starts no work of its own, but where it stands in v and
// nothing else starts v's work, the work a held slot would start there is kept, its start unread
// for the slot's reason.
func (b *traceBuilder) workerStart(iss *issueTrace, v *visit) (time.Time, string) {
	if iss.holdsSlotAt(v.enter) {
		return v.enter, ""
	}
	for _, s := range iss.slots {
		if !s.Unknown && s.Start.After(v.enter) && (v.exit.IsZero() || s.Start.Before(v.exit)) {
			return s.Start, ""
		}
	}
	since := runFrom(iss, v.enter)
	var taskStart time.Time
	if anyStart.provesStart(v.phase, "") {
		for _, at := range iss.taskWork {
			if at.Before(since) || !v.exit.IsZero() && !at.Before(v.exit) {
				continue
			}
			if proves, _ := b.history.provesStartAt(at, v.phase, ""); !proves {
				continue
			}
			start := maxTime(v.enter, at)
			if taskStart.IsZero() || start.Before(taskStart) {
				taskStart = start
			}
		}
	}
	// A native move into the visit is work at its own instant, not at an earlier architect turn,
	// and a phase the visit stands in from the reach on, or leaves with no move into it, is work
	// from its entry: each only where its run is shown to have started by then, by this visit or
	// an earlier one of the same run (provesStarted, runFrom). So a move into awaiting_children, or
	// back out of it, is work only after the run's start shows, and a move out of admitted only
	// where it is that start.
	if v.in != nil || v.before || v.out != nil {
		unread := ""
		var rests []string
		for i := range iss.visits {
			u := &iss.visits[i]
			if !u.enter.Before(since) {
				proved, reason := b.provesStarted(u)
				if proved {
					v.startRests = nil
					return v.enter, ""
				}
				if unread == "" {
					unread = reason
				}
				if reason != "" {
					rests = append(rests, reason)
				}
			}
			if u == v {
				break
			}
		}
		if unread != "" {
			v.startRests = rests
			return v.enter, unread
		}
	}
	// A later task observation bounds startedness but cannot erase an earlier
	// unread start or the work an unknown slot may already have supplied.
	unknownStart, reason := iss.unknownSlotIn(v)
	v.startRests = nil
	if !taskStart.IsZero() && (unknownStart.IsZero() || taskStart.Before(unknownStart)) {
		return taskStart, ""
	}
	return unknownStart, reason
}

// runFrom is where the run open at at began inside its entry: the entry's own moment, or the last
// move into a new generation the entry records at or before at (window.TreeAt.Generation, an
// adoption), so an earlier generation's start proves nothing of a later one's.
func runFrom(iss *issueTrace, at time.Time) time.Time {
	entry := iss.entryAt(at)
	if entry == nil {
		return time.Time{}
	}
	from := entry.At
	for _, moved := range entry.Trees {
		if !moved.At.After(at) && (moved.Generation != 0 || moved.GenerationState != "") {
			from = maxTime(from, moved.At)
		}
	}
	return from
}

// provesStarted says whether v shows its run started by its entry, under the builds in force there
// (provesStartAt), the rule a carried move bounds the start by: the native move into it does, or,
// with none, the phase it stands in from the reach on or leaves, read as recorded on the move out
// of it, as a move out of that phase would. Where the builds give no one answer there, from no
// build read or builds that answer differently, it proves nothing and says why, unless no build at
// all would prove it (anyStart).
func (b *traceBuilder) provesStarted(v *visit) (bool, string) {
	from, to, at := v.phase, Phase(""), maxTime(v.enter, b.t.start)
	switch {
	case v.in != nil:
		from, to, at = v.in.recordedFrom, v.in.recordedTo, v.in.at
	case v.out != nil:
		from = v.out.recordedFrom
	case !v.before:
		return false, ""
	}
	proves, reason := b.history.provesStartAt(at, from, to)
	if reason != "" && !anyStart.provesStart(from, to) {
		return false, ""
	}
	return proves, reason
}

// workflowHistory keeps evidence gaps separate from executable phase visits. A
// queued observation fences the design activity to this entry; a gate's ran
// transition does not prove OpenUnderWorkflow or create a work anchor.
func (b *traceBuilder) workflowHistory(iss *issueTrace) {
	daemonGate := func(gate window.GateEvent) bool {
		return gate.Kind == "registered" || gate.Kind == "opened"
	}
	if len(iss.entries) == 0 && (len(iss.turns) > 0 || len(iss.pods) > 0 || len(iss.slots) > 0 ||
		slices.ContainsFunc(iss.gates, daemonGate)) {
		until := time.Time{}
		for _, leave := range iss.leaves {
			if leave.At.After(b.t.start) && (until.IsZero() || leave.At.Before(until)) {
				until = leave.At
			}
		}
		iss.workflow = append(iss.workflow, window.WorkflowSpan{From: b.t.start, To: until,
			State: window.WorkflowUnknown, Field: "workflow-run start and generation entry"})
		b.t.unplaced = append(b.t.unplaced, window.UnreadableInput{Kind: "workflow-start", Subject: iss.key,
			Reason: "unestablished-history", Detail: "workflow-run start and generation entry are missing from " + b.t.start.Format(time.RFC3339Nano)})
	}
	for place, entry := range iss.entries {
		var until, first time.Time
		if place+1 < len(iss.entries) {
			until = iss.entries[place+1].At
		}
		inside := func(at time.Time) bool {
			return !at.Before(entry.At) && (until.IsZero() || at.Before(until))
		}
		for _, leave := range iss.leaves {
			if inside(leave.At) && leave.At.After(entry.At) {
				until = leave.At
			}
		}
		for _, linger := range iss.lingers {
			if inside(linger.At) && linger.At.After(entry.At) {
				until = linger.At
			}
		}
		for _, v := range iss.visits {
			if v.out != nil && v.out.to == PhaseDone && inside(v.out.at) && v.out.at.After(entry.At) {
				until = v.out.at
			}
		}
		// A work start no build in force could decide (visit.startUnread) establishes nothing: it
		// is activity before the run's known start, which stays unknown.
		for _, v := range iss.visits {
			if !v.workerStart.IsZero() && v.startUnread == "" && inside(v.workerStart) && (first.IsZero() || v.workerStart.Before(first)) {
				first = v.workerStart
			}
		}
		// Established initial work supplies the fixed reach anchor; no earlier design
		// activity can turn it into an unknown within-reach start.
		if !first.IsZero() && !first.After(maxTime(entry.At, b.t.start)) {
			continue
		}
		// Physical work the history carry shows before the reach bounds the start from above: the
		// run started by then. It is no exact first-run anchor, so the start before it stays
		// unknown, and it establishes nothing at the reach: gate, phase and lifecycle evidence
		// stay distinct.
		carried := false
		for _, at := range iss.carriedWork {
			if inside(at) && (first.IsZero() || at.Before(first)) {
				first, carried = at, true
			}
		}
		queued := slices.ContainsFunc(iss.queued, func(at time.Time) bool {
			return inside(at) && (first.IsZero() || !at.After(first))
		})
		// A handover can queue an already-started member's carried phase. Its mark
		// is promotion evidence, not evidence that this run never started.
		for _, handover := range iss.handovers {
			if (until.IsZero() || handover.At.Before(until)) &&
				!window.HandoverCleared(iss.key, handover, iss.entries, iss.slots, entry.At) {
				queued = false
			}
		}
		early := func(at time.Time) bool { return inside(at) && (first.IsZero() || at.Before(first)) }
		activity := slices.ContainsFunc(iss.turns, func(turn window.Turn) bool {
			return early(turn.Start)
		}) || slices.ContainsFunc(iss.pods, func(pod window.PodSpan) bool {
			return early(pod.Start)
		}) || slices.ContainsFunc(iss.gates, func(gate window.GateEvent) bool {
			return daemonGate(gate) && early(gate.At)
		}) || slices.ContainsFunc(iss.visits, func(v visit) bool {
			return v.startUnread != "" && early(v.workerStart)
		})
		if !queued && !activity && !carried {
			continue
		}
		lifecycleEnd := until
		if !first.IsZero() {
			until = first
		}
		if !until.IsZero() && !until.After(entry.At) {
			continue
		}
		span := window.WorkflowSpan{From: entry.At, To: until, Generation: entry.Generation,
			State: window.WorkflowUnknown, Field: "workflow-run start"}
		if queued {
			span.State, span.Field, span.Phase = window.WorkflowPreStart, "", string(PhaseAdmitted)
			if opened := b.firstGateRan(iss, entry.At, until); !opened.IsZero() {
				before := span
				before.To = opened
				if before.To.After(before.From) {
					iss.workflow = append(iss.workflow, before)
				}
				span.From, span.State, span.Field = opened, window.WorkflowUnknown, "lifecycle.OpenUnderWorkflow"
			}
		}
		iss.workflow = append(iss.workflow, span)
		if span.State == window.WorkflowUnknown && !first.IsZero() {
			// Later physical work proves startedness by then, not the first start
			// of an earlier unestablished admitted run.
			iss.workflow = append(iss.workflow, window.WorkflowSpan{
				From: first, To: lifecycleEnd, Generation: entry.Generation,
				State: window.WorkflowAnchorUnknown, Field: "first workflow-run start anchor",
			})
			b.t.unplaced = append(b.t.unplaced, window.UnreadableInput{Kind: "filing-anchor", Subject: iss.key,
				Reason: "unestablished-start", Detail: "first workflow-run start before " + first.Format(time.RFC3339Nano) +
					" is unestablished; a retained phase is not a substitute anchor"})
		}
		if span.State == window.WorkflowUnknown {
			to := "the end of the retained generation"
			if !span.To.IsZero() {
				to = span.To.Format(time.RFC3339Nano)
			}
			b.t.unplaced = append(b.t.unplaced, window.UnreadableInput{
				Kind: "workflow-start", Subject: iss.key, Reason: "unestablished-history",
				Detail: fmt.Sprintf("%s from %s to %s (generation %d)", span.Field,
					span.From.Format(time.RFC3339Nano), to, span.Generation),
			})
		}
	}
}

// firstGateRan reads per-step ever-opened history, not simultaneous gate openness.
// It is only a ran boundary: the lifecycle can remain unknown on either side of
// later gate closes and reopenings.
func (b *traceBuilder) firstGateRan(iss *issueTrace, from, until time.Time) time.Time {
	type row struct {
		artifact string
		version  int
		ever     bool
	}
	steps := b.t.requiredGateSteps()
	rows := make([]row, len(steps))
	for _, gate := range iss.gates {
		if gate.At.Before(from) || !until.IsZero() && !gate.At.Before(until) {
			continue
		}
		switch gate.Kind {
		case "registered":
			if place := slices.Index(steps, registeredStep(gate)); place >= 0 {
				rows[place].artifact = gate.Artifact
				rows[place].version = gate.Version
				rows[place].ever = rows[place].ever || gate.Open
			}
		case "opened", "approved":
			if gate.Kind == "approved" && b.t.gateLines {
				continue
			}
			matched := false
			for place := range rows {
				if rows[place].artifact != "" && rows[place].artifact == gate.Artifact &&
					(gate.Kind == "opened" || gate.Version >= rows[place].version) {
					rows[place].ever = true
					matched = true
				}
			}
			if gate.Kind == "opened" && !matched {
				// An opening whose registration was not retained can change ran.
				// It cannot extend a positive pre-start judgement by default.
				return gate.At
			}
		}
		if !slices.ContainsFunc(rows, func(each row) bool { return !each.ever }) {
			return gate.At
		}
	}
	return time.Time{}
}

// noteTree keeps the first native sighting of each membership, not every repeated wait notice.
func (iss *issueTrace) noteTree(tree string, at time.Time) {
	if tree == "" {
		return
	}
	if n := len(iss.named); n > 0 && iss.named[n-1].Tree == tree && !iss.named[n-1].At.After(at) {
		if entry := iss.entryAt(at); entry == nil || !iss.named[n-1].At.Before(entry.At) {
			return
		}
	}
	iss.named = append(iss.named, window.TreeAt{At: at, Tree: tree})
}

func (b *traceBuilder) noteSlot(issue string, at time.Time) {
	if iss, known := b.t.Issues(issue); known {
		iss.slotObservedAt = maxTime(iss.slotObservedAt, at)
	}
}

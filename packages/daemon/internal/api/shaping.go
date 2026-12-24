package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const pluginContractHeader = "Legion-Plugin-Contract"

func statedContract(r *http.Request) (int, bool) {
	stated := r.Header.Get(pluginContractHeader)
	if stated == "" {
		return 0, false
	}
	contract, err := strconv.Atoi(stated)
	if err != nil || contract <= 0 {
		return 0, false
	}
	return contract, true
}

type placement struct {
	restore, strip int
	pod            string
	contract       int
}

func ownBody() placement {
	own := DaemonAPIVersion()
	return placement{restore: own, strip: own}
}

func (s *server) contractsFor(r *http.Request, claims []supervise.Claim) placement {
	if stated, ok := statedContract(r); ok {
		restore, strip := s.servedContracts(r, stated, stated, "")
		return placement{restore: restore, strip: strip, contract: stated}
	}
	if len(claims) == 0 {
		return ownBody()
	}
	pod, inPod := s.podOfCaller(r)
	if !inPod {
		return ownBody()
	}
	lowest, highest, recorded := podContracts(claims, pod.UID)
	if lowest == 0 {
		return ownBody()
	}
	restore, strip := s.servedContracts(r, lowest, highest, recorded)
	return placement{restore: restore, strip: strip, pod: pod.UID, contract: highest}
}

func (s *server) podOfCaller(r *http.Request) (runtime.CallerPod, bool) {
	if s.callerPod == nil {
		return runtime.CallerPod{}, false
	}
	caller, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return runtime.CallerPod{}, false
	}
	return s.callerPod(caller.Addr().Unmap())
}

func (s *server) podOfUnstatedCaller(r *http.Request) (runtime.CallerPod, bool) {
	if _, stated := statedContract(r); stated {
		return runtime.CallerPod{}, false
	}
	return s.podOfCaller(r)
}

func (s *server) servedContracts(r *http.Request, lowest, highest int, recorded claim.Token) (restore, strip int) {
	if lowest < ServingFloor {
		args := []any{"pluginContract", lowest, "servingFloor", ServingFloor}
		if recorded == "" {
			args = append(args, "caller", r.RemoteAddr)
		} else {
			args = append(args, "claim", string(recorded))
		}
		s.log.Warn("api: serving a caller below the lowest contract this daemon shapes an answer for", args...)
	}
	if highest > DaemonAPIVersion() {
		s.log.Warn("api: serving a caller above this daemon's own contract",
			"pluginContract", highest, "daemonApiVersion", DaemonAPIVersion(), "caller", r.RemoteAddr)
	}
	return restoreContract(lowest), stripContract(highest)
}

func restoreContract(n int) int {
	if n < ServingFloor {
		return ServingFloor
	}
	return recordedContractAtOrBelow(n)
}

func stripContract(n int) int {
	if n < ServingFloor {
		return n
	}
	return recordedContractAtOrBelow(n)
}

func recordedContractAtOrBelow(n int) int {
	if n >= DaemonAPIVersion() {
		return DaemonAPIVersion()
	}
	nearest := ServingFloor
	for _, recorded := range SupportedContracts() {
		if recorded <= n && recorded > nearest {
			nearest = recorded
		}
	}
	return nearest
}

func shapeAnswer(id AnswerID, body any, restore, strip int) (any, tookOff) {
	var took tookOff
	switch id {
	case AnswerOwed:
		owed, ok := body.(OwedResponse)
		if !ok {
			panic(fmt.Sprintf("api: the %s answer was written a %T", id, body))
		}
		if strip < entryNumber(stepRunWaitsContract) {
			owed.Wait = nil
		}
		return owed, took
	case AnswerState:
		state, isState := body.(State)
		if !isState {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		return stateFor(state, restore, strip, &took), took
	case AnswerIssueRecord:
		issue, isIssue := body.(Issue)
		if !isIssue {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		return shapeIssue(issue, restore, strip, nil), took
	case AnswerObservedState:
		observed, isObserved := body.(State)
		if !isObserved {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		return observedFor(observed, restore, strip), took
	case AnswerReleaseRecords:
		records, isRecords := body.(ReleaseRecordsResponse)
		if !isRecords {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		if strip < pauseContract {
			records = withoutResumePauses(records)
		}
		return records, took
	case AnswerRefusal:
		switch refusal := body.(type) {
		case claim.Refusal, Failure:
			return body, took
		case PauseFailure:
			if strip < pauseContract {
				return refusal.Failure, took
			}
			if strip < entryNumber(projectReleaseContract) {
				return withoutHeldPods(refusal), took
			}
			return refusal, took
		case PlanRefusal:
			if strip < OwnerPlanContract {
				return refusal.Failure, took
			}
			return refusal, took
		default:
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
	case AnswerPlanRegister:
		taken, isTaken := body.(PlanRegisterResponse)
		if !isTaken {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		if strip < entryNumber(severalTasksContract) {
			taken = withoutNeedsOrAdded(taken)
		}
		if strip < entryNumber(runningStepContract) {
			taken = withoutRunningSteps(taken)
		}
		return taken, took
	case AnswerRegister:
		registration, isRegistration := body.(claim.RegisterResponse)
		if !isRegistration {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		if strip < entryNumber(replacesContract) {
			registration.Replaces = ""
		}
		return registration, took
	case AnswerRegisterController:
		registration, isRegistration := body.(ControllerRegisterResponse)
		if !isRegistration {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		if strip < entryNumber(replacesContract) {
			registration.Replaces = ""
		}
		if strip < entryNumber(watchedWorkflowsContract) {
			registration.WatchedWorkflows = nil
		}
		if strip < entryNumber(repositoryRoleContract) {
			registration.RepositorySkills = nil
		}
		return registration, took
	case AnswerAgentAction:
		action, isAction := body.(AgentActionResponse)
		if !isAction {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		if strip < entryNumber(claimStartContract) {
			action.PhaseNotRestarted = ""
		}
		if strip < entryNumber(projectReleaseContract) {
			if action.SuspendedBy == string(supervise.SuspendedByProjectRelease) {
				action.SuspendedBy = ""
			}
			if action.SuspensionHeldBy == string(supervise.SuspendedByProjectRelease) {
				action.SuspensionHeldBy = ""
			}
		}
		if strip < entryNumber(claimIdentitiesContract) {
			action.Claim = ""
		}
		return action, took
	case AnswerHandoffComplete:
		// The row of the testing-check-states entry. The completion's answer stands among the
		// numbered entries' identity answers, and this case, which shapeAnswer reads first, takes
		// `notice` off a caller below that entry.
		completed, isCompleted := body.(HandoffCompleteResponse)
		if !isCompleted {
			panic(fmt.Sprintf("api: the %s answer was written a %T, which its row cannot shape", id, body))
		}
		if strip < entryNumber(testingCheckStatesContract) {
			completed.Notice = nil
		}
		return completed, took
	case answerUnparsed:
		return body, took
	default:
		if identityAnswer(id) {
			return body, took
		}
		panic("api: shapeAnswer has no row for the answer " + string(id))
	}
}

func identityAnswer(id AnswerID) bool { return registry().identityAnswers[id] }

var frozenIdentityAnswers = []AnswerID{AnswerHealth, AnswerNoContent,
	AnswerGrant, AnswerHandoffComplete, AnswerEmptyObject, AnswerFreshSession,
	AnswerCompact, AnswerTurnOutcome, AnswerWaveRelease, AnswerProjectPause, AnswerProjectResume,
	AnswerPlanRegister, AnswerIntakeReplay, AnswerIntakeDiscard}

type tookOff struct {
	bands  []bool
	values []bool
	left   map[int][]string
}

func (t *tookOff) band(place int) bool {
	return t.bands != nil && t.bands[place]
}

func (t *tookOff) value(place int) bool {
	return t.values != nil && t.values[place]
}

func applyBand[T any](t *tookOff, place int, narrow func(T) (T, bool), body T) T {
	narrowed, moved := narrow(body)
	if moved && t != nil {
		t.bands = movedAt(t.bands, len(stateNarrowings()), place)
	}
	return narrowed
}

func applyValueStrip[T any](t *tookOff, place int, take func(T, int) (T, bool), body T, restore int) T {
	taken, moved := take(body, restore)
	if moved && t != nil {
		t.values = movedAt(t.values, len(valueStrips()), place)
	}
	return taken
}

func movedAt(moved []bool, rows, place int) []bool {
	if moved == nil {
		moved = make([]bool, rows)
	}
	moved[place] = true
	return moved
}

func stateFor(state State, restore, strip int, took *tookOff) State {
	state.Contract = &ContractView{Daemon: DaemonAPIVersion(), Caller: strip}
	for _, row := range standIns() {
		if row.state != nil && restore < row.contract {
			state = row.state(state)
		}
	}
	for place, narrowing := range stateNarrowings() {
		if narrowing.state != nil && strip < narrowing.contract {
			if narrowing.left != nil && took != nil {
				if left := narrowing.left(state); len(left) > 0 {
					if took.left == nil {
						took.left = map[int][]string{}
					}
					took.left[place] = left
				}
			}
			state = applyBand(took, place, narrowing.state, state)
		}
	}
	for place, row := range valueStrips() {
		if row.state != nil {
			state = applyValueStrip(took, place, row.state, state, restore)
		}
	}
	if restore < DaemonAPIVersion() || strip < DaemonAPIVersion() {
		issues := make(map[string]Issue, len(state.Issues))
		for key, issue := range state.Issues {
			issues[key] = shapeIssue(issue, restore, strip, took)
		}
		state.Issues = issues
	}
	return state
}

func shapeIssue(issue Issue, restore, strip int, took *tookOff) Issue {
	for _, row := range standIns() {
		if row.issue != nil && restore < row.contract {
			issue = row.issue(issue)
		}
	}
	for place, narrowing := range stateNarrowings() {
		if narrowing.issue != nil && strip < narrowing.contract {
			issue = applyBand(took, place, narrowing.issue, issue)
		}
	}
	for place, row := range valueStrips() {
		if row.issue != nil {
			issue = applyValueStrip(took, place, row.issue, issue, restore)
		}
	}
	return issue
}

func observedFor(state State, restore, strip int) ObservedState {
	return observedOf(stateFor(state, restore, strip, nil))
}

const narrowedTheState = "api: narrowed the state to the caller's plugin contract"

const leftAClaimOut = "api: left a claim of a role outside Legion's six out of the state for the caller's plugin contract"

type stateNarrowing struct {
	contract int
	state    func(State) (State, bool)
	issue    func(Issue) (Issue, bool)
	dropped  string
	left     func(State) []string
}

func stateNarrowings() []stateNarrowing { return registry().stateNarrowings }

var frozenStateNarrowings = []stateNarrowing{
	{contract: supervise.PodUpdateContract, issue: withoutUpdateRounds,
		dropped: "the claim views' updateRound and updateHead"},
	{contract: memoryContract, issue: withoutMemory,
		dropped: "the issues' memoryGroup, memoryDrawMode and memoryDrawnAt"},
	{contract: treeContract, state: withoutTrees, issue: withoutTree,
		dropped: "admission.trees and the issues' tree"},
	{contract: wakesWaitingContract, state: withoutWakesWaiting, dropped: "wakesWaiting"},
	{contract: checkRoleContract, issue: withoutCheckRole, dropped: "the issues' check role"},
	{contract: gatedStepsContract, issue: withoutGatedSteps, dropped: "the issues' gatedSteps"},
	{contract: stallRecordContract, issue: withoutStallRecord, dropped: "the claim views' step"},
	{contract: waitingLineContract, issue: withoutWaitingLine, dropped: "the issues' waitingLine"},
	{contract: backwardMovesContract, issue: withoutBackwardMoves, dropped: "the workers' backwardMoves"},
	{contract: claimsToRefreshContract, state: withoutClaimsToRefresh, dropped: "claimsToRefresh"},
	{contract: recordFieldsContract, state: withoutContractMark, issue: withoutRecordFields,
		dropped: "the claim views' servingGeneration, " +
			"updateReasons, providerErrorRun, pendingTask, failure and pendingCause, the issues' heldFrom, " +
			"lingerUntil and ancestry, and the contract mark"},
	{contract: whyAndLineFieldsContract, issue: withoutWhyAndLineFields,
		dropped: "the issues' why and " +
			"every field of the waiting line beside place and length"},
	{contract: stateMachineContract, issue: withoutStateMachineFields,
		dropped: "the issues' pullRequest.mergeState, the workers' pass, and the claim " +
			"views' lastTurnStart, lastTurnEnd, lastDeathCause, lastStartFailure and lastReady"},
	{contract: leakCheckCauseContract, issue: withoutLeakCheckCause, dropped: "the claim views' leakCheckCause"},
	{contract: phaseEntriesContract, issue: withoutPhaseEntries, dropped: "the issues' phaseEntry and givenEntry"},
	{contract: heldContract, state: withoutHeld, dropped: "admission.held"},
	{contract: quietTimeContract, issue: withoutQuietTime, dropped: "the issues' treeMovedAt and quietHours"},
	{contract: mergeWaitContract, issue: withoutMergeWait, dropped: "the issues' mergeWait"},
	{contract: assignmentsContract, issue: withoutAssignments, dropped: "the issues' assignments"},
	{contract: entryTimesContract, issue: withoutEntryTimes,
		dropped: "the issues' entryQueuedAt, entryConfirmedAt and architectStalls"},
	{contract: repositoryAppsContract, state: withoutRepositoryApps,
		dropped: "the apps of repositories.mapped and repositories.refused"},
	{contract: pauseContract, state: withoutPause, dropped: "paused and lastPause"},
	{contract: shapedAnswersContract, state: withoutLowestPluginContract, issue: withoutClaimRoundReport,
		dropped: "lowestPluginContract and the claim views' updateState and wake"},
	{contract: repositoriesLiveContract, state: withoutRepositoriesLive,
		dropped: "repositories.live, served as contract 152's owners, mapped, refused and withoutWebhookApp"},
	{contract: assignmentPlanContract, issue: withoutAssignmentPlans, dropped: "the issues' assignments' plan"},
	{contract: intakeGiveUpsContract, state: withoutIntakeGiveUps, dropped: "intakeGiveUps"},
	{contract: podHoldContract, issue: withoutPodHold, dropped: "the issues' podHold"},
	{contract: priorityContract, issue: withoutPriority, dropped: "the issues' priority and their waitingLine's priority"},
	{contract: causeTimesContract, issue: withoutCauseTimes, dropped: "the claim views' lastDeathAt and lastStartFailureAt"},
	{contract: dispatchCredentialContract, state: withoutDispatchCredential, dropped: "dispatchCredential"},
}

type valueStrip struct {
	state   func(State, int) (State, bool)
	issue   func(Issue, int) (Issue, bool)
	dropped string
}

func valueStrips() []valueStrip { return registry().valueStrips }

func frozenValueStrips() []valueStrip {
	return []valueStrip{
		{state: withoutUnadmittedStrandedStates, dropped: droppedStrandedState},
		{issue: withoutUnadmittedWaitAnswer, dropped: droppedWaitAnswer},
		{issue: withoutWaitingOnIssue, dropped: droppedLineKind},
		{state: withoutUnadmittedCapabilitySources, dropped: droppedCapabilitySource},
		{issue: withoutUnadmittedHoldReason, dropped: droppedHoldReason},
		{state: withoutUnadmittedHeldWords, dropped: droppedHeldWord},
	}
}

type standIn struct {
	contract int
	state    func(State) State
	issue    func(Issue) Issue
}

func standIns() []standIn { return registry().standIns }

var frozenStandIns = []standIn{
	{contract: fixAttemptsContract, state: withMaxFixAttempts, issue: withFixAttempts},
}

func (s *server) recordShaping(r *http.Request, id AnswerID, at placement, took tookOff) {
	if id != AnswerState {
		return
	}
	for place, narrowing := range stateNarrowings() {
		if !took.band(place) {
			continue
		}
		for _, left := range took.left[place] {
			s.log.Info(leftAClaimOut, "caller", r.RemoteAddr, "pod", at.pod,
				"pluginContract", at.contract, "claim", left)
		}
		s.log.Info(narrowedTheState, "caller", r.RemoteAddr, "pod", at.pod,
			"pluginContract", at.contract, "daemonApiVersion", DaemonAPIVersion(),
			"dropped", narrowing.dropped)
	}
	for place, row := range valueStrips() {
		if !took.value(place) {
			continue
		}
		s.log.Info(narrowedTheState, "caller", r.RemoteAddr, "pod", at.pod,
			"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(),
			"follows", followsRestore, "dropped", row.dropped)
	}
}

const followsRestore = "the contract the caller states, else its pod's lowest, which a value follows where a key follows the stated contract, else the pod's highest"

const (
	droppedStrandedState    = "the entries of strandedClaims in a state this caller does not admit"
	droppedWaitAnswer       = "the answeredAt and answeredBy of each wait answered by a value this caller does not admit"
	droppedLineKind         = "the waiting line's kind of every member of a kind this caller does not admit"
	droppedCapabilitySource = "the source of every capability row of a source this caller does not admit"
	droppedStepStatus       = "the gatedSteps of every issue a step of which reads a status this caller does not admit"
	droppedPhase            = "every phase this caller does not admit: an issue's phase served as the older phase that stands in for it (merging for verifying, else admitted), and its heldFrom and its claim views' pendingTask phase left off"
	droppedHoldReason       = "the holdReason of every issue held for a reason this caller does not admit"
	droppedHeldWord         = "the word of every row of admission.held whose word this caller does not admit, served as the older word that stands in for it with its heldBy, else as unclassified with no heldBy"
)

const memoryContract = 49

const treeContract = 51

const wakesWaitingContract = 53

const gatedStepsContract = 55

const retiredStrandedContract = 56

const stallRecordContract = 57

const waitingLineContract = 58

const checkRoleContract = 54

const fixAttemptsContract = 59

const backwardMovesContract = 62

const claimsToRefreshContract = 73

const recordFieldsContract = 75

const whyAndLineFieldsContract = 85

const stateMachineContract = 86

const leakCheckCauseContract = 87

const phaseEntriesContract = 94

const heldContract = 98

const processReadContract = 104

const quietTimeContract = 111

const shapedAnswersContract = 193

const dispatchCredentialContract = 275

const waitingOnIssueContract = 132

const mergeWaitContract = 133

const assignmentsContract = 141

const entryTimesContract = 146

const repositoryAppsContract = 152

const pauseContract = 178

const repositoriesLiveContract = 202

const cachesSourceContract = 213

const assignmentPlanContract = 220

const intakeGiveUpsContract = 228

const podHoldContract = 246

func withoutPodHold(issue Issue) (Issue, bool) {
	moved := issue.PodHold != nil
	issue.PodHold = nil
	return issue, moved
}

const priorityContract = 250

func withoutPriority(issue Issue) (Issue, bool) {
	moved := issue.Priority != nil
	issue.Priority = nil
	if issue.WaitingLine != nil && issue.WaitingLine.Priority != nil {
		line := *issue.WaitingLine
		line.Priority = nil
		issue.WaitingLine, moved = &line, true
	}
	return issue, moved
}

const causeTimesContract = 256

func withoutSlotsReading(state State) (State, bool) {
	moved := state.Admission.Slots != nil
	state.Admission.Slots = nil
	return state, moved
}

func withoutWorkingOldest(state State) (State, bool) {
	reading := state.Admission.Slots
	if reading == nil || reading.Working.Oldest == nil {
		return state, false
	}
	cleared := *reading
	cleared.Working.Oldest = nil
	state.Admission.Slots = &cleared
	return state, true
}

func withoutRanksAndSlotStates(issue Issue) (Issue, bool) {
	moved := issue.Rank != "" || issue.RootRank != ""
	issue.Rank, issue.RootRank = "", ""
	if slot := issue.Slot; slot != nil && (slot.State != "" || slot.Since != nil) {
		cleared := *slot
		cleared.State, cleared.Since = "", nil
		issue.Slot = &cleared
		moved = true
	}
	return issue, moved
}

func withoutDeploymentRoles(issue Issue) (Issue, bool) {
	moved := issue.Phase == phase.Step || issue.HeldFrom == string(phase.Step) || issue.StepRole != ""
	if issue.Phase == phase.Step {
		issue.Phase = phase.Implementing
	}
	if issue.HeldFrom == string(phase.Step) {
		issue.HeldFrom = string(phase.Implementing)
	}
	issue.StepRole = ""
	if left := deploymentRoleWorkers(issue); len(left) > 0 {
		workers := maps.Clone(issue.Workers)
		for _, role := range left {
			delete(workers, role)
		}
		issue.Workers, moved = workers, true
	}
	issue, views := withEachClaimView(issue, func(view ClaimView) ClaimView {
		if view.PendingTask == nil || view.PendingTask.Phase != phase.Step {
			return view
		}
		pending := *view.PendingTask
		pending.Phase = phase.Implementing
		view.PendingTask = &pending
		return view
	})
	return issue, moved || views
}

func withoutDeploymentRoleClaims(state State) (State, bool) {
	stranded, strandedLeft := ofFloorRoles(state.StrandedClaims, strandedRole)
	wakes, wakesLeft := ofFloorRoles(state.WakesWaiting, wakeRole)
	state.StrandedClaims, state.WakesWaiting = stranded, wakes
	moved := len(strandedLeft) > 0 || len(wakesLeft) > 0
	if state.Paused != nil {
		if stops, stopsLeft := ofFloorRoles(state.Paused.WaitsOn, stopRole); len(stopsLeft) > 0 {
			paused := *state.Paused
			paused.WaitsOn = stops
			state.Paused, moved = &paused, true
		}
	}
	return state, moved
}

func leftDeploymentRoles(state State) []string {
	var left []string
	_, stranded := ofFloorRoles(state.StrandedClaims, strandedRole)
	for _, c := range stranded {
		left = append(left, fmt.Sprintf("stranded %s of %s", c.Role, c.Issue))
	}
	_, wakes := ofFloorRoles(state.WakesWaiting, wakeRole)
	for _, wake := range wakes {
		left = append(left, fmt.Sprintf("wake of %s of %s", wake.Role, wake.Issue))
	}
	if state.Paused != nil {
		_, stops := ofFloorRoles(state.Paused.WaitsOn, stopRole)
		for _, stop := range stops {
			left = append(left, fmt.Sprintf("pause stop of %s of %s", stop.Role, stop.Issue))
		}
	}
	var workers []string
	for key, issue := range state.Issues {
		for _, role := range deploymentRoleWorkers(issue) {
			workers = append(workers, fmt.Sprintf("worker %s of %s", role, key))
		}
	}
	slices.Sort(workers)
	return append(left, workers...)
}

func floorRole(role claim.Role) bool { return slices.Contains(floorRoles, role) }

func ofFloorRoles[T any](list []T, role func(T) claim.Role) (kept, left []T) {
	if !slices.ContainsFunc(list, func(entry T) bool { return !floorRole(role(entry)) }) {
		return list, nil
	}
	kept = make([]T, 0, len(list))
	for _, entry := range list {
		if floorRole(role(entry)) {
			kept = append(kept, entry)
		} else {
			left = append(left, entry)
		}
	}
	return kept, left
}

func strandedRole(c StrandedClaim) claim.Role { return c.Role }
func wakeRole(wake WakeWaiting) claim.Role    { return wake.Role }
func stopRole(stop PauseStopView) claim.Role  { return stop.Role }

func deploymentRoleWorkers(issue Issue) []claim.Role {
	var left []claim.Role
	for role := range issue.Workers {
		if !floorRole(role) {
			left = append(left, role)
		}
	}
	slices.Sort(left)
	return left
}

func withoutGateBasis(issue Issue) (Issue, bool) {
	onBasis := slices.ContainsFunc(issue.GatedSteps, func(step GatedStepView) bool { return step.Basis != nil })
	moved := issue.TreeRuns != nil || onBasis
	issue.TreeRuns = nil
	if onBasis {
		issue.GatedSteps = nil
	}
	return issue, moved
}

func withoutUnadmittedStepStatuses(issue Issue, restore int) (Issue, bool) {
	arrivals := arrivalsAt(issueKeyPath + "gatedSteps.*.status")
	unadmitted := func(step GatedStepView) bool {
		return step.Status != "" && arrivals.heldBack(string(step.Status), restore)
	}
	if !slices.ContainsFunc(issue.GatedSteps, unadmitted) {
		return issue, false
	}
	issue.GatedSteps = nil
	return issue, true
}

func withoutUnadmittedPhases(issue Issue, restore int) (Issue, bool) {
	issuePhases := arrivalsAt(issueKeyPath + "phase")
	heldFrom := arrivalsAt(issueKeyPath + "heldFrom")
	taskPhases := arrivalsAt(issueKeyPath + "architect.pendingTask.phase")
	moved := false
	if issue.Phase != "" && issuePhases.heldBack(string(issue.Phase), restore) {
		issue.Phase, moved = phaseStandIn(issue.Phase), true
	}
	if issue.HeldFrom != "" && heldFrom.heldBack(issue.HeldFrom, restore) {
		issue.HeldFrom, moved = "", true
	}
	issue, tasks := withEachClaimView(issue, func(view ClaimView) ClaimView {
		if task := view.PendingTask; task != nil && task.Phase != "" && taskPhases.heldBack(string(task.Phase), restore) {
			left := *task
			left.Phase = ""
			view.PendingTask = &left
		}
		return view
	})
	return issue, moved || tasks
}

func phaseStandIn(at phase.Phase) phase.Phase {
	if at == phase.Verifying {
		return phase.Merging
	}
	return phase.Admitted
}

func heldReasonStandIn(reason record.HeldReason) (record.HeldReason, bool) {
	switch reason {
	case record.HeldAwaitingChildren:
		return record.HeldChildrenFirst, true
	case record.HeldCloseWaits:
		return record.HeldAtWork, true
	case record.HeldRootMergeRead:
		return record.HeldTreeClosed, true
	}
	return "", false
}

func withoutGatedSteps(issue Issue) (Issue, bool) {
	moved := len(issue.GatedSteps) > 0
	issue.GatedSteps = nil
	return issue, moved
}

func withoutPhaseEntries(issue Issue) (Issue, bool) {
	moved := issue.PhaseEntry != 0 || issue.GivenEntry != 0
	issue.PhaseEntry, issue.GivenEntry = 0, 0
	return issue, moved
}

func withoutQuietTime(issue Issue) (Issue, bool) {
	moved := issue.TreeMovedAt != nil || issue.QuietHours != nil
	issue.TreeMovedAt, issue.QuietHours = nil, nil
	return issue, moved
}

func withoutMergeWait(issue Issue) (Issue, bool) {
	moved := issue.MergeWait != nil
	issue.MergeWait = nil
	return issue, moved
}

func withoutAssignments(issue Issue) (Issue, bool) {
	moved := len(issue.Assignments) > 0
	issue.Assignments = nil
	return issue, moved
}

func withoutEntryTimes(issue Issue) (Issue, bool) {
	moved := issue.EntryQueuedAt != nil || issue.EntryConfirmedAt != nil || len(issue.ArchitectStalls) > 0
	issue.EntryQueuedAt, issue.EntryConfirmedAt, issue.ArchitectStalls = nil, nil, nil
	return issue, moved
}

func withoutAssignmentPlans(issue Issue) (Issue, bool) {
	if !slices.ContainsFunc(issue.Assignments, func(row AssignmentView) bool { return row.Plan != "" }) {
		return issue, false
	}
	issue.Assignments = slices.Clone(issue.Assignments)
	for i := range issue.Assignments {
		issue.Assignments[i].Plan = ""
	}
	return issue, true
}

func withoutRepositoryCorrection(issue Issue) (Issue, bool) {
	moved := issue.RepoBefore != "" || issue.RepoCorrectedAt != nil ||
		issue.RepoChangePending != "" || issue.RepoChangeReason != ""
	issue.RepoBefore, issue.RepoCorrectedAt = "", nil
	issue.RepoChangePending, issue.RepoChangeReason = "", ""
	return issue, moved
}

func withoutCauseTimes(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.LastDeathAt, view.LastStartFailureAt = nil, nil
		return view
	})
}

func withoutRepositoryApps(state State) (State, bool) {
	moved := slices.ContainsFunc(state.Repositories.Live, func(entry LiveRepositoryView) bool { return entry.Apps != nil })
	state.Repositories.appsHidden = true
	return state, moved
}

func withoutRepositoriesLive(state State) (State, bool) {
	state.Repositories.narrowed = true
	return state, true
}

func withoutWaitingLine(issue Issue) (Issue, bool) {
	moved := issue.WaitingLine != nil
	issue.WaitingLine = nil
	return issue, moved
}

func withoutBackwardMoves(issue Issue) (Issue, bool) {
	if !issueCarriesBackwardMoves(issue) {
		return issue, false
	}
	workers := make(map[claim.Role]PhaseView, len(issue.Workers))
	for role, worker := range issue.Workers {
		worker.BackwardMoves = nil
		workers[role] = worker
	}
	issue.Workers = workers
	return issue, true
}

func issueCarriesBackwardMoves(issue Issue) bool {
	for _, worker := range issue.Workers {
		if len(worker.BackwardMoves) > 0 {
			return true
		}
	}
	return false
}

func recordsContract(c supervise.Claim) bool {
	return c.Locator != nil && c.Locator.Sandbox != nil && c.PluginContract != 0
}

func podContracts(claims []supervise.Claim, pod string) (lowest, highest int, recorded claim.Token) {
	for _, c := range claims {
		if !recordsContract(c) || c.Locator.Sandbox.PodUID != pod || c.PluginContract >= shapedAnswersContract {
			continue
		}
		if lowest == 0 || c.PluginContract < lowest {
			lowest, recorded = c.PluginContract, c.Token
		}
		if c.PluginContract > highest {
			highest = c.PluginContract
		}
	}
	return lowest, highest, recorded
}

func lowestPluginContract(claims []supervise.Claim) *int {
	lowest := 0
	for _, c := range claims {
		if !recordsContract(c) {
			continue
		}
		if lowest == 0 || c.PluginContract < lowest {
			lowest = c.PluginContract
		}
	}
	if lowest == 0 {
		return nil
	}
	return &lowest
}

func withEachClaimView(issue Issue, change func(ClaimView) ClaimView) (Issue, bool) {
	moved := false
	if issue.Architect != nil {
		if architect := change(*issue.Architect); architect != *issue.Architect {
			issue.Architect, moved = &architect, true
		}
	}
	var workers map[claim.Role]PhaseView
	for role, worker := range issue.Workers {
		changed := change(worker.Claim)
		if changed == worker.Claim {
			continue
		}
		if workers == nil {
			workers = maps.Clone(issue.Workers)
		}
		worker.Claim = changed
		workers[role] = worker
	}
	if workers != nil {
		issue.Workers, moved = workers, true
	}
	return issue, moved
}

func withoutUpdateRounds(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.UpdateRound, view.UpdateHead = "", ""
		return view
	})
}

func withoutMemory(issue Issue) (Issue, bool) {
	moved := issue.MemoryGroup != "" || issue.MemoryDrawMode != "" || issue.MemoryDrawnAt != nil
	issue.MemoryGroup, issue.MemoryDrawMode, issue.MemoryDrawnAt = "", "", nil
	return issue, moved
}

func withoutTrees(state State) (State, bool) {
	state.Admission.Trees, state.Admission.treesHidden = nil, true
	return state, true
}

func withoutHeld(state State) (State, bool) {
	state.Admission.Held, state.Admission.heldHidden = nil, true
	return state, true
}

func withoutTree(issue Issue) (Issue, bool) {
	moved := issue.Tree != ""
	issue.Tree = ""
	return issue, moved
}

func withoutWakesWaiting(state State) (State, bool) {
	state.WakesWaiting, state.wakesWaitingHidden = nil, true
	return state, true
}

func withoutClaimsToRefresh(state State) (State, bool) {
	state.ClaimsToRefresh, state.claimsToRefreshHidden = 0, true
	return state, true
}

func withoutUnadmittedStrandedStates(state State, restore int) (State, bool) {
	arrivals := arrivalsAt("strandedClaims.*.state")
	unadmitted := func(c StrandedClaim) bool { return arrivals.heldBack(c.State, restore) }
	if !slices.ContainsFunc(state.StrandedClaims, unadmitted) {
		return state, false
	}
	stranded := make([]StrandedClaim, 0, len(state.StrandedClaims))
	for _, c := range state.StrandedClaims {
		if !unadmitted(c) {
			stranded = append(stranded, c)
		}
	}
	state.StrandedClaims = stranded
	return state, true
}

func withoutUnadmittedWaitAnswer(issue Issue, restore int) (Issue, bool) {
	if issue.WaitingOn == nil || issue.WaitingOn.AnsweredBy == "" {
		return issue, false
	}
	if !arrivalsAt(issueKeyPath+"waitingOn.answeredBy").heldBack(string(issue.WaitingOn.AnsweredBy), restore) {
		return issue, false
	}
	wait := *issue.WaitingOn
	wait.AnsweredAt, wait.AnsweredBy = nil, ""
	issue.WaitingOn = &wait
	return issue, true
}

func withoutWaitingOnIssue(issue Issue, restore int) (Issue, bool) {
	line := issue.WaitingLine
	if line == nil || line.Kind == "" {
		return issue, false
	}
	if !arrivalsAt(issueKeyPath+"waitingLine.kind").heldBack(line.Kind, restore) {
		return issue, false
	}
	member := *line
	member.Kind = ""
	issue.WaitingLine = &member
	return issue, true
}

func withoutUnadmittedCapabilitySources(state State, restore int) (State, bool) {
	arrivals := arrivalsAt("capabilities.*.source")
	unadmitted := func(row CapabilityState) bool {
		return row.Source != "" && arrivals.heldBack(row.Source, restore)
	}
	if !slices.ContainsFunc(state.Capabilities, unadmitted) {
		return state, false
	}
	rows := make([]CapabilityState, len(state.Capabilities))
	for i, row := range state.Capabilities {
		if unadmitted(row) {
			row.Source = ""
		}
		rows[i] = row
	}
	state.Capabilities = rows
	return state, true
}

func withoutUnadmittedHoldReason(issue Issue, restore int) (Issue, bool) {
	if issue.HoldReason == "" || !arrivalsAt(issueKeyPath+"holdReason").heldBack(issue.HoldReason, restore) {
		return issue, false
	}
	issue.HoldReason = ""
	return issue, true
}

func withoutUnadmittedHeldWords(state State, restore int) (State, bool) {
	arrivals := arrivalsAt("admission.held.*.reason")
	unadmitted := func(row HeldIssue) bool { return arrivals.heldBack(string(row.Reason), restore) }
	if !slices.ContainsFunc(state.Admission.Held, unadmitted) {
		return state, false
	}
	held := make([]HeldIssue, len(state.Admission.Held))
	for i, row := range state.Admission.Held {
		if unadmitted(row) {
			if stands, named := heldReasonStandIn(row.Reason); named {
				row.Reason = stands
			} else {
				row = HeldIssue{Issue: row.Issue, Reason: record.HeldUnclassified}
			}
		}
		held[i] = row
	}
	state.Admission.Held = held
	return state, true
}

type fieldArrivals struct {
	field  int
	values map[string]int
}

func (f fieldArrivals) heldBack(value string, restore int) bool {
	arrival, declared := f.values[value]
	if !declared {
		arrival = DaemonAPIVersion()
	}
	return arrival > f.field && restore < arrival
}

func arrivalsAt(keyPath string) fieldArrivals {
	arrivals, declared := registry().arrivals[keyPath]
	if !declared {
		panic("api: a value strip reads `" + keyPath + "`, which no row of the state's EnumeratedFields declares")
	}
	return arrivals
}

func arrivalsOf(values []EnumeratedValue) fieldArrivals {
	arrivals := fieldArrivals{values: make(map[string]int, len(values))}
	for i, value := range values {
		arrivals.values[value.Value] = value.Since
		if i == 0 || value.Since < arrivals.field {
			arrivals.field = value.Since
		}
	}
	return arrivals
}

func withoutStallRecord(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.Step = nil
		return view
	})
}

func withoutContractMark(state State) (State, bool) {
	moved := state.Contract != nil
	state.Contract = nil
	return state, moved
}

func stripRecordFields(view ClaimView) ClaimView {
	view.ServingGeneration = 0
	view.UpdateReasons = ""
	view.ProviderErrorRun = 0
	view.PendingTask = nil
	view.Failure = nil
	view.PendingCause = ""
	return view
}

func withoutRecordFields(issue Issue) (Issue, bool) {
	moved := issue.HeldFrom != "" || issue.LingerUntil != nil || len(issue.Ancestry) > 0
	issue.HeldFrom = ""
	issue.LingerUntil = nil
	issue.Ancestry = nil
	issue, viewsMoved := withEachClaimView(issue, stripRecordFields)
	return issue, moved || viewsMoved
}

func lineFieldsCarried(view WaitingLineView) bool {
	return view != WaitingLineView{Place: view.Place, Length: view.Length}
}

func withoutWhyAndLineFields(issue Issue) (Issue, bool) {
	moved := issue.Why != nil
	issue.Why = nil
	if line := issue.WaitingLine; line != nil && lineFieldsCarried(*line) {
		issue.WaitingLine = &WaitingLineView{Place: line.Place, Length: line.Length}
		moved = true
	}
	return issue, moved
}

func withoutLowestPluginContract(state State) (State, bool) {
	moved := state.LowestPluginContract != nil
	state.LowestPluginContract = nil
	return state, moved
}

func withoutPause(state State) (State, bool) {
	moved := state.Paused != nil || state.LastPause != nil
	state.Paused, state.LastPause = nil, nil
	return state, moved
}

func withoutStateSeq(state State) (State, bool) {
	moved := state.Daemon.StateSeq != nil || state.Daemon.StateID != "" || state.Daemon.StateRun != ""
	state.Daemon.StateSeq, state.Daemon.StateID, state.Daemon.StateRun = nil, "", ""
	return state, moved
}

func withoutDispatchCredential(state State) (State, bool) {
	moved := state.DispatchCredential != nil
	state.DispatchCredential = nil
	return state, moved
}

func withoutIntakeGiveUps(state State) (State, bool) {
	state.IntakeGiveUps, state.intakeGiveUpsHidden = IntakeGiveUpsView{}, true
	return state, true
}

func withoutProjectRelease(state State) (State, bool) {
	moved := state.ProjectRelease != nil
	state.ProjectRelease = nil
	return state, moved
}

func withoutHeldPods(refusal PauseFailure) PauseFailure {
	refusal.HeldPods = nil
	return refusal
}

func withoutP0Start(state State) (State, bool) {
	moved := state.Admission.P0Holders != nil || state.Admission.P0Bound != nil
	state.Admission.P0Holders, state.Admission.P0Bound = nil, nil
	return state, moved
}

func withoutDeliveryRank(state State) (State, bool) {
	moved := state.Admission.Rank != nil
	state.Admission.Rank = nil
	return state, moved
}

func withLegacyRootRank(issue Issue) Issue {
	if line := issue.WaitingLine; line != nil && line.LegacyRootRank != "" {
		view := *line
		view.showRootRank = true
		issue.WaitingLine = &view
	}
	return issue
}

func withBelowFirstWaitingCount(state State) State {
	if slots := state.Admission.Slots; slots != nil && slots.BelowFirstWaiting == nil {
		reading := *slots
		reading.BelowFirstWaiting = &record.BelowFirstWaiting{}
		state.Admission.Slots = &reading
	}
	return state
}

func withoutResolvedPriority(issue Issue) (Issue, bool) {
	moved := issue.ResolvedPriority != nil || issue.PriorityFrom != ""
	issue.ResolvedPriority, issue.PriorityFrom = nil, ""
	return issue, moved
}

func withoutClaimLeft(issue Issue) (Issue, bool) {
	moved := issue.ClaimLeft != nil
	issue.ClaimLeft = nil
	return issue, moved
}

func withoutStartWaitsForPod(issue Issue) (Issue, bool) {
	moved := len(issue.StartWaitsForPod) > 0
	issue.startWaitsHidden = true
	return issue, moved
}

func withoutPullRequests(issue Issue) (Issue, bool) {
	moved := len(issue.PullRequests) > 0
	issue.PullRequests = nil
	if issue.CloseWait != nil && len(issue.CloseWait.PullRequests) > 0 {
		wait := *issue.CloseWait
		wait.PullRequests = nil
		issue.CloseWait, moved = &wait, true
	}
	return issue, moved
}

func withoutResumePauses(records ReleaseRecordsResponse) ReleaseRecordsResponse {
	if !slices.ContainsFunc(records.Resumes, func(resume ResumeRecord) bool { return resume.Pause != 0 }) {
		return records
	}
	resumes := make([]ResumeRecord, len(records.Resumes))
	for i, resume := range records.Resumes {
		resume.Pause = 0
		resumes[i] = resume
	}
	records.Resumes = resumes
	return records
}

func withoutRunningSteps(taken PlanRegisterResponse) PlanRegisterResponse {
	if !slices.ContainsFunc(taken.Plan.Tasks, func(task RegisteredTask) bool { return task.Running != nil }) {
		return taken
	}
	tasks := make([]RegisteredTask, len(taken.Plan.Tasks))
	for i, task := range taken.Plan.Tasks {
		task.Running = nil
		tasks[i] = task
	}
	taken.Plan.Tasks = tasks
	return taken
}

func withoutNeedsOrAdded(taken PlanRegisterResponse) PlanRegisterResponse {
	taken.Plan.Added = nil
	if !slices.ContainsFunc(taken.Plan.Tasks, func(task RegisteredTask) bool { return task.Needs != nil }) {
		return taken
	}
	tasks := make([]RegisteredTask, len(taken.Plan.Tasks))
	for i, task := range taken.Plan.Tasks {
		task.Needs = nil
		tasks[i] = task
	}
	taken.Plan.Tasks = tasks
	return taken
}

func withoutClaimRoundReport(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.UpdateState, view.Wake = "", nil
		return view
	})
}

func withoutLeakCheckCause(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.LeakCheckCause = ""
		return view
	})
}

func withoutCheckRole(issue Issue) (Issue, bool) {
	if issue.Check == nil {
		return issue, false
	}
	check := *issue.Check
	check.roleHidden = true
	issue.Check = &check
	return issue, true
}

const fixAttemptsStandIn = 0

const maxFixAttemptsStandIn = 3

func withFixAttempts(issue Issue) Issue {
	if issue.PullRequest != nil {
		pullRequest := *issue.PullRequest
		pullRequest.fixAttemptsShown = true
		issue.PullRequest = &pullRequest
	}
	return issue
}

func withMaxFixAttempts(state State) State {
	state.Settings.maxFixAttemptsShown = true
	return state
}

const roundsStandIn = 0

const reviewRoundCapStandIn = 3

func withRounds(issue Issue) Issue {
	if len(issue.Workers) > 0 {
		workers := make(map[claim.Role]PhaseView, len(issue.Workers))
		for role, worker := range issue.Workers {
			worker.roundsShown = true
			workers[role] = worker
		}
		issue.Workers = workers
	}
	if len(issue.Tasks) > 0 {
		tasks := slices.Clone(issue.Tasks)
		for place := range tasks {
			tasks[place].Counts.roundsShown = true
		}
		issue.Tasks = tasks
	}
	return issue
}

func withReviewRoundCap(state State) State {
	state.Settings.reviewRoundCapShown = true
	return state
}

func withoutStateMachineFields(issue Issue) (Issue, bool) {
	moved := len(issue.Workers) > 0
	if issue.PullRequest != nil {
		moved = moved || issue.PullRequest.MergeState != ""
		pullRequest := *issue.PullRequest
		pullRequest.MergeState = ""
		issue.PullRequest = &pullRequest
	}
	if issue.Architect != nil {
		if architect := stripTurnRecord(*issue.Architect); architect != *issue.Architect {
			issue.Architect, moved = &architect, true
		}
	}
	if len(issue.Workers) > 0 {
		workers := make(map[claim.Role]PhaseView, len(issue.Workers))
		for role, worker := range issue.Workers {
			worker.Claim = stripTurnRecord(worker.Claim)
			worker.passHidden = true
			workers[role] = worker
		}
		issue.Workers = workers
	}
	return issue, moved
}

func stripTurnRecord(view ClaimView) ClaimView {
	view.LastTurnStart, view.LastTurnEnd, view.LastReady = nil, nil, nil
	view.LastDeathCause, view.LastStartFailure = "", ""
	return view
}

const answerUnparsed AnswerID = "unparsed"

const AnswerObservedState AnswerID = "observed-state"

var answerWritten func(pattern string, id AnswerID)

func (s *server) writeAnswer(w http.ResponseWriter, r *http.Request, id AnswerID, status int, body any) {
	var claims []supervise.Claim
	if placedByPod(id, body) {
		claims = s.placingClaims(r)
	}
	s.writeAnswerFrom(w, r, id, status, body, claims)
}

func placedByPod(id AnswerID, body any) bool {
	switch id {
	case AnswerReleaseRecords, AnswerOwed:
		return true
	case AnswerRefusal:
		switch body.(type) {
		case PauseFailure, PlanRefusal:
			return true
		default:
			return false
		}
	case AnswerRegister:
		registration, isRegistration := body.(claim.RegisterResponse)
		return isRegistration && registration.Replaces != ""
	case AnswerRegisterController:
		registration, isRegistration := body.(ControllerRegisterResponse)
		return isRegistration && (registration.Replaces != "" || len(registration.WatchedWorkflows) > 0 || len(registration.RepositorySkills) > 0)
	case AnswerAgentAction:
		action, isAction := body.(AgentActionResponse)
		return isAction && (action.PhaseNotRestarted != "" || action.Claim != "" ||
			action.SuspendedBy == string(supervise.SuspendedByProjectRelease) ||
			action.SuspensionHeldBy == string(supervise.SuspendedByProjectRelease))
	case AnswerHandoffComplete:
		completed, isCompleted := body.(HandoffCompleteResponse)
		return isCompleted && completed.Notice != nil
	default:
		return false
	}
}

func (s *server) placingClaims(r *http.Request) []supervise.Claim {
	if s.supervisor == nil {
		return nil
	}
	pod, inPod := s.podOfUnstatedCaller(r)
	if !inPod {
		return nil
	}
	claims, err := s.claimsOfPod(r.Context(), pod)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the claims that place the caller of an answer")
		return nil
	}
	return claims
}

func (s *server) claimsOfPod(ctx context.Context, pod runtime.CallerPod) ([]supervise.Claim, error) {
	switch {
	case pod.Issue != "":
		return s.supervisor.IssueClaims(ctx, pod.Issue)
	case pod.Controller:
		c, found, err := s.supervisor.ReadClaim(ctx, claim.ControllerToken(s.project))
		if err != nil || !found {
			return nil, err
		}
		return []supervise.Claim{c}, nil
	}
	return nil, nil
}

func (s *server) writeAnswerFrom(w http.ResponseWriter, r *http.Request, id AnswerID, status int, body any, claims []supervise.Claim) {
	if answerWritten != nil {
		answerWritten(r.Pattern, id)
	}
	at := s.contractsFor(r, claims)
	shaped, took := shapeAnswer(id, body, at.restore, at.strip)
	s.recordShaping(r, id, at, took)
	encoded, err := json.Marshal(shaped)
	if err != nil {
		slog.Error("api: encode response", "error", err)
		http.Error(w, `{"error":"encode failed"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(append(encoded, '\n')); err != nil {
		slog.Debug("api: write response", "error", err)
	}
}

func (s *server) writeUnparsedAnswer(w http.ResponseWriter, r *http.Request, status int, body any) {
	s.writeAnswer(w, r, answerUnparsed, status, body)
}

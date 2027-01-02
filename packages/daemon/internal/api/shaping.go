package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	contract       int
}

func ownBody() placement {
	own := DaemonAPIVersion()
	return placement{restore: own, strip: own}
}

func (s *server) contractsFor(r *http.Request) placement {
	stated, ok := statedContract(r)
	if !ok {
		return ownBody()
	}
	if stated < ServingFloor {
		s.log.Warn("api: serving a caller below the lowest contract this daemon shapes an answer for",
			"pluginContract", stated, "servingFloor", ServingFloor, "caller", r.RemoteAddr)
	}
	if stated > DaemonAPIVersion() {
		s.log.Warn("api: serving a caller above this daemon's own contract",
			"pluginContract", stated, "daemonApiVersion", DaemonAPIVersion(), "caller", r.RemoteAddr)
	}
	return placement{restore: restoreContract(stated), strip: stripContract(stated), contract: stated}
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
		if strip < entryNumber(owedWorkIdContract) {
			owed.WorkID = ""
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
	case AnswerRefusal:
		switch refusal := body.(type) {
		case claim.Refusal, Failure:
			return body, took
		case PauseFailure:
			return refusal, took
		case PlanRefusal:
			if strip < OwnerPlanContract {
				return refusal.Failure, took
			}
			return refusal, took
		case GoalTasksRefusal:
			if strip < entryNumber(planMovesContract) {
				return claim.Refusal{Message: refusal.Error}, took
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
		if strip < entryNumber(planRegisterAttemptsContract) {
			taken.Plan.Attempts = nil
		}
		if strip < entryNumber(taskPlanRegistrationContract) {
			taken.Plan.Tasks = slices.Clone(taken.Plan.Tasks)
			for i := range taken.Plan.Tasks {
				task := &taken.Plan.Tasks[i]
				task.Role, task.Agent, task.Model = "", "", ""
			}
		}
		if strip < entryNumber(explicitPlanMergesContract) {
			taken = withoutExplicitPlanMerges(taken)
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
		if strip < entryNumber(watchedWorkflowsContract) || strip >= entryNumber(daemonSlackAndWatchedWorkflowsGoneContract) {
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
		if strip < entryNumber(claimIdentitiesContract) {
			action.Claim = ""
		}
		if restore < entryNumber(claimWordsContract) && action.stored != "" {
			action.State = string(action.stored)
		}
		action.State = claimStateAt(action.State, restore)
		return action, took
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

func (s *server) recordShaping(r *http.Request, id AnswerID, at placement, took tookOff) {
	if id != AnswerState {
		return
	}
	for place, narrowing := range stateNarrowings() {
		if !took.band(place) {
			continue
		}
		for _, left := range took.left[place] {
			s.log.Info(leftAClaimOut, "caller", r.RemoteAddr,
				"pluginContract", at.contract, "claim", left)
		}
		s.log.Info(narrowedTheState, "caller", r.RemoteAddr,
			"pluginContract", at.contract, "daemonApiVersion", DaemonAPIVersion(),
			"dropped", narrowing.dropped)
	}
	for place, row := range valueStrips() {
		if !took.value(place) {
			continue
		}
		s.log.Info(narrowedTheState, "caller", r.RemoteAddr,
			"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(),
			"follows", followsRestore, "dropped", row.dropped)
	}
}

const followsRestore = "the contract the caller states, raised to the serving floor where it is below it, which a value follows where a key follows the contract as stated"

const (
	droppedCapabilitySource = "the source of every capability row of a source this caller does not admit"
	droppedStepStatus       = "the gatedSteps of every issue a step of which reads a status this caller does not admit"
	droppedPhase            = "every phase this caller does not admit: an issue's phase served as the older phase that stands in for it (merging for verifying, else admitted), and its heldFrom and its claim views' pendingTask phase left off"
	droppedHoldReason       = "the holdReason of every issue held for a reason this caller does not admit"
	droppedHeldWord         = "the word of every row of admission.held whose word this caller does not admit, served as the older word that stands in for it with its heldBy, else as unclassified with no heldBy"
)

const shapedAnswersContract = 193

const dispatchCredentialContract = 275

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
	wakes, wakesLeft := ofFloorRoles(state.WakesWaiting, wakeRole)
	state.WakesWaiting = wakes
	moved := len(wakesLeft) > 0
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

func wakeRole(wake WakeWaiting) claim.Role   { return wake.Role }
func stopRole(stop PauseStopView) claim.Role { return stop.Role }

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
	}
	return "", false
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

func withoutRepositoriesLive(state State) (State, bool) {
	state.Repositories.narrowed = true
	return state, true
}

func recordsContract(c supervise.Claim) bool {
	return c.Locator != nil && c.Locator.Sandbox != nil && c.PluginContract != 0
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
	var claims map[claim.Token]IssueClaimView
	for token, entry := range issue.Claims {
		changed := change(entry.Claim)
		if changed == entry.Claim {
			continue
		}
		if claims == nil {
			claims = maps.Clone(issue.Claims)
		}
		entry.Claim = changed
		claims[token] = entry
	}
	if claims != nil {
		issue.Claims, moved = claims, true
	}
	return issue, moved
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

func withoutRankRevision(state State) (State, bool) {
	rank := state.Admission.Rank
	if rank == nil || rank.Revision == 0 {
		return state, false
	}
	cleared := *rank
	cleared.Revision = 0
	state.Admission.Rank = &cleared
	return state, true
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

func withoutExplicitPlanMerges(taken PlanRegisterResponse) PlanRegisterResponse {
	if taken.Plan.MergeMode == "" && !slices.ContainsFunc(taken.Plan.Tasks, func(task RegisteredTask) bool {
		return task.MergeOf != ""
	}) {
		return taken
	}
	legacy := taken.Plan.MergeMode == ""
	taken.Plan.MergeMode = ""
	tasks := make([]RegisteredTask, 0, len(taken.Plan.Tasks))
	projected := make(map[string]bool)
	for _, task := range taken.Plan.Tasks {
		if legacy && task.MergeOf != "" {
			projected[task.ID] = true
			continue
		}
		task.MergeOf = ""
		tasks = append(tasks, task)
	}
	taken.Plan.Tasks = tasks
	if taken.Plan.Added != nil && len(projected) != 0 {
		added := slices.DeleteFunc(slices.Clone(*taken.Plan.Added), func(id string) bool { return projected[id] })
		taken.Plan.Added = &added
	}
	return taken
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

const answerUnparsed AnswerID = "unparsed"

const AnswerObservedState AnswerID = "observed-state"

var answerWritten func(pattern string, id AnswerID)

func (s *server) writeAnswer(w http.ResponseWriter, r *http.Request, id AnswerID, status int, body any) {
	if answerWritten != nil {
		answerWritten(r.Pattern, id)
	}
	at := s.contractsFor(r)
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

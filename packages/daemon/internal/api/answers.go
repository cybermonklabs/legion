package api

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const ServingFloor = 193

func SupportedContracts() []int { return registry().supported }

var frozenContracts = []int{shapedAnswersContract, 199, repositoriesLiveContract, childRouteRemovedContract, cachesSourceContract, 217, OwnerPlanContract, assignmentPlanContract, intakeGiveUpsContract, 232, podHoldContract, priorityContract, causeTimesContract, dispatchCredentialContract}

type AnswerID string

const (
	AnswerState              AnswerID = "state"
	AnswerIssueRecord        AnswerID = "issue-record"
	AnswerHealth             AnswerID = "health"
	AnswerRegister           AnswerID = "register"
	AnswerRegisterController AnswerID = "register-controller"
	AnswerNoContent          AnswerID = "no-content"
	AnswerReleaseRecords     AnswerID = "release-records"
	AnswerGrant              AnswerID = "grant"
	AnswerHandoffComplete    AnswerID = "handoff-complete"
	AnswerEmptyObject        AnswerID = "empty-object"
	AnswerFreshSession       AnswerID = "fresh-session"
	AnswerCompact            AnswerID = "compact"
	AnswerTurnOutcome        AnswerID = "turn-outcome"
	AnswerWaveRelease        AnswerID = "wave-release"
	AnswerRefusal            AnswerID = "refusal"
	AnswerProjectPause       AnswerID = "project-pause"
	AnswerProjectResume      AnswerID = "project-resume"
	AnswerPlanRegister       AnswerID = "plan-register"
	AnswerIntakeReplay       AnswerID = "intake-replay"
	AnswerIntakeDiscard      AnswerID = "intake-discard"
)

type Answer struct {
	ID            AnswerID       `json:"id"`
	Routes        []string       `json:"routes"`
	Since         int            `json:"since"`
	NoBody        bool           `json:"noBody"`
	TypedSettings []TypedSetting `json:"typedSettings,omitempty"`
}

type TypedSetting struct {
	Key   string `json:"key"`
	Since int    `json:"since"`
	Until int    `json:"until,omitempty"`
}

func typedSettings() []TypedSetting { return registry().typedSettings }

var frozenTypedSettings = []TypedSetting{
	{Key: "worker_boot_timeout_seconds", Since: ServingFloor},
	{Key: "review_round_cap", Since: ServingFloor},
}

func Answers() []Answer { return registry().answers }

var frozenAnswers = []Answer{
	{ID: AnswerState, Routes: []string{"GET /legion/v1/state"}, Since: ServingFloor, TypedSettings: frozenTypedSettings},
	{ID: AnswerIssueRecord, Routes: []string{"GET /legion/v1/issues/{key}/record"}, Since: shapedAnswersContract},
	{ID: AnswerHealth, Routes: []string{"GET /healthz"}, Since: shapedAnswersContract},
	{ID: AnswerRegister, Routes: []string{"POST /legion/v1/claims/register"}, Since: ServingFloor},
	{ID: AnswerRegisterController, Routes: []string{"POST /legion/v1/claims/register"}, Since: ServingFloor},
	{ID: AnswerNoContent, Routes: []string{
		"POST /legion/v1/claims/ready",
		"POST /legion/v1/claims/ready-for-update",
		"POST /legion/v1/claims/exit",
		"POST /legion/v1/claims/activity",
	}, Since: ServingFloor, NoBody: true},
	{ID: AnswerReleaseRecords, Routes: []string{"POST /legion/v1/claims/release-records"}, Since: ServingFloor},
	{ID: AnswerGrant, Routes: []string{"POST /legion/v1/grants"}, Since: ServingFloor},
	{ID: AnswerHandoffComplete, Routes: []string{"POST /legion/v1/handoff/complete"}, Since: ServingFloor},
	{ID: AnswerEmptyObject, Routes: []string{
		"POST /legion/v1/issues/status",
		"POST /legion/v1/gates/register",
		"POST /legion/v1/tasks/stop",
		"POST /legion/v1/phase/backward",
		"POST /legion/v1/phase/retry",
		"POST /legion/v1/signoff",
		"POST /legion/v1/roots/close",
		"POST /legion/v1/children/rerun",
	}, Since: ServingFloor},
	{ID: AnswerFreshSession, Routes: []string{"POST /legion/v1/claims/fresh-session"}, Since: ServingFloor},
	{ID: AnswerCompact, Routes: []string{"POST /legion/v1/claims/compact"}, Since: ServingFloor},
	{ID: AnswerTurnOutcome, Routes: []string{"POST /legion/v1/claims/turn-outcome"}, Since: ServingFloor},
	{ID: AnswerWaveRelease, Routes: []string{"POST /legion/v1/waves/release"}, Since: ServingFloor},
	{ID: AnswerRefusal, Routes: []string{}, Since: ServingFloor},
	{ID: AnswerProjectPause, Routes: []string{"POST /legion/v1/project/pause"}, Since: ServingFloor},
	{ID: AnswerProjectResume, Routes: []string{"POST /legion/v1/project/resume"}, Since: ServingFloor},
	{ID: AnswerPlanRegister, Routes: []string{"POST /legion/v1/plans/register"}, Since: OwnerPlanContract},
	{ID: AnswerIntakeReplay, Routes: []string{"POST /legion/v1/intake/replay"}, Since: intakeGiveUpsContract},
	{ID: AnswerIntakeDiscard, Routes: []string{"POST /legion/v1/intake/discard"}, Since: intakeGiveUpsContract},
}

type EnumeratedField struct {
	Answer   AnswerID          `json:"answer"`
	KeyPath  string            `json:"keyPath"`
	Values   []EnumeratedValue `json:"values"`
	OpenFrom int               `json:"openFrom,omitempty"`
}

type EnumeratedValue struct {
	Value string `json:"value"`
	Since int    `json:"since"`
}

func EnumeratedFields() []EnumeratedField { return registry().enumeratedFields }

func enumeratedFields() []EnumeratedField {
	return append(withIssueRecordRows(stateEnumeratedFields),
		EnumeratedField{Answer: AnswerRegister, KeyPath: "role", Values: claimRoles},
		EnumeratedField{Answer: AnswerIntakeReplay, KeyPath: "replayed.*.outcome", Values: replayOutcomes})
}

func withIssueRecordRows(rows []EnumeratedField) []EnumeratedField {
	fields := slices.Clone(rows)
	for _, field := range rows {
		path, ofAnIssue := strings.CutPrefix(field.KeyPath, issueKeyPath)
		if field.Answer != AnswerState || !ofAnIssue {
			continue
		}
		fields = append(fields, EnumeratedField{Answer: AnswerIssueRecord, KeyPath: path, Values: field.Values})
	}
	return fields
}

const issueKeyPath = "issues.*."

var stateEnumeratedFields = []EnumeratedField{
	{Answer: AnswerState, KeyPath: "issues.*.phase", Values: phases},
	{Answer: AnswerState, KeyPath: "issues.*.architect.state", Values: claimViewStates},
	{Answer: AnswerState, KeyPath: "issues.*.workers.*.claim.state", Values: claimViewStates},
	{Answer: AnswerState, KeyPath: "issues.*.architect.updateState", Values: updateStates},
	{Answer: AnswerState, KeyPath: "issues.*.workers.*.claim.updateState", Values: updateStates},
	{Answer: AnswerState, KeyPath: "issues.*.pullRequest.state", Values: pullRequestStates},
	{Answer: AnswerState, KeyPath: "issues.*.pullRequest.mergeState", Values: mergeStates},
	{Answer: AnswerState, KeyPath: "issues.*.mergeWait.mergeState", Values: mergeWaitStates},
	{Answer: AnswerState, KeyPath: "issues.*.mergeWait.toldState", Values: mergeWaitStates},
	{Answer: AnswerState, KeyPath: "issues.*.gatedSteps.*.step", Values: designSteps},
	{Answer: AnswerState, KeyPath: "issues.*.gatedSteps.*.status", Values: gatedStepStatuses},
	{Answer: AnswerState, KeyPath: "issues.*.waitingOn.answeredBy", Values: waitAnswers},
	{Answer: AnswerState, KeyPath: "issues.*.memoryGroup", Values: memoryGroups},
	{Answer: AnswerState, KeyPath: "issues.*.memoryDrawMode", Values: memoryDrawModes},
	{Answer: AnswerState, KeyPath: "strandedClaims.*.role", Values: claimRoles},
	{Answer: AnswerState, KeyPath: "strandedClaims.*.state", Values: strandedStates},
	{Answer: AnswerState, KeyPath: "wakesWaiting.*.role", Values: wakeRoles},
	{Answer: AnswerState, KeyPath: "paused.waitsOn.*.role", Values: pauseStopRoles},
	{Answer: AnswerState, KeyPath: "controllerLocator.runtime", Values: controllerRuntimes},
	{Answer: AnswerState, KeyPath: "capabilities.*.status", Values: capabilityStatuses},
	{Answer: AnswerState, KeyPath: "capabilities.*.source", Values: capabilitySources},
	{Answer: AnswerState, KeyPath: "repositories.mapped.*.cache.state", Values: cacheStates},
	{Answer: AnswerState, KeyPath: "repositories.live.*.cache.state", Values: liveCacheStates},
	{Answer: AnswerState, KeyPath: "repositories.caches.*.state", Values: cacheStates},
	{Answer: AnswerState, KeyPath: "issues.*.heldFrom", Values: workflowPhases},
	{Answer: AnswerState, KeyPath: "issues.*.architect.failure.cause", Values: failureCauses},
	{Answer: AnswerState, KeyPath: "issues.*.workers.*.claim.failure.cause", Values: failureCauses},
	{Answer: AnswerState, KeyPath: "issues.*.architect.pendingCause", Values: failureCauses},
	{Answer: AnswerState, KeyPath: "issues.*.workers.*.claim.pendingCause", Values: failureCauses},
	{Answer: AnswerState, KeyPath: "issues.*.architect.pendingTask.phase", Values: workflowPhases},
	{Answer: AnswerState, KeyPath: "issues.*.workers.*.claim.pendingTask.phase", Values: workflowPhases},
	{Answer: AnswerState, KeyPath: "issues.*.waitingLine.part", Values: lineParts},
	{Answer: AnswerState, KeyPath: "issues.*.waitingLine.kind", Values: lineKinds},
	{Answer: AnswerState, KeyPath: "issues.*.why.state", Values: whyStates},
	{Answer: AnswerState, KeyPath: "issues.*.architectStalls.*", Values: valuesFrom(ServingFloor, record.ArchitectTookNothing, record.ArchitectClaimUnreachable, record.ArchitectSlowBeforeGate)},
	{Answer: AnswerState, KeyPath: "admission.held.*.reason", Values: heldReasons},
	{Answer: AnswerState, KeyPath: "issues.*.holdReason", Values: holdReasons},
	{Answer: AnswerState, KeyPath: "intakeGiveUps.newest.*.reason", Values: intakeGiveUpReasons},
}

func valuesFrom[V ~string](since int, values ...V) []EnumeratedValue {
	recorded := make([]EnumeratedValue, 0, len(values))
	for _, value := range values {
		recorded = append(recorded, EnumeratedValue{Value: string(value), Since: since})
	}
	slices.SortFunc(recorded, func(a, b EnumeratedValue) int { return strings.Compare(a.Value, b.Value) })
	return recorded
}

var waitAnswers = []EnumeratedValue{
	{Value: string(record.AnsweredByApproval), Since: ServingFloor},
	{Value: string(record.AnsweredByAsk), Since: ServingFloor},
	{Value: string(record.AnsweredByChanges), Since: ServingFloor},
	{Value: string(record.AnsweredByClosed), Since: ServingFloor},
	{Value: string(record.AnsweredByDecline), Since: ServingFloor},
	{Value: string(record.AnsweredByReply), Since: ServingFloor},
	{Value: string(record.AnsweredByRetraction), Since: ServingFloor},
	{Value: string(record.AnsweredByTurn), Since: ServingFloor},
	{Value: string(record.AnsweredByVersion), Since: ServingFloor},
}

var strandedStates = []EnumeratedValue{
	{Value: string(supervise.StateFailed), Since: ServingFloor},
	{Value: "retired", Since: ServingFloor},
	{Value: "suspended", Since: ServingFloor},
}

var phases = []EnumeratedValue{
	{Value: "accepting", Since: ServingFloor},
	{Value: "admitted", Since: ServingFloor},
	{Value: "awaiting_person", Since: ServingFloor},
	{Value: "done", Since: ServingFloor},
	{Value: "held", Since: ServingFloor},
	{Value: "implementing", Since: ServingFloor},
	{Value: "integrating", Since: ServingFloor},
	{Value: "merging", Since: ServingFloor},
	{Value: "planning", Since: ServingFloor},
	{Value: "retro", Since: ServingFloor},
	{Value: "reviewing", Since: ServingFloor},
	{Value: "testing", Since: ServingFloor},
	{Value: "unrecorded", Since: ServingFloor},
}

var workflowPhases = []EnumeratedValue{
	{Value: "accepting", Since: ServingFloor},
	{Value: "admitted", Since: ServingFloor},
	{Value: "awaiting_person", Since: ServingFloor},
	{Value: "done", Since: ServingFloor},
	{Value: "held", Since: ServingFloor},
	{Value: "implementing", Since: ServingFloor},
	{Value: "integrating", Since: ServingFloor},
	{Value: "merging", Since: ServingFloor},
	{Value: "planning", Since: ServingFloor},
	{Value: "retro", Since: ServingFloor},
	{Value: "reviewing", Since: ServingFloor},
	{Value: "testing", Since: ServingFloor},
}

var failureCauses = valuesFrom(ServingFloor,
	supervise.CauseLaunchRefused, supervise.CauseDied, supervise.CauseNeverRegistered,
	supervise.CauseStalePlugin, supervise.CausePromptRetiresExhausted, supervise.CauseProviderError,
	supervise.CauseUnrecorded)

var lineParts = valuesFrom(ServingFloor, "returned", "starting")
var whyStates = valuesFrom(ServingFloor, "claim_stopped", WhyWaiting, WhyBlocked, WhyUnlisted)

var lineKinds = []EnumeratedValue{
	{Value: "answered", Since: ServingFloor},
	{Value: "first_phase", Since: ServingFloor},
	{Value: "queued_root", Since: ServingFloor},
	{Value: "returning", Since: ServingFloor},
	{Value: "waiting_on_issue", Since: ServingFloor},
}

const heldChildrenBeforeRetro record.HeldReason = "children_before_retro"

var heldReasons = []EnumeratedValue{
	{Value: "accepted_ancestor", Since: ServingFloor},
	{Value: string(record.HeldAncestry), Since: ServingFloor},
	{Value: string(record.HeldAtWork), Since: ServingFloor},
	{Value: string(heldChildrenBeforeRetro), Since: OwnerPlanContract},
	{Value: string(record.HeldChildrenFirst), Since: ServingFloor},
	{Value: string(record.HeldDesignGate), Since: ServingFloor},
	{Value: string(record.HeldDispatchBlocker), Since: ServingFloor},
	{Value: string(record.HeldLabelOff), Since: ServingFloor},
	{Value: string(record.HeldRootAwaitingPerson), Since: ServingFloor},
	{Value: string(record.HeldTaskStopped), Since: OwnerPlanContract},
	{Value: string(record.HeldTreeClosed), Since: ServingFloor},
	{Value: string(record.HeldTreeParked), Since: ServingFloor},
	{Value: string(record.HeldUnclassified), Since: ServingFloor},
}

var holdReasons = []EnumeratedValue{
	{Value: string(record.HoldForChildren), Since: OwnerPlanContract},
	{Value: string(record.HoldEscalated), Since: ServingFloor},
	{Value: string(record.HoldTaskStopped), Since: OwnerPlanContract},
}

var claimViewStates = valuesFrom(ServingFloor,
	supervise.StateQueued, supervise.ClaimState("launch_uncertain"), supervise.StateLaunching,
	supervise.StateShimConnected, supervise.StateRegistered, supervise.StateReady,
	supervise.StateWorking, supervise.StateIdle, supervise.ClaimState("suspended"), supervise.StateFailed,
	supervise.ClaimState("retired"))

var floorRoles = []claim.Role{
	claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester,
	claim.RoleReviewer, claim.RoleMerger,
}

var claimRoles = valuesFrom(ServingFloor, floorRoles...)

var wakeRoles = valuesFrom(ServingFloor, floorRoles...)

var pauseStopRoles = valuesFrom(ServingFloor, floorRoles...)

var updateStates = valuesFrom(shapedAnswersContract,
	UpdateStateNone, UpdateStateOpen, UpdateStateAsked, UpdateStateAnswered)

var (
	pullRequestStateWords = []record.PullRequestState{record.PullRequestOpen, record.PullRequestMerged, record.PullRequestClosed}
	mergeStateWords       = []record.MergeState{
		record.MergeStateClean, record.MergeStateUnstable, record.MergeStateHasHooks,
		record.MergeStateBlocked, record.MergeStateDirty, record.MergeStateBehind, record.MergeStateDraft,
		record.MergeStateUnknown,
	}
)

var pullRequestStates = valuesFrom(ServingFloor, pullRequestStateWords...)

var mergeStates = valuesFrom(ServingFloor, mergeStateWords...)

var mergeWaitStates = valuesFrom(ServingFloor, mergeStateWords...)

var designSteps = valuesFrom(ServingFloor,
	record.DesignStep("decisions"), record.DesignStepCriteria, record.DesignStepSpec)
var gatedStepStatuses = []EnumeratedValue{
	{Value: string(GatedStepApproved), Since: ServingFloor},
	{Value: string(GatedStepChangesRequested), Since: ServingFloor},
	{Value: string(GatedStepUnregistered), Since: ServingFloor},
	{Value: string(GatedStepWaiting), Since: ServingFloor},
}

var memoryGroups = valuesFrom(ServingFloor, config.MemoryVariantMemory, config.MemoryVariantNone)
var memoryDrawModes = valuesFrom(ServingFloor, config.ExperimentOff, config.ExperimentOn, config.ExperimentRandom)

var controllerRuntimes = valuesFrom(ServingFloor, "tmux", "kubernetes")

var capabilityStatuses = valuesFrom(ServingFloor,
	capabilities.StatusPresent, capabilities.StatusUnchecked, capabilities.StatusWithheld,
	capabilities.StatusDecided, capabilities.StatusOpen)

var capabilitySources = []EnumeratedValue{
	{Value: string(capabilities.SourceBoot), Since: ServingFloor},
	{Value: string(capabilities.SourceCaches), Since: cachesSourceContract},
	{Value: string(capabilities.SourceConfiguration), Since: ServingFloor},
}

var cacheStates = valuesFrom(ServingFloor, "starting", "cloning", "ready", "failing", "refused")

var liveCacheStates = valuesFrom(repositoriesLiveContract, "starting", "cloning", "ready", "failing", "refused")

var intakeGiveUpReasons = valuesFrom(intakeGiveUpsContract,
	record.GiveUpBound, record.GiveUpDidNotEnd, record.GiveUpRetention, record.GiveUpUndecodable,
	record.GiveUpConsumerMovedPast)

var replayOutcomes = valuesFrom(intakeGiveUpsContract,
	intake.ReplayApplied, intake.ReplayAlreadyApplied, intake.ReplayNoFact, intake.ReplayFailed)

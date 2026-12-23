package api

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ServingFloor is the lowest plugin contract this daemon shapes an answer for. A caller below it,
// whether it states its contract or its pod records it, has the keys removed since the floor
// written back as at the floor (restoreContract) and keeps every strip the daemon applies below
// the floor today (stripContract keeps its own number), so no key a strip takes from it today
// comes back, and it is served less than a caller at the floor; the daemon logs a line for it. A
// caller that states no contract is placed by the claims of its pod on the state, on the record
// and on every answer placedByPod names. On every other answer, and on every answer when it asks
// from no pod, it is served this daemon's own shape (contractsFor, writeAnswer).
//
// 46 is the reading this change records: no claim holding a process recorded a contract below 46.
// The 50 claims at contracts 36 to 43 are all suspended, so they call nothing.
//
// The gate has three parts. A plugin built before dispatch://INFRA-1048 reads an answer with a
// strict schema and refuses the whole body for one key it does not know, which the added-key
// part serves down. dispatch://INFRA-1048 landed the reader that drops an unknown key instead,
// and the first release carrying that reader declares 49, so once `lowestPluginContract` on the
// state reports 49 or more, no live reader refuses a key it does not know. The added-key part
// may then be dropped, with the record entries that serve it; until then each later contract
// that adds a key outside `settings` writes a band for the contracts below it, because their
// records do not hold that key. The removed-key part stays for good: a reader still needs the
// key its own contract requires, whatever this daemon stopped writing.
// The third part is the value hold-back: the values a later contract added to an enumerated
// field are held back from a caller below that contract (EnumeratedFields, shaping.go's
// valueStrips, fieldArrivals.heldBack). It stays after
// `lowestPluginContract` reaches 49 too, because a reader refuses a value its enumeration does
// not admit, whatever its reading of keys.
const ServingFloor = 46

// SupportedContracts is every contract this daemon describes a shape for: each number version.go
// carries a numbered entry for, from ServingFloor up to LastNumberedContract (frozenContracts),
// and then each number from LastNumberedContract+1 up to DaemonAPIVersion(), one for each entry
// this build registers (contracts.go), and nothing else. A number in that range with no entry is
// in no list, and a caller at it takes the nearest recorded contract below it
// (recordedContractAtOrBelow). The list is the registry's own, which no caller writes to.
func SupportedContracts() []int { return registry().supported }

var frozenContracts = []int{46, 48, 49, 51, 52, 53, 54, 55, 56, 57, 58, 59, 62, 64, 68, 73, 75, 85, 86, 87, 94, 98, 104, 111, 123, 132, 133, 137, 141, 144, 146, 151, 152, 160, 168, 178, 188, 189, shapedAnswersContract, 199, repositoriesLiveContract, childRouteRemovedContract, cachesSourceContract, 217, OwnerPlanContract, assignmentPlanContract, intakeGiveUpsContract, 232, podHoldContract, priorityContract, causeTimesContract, dispatchCredentialContract}

// AnswerID names one answer a plugin parses. It is stable: every write of this package goes
// through `shapeAnswer(id, …)`, so the id outlives the route that happens to carry the answer
// today.
type AnswerID string

// The answers a plugin parses, one id per response schema.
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

// Answer is one response schema a plugin parses, with every route that answers it and the
// contract that answer arrived at.
type Answer struct {
	ID            AnswerID       `json:"id"`
	Routes        []string       `json:"routes"`
	Since         int            `json:"since"`
	NoBody        bool           `json:"noBody"`
	TypedSettings []TypedSetting `json:"typedSettings,omitempty"`
}

// TypedSetting is one top-level key of the state's settings block that a plugin's reader types,
// and the contracts whose reader types it: from Since to Until, both included, or from Since to
// this daemon's own contract where Until is 0.
type TypedSetting struct {
	Key   string `json:"key"`
	Since int    `json:"since"`
	Until int    `json:"until,omitempty"`
}

func typedSettings() []TypedSetting { return registry().typedSettings }

var frozenTypedSettings = []TypedSetting{
	{Key: "max_fix_attempts", Since: ServingFloor, Until: fixAttemptsContract - 1},
	{Key: "worker_boot_timeout_seconds", Since: ServingFloor},
	{Key: "review_round_cap", Since: stateMachineContract},
}

// Answers is one row per answer a plugin parses: the rows of the numbered entries
// (frozenAnswers) and then each entry's, in number order, with the routes an entry adds to an
// older answer and the state's row typing typedSettings (contracts.go). The operator's claim
// answers, the operator's pause and resume answers (`legion project pause|resume`), the
// operator's replay and discard of the intake's give-ups (`legion intake replay|discard`) and the
// controller's secret and credential answers are no rows: no plugin parses them.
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
	{ID: AnswerReleaseRecords, Routes: []string{"POST /legion/v1/claims/release-records"}, Since: 48},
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
	{ID: AnswerFreshSession, Routes: []string{"POST /legion/v1/claims/fresh-session"}, Since: 59},
	{ID: AnswerCompact, Routes: []string{"POST /legion/v1/claims/compact"}, Since: 59},
	{ID: AnswerTurnOutcome, Routes: []string{"POST /legion/v1/claims/turn-outcome"}, Since: stateMachineContract},
	{ID: AnswerWaveRelease, Routes: []string{"POST /legion/v1/waves/release"}, Since: ServingFloor},
	{ID: AnswerRefusal, Routes: []string{}, Since: ServingFloor},
	{ID: AnswerProjectPause, Routes: []string{"POST /legion/v1/project/pause"}, Since: pauseContract},
	{ID: AnswerProjectResume, Routes: []string{"POST /legion/v1/project/resume"}, Since: pauseContract},
	{ID: AnswerPlanRegister, Routes: []string{"POST /legion/v1/plans/register"}, Since: OwnerPlanContract},
	{ID: AnswerIntakeReplay, Routes: []string{"POST /legion/v1/intake/replay"}, Since: intakeGiveUpsContract},
	{ID: AnswerIntakeDiscard, Routes: []string{"POST /legion/v1/intake/discard"}, Since: intakeGiveUpsContract},
}

// EnumeratedField is one field of one answer that a plugin parses with a strict enumeration,
// which admits the values its own contract names and no other: at every contract, or below
// OpenFrom where the row has one.
type EnumeratedField struct {
	Answer   AnswerID          `json:"answer"`
	KeyPath  string            `json:"keyPath"`
	Values   []EnumeratedValue `json:"values"`
	OpenFrom int               `json:"openFrom,omitempty"`
}

// EnumeratedValue is one value of an enumerated field and the contract that value arrived at.
type EnumeratedValue struct {
	Value string `json:"value"`
	Since int    `json:"since"`
}

// EnumeratedFields is one row per field of an answer that a plugin reads with a strict
// enumeration, with each value and the contract it arrived at: the rows of the numbered entries
// (enumeratedFields) and then each entry's, in number order, with the values an entry adds to an
// older field and the end an entry puts to an older field's enumeration (contracts.go).
//
// It is here because a value a contract does not admit refuses that contract's reader as surely
// as a key it does not know: `packages/contracts/src/legion-api.ts` reads `answeredBy` as
// `z.enum(LEGION_WAIT_ANSWERS)`, and a zod enum refuses a value it does not name whether or not
// the field is optional, so a body carrying a ninth value is refused whole by a reader of the
// eight — the same refusal an added key gets from a reader before dispatch://INFRA-1048. So
// both halves of the shaping dispatch://INFRA-2694 put in place read the table: the serving-down takes from a caller's body each
// value that caller's reader does not admit (shaping.go's valueStrips; fieldArrivals.heldBack
// says which values and why), and the records carry the value domain of each field beside its
// key paths, so a value added with no serving-down fails the gate as an added key does
// (contract_shapes_test.go).
//
// A field no row declares is a field the records carry no domain for and the gate holds to
// nothing, so a strictly parsed field belongs here the day it arrives. What counts as one: a
// field of an answer of Answers that `packages/contracts/src/legion-api.ts` reads with a
// `z.enum`, at every key path it is reachable at. The whole-project body's `issues.*.…` and the
// record's bare `…` are two rows of one field, as the two `answeredBy` rows are. A field read
// with a `z.literal` is no row — `controllerLocator.external` and the discriminators of the three
// discriminated unions, `locator.runtime`, `waitingOn.kind` and a pause actor's `kind`
// (`paused.by`, `lastPause.by`, `lastPause.endedBy`) — because a literal admits the one value its
// own shape carries and a daemon that widened it would be changing the field's type rather than
// its domain. `issues.*.holdReason` is the one field whose type did change so: every reader below
// OwnerPlanContract reads it with `z.literal("escalated")`, which admits that one value as an
// enumeration of one would, and the reader of that contract reads it with a `z.enum` of three. So
// it is a row: `escalated` is recorded at the floor, which is the one value every record below
// that contract admits, and the two words that contract added are recorded at it (holdReasons).
//
// A field whose reader comes to take any word of a grammar, rather than the words of a list, is
// no enumeration from the contract that makes it so: that contract's entry opens the field's row
// (EnumeratedField.OpenFrom). Its values stay what the readers below that contract admit. The
// four rows of a claim's role are such fields: `strandedClaims.*.role`, the registration's
// `role`, `wakesWaiting.*.role` and `paused.waitsOn.*.role` are Legion's six below
// deploymentRolesContract's entry and any role of the role grammar from it (claimRoles).
//
// Each value's arrival is the later of two readings, and each row says which of them decided
// it: the contract the value first appears in the plugin's own list at, and the contract the
// field itself arrived at, since a field that arrives at 55 can carry no value older than 55.
// So the earliest arrival of a list is its field's own, which is where the serving-down reads
// the field's arrival (shaping.go's arrivalsOf; fieldArrivals.heldBack says what for).
// The first reading is measured rather than guessed: `legion-api.ts` and `legion-roles.ts` were
// read at the commit that declared each contract of SupportedContracts, and the members of
// every `z.enum` diffed. The lists below that ever grew are `answeredBy`, which gained
// `declined` at 68, `strandedClaims[].state`, which gained `retired` at 56,
// `waitingLine.kind`, which gained `waiting_on_issue` at 132, `capabilities.*.source`, which
// gained `caches` at dispatch://INFRA-4036's contract (cachesSourceContract), `holdReason`, which
// gained `task-stopped` and `children` at OwnerPlanContract, and `admission.held.*.reason`, which
// gained `children_before_retro` and `task_stopped` there, so every other list is recorded whole
// at its own field's arrival. An entry writes each value it adds to an older field in its own
// file (contracts.go's enumeratedValues): the gate-basis entry adds `awaiting_children` to a held
// row's `reason` and to an issue's `phase`, `heldFrom` and `pendingTask.phase`, and
// `open_on_basis` and `pending_on_basis` to `gatedSteps[].status`, and deploymentRolesContract's
// entry adds `step` to an issue's `phase`, `heldFrom` and a held task's `phase`. (`suspendedBy`
// gained `released` at 48 and is no row here: the operator claim answers carry it and no plugin
// parses them.)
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
	{Answer: AnswerState, KeyPath: "issues.*.architectStalls.*", Values: valuesFrom(entryTimesContract, record.ArchitectTookNothing, record.ArchitectClaimUnreachable, record.ArchitectSlowBeforeGate)},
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
	{Value: string(record.AnsweredByDecline), Since: 68},
	{Value: string(record.AnsweredByReply), Since: ServingFloor},
	{Value: string(record.AnsweredByRetraction), Since: ServingFloor},
	{Value: string(record.AnsweredByTurn), Since: ServingFloor},
	{Value: string(record.AnsweredByVersion), Since: ServingFloor},
}

var strandedStates = []EnumeratedValue{
	{Value: string(supervise.StateFailed), Since: ServingFloor},
	{Value: string(supervise.StateRetired), Since: retiredStrandedContract},
	{Value: string(supervise.StateSuspended), Since: ServingFloor},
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
	{Value: "accepting", Since: recordFieldsContract},
	{Value: "admitted", Since: recordFieldsContract},
	{Value: "awaiting_person", Since: recordFieldsContract},
	{Value: "done", Since: recordFieldsContract},
	{Value: "held", Since: recordFieldsContract},
	{Value: "implementing", Since: recordFieldsContract},
	{Value: "integrating", Since: recordFieldsContract},
	{Value: "merging", Since: recordFieldsContract},
	{Value: "planning", Since: recordFieldsContract},
	{Value: "retro", Since: recordFieldsContract},
	{Value: "reviewing", Since: recordFieldsContract},
	{Value: "testing", Since: recordFieldsContract},
}

var failureCauses = valuesFrom(recordFieldsContract,
	supervise.CauseLaunchRefused, supervise.CauseDied, supervise.CauseNeverRegistered,
	supervise.CauseStalePlugin, supervise.CausePromptRetiresExhausted, supervise.CauseProviderError,
	supervise.CauseUnrecorded)

var lineParts = valuesFrom(whyAndLineFieldsContract, "returned", "starting")
var whyStates = valuesFrom(whyAndLineFieldsContract, WhyClaimStopped, WhyWaiting, WhyBlocked, WhyUnlisted)

var lineKinds = []EnumeratedValue{
	{Value: "answered", Since: whyAndLineFieldsContract},
	{Value: "first_phase", Since: whyAndLineFieldsContract},
	{Value: "queued_root", Since: whyAndLineFieldsContract},
	{Value: "returning", Since: whyAndLineFieldsContract},
	{Value: "waiting_on_issue", Since: waitingOnIssueContract},
}

var heldReasons = []EnumeratedValue{
	{Value: "accepted_ancestor", Since: heldContract},
	{Value: string(record.HeldAncestry), Since: heldContract},
	{Value: string(record.HeldAtWork), Since: heldContract},
	{Value: string(record.HeldChildrenBeforeRetro), Since: OwnerPlanContract},
	{Value: string(record.HeldChildrenFirst), Since: heldContract},
	{Value: string(record.HeldDesignGate), Since: heldContract},
	{Value: string(record.HeldDispatchBlocker), Since: heldContract},
	{Value: string(record.HeldLabelOff), Since: heldContract},
	{Value: string(record.HeldRootAwaitingPerson), Since: heldContract},
	{Value: string(record.HeldTaskStopped), Since: OwnerPlanContract},
	{Value: string(record.HeldTreeClosed), Since: heldContract},
	{Value: string(record.HeldTreeParked), Since: heldContract},
	{Value: string(record.HeldUnclassified), Since: heldContract},
}

var holdReasons = []EnumeratedValue{
	{Value: string(record.HoldForChildren), Since: OwnerPlanContract},
	{Value: string(record.HoldEscalated), Since: ServingFloor},
	{Value: string(record.HoldTaskStopped), Since: OwnerPlanContract},
}

var claimViewStates = valuesFrom(ServingFloor,
	supervise.StateQueued, supervise.StateLaunchUncertain, supervise.StateLaunching,
	supervise.StateShimConnected, supervise.StateRegistered, supervise.StateReady,
	supervise.StateWorking, supervise.StateIdle, supervise.StateSuspended, supervise.StateFailed,
	supervise.StateRetired)

var floorRoles = []claim.Role{
	claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester,
	claim.RoleReviewer, claim.RoleMerger,
}

var claimRoles = valuesFrom(ServingFloor, floorRoles...)

var wakeRoles = valuesFrom(wakesWaitingContract, floorRoles...)

var pauseStopRoles = valuesFrom(pauseContract, floorRoles...)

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

var mergeStates = valuesFrom(stateMachineContract, mergeStateWords...)

var mergeWaitStates = valuesFrom(mergeWaitContract, mergeStateWords...)

var designSteps = valuesFrom(gatedStepsContract,
	record.DesignStep("decisions"), record.DesignStepCriteria, record.DesignStepSpec)
var gatedStepStatuses = []EnumeratedValue{
	{Value: string(GatedStepApproved), Since: gatedStepsContract},
	{Value: string(GatedStepChangesRequested), Since: gatedStepsContract},
	{Value: string(GatedStepUnregistered), Since: gatedStepsContract},
	{Value: string(GatedStepWaiting), Since: gatedStepsContract},
}

var memoryGroups = valuesFrom(memoryContract, config.MemoryVariantMemory, config.MemoryVariantNone)
var memoryDrawModes = valuesFrom(memoryContract, config.ExperimentOff, config.ExperimentOn, config.ExperimentRandom)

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

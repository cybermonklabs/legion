package record

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

// GatedStepsPublish is the design-gate steps the deployment gates, written onto the Dispatch
// project row so a person reading Dispatch sees what holds a tree's work without reading the
// deployment's configuration. Project is the Dispatch project key, and Steps the configured list
// in the order the deployment gates it, empty for a deployment that gates nothing.
//
// The row belongs to no issue: its issue column holds Project itself, the bare key, which the
// generated project column used by the readers also holds. The daemon publishes at every boot and
// keeps no record of what it last published, so the route is what decides whether anything
// changed; a boot whose list matches the stored one writes no row there and appends no event.
type GatedStepsPublish struct {
	Project string       `json:"project"`
	Steps   []DesignStep `json:"steps"`
}

func (GatedStepsPublish) OutboxKind() OutboxKind { return OutboxKindGatedStepsPublish }

// ProjectControllerPublish queues a read of the current registration, not a copy of the session.
// The row's issue column is the Dispatch project this publication updates.
type ProjectControllerPublish struct{}

func (ProjectControllerPublish) OutboxKind() OutboxKind { return OutboxKindProjectControllerPublish }

// DesignGatesPublish is the document each of an issue's design-gate steps records, written onto
// the issue's Dispatch row (PUT /api/v1/issues/{key}/design-gates) so Dispatch's write advice and
// its CLI can name the document a step holds without reading the daemon's record. Issue is the
// issue key, and Gates the steps it records a document for, empty for an issue whose gates record
// none, which is the set that clears what Dispatch holds. Open is the evaluated gate of the
// issue's tree (TreeGate.Open over its root's rows), which the merge bot reads as the gate's
// verdict, or nil when the root is not recorded or an older daemon queued the payload.
//
// The row belongs to its issue, unlike the gated_steps_publish beside it, so it waits on that
// issue's board lane among the issue's other Dispatch writes. The write replaces the issue's
// whole set and tells nobody, so a set Dispatch already holds costs an issue nothing.
type DesignGatesPublish struct {
	Issue string               `json:"issue"`
	Gates []DesignGateDocument `json:"gates"`
	Open  *bool                `json:"open"`
}

// DesignGateDocument is one step of a publication, the document that step's gate recorded, and
// Holds, whether the issue's tree is gated on that step (GateDocuments: TreeSteps over the
// deployment's steps and the issue's own rows). Dispatch's advice reads Holds to name the gates a
// new version of an approved document closes: a criteria row a root registered beside a
// deployment that gates spec and not criteria holds that tree although the project's gated steps
// do not name criteria, and a row kept under `gates.design: off` holds nothing although the row is
// there.
// Holds is nil only in a payload an older daemon queued, which carried no such field; it is sent
// as null, which Dispatch reads as a row an older daemon published and answers by the project's
// gated steps, as it answered every row before this field.
type DesignGateDocument struct {
	Step       DesignStep `json:"step"`
	ArtifactID string     `json:"artifactId"`
	Holds      *bool      `json:"holds"`
}

func (DesignGatesPublish) OutboxKind() OutboxKind { return OutboxKindDesignGatesPublish }

// DesignNewsReconcile is the reconcile of one tree's news of its approved design: the row's issue
// column is the tree's root, which is the whole of what it carries. Its executor (the daemon's
// designChanges) reads what the tree owes (OwedNews) when it runs, never what it owed when the row
// was queued, so one unrun row stands for every reason to run one, and a write that would queue a
// second beside it queues nothing (QueueDesignNews). A row already running is not that row: it
// may have read the record before the write that would queue one, so such a write queues another.
type DesignNewsReconcile struct{}

func (DesignNewsReconcile) OutboxKind() OutboxKind { return OutboxKindDesignChanges }

// RoleHoldersPublish writes the session of each claim of Issue that holds a Legion role
// (supervise.HoldsRole) onto the issue's Dispatch row by session (PUT
// /api/v2/issues/{key}/role-holder-session-set, dispatch.HTTPClient.PutRoleHolders), which
// Dispatch reads to take the role of a result from the session that wrote it. The payload
// names the issue alone: the executor reads the set from the claims when the row runs
// (publishRoleHolders), so a row queued before a claim ended sends the set without it, and two
// events of one issue never publish a stale set.
//
// The row waits on its issue's board lane among the issue's other Dispatch writes. The write
// replaces the issue's whole set and tells nobody, so a set Dispatch already holds costs nothing.
type RoleHoldersPublish struct {
	Issue string `json:"issue"`
}

func (RoleHoldersPublish) OutboxKind() OutboxKind { return OutboxKindRoleHoldersPublish }

// StateChange is a state_change row's payload: what one write moved of what Dispatch observes of
// one issue, one row for each issue the write moved (stateevent.Change, which documents its
// fields). Its shape and its checks are package stateevent's, which the claim writes of
// internal/store build too, so every state row has one shape. It is a type of its own over that
// shape, not an alias, only because an outbox payload carries its kind as a method
// (OutboxPayload), and a method cannot be declared on another package's type; StateChange(change)
// and stateevent.Change(value) convert between the two.
type StateChange stateevent.Change

func (StateChange) OutboxKind() OutboxKind { return OutboxKindStateChange }

// StateField names one field of an issue that a state change can move (stateevent.Field).
type StateField = stateevent.Field

// The six fields Dispatch observes of an issue, named as the state route serves them, and the
// design gate's answer at one step, which the lane carries beside them (stateevent.FieldDesignGate).
const (
	StateFieldPhase      = stateevent.FieldPhase
	StateFieldTree       = stateevent.FieldTree
	StateFieldSlot       = stateevent.FieldSlot
	StateFieldWaitingOn  = stateevent.FieldWaitingOn
	StateFieldClaim      = stateevent.FieldClaim
	StateFieldStepRole   = stateevent.FieldStepRole
	StateFieldDesignGate = stateevent.FieldDesignGate
)

// StateFieldChange is one field a write moved (stateevent.FieldChange).
type StateFieldChange = stateevent.FieldChange

// StateAdmission is a state_admission row's payload, the judged admission block
// (stateevent.Admission, including `p0Holders` and without `p0Bound`, which the state route adds
// separately). Its producer encodes AdmissionBlock, whose JSON is the route's own without
// `p0Bound` (QueueAdmissionBlock). It is a type of its own over that shape for the reason
// StateChange is.
type StateAdmission stateevent.Admission

func (StateAdmission) OutboxKind() OutboxKind { return OutboxKindStateAdmission }

// StateBoot is a state_boot row's payload, a daemon run's first state event (stateevent.Boot). It
// is a type of its own over that shape for the reason StateChange is.
type StateBoot stateevent.Boot

func (StateBoot) OutboxKind() OutboxKind { return OutboxKindStateBoot }

// StepRecord is one write of an issue's record of one step onto Dispatch (PUT
// /api/v1/issues/{key}/steps/{id}): the start of the step, its end, the report alone of a
// completion that landed after that end (workflow's reportEndedStep), or the answers a late count
// gave after that end (workflow's CountLateFinal). ID is the record's id, a
// uuid every write of one run of the step computes, and the row's issue column is the issue. Each
// other field is a field of the route's body under the same name, but the commits (StartCommit and
// EndCommit), which Dispatch takes on a route of their own.
//
// Dispatch writes each field once and keeps every field a write leaves out, so the writes of one
// run merge in any order and a write that runs again changes nothing. Every write carries the
// identity of the step (task, step, kind, role, type, agent and generation), the empty type of a
// retro or a merge and the place 0 of either included, and each field a write may not know yet is
// a pointer, nil for one the write leaves to another. The route takes a text field sent as "" as
// left out, so for a text field the pointer only says what the write knows; for a time and for
// ReturnedTo it is what tells "not known" apart from a value: a zero time would be a moment
// Dispatch keeps for good, and ReturnedTo 0 is a return to the retro, whose place is 0.
//
// SetModel and Answers are written by the end of a step, or by its late count where the end did
// not know them because the final totals of a launch were not kept yet (LateCount). SetModel is
// the model the step's role was set to. Answers is each model that answered the step's agent, with
// its calls. A nil Answers says the write does not know them, and a pointer to an empty list is a
// step with no call. A pointer to a nil list is refused where it is queued (validateOutboxPayload).
//
// Profile is written by the end of a step alone, as Model is: the role profile the launch of
// the step's agent ran (`legacy` or `rebuilt`), which that launch's claim_launches row names
// (workflow.StepAgent), so `dispatch steps` reads which roles a run's agent was started on. Nil
// where the end reads none, a launch of the release before the profile among them: the record
// names no profile then rather than a guess. The release before decodes a step_record row
// strictly, so a rollback takes this key off the queued rows (store migration
// 20261205230000_launch_profile's way back).
type StepRecord struct {
	ID         string        `json:"id"`
	Task       string        `json:"task"`
	Step       int           `json:"step"`
	Kind       string        `json:"kind"`
	Role       string        `json:"role"`
	Type       string        `json:"type"`
	Agent      string        `json:"agent"`
	Generation uint64        `json:"generation"`
	Session    *string       `json:"session,omitempty"`
	Model      *string       `json:"model,omitempty"`
	SetModel   *string       `json:"set_model,omitempty"`
	Answers    *[]ModelCalls `json:"answers,omitempty"`
	Profile    *string       `json:"profile,omitempty"`
	StartedAt  *time.Time    `json:"started_at,omitempty"`
	EndedAt    *time.Time    `json:"ended_at,omitempty"`
	Result     *string       `json:"result,omitempty"`
	ReturnedTo *int          `json:"returned_to,omitempty"`
	Report     *string       `json:"report,omitempty"`
	// StartCommit and EndCommit are the commits the run of the step started and ended at. Each is
	// nil where the write does not name it. The release before decodes strictly, so the way back
	// of 20261208143936_step_commits takes the two off each queued record.
	StartCommit *string `json:"startCommit,omitempty"`
	EndCommit   *string `json:"endCommit,omitempty"`
	// PlanRating is the rating the retro gave the plan, with its reason: the one write that carries
	// it is the retro's rating, which Dispatch takes on the record's rating route
	// (dispatch.HTTPClient.PutStep), and every other write leaves it out. It is embedded, so its two
	// members are members of the payload itself, written together and left out together when it is
	// nil (validateOutboxPayload holds a stored row to that).
	*PlanRating
	// StepExperiment is the experiment a draw put the record's issue in and the variant it drew
	// there, nil for an issue that no such draw names. Dispatch takes it on the record's experiment
	// route, after the write of the record itself (dispatch.HTTPClient.PutStepExperiment). It is
	// embedded, as PlanRating is, so its two members are members of the payload, written together
	// and left out together (validateOutboxPayload holds a stored row to that).
	*StepExperiment
	// StepPullRequest is set on the end write only. A run can change pull requests while it is
	// open, and Dispatch keeps the first pair it receives. When GitHub merges before a merger
	// starts, the merge's end uses the same pull request row as its end commit.
	// The previous release decodes queued rows strictly. The rollback for migration
	// 20261221215139_step_pull_request removes both keys.
	*StepPullRequest
}

// PlanRating is a retro's rating of the plan its issue ran: Rating, on the scale
// github.com/sjawhar/envoy/steprecord holds (RatingLeast, the plan cost the work, to RatingMost,
// the plan fit the work), and Reason, why. The two are one value, so a step record carries a
// rating with its reason or no rating. It mirrors dispatch.PlanRating, which the publication
// converts it to (publishStepRecord), because the dispatch package imports no record of the daemon's;
// internal/daemon's TestAStepRecordReachesDispatchWithEveryField holds the two to the same fields.
type PlanRating struct {
	Rating int    `json:"rating"`
	Reason string `json:"rating_reason"`
}

// ModelCalls is one model that answered a step's agent and the calls it answered. It mirrors
// dispatch.ModelCalls, which the publication converts it to (stepWriteOf), because the dispatch
// package imports no record of the daemon's.
type ModelCalls struct {
	Model string `json:"model"`
	Calls uint64 `json:"calls"`
}

// StepExperiment is the experiment a draw put an issue in and the variant it drew there. The two
// are one value, so a step record names both or neither. It mirrors dispatch.StepExperiment, which
// the publication converts it to (publishStepExperiment), as PlanRating mirrors
// dispatch.PlanRating; internal/daemon's TestAStepRecordReachesDispatchWithEveryField holds the two
// to the same fields.
type StepExperiment struct {
	Experiment string `json:"experiment"`
	Variant    string `json:"variant"`
}

// StepPullRequest is the pull request a step's run worked on: its repository, owner/name, and its
// number. The two are one value, so a step record names both or neither. The repository is sent as
// the run names it, and Dispatch keeps it as written, so a reader compares it without case, as
// GitHub names a repository.
type StepPullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"pull_request"`
}

func (StepRecord) OutboxKind() OutboxKind { return OutboxKindStepRecord }

// PlanRecord is the plan one run of an issue carries out, written onto Dispatch (PUT
// /api/v1/issues/{key}/plans/{id}) when the run's work starts and again at each later version of
// the owner's plan that Legion takes (workflow's planNode). ID is the plan's id, a uuid of the
// issue and its run, one for each run, and the row's issue column is the issue. Each other field
// is a field of the route's body under the same name: the run (record.Issue.Generation), where the
// plan came from (default, the steps Legion runs when the owner gave none, or owner), the owner's
// document with its version, which a plan of the source default leaves out, and each task with its
// steps in order. The source, the document, the version and the tasks are one fact, so each write
// carries all four: a write whose version is above the version Dispatch holds replaces all four,
// and a write at or below it changes nothing, a version left out (the source default) counting as
// 0. So a write that arrives late or twice does no harm.
type PlanRecord struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Source     string `json:"source"`
	// PlanDocument is embedded, so its two members are members of the payload itself, written
	// together and left out together when it is nil.
	*PlanDocument
	Tasks []PlanRecordTask `json:"tasks"`
}

// PlanDocument is the owner's document a plan of the source owner was taken from: the artifact and
// the version of it Legion took. The two are one value, so a plan names its document with its
// version or no document. It mirrors dispatch.PlanDocument, which the publication converts it to
// (publishPlanRecord), because the dispatch package imports no record of the daemon's.
type PlanDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

// PlanRecordTask is one task of a plan: its id, its steps in order, each a role or `role:key`, and
// the tasks it needs, each by its id (record.PlanTask.Needs, as register_plan resolved them), [] for
// a task that needs none. Needs is nil in a row the release before wrote, which carried no needs:
// the write then carries no member, and Dispatch reads the plan's needs as not recorded. The
// release before decodes strictly (DisallowUnknownFields), so the way back in docs/rollbacks/sections/rolling-back-the-release-that-records-each-tasks-needs.md,
// "Rolling back the release that records each task's needs", takes `needs` off each queued row
// before that release boots.
//
// Attesters are the steps of the plan whose attested inputs hold the task, each its task and its
// place (PlanAttesters, from the engine's own StoredPlan.AttestedInputs), [] for a task of a run
// that takes task attestations whose plan requires no attestation of it. It is nil for every task
// of a run that takes none, or has no stored plan, and in a row a release before wrote: the write
// then carries no member, and Dispatch reads the task's attesters as not recorded, which its check
// of a Legion pull request will refuse once it reads them. The way back in
// docs/rollbacks/sections/rolling-back-the-release-that-publishes-attestations.md takes
// `attesters` off each queued row before the release before boots.
//
// Each step is its own word (plan.Words), so the two steps of a join (`tester+reviewer`) are two
// words: a Dispatch of the release before the one that joins steps refuses a word with `+` (400
// PLAN_INPUT, which ends the row, so that run's plan would never reach it), and a Dispatch of that
// release takes either form, so neither the daemon nor Dispatch need deploy first. A later release
// writes the joined word (plan.Written) once every Dispatch it writes to takes it.
type PlanRecordTask struct {
	ID             string          `json:"id"`
	BlockID        string          `json:"block_id,omitempty"`
	Steps          []string        `json:"steps"`
	Needs          *[]string       `json:"needs,omitempty"`
	QualifiedNeeds []string        `json:"qualified_needs,omitempty"`
	Attesters      *[]PlanAttester `json:"attesters,omitempty"`
}

func QualifiedNeedRefs(qualified []TaskRef) []string {
	refs := make([]string, len(qualified))
	for i, need := range qualified {
		refs[i] = "dispatch://" + need.Issue + "/artifact/plan-md#b-" + need.Task
	}
	return refs
}

// PlanAttester is one step of a plan that attests a task's work: the attesting task and the place
// of the step in it, from 1. It mirrors dispatch.PlanAttester, which the publication converts it
// to (publishPlanRecord), because the dispatch package imports no record of the daemon's.
type PlanAttester struct {
	Task  string `json:"task"`
	Place int    `json:"place"`
}

func (PlanRecord) OutboxKind() OutboxKind { return OutboxKindPlanRecord }

// AttestationRecord is one write of an attestation of the issue onto Dispatch (PUT
// /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}): the verdict the step
// at Place of task Attester gave in the plan's Generation on the work of Task, as task_attestations
// holds it (Attestation), queued in the transaction of each write of that row (PutAttestation, and
// CarryPlan's copy of a run's attestations to its next generation). The row's issue column is the
// issue. TaskBlockID and AttesterBlockID scope the verdict to the registered plan blocks. Step
// names the run captured with the verdict; a legacy verdict of no identifiable run cannot be
// published. Entry and Attempt are that run's entry and join attempt,
// SourceHead the head of Task the step read, ReadHead the head it read it at, Verdict pass, fail or
// read, and Report the handoff its completion named, "" for none. Dispatch replaces the
// attestation's fact with a write whose attempt and entry are not below the ones it holds, as
// task_attestations does, and an equal pair replaces, so the outbox sends one attestation's rows in
// the order they were made (outboxInOrder). The release before holds the kind in no lane and
// leaves such a row alone, but it still writes task_attestations and queues no record of them, so
// a row left in place would send Dispatch a stale fact at the roll forward: the way back in
// docs/rollbacks/sections/rolling-back-the-release-that-publishes-attestations.md deletes each
// queued row of the kind.
type AttestationRecord struct {
	Generation      uint64 `json:"generation"`
	Task            string `json:"task"`
	Attester        string `json:"attester"`
	TaskBlockID     string `json:"task_block_id,omitempty"`
	AttesterBlockID string `json:"attester_block_id,omitempty"`
	Place           int    `json:"place"`
	Step            string `json:"step"`
	Entry           int64  `json:"entry"`
	Attempt         int    `json:"attempt"`
	SourceHead      string `json:"source_head"`
	ReadHead        string `json:"read_head"`
	Verdict         string `json:"verdict"`
	Report          string `json:"report,omitempty"`
}

func (AttestationRecord) OutboxKind() OutboxKind { return OutboxKindAttestationRecord }

// answersHold is nil where answers keep the rules Dispatch holds a step record's answers to, and
// else the first rule they break. Nil answers state nothing and keep every rule. A pointer to a nil
// list is refused: it is stored as null, which reads back as not known, so a step with no call
// states an empty list. That rule is the daemon's own. The rest are Dispatch's, through
// CheckAnswers. A fault CheckAnswers names that this daemon does not know is refused by its
// number.
func answersHold(answers *[]ModelCalls) error {
	if answers == nil {
		return nil
	}
	if *answers == nil {
		return fmt.Errorf("a step record's answers point to no list: a step with no call states an empty list")
	}
	fault, at := CheckAnswers(*answers)
	switch fault {
	case steprecord.AnswersHold:
		return nil
	case steprecord.AnswersTooMany:
		return fmt.Errorf("a step record's answers hold %d entries, more than the %d a step record holds", len(*answers), steprecord.AnswersMax)
	case steprecord.AnswerModelForm:
		return fmt.Errorf("a step record's answers entry %d names %q, which is not an agent's text Dispatch takes", at+1, (*answers)[at].Model)
	case steprecord.AnswerNoCall:
		return fmt.Errorf("a step record's answers entry %d (%s) has %d calls: a model that answered has 1 or more", at+1, (*answers)[at].Model, (*answers)[at].Calls)
	case steprecord.AnswerModelTwice:
		return fmt.Errorf("a step record's answers name %s twice: each model is listed once with all its calls", (*answers)[at].Model)
	default:
		return fmt.Errorf("a step record's answers break rule %d of a step record's answers, which this daemon does not know", fault)
	}
}

// CheckAnswers is the first rule of a step record's answers that answers break, and the index of
// the entry that breaks it (steprecord.CheckAnswers). Dispatch reads calls as int64. A count past
// its range wraps below 1, so it is refused, as Dispatch refuses it.
func CheckAnswers(answers []ModelCalls) (steprecord.AnswersFault, int) {
	return steprecord.CheckAnswers(answers, func(answer ModelCalls) (string, int64) { return answer.Model, int64(answer.Calls) })
}

// CloseRead reads Dispatch's states of the row's issue's checks (GET /api/v1/issues/{key}/results),
// its children (dispatch.Client.IssueChildren) and the approval of its Verification document, and
// carries them back as a fact the judge of the close reads. Generation is the generation the issue
// stood at when the row was queued. A waiting row can outlive that generation: the executor takes
// the generation from its last issue snapshot before the first Dispatch call, after any merge
// metadata completion, and keeps it throughout that read. No reader of this release uses the
// payload's Generation. The field stays because the outbox decodes a payload strictly and refuses
// an unknown field, so a row an older daemon queued must still decode, and an older daemon tags
// its read with it. One waiting row stands for an issue at a time.
type CloseRead struct {
	Generation uint64 `json:"generation"`
}

func (CloseRead) OutboxKind() OutboxKind { return OutboxKindCloseRead }

// CloseWaitPublish writes the row's issue's stored wait (Issue.CloseWait) onto its Dispatch document
// close-wait.md, rendered when the row runs, so one row standing stands for each change of the wait
// before it runs. Generation is the generation whose wait was stored.
type CloseWaitPublish struct {
	Generation uint64 `json:"generation"`
}

func (CloseWaitPublish) OutboxKind() OutboxKind { return OutboxKindCloseWaitPublish }

// MergeRead reads whether the work of the row's issue merged, for the request for new work that
// waits on it: the issue's record shows no positive merge (MergeHistoryPartial or MergeHistoryNone),
// so the door queued this read instead of a next change. Issue and Generation are the issue and
// the generation the request was taken at. Requester is who asked (RequesterPerson,
// claim.RoleController or claim.RoleArchitect), and Request the request's text. Person is the
// person who asked for a request of a person (Defect.Person), omitted where the door named none. A
// later request by a person writes its asker, its text and its person over the row's; the apply of
// the read's fact reads them from the row as it stands then. Progress is the read's saved stage,
// written by the executor alone. ToldAt is when the project's controller was last told that the
// read found nothing (MergeUnreadNotice), zero for never: written by the workflow alone, it keeps
// that notice to once a UTC day. One row stands for an issue at a time. A release before ToldAt and
// Person refuses a row that carries either (DisallowUnknownFields), and applies no read's answer,
// so the way back of migration 20261207090000_request_asker deletes every merge_read row.
type MergeRead struct {
	Issue      string            `json:"issue"`
	Generation uint64            `json:"generation"`
	Requester  claim.Role        `json:"requester"`
	Request    string            `json:"request"`
	Person     string            `json:"person,omitempty"`
	Progress   MergeReadProgress `json:"progress"`
	ToldAt     time.Time         `json:"toldAt,omitzero"`
}

func (MergeRead) OutboxKind() OutboxKind { return OutboxKindMergeRead }

// The stages of a merge read, in the order the census and the outbox's executor run them
// (MergeReadProgress.Stage). The empty stage is a read not started. The metadata stage is the
// executor's alone: the one read of the pull request of a merge the record already knows, where
// the record lacks its base or its final head.
const (
	MergeReadStageLinks      = "links"
	MergeReadStageResults    = "results"
	MergeReadStageBases      = "bases"
	MergeReadStageCandidates = "candidates"
	MergeReadStageMetadata   = "metadata"
)

// The states of a merge read beside the stage it stands at (MergeReadProgress.State). The empty
// state is a read still reading.
const (
	// MergeReadStateUnread is a search that completed and found no candidate that answers.
	MergeReadStateUnread = "unread"
	// MergeReadStateStopped is a stage whose third attempt failed: no automatic attempt follows.
	MergeReadStateStopped = "stopped"
)

// MergeReadMaxFailures is the failed attempts one stage of a merge read may count: after the third
// it stops (MergeReadStateStopped).
const MergeReadMaxFailures = 3

// MergeReadProgress is the saved stage of one merge read, which a later turn resumes from. Each
// field is optional and its zero value is a read not started. Stage is the stage the read stands
// at, State whether it reads, ended unread or stopped. Cursor is the next page, or the deferred
// redirect, of the current base's commits/{sha}/pulls listing, empty for its first page. Resolved
// is the repository Dispatch resolves the issue to, read at the links stage and kept so the results
// stage filters its bases and candidates by the links' own rule (linkOfIssue), and the issue's own
// repository where Dispatch names none, so a read past its links stage never holds it empty. Bases
// are the merge commits whose pull requests the read lists, and Candidates the pull requests it
// reads. Attempts counts every GET attempt reserved, retries and redirects included, and Failures
// the failed attempts of the current stage, with Cause the last failure's text and RetryAt the
// stage's next attempt after it. Reserved is an attempt reserved whose answer is not saved yet, and
// Uncertain counts such attempts a crash left. MetadataReads counts the pull-request reads of
// missing branch metadata of a known merge. Refreshes counts the doors' asks for one links read
// each, which only RefreshMergeRead raises and the executor's save never writes over
// (store.CheckpointMergeRead), and RefreshesRead how many of them the executor's links reads
// answered: a refresh asked while a links read runs is one more than that read answers, so it
// stays asked (RefreshAsked). No token or credential is kept here.
type MergeReadProgress struct {
	Stage         string               `json:"stage,omitempty"`
	State         string               `json:"state,omitempty"`
	Cursor        string               `json:"cursor,omitempty"`
	Resolved      string               `json:"resolved,omitempty"`
	Bases         []MergeReadBase      `json:"bases,omitempty"`
	Candidates    []MergeReadCandidate `json:"candidates,omitempty"`
	Attempts      int                  `json:"attempts,omitempty"`
	Failures      int                  `json:"failures,omitempty"`
	Cause         string               `json:"cause,omitempty"`
	RetryAt       time.Time            `json:"retryAt,omitzero"`
	Reserved      bool                 `json:"reserved,omitempty"`
	Uncertain     int                  `json:"uncertain,omitempty"`
	MetadataReads int                  `json:"metadataReads,omitempty"`
	Refreshes     int                  `json:"refreshes,omitempty"`
	RefreshesRead int                  `json:"refreshesRead,omitempty"`
}

// RefreshAsked says whether a door asked a links read that no links read has answered yet.
func (p MergeReadProgress) RefreshAsked() bool { return p.Refreshes > p.RefreshesRead }

// The sources of a merge read's base (MergeReadBase.Source): Dispatch's results read, or the
// issue's production check.
const (
	MergeReadSourceResults    = "results"
	MergeReadSourceProduction = "production"
)

// The sources of a merge read's candidate beside those two (MergeReadCandidate.Source): an
// external link of the issue, a clock a clear kept, and the issue's retained pull request row.
const (
	MergeReadSourceLink     = "link"
	MergeReadSourceCleared  = "cleared"
	MergeReadSourceRetained = "retained"
)

// MergeReadBase is one merge commit whose pull requests a merge read lists
// (GET /repos/{repo}/commits/{sha}/pulls): its repository, its commit, where it was found, and
// whether every page of its listing was read.
type MergeReadBase struct {
	Repo   string `json:"repo"`
	SHA    string `json:"sha"`
	Source string `json:"source"`
	Done   bool   `json:"done,omitempty"`
}

// MergeReadCandidate is one pull request a merge read reads (GET /repos/{repo}/pulls/{n}): its
// repository and number, where it was found, and its answer, nil until that read answered.
type MergeReadCandidate struct {
	Repo   string           `json:"repo"`
	Number int              `json:"number"`
	Source string           `json:"source"`
	Answer *MergeReadAnswer `json:"answer,omitempty"`
}

// MergeReadAnswer is what GitHub answered of one candidate: whether it merged, whether it may
// answer the read (Names: its branch or its body names the issue, and, where it merged, its base is
// no other issue's branch, which the daemon's merge read judges), and its final head, merge commit,
// base and merged_at where it merged.
type MergeReadAnswer struct {
	Merged   bool      `json:"merged"`
	Names    bool      `json:"names"`
	Head     string    `json:"head,omitempty"`
	SHA      string    `json:"sha,omitempty"`
	Base     string    `json:"base,omitempty"`
	MergedAt time.Time `json:"mergedAt,omitzero"`
}

// validMergeRead refuses a merge read no row may carry: one of another issue than the row's, of no
// generation, of an asker who cannot ask, of no request's text, or naming a person on a request
// the controller or an architect asked for, and a saved stage the executor could not resume
// (validMergeReadProgress).
func validMergeRead(issue string, value MergeRead) error {
	switch {
	case value.Issue == "" || value.Issue != issue:
		return fmt.Errorf("a merge read names its row's issue %s. It names %q", issue, value.Issue)
	case value.Generation == 0:
		return fmt.Errorf("a merge read names the generation its request was taken at")
	case !slices.Contains(mergeReadRequesters, value.Requester):
		return fmt.Errorf("a merge read's request was asked by a person, the controller or an architect, not %q", value.Requester)
	case strings.TrimSpace(value.Request) == "":
		return fmt.Errorf("a merge read carries the text of the request it waits on")
	case value.Person != "" && value.Requester != RequesterPerson:
		return fmt.Errorf("a merge read names the person who asked only for a request of a person, not one of %s", value.Requester)
	}
	return validMergeReadProgress(value.Progress)
}

// validMergeReadProgress refuses a saved stage of a merge read that names a stage, a state or a
// source the executor does not know, more failed attempts than a stage may count, a count below
// zero, or a base or a candidate that names no pull request it can read.
func validMergeReadProgress(progress MergeReadProgress) error {
	stages := []string{"", MergeReadStageLinks, MergeReadStageResults, MergeReadStageBases, MergeReadStageCandidates, MergeReadStageMetadata}
	switch {
	case !slices.Contains(stages, progress.Stage):
		return fmt.Errorf("a merge read stands at no stage it runs: %q", progress.Stage)
	case !slices.Contains([]string{"", MergeReadStateUnread, MergeReadStateStopped}, progress.State):
		return fmt.Errorf("a merge read is in no state it knows: %q", progress.State)
	case progress.Failures < 0 || progress.Failures > MergeReadMaxFailures:
		return fmt.Errorf("a merge read's stage counts %d failed attempts, not 0 to %d", progress.Failures, MergeReadMaxFailures)
	case progress.Attempts < 0 || progress.Uncertain < 0 || progress.MetadataReads < 0:
		return fmt.Errorf("a merge read counts no attempt below zero")
	}
	for _, base := range progress.Bases {
		if base.Repo == "" || base.SHA == "" || !slices.Contains([]string{MergeReadSourceResults, MergeReadSourceProduction}, base.Source) {
			return fmt.Errorf("a merge read's base names its repository, its merge commit and its source, results or production. It names %q, %q and %q",
				base.Repo, base.SHA, base.Source)
		}
	}
	sources := []string{MergeReadSourceLink, MergeReadSourceCleared, MergeReadSourceRetained, MergeReadSourceProduction, MergeReadSourceResults}
	for _, candidate := range progress.Candidates {
		if candidate.Repo == "" || candidate.Number <= 0 || !slices.Contains(sources, candidate.Source) {
			return fmt.Errorf("a merge read's candidate names its repository, a pull request number above 0 and a source it knows. It names %q, #%d and %q",
				candidate.Repo, candidate.Number, candidate.Source)
		}
	}
	return nil
}

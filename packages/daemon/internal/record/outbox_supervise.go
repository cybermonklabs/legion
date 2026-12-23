package record

import (
	"cmp"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// SuperviseOp identifies a worker-session operation: "start" starts, resumes, or retries the role's
// claim; "suspend" stops its process and keeps its session; "release" stops its process and keeps
// its session too, as one role stop of an idle pod's release, and is its own op rather than a
// second "suspend" because the open-issue invariant reads the op to say which act it is reading —
// a suspend stops a role of an issue the workflow is taking out, a release stops a role whose
// claim and session wait for its next wake; "step_stop" stops the process
// of the step a stopped task ran and keeps its session, as a suspend does and from the same source
// (the daemon), and is its own op for the same reason a release is: the stopped task's issue stays
// in the workflow, held, until a later version of its plan starts the task again (workflow's
// stopTask); "tree_close" is the tree's
// close — the request that ends the claim, the tree's root claim included; "issue_close" is a
// child issue's close as done, which ends the claim as a tree close does and keeps its session, so
// the issue's next run, should a person set it todo again, resumes each claim's session rather
// than starting fresh (supervise's RequestIssueClose); "retire_task" takes back the task the
// role's claim holds for a phase the workflow stopped under its worker (Phase, at the generation
// and no later than Entry), and stops nothing: the worker keeps its process, its turn and its
// session (workflow's StopForChildren, supervise.Machine.RetireStoppedTask); "retire_look" takes
// back the task of one look of the issue's production check (CheckLook, CheckOpenedAt) once that
// look has ended, and stops nothing either: the checking role keeps its process, its turn and its
// session, and Reported says the look ended with the role's report; "pause_stop" is a
// project pause's stop of one live role (store's Pause), which stops its process and keeps its
// session, phase and task as an idle release's stop does, and is its own op because it is bound to
// its pause (Pause below) and does nothing once that pause has ended.
// There is no plain stop: only a close ends a claim from the workflow, so the op states which.
type SuperviseOp string

// SuperviseRequest describes the session operation the outbox runner performs.
type SuperviseRequest struct {
	Op                   SuperviseOp    `json:"op"`
	Tree                 string         `json:"tree"`
	Role                 claim.Role     `json:"role"`
	Claim                claim.Token    `json:"claim,omitempty"`
	Task                 string         `json:"task,omitempty"`
	WaitID               string         `json:"waitId,omitempty"`
	PlanTask             string         `json:"planTask,omitempty"`
	Branch               string         `json:"branch,omitempty"`
	Kept                 *KeptDecisions `json:"kept,omitempty"`
	Awaiting             *Awaiting      `json:"awaiting,omitempty"`
	Generation           uint64         `json:"generation"`
	Phase                phase.Phase    `json:"phase,omitempty"`
	Entry                int64          `json:"entry,omitempty"`
	OwedEffect           int64          `json:"owedEffect,omitempty"`
	Obligation           *ObligationRef `json:"obligation,omitempty"`
	ObligationGeneration uint64         `json:"obligationGeneration,omitempty"`
	News                 bool           `json:"news,omitempty"`
	ResendEntry          bool           `json:"resendEntry,omitempty"`
	ResumeTask           bool           `json:"resumeTask,omitempty"`
	RoundNamed           bool           `json:"roundNamed,omitempty"`
	RuleResume           bool           `json:"ruleResume,omitempty"`
	ReleaseResume        bool           `json:"releaseResume,omitempty"`
	NeedsSlot            bool           `json:"needsSlot,omitempty"`
	Relaunch             bool           `json:"relaunch,omitempty"`
	Assignment           string         `json:"assignment,omitempty"`
	FreshSession         bool           `json:"freshSession,omitempty"`
	Readmission          *Readmission   `json:"readmission,omitempty"`
	Agent                plan.AgentID   `json:"agent,omitempty"`
	Linger               uint64         `json:"linger,omitempty"`
	Reason               string         `json:"reason,omitempty"`
	TurnStart            *time.Time     `json:"turnStart,omitempty"`
	CheckLook            int            `json:"checkLook,omitempty"`
	CheckOpenedAt        time.Time      `json:"checkOpenedAt,omitzero"`
	LookID               string         `json:"lookId,omitempty"`
	LookReissue          bool           `json:"lookReissue,omitempty"`
	Reported             bool           `json:"reported,omitempty"`
	RetroRun             uint64         `json:"retroRun,omitempty"`
	RetroWake            bool           `json:"retroWake,omitempty"`
	Pause                int64          `json:"pause,omitempty"`
	Issue                string         `json:"issue,omitempty"`
	WakeKind             string         `json:"wakeKind,omitempty"`
	StartAt              *StartAt       `json:"startAt,omitempty"`
	WakeDetail           string         `json:"wakeDetail,omitempty"`
	ExitWake             bool           `json:"exitWake,omitempty"`
	AfterSignOff         bool           `json:"afterSignOff,omitempty"`
	FirstMessage         bool           `json:"firstMessage,omitempty"`
}

func (r SuperviseRequest) validateObligation() error {
	if r.Obligation == nil {
		if r.ObligationGeneration != 0 {
			return fmt.Errorf("an obligation generation requires its original obligation")
		}
		return nil
	}
	if err := r.Obligation.validate(); err != nil {
		return err
	}
	if r.Op != "start" || r.ObligationGeneration == 0 || r.ObligationGeneration > maxInt64 || r.OwedEffect != r.Obligation.Episode {
		return fmt.Errorf("a start's obligation requires its original generation and matching owed effect")
	}
	return nil
}

func firstMessageStart(value SuperviseRequest) bool {
	return value.Op == "start" && value.WakeKind == pods.WakeRoleMessage && value.WakeDetail != "" &&
		value.Phase == "" && value.Task == "" && value.Entry == 0 && !value.News && !value.NeedsSlot &&
		!value.FreshSession && !value.RetroWake && !value.AfterSignOff
}

func signOffStart(value SuperviseRequest) bool {
	if value.Op != "start" || value.Role != claim.RoleMerger {
		return false
	}
	if value.WakeKind == pods.WakePause {
		return value.Pause > 0 && value.Phase == "" && value.Entry == 0 && value.Task == ""
	}
	return value.Phase == phase.Merging && value.Entry > 0 && value.Task != ""
}

// StartAt is where a next change's working copy starts (SuperviseRequest.StartAt): Bookmark, the
// issue's branch, legion/<KEY>, Base, the branch the merge the change's branch starts from merged
// into, both fetched before the working copy moves to the bookmark, and MergedHead, the final head
// of that merge, which the start subtracts so that pull request's commits are not read as work the
// working copy alone holds (workspace.StartAtBranch). A change whose run merged nothing in the issue's own
// repository has no such merge and carries no StartAt. MergedHead is optional in the record: a start
// written while the issue's start merge named no head carries none (workflow's nextChangeStartAt
// copies Issue.NextChangeStart.Head), and the start's caller then takes the head the start merge
// names at its attempt, else reads it from GitHub (the daemon's startMergedHead).
type StartAt struct {
	Bookmark   string `json:"bookmark"`
	Base       string `json:"base"`
	MergedHead string `json:"mergedHead,omitempty"`
}

func (SuperviseRequest) OutboxKind() OutboxKind { return OutboxKindSupervise }

// ReleaseStoppedStart is the start of a claim the project release stopped (stored suspended by
// `project_release`): resumed by rule (RuleResume), with no phase, task, entry or slot mark, so
// no phase or entry fence holds it and it waits for no slot. named is the claim the start names
// (SuperviseRequest.Claim, SuperviseClaimNamed's answer): empty for the role's own token. The
// boot starts with it each such claim of an issue in the workflow that works no open step of it
// (workflow's startStoppedClaim, which starts a phase owner with the work of the entry it is
// behind or, level with that entry, with its phase's resume task); a claim of an issue out of the
// workflow that the boot starts gets the start of the look, the retro or the retro's wake it was
// in (workflow.OutOfWorkflowStartOf) instead, and one that is both the look's role and the
// retro's agent gets both starts.
// The boot writes no start for a claim a queued start already covers (workflow's
// startReleaseStopped), so a queued start may be that claim's one start, and ended unrun it would
// leave the claim suspended with every delivery for it waiting (the daemon's bootStartComing). A
// next change raises the issue's generation and deletes no queued row, so such a start may also
// serve a generation, or a look, the issue has left. So each of six places that would end a start
// of such a claim unrun puts this start in its place, at the generation a start of its role serves
// then (Issue.GenerationOf):
//
//   - the outbox's phase fence and its entry fence, for a start they would finish other than one
//     queued for news alone (SuperviseRequest.News), which is never the claim's start (the
//     daemon's releaseStoppedStart, workflow.StartsWork);
//   - the outbox's generation fence and its look fence, for such a start of an issue in the
//     workflow whose tree runs, the claims the boot starts (the daemon's releaseStoppedInRun);
//   - Store.EnqueueStart, for a start of another claim (by role and named claim) that it takes
//     out, whatever its generation;
//   - and admission's repair, for a held start whose phase alone the issue has left (or, at the
//     phase step, its step: Issue.HoldsQueued), or of another generation of an issue in the
//     workflow whose tree runs (admit's finishFencedStarts).
func ReleaseStoppedStart(tree string, role claim.Role, named claim.Token, generation uint64) SuperviseRequest {
	return SuperviseRequest{Op: "start", Tree: tree, Role: role, Claim: named, Generation: generation, RuleResume: true}
}

// LevelResume identifies a resume of an entry the claim has already been given. Its row fences
// the entry, while the delivery carries entry zero.
func (r SuperviseRequest) LevelResume() bool { return r.ResumeTask && r.ResendEntry }

// SuperviseClaimNamed is the claim a supervise row of role on issue names for the claim token
// stands for (SuperviseRequest.Claim): none where token is role's own token (claim.NewToken), the
// claim a row that names none reads back as (SuperviseRequest.ClaimOf), so a row of a role's own
// claim carries no claim key, and token otherwise. It is the one rule of every row and fact that
// names a claim beside its role (HookPrompt, MergeForwardMessage, and intake's ClaimReady,
// ClaimFailed, RetryOrEscalate, RestartPhase and SessionLost). project is the project's token.
//
// An issue whose key claim.IsIssueKey refuses has no claim token at all (claim.NewToken refuses
// its key), so no claim of it is another claim of a role, and its rows name none. Every key
// Dispatch gives is an issue key; the record holds another only where a test wrote it (workflow's
// recordsSteps).
func SuperviseClaimNamed(project, issue string, role claim.Role, token claim.Token) (claim.Token, error) {
	if !claim.IsIssueKey(issue) {
		return "", nil
	}
	return token.NamedForRole(project, issue, role)
}

func rowClaimOf(project, issue string, role claim.Role, named claim.Token) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, role, named)
	return token, err
}

// ClaimOf is the claim r, a supervise row of issue, stands for: the claim it names, else its
// role's own token (claim.NewToken), which a row of a role's own claim names none of
// (SuperviseClaimNamed). claim.ResolveSlot is the shared resolution and project check, which
// refuses a named claim of another project before any executor path acts on it. The record
// cannot know that project at enqueue. project is the project's token.
func (r SuperviseRequest) ClaimOf(project, issue string) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, r.Role, r.Claim)
	return token, err
}

// ClaimOrOwn is the claim a row or fact of role on issue that names named stands for: named, else
// role's own token (claim.NewToken), which every writer names none of (SuperviseClaimNamed), and
// which a row or fact written before it named claims stands for as well. project is the project's
// token.
func ClaimOrOwn(project, issue string, role claim.Role, named claim.Token) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, role, named)
	return token, err
}

// ClaimIssue is the issue a named claim (SuperviseRequest.Claim) must belong to: the issue its
// payload names (SuperviseRequest.Issue) where it carries one, as a pause_stop row keyed by the
// project does, else key, the row's own.
func (r SuperviseRequest) ClaimIssue(key string) string {
	return cmp.Or(r.Issue, key)
}

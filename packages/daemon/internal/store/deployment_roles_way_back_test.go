package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// deploymentRolesWayBackSource is the operator's outbox cleanup procedure.
// Read its SQL directly so the behavioral test executes the operator's statements, not a copy.
const deploymentRolesWayBackSource = "../../../../docs/rollbacks/20261130141605_deployment_roles.md"

func deploymentRolesWayBack(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(deploymentRolesWayBackSource)
	if err != nil {
		t.Fatalf("read the outbox's way back of the release whose deployment defines roles: %v", err)
	}
	_, fenced, found := strings.Cut(string(text), "```sql\n")
	if !found {
		t.Fatalf("%s carries no SQL block", deploymentRolesWayBackSource)
	}
	body, _, closed := strings.Cut(fenced, "\n```")
	if !closed || strings.TrimSpace(body) == "" {
		t.Fatalf("%s carries no complete nonempty SQL block", deploymentRolesWayBackSource)
	}
	return body
}

// deploymentRolesWayBackFor is the block as an operator who rolls project back runs it: with
// project's key in place of rollingBackProject.
func deploymentRolesWayBackFor(t *testing.T, project string) string {
	t.Helper()
	return strings.ReplaceAll(deploymentRolesWayBack(t), rollingBackProject, project)
}

// The release this rollback goes back to is a release before deployment roles, whose claim of an
// issue is on one of Legion's six alone. It decodes and runs each row the way back leaves. Of a
// conflict notice (record.RoleMessage.Conflict) it refuses one addressed to a claim whose token
// ends in no role of Legion's six (its validateOutboxPayload, through its claim.Token.Role:
// tokenRoleBeforeTheRoles), and its outbox retries a row it cannot decode at every attempt (its
// run, and its permanentRefusal, which ends no role message). Its types are not in the tree, so
// what it reads of a row is written here from its code: the two shapes below, which it decodes
// strictly (record.DecodeOutboxPayload, DisallowUnknownFields), and the checks
// refusedBeforeTheRoles makes. Every other payload of the rows below is this release's shape and
// that release's alike.

// tokenRoleBeforeTheRoles is the release before's claim.Token.Role: a token names a role where it
// ends in one of Legion's six after a hyphen (its Token.Cut), or where it is a project
// controller's, `legion-<project>-controller`.
func tokenRoleBeforeTheRoles(token string) bool {
	for _, role := range claim.Roles {
		if strings.HasSuffix(token, "-"+string(role)) {
			return true
		}
	}
	project, prefixed := strings.CutPrefix(token, "legion-")
	project, suffixed := strings.CutSuffix(project, "-"+string(claim.RoleController))
	return prefixed && suffixed && project != "" && strings.Trim(project, "abcdefghijklmnopqrstuvwxyz0123456789") == ""
}

// mergeForwardBeforeTheRoles is record.MergeForwardMessage as the release before declares it: every
// field of this release's shape but Checks, which the release before does not decode. The way back
// to it strips `checks` from the queued rows first (docs/rollbacks/sections/rolling-back-the-release-that-names-the-checks-a-merge-forward-waits-on.md, "Rolling back the release
// that names the checks a merge forward waits on").
type mergeForwardBeforeTheRoles struct {
	Role        claim.Role              `json:"role"`
	Step        record.MergeForwardStep `json:"step"`
	Head        string                  `json:"head"`
	Landed      string                  `json:"landed,omitempty"`
	Base        string                  `json:"base"`
	Phase       phase.Phase             `json:"phase"`
	PullRequest int                     `json:"pullRequest"`
	Why         record.ConflictWhy      `json:"why,omitempty"`
	SentLaunch  uint64                  `json:"sentLaunch,omitempty"`
}

// catchUpIssueBeforeTheRoles is record.CatchUpIssue as the release before declares it: every field
// of this release's shape but StepRole.
type catchUpIssueBeforeTheRoles struct {
	Key    string      `json:"key"`
	Parent string      `json:"parent,omitempty"`
	Title  string      `json:"title"`
	Phase  phase.Phase `json:"phase"`
	Status string      `json:"status"`
}

// stateFieldsBeforeTheRoles is every field a state change may name in the release before (its
// stateevent.Fields): this release's fields but stepRole.
var stateFieldsBeforeTheRoles = []record.StateField{record.StateFieldPhase, record.StateFieldTree, record.StateFieldSlot,
	record.StateFieldWaitingOn, record.StateFieldClaim}

// orderBeforeTheRoles is the release before's phase.Order, the seven phases of its line, which
// holds no step.
var orderBeforeTheRoles = []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting,
	phase.Retro, phase.Merging}

// movePairBeforeTheRoles is the release before's phase.IsMovePair, which its validateOutboxPayload
// holds a hook prompt's move to: from and to are two different phases of its line
// (orderBeforeTheRoles).
func movePairBeforeTheRoles(from, to phase.Phase) bool {
	return from != to && slices.Contains(orderBeforeTheRoles, from) && slices.Contains(orderBeforeTheRoles, to)
}

// decodedStrictly is the error of decoding payload into into with DisallowUnknownFields, as the
// release before decodes every payload.
func decodedStrictly(payload []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

// refusedBeforeTheRoles is the release before's refusal of row, nil where it takes it, in each way
// that release refuses a row this release queues: a controller notice of the kind pod-wait-held,
// which it does not know (its validateOutboxPayload: "unknown controller notice kind"); a catch-up
// issue naming stepRole, a key its CatchUpIssue does not have; a merge-forward hold or a landed to
// a role outside Legion's six, which its MergeForwardReaches names for neither; a pause's stop, a
// phase-ended message, a hook prompt or an update ask to a role outside the six (its claim.IsRole,
// which holds the six alone); a hook prompt of a move that leaves or reaches step, whatever role it
// goes to (its phase.IsMovePair: movePairBeforeTheRoles); a task's stop, a suspension, an idle
// release or a tree's close of a role outside the six, whose claim its outbox derives from the
// row's role
// (claim.NewToken, which holds the six alone) and fails at every attempt, since its
// permanentRefusal ends no supervise row; a state change naming the field stepRole, or a claim
// change of a role outside the six (its stateevent.Change.Validate); and a conflict notice
// addressed to a claim whose token ends in no role of the six (its validateOutboxPayload, through
// its claim.Token.Role: tokenRoleBeforeTheRoles), which its run retries at every attempt.
// It refuses as well, by the same derivation of the claim of the row's role, an issue's close, a
// stopped task's retirement and a start that names no phase (a wake's, a cancelled release's
// resume) of a role outside the six; a start of such a role that names a phase it finishes without
// acting, since the issue has left that phase once it is finished or stopped.
func refusedBeforeTheRoles(row record.OutboxRow) error {
	var named struct {
		Kind     record.NoticeKind `json:"kind"`
		Role     claim.Role        `json:"role"`
		Op       string            `json:"op"`
		From     phase.Phase       `json:"from"`
		To       phase.Phase       `json:"to"`
		Phase    phase.Phase       `json:"phase"`
		Conflict *struct{}         `json:"conflict"`
	}
	if err := json.Unmarshal(row.Payload, &named); err != nil {
		return fmt.Errorf("read the %s row %d: %w", row.Kind, row.ID, err)
	}
	switch row.Kind {
	case record.OutboxKindControllerNotice:
		if named.Kind == record.PodWaitHeldNotice {
			return fmt.Errorf("unknown controller notice kind %q", named.Kind)
		}
	case record.OutboxKindNotice:
		var notice struct {
			CatchUp *struct {
				Issues json.RawMessage `json:"issues"`
			} `json:"catch_up"`
		}
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			return fmt.Errorf("read the notice row %d: %w", row.ID, err)
		}
		if notice.CatchUp != nil && len(notice.CatchUp.Issues) > 0 {
			var issues []catchUpIssueBeforeTheRoles
			if err := decodedStrictly(notice.CatchUp.Issues, &issues); err != nil {
				return fmt.Errorf("decode the issues of the catch-up on row %d: %w", row.ID, err)
			}
		}
	case record.OutboxKindMergeForward:
		var message mergeForwardBeforeTheRoles
		if err := decodedStrictly(row.Payload, &message); err != nil {
			return fmt.Errorf("decode the merge-forward message on row %d: %w", row.ID, err)
		}
		if (message.Step == record.MergeForwardHold || message.Step == record.MergeForwardLanded) && !claim.IsBuiltin(message.Role) {
			return fmt.Errorf("a merge-forward hold or landed goes to the planner, the tester, the reviewer or the merger; a %s to %q is none of these",
				message.Step, message.Role)
		}
	case record.OutboxKindSupervise:
		if named.Op == "pause_stop" && !claim.IsBuiltin(named.Role) {
			return fmt.Errorf("a pause's stop names its pause and the role it stops; it names role %q", named.Role)
		}
		// The release before's executor of these ops (its outbox.supervise and reservedTreeClose)
		// derives the claim of the row's role, and its claim.NewToken refuses a role outside the
		// six. Its permanentRefusal ends no supervise row, so the row is retried on its backoff for
		// ever, with its failure logged at each attempt.
		switch named.Op {
		case "step_stop", "suspend", "release", "tree_close":
			if !claim.IsBuiltin(named.Role) {
				return fmt.Errorf("derive claim for outbox row %d: claim token: %q is not a role", row.ID, named.Role)
			}
		}
		// Every other op of the release before's outbox.supervise reaches the same derivation once
		// its generation fence passes: an issue's close and a start that names no phase, since its
		// phase fence holds only a row that names a phase, and a stopped task's retirement (its
		// retireStoppedTask), and its claim.NewToken refuses a role outside the six. A start that
		// names a phase finishes at that fence once the issue has left the phase.
		if !claim.IsBuiltin(named.Role) && (named.Op != "start" || named.Phase == "") {
			return fmt.Errorf("derive claim for outbox row %d: claim token: %q is not a role", row.ID, named.Role)
		}
	case "phase_ended", record.OutboxKindHookPrompt, record.OutboxKindUpdateAsk:
		if !claim.IsBuiltin(named.Role) {
			return fmt.Errorf("a %s row goes to %q, which is none of a claim's six", row.Kind, named.Role)
		}
		if row.Kind == record.OutboxKindHookPrompt && !movePairBeforeTheRoles(named.From, named.To) {
			return fmt.Errorf("a hook prompt names the move back that fired it; %q to %q is no move back", named.From, named.To)
		}
	case record.OutboxKindStateChange:
		var change record.StateChange
		if err := json.Unmarshal(row.Payload, &change); err != nil {
			return fmt.Errorf("read the state change on row %d: %w", row.ID, err)
		}
		for _, moved := range change.Changes {
			if !slices.Contains(stateFieldsBeforeTheRoles, moved.Field) {
				return fmt.Errorf("a state change of %s names the field %q, which is none of %v", change.Issue, moved.Field, stateFieldsBeforeTheRoles)
			}
			if moved.Field == record.StateFieldClaim && !claim.IsBuiltin(moved.Role) {
				return fmt.Errorf("a claim change of %s names the role %q, which is none of a claim's six", change.Issue, moved.Role)
			}
		}
	case record.OutboxKindRoleMessage:
		if named.Conflict != nil && !tokenRoleBeforeTheRoles(string(named.Role)) {
			return fmt.Errorf("decode outbox row %d: conflict notice requires a role token, generation, phase, repository, pull request and head",
				row.ID)
		}
	}
	return nil
}

// deploymentRolesQueued is one pending row of a project as this release queues it. keyed is the
// row's issue column: the issue, or the bare project key for a state row. left is what this
// release reads of the row of the project that rolls back once the way back has run, nil where
// the way back deletes the row. waiting says whether an attempt has met the row already, so that
// it waits to retry.
type deploymentRolesQueued struct {
	name    string
	keyed   string
	payload record.OutboxPayload
	left    record.OutboxPayload
	waiting bool
}

// historicalOutboxPayload is raw wire data from before the child-stop effects were retired.
// These rows exercise the older rollback without asking the current writer to accept them.
type historicalOutboxPayload struct {
	kind record.OutboxKind
	body json.RawMessage
}

func (p historicalOutboxPayload) OutboxKind() record.OutboxKind { return p.kind }

func deploymentRolesOutboxRow(issue string, payload record.OutboxPayload, nextAt time.Time) (record.OutboxRow, error) {
	if old, ok := payload.(historicalOutboxPayload); ok {
		return record.OutboxRow{Issue: issue, Kind: old.kind, Payload: old.body, NextAt: nextAt}, nil
	}
	return record.NewOutboxRow(issue, payload, nextAt)
}

// The project that rolls back, and another project on the same database whose daemon stays on
// this release; the role of the deployment the rows name, LEGION-241's checker, and a second one
// on another issue of the tree; and the daemon run the state rows name.
const (
	deploymentRolesRollingBack            = "LEGION"
	deploymentRolesStaying                = "OTHER"
	deploymentRolesRole        claim.Role = "checker"
	deploymentRolesOtherRole   claim.Role = "auditor"
	deploymentRolesRun                    = "0b9f5c2e-4f1d-4c8a-9d57-2f3a6e8b1c40"
)

// deploymentRolesWayBackRows is project's pending rows as this release queues them, of its issue
// project-311: for each kind the way back clears, a row that names a role of the deployment and
// one that names none. A pod-wait-held notice to the controller, which the way back deletes, and
// a held one. A catch-up whose tree has two issues at a role's step, which the way back strips of
// their stepRole, and one whose tree has none at step. A merge-forward review at step, waiting to
// retry, which the way back keeps with its retry state, and one in retro. A merge-forward hold and
// a landed, a pause's stop, a phase-ended message, a hook prompt and an update ask to checker,
// which the way back deletes, and each of them to one of Legion's
// six. A task's stop, a suspension, an idle release and a tree's close of checker, which the way
// back deletes, and a task's stop of the implementer. A hook prompt to the implementer on
// step-implementing and one to the tester on reviewing-step, which the way back deletes though
// each goes to one of Legion's six. A state change into checker's step and one of checker's
// claim, which the way back deletes, and one of the implementer's claim and one of a phase and a
// slot. A conflict notice to checker's claim at step, which the way back deletes, and one to the
// tester's claim in testing.
// Beside these, a row of each other variant this release queues with checker or with step: an
// issue's close, a retirement of the task of checker's stopped step and a wake's start of checker,
// which names no phase, which the way back deletes; and, which it keeps, a phase start of checker
// at step, a start that brings checker back while its issue stands in implementing and one that
// brings the implementer back at step, a phase-finished notice of checker's step, a provider-errors
// notice to the controller of checker, a merge-forward ask and a withdrawal to the implementer at
// step, a hook prompt to the implementer whose counts name a move of step, a role message to
// checker's claim that is no conflict notice, an idle release's workspace check read through
// checker and a left pod's close
// check that stops checker, a step record of checker's step, a plan record whose task names
// checker, a message naming the undelivered hook prompts to checker, and a state change of a phase
// out of step alone.
func deploymentRolesWayBackRows(project string) []deploymentRolesQueued {
	issue := project + "-311"
	checker := deploymentRolesRole
	checkerClaim, _ := claim.NewToken(strings.ToLower(project), issue, checker)
	testerClaim, _ := claim.NewToken(strings.ToLower(project), issue, claim.RoleTester)
	conflictAt := func(at phase.Phase) *record.ConflictDelivery {
		return &record.ConflictDelivery{Generation: 1, Phase: at, Repo: "cybermonklabs/legion", Number: 42, Head: "c0de"}
	}
	const conflictBody = "Pull request cybermonklabs/legion#42 conflicts with main at its head c0de: merge main into it and push."
	keeps := func(name, keyed string, payload record.OutboxPayload) deploymentRolesQueued {
		return deploymentRolesQueued{name: name, keyed: keyed, payload: payload, left: payload}
	}
	deletes := func(name, keyed string, payload record.OutboxPayload) deploymentRolesQueued {
		return deploymentRolesQueued{name: name, keyed: keyed, payload: payload}
	}
	catchUp := func(issues []record.CatchUpIssue) record.Notice {
		return record.Notice{Kind: "catch-up", Role: claim.RoleArchitect,
			Reason: "the tree of " + issue + " at generation 1 as the daemon records it now; start or resume it as your role says",
			CatchUp: &record.CatchUp{Generation: 1, Launch: 1, CatchUpTree: record.CatchUpTree{
				Gates:  []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Artifact: "artifact-311", Version: 1, Approved: 1, Open: true}},
				Issues: issues}}}
	}
	atStep := []record.CatchUpIssue{
		{Key: issue, Title: "The deployment's own check", Phase: phase.Step, StepRole: checker, Status: "in_progress"},
		{Key: project + "-312", Parent: issue, Title: "The check's fixture", Phase: phase.Implementing, Status: "in_progress"},
		{Key: project + "-313", Parent: issue, Title: "The check's audit", Phase: phase.Step, StepRole: deploymentRolesOtherRole, Status: "in_progress"},
	}
	stripped := slices.Clone(atStep)
	for i := range stripped {
		stripped[i].StepRole = ""
	}
	atNoStep := []record.CatchUpIssue{
		{Key: issue, Title: "The deployment's own check", Phase: phase.Testing, Status: "in_progress"},
		{Key: project + "-312", Parent: issue, Title: "The check's fixture", Phase: phase.Implementing, Status: "in_progress"},
	}
	review := record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardReview, Head: "c0de", Landed: "d00d",
		Base: "main", Phase: phase.Step, PullRequest: 42}
	stateChange := func(changes ...record.StateFieldChange) record.StateChange {
		return record.StateChange{Project: project, Run: deploymentRolesRun, Issue: issue, Changes: changes}
	}
	claimMoved := func(role claim.Role) record.StateFieldChange {
		return record.StateFieldChange{Field: record.StateFieldClaim, Role: role, Old: json.RawMessage(`"launching"`), New: json.RawMessage(`"working"`)}
	}
	return []deploymentRolesQueued{
		deletes("a pod-wait-held notice to the controller", issue, record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: checker,
			Reason: "The start of checker on " + issue + " waits for its pod, which was built before the deployment defined checker."}),
		keeps("a held notice to the controller", issue, record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning,
			Reason: "escalated"}),
		keeps("a phase-finished notice of a role of the deployment's step", issue, record.Notice{Kind: "phase-finished", Role: checker,
			Phase: phase.Step, Summary: "The check found nothing the change breaks.", Verdict: "pass"}),
		keeps("a provider-errors notice to the controller of a role of the deployment", issue, record.ControllerNotice{
			Kind: record.ProviderErrorsNotice, Role: checker,
			Reason: "the turns of checker on " + issue + " ended six times in a row in an error the model's provider returned"}),
		{name: "a catch-up whose tree has two issues at a role's step", keyed: issue, payload: catchUp(atStep), left: catchUp(stripped)},
		keeps("a catch-up whose tree has no issue at step", issue, catchUp(atNoStep)),
		{name: "a merge-forward review at step, waiting to retry", keyed: issue, payload: review, left: review, waiting: true},
		keeps("a merge-forward review in retro", issue, record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardReview,
			Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Retro, PullRequest: 42}),
		deletes("a merge-forward hold to a role of the deployment", issue, record.MergeForwardMessage{Role: checker, Step: record.MergeForwardHold,
			Head: "c0de", Base: "main", Phase: phase.Step, PullRequest: 42, Why: record.ConflictMergeNext}),
		deletes("a merge-forward landed to a role of the deployment", issue, record.MergeForwardMessage{Role: checker, Step: record.MergeForwardLanded,
			Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Step, PullRequest: 42, Why: record.ConflictRulesUnread}),
		keeps("a merge-forward hold to the merger", issue, record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardHold,
			Head: "c0de", Base: "main", Phase: phase.Merging, PullRequest: 42, Why: record.ConflictMergeNext}),
		keeps("a merge-forward landed to the tester", issue, record.MergeForwardMessage{Role: claim.RoleTester, Step: record.MergeForwardLanded,
			Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: record.ConflictRulesUnread}),
		keeps("a merge-forward ask to the implementer at step", issue, record.MergeForwardMessage{Role: claim.RoleImplementer,
			Step: record.MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Step, PullRequest: 42, Why: record.ConflictMergeNext}),
		keeps("a merge-forward withdrawal to the implementer at step", issue, record.MergeForwardMessage{Role: claim.RoleImplementer,
			Step: record.MergeForwardWithdrawn, Head: "c0de", Base: "main", Phase: phase.Step, PullRequest: 42, Why: record.ConflictMergeNext}),
		deletes("a pause's stop of a role of the deployment", issue, record.SuperviseRequest{Op: "pause_stop", Tree: issue, Role: checker,
			Generation: 3, Pause: 7}),
		keeps("a pause's stop of the implementer", issue, record.SuperviseRequest{Op: "pause_stop", Tree: issue, Role: claim.RoleImplementer,
			Generation: 3, Pause: 7}),
		deletes("a task's stop of a role of the deployment", issue, record.SuperviseRequest{Op: "step_stop", Tree: issue, Role: checker,
			Generation: 1, Reason: "task a of " + issue + " was stopped by its owner"}),
		keeps("a task's stop of the implementer", issue, record.SuperviseRequest{Op: "step_stop", Tree: issue, Role: claim.RoleImplementer,
			Generation: 1, Reason: "task a of " + issue + " was stopped by its owner"}),
		deletes("a suspension of a role of the deployment", issue, record.SuperviseRequest{Op: "suspend", Tree: issue, Role: checker,
			Generation: 1, Reason: "the pod is idle"}),
		deletes("an idle release of a role of the deployment", issue, record.SuperviseRequest{Op: "release", Tree: issue, Role: checker,
			Generation: 1, Reason: "the pod is idle"}),
		deletes("a tree's close of a role of the deployment", issue, record.SuperviseRequest{Op: "tree_close", Tree: issue, Role: checker,
			Generation: 1, RootGeneration: 1}),
		deletes("an issue's close of a role of the deployment", issue, record.SuperviseRequest{Op: "issue_close", Tree: issue, Role: checker,
			Generation: 1, Reason: issue + " is done"}),
		deletes("a retirement of the task of a role of the deployment's stopped step", issue,
			historicalOutboxPayload{record.OutboxKindSupervise, json.RawMessage(fmt.Sprintf(
				`{"op":"retire_task","tree":%q,"role":%q,"generation":1,"phase":"step","entry":2}`, issue, checker))}),
		deletes("a wake's start of a role of the deployment", issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: checker,
			Generation: 1, Task: "The backstop of " + issue + " came due: read the issue and go on with your step.", WakeKind: "backstop",
			WakeDetail: "the backstop of " + issue}),
		keeps("a phase start of a role of the deployment at step", issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: checker,
			Generation: 1, Phase: phase.Step, Task: "Run the deployment's own check of " + issue + ".", Entry: 3, NeedsSlot: true}),
		keeps("a start that brings a role of the deployment back while its issue stands in implementing", issue, record.SuperviseRequest{
			Op: "start", Tree: issue, Role: checker, Generation: 1, Phase: phase.Implementing}),
		keeps("a start that brings the implementer back while its issue stands at step", issue, record.SuperviseRequest{Op: "start",
			Tree: issue, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Step}),
		deletes("a phase-ended message to a role of the deployment", issue,
			historicalOutboxPayload{"phase_ended", json.RawMessage(fmt.Sprintf(
				`{"role":%q,"from":"step","to":"awaiting_children","reason":%q}`, checker,
				"the admission pass stopped checker's step, while these Dispatch children of "+issue+" were open: "+project+"-312 (todo)"))}),
		keeps("a phase-ended message to the tester", issue,
			historicalOutboxPayload{"phase_ended", json.RawMessage(fmt.Sprintf(
				`{"role":"tester","from":"testing","to":"awaiting_children","reason":%q}`,
				"the admission pass stopped the tester's testing phase, while these Dispatch children of "+issue+" were open: "+project+"-312 (todo)"))}),
		deletes("a hook prompt to a role of the deployment", issue, record.HookPrompt{Hook: "back-to-checker", Role: checker, From: phase.Step,
			To: phase.Step, Count: 1, Counts: map[string]int{"step-step": 1}, Prompt: "Read what the last check found before you run it again."}),
		keeps("a hook prompt to the implementer", issue, record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer,
			From: phase.Reviewing, To: phase.Implementing, Count: 1, Counts: map[string]int{"reviewing-implementing": 1},
			Prompt: "Read the reviewer's thread before you write anything."}),
		deletes("a hook prompt to the implementer on step-implementing", issue, record.HookPrompt{Hook: "work-back", Role: claim.RoleImplementer,
			From: phase.Step, To: phase.Implementing, Count: 5, Counts: map[string]int{"reviewing-implementing": 4, "step-implementing": 1},
			Prompt: "Report to the architect what is in your way, in your own words."}),
		deletes("a hook prompt to the tester on reviewing-step", issue, record.HookPrompt{Hook: "work-back", Role: claim.RoleTester,
			From: phase.Reviewing, To: phase.Step, Count: 5, Counts: map[string]int{"reviewing-step": 5},
			Prompt: "Report to the architect what is in your way, in your own words."}),
		keeps("a hook prompt to the implementer whose counts name a move of step", issue, record.HookPrompt{Hook: "back-to-implementing",
			Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: 2,
			Counts: map[string]int{"reviewing-implementing": 1, "step-implementing": 1},
			Prompt: "Read the reviewer's thread and the check's report before you write anything."}),
		deletes("an update ask to a role of the deployment", issue, record.UpdateAsk{Role: checker, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a",
			Text: "The daemon must replace the pod that runs this issue's roles."}),
		keeps("an update ask to the tester", issue, record.UpdateAsk{Role: claim.RoleTester, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a",
			Text: "The daemon must replace the pod that runs this issue's roles."}),
		keeps("a role message to the claim of a role of the deployment", issue, record.RoleMessage{Role: string(checkerClaim),
			Body: "The pod of " + issue + " is kept: its workspace holds work that no branch on origin holds."}),
		deletes("a conflict notice to the claim of a role of the deployment", issue, record.RoleMessage{Role: string(checkerClaim),
			Body: conflictBody, Conflict: conflictAt(phase.Step)}),
		keeps("a conflict notice to the tester's claim", issue, record.RoleMessage{Role: string(testerClaim), Body: conflictBody,
			Conflict: conflictAt(phase.Testing)}),
		keeps("an idle release's workspace check read through a role of the deployment", issue, record.IssueWorkspaceCheck{Tree: issue,
			Generation: 1, TreeGeneration: 1, Role: checker}),
		keeps("a left pod's close check that stops a role of the deployment", issue, record.IssueWorkspaceCheck{Tree: issue,
			Generation: 1, TreeGeneration: 1, Role: checker, CloseRoles: []claim.Role{checker, claim.RoleImplementer}}),
		keeps("a step record of a step of a role of the deployment", issue, record.StepRecord{ID: "6f1c2a7e-3b4d-4e5f-8a9b-0c1d2e3f4a5b",
			Task: "a", Step: 2, Kind: "step", Role: string(checker), Type: "testing", Agent: string(checker), Generation: 1}),
		keeps("a plan record whose task names a role of the deployment", issue, record.PlanRecord{ID: "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d",
			Generation: 1, Source: record.PlanSourceOwner, PlanDocument: &record.PlanDocument{ArtifactID: "artifact-311", Version: 1},
			Tasks: []record.PlanRecordTask{{ID: "a", Steps: []string{string(claim.RoleImplementer), string(checker)}, Needs: &[]string{}}}}),
		keeps("a message naming the undelivered hook prompts to a role of the deployment", issue, record.UndeliveredHookPrompts{Role: checker,
			Paragraphs: []string{"Legion hook back-to-checker fired at 1 moves back: step to step. Its prompt for that round was not delivered, " +
				"because no session of checker held the role within the hour."}}.Message(issue)),
		deletes("a state change into a role's step", project, stateChange(
			record.StateFieldChange{Field: record.StateFieldPhase, Old: json.RawMessage(`"implementing"`), New: json.RawMessage(`"step"`)},
			record.StateFieldChange{Field: record.StateFieldStepRole, Old: json.RawMessage(`null`), New: json.RawMessage(`"checker"`)})),
		deletes("a state change of a claim of a role of the deployment", project, stateChange(claimMoved(checker))),
		keeps("a state change of the implementer's claim", project, stateChange(claimMoved(claim.RoleImplementer))),
		keeps("a state change of a phase and a slot", project, stateChange(
			record.StateFieldChange{Field: record.StateFieldPhase, Old: json.RawMessage(`"testing"`), New: json.RawMessage(`"reviewing"`)},
			record.StateFieldChange{Field: record.StateFieldSlot, Old: json.RawMessage(`null`), New: json.RawMessage(`3`)})),
		keeps("a state change of a phase out of step alone", project, stateChange(
			record.StateFieldChange{Field: record.StateFieldPhase, Old: json.RawMessage(`"step"`), New: json.RawMessage(`"held"`)})),
	}
}

// deploymentRolesWayBackProblems queues deploymentRolesWayBackRows of each of the two projects on a
// store of its own, runs block over them as one exec (the simple protocol a psql run uses), and
// answers each way the rows it leaves fall short. Of the project that rolls back: a row the way
// back keeps or strips that is gone, a row it deletes that stands, a row the release before still
// refuses, a row this release's decoder reads other than as it was queued with its role of the
// deployment taken out, and a waiting row whose retry state moved. Of the project that stays: a
// row gone, or read other than as it was queued, or a waiting row whose retry state moved, since
// its daemon stays on this release and still owes each row. Each problem names the row's project
// as "of project <key>".
func deploymentRolesWayBackProblems(t *testing.T, block string) []string {
	t.Helper()
	ctx := context.Background()
	store := emptyStore(t)
	// This rollback predates the forward migration that deletes the historical rows.
	migrateThrough(t, store, 20261221075151)
	queuedAt := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	retryAt := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	const retryError = "publish the merge-forward review: the listener answered 503"
	projects := []string{deploymentRolesRollingBack, deploymentRolesStaying}
	queued := map[string][]deploymentRolesQueued{}
	ids := map[string][]int64{}
	for _, project := range projects {
		queued[project] = deploymentRolesWayBackRows(project)
		for _, q := range queued[project] {
			row, err := deploymentRolesOutboxRow(q.keyed, q.payload, queuedAt)
			if err != nil {
				t.Fatalf("queue %s of project %s: %v", q.name, project, err)
			}
			attempts, nextAt, lastError := 0, row.NextAt, ""
			if q.waiting {
				attempts, nextAt, lastError = 3, retryAt, retryError
			}
			var id int64
			if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ($1, $2, $3, $4, $5, $6) returning id`, string(row.Kind), row.Issue, row.Payload, attempts, nextAt, lastError).Scan(&id); err != nil {
				t.Fatalf("insert %s of project %s: %v", q.name, project, err)
			}
			ids[project] = append(ids[project], id)
		}
	}
	if strings.TrimSpace(block) != "" {
		if _, err := store.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back %s carries: %v", deploymentRolesWayBackSource, err)
		}
	}

	var problems []string
	for _, project := range projects {
		rollsBack := project == deploymentRolesRollingBack
		for i, q := range queued[project] {
			id := ids[project][i]
			want := q.payload
			if rollsBack {
				want = q.left
			}
			var row record.OutboxRow
			var kind string
			var attempts int
			var nextAt time.Time
			var lastError string
			err := store.Pool().QueryRow(ctx, `select id, kind, issue, payload, attempts, next_at, last_error from outbox where id = $1`,
				id).Scan(&row.ID, &kind, &row.Issue, &row.Payload, &attempts, &nextAt, &lastError)
			switch {
			case errors.Is(err, pgx.ErrNoRows) && want == nil:
				continue
			case errors.Is(err, pgx.ErrNoRows) && rollsBack:
				problems = append(problems, fmt.Sprintf("%s of project %s (row %d) is gone after the way back, which keeps it", q.name, project, id))
				continue
			case errors.Is(err, pgx.ErrNoRows):
				problems = append(problems, fmt.Sprintf("%s of project %s (row %d) is gone after the way back, though its daemon stays on this release "+
					"and still owes it", q.name, project, id))
				continue
			case err != nil:
				t.Fatalf("read %s of project %s (row %d) after the way back: %v", q.name, project, id, err)
			}
			row.Kind = record.OutboxKind(kind)
			if want == nil {
				problems = append(problems, fmt.Sprintf("%s of project %s (row %d) stands after the way back, and the release before retries it at "+
					"every attempt: %v", q.name, project, id, refusedBeforeTheRoles(row)))
				continue
			}
			if rollsBack {
				if err := refusedBeforeTheRoles(row); err != nil {
					problems = append(problems, fmt.Sprintf("the release before refuses %s of project %s after the way back, and retries it at "+
						"every attempt: %v", q.name, project, err))
				}
			}
			if old, ok := want.(historicalOutboxPayload); ok {
				var payload, expected any
				if err := json.Unmarshal(old.body, &expected); err != nil {
					t.Fatalf("invalid historical fixture %s: %v", q.name, err)
				}
				err := json.Unmarshal(row.Payload, &payload)
				if err != nil || row.Issue != q.keyed || row.Kind != old.kind || !reflect.DeepEqual(payload, expected) {
					problems = append(problems, fmt.Sprintf("%s of project %s became kind %q, issue %q and payload %s: want %q, %q and %s",
						q.name, project, row.Kind, row.Issue, row.Payload, old.kind, q.keyed, old.body))
				}
				continue
			}
			decoded, err := record.DecodeOutboxPayload(row)
			switch {
			case err != nil:
				problems = append(problems, fmt.Sprintf("this release's decode of %s of project %s after the way back: %v", q.name, project, err))
			case !reflect.DeepEqual(decoded, want) && rollsBack:
				problems = append(problems, fmt.Sprintf("%s of project %s reads %#v after the way back, want %#v: the row as it was queued, "+
					"its role of the deployment taken out", q.name, project, decoded, want))
			case !reflect.DeepEqual(decoded, want):
				problems = append(problems, fmt.Sprintf("%s of project %s reads %#v after the way back, want %#v: the row as it was queued, "+
					"for its daemon, which stays on this release", q.name, project, decoded, want))
			}
			if q.waiting && (attempts != 3 || !nextAt.Equal(retryAt) || lastError != retryError) {
				problems = append(problems, fmt.Sprintf("%s of project %s waits to retry after the way back with %d attempts, at %s, after %q; "+
					"want its 3, %s and %q as they were", q.name, project, attempts, nextAt.UTC(), lastError, retryAt, retryError))
			}
		}
	}
	return problems
}

// The outbox's way back of the release whose deployment defines roles clears, for the project that
// rolls back, each queued row the release before refuses at every attempt: it deletes each
// pod-wait-held notice to the controller, each merge-forward hold or landed, phase-ended message,
// hook prompt and update ask to a role of the deployment, each supervise row of such a role but a
// start that names a phase, each hook prompt of a move that leaves or reaches step, each state
// change that names the role of a running step or a claim of such a role, and each conflict notice
// to the claim of such a role; and it takes stepRole off each issue of a queued catch-up. Every
// other row stays as it was queued, a waiting row with its retry state, and the release before then
// takes each row that stands, as this release reads each as it was queued but for what the way back
// took out. Another project's daemon on the same database stays on this release, so each of its
// rows stands as it was. The block is read directly from the operator's procedure and run for
// LEGION as an operator runs it.
//
// The controls come first: the release before refuses each queued row the way back deletes or
// strips and takes each row it leaves, and takes each stripped row with its role of the deployment
// taken out, so this test sees the rows the way back exists for. Then the block runs again once for
// each of its statements, with that statement taken out, and each such run must leave a row short:
// a statement this test could drop without failing is one it does not check. Last, the block runs
// once for each statement with that statement's project predicate cut out, and must change or
// delete a row of the other project: so each predicate is what keeps them.
//
// What this cannot show is the earlier daemon running: its binary is not here, so its reading of a
// row is the copy above (refusedBeforeTheRoles and the two shapes it decodes into).
func TestTheDeploymentRolesWayBackLeavesWhatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	for _, q := range deploymentRolesWayBackRows(deploymentRolesRollingBack) {
		row, err := deploymentRolesOutboxRow(q.keyed, q.payload, time.Now())
		if err != nil {
			t.Fatalf("queue %s: %v", q.name, err)
		}
		cleared := !reflect.DeepEqual(q.left, q.payload)
		if err := refusedBeforeTheRoles(row); cleared != (err != nil) {
			t.Fatalf("the release before's reading of %s = %v; the control wants it to refuse each row the way back deletes or strips "+
				"and take each it leaves, or this test cannot see the rows the way back exists for", q.name, err)
		}
		if q.left == nil || !cleared {
			continue
		}
		left, err := deploymentRolesOutboxRow(q.keyed, q.left, time.Now())
		if err != nil {
			t.Fatalf("queue %s with its role of the deployment taken out: %v", q.name, err)
		}
		if err := refusedBeforeTheRoles(left); err != nil {
			t.Fatalf("the release before refuses %s with its role of the deployment taken out: %v; the control wants it taken, "+
				"or a strip could leave no row that release reads", q.name, err)
		}
	}

	block := deploymentRolesWayBackFor(t, deploymentRolesRollingBack)
	if problems := deploymentRolesWayBackProblems(t, block); len(problems) > 0 {
		t.Fatalf("after the way back:\n%s", strings.Join(problems, "\n"))
	}
	statements := statementsOf(block)
	if len(statements) == 0 {
		t.Fatalf("%s carries no statement ending in `;`", deploymentRolesWayBackSource)
	}
	for i, statement := range statements {
		without := strings.Join(slices.Delete(slices.Clone(statements), i, i+1), "\n")
		if problems := deploymentRolesWayBackProblems(t, without); len(problems) == 0 {
			t.Errorf("the way back without its statement %d leaves the rows as the whole block does, so this test does not check it:\n%s",
				i+1, statement)
		}
	}

	raw := statementsOf(deploymentRolesWayBack(t))
	for i, statement := range raw {
		if scoped := strings.Count(statement, projectScope); scoped != 1 {
			t.Fatalf("the way back's statement %d scopes itself %d times to the project that rolls back (%q), want once:\n%s",
				i+1, scoped, projectScope, statement)
		}
		unscoped := slices.Clone(raw)
		unscoped[i] = strings.ReplaceAll(statement, projectScope, "")
		if problems := deploymentRolesWayBackProblems(t, strings.Join(unscoped, "\n")); !slices.ContainsFunc(problems, func(problem string) bool {
			return strings.Contains(problem, "of project "+deploymentRolesStaying+" ")
		}) {
			t.Errorf("the control, the way back with no project predicate in its statement %d, leaves the rows of project %s as they were "+
				"(problems %q); want one of them changed or deleted, or this test cannot see a statement that clears another project's "+
				"rows:\n%s", i+1, deploymentRolesStaying, problems, statement)
		}
	}
}

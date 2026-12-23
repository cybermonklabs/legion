package record

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

type unsupportedOutboxPayload struct{}

func (unsupportedOutboxPayload) OutboxKind() OutboxKind { return "unsupported" }

func TestAgentMessageKeepsNumberedClaimAndDefaultsLegacyRows(t *testing.T) {
	t.Parallel()
	const numbered claim.Token = "legion-legion-legion-208-implementer-2"
	want := AgentMessage{Role: claim.RoleImplementer, Claim: numbered, Session: "ses_implementer_2", Text: "Thanks, that settles it."}
	row, err := NewOutboxRow("LEGION-208", want, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(row.Payload, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["claim"]) != `"`+string(numbered)+`"` {
		t.Fatalf("payload = %s; want the numbered token serialized as claim", row.Payload)
	}
	got, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded payload = %+v; want %+v", got, want)
	}
	message := got.(AgentMessage)
	if token, err := ClaimOrOwn("legion", row.Issue, message.Role, message.Claim); err != nil || token != numbered {
		t.Fatalf("claim = %s, error %v; want %s", token, err, numbered)
	}
	old := OutboxRow{Kind: OutboxKindAgentMessage, Issue: "LEGION-208",
		Payload: json.RawMessage(`{"role":"implementer","session":"ses_implementer","text":"Thanks, that settles it."}`)}
	decoded, err := DecodeOutboxPayload(old)
	if err != nil {
		t.Fatal(err)
	}
	legacy, ok := decoded.(AgentMessage)
	if !ok || legacy.Claim != "" || legacy.Role != claim.RoleImplementer || legacy.Session != "ses_implementer" || legacy.Text != "Thanks, that settles it." {
		t.Fatalf("old payload decoded as %+v; want the original message with no claim", decoded)
	}
	const first claim.Token = "legion-legion-legion-208-implementer"
	if token, err := ClaimOrOwn("legion", old.Issue, legacy.Role, legacy.Claim); err != nil || token != first {
		t.Fatalf("old row's claim = %s, error %v; want the first agent's %s", token, err, first)
	}
	written, err := NewOutboxRow(old.Issue, legacy, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var legacyFields map[string]json.RawMessage
	if err := json.Unmarshal(written.Payload, &legacyFields); err != nil {
		t.Fatal(err)
	}
	if _, present := legacyFields["claim"]; present {
		t.Fatalf("rewritten old payload = %s; want claim omitted", written.Payload)
	}
	again, err := DecodeOutboxPayload(written)
	if err != nil || !reflect.DeepEqual(again, legacy) {
		t.Fatalf("rewritten old payload decoded as %+v, error %v; want %+v", again, err, legacy)
	}
	t.Run("claim of another issue", func(t *testing.T) {
		other := want
		other.Claim = "legion-legion-legion-209-implementer-2"
		row, err := NewOutboxRow("LEGION-208", other, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC))
		if err == nil || !strings.Contains(err.Error(), string(other.Claim)) {
			t.Errorf("NewOutboxRow error = %v; want a refusal naming %s", err, other.Claim)
		}
		if !reflect.DeepEqual(row, OutboxRow{}) {
			t.Errorf("NewOutboxRow returned %+v; want no row for another issue's claim", row)
		}
	})
	t.Run("malformed claim", func(t *testing.T) {
		malformed := want
		malformed.Claim = "not-a-claim"
		row, err := NewOutboxRow("LEGION-208", malformed, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC))
		if err == nil || !strings.Contains(err.Error(), string(malformed.Claim)) {
			t.Errorf("NewOutboxRow error = %v; want a refusal naming %s", err, malformed.Claim)
		}
		if !reflect.DeepEqual(row, OutboxRow{}) {
			t.Errorf("NewOutboxRow returned %+v; want no row for a malformed claim", row)
		}
	})
}

func TestOutboxPayloadsRoundTripThroughPostgres(t *testing.T) {
	now := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	payloads := []OutboxPayload{
		OrdinaryStatusWrite("testing", "in_progress", ""),
		OrdinaryStatusWrite("done", "in_progress", "Closed by its architect: no change is needed."),
		// A workflow move that nothing else on Dispatch explains, here a worker's backward move,
		// carries its reason to post on the issue before the status (workflow's moveReason).
		OrdinaryStatusWrite("in_progress", "testing", "Legion moved this issue from testing back to implementing at the tester's request: the fix does not cover the empty list."),
		PersonHandoverStatusWrite("todo", "triage"),
		ReassertStatusWrite("in_progress", "done", 7),
		HandOverStatusWrite("todo", "in_progress", "LEGION-200", 3),
		MessagePost{Body: "Pull request checks are blocked."},
		// The row an older daemon's rescue message queued, which still decodes and round-trips.
		MessagePost{Body: "The full list is in this document: dispatch://LEGION-208/artifact/rescue-pod-9d3f0c7a",
			Artifact: &MessageArtifact{Name: "rescue-pod-9d3f0c7a", Content: "```\nbranch legion/LEGION-208-rescue\n```\n"}},
		Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tests passed", Version: 4, Reason: "these checks do not pass at head: k1: no (fail)",
			Head: "head", Failing: []FailingCheck{{Check: "k1", State: "no", Reason: "fail"}, {Check: "k2", State: "unknown"}}},
		Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tests passed", Reason: "the move waits for the states of k1 at head",
			Head: "head", WaitsFor: "checks", Waiting: []string{"k1"}},
		Notice{Kind: "phase-finished", Role: "checker", Phase: phase.Step, Summary: "Check failed", Verdict: "fail"},
		ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "escalated"},
		Notice{Kind: "worker-died", Role: claim.RoleImplementer, Phase: phase.Implementing, Failure: &NoticeFailure{
			Cause: "died", Detail: "the implementer's process died while its task was outstanding",
			LaunchFailures: FailureBudget{Count: 1, Limit: 3}, Deaths: FailureBudget{Count: 3, Limit: 3},
			PromptFailures: FailureBudget{Limit: 3}, PromptRetires: FailureBudget{Limit: 2}}},
		ControllerNotice{Kind: TickNotice, OpenCapabilities: []string{"secrets", "resource-limits"}},
		ControllerNotice{Kind: UpdateStalledNotice, Reason: "the round has waited 4h0m0s", Update: &UpdateStalled{
			Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Reasons: "image ghcr.io/cybermonklabs/legion-worker:v1, now ghcr.io/cybermonklabs/legion-worker:v2",
			Waiting: []UpdateWaiting{{Claim: "legion-LEGION-208-implementer", Role: claim.RoleImplementer, State: "failed"}},
		}},
		ControllerNotice{Kind: AgentQuestionNotice, Role: claim.RoleTester, Reason: "not_answered", Question: &AgentQuestion{
			ID: "q-1", Issue: "LEGION-208", Session: "ses_tester", Asker: "user:person", Ref: "dispatch://LEGION-208/message/m-1", Text: "Is PR 7 green?",
		}},
		// A question whose answer merged with gh before it passed model_calls names the merge, and
		// a comment the daemon stopped during, whose exit gh never answered.
		ControllerNotice{Kind: AgentQuestionNotice, Role: claim.RoleTester, Reason: "model_calls", Question: &AgentQuestion{
			ID: "q-2", Issue: "LEGION-208", Session: "ses_tester", Asker: "user:person", Ref: "dispatch://LEGION-208/message/m-2", Text: "Merge PR 7?",
			Writes: []AgentQuestionWrite{
				{Seq: 1, Command: "pr merge", Repository: "acme/widgets", Exit: new(int)},
				{Seq: 2, Command: "api POST repos/acme/widgets/issues/7/comments", Repository: "acme/widgets"},
			},
		}},
		Notice{Kind: AgentDecisionNotice, Role: claim.RoleTester, AgentDecision: &AgentDecision{
			ID: "dispatch:34", Issue: "LEGION-209", Session: "ses_tester", Asker: "user:person", Ref: "dispatch://LEGION-209/ask/a-1", Text: "Selected: B",
		}},
		ControllerNotice{Kind: AgentDecisionNotice, Role: claim.RoleTester, AgentDecision: &AgentDecision{
			ID: "dispatch:c-9", Issue: "LEGION-209", Session: "ses_tester", Asker: "user:person", Ref: "dispatch://LEGION-209/comment/c-9", Text: "Use B.",
		}},
		ControllerNotice{Kind: ProviderErrorsNotice, Role: claim.RoleImplementer,
			Reason: "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"},
		ControllerNotice{Kind: TreeStalledNotice, Reason: "LEGION-208 has stopped. The tree has been quiet for 7.0 hours."},
		ControllerNotice{Kind: ArchitectStalledNotice, Role: claim.RoleArchitect,
			Reason: ArchitectTookNothing.Words() + ": the task of phase entry 1 was first queued to the architect's claim of LEGION-208"},
		ControllerNotice{Kind: MemoryGuardKillNotice, Role: claim.RoleController,
			Reason: "The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: `python3` (pid 4242)"},
		ControllerNotice{Kind: ProjectPausedNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, At: now,
			Reason: "the model provider is down"}},
		ControllerNotice{Kind: ProjectResumedNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, At: now.Add(time.Hour)}},
		ControllerNotice{Kind: IntakeGaveUpNotice, Count: 3, GiveUps: []NoticeGiveUp{
			{ID: 41, Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-208.issue.updated"},
			{ID: 42, Consumer: "legion-go-LEGION-wake", Subject: "notifications.legion.LEGION.wake"}}},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Task: "Write the spec."},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 3, Phase: phase.Reviewing, News: true},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, News: true},
		DesignNewsReconcile{},
		SuperviseRequest{Op: "pause_stop", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Pause: 7},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "a wake", WakeKind: pods.WakeChecks},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "a wake", WakeKind: pods.WakeChecks,
			WakeDetail: "head1 failed build"},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "a followed topic's wake",
			WakeKind: pods.WakeFollowedTopic, WakeDetail: "notifications.team.x"},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, WakeKind: pods.WakePause, Pause: 7},
		// The wake of a tree root's architect its own exit suspended (workflow's listenerWakeExited).
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Task: "Your session ended on its own.",
			WakeKind: pods.WakeRoleMessage, WakeDetail: "legion.legion.LEGION-208.architect", ExitWake: true},
		// The same wake with no task: accepted, as long as it is not also marked as a first message's
		// start (TestNewOutboxRowRefusesInvalidPayloads, "an exit wake marked as a first message's start").
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3,
			WakeKind: pods.WakeRoleMessage, WakeDetail: "legion.legion.LEGION-208.architect", ExitWake: true},
		GateSeed{ArtifactID: "artifact-208", Version: 4},
		PendingBasisSeed{Step: DesignStepSpec, ArtifactID: "artifact-208", BasisArtifactID: "artifact-100", BasisVersion: 3, Ask: "ask-100",
			Generation: 2, RegisteredAt: now.Add(-time.Hour + 123*time.Microsecond)},
		ReparentSeed{Parent: "LEGION-301", Tree: "LEGION-300", Ran: "it ran as a tree of its own from 2026-11-01"},
		Notice{Kind: "basis-changes-requested", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-100/spec", Reason: "name the rollback path"},
		Notice{Kind: BranchRefusedNotice, Role: claim.RoleArchitect,
			Reason: "Legion could not create branch legion/LEGION-208 on GitHub, and this create is not retried. Ask a person to fix the refusal."},
		LingerClose{Generation: 7},
		WorkspaceRemove{Linger: 3},
		GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{DesignStepCriteria, DesignStepSpec}},
		DesignGatesPublish{Issue: "LEGION-208", Gates: []DesignGateDocument{{Step: DesignStepCriteria, ArtifactID: "artifact-criteria", Holds: new(false)}, {Step: DesignStepSpec, ArtifactID: "artifact-208", Holds: new(true)}}, Open: new(false)},
		RoleHoldersPublish{Issue: "LEGION-208"},
		// The move out of the workflow's release, and the release of a session the daemon left
		// behind, which names that session (store's putClaim queues it).
		ClaimRelease{},
		ClaimRelease{Session: "ses-1"},
		IssueBranch{Generation: 2},
		// The merge's close of the other tasks' pull requests (workflow's closeOtherTaskPullRequests),
		// and the close of a removed task's pull request and the removal of its working copy, which
		// the workflow no longer queues and the outbox still runs.
		TaskPullRequestsClose{Generation: 2, Numbers: []int{41, 43}, Comment: "Merged in #42."},
		TaskPullRequestsClose{Generation: 3, Numbers: []int{44}, Comment: "Task c was removed from the plan."},
		TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b"},
		TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b.2"},
		IssueBranch{Generation: 4, From: &BranchFrom{Base: "main", MergedHead: strings.Repeat("a", 40)}},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RolePlanner, Generation: 4, Phase: phase.Planning, Task: "Plan the next change.",
			StartAt: &StartAt{Bookmark: "legion/LEGION-208", Base: "main"}},
		CloseRead{Generation: 3},
		CloseWaitPublish{Generation: 3},
		MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "issue.updated todo by user:a-person"},
		MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "issue.updated todo by a-person", Person: "a-person"},
		MergeRead{Issue: "LEGION-208", Generation: 3, Requester: claim.RoleController, Request: "set_status todo",
			Progress: MergeReadProgress{Stage: MergeReadStageCandidates, Cursor: "https://api.github.com/repositories/1/commits/c0de/pulls?page=2",
				Resolved: "acme/widgets",
				Bases:    []MergeReadBase{{Repo: "acme/widgets", SHA: "c0de", Source: MergeReadSourceResults, Done: true}},
				Candidates: []MergeReadCandidate{{Repo: "acme/widgets", Number: 41, Source: MergeReadSourceLink,
					Answer: &MergeReadAnswer{Merged: true, Names: true, Head: "h1", SHA: "c0de", Base: "main", MergedAt: now}}},
				Attempts: 4, Failures: 1, Cause: "502 Bad Gateway", RetryAt: now.Add(time.Minute), Reserved: true, Uncertain: 1,
				MetadataReads: 1, Refreshes: 2, RefreshesRead: 1}},
		SuperviseRequest{Op: "issue_close", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Reason: "LEGION-209 is done"},
		IssueSuspend{Tree: "LEGION-208", Generation: 3, TreeGeneration: 7},
		// A release's workspace check, and a left pod's close's, which names the roles it closes and
		// the newest turn start of the pass that queued it (IssueWorkspaceCheck.TurnStart).
		IssueWorkspaceCheck{Tree: "LEGION-208", Generation: 3, TreeGeneration: 7, Role: claim.RoleImplementer},
		IssueWorkspaceCheck{Tree: "LEGION-208", Generation: 3, TreeGeneration: 7, Role: claim.RolePlanner,
			CloseRoles: []claim.Role{claim.RolePlanner}, TurnStart: now.Add(-40 * time.Minute)},
		// The stop and the Sandbox suspension that close queues after a clean read carry the same
		// moment (SuperviseRequest.TurnStart, IssueSuspend.TurnStart), and the zero moment where no
		// claim had had a turn: a fence any turn passes, which is no fence at all only where the row
		// names none.
		SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RolePlanner, Generation: 3,
			Reason: "LEGION-209 left the workflow", TurnStart: new(now.Add(-40 * time.Minute))},
		SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RolePlanner, Generation: 3,
			Reason: "LEGION-209 left the workflow", TurnStart: new(time.Time{})},
		IssueSuspend{Tree: "LEGION-208", Generation: 3, TreeGeneration: 7, TurnStart: new(now.Add(-40 * time.Minute))},
		IssueSuspend{Tree: "LEGION-208", Generation: 3, TreeGeneration: 7, TurnStart: new(time.Time{})},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "Production check of LEGION-208", CheckLook: 2, CheckOpenedAt: now},
		// The start of a look carries the look's id, which its task gives; the boot's new task of a
		// look that is open already carries it with the reissue mark.
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "Production check of LEGION-208",
			CheckLook: 2, CheckOpenedAt: now, LookID: "LOOKIDOFLOOKTWOOFTHECHECK"},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "Production check of LEGION-208",
			CheckLook: 2, CheckOpenedAt: now, LookID: "LOOKIDOFLOOKTWOOFTHECHECK", LookReissue: true},
		// The end of a look's task, after the look ended with the role's report and after it ended
		// with none.
		SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, CheckLook: 2, CheckOpenedAt: now, Reported: true},
		SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, CheckLook: 1, CheckOpenedAt: now},
		CheckWakeDue{Look: 2, OpenedAt: now, WakeAt: now.Add(2 * time.Hour), Reason: "the tester's own wake"},
		CheckWakeDue{Look: 3, Reason: "a look nobody reported"},
		CheckWakeDue{Look: 2, OpenedAt: now, Reason: "the check's start hold cleared", RecheckHold: true},
		CheckLook{Look: 2, OpenedAt: now},
		CheckLook{Look: 1},
		CheckBound{},
		// A retro Legion runs after a close: the implementer's start of the run it is of, which carries
		// no phase and no entry; the wake of the root architect while such a retro is open in its
		// tree, a start with a wake kind; and the retro's bound, due 24 hours after its start.
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "Continue Closed. Issue: LEGION-208. Phase: retro.", RetroRun: 3},
		SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Task: "A finding of the retro waits on your role topic.", WakeKind: pods.WakeRoleMessage, RetroWake: true},
		RetroBound{Generation: 3},
		RoleMessage{Role: "legion.sjawhar-legion.LEGION-208.implementer", Body: "Pull request #42: CI settled at c0de: unit failed."},
		PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren,
			Reason: "the admission pass stopped the tester's testing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"},
		// The move dropped a merge forward that had not landed, which the message names.
		PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren,
			Reason:       "the admission pass stopped the tester's testing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)",
			MergeForward: &DroppedMergeForward{Head: "c0de", Base: "main", Role: claim.RoleImplementer}},
		SuperviseRequest{Op: "retire_task", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 2, Phase: phase.Implementing, Entry: 3},
		HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing,
			Count: 3, Counts: map[string]int{"testing-implementing": 1, "reviewing-implementing": 3},
			PullRequest: "sjawhar/legion#42", Prompt: "Read the reviewer's thread before you write anything."},
		HookPrompt{Hook: "slow-review", Role: claim.RoleReviewer, From: phase.Accepting, To: phase.Reviewing,
			Count: 2, Counts: map[string]int{"accepting-reviewing": 2}, Prompt: "Say what the round missed."},
		CapPrompt{Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", Body: "Input task b passed its attestation at head h2."},
		UpdateAsk{Role: claim.RoleTester, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "The daemon must replace the pod that runs this issue's roles."},
		// The architect's process runs in the pod too, so its ask is a row like a worker's.
		UpdateAsk{Role: claim.RoleArchitect, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "The daemon must replace the pod that runs this issue's roles."},
		MergeQueueRead{Number: 42, Head: "c0de"},
		MergeQueueRemoval{Number: 42, Head: "c0de"},
		MergeQueueRemoval{Number: 42, Head: "c0de", Unread: true},
		ConflictConfirm{Number: 42, Head: "c0de", FirstReadAt: now.Add(-time.Minute)},
		ForwardMergeRead{ID: "observation", Generation: 1, Repo: "acme/widgets", Number: 42, BaseBranch: "main", From: "c0de", Head: "d00d"},
		ForwardMergeRead{ID: "unapproved", Generation: 1, Repo: "acme/widgets", Number: 42, BaseBranch: "main", Head: "d00d"},
		MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing, PullRequest: 42, Why: ConflictCheckNotGreen},
		// The ask of required-check-not-green names the required checks with no pass on the head.
		MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing, PullRequest: 42,
			Why: ConflictCheckNotGreen, Checks: []string{"ci", "lint"}},
		// In merging the merger is asked (cybermonklabs/legion#4979); the hold to the merger above is a
		// row a daemon before it queued, which still reads after the upgrade.
		MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Merging, PullRequest: 42, Why: ConflictMergeNext},
		MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Merging, PullRequest: 42, Why: ConflictMergeNext},
		MergeForwardMessage{Role: claim.RoleTester, Step: MergeForwardLanded, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: ConflictRulesUnread},
		// A stored review row still reads, though nothing writes one (MergeForwardReview).
		MergeForwardMessage{Role: claim.RoleReviewer, Step: MergeForwardReview, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Retro, PullRequest: 42},
		// Each payload that names a pull request by its number names its repository too, and the
		// release before's row, with none, round-trips above.
		MergeQueueRead{Repo: "acme/gadgets", Number: 42, Head: "c0de"},
		MergeQueueRemoval{Repo: "acme/gadgets", Number: 42, Head: "c0de"},
		ConflictConfirm{Repo: "acme/gadgets", Number: 42, Head: "c0de", FirstReadAt: now.Add(-time.Minute)},
		// The read a testing move asks for, and the bound of its wait, which names no pull request
		// where the task has none.
		TestingHeadRead{TestingWait{Task: "default", Entry: 2, CompletedAt: now.Add(-time.Minute), Record: "test-1", Serial: 3, Tested: "c0de",
			Repo: "acme/gadgets", Number: 42}},
		TestingWaitBound{TestingWait{Task: "default", Entry: 2, CompletedAt: now.Add(-time.Minute), Record: "test-1", Serial: 0, Tested: "c0de"}},
		MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Implementing,
			Repo: "acme/gadgets", PullRequest: 42, Why: ConflictCheckNotGreen},
		PullRequestLinkRead{Repo: "acme/gadgets", Number: 7},
		// The read a clear of the issue's generation queues carries its mark.
		PullRequestLinkRead{Repo: "acme/gadgets", Number: 7, Cleared: true},
		PullRequestBranchRead{Generation: 1, Repo: "acme/gadgets", Number: 7, Branches: []string{"legion/LEGION-208"}},
		AgentMessage{Role: claim.RoleImplementer, Session: "ses_implementer", Text: "user:person@example.com sent you, in a Dispatch message on LEGION-208:\nThanks, that settles it."},
		// A message that carries the person's decision on the agent's ask names it.
		AgentMessage{Role: claim.RoleImplementer, Session: "ses_implementer", Text: "user:person@example.com sent you, in the answer to your ask:\nSelected: B",
			Decision: &AgentMessageDecision{ID: "dispatch:34", Asker: "user:person@example.com", Ref: "dispatch://LEGION-208/ask/a-1", Text: "Selected: B",
				Answered: true, AskKind: AskQuestion, AskIssue: "LEGION-208"}},
		// The state rows' values are raw JSON, which the jsonb column hands back in its own
		// written, so the comparison below holds them byte for byte.
		StateChange{Project: "LEGION", Run: stateRun, Issue: "LEGION-208", Changes: []StateFieldChange{
			{Field: StateFieldPhase, Old: json.RawMessage(`null`), New: json.RawMessage(`"planning"`)},
			{Field: StateFieldSlot, Old: json.RawMessage(`null`), New: json.RawMessage(`3`)},
			{Field: StateFieldClaim, Role: claim.RoleImplementer, Old: json.RawMessage(`"launching"`), New: json.RawMessage(`"working"`)},
		}},
		StateAdmission{Project: "LEGION", Run: stateRun, Admission: json.RawMessage(`{}`)},
		StateBoot{Project: "LEGION", Run: stateRun, Settings: json.RawMessage(`{}`), SchemaVersion: 20261126163320},
		GatewayClass{Issue: "LEGION-208"},
		GatewayClass{Issue: "LEGION-208", SandboxUID: "uid-sandbox-1"},
		GatewayClass{Controller: true, SandboxUID: "uid-sandbox-controller"},
		GatewayClass{Sandbox: "legion-legion-unmapped", SandboxUID: "uid-sandbox-unmapped"},
	}
	for _, payload := range payloads {
		t.Run(string(payload.OutboxKind()), func(t *testing.T) {
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			row, err := NewOutboxRow("LEGION-208", payload, now)
			if err != nil {
				t.Fatalf("NewOutboxRow: %v", err)
			}
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.Enqueue(ctx, tx, row))
			})
			var claimed OutboxRow
			inTx(t, st, func(tx pgx.Tx) {
				rows, err := records.DueRows(ctx, tx, "LEGION", "", nil, now)
				must(t, err)
				if len(rows) != 1 {
					t.Fatalf("DueRows = %#v, want one row", rows)
				}
				var ok bool
				claimed, ok, err = records.ClaimRow(ctx, tx, rows[0].ID, now, time.Minute)
				must(t, err)
				if !ok {
					t.Fatalf("ClaimRow of the one due row claimed nothing")
				}
			})
			got, err := DecodeOutboxPayload(claimed)
			if err != nil {
				t.Fatalf("DecodeOutboxPayload: %v", err)
			}
			if !reflect.DeepEqual(got, payload) {
				t.Fatalf("payload = %#v, want %#v", got, payload)
			}
		})
	}
}

// Every branch row is built by IssueBranchOf. A generation that is a next change of the issue
// (Issue.NextChange) starts its branch at the base of the merge the change starts from, the newest
// merge of the run in the issue's own repository (Issue.NextChangeStart), and names that merge's
// head. Any other generation carries no start: the first run of the issue, a generation after a
// next change ended, and a next change whose start merge names no merge. A working copy's start
// on anything but a supervise start is refused.
func TestTheBranchRowOfANextChangeCarriesFrom(t *testing.T) {
	merge := Merge{Number: 41, Head: strings.Repeat("a", 40), SHA: strings.Repeat("b", 40), Base: "release/v7", Repo: "acme/widgets"}
	for _, tc := range []struct {
		name  string
		issue Issue
		want  IssueBranch
	}{
		{"a next change", Issue{Key: "ACME-1", Generation: 4, NextChange: 4, NextChangeStart: merge},
			IssueBranch{Generation: 4, From: &BranchFrom{Base: "release/v7", MergedHead: merge.Head}}},
		{"the first run", Issue{Key: "ACME-1", Generation: 1}, IssueBranch{Generation: 1}},
		{"a generation after a next change", Issue{Key: "ACME-1", Generation: 5, NextChange: 4, Merge: merge}, IssueBranch{Generation: 5}},
		{"a merged issue that runs no next change", Issue{Key: "ACME-1", Generation: 4, Merge: merge}, IssueBranch{Generation: 4}},
		{"a next change whose start merge names no merge", Issue{Key: "ACME-1", Generation: 4, NextChange: 4}, IssueBranch{Generation: 4}},
	} {
		if got := IssueBranchOf(tc.issue); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: IssueBranchOf = %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if _, err := NewOutboxRow("ACME-1", SuperviseRequest{Op: "suspend", Tree: "ACME-1", Role: claim.RolePlanner, Generation: 4,
		StartAt: &StartAt{Bookmark: "legion/ACME-1", Base: "main"}}, time.Now()); err == nil {
		t.Error("a suspend that names where the working copy starts was taken, want it refused")
	}
	if _, err := NewOutboxRow("ACME-1", SuperviseRequest{Op: "start", Tree: "ACME-1", Role: claim.RolePlanner, Generation: 4,
		StartAt: &StartAt{Bookmark: "legion/ACME-1"}}, time.Now()); err == nil {
		t.Error("a start whose working copy names no base was taken, want it refused")
	}
}

func TestExpediteOutboxReportsWhetherItMovedARow(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC)
	row, err := NewOutboxRow("LEGION-208", MessagePost{Body: "A row to wake."}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("make the row: %v", err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		id, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		row.ID = id
		moved, err := records.ExpediteOutbox(ctx, tx, row, now)
		must(t, err)
		if !moved {
			t.Fatalf("first expedite of a row due at %s = not moved, want moved", row.NextAt)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		moved, err := records.ExpediteOutbox(ctx, tx, row, now)
		must(t, err)
		if moved {
			t.Fatalf("second expedite of the row at %s = moved, want not moved", now)
		}
	})
}

// Every kind of status row has a constructor of its own, and no constructor leaves Kind empty:
// the kind is the one thing a row cannot be queued without (validateOutboxPayload refuses a write
// without one), so a kind nothing builds has no way into the outbox at all. The table is read
// against StatusRowKinds rather than written out, so a kind added to that list and given no
// constructor fails here.
func TestEveryStatusRowKindHasAConstructorThatSetsIt(t *testing.T) {
	built := map[StatusRowKind]StatusWrite{
		OrdinaryStatusRow:       OrdinaryStatusWrite("testing", "in_progress", ""),
		PersonHandoverStatusRow: PersonHandoverStatusWrite("todo", "triage"),
		ReassertStatusRow:       ReassertStatusWrite("in_progress", "done", 7),
		HandOverStatusRow:       HandOverStatusWrite("todo", "in_progress", "LEGION-200", 3),
		CloseStatusRow:          CloseStatusWrite("done", "in_progress", "merged", 7),
		NextChangeStatusRow:     NextChangeStatusWrite("todo", "testing"),
	}
	if len(built) != len(StatusRowKinds) {
		t.Fatalf("%d constructors for the %d kinds of StatusRowKinds: one of them builds a kind the list does not name",
			len(built), len(StatusRowKinds))
	}
	for _, kind := range StatusRowKinds {
		write, ok := built[kind]
		if !ok {
			t.Fatalf("status row kind %q has no constructor here: give the kind one, and this test its line", kind)
		}
		if write.Kind != kind {
			t.Fatalf("the constructor of %q built a write of kind %q, want it to set its own kind", kind, write.Kind)
		}
		if err := validateOutboxPayload("LEGION-208", write); err != nil {
			t.Fatalf("the write the constructor of %q built was refused: %v", kind, err)
		}
	}
}

// A person's handover is one dispatch_status row of kind PersonHandoverStatusRow: while it is
// pending, the issue has a person's handover pending, and no second row is queued for it. The
// workflow's other status rows suppress nothing, so a hand-over row (also a todo) on another
// issue, and an ordinary todo on the same issue, count for nothing; a finished row is deleted, so
// once the person's handover is gone nothing is pending.
func TestPersonHandoverPendingCountsOnlyMarkedStatusRows(t *testing.T) {
	now := time.Date(2026, 10, 14, 17, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	enqueue := func(issue string, payload OutboxPayload) {
		t.Helper()
		row, err := NewOutboxRow(issue, payload, now)
		if err != nil {
			t.Fatalf("NewOutboxRow: %v", err)
		}
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.Enqueue(ctx, tx, row))
		})
	}
	pending := func(issue string) bool {
		t.Helper()
		var got bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			got, err = records.PersonHandoverPending(ctx, tx, issue)
			must(t, err)
		})
		return got
	}

	enqueue("LEGION-208", PersonHandoverStatusWrite("todo", "triage"))
	enqueue("LEGION-209", HandOverStatusWrite("todo", "backlog", "LEGION-200", 3))
	enqueue("LEGION-210", OrdinaryStatusWrite("todo", "triage", ""))
	enqueue("LEGION-210", ControllerNotice{Kind: TriageNotice})

	if !pending("LEGION-208") {
		t.Fatalf("PersonHandoverPending(LEGION-208) = false, want true while its marked row is in the outbox")
	}
	if pending("LEGION-209") {
		t.Fatalf("PersonHandoverPending(LEGION-209) = true, want false for an issue whose only pending row is a hand-over")
	}
	if pending("LEGION-210") {
		t.Fatalf("PersonHandoverPending(LEGION-210) = true, want false for an unmarked todo and a triage wake")
	}
	if pending("LEGION-211") {
		t.Fatalf("PersonHandoverPending(LEGION-211) = true, want false for an issue with no row")
	}

	inTx(t, st, func(tx pgx.Tx) {
		rows, err := records.DueRows(ctx, tx, "LEGION", "LEGION-208", nil, now)
		must(t, err)
		if len(rows) != 1 || rows[0].Kind != OutboxKindDispatchStatus {
			t.Fatalf("DueRows of LEGION-208 = %#v, want the one marked row", rows)
		}
		claimed, ok, err := records.ClaimRow(ctx, tx, rows[0].ID, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatalf("ClaimRow of the marked row claimed nothing")
		}
		must(t, records.FinishOutbox(ctx, tx, claimed.ID, claimed.LeaseToken))
	})
	if pending("LEGION-208") {
		t.Fatalf("PersonHandoverPending(LEGION-208) = true after its row finished, want false")
	}
}

// Every kind the outbox stores runs on exactly one lane, and LaneOf names the lane whose kinds
// list it: a kind on neither lane would be queued and never run, one on both would run twice over.
// The kinds and the lanes named here are this test's own, the oracle, and the kinds are read from
// the outbox's own lanes (OutboxLanes): a lane added there with its kinds and not named here fails
// both the count of lanes and the count of kinds.
func TestEveryOutboxKindIsInExactlyOneLane(t *testing.T) {
	records := []OutboxKind{OutboxKindStepRecord, OutboxKindPlanRecord, OutboxKindAttestationRecord}
	every := append(records, OutboxKindDispatchStatus, OutboxKindDispatchMessage, OutboxKindNotice, OutboxKindControllerNotice, OutboxKindSupervise,
		OutboxKindGateSeed, OutboxKindPendingBasisSeed, OutboxKindReparentSeed, OutboxKindLingerClose, OutboxKindIssueSuspend, OutboxKindWorkspaceRemove, OutboxKindIssueBranch, OutboxKindTaskBranch, OutboxKindTaskPullRequestsClose, OutboxKindTaskCopyRemove,
		OutboxKindCheckWake, OutboxKindCheckLook, OutboxKindCheckBound, OutboxKindRoleMessage, OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindCapPrompt, OutboxKindUpdateAsk,
		OutboxKindIssueBundle, OutboxKindIssueRelease, OutboxKindGatedStepsPublish, OutboxKindProjectControllerPublish, OutboxKindClaimRelease, OutboxKindDesignGatesPublish,
		OutboxKindMergeQueueRead, OutboxKindMergeQueueRemoval, OutboxKindDesignChanges, OutboxKindRoleHoldersPublish,
		OutboxKindConflictConfirm, OutboxKindTestingHeadRead, OutboxKindTestingWaitBound, OutboxKindCheckStatesRead, OutboxKindMergeForward,
		OutboxKindPullRequestLinkRead, OutboxKindPullRequestBranchRead, OutboxKindStackedCarryRead,
		OutboxKindAgentMessage, OutboxKindCloseRead, OutboxKindCloseWaitPublish, OutboxKindMergeRead, OutboxKindForwardMergeRead,
		OutboxKindStateChange, OutboxKindStateAdmission, OutboxKindStateBoot, OutboxKindRetroBound, OutboxKindWaitDue, OutboxKindCoreOutage,
		OutboxKindCorePoint, OutboxKindGatewayClass, OutboxKindWorkerEvent)
	oracle := []OutboxLane{LaneBoard, LaneClaim, LaneCorePoint, LaneDocuments, LaneGatewayClass, LaneLifecycle, LaneRecord, LaneRoleMessage, LaneState, LaneWorker}
	if got := OutboxLanes(); !reflect.DeepEqual(got, oracle) {
		t.Errorf("OutboxLanes() = %v, want the lanes %v in name order", got, oracle)
	}
	lanes := map[OutboxKind][]OutboxLane{}
	for _, lane := range OutboxLanes() {
		for _, kind := range LaneKinds(lane) {
			lanes[kind] = append(lanes[kind], lane)
		}
	}
	for _, kind := range every {
		if len(lanes[kind]) != 1 {
			t.Errorf("%s is on lanes %v, want exactly one", kind, lanes[kind])
			continue
		}
		if got := LaneOf(kind); got != lanes[kind][0] {
			t.Errorf("LaneOf(%s) = %s, want %s, the lane that lists it", kind, got, lanes[kind][0])
		}
	}
	if len(lanes) != len(every) {
		t.Errorf("the lanes list %d kinds, want the %d the outbox stores", len(lanes), len(every))
	}
	if got := LaneKinds(LaneRecord); !slices.Equal(got, records) {
		t.Errorf("LaneKinds(%s) = %v, want %v", LaneRecord, got, records)
	}
	// A retro's bound ends a retro in order with the starts and stops of its issue, as a production
	// check's rows do, so it runs on the lifecycle lane.
	if got := LaneOf(OutboxKindRetroBound); got != LaneLifecycle {
		t.Errorf("LaneOf(%s) = %q, want %q", OutboxKindRetroBound, got, LaneLifecycle)
	}
	// A gateway-class mark patch runs on its own lane so it waits behind no launch, suspend or seed
	// of the lifecycle lane.
	if got := LaneOf(OutboxKindGatewayClass); got != LaneGatewayClass {
		t.Errorf("LaneOf(%s) = %q, want %q", OutboxKindGatewayClass, got, LaneGatewayClass)
	}
	if got := LaneKinds(LaneGatewayClass); !reflect.DeepEqual(got, []OutboxKind{OutboxKindGatewayClass}) {
		t.Errorf("LaneKinds(%s) = %v, want [%s]", LaneGatewayClass, got, OutboxKindGatewayClass)
	}
	// A point of an obligation must be applied within the runner's allowance of its time, so it
	// runs on a lane of its own, behind no start and no notice of its issue.
	if got := LaneKinds(LaneCorePoint); !reflect.DeepEqual(got, []OutboxKind{OutboxKindCorePoint}) {
		t.Errorf("LaneKinds(%s) = %v, want the core_point kind alone", LaneCorePoint, got)
	}
	if lane := LaneOf("unsupported"); lane != "" {
		t.Errorf("LaneOf of a kind that is not one = %q, want none", lane)
	}
	if kinds := LaneKinds("fast"); kinds != nil {
		t.Errorf("LaneKinds of a lane that is not one = %v, want nil", kinds)
	}
}

// Every kind the lanes run is decided here as held by a project's pause or not (decision 9 of
// dispatch://INFRA-3759), and the decision is the one list the outbox's claim reads (pauseHolds):
// a kind added to a lane, a new lane's among them (OutboxLanes), fails this test until somebody
// writes it below, held or not. "every row" is a kind the pause holds whole, "op start" the
// supervise kind, whose start alone launches a role, and "" a kind that runs through the pause: a
// stop, a write to Dispatch, a controller's notice.
func TestEveryOutboxKindIsHeldOrNotHeldByAPause(t *testing.T) {
	decided := map[OutboxKind]string{
		// Of the supervise ops only a start launches a role: a stop runs, and so does `retire_task`,
		// which takes back a stopped phase's task and starts no turn (dispatch://INFRA-3320), and so
		// does `retire_look`, which takes back an ended look's task and starts no turn either.
		OutboxKindSupervise:  "op start",
		OutboxKindNotice:     "every row",
		OutboxKindHookPrompt: "every row",
		// The review round cap's prompt goes to one agent of a task and wakes a released one, as a
		// hook prompt does.
		OutboxKindCapPrompt: "every row",
		// A phase-ended message goes to one role of the issue and wakes a released one, as a hook
		// prompt does (dispatch://INFRA-3320).
		OutboxKindPhaseEnded:        "every row",
		OutboxKindRoleMessage:       "every row",
		OutboxKindUpdateAsk:         "every row",
		OutboxKindMergeQueueRemoval: "every row",
		// A merge forward's message goes to one role of the issue and wakes a released one, as a
		// hook prompt does (main's dispatch://INFRA-4374).
		OutboxKindMergeForward: "every row",
		// A message for a released agent is to wake that agent, as a merge forward's message does.
		OutboxKindAgentMessage:     "every row",
		OutboxKindCheckWake:        "every row",
		OutboxKindCheckLook:        "every row",
		OutboxKindCheckBound:       "every row",
		OutboxKindControllerNotice: "",
		OutboxKindDispatchStatus:   "",
		OutboxKindDispatchMessage:  "",
		OutboxKindGateSeed:         "",
		// A pending-basis seed reads Dispatch and applies what it read as a fact, as the gate seed
		// does, and starts no turn (dispatch://INFRA-3320).
		OutboxKindPendingBasisSeed: "",
		// A re-parent seed reads Dispatch for a root's new parent and starts no turn
		// (dispatch://INFRA-3320).
		OutboxKindReparentSeed:             "",
		OutboxKindLingerClose:              "",
		OutboxKindIssueSuspend:             "",
		OutboxKindWorkspaceRemove:          "",
		OutboxKindIssueBranch:              "",
		OutboxKindTaskBranch:               "",
		OutboxKindIssueBundle:              "",
		OutboxKindIssueRelease:             "",
		OutboxKindGatedStepsPublish:        "",
		OutboxKindProjectControllerPublish: "", // A pause must not prevent controller revocation.
		OutboxKindClaimRelease:             "",
		OutboxKindDesignGatesPublish:       "",
		OutboxKindMergeQueueRead:           "",
		// The close of tasks' pull requests after the issue's merge, or after a version that removes
		// a task, writes GitHub as the implement App and launches no role and hands none a task.
		OutboxKindTaskPullRequestsClose: "",
		// The removal of a removed task's working copy deletes a directory of the daemon's host and
		// launches no role and hands none a task.
		OutboxKindTaskCopyRemove: "",
		// A conflict's second read reads the pull request from GitHub and starts no turn; the merge
		// forward its fact queues is held.
		OutboxKindConflictConfirm: "",
		// The read of the pull request a testing move waits on reads it from GitHub and applies what
		// it read as a fact, as the conflict's second read does, and starts no turn.
		OutboxKindTestingHeadRead: "",
		// The bound of a testing move's wait applies a fact, whose notice to the architect is a row of
		// its own, and starts no turn.
		OutboxKindTestingWaitBound: "",
		// The read of the state events of an issue's log that no boot read reads Dispatch and applies
		// each as a fact, and starts no turn: a move its facts decide starts a role only through a
		// supervise start, which the pause holds.
		OutboxKindCheckStatesRead: "",
		// The read of a pull request an issue links reads it from GitHub in its own repository and
		// applies what it read as a fact, as the conflict's second read does, and starts no turn.
		OutboxKindPullRequestLinkRead: "",
		// The read of the branches of an issue's tasks reads GitHub and applies what it read as a
		// fact, as the read of a linked pull request does, and starts no turn; the notice its fact
		// writes is held (dispatch://INFRA-5910 D5).
		OutboxKindPullRequestBranchRead: "",
		// The role-holders publication writes Dispatch the sessions that hold an issue's roles and
		// the project is paused changes those holders, which Dispatch should show. The pause's own
		// stops suspend as released, which keeps each holder, so they queue none.
		OutboxKindRoleHoldersPublish: "",
		// A step record writes Dispatch one start or one end of a step of an issue
		// (cybermonklabs/legion#4400) and starts no turn, so the pause lets it run as it does a
		// status write.
		OutboxKindStepRecord: "",
		// A plan record writes Dispatch the plan one run of an issue carries out (main's plan
		// ratings, contract 168) and starts no turn, so the pause lets it run as a step record.
		OutboxKindPlanRecord: "",
		// An attestation record writes Dispatch the verdict a step gave on a task's work and starts
		// no turn, so the pause lets it run as a step record.
		OutboxKindAttestationRecord: "",
		// The reconcile of a tree's news of its approved design reads Dispatch and writes the news
		// record, and starts no turn: the news reaches a role only through a news-only start, a
		// supervise start the pause holds (op start above), so the pause lets the reconcile run,
		// and at the resume each held start carries what it recorded.
		OutboxKindDesignChanges: "",
		// The read of an issue's checks for the judge of its close reads Dispatch and starts no
		// turn, and the document of what the close waits for is a write to Dispatch: the pause lets
		// both run, as it lets a status write.
		OutboxKindCloseRead:        "",
		OutboxKindCloseWaitPublish: "",
		// The read of whether a closed issue's work merged reads Dispatch and GitHub and applies
		// what it read as a fact, as the close read does, and starts no turn.
		OutboxKindMergeRead: "",
		// The Dispatch forward read records its answer without starting a turn.
		OutboxKindForwardMergeRead: "",
		// The stacked carry read reads GitHub and applies what it read as a fact, as the merge read
		// does, and starts no turn; the notice its fact may write is held.
		OutboxKindStackedCarryRead: "",
		// A retro's bound ends a retro nobody reported: a stop that starts no turn, so the pause lets
		// it run, as it lets a stop of any other kind.
		OutboxKindRetroBound: "",
		// The state events tell Dispatch what the daemon observes (dispatch://INFRA-3931) and
		// start no turn. A pause's own claim moves are state changes Dispatch must see, so the
		// pause holds none of them, and a paused project's state lane keeps publishing.
		OutboxKindStateChange:    "",
		OutboxKindStateAdmission: "",
		OutboxKindStateBoot:      "",
		OutboxKindWorkerEvent:    "",
		// A gateway-class row patches a Sandbox pod template's label and fencing counter and starts
		// no turn, so a project's pause never holds it.
		OutboxKindGatewayClass: "",
		// The time of a worker's declared wait hands that worker the task of its wait's time, or
		// wakes its released pod for it (workflow's waitDue): a wake of a role the pause stopped,
		// which waits for the resume as each task, notice and wake of such a role does, so the wait
		// stands through the pause and its time reaches the worker at the resume.
		OutboxKindWaitDue: "every row",
		// A core_outage opens or closes the project's one outage issue on Dispatch for an obligation
		// that stayed open; it starts no worker turn and is not in pauseHolds (outbox.go), so the
		// pause holds none of its rows and the escalation reaches Dispatch through the pause.
		OutboxKindCoreOutage: "",
		// A core_point applies one point of an obligation in the composed core and starts no turn:
		// the owner's notice it may queue is a notice, which the pause holds, and the pause holds
		// none of its rows.
		OutboxKindCorePoint: "",
	}
	for _, lane := range OutboxLanes() {
		for _, kind := range LaneKinds(lane) {
			if _, ok := decided[kind]; !ok {
				t.Errorf("%s runs on the %s lane and nobody decided whether a project's pause holds it: add it to pauseHolds or to this test as not held", kind, lane)
			}
		}
	}
	listed := map[OutboxKind]string{}
	for _, hold := range pauseHolds {
		if _, twice := listed[hold.kind]; twice {
			t.Errorf("pauseHolds names %s twice", hold.kind)
		}
		listed[hold.kind] = "every row"
		if hold.op != "" {
			listed[hold.kind] = "op " + string(hold.op)
		}
	}
	for kind, want := range decided {
		if got := listed[kind]; got != want {
			t.Errorf("a project's pause holds %s as %q, want %q", kind, got, want)
		}
	}
	for kind := range listed {
		if _, ok := decided[kind]; !ok {
			t.Errorf("pauseHolds names %s, which this test decides nothing of", kind)
		}
	}
}

func TestNewOutboxRowRefusesInvalidPayloads(t *testing.T) {
	now := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		payload OutboxPayload
		reason  string
	}{
		{name: "a status write of no kind", payload: StatusWrite{Status: "testing", ObservedStatus: "in_progress"}, reason: `unknown kind ""`},
		{name: "a status write of a kind nobody gave a rule", payload: StatusWrite{Kind: "escalation", Status: "testing", ObservedStatus: "in_progress"}, reason: `unknown kind "escalation"`},
		{name: "empty status", payload: StatusWrite{Kind: OrdinaryStatusRow}, reason: "empty status"},
		{name: "a reason on a re-assertion", payload: StatusWrite{Kind: ReassertStatusRow, Status: "in_progress", ObservedStatus: "done", Reason: "set back"}, reason: "only a done write or the workflow's own move does"},
		{name: "a reason on a hand-over", payload: StatusWrite{Kind: HandOverStatusRow, Status: "todo", ObservedStatus: "in_progress", HandOverTree: "LEGION-200", HandOverLinger: 3, Reason: "handed over"}, reason: "only a done write or the workflow's own move does"},
		{name: "unknown notice", payload: Notice{Kind: "unknown"}, reason: "unknown notice kind"},
		{name: "a triage notice for an architect", payload: Notice{Kind: TriageNotice}, reason: "unknown notice kind"},
		{name: "a slot-free notice for an architect", payload: Notice{Kind: SlotFreeNotice}, reason: "unknown notice kind"},
		{name: "a todo notice for an architect", payload: Notice{Kind: TodoNotice}, reason: "unknown notice kind"},
		{name: "a tick notice for an architect", payload: Notice{Kind: TickNotice}, reason: "unknown notice kind"},
		{name: "an agent-question notice for an architect", payload: Notice{Kind: AgentQuestionNotice, Question: &AgentQuestion{ID: "q-1"}}, reason: "unknown notice kind"},
		{name: "an architect's notice carrying a question", payload: Notice{Kind: "held", Question: &AgentQuestion{ID: "q-1"}}, reason: "only a controller's agent-question notice does"},
		{name: "an agent-question notice without its question", payload: ControllerNotice{Kind: AgentQuestionNotice, Reason: "not_answered"}, reason: "carries a question only when"},
		{name: "another controller notice carrying a question", payload: ControllerNotice{Kind: TickNotice, Question: &AgentQuestion{ID: "q-1"}}, reason: "carries a question only when"},
		{name: "an agent-question notice naming no question", payload: ControllerNotice{Kind: AgentQuestionNotice, Question: &AgentQuestion{Issue: "LEGION-208"}}, reason: "names its question's id"},
		{name: "an agent-decision notice without its decision", payload: Notice{Kind: AgentDecisionNotice, Role: claim.RoleTester}, reason: "carries a decision only when"},
		{name: "an agent-decision controller notice without its decision", payload: ControllerNotice{Kind: AgentDecisionNotice}, reason: "carries a decision only when"},
		{name: "another notice carrying a decision", payload: Notice{Kind: "held", AgentDecision: &AgentDecision{ID: "dispatch:34"}}, reason: "carries a decision only when"},
		{name: "another controller notice carrying a decision", payload: ControllerNotice{Kind: AgentQuestionNotice, Question: &AgentQuestion{ID: "q-1"},
			AgentDecision: &AgentDecision{ID: "dispatch:34"}}, reason: "carries a decision only when"},
		{name: "an agent-decision notice naming no decision", payload: ControllerNotice{Kind: AgentDecisionNotice, AgentDecision: &AgentDecision{Issue: "LEGION-209"}}, reason: "names its decision's id"},
		{name: "a parked-decision notice for an architect", payload: Notice{Kind: ParkedDecisionNotice}, reason: "unknown notice kind"},
		{name: "a tree-stalled notice for an architect", payload: Notice{Kind: TreeStalledNotice}, reason: "unknown notice kind"},
		// The two wakes the controller's skill said to do nothing on (#4065):
		// the daemon writes neither kind any more, to anyone.
		{name: "an unslotted notice to the controller", payload: ControllerNotice{Kind: "unslotted", Reason: "LEGION-208 was in_progress"}, reason: "unknown controller notice kind"},
		{name: "an awaiting-person notice to the controller", payload: ControllerNotice{Kind: "awaiting-person", Reason: "LEGION-208 waits on a person"}, reason: "unknown controller notice kind"},
		{name: "an architect-stalled notice for an architect", payload: Notice{Kind: ArchitectStalledNotice}, reason: "unknown notice kind"},
		{name: "a memory-guard-kill notice for an architect", payload: Notice{Kind: MemoryGuardKillNotice, Role: claim.RoleController}, reason: "unknown notice kind"},
		{name: "an architect-stalled notice naming no arm", payload: ControllerNotice{Kind: ArchitectStalledNotice, Role: claim.RoleArchitect}, reason: "carries the reason that names its arm"},
		{name: "an actor on a phase-finished notice", payload: Notice{Kind: "phase-finished", Actor: "user:a"}, reason: "only a spec decision's does"},
		{name: "a ref on a child-status notice", payload: Notice{Kind: "child-status", Ref: "dispatch://LEGION-1/spec"}, reason: "only a spec decision's does"},
		{name: "a decision on a basis notice", payload: Notice{Kind: "basis-ended", Ref: "dispatch://LEGION-100/spec", Decision: DecisionDesignApproved}, reason: "only a parked-decision controller notice does"},
		{name: "a pending-basis seed of no step", payload: PendingBasisSeed{ArtifactID: "artifact-208", BasisArtifactID: "artifact-100", BasisVersion: 3, Ask: "ask-100", Generation: 2, RegisteredAt: now}, reason: "a pending-basis seed names"},
		{name: "a pending-basis seed of no request", payload: PendingBasisSeed{Step: DesignStepSpec, ArtifactID: "artifact-208", BasisArtifactID: "artifact-100", BasisVersion: 3, Generation: 2, RegisteredAt: now}, reason: "a pending-basis seed names"},
		{name: "a pending-basis seed of no version", payload: PendingBasisSeed{Step: DesignStepSpec, ArtifactID: "artifact-208", BasisArtifactID: "artifact-100", Ask: "ask-100", Generation: 2, RegisteredAt: now}, reason: "a pending-basis seed names"},
		{name: "a pending-basis seed of no generation", payload: PendingBasisSeed{Step: DesignStepSpec, ArtifactID: "artifact-208", BasisArtifactID: "artifact-100", BasisVersion: 3, Ask: "ask-100", RegisteredAt: now}, reason: "a pending-basis seed names"},
		{name: "a pending-basis seed of no registration", payload: PendingBasisSeed{Step: DesignStepSpec, ArtifactID: "artifact-208", BasisArtifactID: "artifact-100", BasisVersion: 3, Ask: "ask-100", Generation: 2}, reason: "a pending-basis seed names"},
		{name: "a re-parent seed of no parent", payload: ReparentSeed{Tree: "LEGION-300", Ran: "it ran as a tree of its own"}, reason: "a re-parent seed names"},
		{name: "a re-parent seed of no tree", payload: ReparentSeed{Parent: "LEGION-301", Ran: "it ran as a tree of its own"}, reason: "a re-parent seed names"},
		{name: "a re-parent seed of no reason", payload: ReparentSeed{Parent: "LEGION-301", Tree: "LEGION-300"}, reason: "a re-parent seed names"},
		{name: "a merge read of another issue", payload: MergeRead{Issue: "LEGION-209", Generation: 3, Requester: RequesterPerson, Request: "todo"}, reason: "names its row's issue"},
		{name: "a merge read of no generation", payload: MergeRead{Issue: "LEGION-208", Requester: RequesterPerson, Request: "todo"}, reason: "names the generation"},
		{name: "a merge read asked by a reviewer", payload: MergeRead{Issue: "LEGION-208", Generation: 3, Requester: claim.RoleReviewer, Request: "todo"}, reason: "asked by a person, the controller or an architect"},
		{name: "a merge read of no request", payload: MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: " "}, reason: "carries the text of the request"},
		{name: "a merge read of the controller that names a person", payload: MergeRead{Issue: "LEGION-208", Generation: 3, Requester: claim.RoleController,
			Request: "todo", Person: "a-person"}, reason: "names the person who asked only for a request of a person"},
		{name: "a merge read at no stage it runs", payload: MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "todo",
			Progress: MergeReadProgress{Stage: "guess"}}, reason: "stands at no stage it runs"},
		{name: "a merge read in no state it knows", payload: MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "todo",
			Progress: MergeReadProgress{State: "done"}}, reason: "is in no state it knows"},
		{name: "a merge read past its third failure", payload: MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "todo",
			Progress: MergeReadProgress{Failures: 4}}, reason: "counts 4 failed attempts"},
		{name: "a merge read's base of no commit", payload: MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "todo",
			Progress: MergeReadProgress{Bases: []MergeReadBase{{Repo: "acme/widgets", Source: MergeReadSourceResults}}}}, reason: "base names its repository"},
		{name: "a merge read's candidate of pull request 0", payload: MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "todo",
			Progress: MergeReadProgress{Candidates: []MergeReadCandidate{{Repo: "acme/widgets", Source: MergeReadSourceLink}}}}, reason: "candidate names its repository"},
		{name: "a decision on an architect's notice", payload: Notice{Kind: "design-approved", Decision: DecisionDesignApproved}, reason: "only a parked-decision controller notice does"},
		{name: "a root on an architect's notice", payload: Notice{Kind: "design-approved", Root: "LEGION-1"}, reason: "only a parked-decision controller notice does"},
		{name: "a review's document on a phase-finished notice",
			payload: Notice{Kind: "phase-finished", Artifact: "artifact-1"},
			reason:  "only a design-approved or design-changes-requested notice does"},
		{name: "a review's document on a carried gate's opening",
			payload: Notice{Kind: "carried-gate-opened", Version: 3, Actor: "user:a",
				Ref: "dispatch://LEGION-1/spec", Artifact: "artifact-1"},
			reason: "only a design-approved or design-changes-requested notice does"},
		{name: "a review's mark on a tick",
			payload: ControllerNotice{Kind: TickNotice, Review: EventMark{Seq: 7}},
			reason:  "relaying a design approval or changes request does"},
		{name: "a review's document on a held notice to the controller",
			payload: ControllerNotice{Kind: "held", Artifact: "artifact-1"},
			reason:  "relaying a design approval or changes request does"},
		{name: "a review's document on a relayed answer",
			payload: ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionAskAnswered,
				Root: "LEGION-1", Ref: "dispatch://LEGION-1/ask/a", Actor: "user:a",
				Artifact: "artifact-1"},
			reason: "relaying a design approval or changes request does"},
		{name: "a parked decision with no root", payload: ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionAskAnswered, Ref: "dispatch://LEGION-1/ask/a", Actor: "user:a"}, reason: "a parked-decision notice needs"},
		{name: "a parked decision with no ref", payload: ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionAskAnswered, Root: "LEGION-1", Actor: "user:a"}, reason: "a parked-decision notice needs"},
		{name: "a parked decision by no person", payload: ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionAskAnswered, Root: "LEGION-1", Ref: "dispatch://LEGION-1/ask/a", Actor: "session:s"}, reason: "a parked-decision notice needs"},
		{name: "a parked decision by an empty user", payload: ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionAskAnswered, Root: "LEGION-1", Ref: "dispatch://LEGION-1/ask/a", Actor: "user:"}, reason: "a parked-decision notice needs"},
		{name: "an unknown decision", payload: ControllerNotice{Kind: ParkedDecisionNotice, Decision: "ask-ignored", Root: "LEGION-1", Ref: "dispatch://LEGION-1", Actor: "user:a"}, reason: "a parked-decision notice needs"},
		{name: "a parked decision with no decision", payload: ControllerNotice{Kind: ParkedDecisionNotice, Root: "LEGION-1", Ref: "dispatch://LEGION-1/ask/a", Actor: "user:a"}, reason: "a parked-decision notice needs"},
		{name: "a decision on a slot-free wake", payload: ControllerNotice{Kind: SlotFreeNotice, Decision: DecisionAskAnswered}, reason: "only a parked-decision does"},
		{name: "an actor on a tick", payload: ControllerNotice{Kind: TickNotice, Actor: "user:a"}, reason: "only a parked-decision does"},
		{name: "a root on a held notice to the controller", payload: ControllerNotice{Kind: "held", Root: "LEGION-1"}, reason: "only a parked-decision does"},
		{name: "an update-stalled notice for an architect", payload: Notice{Kind: UpdateStalledNotice}, reason: "unknown notice kind"},
		{name: "an architect's notice carrying an update round", payload: Notice{Kind: "held", Update: &UpdateStalled{Round: "pod:9d3f0c7a"}}, reason: "only the controller's update-stalled notice does"},
		{name: "a failure record on a phase-finished notice", payload: Notice{Kind: "phase-finished", Failure: &NoticeFailure{Cause: "died"}}, reason: "only a held or a worker-died notice does"},
		{name: "a failing check on the reviewer's phase-finished notice", payload: Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing,
			Failing: []FailingCheck{{Check: "k1", State: "no", Reason: "fail"}}}, reason: "only the tester's phase-finished notice of testing does"},
		{name: "the checks a wait waits for on a held notice", payload: Notice{Kind: "held", Role: claim.RoleTester, Phase: phase.Testing, WaitsFor: "checks", Waiting: []string{"k1"}},
			reason: "only the tester's phase-finished notice of testing does"},
		{name: "a tested head on the implementer's phase-finished notice", payload: Notice{Kind: "phase-finished", Role: claim.RoleImplementer, Phase: phase.Implementing, Head: "head"},
			reason: "only the tester's phase-finished notice of testing does"},
		{name: "a failure record on a tick", payload: ControllerNotice{Kind: TickNotice, Failure: &NoticeFailure{Cause: "died"}}, reason: "only a held or a worker-died notice does"},
		{name: "a failure record on a held notice to the controller naming no cause", payload: ControllerNotice{Kind: "held", Failure: &NoticeFailure{Detail: "the pod did not start"}}, reason: "names the cause it failed under"},
		{name: "a failure record naming no cause", payload: Notice{Kind: "worker-died", Failure: &NoticeFailure{Detail: "the pod did not start"}}, reason: "names the cause it failed under"},
		{name: "an escalation's words on a worker-died notice", payload: Notice{Kind: "worker-died", Escalation: "a person should look at the runner"}, reason: "only a held notice of an escalation does"},
		{name: "an escalation's words on a held notice of no escalation", payload: Notice{Kind: "held", Escalation: "a person should look at the runner"}, reason: "only a held notice of an escalation does"},
		{name: "an escalation's words on a held notice to the controller of no escalation", payload: ControllerNotice{Kind: "held", Escalation: "a person should look at the runner"}, reason: "only a held notice of an escalation does"},
		{name: "a stopper on a held notice", payload: Notice{Kind: "held", StoppedBy: "legion-legion-legion-208-architect"}, reason: "only a task-stopped notice does"},
		{name: "a stopper on a held notice to the controller", payload: ControllerNotice{Kind: "held", StoppedBy: "legion-legion-legion-208-architect"}, reason: "only a task-stopped notice does"},
		{name: "a tick notice carrying an update round", payload: ControllerNotice{Kind: TickNotice, Update: &UpdateStalled{Round: "pod:9d3f0c7a"}}, reason: "carries an update round only when it is one"},
		{name: "an update-stalled notice carrying no update round", payload: ControllerNotice{Kind: UpdateStalledNotice}, reason: "carries an update round only when it is one"},
		{name: "an update-stalled notice with no claims", payload: ControllerNotice{Kind: UpdateStalledNotice, Update: &UpdateStalled{Round: "pod:9d3f0c7a"}}, reason: "requires its round and the claims it waits on"},
		{name: "an update-stalled notice with no round", payload: ControllerNotice{Kind: UpdateStalledNotice, Update: &UpdateStalled{Waiting: []UpdateWaiting{{Claim: "legion-LEGION-208-tester", State: "working"}}}}, reason: "requires its round and the claims it waits on"},
		{name: "a slot-free wake carrying held issues", payload: ControllerNotice{Kind: SlotFreeNotice, Held: []HeldIssue{{Issue: "LEGION-209", Reason: HeldDesignGate, HeldBy: []string{"LEGION-208"}}}}, reason: "carries held issues only when it is a tick"},
		{name: "a triage notice carrying held issues", payload: ControllerNotice{Kind: TriageNotice, Held: []HeldIssue{{Issue: "LEGION-209", Reason: HeldUnclassified}}}, reason: "carries held issues only when it is a tick"},
		{name: "a project-paused notice for an architect", payload: Notice{Kind: ProjectPausedNotice}, reason: "unknown notice kind"},
		{name: "a project-resumed notice for an architect", payload: Notice{Kind: ProjectResumedNotice}, reason: "unknown notice kind"},
		{name: "an architect's notice carrying a project pause", payload: Notice{Kind: "held", Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, At: now, Reason: "down"}}, reason: "only the controller's project-paused and project-resumed notices do"},
		{name: "a project-paused notice carrying no pause", payload: ControllerNotice{Kind: ProjectPausedNotice}, reason: "carries a project pause only when it is"},
		{name: "a project-resumed notice carrying no pause", payload: ControllerNotice{Kind: ProjectResumedNotice}, reason: "carries a project pause only when it is"},
		{name: "a tick carrying a project pause", payload: ControllerNotice{Kind: TickNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, At: now}}, reason: "carries a project pause only when it is"},
		{name: "a project-paused notice of no pause", payload: ControllerNotice{Kind: ProjectPausedNotice, Pause: &ProjectPause{By: PauseActor{Kind: PauseByOperator}, At: now, Reason: "down"}}, reason: "names its pause and when it was acted on"},
		{name: "a project-paused notice of no moment", payload: ControllerNotice{Kind: ProjectPausedNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, Reason: "down"}}, reason: "names its pause and when it was acted on"},
		{name: "a project-paused notice with no reason", payload: ControllerNotice{Kind: ProjectPausedNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, At: now, Reason: " \n"}}, reason: "names the reason the project was paused"},
		{name: "a project-resumed notice with a reason", payload: ControllerNotice{Kind: ProjectResumedNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, At: now, Reason: "fixed"}}, reason: "carries no reason; only a project-paused notice does"},
		{name: "a project-paused notice with its reason beside its pause", payload: ControllerNotice{Kind: ProjectPausedNotice, Reason: "down", Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator}, At: now, Reason: "down"}}, reason: "carries its reason in its pause"},
		{name: "a pause by the controller with no session", payload: ControllerNotice{Kind: ProjectPausedNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByController}, At: now, Reason: "down"}}, reason: "names the controller's session"},
		{name: "a pause by the operator with a session", payload: ControllerNotice{Kind: ProjectResumedNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: PauseByOperator, Session: "session-1"}, At: now}}, reason: "names no session"},
		{name: "a pause by someone else", payload: ControllerNotice{Kind: ProjectPausedNotice, Pause: &ProjectPause{ID: 7, By: PauseActor{Kind: "reviewer"}, At: now, Reason: "down"}}, reason: "is by the controller or the operator"},
		{name: "a pause's stop of no pause", payload: SuperviseRequest{Op: "pause_stop", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3}, reason: "names its pause and the role it stops"},
		{name: "a pause's stop of no role", payload: SuperviseRequest{Op: "pause_stop", Tree: "LEGION-208", Generation: 3, Pause: 7}, reason: "names its pause and the role it stops"},
		{name: "a pause's stop of the controller", payload: SuperviseRequest{Op: "pause_stop", Role: claim.RoleController, Pause: 7}, reason: "names its pause and the role it stops"},
		{name: "a suspend naming a pause", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Pause: 7}, reason: "only a pause's stop and a start name one"},
		{name: "a start naming a negative pause", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Pause: -7}, reason: "only a pause's stop and a start name one"},
		{name: "a suspend naming a wake kind", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, WakeKind: pods.WakeChecks}, reason: "only a start names one"},
		{name: "a start fenced on a turn start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, TurnStart: new(now)}, reason: "only a left pod's close's suspend names one"},
		{name: "a release's stop fenced on a turn start", payload: SuperviseRequest{Op: "release", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, TurnStart: new(now)}, reason: "only a left pod's close's suspend names one"},
		{name: "a start naming no wake kind of the pods", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, WakeKind: "listener_ready"}, reason: "only a start names one"},
		{name: "a pause's launch naming no pause", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, WakeKind: pods.WakePause}, reason: "names the pause that owed it"},
		{name: "a start naming a wake detail and no wake kind", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, WakeDetail: "head1 failed build"}, reason: "only a wake's start names one"},
		{name: "a suspend naming a wake detail", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, WakeDetail: "head1 failed build"}, reason: "only a wake's start names one"},
		{name: "an intake-gave-up notice counting none", payload: ControllerNotice{Kind: IntakeGaveUpNotice, GiveUps: noticeGiveUps(1)}, reason: "counts one give-up or more"},
		{name: "an intake-gave-up notice naming none", payload: ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1}, reason: "names between 1 and 1 of them, not 0"},
		{name: "an intake-gave-up notice naming 101", payload: ControllerNotice{Kind: IntakeGaveUpNotice, Count: 150, GiveUps: noticeGiveUps(101)}, reason: "names between 1 and 100 of them, not 101"},
		{name: "an intake-gave-up notice naming more than it counts", payload: ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: noticeGiveUps(2)}, reason: "names between 1 and 1 of them, not 2"},
		{name: "an intake-gave-up notice naming a give-up with no id", payload: ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: []NoticeGiveUp{{Consumer: "legion-go-LEGION-dispatch"}}}, reason: "by its positive record id"},
		{name: "an intake-gave-up notice to a role", payload: ControllerNotice{Kind: IntakeGaveUpNotice, Role: claim.RoleArchitect, Count: 1, GiveUps: noticeGiveUps(1)}, reason: "carries no role"},
		{name: "give-ups named on a tick", payload: ControllerNotice{Kind: TickNotice, GiveUps: noticeGiveUps(1)}, reason: "only an intake-gave-up notice does"},
		{name: "a count on a tick", payload: ControllerNotice{Kind: TickNotice, Count: 1}, reason: "only an intake-gave-up notice does"},
		{name: "a count on an architect's notice", payload: Notice{Kind: "phase-finished", Count: 1}, reason: "only an intake-gave-up notice does"},
		{name: "an intake-gave-up notice for an architect", payload: Notice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: noticeGiveUps(1)}, reason: "unknown notice kind"},
		{name: "unknown supervise operation", payload: SuperviseRequest{Op: "unknown"}, reason: "unknown supervise operation"},
		{name: "a stop that is not a tree close", payload: SuperviseRequest{Op: "stop", Tree: "LEGION-208", Role: claim.RoleArchitect}, reason: "unknown supervise operation"},
		{name: "an issue close naming a linger", payload: SuperviseRequest{Op: "issue_close", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Linger: 7}, reason: "only a tree close"},
		{name: "start without tree", payload: SuperviseRequest{Op: "start", Role: claim.RoleArchitect}, reason: "start requires tree"},
		{name: "start without role", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208"}, reason: "start requires role"},
		{name: "a role message without a role", payload: RoleMessage{Body: "Pull request #42 settled."}, reason: "role message requires role"},
		{name: "a role message without a body", payload: RoleMessage{Role: "legion.sjawhar-legion.LEGION-208.architect"}, reason: "role message requires body"},
		{name: "a gated-steps publish without a project", payload: GatedStepsPublish{Steps: []DesignStep{DesignStepSpec}}, reason: "requires the project whose row it writes"},
		{name: "a gated-steps publish naming no step of the gate", payload: GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{"verification"}}, reason: `names "verification", which is no design-gate step`},
		{name: "a check look on a suspend", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, CheckLook: 1}, reason: checkLookRefusal},
		{name: "a check look on a phase start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Phase: phase.Implementing, CheckLook: 1}, reason: checkLookRefusal},
		{name: "a check look on an architect's start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, CheckLook: 1}, reason: checkLookRefusal},
		{name: "a check look on a reviewer's start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 3, CheckLook: 1}, reason: checkLookRefusal},
		{name: "a negative check look", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, CheckLook: -1}, reason: checkLookRefusal},
		// A look id comes only on the start of a look, and the reissue mark only with a look id.
		{name: "a look id on a phase start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Phase: phase.Testing, Task: "Test it.", LookID: "LOOKID"}, reason: lookIDRefusal},
		{name: "a look id on a start of no look", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "a wake", LookID: "LOOKID"}, reason: lookIDRefusal},
		{name: "a look id on a suspend", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, LookID: "LOOKID"}, reason: lookIDRefusal},
		{name: "a look id on a look's retirement", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, CheckLook: 2, CheckOpenedAt: now, LookID: "LOOKID"}, reason: lookIDRefusal},
		{name: "a reissue of a look that names no look id", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "Production check of LEGION-208", CheckLook: 2, CheckOpenedAt: now, LookReissue: true}, reason: lookReissueRefusal},
		{name: "a reissue mark on a phase start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Phase: phase.Testing, Task: "Test it.", LookReissue: true}, reason: lookReissueRefusal},
		// A look's retirement names the role that works the check, the look and its check, and
		// carries no phase and no task.
		{name: "a look's retirement of the architect", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, CheckLook: 2, CheckOpenedAt: now}, reason: retireLookRefusal},
		{name: "a look's retirement of the reviewer", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 3, CheckLook: 2, CheckOpenedAt: now}, reason: retireLookRefusal},
		{name: "a look's retirement of no role", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Generation: 3, CheckLook: 2, CheckOpenedAt: now}, reason: retireLookRefusal},
		{name: "a look's retirement of no look", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, CheckOpenedAt: now}, reason: retireLookRefusal},
		{name: "a look's retirement of a negative look", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, CheckLook: -1, CheckOpenedAt: now}, reason: retireLookRefusal},
		{name: "a look's retirement that names no check", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, CheckLook: 2}, reason: retireLookRefusal},
		{name: "a look's retirement that names a phase", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, CheckLook: 2, CheckOpenedAt: now, Phase: phase.Testing}, reason: retireLookRefusal},
		{name: "a look's retirement that carries a task", payload: SuperviseRequest{Op: "retire_look", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, CheckLook: 2, CheckOpenedAt: now, Task: "Production check of LEGION-208"}, reason: retireLookRefusal},
		// Only a look's retirement says whether the look was reported.
		{name: "a report mark on the start of a look", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "Production check of LEGION-208", CheckLook: 2, CheckOpenedAt: now, LookID: "LOOKID", Reported: true}, reason: reportedRefusal},
		{name: "a report mark on a task retirement", payload: SuperviseRequest{Op: "retire_task", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Phase: phase.Testing, Reported: true}, reason: reportedRefusal},
		{name: "a news-only start with a task", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 3, Phase: phase.Reviewing, Task: "Review it.", News: true}, reason: newsOnlyRefusal},
		{name: "a news-only start of an entry", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 3, Phase: phase.Reviewing, Entry: 2, News: true}, reason: newsOnlyRefusal},
		{name: "a news-only start of a worker naming no phase", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 3, News: true}, reason: newsOnlyRefusal},
		{name: "a news-only start of an architect naming a phase", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Phase: phase.Accepting, News: true}, reason: newsOnlyRefusal},
		{name: "a news-only suspend", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 3, Phase: phase.Reviewing, News: true}, reason: newsOnlyRefusal},
		{name: "a news-only boot resume", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleReviewer, Generation: 3, Phase: phase.Reviewing, RuleResume: true, News: true}, reason: newsOnlyRefusal},
		{name: "a check wake without a look", payload: CheckWakeDue{Reason: "the tester's own wake"}, reason: "check wake requires the look it was named at"},
		{name: "a check wake without a reason", payload: CheckWakeDue{Look: 1}, reason: "check wake requires the reason it wakes the check"},
		{name: "a check hold recheck without its opening", payload: CheckWakeDue{Look: 1, Reason: "the start hold cleared", RecheckHold: true}, reason: "must name its opening"},
		{name: "a phase-ended message to an architect", payload: PhaseEnded{Role: claim.RoleArchitect, From: phase.Accepting, To: phase.AwaitingChildren, Reason: "LEGION-209 is open"}, reason: "never to an architect"},
		{name: "a phase-ended message to no role", payload: PhaseEnded{From: phase.Testing, To: phase.AwaitingChildren, Reason: "LEGION-209 is open"}, reason: "never to an architect"},
		{name: "a phase-ended message without the phase that ended", payload: PhaseEnded{Role: claim.RoleTester, To: phase.AwaitingChildren, Reason: "LEGION-209 is open"}, reason: "names the phase that ended and awaiting_children"},
		{name: "a phase-ended message into another phase than the wait", payload: PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.Implementing, Reason: "LEGION-209 is open"}, reason: "names the phase that ended and awaiting_children"},
		{name: "a phase-ended message out of the wait itself", payload: PhaseEnded{Role: claim.RoleImplementer, From: phase.AwaitingChildren, To: phase.AwaitingChildren, Reason: "LEGION-209 is open"}, reason: "names the phase that ended and awaiting_children"},
		{name: "a phase-ended message without a reason", payload: PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren}, reason: "carries the open children"},
		{name: "a phase-ended message whose dropped merge forward names no head", payload: PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: "LEGION-209 is open", MergeForward: &DroppedMergeForward{Base: "main"}}, reason: droppedMergeForwardRefusal},
		{name: "a phase-ended message whose dropped merge forward names no base", payload: PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: "LEGION-209 is open", MergeForward: &DroppedMergeForward{Head: "c0de"}}, reason: droppedMergeForwardRefusal},
		{name: "a phase-ended message whose dropped merge forward names no role", payload: PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: "LEGION-209 is open", MergeForward: &DroppedMergeForward{Head: "c0de", Base: "main"}}, reason: droppedMergeForwardRoleRefusal},
		{name: "a phase-ended message whose dropped merge forward names a role no merge forward is asked of", payload: PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: "LEGION-209 is open", MergeForward: &DroppedMergeForward{Head: "c0de", Base: "main", Role: claim.RoleTester}}, reason: droppedMergeForwardRoleRefusal},
		{name: "a task retirement that names no phase", payload: SuperviseRequest{Op: "retire_task", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 2}, reason: "names the role and the phase"},
		{name: "a task retirement that carries a task", payload: SuperviseRequest{Op: "retire_task", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 2, Phase: phase.Implementing, Task: "implement"}, reason: "carries no task"},
		{name: "a hook prompt with no hook", payload: HookPrompt{Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the thread."}, reason: "carries the name of the hook that fired it"},
		{name: "a hook prompt to an architect", payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleArchitect, From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the thread."}, reason: "never to an architect"},
		{name: "a hook prompt to no role", payload: HookPrompt{Hook: "back-to-implementing", From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the thread."}, reason: "never to an architect"},
		{name: "a hook prompt to the controller", payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleController, From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the thread."}, reason: "never to an architect"},
		{name: "a hook prompt of a phase to itself", payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleReviewer, From: phase.Reviewing, To: phase.Reviewing, Count: 1, Prompt: "Read the thread."}, reason: `a hook prompt names the move back that fired it; "reviewing" to "reviewing" is no move back`},
		{name: "a hook prompt on a phase outside the forward line", payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Held, To: phase.Implementing, Count: 1, Prompt: "Read the thread."}, reason: "is no move back"},
		{name: "a hook prompt that counted nothing", payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Prompt: "Read the thread."}, reason: "its count is one or more"},
		{name: "a hook prompt counting backward", payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: -1, Prompt: "Read the thread."}, reason: "its count is one or more"},
		{name: "a hook prompt with no words", payload: HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: 1}, reason: "carries the hook's own words"},
		{name: "a cap prompt to an architect", payload: CapPrompt{Role: claim.RoleArchitect, Claim: "legion-legion-legion-208-architect", Body: "Agree on one list."}, reason: "never to an architect"},
		{name: "a cap prompt to the claim of another issue", payload: CapPrompt{Role: claim.RoleReviewer, Claim: "legion-legion-legion-209-reviewer", Body: "Agree on one list."}, reason: "names the claim of an agent of LEGION-208"},
		{name: "a cap prompt to no claim", payload: CapPrompt{Role: claim.RoleReviewer, Body: "Agree on one list."}, reason: "names the claim of an agent of LEGION-208"},
		{name: "a cap prompt with no words", payload: CapPrompt{Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer"}, reason: "carries the words its agent is told"},
		{name: "an update ask to no role", payload: UpdateAsk{Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "Push your work."}, reason: `"" is no role`},
		{name: "an update ask to the controller", payload: UpdateAsk{Role: claim.RoleController, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a", Text: "Push your work."}, reason: `"controller" is no role`},
		{name: "an update ask with no round", payload: UpdateAsk{Role: claim.RoleImplementer, Pod: "9d3f0c7a", Text: "Push your work."}, reason: "names the round it asks for"},
		{name: "an update ask with no text", payload: UpdateAsk{Role: claim.RoleImplementer, Round: "pod:9d3f0c7a", Pod: "9d3f0c7a"}, reason: "carries the text the sweep built"},
		{name: "a merge-queue read of no pull request", payload: MergeQueueRead{Head: "c0de"}, reason: "a merge-queue read names the pull request it reads and the head"},
		{name: "a linked pull request's read of no repository", payload: PullRequestLinkRead{Number: 7}, reason: "a linked pull request's read names the repository and the number"},
		{name: "a linked pull request's read of no number", payload: PullRequestLinkRead{Repo: "acme/gadgets"}, reason: "a linked pull request's read names the repository and the number"},
		{name: "a branch read of no generation", payload: PullRequestBranchRead{Repo: "acme/deploy", Number: 3955, Branches: []string{"legion/LEGION-1276"}},
			reason: "a branch read names the generation, the pull request that closed and each branch it reads"},
		{name: "a branch read of no pull request", payload: PullRequestBranchRead{Generation: 1, Branches: []string{"legion/LEGION-1276"}},
			reason: "a branch read names the generation, the pull request that closed and each branch it reads"},
		{name: "a branch read of no branch", payload: PullRequestBranchRead{Generation: 1, Repo: "acme/deploy", Number: 3955},
			reason: "a branch read names the generation, the pull request that closed and each branch it reads"},
		{name: "a branch read of an empty branch", payload: PullRequestBranchRead{Generation: 1, Repo: "acme/deploy", Number: 3955, Branches: []string{""}},
			reason: "a branch read names the generation, the pull request that closed and each branch it reads"},
		{name: "a merge-queue read of a negative pull request", payload: MergeQueueRead{Number: -42, Head: "c0de"}, reason: "a merge-queue read names the pull request it reads and the head"},
		{name: "a merge-queue removal of no pull request", payload: MergeQueueRemoval{Head: "c0de"}, reason: "a merge-queue removal names the pull request that left the queue and the head"},
		{name: "a merge-queue removal with no head", payload: MergeQueueRemoval{Number: 42, Unread: true}, reason: "a merge-queue removal names the pull request that left the queue and the head"},
		{name: "a conflict confirm of no pull request", payload: ConflictConfirm{Head: "c0de", FirstReadAt: now}, reason: "a conflict confirm names the pull request it reads again and the head"},
		{name: "a conflict confirm with no head", payload: ConflictConfirm{Number: 42, FirstReadAt: now}, reason: "a conflict confirm names the pull request it reads again and the head"},
		{name: "a conflict confirm with no time of the first read", payload: ConflictConfirm{Number: 42, Head: "c0de"}, reason: "a conflict confirm names when the first read it reads again was made"},
		{name: "a testing head read of no pull request", payload: TestingHeadRead{TestingWait{Record: "test-1", Tested: "c0de", CompletedAt: now}},
			reason: "a testing head read names the pull request it reads"},
		{name: "a testing head read of no report time", payload: TestingHeadRead{TestingWait{Record: "test-1", Tested: "c0de", Repo: "acme/gadgets", Number: 42}},
			reason: "a testing head read names the tester's report it waits on"},
		{name: "a testing wait bound of no test record", payload: TestingWaitBound{TestingWait{Tested: "c0de", CompletedAt: now}},
			reason: "a testing wait bound names the tester's report it waits on"},
		{name: "a testing wait bound of no tested head", payload: TestingWaitBound{TestingWait{Record: "test-1", CompletedAt: now}},
			reason: "a testing wait bound names the tester's report it waits on"},
		{name: "a forward read with no identity", payload: ForwardMergeRead{Generation: 1, Number: 42, Head: "d00d"}, reason: "a forward-merge read names its identity"},
		{name: "a forward read with no generation", payload: ForwardMergeRead{ID: "read", Number: 42, Head: "d00d"}, reason: "a forward-merge read names its identity"},
		{name: "a forward read with no pull request", payload: ForwardMergeRead{ID: "read", Generation: 1, Head: "d00d"}, reason: "a forward-merge read names its identity"},
		{name: "a forward read with no head", payload: ForwardMergeRead{ID: "read", Generation: 1, Number: 42}, reason: "a forward-merge read names its identity"},
		{name: "a merge-forward message of no step", payload: MergeForwardMessage{Role: claim.RoleImplementer, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: ConflictCheckNotGreen}, reason: "is an ask, a hold, a landed or a review"},
		{name: "a merge-forward ask to the tester", payload: MergeForwardMessage{Role: claim.RoleTester, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: ConflictCheckNotGreen}, reason: "a merge-forward ask goes to the implementer"},
		{name: "a merge-forward ask to the merger in accepting", payload: MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Accepting, PullRequest: 42, Why: ConflictMergeNext}, reason: "a merge-forward ask goes to the merger only while the issue stands in merging"},
		{name: "a merge-forward ask to the merger in retro", payload: MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Retro, PullRequest: 42, Why: ConflictMergeNext}, reason: "a merge-forward ask goes to the merger only while the issue stands in merging"},
		{name: "a merge-forward hold to the implementer", payload: MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Retro, PullRequest: 42, Why: ConflictMergeNext}, reason: "a merge-forward ask goes to the implementer"},
		{name: "a merge-forward hold to the architect", payload: MergeForwardMessage{Role: claim.RoleArchitect, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Accepting, PullRequest: 42, Why: ConflictMergeNext}, reason: "a merge-forward ask goes to the implementer"},
		{name: "a merge-forward landed to the architect", payload: MergeForwardMessage{Role: claim.RoleArchitect, Step: MergeForwardLanded, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Accepting, PullRequest: 42}, reason: "a merge-forward ask goes to the implementer"},
		{name: "a merge-forward review to the merger", payload: MergeForwardMessage{Role: claim.RoleMerger, Step: MergeForwardReview, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Merging, PullRequest: 42}, reason: "a merge-forward ask goes to the implementer"},
		{name: "a merge-forward ask with no head", payload: MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Base: "main", Phase: phase.Testing, PullRequest: 42, Why: ConflictCheckNotGreen}, reason: "names the head, the base branch, the phase the issue stays in and the pull request"},
		{name: "a merge-forward ask with no base", payload: MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Phase: phase.Testing, PullRequest: 42, Why: ConflictCheckNotGreen}, reason: "names the head, the base branch, the phase the issue stays in and the pull request"},
		{name: "a merge-forward ask in no phase", payload: MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", PullRequest: 42, Why: ConflictCheckNotGreen}, reason: "names the head, the base branch, the phase the issue stays in and the pull request"},
		{name: "a merge-forward ask of no pull request", payload: MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Testing, Why: ConflictCheckNotGreen}, reason: "names the head, the base branch, the phase the issue stays in and the pull request"},
		{name: "a merge-forward ask with no why", payload: MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42}, reason: "a merge-forward ask or hold names why the daemon acted"},
		{name: "a merge-forward hold with a why that is no reason of R0", payload: MergeForwardMessage{Role: claim.RoleTester, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: "dirty"}, reason: "a merge-forward ask or hold names why the daemon acted"},
		{name: "a merge-forward review with a why that is no reason of R0", payload: MergeForwardMessage{Role: claim.RoleReviewer, Step: MergeForwardReview, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Accepting, PullRequest: 42, Why: "dirty"}, reason: "a landed or a review names one of them or none"},
		{name: "a merge-forward ask naming a head that landed", payload: MergeForwardMessage{Role: claim.RoleImplementer, Step: MergeForwardAsk, Head: "c0de", Landed: "d00d", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: ConflictCheckNotGreen}, reason: "a merge-forward landed or review names the head that landed"},
		{name: "a merge-forward landed with no head that landed", payload: MergeForwardMessage{Role: claim.RoleTester, Step: MergeForwardLanded, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42}, reason: "a merge-forward landed or review names the head that landed"},
		{name: "a merge-forward review with no head that landed", payload: MergeForwardMessage{Role: claim.RoleReviewer, Step: MergeForwardReview, Head: "c0de", Base: "main", Phase: phase.Accepting, PullRequest: 42}, reason: "a merge-forward landed or review names the head that landed"},
		{name: "a merge-forward hold naming the launch an ask was sent at", payload: MergeForwardMessage{Role: claim.RoleTester, Step: MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Testing, PullRequest: 42, Why: ConflictCheckNotGreen, SentLaunch: 2}, reason: "only a merge-forward ask sent again at a launch"},
		{name: "a check look bound without a look", payload: CheckLook{}, reason: "check look bound requires the look it bounds"},
		{name: "a retro bound without the run it bounds", payload: RetroBound{}, reason: "retro bound requires the run it bounds"},
		{name: "a retro run on a start of a phase", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Phase: phase.Implementing, Task: "Continue.", RetroRun: 3}, reason: "a supervise retro run names a start"},
		{name: "a retro run on a suspend", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, RetroRun: 3}, reason: "a supervise retro run names a start"},
		{name: "a retro run on a look's start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "Production check.", CheckLook: 2, RetroRun: 3}, reason: "a supervise retro run names a start"},
		{name: "a retro run on a start that carries an entry", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "Continue.", Entry: 4, RetroRun: 3}, reason: "a supervise retro run names a start"},
		{name: "a retro run of the controller, which is no role of an issue", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleController, Generation: 3, Task: "Continue.", RetroRun: 3}, reason: "a supervise retro run names a start"},
		{name: "a retro wake of a worker", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "A finding waits.", WakeKind: pods.WakeRoleMessage, RetroWake: true}, reason: "a supervise retro wake names a start"},
		{name: "a retro wake with no wake kind", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Task: "A finding waits.", RetroWake: true}, reason: "a supervise retro wake names a start"},
		{name: "a retro wake on a start of a phase", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Phase: phase.Implementing, Task: "A finding waits.", WakeKind: pods.WakeRoleMessage, RetroWake: true}, reason: "a supervise retro wake names a start"},
		{name: "a retro wake on a suspend", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, RetroWake: true}, reason: "a supervise retro wake names a start"},
		{name: "an exit wake of a worker", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "Your session ended.", WakeKind: pods.WakeRoleMessage, ExitWake: true}, reason: "a supervise exit wake names a start"},
		{name: "an exit wake with no wake kind", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Task: "Your session ended.", ExitWake: true}, reason: "a supervise exit wake names a start"},
		{name: "an exit wake on a start of a phase", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Phase: phase.Implementing, Task: "Your session ended.", WakeKind: pods.WakeRoleMessage, ExitWake: true}, reason: "a supervise exit wake names a start"},
		{name: "an exit wake of a retro's finding", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Task: "A finding waits.", WakeKind: pods.WakeRoleMessage, RetroWake: true, ExitWake: true}, reason: "a supervise exit wake names a start"},
		{name: "an exit wake on a suspend", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, ExitWake: true}, reason: "a supervise exit wake names a start"},
		{name: "an exit wake marked as a first message's start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, WakeKind: pods.WakeRoleMessage, WakeDetail: "legion.legion.LEGION-208.architect", ExitWake: true, FirstMessage: true}, reason: "a supervise exit wake names a start"},
		{name: "a release resume on a suspend", payload: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, ReleaseResume: true}, reason: "a supervise release resume names a start"},
		{name: "a release resume on a start of a phase", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Phase: phase.Implementing, Task: "Continue.", ReleaseResume: true}, reason: "a supervise release resume names a start"},
		{name: "a release resume on a start that carries an entry", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "Continue.", Entry: 4, ReleaseResume: true}, reason: "a supervise release resume names a start"},
		{name: "a release resume on a look's start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 3, Task: "Production check.", CheckLook: 2, ReleaseResume: true}, reason: "a supervise release resume names a start"},
		{name: "a release resume on a news start", payload: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, News: true, ReleaseResume: true}, reason: "a supervise release resume names a start"},
		{name: "a message for a released agent of no role", payload: AgentMessage{Role: claim.RoleController, Session: "ses_implementer", Text: "Thanks."}, reason: "names the agent's role on the issue"},
		{name: "a message for a released agent of no session", payload: AgentMessage{Role: claim.RoleImplementer, Text: "Thanks."}, reason: "names the session it was handed off for"},
		{name: "a message for a released agent with no text", payload: AgentMessage{Role: claim.RoleImplementer, Session: "ses_implementer"}, reason: "carries the text the agent is told"},
		{name: "a message for a released agent carrying a decision with no id", payload: AgentMessage{Role: claim.RoleImplementer, Session: "ses_implementer",
			Text: "Thanks.", Decision: &AgentMessageDecision{Asker: "user:person@example.com", Text: "Selected: B"}}, reason: "names the decision's id"},
		{name: "a state change of no project", payload: stateChange("", "run", phaseMoved), reason: `the project "", which is no bare Dispatch project key`},
		{name: "a state change keyed by an issue rather than its project", payload: stateChange("LEGION-208", "run", phaseMoved), reason: `the project "LEGION-208", which is no bare Dispatch project key`},
		// Keys the contract's PROJECT_KEY_PATTERN refuses: one letter alone, and eleven characters.
		{name: "a state change of a one-letter project", payload: stateChange("L", "run", phaseMoved), reason: `the project "L", which is no bare Dispatch project key`},
		{name: "a state change of a project past ten characters", payload: stateChange("LEGIONLEGIO", "run", phaseMoved), reason: `the project "LEGIONLEGIO", which is no bare Dispatch project key`},
		{name: "a state change of no run", payload: stateChange("LEGION", "", phaseMoved), reason: "names no run"},
		{name: "a state change of no issue", payload: StateChange{Project: "LEGION", Run: "run", Changes: []StateFieldChange{phaseMoved}}, reason: `the issue "", which is no issue key`},
		{name: "a state change naming no field", payload: stateChange("LEGION", "run"), reason: "names no field the write moved"},
		{name: "a state change of a field Dispatch does not observe", payload: stateChange("LEGION", "run", StateFieldChange{Field: "status", Old: json.RawMessage(`null`), New: json.RawMessage(`"todo"`)}), reason: `the field "status", which is none of`},
		{name: "a claim change naming no role", payload: stateChange("LEGION", "run", StateFieldChange{Field: StateFieldClaim, Old: json.RawMessage(`null`), New: json.RawMessage(`"launching"`)}), reason: `the role "", which is no role of a claim`},
		{name: "a claim change of the controller", payload: stateChange("LEGION", "run", StateFieldChange{Field: StateFieldClaim, Role: claim.RoleController, Old: json.RawMessage(`null`), New: json.RawMessage(`"launching"`)}), reason: `the role "controller", which is no role of a claim`},
		{name: "a phase change naming a role", payload: stateChange("LEGION", "run", StateFieldChange{Field: StateFieldPhase, Role: claim.RoleTester, Old: json.RawMessage(`null`), New: json.RawMessage(`"testing"`)}), reason: "only a claim change names one"},
		{name: "a designGate change naming no step", payload: stateChange("LEGION", "run", StateFieldChange{Field: StateFieldDesignGate, Old: json.RawMessage(`null`), New: json.RawMessage(`"closed"`)}), reason: "names no step of the design gate"},
		{name: "a phase change naming a step", payload: stateChange("LEGION", "run", StateFieldChange{Field: StateFieldPhase, Step: string(DesignStepSpec), Old: json.RawMessage(`null`), New: json.RawMessage(`"testing"`)}), reason: "only a designGate change names one"},
		{name: "a change with no old value", payload: stateChange("LEGION", "run", StateFieldChange{Field: StateFieldTree, New: json.RawMessage(`"LEGION-200"`)}), reason: "write null as null"},
		{name: "a change whose new value is no JSON", payload: stateChange("LEGION", "run", StateFieldChange{Field: StateFieldTree, Old: json.RawMessage(`null`), New: json.RawMessage(`LEGION-200`)}), reason: "write null as null"},
		{name: "a state admission of no project", payload: StateAdmission{Run: "run", Admission: json.RawMessage(`{}`)}, reason: "which is no bare Dispatch project key"},
		{name: "a state admission with no block", payload: StateAdmission{Project: "LEGION", Run: "run"}, reason: "carries no admission block"},
		{name: "a state admission whose block is null", payload: StateAdmission{Project: "LEGION", Run: "run", Admission: json.RawMessage(`null`)}, reason: "carries no admission block"},
		{name: "a state boot of no run", payload: StateBoot{Project: "LEGION", Settings: json.RawMessage(`{}`)}, reason: "names no run"},
		{name: "a state boot with no settings", payload: StateBoot{Project: "LEGION", Run: "run"}, reason: "carries no settings"},
		{name: "a state boot with a negative schema version", payload: StateBoot{Project: "LEGION", Run: "run", Settings: json.RawMessage(`{}`), SchemaVersion: -1}, reason: "which no store records"},
		{name: "a gateway-class row with no target", payload: GatewayClass{}, reason: "requires one target"},
		{name: "a gateway-class row with only a uid and no target", payload: GatewayClass{SandboxUID: "uid-1"}, reason: "requires one target"},
		{name: "a gateway-class row naming both an issue and the controller", payload: GatewayClass{Issue: "LEGION-208", Controller: true}, reason: "more than one target"},
		{name: "a gateway-class row naming both an issue and a Sandbox", payload: GatewayClass{Issue: "LEGION-208", Sandbox: "legion-legion-x"}, reason: "more than one target"},
		{name: "a gateway-class row naming both the controller and a Sandbox", payload: GatewayClass{Controller: true, Sandbox: "legion-legion-x"}, reason: "more than one target"},
		{name: "a gateway-class row naming all three targets", payload: GatewayClass{Issue: "LEGION-208", Controller: true, Sandbox: "legion-legion-x"}, reason: "more than one target"},
		{name: "a gateway-class row with whitespace around its issue", payload: GatewayClass{Issue: " LEGION-208 "}, reason: "whitespace"},
		{name: "a gateway-class row with whitespace around its Sandbox", payload: GatewayClass{Sandbox: " legion-legion-x"}, reason: "whitespace"},
		{name: "a gateway-class row with whitespace around its uid", payload: GatewayClass{Issue: "LEGION-208", SandboxUID: " uid-1 "}, reason: "whitespace"},
		{name: "a close of task pull requests that closes none", payload: TaskPullRequestsClose{Generation: 2, Comment: "Merged in #42."}, reason: taskPullRequestsCloseRefusal},
		{name: "a close of task pull requests with no comment", payload: TaskPullRequestsClose{Generation: 2, Numbers: []int{41}}, reason: taskPullRequestsCloseRefusal},
		{name: "a task copy's removal of no branch", payload: TaskCopyRemove{Task: "b"}, reason: taskCopyRemoveRefusal},
		{name: "a task copy's removal of the issue's own branch", payload: TaskCopyRemove{Task: "a", Branch: "legion/LEGION-208"}, reason: taskCopyRemoveRefusal},
		{name: "a task copy's removal of another issue's task", payload: TaskCopyRemove{Task: "b", Branch: "legion/LEGION-209.b"}, reason: taskCopyRemoveRefusal},
		{name: "a task copy's removal of a branch of no task", payload: TaskCopyRemove{Task: "b", Branch: "legion/LEGION-208.b/../x"}, reason: taskCopyRemoveRefusal},
		{name: "a task copy's removal of no task", payload: TaskCopyRemove{Branch: "legion/LEGION-208.b"}, reason: "names the task the plan removed"},
		{name: "a wait's time of no declaration", payload: WaitDue{}, reason: "a wait's time names no declaration"},
		{name: "unsupported payload", payload: unsupportedOutboxPayload{}, reason: "unknown outbox payload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewOutboxRow("LEGION-208", tc.payload, now)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("NewOutboxRow error = %v, want %q", err, tc.reason)
			}
		})
	}
}

// phaseMoved is a change a state change in the refusal table carries where the case is about
// something else of the row.
var phaseMoved = StateFieldChange{Field: StateFieldPhase, Old: json.RawMessage(`"planning"`), New: json.RawMessage(`"implementing"`)}

// stateChange is a state change of LEGION-208 in project, written by run, naming changes.
func stateChange(project, run string, changes ...StateFieldChange) StateChange {
	return StateChange{Project: project, Run: run, Issue: "LEGION-208", Changes: changes}
}

// A wake's start carries the wake's detail beside its kind (SuperviseRequest.WakeDetail), so a
// cancel or a release's record can render its task again. A start that an earlier daemon queued
// carries no `wakeDetail` key, and the outbox still decodes it, with the detail empty: the
// decoder refuses an unknown key (DisallowUnknownFields), never a missing one. Both payloads are
// spelled as the table holds them.
func TestAWakeStartDecodesWithItsDetailAndWithout(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		want          SuperviseRequest
	}{
		{name: "this daemon's start, with the detail",
			payload: `{"op":"start","tree":"LEGION-208","role":"tester","generation":3,"task":"a wake","wakeKind":"checks","wakeDetail":"head1 failed build"}`,
			want: SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "a wake",
				WakeKind: pods.WakeChecks, WakeDetail: "head1 failed build"}},
		{name: "an earlier daemon's start, with no detail",
			payload: `{"op":"start","tree":"LEGION-208","role":"tester","generation":3,"task":"a wake","wakeKind":"checks"}`,
			want:    SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 3, Task: "a wake", WakeKind: pods.WakeChecks}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeOutboxPayload(OutboxRow{ID: 7, Kind: OutboxKindSupervise, Issue: "LEGION-208", Payload: []byte(tc.payload)})
			if err != nil {
				t.Fatalf("DecodeOutboxPayload(%s) = %v, want it decoded", tc.payload, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("DecodeOutboxPayload(%s) = %#v, want %#v", tc.payload, got, tc.want)
			}
		})
	}
}

// A pause's stop of a claim of another project's issue is keyed by the project, which the outbox
// of the project's own daemon serves, and names the claim's issue in its payload: it round-trips
// through Postgres and that daemon lists it. A row may carry that issue only so: on a pause's stop
// keyed by its project, never beside a row of an issue key, never naming something that is no
// issue key, and never on another op; and a pause's stop keyed by its project must carry it.
func TestAPauseStopKeyedByItsProjectNamesItsClaimsIssue(t *testing.T) {
	now := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	stop := SuperviseRequest{Op: "pause_stop", Tree: "OTHER-5", Role: claim.RoleArchitect, Generation: 1, Pause: 7, Issue: "OTHER-5"}
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	row, err := NewOutboxRow("LEGION", stop, now)
	if err != nil {
		t.Fatalf("NewOutboxRow of the stop keyed by LEGION: %v", err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.Enqueue(ctx, tx, row))
	})
	var due []OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		due, err = records.DueRows(ctx, tx, "LEGION", "", nil, now)
		must(t, err)
	})
	if len(due) != 1 || due[0].Issue != "LEGION" {
		t.Fatalf("LEGION's due rows = %+v, want the stop keyed by LEGION", due)
	}
	got, err := DecodeOutboxPayload(due[0])
	if err != nil || !reflect.DeepEqual(got, stop) {
		t.Fatalf("the stop decodes as %#v, %v; want %#v", got, err, stop)
	}

	for _, tc := range []struct {
		name    string
		issue   string
		payload SuperviseRequest
	}{
		{"beside a row of an issue key", "LEGION-208", stop},
		{"naming no issue key", "LEGION", SuperviseRequest{Op: "pause_stop", Role: claim.RoleArchitect, Pause: 7, Issue: "other-5"}},
		{"on a start", "LEGION", SuperviseRequest{Op: "start", Tree: "OTHER-5", Role: claim.RoleArchitect, Issue: "OTHER-5"}},
		{"missing from a stop keyed by the project", "LEGION", SuperviseRequest{Op: "pause_stop", Tree: "OTHER-5", Role: claim.RoleArchitect, Pause: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewOutboxRow(tc.issue, tc.payload, now); err == nil || !strings.Contains(err.Error(), "issue") {
				t.Fatalf("NewOutboxRow(%q, %+v) = %v, want it refused for the issue it names", tc.issue, tc.payload, err)
			}
			encoded, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			stored := OutboxRow{Kind: OutboxKindSupervise, Issue: tc.issue, Payload: encoded}
			if _, err := DecodeOutboxPayload(stored); err == nil {
				t.Fatalf("the decode of a stored %+v keyed by %q passed, want it refused", tc.payload, tc.issue)
			}
		})
	}
}

// A message's artifact is refused before its row is queued wherever Dispatch would refuse the
// upload on every run, or would file it under a slug other than its name, which is the slug the
// message's link names: a name that is no slug, content that is empty or blank, and content past
// Dispatch's bound on one document. The decode of a stored row holds it to the same rules.
func TestAMessageArtifactIsRefusedUnlessDispatchWouldFileItUnderItsName(t *testing.T) {
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	post := func(name, content string) MessagePost {
		return MessagePost{Body: "dispatch://LEGION-208/artifact/" + name, Artifact: &MessageArtifact{Name: name, Content: content}}
	}
	for _, tc := range []struct {
		name    string
		payload MessagePost
		reason  string
	}{
		{name: "no name", payload: post("", "the list"), reason: "which is no Dispatch slug"},
		{name: "an uppercase letter", payload: post("rescue-Pod-9d3f0c7a", "the list"), reason: "which is no Dispatch slug"},
		{name: "a colon", payload: post("rescue-pod:9d3f0c7a", "the list"), reason: "which is no Dispatch slug"},
		{name: "an underscore", payload: post("rescue_pod", "the list"), reason: "which is no Dispatch slug"},
		{name: "two dashes in a row", payload: post("rescue--pod", "the list"), reason: "which is no Dispatch slug"},
		{name: "a dash at the start", payload: post("-rescue-pod", "the list"), reason: "which is no Dispatch slug"},
		{name: "a dash at the end", payload: post("rescue-pod-", "the list"), reason: "which is no Dispatch slug"},
		{name: "a letter outside ASCII", payload: post("rescue-pöd", "the list"), reason: "which is no Dispatch slug"},
		{name: "empty content", payload: post("rescue-pod", ""), reason: "holds no content"},
		{name: "blank content", payload: post("rescue-pod", " \n\t\n"), reason: "holds no content"},
		{name: "content past one document", payload: post("rescue-pod", strings.Repeat("x", MaxMessageArtifactBytes+1)), reason: "more than the 1048576 of one Dispatch document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewOutboxRow("LEGION-208", tc.payload, now); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("NewOutboxRow error = %v, want %q", err, tc.reason)
			}
			encoded, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			row := OutboxRow{ID: 7, Kind: OutboxKindDispatchMessage, Issue: "LEGION-208", Payload: encoded}
			if _, err := DecodeOutboxPayload(row); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("DecodeOutboxPayload error = %v, want %q", err, tc.reason)
			}
		})
	}
	for _, payload := range []MessagePost{
		post("rescue-pod-9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22", "the list"),
		post("r", strings.Repeat("x", MaxMessageArtifactBytes)),
		{Body: "a message that links no document"},
	} {
		if _, err := NewOutboxRow("LEGION-208", payload, now); err != nil {
			t.Errorf("NewOutboxRow of a message whose artifact Dispatch takes as named = %v, want it queued", err)
		}
	}
}

func TestDecodeOutboxPayloadRefusesInvalidRows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		row    OutboxRow
		reason string
	}{
		{name: "unknown kind", row: OutboxRow{ID: 31, Kind: "unknown", Payload: json.RawMessage(`{}`)}, reason: "unknown kind"},
		{name: "invalid JSON", row: OutboxRow{ID: 32, Kind: OutboxKindDispatchStatus, Payload: json.RawMessage(`{`)}, reason: "unexpected EOF"},
		{name: "unknown field", row: OutboxRow{ID: 33, Kind: OutboxKindDispatchStatus, Payload: json.RawMessage(`{"status":"testing","observedStatus":"todo","surprise":true}`)}, reason: "unknown field"},
		{name: "kind payload mismatch", row: OutboxRow{ID: 34, Kind: OutboxKindDispatchMessage, Payload: json.RawMessage(`{}`)}, reason: "no body"},
		{name: "empty status", row: OutboxRow{ID: 35, Kind: OutboxKindDispatchStatus, Payload: json.RawMessage(`{"kind":"ordinary","observedStatus":"todo"}`)}, reason: "empty status"},
		{name: "a stored status row of no kind", row: OutboxRow{ID: 51, Kind: OutboxKindDispatchStatus, Payload: json.RawMessage(`{"status":"testing","observedStatus":"in_progress"}`)}, reason: `unknown kind ""`},
		{name: "a stored status row of a kind nobody gave a rule", row: OutboxRow{ID: 52, Kind: OutboxKindDispatchStatus, Payload: json.RawMessage(`{"kind":"escalation","status":"testing","observedStatus":"in_progress"}`)}, reason: `unknown kind "escalation"`},
		{name: "a stored status row still carrying an old mark", row: OutboxRow{ID: 53, Kind: OutboxKindDispatchStatus, Payload: json.RawMessage(`{"kind":"person-handover","status":"todo","observedStatus":"triage","personHandover":true}`)}, reason: "unknown field"},
		{name: "unknown notice", row: OutboxRow{ID: 36, Kind: OutboxKindNotice, Payload: json.RawMessage(`{"kind":"unknown"}`)}, reason: "unknown notice kind"},
		{name: "unknown supervise operation", row: OutboxRow{ID: 37, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"unknown","tree":"LEGION-208","role":"architect"}`)}, reason: "unknown supervise operation"},
		{name: "start without tree", row: OutboxRow{ID: 38, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"start","role":"architect"}`)}, reason: "start requires tree"},
		{name: "start without role", row: OutboxRow{ID: 39, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208"}`)}, reason: "start requires role"},
		{name: "a check wake without a look", row: OutboxRow{ID: 40, Kind: OutboxKindCheckWake, Payload: json.RawMessage(`{"reason":"the tester's own wake"}`)}, reason: "check wake requires the look it was named at"},
		{name: "a check wake without a reason", row: OutboxRow{ID: 42, Kind: OutboxKindCheckWake, Payload: json.RawMessage(`{"look":1}`)}, reason: "check wake requires the reason it wakes the check"},
		{name: "a check wake with an unknown field", row: OutboxRow{ID: 43, Kind: OutboxKindCheckWake, Payload: json.RawMessage(`{"look":1,"reason":"the tester's own wake","build":"b00f"}`)}, reason: "unknown field"},
		{name: "a check bound with a field", row: OutboxRow{ID: 41, Kind: OutboxKindCheckBound, Payload: json.RawMessage(`{"look":1}`)}, reason: "unknown field"},
		{name: "a retro bound without the run it bounds", row: OutboxRow{ID: 70, Kind: OutboxKindRetroBound, Payload: json.RawMessage(`{}`)}, reason: "retro bound requires the run it bounds"},
		{name: "a retro bound with an unknown field", row: OutboxRow{ID: 71, Kind: OutboxKindRetroBound, Payload: json.RawMessage(`{"generation":1,"agent":"legion-legion-legion-208-implementer"}`)}, reason: "unknown field"},
		{name: "a stored retro run on a start of a phase", row: OutboxRow{ID: 72, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"implementer","generation":3,"phase":"implementing","task":"Continue.","retroRun":3}`)}, reason: "a supervise retro run names a start"},
		{name: "a stored retro wake of a worker", row: OutboxRow{ID: 73, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"implementer","generation":3,"task":"A finding waits.","wakeKind":"role_message","retroWake":true}`)}, reason: "a supervise retro wake names a start"},
		{name: "a stored exit wake of a worker", row: OutboxRow{ID: 74, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"implementer","generation":3,"task":"Your session ended.","wakeKind":"role_message","exitWake":true}`)}, reason: "a supervise exit wake names a start"},
		{name: "a first message's mark on a phase start", row: OutboxRow{ID: 74, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"reviewer","generation":3,"phase":"reviewing","task":"Review.","wakeKind":"role_message","wakeDetail":"legion-legion-legion-208-reviewer","firstMessage":true}`)}, reason: "marked as a first message's start"},
		{name: "a role message with no body", row: OutboxRow{ID: 48, Kind: OutboxKindRoleMessage, Payload: json.RawMessage(`{"role":"legion.sjawhar-legion.LEGION-208.architect"}`)}, reason: "role message requires body"},
		{name: "a hook prompt to an architect", row: OutboxRow{ID: 55, Kind: OutboxKindHookPrompt, Payload: json.RawMessage(`{"hook":"back-to-implementing","role":"architect","from":"reviewing","to":"implementing","count":1,"counts":{"reviewing-implementing":1},"prompt":"Read the thread."}`)}, reason: "never to an architect"},
		{name: "a hook prompt of a phase to itself", row: OutboxRow{ID: 56, Kind: OutboxKindHookPrompt, Payload: json.RawMessage(`{"hook":"back-to-implementing","role":"reviewer","from":"reviewing","to":"reviewing","count":1,"counts":{},"prompt":"Read the thread."}`)}, reason: `a hook prompt names the move back that fired it; "reviewing" to "reviewing" is no move back`},
		{name: "a hook prompt with an unknown field", row: OutboxRow{ID: 57, Kind: OutboxKindHookPrompt, Payload: json.RawMessage(`{"hook":"back-to-implementing","role":"implementer","from":"reviewing","to":"implementing","count":1,"counts":{"reviewing-implementing":1},"prompt":"Read the thread.","cap":2}`)}, reason: "unknown field"},
		{name: "an update ask with no round", row: OutboxRow{ID: 58, Kind: OutboxKindUpdateAsk, Payload: json.RawMessage(`{"role":"tester","pod":"9d3f0c7a","text":"Push your work."}`)}, reason: "names the round it asks for"},
		{name: "an update ask with an unknown field", row: OutboxRow{ID: 59, Kind: OutboxKindUpdateAsk, Payload: json.RawMessage(`{"role":"tester","round":"pod:9d3f0c7a","pod":"9d3f0c7a","text":"Push your work.","reasons":"image a, now b"}`)}, reason: "unknown field"},
		{name: "a merge-queue read with no head", row: OutboxRow{ID: 58, Kind: OutboxKindMergeQueueRead, Payload: json.RawMessage(`{"number":42}`)}, reason: "a merge-queue read names the pull request it reads and the head"},
		{name: "a merge-queue read of no pull request", row: OutboxRow{ID: 59, Kind: OutboxKindMergeQueueRead, Payload: json.RawMessage(`{"number":0,"head":"c0de"}`)}, reason: "a merge-queue read names the pull request it reads and the head"},
		{name: "a linked pull request's read of no repository", row: OutboxRow{ID: 60, Kind: OutboxKindPullRequestLinkRead, Payload: json.RawMessage(`{"number":7}`)}, reason: "a linked pull request's read names the repository and the number"},
		{name: "a branch read of no branch", row: OutboxRow{ID: 61, Kind: OutboxKindPullRequestBranchRead, Payload: json.RawMessage(`{"generation":1,"repo":"acme/deploy","number":3955}`)},
			reason: "a branch read names the generation, the pull request that closed and each branch it reads"},
		{name: "a branch read with an unknown field", row: OutboxRow{ID: 62, Kind: OutboxKindPullRequestBranchRead,
			Payload: json.RawMessage(`{"generation":1,"repo":"acme/deploy","number":3955,"branches":["legion/LEGION-1276"],"phase":"reviewing"}`)}, reason: "unknown field"},
		{name: "a merge-queue removal of no pull request", row: OutboxRow{ID: 60, Kind: OutboxKindMergeQueueRemoval, Payload: json.RawMessage(`{"head":"c0de"}`)}, reason: "a merge-queue removal names the pull request that left the queue and the head"},
		{name: "a conflict confirm with no head", row: OutboxRow{ID: 62, Kind: OutboxKindConflictConfirm, Payload: json.RawMessage(`{"number":42,"firstReadAt":"2026-09-23T00:59:00Z"}`)}, reason: "a conflict confirm names the pull request it reads again and the head"},
		{name: "a conflict confirm with no time of the first read", row: OutboxRow{ID: 66, Kind: OutboxKindConflictConfirm, Payload: json.RawMessage(`{"number":42,"head":"c0de"}`)}, reason: "a conflict confirm names when the first read it reads again was made"},
		{name: "a conflict confirm with an unknown field", row: OutboxRow{ID: 63, Kind: OutboxKindConflictConfirm, Payload: json.RawMessage(`{"number":42,"head":"c0de","firstReadAt":"2026-09-23T00:59:00Z","base":"main"}`)}, reason: "unknown field"},
		{name: "a merge-forward message of an unknown step", row: OutboxRow{ID: 64, Kind: OutboxKindMergeForward, Payload: json.RawMessage(`{"role":"implementer","step":"merge","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"merge-next"}`)}, reason: "is an ask, a hold, a landed or a review"},
		{name: "a merge-forward message with an unknown field", row: OutboxRow{ID: 65, Kind: OutboxKindMergeForward, Payload: json.RawMessage(`{"role":"implementer","step":"ask","head":"c0de","base":"main","phase":"testing","pullRequest":42,"why":"merge-next","task":"Merge main."}`)}, reason: "unknown field"},
		{name: "a claim release naming an issue", row: OutboxRow{ID: 54, Kind: OutboxKindClaimRelease, Payload: json.RawMessage(`{"issue":"LEGION-208"}`)}, reason: "unknown field"},
		{name: "a retro's stored reason without its rating", row: OutboxRow{ID: 62, Kind: OutboxKindStepRecord, Payload: json.RawMessage(`{"id":"` + stepRecordID +
			`","task":"default","step":0,"kind":"retro","role":"implementer","type":"","agent":"legion-leg-leg-1-implementer","generation":1,"rating_reason":"The plan put the tests after the review."}`)},
			reason: "its reason or neither"},
		{name: "a retro's stored rating without its reason", row: OutboxRow{ID: 63, Kind: OutboxKindStepRecord, Payload: json.RawMessage(`{"id":"` + stepRecordID +
			`","task":"default","step":0,"kind":"retro","role":"implementer","type":"","agent":"legion-leg-leg-1-implementer","generation":1,"rating":3}`)},
			reason: "its reason or neither"},
		{name: "a pending-basis seed with an unknown field", row: OutboxRow{ID: 60, Kind: OutboxKindPendingBasisSeed, Payload: json.RawMessage(`{"step":"spec","artifactId":"artifact-208","basisArtifactId":"artifact-100","basisVersion":3,"ask":"ask-100","generation":2,"registeredAt":"2026-09-23T01:00:00Z","approver":"user:alice"}`)}, reason: "unknown field"},
		{name: "a pending-basis seed of no request", row: OutboxRow{ID: 61, Kind: OutboxKindPendingBasisSeed, Payload: json.RawMessage(`{"step":"spec","artifactId":"artifact-208","basisArtifactId":"artifact-100","basisVersion":3,"generation":2,"registeredAt":"2026-09-23T01:00:00Z"}`)}, reason: "a pending-basis seed names"},
		{name: "a pending-basis seed of no registration", row: OutboxRow{ID: 65, Kind: OutboxKindPendingBasisSeed, Payload: json.RawMessage(`{"step":"spec","artifactId":"artifact-208","basisArtifactId":"artifact-100","basisVersion":3,"ask":"ask-100","generation":2}`)}, reason: "a pending-basis seed names"},
		{name: "a re-parent seed with an unknown field", row: OutboxRow{ID: 62, Kind: OutboxKindReparentSeed, Payload: json.RawMessage(`{"parent":"LEGION-301","tree":"LEGION-300","ran":"it ran as a tree of its own","told":true}`)}, reason: "unknown field"},
		{name: "a re-parent seed of no tree", row: OutboxRow{ID: 63, Kind: OutboxKindReparentSeed, Payload: json.RawMessage(`{"parent":"LEGION-301","ran":"it ran as a tree of its own"}`)}, reason: "a re-parent seed names"},
		{name: "a stored phase-ended row whose dropped merge forward names no role", row: OutboxRow{ID: 64, Kind: OutboxKindPhaseEnded, Payload: json.RawMessage(`{"role":"tester","from":"testing","to":"awaiting_children","reason":"LEGION-209 is open","mergeForward":{"head":"c0de","base":"main"}}`)}, reason: droppedMergeForwardRoleRefusal},
		{name: "a stored start of no look that names a look id", row: OutboxRow{ID: 67, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"tester","generation":3,"task":"a wake","lookId":"LOOKID"}`)}, reason: lookIDRefusal},
		{name: "a stored look's retirement that names no check", row: OutboxRow{ID: 68, Kind: OutboxKindSupervise, Payload: json.RawMessage(`{"op":"retire_look","tree":"LEGION-208","role":"tester","generation":3,"checkLook":2,"reported":true}`)}, reason: retireLookRefusal},
		{name: "a stored gateway-class row with no target", row: OutboxRow{ID: 74, Kind: OutboxKindGatewayClass, Issue: "LEGION-208", Payload: json.RawMessage(`{}`)}, reason: "requires one target"},
		{name: "a stored gateway-class row with two targets", row: OutboxRow{ID: 75, Kind: OutboxKindGatewayClass, Issue: "LEGION-208", Payload: json.RawMessage(`{"issue":"LEGION-208","controller":true}`)}, reason: "more than one target"},
		{name: "a stored gateway-class row with an unknown field", row: OutboxRow{ID: 76, Kind: OutboxKindGatewayClass, Issue: "LEGION-208", Payload: json.RawMessage(`{"issue":"LEGION-208","high":true}`)}, reason: "unknown field"},
		{name: "a stored gateway-class row with whitespace in its uid", row: OutboxRow{ID: 77, Kind: OutboxKindGatewayClass, Issue: "LEGION-208", Payload: json.RawMessage(`{"issue":"LEGION-208","sandboxUid":" uid-1"}`)}, reason: "whitespace"},
		{name: "a stored task copy's removal of the issue's own branch", row: OutboxRow{ID: 69, Kind: OutboxKindTaskCopyRemove, Issue: "LEGION-208",
			Payload: json.RawMessage(`{"task":"a","branch":"legion/LEGION-208"}`)}, reason: taskCopyRemoveRefusal},
		{name: "a task copy's removal with an unknown field", row: OutboxRow{ID: 70, Kind: OutboxKindTaskCopyRemove, Issue: "LEGION-208",
			Payload: json.RawMessage(`{"task":"b","branch":"legion/LEGION-208.b","dir":"/tmp"}`)}, reason: "unknown field"},
		{name: "a release's teardown naming the scope only its line uses", row: OutboxRow{ID: 74, Kind: OutboxKindIssueRelease, Payload: json.RawMessage(`{"tree":"LEGION-208","generation":1,"treeGeneration":1,"podUid":"pod-a","readScope":"unrecorded"}`)}, reason: "names the scope of its workspace read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeOutboxPayload(tc.row)
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("row %d", tc.row.ID)) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("DecodeOutboxPayload error = %v, want row %d and %q", err, tc.row.ID, tc.reason)
			}
		})
	}
	// The one field a claim release carries, the session the daemon left behind, decodes beside the
	// refused row above.
	row := OutboxRow{ID: 67, Kind: OutboxKindClaimRelease, Issue: "LEGION-208", Payload: json.RawMessage(`{"session":"ses-1"}`)}
	if got, err := DecodeOutboxPayload(row); err != nil || got != (ClaimRelease{Session: "ses-1"}) {
		t.Fatalf("a claim release naming its session decodes as %#v, %v; want %#v", got, err, ClaimRelease{Session: "ses-1"})
	}
}

// A design-gates publish the release before queued may carry the `decisions` step, which this
// release no longer has, and still wait in the outbox when this release boots: the boot queues a
// fresh set over it only for an issue Dispatch does not show as done (the daemon's
// queueRecordedGatesPublish). Such a row decodes with that step left out, so the outbox sends the
// other gates, a set Dispatch takes, rather than retrying for ever a row it cannot decode. A row
// that named that step alone sends the empty set, which clears the set Dispatch holds.
func TestAQueuedDesignGatesPublishLeavesTheDecisionsStepOut(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    []DesignGateDocument
	}{
		{
			name: "beside the remaining steps",
			payload: `{"issue":"LEGION-208","gates":[{"step":"decisions","artifactId":"artifact-decisions"},` +
				`{"step":"criteria","artifactId":"artifact-criteria"},{"step":"spec","artifactId":"artifact-208"}]}`,
			want: []DesignGateDocument{{Step: DesignStepCriteria, ArtifactID: "artifact-criteria"}, {Step: DesignStepSpec, ArtifactID: "artifact-208"}},
		},
		{
			name:    "alone",
			payload: `{"issue":"LEGION-208","gates":[{"step":"decisions","artifactId":"artifact-decisions"}]}`,
			want:    []DesignGateDocument{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := OutboxRow{ID: 62, Kind: OutboxKindDesignGatesPublish, Issue: "LEGION-208", Payload: json.RawMessage(tc.payload)}
			got, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("DecodeOutboxPayload: %v, want the row decoded with the decisions step left out", err)
			}
			publish, ok := got.(DesignGatesPublish)
			if !ok || publish.Issue != "LEGION-208" || len(publish.Gates) != len(tc.want) ||
				(len(tc.want) > 0 && !reflect.DeepEqual(publish.Gates, tc.want)) {
				t.Fatalf("decoded %#v, want the publish of LEGION-208 carrying %#v", got, tc.want)
			}
		})
	}
}

// checkLookRefusal is the validation's words for a supervise row whose check look is neither a
// start nor a retire_look of the implementer or the tester with no phase.
const checkLookRefusal = "a supervise check look names a start of the implementer or the tester with no phase"

// taskCopyRemoveRefusal is the validation's words for a task copy's removal whose branch is not
// the branch of a task of the row's issue other than the issue's own.
const taskCopyRemoveRefusal = "a task copy's removal names the branch of a task of its issue other than the issue's own"

// taskPullRequestsCloseRefusal is the validation's words for a close of a task's pull requests
// that names no pull request or no comment.
const taskPullRequestsCloseRefusal = "a close of a task's pull requests requires each pull request it closes and the comment it writes on them"

// lookIDRefusal is the validation's words for a supervise row that names a look id and is no start
// of a look.
const lookIDRefusal = "names a look id; only the start of a look names one"

// lookReissueRefusal is the validation's words for a supervise row marked as the new task of an
// open look that names no look id.
const lookReissueRefusal = "marks the new task of an open look and names no look id"

// retireLookRefusal is the validation's words for a `retire_look` that names no role that works a
// check, no look or no check instance, or that names a phase or carries a task.
const retireLookRefusal = "a supervise retire_look names the implementer or the tester, the look and the time its check opened, and carries no phase and no task"

// reportedRefusal is the validation's words for a supervise row other than a `retire_look` that
// says its look was reported.
const reportedRefusal = "says the look was reported; only a retire_look says it"

// droppedMergeForwardRefusal is the validation's words for a phase-ended message that names a
// dropped merge forward (PhaseEnded.MergeForward) with no head or no base: the message names both
// to the worker it goes to.
const droppedMergeForwardRefusal = "a phase-ended message that names a dropped merge forward names its head and its base"

// droppedMergeForwardRoleRefusal is the validation's words for a phase-ended message whose
// dropped merge forward names no role, or a role no merge forward is asked of: the role is the
// one the message names the merge forward to, the implementer, the merger or a role the issue's
// plan defines (MergeForwardReaches).
const droppedMergeForwardRoleRefusal = "a phase-ended message that names a dropped merge forward names the role it was asked of, the implementer, the merger or a role the issue's plan defines"

// A phase_ended row decodes strictly (DecodeOutboxPayload) whether or not it names a merge
// forward the move into awaiting_children dropped before it landed: a row a release before this
// one wrote, or one that dropped none, carries no `mergeForward`, and a row that dropped one
// carries its head, its base and the role it was asked of under that name.
func TestAPhaseEndedRowDecodesWithAndWithoutADroppedMergeForward(t *testing.T) {
	const reason = "the admission pass stopped the tester's testing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"
	ended := PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: reason}
	dropped := ended
	dropped.MergeForward = &DroppedMergeForward{Head: "c0de", Base: "main", Role: claim.RoleImplementer}
	for _, tc := range []struct {
		name    string
		payload string
		want    PhaseEnded
	}{
		{name: "a row that names no dropped merge forward", payload: `{"role":"tester","from":"testing","to":"awaiting_children","reason":"` + reason + `"}`,
			want: ended},
		{name: "a row that names a dropped merge forward", payload: `{"role":"tester","from":"testing","to":"awaiting_children","reason":"` + reason +
			`","mergeForward":{"head":"c0de","base":"main","role":"implementer"}}`, want: dropped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := OutboxRow{ID: 70, Kind: OutboxKindPhaseEnded, Issue: "LEGION-208", Payload: json.RawMessage(tc.payload)}
			got, err := DecodeOutboxPayload(row)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the row decodes as %#v, %v; want %#v", got, err, tc.want)
			}
		})
	}
}

// An agent_message row decodes strictly (DecodeOutboxPayload) whether or not it carries a
// decision: a row a daemon before the field queued, and one whose message carries no decision,
// name no `decision` and decode with none, and a row whose message carries the person's decision
// on the agent's ask decodes it whole.
func TestAnAgentMessageRowDecodesWithAndWithoutADecision(t *testing.T) {
	const text = "user:person@example.com sent you, in the answer to your ask:\nSelected: B"
	plain := AgentMessage{Role: claim.RoleImplementer, Session: "ses_implementer", Text: text}
	decided := plain
	decided.Decision = &AgentMessageDecision{ID: "dispatch:34", Asker: "user:person@example.com", Ref: "dispatch://LEGION-208/ask/a-1",
		Text: "Selected: B", Answered: true, AskKind: AskQuestion, AskIssue: "LEGION-208"}
	for _, tc := range []struct {
		name    string
		payload string
		want    AgentMessage
	}{
		{name: "a row an earlier daemon queued, which names no decision",
			payload: `{"role":"implementer","session":"ses_implementer","text":"user:person@example.com sent you, in the answer to your ask:\nSelected: B"}`,
			want:    plain},
		{name: "a row that carries a decision",
			payload: `{"role":"implementer","session":"ses_implementer","text":"user:person@example.com sent you, in the answer to your ask:\nSelected: B",` +
				`"decision":{"id":"dispatch:34","asker":"user:person@example.com","ref":"dispatch://LEGION-208/ask/a-1","text":"Selected: B",` +
				`"answered":true,"askKind":"question","askIssue":"LEGION-208"}}`,
			want: decided},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := OutboxRow{ID: 71, Kind: OutboxKindAgentMessage, Issue: "LEGION-208", Payload: json.RawMessage(tc.payload)}
			got, err := DecodeOutboxPayload(row)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the row decodes as %#v, %v; want %#v", got, err, tc.want)
			}
		})
	}
}

// newsOnlyRefusal is the validation's words for a supervise row marked a news-only start that is
// not a start of no task and no entry naming the phase of the holder it tells, or none for an
// architect.
const newsOnlyRefusal = "a supervise start for news alone carries no task and no entry"

// A hook prompt's message is three parts with a blank line between them: the daemon's header,
// the hook's words exactly as the deployment wrote them, and the daemon's remaining facts. The
// counts stand below the words, because the shipped hook's words point at them, and the header
// stands above, because a worker knows a hook by the line it starts with. The counts are listed
// in the order phase.MovePairs() gives, which is neither the map's own order nor
// alphabetical, so two readings of one row read alike. The pull-request sentence stands only for
// an issue with a pull request, and the words of the hook come through whole: a prompt that
// spells a word in angle brackets is published with it, since the daemon substitutes nothing
// into the hook's own text.
func TestAHookPromptStatesTheFactsAndLeavesTheHooksWordsAlone(t *testing.T) {
	const prompt = "This is the third time the work came back. Say what the round missed;\n<count> is no placeholder the daemon fills."
	fired := HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing,
		Count: 3, Counts: map[string]int{"reviewing-implementing": 3, "testing-implementing": 1, "retro-implementing": 2},
		PullRequest: "sjawhar/legion#42", Prompt: prompt}
	want := "Legion hook back-to-implementing on LEGION-208: work went back from reviewing to implementing.\n\n" +
		prompt + "\n\nMoves back this hook counts: 3." +
		" Counts by move: testing-implementing=1, reviewing-implementing=3, retro-implementing=2." +
		" Pull request: sjawhar/legion#42."
	if got := fired.Message("LEGION-208"); got != want {
		t.Fatalf("Message of a firing with a pull request =\n%q\nwant\n%q", got, want)
	}

	noPull := fired
	noPull.PullRequest = ""
	want = "Legion hook back-to-implementing on LEGION-208: work went back from reviewing to implementing.\n\n" +
		prompt + "\n\nMoves back this hook counts: 3." +
		" Counts by move: testing-implementing=1, reviewing-implementing=3, retro-implementing=2."
	if got := noPull.Message("LEGION-208"); got != want {
		t.Fatalf("Message of a firing with no pull request =\n%q\nwant\n%q", got, want)
	}

	// The counts cannot normally be empty, since the firing counted the move that fired it, but a
	// row written any other way says so rather than dropping the sentence.
	counted := fired
	counted.Counts = nil
	counted.PullRequest = ""
	want = "Legion hook back-to-implementing on LEGION-208: work went back from reviewing to implementing.\n\n" +
		prompt + "\n\nMoves back this hook counts: 3. Counts by move: none."
	if got := counted.Message("LEGION-208"); got != want {
		t.Fatalf("Message of a firing that counts nothing =\n%q\nwant\n%q", got, want)
	}
}

// A start the release before this one wrote still decodes. Nothing writes SuperviseRequest's
// Relaunch mark now — a phase worker's start is one row that carries its task
// (workflow.StartOrOwe) — but the previous release wrote the task-less half of a pair with the
// mark on it, and such a row can still be in the outbox when this release deploys. The outbox
// decodes strictly (DisallowUnknownFields) and a refused payload is a row that retries for
// ever, so the field and the validation rule that reads it are kept for one release: the row
// decodes, and the executor acts on the mark nowhere.
func TestAStartTheReleaseBeforeWroteWithTheRelaunchMarkStillDecodes(t *testing.T) {
	row := OutboxRow{ID: 42, Kind: OutboxKindSupervise, Issue: "LEGION-208",
		Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","relaunch":true}`)}
	got, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decoding the start the previous release wrote = %v, want it accepted: a refused payload retries for ever", err)
	}
	want := SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Relaunch: true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload = %#v, want %#v", got, want)
	}
}

// The start a role was owed when the release before this one stopped still decodes and still
// carries its task. That release wrote the token it minted for the start onto the row
// (SuperviseRequest.Assignment, which the phase entry replaced), and such a row is in the outbox
// at the moment this release boots: the upgrade's own fill reads exactly that row's task as the
// work of entry 1 (migrations/20261111225552_phase_entry.up.sql). The outbox decodes strictly
// (DisallowUnknownFields) and record.Postgres.RoleRuns decodes every supervise row of the issues
// it reads, so a refused payload is both a row that retries for ever and an admission pass that
// fails on every fact — which is why the field is kept for one release, written by nothing and
// read by nothing.
func TestAnOwedStartTheReleaseBeforeWroteWithItsAssignmentStillDecodes(t *testing.T) {
	const task = "Test the change. Issue: LEGION-208. Phase: testing."
	row := OutboxRow{ID: 43, Kind: OutboxKindSupervise, Issue: "LEGION-208",
		Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing",` +
			`"assignment":"A1","needsSlot":true,"task":"` + task + `"}`)}
	got, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decoding the start the previous release owed a tester = %v, want it accepted: a refused payload retries for ever and fails the admission pass that reads it", err)
	}
	want := SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1,
		Phase: phase.Testing, Assignment: "A1", NeedsSlot: true, Task: task}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload = %#v, want %#v: the row carries the task the upgrade reads as the work of entry 1", got, want)
	}
	// Nothing writes the field: a start of this release carries its entry and no assignment.
	encoded, err := json.Marshal(SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Entry: 2, NeedsSlot: true, Task: task})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "assignment") {
		t.Fatalf("a start of this release encodes %s, want no assignment field: the entry replaced it", encoded)
	}
}

// A tick notice carries the names of the deployment capabilities with no decision through the
// outbox row and back, and a notice with none carries no such field: the controller's payload
// reads `openCapabilities` only when there is a gap to name.
func TestATickNoticeCarriesItsOpenCapabilitiesThroughTheRow(t *testing.T) {
	now := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		payload ControllerNotice
		field   bool
	}{
		{"a tick naming two gaps", ControllerNotice{Kind: TickNotice, OpenCapabilities: []string{"secrets", "resource-limits"}}, true},
		{"a tick with no gap", ControllerNotice{Kind: TickNotice}, false},
		{"a slot-free wake", ControllerNotice{Kind: SlotFreeNotice}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, err := NewOutboxRow("LEGION", tc.payload, now)
			if err != nil {
				t.Fatalf("NewOutboxRow: %v", err)
			}
			if got := strings.Contains(string(row.Payload), `"openCapabilities"`); got != tc.field {
				t.Fatalf("payload %s carries openCapabilities: %t, want %t", row.Payload, got, tc.field)
			}
			got, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("DecodeOutboxPayload: %v", err)
			}
			if !reflect.DeepEqual(got, tc.payload) {
				t.Fatalf("payload = %#v, want %#v", got, tc.payload)
			}
		})
	}
}

// A parked-decision notice keeps every field through its outbox row, and a spec decision's
// architect notice keeps who made it and where.
func TestAParkedDecisionKeepsItsDecisionThroughTheRow(t *testing.T) {
	now := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	for _, payload := range []OutboxPayload{
		ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionDesignChangesRequested, Root: "LEGION-1", Ref: "dispatch://LEGION-1/spec",
			Actor: "user:alice", Version: 3, Reason: "name the rollback path"},
		ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionAskReply, Root: "LEGION-1", Ref: "dispatch://LEGION-2/comment/c-1", Actor: "user:alice"},
		Notice{Kind: "design-approved", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-1/spec"},
	} {
		row, err := NewOutboxRow("LEGION-1", payload, now)
		if err != nil {
			t.Fatalf("NewOutboxRow(%#v): %v", payload, err)
		}
		got, err := DecodeOutboxPayload(row)
		if err != nil || !reflect.DeepEqual(got, payload) {
			t.Fatalf("decoded %#v, %v; want %#v", got, err, payload)
		}
	}
}

// A person's review of a design document travels as Dispatch recorded it, its mark and the
// document reviewed, on the notices that carry one: the design-approved and
// design-changes-requested notices that report it, the basis-changes-requested notice that reports
// a changes request on an ancestor's document, which the outbox asks again as it asks a
// design-changes-requested one (ChangesRequest), and the parked-decision controller notice that
// relays either spec decision as the notice did, whose publish asks again whether the review stands
// when it relays a changes request. Every other kind is refused them
// (TestNewOutboxRowRefusesInvalidPayloads).
func TestAReviewsMarkAndDocumentTravelOnTheNoticesOfAReview(t *testing.T) {
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	review := EventMark{Seq: 8, At: now.Add(-time.Hour)}
	spec, reason, document := "dispatch://LEGION-1/spec", "name the rollback path", "artifact-1"
	for _, payload := range []OutboxPayload{
		Notice{Kind: "design-approved", Version: 3, Actor: "user:alice", Ref: spec, Review: review,
			Artifact: document},
		Notice{Kind: "design-changes-requested", Version: 3, Reason: reason, Actor: "user:alice",
			Ref: spec, Review: review, Artifact: document},
		Notice{Kind: "basis-changes-requested", Role: claim.RoleArchitect, Version: 3, Reason: reason,
			Actor: "user:alice", Ref: spec, Review: review, Artifact: document},
		ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionDesignChangesRequested,
			Root: "LEGION-1", Ref: spec, Actor: "user:alice", Version: 3, Reason: reason,
			Review: review, Artifact: document},
		ControllerNotice{Kind: ParkedDecisionNotice, Decision: DecisionDesignApproved,
			Root: "LEGION-1", Ref: spec, Actor: "user:alice", Version: 3, Review: review,
			Artifact: document},
	} {
		row, err := NewOutboxRow("LEGION-1", payload, now)
		if err != nil {
			t.Fatalf("NewOutboxRow(%#v): %v", payload, err)
		}
		encoded := string(row.Payload)
		if !strings.Contains(encoded, `"artifact":"artifact-1"`) ||
			!strings.Contains(encoded, `"review":`) {
			t.Fatalf("payload %s, want the review's mark and document in it", row.Payload)
		}
		got, err := DecodeOutboxPayload(row)
		if err != nil || !reflect.DeepEqual(got, payload) {
			t.Fatalf("decoded %#v, %v; want %#v", got, err, payload)
		}
	}
}

// SpecDecision names the three notice kinds a person's spec decision writes, and no other: the
// three basis notices carry an actor and a ref too, and are no spec decision, so the backlog relay
// passes none of them on.
func TestSpecDecisionNamesTheThreeKindsAPersonsSpecDecisionWrites(t *testing.T) {
	for kind, want := range map[NoticeKind]DecisionKind{
		"design-approved":          DecisionDesignApproved,
		"design-changes-requested": DecisionDesignChangesRequested,
		"carried-gate-opened":      DecisionCarriedGateOpened,
		"child-status":             "",
		"worker-died":              "",
		ParkedDecisionNotice:       "",
		"basis-ended":              "",
		"basis-changes-requested":  "",
		"resting-root":             "",
	} {
		got, ok := SpecDecision(kind)
		if got != want || ok != (want != "") {
			t.Errorf("SpecDecision(%q) = %q, %t; want %q, %t", kind, got, ok, want, want != "")
		}
	}
	for actor, want := range map[string]bool{"user:alice": true, "user:": false, "session:s": false, "": false, "agent:user:alice": false} {
		if got := PersonActor(actor); got != want {
			t.Errorf("PersonActor(%q) = %t, want %t", actor, got, want)
		}
	}
}

// The boot's publish of the deployment's design-gate steps is one outbox row addressed to the
// bare project key rather than to an issue. The record's part is three things: the row is due to
// the daemon of that project and to no other, which the same split_part scope answers for a key
// with no hyphen; a boot writes the project's one row of the kind, replacing what a pending row
// carries, so the list waiting for Dispatch is always the list the booting daemon holds; and a
// finished row leaves nothing behind, so the boot after it queues its own.
func TestGatedStepsPublishAtBoot(t *testing.T) {
	now := time.Date(2026, 11, 6, 4, 0, 0, 0, time.UTC)
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	// boot is what openWorkflow does with the list it was configured with: write the project's
	// one publish.
	boot := func(project string, steps []DesignStep) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.EnqueueGatedSteps(ctx, tx, GatedStepsPublish{Project: project, Steps: steps}, now))
		})
	}
	// queued is the one publish the outbox holds for project, by row id and by what it carries.
	queued := func(project string) (int64, GatedStepsPublish) {
		t.Helper()
		var held []OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			held, err = records.DueRows(ctx, tx, project, "", nil, now)
			must(t, err)
		})
		if len(held) != 1 || held[0].Issue != project {
			t.Fatalf("DueRows of %s = %#v, want the one publish addressed to the project key", project, held)
		}
		payload, err := DecodeOutboxPayload(held[0])
		must(t, err)
		publish, ok := payload.(GatedStepsPublish)
		if !ok {
			t.Fatalf("the row of %s decodes as %#v, want a gated-steps publish", project, payload)
		}
		return held[0].ID, publish
	}

	boot("LEGION", []DesignStep{DesignStepCriteria, DesignStepSpec})
	first, publish := queued("LEGION")
	want := GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{DesignStepCriteria, DesignStepSpec}}
	if !reflect.DeepEqual(publish, want) {
		t.Fatalf("the publish carries %#v, want %#v, the configured list in the configured order", publish, want)
	}

	// A second boot on the same list leaves the row it finds where it is, so a restart loop
	// writes no second publish and takes nothing off the backoff the lane has set on this one.
	boot("LEGION", []DesignStep{DesignStepCriteria, DesignStepSpec})
	if id, again := queued("LEGION"); id != first || !reflect.DeepEqual(again, publish) {
		t.Fatalf("a boot on the unchanged list left row %d carrying %#v, want row %d carrying %#v untouched", id, again, first, publish)
	}

	// A boot on a changed list while that row is still pending replaces what it carries: an
	// operator who changes gates.design and restarts while Dispatch has yet to take the publish
	// gets the list this daemon booted on, not the one the boot before it held.
	boot("LEGION", []DesignStep{DesignStepSpec})
	changedRow, changed := queued("LEGION")
	if changedRow != first {
		t.Fatalf("the boot on the changed list wrote row %d beside %d, want the pending row carrying the new list", changedRow, first)
	}
	if want := (GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{DesignStepSpec}}); !reflect.DeepEqual(changed, want) {
		t.Fatalf("the pending publish carries %#v after the boot on a changed list, want %#v", changed, want)
	}

	inTx(t, st, func(tx pgx.Tx) {
		rows, err := records.DueRows(ctx, tx, "INFRA", "", nil, now)
		must(t, err)
		if len(rows) != 0 {
			t.Fatalf("DueRows of INFRA = %#v, want nothing: LEGION's publish is LEGION's daemon's", rows)
		}
	})

	var claimed OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		var ok bool
		var err error
		claimed, ok, err = records.ClaimRow(ctx, tx, changedRow, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("ClaimRow of the publish claimed nothing")
		}
		must(t, records.FinishOutbox(ctx, tx, claimed.ID, claimed.LeaseToken))
	})

	// The run deleted the row, so the next boot publishes whatever it is configured with now: a
	// deployment that gates nothing publishes the empty list rather than nothing at all.
	boot("LEGION", []DesignStep{})
	ran, published := queued("LEGION")
	if ran == changedRow {
		t.Fatalf("the boot after the publish ran reused row %d, want a row of its own", ran)
	}
	if want := (GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{}}); !reflect.DeepEqual(published, want) {
		t.Fatalf("the next boot published %#v, want the empty list of a deployment that gates nothing", published)
	}
}

// LongestPost is what a caller checks before a message is recorded, and Posted is what the runner
// posts, so no row's post may pass a bound the text its caller checked clears: the post of the
// smallest row id and of the largest are the same text but for the marker's digits, and the
// marker of math.MaxInt64 is the longest there is. Each body here stands on a bound — the body
// one block or one unit longer makes a post Dispatch refuses, which the case asserts — so a post
// of some row that measured above LongestPost is refused below rather than passing unnoticed.
// The shapes are the ones where the marker changes the measure: a body ending in a paragraph,
// where the marker is a block of its own, and one ending in an open code fence, where it is code
// inside the last block.
func TestNoRowsPostMeasuresAboveLongestPost(t *testing.T) {
	// The blank line and the longest marker LongestPost puts after a body, which the fenced body
	// below leaves room for inside its last block.
	marker := len(LongestPost(""))
	const fence = "see log\n\n```\n"
	for _, tc := range []struct{ name, body, longer string }{
		{"a body of paragraphs one block short of the bound on blocks",
			strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks-1), "\n\n"),
			strings.TrimSuffix(strings.Repeat("y\n\n", dispatchbody.ItemBlocks), "\n\n")},
		{"a last paragraph on the bound on units, which the marker stands beside",
			strings.Repeat("y", dispatchbody.BlockUnits),
			strings.Repeat("y", dispatchbody.BlockUnits+1)},
		{"an open code fence the marker falls inside, on the bound on units with it",
			fence + strings.Repeat("y", dispatchbody.BlockUnits-len("```\n")-marker),
			fence + strings.Repeat("y", dispatchbody.BlockUnits-len("```\n")-marker+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if over := dispatchbody.Check(LongestPost(tc.body)); over != nil {
				t.Fatalf("the longest post of this body = %v, want one Dispatch takes", over)
			}
			if dispatchbody.Check(LongestPost(tc.longer)) == nil {
				t.Fatalf("the longest post of this body one block or one unit longer is taken too, so the body is not on the bound and no post below could measure above it")
			}
			for _, id := range []int64{1, 9, 10, 99, 100, 1_000_000, math.MaxInt64 - 1, math.MaxInt64} {
				if over := dispatchbody.Check((MessagePost{Body: tc.body}).Posted(id)); over != nil {
					t.Errorf("the post of row %d = %v while the text its caller checked passes, so a body checked here is refused at the post", id, over)
				}
			}
		})
	}
}

// An agent-question notice carries a question of up to AgentQuestionTextLimit characters whole,
// and a longer one cut at that many characters, counted as characters rather than bytes, with a
// note naming its length and where the whole question is.
func TestAnAgentQuestionsTextIsCutAtItsLimitWithANote(t *testing.T) {
	const ref = "dispatch://LEGION-208/message/m-1"
	whole := strings.Repeat("é", AgentQuestionTextLimit)
	if got := AgentQuestionText(whole, ref); got != whole {
		t.Fatalf("a question of exactly the limit = %d characters, want it whole", len([]rune(got)))
	}
	long := whole + "?!"
	got := AgentQuestionText(long, ref)
	want := whole + "\n\n[cut: the question is 2002 characters; the first 2000 are shown, the whole question is at " + ref + "]"
	if got != want {
		t.Fatalf("a question over the limit = %q, want its first %d characters and the note", got[len(whole):], AgentQuestionTextLimit)
	}
}

// An agent-decision notice cuts what a person decided as an agent-question notice cuts a question,
// and its note names a decision.
func TestAnAgentDecisionsTextIsCutAtTheSameLimitWithANote(t *testing.T) {
	const ref = "dispatch://LEGION-208/ask/a-1"
	whole := strings.Repeat("é", AgentQuestionTextLimit)
	if got := AgentDecisionText(whole, ref); got != whole {
		t.Fatalf("a decision of exactly the limit = %d characters, want it whole", len([]rune(got)))
	}
	want := whole + "\n\n[cut: the decision is 2001 characters; the first 2000 are shown, the whole decision is at " + ref + "]"
	if got := AgentDecisionText(whole+"!", ref); got != want {
		t.Fatalf("a decision over the limit = %q, want its first %d characters and the note", got[len(whole):], AgentQuestionTextLimit)
	}
}

// A published notice of every kind the validation takes is still a payload NewOutboxRow accepts,
// so every kind can be re-held. The daemon builds a re-held copy out of the payload the publish
// carried — the listener's report decoded back into a notice (the daemon's exceptionNotice,
// reholdNotice), with the two paced moments put back by hand on the one path that keeps them
// (noticeAnswered) — and validates that copy before queueing it, so a field Published drops that
// the kind's own validation requires makes every re-hold of that kind refused and its architect
// never told, with nothing else to say so.
//
// The table holds one notice of each kind, and the coverage assertion holds it against the
// validation's own list (validNoticeKinds), in both directions, so a kind added to that list
// tomorrow is a row missing here rather than a kind nobody checked, and a kind the table names
// that the validation refuses is named too. Each row is judged by the validation itself rather
// than against a list of field names, so a field a kind comes to require is covered the day it
// is required: Published dropping it fails this test without anybody remembering to name it here.
// Each row then holds the publish to being the notice the daemon wrote, field for field and kind
// by kind, rather than to validating: the validation refuses a field that is missing, and a field
// the publish changes instead of dropping is one it takes.
func TestAPublishedNoticeIsStillAValidOutboxPayload(t *testing.T) {
	answered := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	paced := answered.Add(time.Minute)
	// One notice per kind, each as its own kind's requirements have it: a catch-up carries its
	// account of the tree, an agent-decision the account of what the person decided, the three
	// spec decisions and the three basis notices the person who acted and the reference, and no
	// other kind carries any of those.
	// The pacing's account is a catch-up's alone (Notice.PacedAt, WithPacingOf), so that row alone
	// carries it, every field of it set; the re-hold's restore of it below is a no-op on the rest,
	// as it is in the daemon.
	//
	// A field every row leaves at zero is compared zero to zero, and proves nothing of the field:
	// the comparison below would pass on a publish that dropped it. So the pull-request-missing row carries
	// a Resends of 1, since any non-zero value puts the field in the comparison, and it stays
	// there rather than beside the three set aside. The daemon reads this count off the published
	// payload and nowhere else: it is what stops the
	// re-holds at the cap, and what picks the next copy's delay (the daemon's reholdNotice,
	// notice_exceptions.go). A Published that zeroed it would re-hold every architect notice for
	// ever, and every check above would stay green.
	//
	// The worker-died row carries the failure record the two notices of a claim's failure name
	// (NoticeFailure), for the same reason: the held row is kept for the escalation, which
	// reports a hold rather than a failure and names none, and the record is one field, which a
	// Published that dropped it would drop for both kinds alike.
	every := []Notice{
		{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Tests passed"},
		{Kind: OwnerStepNotice, Role: claim.RoleArchitect, Phase: phase.Accepting, Reason: "Accept LEGION-208.",
			OwnerStep: &NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}},
		// A core-obligation-owner notice is valid with its obligation and a recipient claim of the
		// issue's project, as the validation requires (outbox.go NewOutboxRow, the Notice case's
		// CoreObligationOwnerNotice branch); the adapter's carryTable enqueues it to the issue's
		// architect when an obligation stays open past its work point.
		{Kind: CoreObligationOwnerNotice, Claim: "legion-legion-legion-208-architect",
			Reason:     "Obligation step LEGION-208/default/2/implementer/1 episode 1 remains open after its work point.",
			Obligation: &ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}},
		{Kind: "worker-died", Role: claim.RoleImplementer, Phase: phase.Implementing, Failure: &NoticeFailure{
			Cause: "launch_refused", Detail: "the pod did not start",
			LaunchFailures: FailureBudget{Count: 3, Limit: 3}, Deaths: FailureBudget{Count: 1, Limit: 3},
			PromptFailures: FailureBudget{Limit: 3}, PromptRetires: FailureBudget{Limit: 2}}},
		{Kind: "worker-stalled", Role: claim.RoleImplementer,
			Reason: "the daemon ended the implementer's turn and started a replacement in its place: its agent last stepped at 2026-11-08T08:00:00Z, past the bound this deployment gives the role, and its session was brought back on the replacement the daemon started"},
		{Kind: "worker-silent", Role: claim.RoleTester, Phase: phase.Testing,
			Reason: "LEGION-208's tester is a phase worker nothing will prompt: its process is up and between turns, it holds no task of testing, and its agent last stepped at 2026-11-08T08:00:00Z, 1h0m0s ago, past the bound this deployment gives a phase worker (worker_silence_minutes), so the daemon wrote the start row that sends the phase's task again, on phase entry 2 its run names and its claim was already given. A suspension the operator or the controller holds over the agent refuses that start when the outbox runs it."},
		{Kind: "worker-background-stalled", Role: claim.RoleTester, Phase: phase.Testing,
			Reason: "LEGION-208's tester is waiting on background work of its own that has stood too long: its session reports async-job running and last said so at 2026-11-08T08:00:00Z, 1h0m0s ago, past the bound this deployment sets (worker_background_hours). Nothing was sent to it and nothing will be: the daemon cannot tell a background job that hung from a long one, so this is yours to read."},
		{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: string(HoldEscalated)},
		{Kind: "pr-merged", Role: claim.RoleArchitect, Reason: "pull request #42 merged at c0de"},
		{Kind: PRMergedIntoBaseNotice, Role: claim.RoleArchitect, Reason: "pull request #42 merged into legion/LEGION-208"},
		{Kind: BaseMergedNotice, Role: claim.RoleArchitect,
			Reason: "pull request #12 of LEGION-300 merged at c0de, and pull request #34 of LEGION-410 is still based on its branch legion/LEGION-300"},
		{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect, Reason: "pull request #42 was closed without a merge"},
		{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "the record holds no pull request for LEGION-208", Resends: 1},
		{Kind: "message-refused", Role: claim.RoleArchitect, Reason: "Dispatch refused the message Legion was posting on LEGION-208"},
		{Kind: "session-lost", Role: claim.RoleImplementer, Phase: phase.Implementing,
			Reason: "the session store holds no session for this claim, so its agent starts afresh"},
		{Kind: "session-forgotten", Role: claim.RoleImplementer, Phase: phase.Implementing,
			Reason: "the pod's launcher could not look this claim's session up by its id, and Oh My Pi did not resume it by that id, so its agent starts afresh"},
		{Kind: "session-store-fault", Role: claim.RoleImplementer, Phase: phase.Implementing,
			Reason: "the session store did not answer, so this claim's agent is not started again yet"},
		{Kind: "design-approved", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-208/spec"},
		{Kind: "design-changes-requested", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-208/spec", Reason: "name the rollback path"},
		{Kind: "carried-gate-opened", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-208/spec", Reason: "the gate came with the hand-over"},
		{Kind: "basis-ended", Role: claim.RoleArchitect, Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-100/spec",
			Reason: "a person requested changes on version 3 of LEGION-100's spec, so the spec step of LEGION-208 no longer waits on it"},
		{Kind: "basis-changes-requested", Role: claim.RoleArchitect, Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-100/spec",
			Reason: "name the rollback path"},
		{Kind: "resting-root", Role: claim.RoleArchitect, Version: 3, Ref: "dispatch://LEGION-100/spec",
			Reason: "the spec step of LEGION-208 rests on version 3 of LEGION-100's spec"},
		{Kind: "child-closed", Role: claim.RoleArchitect, Reason: "LEGION-209 is done"},
		{Kind: "child-status", Role: claim.RoleArchitect, Reason: "LEGION-209 is todo; it runs again under LEGION-208"},
		{Kind: "children-first", Role: claim.RoleArchitect, Reason: "LEGION-208 starts no phase of its own while LEGION-209 is open under it"},
		{Kind: "awaiting-children", Role: claim.RoleArchitect, Phase: phase.Testing, Summary: "Tests passed",
			Reason: "LEGION-208 is in awaiting_children, holding the start of reviewing: the tester completed testing"},
		{Kind: "child-release-stalled", Role: claim.RoleArchitect, Reason: "LEGION-209 has waited for its release since 2026-11-08T09:00:00Z"},
		{Kind: "child-not-recorded", Role: claim.RoleArchitect, Reason: "LEGION-209 was not recorded under your tree: the review App is not installed on acme/gadgets; the daemon said so on the issue. Set a repository both Legion Apps are installed on, spelled as GitHub spells it (dispatch issue-update --repo owner/name), then release it again."},
		{Kind: "catch-up", Role: claim.RoleArchitect, PacedAt: paced, PacedFrom: answered, PacedTurns: 3,
			PacedDue: paced.Add(-time.Second), PacedPassedBy: 2, PacedLeftAhead: 1, PacedLate: time.Second,
			Reason: "the tree of LEGION-208 at generation 3 as the daemon records it now; start or resume it as your role says",
			CatchUp: &CatchUp{Generation: 3, Launch: 2, CatchUpTree: CatchUpTree{
				// Two steps on an ancestor's basis: the spec step waiting on its request, beside a
				// person's approval of an earlier version of the root's own spec, and the criteria
				// step open on its approval (dispatch://INFRA-3320, R2).
				Gates: []CatchUpGate{
					{Step: DesignStepSpec, Gated: true, Artifact: "artifact-208", Version: 3, Approved: 2, Pending: true,
						Basis: &CatchUpBasis{Issue: "LEGION-100", Artifact: "artifact-100", Version: 2, Ask: "ask-100"}},
					{Step: DesignStepCriteria, Gated: true, Artifact: "artifact-208-verification", Version: 2, Open: true,
						Basis: &CatchUpBasis{Issue: "LEGION-100", Artifact: "artifact-100-verification", Version: 4, Approver: "user:alice", ApprovedAt: answered}},
				},
				Issues: []CatchUpIssue{{Key: "LEGION-208", Title: "The outbox's notices", Phase: phase.Implementing, Status: "in_progress"}}}}},
		{Kind: "checks-red", Role: claim.RoleArchitect, Phase: phase.Testing, Reason: "CI is red at head: pytest"},
		{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: "alice", Reason: "the review round has not ended",
			Topic: "notifications.role.legion-LEGION-208-reviewer"},
		{Kind: "status-reasserted", Role: claim.RoleArchitect, Reason: "session ses_1 set LEGION-208 to todo, and the daemon set it back to in_progress"},
		{Kind: AgentDecisionNotice, Role: claim.RoleTester, AgentDecision: &AgentDecision{
			ID: "dispatch:34", Issue: "LEGION-209", Session: "ses_tester", Asker: "user:person",
			Ref: "dispatch://LEGION-209/ask/a-1", Text: "Selected: B"}},
		{Kind: ProviderErrorsNotice, Role: claim.RoleImplementer,
			Reason: "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"},
		{Kind: ClaimWriteRefusedNotice, Role: claim.RoleImplementer,
			Reason: "The daemon did not keep the new state of the implementer claim of LEGION-208 at generation 3, because the store refused the claim write. " +
				"The store call was PutClaim. The state in the store is idle, and the refused state was suspended."},
		{Kind: "task-stopped", Role: claim.RoleReviewer, Phase: phase.Reviewing, StoppedBy: "legion-legion-legion-208-architect",
			Reason: "task a of LEGION-208 was stopped by its owner, the architect legion-legion-legion-208-architect"},
		{Kind: "plan-not-taken", Role: claim.RoleArchitect,
			Reason: "The first step of LEGION-209 took no plan of an earlier owner: version 1 of document 6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80, given by legion-legion-legion-208-architect. It runs the default steps. To run a plan it did not take, give it again with register_plan as your own."},
		{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro,
			Reason: "LEGION-208 passed its last step, and Legion holds it before its retro while these issues beneath it are still in the workflow: LEGION-209. A parent is accepted only once no issue beneath it is still in the workflow and not in verifying. Run each one to done, or end it; Legion starts the retro when the last one leaves. " +
				StatusNotTakenYet + " " + EndChildRule},
		{Kind: "pr-closed-others-open", Role: claim.RoleArchitect,
			Reason: "acme/widgets#41 of LEGION-208 was closed without a merge. These pull requests of LEGION-208 are still open: acme/gadgets#7."},
		{Kind: "pr-holds-close", Role: claim.RoleArchitect,
			Reason: "acme/gadgets#7 holds the close of LEGION-208: it is open, and LEGION-208 links it. Remove its link, or have it merged."},
		{Kind: "pr-link-refused", Role: claim.RoleArchitect,
			Reason: "LEGION-208 links acme/gadgets#7, whose head is in a fork, so it is no pull request of LEGION-208."},
		{Kind: TaskJoinFailedNotice, Role: claim.RoleArchitect,
			Reason: "task d of LEGION-208 waits for the join of its needs: GitHub has no branch legion/LEGION-208.c of its need c. Push that branch again, or stop the task with stop_task."},
		{Kind: "next-change-workspace", Role: claim.RoleImplementer, Phase: phase.Implementing,
			Reason: "The implementer's task of the next change of LEGION-208, written before the change's working copy was started at legion/LEGION-208, waits. Its shim did not start the working copy there. The shim answered: Bookmark legion/LEGION-208 is conflicted."},
		{Kind: "worker-restarts-stopped", Role: claim.RoleTester, Phase: phase.Testing,
			Reason: "the tester's session of task a of LEGION-208, the claim legion-legion-legion-208-tester at run 1 of the step at place 3, ended at least 3 times, so the workflow starts it no more. Find what ends it, then escalate (the legion tool's escalate) to ask the controller to retry the claim legion-legion-legion-208-tester (legion claims retry) once that is fixed."},
		{Kind: "close-waits", Role: claim.RoleArchitect, Reason: "ACME-1 merged and waits for its checks before it closes. Read close-wait.md for the wait."},
		{Kind: "check-failed", Role: claim.RoleArchitect, Reason: "Check c-done of ACME-1 failed: result result-7 at commit c0de."},
		{Kind: "check-unknown", Role: claim.RoleArchitect, Reason: "Check c-done of ACME-1 has a pass and a fail at the same commit."},
		{Kind: "defect-reported", Role: claim.RoleArchitect, Reason: "The merger reported a defect of ACME-1: the retry never stops."},
		{Kind: "next-change", Role: claim.RoleArchitect, Reason: "ACME-1 starts its next change at generation 4 for check c-done."},
		{Kind: "close-wait-no-result", Role: claim.RoleArchitect, Reason: "The production check of ACME-1 closed, and check c-done still has no result."},
		{Kind: "close-wait-standing", Role: claim.RoleArchitect, Reason: "ACME-1 still waits for check c-done, which has no result since 2026-11-08."},
		{Kind: "checks-unapproved", Role: claim.RoleArchitect, Reason: "The approved Verification document of ACME-1 no longer holds check c-done."},
		{Kind: WorkspaceKeptNotice, Role: claim.RoleArchitect,
			Reason: "The daemon did not delete the pod of LEGION-209 (pod pod-uid). No role process runs in this pod, so the pod's launcher read its workspace before the delete."},
		{Kind: WorkspaceTakenNotice, Role: claim.RoleArchitect,
			Reason: "The daemon replaced the pod of LEGION-209 (pod pod-uid). The read of the workspace before the replacement found one commit that no branch or tag on origin holds."},
		{Kind: WorkspaceNoReaderNotice, Role: claim.RoleArchitect,
			Reason: "The daemon keeps the pod of LEGION-209 (pod pod-uid). No path of the pod can read its workspace, so the idle release cannot show that it holds no work. The daemon does not read this pod again on a timer."},
		{Kind: HookPromptUndeliveredNotice, Role: claim.RoleArchitect,
			Reason: "Legion hook back-to-implementing's prompt to the implementer of LEGION-208 was not delivered, because the implementer's claim is failed."},
		{Kind: BranchRefusedNotice, Role: claim.RoleArchitect,
			Reason: "Legion could not create branch legion/LEGION-208 on GitHub, and this create is not retried. The refusal is forbidden. " +
				"The error of the write, in quotes, is: \"GitHub answered POST /git/refs with 403\". The issue's next branch row — its first " +
				"phase's start or a re-admission — tries the create again, and until one passes a role's first push must create the branch. " +
				"Ask a person to fix the refusal."},
		{Kind: VolumeNearFullNotice, Role: claim.RoleArchitect,
			Reason: "the volume LEGION-208's roles share on pod pod-uid was still above its low mark when the sweep ended",
			Volume: &VolumeNearFull{PodUID: "pod-uid", Trimmer: "trim-1", Episode: 2, RaisedBy: "rise",
				UsedBytes: 48 << 30, FreeBytes: 2 << 30, FreedBytes: 1 << 30,
				StopReason: "nothing left older than the minimum age", RefusedReads: []string{"pid 42"},
				Sizes: []VolumeSize{{Path: "caches/uv", Bytes: 12 << 30, BytesOverHour: 11 << 30, BytesOverDay: 9 << 30,
					Refused: "caches/uv/.../locked (depth 2)", Refusals: 3}},
				SizesAt: answered, SizesPartial: true, SizesMissing: []VolumeMissing{{Path: "workspaces/LEGION-209", Reason: "openat: permission denied"}},
				Faults: []string{"read the volume: panic: runtime error\nmain.go:1"}}},
	}

	byKind := make(map[NoticeKind]Notice, len(every))
	for _, notice := range every {
		if _, twice := byKind[notice.Kind]; twice {
			t.Fatalf("the table holds two %s notices, want one of each kind", notice.Kind)
		}
		byKind[notice.Kind] = notice
	}
	for _, kind := range validNoticeKinds {
		if _, named := byKind[kind]; !named {
			t.Errorf("the validation takes a %s notice and the table holds none: add one, or a publish that drops what that kind requires passes here unseen", kind)
		}
	}
	for kind := range byKind {
		if !validNoticeKind(kind) {
			t.Errorf("the table holds a %s notice, which is no kind the validation takes", kind)
		}
	}

	for _, notice := range every {
		t.Run(string(notice.Kind), func(t *testing.T) {
			if _, err := NewOutboxRow("LEGION-208", notice, paced); err != nil {
				t.Fatalf("the notice the daemon writes is refused before any publish: %v", err)
			}
			published, _ := notice.Published(41)
			// The copy the re-hold builds is this payload, with the pacing's account put back at the
			// site that builds it (WithPacingOf); what Published dropped of the kind's own fields is
			// not put back anywhere, so the copy is refused for want of it.
			copied := published.WithPacingOf(notice)
			if _, err := NewOutboxRow("LEGION-208", copied, paced); err != nil {
				t.Fatalf("the re-held copy of a published %s notice is refused, so its architect is never told: %v", notice.Kind, err)
			}

			// Valid is not the same as unchanged. The validation refuses only a field a kind
			// requires and does not hold — a catch-up without its account of the tree — so a
			// publish that moved a field rather than dropping it would pass every check above
			// and leave the re-held copy carrying something its architect was never owed. The
			// comparison below runs over the wire form the re-hold reads the copy back from,
			// decoded the way the daemon's exceptionNotice decodes the listener's report, with
			// unknown fields refused, so a field the publish renames or invents is caught here
			// too.
			wire, err := json.Marshal(published)
			if err != nil {
				t.Fatalf("the published %s notice does not marshal, so no listener could carry it: %v", notice.Kind, err)
			}
			var back Notice
			decoder := json.NewDecoder(strings.NewReader(string(wire)))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&back); err != nil {
				t.Fatalf("the published %s notice does not read back as a notice, so no re-hold of it can be built: %v", notice.Kind, err)
			}
			// Set aside are the publish's own changes, the daemon's own bookkeeping of the row,
			// and nothing else: everything a kind carries is the architect's and must cross the
			// publish untouched. The pacing's account is set aside on the side the daemon wrote
			// alone, so a publish that let any of it through fails here. Resends is bookkeeping too
			// and is not among them, because the re-hold reads it back off the publish: the
			// pull-request-missing row above carries one, so the publish is held to carrying it on.
			want := notice.WithPacingOf(Notice{})
			want.ResendOf, back.ResendOf = 0, 0
			if !reflect.DeepEqual(back, want) {
				// Both are printed as the wire carries them: %#v prints a pointer field's
				// address rather than the wait or the account behind it, which is where the
				// kinds that carry one differ. Neither Marshal can fail, the one above having
				// just marshalled these very fields.
				gotWire, _ := json.Marshal(back)
				wantWire, _ := json.Marshal(want)
				t.Fatalf("the published %s notice is %s, want %s: a published notice that is not the notice the daemon wrote means the re-held copy is not the one its architect was owed", notice.Kind, gotWire, wantWire)
			}
		})
	}
}

// A catch-up of a root that a hand-over created with its old root's gate (workflow's catch_up.go
// sets Carried from the hand-over's GateCarried) is published with `carried` true in its
// `catch_up` object, the field its architect reads to know the gate came with the hand-over. The
// published notice is read back as raw JSON, by the two keys spelled here, and not decoded through
// CatchUp's own tags, which would follow a renamed tag and still pass.
func TestACarriedCatchUpIsPublishedWithCarriedTrue(t *testing.T) {
	notice := Notice{Kind: "catch-up", Role: claim.RoleArchitect,
		CatchUp: &CatchUp{Generation: 3, Launch: 1, HandedOver: true, Carried: true,
			Gates:  []CatchUpGate{{Step: DesignStepSpec, Gated: true, Artifact: "artifact-208", Version: 3, Approved: 3, Open: true}},
			Issues: []CatchUpIssue{{Key: "LEGION-208", Title: "The outbox's notices", Phase: phase.Implementing, Status: "in_progress"}}}}
	if _, err := NewOutboxRow("LEGION-208", notice, time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("the carried catch-up the daemon writes is refused: %v", err)
	}
	published, _ := notice.Published(41)
	wire, err := json.Marshal(published)
	if err != nil {
		t.Fatalf("the published catch-up does not marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(wire, &fields); err != nil {
		t.Fatalf("read the published notice back: %v", err)
	}
	var catchUp map[string]json.RawMessage
	if err := json.Unmarshal(fields["catch_up"], &catchUp); err != nil {
		t.Fatalf("the published notice %s holds no catch_up object: %v", wire, err)
	}
	if got := string(catchUp["carried"]); got != "true" {
		t.Errorf("the published catch-up writes carried as %q, want true: %s", got, wire)
	}
}

// A merge forward holds a role while it waits to land (dispatch://INFRA-2746 R1, the fifth term
// of what a claim owes): the ask is the open ask of the head the pull request stands at
// (OpenMergeForward: of that head, not landed, on a pull request that is open), its asked role
// still owes the merge where the issue stands (MergeForwardOwedAt), its hold told the role that
// works the phase the issue stands in to stop and wait for the new head (MergeForwardHold), and
// that role is not the one the ask names (MergeForward.Asked). The table runs every role against
// every phase of the default steps' line (phase.Order), planning included: a task may place a
// planner step after the implementer, and a merge forward stands in that planning
// (classify.MergeForwardStands; workflow's TestAPlannerAfterTheImplementerIsHeldAndFenced). So a
// role or a phase added later joins it: an ask made in the phase, which names no role, holds the
// planner in planning, the tester in testing, the reviewer in reviewing and the merger in merging,
// and no other pairing, and a pull request that is closed, which gets no push and no landing,
// holds no role in any phase. The implementer is held in neither implementing nor retro, where the
// merge is its own open work, and the architect is held in accepting by nothing, its checks-red
// notice being what tells it. Each held pairing is then held no more once the ask landed, for an
// ask of another head and for an ask the implementer was told is withdrawn; and nothing is held
// with no pull request or no ask. An ask of the implementer made in another phase after
// implementing stays the implementer's into each phase the issue moves to and holds the planner,
// the tester and the reviewer there too (workflow's holdStartedWorker), while an ask made in
// implementing covers implementing alone and holds them nowhere. Implementing is the implementation
// step of today's steps, so an ask made there is recorded as made at that step (MergeForward.Own),
// as the workflow writes it and migration 20261205150818 marks it on an ask an earlier release
// recorded; the fixtures record it so.
//
// In merging the merger is held exactly where the move into merging holds it rather than asking
// it (workflow's mergeForwardOnEntry, holdStartedWorker; cybermonklabs/legion#4979), and while the
// ask has not landed: an ask of the head made of another role in a phase other than implementing,
// or one that records no asked role. The merger the daemon asked in merging is not held, since the
// merge is its own work; an ask of the implementer made in any phase after implementing and
// carried into merging holds it (the rows carry one from testing and one from reviewing, and one
// from accepting holds it alike), and so does an ask with no role that a daemon before #4979
// wrote, made in merging or carried into it from a phase other than implementing; an ask made in
// implementing, which the move into merging asks again, holds it not; and once such an ask
// landed, or while it is of another head, it holds no role at all.
func TestMergeForwardHoldsOnlyTheRolesItsHoldReachesAtItsHeadAndPhaseUntilItLands(t *testing.T) {
	const head, landed, older = "c0de", "d00d", "beef"
	asked := func(of string, in phase.Phase) *PullRequest {
		return &PullRequest{State: PullRequestOpen, Number: 42, HeadSHA: head,
			MergeForward: &MergeForward{Head: of, Base: "main", Phase: in, Own: in == phase.Implementing, Why: ConflictCheckNotGreen}}
	}
	// standing is an issue at at that runs the step of today's line there (RunningOf of a run with
	// no plan rows): the worker a hold reaches is the role of a step the issue runs
	// (MergeForwardWorker, Issue.RunWorkerAt), never one read from the phase alone.
	standing := func(at phase.Phase) Issue {
		return Issue{Phase: at, Running: RunningOf(PhaseCopy{Phase: at}, false, nil)}
	}
	held := map[phase.Phase]claim.Role{phase.Planning: claim.RolePlanner, phase.Testing: claim.RoleTester,
		phase.Reviewing: claim.RoleReviewer, phase.Merging: claim.RoleMerger}
	roles := append([]claim.Role{claim.RoleController}, claim.Roles...)
	for _, at := range phase.Order {
		for _, role := range roles {
			if got, want := MergeForwardHolds(asked(head, at), standing(at), nil, at, role), held[at] == role; got != want {
				t.Errorf("an ask of the head made in %s holds the %s in %s = %t, want %t", at, role, at, got, want)
			}
			closed := asked(head, at)
			closed.State = PullRequestClosed
			if MergeForwardHolds(closed, standing(at), nil, at, role) {
				t.Errorf("a pull request closed with its ask of %s standing holds the %s in %s, want no hold: it gets no push and no landing", at, role, at)
			}
		}
	}
	for _, named := range []struct {
		role claim.Role
		at   phase.Phase
	}{{claim.RoleImplementer, phase.Implementing}, {claim.RoleImplementer, phase.Retro}, {claim.RoleArchitect, phase.Accepting}} {
		if MergeForwardHolds(asked(head, named.at), standing(named.at), nil, named.at, named.role) {
			t.Errorf("an ask of the head made in %s holds the %s, want no hold: the hold does not reach it", named.at, named.role)
		}
	}
	// Admitted is the phase the issue's architect works, which no place of today's line runs as
	// (lineRole names no role there), and no merge forward stands there
	// (classify.MergeForwardStands). An ask the record names at admitted holds no role, the
	// architect included, since the hold reaches the planner, the tester, the reviewer and the
	// merger alone.
	for _, role := range roles {
		if MergeForwardHolds(asked(head, phase.Admitted), standing(phase.Admitted), nil, phase.Admitted, role) {
			t.Errorf("an ask of the head made in admitted holds the %s, want no hold: the hold reaches no role that works admitted", role)
		}
	}
	if len(held) != 4 {
		t.Fatalf("the table holds %d pairings, want the four the hold reaches", len(held))
	}
	for at, role := range held {
		pullRequest := asked(head, at)
		pullRequest.HeadSHA, pullRequest.MergeForward.Landed = landed, landed
		if MergeForwardHolds(pullRequest, standing(at), nil, at, role) {
			t.Errorf("an ask made in %s that landed at %s still holds the %s, want no hold", at, landed, role)
		}
		if MergeForwardHolds(asked(older, at), standing(at), nil, at, role) {
			t.Errorf("an ask of head %s made in %s holds the %s while the pull request stands at %s, want no hold", older, at, role, head)
		}
		// An ask of the implementer made in any other phase of the line but implementing, a
		// planning after the implementer included, is carried into at and holds its worker there;
		// the ask of implementing holds it nowhere. In merging the merging rows below say the same.
		for _, other := range phase.Order {
			if other == at || at == phase.Merging {
				continue
			}
			if got, want := MergeForwardHolds(asked(head, other), standing(at), nil, at, role), other != phase.Implementing; got != want {
				t.Errorf("an ask made in %s holds the %s in %s = %t, want %t", other, role, at, got, want)
			}
		}
		if MergeForwardHolds(nil, standing(at), nil, at, role) {
			t.Errorf("no pull request holds the %s in %s, want no hold", role, at)
		}
		if MergeForwardHolds(&PullRequest{State: PullRequestOpen, Number: 42, HeadSHA: head}, standing(at), nil, at, role) {
			t.Errorf("a pull request with no ask holds the %s in %s, want no hold", role, at)
		}
		withdrawn := asked(head, at)
		withdrawn.MergeForward.Withdrawn = true
		if MergeForwardHolds(withdrawn, standing(at), nil, at, role) {
			t.Errorf("an ask made in %s that the implementer was told is withdrawn holds the %s in %s, want no hold", at, role, at)
		}
	}

	askedOf := func(of string, role claim.Role, in phase.Phase) *PullRequest {
		pullRequest := asked(of, in)
		pullRequest.MergeForward.Role = role
		return pullRequest
	}
	landedAt := func(pullRequest *PullRequest) *PullRequest {
		pullRequest.HeadSHA, pullRequest.MergeForward.Landed = landed, landed
		return pullRequest
	}
	for _, merging := range []struct {
		name string
		pr   *PullRequest
		// held is whether the ask holds the merger; it holds no other role in merging.
		held bool
	}{
		{name: "the merger asked in merging", pr: askedOf(head, claim.RoleMerger, phase.Merging)},
		{name: "an ask of the implementer made in reviewing, carried into merging, not landed",
			pr: askedOf(head, claim.RoleImplementer, phase.Reviewing), held: true},
		{name: "an ask of the implementer made in testing, carried into merging, not landed",
			pr: askedOf(head, claim.RoleImplementer, phase.Testing), held: true},
		{name: "an ask that records no asked role, made in merging", pr: askedOf(head, "", phase.Merging), held: true},
		{name: "an ask that records no asked role, made in reviewing and carried into merging",
			pr: askedOf(head, "", phase.Reviewing), held: true},
		{name: "an ask of the implementer made in implementing, carried into merging", pr: askedOf(head, claim.RoleImplementer, phase.Implementing)},
		{name: "an ask that records no asked role, made in implementing and carried into merging",
			pr: askedOf(head, "", phase.Implementing)},
		{name: "an ask of the implementer made in reviewing that landed", pr: landedAt(askedOf(head, claim.RoleImplementer, phase.Reviewing))},
		{name: "an ask that records no asked role, made in merging, that landed", pr: landedAt(askedOf(head, "", phase.Merging))},
		{name: "the merger asked in merging, its ask landed", pr: landedAt(askedOf(head, claim.RoleMerger, phase.Merging))},
		{name: "an ask of the implementer made in reviewing, of another head", pr: askedOf(older, claim.RoleImplementer, phase.Reviewing)},
		{name: "an ask that records no asked role, made in merging, of another head", pr: askedOf(older, "", phase.Merging)},
	} {
		for _, role := range roles {
			if got, want := MergeForwardHolds(merging.pr, standing(phase.Merging), nil, phase.Merging, role), merging.held && role == claim.RoleMerger; got != want {
				t.Errorf("%s holds the %s in merging = %t, want %t", merging.name, role, got, want)
			}
		}
	}
}

// At step the worker a merge forward's hold reaches is the role of the running step, which the
// issue names (Issue.RunWorkerAt, MergeForwardWorker) and the phase alone cannot: an ask of the
// implementer made after implementing, in step or carried into it, holds the checker of a task at
// the checker's step and no other role, another role of the issue's plan and Legion's tester
// included. A landed ask, an ask of another head and an ask made in implementing hold it not, as
// they hold no worker of any other phase; and an issue at step that runs no step there
// holds nobody. The owed route, the idle view and a backstop's writer read this rule at step
// (api's owedBy, FillIdleClaims, internal/daemon's getsBackstop).
func TestMergeForwardHoldsTheRoleOfTheRunningStepAtStep(t *testing.T) {
	const head, landed, older = "c0de", "d00d", "beef"
	// An ask made in implementing is made at the implementation step of today's steps (Own).
	asked := func(of string, in phase.Phase) *PullRequest {
		return &PullRequest{State: PullRequestOpen, Number: 42, HeadSHA: head,
			MergeForward: &MergeForward{Head: of, Base: "main", Phase: in, Own: in == phase.Implementing, Role: claim.RoleImplementer, Why: ConflictCheckNotGreen}}
	}
	atChecker := Issue{Key: "LEGION-208", Phase: phase.Step,
		Running: []RunningStep{{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 2}, Role: "checker", Phase: phase.Step, Agent: "checker"}}}
	roles := append([]claim.Role{claim.RoleController, "checker", "linter"}, claim.Roles...)
	for _, in := range []phase.Phase{phase.Step, phase.Testing} {
		for _, role := range roles {
			if got, want := MergeForwardHolds(asked(head, in), atChecker, nil, phase.Step, role), role == "checker"; got != want {
				t.Errorf("an ask of the implementer made in %s holds the %s at the checker's step = %t, want %t", in, role, got, want)
			}
			if MergeForwardHolds(asked(head, in), Issue{Key: "LEGION-208", Phase: phase.Step}, nil, phase.Step, role) {
				t.Errorf("an ask made in %s holds the %s at a step whose role the issue does not name, want no hold", in, role)
			}
		}
	}
	landedAsk := asked(head, phase.Step)
	landedAsk.HeadSHA, landedAsk.MergeForward.Landed = landed, landed
	for name, pullRequest := range map[string]*PullRequest{
		"an ask that landed":          landedAsk,
		"an ask of another head":      asked(older, phase.Step),
		"an ask made in implementing": asked(head, phase.Implementing),
		"no pull request":             nil,
		"a pull request with no ask":  {State: PullRequestOpen, Number: 42, HeadSHA: head},
	} {
		if MergeForwardHolds(pullRequest, atChecker, nil, phase.Step, "checker") {
			t.Errorf("%s holds the checker at its step, want no hold", name)
		}
	}
}

// A phase-ended message gives R10's words (dispatch://INFRA-3320 R10) in one of three forms, word
// for word. Each says that the phase ended and no task follows, that a completion of it is
// refused, and that the issue's next task comes once its children are finished, and ends with the
// reason that names the open children.
//
//   - The plain form, where the move dropped no merge forward that had not landed: the worker
//     commits and pushes what it has and does no more work on the phase. The implementer is told
//     the same, so the role alone does not choose the form.
//   - The asked role's form, where the move dropped one and the worker is the role it was asked
//     of, here the implementer: the plain words, with the dropped merge forward named (the issue,
//     the base and the head), the rule that a role that has begun the merge finishes it, pushes it
//     and does nothing more and one that has not begun it begins none, and that the daemon does
//     not ask for it again and the role merges the base forward only once GitHub reads the pull
//     request CONFLICTING.
//   - Any other worker's form, where the move dropped one: "Commit and push" gives way to writing
//     and pushing nothing more, because the role it was asked of may be merging in the workspace
//     they share, and putting what it found on the Dispatch issue.
//
// The same words are asserted by internal/admit's TestParentWaitsHoldsEveryPhaseStart.
func TestAPhaseEndedMessageIntoAwaitingChildrenGivesTheWaitsOwnWords(t *testing.T) {
	const reason = "the admission pass stopped the %s's %s phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo), LEGION-210 (backlog)"
	tested, implemented := fmt.Sprintf(reason, "tester", "testing"), fmt.Sprintf(reason, "implementer", "implementing")
	dropped := &DroppedMergeForward{Head: "c0de", Base: "main", Role: claim.RoleImplementer}
	for _, tc := range []struct {
		name  string
		ended PhaseEnded
		want  string
	}{
		{name: "the plain form to the tester",
			ended: PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: tested},
			want: "LEGION-208: the daemon ended your testing phase, and the issue is in awaiting_children now: it waits on its open Dispatch children, and no task of yours follows." +
				" A completion of testing is refused (HANDOFF_NOT_CURRENT_PHASE)." +
				" Commit and push what you have to the issue's branch, and do no more work on testing." +
				" The daemon gives the issue its next task once its children are finished." +
				" Nothing of yours is stopped: your turn, your jobs, your process and your session run on." +
				" Reason: " + tested + "."},
		{name: "the plain form to the implementer",
			ended: PhaseEnded{Role: claim.RoleImplementer, From: phase.Implementing, To: phase.AwaitingChildren, Reason: implemented},
			want: "LEGION-208: the daemon ended your implementing phase, and the issue is in awaiting_children now: it waits on its open Dispatch children, and no task of yours follows." +
				" A completion of implementing is refused (HANDOFF_NOT_CURRENT_PHASE)." +
				" Commit and push what you have to the issue's branch, and do no more work on implementing." +
				" The daemon gives the issue its next task once its children are finished." +
				" Nothing of yours is stopped: your turn, your jobs, your process and your session run on." +
				" Reason: " + implemented + "."},
		{name: "the implementer's form, under a merge forward the move dropped before it landed",
			ended: PhaseEnded{Role: claim.RoleImplementer, From: phase.Implementing, To: phase.AwaitingChildren, Reason: implemented, MergeForward: dropped},
			want: "LEGION-208: the daemon ended your implementing phase, and the issue is in awaiting_children now: it waits on its open Dispatch children, and no task of yours follows." +
				" A completion of implementing is refused (HANDOFF_NOT_CURRENT_PHASE)." +
				" Commit and push what you have to the issue's branch, and do no more work on implementing." +
				" The daemon dropped the merge forward of main onto head c0de that it asked of you for LEGION-208: if you have begun that merge, finish it, push it and do nothing more; if you have not begun it, begin none." +
				" The daemon does not ask for that merge forward again: in a later task of the issue, merge main forward only once GitHub reads its pull request CONFLICTING." +
				" The daemon gives the issue its next task once its children are finished." +
				" Nothing of yours is stopped: your turn, your jobs, your process and your session run on." +
				" Reason: " + implemented + "."},
		{name: "another worker's form, under a merge forward the move dropped before it landed",
			ended: PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: tested, MergeForward: dropped},
			want: "LEGION-208: the daemon ended your testing phase, and the issue is in awaiting_children now: it waits on its open Dispatch children, and no task of yours follows." +
				" A completion of testing is refused (HANDOFF_NOT_CURRENT_PHASE)." +
				" Write and push nothing more, because the implementer may be merging in the workspace you share: put what you found on the Dispatch issue, and do no more work on testing." +
				" The daemon gives the issue its next task once its children are finished." +
				" Nothing of yours is stopped: your turn, your jobs, your process and your session run on." +
				" Reason: " + tested + "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ended.Message("LEGION-208"); got != tc.want {
				t.Fatalf("the message = %q, want %q", got, tc.want)
			}
		})
	}
}

// A queued review (MergeForwardReview), which nothing writes, tells the reviewer to report
// what it decided to the architect and to the worker of the phase the issue stands in, which can
// act on a request for changes there. A reviewer step that ran before a tester step is asked while
// the issue stands in testing, so it tells the tester too. In accepting the architect holds the
// phase, so it alone is told.
func TestAMergeForwardReviewTellsTheArchitectAndTheWorkerOfThePhase(t *testing.T) {
	for at, want := range map[phase.Phase]claim.Role{
		phase.Testing:   claim.RoleTester,
		phase.Accepting: "",
		phase.Retro:     claim.RoleImplementer,
		phase.Merging:   claim.RoleMerger,
	} {
		review := MergeForwardMessage{Role: claim.RoleReviewer, Step: MergeForwardReview, Head: "c0de", Landed: "d00d", Base: "main",
			Phase: at, PullRequest: 42}
		if got := review.tells(); got != want {
			t.Errorf("the review in %s tells %q beside the architect, want %q", at, got, want)
		}
	}
}

// The end of a step names the model its role was set to and each model that answered, with its
// calls. Dispatch refuses a whole write that breaks a rule of those two fields (400 STEP_INPUT),
// which ends the row, and the step's end would never land. So the record is held to Dispatch's
// rules where it is queued and where a stored row is read: at most the 16 answers a step record
// holds, at least one call each, each model once, and every name in the form of a step's agent
// text. A list with no entry, a step with no call, is taken and stored as one. A pointer to a nil
// list is refused where it is queued: stored as null, it would read back as not known. A record
// that does not know its answers leaves the field out. A set model of "" is taken, since Dispatch
// takes any text field sent as "" as left out.
func TestAStepRecordPayloadHoldsItsAnswersToTheirRules(t *testing.T) {
	ended := time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)
	end := func(setModel *string, answers *[]ModelCalls) StepRecord {
		model := "anthropic/claude-opus-5"
		return StepRecord{ID: stepRecordID, Task: "default", Step: 4, Kind: "step", Role: "reviewer", Type: "review",
			Agent: "legion-leg-leg-1-reviewer", Generation: 1, Model: &model, SetModel: setModel, Answers: answers, EndedAt: &ended}
	}
	sixteen := make([]ModelCalls, 0, 17)
	for i := range 16 {
		sixteen = append(sixteen, ModelCalls{Model: fmt.Sprintf("anthropic/model-%02d", i), Calls: uint64(i + 1)})
	}
	seventeen := append(slices.Clone(sixteen), ModelCalls{Model: "anthropic/model-16", Calls: 1})
	sixteenJSON, err := json.Marshal(sixteen)
	must(t, err)
	for _, tc := range []struct {
		name     string
		record   StepRecord
		setModel string
		answers  string
	}{
		{name: "a step whose answers are not known", record: end(nil, nil), setModel: "<absent>", answers: "<absent>"},
		{name: "a step with no call", record: end(new("anthropic/claude-opus-5"), &[]ModelCalls{}),
			setModel: `"anthropic/claude-opus-5"`, answers: `[]`},
		{name: "a step two models answered", record: end(new("anthropic/claude-opus-5"),
			&[]ModelCalls{{Model: "anthropic/claude-opus-5", Calls: 41}, {Model: "anthropic/claude-haiku-4-5", Calls: 3}}),
			setModel: `"anthropic/claude-opus-5"`,
			answers:  `[{"model":"anthropic/claude-opus-5","calls":41},{"model":"anthropic/claude-haiku-4-5","calls":3}]`},
		{name: "a step the most models answered", record: end(nil, &sixteen), setModel: "<absent>", answers: string(sixteenJSON)},
		{name: "a set model of nothing", record: end(new(""), &[]ModelCalls{}), setModel: `""`, answers: `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, err := NewOutboxRow("LEG-1", tc.record, ended)
			if err != nil {
				t.Fatalf("the record was refused: %v", err)
			}
			var fields map[string]json.RawMessage
			must(t, json.Unmarshal(row.Payload, &fields))
			for name, want := range map[string]string{"set_model": tc.setModel, "answers": tc.answers} {
				got, written := fields[name]
				if !written && want != "<absent>" || written && string(got) != want {
					t.Errorf("the payload writes %s as %s (written: %t), want %s", name, got, written, want)
				}
			}
			decoded, err := DecodeOutboxPayload(OutboxRow{ID: 80, Kind: OutboxKindStepRecord, Payload: row.Payload})
			if err != nil {
				t.Fatalf("the stored payload was refused: %v", err)
			}
			if got, ok := decoded.(StepRecord); !ok || !reflect.DeepEqual(got, tc.record) {
				t.Fatalf("the stored payload reads as %+v, want %+v", decoded, tc.record)
			}
		})
	}
	var noList []ModelCalls
	for _, tc := range []struct {
		name   string
		record StepRecord
		reason string
		// queuedOnly is a record the store never holds: its JSON is a row of another record, so
		// only the queue can refuse it.
		queuedOnly bool
	}{
		{name: "17 answers", record: end(nil, &seventeen), reason: "answers hold 17 entries, more than the 16 a step record holds"},
		{name: "a model with no call", record: end(nil, &[]ModelCalls{{Model: "anthropic/claude-opus-5", Calls: 2}, {Model: "anthropic/x", Calls: 0}}),
			reason: "answers entry 2 (anthropic/x) has 0 calls"},
		{name: "a model listed twice", record: end(nil, &[]ModelCalls{{Model: "anthropic/x", Calls: 2}, {Model: "anthropic/x", Calls: 1}}),
			reason: "answers name anthropic/x twice"},
		{name: "an answer outside the form", record: end(nil, &[]ModelCalls{{Model: "a b", Calls: 2}}),
			reason: `answers entry 1 names "a b", which is not an agent's text`},
		{name: "an empty answer", record: end(nil, &[]ModelCalls{{Model: "", Calls: 2}}),
			reason: `answers entry 1 names "", which is not an agent's text`},
		{name: "a set model outside the form", record: end(new("a b"), nil),
			reason: `set model "a b" is not an agent's text`},
		{name: "answers that point to no list", record: end(nil, &noList), queuedOnly: true,
			reason: "answers point to no list: a step with no call states an empty list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewOutboxRow("LEG-1", tc.record, ended); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("NewOutboxRow = %v, want a refusal naming %q", err, tc.reason)
			}
			if tc.queuedOnly {
				return
			}
			payload, err := json.Marshal(tc.record)
			must(t, err)
			if _, err := DecodeOutboxPayload(OutboxRow{ID: 81, Kind: OutboxKindStepRecord, Payload: payload}); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("DecodeOutboxPayload of the stored row = %v, want a refusal naming %q", err, tc.reason)
			}
		})
	}
}

// SuperviseRequest.ClaimOf and UpdateAsk.ClaimOf share one reading of a row's claim: the named
// claim when set, else the role's own token.
func TestClaimOfReadsNamedClaimOrRolesOwnToken(t *testing.T) {
	const (
		issue = "LEGION-208"
		keyed = claim.Token("legion-legion-legion-208-implementer-2")
		own   = claim.Token("legion-legion-legion-208-implementer")
	)
	for _, tc := range []struct {
		name  string
		claim func() (claim.Token, error)
		want  claim.Token
	}{
		{"supervise named", func() (claim.Token, error) {
			return SuperviseRequest{Role: claim.RoleImplementer, Claim: keyed}.ClaimOf("legion", issue)
		}, keyed},
		{"supervise unnamed", func() (claim.Token, error) {
			return SuperviseRequest{Role: claim.RoleImplementer}.ClaimOf("legion", issue)
		}, own},
		{"update_ask named", func() (claim.Token, error) {
			return UpdateAsk{Role: claim.RoleImplementer, Claim: keyed}.ClaimOf("legion", issue)
		}, keyed},
		{"update_ask unnamed", func() (claim.Token, error) {
			return UpdateAsk{Role: claim.RoleImplementer}.ClaimOf("legion", issue)
		}, own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.claim()
			if err != nil || got != tc.want {
				t.Fatalf("ClaimOf = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestNoticeObligationIdentitySurvivesOutboxAndRepublish(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kind OutboxKind
		body string
	}{
		{"owner", OutboxKindNotice, `{"kind":"phase-finished","obligation":{"kind":"notice","subject":"LEG-1/task","episode":7}}`},
		{"controller", OutboxKindControllerNotice, `{"kind":"held","reason":"escalated","obligation":{"kind":"notice","subject":"LEG-1/task","episode":7}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := OutboxRow{ID: 1, Issue: "LEG-1", Kind: tc.kind, Payload: json.RawMessage(tc.body)}
			payload, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			var notice Notice
			switch p := payload.(type) {
			case Notice:
				notice = p
			case ControllerNotice:
				notice = Notice(p)
			default:
				t.Fatalf("decoded %T", payload)
			}
			published, _ := notice.Published(row.ID)
			encoded, err := json.Marshal(published)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Obligation struct {
					Kind    string `json:"kind"`
					Subject string `json:"subject"`
					Episode int64  `json:"episode"`
				} `json:"obligation"`
			}
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if got.Obligation.Kind != "notice" || got.Obligation.Subject != "LEG-1/task" || got.Obligation.Episode != 7 {
				t.Fatalf("published obligation = %+v", got.Obligation)
			}
		})
	}
}

func TestNoticeRefusesIncompleteObligationIdentity(t *testing.T) {
	t.Parallel()
	for _, identity := range []string{
		`{}`, `{"kind":"notice","subject":"LEG-1/task"}`, `{"kind":"notice","episode":7}`,
		`{"subject":"LEG-1/task","episode":7}`, `{"kind":"notice","subject":"LEG-1/task","episode":0}`,
		`{"kind":"notice","subject":"LEG-1/task","episode":-1}`,
		`{"kind":"notice","subject":"LEG-1/task","episode":7,"unexpected":true}`,
	} {
		for _, kind := range []OutboxKind{OutboxKindNotice, OutboxKindControllerNotice} {
			body := fmt.Sprintf(`{"kind":"held","reason":"escalated","obligation":%s}`, identity)
			if _, err := DecodeOutboxPayload(OutboxRow{Issue: "LEG-1", Kind: kind, Payload: json.RawMessage(body)}); err == nil {
				t.Errorf("%s accepted %s", kind, identity)
			}
		}
	}
}

func TestCoreObligationNoticesKeepTheirExplicitDestination(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kind OutboxKind
		body string
		want bool
	}{
		{"owner", OutboxKindNotice, `{"kind":"core-obligation-owner","claim":"legion-legion-legion-208-architect","obligation":{"kind":"notice","subject":"LEGION-209/a","episode":7}}`, true},
		{"controller", OutboxKindControllerNotice, `{"kind":"core-obligation-controller","obligation":{"kind":"notice","subject":"LEGION-209/a","episode":7}}`, true},
		{"missing owner", OutboxKindNotice, `{"kind":"core-obligation-owner","obligation":{"kind":"notice","subject":"LEGION-209/a","episode":7}}`, false},
		{"foreign owner", OutboxKindNotice, `{"kind":"core-obligation-owner","claim":"legion-other-other-208-architect","obligation":{"kind":"notice","subject":"LEGION-209/a","episode":7}}`, false},
		{"missing identity", OutboxKindNotice, `{"kind":"core-obligation-owner","claim":"legion-legion-legion-208-architect"}`, false},
		{"controller with owner", OutboxKindControllerNotice, `{"kind":"core-obligation-controller","claim":"legion-legion-legion-208-architect","obligation":{"kind":"notice","subject":"LEGION-209/a","episode":7}}`, false},
		{"alert", OutboxKindControllerNotice, `{"kind":"core-obligation-alert","reason":"open at its alert point","obligation":{"kind":"step","subject":"LEGION-209/a","episode":7}}`, true},
		{"alert without its obligation", OutboxKindControllerNotice, `{"kind":"core-obligation-alert","reason":"open at its alert point"}`, false},
		{"alert with an owner", OutboxKindControllerNotice, `{"kind":"core-obligation-alert","claim":"legion-legion-legion-208-architect","obligation":{"kind":"step","subject":"LEGION-209/a","episode":7}}`, false},
		{"alert as an architect's notice", OutboxKindNotice, `{"kind":"core-obligation-alert","obligation":{"kind":"step","subject":"LEGION-209/a","episode":7}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeOutboxPayload(OutboxRow{Issue: "LEGION-209", Kind: tc.kind, Payload: json.RawMessage(tc.body)})
			if (err == nil) != tc.want {
				t.Fatalf("decode = %v, want accepted=%t", err, tc.want)
			}
		})
	}
}

func TestOwedStartCarriesItsOriginalObligation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"exact, different from claim generation", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"owedEffect":17,"obligationGeneration":2,"obligation":{"kind":"step","subject":"LEGION-208/a/1/implementer/2","episode":17}}`, true},
		{"legacy without identity", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"owedEffect":17}`, true},
		{"different episode", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"owedEffect":17,"obligationGeneration":2,"obligation":{"kind":"step","subject":"LEGION-208/a/1/implementer/2","episode":18}}`, false},
		{"empty identity", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"owedEffect":17,"obligationGeneration":2,"obligation":{"kind":"step","episode":17}}`, false},
		{"non-start", `{"op":"suspend","tree":"LEGION-208","role":"implementer","generation":1,"owedEffect":17,"obligationGeneration":2,"obligation":{"kind":"step","subject":"LEGION-208/a/1/implementer/2","episode":17}}`, false},
		{"identity without original generation", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"owedEffect":17,"obligation":{"kind":"step","subject":"LEGION-208/a/1/implementer/2","episode":17}}`, false},
		{"generation without identity", `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"owedEffect":17,"obligationGeneration":2}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeOutboxPayload(OutboxRow{Issue: "LEGION-208", Kind: OutboxKindSupervise, Payload: json.RawMessage(tc.body)})
			if (err == nil) != tc.want {
				t.Fatalf("decode = %v, want accepted=%t", err, tc.want)
			}
		})
	}
}

// DecodeNotice decodes a notice's payload as the outbox decodes a queued one: a notice the release
// before wrote naming the tester's verdict decodes with the key dropped and the rest of what it
// says kept, one it wrote of the pass or fail of a step of a role the issue's plan defines decodes
// with that verdict, the tester's notice of the testing move decodes with its head and failing
// checks, and a key no release wrote is refused by name.
func TestDecodeNoticeDropsTheVerdictAndRefusesAnUnknownKey(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		want          Notice
	}{
		{name: "the release before's notice with a verdict",
			payload: `{"kind": "phase-finished", "role": "tester", "phase": "testing", "summary": "Every check passes.", "verdict": "pass", "version": 3}`,
			want:    Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Summary: "Every check passes.", Version: 3}},
		{name: "the release before's notice of a plan role's step with a verdict",
			payload: `{"kind": "phase-finished", "role": "checker", "phase": "step", "summary": "Check failed", "verdict": "fail"}`,
			want:    Notice{Kind: "phase-finished", Role: "checker", Phase: phase.Step, Summary: "Check failed", Verdict: "fail"}},
		{name: "the tester's notice of a move back",
			payload: `{"kind": "phase-finished", "role": "tester", "phase": "testing", "reason": "k1 does not pass", "head": "h1", "failing": [{"check": "k1", "state": "no", "reason": "fail"}]}`,
			want: Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Reason: "k1 does not pass", Head: "h1",
				Failing: []FailingCheck{{Check: "k1", State: "no", Reason: "fail"}}}},
	} {
		got, err := DecodeNotice([]byte(tc.payload))
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("DecodeNotice of %s = %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	if got, err := DecodeNotice([]byte(`{"kind": "phase-finished", "role": "tester", "phase": "testing", "outcome": "pass"}`)); err == nil || !strings.Contains(err.Error(), `"outcome"`) {
		t.Fatalf("DecodeNotice of a notice with a key no release wrote = %+v, %v; want it refused naming the key", got, err)
	}
}

// No notice of the tester's role or of its phase, testing, carries a verdict, and every other notice
// carries the verdict of its step as the release before queues it. The outbox queues a plan role's
// phase-finished notice and the awaiting-children notice that takes its place with their verdict,
// and reads each back as it was, and refuses to queue a verdict on the tester's phase-finished
// notice, on the awaiting-children notice of the tester's step, and on any other notice of the
// tester's.
func TestNoNoticeCarriesTheTestersVerdict(t *testing.T) {
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, taken := range []Notice{
		{Kind: "phase-finished", Role: "checker", Phase: phase.Step, Summary: "All clear.", Verdict: "pass"},
		{Kind: "awaiting-children", Role: claim.RoleArchitect, Phase: phase.Step, Summary: "All clear.", Verdict: "pass", Reason: "LEG-1 is in awaiting_children"},
	} {
		row, err := NewOutboxRow("LEG-1", taken, at)
		if err != nil {
			t.Errorf("NewOutboxRow of %+v = %v, want it queued", taken, err)
			continue
		}
		if decoded, err := DecodeOutboxPayload(OutboxRow{ID: 90, Kind: OutboxKindNotice, Payload: row.Payload}); err != nil || !reflect.DeepEqual(decoded, taken) {
			t.Errorf("DecodeOutboxPayload of %s = %+v, %v; want %+v", row.Payload, decoded, err, taken)
		}
	}
	const reason = "no notice carries the tester's verdict"
	for _, tc := range []struct {
		name   string
		notice Notice
	}{
		{name: "the tester's phase-finished notice", notice: Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing, Verdict: "pass"}},
		{name: "the awaiting-children notice of the tester's step", notice: Notice{Kind: "awaiting-children", Role: claim.RoleArchitect, Phase: phase.Testing,
			Verdict: "fail", Reason: "LEG-1 is in awaiting_children"}},
		{name: "another notice of the tester's", notice: Notice{Kind: "held", Role: claim.RoleTester, Verdict: "fail"}},
	} {
		if _, err := NewOutboxRow("LEG-1", tc.notice, at); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("NewOutboxRow of %s with the verdict %q = %v, want a refusal naming %q", tc.name, tc.notice.Verdict, err, reason)
		}
	}
}

// A notice the release before queued names the verdict of the step it tells of, the tester's or a
// plan role's, on the step's phase-finished notice and on the awaiting-children notice that takes
// its place. Read back and queued again by this release, each keeps every key as that release wrote
// it but the tester's verdict: a plan role's pass or fail stays under verdict, the key that release
// reads, and the tester's is dropped from both of the tester's notices.
func TestANoticeTheReleaseBeforeQueuedKeepsEveryVerdictButTheTesters(t *testing.T) {
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, queued, kept string }{
		{name: "a plan role's phase-finished notice of its step",
			queued: `{"kind": "phase-finished", "role": "checker", "phase": "step", "summary": "Check failed", "verdict": "fail"}`},
		{name: "the awaiting-children notice of a plan role's step",
			queued: `{"kind": "awaiting-children", "role": "architect", "phase": "step", "summary": "Check passed", "verdict": "pass", "reason": "LEG-1 is in awaiting_children"}`},
		{name: "the tester's phase-finished notice",
			queued: `{"kind": "phase-finished", "role": "tester", "phase": "testing", "summary": "Every check passes.", "verdict": "pass"}`,
			kept:   `{"kind": "phase-finished", "role": "tester", "phase": "testing", "summary": "Every check passes."}`},
		{name: "the awaiting-children notice of the tester's step",
			queued: `{"kind": "awaiting-children", "role": "architect", "phase": "testing", "summary": "A check fails.", "verdict": "fail", "reason": "LEG-1 is in awaiting_children"}`,
			kept:   `{"kind": "awaiting-children", "role": "architect", "phase": "testing", "summary": "A check fails.", "reason": "LEG-1 is in awaiting_children"}`},
	} {
		want := tc.kept
		if want == "" {
			want = tc.queued
		}
		decoded, err := DecodeOutboxPayload(OutboxRow{ID: 92, Issue: "LEG-1", Kind: OutboxKindNotice, Payload: json.RawMessage(tc.queued)})
		if err != nil {
			t.Errorf("DecodeOutboxPayload of %s = %v, want it read", tc.name, err)
			continue
		}
		row, err := NewOutboxRow("LEG-1", decoded, at)
		if err != nil {
			t.Errorf("NewOutboxRow of %s as read back = %v, want it queued again", tc.name, err)
			continue
		}
		var got, wanted map[string]any
		must(t, json.Unmarshal(row.Payload, &got))
		must(t, json.Unmarshal([]byte(want), &wanted))
		if !reflect.DeepEqual(got, wanted) {
			t.Errorf("%s queued again = %s, want %s", tc.name, row.Payload, want)
		}
	}
}

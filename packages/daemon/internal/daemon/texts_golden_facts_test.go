package daemon

import (
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// goldenMainFacts is, for each kind, the facts its builder in an earlier release put in its text:
// each id, reference, version, commit, phase and gate state, with the builder each was read from
// (file:function, under packages/daemon/internal/, as that release had it). A sample
// of the kind must carry each with the value the test gave the builder (goldenFactsOf.problems); a
// Dispatch item among them is a dispatch:// link. Where that release named a pull request by its
// number alone, the sample names it owner/name#n. A kind whose builder in that release wrote no
// fact has a row with no key, which says so. Every kind of the list has a row here or in goldenKept
// (TestEveryKindOnTheListStatesItsFields).
var goldenMainFacts = []goldenFactsOf{
	{kind: texts.CloseWaits, variants: []string{"entered", "beneath", "event-not-newest"}, from: "workflow/close_wait.go:closeWaitsReason",
		keys: []string{"issue", "pull_request", "status"}},
	{kind: texts.CloseWaits, variants: []string{"beneath"}, from: "workflow/close_wait.go:closeWaitsReason (the issues beneath it)",
		keys: []string{"waiting_for[0]", "waiting_for[1]"}},
	{kind: texts.CloseWaits, variants: []string{"set-back", "set-back-session", "set-back-held"}, from: "workflow/close_wait.go:architectsDoneSetBack",
		keys: []string{"issue", "set_back"}},
	{kind: texts.CloseWaits, variants: []string{"set-back-session"}, from: "workflow/close_wait.go:architectsDoneSetBack (the session whose done was set back)",
		keys: []string{"session"}},
	{kind: texts.CloseWaits, variants: []string{"event-not-newest"}, from: "workflow/close_wait.go:closeWaitsReason (the newest merge whose checks decide the close, distinct from the merge event)",
		keys: []string{"checks_at_pull_request"}},
	{kind: texts.CloseWaits, variants: []string{"set-back-held"}, from: "workflow/close_wait.go:architectsDoneSetBack, stoppedMergeVerifies (the status restored, why the merged child stays held, and the tasks still unfinished)",
		keys: []string{"status", "held_cause", "open_tasks", "open_tasks[0]", "open_tasks[1]"}},
	{kind: texts.CheckFailed, from: "workflow/close_wait.go:checkFailedReason", keys: []string{"issue", "check"}},
	{kind: texts.CheckFailed, variants: []string{"deciding-result"}, from: "workflow/close_wait.go:checkFailedReason (the deciding result at its commit)",
		keys: []string{"result", "commit"}},
	{kind: texts.CheckUnknown, from: "workflow/close_wait.go:tellAtOnce (a pass and fail at one commit)", keys: []string{"issue", "check"}},
	{kind: texts.CloseWaitNoResult, from: "workflow/close_wait.go:closeWaitNoResult, tellAtOnce",
		keys: []string{"issue", "no_pass[0].check", "no_pass[0].answer", "no_pass[0].reason"}},
	{kind: texts.CloseWaitNoResult, variants: []string{"production-closed"}, from: "workflow/close_wait.go:closeWaitNoResult (how production closed)",
		keys: []string{"outcome", "generation", "merge_commit"}},
	{kind: texts.CloseWaitNoResult, variants: []string{"no-check-role"}, from: "workflow/close_wait.go:tellAtOnce (no production checking role)",
		keys: []string{"no_check_role"}},
	{kind: texts.ChecksUnapproved, from: "workflow/close_wait.go:tellAtOnce (the checks changed without approval)", keys: []string{"issue", "checks[0]"}},
	{kind: texts.CloseWaitStanding, from: "workflow/close_wait.go:standingTerms, waitOf",
		keys: []string{"issue", "unread.cause", "unread.since", "unapproved.checks[0]", "unapproved.since",
			"beneath[0].key", "beneath[0].status", "beneath[0].since", "open_children[0].key", "open_children[0].status", "open_children[0].since",
			"no_pass[0].check", "no_pass[0].answer", "no_pass[0].reason", "no_pass[0].since",
			"production_checks#", "production_checks[0].generation", "production_checks[0].merge_commit", "production_checks[0].state", "production_checks[0].since",
			"production_checks[0].opened_at", "production_checks[1].generation", "production_checks[1].merge_commit", "production_checks[1].state",
			"production_checks[1].since", "production_checks[1].opened_at", "production_checks[1].next_look_at",
			"held_pull_requests#", "held_pull_requests[0].pull_request", "held_pull_requests[0].hold", "held_pull_requests[0].since",
			"reasons[0].id", "reasons[0].kind", "reasons[0].check", "reasons[0].text", "reasons[0].since"}},
	{kind: texts.CloseWaitStanding, variants: []string{"open"}, from: "workflow/close_wait.go:unreadCause (no basis names the merge commit, and what Dispatch said of each check)",
		keys: []string{"unread.merge_commit", "unread.said[0].check", "unread.said[0].text", "unread.said[1].check", "unread.said[1].text"}},
	{kind: texts.CloseWaitStanding, variants: []string{"closed"}, from: "workflow/close_wait.go:unreadCause (the failed read's error)",
		keys: []string{"unread.read_error"}},
	{kind: texts.CloseWaitStanding, variants: []string{"earlier-cause"}, from: "workflow/close_wait.go:unreadCause " +
		"(an earlier release's sentence of why: the word its start names, and the sentence whole)",
		keys: []string{"unread.cause", "unread.earlier_cause"}},
	{kind: texts.CloseWaitStanding, variants: []string{"open", "lingering", "earlier-cause"}, from: "workflow/close_wait.go:standingTerms (the next look)",
		keys: []string{"production_checks[0].next_look_at"}},
	{kind: texts.CloseWaitStanding, variants: []string{"closed"}, from: "workflow/close_wait.go:standingTerms (the closed production check)",
		keys: []string{"production_checks[0].outcome"}},
	{kind: texts.CloseWaitStanding, variants: []string{"lingering"}, from: "workflow/close_wait.go:standingTerms (the tree does not run)",
		keys: []string{"tree_lingers"}},
	{kind: texts.DefectReported, from: "workflow/defects.go:defectReport",
		keys: []string{"issue", "reported_by", "defect", "head", "next_change"}},
	{kind: texts.NextChange, from: "workflow/next_change.go:nextChangeReason, joinReasons, reasonLines",
		keys: []string{"issue", "generation", "reasons[0].id", "reasons[0].kind", "reasons[0].check", "reasons[0].text"}},
	{kind: texts.NextChange, variants: []string{"joined"}, from: "workflow/next_change.go:joinReasons", keys: []string{"joined"}},
	{kind: texts.NextChangeCount, from: "workflow/next_change.go:tellChangeCount",
		keys: []string{"issue", "count", "reasons[0].id", "reasons[0].kind", "reasons[0].check", "reasons[0].text", "pull_requests[0]"}},
	{kind: texts.NextChangeWorkspace, from: "daemon/outbox.go:noStartMergedHeadNotice, branchLeftNotice; daemon/workflow.go:startAtRefusedNotice",
		keys: []string{"issue", "cause", "branch"}},
	{kind: texts.NextChangeWorkspace, variants: []string{"no-merged-head", "start-refused"}, from: "daemon/outbox.go:noStartMergedHeadNotice; daemon/workflow.go:startAtRefusedNotice",
		keys: []string{"phase"}},
	{kind: texts.NextChangeWorkspace, variants: []string{"branch-left", "branch-left-unknown-merge"}, from: "daemon/outbox.go:branchLeftNotice",
		keys: []string{"tip", "base", "base_head"}},
	{kind: texts.NextChangeWorkspace, variants: []string{"branch-left"}, from: "daemon/outbox.go:branchLeftNotice (the known merged head)",
		keys: []string{"merged_head"}},
	{kind: texts.NextChangeWorkspace, variants: []string{"start-refused"}, from: "daemon/workflow.go:startAtRefusedNotice (the role and shim's answer)",
		keys: []string{"role", "shim_answer"}},
	{kind: texts.BranchRefused, from: "daemon/outbox.go:branchRefusedNotice", keys: []string{"issue", "branch", "write", "refusal", "error"}},
	{kind: texts.BranchRefused, variants: []string{"create"}, from: "daemon/outbox.go:branchRefusedNotice (the next branch row tries again)",
		keys: []string{"retried"}},
	{kind: texts.ClosedCheckFailed, from: "workflow/closed_check_failed.go:tellClosedCheckFailed", keys: []string{"issue", "check", "result"}},
	{kind: texts.BranchStartNote, from: "supervise/delivery.go:startedNote", keys: []string{"issue", "branch"}},
	{kind: texts.BranchStartNote, variants: []string{"moved", "moved-behind"}, from: "supervise/delivery.go:startedNote (where the working copy moved)",
		keys: []string{"moved_from", "moved_to"}},
	{kind: texts.BranchStartNote, variants: []string{"behind", "moved-behind"}, from: "supervise/delivery.go:startedNote (origin's base holds more commits)",
		keys: []string{"base", "base_ahead"}},
	{kind: texts.PhaseAssignment, variants: []string{"carried-defects"}, from: "workflow/next_change.go:withCarried",
		keys: []string{"carried_defects[0].id", "carried_defects[0].kind", "carried_defects[0].check", "carried_defects[0].text"}},
	{kind: texts.PhaseAssignment, variants: []string{"change-reasons"}, from: "workflow/next_change.go:withChangeReasons",
		keys: []string{"change_reasons[0].id", "change_reasons[0].kind", "change_reasons[0].check", "change_reasons[0].text"}},
	{kind: texts.CheckLook, variants: []string{"late-result"}, from: "workflow/check.go:wokenBy (a late result)", keys: []string{"result_of"}},
	{kind: texts.CheckLook, variants: []string{"late-result", "late-read"}, from: "workflow/check.go:lookChecks, checkTask (the checks and where their results go)",
		keys: []string{"checks[0].check", "checks[0].when", "checks[0].result_at", "checks[1].check", "checks[1].when", "checks[1].result_at"}},
	{kind: texts.CheckLook, variants: []string{"merge", "named", "retry", "bound-last", "hours"},
		from: "workflow/check.go:checkTask (the newest read names no checks for the look)", keys: []string{"no_checks"}},
	{kind: texts.ArchitectStart, variants: []string{"carried-stacked-merge"}, from: "workflow/architect_start.go:writeCarriedPhase (a carried root whose pull request merged into another issue's branch)",
		keys: []string{"phase", "merged", "daemon_starts_worker", "merged_pull_request", "merged_into"}},
	// Tasks.
	{kind: texts.PhaseAssignment, from: "workflow/effects.go:task, continueLine",
		keys: []string{"issue", "title", "phase"}},
	{kind: texts.PhaseAssignment, variants: []string{"handoff"}, from: "workflow/effects.go:startReport (Handoff:, Handoff commit:, the tester's verdict, Pull request:)",
		keys: []string{"handoff_phase", "handoff_version", "handoff_commit", "tester_verdict", "pull_request"}},
	{kind: texts.PhaseAssignment, variants: []string{"step-report"}, from: "workflow/effects.go:startReport (Handoff commit:, and ` Step <i> (<role>) reported: <verdict>.` with the role's summary after it, for a role the deployment defines)",
		keys: []string{"handoff_commit", "report_step", "report_role", "report_verdict", "report_summary"}},
	{kind: texts.PhaseAssignment, variants: []string{"moved-back"}, from: "workflow/engine.go:transition (a backward move's reason, by the role)",
		keys: []string{"moved_back_from", "reason", "pull_request"}},
	{kind: texts.PhaseAssignment, variants: []string{"review-rejected"}, from: "workflow/review.go:settleRound (the review body as the reason)",
		keys: []string{"body", "pull_request"}},
	{kind: texts.PhaseAssignment, variants: []string{"merged-forward"}, from: "workflow/effects.go:startReport (the head the merge forward left, its base)",
		keys: []string{"merged_forward", "landed", "pull_request"}},
	{kind: texts.PhaseAssignment, variants: []string{"retried"}, from: "workflow/engine.go:retryOrEscalate, retryPhase (the architect's words)",
		keys: []string{"reason"}},
	{kind: texts.PhaseAssignment, variants: []string{"stuck-undecided"}, from: "workflow/review.go:undecidedReason (pull request, head, the review set aside)",
		keys: []string{"head", "pull_request", "set_aside"}},
	{kind: texts.PhaseAssignment, variants: []string{"stuck-approved-other-code"}, from: "workflow/review.go:reviewRound (the approved head, the head)",
		keys: []string{"head", "reviewed_head", "pull_request"}},
	{kind: texts.PhaseAssignment, variants: []string{"stuck-merge-state"}, from: "workflow/review.go:stuckMergeStateReason, headChecks (the head, the pull request, the merge state, each check)",
		keys: []string{"head", "pull_request", "merge_state", "not_passed#", "passed", "list_passed"}},
	{kind: texts.PhaseAssignment, variants: []string{"restarted-todo", "restarted-plan"}, from: "workflow/plan_stop.go:startAtFirstStep (a stopped task started again: by a todo, or by the owner's later plan)",
		keys: []string{"restarted"}},
	{kind: texts.PhaseAssignment, variants: []string{"restarted-plan"}, from: "workflow/plan_given.go:afterVersion (the owner gave version <n> of the plan while task <t> was stopped)",
		keys: []string{"plan_version", "stopped_tasks"}},
	{kind: texts.PhaseAssignment, variants: []string{"retro-after-close"}, from: "workflow/retro.go:retroAfterCloseTask, findingsClause (the pull request, the root architect's role topic a finding goes to)",
		keys: []string{"pull_request", "findings_to"}},
	{kind: texts.PhaseAssignment, variants: []string{"retro-after-close", "retro-beside-merge", "retro-merged-before-merge", "retro-merged-into-branch-root", "retro-merged-into-branch-child"},
		from: "workflow/retro.go:handRetroTask, retroAfterCloseTask, retroBesideMergeTask, retroMergedTask, retroStackedMergeTask " +
			"(where the issue stands: closed; not closed, its pull request merged beside the retro; merged before the merge's start, waiting in verifying; " +
			"merged into another issue's branch, staying in merging)",
		keys: []string{"retro"}},
	{kind: texts.PhaseAssignment, variants: []string{"retro-beside-merge", "retro-merged-before-merge", "retro-merged-into-branch-root", "retro-merged-into-branch-child"},
		from: "workflow/retro.go:retroTask (the pull request)",
		keys: []string{"pull_request"}},
	{kind: texts.PhaseAssignment, variants: []string{"retro-merged-into-branch-root", "retro-merged-into-branch-child"},
		from: "workflow/retro.go:retroStackedMergeTask, findingsClause (the root architect's role topic a finding goes to)",
		keys: []string{"findings_to"}},
	{kind: texts.PhaseAssignment, variants: []string{"retro-merged-into-branch-root", "retro-merged-into-branch-child"},
		from: "workflow/retro.go:retroStackedMergeTask (who writes done: a person for a root, `close_root` refusing it once its phase has started, a person or its architect for a child)",
		keys: []string{"closer"}},
	{kind: texts.PhaseAssignment, variants: []string{"step", "merge"}, from: "workflow/standing.go:standingText, stepsLine (Plan task: <id>. Steps: <n role>, ... then Legion's retro and merge.)",
		keys: []string{"task", "steps#", "steps"}},
	{kind: texts.PhaseAssignment, variants: []string{"step"}, from: "workflow/standing.go:standingText, reportsBefore, ownersText (Step <n> of <m>: <role>. Step <j> (<role>) reported: <word> version <v>. The text of the task's block the owner wrote)",
		keys: []string{"step", "reported#", "reported[0].step", "reported[0].role", "reported[0].handoff_phase", "reported[0].handoff_version",
			"reported[1].handoff_phase", "reported[1].handoff_version", "task_text"}},
	{kind: texts.PhaseAssignment, variants: []string{"held-step-return"}, from: "workflow/awaiting_children.go:returnTask, returnStarts, Walk.childrenReturn; workflow/standing.go:standingText, stepsLine (the held step and the task's current return step)",
		keys: []string{"task", "step", "steps#", "steps", "held_start", "held_role", "held_position", "held_reason"}},
	{kind: texts.PhaseResume, variants: []string{"step"}, from: "workflow/standing.go:standingText, stepsLine, reportsBefore, ownersText (the standing a resumed step names)",
		keys: []string{"task", "step", "steps#", "steps", "reported#", "reported[0].handoff_phase", "reported[0].handoff_version", "task_text"}},
	{kind: texts.PhaseAssignment, variants: []string{"stuck-merge-state"}, from: "workflow/review.go:stuckMergeStateReason, headChecks, namedStatuses (each commit status of the head, with its state)",
		keys: goldenStatusKeys},
	{kind: texts.PhaseAssignment, variants: []string{"stuck-merge-state"}, from: "workflow/review.go:stuckMergeStateReason, headChecks, shownAs (each check run of the head GitHub skipped, named skipped)",
		keys: goldenSkippedKeys},
	{kind: texts.PhaseAssignment, variants: []string{"named-neutral"}, from: "workflow/review.go:stuckMergeStateReason, headChecks, shownAs, namedConclusions (neutral runs are named separately from skipped runs)",
		keys: goldenNeutralKeys},
	{kind: texts.PhaseResume, from: "workflow/effects.go:resumeText, continueLine",
		keys: []string{"issue", "title", "phase"}},
	{kind: texts.PhaseAssignment, variants: []string{"linked-pull-requests"}, from: "workflow/standing.go:standingText, pullRequestPart, linkedNames, approvalStands; workflow/links.go:heldLink.named (an approved linked pull request and an unread link, with no pull request of the task's own; no main phase-task builder printed the linked head SHA that approvalStands reads)",
		keys: goldenLinkedPullKeys},
	{kind: texts.PhaseResume, variants: []string{"linked-pull-requests"}, from: "workflow/standing.go:standingText, pullRequestPart, linkedNames, approvalStands; workflow/links.go:heldLink.named (the linked pull requests of the resumed standing; no main phase-task builder printed the linked head SHA that approvalStands reads)",
		keys: goldenLinkedPullKeys},
	{kind: texts.RootResume, variants: []string{"approved", "changes-requested", "version", "retracted", "closed", "ask", "reply", "turn", "declined"},
		from: "workflow/awaiting_reconcile.go:resumeTask (the root, the gate's version, open or closed, armed, and the gate step's document, " +
			"which each sentence of the gate named: Your <doc> is not approved at version N, the approval request for <doc> version N, When the <doc> is ready)",
		keys: []string{"issue", "document_version", "gate_open", "gate_armed"}, links: []string{"document"}},
	{kind: texts.RootResume, variants: []string{"approved-no-gate"}, from: "workflow/awaiting_reconcile.go:resumeTask (an approval of a step with no gate row: " +
		"Your <doc> version N on <KEY> was approved, under an armed gate, or The design gate on <KEY> is off, so no approval of your <doc> version N is asked for)",
		keys: []string{"issue", "version", "gate_armed"}, links: []string{"document"}},
	{kind: texts.RootResume, variants: []string{"approved", "changes-requested", "version"}, from: "workflow/awaiting_reconcile.go:resumeTask (the version answered)",
		keys: []string{"version"}},
	{kind: texts.RootResume, variants: []string{"retracted", "closed", "ask", "reply", "turn", "declined"}, from: "workflow/awaiting_reconcile.go:resumeTask (the ask)",
		links: []string{"ask"}},
	{kind: texts.RootResume, variants: []string{"closed"}, from: "workflow/awaiting_reconcile.go:resumeTask (who closed the ask)",
		keys: []string{"closed_by"}},
	{kind: texts.RootResume, variants: []string{"approved", "ask"}, from: "workflow/awaiting_reconcile.go:resumeTask (Still with the person:)",
		links: []string{"with_person[0]"}},
	{kind: texts.RootResume, variants: []string{"changes-requested", "version"}, from: "workflow/awaiting_reconcile.go:resumeTask (the approval request's version)",
		keys: []string{"approval_request"}},
	{kind: texts.RootResume, variants: []string{"changes-requested", "turn"}, from: "workflow/awaiting_reconcile.go:resumeTask (Waiting on you:)",
		links: []string{"waiting_on_you[0]"}},
	{kind: texts.RootResume, variants: []string{"declined"}, from: "workflow/awaiting_reconcile.go:resumeTask (the sentences Dispatch wrote, the note)",
		keys: []string{"dispatch_words", "note"}},
	{kind: texts.RootResume, variants: []string{"opened", "on-basis", "pending"}, from: "workflow/awaiting_reconcile.go:resumeTask (the ancestor's approval the step stands open on, or the request it waits on: " +
		"the version it stands for or asks a person to approve, and the ancestor's document)",
		keys: []string{"basis_version"}, links: []string{"basis_document"}},
	{kind: texts.RootResume, variants: []string{"pending"}, from: "workflow/awaiting_reconcile.go:resumeTask (the ancestor's approval request the step waits on)",
		links: []string{"basis_ask"}},
	{kind: texts.RootResume, variants: []string{"ended"}, from: "workflow/awaiting_reconcile.go:resumeTask (what ended the step's wait on the ancestor's request)",
		keys: []string{"basis_ended"}},
	{kind: texts.CheckLook, from: "workflow/check.go:checkTask, wokenBy",
		keys: []string{"look", "woken_by", "pull_request"}},
	{kind: texts.CheckLook, from: "workflow/check.go:checkTask (This look has the look id <id>.)",
		keys: []string{"look_id"}},
	{kind: texts.CheckLook, variants: []string{"merge", "named", "retry"}, from: "workflow/check.go:checkTask (merge commit)",
		keys: []string{"merge_commit"}},
	{kind: texts.CheckLook, variants: []string{"named"}, from: "workflow/check.go:wokenBy (the wake named at the last look)",
		keys: []string{"summary"}},
	{kind: texts.CheckLook, variants: []string{"bound-last"}, from: "workflow/check.go:checkTask (This is the last look)",
		keys: []string{"last"}},
	{kind: texts.CheckLook, variants: []string{"hours"}, from: "workflow/check.go:checkTask, checkBound, boundText (a bound that is not whole days, in main's duration words)",
		keys: []string{"bound_duration", "last_look"}},
	{kind: texts.ArchitectStart, from: "workflow/architect_start.go:ArchitectStartTask (the root)",
		keys: []string{"issue"}},
	{kind: texts.ArchitectStart, variants: []string{"fresh-tree", "earlier-generation"}, from: "workflow/architect_start.go:writeFreshTree, writeEarlierGeneration (the generation)",
		keys: []string{"generation"}},
	{kind: texts.ArchitectStart, variants: []string{"carried-phase"}, from: "workflow/architect_start.go:writeCarriedPhase (the phase, the gate the hand-over brought)",
		keys: []string{"phase", "gate_carried"}},
	{kind: texts.ArchitectStart, variants: []string{"gate-standing"}, from: "workflow/architect_start.go:gateStanding (each step's version and state)",
		keys: []string{"gates[0].version", "gates[0].state", "gates[1].state"}},
	{kind: texts.ArchitectStart, variants: []string{"gate-open"}, from: "workflow/architect_start.go:gateStanding (each step's version and state)",
		keys: []string{"gates[0].version", "gates[0].state"}},
	{kind: texts.KeptDecisions, from: "workflow/parked_decision.go:KeptDecisionsTask (each decision's reference, what the person did, who)",
		keys: []string{"kept[0].decision"}, links: []string{"kept[0].ref"}},
	{kind: texts.KeptDecisions, variants: []string{"several"}, from: "workflow/parked_decision.go:KeptDecisionsTask (the approval kept: step, document, versions)",
		keys: []string{"kept[1].decision", "approval_step", "approved", "latest"}, links: []string{"kept[1].ref", "approval_document"}},
	{kind: texts.PodWake, variants: []string{"checks"}, from: "workflow/wake.go:WakeTask, settlementDetail (the head, the checks that did not pass)",
		keys: []string{"head", "pull_request", "not_passed#"}},
	{kind: texts.PodWake, variants: []string{"checks"}, from: "workflow/wake.go:settlementDetail (each failed commit status)",
		keys: goldenStatusKeys},
	{kind: texts.PodWake, variants: []string{"checks"}, from: "workflow/wake.go:settlementDetail (each check GitHub skipped)",
		keys: goldenSkippedKeys},
	{kind: texts.PodWake, variants: []string{"named-neutral"}, from: "workflow/wake.go:settlementDetail, describeSettlement (neutral runs ran and proved nothing; skipped runs ran nothing)",
		keys: goldenNeutralKeys},
	{kind: texts.PodWake, variants: []string{"role-message"}, from: "workflow/wake.go:WakeTask (the role topic)",
		keys: []string{"topic"}},
	{kind: texts.PodWake, variants: []string{"agent-message"}, from: "workflow/wake.go:WakeTask (the session)",
		keys: []string{"session"}},
	{kind: texts.PodWake, variants: []string{"followed-topic"}, from: "workflow/wake.go:WakeTask (the topic the session follows)",
		keys: []string{"topic"}},
	{kind: texts.PodWake, variants: []string{"backstop"}, from: "workflow/wake.go:podBackstopDue (the role the backstop was armed for)",
		keys: []string{"armed_for"}},
	{kind: texts.PodWake, from: "workflow/wake.go:WakeTask; workflow/retro.go:retroArchitectWakeTask (what stopped the session: idle release, project pause, or its tree leaving the workflow)",
		keys: []string{"stopped_by"}},
	{kind: texts.PodWake, variants: []string{"retro-architect"}, from: "workflow/retro.go:retroWake, retroArchitectWakeTask (the root's role-message wake, its role topic, and a retro after the close within the last hour)",
		keys: []string{"issue", "wake", "topic", "retro_after_close", "retro_within_hours"}},
	// The start message an earlier release sent is one fixed sentence, which R8 keeps word for word (goldenKept).
	{kind: texts.ControllerStart, from: "daemon/controller.go:controllerKeeper.ready, ControllerStartMessage (no fact: the one sentence of the start)"},
	{kind: texts.DesignNews, from: "workflow/design_news.go:RenderNews (the tree; the issue a holder holds, or the tree's root for its architect)",
		keys: []string{"issue", "tree"}},
	{kind: texts.DesignNews, variants: []string{"holder", "planner", "accepting", "history-unread", "changes-unavailable", "gate-open", "gate-closed"},
		from: "workflow/design_news.go:holderNews (The approved design of <tree> changed for <issue>, which you hold in <phase>:, " +
			"and each item: The <step> document (<artifact>): version <to>, since version <from>, which your phase last took)",
		keys: []string{"phase", "items[0].step", "items[0].artifact", "items[0].version", "items[0].taken"}},
	{kind: texts.DesignNews, variants: []string{"holder"}, from: "workflow/design_news.go:sectionsLine, sectionName, headingName, blockLines, " +
		"blockKind (each changed section by its heading and place, and each changed block by its id and type)",
		keys: []string{"sections[1].heading", "sections[2].after_heading", "sections[3].heading", "sections[3].nth", "sections[5].unit",
			"blocks[0].id", "blocks[2].other_type", "blocks[3].id"}},
	{kind: texts.DesignNews, variants: []string{"planner"}, from: "workflow/design_news.go:sinceWords, changeLines " +
		"(the first version a person approved; your phase took none before it, and Dispatch named no changed section or block of it)",
		keys: []string{"items[0].taken", "items[0].changes", "items[1].changes"}},
	{kind: texts.DesignNews, variants: []string{"accepting"}, from: "workflow/design_news.go:nothingChanged " +
		"(Version <to> of its <step> document (<artifact>) holds the same text as version <from>)",
		keys: []string{"items[1].taken", "items[1].changes"}},
	{kind: texts.DesignNews, variants: []string{"gate-open"}, from: "workflow/design_news.go:nothingChanged " +
		"(Nothing your issue holds changed since version <from>, which your phase took. Version <to> of its <step> document (<artifact>) " +
		"differs from it only in ask blocks)",
		keys: []string{"items[0].taken", "items[0].changes"}},
	{kind: texts.DesignNews, variants: []string{"history-unread"}, from: "workflow/design_news.go:sinceWords, couldNotRead " +
		"(since a version the daemon could not read, and the reason the version your phase last took could not be read)",
		keys: []string{"items[0].taken", "items[0].changes", "items[0].reason"}},
	{kind: texts.DesignNews, variants: []string{"changes-unavailable"}, from: "workflow/design_news.go:couldNotRead " +
		"(The change list could not be read, with the reason)",
		keys: []string{"items[0].changes", "items[0].reason"}},
	{kind: texts.DesignNews, variants: []string{"summary", "summary-gate-closed"}, from: "workflow/design_news.go:architectNews, memberWords " +
		"(each pair once, the architect's own marked, and each issue of the tree with its phase and what it is told)",
		keys: []string{"items[0].step", "items[0].artifact", "items[0].version", "items[0].taken", "members[1].issue", "members[1].told"}},
	{kind: texts.DesignNews, variants: []string{"summary"}, from: "workflow/design_news.go:architectNews, memberWords " +
		"(which you last took; a task tells its implementer now; the architect of <issue>; owed version <to> of the <step> document)",
		keys: []string{"items[0].yours", "items[2].yours", "members[0].why", "members[1].holder", "members[5].architect_of",
			"members[6].architect_of", "members[14].why", "owed[0].issue", "owed[0].item"}},
	{kind: texts.DesignNews, variants: []string{"summary-gate-closed", "gate-open", "gate-closed"}, from: "workflow/design_news.go:gateAtSend " +
		"(The design gate of <tree> opened: a person approved version <n> of its <step> document (<id>), or closed: version <n> " +
		"of its <step> document (<id>) is with its reviewer, and what that does to a merge)",
		keys: []string{"gate", "gate_step", "gate_artifact", "gate_version", "merge"}, links: []string{"gate_document"}},
	{kind: texts.RelaunchNote, from: "supervise/relaunch.go:relaunchSentence (the cause)",
		keys: []string{"cause"}},
	{kind: texts.RelaunchNote, variants: []string{"plain-death"}, from: "supervise/endedwork.go:endDied; supervise/plain_cause.go:diskNote " +
		"(the kind of a death told in plain words, which chose its note; the pod's test database counted)",
		keys: []string{"death"}},
	// The note an earlier release sent is one sentence, which R8 keeps word for word with the cause inside it (goldenKept).
	{kind: texts.CutTurnNote, from: "supervise/delivery.go:interruptedTask (no fact of its own: the cause is a part of the note's sentence)"},
	{kind: texts.CutTurnNote, variants: []string{"cut-turn-plain-death"}, from: "supervise/endedwork.go:endDied; supervise/plain_cause.go:diskNote " +
		"(the kind of a death told in plain words, which chose its note, in the cause the sentence names)",
		keys: []string{"death"}},
	{kind: texts.AbandonedSessionNote, from: "supervise/delivery.go:abandonedTask (the session, why)",
		keys: []string{"session", "why"}},
	{kind: texts.AbandonedSessionNote, variants: []string{"worker", "another-agent"}, from: "supervise/delivery.go:abandonedTask (the branch)",
		keys: []string{"branch"}},
	{kind: texts.AbandonedSessionNote, variants: []string{"another-agent"}, from: "supervise/delivery.go:abandonedTask; supervise/machine.go:AbandonedSession.OfAnotherAgent " +
		"(You are a new agent on this step. The session this claim ran before this one, <session>, was another agent's, of an earlier step)",
		keys: []string{"of_another_agent"}},
	{kind: texts.OutOfMemoryNote, variants: []string{"out-of-memory"}, from: "supervise/delivery.go:Delivery.message, outOfMemoryNote (outOfMemoryTask names OOMKilled)",
		keys: []string{"reason"}},
	// The note an earlier release sent behind a death whose cause names the memory limit is its guidance alone
	// (supervise/delivery.go:outOfMemoryNote, outOfMemoryGuidance), which R8 keeps (goldenKept).
	{kind: texts.OutOfMemoryNote, variants: []string{"out-of-memory-limit"}, from: "supervise/delivery.go:outOfMemoryNote (no fact of its own: the guidance alone)"},
	{kind: texts.ProviderErrorNote, variants: []string{"status"}, from: "supervise/providererror.go:classifyProviderError, providerErrorTask (the HTTP status)",
		keys: []string{"http_status"}},
	{kind: texts.ProviderErrorNote, variants: []string{"code"}, from: "supervise/providererror.go:classifyProviderError, providerErrorTask (the class it named: cost_cap or cyber_policy)",
		keys: []string{"code"}},
	{kind: texts.ProviderErrorNote, variants: []string{"no-route"}, from: "supervise/providererror.go:classifyProviderError, providerErrorTask (the class it named: no_route)",
		keys: []string{"code"}},
	// The sentence an earlier release sent of a task sent again names no value: it says the daemon read the process as
	// ended, and that the process did not end.
	{kind: texts.SentAgainNote, from: "supervise/delivery.go:Delivery.message (sentAgainTask says read wrongly as ended; the process did not end)",
		keys: []string{"read_as", "process"}},

	// Notices to the architect that owns an issue.
	{kind: texts.PhaseFinished, from: "workflow/engine.go:noticeFor (the phase)",
		keys: []string{"issue", "phase"}},
	{kind: texts.PhaseFinished, variants: []string{"handoff"}, from: "workflow/engine.go:noticeFor (the worker's summary and the tester's verdict)",
		keys: []string{"summary", "verdict"}},
	{kind: texts.PhaseFinished, variants: []string{"backward"}, from: "workflow/engine.go:noticeFor (moved back to <to> by the <role>: <words>)",
		keys: []string{"to", "moved_back", "reason"}},
	{kind: texts.PhaseFinished, variants: []string{"backward-no-words"}, from: "workflow/engine.go:noticeFor (moved back to <to> by the <role>, said whatever the words)",
		keys: []string{"to", "moved_back"}},
	{kind: texts.PhaseFinished, variants: []string{"step"}, from: "workflow/engine.go:noticeFor (the role whose step the move ends, ended, read with the issue in place of RoleFor(from))",
		keys: []string{"role", "to", "summary", "verdict"}},
	{kind: texts.WorkerDied, from: "workflow/engine.go:claimFailed",
		keys: []string{"issue", "role"}},
	{kind: texts.WorkerDied, variants: []string{"failure", "tree-architect", "working"}, from: "workflow/engine.go:claimFailed (the issue's phase)",
		keys: []string{"phase"}},
	{kind: texts.WorkerDied, variants: []string{"failure"}, from: "workflow/engine.go:noticeFailure (the cause and its counts)",
		keys: []string{"failure.cause", "failure.launchFailures.count"}},
	{kind: texts.WorkerDied, variants: []string{"working"}, from: "workflow/engine.go:claimFailed (the phase the role does not work)",
		keys: []string{"working"}},
	{kind: texts.WorkerDied, variants: []string{"merge-forward-own"}, from: "workflow/merge_forward.go:owedAskClause (the merge forward owed to the dead role whose worker's step the same agent works)",
		keys: []string{"phase", "working", "owed_merge_base", "owed_merge_head", "merge_forward_own"}},
	{kind: texts.WorkerDied, variants: []string{"look"}, from: "workflow/engine.go:claimFailed (a check's look)",
		keys: []string{"look"}},
	{kind: texts.WorkerDied, variants: []string{"tree-architect"}, from: "workflow/engine.go:claimFailed, deathReason, deathSentence (the sentence and the pod end)",
		keys: []string{"detail", "pod_end"}},
	{kind: texts.WorkerDied, variants: []string{"tree-architect-death"}, from: "workflow/engine.go:claimFailed, deathReason, deathSentence, deathFirstLine, quoteBounded (the sentence and the death's first line, each cut)",
		keys: []string{"detail", "detail_cut", "death", "death_cut"}},
	{kind: texts.WorkerDied, variants: []string{"failure-lines"}, from: "workflow/engine.go:claimFailed, noticeFailure (the failure's sentence, death and start, each whole in its own field)",
		keys: []string{"phase", "failure.detail", "failure.death", "failure.startFailure"}},
	{kind: texts.WorkerDied, variants: []string{"owner-restart", "root-owner-restart"}, from: "workflow/owner_acceptance.go:childRestartReason, rootRestartSentence " +
		"(a child's or a root's own architect failed at its acceptance: the daemon starts it again now, or a start of it is queued already)",
		keys: []string{"phase", "owner_restart"}},
	{kind: texts.OwnerStep, from: "workflow/owner_acceptance.go:tellOwner (the issue, the step's role, the phase the issue stands in)",
		keys: []string{"issue", "role", "phase"}},
	{kind: texts.OwnerStep, from: "workflow/owner_acceptance.go:tellOwner (the run it tells: the task, the step's kind and place, the count of starts)",
		keys: []string{"ownerStep.task", "ownerStep.kind", "ownerStep.place", "ownerStep.starts"}},
	{kind: texts.OwnerStep, from: "workflow/owner_acceptance.go:tellOwner (the task of the acceptance as the record the agent of the step is given, " +
		"in the reason block by the daemon)",
		keys: []string{"reason", "words.reason.by", "words.reason.at"}},
	{kind: texts.WorkerStalled, from: "daemon/stallbackstop.go:stallRecordInWords (the last step, the end)",
		keys: []string{"issue", "role", "last_step", "end"}},
	{kind: texts.WorkerStalled, variants: []string{"call"}, from: "daemon/stallbackstop.go:stallRecordInWords (the last call)",
		keys: []string{"call_id"}},
	{kind: texts.WorkerStalled, variants: []string{"waits-for-pod"}, from: "daemon/stallbackstop.go:stallRecordInWords, stallBackstopEnd (the replacement launch queued at its issue's start gate, the stalled process stopped)",
		keys: []string{"end", "stop"}},
	{kind: texts.WorkerSilent, variants: []string{"silent"}, from: "workflow/silence.go:workerSilentRecord, workerSilentDid (the phase entry, the entry given)",
		keys: []string{"issue", "role", "phase", "last_step", "entry", "given"}},
	{kind: texts.WorkerSilent, variants: []string{"wait"}, from: "workflow/silence.go:workerSilentRecord, workerSilentWaiting (the issue gave its admission slot back to wait on another issue, and the daemon wrote no start row)",
		keys: []string{"issue", "role", "phase", "last_step", "released_for_wait", "sent"}},
	{kind: texts.WorkerBackgroundStalled, variants: []string{"background"}, from: "workflow/silence.go:workerBackgroundRecord (the report's time)",
		keys: []string{"issue", "role", "phase", "reported_at"}},
	{kind: texts.WorkerBackgroundStalled, variants: []string{"adopting"}, from: "daemon/daemon.go:adoptionBackgroundStalled (the phase task that cannot adopt, the claim it waits for, the claim that reported the work, what it reported, when)",
		keys: []string{"issue", "role", "phase", "adopting", "claim", "holder", "work", "reported_at"}},
	{kind: texts.WorkerBackgroundStalled, variants: []string{"adopting-turn"}, from: "daemon/daemon.go:adoptionBackgroundStalled (a turn or send holds adoption, with no background report)",
		keys: []string{"issue", "role", "phase", "stood_for", "adopting", "claim", "holder", "turn"}},
	{kind: texts.Held, from: "workflow/engine.go:claimFailed, retryOrEscalate; workflow/effects.go:HeldNotice (the phase held from)",
		keys: []string{"issue", "phase"}},
	{kind: texts.Held, variants: []string{"failure"}, from: "workflow/engine.go:claimFailed (the failure)",
		keys: []string{"failure.cause"}},
	{kind: texts.Held, variants: []string{"failure-lines"}, from: "workflow/engine.go:claimFailed, noticeFailure (the failure's sentence, death and start, each whole in its own field)",
		keys: []string{"failure.detail", "failure.death", "failure.startFailure"}},
	{kind: texts.Held, variants: []string{"escalation"}, from: "workflow/engine.go:retryOrEscalate, escalateHold (escalated, the architect's words)",
		keys: []string{"reason", "escalation"}},
	{kind: texts.Held, variants: []string{"failure-task", "escalation-task"}, from: "workflow/engine.go:claimFailed, escalateHold; workflow/scope.go:heldSummary, heldTaskSummary (the plan task and its step on a plan of several tasks)",
		keys: []string{"task", "step"}},
	{kind: texts.PRBlocked, from: "workflow/review.go:recordRound (review_round_cap, rounds counted, conflict rounds)",
		keys: []string{"issue", "cap", "counted", "conflict_rounds"}},
	{kind: texts.PRBlocked, variants: []string{"cap-task"}, from: "workflow/review.go:recordRound, taskLabel (the plan task whose rounds reached review_round_cap)",
		keys: []string{"task"}},
	{kind: texts.PRBlocked, variants: []string{"cap-prompted", "cap-planning-unnamed", "cap-no-planning-step"}, from: "workflow/review.go:recordRound, capPrompted, capNamed, capRemedy (the prompted agents and the planning/testing agents that revise the plan)",
		keys: []string{"prompted", "remedy"}},
	{kind: texts.PRBlocked, variants: []string{"cap-planning-unnamed"}, from: "workflow/review.go:capRemedy (a planning step whose agent could not be prompted)",
		keys: []string{"planning_unnamed"}},
	{kind: texts.PRBlocked, variants: []string{"cap-no-planning-step"}, from: "workflow/review.go:capRemedy (the architect writes the plan of a task with no planning step)",
		keys: []string{"no_planning_step"}},
	{kind: texts.PRMerged, from: "workflow/pullrequest.go:merged; workflow/links.go:mergedNotOwn (the pull request)",
		keys: []string{"issue", "pull_request"}},
	{kind: texts.PRMerged, variants: []string{"outside-merging", "linked-no-task"}, from: "workflow/pullrequest.go:merged; workflow/links.go:mergedNotOwn (the phase)",
		keys: []string{"phase"}},
	{kind: texts.PRMerged, variants: []string{"linked-no-task"}, from: "workflow/links.go:mergedNotOwn (the linked or non-own pull request's merge moves no task)",
		keys: []string{"no_task_moved"}},
	{kind: texts.BaseMerged, from: "workflow/pullrequest.go:tellBaseMerged (the merged pull request and its issue, the merge commit, the branch, the stacked pull request and its issue)",
		keys: []string{"issue", "pull_request", "merged_issue", "merge_commit", "branch", "stacked_pull_request"}},
	{kind: texts.PRMergedIntoBase, from: "workflow/pullrequest.go:otherIssueBaseReason, stackedBaseMergeClause (the pull request, the branch it merged into, the default branch)",
		keys: []string{"issue", "pull_request", "base", "default_branch"}},
	{kind: texts.PRMergedIntoBase, variants: []string{"already-done"}, from: "workflow/pullrequest.go:otherIssueBaseReason (the issue was already done before this merge)",
		keys: []string{"already_done"}},
	{kind: texts.PRMergedIntoBase, variants: []string{"reached", "later", "later-checked", "older", "unordered", "unconfirmed", "root"},
		from: "workflow/pullrequest.go:stackedDefaultBranchClause (how the change reaches the default branch)",
		keys: []string{"reaches"}},
	{kind: texts.PRMergedIntoBase, variants: []string{"reached"},
		from: "workflow/pullrequest.go:stackedDefaultBranchClause, stackedCheckClause (the pull request whose merge carried the change, and the branch it merged into)",
		keys: []string{"through", "through_base"}},
	{kind: texts.PRMergedIntoBase, variants: []string{"later", "later-checked", "older", "unordered"},
		from: "workflow/pullrequest.go:stackedDefaultBranchClause, stackedCheckClause (the branch that has to merge)",
		keys: []string{"waits_for"}},
	{kind: texts.PRMergedIntoBase, variants: []string{"reached", "later-checked", "older", "unordered"},
		from: "workflow/pullrequest.go:stackedCheckClause (the production check follows that path)",
		keys: []string{"production_check"}},
	{kind: texts.PRMergedIntoBase, variants: []string{"root"}, from: "workflow/pullrequest.go:otherIssueBaseReason (a person closes the root issue)",
		keys: []string{"root_issue"}},
	{kind: texts.PRClosedUnmerged, from: "workflow/pullrequest.go:closed (the pull request, the phase)",
		keys: []string{"issue", "pull_request", "phase"}},
	{kind: texts.PRClosedOthersOpen, from: "workflow/pullrequest.go:tellOthersOpen (the closed pull request, the issue's phase, and every other pull request still open)",
		keys: []string{"issue", "pull_request", "phase", "open"}},
	{kind: texts.PRLinkRefused, from: "workflow/links.go:refuseLink (the linked pull request and why it is outside the issue's set)",
		keys: []string{"issue", "pull_request", "refusal"}},
	{kind: texts.PRLinkRefused, variants: []string{"fork"}, from: "workflow/links.go:refuseLink (the fork that holds the pull request's head)",
		keys: []string{"fork"}},
	{kind: texts.PRLinkRefused, variants: []string{"other-issue"}, from: "workflow/links.go:refuseLink (the issue whose pull request it is)",
		links: []string{"other_issue"}},
	{kind: texts.PRHoldsClose, from: "workflow/links.go:refuseLink, tellHolds, heldLink.why (the linked pull request and why it holds the close)",
		keys: []string{"issue"}},
	{kind: texts.PRHoldsClose, variants: []string{"unserved", "unreadable"},
		from: "workflow/links.go:refuseLink (one unreadable or unserved linked pull request)",
		keys: []string{"pull_request", "refusal"}},
	{kind: texts.PRHoldsClose, variants: []string{"aggregate-holds"}, from: "workflow/links.go:tellHolds, heldLink.why (every untold linked pull request that holds the close)",
		keys: []string{"pull_request_holds#", "pull_request_holds[0].pull_request", "pull_request_holds[0].hold",
			"pull_request_holds[1].pull_request", "pull_request_holds[1].hold"}},
	{kind: texts.PRHoldsClose, variants: []string{"unserved", "unreadable"}, from: "workflow/links.go:refuseLink (the missing App or GitHub's diagnostic answer)",
		keys: []string{"detail", "words.detail.by", "words.detail.at"}},
	{kind: texts.PullRequestMissing, variants: []string{"missing"}, from: "workflow/pullrequest.go:pullRequestMissing (the commit, the repository, the branch, the implementer's topic)",
		keys: []string{"issue", "handoff_commit", "repo", "branch", "topic"}},
	{kind: texts.PullRequestMissing, variants: []string{"at-another-head"},
		from: "workflow/pullrequest.go:tellPullRequestAtAnotherHead (the commit, the pull request's number, repository and branch, the head it is open at, the implementer's topic)",
		keys: []string{"issue", "handoff_commit", "pull_request", "repo", "branch", "head", "topic"}},
	{kind: texts.MessageRefused, from: "daemon/outbox.go:messagePostRefused, statusWriteRefused",
		keys: []string{"issue", "refused"}},
	{kind: texts.MessageRefused, variants: []string{"message", "message-own"}, from: "daemon/outbox.go:messagePostRefused (its length)",
		keys: []string{"length"}},
	{kind: texts.MessageRefused, variants: []string{"status", "status-move"}, from: "daemon/outbox.go:statusWriteRefused (the status, whether it is set)",
		keys: []string{"status", "status_set"}},
	{kind: texts.MessageRefused, variants: []string{"message", "status-move"}, from: "daemon/outbox.go:messagePostRefused, statusWriteRefused " +
		"(the first line it quoted, whose daemon's sentence names the move back and the role that asked: workflow/effects.go's backwardMoveReason)",
		keys: []string{"refused_move", "words.begins.by"}},
	{kind: texts.MessageRefused, variants: []string{"status"}, from: "daemon/outbox.go:statusWriteRefused; intake/facts.go:CloseRoot.Message " +
		"(the quoted first line says that the architect closed the issue before its first phase)",
		keys: []string{"refused_close", "words.begins.by"}},
	{kind: texts.MessageRefused, variants: []string{"message", "message-own", "status", "status-move"}, from: "daemon/outbox.go:refusedPreview " +
		"(the cut of the quoted first line at 200, which main marked with an ellipsis of its own; " +
		"the words object's rest counts what the cut left out, as for every carried words)",
		keys: []string{"words.begins.rest"}},
	{kind: texts.MessageRefused, variants: []string{"message-empty-first-line"}, from: "daemon/outbox.go:messagePostRefused, refusedPreview " +
		"(its length, and a first line that is empty, quoted as begins \"\")",
		keys: []string{"length", "first_line_empty"}},
	{kind: texts.DesignApproved, from: "workflow/gate.go:gateRegistered, applyArtifact (version, actor, ref)",
		keys: []string{"issue", "version", "actor"}, links: []string{"ref"}},
	{kind: texts.DesignChangesRequested, from: "workflow/gate.go:tellChanges (version, reason, actor, ref)",
		keys: []string{"issue", "version", "actor", "reason"}, links: []string{"ref"}},
	{kind: texts.CarriedGateOpened, from: "workflow/gate.go:applyArtifact (version, actor, the approved issue's ref)",
		keys: []string{"issue", "version", "actor"}, links: []string{"ref"}},
	{kind: texts.ChildClosed, from: "workflow/pullrequest.go:closeMerged; workflow/linger.go:leave, leftNotice (<child> is done)",
		keys: []string{"issue"}},
	{kind: texts.ChildClosed, variants: []string{"closed"}, from: "workflow/linger.go:leftNotice (its open pull request, each issue under it not done with its status)",
		keys: []string{"open_pull_requests[0]", "under_not_done#", "under_not_done[0].key", "under_not_done[0].status"}},
	{kind: texts.ChildStatus, from: "workflow/effects.go:ChildReenteredNotice, ChildStartedNotice; workflow/accepted_parent.go:ChildUnderAcceptedParentNotice; workflow/adopt.go:joinedTheTree, tellReparented; workflow/linger.go:leave, leftNotice",
		keys: []string{"issue"}},
	{kind: texts.ChildStatus, variants: []string{"todo", "started", "joined"}, from: "workflow/effects.go:ChildReenteredNotice, ChildStartedNotice; workflow/adopt.go:joinedTheTree (the tree)",
		keys: []string{"tree"}},
	{kind: texts.ChildStatus, variants: []string{"started"}, from: "workflow/effects.go:ChildStartedNotice (every issue it waited on)",
		keys: []string{"waited_on"}},
	{kind: texts.ChildStatus, variants: []string{"started"}, from: "workflow/effects.go:ChildStartedNotice (the phase the child begins)",
		keys: []string{"phase"}},
	{kind: texts.TaskStopped, from: "workflow/plan_stop.go:taskStopped, stopUnreturned; workflow/engine.go:lostStop (task <t> of <issue> was stopped; the role and phase of the hold)",
		keys: []string{"issue", "task", "role", "phase", "cause"}},
	{kind: texts.TaskStopped, variants: []string{"owner"}, from: "workflow/plan_stop.go:taskStopped (the architect claim that stopped it, StoppedBy)",
		keys: []string{"stoppedBy"}},
	{kind: texts.TaskStopped, variants: []string{"owner-waiting"}, from: "workflow/plan_stop.go:taskStopped (each task that needs the stopped task and waits)",
		keys: []string{"waiting"}},
	{kind: texts.TaskStopped, variants: []string{"no-return"}, from: "workflow/plan_stop.go:stopUnreturned (step <n> (<role>) failed)",
		keys: []string{"step"}},
	{kind: texts.TaskStopped, variants: []string{"lost-role"}, from: "workflow/engine.go:lostStop (step <n> names the role <role>, which the deployment no longer defines)",
		keys: []string{"step", "role", "cause"}},
	{kind: texts.PlanNotTaken, from: "workflow/plan.go:tellPassedOver, describeVersion (each version passed over: its version, document and giver)",
		keys: []string{"issue", "not_taken#", "not_taken[0].version", "not_taken[0].artifact", "not_taken[0].given_by", "runs"}, links: []string{"not_taken[0].document"}},
	{kind: texts.PlanNotTaken, variants: []string{"owner"}, from: "workflow/plan.go:tellPassedOver, describeVersion (the owner's version the first step runs instead)",
		keys: []string{"runs_version", "runs_artifact", "runs_given_by"}, links: []string{"runs_document"}},
	{kind: texts.PlanNotTaken, variants: []string{"owner", "default"}, from: "workflow/plan.go:tellPassedOver (took no plan of an earlier owner)",
		keys: []string{"why"}},
	{kind: texts.PlanNotTaken, variants: []string{"group"}, from: "workflow/plan.go:tellNotTaken, namedOnce; intake/facts.go:GroupClause (each version passed over, once, " +
		"and the variant of the experiment the issue was drawn into, whose issues run the project's default steps)",
		keys: []string{"why", "not_taken#", "not_taken[0].version", "not_taken[0].artifact", "not_taken[0].given_by", "runs", "experiment", "variant"}, links: []string{"not_taken[0].document"}},
	{kind: texts.RetroHeld, from: "workflow/retro_hold.go:retroHeldNotice (the retro, its role, and each issue beneath still in the workflow)",
		keys: []string{"issue", "role", "phase", "waiting_for"}},
	{kind: texts.RetroHeld, from: "workflow/retro_hold.go:retroHeldNotice; intake/facts.go:HeldParentWaitsBefore (Legion holds it before its retro, or before its merge and its retro, by the phase the hold is from)",
		keys: []string{"before"}},
	{kind: texts.ChildStatus, variants: []string{"beneath-accepted"}, from: "workflow/accepted_parent.go:ChildUnderAcceptedParentNotice (the accepted ancestor)",
		keys: []string{"accepted_ancestor"}},
	{kind: texts.ChildStatus, variants: []string{"joined"}, from: "workflow/adopt.go:joinedTheTree (the tree it came from)",
		keys: []string{"from_tree"}},
	{kind: texts.ChildStatus, variants: []string{"reparented"}, from: "workflow/adopt.go:tellReparented (the root, its new parent)",
		keys: []string{"child", "parent"}},
	{kind: texts.ChildStatus, variants: []string{"left"}, from: "workflow/linger.go:leave (the status it left with)",
		keys: []string{"status"}},
	{kind: texts.ChildStatus, variants: []string{"left"}, from: "workflow/linger.go:leftNotice (its open pull request, each issue under it not done with its status)",
		keys: []string{"open_pull_requests[0]", "under_not_done#", "under_not_done[0].key", "under_not_done[0].status"}},
	{kind: texts.ChildrenFirst, from: "workflow/children_first_notice.go:ChildrenFirstNotice (each open child and its status)",
		keys: []string{"issue", "children#", "children[0].key", "children[0].status", "children[29].key"}},
	{kind: texts.ChildReleaseStalled, from: "api/architect.go:tellReleaseWait, scheduleChildReleaseRetry; daemon/repositories.go:tellReleaseWaits",
		keys: []string{"issue", "stall"}},
	{kind: texts.ChildReleaseStalled, variants: []string{"unrecorded-blocker"}, from: "api/architect.go:enterOnUnreadRepository (the child, the blocker, its repository)",
		keys: []string{"child", "blocker", "repo"}},
	{kind: texts.ChildReleaseStalled, variants: []string{"unrecorded-ancestor"}, from: "api/architect.go:waveRelease, pendingAncestor (the child, the issue above it)",
		keys: []string{"child", "parent", "ancestor"}},
	{kind: texts.ChildReleaseStalled, variants: []string{"attempts-spent"}, from: "api/architect.go:scheduleChildReleaseRetry (the child, the attempts)",
		keys: []string{"child", "attempts"}},
	{kind: texts.ChildReleaseStalled, variants: []string{"recovered-unrecorded"}, from: "daemon/repositories.go:tellReleaseWaits (the repositories, each child)",
		keys: []string{"repos", "unrecorded[0].child", "unrecorded[1].child"}},
	{kind: texts.ChildReleaseStalled, variants: []string{"let-go-no-todo"}, from: "daemon/repositories.go:tellLetGoWaits (the repositories let go, each child with its Dispatch status and its unrecorded parent)",
		keys: []string{"repos", "let_go[0].child", "let_go[0].status", "let_go[1].child", "let_go[1].parent"}},
	{kind: texts.ChildReleaseStalled, variants: []string{"let-go-no-todo"}, from: "daemon/repositories.go:tellLetGoWaits (a child the listing no longer holds: no longer listed)",
		keys: []string{"let_go[0].listed", "let_go[2].child", "let_go[2].listed"}},
	{kind: texts.ChildNotRecorded, from: "workflow/repository.go:refuseChild (the child, the refusal)",
		keys: []string{"issue", "child", "refusal"}},
	{kind: texts.CatchUp, from: "workflow/catch_up.go:QueueCatchUp, queueCatchUp, TreeCatchUp (generation, launch, each issue)",
		keys: []string{"issue", "catch_up.generation", "catch_up.launch", "catch_up.issues[0].key"}},
	{kind: texts.CatchUp, variants: []string{"root"}, from: "workflow/catch_up.go:TreeCatchUp, queueCatchUp; workflow/parked_decision.go:ParkedDecisionTask (each gate step's document, version and state; the approval kept: step, document, versions)",
		keys:  []string{"catch_up.gates[0].step", "catch_up.gates[0].version", "catch_up.gates[0].open", "catch_up.kept.step", "catch_up.kept.approved", "catch_up.kept.latest"},
		links: []string{"catch_up.gates[0].document", "catch_up.kept.decisions[0].ref", "catch_up.kept.document"}},
	{kind: texts.ChecksRed, variants: []string{"conflict", "merging"}, from: "workflow/merge_forward.go:mergeForward (the phase the issue stays in, the head, the base, why)",
		keys: []string{"issue", "phase", "head", "conflicts_with", "why", "pull_request"}},
	{kind: texts.ChecksRed, variants: []string{"no-base"}, from: "workflow/merge_forward.go:mergeForward (the phase, the head, why; no base where the record holds none)",
		keys: []string{"issue", "phase", "head", "why", "pull_request"}},
	{kind: texts.ChecksRed, variants: []string{"conflict", "merging", "no-base", "held"}, from: "workflow/merge_forward.go:mergeForward (the role asked: the %s is asked to merge %s forward)",
		keys: []string{"asked"}},
	{kind: texts.ReviewStuck, from: "workflow/review.go:settleRound, tellStuckMergeState (the reviewer, reviewing, the pull request, the head)",
		keys: []string{"issue", "role", "phase", "pull_request", "head"}},
	{kind: texts.ReviewStuck, variants: []string{"undecided"}, from: "workflow/review.go:settleRound, undecidedReason (the reviewer's topic, the review set aside)",
		keys: []string{"topic", "set_aside"}},
	{kind: texts.ReviewStuck, variants: []string{"approved-other-code"}, from: "workflow/review.go:reviewRound (the head the reviewer approved)",
		keys: []string{"approved_head"}},
	{kind: texts.ReviewStuck, variants: []string{"approved-by-person"}, from: "workflow/review.go:personApprovalUnreadReason (the head a person approved, the head the reviewer completed its round at, the pull request)",
		keys: []string{"approved_head", "completed_at", "approved_by_person"}},
	{kind: texts.ReviewStuck, variants: []string{"merge-state"}, from: "workflow/review.go:stuckMergeStateReason, headChecks (the merge state, each check)",
		keys: []string{"merge_state", "passed"}},
	{kind: texts.ReviewStuck, variants: []string{"merge-state"}, from: "workflow/review.go:stuckMergeStateReason, headChecks, namedStatuses (each commit status of the head, with its state)",
		keys: goldenStatusKeys},
	{kind: texts.ReviewStuck, variants: []string{"merge-state"}, from: "workflow/review.go:stuckMergeStateReason, headChecks, shownAs (each check run of the head GitHub skipped, named skipped)",
		keys: goldenSkippedKeys},
	{kind: texts.ReviewStuck, variants: []string{"named-neutral"}, from: "workflow/review.go:stuckMergeStateReason, headChecks, shownAs, namedConclusions (neutral runs are named separately from skipped runs)",
		keys: goldenNeutralKeys},
	{kind: texts.StatusReasserted, from: "workflow/engine.go:sessionStatusWrite (the session, the status it wrote, the status set back)",
		keys: []string{"issue", "session", "wrote", "status"}},
	{kind: texts.VolumeNearFull, from: "workflow/engine.go:volumeNearFull, volumeNoticeReason (the pod, the volume's last reading, why the sweep stopped)",
		keys: []string{"issue", "volume.podUid", "volume.usedBytes", "volume.freeBytes", "volume.stopReason"}},
	{kind: texts.VolumeNearFull, variants: []string{"sweep"}, from: "workflow/engine.go:volumeNoticeReason (the trimmer, its episode, what the sweep freed, the refused reads, the sizes and the walk)",
		keys: []string{"volume.trimmer", "volume.episode", "volume.raisedBy", "volume.freedBytes", "volume.refusedReads",
			"volume.sizes[0].path", "volume.sizes[0].bytesOverDay", "volume.sizes[1].refused", "volume.sizesAt", "volume.sizesPartial",
			"volume.sizesMissing[0].path", "volume.sizesOmitted"}},
	{kind: texts.VolumeNearFull, variants: []string{"switched-off"}, from: "workflow/engine.go:volumeNoticeReason (the trimmer switched itself off)",
		keys: []string{"volume.switchedOff"}},
	{kind: texts.SessionLost, from: "workflow/engine.go:sessionLost (the role, the phase, the detail)",
		keys: []string{"issue", "role", "phase", "detail"}},
	{kind: texts.SessionForgotten, from: "workflow/engine.go:sessionLost (the role, the phase, the session forgotten)",
		keys: []string{"issue", "role", "phase", "session"}},
	{kind: texts.SessionStoreFault, from: "workflow/engine.go:sessionStoreFault (the role, the phase, the detail)",
		keys: []string{"issue", "role", "phase", "detail"}},
	{kind: texts.AwaitingChildren, variants: []string{"wait"}, from: "workflow/awaiting_children.go:awaitingChildrenNotice (the phase, the start held and what for, the step the return goes to, each open child with its status, release and cycle, the verdict)",
		keys: []string{"issue", "phase", "held_start", "held_for", "returns_to", "children[0].key", "children[0].status", "children[0].cycle",
			"children[1].key", "children[1].released", "verdict"}},
	{kind: texts.AwaitingChildren, variants: []string{"return"}, from: "workflow/awaiting_children.go:ReturnFromChildren (the phase the parent is back in, the start it held, why)",
		keys: []string{"issue", "phase", "to", "held_start", "why"}},
	{kind: texts.AwaitingChildren, variants: []string{"step-return"}, from: "workflow/awaiting_children.go:awaitingChildrenNotice, returnClause, Walk.childrenReturn, waitStart.named (the held step's role and the different return step)",
		keys: []string{"issue", "phase", "held_start", "held_role", "held_position", "returns_to", "returns_role", "returns_position", "children[0].key"}},
	{kind: texts.BasisEnded, variants: []string{"changes"}, from: "workflow/gate_basis.go:tellPendingEnded (the version, the ancestor, the person's changes request that ended the wait)",
		keys: []string{"issue", "version", "ancestor", "ended_by"}},
	{kind: texts.BasisEnded, variants: []string{"closed"}, from: "workflow/gate_basis.go:judgeBasisRead (the ancestor accepted, the request closed as its state)",
		keys: []string{"ancestor", "ended_by", "request_state", "accepted_by", "ancestor_status"}},
	{kind: texts.BasisChangesRequested, variants: []string{"root"}, from: "workflow/gate_basis.go:tellBasisChanges (the version, the person, the ancestor, the root)",
		keys: []string{"issue", "version", "actor", "ancestor", "resting_root"}},
	{kind: texts.BasisChangesRequested, variants: []string{"ancestor"}, from: "workflow/gate_basis.go:tellBasisChanges (the root and the requirements it serves, on the ancestor's copy)",
		keys: []string{"issue", "resting_root", "serves"}},
	{kind: texts.RestingRoot, variants: []string{"opened"}, from: "workflow/gate_basis.go:tellRegisteredBasis (the root, its steps, the version, the requirements it serves)",
		keys: []string{"issue", "change", "resting_root", "steps", "version", "serves"}},
	{kind: texts.RestingRoot, variants: []string{"pending"}, from: "workflow/gate_basis.go:tellRegisteredBasis (the request a step waits on)",
		keys: []string{"change", "ask"}},
	{kind: texts.RestingRoot, variants: []string{"ended"}, from: "workflow/gate_basis.go:tellPendingEnded (what ended the wait and who)",
		keys: []string{"change", "ended_by", "newer_version", "actor"}},
	{kind: texts.RestingRoot, variants: []string{"left"}, from: "workflow/gate_basis.go:tellRestingLeft (the steps that rested, the root's status)",
		keys: []string{"change", "steps", "status"}},
	{kind: texts.HookPromptUndelivered, variants: []string{"claim-ended"}, from: "daemon/hook_prompt.go:hookPromptUndeliveredNotice (the hook, the role, why, the claim's state, when the message posts)",
		keys: []string{"issue", "hook", "role", "why", "claim_state", "message_posts"}},
	{kind: texts.HookPromptUndelivered, variants: []string{"hour-passed"}, from: "daemon/hook_prompt.go:hookPromptUndeliveredNotice (the moment the hour was counted from)",
		keys: []string{"why", "since", "message_posts"}},
	{kind: texts.WorkspaceKept, variants: []string{"launcher"}, from: "daemon/workspace_check.go:keptNotice (the pod, what the read found, each claim's state)",
		keys: []string{"issue", "keep", "pod", "changed", "head", "commits", "commit_ids", "more_commit_ids", "claims[0].role", "claims[0].state",
			"claims[1].role", "claims[1].state"}},
	{kind: texts.WorkspaceKept, variants: []string{"round"}, from: "daemon/podkeep.go:roundKeptMessage, keptEnded (the drift the round was opened for)",
		keys: []string{"keep", "drift"}},
	{kind: texts.WorkspaceTaken, variants: []string{"round"}, from: "daemon/podkeep.go:workspaceTakenMessage (the round, the pod, the drift, whether it breaks the pod, the kept volume, the roles that had not answered, what the read found)",
		keys: []string{"issue", "taken_by", "round", "pod", "drift", "breaks_pod", "volume_kept", "not_answered[0].role", "not_answered[0].state",
			"changed", "head", "commits", "commit_ids"}},
	{kind: texts.WorkspaceTaken, variants: []string{"round-moved"}, from: "daemon/podkeep.go:workspaceTakenMessage (the pod's repository, the one the record holds now, the old workspace on a kept volume)",
		keys: []string{"repo", "moved_to", "old_workspace"}},
	{kind: texts.WorkspaceTaken, variants: []string{"launch"}, from: "daemon/podkeep.go:launchTakenMessage (the agent whose launch it was, why, the Sandbox deleted, whether the pod went with it, the read's error)",
		keys: []string{"taken_by", "agent", "why", "sandbox", "with_pod", "read_error", "repo"}},
	{kind: texts.WorkspaceTaken, variants: []string{"confirmed"}, from: "daemon/podkeep.go:workspaceTakenMessage, confirmedWords (the person's recorded confirmation, distinct from a clean workspace read)",
		keys:  []string{"issue", "taken_by", "round", "pod", "confirmed.id", "confirmed.confirmed_by", "confirmed.at"},
		links: []string{"confirmed.source"}},
	{kind: texts.ClaimWriteRefused, variants: []string{"server"}, from: "workflow/engine.go:claimWriteRefusedReason (the claim's role and generation, the store call, the state the store holds and the state refused, the SQLSTATE and the constraint)",
		keys: []string{"issue", "role", "generation", "store_call", "stored_state", "refused_state", "sqlstate", "constraint"}},
	{kind: texts.ClaimWriteRefused, variants: []string{"store"}, from: "workflow/engine.go:claimWriteRefusedReason (the store's rule word in the constraint's place, where the store made the refusal itself)",
		keys: []string{"store_call", "constraint"}},
	{kind: texts.PodKept, variants: []string{"round"}, from: "daemon/podkeep.go:podKeptMessage (the pod, the drift, what the read found)",
		keys: []string{"issue", "pod", "drift", "changed", "head", "commits", "commit_ids"}},
	{kind: texts.PhaseEnded, variants: []string{"plain"}, from: "record/outbox.go:PhaseEnded.Message (the phase that ended, the phase now, why the start is held)",
		keys: []string{"issue", "phase", "to", "held_reason"}},
	{kind: texts.PhaseEnded, variants: []string{"dropped"}, from: "record/outbox.go:PhaseEnded.Message, DroppedMergeForward.told (the merge forward the move dropped: its head, its base, the role it was asked of)",
		keys: []string{"merge_forward_head", "merge_forward_base", "merge_forward_asked"}},
	{kind: texts.MergeForwardDropped, variants: []string{"implementer"}, from: "record/outbox.go:DroppedMergeForward.RoleMessageBody, DroppedMergeForward.told (the phase, the head, the base)",
		keys: []string{"issue", "phase", "head", "conflicts_with"}},
	{kind: texts.MergeForwardWithdrawn, from: "record/outbox.go:MergeForwardMessage.Message (the pull request, the head, the base, the phase)",
		keys: []string{"issue", "pull_request", "head", "conflicts_with", "phase"}},
	{kind: texts.ChildrenMerged, from: "workflow/awaiting_children.go:mergedChildren (each child and its pull request)",
		keys: []string{"issue", "merged[0].child", "merged[0].pull_request", "merged[1].child", "merged[1].pull_request"}},
	{kind: texts.RestingRoots, from: "workflow/gate_basis.go:restingRootsTask (each root, its step, its phase)",
		keys: []string{"issue", "resting[0].root", "resting[0].step", "resting[0].phase", "resting[1].root", "resting[1].step", "resting[1].phase"}},
	{kind: texts.WorkspaceNoReader, from: "daemon/workspace_check.go:noReaderNotice, noReaderFinding, noReaderCaseOf (the pod, the release operation, the failed readers, and the recovery case)",
		keys: []string{"issue", "pod", "operation", "evidence#", "evidence[0]", "evidence[1]", "case"}},
	{kind: texts.WorkspaceNoReader, variants: []string{"kept-work", "kept-work-controller", "shim-refused", "shim-refused-controller"},
		from: "daemon/workspace_check.go:noReaderFinding (a role shim refused the read)",
		keys: []string{"shim_refused"}},
	{kind: texts.WorkspaceNoReader, variants: []string{"kept-work", "kept-work-controller"},
		from: "daemon/workspace_check.go:keptWorkWords (the earlier read's head, unpushed commits, and working-copy change)",
		keys: []string{"kept_head", "kept_commits", "kept_changed"}},
	{kind: texts.WorkspaceNoReader, from: "daemon/podkeep.go:roundNoReaderFacts, keptEnded (the round's drift, a pause-held disk, and each launch waiting for the round)",
		keys: []string{"drift", "post_pause", "waiting_roles"}},
	{kind: texts.WorkspaceNoReader, from: "daemon/podkeep.go:recordPodKept (no main notice builder named the round ID; the round's producer held it)",
		keys: []string{"round"}},

	// Notices to the controller.
	{kind: texts.Triage, from: "admit/admit.go:applyFact (the issue, on the summary)", keys: []string{"issue"}},
	{kind: texts.SlotFree, from: "admit/admit.go:wakeForFreeSlot (the issue, on the summary)", keys: []string{"issue"}},
	{kind: texts.Todo, from: "admit/admit.go:applyFact (the issue, on the summary)", keys: []string{"issue"}},
	{kind: texts.Tick, from: "admit/admit.go:applyFact, Admission.ReportCapabilities (held, blocked, silent whole, and the slots reading)",
		keys: []string{"issue", "held#", "blocked#", "silent#", "held[0].issue", "blocked[0].issue", "silent[0].issue",
			"slots.inUse", "slots.cap", "slots.p0", "slots.working.count", "slots.working.oldest",
			"slots.belowFirstWaiting.count", "slots.belowFirstWaiting.first"}},
	{kind: texts.KeptDecisionNotice, from: "record/parked_decision.go:RelayParkedDecision (decision, root, ref, actor)",
		keys: []string{"issue", "decision", "root"}, links: []string{"ref"}},
	{kind: texts.KeptDecisionNotice, variants: []string{"changes"}, from: "record/parked_decision.go:RelayParkedDecision (version, reason)",
		keys: []string{"version", "reason"}},
	{kind: texts.KeptDecisionNotice, variants: []string{"refused-handover"}, from: "workflow/gate.go:refuseHandover (the version approved, " +
		"the approval at Dispatch event <n>, the change of <KEY>'s status by event <m> after it, Legion did not queue <KEY> as the person's handover, set <KEY> to todo)",
		keys: []string{"version", "approval_seq", "status_change_seq", "not_queued", "set_todo"}},
	{kind: texts.UpdateStalled, from: "daemon/podupdate.go:tellUpdateStalled (the round, the pod)",
		keys: []string{"issue", "holds", "update.round"}},
	{kind: texts.UpdateStalled, variants: []string{"drift"}, from: "daemon/podupdate.go:tellUpdateStalled (the round's pod, its drift)",
		keys: []string{"update.pod", "update.images", "update.settings#"}},
	{kind: texts.UpdateStalled, variants: []string{"replacement-failed"}, from: "daemon/podupdate.go:tellLateRound (the runtime's error of the failed replacement)",
		keys: []string{"refusal"}},
	{kind: texts.UpdateStalled, variants: []string{"operator"}, from: "daemon/podupdate.go:holdReason, holdSentences (each claim the operator or controller suspended, with its role and state)",
		keys: []string{"update.waiting[1].role", "update.waiting[1].suspended_by", "update.waiting[2].suspended_by"}},
	{kind: texts.UpdateStalled, variants: []string{"pod-kept", "pod-kept-unread"}, from: "daemon/podkeep.go:waitingLaunchKept (the pod, the launch that waits for its round)",
		keys: []string{"update.pod", "update.waiting[0].role"}},
	{kind: texts.UpdateStalled, variants: []string{"pod-kept"}, from: "daemon/podkeep.go:waitingLaunchKept; daemon/workspace_check.go:workSentences (the work the read of every head found)",
		keys: []string{"changed", "head", "commits", "commit_ids", "more_commit_ids"}},
	{kind: texts.UpdateStalled, variants: []string{"pod-kept-unread"}, from: "daemon/podkeep.go:waitingLaunchKept; daemon/workspace_check.go:readError (the error of the read)",
		keys: []string{"read_error"}},
	{kind: texts.ProviderErrors, from: "supervise/providererror.go:tellOfProviderErrors; daemon/workflow.go:providerErrorRunReached (the run of turns)",
		keys: []string{"issue", "role", "turns"}},
	{kind: texts.ArchitectEscalation, from: "api/escalation.go:escalate (the architect's request to the controller, attributed to its claim)",
		keys: []string{"issue", "role", "reason", "words.reason.by", "words.reason.at"}},
	{kind: texts.ArchitectEscalation, variants: []string{"bounded"}, from: "api/escalation.go:escalate (the architect's reason, whose bounded record counts the rest)",
		keys: []string{"words.reason.rest"}},
	{kind: texts.StallStopped, from: "api/stall_stopped.go:stallStopped (the architect, the stuck tool call, and why the watch stopped short)",
		keys: []string{"issue", "role", "call_tool", "call_id", "stop"}},
	{kind: texts.StallStopped, variants: []string{"exit-cap"}, from: "api/stall_stopped.go:stallStopped (the count of the worker's previous exits)",
		keys: []string{"exits"}},
	{kind: texts.ProviderErrors, variants: []string{"errors-unprompted"}, from: "supervise/providererror.go:unpromptedTurnEnded " +
		"(the last of them ran no prompt of the daemon's)",
		keys: []string{"last_turn_unprompted"}},
	{kind: texts.ProviderErrors, variants: []string{"errors-code"}, from: "supervise/providererror.go:classifyProviderError, tellOfProviderErrors " +
		"(the class of the last error, where the daemon names it)",
		keys: []string{"code"}},
	{kind: texts.ProviderErrors, variants: []string{"errors-no-route"}, from: "supervise/providererror.go:classifyProviderError, tellOfProviderErrors " +
		"(the class of the last error: no_route)",
		keys: []string{"code"}},
	{kind: texts.TreeStalled, from: "admit/stalled.go:stalledTreeReason (each member, its phase, its pull request)",
		keys: []string{"issue", "members[0].key", "members[0].phase", "members[0].pull_requests[0].pull_request", "members[1].key", "members[1].phase"}},
	{kind: texts.ArchitectStalled, from: "admit/architect_stall.go:architectStalls (the root's phase)",
		keys: []string{"issue", "arm", "phase"}},
	{kind: texts.ArchitectStalled, variants: []string{"took-nothing"}, from: "admit/architect_stall.go:architectTookNothing (the phase entry)",
		keys: []string{"entry"}},
	{kind: texts.ArchitectStalled, variants: []string{"claim-unreachable"}, from: "admit/architect_stall.go:architectClaimUnreachable (the claim's state)",
		keys: []string{"claim_state"}},
	{kind: texts.ArchitectStalled, variants: []string{"slow-before-gate"}, from: "admit/architect_stall.go:architectSlowBeforeGate (since when)",
		keys: []string{"since"}},
	{kind: texts.ArchitectStalled, variants: []string{"slow-before-gate"}, from: "admit/architect_stall.go:stallFloor.count, architectSlowBeforeGate (the moment the arm counted from, and the pause)",
		keys: []string{"counted_from", "pause_id"}},
	{kind: texts.ArchitectStalled, variants: []string{"slow-confirmed"}, from: "admit/architect_stall.go:architectSlowBeforeGate " +
		"(when a turn of its architect first confirmed a task of phase entry <n>, and that entry)",
		keys: []string{"since", "counted_from", "counted_from_event", "entry"}},
	{kind: texts.PodWaitHeld, from: "daemon/idle.go:podWaitHeldWords; daemon/outbox.go:podWaitWithNoReleaseWords, podWaitDeclinedWords; " +
		"daemon/podkeep.go:podWaitDeclinedRoundWords, podWaitPauseHeldWords, podWaitLimitHeldWords (the roles that cannot start and what holds their pod)",
		keys: []string{"issue", "waiting_roles", "holds"}},
	{kind: texts.PodWaitHeld, variants: []string{"suspension"}, from: "daemon/idle.go:podWaitHeldWords, heldSuspensions " +
		"(The operator suspended <role> (<state>). The controller suspended <role> (<state>). The idle period in minutes.)",
		keys: []string{"suspended[0].role", "suspended[0].state", "suspended[0].suspended_by", "suspended[1].role", "suspended[1].state",
			"suspended[1].suspended_by", "idle_minutes"}},
	{kind: texts.PodWaitHeld, variants: []string{"no-idle-release", "unpushed-work", "workspace-unread"},
		from: "daemon/outbox.go:podWaitWithNoReleaseWords, podWaitDeclinedWords (The pod <pod> of <KEY>)", keys: []string{"pod"}},
	{kind: texts.PodWaitHeld, variants: []string{"unpushed-work", "workspace-unread"}, from: "daemon/outbox.go:podWaitDeclinedWords " +
		"(round: whether the daemon opens the update round of the pod, or no role runs in it and it opens none)", keys: []string{"round_opens"}},
	{kind: texts.PodWaitHeld, variants: []string{"workspace-unread"}, from: "daemon/outbox.go:podWaitDeclinedWords " +
		"(The wait ends one hour after that read)", keys: []string{"retry_after"}},
	{kind: texts.PodWaitHeld, variants: []string{"no-idle-release", "workspace-unread"}, from: "daemon/outbox.go:podMade, podWaitWithNoReleaseWords, podWaitDeclinedWords; runtime/runtime.go:PodLack.Names " +
		"(The pod <pod> of <KEY> was made before the deployment defined <role>, or without <role>, the role of its step)",
		keys: []string{"lacks_role"}},
	{kind: texts.PodWaitHeld, variants: []string{"unpushed-work", "workspace-unread"}, from: "daemon/outbox.go:podMade, podWaitWithNoReleaseWords, podWaitDeclinedWords; runtime/runtime.go:PodLack.Names " +
		"(The pod <pod> of <KEY> was made without <slot>, the slot of the claim's agent)",
		keys: []string{"lacks_slot"}},
	{kind: texts.PodWaitHeld, variants: []string{"pause", "limits", "workspace-no-reader"},
		from: "daemon/podkeep.go:podWaitDeclinedRoundWords, podWaitPauseHeldWords, podWaitLimitHeldWords, podMadeList, waitingRoles (the pod, each waiting role's slot and branch, and whether the round opens)",
		keys: []string{"pod", "round_opens", "pod_waiting#", "pod_waiting[0].role", "pod_waiting[0].slot", "pod_waiting[0].branch",
			"pod_waiting[0].lacks_slot", "pod_waiting[0].lacks_role", "pod_waiting[0].lacks_branch", "pod_waiting[0].plan_role"}},
	{kind: texts.PodWaitHeld, variants: []string{"pause"},
		from: "daemon/podkeep.go:tellPauseHeldWait (no main notice builder named the pause ID; the telling mark held it)",
		keys: []string{"pause_id"}},
	{kind: texts.PodWaitHeld, variants: []string{"limits"}, from: "daemon/podkeep.go:podWaitLimitHeldWords (the project's limiting setting and its value)",
		keys: []string{"limit", "limit_value"}},
	{kind: texts.MemoryGuardKill, from: "workflow/engine.go:controllerMemoryGuardKill, controllerMemoryGuardNote, controllerKernelKillNote, " +
		"controllerKernelProtectedKillNote (the process, its pid, its size, the pod's reading, the limit, under the project key; " +
		"the role: controller an earlier release's notice gave is the role of its one reader, which R4 keeps off its card)",
		keys: []string{"issue", "cause", "process", "pid", "size", "pod_memory", "limit"}},
	{kind: texts.ProjectPaused, from: "pause/pause.go:pausedNotice (the pause, who paused, when, why)",
		keys: []string{"issue", "pause.id", "pause.by.kind", "pause.at", "pause.reason"}},
	{kind: texts.ProjectResumed, from: "pause/pause.go:resumedNotice (the pause ended, who resumed, when)",
		keys: []string{"issue", "pause.id", "pause.by.kind", "pause.at"}},
	{kind: texts.IntakeGaveUp, from: "record/intake_failures.go:countGiveUps, countIntakeGiveUp (the count of the give-ups, " +
		"each give-up the notice names by its record's id, its consumer and its subject, under the project key)",
		keys: []string{"issue", "count", "giveUps#", "giveUps[0].id", "giveUps[0].consumer", "giveUps[0].subject", "giveUps[1].consumer", "giveUps[1].subject"}},

	// Role messages.
	{kind: texts.CISettled, from: "workflow/review.go:tellChecks, namedConclusions (the pull request, each check)",
		keys: []string{"issue", "pull_request", "head", "not_passed#"}},
	{kind: texts.CISettled, from: "workflow/review.go:settledChecks, namedStatuses (each commit status of the checked head, with its state)",
		keys: goldenStatusKeys},
	{kind: texts.CISettled, from: "workflow/review.go:settledChecks, shownAs (each check GitHub skipped, named skipped)",
		keys: goldenSkippedKeys},
	{kind: texts.CISettled, variants: []string{"named-neutral"}, from: "workflow/review.go:settledChecks, shownAs, namedConclusions (neutral is GitHub's word for a run that ran and proved nothing)",
		keys: goldenNeutralKeys},
	{kind: texts.GateMoved, from: "workflow/gate.go:tellGateMoved (the gate, the version, the document)",
		keys: []string{"issue", "gate", "version", "artifact"}, links: []string{"document"}},
	{kind: texts.GateMoved, variants: []string{"opened-unchanged"}, from: "workflow/gate.go:openingDelivery (the version the reader took, since which nothing it holds changed)",
		keys: []string{"issue", "gate", "version", "unchanged_since"}},
	{kind: texts.ApprovedRoundStuck, from: "workflow/review.go:tellStuckMergeState, stuckMergeStateReason (the head, the pull request, its merge state)",
		keys: []string{"issue", "pull_request", "head", "merge_state", "passed"}},
	{kind: texts.ApprovedRoundStuck, from: "workflow/review.go:tellStuckMergeState, headChecks, namedStatuses (each commit status of the head, with its state)",
		keys: goldenStatusKeys},
	{kind: texts.ApprovedRoundStuck, from: "workflow/review.go:tellStuckMergeState, headChecks, shownAs (each check run of the head GitHub skipped, named skipped)",
		keys: goldenSkippedKeys},
	{kind: texts.ApprovedRoundStuck, variants: []string{"named-neutral"}, from: "workflow/review.go:tellStuckMergeState, headChecks, shownAs, namedConclusions (neutral runs are named separately from skipped runs)",
		keys: goldenNeutralKeys},
	{kind: texts.MemoryKill, from: "workflow/engine.go:memoryGuardNote, kernelKillNote, guardAgentKillNote (the process, its pid)",
		keys: []string{"issue", "cause", "process", "pid"}},
	{kind: texts.MergeForwardAsk, variants: []string{"ask"}, from: "record/outbox.go:MergeForwardMessage.Message (the pull request, the head, the base, the phase it stays in, why)",
		keys: []string{"issue", "pull_request", "head", "conflicts_with", "phase", "why"}},
	{kind: texts.MergeForwardAsk, variants: []string{"ask-merger"}, from: "record/outbox.go:MergeForwardMessage.Message (the merger's ask in merging: the pull request, the head, the base, the phase it stays in, why)",
		keys: []string{"issue", "pull_request", "head", "conflicts_with", "phase", "why"}},
	{kind: texts.MergeForwardAsk, variants: []string{"no-base"}, from: "record/outbox.go:MergeForwardMessage.Message (the pull request, the head, the phase, why; no base where the record holds none)",
		keys: []string{"issue", "pull_request", "head", "phase", "why"}},
	{kind: texts.MergeForwardHold, from: "record/outbox.go:MergeForwardMessage.Message (the pull request, the head, the base, the phase it stays in, why)",
		keys: []string{"issue", "pull_request", "head", "conflicts_with", "phase", "why"}},
	{kind: texts.MergeForwardLanded, from: "record/outbox.go:MergeForwardMessage.Message (the pull request, both heads, the base, the phase it stays in)",
		keys: []string{"issue", "pull_request", "head", "landed", "conflicts_with", "phase"}},
	{kind: texts.MergeForwardLanded, variants: []string{"landed-merger"}, from: "record/outbox.go:MergeForwardMessage.Message (merge at head <landed> once the checks that the repository requires pass)",
		keys: []string{"landed"}},
	{kind: texts.MergeForwardReview, from: "record/outbox.go:MergeForwardMessage.Message (the pull request, both heads, the base, the phase it stands in)",
		keys: []string{"issue", "pull_request", "head", "landed", "conflicts_with", "phase"}},
	{kind: texts.ConflictNotice, from: "record/outbox.go:ConflictNotice (the pull request, the head, the base it conflicts with, that no merge forward request is open)",
		keys: []string{"issue", "pull_request", "head", "conflicts_with", "merge_forward"}},
	{kind: texts.HookPrompt, from: "record/outbox.go:HookPrompt.Message (the count, the pull request)",
		keys: []string{"count", "pull_request"}},
	{kind: texts.HookPrompt, variants: []string{"fired-task"}, from: "workflow/hooks.go:fireHook; workflow/review.go:taskLabel; record/outbox.go:HookPrompt.Message (the plan task whose returns fired the hook)",
		keys: []string{"task"}},
	{kind: texts.CapPrompt, from: "workflow/review.go:capPrompt, capNamed, capRemedy (the issue, task, cap, counted rounds, and each prompted, planning/testing, and finishing agent)",
		keys: []string{"issue", "task", "cap", "counted", "agents#", "agents[0].role", "agents[0].agent", "agents[0].topic",
			"agents[1].role", "agents[1].agent", "agents[1].topic", "remedy", "finishers"}},
	{kind: texts.CapPrompt, variants: []string{"planning-unnamed"}, from: "workflow/review.go:capRemedy (a planning step whose agent could not be prompted)",
		keys: []string{"planning_unnamed"}},
	{kind: texts.CapPrompt, variants: []string{"no-planning-step"}, from: "workflow/review.go:capRemedy (the architect writes the plan of a task with no planning step)",
		keys: []string{"no_planning_step"}},
	{kind: texts.UpdateAsk, from: "supervise/table.go:UpdateTask (the round, the moment it ends)",
		keys: []string{"issue", "round", "ends_at"}},
	{kind: texts.UpdateAsk, variants: []string{"repository"}, from: "daemon/podupdate.go:repositoryReason (the repository the pod was built from, then the one the issue's record holds now)",
		keys: []string{"built_from", "repository"}},
	{kind: texts.MergeQueueRemoval, from: "record/outbox.go:MergeQueueRemoval.Message (the pull request, the head)",
		keys: []string{"issue", "pull_request", "head"}},
	{kind: texts.MergeQueueRemoval, variants: []string{"unread"}, from: "record/outbox.go:MergeQueueRemoval.Message (no read of GitHub)",
		keys: []string{"unread"}},
	{kind: texts.IdleReleaseDeclined, variants: []string{"commits"}, from: "daemon/workspace_check.go:declineMessage (the commits on a working copy or a bookmark that origin does not hold, by count and by id)",
		keys: []string{"issue", "changed", "commits", "commit_ids"}},
	{kind: texts.IdleReleaseDeclined, variants: []string{"changed-cut"}, from: "daemon/workspace_check.go:declineMessage (the working copy's change with its commit, and the first of more commits than the read names, with how many there are)",
		keys: []string{"issue", "changed", "head", "commits", "commit_ids", "more_commit_ids"}},
	{kind: texts.ClosedTurn, from: "workflow/close_notice.go:closedTurnNotice (who moved the issue out of the workflow, its status, and when)",
		keys: []string{"issue", "status", "by", "at"}},
	{kind: texts.ClosedTurn, variants: []string{"retro"}, from: "workflow/close_notice.go:closedTurnNotice (the retro follows as a task of its own)",
		keys: []string{"retro_follows"}},
	{kind: texts.MergeForwardAsk, variants: []string{"required-checks"}, from: "record/outbox.go:MergeForwardMessage.Message, mergeForwardReason (each required check with no pass on the conflicting head)",
		keys: []string{"issue", "pull_request", "head", "conflicts_with", "phase", "why", "checks#", "checks[0]", "checks[1]"}},
	{kind: texts.MergeForwardHold, variants: []string{"required-checks"}, from: "record/outbox.go:MergeForwardMessage.Message, mergeForwardReason (each required check with no pass on the conflicting head)",
		keys: []string{"issue", "pull_request", "head", "conflicts_with", "phase", "why", "checks#", "checks[0]", "checks[1]"}},
}

// goldenStatusKeys is where a sample of a head's CI names the commit statuses that did not pass:
// their count, and the first with its state. An earlier release's text names every status with its state; the
// record names those in state failure or error and counts the others apart from the checks that
// passed (passed_statuses beside passed).
var goldenStatusKeys = []string{"not_passed_statuses#", "not_passed_statuses[0].context", "not_passed_statuses[0].state", "passed", "passed_statuses"}

// goldenSkippedKeys is where a sample of a head's CI names the checks GitHub skipped
// (dispatch://INFRA-4135's R1): their count, the first, and the field that says once that a
// skipped check ran nothing on the head. An earlier release's text names each check by GitHub's
// word, a skipped one skipped, and says once that a skipped check ran nothing on this head; the
// record names the skipped checks in a list of their own, apart from the checks that did not pass
// and from the count of those that passed, under the key skipped, and says the rest in a field of
// its own (each_skipped_check: ran_nothing).
var goldenSkippedKeys = []string{"skipped#", "skipped[0]", "each_skipped_check"}

// Neutral runs ran but proved nothing, so their names must not enter the skipped list.
var goldenNeutralKeys = []string{"neutral#", "neutral[0]", "neutral[1]", "passed"}

// An unread link has no head or approval to name beside a worked linked pull request.
var goldenLinkedPullKeys = []string{"branch", "no_own_pull_request", "linked_pull_requests#", "linked_pull_requests[0].pull_request",
	"linked_pull_requests[0].head", "linked_pull_requests[0].approval", "linked_pull_requests[1].pull_request", "linked_pull_requests[1].hold"}

// goldenCutTurnNote is the cut-turn note of a task taken back, word for word as an earlier release's
// interruptedTask wrote it (supervise/delivery.go and relaunch.go's relaunchSentence,
// with a record of a turn and the task's turn cut off, no background work named and no report).
func goldenCutTurnNote(cause string) string {
	because := "Your process ended, and the daemon recorded no cause for it."
	if cause != "" {
		because = "Your process ended because " + cause + "."
	}
	return "Your previous turn on this task was interrupted. " + because + " Your tool calls in flight were never answered. " +
		"The daemon has no report of the background work of that turn. So the subagents and background jobs of that turn are gone. " +
		"Every other subagent and background job that you started in that process is gone too. No result of that work will come to you. " +
		"Your transcript does not say so. Before you do any of that work again, check what it already did. Then continue the task."
}

// goldenControllerStart is the controller's start message as an earlier release wrote it
// (daemon/controller.go:ControllerStartMessage).
const goldenControllerStart = "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn."

// goldenKept is what R8 keeps of the daemon's texts, each with the prompt, skill or requirement that
// keeps it. A sample of the kind lacks none of it (goldenKeptOf.problems).
var goldenKept = []goldenKeptOf{
	{kind: texts.CutTurnNote, what: "the cut-turn note of a task taken back, word for word as an earlier release sent it",
		keptBy: "dispatch://INFRA-3353's R2",
		lines:  func(want map[string]string) []string { return []string{goldenCutTurnNote(want["cause"])} }},
	{kind: texts.ControllerStart, what: "the controller's start message, word for word",
		keptBy: "the controller's startup contract (daemon/controller.go:ControllerStartMessage)",
		lines:  func(map[string]string) []string { return []string{goldenControllerStart} }},
	{kind: texts.CheckLook, what: "the look task's first line, Production check of <KEY>: <title>., and the look on a line of its own",
		keptBy: "the legion tool's description (packages/pi-shared/src/legion-phase-ops.ts) and dispatch://INFRA-3518",
		lines: func(want map[string]string) []string {
			return []string{"Production check of " + want["issue"] + ": " + want["title"] + "."}
		},
		keys: []string{"look"}, values: func(want map[string]string) map[string]string { return map[string]string{"look": want["look"]} }},
	{kind: texts.RootResume, what: "the sentence `this resume is your design-approved wake` in a resume whose design gate is open",
		keptBy: "skills/legion-architect/references/design-gate.md and prompts/roles/architect-root.md, which name it by its words",
		lines: func(want map[string]string) []string {
			if want["gate_open"] != "true" {
				return nil
			}
			return []string{"this resume is your design-approved wake"}
		}},
	{kind: texts.RootResume, variants: []string{"declined"}, what: "the sentences Dispatch wrote for the asking agent beside a person's decline, as the record keeps them " +
		"(record.AskDecline.Words, which Dispatch's model.DeclineDispatchWords fills), the same four sentences in every declined resume",
		keptBy: "dispatch://INFRA-1282's R7 (the resume gives the decline as the record keeps it)",
		keys:   []string{"dispatch_words"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"dispatch_words": goldenDeclineDispatchWords}
		}},
	{kind: texts.MessageRefused, what: "Dispatch's own answer to the refused write, as the daemon stores it (storetext.FarSideError of the error the row's run ended with): " +
		"the daemon's wrapper around Dispatch's code and message, the same words in every refusal of that kind but for the issue and the counts they name",
		keptBy: "dispatch://INFRA-3686's R8 and daemon/outbox.go:messagePostRefused, statusWriteRefused",
		keys:   []string{"dispatch_answer"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"dispatch_answer": want["dispatch_answer"]}
		}},
	{kind: texts.PodWake, variants: []string{"role-message", "retro-architect"}, what: "the facts of the role-message wake: how long Envoy keeps a role message, the field a kept card shows, " +
		"that a kept card can come before the task, that a kept card whose hour ended before the session came back does not reach it, that Envoy tells the sender of a drop, " +
		"the setting of a message that is not kept, and that its sender sends it again",
		keptBy: "dispatch://INFRA-2846's R7",
		keys: []string{"topic", "kept_for", "kept_card_field", "kept_card_may_come_first", "expired_does_not_reach", "sender_told_of_drop", "not_kept_with",
			"sender_sends_again"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"topic": "", "kept_for": "1h0m0s", "kept_card_field": "kept_at", "kept_card_may_come_first": "true",
				"expired_does_not_reach": "true", "sender_told_of_drop": "true", "not_kept_with": "keep: false", "sender_sends_again": "true"}
		}},
	{kind: texts.PodWake, variants: []string{"agent-message"}, what: "the facts of the agent-message wake: a message that Envoy or Dispatch stored for the session reaches it in this session, " +
		"and a direct Envoy message that Envoy refused reaches it when its sender sends it again",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field) and dispatch://INFRA-3360's R3",
		keys:   []string{"stored_reaches_session", "refused_sender_sends_again"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"stored_reaches_session": "true", "refused_sender_sends_again": "true"}
		}},
	{kind: texts.PodWake, variants: []string{"followed-topic"}, what: "the facts of the followed-topic wake: Envoy kept the session's subscriptions, and the message and every other one " +
		"published on the topics the session follows while it was away reach it from its own consumer, possibly before the task",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field)",
		keys:   []string{"subscriptions_kept", "followed_from_own_consumer", "followed_may_come_first"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"subscriptions_kept": "true", "followed_from_own_consumer": "true", "followed_may_come_first": "true"}
		}},
	{kind: texts.UpdateStalled, variants: []string{"pod-kept", "pod-kept-unread"}, what: "the facts of the notice of a held pod that a round kept for the launches that wait on it: " +
		"a project's pause held the pod, and the round read every head of the pod's disk",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field)",
		keys:   []string{"held_by_pause", "read_all_heads"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"held_by_pause": "true", "read_all_heads": "true"}
		}},
	{kind: texts.UpdateStalled, variants: []string{"pod-kept-unread"}, what: "when the daemon can open another round to read the disk again, for a read that could not be made",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field)",
		keys:   []string{"retry_after"},
		values: func(map[string]string) map[string]string { return map[string]string{"retry_after": "1h0m0s"} }},
	{kind: texts.UpdateAsk, variants: []string{"drift"}, what: "the round's id, the push instruction, the moment the round ends, that every role's answer brings it forward only when no turn or background work runs and no answer delays it, " +
		"that only the role's own push keeps its work, and what goes with the pod (the push check and its rescue branch are on no daemon at this head)",
		keptBy: "dispatch://INFRA-2981's R4, as dispatch://INFRA-4203's R1 and R3 change it",
		keys: []string{"round", "push_to", "ends_at", "answer", "every_answer_brings_it_forward", "no_answer_delays_it", "kept_by_push_only",
			"goes_with_pod", "restart", "next_task_held"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"round": want["round"], "push_to": want["push_to"], "ends_at": want["ends_at"], "answer": "ready_for_update",
				"every_answer_brings_it_forward": "when_no_turn_or_background_work", "no_answer_delays_it": "true", "kept_by_push_only": "true",
				"goes_with_pod": "turn,subagents,background_jobs,named_services,unpushed_work,test_database,caches", "restart": "same_session", "next_task_held": "true"}
		}},
	{kind: texts.UpdateAsk, variants: []string{"drift"}, what: "the step of the role's background work before it answers: let each subagent and each background job finish, or stop one that cannot end before the round ends, and commit and push what it made",
		keptBy: "dispatch://INFRA-3686's R8 (a step that it has the text give stays as a field) and dispatch://INFRA-4203's R2, its step 2",
		keys:   []string{"background_work"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"background_work": "finish_or_stop_then_push"}
		}},
	{kind: texts.UpdateAsk, variants: []string{"drift"}, what: "the rest of the role's steps in their order: put code and scripts on the issue's branch and logs and evidence files in the storage the deployment names, " +
		"linked from Dispatch, before the answer, end the turn after it, and, where background work ends after the answer, push what it made and answer again with the same round",
		keptBy: "dispatch://INFRA-3686's R8 (a step that it has the text give stays as a field), dispatch://INFRA-4203's R2, its steps 3 and 5 and its rule for late background work, " +
			"and main's ask (supervise/table.go:UpdateTask, its steps 3 and 5 and the paragraph after them)",
		keys: []string{"evidence", "then", "late_background_work"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"evidence": "code_on_branch_evidence_in_storage", "then": "end_turn", "late_background_work": "push_and_answer_again"}
		}},
	// Main's ask (supervise/table.go:UpdateTask: "One round sends the same preservation instructions to every role.")
	// gives the reviewer the push instruction and every step the drift's rows keep, with their values.
	{kind: texts.UpdateAsk, variants: []string{"reviewer"}, what: "the round's id, the push instruction, the moment the round ends, that every role's answer brings it forward only when no turn or background work runs and no answer delays it, " +
		"that only the role's own push keeps its work, and what goes with the pod, as every role is told",
		keptBy: "dispatch://INFRA-2981's R4, as dispatch://INFRA-4203's R1 and R3 change it, and main's ask, the same to every role (supervise/table.go:UpdateTask)",
		keys: []string{"round", "push_to", "ends_at", "answer", "every_answer_brings_it_forward", "no_answer_delays_it", "kept_by_push_only",
			"goes_with_pod", "restart", "next_task_held"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"round": want["round"], "push_to": want["push_to"], "ends_at": want["ends_at"], "answer": "ready_for_update",
				"every_answer_brings_it_forward": "when_no_turn_or_background_work", "no_answer_delays_it": "true", "kept_by_push_only": "true",
				"goes_with_pod": "turn,subagents,background_jobs,named_services,unpushed_work,test_database,caches", "restart": "same_session", "next_task_held": "true"}
		}},
	{kind: texts.UpdateAsk, variants: []string{"reviewer"}, what: "the step of the reviewer's background work before it answers: let each subagent and each background job finish, or stop one that cannot end before the round ends, and commit and push what it made",
		keptBy: "dispatch://INFRA-3686's R8 (a step that it has the text give stays as a field), dispatch://INFRA-4203's R2, its step 2, and main's ask, the same to every role (supervise/table.go:UpdateTask, its step 2)",
		keys:   []string{"background_work"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"background_work": "finish_or_stop_then_push"}
		}},
	{kind: texts.UpdateAsk, variants: []string{"reviewer"}, what: "the rest of the reviewer's steps in their order: put code and scripts on the issue's branch and logs and evidence files in the storage the deployment names, " +
		"linked from Dispatch, before the answer, end the turn after it, and, where background work ends after the answer, push what it made and answer again with the same round",
		keptBy: "dispatch://INFRA-3686's R8 (a step that it has the text give stays as a field), dispatch://INFRA-4203's R2, its steps 3 and 5 and its rule for late background work, " +
			"and main's ask, the same to every role (supervise/table.go:UpdateTask, its steps 3 and 5 and the paragraph after them)",
		keys: []string{"evidence", "then", "late_background_work"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"evidence": "code_on_branch_evidence_in_storage", "then": "end_turn", "late_background_work": "push_and_answer_again"}
		}},
	{kind: texts.UpdateAsk, what: "that a named service the role started is in no report and holds nothing, in a field of its own beside goes_with_pod, which says that it goes with the pod",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field) and dispatch://INFRA-4203's R2, the second of the four things its steps say",
		keys:   []string{"named_services"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"named_services": "in_no_report_hold_nothing"}
		}},
	{kind: texts.SessionForgotten, what: "why the session was forgotten: the pod's launcher could not look it up by its id, and Oh My Pi did not resume it by that id",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field) and dispatch://INFRA-4108's R3",
		keys:   []string{"launcher_lookup", "resumed_by_id"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"launcher_lookup": "failed", "resumed_by_id": "false"}
		}},
	{kind: texts.CheckLook, what: "the rule of every look's verdict: a requirement observed as not met fails, while an unobserved requirement is pending",
		keptBy: "dispatch://INFRA-3686's R8 and main's done-by-checks rule (workflow/check.go:checkTask, D5)",
		keys:   []string{"not_met_requirement", "unobserved_requirement"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"not_met_requirement": "fail", "unobserved_requirement": "pending"}
		}},
	{kind: texts.CheckLook, variants: []string{"bound-last", "late-result", "late-read"}, what: "a last look's pending closes the check as not run",
		keptBy: "dispatch://INFRA-3686's R8 and main's done-by-checks rule (workflow/check.go:checkTask, D5)",
		keys:   []string{"pending"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"pending": "not_run"}
		}},
	{kind: texts.CheckLook, variants: []string{"bound-last"}, what: "the last of R7's rules beside last: true: a last look that nobody reported gives no verdict, and the daemon closes the check as not run, " +
		"as an earlier release's last-look task said (This last look's pending carries no wake_at and closes the check as not run)",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field), the architect's ruling on dispatch://INFRA-4533's R1, " +
			"which states dispatch://INFRA-904's R7, its second sentence",
		keys: []string{"unreported"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"unreported": "not_run"}
		}},
	{kind: texts.ReviewStuck, variants: []string{"undecided", "approved-other-code"}, what: "the phrase `APPROVE of head <sha>` in the reason of a round a review ends",
		keptBy: "dispatch://INFRA-3498's R4",
		keys:   []string{"ends_round"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"ends_round": "APPROVE of head " + want["head"]}
		}},
	{kind: texts.ReviewStuck, what: "the summary words that name the fact that wrote the notice (texts.StuckBy*)",
		keptBy: "dispatch://INFRA-3498's R4",
		keys:   []string{"summary"},
		values: func(map[string]string) map[string]string { return map[string]string{"summary": ""} }},
	{kind: texts.PhaseAssignment, variants: []string{"stuck-undecided", "stuck-approved-other-code"}, what: "the phrase `APPROVE of head <sha>` in the task of a stuck round a review ends",
		keptBy: "dispatch://INFRA-3498's R4",
		keys:   []string{"ends_round"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"ends_round": want["ends_round"]}
		}},
	{kind: texts.PRMergedIntoBase, variants: []string{"reached", "later", "later-checked", "older", "unordered", "unconfirmed"},
		what:   "the sentence on a status the daemon has not taken yet, word for word as an earlier release's notice of a child's merge into another base gave it (record.StatusNotTakenYet)",
		keptBy: "dispatch://INFRA-3178's R6, which R8 of dispatch://INFRA-3686 keeps (the architect's ruling)",
		keys:   []string{"status_not_taken_yet"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"status_not_taken_yet": record.StatusNotTakenYet}
		}},
	{kind: texts.PRMergedIntoBase, variants: []string{"reached", "later", "later-checked", "older", "unordered", "unconfirmed"},
		what:   "the eight things a text that tells an architect to end a child says, word for word as an earlier release's notice of a child's merge into another base gave them (record.EndChildRule)",
		keptBy: "dispatch://INFRA-3178's R6, which R8 of dispatch://INFRA-3686 keeps (the architect's ruling)",
		keys:   []string{"end_child_rule"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"end_child_rule": record.EndChildRule}
		}},
	{kind: texts.ChildrenFirst, what: "the eight things a text that tells an architect to end a child says, word for word as an earlier release's notice gave them (record.EndChildRule)",
		keptBy: "dispatch://INFRA-3178's R6, which R8 of dispatch://INFRA-3686 keeps (the architect's ruling)",
		keys:   []string{"end_child_rule"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"end_child_rule": record.EndChildRule}
		}},
	{kind: texts.AwaitingChildren, variants: []string{"wait", "thirty-open", "whole-summary", "review-cut", "step-return"}, what: "the eight things a text that tells an architect to end a child says, word for word as an earlier release's awaiting-children notice gave them (record.EndChildRule)",
		keptBy: "dispatch://INFRA-3178's R6, which R8 of dispatch://INFRA-3686 keeps (the architect's ruling)",
		keys:   []string{"end_child_rule"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"end_child_rule": record.EndChildRule}
		}},
	{kind: texts.RetroHeld, what: "the sentence on a status the daemon has not taken yet, word for word as an earlier release's retro-held notice gave it (record.StatusNotTakenYet)",
		keptBy: "dispatch://INFRA-3178's R6, which R8 of dispatch://INFRA-3686 keeps (the architect's ruling), as workflow/retro_hold.go:retroHeldNotice gave it",
		keys:   []string{"status_not_taken_yet"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"status_not_taken_yet": record.StatusNotTakenYet}
		}},
	{kind: texts.RetroHeld, what: "the eight things a text that tells an architect to end a child says, word for word as an earlier release's retro-held notice gave them (record.EndChildRule)",
		keptBy: "dispatch://INFRA-3178's R6, which R8 of dispatch://INFRA-3686 keeps (the architect's ruling), as workflow/retro_hold.go:retroHeldNotice gave it",
		keys:   []string{"end_child_rule"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"end_child_rule": record.EndChildRule}
		}},
	{kind: texts.HookPrompt, what: "the hook's words as they are written, after its Legion hook first line and before the facts as key: value lines",
		keptBy: "dispatch://INFRA-2551's R3, R5 and R7",
		lines: func(want map[string]string) []string {
			return []string{"Legion hook " + want["hook"] + " on " + want["issue"] + ": work went back from " + want["from"] + " to " + want["to"] + "."}
		},
		keys:   []string{"count", "counts"},
		values: func(want map[string]string) map[string]string { return map[string]string{"count": want["count"]} }},
	{kind: texts.MergeQueueRemoval, what: "that the event as the daemon got it names no reason for the removal, and that the merger reads the pull request and its removals on GitHub, read or unread",
		keptBy: "dispatch://INFRA-3686's R8 (a fact or a step that it has the text give stays as a field) and dispatch://INFRA-3274's R1",
		keys:   []string{"event_reason", "read_on"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"event_reason": texts.QueueEventReasonNone, "read_on": texts.QueueReadOnGitHub}
		}},
	{kind: texts.MergeForwardAsk, what: "that the head conflicts with its base, where the record holds no base too, and the branch the implementer pushes the merge to",
		keptBy: "dispatch://INFRA-3686's R8 (a fact or a step that it has the text give stays as a field) and dispatch://INFRA-4374's R0 and R1",
		keys:   []string{"head_conflicts_with_base", "push_to"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"head_conflicts_with_base": "true", "push_to": claim.IssueBranch(want["issue"])}
		}},
	{kind: texts.MergeForwardHold, variants: []string{"hold-reviewer"}, what: "that the reviewer shares the issue workspace and that the daemon starts its process again at the recorded new head before it tells it that head",
		keptBy: "dispatch://INFRA-3686's R8 and record/outbox.go:MergeForwardMessage.Message",
		keys:   []string{"workspace", "relaunch"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"workspace": texts.HoldWorkspaceShared, "relaunch": texts.HoldRelaunchAtNewHead}
		}},
	{kind: texts.MemoryKill, what: "where heavy work runs: where the deployment's instructions say, not in the pod, as an earlier release's note said after every cause",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field) and dispatch://INFRA-3557's W4",
		keys:   []string{"heavy_work_runs"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"heavy_work_runs": texts.MemoryKillHeavyWork}
		}},
	{kind: texts.ArchitectStalled, what: "the arm in the words the controller's skill quotes it by, word for word as an earlier release's reason began",
		keptBy: "skills/legion-controller/references/wakes.md, which names each arm by its words, and R8 of dispatch://INFRA-3686 (the architect's ruling)",
		keys:   []string{"reason"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"reason": record.ArchitectStallArm(want["arm"]).Words()}
		}},
	{kind: texts.RelaunchNote, what: "what a turn cut off lost: its tool calls in flight were never answered, and the subagents and background jobs of that turn are gone, " +
		"as an earlier release's note said of every turn cut off",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field) and dispatch://INFRA-714's R6",
		keys:   []string{"in_flight_tool_calls", "turn_background_work"},
		values: func(want map[string]string) map[string]string {
			if want["in_turn"] != "true" {
				return nil
			}
			return map[string]string{"in_flight_tool_calls": texts.ToolCallsNeverAnswered, "turn_background_work": texts.TurnBackgroundWorkGone}
		}},
	{kind: texts.CatchUp, variants: []string{"root"}, what: "what the turn the relaunch cut off lost, as a relaunch-note says it",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field) and dispatch://INFRA-714's R6",
		keys:   []string{"relaunch.in_flight_tool_calls", "relaunch.turn_background_work"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"relaunch.in_flight_tool_calls": texts.ToolCallsNeverAnswered, "relaunch.turn_background_work": texts.TurnBackgroundWorkGone}
		}},
	{kind: texts.RelaunchNote, variants: []string{"no-report"}, what: "that every subagent and background job of the process is gone, where no report speaks of its last turn " +
		"and it was in no turn, or the turn cut off names no work that stopped, as an earlier release's note said",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field), dispatch://INFRA-714's R6 and dispatch://INFRA-3276's R3",
		keys:   []string{"process_background_work"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"process_background_work": want["process_background_work"]}
		}},
	{kind: texts.CatchUp, variants: []string{"root"}, what: "that every subagent and background job of the relaunched process is gone, as a relaunch-note says it",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field), dispatch://INFRA-714's R6 and dispatch://INFRA-3276's R3",
		keys:   []string{"relaunch.process_background_work"},
		values: func(want map[string]string) map[string]string {
			if want["relaunch.process_background_work"] == "" {
				return nil
			}
			return map[string]string{"relaunch.process_background_work": want["relaunch.process_background_work"]}
		}},
	{kind: texts.RelaunchNote, variants: []string{"plain-death"}, what: "where large files belong on either disk eviction: under $TMPDIR, on the issue's volume",
		keptBy: "dispatch://INFRA-1117's R9",
		keys:   []string{"large_files"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"large_files": texts.LargeFilesUnderTmpdir}
		}},
	{kind: texts.CutTurnNote, variants: []string{"cut-turn-plain-death"}, what: "where large files belong on either disk eviction: under $TMPDIR, on the issue's volume",
		keptBy: "dispatch://INFRA-1117's R9",
		keys:   []string{"large_files"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"large_files": texts.LargeFilesUnderTmpdir}
		}},
	{kind: texts.OutOfMemoryNote, what: "the pointer to the part of the worker skill to read before heavy work runs again, as an earlier release's note gave it",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field) and dispatch://INFRA-1229's R2",
		keys:   []string{"read_before_heavy_work"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"read_before_heavy_work": texts.ToolsGuide}
		}},
	{kind: texts.PhaseAssignment, variants: []string{"review-rejected"}, what: "GitHub's id of the review whose body the task carries, the reference where a cut body is read whole",
		keptBy: "dispatch://INFRA-3686's R1 (a cut text carries the count of the rest and the item's reference)",
		keys:   []string{"review_id"},
		values: func(want map[string]string) map[string]string {
			return map[string]string{"review_id": want["review_id"]}
		}},
	{kind: texts.MergeForwardReview, what: "the review it asks for: approve the new head by its SHA with the Legion footer naming that head, or request changes",
		keptBy: "dispatch://INFRA-3686's R8 (a step that it has the text give stays as a field) and dispatch://INFRA-4374's R1",
		keys:   []string{"review_asked"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"review_asked": texts.MergeForwardReviewAsked}
		}},
	{kind: texts.WorkerDied, variants: []string{"working", "merge-forward-own"}, what: "that the failure of a role that does not work the issue's phase holds nothing, as an earlier release's notice said (; nothing is held)",
		keptBy: "dispatch://INFRA-3686's R8 (a fact that it has the text give stays as a field) and dispatch://INFRA-2009's R5",
		keys:   []string{"nothing_held"},
		values: func(map[string]string) map[string]string { return map[string]string{"nothing_held": "true"} }},
	{kind: texts.TreeStalled, what: "the step the controller takes first, read the tree, and what it decides among once it has read it: ask a role what it waits on, " +
		"or move the tree's root to backlog (an earlier release's notice named no move back, which no operation of the controller's makes)",
		keptBy: "dispatch://INFRA-3686's R8 (a step that it has the text give stays as a field) and dispatch://INFRA-2560's R5",
		keys:   []string{"first", "decide"},
		values: func(map[string]string) map[string]string {
			return map[string]string{"first": texts.TreeStalledFirst, "decide": strings.Join(texts.TreeStalledChoices(), ",")}
		}},
}

// goldenShapeKept is, for each shape of the root architect's start, the facts and the first act
// dispatch://INFRA-2614's R3 gives it, which the shape's sample states with the values the test
// derived from its inputs.
var goldenShapeKept = map[string][]string{
	texts.ShapeFreshTree:         {"shape", "holds_slot", "decompose", "first_act", "nothing_else_starts_it", "gated"},
	texts.ShapeCarriedPhase:      {"shape", "phase", "gate_carried", "daemon_starts_worker", "decompose", "first_act"},
	texts.ShapeGateStanding:      {"shape", "decompose", "first_act", "first_phase_waits_for", "gated", "gates[0].state", "gates[1].state"},
	texts.ShapeGateOpen:          {"shape", "decompose", "first_act", "first_phase_waits_for", "gated", "gates[0].state"},
	texts.ShapeEarlierGeneration: {"shape", "holds_slot", "decompose", "first_act", "first_phase_waits_for", "gated"},
}

func init() {
	for shape, keys := range goldenShapeKept {
		keys := keys
		var exempt []string
		for _, key := range keys {
			exempt = append(exempt, strings.SplitN(key, "[", 2)[0])
		}
		goldenKept = append(goldenKept, goldenKeptOf{kind: texts.ArchitectStart, variants: []string{shape},
			what:   "the facts and the first act of the " + shape + " shape",
			keptBy: "dispatch://INFRA-2614's R3",
			keys:   exempt,
			values: func(want map[string]string) map[string]string {
				values := map[string]string{}
				for _, key := range keys {
					if value, ok := want[key]; ok {
						values[key] = value
					}
				}
				return values
			}})
	}
}

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// newKinds adds the samples of the kinds an earlier release's texts joined the list as: the children-merged and
// resting-roots parts of a task, the notices of a parent's wait on its children, of a step's wait
// on an ancestor's approval, of an undelivered hook prompt, of a pod kept or taken, of a claim
// write the store refused and of the owner's acceptance (owner-step), and the role messages of a
// pod kept, a phase ended and a merge forward dropped or withdrawn. Each record is built by the
// daemon's own builder where it is exported to this package, and from its fields where the builder
// is another package's own.
func (b *goldenBuild) newKinds(r goldenRendering) {
	b.newTasks(r)
	b.newNotices(r)
	b.newRoleMessages(r)
	b.stepReturnKinds(r)
	b.neutralKinds(r)
	b.linkedTaskKinds(r)
	b.mergedKinds(r)
}

func (b *goldenBuild) newTasks(r goldenRendering) {
	issue := r.key(310)
	merged := []texts.MergedChild{{Child: r.key(311), PullRequest: texts.PullRequestRef(r.repo, 311+r.n)},
		{Child: r.key(312), PullRequest: texts.PullRequestRef(r.repo, 321+r.n)}}
	b.task(r, "merged", claim.RoleImplementer, issue,
		texts.ChildrenMergedRecord{TaskHead: texts.TaskHead{Kind: texts.ChildrenMerged, Issue: issue}, Merged: merged},
		goldenWant("issue", issue, "merged[0].child", merged[0].Child, "merged[0].pull_request", merged[0].PullRequest,
			"merged[1].child", merged[1].Child, "merged[1].pull_request", merged[1].PullRequest))
	resting := []texts.RestingRootStep{{Root: r.key(313), Step: "spec", Phase: phase.Implementing}, {Root: r.key(314), Step: "criteria", Phase: phase.Testing}}
	b.task(r, "resting", claim.RoleArchitect, issue,
		texts.RestingRootsRecord{TaskHead: texts.TaskHead{Kind: texts.RestingRoots, Issue: issue}, Resting: resting},
		goldenWant("issue", issue, "resting[0].root", resting[0].Root, "resting[0].step", resting[0].Step, "resting[0].phase", resting[0].Phase,
			"resting[1].root", resting[1].Root, "resting[1].step", resting[1].Step, "resting[1].phase", resting[1].Phase))
}

func (b *goldenBuild) newNotices(r goldenRendering) {
	arch := claim.RoleArchitect
	parent, ancestor, root := r.key(320), r.key(321), r.key(322)
	at := r.at(70)
	children := []texts.OpenChildFacts{{Key: r.key(323), Status: "todo", Cycle: parent}, {Key: r.key(324), Status: "backlog", Released: true}}

	// awaiting-children: the wait, with what the phase-finished notice it replaces carried (the
	// summary cut with the rest counted beside the handoff's reference, as workflow.NoticeFor cuts it
	// only where the completion names a handoff record), and the return into a phase of the
	// architect's own.
	worker := r.words("awaiting/summary", 1500)
	summary, rest := texts.Bound(worker, texts.Summary)
	b.notice(r, "wait", arch, texts.AwaitingChildrenRecord{NoticeHead: texts.NoticeHead{Kind: texts.AwaitingChildren, Issue: parent},
		Phase: phase.Testing, HeldStart: phase.Reviewing, HeldFor: "the tester completed testing", ReturnsTo: phase.Implementing,
		Children: children, Summary: summary, Verdict: "pass", HandoffPhase: "test", HandoffVersion: 1 + r.n, EndChildRule: record.EndChildRule,
		Words: map[string]texts.WordsMeta{"summary": {By: string(claim.RoleTester), At: r.at(68), Rest: rest}}},
		goldenWant("issue", parent, "phase", phase.Testing, "held_start", phase.Reviewing, "held_for", "the tester completed testing",
			"returns_to", phase.Implementing, "children[0].key", children[0].Key, "children[0].status", "todo", "children[0].cycle", parent,
			"children[1].key", children[1].Key, "children[1].released", true, "summary", summary, "summary@whole", worker, "words.summary.by", string(claim.RoleTester),
			"words.summary.at", r.at(68), "verdict", "pass", "handoff_phase", "test", "handoff_version", 1+r.n))
	movedBack := r.words("awaiting/moved", 20)
	b.notice(r, "moved", arch, texts.AwaitingChildrenRecord{NoticeHead: texts.NoticeHead{Kind: texts.AwaitingChildren, Issue: parent},
		Phase: phase.Testing, HeldStart: phase.Implementing, HeldFor: "moved back to implementing by the tester", HeldWords: movedBack,
		Children: children,
		Words:    map[string]texts.WordsMeta{"held_words": {By: string(claim.RoleTester), At: r.at(69)}}},
		goldenWant("issue", parent, "phase", phase.Testing, "held_start", phase.Implementing, "held_for", "moved back to implementing by the tester",
			"held_words", movedBack, "words.held_words.by", string(claim.RoleTester), "words.held_words.at", r.at(69)))
	b.notice(r, "return", arch, texts.AwaitingChildrenRecord{NoticeHead: texts.NoticeHead{Kind: texts.AwaitingChildren, Issue: parent},
		Phase: phase.AwaitingChildren, To: phase.Accepting, HeldStart: phase.Accepting, Why: texts.ReturnMerged},
		goldenWant("issue", parent, "phase", phase.AwaitingChildren, "to", phase.Accepting, "held_start", phase.Accepting, "why", texts.ReturnMerged))

	// awaiting-children of a parent with 30 open children, built by the daemon's own builder
	// (workflow.AwaitingChildrenNotice): the 25th is blocked by an issue above it on its own
	// parent chain, and the notice it replaces is a tester's completion with a handoff record and
	// a summary of 3,000 characters, which the notice carries cut to 1,000 with the rest counted
	// beside the handoff's reference. The same notice over a completion that names no handoff
	// record carries its summary of 1,500 characters whole, with no rest and no handoff.
	open := goldenThirtyOpen(r)
	handoff := record.PhaseRow{Issue: parent, Role: claim.RoleTester, HandoffRecord: r.id("awaiting/handoff"), HandoffVersion: 2 + r.n,
		HandoffCommit: r.sha("awaiting/commit"), Verdict: "pass", Summary: r.words("awaiting/long", 3000), CompletedAt: r.at(68)}
	cut, restOfLong := texts.Bound(handoff.Summary, texts.Summary)
	b.notice(r, "thirty-open", arch, workflow.AwaitingChildrenNotice(parent, phase.Testing, phase.Reviewing, "the tester completed testing", open,
		b.replaced(r, parent, handoff), workflow.Walk{}),
		goldenWant("issue", parent, "phase", phase.Testing, "held_start", phase.Reviewing, "children[24].key", open[24].Key, "children[24].status", open[24].Status,
			"children[24].cycle", ancestor, "summary", cut, "summary@whole", handoff.Summary, "words.summary.rest", restOfLong, "verdict", "pass",
			"handoff_phase", "test", "handoff_version", handoff.HandoffVersion, "handoff_commit", handoff.HandoffCommit))
	whole := record.PhaseRow{Issue: parent, Role: claim.RoleTester, Verdict: "pass", Summary: r.words("awaiting/whole", 1500), CompletedAt: r.at(67)}
	b.notice(r, "whole-summary", arch, workflow.AwaitingChildrenNotice(parent, phase.Testing, phase.Reviewing, "the tester completed testing", open[:2],
		b.replaced(r, parent, whole), workflow.Walk{}),
		goldenWant("issue", parent, "held_start", phase.Reviewing, "summary", whole.Summary, "verdict", "pass"))

	// awaiting-children of a review that asked for changes, built by the daemon's own builder
	// (workflow.ChildrenHoldNotice) as the transition's guard holds the implementing it starts: a
	// person's body of 4,500 characters goes in held_words cut to texts.OneAct with the rest counted, beside
	// the reference of the review it is read whole in.
	reviewing := record.Issue{Key: parent, Tree: root, Phase: phase.Reviewing}
	decision := record.ReviewDecision{State: "changes_requested", Body: r.words("awaiting/review", 4500), Head: r.sha("awaiting/reviewed"),
		Author: "a-person-" + r.words("awaiting/person", 5), Person: true, SubmittedAt: r.at(66), ID: 3200000000 + int64(r.n)}
	reviewed := &record.PullRequest{Repo: r.repo, Number: 330 + r.n}
	heldReview, restOfReview := texts.Bound(decision.Body, texts.OneAct)
	b.notice(r, "review-cut", arch, workflow.ChildrenHoldNotice(reviewing, workflow.TriggerReviewRejected, phase.Implementing, claim.RoleReviewer,
		record.PhaseRow{Issue: parent, Role: claim.RoleReviewer, Decision: &decision}, reviewed, "", open[:1], r.at(67), workflow.Walk{}),
		goldenWant("issue", parent, "phase", phase.Reviewing, "held_start", phase.Implementing, "held_for", "a review asked for changes",
			"held_words", heldReview, "held_words@whole", decision.Body, "words.held_words.by", decision.Author,
			"words.held_words.at", r.at(66), "words.held_words.rest", restOfReview,
			"pull_request", texts.PullRequestRef(r.repo, reviewed.Number), "review_id", decision.ID))

	// basis-ended: a person's changes request that ended the wait, with a reason past texts.OneAct,
	// and a request closed with the ancestor accepted. The changes request is told to the
	// ancestor's architect too, as resting-root's news of the end; both are built by the daemon's
	// own builder (workflow.ChangesRequestEndedNotices), which cuts the reason.
	ref := "dispatch://" + ancestor + "/spec"
	asked := 3 + r.n
	long := r.words("basis/reason", 4500)
	waits := record.DesignGate{Issue: root, Step: record.DesignStepSpec,
		Basis: &record.GateBasis{Issue: ancestor, ArtifactID: "artifact-" + r.id("basis/pending"), Version: asked, Pending: &record.PendingBasis{Ask: r.id("basis/ask")}}}
	asker := dispatch.Actor{Kind: "user", ID: r.words("basis/person", 4)}
	basisEnded, restingEnded := workflow.ChangesRequestEndedNotices(root, waits,
		dispatch.Approval{State: "changes_requested", LatestVersion: asked, Version: &asked, Reason: &long, At: at, By: asker})
	reason, _ := texts.Bound(long, texts.OneAct)
	b.notice(r, "changes", arch, basisEnded,
		goldenWant("issue", root, "version", asked, "ancestor", ancestor, "ended_by", texts.EndedByChangesRequested, "reason", reason, "reason@whole", long,
			"words.reason.by", asker.Name(), "words.reason.at", at))
	b.notice(r, "closed", arch, texts.BasisEndedRecord{NoticeHead: texts.NoticeHead{Kind: texts.BasisEnded, Issue: root},
		GateDecision: texts.GateDecision{Version: 3 + r.n, Actor: "user:" + r.words("basis/closer", 4), Ref: ref}, Ancestor: ancestor, Ask: r.id("basis/ask"),
		BasisEnd: texts.BasisEnd{EndedBy: texts.EndedByAncestorAccepted, RequestState: "resolved", AcceptedBy: texts.AcceptedByDispatch, AncestorStatus: record.DoneStatus}},
		goldenWant("issue", root, "ancestor", ancestor, "ended_by", texts.EndedByAncestorAccepted, "request_state", "resolved",
			"accepted_by", texts.AcceptedByDispatch, "ancestor_status", record.DoneStatus))

	// basis-changes-requested, with a reason past texts.OneAct: to the root's architect, and to the
	// ancestor's with the requirements the root serves, built by the daemon's own builder
	// (workflow.BasisChangesNotice) as tellBasisChanges queues both.
	changes := r.words("basis/changes", 4500)
	reviewer := dispatch.Actor{Kind: "user", ID: r.words("basis/reviewer", 4)}
	stands := record.DesignGate{Issue: root, Step: record.DesignStepSpec,
		Basis: &record.GateBasis{Issue: ancestor, ArtifactID: "artifact-" + r.id("basis/artifact"), Version: 5 + r.n,
			Serves: []string{"R" + r.words("basis/serves-a", 1), "R" + r.words("basis/serves-b", 1)}}}
	review := workflow.BasisChangesNotice(root, stands, intake.BasisReview{Mark: record.EventMark{Seq: int64(30 + r.n), At: at}, Actor: reviewer, Reason: changes})
	cutChanges, _ := texts.Bound(changes, texts.OneAct)
	b.notice(r, "root", arch, review, goldenWant("issue", root, "version", 5+r.n, "actor", reviewer.Name(), "ancestor", ancestor, "resting_root", root,
		"reason", cutChanges, "reason@whole", changes, "words.reason.by", reviewer.Name(), "words.reason.at", at))
	review.Issue, review.Serves = ancestor, stands.Basis.Serves
	b.notice(r, "ancestor", arch, review, goldenWant("issue", ancestor, "resting_root", root, "serves", review.Serves, "reason@whole", changes))

	// resting-root: a step that rests on the approval, one that waits on it, a wait that ended, the
	// end of that wait by a person's changes request (basis-ended's, above), and a root that left
	// the workflow.
	rests := texts.RestingRootRecord{NoticeHead: texts.NoticeHead{Kind: texts.RestingRoot, Issue: ancestor}, Change: texts.RestingOpened, RestingRoot: root,
		Steps: []string{"spec"}, GateDecision: texts.GateDecision{Version: 2 + r.n, Ref: ref}, Serves: []string{"R" + r.words("resting/serves", 1)}}
	b.notice(r, "opened", arch, rests, goldenWant("issue", ancestor, "change", texts.RestingOpened, "resting_root", root, "steps", []string{"spec"},
		"version", 2+r.n, "serves", rests.Serves))
	pending := rests
	pending.Change, pending.Ask = texts.RestingPending, r.id("resting/ask")
	b.notice(r, "pending", arch, pending, goldenWant("issue", ancestor, "change", texts.RestingPending, "ask", pending.Ask))
	ended := rests
	ended.Change, ended.Ask = texts.RestingEnded, r.id("resting/ask")
	ended.Actor, ended.BasisEnd = "user:"+r.words("resting/actor", 3), texts.BasisEnd{EndedBy: texts.EndedByNewerVersion, NewerVersion: 4 + r.n}
	b.notice(r, "ended", arch, ended, goldenWant("issue", ancestor, "change", texts.RestingEnded, "ended_by", texts.EndedByNewerVersion,
		"newer_version", 4+r.n, "actor", ended.Actor))
	b.notice(r, "changes", arch, restingEnded, goldenWant("issue", ancestor, "change", texts.RestingEnded, "ended_by", texts.EndedByChangesRequested,
		"actor", asker.Name(), "resting_root", root, "reason", reason, "reason@whole", long, "words.reason.by", asker.Name(), "words.reason.at", at))
	left := texts.RestingRootRecord{NoticeHead: texts.NoticeHead{Kind: texts.RestingRoot, Issue: ancestor}, Change: texts.RestingLeft, RestingRoot: root,
		Steps: []string{"spec", "criteria"}, GateDecision: texts.GateDecision{Ref: ref}, Status: "backlog"}
	b.notice(r, "left", arch, left, goldenWant("issue", ancestor, "change", texts.RestingLeft, "steps", []string{"spec", "criteria"}, "status", "backlog"))

	// hook-prompt-undelivered: the role's claim ended, and the hour passed.
	prompt := record.HookPrompt{Hook: "hook-" + r.words("hook/name", 1), Role: claim.RoleImplementer}
	posts := r.at(120)
	b.notice(r, "claim-ended", arch, hookPromptUndeliveredNotice(parent, prompt, &keptRoleMessageUndelivered{end: texts.UndeliveredClaimEnded, claimState: "failed"}, posts),
		goldenWant("issue", parent, "hook", prompt.Hook, "role", claim.RoleImplementer, "why", texts.UndeliveredClaimEnded, "claim_state", "failed", "message_posts", posts))
	since := r.at(10)
	b.notice(r, "hour-passed", arch, hookPromptUndeliveredNotice(parent, prompt, &keptRoleMessageUndelivered{end: texts.UndeliveredHourPassed, since: since}, posts),
		goldenWant("issue", parent, "why", texts.UndeliveredHourPassed, "since", since, "message_posts", posts))

	// workspace-kept: the launcher's read, and an update round's keep with its drift.
	claims := store.ClaimStates{{Role: claim.RoleArchitect, State: supervise.StateRetired}, {Role: claim.RoleImplementer, State: supervise.StateFailed}}
	commits := []string{r.sha("kept/commit-a"), r.sha("kept/commit-b")}
	head := r.sha("kept/head")
	found := runtime.WorkspaceWork{Head: head, Changed: true, Commits: commits, Count: len(commits) + r.n}
	kept := keptNotice(parent, "pod-"+r.id("kept/pod"), claims, found, nil)
	b.notice(r, "launcher", arch, kept, goldenWant("issue", parent, "keep", texts.KeepLauncher, "pod", kept.Pod, "changed", true, "head", head,
		"commits", len(commits)+r.n, "commit_ids", commits, "more_commit_ids", r.n, "claims[0].role", claim.RoleArchitect, "claims[0].state", "retired",
		"claims[1].role", claim.RoleImplementer, "claims[1].state", "failed"))
	drift := r.words("kept/drift", 12)
	round := roundKeptNotice(parent, kept.Pod, drift, claims, found, nil)
	b.notice(r, "round", arch, round, goldenWant("issue", parent, "keep", texts.KeepRound, "drift", round.Drift))

	// workspace-taken: an update round's replacement of a pod that broke, with a kept volume the
	// issue's record moved off the pod's repository, and a launch's own.
	taken := workspaceTakenNotice(parent, "round-"+r.id("taken/round"), "pod-"+r.id("taken/pod"), runtime.BreakingDrift+r.words("taken/drift", 8),
		nil, recordedRead{work: runtime.WorkspaceWork{Head: head, Changed: true, Commits: commits, Count: len(commits)}}, true, repositoryMove{})
	taken.NotAnswered = []texts.ClaimState{{Role: claim.RolePlanner, State: "suspended"}}
	b.notice(r, "round", arch, taken, goldenWant("issue", parent, "taken_by", texts.TakenByRound, "round", taken.Round, "pod", taken.Pod, "drift", taken.Drift,
		"breaks_pod", true, "volume_kept", true, "not_answered[0].role", claim.RolePlanner, "not_answered[0].state", "suspended", "changed", true,
		"head", head, "commits", len(commits), "commit_ids", commits))
	confirmation := &heldConfirmation{ID: int64(700 + r.n), ConfirmedBy: "user:" + r.words("taken/person", 7),
		Source: "dispatch://" + parent + "/ask/" + r.id("taken/confirmation"), ConfirmedAt: r.at(72)}
	confirmed := workspaceTakenNotice(parent, taken.Round, taken.Pod, taken.Drift, nil,
		recordedRead{confirmed: confirmation}, false, repositoryMove{})
	b.notice(r, "confirmed", arch, confirmed, goldenWant("issue", parent, "taken_by", texts.TakenByRound, "round", taken.Round, "pod", taken.Pod,
		"confirmed.id", confirmation.ID, "confirmed.confirmed_by", confirmation.ConfirmedBy,
		"confirmed.source", confirmation.Source, "confirmed.at", confirmation.ConfirmedAt))
	moved := taken
	moved.Repo, moved.MovedTo, moved.OldWorkspace = r.repo, "moved-"+r.words("taken/moved", 1)+"/repo", "/legion/workspaces/"+r.repo+"/"+parent
	b.notice(r, "round-moved", arch, moved, goldenWant("issue", parent, "repo", r.repo, "moved_to", moved.MovedTo, "old_workspace", moved.OldWorkspace))
	launch := launchTakenNotice(runtime.TakenPod{Claim: r.token(b.t, parent, claim.RoleReviewer), Issue: parent, PodUID: taken.Pod, Repository: r.repo,
		Why: "the stream moved " + r.words("taken/why", 5), Act: runtime.VolumeAct("sandbox-" + r.id("taken/sandbox")), WithPod: true,
		Err: errors.New(r.words("taken/read-error", 20))})
	b.notice(r, "launch", arch, launch, goldenWant("issue", parent, "taken_by", texts.TakenByLaunch, "agent", string(claim.RoleReviewer), "why", launch.Why,
		"sandbox", launch.Sandbox, "with_pod", true, "read_error", launch.ReadError, "repo", r.repo))

	// claim-write-refused: the server's refusal of a phase worker's claim write, and the store's own
	// refusal of a tree architect's, told to the controller alone.
	refusedAt := uint64(2 + r.n)
	server := workflow.ClaimWriteRefusedNotice(parent, intake.ClaimWriteRefused{Issue: parent, Role: claim.RoleImplementer, Tree: ancestor,
		Store: "PutClaim", Stored: supervise.StateWorking, Refused: supervise.StateSuspended, Generation: refusedAt, SQLState: "23514", Constraint: "claims_state_check"})
	b.notice(r, "server", arch, server, goldenWant("issue", parent, "role", claim.RoleImplementer, "generation", refusedAt, "store_call", "PutClaim",
		"stored_state", string(supervise.StateWorking), "refused_state", string(supervise.StateSuspended), "sqlstate", "23514", "constraint", "claims_state_check"))
	itself := workflow.ClaimWriteRefusedNotice(parent, intake.ClaimWriteRefused{Issue: parent, Role: claim.RoleArchitect, Tree: parent,
		Store: "RetireDelivery", Stored: supervise.StateIdle, Refused: supervise.StateRetired, Generation: refusedAt, Constraint: supervise.RuleOtherDelivery})
	b.notice(r, "store", claim.RoleController, itself, goldenWant("issue", parent, "role", claim.RoleArchitect, "generation", refusedAt, "store_call", "RetireDelivery",
		"stored_state", string(supervise.StateIdle), "refused_state", string(supervise.StateRetired), "constraint", supervise.RuleOtherDelivery))

	// owner-step: the owner's acceptance, told as the phase assignment of its step where the step
	// starts and as the phase resume where the daemon tells it again, each in the reason block by the
	// daemon, with the run it tells.
	run := &texts.OwnerStepRun{Task: "task-" + r.id("owner/task"), Kind: "step", Place: 4 + r.n, Starts: int64(1 + r.n)}
	acceptance := claim.Role("acceptance")
	title := r.words("owner/title", 6)
	standing := texts.Standing{Branch: claim.IssueBranch(parent)}
	assigned, err := texts.Render(texts.PhaseAssignmentRecord{TaskHead: texts.TaskHead{Kind: texts.PhaseAssignment, Issue: parent}, Title: title,
		Phase: phase.Accepting, Standing: standing, HandoffPhase: []string{"review", "test"}[r.n-1], HandoffVersion: 2 + r.n, HandoffCommit: r.sha("owner/commit"),
		PullRequest: texts.PullRequestRef(r.repo, 500+r.n)})
	if err != nil {
		b.t.Fatalf("render the phase assignment an owner-step carries: %v", err)
	}
	resumed, err := texts.Render(texts.PhaseResumeRecord{TaskHead: texts.TaskHead{Kind: texts.PhaseResume, Issue: parent}, Title: title,
		Phase: phase.Accepting, Standing: standing})
	if err != nil {
		b.t.Fatalf("render the phase resume an owner-step carries: %v", err)
	}
	step := texts.OwnerStepRecord{NoticeHead: texts.NoticeHead{Kind: texts.OwnerStep, Issue: parent}, Role: acceptance, Phase: phase.Accepting,
		Reason: assigned, OwnerStep: run, Words: map[string]texts.WordsMeta{"reason": {By: texts.ByDaemon, At: at}}}
	stepWant := func(task string) map[string]string {
		return goldenWant("issue", parent, "role", acceptance, "phase", phase.Accepting, "reason", task, "words.reason.by", texts.ByDaemon,
			"words.reason.at", at, "ownerStep.task", run.Task, "ownerStep.kind", run.Kind, "ownerStep.place", run.Place, "ownerStep.starts", run.Starts)
	}
	b.notice(r, "start", arch, step, stepWant(assigned))
	step.Reason = resumed
	b.notice(r, "again", arch, step, stepWant(resumed))
}

func (b *goldenBuild) newRoleMessages(r goldenRendering) {
	issue := r.key(330)
	// pod-kept: a round's keep.
	work := runtime.WorkspaceWork{Head: r.sha("podkept/head"), Changed: true, Commits: []string{r.sha("podkept/commit")}, Count: 1}
	drift := r.words("podkept/drift", 10)
	pod := "pod-" + r.id("podkept/pod")
	b.roleMessage(r, "round", claim.RoleImplementer, issue, podKeptRecord(issue, pod, drift, work), texts.UrgencyOf(texts.PodKept, claim.RoleImplementer, texts.Variant{}),
		goldenWant("issue", issue, "pod", pod, "drift", drift, "changed", true, "head", work.Head, "commits", 1, "commit_ids", work.Commits))

	// phase-ended: the plain form, and under a merge forward the move dropped.
	held := r.words("ended/held", 25)
	b.roleMessage(r, "plain", claim.RoleTester, issue, record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: held}.Record(issue),
		texts.UrgencyOf(texts.PhaseEnded, claim.RoleTester, texts.Variant{}),
		goldenWant("issue", issue, "phase", phase.Testing, "to", phase.AwaitingChildren, "held_reason", held))
	dropped := record.DroppedMergeForward{Head: r.sha("ended/head"), Base: "main-" + r.words("ended/base", 3), Role: claim.RoleImplementer}
	b.roleMessage(r, "dropped", claim.RoleTester, issue,
		record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: held, MergeForward: &dropped}.Record(issue),
		texts.UrgencyOf(texts.PhaseEnded, claim.RoleTester, texts.Variant{}),
		goldenWant("issue", issue, "held_reason", held, "merge_forward_head", dropped.Head, "merge_forward_base", dropped.Base, "merge_forward_asked", claim.RoleImplementer))

	// phase-ended of a parent with 30 open children (the awaiting-children notice's, above), as
	// workflow's awaitChildren queues it: the cause alone as the held reason, the project of the
	// parent and every open child with its status, in the order the hold names them. The record
	// names the first 20, counts the other 10 and gives the command that lists them all.
	parent, thirty := r.key(320), goldenThirtyOpen(r)
	cause := r.words("ended/cause", 50)
	children := make([]texts.NotDoneIssue, len(thirty))
	for i, child := range thirty {
		children[i] = texts.NotDoneIssue{Key: child.Key, Status: child.Status}
	}
	b.roleMessage(r, "thirty-open", claim.RoleTester, parent,
		record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: cause, Project: r.prefix, Children: children}.Record(parent),
		texts.UrgencyOf(texts.PhaseEnded, claim.RoleTester, texts.Variant{}),
		goldenWant("issue", parent, "phase", phase.Testing, "to", phase.AwaitingChildren, "held_reason", cause, "children[0].key", thirty[0].Key,
			"children[0].status", thirty[0].Status, "children[19].key", thirty[19].Key, "children[19].status", thirty[19].Status, "more_children", 10,
			"list_children", "dispatch issues --project "+r.prefix+" --parent "+parent+" --all"))

	// merge-forward-dropped: to the implementer, and to the merger.
	b.roleMessage(r, "implementer", claim.RoleImplementer, issue, dropped.Record(issue), texts.UrgencyOf(texts.MergeForwardDropped, claim.RoleImplementer, texts.Variant{}),
		goldenWant("issue", issue, "phase", phase.AwaitingChildren, "head", dropped.Head, "conflicts_with", dropped.Base))
	asked := record.DroppedMergeForward{Head: dropped.Head, Base: dropped.Base, Role: claim.RoleMerger}
	b.roleMessage(r, "merger", claim.RoleMerger, issue, asked.Record(issue), texts.UrgencyOf(texts.MergeForwardDropped, claim.RoleMerger, texts.Variant{}),
		goldenWant("issue", issue, "head", asked.Head))

	// merge-forward-withdrawn.
	withdrawn := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardWithdrawn, Head: r.sha("withdrawn/head"),
		Base: "main-" + r.words("withdrawn/base", 3), Phase: phase.Implementing, PullRequest: 900 + r.n}
	b.roleMessage(r, "withdrawn", claim.RoleImplementer, issue, withdrawn.Record(issue, record.PullRequest{Repo: r.repo}),
		texts.UrgencyOf(texts.MergeForwardWithdrawn, claim.RoleImplementer, texts.Variant{}),
		goldenWant("issue", issue, "pull_request", texts.PullRequestRef(r.repo, withdrawn.PullRequest), "head", withdrawn.Head, "conflicts_with", withdrawn.Base,
			"phase", phase.Implementing))
}

// goldenThirtyOpen is the 30 open Dispatch children of a parent, in a fixed order (the order of
// their keys, as the hold names them), each with a Dispatch status and whether the daemon released
// it: the 25th is blocked by an issue above it on its own parent chain, the ancestor the rendering's
// notices name (r.key(321)).
func goldenThirtyOpen(r goldenRendering) []record.OpenChild {
	statuses := []string{"todo", "in_progress", "testing", "needs_review", "backlog"}
	open := make([]record.OpenChild, 30)
	for i := range open {
		open[i] = record.OpenChild{Key: r.key(400 + i), Status: statuses[(i+r.n)%len(statuses)], Released: i%6 != 5}
	}
	open[24].Cycle = r.key(321)
	return open
}

// replaced is the phase-finished notice a completion of the tester that wrote handoff on parent
// tells the architect (workflow.NoticeFor), which a move into awaiting_children replaces.
func (b *goldenBuild) replaced(r goldenRendering, parent string, handoff record.PhaseRow) texts.PhaseFinishedRecord {
	b.t.Helper()
	finished, ok := workflow.NoticeFor(parent, workflow.TriggerTesterPassed, phase.Testing, phase.Reviewing, handoff, "", handoff.Role, r.at(60)).(texts.PhaseFinishedRecord)
	if !ok {
		b.t.Fatalf("the notice of a tester's pass on %s is no phase-finished record", parent)
	}
	return finished
}

func (b *goldenBuild) mergedKinds(r goldenRendering) {
	issue := record.Issue{Key: r.key(340), Phase: phase.Reviewing}
	pod, round, drift := "pod-"+r.id("no-reader/pod"), "round-"+r.id("no-reader/round"), r.words("no-reader/drift", 45)
	for _, c := range []struct {
		variant string
		refused bool
		kept    store.DeclinedWork
	}{
		{variant: "kept-work", refused: true, kept: store.DeclinedWork{Head: r.sha("no-reader/kept"), Commits: 2 + r.n, Changed: true}},
		{variant: "shim-refused", refused: true},
		{variant: "unasked"},
	} {
		read := &runtime.NoWorkspaceReaderError{PodUID: pod, ShimRefused: c.refused,
			Evidence: []string{r.words("no-reader/"+c.variant+"/first", 70), r.words("no-reader/"+c.variant+"/second", 90)}}
		decline, err := noReaderDecline(issue.Key, claim.RoleImplementer, store.PodReleaseUpdateRound, r.at(80), read, c.kept,
			noReaderRound{id: round, drift: drift, postPause: true, waiting: []claim.Role{claim.RoleTester}})
		if err != nil {
			b.t.Fatal(err)
		}
		var notice record.Notice
		if err := json.Unmarshal(decline.NoReader.Architect.Payload, &notice); err != nil {
			b.t.Fatal(err)
		}
		want := goldenWant("issue", issue.Key, "pod", pod, "operation", string(store.PodReleaseUpdateRound), "evidence#", 2,
			"case", c.variant, "round", round, "drift", drift, "post_pause", true, "waiting_roles", []string{string(claim.RoleTester)})
		want["evidence[0]"], want["evidence[1]"] = strconv.Quote(read.Evidence[0]), strconv.Quote(read.Evidence[1])
		if c.refused {
			want["shim_refused"] = "true"
		}
		if c.kept.Holds() {
			want["kept_head"], want["kept_commits"], want["kept_changed"] = c.kept.Head, fmt.Sprint(c.kept.Commits), "true"
		}
		b.queuedNotice(r, c.variant, claim.RoleArchitect, notice, want)
		b.queuedNotice(r, c.variant+"-controller", claim.RoleController, notice, want)
	}

	waiters := []podWaiter{
		{role: claim.Role("prober-" + r.words("pod-wait/role", 5)), slot: "implementer-2", branch: claim.TaskBranch(issue.Key, "task-"+r.words("pod-wait/task", 5)),
			lack: startLack{PodLack: runtime.PodLack{Slot: true, Role: true}, Branch: true}, unasked: true},
		{role: claim.RoleTester, slot: claim.Agent(claim.RoleTester), lack: startLack{PodLack: runtime.PodLack{Role: true}}},
	}
	for _, holds := range []string{texts.PodHeldPause, texts.PodHeldLimits, texts.PodHeldWorkspaceNoReader} {
		notice := texts.PodWaitHeldRecord{NoticeHead: texts.NoticeHead{Kind: texts.PodWaitHeld, Issue: issue.Key}, Pod: pod,
			WaitingRoles: waiterRoles(waiters), Waiting: podWaiterFacts(waiters), Holds: holds, RoundOpens: new(holds != texts.PodHeldWorkspaceNoReader)}
		want := goldenWant("issue", issue.Key, "pod", pod, "waiting_roles", []string{string(waiters[0].role), string(claim.RoleTester)},
			"holds", holds, "round_opens", holds != texts.PodHeldWorkspaceNoReader, "pod_waiting#", 2, "pod_waiting[0].role", waiters[0].role,
			"pod_waiting[0].slot", string(waiters[0].slot), "pod_waiting[0].branch", waiters[0].branch, "pod_waiting[0].lacks_slot", true,
			"pod_waiting[0].lacks_role", true, "pod_waiting[0].lacks_branch", true, "pod_waiting[0].plan_role", true)
		switch holds {
		case texts.PodHeldPause:
			notice.Pause = int64(600 + r.n)
			want["pause_id"] = fmt.Sprint(notice.Pause)
		case texts.PodHeldLimits:
			notice.Limit, notice.LimitValue = "pod_update_max_open_rounds", new(2+r.n)
			want["limit"], want["limit_value"] = notice.Limit, fmt.Sprint(*notice.LimitValue)
		}
		b.notice(r, holds, claim.RoleController, notice, want)
	}

	for _, variant := range []string{"short", "bounded"} {
		whole := r.words("escalation/"+variant, 90)
		if variant == "bounded" {
			whole = r.words("escalation/"+variant, 4500)
		}
		reason := texts.Carry(whole, texts.OneAct, false)
		by, at := "ses-"+r.id("escalation/session"), r.at(81)
		notice := texts.ArchitectEscalationRecord{NoticeHead: texts.NoticeHead{Kind: texts.ArchitectEscalation, Issue: issue.Key},
			Role: claim.RoleArchitect, Reason: reason.Text, Words: map[string]texts.WordsMeta{"reason": {By: by, At: at, Rest: reason.Rest}}}
		want := goldenWant("issue", issue.Key, "role", claim.RoleArchitect, "reason", reason.Text,
			"reason@whole", whole, "words.reason.by", by, "words.reason.at", at)
		if reason.Rest != 0 {
			want["words.reason.rest"] = fmt.Sprint(reason.Rest)
		}
		b.notice(r, variant, claim.RoleController, notice, want)
	}
	for _, stop := range []string{"evidence-unwritten", "exit-count-unreadable", "exit-count-unwritable", "exit-cap"} {
		notice := texts.StallStoppedRecord{NoticeHead: texts.NoticeHead{Kind: texts.StallStopped, Issue: issue.Key},
			Role: claim.RoleArchitect, CallTool: "tool-" + r.words("stall/"+stop+"/tool", 5), CallID: "call-" + r.id("stall/"+stop+"/call"), Stop: stop}
		want := goldenWant("issue", issue.Key, "role", claim.RoleArchitect, "call_tool", notice.CallTool, "call_id", notice.CallID, "stop", stop)
		if stop == "exit-cap" {
			notice.Exits = 3 + r.n
			want["exits"] = fmt.Sprint(notice.Exits)
		}
		b.notice(r, stop, claim.RoleController, notice, want)
	}

	for _, retro := range []bool{false, true} {
		variant := "normal"
		by, at := "user:"+r.words("closed/by", 8), r.at(82)
		notice := workflow.ClosedTurnNotice(issue.Key, "cancelled", by, at, retro)
		want := goldenWant("issue", issue.Key, "status", "cancelled", "by", by, "at", at)
		if retro {
			variant, want["retro_follows"] = "retro", "true"
		}
		b.roleMessage(r, variant, claim.RoleImplementer, issue.Key, notice, texts.UrgencyOf(texts.ClosedTurn, claim.RoleImplementer, texts.Variant{}), want)
	}
	closed := record.PullRequest{Issue: issue.Key, Repo: r.repo, Number: 350 + r.n}
	open := []string{texts.PullRequestRef(r.repo, 360+r.n), texts.PullRequestRef(r.repo, 370+r.n)}
	b.notice(r, "others-open", claim.RoleArchitect, workflow.PRClosedOthersOpenNotice(issue, closed, open),
		goldenWant("issue", issue.Key, "pull_request", texts.PullRequestRef(r.repo, closed.Number), "phase", issue.Phase, "open", open))
	link := record.PullRequestLink{Issue: issue.Key, Repo: r.repo, Number: 380 + r.n}
	for _, refusal := range []record.LinkRefusal{record.LinkRefusedFork, record.LinkRefusedOtherIssue, record.LinkRefusedUnserved, record.LinkRefusedUnreadable} {
		detail := r.words("link/"+string(refusal), 55)
		if refusal == record.LinkRefusedOtherIssue {
			detail = r.key(341)
		}
		want := goldenWant("issue", issue.Key, "pull_request", texts.PullRequestRef(link.Repo, link.Number), "refusal", string(refusal))
		switch refusal {
		case record.LinkRefusedFork:
			want["fork"] = detail
		case record.LinkRefusedOtherIssue:
			want["other_issue"] = "dispatch://" + detail
		default:
			want["detail"], want["words.detail.by"], want["words.detail.at"] = detail, texts.ByDaemon, r.at(83).Format(time.RFC3339Nano)
		}
		b.notice(r, string(refusal), claim.RoleArchitect, workflow.PRLinkRefusedNotice(issue.Key, link, refusal, detail, r.at(83)), want)
	}
	holds := []texts.PRHold{{PullRequest: texts.PullRequestRef(r.repo, 390+r.n), Hold: "open"},
		{PullRequest: texts.PullRequestRef(r.repo, 395+r.n), Hold: "unread"}}
	b.notice(r, "aggregate-holds", claim.RoleArchitect, workflow.PRHoldsCloseSetNotice(issue.Key, holds),
		goldenWant("issue", issue.Key, "pull_request_holds#", 2, "pull_request_holds[0].pull_request", holds[0].PullRequest,
			"pull_request_holds[0].hold", "open", "pull_request_holds[1].pull_request", holds[1].PullRequest, "pull_request_holds[1].hold", "unread"))
	linked := workflow.PRMergedNotice(issue.Key, closed, issue.Phase)
	linked.NoTaskMoved = true
	b.notice(r, "linked-no-task", claim.RoleArchitect, linked,
		goldenWant("issue", issue.Key, "pull_request", texts.PullRequestRef(r.repo, closed.Number), "phase", issue.Phase, "no_task_moved", true))
}

func (b *goldenBuild) stepReturnKinds(r goldenRendering) {
	task := "task-" + r.words("held-step/task", 6)
	issue := record.Issue{Key: r.key(345), Title: r.words("held-step/title", 45), Phase: phase.Step}
	walk := workflow.Walk{Stored: true, Task: task, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 3},
		Line: []phase.Phase{phase.Implementing, phase.Step, phase.Step, phase.Retro, phase.Merging},
		Steps: []record.PlanStep{
			{Task: task, Position: 1, Role: "implementer", Type: stepplan.TypeImplementation},
			{Task: task, Position: 2, Role: "checker", Type: stepplan.TypeTesting},
			{Task: task, Position: 3, Role: "linter", Type: stepplan.TypeTesting},
		}}
	open := []record.OpenChild{{Key: r.key(346), Status: "testing"}}
	b.notice(r, "step-return", claim.RoleArchitect,
		workflow.AwaitingChildrenNotice(issue.Key, phase.Step, phase.Step, "the checker completed its step", open, texts.PhaseFinishedRecord{}, walk),
		goldenWant("issue", issue.Key, "phase", phase.Step, "held_start", phase.Step, "held_role", "linter", "held_position", 3,
			"returns_to", phase.Step, "returns_role", "checker", "returns_position", 2, "children[0].key", open[0].Key))
	walk.Place.Position = 2
	standing := must(workflow.StandingOf(issue, nil, walk, nil))
	b.task(r, "held-step-return", "checker", issue.Key,
		must(workflow.PhaseAssignment(issue, standing, record.PhaseRow{}, nil,
			workflow.PhaseMove{HeldStart: phase.Step, HeldRole: "linter", HeldPosition: 3, HeldReason: "open children"})),
		goldenWant("issue", issue.Key, "title", issue.Title, "phase", phase.Step, "task", task, "step", 2, "steps#", 3,
			"steps", []string{"implementer", "checker", "linter"}, "held_start", phase.Step, "held_role", "linter",
			"held_position", 3, "held_reason", "open children"))
}

func (b *goldenBuild) neutralKinds(r goldenRendering) {
	issue := record.Issue{Key: r.key(350), Title: r.words("neutral/title", 40), Phase: phase.Reviewing}
	head := r.sha("neutral/head")
	a, z := "a-"+r.words("neutral/first", 12), "z-"+r.words("neutral/second", 12)
	failed, skipped, status := r.words("neutral/failed", 16), r.words("neutral/skipped", 16), r.words("neutral/status", 16)
	pr := record.PullRequest{Repo: r.repo, Number: 500 + r.n, HeadSHA: head, CheckedHead: head, MergeState: record.MergeStateBlocked, Failing: []string{failed},
		CheckRuns: []record.AttemptRun{
			{Name: a, ID: 1, Head: head, Conclusion: record.RunSucceeded, GitHubConclusion: "neutral"},
			{Name: z, ID: 2, Head: head, Conclusion: record.RunSucceeded, GitHubConclusion: "neutral"},
			{Name: r.words("neutral/success", 16), ID: 3, Head: head, Conclusion: record.RunSucceeded, GitHubConclusion: "success"},
			{Name: skipped, ID: 4, Head: head, Conclusion: record.RunSkipped, GitHubConclusion: "skipped"},
			{Name: failed, ID: 5, Head: head, Conclusion: record.RunFailed, GitHubConclusion: "failure"},
		},
		Statuses: []record.CommitStatus{
			{Context: status, State: record.CommitStatusFailure, Head: head},
			{Context: r.words("neutral/status-pass", 16), State: record.CommitStatusSuccess, Head: head},
		}}
	want := func() map[string]string {
		return goldenWant("issue", issue.Key, "pull_request", texts.PullRequestRef(r.repo, pr.Number), "head", head,
			"neutral#", 2, "neutral[0]", a, "neutral[1]", z, "passed", 1,
			"skipped#", 1, "skipped[0]", skipped, "each_skipped_check", texts.RanNothing,
			"not_passed#", 1, "not_passed[0].check", failed, "not_passed[0].conclusion", "failure",
			"not_passed_statuses#", 1, "not_passed_statuses[0].context", status, "not_passed_statuses[0].state", "failure",
			"passed_statuses", 1, "list_passed", texts.ListPassed(r.repo, pr.Number))
	}
	settled := want()
	settled["phase"] = string(phase.Reviewing)
	b.roleMessage(r, "named-neutral", claim.RoleReviewer, issue.Key, workflow.CISettledMessage(issue.Key, pr, phase.Reviewing),
		texts.UrgencyOf(texts.CISettled, claim.RoleReviewer, texts.Variant{Phase: phase.Reviewing}), settled)
	wake := workflow.SettlementWake(issue.Key, phase.Reviewing, r.repo, intake.PullRequestChecks{
		Repo: r.repo, Number: pr.Number, HeadSHA: head, CheckRuns: pr.CheckRuns, Failing: pr.Failing, Statuses: pr.Statuses})
	wake.StoppedBy = []string{texts.StoppedByRelease, texts.StoppedByPause}[r.n-1]
	wakeWant := want()
	wakeWant["wake"], wakeWant["phase"], wakeWant["stopped_by"] = pods.WakeChecks, string(phase.Reviewing), wake.StoppedBy
	b.task(r, "named-neutral", claim.RoleReviewer, issue.Key, wake, wakeWant)
	stuck := workflow.ReviewStuckNotice(issue.Key, pr, texts.CauseMergeState, texts.StuckByMergeState, "", "", "")
	stuckWant := want()
	stuckWant["role"], stuckWant["phase"], stuckWant["cause"], stuckWant["merge_state"] =
		string(claim.RoleReviewer), string(phase.Reviewing), texts.CauseMergeState, string(pr.MergeState)
	b.notice(r, "named-neutral", claim.RoleArchitect, stuck, stuckWant)
	approvedWant := want()
	approvedWant["merge_state"] = string(pr.MergeState)
	b.roleMessage(r, "named-neutral", claim.RoleReviewer, issue.Key, workflow.ApprovedRoundStuckMessage(issue.Key, pr),
		texts.UrgencyOf(texts.ApprovedRoundStuck, claim.RoleReviewer, texts.Variant{}), approvedWant)
	taskWant := want()
	taskWant["title"], taskWant["phase"], taskWant["retried"], taskWant["stuck_round"], taskWant["merge_state"] =
		issue.Title, string(issue.Phase), workflow.RetriedByArchitect, texts.CauseMergeState, string(pr.MergeState)
	b.task(r, "named-neutral", claim.RoleReviewer, issue.Key,
		must(workflow.PhaseAssignment(issue, workflow.WorkingCopy(issue, nil), record.PhaseRow{}, &pr,
			workflow.PhaseMove{Retried: workflow.RetriedByArchitect, Stuck: &workflow.StuckRound{Cause: texts.CauseMergeState, Head: head, MergeState: string(pr.MergeState)}})), taskWant)
}

func (b *goldenBuild) linkedTaskKinds(r goldenRendering) {
	issue := record.Issue{Key: r.key(355), Title: r.words("linked-task/title", 45), Phase: phase.Merging}
	linked := []texts.LinkedPullRequest{
		{PullRequest: texts.PullRequestRef(r.repo, 550+r.n), Head: r.sha("linked-task/head"), Approval: new(true)},
		{PullRequest: texts.PullRequestRef(r.repo, 560+r.n), Hold: "unread"},
	}
	standing := workflow.WorkingCopy(issue, nil)
	assignment := must(workflow.PhaseAssignment(issue, standing, record.PhaseRow{}, nil, workflow.PhaseMove{}))
	resume := workflow.PhaseResume(issue, standing)
	assignment.LinkedPullRequests, assignment.NoOwnPullRequest = linked, true
	resume.LinkedPullRequests, resume.NoOwnPullRequest = linked, true
	for _, rec := range []any{assignment, resume} {
		b.task(r, "linked-pull-requests", claim.RoleMerger, issue.Key, rec,
			goldenWant("issue", issue.Key, "title", issue.Title, "phase", issue.Phase, "branch", claim.IssueBranch(issue.Key),
				"no_own_pull_request", true, "linked_pull_requests#", 2, "linked_pull_requests[0].pull_request", linked[0].PullRequest,
				"linked_pull_requests[0].head", linked[0].Head, "linked_pull_requests[0].approval", true,
				"linked_pull_requests[1].pull_request", linked[1].PullRequest, "linked_pull_requests[1].hold", "unread"))
	}
}

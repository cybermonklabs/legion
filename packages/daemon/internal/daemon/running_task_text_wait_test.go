// A later version of an owner's plan that changes only the text of a task, given while the task's
// next start waits: on a parent's open children in awaiting_children, on its composed task's send,
// or on an admission slot. Each test boots the whole daemon over the real Dispatch of this
// package's tests (ownerStepsRig, owner_steps_rig_test.go), makes its issue a parent with a real
// Dispatch child filed under it and released by its architect, and reads what the daemon delivers
// after the version: the prompt the start sends the role's own connection (takeText), or the
// owner-step notice the outbox publishes to the owner's role topic. Each holds the new text in the
// owner's part and the sentence the workflow adds after that part, and not the old text.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// baseMergeSentence is the sentence a start adds at the end of a testing task of a parent, as its
// one writer spells it (workflow's baseMergeRun, which withBaseMergeRun adds). No exported name
// spells it, so the test spells it once, and a change of the daemon's words fails the test that
// reads it.
const baseMergeSentence = "Test the head merged with the tip of the pull request's base branch, read at the round's start once that tip carries each needed child's merge, in a checkout of your own outside the issue's workspace that you never push; record each result at the head with an `--observed` line naming that base commit, a carried pass too; size the round over the whole tested tree's difference."

// mergedOpening is how the sentence that names the children of parent that merged during a wait
// opens, as its one writer spells it (workflow's mergedChildrenSentence): a task holds these words
// only where a child of parent merged during the wait. No exported name spells them, so the test
// spells them once.
func mergedOpening(parent string) string {
	return "These Dispatch children of " + parent + " merged during the wait: "
}

// mergedDuringTheWait is the sentence with which a parent's return from awaiting_children ends the
// task it held, for parent's one child that merged during the wait on pull request number: the
// writer's form (mergedOpening, workflow's mergedChildrenSentence) and the full stop returnTask
// ends it with.
func mergedDuringTheWait(parent, child string, number int) string {
	return fmt.Sprintf("%s%s (pull request #%d).", mergedOpening(parent), child, number)
}

// holdsTextThen fails the test unless task holds want as the text of its owner's part, between the
// fence lines that end it (workflow's ownersText, three backticks for a text that holds none), with
// then right after the closing fence, and does not hold was.
func holdsTextThen(t *testing.T, who, task, want, then, was string) {
	t.Helper()
	if !strings.Contains(task, "\n"+want+"\n```\n"+then) || strings.Contains(task, was) {
		t.Fatalf("the %s's task = %q,\nwant it to hold %q in the owner's fence, followed by %q, and not %q", who, task, want, then, was)
	}
}

// childHoldsTheRoot files a child of the walk's issue in Dispatch (childInBacklog) and has the
// issue's architect release it (release_children), and waits for the admission pass to move the
// issue, which the open child now holds, to awaiting_children. It answers the child's key.
func (r *ownerStepsRig) childHoldsTheRoot() string {
	r.t.Helper()
	child := r.childInBacklog()
	status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{child}}, false)
	if status != http.StatusOK {
		r.t.Fatalf("release_children of %s = %d %s, want 200", child, status, body)
	}
	r.waitPhase(phase.AwaitingChildren)
	return child
}

// childPullRequestMerges is child's pull request number, from its issue branch into main at
// stepRecordsHead, opening and then merging: GitHub's API answers it as it stands, and its opened
// and its merge reach the daemon on the stream as Envoy relays them. It waits for the daemon to
// record it open, and then merged.
func (r *ownerStepsRig) childPullRequestMerges(child string, number int) {
	t := r.t
	t.Helper()
	branch := claim.IssueBranch(child)
	r.github.open(branch, number)
	opened, err := json.Marshal(map[string]string{
		"action": "opened", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(number), "head_sha": stepRecordsHead,
		"base_ref": "main", "head_ref": branch, "head_repo": liveRepo, "title": child,
		"url": "https://github.com/" + liveRepo + "/pull/" + strconv.Itoa(number), "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("encode the opened payload of pull request #%d: %v", number, err)
	}
	r.publish(fmt.Sprintf("notifications.github.%s.pr.%d", r.subjectRepo(), number), "github", fmt.Sprintf("pr-%d-opened", number), string(opened))
	r.waitChildPullRequest(child, number, record.PullRequestOpen)
	r.github.merged(number)
	r.publishMergeOf(number, child, stepRecordsHead, "main")
	r.waitChildPullRequest(child, number, record.PullRequestMerged)
}

// waitChildPullRequest waits for the daemon's state to show child on pull request number in
// state.
func (r *ownerStepsRig) waitChildPullRequest(child string, number int, state record.PullRequestState) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("%s's pull request #%d recorded %s", child, number, state), func() bool {
		pr := r.d.state().Issues[child].PullRequest
		return pr != nil && pr.Number == number && pr.State == string(state)
	})
}

// personMovesChild is a person setting child, a child of the walk's issue, to status in Dispatch,
// and the issue.updated event Dispatch relays for that write, which carries the issue as Dispatch
// answered the write, its parent among it (personMoves). It waits for the child to stand done:
// each status this file moves a child to takes it out of the workflow.
func (r *ownerStepsRig) personMovesChild(child, status string) {
	t := r.t
	t.Helper()
	var moved struct {
		createdIssue
		Title  string   `json:"title"`
		Parent *string  `json:"parent"`
		Labels []string `json:"labels"`
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": status}, http.StatusOK, &moved)
	if moved.Labels == nil {
		moved.Labels = []string{}
	}
	payload, err := json.Marshal(map[string]any{
		"id": moved.LastSeq, "issue_key": child, "project": r.cfg.Project, "seq": moved.LastSeq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "a-person"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": child, "status": status, "title": moved.Title, "parent": moved.Parent, "rank": moved.Rank,
			"labels": moved.Labels, "last_seq": moved.LastSeq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		},
	})
	if err != nil {
		t.Fatalf("encode the Dispatch event of %s: %v", child, err)
	}
	r.publish("notifications.dispatch.issue."+child+".issue.updated", "dispatch", fmt.Sprintf("%s-%s-%d", child, status, moved.LastSeq), string(payload))
	r.waitPhaseOf(child, phase.Done)
}

// textVersion is a person writing version, a later version of the plan.md artifact whose one
// change is the text was replaced by now, and the architect of the walk's issue giving it, which
// Legion must take (register_plan answers 200).
func (r *ownerStepsRig) textVersion(artifact, was, now string, version int) {
	r.t.Helper()
	r.editPlan(artifact, map[string]any{"op": "replace", "find": was, "with": now}, version)
	if status, body := r.registerPlan(artifact, version); status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's version %d = %d %s, want 200", r.key, version, status, body)
	}
}

// ownersPlan is the walk's issue's plan.md of one task a, whose steps are steps and whose text is
// text (textPlan), given by its architect at version 1, and the opening of its gate, which starts
// implementing. It answers the artifact.
func (r *ownerStepsRig) ownersPlan(steps, text string) string {
	r.t.Helper()
	artifact := r.document("plan.md", textPlan("a", steps, text))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan of %s's version 1 = %d %s, want 200", r.key, status, body)
	}
	r.openGate(phase.Implementing)
	return artifact
}

// R2's first case, which fails on main. Issue A runs its owner's task a, `implementer reviewer`,
// with the text "Text one", and its implementer takes its start. In the middle of that phase the
// architect releases a Dispatch child filed under A, and the admission pass moves A to
// awaiting_children holding implementing, on the task its implementer was given. During the wait
// the owner gives version 2, whose one change is the text "Text two", and the child's pull request
// opens and merges and a person sets the child done. A goes back to implementing, and the
// implementer's delivered start holds "Text two" in its owner's part, followed by the sentence that
// names the child that merged with its pull request, and no "Text one". On main the send's rewrite
// finds no owner's part at the end of that task, so the start carries "Text one".
func TestAReturnWithAChildMergedDuringTheWaitSendsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two = "Text one", "Text two"
	plan := r.ownersPlan("implementer reviewer", one)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)

	child := r.childHoldsTheRoot()
	implementer.endTurn()
	r.textVersion(plan, one, two, 2)
	number := r.number + 1
	r.childPullRequestMerges(child, number)
	r.personMovesChild(child, "done")
	r.waitPhase(phase.Implementing)
	holdsTextThen(t, "returned implementer", takeText(implementer), two, " "+mergedDuringTheWait(r.key, child, number), one)
}

// R2's second case, a guard that passes on main too. The walk of the first case, but the child
// leaves the workflow with no pull request: a person sets it done. A goes back to implementing,
// and the implementer's delivered start holds "Text two" in its owner's part, which ends the task
// it held, no "Text one", and no sentence naming a child that merged.
func TestAReturnWithNoChildMergedDuringTheWaitSendsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two = "Text one", "Text two"
	plan := r.ownersPlan("implementer reviewer", one)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)

	child := r.childHoldsTheRoot()
	implementer.endTurn()
	r.textVersion(plan, one, two, 2)
	r.personMovesChild(child, "done")
	r.waitPhase(phase.Implementing)
	task := takeText(implementer)
	holdsTextThen(t, "returned implementer", task, two, "", one)
	if strings.Contains(task, mergedOpening(r.key)) {
		t.Fatalf("the returned implementer's task = %q, want no sentence naming a child of %s that merged during the wait", task, r.key)
	}
}

// R2's third case, which fails on main. Issue A runs its owner's task a, `implementer tester`, with
// the text "Text one". A Dispatch child released under it stops its implementer into
// awaiting_children, and a person sets the child done with no pull request, so A goes back to
// implementing and its implementer completes. A, a parent now, enters testing, and the start
// composes the tester's task, which ends with the base-merge sentence, while the tester's launch
// is held: its stored start task holds "Text one". Only then does the owner give version 2, whose
// one change is the text "Text two", and register_plan names task a running at step 2, the tester.
// The launch goes on, and the tester's delivered start holds "Text two" in its owner's part,
// followed by the base-merge sentence, and no "Text one". On main the send's rewrite finds no
// owner's part at the end of that task, so the start carries "Text one".
func TestAParentsTestingStartAfterTheWaitSendsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two = "Text one", "Text two"
	plan := r.ownersPlan("implementer tester", one)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)

	child := r.childHoldsTheRoot()
	implementer.endTurn()
	r.personMovesChild(child, "done")
	r.waitPhase(phase.Implementing)
	holdsText(t, "returned implementer", takeText(implementer), one, two)

	release := r.holdSpawns()
	r.github.open(claim.IssueBranch(r.key), r.number)
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	r.awaitLaunch(r.token(claim.RoleTester))
	holdsText(t, "stored tester", r.entryTask(claim.RoleTester), one, two)
	r.editPlan(plan, map[string]any{"op": "replace", "find": one, "with": two}, 2)
	if got, want := r.registeredRunning(plan, 2)["a"], []runningAct{{Kind: "step", Place: 2, Role: string(claim.RoleTester)}}; !slices.Equal(got, want) {
		t.Fatalf("register_plan of version 2 names task a running at %+v, want %+v: step 2, the tester", got, want)
	}
	release()
	holdsTextThen(t, "tester", takeText(r.worker(claim.RoleTester)), two, " "+baseMergeSentence, one)
}

// R2's fourth case, a guard that passes on main too. Issues A and B each run their owner's task a
// and hold a slot in implementing, A's with the text "Text one", and the daemon boots again with
// admission_cap 1, which takes neither slot back. A Dispatch child released under A stops A's
// implementer into awaiting_children, which frees A's slot, and a person sets the child done with
// no pull request. A goes back to implementing, and the start of its implementer, composed with
// "Text one", waits in the admission line, since B holds the one slot of the cap: the state shows
// A in admission.waiting with no slot, B alone in admission.active, and the outbox holds the
// implementer's start, unsent. While it waits the owner gives version 2, whose one change is the
// text "Text two", and A waits still. B's implementer completes into retro, which keeps no slot,
// and A takes the slot: its implementer's delivered start holds "Text two" in its owner's part,
// which ends the task, and no "Text one".
func TestAStartThatWaitsForASlotSendsTheTextTakenMeanwhile(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 2, config.Project{})
	waiting, holding := r.issues[0].key, r.issues[1].key
	const one, two = "Text one", "Text two"
	plan := r.ownersPlan("implementer reviewer", one)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)
	r.on(holding)
	r.givePlan("implementer")
	r.openGate(phase.Implementing)
	holder := r.worker(claim.RoleImplementer)
	holder.take()

	r.cfg.AdmissionCap = 1
	r.restart()
	r.waitBoots(2)
	r.on(waiting)
	child := r.childHoldsTheRoot()
	implementer.endTurn()
	r.personMovesChild(child, "done")
	r.waitsForTheSlot(holding, "the return of "+waiting)
	r.textVersion(plan, one, two, 2)
	r.waitsForTheSlot(holding, "version 2 of "+waiting+"'s plan")

	r.on(holding)
	r.github.open(claim.IssueBranch(holding), r.number)
	r.finish(holder, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Retro)
	r.on(waiting)
	holdsTextThen(t, "implementer given the slot", takeText(r.worker(claim.RoleImplementer)), two, "", one)
}

// waitsForTheSlot waits for the walk's issue to stand in implementing with its implementer's start
// waiting for a slot, as the state shows it: in admission.waiting, holding no slot, while holder
// alone holds the cap's one slot. after names the moment this is read at. The outbox must hold that
// start unsent, and the implementer's connection must have been sent nothing.
func (r *ownerStepsRig) waitsForTheSlot(holder, after string) {
	t := r.t
	t.Helper()
	var state api.State
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		state = r.d.state()
		return state.Issues[r.key].Phase == phase.Implementing && slices.Contains(state.Admission.Waiting, r.key)
	}) {
		t.Fatalf("after %s, %s stands in %q, admission.waiting %v; want it in implementing, waiting in the line", after, r.key,
			state.Issues[r.key].Phase, state.Admission.Waiting)
	}
	if issue := state.Issues[r.key]; issue.Slot != nil || state.Admission.Cap != 1 || !slices.Equal(state.Admission.Active, []string{holder}) {
		t.Fatalf("after %s, %s holds slot %+v, the cap is %d and admission.active %v; want no slot of %s, under a cap of 1 that %s alone holds",
			after, r.key, issue.Slot, state.Admission.Cap, state.Admission.Active, r.key, holder)
	}
	var owed int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2`, r.key, string(claim.RoleImplementer)).Scan(&owed); err != nil {
		t.Fatalf("count the implementer's starts of %s: %v", r.key, err)
	}
	if owed != 1 {
		t.Fatalf("after %s, the outbox holds %d starts of %s's implementer, want its one start waiting for a slot", after, owed, r.key)
	}
	select {
	case prompt := <-r.worker(claim.RoleImplementer).prompts:
		t.Fatalf("after %s, %s's implementer was sent %q while its start waits for a slot, want nothing", after, r.key, prompt.Message)
	default:
	}
}

// The owner's acceptance after a merge during the wait, R1's owner-step path, which fails on main.
// Issue A runs its owner's task a, `implementer acceptance:owner`, with the text "Text one": its
// implementer completes, A enters accepting, and its owner, A's architect, is told the step once,
// with "Text one". A Dispatch child released under A moves A to awaiting_children holding
// accepting, on the task of the acceptance. During the wait A's own pull request merges, the owner
// gives version 2, whose one change is the text "Text two", and the child's pull request opens and
// merges and a person sets the child done. A goes back to accepting, and the first owner-step
// notice published to the owner's role topic after version 2 is taken, the return's, holds "Text
// two" in its owner's part, followed by the sentence that names the child that merged with its pull
// request, and no owner-step published after version 2 holds "Text one". On main the outbox
// publishes the notice's reason as the return composed it, with "Text one".
func TestTheOwnersAcceptanceAfterAMergeDuringTheWaitTellsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two = "Text one", "Text two"
	plan := r.ownersPlan("implementer acceptance:owner", one)
	r.runStep("implementer", answerPass, phase.Accepting)
	first := r.waitArchitectNotices(r.key, string(record.OwnerStepNotice), 1)
	holdsTextThen(t, "first owner-step", first[0].Payload, one, "", two)

	child := r.childHoldsTheRoot()
	r.github.merged(r.number)
	r.waitProcessed(r.publishMergeOf(r.number, r.key, stepRecordsHead, "main"))
	if pr := r.pullRequest(); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("%s's pull request after its merge = %+v, want it recorded merged", r.key, pr)
	}
	r.waitPhase(phase.AwaitingChildren)
	r.textVersion(plan, one, two, 2)
	// The owner-steps told by now are no return's, so the return's is the first one after them.
	told := len(r.architectNotices(r.key, string(record.OwnerStepNotice)))
	number := r.number + 1
	r.childPullRequestMerges(child, number)
	r.personMovesChild(child, "done")
	r.waitPhase(phase.Accepting)
	var after []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the owner-step of "+r.key+"'s return", func() bool {
		after = r.architectNotices(r.key, string(record.OwnerStepNotice))[told:]
		return len(after) > 0
	})
	holdsTextThen(t, "returned owner-step", after[0].Payload, two, " "+mergedDuringTheWait(r.key, child, number), one)
	for i, step := range after {
		if strings.Contains(step.Payload, one) {
			t.Fatalf("owner-step %d after version 2 = %q, want no %q", i+1, step.Payload, one)
		}
	}
}

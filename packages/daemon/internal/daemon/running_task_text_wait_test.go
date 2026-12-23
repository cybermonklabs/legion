// A plan version changes only the text of a default task while its next start waits: on an open
// child at a step boundary, on an admission slot, or for the outbox to retry an owner-step notice.
// Each test reads the task sent by the real daemon. The later text must replace the old text
// without changing the line the workflow adds after it, but for an owner-step's retry after its
// first publish, which sends that publish's text again. The sibling testing-start proof checks
// the base-merge line in running_task_text_parent_test.go.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// mergedOpening is how the sentence that names the children of parent that merged during a wait
// opens, as its one writer spells it (workflow's mergedChildren): a task holds these words
// only where a child of parent merged during the wait. No exported name spells them, so the test
// spells them once.
func mergedOpening(parent string) string {
	return "These Dispatch children of " + parent + " merged during the wait: "
}

// mergedDuringTheWait is the line with which a parent's return from awaiting_children ends the task
// it held, for parent's one child that merged during the wait on pull request number, as
// workflow's returnTask adds it after the owner's part: a space, the sentence (mergedOpening,
// workflow's mergedChildren) and a full stop.
func mergedDuringTheWait(parent, child string, number int) string {
	return fmt.Sprintf(" %s%s (pull request %s#%d).", mergedOpening(parent), child, liveRepo, number)
}

// holdsTextThen fails the test unless task ends with want as the text of its owner's part, between
// two fence lines of three backticks (workflow's ownersText for a text that holds no backtick),
// then the line then after the closing fence and nothing more, and holds no was.
func holdsTextThen(t *testing.T, who, task, want, then, was string) {
	t.Helper()
	if !strings.HasSuffix(task, "\n```\n"+want+"\n```\n"+then) || strings.Contains(task, was) {
		t.Fatalf("the %s's task = %q,\nwant it to end with %q in the owner's fence, then %q, and hold no %q", who, task, want, then, was)
	}
}

// releaseTextChild files a child in Dispatch and releases it before the parent's next step.
func (r *ownerStepsRig) releaseTextChild() string {
	r.t.Helper()
	child := r.childInBacklog()
	status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{child}}, false)
	if status != http.StatusOK {
		r.t.Fatalf("release_children of %s = %d %s, want 200", child, status, body)
	}
	r.waitPhaseOf(child, phase.Admitted, phase.Planning, phase.Implementing)
	return child
}

// childPullRequestMerges is child's pull request number, from its issue branch into main at
// stepRecordsHead, opening and then merging: GitHub's API answers it as it stands, and its opened
// and its merge reach the daemon on the stream as Envoy relays them. It waits for the daemon to
// record it open, and then merged.
func (r *ownerStepsRig) childPullRequestMerges(child string, number int) {
	r.t.Helper()
	r.github.open(claim.IssueBranch(child), number)
	r.publishPullRequest(livePullRequestEvent{action: "opened", number: number, issue: child, head: stepRecordsHead, base: "main",
		title: child, updated: time.Now().UTC()}, fmt.Sprintf("pr-%d-opened", number))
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

// personSetsChildDone is a person setting child, a child of the walk's issue, done in Dispatch, and
// the relay of the issue.closed event Dispatch stores for that write, which carries the issue as
// Dispatch answered the write, its parent among it (relayIssueEvent). It waits for the child to
// stand done.
func (r *ownerStepsRig) personSetsChildDone(child string) {
	const status = "done"
	r.t.Helper()
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": status}, http.StatusOK, &moved)
	r.relayIssueEvent(child, status, "issue.closed", moved)
	r.waitPhaseOf(child, phase.Done)
}

// textVersion is a person writing version, a later version of the plan.md artifact whose one
// change is the text was replaced by now, and the architect of the walk's issue giving it, which
// Legion must take (registeredRunning).
func (r *ownerStepsRig) textVersion(artifact, was, now string, version int) {
	r.t.Helper()
	r.editPlan(artifact, map[string]any{"op": "replace", "find": was, "with": now}, version)
	r.registeredRunning(artifact, version)
}

// newDefaultTaskTextRig assigns the tested root to the default-steps group. Its owner can
// change the text of the running task without setting the steps or turning it into an owner plan.
func newDefaultTaskTextRig(t *testing.T, issues int, steps ...planwords.Step) *ownerStepsRig {
	t.Helper()
	project := config.Project{DefaultSteps: steps}
	return newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), issues, project, func(r *ownerStepsRig) {
		first := r.issues[0].key
		if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			at := time.Now().UTC()
			_, err := r.records.PutAssignments(ctx, tx, first, []record.Assignment{
				{Experiment: "planning", Unit: "issue", Variant: "b", Mode: "on", DrawnAt: &at, Plan: string(config.PlanGroupDefault)},
			})
			return err
		}); err != nil {
			t.Fatalf("assign %s to the default-steps group: %v", first, err)
		}
	})
}

func (r *ownerStepsRig) startDefaultTaskWithText(first phase.Phase, text string) string {
	r.t.Helper()
	r.openGate(first)
	artifact := r.document("plan.md", textPlan(planwords.DefaultTask, "", text))
	r.registeredRunning(artifact, 1)
	return artifact
}

func (r *ownerStepsRig) heldChildStart(child string, to phase.Phase, text, later string) {
	r.t.Helper()
	held := recordOf(r.t, r.st.Pool(), r.records, r.key).ChildrenWait
	if held == nil || held.Start != to || !slices.Contains(held.Children, child) {
		r.t.Fatalf("%s holds %+v, want its start of %s held on %s", r.key, held, to, child)
	}
	holdsTextThen(r.t, "held "+string(to)+" start", held.Task, text, "", later)
}

func (r *ownerStepsRig) holdImplementerStart(text, later string) (artifact, child string) {
	r.t.Helper()
	artifact = r.startDefaultTaskWithText(phase.Planning, text)
	child = r.releaseTextChild()
	r.runStep("planner", answerPass, phase.AwaitingChildren)
	r.heldChildStart(child, phase.Implementing, text, later)
	return artifact, child
}

// The default task finishes planning and waits to start implementing while its child is open.
// A text-only version arrives during the wait, and the child merges. The released start contains
// the later text and the child's merge. Its stored task keeps the old text: the send-time read
// replaces it only for the generation of the running task, not for generation 2.
func TestAReturnWithAChildMergedDuringTheWaitSendsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newDefaultTaskTextRig(t, 1, planwords.Step{Role: "planner"}, planwords.Step{Role: "implementer"}, planwords.Step{Role: "reviewer"})
	const one, two = "Text one", "Text two"
	plan, child := r.holdImplementerStart(one, two)
	r.textVersion(plan, one, two, 2)
	number := r.number + 1
	r.childPullRequestMerges(child, number)
	r.personSetsChildDone(child)
	r.waitPhase(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	merged := mergedDuringTheWait(r.key, child, number)
	holdsTextThen(t, "returned implementer", takeText(implementer), two, merged, one)

	stored := r.entryTask(claim.RoleImplementer)
	holdsTextThen(t, "stored implementer", stored, one, merged, two)
	sender := &workflowRuntime{pool: r.st.Pool(), records: r.records}
	for _, tc := range []struct {
		generation uint64
		want, was  string
	}{{1, two, one}, {2, one, two}} {
		sent, _, err := sender.taskText(context.Background(), supervise.Claim{Token: implementer.token, Issue: r.key},
			supervise.Delivery{Task: stored, Phase: phase.Implementing, Generation: tc.generation})
		if err != nil {
			t.Fatalf("the send-time read of the return's stored start task at generation %d: %v", tc.generation, err)
		}
		holdsTextThen(t, fmt.Sprintf("stored task sent at generation %d", tc.generation), sent, tc.want, merged, tc.was)
	}
}

// The walk of TestAReturnWithAChildMergedDuringTheWaitSendsTheLaterText, but the child leaves the
// workflow with no pull request: a person sets it done. A goes back to implementing, and the
// implementer's delivered start holds "Text two" in its owner's part, which ends the task it held,
// no "Text one", and no sentence naming a child that merged.
func TestAReturnWithNoChildMergedDuringTheWaitSendsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newDefaultTaskTextRig(t, 1, planwords.Step{Role: "planner"}, planwords.Step{Role: "implementer"}, planwords.Step{Role: "reviewer"})
	const one, two = "Text one", "Text two"
	plan, child := r.holdImplementerStart(one, two)
	r.textVersion(plan, one, two, 2)
	r.personSetsChildDone(child)
	r.waitPhase(phase.Implementing)
	task := takeText(r.worker(claim.RoleImplementer))
	holdsTextThen(t, "returned implementer", task, two, "", one)
	if strings.Contains(task, mergedOpening(r.key)) {
		t.Fatalf("the returned implementer's task = %q, want no sentence naming a child of %s that merged during the wait", task, r.key)
	}
}

// A finishes planning but its default task cannot start implementing until its child closes.
// B keeps the only slot after reboot. When the child closes, A's stored start still waits for
// the slot. While it waits, A's owner gives a text-only version. B's implementer completes and its
// tester passes its task's last step, which releases B's slot, and A's first implementer task has
// the new text.
func TestAStartThatWaitsForASlotSendsTheTextTakenMeanwhile(t *testing.T) {
	t.Parallel()
	r := newDefaultTaskTextRig(t, 2, planwords.Step{Role: "planner"}, planwords.Step{Role: "implementer"}, planwords.Step{Role: "reviewer"})
	waiting, holding := r.issues[0].key, r.issues[1].key
	const one, two = "Text one", "Text two"
	plan, child := r.holdImplementerStart(one, two)
	r.on(holding)
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	holder := r.worker(claim.RoleImplementer)
	holder.take()

	r.cfg.AdmissionCap = 1
	r.restart()
	r.waitBoots(2)
	r.on(waiting)
	r.personSetsChildDone(child)
	r.waitsForTheSlot(holding, "the return of "+waiting)
	r.textVersion(plan, one, two, 2)
	r.waitsForTheSlot(holding, "version 2 of "+waiting+"'s plan")

	r.on(holding)
	r.github.open(claim.IssueBranch(holding), r.number)
	r.finish(holder, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	r.runStep("tester", answerPass, phase.Merging)
	r.on(waiting)
	holdsTextThen(t, "implementer given the slot", takeText(r.worker(claim.RoleImplementer)), two, "", one)
}

// waitsForTheSlot waits for the walk's issue to stand in implementing with its implementer's start
// waiting for a slot, as the state shows it: in admission.waiting, holding no slot, while holder
// alone holds the cap's one slot. after names the moment this is read at. The outbox must hold that
// start unsent, with no implementer launched.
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
		and payload->>'op' = 'start' and payload->>'role' = $2 and payload->>'phase' = $3`, r.key, string(claim.RoleImplementer),
		string(phase.Implementing)).Scan(&owed); err != nil {
		t.Fatalf("count the implementer's starts of %s: %v", r.key, err)
	}
	if owed != 1 {
		t.Fatalf("after %s, the outbox holds %d starts of %s's implementer, want its one start waiting for a slot", after, owed, r.key)
	}
	if launched := r.launchesOfRole(claim.RoleImplementer); len(launched) != 0 {
		t.Fatalf("after %s, %s's implementer was launched via %v while its start waits for a slot", after, r.key, launched)
	}
}

// acceptingWaitsAfterItsMerge completes the default task's implementation and its tester's pass
// with a child still open, so the owner's acceptance has not started. The parent's own pull request
// merges during the wait, so the return will start acceptance rather than repeat a step on a new
// base. The task's tester attests its work, so the owner's text-only version 2 is taken.
func (r *ownerStepsRig) acceptingWaitsAfterItsMerge(one, two string) (plan, child string) {
	t := r.t
	t.Helper()
	plan = r.startDefaultTaskWithText(phase.Implementing, one)
	r.runStep("implementer", answerPass, phase.Testing)
	child = r.releaseTextChild()
	r.runStep("tester", answerPass, phase.AwaitingChildren)
	r.heldChildStart(child, phase.Accepting, one, two)
	if told := r.architectNotices(r.key, string(record.OwnerStepNotice)); len(told) != 0 {
		t.Fatalf("%s's owner was already told acceptance while its start waited: %+v", r.key, told)
	}
	r.github.merged(r.number)
	r.waitProcessed(r.publishMergeOf(r.number, r.key, stepRecordsHead, "main"))
	if pr := r.pullRequest(); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("%s's pull request after its merge = %+v, want it recorded merged", r.key, pr)
	}
	r.waitPhase(phase.AwaitingChildren)
	r.textVersion(plan, one, two, 2)
	return plan, child
}

// ownerStepsAfter waits until the owner of the walk's issue has been told an owner-step after the
// first told of them, and answers each owner-step after those, in the order the owner's role topic
// took them. It fails the test where any of them holds was.
func (r *ownerStepsRig) ownerStepsAfter(told int, was string) []listenerPublish {
	t := r.t
	t.Helper()
	var after []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "an owner-step of "+r.key+" told after the first "+fmt.Sprint(told), func() bool {
		after = r.architectNotices(r.key, string(record.OwnerStepNotice))[told:]
		return len(after) > 0
	})
	for i, step := range after {
		if strings.Contains(step.Payload, was) {
			t.Fatalf("owner-step %d after the first %d = %q, want no %q", i+1, told, step.Payload, was)
		}
	}
	return after
}

// The owner's acceptance after a merge during the wait. Issue A waits in awaiting_children holding
// accepting after its own pull request merged, and the owner has given version 2, "Text two"
// (acceptingWaitsAfterItsMerge). The child's pull request opens and merges and a person sets the
// child done. A goes back to accepting, and the first owner-step notice published to the owner's
// role topic after version 2 is taken, the return's, holds "Text two" in its owner's part, followed
// by the sentence that names the child that merged with its pull request, and no owner-step
// published after version 2 holds "Text one".
func TestTheOwnersAcceptanceAfterAMergeDuringTheWaitTellsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newDefaultTaskTextRig(t, 1, planwords.Step{Role: "implementer"}, planwords.Step{Role: "tester"}, planwords.Step{Role: "acceptance", Key: "owner"})
	const one, two = "Text one", "Text two"
	_, child := r.acceptingWaitsAfterItsMerge(one, two)
	// The owner-steps told by now are no return's, so the return's is the first one after them.
	told := len(r.architectNotices(r.key, string(record.OwnerStepNotice)))
	number := r.number + 1
	r.childPullRequestMerges(child, number)
	r.personSetsChildDone(child)
	r.waitPhase(phase.Accepting)
	after := r.ownerStepsAfter(told, one)
	holdsTextThen(t, "returned owner-step", after[0].Payload, two, mergedDuringTheWait(r.key, child, number), one)
}

// A version given after the owner-step's first publish leaves its retries as they were. Issue A
// waits in awaiting_children holding accepting after its own pull request merged, and the owner
// has given version 2, "Text two" (acceptingWaitsAfterItsMerge). The owner's role topic refuses
// every publish of A's owner-step from then on. A's child merges and A goes back to accepting: the
// return queues its owner-step, and its first publish, which the topic refuses, holds "Text two",
// the text the plan in force gives at that publish. Then the owner gives version 3, "Text three".
// A publish the topic refuses can still have been stored by the listener, which names a daemon's
// message by its key and its bytes, so every later attempt of the row sends the bytes of its first
// publish (firstPublish): the publishes refused after version 3, and the one the outbox publishes
// once the topic takes publishes again, hold "Text two", then the sentence that names the child
// that merged, and neither "Text one" nor "Text three". A row that took its text again at each
// attempt would send "Text three", which the listener stores as a second owner-step.
func TestAnOwnerStepRetriedAfterALaterVersionSendsTheTextOfItsFirstPublish(t *testing.T) {
	t.Parallel()
	r := newDefaultTaskTextRig(t, 1, planwords.Step{Role: "implementer"}, planwords.Step{Role: "tester"}, planwords.Step{Role: "acceptance", Key: "owner"})
	const one, two, three = "Text one", "Text two", "Text three"
	plan, child := r.acceptingWaitsAfterItsMerge(one, two)
	topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
	summary := noticeSummary(record.OwnerStepNotice, r.key)
	refused := len(r.notices.refusedOn(topic))
	told := len(r.architectNotices(r.key, string(record.OwnerStepNotice)))
	r.notices.refuseFirstOf(topic, summary, 1<<20)
	number := r.number + 1
	r.childPullRequestMerges(child, number)
	r.personSetsChildDone(child)
	r.waitPhase(phase.Accepting)
	var tried []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "a refused publish of "+r.key+"'s returned owner-step", func() bool {
		tried = r.notices.refusedOn(topic)[refused:]
		return len(tried) > 0
	})
	merged := mergedDuringTheWait(r.key, child, number)
	_, reason := decodeNotice(t, tried[0].Payload)
	holdsTextThen(t, "refused owner-step", reason, two, merged, one)

	r.textVersion(plan, two, three, 3)
	before := len(r.notices.refusedOn(topic))
	var retried []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "a refused publish of "+r.key+"'s owner-step after version 3", func() bool {
		retried = r.notices.refusedOn(topic)[before:]
		return len(retried) > 0
	})
	for _, publish := range retried {
		_, reason := decodeNotice(t, publish.Payload)
		holdsTextThen(t, "owner-step refused after version 3", reason, two, merged, one)
		holdsTextThen(t, "owner-step refused after version 3", reason, two, merged, three)
	}
	r.notices.refuseFirstOf(topic, summary, 0)
	after := r.ownerStepsAfter(told, three)
	holdsTextThen(t, "returned owner-step published after version 3", after[0].Payload, two, merged, one)
}

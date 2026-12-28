package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func mergedOpening(parent string) string {
	return "These Dispatch children of " + parent + " merged during the wait: "
}

func mergedDuringTheWait(parent, child string, number int) string {
	return fmt.Sprintf(" %s%s (pull request %s#%d).", mergedOpening(parent), child, liveRepo, number)
}

func holdsTextThen(t *testing.T, who, task, want, then, was string) {
	t.Helper()
	if !strings.HasSuffix(task, "\n```\n"+want+"\n```\n"+then) || strings.Contains(task, was) {
		t.Fatalf("the %s's task = %q,\nwant it to end with %q in the owner's fence, then %q, and hold no %q", who, task, want, then, was)
	}
}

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

func (r *ownerStepsRig) waitChildPullRequest(child string, number int, state record.PullRequestState) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("%s's pull request #%d recorded %s", child, number, state), func() bool {
		pr := r.d.state().Issues[child].PullRequest
		return pr != nil && pr.Number == number && pr.State == string(state)
	})
}

func (r *ownerStepsRig) personSetsChildDone(child string) {
	const status = "done"
	r.t.Helper()
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": status}, http.StatusOK, &moved)
	r.relayIssueEvent(child, status, "issue.closed", moved)
	r.waitPhaseOf(child, phase.Done)
}

func (r *ownerStepsRig) textVersion(artifact, was, now string, version int) {
	r.t.Helper()
	r.editPlan(artifact, map[string]any{"op": "replace", "find": was, "with": now}, version)
	r.registeredRunning(artifact, version)
}

func (r *ownerStepsRig) startsImplementing(steps, text string) string {
	r.t.Helper()
	artifact := r.document("plan.md", textPlan("a", steps, text))
	r.registeredRunning(artifact, 1)
	r.openGate(phase.Implementing)
	return artifact
}

func TestAReturnWithAChildMergedDuringTheWaitSendsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two = "Text one", "Text two"
	plan := r.startsImplementing("implementer reviewer", one)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)

	child := r.childHoldsTheRoot()
	implementer.endTurn()
	r.textVersion(plan, one, two, 2)
	number := r.number + 1
	r.childPullRequestMerges(child, number)
	r.personSetsChildDone(child)
	r.waitPhase(phase.Implementing)
	merged := mergedDuringTheWait(r.key, child, number)
	guidance := stepGuidanceAfterMarker(t, claim.RoleImplementer, phase.Implementing, 6)
	holdsTextThen(t, "returned implementer", takeText(implementer), two, merged+guidance, one)

	stored := r.entryTask(claim.RoleImplementer)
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

func TestAReturnWithNoChildMergedDuringTheWaitSendsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two = "Text one", "Text two"
	plan := r.startsImplementing("implementer reviewer", one)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)

	child := r.childHoldsTheRoot()
	implementer.endTurn()
	r.textVersion(plan, one, two, 2)
	r.personSetsChildDone(child)
	r.waitPhase(phase.Implementing)
	task := takeText(implementer)
	guidance := stepGuidanceAfterMarker(t, claim.RoleImplementer, phase.Implementing, 6)
	holdsTextThen(t, "returned implementer", task, two, guidance, one)
	if strings.Contains(task, mergedOpening(r.key)) {
		t.Fatalf("the returned implementer's task = %q, want no sentence naming a child of %s that merged during the wait", task, r.key)
	}
}

func TestAStartThatWaitsForASlotSendsTheTextTakenMeanwhile(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 2, config.Project{})
	waiting, holding := r.issues[0].key, r.issues[1].key
	const one, two = "Text one", "Text two"
	plan := r.startsImplementing("implementer reviewer", one)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)
	r.on(holding)
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	holder := r.worker(claim.RoleImplementer)
	holder.take()

	r.cfg.AdmissionCap = 1
	r.restart()
	r.waitBoots(2)
	r.on(waiting)
	child := r.childHoldsTheRoot()
	implementer.endTurn()
	r.personSetsChildDone(child)
	r.waitsForTheSlot(holding, "the return of "+waiting)
	r.textVersion(plan, one, two, 2)
	r.waitsForTheSlot(holding, "version 2 of "+waiting+"'s plan")

	r.on(holding)
	r.github.open(claim.IssueBranch(holding), r.number)
	r.finish(holder, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	r.runStep("tester", answerPass, phase.Merging)
	r.on(waiting)
	guidance := stepGuidanceAfterMarker(t, claim.RoleImplementer, phase.Implementing, 6)
	holdsTextThen(t, "implementer given the slot", takeText(r.worker(claim.RoleImplementer)), two, guidance, one)
}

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
	select {
	case prompt := <-r.worker(claim.RoleImplementer).prompts:
		t.Fatalf("after %s, %s's implementer was sent %q while its start waits for a slot, want nothing", after, r.key, prompt.Message)
	default:
	}
}

func (r *ownerStepsRig) acceptingWaitsAfterItsMerge(one, two string) (plan, child string) {
	t := r.t
	t.Helper()
	plan = r.startsImplementing("implementer tester acceptance:owner", one)
	r.runStep("implementer", answerPass, phase.Testing)
	r.runStep("tester", answerPass, phase.Accepting)
	first := r.waitArchitectNotices(r.key, string(record.OwnerStepNotice), 1)
	holdsTextThen(t, "first owner-step", first[0].Payload, one, "", two)

	child = r.childHoldsTheRoot()
	r.github.merged(r.number)
	r.waitProcessed(r.publishMergeOf(r.number, r.key, stepRecordsHead, "main"))
	if pr := r.pullRequest(); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("%s's pull request after its merge = %+v, want it recorded merged", r.key, pr)
	}
	r.waitPhase(phase.AwaitingChildren)
	r.textVersion(plan, one, two, 2)
	return plan, child
}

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

func TestTheOwnersAcceptanceAfterAMergeDuringTheWaitTellsTheLaterText(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two = "Text one", "Text two"
	_, child := r.acceptingWaitsAfterItsMerge(one, two)
	told := len(r.architectNotices(r.key, string(record.OwnerStepNotice)))
	number := r.number + 1
	r.childPullRequestMerges(child, number)
	r.personSetsChildDone(child)
	r.waitPhase(phase.Accepting)
	after := r.ownerStepsAfter(told, one)
	holdsTextThen(t, "returned owner-step", after[0].Payload, two, mergedDuringTheWait(r.key, child, number), one)
}

func TestAnOwnerStepRetriedAfterALaterVersionSendsTheTextOfItsFirstPublish(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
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

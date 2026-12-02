// The owner-step of a parent's return to accepting takes the plan's text at its publish, not when
// the return queued it: a later version of the plan given between the two reaches the owner. The
// test boots the whole daemon on the rig of running_task_text_wait_test.go and reads the owner-step
// the outbox publishes to the owner's role topic, the publish the topic refused and the one it took.
package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A version given after the return and before the publish of the owner-step. Issue A runs its
// owner's task a, `implementer acceptance:owner`, with "Text one", waits in awaiting_children
// holding accepting, its own pull request merges, and the owner gives version 2, "Text two". The
// owner's role topic refuses every publish of A's owner-step from then on. A's child merges and A
// goes back to accepting: the return queues its owner-step, and the publish the topic refuses holds
// "Text two". Then the owner gives version 3, "Text three", and the topic takes publishes again:
// the owner-step the outbox publishes on its retry holds "Text three", then the sentence that names
// the child that merged, and neither earlier text. A notice that took its text when the return
// queued it, rather than at its publish, goes out with "Text two".
func TestAVersionBetweenTheReturnAndThePublishReachesTheOwnerStep(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two, three = "Text one", "Text two", "Text three"
	plan := r.startsImplementing("implementer acceptance:owner", one)
	r.runStep("implementer", answerPass, phase.Accepting)
	first := r.waitArchitectNotices(r.key, string(record.OwnerStepNotice), 1)
	holdsTextThen(t, "first owner-step", first[0].Payload, one, "", two)

	child := r.childHoldsTheRoot()
	r.github.merged(r.number)
	r.waitProcessed(r.publishMergeOf(r.number, r.key, stepRecordsHead, "main"))
	r.waitPhase(phase.AwaitingChildren)
	r.textVersion(plan, one, two, 2)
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
	holdsTextThen(t, "refused owner-step", noticeReason(t, tried[0].Payload), two, merged, one)

	r.textVersion(plan, two, three, 3)
	r.notices.refuseFirstOf(topic, summary, 0)
	var after []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the owner-step of "+r.key+"'s return, published", func() bool {
		after = r.architectNotices(r.key, string(record.OwnerStepNotice))[told:]
		return len(after) > 0
	})
	holdsTextThen(t, "returned owner-step published after version 3", after[0].Payload, three, merged, one)
	for i, step := range after {
		if strings.Contains(step.Payload, two) {
			t.Fatalf("owner-step %d published after version 3 = %q, want no %q", i+1, step.Payload, two)
		}
	}
}

// noticeReason is the reason of the notice payload, a published notice's JSON.
func noticeReason(t *testing.T, payload string) string {
	t.Helper()
	var notice struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(payload), &notice); err != nil {
		t.Fatalf("decode the notice payload %q: %v", payload, err)
	}
	return notice.Reason
}

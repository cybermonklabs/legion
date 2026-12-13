package daemon

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// setPodUpdatePhase changes the real workflow record the rig's phase predicate reads.
func setPodUpdatePhase(t *testing.T, rig *podUpdateRig, at phase.Phase) {
	t.Helper()
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := rig.records.Issue(ctx, tx, podUpdateIssue)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("read the issue %s: no record", podUpdateIssue)
		}
		issue.Phase = at
		return rig.records.PutIssue(ctx, tx, *issue)
	}); err != nil {
		t.Fatalf("set %s to %s: %v", podUpdateIssue, at, err)
	}
}

// A reviewer receives its task and held message while replacement of a drifted pod is paced.
// Neither floor drift nor an image mismatch adds a reviewer-only delivery hold or bypasses the
// project's opening limits.
func TestAReviewerReceivesItsTaskAndMessageWhilePodReplacementIsPaced(t *testing.T) {
	t.Parallel()
	for _, kind := range []runtime.DriftKind{runtime.DriftImage, runtime.DriftFloor} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			reviewer := claim.RoleReviewer
			rig := newPodUpdateRig(t, readyWorker(reviewer))
			setPodUpdatePhase(t, rig, phase.Reviewing)
			rig.s.cfg.PodUpdateMaxOpenRounds, rig.s.cfg.PodUpdateRoundsPerMinute = new(0), new(0)
			rig.driftsBy(driftOf(kind))
			token := rig.tokens[reviewer]
			const task = "Review the pull request at its head."
			rig.handle(reviewer, supervise.RequestDeliver{Claim: token, Task: task, Phase: phase.Reviewing, Generation: 1})
			rig.settle(reviewer)
			conn := rig.workers[reviewer]
			testwait.Eventually(t, "the reviewer's task in the drifted pod", func() bool { return len(conn.Prompts()) > 0 })
			if sent := conn.Prompts(); len(sent) != 1 || !strings.Contains(sent[0].Message, task) {
				t.Fatalf("the reviewer was sent %+v, want its task once", sent)
			}
			hold := record.MergeForwardMessage{Role: reviewer, Step: record.MergeForwardHold, Head: "c0de", Base: "main", Phase: phase.Reviewing,
				PullRequest: 42, Why: record.ConflictCheckNotGreen}
			row := mustOutboxRow(t, podUpdateIssue, hold, rig.clock.Now())
			held := heldMessage{issue: record.Issue{Key: podUpdateIssue, Tree: podUpdateIssue, Repo: podUpdateRepo, Phase: phase.Reviewing},
				phase: hold.Phase, token: token, role: reviewer, what: "the merge-forward hold of " + podUpdateIssue,
				summary: noticeSummary(hold.Kind(), podUpdateIssue), payload: hold.Record(podUpdateIssue, record.PullRequest{Repo: podUpdateRepo}),
				urgency:    texts.UrgencyOf(hold.Kind(), reviewer, texts.Variant{Phase: hold.Phase}),
				attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered"}
			if err := rig.lane.deliverHeld(rig.ctx, row, held); err != nil {
				t.Fatalf("deliver the held message in the drifted pod: %v", err)
			}
			if _, delivered := rig.listener.snapshot(); len(delivered) != 1 || delivered[0].message != held.summary || !reflect.DeepEqual(delivered[0].payload, held.payload) || delivered[0].topic != rig.roleTopic(reviewer) {
				t.Fatalf("delivered %+v, want the hold once to the reviewer's topic", delivered)
			}
			rig.tick()
			rig.awaitPosted(reviewer)
			if c := rig.claimOf(reviewer); c.UpdateRound != "" || podOf(c.Locator) != podUpdatePod {
				t.Fatalf("the reviewer records round %q in pod %s, want no round and the original pod %s", c.UpdateRound, podOf(c.Locator), podUpdatePod)
			}
			if replaced, byIssue := rig.replacements(), rig.issueReplacements(); len(replaced) != 0 || len(byIssue) != 0 {
				t.Fatalf("the pod was replaced %+v through a process and %+v by issue, want neither", replaced, byIssue)
			}
		})
	}
}

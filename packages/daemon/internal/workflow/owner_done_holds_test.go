package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnOpenLinkedPullRequestHoldsTheCloseOfTheOwningArchitectsDone(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.seedOwner(t)
	releaseBeforeMergeInVerifying(t, r)
	r.seq++
	mustSpend(t, "the link of "+linkedPR, r.apply("linked-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink)))
	opened := linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
	opened.HeadSHA = retroHead(deployLink.Number)
	mustSpend(t, "the read of "+linkedPR, r.apply("read-6990", opened))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestOpen || !pr.Linked || pr.Issue != child {
		t.Fatalf("premise: after its read %s is %+v, want it open, linked by %s", linkedPR, pr, child)
	}
	stillOpen(t, r.pool, child, phase.Verifying, "the link of "+linkedPR+" while "+child+" verifies")

	r.at(3 * time.Hour)
	r.owner(t, child, record.DoneStatus)
	stillOpen(t, r.pool, child, phase.Verifying, "the owning architect's done while "+linkedPR+" is open")
	told := noticesOf(t, r.pool, "LEGION-208", "close-waits")
	if !slices.ContainsFunc(told, func(notice record.Notice) bool {
		return strings.Contains(notice.Reason, "The daemon set your done on "+child+" back.") && strings.Contains(notice.Reason, linkedPR)
	}) {
		t.Fatalf("the close-waits notices of LEGION-208 are %+v, want one that tells its architect its done on %s was set back while %s holds its close",
			told, child, linkedPR)
	}
	closed := "Session " + ownerSession + " closed " + child + " before the checks of its goal closed it."
	if messages := messageBodies(t, r.pool); slices.ContainsFunc(messages, func(body string) bool { return strings.HasPrefix(body, closed) }) {
		t.Fatalf("messages = %q, want none that starts %q: the open pull request holds the close", messages, closed)
	}
	// The daemon's set-back lands in Dispatch, and admission records the status Dispatch shows (admit's
	// recordObservation), so the architect's next done is a move of the shown status again.
	landed := issueRecord(t, r.pool, child)
	r.seq++
	landed.DispatchStatus, landed.LastDispatchSeq = landed.Status, r.seq
	seedIssue(t, r.pool, *landed)

	r.seq++
	mustSpend(t, "the removal of the link of "+linkedPR, r.apply("unlinked-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq)))
	stillOpen(t, r.pool, child, phase.Verifying, "the removal of the link of "+linkedPR)
	r.at(4 * time.Hour)
	r.owner(t, child, record.DoneStatus)
	if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Done || issue.Status != record.DoneStatus {
		t.Fatalf("after the owning architect's done once nothing links %s, %s stands in %s at %s, want done", linkedPR, child, issue.Phase, issue.Status)
	}
	if messages := messageBodies(t, r.pool); !slices.ContainsFunc(messages, func(body string) bool { return strings.HasPrefix(body, closed) }) {
		t.Fatalf("messages = %q, want one that starts %q", messages, closed)
	}
}

func TestAClosePastTheChecksPublishesTheClosedWaitAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		close func(rig *waitRig)
	}{
		{name: "the owning architect's done", close: func(rig *waitRig) {
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: "session-architect", SessionProven: true})
		}},
		{name: "a person's done", close: func(rig *waitRig) {
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V",
				PersonActor: "a-person"})
		}},
		{name: "control: the close on its checks", close: func(rig *waitRig) {
			rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := mergedChildWithTwoArchitects(t)
			rig.ranOut(waitChild, string(record.OutboxKindCloseWaitPublish))
			if got := rig.rows(waitChild, string(record.OutboxKindCloseWaitPublish)); got != 0 {
				t.Fatalf("premise: %d close_wait_publish rows of %s after the earlier publication ran, want none", got, waitChild)
			}
			tc.close(rig)
			if got := rig.issue(waitChild); got.Phase != phase.Done {
				t.Fatalf("%s after the close stands in %s at %s, want phase done", waitChild, got.Phase, got.Status)
			}
			if stored := rig.stored(waitChild); stored.Closed == nil {
				t.Fatalf("the stored wait of %s after the close = %+v, want it closed", waitChild, stored)
			}
			if got := rig.rows(waitChild, string(record.OutboxKindCloseWaitPublish)); got != 1 {
				t.Fatalf("close_wait_publish rows of %s after the close = %d, want one: close-wait.md is written again with the close", waitChild, got)
			}
		})
	}
}

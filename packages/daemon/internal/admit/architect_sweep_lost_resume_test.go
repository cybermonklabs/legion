package admit

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The resume of a root a person answered raises its architect's entry and writes, as the work of
// that entry, the task that names the answer: which ask or which review, and where to read it
// (workflow.Engine.ResumeAwaitedRoot). When that resume's start row is lost, the sweep sends the
// entry again, and the work of the entry is the answer: an architect sent a task that does not
// name it has lost the work it owes (dispatch://INFRA-2614, R4, and the architect's reading at
// dispatch://INFRA-2614/comment/03dd9487-b44d-4508-bc0e-268fe951b17e). The sweep's start is the
// resume's own, built from the wait the row keeps, so it is read here as its send renders it
// (startText).
//
// The task sent again says nothing false of the root either. Its architect has run in this
// generation, so the first act (a spec to write and children to file) is not what it owes (R3),
// and a person's answer stands on the root, so "no message is coming" is false of it.
//
// Replies and closed questions both carry the person's answer on the new entry.
func TestTheArchitectSweepResendsWhatALostResumeCarried(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	for _, tc := range []struct {
		name    string
		waiting record.Awaiting
		answer  intake.Fact
		// names is what the task sent again must say: the ask or the review the person answered.
		names []string
	}{
		{name: "a closed question", waiting: record.Awaiting{Ask: "ask-q", Since: seqMark(10)},
			answer: answeredBy("ask-q", 11), names: []string{"ask-q"}},
		{name: "a reply on the question", waiting: record.Awaiting{Ask: "ask-q", Since: seqMark(10)},
			answer: intake.DispatchAskReply{Key: root, Ask: "ask-q", WaitingOn: "agent", Actor: alice, Mark: seqMark(11)},
			names:  []string{"ask-q", "replied"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			awaitingRoot(t, pool, tc.waiting)
			putArchitectRow(t, pool, root, seededEntry, handedBackAt)
			token := putWorkerClaim(t, pool, root, root, claim.RoleArchitect, 1, supervise.StateIdle, "")
			markGivenEntry(t, pool, token, seededEntry)

			applyFact(t, pool, admission, "answer", tc.answer)
			if got := issue(t, pool, root); got.Phase != phase.Admitted || got.Awaiting != nil {
				t.Fatalf("%s after the person's answer stands in %s waiting on %+v, want it resumed at admitted", root, got.Phase, got.Awaiting)
			}
			resumed := architectRow(t, pool, root)
			for _, want := range tc.names {
				if !strings.Contains(resumed.EntryTask, want) {
					t.Fatalf("the resume's own task %q does not name %q, so this case proves nothing", resumed.EntryTask, want)
				}
			}

			// The lane finishes the resume's start row without the task reaching the claim, and the
			// sweep is the one thing left that sends the raised entry's work.
			runStart(t, pool, root)
			applySweep(t, pool, admission, "resume-lost")
			starts := architectStartsOf(t, pool, root)
			if len(starts) != 1 || starts[0].Entry != resumed.Entry {
				t.Fatalf("the architect starts of %s after the sweep = %+v, want one at the entry %d the resume raised", root, starts, resumed.Entry)
			}
			sent := startText(t, pool, root, config.DesignGateRootIssues, starts[0])
			for _, want := range tc.names {
				if !strings.Contains(sent, want) {
					t.Errorf("the task sent again for entry %d is %q; it does not name %q, which the resume's own task %q named: "+
						"the answer is the work this entry owes", resumed.Entry, sent, want, resumed.EntryTask)
				}
			}
			for _, untrue := range []string{workflow.ArchitectDecompositionLabel, "no message is coming"} {
				if strings.Contains(sent, untrue) {
					t.Errorf("the task sent again for entry %d is %q; it holds %q, which is false of a root whose architect has run "+
						"and whose person's answer stands", resumed.Entry, sent, untrue)
				}
			}
		})
	}
}

// When the answer resumes a root with a completed design, the same pass starts its first
// phase. The sweep still owes the architect its entry if the resume's start never reached it.
func TestTheArchitectSweepResendsALostResumeOfARootTheAnswerPromotedPastAdmitted(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	awaitingRoot(t, pool, record.Awaiting{Ask: "ask-q", Since: seqMark(10)})
	seedWorkStart(t, pool, root, 1, fixedNow)
	putArchitectRow(t, pool, root, seededEntry, handedBackAt)
	token := putWorkerClaim(t, pool, root, root, claim.RoleArchitect, 1, supervise.StateIdle, "")
	markGivenEntry(t, pool, token, seededEntry)

	applyFact(t, pool, admission, "answered", answeredBy("ask-q", 11))

	if got := issue(t, pool, root); got.Phase != phase.Planning || got.Awaiting != nil {
		t.Fatalf("%s after the answer stands in %s waiting on %+v, want it resumed and promoted to planning in the same pass",
			root, got.Phase, got.Awaiting)
	}
	resumed := architectRow(t, pool, root)
	if resumed.Entry != seededEntry+1 || resumed.EntryAwaiting == nil || resumed.EntryAwaiting.AnsweredBy != record.AnsweredByAsk ||
		!strings.Contains(resumed.EntryTask, "ask-q") {
		t.Fatalf("the architect row of %s after the resume = entry %d carrying %q, keeping the wait %+v; want entry %d naming ask-q",
			root, resumed.Entry, resumed.EntryTask,
			resumed.EntryAwaiting, seededEntry+1)
	}
	if starts := architectSweepStarts(t, pool, root); len(starts) != 1 || starts[0].entry != resumed.Entry {
		t.Fatalf("the architect starts of %s after the resume = %+v, want the one of entry %d the resume queued", root, starts, resumed.Entry)
	}

	// The resume's start row is lost: nothing of it reaches the claim, which stands at the entry
	// the wait began on.
	if _, err := pool.Exec(context.Background(), `delete from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2`, root, string(claim.RoleArchitect)); err != nil {
		t.Fatalf("delete the architect start of %s: %v", root, err)
	}
	if starts := architectSweepStarts(t, pool, root); len(starts) != 0 {
		t.Fatalf("the architect starts of %s after the delete = %+v, want none", root, starts)
	}

	applySweep(t, pool, admission, "resume-lost-past-admitted")

	starts := architectSweepStarts(t, pool, root)
	if len(starts) != 1 || starts[0].entry != resumed.Entry {
		t.Fatalf("the architect starts of %s after the sweep = %+v, want one at the entry %d the resume raised: the resume's work "+
			"is owed to the architect of a root in planning as much as at admitted", root, starts, resumed.Entry)
	}
	if requests := architectStartsOf(t, pool, root); len(requests) != 1 || requests[0].Task != "" ||
		!sameWait(requests[0].Awaiting, *resumed.EntryAwaiting) {
		t.Errorf("the start sent again for entry %d = %+v, want the resume's own: no text and the wait %+v the row keeps", resumed.Entry,
			requests, *resumed.EntryAwaiting)
	} else if sent := startText(t, pool, root, config.DesignGateRootIssues, requests[0]); sent != resumed.EntryTask {
		t.Errorf("the task sent again for entry %d, rendered as its send renders it, is %q, want the resume's own %q: the answer is the "+
			"work this entry owes, and nothing the resume read has moved since", resumed.Entry, sent, resumed.EntryTask)
	}

	applySweep(t, pool, admission, "resume-lost-past-admitted-again")

	if again := architectSweepStarts(t, pool, root); len(again) != 1 || again[0] != starts[0] {
		t.Fatalf("the architect starts of %s after a second sweep = %+v, want only the %+v the first wrote: that row is still on its way",
			root, again, starts[0])
	}
}

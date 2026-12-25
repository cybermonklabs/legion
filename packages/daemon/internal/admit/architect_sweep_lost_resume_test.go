package admit

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheArchitectSweepResendsWhatALostResumeCarried(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	for _, tc := range []struct {
		name    string
		waiting record.Awaiting
		answer  intake.Fact
		names   []string
	}{
		{name: "a question", waiting: record.Awaiting{Ask: "ask-q", Since: seqMark(10)},
			answer: answeredBy("ask-q", 11), names: []string{"ask-q"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			awaitingRoot(t, pool, tc.waiting)
			putArchitectRow(t, pool, root, seededEntry, handedBackAt)
			token := putWorkerClaim(t, pool, root, root, claim.RoleArchitect, 1, supervise.StateIdle, "")
			markGivenEntry(t, pool, token, seededEntry)

			applyFact(t, pool, admission, "answer", tc.answer)
			if got := issue(t, pool, root); got.Phase != phase.Planning || got.Awaiting != nil {
				t.Fatalf("%s after the person's answer stands in %s waiting on %+v, want it resumed into its first phase", root, got.Phase, got.Awaiting)
			}
			resumed := architectRow(t, pool, root)
			for _, want := range tc.names {
				if !strings.Contains(resumed.EntryTask, want) {
					t.Fatalf("the resume's own task %q does not name %q, so this case proves nothing", resumed.EntryTask, want)
				}
			}

			runStart(t, pool, root)
			applySweep(t, pool, admission, "resume-lost")
			starts := architectStartsOf(t, pool, root)
			if len(starts) != 1 || starts[0].Entry != resumed.Entry {
				t.Fatalf("the architect starts of %s after the sweep = %+v, want one at the entry %d the resume raised", root, starts, resumed.Entry)
			}
			sent := startText(t, pool, root, starts[0])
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

func TestTheArchitectSweepResendsALostResumeOfARootTheAnswerPromotedPastAdmitted(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	awaitingRoot(t, pool, record.Awaiting{Ask: "ask-q", Since: seqMark(10)})
	putArchitectRow(t, pool, root, seededEntry, handedBackAt)
	token := putWorkerClaim(t, pool, root, root, claim.RoleArchitect, 1, supervise.StateIdle, "")
	markGivenEntry(t, pool, token, seededEntry)

	applyFact(t, pool, admission, "answer", answeredBy("ask-q", 11))

	if got := issue(t, pool, root); got.Phase != phase.Planning || got.Awaiting != nil {
		t.Fatalf("%s after the answer stands in %s waiting on %+v, want it resumed and promoted to planning in the same pass: the case's premise",
			root, got.Phase, got.Awaiting)
	}
	resumed := architectRow(t, pool, root)
	if resumed.Entry != seededEntry+1 || resumed.EntryAwaiting == nil || resumed.EntryAwaiting.AnsweredBy != record.AnsweredByAsk ||
		!strings.Contains(resumed.EntryTask, "ask-q") {
		t.Fatalf("the architect row of %s after the resume = entry %d carrying %q, keeping the wait %+v; want entry %d carrying the resume's "+
			"own task, which names the answered ask, beside the answer's wait", root, resumed.Entry, resumed.EntryTask,
			resumed.EntryAwaiting, seededEntry+1)
	}
	if starts := architectSweepStarts(t, pool, root); len(starts) != 1 || starts[0].entry != resumed.Entry {
		t.Fatalf("the architect starts of %s after the resume = %+v, want the one of entry %d the resume queued", root, starts, resumed.Entry)
	}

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
	} else if sent := startText(t, pool, root, requests[0]); sent != resumed.EntryTask {
		t.Errorf("the task sent again for entry %d, rendered as its send renders it, is %q, want the resume's own %q: the answer is the "+
			"work this entry owes, and nothing the resume read has moved since", resumed.Entry, sent, resumed.EntryTask)
	}

	applySweep(t, pool, admission, "resume-lost-past-admitted-again")

	if again := architectSweepStarts(t, pool, root); len(again) != 1 || again[0] != starts[0] {
		t.Fatalf("the architect starts of %s after a second sweep = %+v, want only the %+v the first wrote: that row is still on its way",
			root, again, starts[0])
	}
}

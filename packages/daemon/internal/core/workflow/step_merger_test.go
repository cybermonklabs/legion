package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestStepMerger(t *testing.T) {
	t.Parallel()
	for _, c := range mergerSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

// mergerSubject is the obligation subject of the merger's task of its first entry.
const mergerSubject = "LEG-7/a/6/merger/1"

// mergedOnce is verifying once the merger's completion at 200 is taken: the issue owes it no more,
// its receipt is kept, and the close was asked to be judged again by effect 1.
func mergedOnce() State {
	return with(verifying(), func(s *State) {
		s.Applied = []Applied{{Key: "merger"}}
		s.Rows = append(s.Rows, Row{Task: "a", Place: 6, Role: Merger, Claim: cMerger, Commit: "m1", Summary: "merged", Completed: 200})
		s.MovedAt = 200
		s.MergerOwed = false
		s.Receipts = []MergerReceipt{{Claim: cMerger, Commit: "m1", Generation: 3, Entry: 1}}
		s.LastEffect = 1
	})
}

// mergerRepeat is the merger's completion at commit sent again from its claim, which serves no run
// of the issue at generation, holding what holds says.
func mergerRepeat(generation int64, commit, holds string) Report {
	r := mergerReport()
	r.Key, r.Generation, r.Serving, r.Entry, r.Commit, r.ClaimHolds = "merger-again", generation, 0, 0, commit, holds
	return r
}

func holdsNoTask(generation int64, p Phase) string {
	return fmt.Sprintf("this claim holds no task at all, and %s is on generation %d in %s", issueKey, generation, p)
}

func noRunAnswer(holds string, generation int64, p Phase) string {
	return fmt.Sprintf("this completion belongs to no run of %s: %s; nothing was recorded. Push nothing further, end this turn without completing and tell the architect; if the daemon queues this claim a generation-%d %s task (none may: this run's phase can be another claim's) and its work and handoff are already done, call the same handoff_complete in that task's turn, and never redo the work or write a second handoff",
		issueKey, holds, generation, p)
}

func alreadyRecordedAnswer(generation int64) string {
	return fmt.Sprintf("this completion of %s was already received: the daemon recorded it as the merger's completion of generation %d; this call changed nothing",
		issueKey, generation)
}

func judgeClose(id core.EffectID) Effect {
	return Effect{ID: id, Kind: EffectJudgeClose}
}

func mergerSequences() []sequence {
	verifyingOwed := with(verifying(), func(s *State) {
		s.Owed = []Owed{{Effect: 1, Claim: cMerger, Task: "a", Place: 6, Role: Merger, Entry: 1}}
		s.LastEffect = 1
	})
	atEntry2 := with(verifying(), func(s *State) { s.Runs[len(s.Runs)-1].Entry = 2 })
	noEntry := mergerReport()
	noEntry.Key, noEntry.Entry = "merger-no-entry", 0
	// changed is LEG-7 once its next change started: generation 4, its task admitted with nothing
	// run yet, and the receipt of generation 3's merger completion kept.
	changed := State{Issue: issueKey, Tree: treeKey, Generation: 4, Owner: owner,
		Tasks:    []Task{{ID: "a", Line: line(), State: TaskRunning}},
		Receipts: []MergerReceipt{{Claim: cMerger, Commit: "m1", Generation: 3, Entry: 1}}}
	const earlierWords = "this completion belongs to no run of LEG-7: the daemon already recorded it as the merger's completion of generation 3, and LEG-7 is now on generation 4; nothing was recorded. That completion stands: end this turn without completing, and do not send it again"
	// reverified is LEG-7 in verifying again once its next change, generation 4, merged: its merger's
	// completion is owed again, and generation 3's receipt is the only one kept.
	reverified := with(mergedOnce(), func(s *State) {
		s.Generation = 4
		s.MergerOwed = true
	})
	const testerHolds = "the task this claim holds (LEG-7/tester/t-2) is the reviewing phase's, and LEG-7 is in testing"
	noRunTester := testerReport(func(r *Report) {
		r.Serving, r.Record, r.Version, r.ClaimHolds = 0, "", 0, testerHolds
	})
	closed := with(mergedOnce(), func(s *State) { s.Tasks[0].State = TaskDone })
	remerged := with(mergedOnce(), func(s *State) {
		s.Generation = 4
		s.Receipts = append(s.Receipts, MergerReceipt{Claim: cMerger, Commit: "m1", Generation: 4, Entry: 2})
	})
	// atMerge is task a running at its merge, its merger owed its first entry, with no pull request of
	// its own while the record holds the issue's open pull request, another task's under several merges,
	// and a read of its branch that found nothing its base lacks (BranchClear); atMergeNoPull holds no
	// pull request at all; atMergeOwn holds a's own open pull request.
	atMerge := with(retroOwesMerger(atRetro()), func(s *State) { s.Tasks[0].BranchClear = true })
	atMergeNoPull := with(atMerge, func(s *State) { s.PullRequest = PullRequest{} })
	atMergeOwn := with(atMerge, func(s *State) {
		s.Tasks[0].PullState, s.Tasks[0].PullHead = s.PullRequest.State, s.PullRequest.Head
		s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = s.PullRequest.Repo, s.PullRequest.Number
	})
	// atMergeOwnClosed is atMergeOwn once a's own pull request closed without merging: a row of a's
	// own, whose branch holds a's commits.
	atMergeOwnClosed := with(atMergeOwn, func(s *State) { s.Tasks[0].PullState = PullRequestClosed })
	// o/l#3 and o/l#4 are pull requests the issue links. atMergeLinked is atMergeNoPull while #4 is
	// open, so its link holds the close; atMergeHeld while a link holds the close with no open row
	// (its read owed), so no pull request is in Linked; atMergeLinkedClosed while a linked pull request
	// is closed without merging; atMergeGate while a waits at its merge's gate.
	linked3 := PullRequest{State: PullRequestMerged, Head: "l3", Repo: "o/l", Number: 3}
	// linked3Off is linked3 merged into another issue's branch, which is no merge of the issue.
	linked3Off := linked3
	linked3Off.MergedIntoIssueBase = true
	linked4 := PullRequest{State: PullRequestOpen, Head: "l4", Repo: "o/l", Number: 4}
	atMergeLinked := with(atMergeNoPull, func(s *State) { s.Linked, s.CloseHeld = []PullRequest{linked4}, true })
	atMergeHeld := with(atMergeNoPull, func(s *State) { s.CloseHeld = true })
	atMergeLinkedClosed := with(atMergeNoPull, func(s *State) { s.LinkedClosed = true })
	atMergeGate := with(atMergeNoPull, func(s *State) { s.Tasks[0].Wait = WaitAttestation })
	// reported is start once the merger's completion at 400 is taken: its row completed and its owed
	// task closed by effect 7.
	reported := func(start State) State {
		return with(start, func(s *State) {
			s.Applied = []Applied{{Key: "merger"}, {Key: "retro"}}
			s.Rows = append(s.Rows, Row{Task: "a", Place: 6, Role: Merger, Claim: cMerger, Commit: "m1", Summary: "merged", Completed: 400})
			s.MovedAt = 400
			s.Owed = nil
			s.LastEffect = 7
		})
	}
	// finishedAt is start with a's merge finished by the step's last effect, last: a verifying at its
	// merge, the merger's completion owed where owed.
	finishedAt := func(start State, last core.EffectID, owed bool) State {
		return with(start, func(s *State) {
			s.Tasks[0].State = TaskVerifying
			s.MergerOwed = owed
			s.LastEffect = last
		})
	}
	finishMerge := func(id core.EffectID, merge PullRequestKey) Effect {
		return Effect{ID: id, Kind: EffectKind("finish_merge"), Step: StepRecord{Task: "a", Place: 6, Role: Merger}, Merge: merge}
	}
	pullOf := func(pr PullRequest, own bool) Event {
		return NewPullRequest(500, PullRequestEvent{Task: "a", PullRequest: pr, Own: own})
	}

	return []sequence{
		{
			name:    "the merger's completion at verifying closes its task's wait, keeps its receipt and has the close judged again",
			control: "the receipt is not kept; and, apart, the completion asks for no judge of the close",
			start:   verifyingOwed,
			steps: []step{
				{NewReport(200, mergerReport()), with(mergedOnce(), func(s *State) { s.LastEffect = 3 }),
					[]Effect{closeStep(2, mergerSubject, 1, core.Advanced), judgeClose(3)}},
			},
		},
		{
			name:    "the merger's completion that names no entry keeps its receipt at the entry of the merger's run",
			control: "the receipt takes the report's entry, not the run's",
			start:   atEntry2,
			steps: []step{
				{NewReport(200, noEntry), with(atEntry2, func(s *State) {
					s.Applied = []Applied{{Key: "merger-no-entry"}}
					s.Rows = append(s.Rows, Row{Task: "a", Place: 6, Role: Merger, Claim: cMerger, Commit: "m1", Summary: "merged", Completed: 200})
					s.MovedAt = 200
					s.MergerOwed = false
					s.Receipts = []MergerReceipt{{Claim: cMerger, Commit: "m1", Generation: 3, Entry: 2}}
					s.LastEffect = 1
				}), []Effect{judgeClose(1)}},
			},
		},
		{
			name:    "the merger's completion sent again from a claim that serves no run, taken in this generation, is refused already recorded, unspent",
			control: "the receipt is not read, so the repeat is refused for no run; and, apart, its refusal is spent",
			start:   mergedOnce(),
			steps: []step{
				{NewReport(300, mergerRepeat(3, "m1", holdsNoTask(3, Verifying))), refused(mergedOnce(), 2),
					[]Effect{refuse(2, 409, "HANDOFF_ALREADY_RECORDED", alreadyRecordedAnswer(3))}},
				{NewReport(400, mergerRepeat(3, "m1", holdsNoTask(3, Verifying))), refused(mergedOnce(), 3),
					[]Effect{refuse(3, 409, "HANDOFF_ALREADY_RECORDED", alreadyRecordedAnswer(3))}},
			},
		},
		{
			name:    "the merger's completion sent again after its next change started is refused naming both generations, unspent",
			control: "a receipt of an earlier generation is read as none; and, apart, its refusal is spent",
			start:   changed,
			steps: []step{
				{NewReport(300, mergerRepeat(4, "m1", holdsNoTask(4, Admitted))), refused(changed, 1),
					[]Effect{refuse(1, 409, "HANDOFF_NO_RUN", earlierWords)}},
				{NewReport(400, mergerRepeat(4, "m1", holdsNoTask(4, Admitted))), refused(changed, 2),
					[]Effect{refuse(2, 409, "HANDOFF_NO_RUN", earlierWords)}},
			},
		},
		{
			name:    "an earlier generation's merger completion sent again while the next change's merge waits in verifying is refused naming both generations",
			control: "a receipt of an earlier generation is answered as already recorded",
			start:   reverified,
			steps: []step{
				{NewReport(300, mergerRepeat(4, "m1", holdsNoTask(4, Verifying))), refused(reverified, 2),
					[]Effect{refuse(2, 409, "HANDOFF_NO_RUN", earlierWords)}},
			},
		},
		{
			name:    "a completion from a claim that serves no run is refused for no run, unspent, and applies once the claim serves the run",
			control: "a report that serves no run is judged as one of a stale generation; and, apart, the refusal of no run is spent",
			start:   atTesting(),
			steps: []step{
				{NewReport(200, noRunTester), refused(atTesting(), 1),
					[]Effect{refuse(1, 409, "HANDOFF_NO_RUN", noRunAnswer(testerHolds, 3, Testing))}},
				{NewReport(300, testerPass()), with(afterTesterPass(), func(s *State) {
					s.Rows[2].Completed = 300
					s.MovedAt = 300
					s.Owed[0].Effect = 2
					s.LastEffect = 5
				}), reviewerOwed(2)},
			},
		},
		{
			name:    "the merger's completion sent again after its task left verifying is refused for no run",
			control: "the receipt answers whatever the task stands at (the verifying test removed)",
			start:   closed,
			steps: []step{
				{NewReport(300, mergerRepeat(3, "m1", holdsNoTask(3, Done))), refused(closed, 2),
					[]Effect{refuse(2, 409, "HANDOFF_NO_RUN", noRunAnswer(holdsNoTask(3, Done), 3, Done))}},
			},
		},
		{
			name:    "of two receipts of the claim's completion at one commit, the newest answers",
			control: "the first receipt of the claim and commit answers, the oldest",
			start:   remerged,
			steps: []step{
				{NewReport(300, mergerRepeat(4, "m1", holdsNoTask(4, Verifying))), refused(remerged, 2),
					[]Effect{refuse(2, 409, "HANDOFF_ALREADY_RECORDED", alreadyRecordedAnswer(4))}},
			},
		},
		{
			name:    "a receipt of the claim's completion at another commit answers no completion at this one",
			control: "the receipt read ignores the commit",
			start:   mergedOnce(),
			steps: []step{
				{NewReport(300, mergerRepeat(3, "m2", holdsNoTask(3, Verifying))), refused(mergedOnce(), 2),
					[]Effect{refuse(2, 409, "HANDOFF_NO_RUN", noRunAnswer(holdsNoTask(3, Verifying), 3, Verifying))}},
			},
		},
		{
			name:    "the merger's completion at its task's merge with nothing left to merge is taken and finishes the merge",
			control: "the completion is taken and moves nothing, so no event moves the task from its merge; or it is refused; or the merger's completion stays owed though it came",
			start:   atMergeNoPull,
			steps: []step{
				{NewReport(400, mergerReport()), finishedAt(reported(atMergeNoPull), 8, false),
					[]Effect{closeStep(7, mergerSubject, 1, core.Advanced), finishMerge(8, PullRequestKey{})}},
			},
		},
		{
			name:    "the merger's completion at its task's merge while the record holds another task's open pull request and none of its own finishes the merge",
			control: "the finish reads the issue's pull request, another task's open one, in place of the task's own",
			start:   atMerge,
			steps: []step{
				{NewReport(400, mergerReport()), finishedAt(reported(atMerge), 8, false),
					[]Effect{closeStep(7, mergerSubject, 1, core.Advanced), finishMerge(8, PullRequestKey{})}},
			},
		},
		{
			name:    "the merger's completion at its task's merge while the task holds its own open pull request is taken and leaves the merge to that pull request",
			control: "the merger's completion finishes the merge whatever pull request the task holds",
			start:   atMergeOwn,
			steps: []step{
				{NewReport(400, mergerReport()), reported(atMergeOwn), []Effect{closeStep(7, mergerSubject, 1, core.Advanced)}},
			},
		},
		{
			name:    "the merger's completion at its task's merge while the task's own pull request is closed without merging is taken and finishes nothing",
			control: "the finish reads no own pull request open or merged, so the merge finishes with the task's commits on a closed pull request's branch",
			start:   atMergeOwnClosed,
			steps: []step{
				{NewReport(400, mergerReport()), reported(atMergeOwnClosed), []Effect{closeStep(7, mergerSubject, 1, core.Advanced)}},
			},
		},
		{
			name:    "the merger's completion at the merge of a task with no pull request of its own while a linked pull request is closed without merging is taken and finishes nothing",
			control: "the finish reads no linked pull request closed without merging, so the merge finishes with one its merger was told to merge unmerged",
			start:   atMergeLinkedClosed,
			steps: []step{
				{NewReport(400, mergerReport()), reported(atMergeLinkedClosed), []Effect{closeStep(7, mergerSubject, 1, core.Advanced)}},
			},
		},
		{
			name:    "a linked pull request's merge while another linked pull request is closed without merging finishes nothing",
			control: "the finish at a linked merge reads no linked pull request closed without merging",
			start:   atMergeLinkedClosed,
			steps:   []step{{pullOf(linked3, false), atMergeLinkedClosed, nil}},
		},
		{
			name:    "the merger's completion at the merge of a task with no pull request of its own while a linked pull request is open is taken and finishes nothing",
			control: "the finish reads no linked pull request, so the merge finishes with one still to merge",
			start:   atMergeLinked,
			steps: []step{
				{NewReport(400, mergerReport()), reported(atMergeLinked), []Effect{closeStep(7, mergerSubject, 1, core.Advanced)}},
			},
		},
		{
			name:    "the merger's completion at the merge of a task with no pull request of its own while a link holds the close with no open row is taken and finishes nothing",
			control: "the finish reads the open linked pull requests alone, not every link that holds the close",
			start:   atMergeHeld,
			steps: []step{
				{NewReport(400, mergerReport()), reported(atMergeHeld), []Effect{closeStep(7, mergerSubject, 1, core.Advanced)}},
			},
		},
		{
			name:    "a linked pull request's merge at the merge of a task with nothing else left to merge finishes the merge, its merger's start mooted and its completion owed",
			control: "a merge of a pull request that is not the task's own changes nothing; or the merger's start stays owed past the finish; or its completion is not owed though it never came",
			start:   atMergeNoPull,
			steps: []step{
				{pullOf(linked3, false), finishedAt(with(atMergeNoPull, func(s *State) { s.Owed, s.MovedAt = nil, 500 }), 8, true),
					[]Effect{mootStep(7, mergerSubject, 1, core.NoLongerWanted), finishMerge(8, PullRequestKey{Repo: "o/l", Number: 3})}},
			},
		},
		{
			name:    "a linked pull request's merge while another linked pull request is open finishes nothing",
			control: "the finish at a linked merge reads no other linked pull request",
			start:   atMergeLinked,
			steps:   []step{{pullOf(linked3, false), atMergeLinked, nil}},
		},
		{
			name:    "a linked pull request that opens at the merge of a task with no pull request of its own finishes nothing",
			control: "any event of a linked pull request finishes the merge, not its merge alone",
			start:   atMergeNoPull,
			steps:   []step{{pullOf(linked4, false), atMergeNoPull, nil}},
		},
		{
			name:    "a linked pull request's merge at the merge of a task that holds its own open pull request finishes nothing",
			control: "a linked merge finishes the merge whatever pull request the task holds",
			start:   atMergeOwn,
			steps:   []step{{pullOf(linked3, false), atMergeOwn, nil}},
		},
		{
			name:    "a linked pull request's merge while the task waits at its merge's gate finishes nothing",
			control: "a linked merge finishes the merge of a task its gate holds, before any merger",
			start:   atMergeGate,
			steps:   []step{{pullOf(linked3, false), atMergeGate, nil}},
		},
		{
			name:    "a linked pull request's merge into another issue's branch at the merge of a task with nothing else left to merge finishes nothing",
			control: "a linked merge finishes the merge whatever base it merged into, so the issue verifies work that is not on main",
			start:   atMergeNoPull,
			steps:   []step{{pullOf(linked3Off, false), atMergeNoPull, nil}},
		},
	}
}

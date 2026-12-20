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
	// its own while the record holds the issue's open pull request, another task's under several merges;
	// atMergeNoPull holds no pull request at all; atMergeOwn holds a's own open pull request.
	atMerge := retroOwesMerger(atRetro())
	atMergeNoPull := with(atMerge, func(s *State) { s.PullRequest = PullRequest{} })
	atMergeOwn := with(atMerge, func(s *State) {
		s.Tasks[0].PullState, s.Tasks[0].PullHead = s.PullRequest.State, s.PullRequest.Head
		s.Tasks[0].PullRepo, s.Tasks[0].PullNumber = s.PullRequest.Repo, s.PullRequest.Number
	})
	const noPullWords = "the record holds no pull request of task a of LEG-7, so this completion of its merge has no merge to report: open the pull request of that work from its task's branch and complete the merge again, or, where that branch holds nothing main lacks, tell the architect; nothing was recorded"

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
			name:    "the merger's completion at its task's merge while the record holds no pull request of it is refused, unspent, and its task stays owed to it",
			control: "the completion is taken with no merge to report, its owed task closed, so no merged event moves the task; and, apart, the refusal is spent",
			start:   atMergeNoPull,
			steps: []step{
				{NewReport(400, mergerReport()), refused(atMergeNoPull, 7),
					[]Effect{refuse(7, 409, "MERGE_NO_PULL_REQUEST", noPullWords)}},
			},
		},
		{
			name:    "the merger's completion at its task's merge while the record holds another task's open pull request and none of its own is refused, unspent",
			control: "rule 16a reads the issue's pull request, so another task's open pull request lets the completion be taken with no merge to report",
			start:   atMerge,
			steps: []step{
				{NewReport(400, mergerReport()), refused(atMerge, 7),
					[]Effect{refuse(7, 409, "MERGE_NO_PULL_REQUEST", noPullWords)}},
			},
		},
		{
			name:    "the merger's completion at its task's merge while the task holds its own open pull request is taken and closes its owed task",
			control: "the merger's completion at its merge is refused whatever pull request the task holds",
			start:   atMergeOwn,
			steps: []step{
				{NewReport(400, mergerReport()), with(atMergeOwn, func(s *State) {
					s.Applied = []Applied{{Key: "merger"}, {Key: "retro"}}
					s.Rows = append(s.Rows, Row{Task: "a", Place: 6, Role: Merger, Claim: cMerger, Commit: "m1", Summary: "merged", Completed: 400})
					s.MovedAt = 400
					s.Owed = nil
					s.LastEffect = 7
				}), []Effect{closeStep(7, mergerSubject, 1, core.Advanced)}},
			},
		},
	}
}

package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestStepMergeFinish(t *testing.T) {
	t.Parallel()
	for _, c := range mergeFinishSequences() {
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

// mergeFinishSequences is the finish of the merge of a task with no pull request of its own
// (settleMergeFinish), by each of its three callers: the merger's report, the merge of a pull
// request the issue links, and the settle. Each finishes only where the merge has what finishes it
// (the merger's report taken, or a linked merge to main), nothing holds the close, and a read of the
// task's branch found nothing its base lacks at the head the daemon last heard (BranchClear); where
// a read found the branch ahead of its base at that head (BranchAhead), it tells the merger and the
// owner once for that head (tellBranchAhead) and asks no read; where only that read is missing, it
// asks the read (read_branch) and finishes nothing.
func mergeFinishSequences() []sequence {
	// atMerge is task a running at its merge, its merger owed its first entry (effect 1), with no
	// pull request of its own and none the record holds for the event.
	atMerge := with(retroOwesMerger(atRetro()), func(s *State) { s.PullRequest = PullRequest{} })
	clear := func(start State) State { return with(start, func(s *State) { s.Tasks[0].BranchClear = true }) }
	// reported is start once the merger's completion at 400 was taken: its row completed and its owed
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
	// finished is start with a's merge finished at at by the step's last effect, last: a verifying
	// at its merge, the merger's completion owed where owed.
	finished := func(start State, at core.Time, last core.EffectID, owed bool) State {
		return with(start, func(s *State) {
			s.Tasks[0].State = TaskVerifying
			s.MergerOwed = owed
			s.MovedAt = at
			s.LastEffect = last
		})
	}
	asked := func(start State, last core.EffectID) State {
		return with(start, func(s *State) { s.LastEffect = last })
	}
	readBranch := func(id core.EffectID) Effect {
		return Effect{ID: id, Kind: EffectKind("read_branch"), Step: StepRecord{Task: "a", Place: 6, Role: Merger}}
	}
	finishMerge := func(id core.EffectID, merge PullRequestKey) Effect {
		return Effect{ID: id, Kind: EffectKind("finish_merge"), Step: StepRecord{Task: "a", Place: 6, Role: Merger}, Merge: merge}
	}
	linked3 := PullRequest{State: PullRequestMerged, Head: "l3", Repo: "o/l", Number: 3}
	linkedMerge := NewPullRequest(500, PullRequestEvent{Task: "a", PullRequest: linked3})
	merged := reported(atMerge)
	mergedClear := clear(merged)
	// ahead is merged once a read found a's branch, legion/LEG-7.a, ahead of main at b1, and
	// aheadTold is start once that was told at the step's last effect, last, under the key of head.
	ahead := with(merged, func(s *State) {
		s.Tasks[0].BranchAhead = BranchAhead{Head: "b1", Branch: "legion/LEG-7.a", Base: "main"}
	})
	aheadTold := func(start State, last core.EffectID, heads ...string) State {
		return with(start, func(s *State) {
			for _, head := range heads {
				s.Told = append(s.Told, Told{Kind: ToldBranchAhead, Key: fmt.Sprintf("%s:%d:a:%s", s.Issue, s.Generation, head)})
			}
			s.LastEffect = last
		})
	}
	aheadWords := "The branch legion/LEG-7.a holds commits main lacks, and task a has no pull request of its own. " +
		"Open the pull request of that branch onto main and merge it; the merge of a finishes when that pull request merges."
	tellsAhead := func(message, notice core.EffectID) []Effect {
		return []Effect{{ID: message, Kind: EffectRoleMessage, Message: Message{To: cMerger, Role: Merger, Body: aheadWords}},
			{ID: notice, Kind: EffectNotice, Notice: Notice{To: merged.Owner, Kind: NoticePullRequestMissing, Task: "a", Place: 6, Why: aheadWords}}}
	}
	toldB1 := aheadTold(ahead, 9, "b1")
	atB2 := with(toldB1, func(s *State) { s.Tasks[0].BranchAhead.Head = "b2" })

	return []sequence{
		{
			name:    "the merger's completion at the merge of a task with no pull request of its own whose branch has no clear read asks that read and finishes nothing",
			control: "the completion finishes the merge with no read of the task's branch, so a commit there that main lacks is lost",
			start:   atMerge,
			steps: []step{
				{NewReport(400, mergerReport()), asked(merged, 8), []Effect{closeStep(7, mergerSubject, 1, core.Advanced), readBranch(8)}},
			},
		},
		{
			name:    "a settle after the merger's completion finishes the merge once a read of the task's branch is clear",
			control: "only the merger's report finishes the merge, so a report a hold kept from finishing is never taken again",
			start:   mergedClear,
			steps: []step{
				{NewSettle(500), finished(mergedClear, 500, 8, false), []Effect{finishMerge(8, PullRequestKey{})}},
			},
		},
		{
			name:    "a settle after the merger's completion asks the read of the task's branch where none is clear",
			control: "the settle asks no read, so a merge that waits for one waits for ever",
			start:   merged,
			steps: []step{
				{NewSettle(500), asked(merged, 8), []Effect{readBranch(8)}},
			},
		},
		{
			name:    "a settle after the merger's completion where a read found the task's branch ahead tells its merger and the owner once and asks no read",
			control: "an ahead branch asks the read again, tells nobody, or tells at every settle: the merge waits with no next move, or the merger and the owner hear it again and again",
			start:   ahead,
			steps: []step{
				{NewSettle(500), toldB1, tellsAhead(8, 9)},
				unchanged(600, toldB1),
			},
		},
		{
			name:    "the merger's completion where a read found the task's branch ahead tells its merger and the owner and asks no read",
			control: "the completion asks the read of a branch a read found ahead at the last head heard",
			start:   with(atMerge, func(s *State) { s.Tasks[0].BranchAhead = ahead.Tasks[0].BranchAhead }),
			steps: []step{
				{NewReport(400, mergerReport()), toldB1, append([]Effect{closeStep(7, mergerSubject, 1, core.Advanced)}, tellsAhead(8, 9)...)},
			},
		},
		{
			name:    "a settle where a read found the task's branch ahead at a new head after a push tells its merger and the owner once more",
			control: "the told mark of one head keeps the merger and the owner from hearing of commits a later push added",
			start:   atB2,
			steps: []step{
				{NewSettle(600), aheadTold(atB2, 11, "b2"), tellsAhead(10, 11)},
				unchanged(700, aheadTold(atB2, 11, "b2")),
			},
		},
		{
			name:    "a settle after the merger's completion while a link holds the close finishes and asks nothing",
			control: "the settle's finish reads no hold of the close",
			start:   with(mergedClear, func(s *State) { s.CloseHeld = true }),
			steps:   []step{unchanged(500, with(mergedClear, func(s *State) { s.CloseHeld = true }))},
		},
		{
			name:    "a settle after the merger's completion while a linked pull request closed without merging finishes and asks nothing",
			control: "the settle's finish reads no linked pull request that ended unmerged",
			start:   with(mergedClear, func(s *State) { s.LinkedClosed = true }),
			steps:   []step{unchanged(500, with(mergedClear, func(s *State) { s.LinkedClosed = true }))},
		},
		{
			name:    "a settle while the merger has not reported and no linked pull request merged finishes and asks nothing",
			control: "the settle finishes a merge nothing finished: no report of the merger and no linked merge",
			start:   clear(atMerge),
			steps:   []step{unchanged(500, clear(atMerge))},
		},
		{
			name:    "a settle where a pull request the issue links merged to main finishes the merge, its merger's start mooted and its completion owed",
			control: "the settle reads the merger's report alone, not the merge of the issue's linked pull requests",
			start:   clear(with(atMerge, func(s *State) { s.LinkedMerged = true })),
			steps: []step{
				{NewSettle(500), finished(with(clear(atMerge), func(s *State) {
					s.LinkedMerged = true
					s.Owed = nil
				}), 500, 8, true), []Effect{mootStep(7, mergerSubject, 1, core.NoLongerWanted), finishMerge(8, PullRequestKey{})}},
			},
		},
		{
			name:    "a settle where a linked pull request merged but the task's branch has no clear read asks the read and leaves the merger owed",
			control: "the linked-only finish needs no read of the task's branch",
			start:   with(atMerge, func(s *State) { s.LinkedMerged = true }),
			steps: []step{
				{NewSettle(500), asked(with(atMerge, func(s *State) { s.LinkedMerged = true }), 7), []Effect{readBranch(7)}},
			},
		},
		{
			name:    "a linked pull request's merge at the merge of a task whose branch has no clear read asks the read and finishes nothing",
			control: "the linked merge finishes the merge with no read of the task's branch",
			start:   atMerge,
			steps: []step{
				{linkedMerge, asked(atMerge, 7), []Effect{readBranch(7)}},
			},
		},
		{
			name:    "a settle of an issue out of the workflow finishes no merge and asks no read",
			control: "the settle finishes the merge of an issue that left the workflow",
			start:   with(mergedClear, func(s *State) { s.OutOfWorkflow = true }),
			steps:   []step{unchanged(500, with(mergedClear, func(s *State) { s.OutOfWorkflow = true }))},
		},
		{
			name:    "a settle while the task waits at its merge's gate finishes no merge and asks no read",
			control: "the settle finishes the merge of a task its gate holds",
			start:   with(mergedClear, func(s *State) { s.Tasks[0].Wait = WaitAttestation }),
			steps:   []step{unchanged(500, with(mergedClear, func(s *State) { s.Tasks[0].Wait = WaitAttestation }))},
		},
		{
			name:    "a settle where the task holds its own pull request finishes no merge and asks no read",
			control: "the settle finishes the merge of a task whose own pull request is its merger's to merge",
			start:   with(mergedClear, func(s *State) { s.Tasks[0].PullState = PullRequestOpen }),
			steps:   []step{unchanged(500, with(mergedClear, func(s *State) { s.Tasks[0].PullState = PullRequestOpen }))},
		},
	}
}

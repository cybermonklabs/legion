package workflow

import (
	"slices"
	"testing"
)

// S5 (INFRA-3570): whether a merge starts a merger, and so waits for the merger's one agent and
// reserves it while its merger works (D4), reads the pull request the task's run selected
// (selectedPull), the one the move into merging decides on (enterReady), never the task's
// branch-ranked row where the two differ. Task a stands at its merge, b's implementer passes into its
// merge, built as TestTwoMergesOfOnePlanShareTheirMergersAgentOneAtATime builds them, under both
// reads of occupancy. Each row's selection and branch rank disagree on whether the merge is stacked
// (merged into another issue's branch), so a guard that reads the branch rank answers each row the
// other way.
func TestTheMergersAgentFollowsTheSelectedPullRequest(t *testing.T) {
	t.Parallel()
	pass := Report{Key: "impl-b-pass", Claim: cImplB, Role: Implementer, Task: "b", Generation: 3, Serving: 3, Entry: 1,
		Commit: "b1", Record: "rec-impl-b", Version: 1, Body: implBody, Session: "s-impl-b"}
	open13 := MergeEntryPull{Known: true, Key: PullRequestKey{Repo: "o/r", Number: 13}, State: PullRequestOpen}
	stacked13 := MergeEntryPull{Known: true, Key: PullRequestKey{Repo: "o/r", Number: 13}, State: PullRequestMerged,
		MergedIntoIssueBase: true}
	open11 := MergeEntryPull{Known: true, Key: PullRequestKey{Repo: "o/r", Number: 11}, State: PullRequestOpen}
	stacked11 := MergeEntryPull{Known: true, Key: PullRequestKey{Repo: "o/r", Number: 11}, State: PullRequestMerged,
		MergedIntoIssueBase: true}
	// ranked sets t's branch-ranked row to the pull request of m, merged into another issue's branch
	// where stacked, else open.
	ranked := func(t *Task, m MergeEntryPull, stacked bool) {
		t.PullRepo, t.PullNumber, t.PullState, t.PullMergedIntoIssueBase = m.Key.Repo, m.Key.Number, PullRequestOpen, false
		if stacked {
			t.PullState, t.PullMergedIntoIssueBase = PullRequestMerged, true
		}
	}
	for _, row := range []struct {
		name string
		// a and b change the two tasks; aMerges keeps a's merger run given at its merge.
		a, b     func(*Task)
		aMerges  bool
		wantWait string
		wantOwed int
	}{
		{
			name:     "b selects an open pull request its branch ranks stacked: its merger waits for a's",
			b:        func(b *Task) { ranked(b, open13, true); b.DepartingPull = open13 },
			aMerges:  true,
			wantWait: WaitAgent,
		},
		{
			name:    "b selects a stacked pull request its branch ranks open: it stands at its merge with no merger",
			b:       func(b *Task) { ranked(b, stacked13, false); b.DepartingPull = stacked13 },
			aMerges: true,
		},
		{
			name:     "a stands on a selected stacked pull request its branch ranks open: it reserves no agent, so b's merger is owed at once",
			a:        func(a *Task) { ranked(a, stacked11, false); a.DepartingPull = stacked11 },
			wantOwed: 1,
		},
		{
			name:     "a stands on a selected open pull request its branch ranks stacked: its merger holds the agent, so b waits",
			a:        func(a *Task) { ranked(a, open11, true); a.DepartingPull = open11 },
			aMerges:  true,
			wantWait: WaitAgent,
		},
	} {
		for _, known := range []bool{false, true} {
			name := row.name + "/occupancy from tasks"
			if known {
				name = row.name + "/occupancy with the record's running agents"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
					PullRequest: PullRequest{State: PullRequestOpen, Head: "b1", Repo: "o/r", Number: 13, Task: "b"},
					Tasks: []Task{
						{ID: "a", Line: mergeLine(cImplA), At: 2, State: TaskRunning, PassedHead: "a1"},
						{ID: "b", Line: mergeLine(cImplB), At: 1, State: TaskRunning, PullState: PullRequestOpen, PullHead: "b1",
							PullRepo: "o/r", PullNumber: 13},
					},
					Runs:       []Run{{Task: "b", Place: 1, Role: Implementer, Claim: cImplB, Entry: 1, Given: true}},
					LastEffect: 10,
				}
				if row.aMerges {
					s.Runs = append(s.Runs, Run{Task: "a", Place: 2, Role: Merger, Claim: cMerger, Entry: 1, Given: true})
				}
				if row.a != nil {
					row.a(&s.Tasks[0])
				}
				if row.b != nil {
					row.b(&s.Tasks[1])
				}
				if known {
					s.RunningAgentsKnown = true
					s.RunningAgents = []AgentOccupant{{Task: "a", Place: 2, ClaimAgent: cImplA}, {Task: "b", Place: 1, ClaimAgent: cImplB}}
				}
				next, effects := Step(s, NewReport(200, pass))
				b, _ := taskOf(next.Tasks, "b")
				if b.At != 2 || b.State != TaskRunning || b.Wait != row.wantWait || owesMergerTo(effects, "b") != row.wantOwed {
					t.Fatalf("b stands %s at %d waiting %q, its merger owed %d times; want it running at its merge 2 waiting %q, owed %d times",
						b.State, b.At, b.Wait, owesMergerTo(effects, "b"), row.wantWait, row.wantOwed)
				}
				if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge }) {
					t.Fatalf("a merge of no pull request merged to main was taken: %v", effectKinds(effects))
				}
			})
		}
	}
}

package workflow

import (
	"slices"
	"testing"
)

func TestOnlyNewWorkReplacesARerunStartAtMerge(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		owe     int64
		newWork bool
	}{
		{name: "new work supersedes entry 6 over run 5", owe: 6, newWork: true},
		{name: "base merge keeps entry 6 over run 5", owe: 6},
		{name: "base merge keeps the owe for run 5", owe: 5},
		{name: "base merge keeps the delivered run 5"},
	} {
		start := with(abAtMerge(abYes("h2")), func(s *State) {
			s.Tasks[0].Reruns = []int64{4}
			s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 5))
			s.PullRequest.MergerTold = "hold@h2"
			s.LastEffect = 9
			if c.owe != 0 {
				s.Owed = append(s.Owed, Owed{Effect: 9, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: c.owe})
			}
		})
		got, effects := rrStep(t, start, abChange(abGitHub("h3"), "synchronize", c.newWork))
		if c.newWork {
			if rrOwed(effects, Tester, 3) == 0 || len(rrOwedAt(got, Reviewer, 4)) != 0 ||
				!slices.Equal(got.Tasks[0].Reruns, []int64{3, 4}) || got.PullRequest.Approval.Yes {
				t.Errorf("%s: reruns=%v, owed=%+v, effects=%v; want the tester owed before the reviewer, with no approval",
					c.name, got.Tasks[0].Reruns, got.Owed, effectKinds(effects))
			}
		} else if !slices.Equal(got.Owed, start.Owed) || !slices.Equal(got.Runs, start.Runs) ||
			!slices.Equal(got.Tasks[0].Reruns, []int64{4}) || !got.PullRequest.Approval.Yes {
			t.Errorf("%s: reruns=%v, owed=%+v, runs=%+v, effects=%v; want the same reviewer start and approval",
				c.name, got.Tasks[0].Reruns, got.Owed, got.Runs, effectKinds(effects))
		}
	}
}

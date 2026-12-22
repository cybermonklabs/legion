package workflow

import (
	"reflect"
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
		} else if !slices.Equal(got.Owed, start.Owed) || !reflect.DeepEqual(got.Runs, start.Runs) ||
			!slices.Equal(got.Tasks[0].Reruns, []int64{4}) || !got.PullRequest.Approval.Yes {
			t.Errorf("%s: reruns=%v, owed=%+v, runs=%+v, effects=%v; want the same reviewer start and approval",
				c.name, got.Tasks[0].Reruns, got.Owed, got.Runs, effectKinds(effects))
		}
	}
}

func TestAReviewRerunAttestsAtItsOwnPlaceWithoutLeavingTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		proof int64
	}{
		{name: "the review step's proof records a pass", proof: 4},
		{name: "a proof of the merge place is refused", proof: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := abRerunOwed()
			start.Attests = true
			start.Tasks[0].Line[3].Attests = true
			start.Tasks[0].PassedHead = "h1"
			start.Evidence = []Attestation{{Task: "a", Attester: "a", Position: 4, Entry: 1, SourceHead: "h1",
				ReadHead: "h1", Verdict: VerdictPass, Report: "old-review"}}
			report := reviewerCompletion(VerdictPass)
			report.Entry, report.Record = 2, "new-review"
			report.Read = AttestationRead{Task: "a", Position: tc.proof, Entry: 2, Head: "h2", Inputs: []Input{{Key: "a", Head: "h1"}}}
			got, effects := Step(start, NewReport(200, report))
			if tc.proof == 6 {
				if refusal := refusalOf(effects); refusal != "ATTESTATION_STALE_READ: "+staleReadWords {
					t.Errorf("the proof of the merge place was not refused: %v", effects)
				}
				if !slices.Equal(got.Tasks[0].Reruns, []int64{4}) || !slices.Equal(got.Evidence, start.Evidence) {
					t.Errorf("the refusal changed the rerun or evidence: task=%+v, evidence=%+v", got.Tasks[0], got.Evidence)
				}
				return
			}
			want := []Attestation{{Task: "a", Attester: "a", Position: 4, Entry: 2, SourceHead: "h1",
				ReadHead: "h2", Verdict: VerdictPass, Report: "new-review"}}
			if !slices.Equal(got.Evidence, want) {
				t.Errorf("evidence after the rerun = %+v, want %+v", got.Evidence, want)
			}
			if task := got.Tasks[0]; task.At != 6 || len(task.Reruns) != 0 || !rrEndsAt(effects, 4) {
				t.Errorf("task after the rerun = %+v, effects = %v; want the review step passed with the task still at the merge", task, effects)
			}
		})
	}
}

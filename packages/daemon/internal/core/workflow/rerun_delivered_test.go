package workflow

import (
	"reflect"
	"slices"
	"strings"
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

func TestAnAttesterRerunningOnlyForCleanupCannotPassItsOwnPush(t *testing.T) {
	t.Parallel()
	const validator = "validator"
	const validatorClaim = issueKey + "/" + validator
	const testerPlace, reviewPlace, validatorPlace = 3, 4, 5

	s := with(atTesting(), func(s *State) {
		s.Attests = true
		s.PullRequest = abGitHub("h2")
		a := &s.Tasks[0]
		a.PullRepo, a.PullNumber, a.PullState, a.PullHead = "o/r", 7, PullRequestOpen, "h2"
		a.PassedHead, a.JoinedHead = "h2", "h2"
		a.Line = append(a.Line[:reviewPlace], LineStep{Phase: StepPhase, Role: validator, Claim: validatorClaim, Type: TypeTesting, Attests: true})
		a.Line[testerPlace-1].Attests, a.Line[reviewPlace-1].Attests = true, true
	})
	s, effects := rrStep(t, s, NewReport(200, testerPass()))
	if owe := rrOwed(effects, Reviewer, reviewPlace); owe != 0 && rrEndsAt(effects, testerPlace) {
		s, _ = rrStep(t, s, NewDelivered(210, owe))
	} else {
		t.Fatalf("the original tester did not pass h2 and start the reviewer: %v", effectKinds(effects))
	}
	s, effects = rrStep(t, s, NewReport(220, reviewerCompletion(VerdictPass)))
	if owe := rrOwed(effects, validator, validatorPlace); owe != 0 && rrEndsAt(effects, reviewPlace) {
		s, _ = rrStep(t, s, NewDelivered(230, owe))
	} else {
		t.Fatalf("the original reviewer did not pass h2 and start the validator: %v", effectKinds(effects))
	}

	// The validator is an independent testing role. It pushes the sole change since h2,
	// a cleanup allowed on its first run, and passes after reading that commit.
	s, _ = rrStep(t, s, NewPullRequest(240, PullRequestEvent{Task: "a", PullRequest: abGitHub("h3"), Cause: "synchronize", NewWork: true}))
	s.Tasks[0].PullHead = "h3" // The run adapter reads this from the updated pull request row.
	proved := []Input{{Key: "a", Head: "h2"}}
	pass := Report{Key: "validator-pass", Claim: validatorClaim, Role: validator, Task: "a", Generation: 3, Serving: 3,
		Entry: 1, Commit: "h3", Verdict: VerdictPass,
		Read: AttestationRead{Task: "a", Position: validatorPlace, Entry: 1, Head: "h3", Inputs: proved}}
	s, effects = rrStep(t, s, NewReport(250, pass))
	if !slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectReadForward && e.Forward == (ReadForward{Task: "a", From: "h2", To: "h3"})
	}) {
		t.Fatalf("the earlier passes need an exact comparison of h2 to h3: %v", effectKinds(effects))
	}
	s.Tasks[0].Forward = Forward{From: "h2", To: "h3"}
	s, starts := rrStep(t, s, NewSettle(251))
	effects = append(effects, starts...)
	owe := rrOwed(effects, Tester, testerPlace)
	evidence, found := evidenceOf(s.Evidence, "a", "a", validatorPlace)
	if !rrSpent(s, pass.Key) || !rrEndsAt(effects, validatorPlace) || !found || evidence.Verdict != VerdictPass ||
		evidence.SourceHead != "h2" || evidence.ReadHead != "h3" || owe == 0 ||
		s.Tasks[0].JoinedHead != "h3" || !slices.Equal(s.Tasks[0].Reruns, []int64{testerPlace, reviewPlace}) {
		t.Fatalf("the validator's cleanup pass did not make the earlier passes stale: evidence=%+v task=%+v effects=%v",
			evidence, s.Tasks[0], effectKinds(effects))
	}
	s, _ = rrStep(t, s, NewDelivered(260, owe))
	rerun, found := entryRun(s.Runs, "a", testerPlace, Tester)
	if !found || rerun.Entry != 2 || rerun.Claim != cTester || !rerun.Given || s.Tasks[0].State != TaskPassed {
		t.Fatalf("the stale tester must be working entry 2 on the passed task: run=%+v task=%+v", rerun, s.Tasks[0])
	}

	for _, tc := range []struct {
		name    string
		head    string
		body    string
		pushed  bool
		forward bool
	}{
		{name: "pushed_commit", head: "h4", body: `{"head":"h4","verdict":"pass"}`, pushed: true},
		{name: "same_head", head: "h3", body: `{"head":"h3","verdict":"pass"}`},
		{name: "forward_merge_of_main", head: "h4", body: `{"head":"h4","verdict":"pass"}`, forward: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := s
			if tc.pushed {
				start.PullRequest.Pushes = []Push{{Before: "h3", SHA: "h4"}}
			}
			if tc.forward {
				moved, effects := rrStep(t, start, NewPullRequest(265, PullRequestEvent{
					Task: "a", PullRequest: abGitHub("h4"), Cause: "synchronize", NewWork: false,
				}))
				current, _ := entryRun(moved.Runs, "a", testerPlace, Tester)
				if moved.PullRequest.Head != "h4" || current.Entry != rerun.Entry || rrOwed(effects, Tester, testerPlace) != 0 {
					t.Fatalf("the forward merge must keep the current tester run: head=%s run=%+v effects=%v",
						moved.PullRequest.Head, current, effectKinds(effects))
				}
				start = moved
			}
			report := testerPass()
			report.Key, report.Entry, report.Commit, report.Body = "tester-after-cleanup", 2, tc.head, tc.body
			report.Record = "rec-test-rerun"
			report.Read = AttestationRead{Task: "a", Position: testerPlace, Entry: 2, Head: tc.head, Inputs: proved}
			next, effects := Step(start, NewReport(270, report))
			if tc.pushed {
				// GitHub's push can reach the record before synchronize supersedes the run.
				// Neither the matching entry nor a valid ancestry read makes this pass legal.
				if len(effects) != 1 || effects[0].Kind != EffectRefuse || effects[0].Refuse.Status != 409 ||
					rrSpent(next, report.Key) || !reflect.DeepEqual(next.Rows, start.Rows) ||
					!slices.Equal(next.Evidence, start.Evidence) || !slices.Equal(next.Tasks[0].Reruns, start.Tasks[0].Reruns) {
					t.Fatalf("the tester's pass after pushing h4 from its cleanup-only start h3 must be refused without recording it: spent=%v effects=%+v",
						rrSpent(next, report.Key), effects)
				}
				return
			}
			kept, found := evidenceOf(next.Evidence, "a", "a", testerPlace)
			if refusalOf(effects) != "" || !rrSpent(next, report.Key) || !rrEndsAt(effects, testerPlace) ||
				!found || kept.Entry != 2 || kept.ReadHead != tc.head || kept.Verdict != VerdictPass ||
				!slices.Equal(next.Tasks[0].Reruns, []int64{reviewPlace}) || rrOwed(effects, Reviewer, reviewPlace) == 0 {
				t.Fatalf("the tester's pass at %s without its own push must start the stale reviewer: evidence=%+v reruns=%v effects=%+v",
					tc.head, kept, next.Tasks[0].Reruns, effects)
			}
		})
	}

	t.Run("ordinary_work_supersedes_the_cleanup_only_run", func(t *testing.T) {
		start, effects := rrStep(t, s, NewPullRequest(265, PullRequestEvent{
			Task: "a", PullRequest: abGitHub("h4"), Cause: "synchronize", NewWork: true,
		}))
		owe := rrOwed(effects, Tester, testerPlace)
		run, found := entryRun(start.Runs, "a", testerPlace, Tester)
		if owe == 0 || !found || run.Entry != 3 || run.Claim != cTester ||
			!slices.Equal(start.Tasks[0].Reruns, []int64{testerPlace, reviewPlace, validatorPlace}) {
			t.Fatalf("the ordinary push did not supersede the cleanup-only run: run=%+v task=%+v effects=%v",
				run, start.Tasks[0], effectKinds(effects))
		}
		start, _ = rrStep(t, start, NewDelivered(270, owe))
		start.PullRequest.Pushes = []Push{{Before: "h4", SHA: "h5"}}
		report := testerPass()
		report.Key, report.Entry, report.Commit, report.Body = "tester-after-ordinary-work", 3, "h5", `{"head":"h5","verdict":"pass"}`
		report.Record = "rec-test-ordinary-rerun"
		report.Read = AttestationRead{Task: "a", Position: testerPlace, Entry: 3, Head: "h5",
			Inputs: []Input{{Key: "a", Head: start.Tasks[0].PassedHead}}}
		next, effects := Step(start, NewReport(280, report))
		kept, found := evidenceOf(next.Evidence, "a", "a", testerPlace)
		if refusalOf(effects) != "" || !rrSpent(next, report.Key) || !rrEndsAt(effects, testerPlace) ||
			!found || kept.Entry != 3 || kept.ReadHead != "h5" || kept.Verdict != VerdictPass ||
			next.Tasks[0].State != TaskPassed || !slices.Equal(next.Tasks[0].Reruns, []int64{reviewPlace, validatorPlace}) {
			t.Fatalf("a rerun after ordinary work may pass its allowed cleanup: evidence=%+v task=%+v effects=%+v",
				kept, next.Tasks[0], effects)
		}
	})
}

func TestCleanupOnlyRerunAtMergeCannotPassItsOwnPush(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		cleanup, push bool
	}{
		{name: "attester_cleanup_with_push", cleanup: true, push: true},
		{name: "attester_cleanup_without_push", cleanup: true},
		{name: "ordinary_work_with_permitted_cleanup", push: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := with(abAtMerge(abGitHub("h3")), func(s *State) {
				s.Attests = true
				a := &s.Tasks[0]
				a.PullRepo, a.PullNumber, a.PullState, a.PullHead = "o/r", 7, PullRequestOpen, "h3"
				a.PassedHead, a.JoinedHead, a.Reruns = "h3", "h2", []int64{3, 4}
				a.Line[2].Attests, a.Line[3].Attests = true, true
				s.Runs = append(s.Runs, run(3, Tester, cTester, 2))
				if tc.cleanup {
					// The later reviewer passed the cleanup at h3 against implementation h2.
					// Scheduling the stale steps at the merge has since advanced PassedHead.
					s.Rows[3].Commit, s.Rows[3].Decision.Head = "h3", "h3"
					s.Evidence = []Attestation{{Task: "a", Attester: "a", Position: 4, Entry: 1,
						SourceHead: "h2", ReadHead: "h3", Verdict: VerdictPass}}
				}
				if tc.push {
					s.PullRequest.Pushes = []Push{{Before: "h3", SHA: "h4"}}
				}
			})
			report := testerPass()
			reportHead := "h3"
			if tc.push {
				reportHead = "h4"
			}
			report.Key, report.Entry, report.Commit = "tester-rerun-pass", 2, reportHead
			report.Body = `{"head":"` + reportHead + `"}`
			report.Read = AttestationRead{Task: "a", Position: 3, Entry: 2, Head: reportHead, Inputs: []Input{{Key: "a", Head: "h3"}}}
			next, effects := Step(s, NewReport(400, report))
			if tc.cleanup && tc.push {
				if !strings.HasPrefix(refusalOf(effects), "RERUN_CLEANUP_PUSH: ") || rrSpent(next, report.Key) ||
					!slices.Equal(next.Tasks[0].Reruns, []int64{3, 4}) {
					t.Fatalf("cleanup-only rerun at merge took its own push: refusal %q, spent %v, reruns %v",
						refusalOf(effects), rrSpent(next, report.Key), next.Tasks[0].Reruns)
				}
			} else if refusalOf(effects) != "" || !rrSpent(next, report.Key) || !rrEndsAt(effects, 3) {
				t.Fatalf("a legal rerun pass did not end its step: %v", effects)
			}
		})
	}
}

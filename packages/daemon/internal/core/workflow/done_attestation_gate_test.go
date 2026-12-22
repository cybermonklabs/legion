package workflow

import (
	"slices"
	"testing"
)

// A historical record can hold a done input and a finished attester without a current
// attestation. Settling the merger's gate reopens the attester, not the input or the merge.
func TestSettlingAMergeGateWithStaleEvidenceOfADoneInput(t *testing.T) {
	t.Parallel()
	for _, direct := range []bool{true, false} {
		path := "through tester"
		needs := []string{"t"}
		if direct {
			path = "directly and through tester"
			needs = []string{"b", "t"}
		}
		for _, tc := range []struct {
			name, source string
			testerOnMain bool
		}{
			{"fresh", "hb", false}, {"stale", "old-hb", false}, {"missing", "", false},
			{"stale, tester on main", "old-hb", true}, {"missing, tester on main", "", true},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				read := []Input{{Key: "b", Head: "hb"}, {Key: "t", Head: "ht"}}
				var evidence []Attestation
				if tc.source != "" {
					evidence = []Attestation{{Task: "b", Attester: "t", Position: 1, Entry: 1, SourceHead: tc.source, ReadHead: "ht", Verdict: VerdictPass}}
				}
				if tc.source == "hb" {
					read = slices.Insert(read, 0, Input{Key: "attestation:b:t:1", Head: "ht"})
				}
				joined := slices.Clone(read)
				joined = slices.Insert(joined, len(joined)-1, Input{Key: "head:m", Head: "hm"})
				s := State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Attests: true,
					Tasks: []Task{
						doneInput("b", cImplB, "hb"),
						{ID: "m", Line: ownHeadMergeLine(), At: 1, State: TaskRunning, Needs: needs, Wait: WaitAttestation,
							PassedHead: "hm", JoinedHead: "hm", JoinedInputs: joined, PullState: PullRequestOpen, PullHead: "hm",
							ReadCompared: read, ReadComparedKnown: true},
						{ID: "t", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}, At: 1, State: TaskDone,
							Needs: []string{"b"}, AttestationTargets: []string{"b"}, PassedHead: "ht", PassedHeadOnMain: tc.testerOnMain, JoinedHead: "ht",
							JoinedInputs: []Input{{Key: "b", Head: "hb"}, {Key: "head:t", Head: "ht"}}},
					},
					Rows: []Row{{Task: "m", Place: 1, Role: Implementer, Commit: "hm", Completed: 1, Verdict: VerdictPass}},
					Runs: []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl", Entry: 1, Given: true}}, Evidence: evidence,
				}
				if m := taskIn(t, s, "m"); !passedHeadCurrent(s, m) {
					want, _ := readInputs(s, m)
					t.Fatalf("the fixture has no current read of m's own head: compared %v, want %v", read, want)
				}
				if covered := attesterCovered(s, taskIn(t, s, "t")); covered != (tc.source == "hb") {
					t.Fatalf("tester's evidence covered=%t at %q", covered, tc.source)
				}
				next, effects := Step(s, NewSettle(200))
				m := taskIn(t, next, "m")
				if b := taskIn(t, next, "b"); b.State != TaskDone || b.At != 1 || b.Wait != "" {
					t.Fatalf("the done input moved: %+v", b)
				}
				tester := taskIn(t, next, "t")
				if tc.source == "hb" {
					if tester.State != TaskDone || m.At != 2 || m.Wait != "" || !slices.Equal(owedTasks(effects), []string{"m"}) {
						t.Fatalf("fresh evidence must start only m's merge: m=%+v t=%+v effects=%+v", m, tester, effects)
					}
					return
				}
				joins := 0
				for _, e := range effects {
					if e.Kind == EffectJoin && e.Join.Task == "t" && e.Join.Attempt == 1 && e.Join.Place == 1 {
						joins++
					}
				}
				if tc.testerOnMain {
					if joins != 0 || !tester.PassedHeadOnMain || tester.PassedHead != "ht" || tester.Pass != 0 ||
						tester.JoinAttempt != 0 || m.At != 1 || m.Wait != WaitAttestation || !slices.Equal(owedTasks(effects), []string{"t"}) {
						t.Fatalf("the attester on main needs a new test run, not a return or a merge: m=%+v t=%+v effects=%+v", m, tester, effects)
					}
					return
				}
				if joins != 1 || tester.State != TaskRunning || tester.At != 1 || tester.Wait != WaitJoin ||
					m.At != 1 || m.Wait != WaitAttestation || len(owedTasks(effects)) != 0 {
					t.Fatalf("stale or missing evidence must rejoin t and hold m: m=%+v t=%+v effects=%+v", m, tester, effects)
				}
			})
		}
	}
}

package workflow

import (
	"slices"
	"testing"
)

func TestEntryMergeForwardOrdersOperationsAndUsesBothWorkerViews(t *testing.T) {
	entryRow := PullRequestKey{Repo: "acme/project", Number: 42}
	reaskRow := PullRequestKey{Repo: "acme/project", Number: 7}
	for _, tc := range []struct {
		name string
		set  func(*State, *EntryApplied)
		want []MergeForwardOpKind
	}{
		{"implementation withdraws a removed role before dropping its ask and telling", func(s *State, _ *EntryApplied) {
			s.EntryCurrentPhase, s.EntryEffectivePhase = Implementing, Implementing
			s.EntryPullRequest.MergeForward.Role = "removed"
		}, []MergeForwardOpKind{ForwardWithdraw, ForwardDrop, ForwardTell}},
		{"lingering implementation still drops", func(s *State, _ *EntryApplied) {
			s.EntryCurrentPhase, s.EntryEffectivePhase, s.Lingers = Implementing, Implementing, true
			s.EntryPullRequest.MergeForward.Role = "removed"
		}, []MergeForwardOpKind{ForwardDrop}},
		{"a test round withdraws an otherwise owed ask before telling", func(s *State, _ *EntryApplied) {
			s.EntryCurrentPhase, s.EntryEffectivePhase = Testing, Testing
			s.EntryPullRequest.MergeForward.Own = false
		}, []MergeForwardOpKind{ForwardWithdraw, ForwardTell}},
		{"a withdrawn but open ask can be replaced in merging", func(s *State, _ *EntryApplied) {
			s.EntryCurrentPhase, s.EntryEffectivePhase = Merging, Merging
			s.EntryPullRequest.MergeForward.Withdrawn = true
		}, []MergeForwardOpKind{ForwardAsk}},
		{"stored runs still owe the ask", func(s *State, _ *EntryApplied) {
			s.EntryCurrentPhase, s.EntryEffectivePhase = Held, StepPhase
			s.EntryPullRequest.MergeForward.Phase = StepPhase
			s.EntryWorkers.RunningRole, s.EntryWorkers.LatestRunRole = "first", Implementer
		}, []MergeForwardOpKind{ForwardWithdraw, ForwardTell}},
		{"without the stored run the effective phase selects a fresh own ask", func(s *State, _ *EntryApplied) {
			s.EntryCurrentPhase, s.EntryEffectivePhase = Held, StepPhase
			s.EntryPullRequest.MergeForward.Phase = StepPhase
			s.EntryWorkers.RunningRole, s.EntryWorkers.LatestRunRole = "first", "first"
			s.EntryWorkers.ImplementationRole = "first"
			s.Tasks[0].Line[0].Role = "first"
			s.Tasks[0].Line = slices.Insert(s.Tasks[0].Line, 1, LineStep{Phase: StepPhase, Role: Implementer, Implements: true})
		}, []MergeForwardOpKind{ForwardAsk}},
		{"a retained ask can hold a different claim", func(s *State, _ *EntryApplied) {
			s.EntryCurrentPhase, s.EntryEffectivePhase = Merging, Merging
			s.EntryPullRequest.MergeForward.Own = false
			s.EntryWorkers.HoldRole, s.EntryWorkers.HoldClaim, s.EntryWorkers.AskedClaim = Merger, "worker-a", "worker-b"
		}, []MergeForwardOpKind{ForwardHold}},
		{"a retained ask cannot hold its own claim", func(s *State, _ *EntryApplied) {
			s.EntryCurrentPhase, s.EntryEffectivePhase = Merging, Merging
			s.EntryPullRequest.MergeForward.Own = false
			s.EntryWorkers.HoldRole, s.EntryWorkers.HoldClaim, s.EntryWorkers.AskedClaim = Merger, "worker-a", "worker-a"
		}, nil},
		{"reask uses only the claim-run row", func(s *State, _ *EntryApplied) {
			retainedEntryAsk(s, reaskRow)
		}, []MergeForwardOpKind{ForwardReask}},
		{"another task's retained row cannot replace the entry task's ask", func(s *State, _ *EntryApplied) {
			retainedEntryAsk(s, reaskRow)
			s.EntryReask.Task = "sibling"
		}, nil},
		{"old head of the claim-run ask is not owed", func(s *State, _ *EntryApplied) {
			retainedEntryAsk(s, reaskRow)
			s.EntryReask.Row.Head = "new-head"
		}, nil},
		{"serial held release does not reconsider the conflict", func(s *State, e *EntryApplied) {
			retainedEntryAsk(s, reaskRow)
			e.Kind = EntryHeldRelease
			s.Tasks[0].Line[1].Phase = Retro
		}, nil},
		{"stale entry cannot withdraw an ask", func(s *State, e *EntryApplied) {
			s.EntryPullRequest.MergeForward.Role = "removed"
			e.Generation--
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{Generation: 2, Tasks: []Task{{ID: "a", At: 1, State: TaskRunning, Line: []LineStep{
				{Phase: Implementing, Role: Implementer, Implements: true}, {Phase: Merging, Role: Merger},
			}}}, EntryPullRequest: PullRequest{Repo: entryRow.Repo, Number: entryRow.Number, State: PullRequestOpen, Head: "head", ConflictingHead: "head",
				MergeForward: MergeForward{Head: "head", Role: Implementer, Phase: Implementing, Own: true}}}
			e := EntryApplied{Generation: 2, Task: "a", Place: 1, Kind: EntryMove}
			tc.set(&s, &e)
			if s.EntryEffectivePhase == StepPhase {
				s.Tasks[0].Line[0].Phase = StepPhase
			} else if s.EntryEffectivePhase == Merging {
				s.Tasks[0].At, e.Place = 2, 2
			}
			_, effects := Step(s, NewEntryApplied(1, e))
			if len(effects) > 1 || len(effects) == 1 && effects[0].Kind != EffectMergeForward {
				t.Fatalf("effects = %+v; want at most one merge-forward effect", effects)
			}
			var kinds []MergeForwardOpKind
			for _, effect := range effects {
				for _, op := range effect.ForwardOps {
					kinds = append(kinds, op.Kind)
					wantRow := entryRow
					if op.Kind == ForwardReask {
						wantRow = reaskRow
					}
					if op.Row != wantRow || op.Head != "head" {
						t.Errorf("operation = %+v; want %v at head", op, wantRow)
					}
					if op.Kind == ForwardAsk && s.EntryEffectivePhase == StepPhase && (op.Role != "first" || op.Phase != StepPhase || !op.Own || op.Why != "base-rules-unread") {
						t.Errorf("ask = %+v; want an own ask of first at step", op)
					}
					if op.Kind == ForwardAsk && s.EntryEffectivePhase == Merging && (op.Role != Merger || op.Own || op.Why != "merge-next" || op.ReplacedRole != "") {
						t.Errorf("ask = %+v; want a merger ask without withdrawing the already withdrawn ask", op)
					}
				}
			}
			if !slices.Equal(kinds, tc.want) {
				t.Fatalf("operations = %v, want %v", kinds, tc.want)
			}
		})
	}
}

func retainedEntryAsk(s *State, row PullRequestKey) {
	s.EntryCurrentPhase, s.EntryEffectivePhase = Merging, Merging
	s.EntryPullRequest.MergeForward.Role = Merger
	s.EntryReask = EntryReask{Known: true, Task: "a", Effective: Merging, Row: s.EntryPullRequest}
	s.EntryReask.Row.Repo, s.EntryReask.Row.Number = row.Repo, row.Number
}

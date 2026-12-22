package workflow

import (
	"slices"
	"testing"
)

func TestMergeEntrySelectsTheExactMarkAndOneRetro(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                 string
		mark                                 SignOffMark
		busy, serial, taken, stacked, opened bool
		credit                               SignOffCredit
	}{
		{name: "proved", mark: SignOffMark{Task: "b", Place: 1, Generation: 3, SignedAt: 100}, credit: SignOffCredit{Proved: true}},
		{name: "busy unproved", mark: SignOffMark{Task: "b", Place: 1, Generation: 3, SignedAt: 100, Unproved: "older record is ambiguous"}, busy: true, credit: SignOffCredit{Unproved: "older record is ambiguous"}},
		{name: "stale", mark: SignOffMark{Task: "b", Place: 1, Generation: 2, SignedAt: 100}},
		{name: "serial", mark: SignOffMark{Task: "b", Place: 1, Generation: 3, SignedAt: 100}, serial: true, credit: SignOffCredit{Proved: true}},
		{name: "already taken", mark: SignOffMark{Task: "b", Place: 1, Generation: 3, SignedAt: 100}, taken: true},
		{name: "stacked", mark: SignOffMark{Task: "b", Place: 1, Generation: 3, SignedAt: 100}, stacked: true},
		{name: "opened earlier", opened: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := []LineStep{{Phase: Accepting, Role: Architect, Owner: true}}
			if tc.serial {
				line = append(line, LineStep{Phase: Retro, Role: Implementer})
			}
			line = append(line, LineStep{Phase: Merging, Role: Merger, Claim: cMerger})
			a := Task{ID: "a", Line: mergeLine(cImplA), At: 1, State: TaskRunning, RetroOpened: true}
			if tc.busy {
				a.At = 2
			}
			b := Task{ID: "b", Line: line, At: int64(len(line)), State: TaskRunning, RetroOpened: tc.opened}
			if tc.taken || tc.stacked {
				b.PullState, b.PullRepo, b.PullNumber, b.PullMergedIntoIssueBase = PullRequestMerged, "acme/widgets", 44, tc.stacked
			}
			other := SignOffMark{Task: "a", Place: 1, Generation: 3, SignedAt: 100}
			s := State{Generation: 3, Tasks: []Task{a, b}, SignOffs: []SignOffMark{other}}
			if tc.mark.Task != "" {
				s.SignOffs = append(s.SignOffs, tc.mark)
				s.Rows = []Row{{Task: "b", Place: 1, Role: Architect, Completed: 100}}
			}
			st := &stepping{s: s, at: 200}
			st.enter(b, false, Handoff{}, "", Notice{})
			if !slices.Equal(st.s.SignOffs, []SignOffMark{other}) || rowAt(st.s.Rows, "b", 1, Architect).Completed != 0 {
				t.Fatalf("entry left marks %+v and rows %+v; want only a's mark and no b acceptance completion", st.s.SignOffs, st.s.Rows)
			}
			credit, retro, take := -1, -1, -1
			for i, f := range st.effects {
				switch f.Kind {
				case EffectSignOffCredit:
					if credit >= 0 || f.Step.Task != "b" || f.Step.Place != b.At || f.Credit != tc.credit {
						t.Fatalf("wrong credit: %+v", f)
					}
					credit = i
				case EffectRetroBesideMerge:
					if retro >= 0 || f.Retro != (RetroBesideMerge{Task: "b", Place: b.At, Generation: 3}) {
						t.Fatalf("wrong retro: %+v", f)
					}
					retro = i
				case EffectTakeMerge:
					take = i
				}
			}
			if (credit >= 0) != (tc.credit != (SignOffCredit{})) {
				t.Fatalf("credit index = %d, want credit %+v; effects %+v", credit, tc.credit, st.effects)
			}
			if credit >= 0 {
				want := EffectOweTask
				if tc.busy {
					want = EffectAwaitAgent
				}
				if credit+1 >= len(st.effects) || st.effects[credit+1].Kind != want {
					t.Fatalf("credit does not immediately precede %s: %+v", want, st.effects)
				}
			}
			if (retro >= 0) != (!tc.serial && !tc.opened) || st.s.Tasks[1].RetroOpened != !tc.serial ||
				(retro >= 0 && (retro <= credit || take >= 0 && take <= retro)) {
				t.Fatalf("wrong retro reservation or order: task %+v, effects %+v", st.s.Tasks[1], st.effects)
			}
			if tc.busy {
				// Leave a new mark where a wake would find it if it mistook the saved start for an entry.
				st.s.SignOffs = append(st.s.SignOffs, tc.mark)
				st.s.Tasks[0].State = TaskDone
				next, effects := Step(st.s, NewAgentAvailable(300, 3))
				if len(next.SignOffs) != 2 || owesMergerTo(effects, "b") != 1 || slices.ContainsFunc(effects, func(f Effect) bool {
					return f.Kind == EffectSignOffCredit || f.Kind == EffectRetroBesideMerge || f.Kind == EffectTakeMerge
				}) {
					t.Fatalf("wake did not just start b's saved start: marks %+v, effects %+v", next.SignOffs, effects)
				}
			}
		})
	}
}

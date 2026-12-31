package workflow

import "testing"

// TestAStoppedRootStopsResumesOnALaterPersonsTodoAndStopsAgain states INFRA-3570 R36 for a stopped
// root as one fold over its own events from the stop that holds it (RootStopAt): the stop holds it, a
// person's todo after that stop resumes it, and a later stop holds it again. Only a stop undoes a
// resume: an in_progress move or a retitle after the todo does not. TodoResumesRoot says which todo
// clears the stop, and the custody write clears it on that todo alone.
func TestAStoppedRootStopsResumesOnALaterPersonsTodoAndStopsAgain(t *testing.T) {
	t.Parallel()
	stop := func(seq int64) RootStopEvent { return RootStopEvent{Seq: seq, Stops: true} }
	todo := func(seq int64) RootStopEvent { return RootStopEvent{Seq: seq, Resumes: true} }
	other := func(seq int64) RootStopEvent { return RootStopEvent{Seq: seq} }
	for _, tc := range []struct {
		name    string
		events  []RootStopEvent
		want    RootStop
		resumes map[int64]bool
	}{
		{name: "stop: no todo after the stop that holds the root", events: []RootStopEvent{todo(1), stop(2), other(3)},
			want: RootStop{Hold: 2}, resumes: map[int64]bool{1: false}},
		{name: "resume on a later person's todo", events: []RootStopEvent{stop(2), todo(3)},
			want: RootStop{Hold: 2, Resume: 3}, resumes: map[int64]bool{3: true}},
		{name: "resume: an in_progress move and a retitle after the todo do not cancel it", events: []RootStopEvent{stop(2), todo(3), other(4), other(5)},
			want: RootStop{Hold: 2, Resume: 3}, resumes: map[int64]bool{3: true}},
		{name: "resume once: a second todo keeps the first", events: []RootStopEvent{stop(2), todo(3), todo(4)},
			want: RootStop{Hold: 2, Resume: 3}, resumes: map[int64]bool{3: true, 4: true}},
		{name: "stop again: a stop after the todo holds the root", events: []RootStopEvent{stop(2), todo(3), stop(4), other(5)},
			want: RootStop{Hold: 4}, resumes: map[int64]bool{3: false}},
		{name: "resume after the second stop on the todo after it", events: []RootStopEvent{stop(2), todo(3), stop(4), todo(5)},
			want: RootStop{Hold: 4, Resume: 5}, resumes: map[int64]bool{3: false, 5: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RootStopAt(tc.events, 2); got != tc.want {
				t.Fatalf("RootStopAt(%+v, 2) = %+v, want %+v", tc.events, got, tc.want)
			}
			for seq, want := range tc.resumes {
				if got := TodoResumesRoot(tc.events, 2, seq); got != want {
					t.Errorf("TodoResumesRoot(%+v, 2, %d) = %t, want %t", tc.events, seq, got, want)
				}
			}
		})
	}
	if !TodoResumesRoot([]RootStopEvent{stop(2), other(3)}, 2, 3) {
		t.Errorf("a proven todo at 3 that the log shows as another event does not resume the root; want its proof to count")
	}
	if TodoResumesRoot([]RootStopEvent{stop(2), other(4)}, 2, 2) {
		t.Errorf("a todo at the stop's own sequence resumes the root; want the stop to hold it")
	}
}

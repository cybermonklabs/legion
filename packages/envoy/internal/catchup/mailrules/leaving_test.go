package mailrules

import (
	"reflect"
	"slices"
	"testing"
)

func leavingAt(since int64, at ...int) *Leaving { return &Leaving{Since: since, At: at} }

func TestANameLeavesOnlyAtTheSecondLook(t *testing.T) {
	t.Parallel()
	const now = int64(1_000_000)
	const justBefore, minute = now - 59999, now - 60000
	abc := []string{"a", "b", "c"}
	for _, tc := range []struct {
		name  string
		group *Leaving
		look  map[string]bool
		names []string
		left  *Leaving
		write bool
	}{
		{"nothing_is_finished", nil, map[string]bool{"a": false, "b": false, "c": false}, abc, nil, false},
		{"the_first_look", nil, map[string]bool{"a": true, "b": false, "c": true}, abc, leavingAt(now, 0, 2), true},
		{"the_second_look_after_59999_ms", leavingAt(justBefore, 0, 2), map[string]bool{"a": true, "b": false, "c": true}, abc, leavingAt(justBefore, 0, 2), false},
		{"the_second_look_after_60000_ms", leavingAt(minute, 0, 2), map[string]bool{"a": true, "b": false, "c": true}, []string{"b"}, nil, true},
		{"the_second_look_after_an_hour", leavingAt(now-3600000, 0), map[string]bool{"a": true, "b": false, "c": false}, []string{"b", "c"}, nil, true},
		{"a_first_look_that_lies_ahead", leavingAt(now+5000, 0), map[string]bool{"a": true, "b": false, "c": false}, abc, leavingAt(now+5000, 0), false},
		{"one_is_not_finished_any_more", leavingAt(justBefore, 0, 2), map[string]bool{"a": true, "b": false, "c": false}, abc, leavingAt(justBefore, 0), true},
		{"none_is_finished_any_more", leavingAt(justBefore, 0, 2), map[string]bool{"a": false, "b": false, "c": false}, abc, nil, true},
		{"one_is_not_finished_at_the_second_look", leavingAt(minute, 0, 2), map[string]bool{"a": true, "b": false, "c": false}, []string{"b", "c"}, nil, true},
		{"a_later_one_waits_for_the_next_group", leavingAt(justBefore, 0), map[string]bool{"a": true, "b": true, "c": false}, abc, leavingAt(justBefore, 0), false},
		{"the_next_group_begins_as_the_first_one_goes", leavingAt(minute, 0), map[string]bool{"a": true, "b": true, "c": false}, []string{"b", "c"}, leavingAt(now, 0), true},
		{"the_next_group_begins_as_the_first_one_ends", leavingAt(justBefore, 0), map[string]bool{"a": false, "b": true, "c": false}, abc, leavingAt(now, 1), true},
		{"nothing_was_judged", leavingAt(minute, 0, 2), nil, abc, leavingAt(minute, 0, 2), false},
		{"one_was_not_judged", leavingAt(minute, 0, 2), map[string]bool{"a": true, "b": false}, []string{"b", "c"}, leavingAt(minute, 1), true},
		{"one_that_was_not_judged_holds_up_no_later_one", leavingAt(minute, 2), map[string]bool{"a": true, "b": false}, abc, leavingAt(now, 0, 2), true},
		{"one_that_was_not_judged_in_the_first_minute", leavingAt(justBefore, 2), map[string]bool{"a": true, "b": false}, abc, leavingAt(justBefore, 2), false},
		{"a_name_that_does_not_stand_there", nil, map[string]bool{"d": true}, abc, nil, false},
		{"a_place_behind_the_end", leavingAt(minute, 3), map[string]bool{"a": false, "b": false, "c": false}, abc, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LeaveUnfinished(abc, tc.group, tc.look, now)
			if want := (UnfinishedNames{Names: tc.names, Leaving: tc.left, Write: tc.write}); !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v with the group %+v, write %v; want %v with %+v, write %v", got.Names, got.Leaving, got.Write, want.Names, want.Leaving, want.Write)
			}
			if !slices.Equal(abc, []string{"a", "b", "c"}) {
				t.Fatalf("the names that were read have changed: %v", abc)
			}
		})
	}
	if got := LeaveUnfinished([]string{"a"}, leavingAt(minute, 0), map[string]bool{"a": true}, now); len(got.Names) != 0 || got.Leaving != nil || !got.Write {
		t.Fatalf("the last name did not leave: %+v", got)
	}
}

func TestANameThatIsPutInAgainLeavesTheGroup(t *testing.T) {
	t.Parallel()
	ab := []string{"a", "b"}
	for _, tc := range []struct {
		name  string
		group *Leaving
		put   []string
		names []string
		left  *Leaving
	}{
		{"it_stands_in_the_group", leavingAt(5, 0, 1), []string{"a"}, ab, leavingAt(5, 1)},
		{"it_stood_there_alone", leavingAt(5, 0), []string{"a"}, ab, nil},
		{"it_stands_outside_the_group", leavingAt(5, 0), []string{"b"}, ab, leavingAt(5, 0)},
		{"it_is_new", leavingAt(5, 0), []string{"c"}, []string{"a", "b", "c"}, leavingAt(5, 0)},
		{"it_is_new_and_named_twice", nil, []string{"c", "c"}, []string{"a", "b", "c"}, nil},
		{"a_whole_chain", leavingAt(5, 0, 1), []string{"d", "a", "c"}, []string{"a", "b", "d", "c"}, leavingAt(5, 1)},
		{"it_is_new_at_a_place_that_the_group_names", leavingAt(5, 0, 2), []string{"c"}, []string{"a", "b", "c"}, leavingAt(5, 0)},
		{"there_is_no_group", nil, []string{"a"}, ab, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names, left := PutUnfinished(ab, tc.group, tc.put)
			if !slices.Equal(names, tc.names) || !reflect.DeepEqual(left, tc.left) || !slices.Equal(ab, []string{"a", "b"}) {
				t.Fatalf("got %v with the group %+v, want %v with %+v", names, left, tc.names, tc.left)
			}
		})
	}
}

func TestALookFromBeforeTheNameWasPutInTakesNothingOut(t *testing.T) {
	t.Parallel()
	const first = int64(1_000_000)
	finished := map[string]bool{"a": true, "b": false}
	for _, put := range [][]string{{"a"}, {"c", "a"}, {"a", "b"}} {
		at := LeaveUnfinished([]string{"a", "b"}, nil, finished, first)
		at.Names, at.Leaving = PutUnfinished(at.Names, at.Leaving, put)
		at = LeaveUnfinished(at.Names, at.Leaving, finished, first+60000)
		if !slices.Contains(at.Names, "a") || !reflect.DeepEqual(at.Leaving, leavingAt(first+60000, 0)) {
			t.Fatalf("%v was put in between two looks, and the second one saw an old value: %v, %+v", put, at.Names, at.Leaving)
		}
		at = LeaveUnfinished(at.Names, at.Leaving, map[string]bool{"a": false, "b": false}, first+120000)
		if !slices.Contains(at.Names, "a") || at.Leaving != nil {
			t.Fatalf("a look with the present values took it out: %v, %+v", at.Names, at.Leaving)
		}
	}
}

func TestTheGroupFollowsTheListAsItChanges(t *testing.T) {
	t.Parallel()
	const first = int64(1_000_000)
	at := LeaveUnfinished([]string{"a", "b", "c", "d"}, nil, map[string]bool{"a": true, "b": false, "c": true, "d": true}, first)
	if !reflect.DeepEqual(at.Leaving, leavingAt(first, 0, 2, 3)) {
		t.Fatalf("the first look: %+v", at.Leaving)
	}
	at.Names, at.Leaving = PutUnfinished(at.Names, at.Leaving, []string{"e", "c"})
	at = LeaveUnfinished(at.Names, at.Leaving, map[string]bool{"a": true, "b": false, "c": true, "e": true}, first+60000)
	if !slices.Equal(at.Names, []string{"b", "c", "d", "e"}) || !reflect.DeepEqual(at.Leaving, leavingAt(first+60000, 1, 2, 3)) {
		t.Fatalf("a name in front has gone, one was put in again, one is new and one was not judged: %v, %+v", at.Names, at.Leaving)
	}
	at = LeaveUnfinished(at.Names, at.Leaving, map[string]bool{"b": true, "c": true, "d": true, "e": false}, first+120000)
	if !slices.Equal(at.Names, []string{"b", "e"}) || !reflect.DeepEqual(at.Leaving, leavingAt(first+120000, 0)) {
		t.Fatalf("the second group: %v, %+v", at.Names, at.Leaving)
	}
	at = LeaveUnfinished(at.Names, at.Leaving, map[string]bool{"b": true, "e": false}, first+180000)
	if !slices.Equal(at.Names, []string{"e"}) || at.Leaving != nil {
		t.Fatalf("the third group: %v, %+v", at.Names, at.Leaving)
	}
}

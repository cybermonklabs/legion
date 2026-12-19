package treerule

import "testing"

func TestRootLeave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		root   Root
		status string
		want   LeaveEffects
	}{
		{name: "a running root's done suspends and closes its tree", status: "done", want: LeaveEffects{SuspendTree: true, CloseTree: true}},
		{name: "a running root's backlog suspends its tree and queues no close", status: "backlog", want: LeaveEffects{SuspendTree: true}},
		{name: "a running root's icebox suspends its tree and queues no close", status: "icebox", want: LeaveEffects{SuspendTree: true}},
		{name: "a running root's triage suspends its tree and queues no close", status: "triage", want: LeaveEffects{SuspendTree: true}},
		{name: "a parked root's done closes its tree", root: Root{Left: true}, status: "done", want: LeaveEffects{CloseTree: true}},
		{name: "a parked root's move to another park does nothing", root: Root{Left: true}, status: "icebox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next, got := RootLeave(tc.root, Leave{Status: tc.status})
			if got != tc.want || !next.Left {
				t.Fatalf("RootLeave(%+v, %s) = %+v, %+v; want %+v and the root left", tc.root, tc.status, next, got, tc.want)
			}
		})
	}
}

func TestObserveChild(t *testing.T) {
	t.Parallel()
	running := Child{Status: "in_progress", Parent: "LEGION-1"}
	for _, tc := range []struct {
		name  string
		child Child
		shown Shown
		admit bool
		want  Child
	}{
		{name: "an unlinked child set todo with the label", child: running, shown: Shown{Status: "todo", HandedOver: true}, admit: true, want: Child{Root: true, Status: "todo", HandedOver: true}},
		{name: "a child unlinked while it is todo with the label", child: Child{Status: "todo", HandedOver: true, Parent: "LEGION-1"},
			shown: Shown{Status: "todo", HandedOver: true}, admit: true, want: Child{Root: true, Status: "todo", HandedOver: true}},
		{name: "the label reaching an unlinked todo child", child: Child{Status: "todo"}, shown: Shown{Status: "todo", HandedOver: true}, admit: true, want: Child{Root: true, Status: "todo", HandedOver: true}},
		{name: "a child still under its parent", child: running, shown: Shown{Status: "todo", HandedOver: true, Parent: "LEGION-1"}, want: Child{Status: "todo", HandedOver: true, Parent: "LEGION-1"}},
		{name: "an unlinked child without the label", child: running, shown: Shown{Status: "todo"}, want: Child{Status: "todo"}},
		{name: "an unlinked child out of todo", child: running, shown: Shown{Status: "backlog", HandedOver: true}, want: Child{Status: "backlog", HandedOver: true}},
		{name: "an edit of a child already handed to Legion as a root", child: Child{Status: "todo", HandedOver: true},
			shown: Shown{Status: "todo", HandedOver: true}, want: Child{Status: "todo", HandedOver: true}},
		{name: "a root", child: Child{Root: true, Status: "backlog"}, shown: Shown{Status: "todo", HandedOver: true}, want: Child{Root: true, Status: "todo", HandedOver: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next, got := ObserveChild(tc.child, tc.shown)
			if got.AdmitAsRoot != tc.admit {
				t.Fatalf("ObserveChild(%+v, %+v) admits as a root: %t, want %t", tc.child, tc.shown, got.AdmitAsRoot, tc.admit)
			}
			if next != tc.want {
				t.Fatalf("ObserveChild(%+v, %+v) = %+v, want %+v", tc.child, tc.shown, next, tc.want)
			}
		})
	}
}

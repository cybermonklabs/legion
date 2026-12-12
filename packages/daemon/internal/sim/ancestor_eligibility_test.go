package sim

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// An ancestor's own implementing-worker hold holds neither the first worker start nor
// testing's handoff to reviewing under a built-in rule. The opaque test in model_test.go
// deliberately keeps its original rule and expectations.
func TestNativeAncestorWorkerHoldsDoNotHoldDescendantStarts(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "main"} {
		for _, later := range []bool{false, true} {
			name := admission + "/first"
			if later {
				name = admission + "/testing to reviewing"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				parent := fixtureIssue(t, "ACME-1", "09:00")
				parent.Gates = openedGate(t, "09:00")
				parent.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "12:00"),
					From: string(phase.Implementing), Role: "implementer", EndedBy: "released"}}
				child := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00"))
				want := ran(t, "10:00", []string{"10:00-11:00"}, "11:00")
				if later {
					child = fixtureIssue(t, "ACME-2", "09:00", work(t, phase.Testing, "09:00", "10:00"),
						work(t, phase.Reviewing, "10:00", "11:00"))
					want = ran(t, "09:00", []string{"09:00-11:00"}, "11:00")
				}
				child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "09:00")}}
				got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, map[string]IssueResult{parent.Key: ran(t, "", nil, ""), child.Key: want})
			})
		}
	}
}

// Removing inherited worker holds must not remove the descendant's own worker hold.
func TestNativeOwnWorkerHoldsStillHoldDescendantStarts(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "main"} {
		for _, later := range []bool{false, true} {
			name := admission + "/first"
			if later {
				name = admission + "/testing to reviewing"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				parent := fixtureIssue(t, "ACME-1", "09:00")
				parent.Gates = openedGate(t, "09:00")
				child := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00"))
				want := ran(t, "11:30", []string{"11:30-12:30"}, "12:30")
				if later {
					child = fixtureIssue(t, "ACME-2", "09:00", work(t, phase.Testing, "09:00", "10:00"),
						work(t, phase.Reviewing, "10:00", "11:00"))
					want = ran(t, "09:00", []string{"09:00-12:30"}, "12:30")
				}
				child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "09:00")}}
				child.Holds = []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:30"),
					From: string(phase.Planning), Role: "planner", EndedBy: "released"}}
				if later {
					child.Holds[0].From, child.Holds[0].Role = string(phase.Testing), "tester"
				}
				got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, map[string]IssueResult{parent.Key: ran(t, "", nil, ""), child.Key: want})
			})
		}
	}
}

// Recorded ancestor state is needed where the window has no simulated work of that
// generation. A hold from an accepted phase keeps that acceptance. Only the admitted
// boundary waits, including after admitted architect work has already started the issue.
func TestNativeAcceptedAncestorsHoldOnlyAdmittedDescendants(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "main"} {
		for _, accepted := range []phase.Phase{phase.Retro, phase.Merging} {
			for _, held := range []bool{false, true} {
				for _, boundary := range []string{"first", "after architect", "later"} {
					name := admission + "/" + string(accepted) + "/" + boundary
					if held {
						name += "/held"
					}
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						root := fixtureIssue(t, "ACME-1", "09:00")
						root.Gates = openedGate(t, "09:00")
						parent := fixtureIssue(t, "ACME-2", "09:00")
						parent.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:00")}}
						parent.Timeline.Entries = entered(t, root.Key, "09:00")
						parent.Timeline.Moves = []window.PhaseMove{{At: at(t, "09:30"), To: string(accepted)}}
						if held {
							parent.Holds = []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00"),
								From: string(accepted), EndedBy: "released"}}
							parent.Timeline.Moves = append(parent.Timeline.Moves,
								window.PhaseMove{At: at(t, "10:00"), From: string(accepted), To: string(phase.Held)},
								window.PhaseMove{At: at(t, "11:00"), From: string(phase.Held), To: string(accepted)})
						}
						parent.Timeline.Moves = append(parent.Timeline.Moves,
							window.PhaseMove{At: at(t, "12:15"), From: string(accepted), To: string(phase.Done)})
						child := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00"))
						want := ran(t, "12:15", []string{"12:15-13:15"}, "13:15")
						switch boundary {
						case "after architect":
							child = fixtureIssue(t, "ACME-3", "09:00", work(t, phase.Admitted, "09:00", "09:30"),
								work(t, phase.Planning, "10:00", "11:00"))
							want = ran(t, "09:00", []string{"09:00-13:15"}, "13:15")
						case "later":
							child = fixtureIssue(t, "ACME-3", "09:00", work(t, phase.Testing, "09:00", "10:00"),
								work(t, phase.Reviewing, "10:00", "11:00"))
							want = ran(t, "09:00", []string{"09:00-11:00"}, "11:00")
						}
						child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "09:00")}}
						child.Timeline.Entries = entered(t, root.Key, "09:00")
						got := runFixture(t, fixtureWindow(t, 3, root, parent, child), Options{
							Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
						})
						requireIssues(t, got, map[string]IssueResult{
							root.Key: ran(t, "", nil, ""), parent.Key: ran(t, "", nil, ""), child.Key: want,
						})
					})
				}
			}
		}
	}
}

// A delayed ancestor enters and leaves acceptance where its simulated work puts those
// moves, not at the recorded calendar moments. Both changes must invalidate kept reads.
func TestNativeAcceptedAncestorFollowsSimulatedWork(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "main"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Gates = openedGate(t, "09:00")
			parent := fixtureIssue(t, "ACME-2", "09:00", work(t, phase.Step, "09:00", "10:00"),
				mergedWork(t, "10:00", "11:00"))
			parent.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:00")}}
			parent.Timeline.Entries = entered(t, root.Key, "09:00")
			parent.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "10:00"),
				From: string(phase.Step), EndedBy: "released"}}
			early := fixtureIssue(t, "ACME-3", "10:15", work(t, phase.Planning, "10:15", "10:45"))
			early.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:15")}}
			early.Timeline.Entries = entered(t, root.Key, "10:15")
			late := fixtureIssue(t, "ACME-4", "11:15", work(t, phase.Planning, "11:15", "11:45"))
			late.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "11:15")}}
			late.Timeline.Entries = entered(t, root.Key, "11:15")
			got := runFixture(t, fixtureWindow(t, 3, root, parent, early, late), Options{
				Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			for key, want := range map[string]IssueResult{
				early.Key: ran(t, "10:15", []string{"10:15-10:45"}, "10:45"),
				late.Key:  ran(t, "12:00", []string{"12:00-12:30"}, "12:30"),
			} {
				if actual := got.Issues[key]; !actual.FirstStart.Equal(want.FirstStart) || !actual.Done.Equal(want.Done) {
					t.Errorf("%s ran as %s; want starts and completion of %s", key, showIssue(actual), showIssue(want))
				}
			}
		})
	}
}

// A recorded tree root has no accepted ancestor, even with an external Dispatch parent.
// Members stop at that root too, including after a historical change of their entry's tree.
func TestNativeAcceptedAncestorStopsAtTheRecordedTreeRoot(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "main"} {
		for _, member := range []bool{false, true} {
			name := admission + "/root"
			if member {
				name = admission + "/member after tree change"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				external := fixtureIssue(t, "ACME-1", "09:00")
				external.Gates = openedGate(t, "09:00")
				external.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "12:00"),
					From: string(phase.Retro), EndedBy: "released"}}
				external.Timeline.Moves = []window.PhaseMove{{At: at(t, "09:00"), To: string(phase.Held)}}
				root := fixtureIssue(t, "ACME-2", "09:00")
				root.Gates = openedGate(t, "09:00")
				root.Parents = []window.ParentLink{{Parent: external.Key, From: at(t, "09:00")}}
				root.Timeline.Entries = entered(t, root.Key, "09:00")
				worker := root
				if member {
					worker = fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00"))
					worker.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:00")}}
					worker.Timeline.Entries = entered(t, external.Key, "09:00")
					worker.Timeline.Entries[0].Trees = []window.TreeAt{{At: at(t, "09:30"), Tree: root.Key}}
				} else {
					root.Status = []window.StatusAt{{At: at(t, "10:00"), Status: "todo"}}
					root.Timeline.Segments = []window.WorkSegment{work(t, phase.Planning, "10:00", "11:00")}
					root.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "done"}}
				}
				w := fixtureWindow(t, 3, external, root)
				w.Issues[worker.Key] = worker
				got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
				if actual := got.Issues[worker.Key]; !actual.FirstStart.Equal(at(t, "10:00")) || !actual.Done.Equal(at(t, "11:00")) {
					t.Errorf("%s ran as %s; want 10:00 to 11:00", worker.Key, showIssue(actual))
				}
			})
		}
	}
}

// A gap or cycle in the Dispatch chain does not hide the recorded tree's accepted root.
func TestNativeAcceptedAncestorWalkStillReadsTheRecordedRoot(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "main"} {
		for _, cycle := range []bool{false, true} {
			name := admission + "/gap"
			if cycle {
				name = admission + "/cycle"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				root := fixtureIssue(t, "ACME-1", "09:00")
				root.Gates = openedGate(t, "09:00")
				root.Timeline.Moves = []window.PhaseMove{
					{At: at(t, "09:00"), To: string(phase.Retro)},
					{At: at(t, "11:15"), From: string(phase.Retro), To: string(phase.Implementing)},
				}
				child := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00"))
				child.Parents = []window.ParentLink{{Parent: "ACME-9", From: at(t, "09:00")}}
				child.Timeline.Entries = entered(t, root.Key, "10:00")
				w := fixtureWindow(t, 3, root, child)
				if cycle {
					parent := fixtureIssue(t, "ACME-2", "09:00")
					parent.Timeline.Entries = entered(t, root.Key, "09:00")
					parent.Status = []window.StatusAt{{At: at(t, "09:00"), Status: "done"}}
					parent.Parents = []window.ParentLink{{Parent: child.Key, From: at(t, "09:00")}}
					child.Parents[0].Parent = parent.Key
					w.Issues[parent.Key] = parent
				}
				got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
				if actual := got.Issues[child.Key]; !actual.FirstStart.Equal(at(t, "11:15")) || !actual.Done.Equal(at(t, "12:15")) {
					t.Errorf("%s ran as %s; want 11:15 to 12:15", child.Key, showIssue(actual))
				}
			})
		}
	}
}

// Native main excludes a hold for children from acceptance, even though Hold.From is merging.
// The older release has no such exclusion. The input already records the hold's reason.
func TestNativeRecordedChildrenHoldIsNotAcceptedUnderMain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		admission string
		start     string
		done      string
	}{
		{"legion-v19.57.3", "12:15", "13:15"},
		{"main", "10:00", "11:00"},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Gates = openedGate(t, "09:00")
			parent := fixtureIssue(t, "ACME-2", "09:00")
			parent.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:00")}}
			parent.Timeline.Entries = entered(t, root.Key, "09:00")
			parent.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "12:15"),
				From: string(phase.Merging), Reason: "children", EndedBy: "released"}}
			parent.Timeline.Moves = []window.PhaseMove{
				{At: at(t, "09:00"), To: string(phase.Held)},
				{At: at(t, "12:15"), From: string(phase.Held), To: string(phase.Done)},
			}
			child := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00"))
			child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "09:00")}}
			child.Timeline.Entries = entered(t, root.Key, "10:00")
			got := runFixture(t, fixtureWindow(t, 3, root, parent, child), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			if actual := got.Issues[child.Key]; !actual.FirstStart.Equal(at(t, row.start)) || !actual.Done.Equal(at(t, row.done)) {
				t.Errorf("%s ran as %s; want %s to %s", child.Key, showIssue(actual), row.start, row.done)
			}
		})
	}
}

// The simulated parent must wait for its child without that wait being mistaken for
// acceptance. Releasing this hold follows the child's simulated completion.
func TestMainAParentHeldBeforeRetroDoesNotDeadlockItsChild(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "09:00", approvedReview(t, "09:00", "10:00"),
		work(t, phase.Step, "10:00", "11:00"), mergedWork(t, "12:00", "12:30"))
	parent.Gates = openedGate(t, "09:00")
	parent.Timeline.Entries = entered(t, parent.Key, "09:00")
	child := fixtureIssue(t, "ACME-2", "11:15", work(t, phase.Planning, "11:15", "12:00"))
	child.Status = append([]window.StatusAt{{At: at(t, "10:30"), Status: "backlog"}}, child.Status...)
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:30")}}
	child.Timeline.Entries = entered(t, parent.Key, "11:15")
	got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
		Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		parent.Key: ran(t, "09:00", []string{"09:00-11:00", "12:00-12:30"}, "12:30"),
		child.Key:  ran(t, "11:15", []string{"11:15-12:00"}, "12:00"),
	})
}

// The root fallback also reads the children that hold that root before retro. Once its
// child's delayed work closes, the root becomes accepted; the waiting member must not use
// the freed slot before the root's merge. The root's merge ends held_merge with no leave, so
// the root waits in verifying and its tree stays live while that merge ends its acceptance.
func TestMainRecordedRootFallbackTracksItsChildHeldAcceptance(t *testing.T) {
	t.Parallel()
	merged := mergedWork(t, "11:30", "12:30")
	merged.EndedBy = "held_merge"
	root := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Step, "09:00", "10:00"), merged)
	root.Timeline.Leaves = nil
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Gates = openedGate(t, "09:00")
	child := fixtureIssue(t, "ACME-2", "09:30", work(t, phase.Planning, "09:30", "10:15"))
	child.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:30")}}
	child.Timeline.Entries = entered(t, root.Key, "09:30")
	member := fixtureIssue(t, "ACME-3", "10:05", work(t, phase.Planning, "10:05", "10:35"))
	member.Parents = []window.ParentLink{{Parent: "ACME-9", From: at(t, "10:05")}}
	member.Timeline.Entries = entered(t, root.Key, "10:05")
	got := runFixture(t, fixtureWindow(t, 1, root, child, member), Options{
		Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	if actual := got.Issues[child.Key]; !actual.FirstStart.Equal(at(t, "10:00")) || !actual.Done.Equal(at(t, "10:45")) {
		t.Errorf("%s ran as %s; want 10:00 to 10:45", child.Key, showIssue(actual))
	}
	if actual := got.Issues[member.Key]; !actual.FirstStart.Equal(at(t, "12:30")) || !actual.Done.Equal(at(t, "13:00")) {
		t.Errorf("%s ran as %s; want 12:30 to 13:00", member.Key, showIssue(actual))
	}
}

// Main's merge has already left the accepted phases while its parallel retro continues.
func TestMainAMergedAncestorDoesNotHoldAChildThroughItsRetro(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Gates = openedGate(t, "09:00")
	parent := fixtureIssue(t, "ACME-2", "09:00", mergedWork(t, "09:00", "10:00"),
		work(t, phase.Retro, "10:00", "12:00"))
	parent.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:00")}}
	parent.Timeline.Entries = entered(t, root.Key, "09:00")
	child := fixtureIssue(t, "ACME-3", "10:30", work(t, phase.Planning, "10:30", "11:30"))
	child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "10:30")}}
	child.Timeline.Entries = entered(t, root.Key, "10:30")
	got := runFixture(t, fixtureWindow(t, 3, root, parent, child), Options{
		Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	if actual := got.Issues[child.Key]; !actual.FirstStart.Equal(at(t, "10:30")) || !actual.Done.Equal(at(t, "11:30")) {
		t.Errorf("%s ran as %s; want 10:30 to 11:30", child.Key, showIssue(actual))
	}
}

// A new entry with no work stands at admitted, not at the earlier generation's last phase.
func TestNativeAnUnworkedReentryDoesNotKeepAnOldAcceptance(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "main"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Gates = openedGate(t, "09:00")
			parent := fixtureIssue(t, "ACME-2", "09:00")
			parent.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "09:00")}}
			parent.Timeline.Entries = append(entered(t, root.Key, "09:00"),
				window.Entry{At: at(t, "11:00"), Tree: root.Key, Generation: 2, Reopen: true})
			parent.Timeline.Moves = []window.PhaseMove{{At: at(t, "09:15"), To: string(phase.Retro)}}
			parent.Timeline.Leaves = []window.Leave{{At: at(t, "10:00"), Status: "done"}}
			child := fixtureIssue(t, "ACME-3", "11:30", work(t, phase.Planning, "11:30", "12:30"))
			child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "11:30")}}
			child.Timeline.Entries = entered(t, root.Key, "11:30")
			got := runFixture(t, fixtureWindow(t, 3, root, parent, child), Options{
				Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			if actual := got.Issues[child.Key]; !actual.FirstStart.Equal(at(t, "11:30")) || !actual.Done.Equal(at(t, "12:30")) {
				t.Errorf("%s ran as %s; want 11:30 to 12:30", child.Key, showIssue(actual))
			}
		})
	}
}

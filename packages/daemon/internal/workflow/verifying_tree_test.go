package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A child can start before its root merges, but its work still holds the root's close.

// lineOffersASlot says whether the waiting line offers key one of the project's slots, read as
// an admission pass reads it (record.ReadLineFacts, record.Waiting).
func lineOffersASlot(t *testing.T, rig *waitRig, key string) bool {
	t.Helper()
	offered := false
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		issues, err := records.LiveIssues(t.Context(), tx, "LEGION")
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(t.Context(), tx, records, "LEGION", issues, nil)
		if err != nil {
			return err
		}
		line, _ := record.Waiting(issues, nil, facts)
		offered = slices.ContainsFunc(line, func(entry record.LineEntry) bool { return entry.Issue.Key == key })
		return nil
	})
	return offered
}

// beneath is the keys the stored wait of key names as the issues beneath it.
func (r *waitRig) beneath(key string) []string {
	r.t.Helper()
	var keys []string
	for _, item := range r.stored(key).Beneath {
		keys = append(keys, item.Key)
	}
	return keys
}

func TestAMergedRootWaitsForAChildThatWasReadyBeforeItsMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.seedChild(waitChild, phase.Admitted, "todo")
	seedGate(t, rig.pool, record.DesignGate{Issue: waitRoot, ArtifactID: "spec-208", LatestVersion: 1, ApprovedVersion: new(1)})

	if !lineOffersASlot(t, rig, waitChild) {
		t.Fatalf("the line offers %s no slot before %s merges", waitChild, waitRoot)
	}

	rig.mergeRoot()

	rig.stands(waitRoot, phase.Verifying, "testing")
	if record.Accepted(rig.issue(waitRoot)) {
		t.Fatalf("%s in verifying reads as accepted, want not: its head merged already", waitRoot)
	}
	if !lineOffersASlot(t, rig, waitChild) {
		t.Fatalf("the line offers %s no slot after its root's merge, want it started", waitChild)
	}
	if got := rig.beneath(waitRoot); !slices.Equal(got, []string{waitChild}) {
		t.Fatalf("the stored wait's issues beneath %s = %v, want %s", waitRoot, got, waitChild)
	}
}

// A child whose own close waits in verifying holds its parent's close and not its sign-off: the
// parent's head should carry the child's merged work, which it does, so the sign-off is taken,
// while the parent's own close waits for the child until it closes. The control is the same child
// at work in implementing, whose sign-off is refused.
func TestAChildInVerifyingHoldsTheCloseAndNotTheSignOff(t *testing.T) {
	t.Parallel()
	t.Run("the sign-off is taken", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Accepting, "needs_review")
		rig.seedChild(waitChild, phase.Verifying, "testing")
		result := rig.fact(rootsSignOff(t, rig.pool, rig.engine, waitRoot))
		if result.Refusal != nil {
			t.Fatalf("the sign-off over a child in verifying = %+v, want it taken", result.Refusal)
		}
		rig.stands(waitRoot, phase.Retro, "retro")
	})

	t.Run("control: a child at work holds the sign-off", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Accepting, "needs_review")
		rig.seedChild(waitChild, phase.Implementing, "in_progress")
		result := rig.fact(rootsSignOff(t, rig.pool, rig.engine, waitRoot))
		if result.Refusal == nil || result.Refusal.Code != signOffChildInWorkflow {
			t.Fatalf("the sign-off over a child at work = %+v, want %s", result.Refusal, signOffChildInWorkflow)
		}
	})

	t.Run("the close waits for it", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.seedChild(waitChild, phase.Verifying, "testing")
		rig.mergeRoot()
		if got := rig.beneath(waitRoot); !slices.Equal(got, []string{waitChild}) {
			t.Fatalf("the stored wait's issues beneath %s = %v, want %s: a child in verifying holds the close", waitRoot, got, waitChild)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.stands(waitRoot, phase.Verifying, "testing")
	})
}

// A backlog child holds the close without a Legion record of its own, because the checks read
// the open Dispatch children.
func TestTheCloseWaitsForAFiledChildInBacklog(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	filed := []dispatch.IssueChild{{Key: "LEGION-290", Status: "backlog"}}

	rig.read(waitRoot, answerOf(waitRoot, filed, passing("c-after", waitRootMerge)))

	rig.stands(waitRoot, phase.Verifying, "testing")
	stored := rig.stored(waitRoot)
	if len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != "LEGION-290" {
		t.Fatalf("the stored wait's open children = %+v, want the filed child in backlog", stored.OpenChildren)
	}
}

// A closed tree's member on its next change moves to the tree its own link names once that change
// ends, not before: the link owes the move, and the end of the change decides it again. Its
// controls: the same flow with the owed mark removed stays where it was, and a member with no
// change of its own moves at its link.
func TestAClosedTreesMemberOnItsNextChangeMovesWhenTheChangeEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change bool
		forget bool
		moves  bool
	}{
		{name: "its next change ends", change: true, moves: true},
		{name: "control: the owed mark removed", change: true, forget: true},
		{name: "control: no change of its own", moves: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			if tc.change {
				startedChange(t, rig, waitChild)
			} else {
				rig.seedRoot(phase.Done, "done")
				rig.seedChild(waitChild, phase.Admitted, "todo")
				member := rig.issue(waitChild)
				member.Generation = changeGeneration
				seedIssue(t, rig.pool, member)
				seedGate(t, rig.pool, record.DesignGate{Issue: waitChild, ArtifactID: "spec-209", LatestVersion: 1, ApprovedVersion: new(1)})
			}
			closed := rig.issue(waitRoot)
			closed.Status, closed.DispatchStatus = record.DoneStatus, record.DoneStatus
			lingered := rig.now.Add(-time.Hour)
			closed.LingerUntil = &lingered
			seedAt(t, rig.pool, closed, phase.Done)
			member := rig.issue(waitChild)
			before, gates := member, gatesOf(t, rig.pool, waitChild)
			other := otherRoot(t, rig.pool)

			var moved bool
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				var err error
				moved, err = rig.engine.AdoptMember(t.Context(), tx, &member, intake.DispatchIssue{Key: waitChild, Seq: before.LastDispatchSeq + 1,
					Parent: other.Key, ParentChanged: true})
				return err
			})
			if !tc.change {
				if got := rig.issue(waitChild); !moved || got.Tree != other.Key {
					t.Fatalf("%s with no change of its own: moved %t, in the tree of %s, want it moved to %s", waitChild, moved, got.Tree, other.Key)
				}
				return
			}
			got := rig.issue(waitChild)
			if moved || got.Tree != waitRoot || got.Generation != before.Generation || got.NextChange != before.NextChange {
				t.Fatalf("%s on its change after the link: moved %t, in the tree of %s at generation %d with change %d, want it in %s at %d with change %d",
					waitChild, moved, got.Tree, got.Generation, got.NextChange, waitRoot, before.Generation, before.NextChange)
			}
			if now := gatesOf(t, rig.pool, waitChild); len(now) != len(gates) {
				t.Fatalf("%s's gates after the link = %+v, want them as they were, %+v", waitChild, now, gates)
			}
			// The parent the event showed, which admission records as the observation.
			got.Parent = record.ParentOf(other.Key)
			seedAt(t, rig.pool, got, got.Phase)
			if tc.forget {
				if _, err := rig.pool.Exec(t.Context(), `delete from processed_events where source = 'member-move-owed'`); err != nil {
					t.Fatalf("delete the owed member moves: %v", err)
				}
			}

			rig.readAt(waitChild, changeGeneration, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
			ended := rig.issue(waitChild)
			if record.OnNextChange(ended) {
				t.Fatalf("%s after a passing read stands on change %d, want its change ended: the premise of this case", waitChild, ended.NextChange)
			}
			want := waitRoot
			if tc.moves {
				want = other.Key
			}
			if ended.Tree != want || ended.Generation != before.Generation {
				t.Fatalf("%s once its change ended stands in the tree of %s at generation %d, want the tree of %s at generation %d",
					waitChild, ended.Tree, ended.Generation, want, before.Generation)
			}
		})
	}
}

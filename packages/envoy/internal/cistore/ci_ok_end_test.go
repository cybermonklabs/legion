package cistore

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func TestTheRecordKeepsTheCIOKRunFromBeforeTheEndBesideALaterOne(t *testing.T) {
	t.Parallel()
	s := &Store{clock: clocktest.New(time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC))}
	before := contracts.CIOKEvidenceEnd.Add(-time.Hour).Format(time.RFC3339)
	after := contracts.CIOKEvidenceEnd.Add(time.Hour).Format(time.RFC3339)
	run := func(id uint64, status, conclusion, observed, started string) contracts.CIObservation {
		return contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: "h1", CheckName: "ci-ok",
			CheckRunID: id, Status: status, Conclusion: conclusion, ObservedAt: observed, StartedAt: started}
	}
	kept := func(st *State) uint64 { return uint64(st.Checks["ci-ok"].BeforeCIOKEnd.CheckRunID) }

	t.Run("a later run in progress, then completed", func(t *testing.T) {
		t.Parallel()
		st := &State{}
		s.applyCheckRun(st, run(1, "completed", "success", before, before))
		if got := kept(st); got != 0 {
			t.Fatalf("a run from before the end alone keeps run %d beside it, want none", got)
		}
		s.applyCheckRun(st, run(2, "in_progress", "", after, after))
		if got := kept(st); got != 1 {
			t.Fatalf("a later run in progress keeps run %d beside it, want 1", got)
		}
		s.applyCheckRun(st, run(2, "completed", "failure", after, after))
		if got := kept(st); got != 1 {
			t.Fatalf("the later run completed keeps run %d beside it, want 1", got)
		}
	})

	t.Run("the earlier run arriving late re-arms a settled record", func(t *testing.T) {
		t.Parallel()
		st := &State{}
		s.applyCheckRun(st, run(2, "completed", "success", after, after))
		st.SettledEmitted, st.SettledHash = true, st.Hash()
		generation := st.Generation
		if applied, decided := s.applyCheckRun(st, run(1, "completed", "success", before, before)); !applied || decided != DecisionTransition {
			t.Fatalf("the earlier run arriving late changed the record %t as %q, want it kept as a transition", applied, decided)
		}
		if got := kept(st); got != 1 || st.Checks["ci-ok"].CheckRunID != 2 {
			t.Fatalf("the record holds run %d and keeps run %d, want 2 and 1", st.Checks["ci-ok"].CheckRunID, got)
		}
		if st.SettledEmitted || st.SettledHash != "" || st.Generation != generation+1 {
			t.Fatalf("the record is settled %t at %q, generation %d, want it re-armed past generation %d", st.SettledEmitted, st.SettledHash, st.Generation, generation)
		}
	})

	t.Run("the earlier run sent again with its start is a repeat", func(t *testing.T) {
		t.Parallel()
		st := &State{}
		s.applyCheckRun(st, run(2, "completed", "success", after, after))
		if _, decided := s.applyCheckRun(st, run(1, "completed", "success", before, "")); decided != DecisionTransition {
			t.Fatalf("the earlier run arriving late with no start is a %q, want a transition", decided)
		}
		if applied, decided := s.applyCheckRun(st, run(1, "completed", "success", before, before)); !applied || decided != DecisionRepeat {
			t.Fatalf("the earlier run sent again with its start changed the record %t as %q, want its start kept as a repeat", applied, decided)
		}
		if got := st.Checks["ci-ok"].BeforeCIOKEnd.StartedAt; got != before {
			t.Fatalf("the record keeps the earlier run's start %q, want %q", got, before)
		}
		if _, decided := s.applyCheckRun(st, run(1, "completed", "failure", after, before)); decided != DecisionTransition {
			t.Fatalf("the earlier run sent again with another conclusion is a %q, want a transition", decided)
		}
	})

	t.Run("a replay of a run a later one replaced is a repeat", func(t *testing.T) {
		t.Parallel()
		st := &State{}
		s.applyCheckRun(st, run(1, "completed", "success", before, before))
		s.applyCheckRun(st, run(2, "completed", "success", after, after))
		s.applyCheckRun(st, run(3, "completed", "success", after, after))
		if _, decided := s.applyCheckRun(st, run(2, "completed", "success", after, after)); decided != DecisionRepeat {
			t.Fatalf("run 2 delivered again unchanged is a %q, want a repeat", decided)
		}
		if _, decided := s.applyCheckRun(st, run(2, "completed", "failure", after, after)); decided != DecisionTransition {
			t.Fatalf("run 2 delivered again with another conclusion is a %q, want a transition", decided)
		}
	})

	t.Run("a run that began before the end and completed after it", func(t *testing.T) {
		t.Parallel()
		st := &State{}
		s.applyCheckRun(st, run(1, "completed", "success", before, before))
		s.applyCheckRun(st, run(2, "completed", "failure", after, before))
		if got := kept(st); got != 0 {
			t.Fatalf("a later run that began before the end keeps run %d beside it, want none: it decides itself", got)
		}
	})

	t.Run("two records at one commit, in either order", func(t *testing.T) {
		t.Parallel()
		earlier, later := &State{Owner: "acme", Repo: "widgets", Number: "7", SHA: "h1"}, &State{Owner: "acme", Repo: "widgets", Number: "8", SHA: "h1"}
		s.applyCheckRun(earlier, run(1, "completed", "success", before, before))
		s.applyCheckRun(later, run(2, "completed", "success", after, after))
		for _, order := range [][]State{{*earlier, *later}, {*later, *earlier}} {
			merged := MergeStates(order...).Checks["ci-ok"]
			if merged.CheckRunID != 2 || merged.BeforeCIOKEnd.CheckRunID != 1 {
				t.Fatalf("the fold of #%s then #%s holds run %d and keeps run %d, want 2 and 1",
					order[0].Number, order[1].Number, merged.CheckRunID, merged.BeforeCIOKEnd.CheckRunID)
			}
		}
	})
}

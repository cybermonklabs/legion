package cievidence_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// observation is check run 9700 in status, with the conclusion and times GitHub gives a run in it.
func observation(status cievidence.RunStatus, conclusion cievidence.Conclusion) cievidence.CheckRun {
	run := everyFieldRun(9700)
	run.Status, run.Conclusion, run.Unresolved, run.Read, run.Seq, run.Epoch = status, conclusion, false, nil, 0, 0
	if status != cievidence.RunCompleted {
		run.CompletedAt = time.Time{}
	}
	return run
}

// taken is run as the record holds it, taken at the record sequence seq.
func taken(run cievidence.CheckRun, seq uint64) cievidence.CheckRun {
	run.Seq = seq
	return run
}

// readAt is run as a read answer of boundary, read at at, gives it.
func readAt(run cievidence.CheckRun, boundary uint64, at time.Time) cievidence.CheckRun {
	run.Read = &cievidence.ReadPoint{Boundary: boundary, ReadAt: at}
	return run
}

func unresolved(run cievidence.CheckRun) cievidence.CheckRun {
	run.Unresolved = true
	return run
}

// held is run as the build before the contract wrote it: its id, name, status, conclusion and
// URL, and none of its other fields.
func held(run cievidence.CheckRun) cievidence.CheckRun {
	return cievidence.CheckRun{ID: run.ID, Name: run.Name, Status: run.Status, Conclusion: run.Conclusion, URL: run.URL, Held: true}
}

// opposite is the order of b against a, where order is a's against b.
func opposite(order cievidence.Order) cievidence.Order {
	switch order {
	case cievidence.Newer:
		return cievidence.Older
	case cievidence.Older:
		return cievidence.Newer
	default:
		return order
	}
}

// TestCompareRunOrdersBySourceAndReadAnswer holds CompareRun to the source's order of two
// observations of one check run, read answers among them: every pair of statuses, whether either
// side is a read answer; equal observations; two different completions, unresolved; a read
// answer's boundary, which settles what the record took at or before it and not what it took
// after; its read time, by which the later of two reads wins; a held run; and, of two runs of one
// name, the higher id.
func TestCompareRunOrdersBySourceAndReadAnswer(t *testing.T) {
	queued := observation(cievidence.RunQueued, "")
	running := observation(cievidence.RunInProgress, "")
	passed := observation(cievidence.RunCompleted, cievidence.ConclusionSuccess)
	failed := observation(cievidence.RunCompleted, cievidence.ConclusionFailure)
	readTime := observedAt.Add(3 * time.Hour)

	t.Run("every pair of statuses", func(t *testing.T) {
		statuses := []cievidence.CheckRun{queued, running, passed}
		sources := map[string]func(cievidence.CheckRun) cievidence.CheckRun{
			"an observation": func(run cievidence.CheckRun) cievidence.CheckRun { return taken(run, 40) },
			"a read answer":  func(run cievidence.CheckRun) cievidence.CheckRun { return readAt(run, 40, readTime) },
		}
		for heldIndex, heldRun := range statuses {
			for incomingIndex, incomingRun := range statuses {
				if heldIndex == incomingIndex {
					continue
				}
				want := cievidence.Newer
				if incomingIndex < heldIndex {
					want = cievidence.Older
				}
				for heldName, heldSource := range sources {
					for incomingName, incomingSource := range sources {
						h, i := heldSource(heldRun), incomingSource(incomingRun)
						if got := cievidence.CompareRun(h, i); got != want {
							t.Errorf("%s %s after %s %s is %s, want %s", incomingName, i.Status, heldName, h.Status, got, want)
						}
					}
				}
			}
		}
	})

	for _, tc := range []struct {
		name              string
		held, incoming    cievidence.CheckRun
		want              cievidence.Order
		swappedIsOpposite bool // the swapped pair is the opposite order
	}{
		{"an equal observation", taken(passed, 40), passed, cievidence.Equal, true},
		{"an equal observation of a run in progress", taken(running, 40), running, cievidence.Equal, true},
		{"an observation that differs only in its App, slug, URL, suite, workflow event and output", taken(passed, 40), func() cievidence.CheckRun {
			run := passed
			run.AppID, run.AppSlug, run.URL, run.CheckSuiteID, run.WorkflowEvent = 5341305, "legion-merge-window", "https://example.test/other", 41200330002, ""
			run.Output = cievidence.CutOutput("Held by #7", "#9 waits for #7.")
			return run
		}(), cievidence.Equal, true},
		{"two different completions", taken(passed, 40), failed, cievidence.Unresolved, true},
		{"two completions at different times", taken(passed, 40), func() cievidence.CheckRun {
			run := passed
			run.CompletedAt = run.CompletedAt.Add(time.Minute)
			return run
		}(), cievidence.Unresolved, true},
		{"a later start of a run in progress", taken(running, 40), func() cievidence.CheckRun {
			run := running
			run.StartedAt = run.StartedAt.Add(time.Minute)
			return run
		}(), cievidence.Newer, true},
		{"an unresolved run and another differing completion", unresolved(taken(passed, 40)), failed, cievidence.Unresolved, false},
		{"an unresolved run and the observation it holds", unresolved(taken(passed, 40)), passed, cievidence.Equal, false},
		{"a read answer that differs from a completion taken at its boundary", taken(passed, 40), readAt(failed, 40, readTime), cievidence.Newer, false},
		{"a read answer that differs from a completion taken before its boundary", taken(passed, 39), readAt(failed, 40, readTime), cievidence.Newer, false},
		{"a read answer that differs from a completion taken after its boundary", taken(passed, 41), readAt(failed, 40, readTime), cievidence.Unresolved, false},
		{"a read answer equal to a completion taken after its boundary", taken(passed, 41), readAt(passed, 40, readTime), cievidence.Equal, false},
		{"a read answer of an unresolved run taken at its boundary", unresolved(taken(passed, 40)), readAt(passed, 40, readTime), cievidence.Newer, false},
		{"a read answer of an unresolved run taken after its boundary", unresolved(taken(passed, 41)), readAt(failed, 40, readTime), cievidence.Unresolved, false},
		{"a stale completion after a read answer", taken(readAt(passed, 40, readTime), 42), failed, cievidence.Unresolved, false},
		{"a differing completion at a position the held read answer's boundary covers", taken(readAt(passed, 40, readTime), 42), taken(failed, 40), cievidence.Older, false},
		{"a differing completion at a position after the held read answer's boundary", taken(readAt(passed, 40, readTime), 42), taken(failed, 41), cievidence.Unresolved, false},
		{"an equal completion after a read answer", taken(readAt(passed, 40, readTime), 42), passed, cievidence.Equal, false},
		{"a later read answer that differs", taken(readAt(passed, 40, readTime), 42), readAt(failed, 41, readTime.Add(time.Minute)), cievidence.Newer, true},
		{"an older read answer that differs, arriving last", taken(readAt(passed, 40, readTime), 42), readAt(failed, 39, readTime.Add(-time.Minute)), cievidence.Older, true},
		{"a read answer of a run in progress that started later", taken(running, 40), readAt(func() cievidence.CheckRun {
			run := running
			run.StartedAt = run.StartedAt.Add(time.Minute)
			return run
		}(), 40, readTime), cievidence.Older, false},
		{"a full observation of a run the build before wrote", taken(held(passed), 40), passed, cievidence.Equal, true},
		{"a read answer of a run the build before wrote", taken(held(passed), 40), readAt(passed, 40, readTime), cievidence.Equal, false},
		{"a differing completion of a run the build before wrote", taken(held(passed), 40), failed, cievidence.Unresolved, true},
		{"a run of a higher id", taken(passed, 40), func() cievidence.CheckRun {
			run := queued
			run.ID = passed.ID + 1
			return run
		}(), cievidence.Newer, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cievidence.CompareRun(tc.held, tc.incoming); got != tc.want {
				t.Fatalf("CompareRun = %s, want %s", got, tc.want)
			}
			if !tc.swappedIsOpposite {
				return
			}
			if got := cievidence.CompareRun(tc.incoming, tc.held); got != opposite(tc.want) {
				t.Fatalf("in the other order CompareRun = %s, want %s", got, opposite(tc.want))
			}
		})
	}

	t.Run("the higher id is the newest run of a name", func(t *testing.T) {
		run := func(id, app int64, name string) cievidence.CheckRun {
			r := everyFieldRun(id)
			r.AppID, r.Name = app, name
			return r
		}
		runs := []cievidence.CheckRun{run(100, 15368, "build"), run(300, 5341305, "build"), run(200, 15368, "build"), run(900, 15368, "lint")}
		if newest, ok := cievidence.NewestRunOfName(runs, "build"); !ok || newest.ID != 300 || newest.AppID != 5341305 {
			t.Errorf("the newest run of build is %d of App %d (%t), want 300 of App 5341305", newest.ID, newest.AppID, ok)
		}
		if _, ok := cievidence.NewestRunOfName(runs, "test"); ok {
			t.Error("NewestRunOfName finds a run of test among runs that hold none")
		}
	})
}

// TestAReadAnswerSettlesByTheEpochThenTheSequence holds a read answer's boundary and the state the
// record holds to stream positions, each an (epoch, sequence) pair compared epoch first: a stream
// created again numbers its messages from 1 under a newer epoch (its created time in microseconds),
// so a read whose boundary is in a newer epoch settles a completion taken at any sequence of an
// older one, and a read whose boundary is in an older epoch settles no completion of a newer one,
// whatever their sequences; and a completion published at a position a held read answer's boundary
// covers is one that read saw, older than it, while one after it differs and is unresolved. Within
// one epoch the sequence decides, as before.
func TestAReadAnswerSettlesByTheEpochThenTheSequence(t *testing.T) {
	const older, newer = int64(1765100000000000), int64(1765200000000000)
	passed := observation(cievidence.RunCompleted, cievidence.ConclusionSuccess)
	failed := observation(cievidence.RunCompleted, cievidence.ConclusionFailure)
	readTime := observedAt.Add(3 * time.Hour)
	takenAt := func(run cievidence.CheckRun, epoch int64, seq uint64) cievidence.CheckRun {
		run.Epoch, run.Seq = epoch, seq
		return run
	}
	readIn := func(run cievidence.CheckRun, epoch int64, boundary uint64) cievidence.CheckRun {
		run.Read = &cievidence.ReadPoint{Boundary: boundary, BoundaryEpoch: epoch, ReadAt: readTime}
		return run
	}
	for _, tc := range []struct {
		name           string
		held, incoming cievidence.CheckRun
		want           cievidence.Order
	}{
		{"a read of a newer epoch against a completion of an older epoch at a higher sequence",
			takenAt(passed, older, 5000), readIn(failed, newer, 10), cievidence.Newer},
		{"a read of an older epoch against a completion of a newer epoch at a lower sequence",
			takenAt(passed, newer, 10), readIn(failed, older, 5000), cievidence.Unresolved},
		{"a read of one epoch against a completion taken at its boundary",
			takenAt(passed, newer, 10), readIn(failed, newer, 10), cievidence.Newer},
		{"a read of one epoch against a completion taken after its boundary",
			takenAt(passed, newer, 11), readIn(failed, newer, 10), cievidence.Unresolved},
		{"a read of a newer epoch against an unresolved run of an older epoch",
			unresolved(takenAt(passed, older, 5000)), readIn(passed, newer, 1), cievidence.Newer},
		{"a read of an older epoch against an unresolved run of a newer epoch",
			unresolved(takenAt(passed, newer, 1)), readIn(failed, older, 5000), cievidence.Unresolved},
		{"a completion of an older epoch at a higher sequence against a held read of a newer epoch",
			takenAt(readIn(passed, newer, 10), newer, 12), takenAt(failed, older, 5000), cievidence.Older},
		{"a completion of a newer epoch at a lower sequence against a held read of an older epoch",
			takenAt(readIn(passed, older, 5000), older, 5002), takenAt(failed, newer, 1), cievidence.Unresolved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cievidence.CompareRun(tc.held, tc.incoming); got != tc.want {
				t.Fatalf("CompareRun = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestCompareStatusOrdersByCreatedAt holds CompareStatus to GitHub's created_at of two statuses of
// one context, so a newer pending replaces an older success, then to GitHub's status id at an
// equal created_at, in either order.
func TestCompareStatusOrdersByCreatedAt(t *testing.T) {
	success := everyFieldStatus("legion/tester", 7301, cievidence.StateSuccess)
	pending := success
	pending.ID, pending.State, pending.CreatedAt = 7302, cievidence.StatePending, success.CreatedAt.Add(time.Minute)
	sameTimeHigherID := success
	sameTimeHigherID.ID, sameTimeHigherID.State = 7303, cievidence.StateFailure
	otherFields := success
	otherFields.Description, otherFields.TargetURL = "rerun", "https://example.test/rerun"
	otherState := success
	otherState.State = cievidence.StateError
	for _, tc := range []struct {
		name           string
		held, incoming cievidence.Status
		want           cievidence.Order
	}{
		{"a newer pending after an older success", success, pending, cievidence.Newer},
		{"an older success after a newer pending", pending, success, cievidence.Older},
		{"a higher id at the same created_at", success, sameTimeHigherID, cievidence.Newer},
		{"a lower id at the same created_at", sameTimeHigherID, success, cievidence.Older},
		{"the same status", success, success, cievidence.Equal},
		{"the same status, its other fields read again", success, otherFields, cievidence.Equal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cievidence.CompareStatus(tc.held, tc.incoming); got != tc.want {
				t.Fatalf("CompareStatus = %s, want %s", got, tc.want)
			}
		})
	}
	if first, second := cievidence.CompareStatus(success, otherState), cievidence.CompareStatus(otherState, success); first == cievidence.Equal || second != opposite(first) {
		t.Errorf("two states of one status are %s and, in the other order, %s: want one of them newer in either order", first, second)
	}
}

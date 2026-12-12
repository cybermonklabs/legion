package sim

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The native handover sets HandedOverFrom while this already-running member keeps its old
// row. Its own promotion has not happened at the window boundary, which is the handover itself.
func carriedRootReleaseFixture(t *testing.T) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "08:00", work(t, phase.Planning, "09:00", "13:00"))
	root.Status = append(root.Status, window.StatusAt{At: at(t, "09:00"), Status: "in_progress"})
	root.Timeline.Entries = []window.Entry{{At: at(t, "08:00"), Tree: "ACME-9", Generation: 1,
		Trees: []window.TreeAt{{At: at(t, "10:00"), Tree: root.Key}}}}
	putNativeHandover(t, root, "10:00", "ACME-9", "")
	root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00")}}
	root.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "09:15")}}
	next := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00"))
	rank(t, root, "P1", "a")
	rank(t, next, "P1", "b")
	w := fixtureWindow(t, 1, root, waitFactIssue(t, "ACME-2", ""), next, fixtureIssue(t, "ACME-9", "08:00"))
	w.From, w.To = at(t, "10:00"), at(t, "12:00")
	return w
}

func TestNativeQueuedRootKeepsItsCarriedRowForEitherWait(t *testing.T) {
	t.Parallel()
	for _, admission := range recordedReleases[1:] {
		for _, wait := range []string{WaitLink, WaitChildren} {
			t.Run(admission+"/"+wait, func(t *testing.T) {
				t.Parallel()
				w := carriedRootReleaseFixture(t)
				r, err := prepare(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
				if err != nil {
					t.Fatal(err)
				}
				holder := r.issues["ACME-1"]
				if !holder.running || !holder.slot {
					t.Fatal("fixture did not carry running work and its row")
				}
				got := r.admission.Pass(Pass{At: w.From, Kind: PassTree, Cap: 1,
					Holding: []IssueState{r.stateOf(holder, wait)},
					Line:    []IssueState{{Key: "ACME-3", Phase: phase.Planning}}})
				if !reflect.DeepEqual(got, Decision{}) {
					t.Errorf("queued holder's row was available to another issue: %+v", got)
				}
			})
		}
	}
}

// A queued carried holder belongs in the native line even while its work runs on a row.
// Promotion opens its own tree; another pass then treats it as ordinary started work.
func TestNativeQueuedRootPromotionDoesNotRestartCarriedWork(t *testing.T) {
	t.Parallel()
	for _, admission := range recordedReleases[1:] {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			w := carriedRootReleaseFixture(t)
			r, err := prepare(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
			if err != nil {
				t.Fatal(err)
			}
			root, next := r.issues["ACME-1"], r.issues["ACME-3"]
			piece, ran, left, gen := root.piece, root.ran, root.left, root.gen
			base, due, since, first, flight := root.base, root.dueAt, root.since, root.firstStart, root.flight
			pieces := len(root.current().pieces)
			observed := &nativeWaitReleaseObserver{AdmissionRule: r.admission}
			r.admission = observed
			r.pass(PassTree)
			if observed.offersOf(root.key) != 1 {
				t.Fatalf("running holder was not promoted exactly once: %+v", observed.offered)
			}
			if !root.slot || len(root.slots) != 1 || !root.slots[0].Given.IsZero() || !next.firstStart.IsZero() {
				t.Fatalf("promotion lost or duplicated capacity: root slots %+v, next start %s", root.slots, next.firstStart)
			}
			// The next pass sees the cleared mark. Its unchanged link gives the row back,
			// and another candidate takes it; the running work neither restarts nor promotes again.
			r.pass(PassTick)
			if observed.offersOf(root.key) != 1 || root.slot || !next.firstStart.Equal(r.now) || len(root.slots) != 1 ||
				!root.slots[0].Given.Equal(r.now) {
				t.Errorf("second pass = offers %+v, root slots %+v, next start %s", observed.offered, root.slots, next.firstStart)
			}
			if root.piece != piece || root.ran != ran || root.left != left || root.gen != gen || root.base != base ||
				root.dueAt != due || root.since != since || root.firstStart != first || root.flight != flight ||
				len(root.current().pieces) != pieces || !root.running {
				t.Error("promotion or its next pass changed the carried piece, remaining work, due, flight or filing base")
			}
		})
	}
}

func TestNativeUnknownHistoricalQueuedRootRefusesANumericProjection(t *testing.T) {
	t.Parallel()
	for _, history := range []string{"handover without clear", "future proof is not initial evidence", "legacy ownership only"} {
		t.Run(history, func(t *testing.T) {
			t.Parallel()
			w := carriedRootReleaseFixture(t)
			w.From = at(t, "10:30")
			root := w.Issues["ACME-1"]
			switch history {
			case "future proof is not initial evidence":
				putNativeHandover(t, root, "10:00", "ACME-9", "11:00")
			case "legacy ownership only":
				putNativeHandover(t, root, "", "", "")
			}
			for _, seeds := range []bool{false, true} {
				opts := Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1, Seeds: []uint64{1, 2}}
				var err error
				if seeds {
					var got Report
					got, err = RunSeeds(w, opts)
					if err != nil && !reflect.DeepEqual(got, Report{}) {
						t.Error("incomplete multi-seed run returned a numeric report")
					}
				} else {
					var got Result
					got, err = Run(w, opts)
					if err != nil && !reflect.DeepEqual(got, Result{}) {
						t.Error("incomplete run returned a numeric result")
					}
				}
				if err == nil || !strings.Contains(err.Error(), "unknown-initial-handover") ||
					!strings.Contains(err.Error(), "HandedOverFrom") || !strings.Contains(err.Error(), "10:00:00") ||
					!strings.Contains(err.Error(), "10:30:00") {
					t.Errorf("incomplete error (seeds=%v) = %v; want missing field and exact initial interval", seeds, err)
				}
			}
		})
	}
}

func TestNativeInitialHandoverProofClearsBeforeTheWindow(t *testing.T) {
	t.Parallel()
	w := carriedRootReleaseFixture(t)
	w.From = at(t, "10:30")
	putNativeHandover(t, w.Issues["ACME-1"], "10:00", "ACME-9", "10:15")
	w.Issues["ACME-3"] = fixtureIssue(t, "ACME-3", "10:30", work(t, phase.Planning, "10:30", "11:30"))
	got := runFixture(t, w, Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1})
	root := got.Issues["ACME-1"]
	if len(root.Slots) != 1 || !root.Slots[0].Given.Equal(w.From) || !got.Issues["ACME-3"].FirstStart.Equal(w.From) {
		t.Errorf("proved-running root retained a queued-root exclusion: root %+v, next %+v", root, got.Issues["ACME-3"])
	}
}

func TestNativeSlotlessInitialHandoverRequiresAKnownSlotKeepingPhase(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		phase  phase.Phase
		change func(*testing.T, *window.Window, *window.Issue)
		known  bool
	}{
		{name: "planning", phase: phase.Planning, known: true},
		{name: "implementing", phase: phase.Implementing, known: true},
		{name: "testing", phase: phase.Testing, known: true},
		{name: "reviewing", phase: phase.Reviewing, known: true},
		{name: "held", phase: phase.Held, known: true},
		{
			name: "admitted before any worker segment", known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Workflow = []window.WorkflowSpan{{
					From: at(t, "08:00"), To: at(t, "11:00"), Generation: 1, State: window.WorkflowPreStart,
				}}
			},
		},
		{
			name: "handover exactly at reach", phase: phase.Planning, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				w.Before = window.Duration(30 * time.Minute)
			},
		},
		{name: "accepting", phase: phase.Accepting},
		{name: "retro", phase: phase.Retro},
		{name: "merging", phase: phase.Merging},
		{
			name: "legacy ownership only", phase: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				putNativeHandover(t, root, "", "", "")
			},
		},
		{
			name: "handover before reach", phase: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				w.Before = window.Duration(29 * time.Minute)
			},
		},
		{
			name: "slot granted and released after handover", phase: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:05"), End: at(t, "10:15")}}
			},
		},
		{
			name: "slot already held at handover", phase: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, "10:15")}}
			},
		},
		{
			name: "slot released exactly at handover", phase: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, "10:00")}}
			},
		},
		{
			name: "slot granted exactly at From", phase: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Slots = []window.SlotSpan{{Start: w.From}}
			},
		},
		{
			name: "slot released before handover", phase: phase.Planning, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, "09:59")}}
			},
		},
		{
			name: "slot granted after From", phase: phase.Planning, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "10:31")}}
			},
		},
		{name: "unknown phase at From"},
		{
			name: "previous generation phase is not initial evidence",
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Segments = append([]window.WorkSegment{work(t, phase.Planning, "09:00", "10:10")},
					root.Timeline.Segments...)
				root.Timeline.Entries = append(root.Timeline.Entries,
					window.Entry{At: at(t, "10:20"), Tree: root.Key, Generation: 2, Reopen: true})
				root.Timeline.Leaves = append([]window.Leave{{At: at(t, "10:10"), Status: "backlog"}},
					root.Timeline.Leaves...)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := carriedRootReleaseFixture(t)
			w.From, w.Before = at(t, "10:30"), window.Duration(2*time.Hour)
			root := w.Issues["ACME-1"]
			root.Timeline.Slots = nil
			if row.phase == "" {
				root.Timeline.Segments = []window.WorkSegment{work(t, phase.Planning, "11:00", "13:00")}
			} else {
				root.Timeline.Segments = []window.WorkSegment{work(t, row.phase, "09:00", "13:00")}
			}
			if row.change != nil {
				row.change(t, &w, root)
			}
			opts := Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1}
			r, err := prepare(w, opts)
			if err != nil {
				t.Fatal(err)
			}
			if queued := r.carriedRootQueued(r.issues[root.Key]); queued != row.known {
				t.Errorf("queued = %v, want %v; incomplete = %+v", queued, row.known, r.incomplete)
			}
			got, err := Run(w, opts)
			if row.known {
				if err != nil {
					t.Fatalf("established queued handover refused: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unknown-initial-handover") ||
				!reflect.DeepEqual(got, Result{}) {
				t.Errorf("unestablished initial handover returned result %+v, error %v", got, err)
			}
		})
	}
}

// Caller-supplied windows can name physical held; the raw reader normally keeps the originating
// phase and records its hold separately. Only applicable recorded evidence resolves that stand.
func TestNativeSlotlessInitialHandoverResolvesRecordedHoldOrigin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		from     phase.Phase
		moveFrom phase.Phase
		change   func(*testing.T, *window.Window, *window.Issue)
		known    bool
	}{
		{name: "active hold from merging", from: phase.Merging},
		{name: "active hold from retro", from: phase.Retro},
		{name: "active hold from accepting", from: phase.Accepting},
		{name: "active hold from planning", from: phase.Planning, known: true},
		{name: "active hold from reviewing", from: phase.Reviewing, known: true},
		{name: "active hold with empty origin"},
		{name: "active hold with unrecognized origin", from: phase.Phase("unknown")},
		{name: "active hold explicitly from held", from: phase.Held, known: true},
		{
			name: "workflow span supplies physical held", from: phase.Merging,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Segments = []window.WorkSegment{work(t, phase.Planning, "11:00", "13:00")}
				root.Timeline.Workflow = []window.WorkflowSpan{{
					From: at(t, "10:00"), To: at(t, "11:00"), Generation: 1,
					State: window.WorkflowUnknown, Phase: string(phase.Held),
				}}
			},
		},
		{
			name: "physical held without a supplied hold", known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds = nil
			},
		},
		{
			name: "active origin predates the first physical observation", from: phase.Merging,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds[0].Start = at(t, "07:50")
			},
		},
		{
			name: "active slot-keeping origin predates the first physical observation", from: phase.Planning, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds[0].Start = at(t, "07:50")
			},
		},
		{
			name: "hold starts exactly at From", from: phase.Merging,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds[0].Start = w.From
			},
		},
		{
			name: "future hold is not initial evidence", from: phase.Merging, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds[0].Start = at(t, "10:31")
			},
		},
		{
			name: "hold ended exactly at From", from: phase.Merging, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds[0].End = w.From
			},
		},
		{
			name: "expired hold does not replace a current empty origin", from: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds[0].End = at(t, "10:15")
				root.Holds = append(root.Holds, window.HoldSpan{Start: at(t, "10:20"), End: at(t, "11:00")})
			},
		},
		{
			name: "reset generation ignores an older open hold", from: phase.Merging, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Entries = append(root.Timeline.Entries,
					window.Entry{At: at(t, "10:20"), Tree: root.Key, Generation: 2, Reopen: true})
				root.Timeline.Segments[0].End = at(t, "10:10")
				root.Timeline.Segments = append(root.Timeline.Segments, work(t, phase.Held, "10:20", "13:00"))
				root.Timeline.Leaves = append([]window.Leave{{At: at(t, "10:10"), Status: "backlog"}},
					root.Timeline.Leaves...)
			},
		},
		{
			name: "generation number also fences an older origin", from: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Entries = append(root.Timeline.Entries,
					window.Entry{At: at(t, "10:20"), Tree: root.Key, Generation: 2})
				root.Timeline.Workflow = []window.WorkflowSpan{{
					From: at(t, "10:20"), To: at(t, "11:00"), Generation: 2,
					State: window.WorkflowUnknown, Phase: string(phase.Held),
				}}
				root.Holds = append(root.Holds, window.HoldSpan{Start: at(t, "10:20"), End: at(t, "11:00")})
			},
		},
		{
			name: "active origin survives a later non-reset entry", from: phase.Merging,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Entries = append(root.Timeline.Entries,
					window.Entry{At: at(t, "08:30"), Tree: "ACME-9", Generation: 2, Reopen: true,
						Trees: []window.TreeAt{{At: at(t, "10:00"), Tree: root.Key}}},
					window.Entry{At: at(t, "10:20"), Tree: root.Key, Generation: 2})
				root.Timeline.Workflow = []window.WorkflowSpan{{
					From: at(t, "10:20"), To: at(t, "11:00"), Generation: 2,
					State: window.WorkflowUnknown, Phase: string(phase.Held),
				}}
			},
		},
		{
			name: "move into held from merging", moveFrom: phase.Merging,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds = nil
			},
		},
		{
			name: "move into held from reviewing", moveFrom: phase.Reviewing, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds = nil
			},
		},
		{
			name: "move into held exactly at From", moveFrom: phase.Merging,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds = nil
				root.Timeline.Moves[0].At = w.From
				root.Timeline.Segments = []window.WorkSegment{
					work(t, phase.Merging, "09:00", "10:30"), work(t, phase.Held, "10:30", "13:00"),
				}
			},
		},
		{
			name: "held self-move preserves the originating move", moveFrom: phase.Merging,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds = nil
				root.Timeline.Moves = append(root.Timeline.Moves,
					window.PhaseMove{At: at(t, "10:15"), From: "held", To: "held"})
			},
		},
		{name: "active empty hold does not borrow a move origin", moveFrom: phase.Planning},
		{
			name: "future move is not initial evidence", known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds = nil
				root.Timeline.Segments = []window.WorkSegment{
					work(t, phase.Held, "09:00", "10:31"),
					work(t, phase.Merging, "10:31", "10:32"),
					work(t, phase.Held, "10:32", "13:00"),
				}
				root.Timeline.Moves = []window.PhaseMove{
					{At: at(t, "10:31"), From: "held", To: "merging"},
					{At: at(t, "10:32"), From: "merging", To: "held"},
				}
			},
		},
		{
			name: "expired hold visit does not supply a move origin", moveFrom: phase.Merging, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds[0].End = at(t, "10:15")
			},
		},
		{
			name: "new held visit cannot borrow an older slot-keeping origin", moveFrom: phase.Planning,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Segments[1].End = at(t, "10:10")
				root.Timeline.Segments = append(root.Timeline.Segments,
					work(t, phase.Merging, "10:10", "10:20"), work(t, phase.Held, "10:20", "13:00"))
				root.Timeline.Moves = append(root.Timeline.Moves,
					window.PhaseMove{At: at(t, "10:10"), From: "held", To: "merging"},
					window.PhaseMove{At: at(t, "10:20"), From: "merging", To: "held"})
				root.Holds[0].From = string(phase.Planning)
			},
		},
		{
			name: "reset generation cannot borrow an older move origin", moveFrom: phase.Merging, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Holds = nil
				root.Timeline.Entries = append(root.Timeline.Entries,
					window.Entry{At: at(t, "10:20"), Tree: root.Key, Generation: 2, Reopen: true})
				root.Timeline.Segments[1].End = at(t, "10:10")
				root.Timeline.Segments = append(root.Timeline.Segments, work(t, phase.Held, "10:20", "13:00"))
				root.Timeline.Leaves = append([]window.Leave{{At: at(t, "10:10"), Status: "backlog"}},
					root.Timeline.Leaves...)
			},
		},
		{
			name: "non-held physical phase keeps its existing reading", from: phase.Merging, known: true,
			change: func(t *testing.T, w *window.Window, root *window.Issue) {
				root.Timeline.Segments[0].Phase = string(phase.Planning)
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := carriedRootReleaseFixture(t)
			w.From, w.Before = at(t, "10:30"), window.Duration(2*time.Hour)
			root := w.Issues["ACME-1"]
			root.Timeline.Slots = nil
			root.Timeline.Segments = []window.WorkSegment{work(t, phase.Held, "09:00", "13:00")}
			root.Holds = []window.HoldSpan{{Start: at(t, "09:15"), End: at(t, "11:00"), From: string(row.from)}}
			if row.moveFrom != "" {
				root.Timeline.Segments = []window.WorkSegment{
					work(t, row.moveFrom, "09:00", "09:15"), work(t, phase.Held, "09:15", "13:00"),
				}
				root.Timeline.Moves = []window.PhaseMove{{
					At: at(t, "09:15"), From: string(row.moveFrom), To: string(phase.Held),
				}}
			}
			if row.change != nil {
				row.change(t, &w, root)
			}
			for _, admission := range recordedReleases[1:] {
				opts := Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1}
				r, err := prepare(w, opts)
				if err != nil {
					t.Fatal(err)
				}
				handover, known := r.rootHandover(r.issues[root.Key])
				if !handover.At.Equal(at(t, "10:00")) || known != row.known {
					t.Errorf("%s handover = %+v, known = %v; want original mark, known = %v",
						admission, handover, known, row.known)
				}
				if queued := r.carriedRootQueued(r.issues[root.Key]); queued != row.known ||
					(r.incomplete == nil) != row.known {
					t.Errorf("%s queued = %v, incomplete = %+v; want known = %v",
						admission, queued, r.incomplete, row.known)
				}
				got, err := Run(w, opts)
				if row.known {
					if err != nil {
						t.Fatalf("%s established queued handover refused: %v", admission, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "unknown-initial-handover") ||
					!reflect.DeepEqual(got, Result{}) {
					t.Errorf("%s unestablished initial handover returned result %+v, error %v", admission, got, err)
				}
			}
		})
	}
}

func TestNativeQueuedRootStillRequiresItsLabelStatusAndOwnTree(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"label removed", "not todo", "another tree"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			w := carriedRootReleaseFixture(t)
			w.From = at(t, "10:01")
			root := w.Issues["ACME-1"]
			switch boundary {
			case "label removed":
				root.Labels = append(root.Labels, window.LabelsAt{At: w.From})
			case "not todo":
				root.Status = append(root.Status, window.StatusAt{At: w.From, Status: "in_progress"})
			case "another tree":
				root.Timeline.Entries[0].Trees = append(root.Timeline.Entries[0].Trees,
					window.TreeAt{At: w.From, Tree: "ACME-9"})
			}
			got := runFixture(t, w, Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1})
			if slots := got.Issues[root.Key].Slots; len(slots) != 1 || !slots[0].Given.Equal(w.From) {
				t.Errorf("non-queued holder kept its row: %+v", slots)
			}
		})
	}
}

func TestNativeHandoverOpeningProofDoesNotBecomeANewGenerationsExemption(t *testing.T) {
	t.Parallel()
	w := carriedRootReleaseFixture(t)
	delete(w.Issues, "ACME-3")
	w.From, w.To = at(t, "12:00"), at(t, "15:00")
	root := w.Issues["ACME-1"]
	putNativeHandover(t, root, "10:00", "ACME-9", "10:10")
	root.Timeline.Entries = append(root.Timeline.Entries,
		window.Entry{At: at(t, "11:00"), Tree: root.Key, Generation: 2, Reopen: true})
	root.Timeline.Segments = []window.WorkSegment{
		work(t, phase.Planning, "09:00", "10:15"), work(t, phase.Planning, "11:00", "14:00"),
	}
	root.Timeline.Leaves = []window.Leave{
		{At: at(t, "10:15"), Status: "backlog"}, {At: at(t, "14:00"), Status: "done"},
	}
	root.Timeline.Slots = []window.SlotSpan{
		{Start: at(t, "09:00"), End: at(t, "10:15")}, {Start: at(t, "11:00")},
	}
	root.Status = append(root.Status,
		window.StatusAt{At: at(t, "10:15"), Status: "backlog"},
		window.StatusAt{At: at(t, "11:00"), Status: "todo"})
	got := runFixture(t, w, Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1})
	if slots := got.Issues[root.Key].Slots; len(slots) != 1 || !slots[0].Given.Equal(w.From) {
		t.Errorf("old handover retained the new generation's slot: %+v", slots)
	}
}

// A live queued tree is not yet a running workflow tree. Its member cannot be offered before
// promotion, but starts in that same pass once promotion opens the lifecycle and its gate.
func TestNativeQueuedRootPromotionOpensMembersWithoutASecondRelease(t *testing.T) {
	t.Parallel()
	for _, admission := range recordedReleases[1:] {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			w := carriedRootReleaseFixture(t)
			delete(w.Issues, "ACME-3")
			root := w.Issues["ACME-1"]
			root.Gates = openedGate(t, "08:00")
			child := fixtureIssue(t, "ACME-4", "10:00", work(t, phase.Planning, "10:00", "11:00"))
			child.Timeline.Entries = entered(t, root.Key, "10:00")
			child.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "10:00")}}
			w.Issues[child.Key] = child
			w.Caps[0].Cap = 2
			rank(t, child, "P1", "c")
			if admission == "main" {
				w.Caps[0].Cap = 1
				rank(t, child, "P0", "c")
			}
			r, err := prepare(w, Options{Admission: admission, Merge: "recorded", Priority: "priority-first", Seed: 1})
			if err != nil {
				t.Fatal(err)
			}
			r.readLine()
			for _, state := range r.line {
				if state.Key == child.Key {
					t.Fatal("member was offered before its own tree's queued promotion")
				}
			}
			r.pass(PassTree)
			holder, member := r.issues[root.Key], r.issues[child.Key]
			if !member.firstStart.Equal(w.From) || !member.slot || !holder.slot || len(holder.slots) != 1 ||
				!holder.slots[0].Given.IsZero() {
				t.Errorf("same-pass opening = root slots %+v, member start %s slot %v",
					holder.slots, member.firstStart, member.slot)
			}
		})
	}
}

func TestNativePersonResumeDoesNotQueueACarriedRootAgain(t *testing.T) {
	t.Parallel()
	for _, admission := range recordedReleases[1:] {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			w := carriedRootReleaseFixture(t)
			w.To = at(t, "14:00")
			root := w.Issues["ACME-1"]
			root.Gates = openedGate(t, "08:00")
			root.Timeline.Segments = []window.WorkSegment{
				work(t, phase.AwaitingPerson, "09:00", "11:00"),
				work(t, phase.Admitted, "11:00", "12:00"), work(t, phase.Planning, "12:00", "13:00"),
			}
			root.BlockedBy = []window.BlockLink{
				{Blocker: "ACME-2", From: at(t, "09:15"), To: at(t, "10:30")},
				{Blocker: "ACME-2", From: at(t, "11:30"), To: at(t, "12:30")},
			}
			opts := Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1}
			got := runFixture(t, w, opts)
			want := []SlotSpan{
				{Taken: w.From, Given: at(t, "11:30")},
				{Taken: at(t, "12:30"), Given: at(t, "13:30")},
			}
			if !reflect.DeepEqual(got.Issues[root.Key].Slots, want) || !got.Issues["ACME-3"].FirstStart.Equal(at(t, "11:30")) {
				t.Errorf("resume capacity = root %+v, next %+v; want root slots %+v", got.Issues[root.Key], got.Issues["ACME-3"], want)
			}
		})
	}
}

func TestNativeUnreadableHandoverInputRefusesEvenWithoutAWorkPiece(t *testing.T) {
	t.Parallel()
	w := fixtureWindow(t, 1, waitFactIssue(t, "ACME-1", ""))
	w.Unreadable = []window.UnreadableInput{{
		Kind: "queued-root", Subject: "ACME-1", Reason: "unknown-initial-handover",
		Detail: "HandedOverFrom clear/promotion is unestablished between 09:00 and 10:00",
	}}
	opts := Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1, Seeds: []uint64{1, 2}}
	if result, err := Run(w, opts); err == nil || !reflect.DeepEqual(result, Result{}) {
		t.Errorf("missing work hid unreadable handover: result %+v error %v", result, err)
	}
	if report, err := RunSeeds(w, opts); err == nil || !reflect.DeepEqual(report, Report{}) {
		t.Errorf("missing work hid unreadable multi-seed input: report %+v error %v", report, err)
	}
	opts.Admission = "test-cap+cap=1"
	if _, err := Run(w, opts); err != nil {
		t.Errorf("native-only unreadable state changed an opaque caller: %v", err)
	}
}

// Encode the optional source extension through the window's public JSON shape. These tests
// also compile on the prior schema, which ignores the field, for a tests-only negative control.
func putNativeHandover(t *testing.T, in *window.Issue, when, from, running string) {
	t.Helper()
	var facts []map[string]any
	if when != "" {
		fact := map[string]any{"at": at(t, when), "from": from}
		if running != "" {
			fact["runningBy"] = at(t, running)
		}
		facts = append(facts, fact)
	}
	data, err := json.Marshal(map[string]any{"handovers": facts})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &in.Timeline); err != nil {
		t.Fatal(err)
	}
}

type nativeWaitReleaseObserver struct {
	AdmissionRule
	offered []Start
}

func (o *nativeWaitReleaseObserver) Pass(p Pass) Decision {
	decision := o.AdmissionRule.Pass(p)
	o.offered = append(o.offered, decision.Start...)
	return decision
}

func (o *nativeWaitReleaseObserver) offersOf(key string) int {
	count := 0
	for _, start := range o.offered {
		if start.Key == key {
			count++
		}
	}
	return count
}

// Exercise Build through Run: both a correctly inferred own tree and a live-parent guess
// must admit a fresh orphan without inventing an old-tree mark or refusing the projection.
func TestNativeFreshOrphanAdmissionBuildsAndRunsWithoutAHandover(t *testing.T) {
	t.Parallel()
	for _, parentStatus := range []string{"todo", "backlog"} {
		t.Run(parentStatus, func(t *testing.T) {
			t.Parallel()
			manifest := raw.RawManifest{
				Format: raw.RawFormat, Project: "ACME", From: at(t, "10:00"), To: at(t, "12:00"),
				Before: window.Duration(at(t, "10:00").Sub(at(t, "09:00"))),
				Parts: []raw.RawPart{{Start: at(t, "09:00"), Release: "legion-v22.14.1",
					Rule: "legion-v22.14.1", Commit: strings.Repeat("a", 40)}},
				Files: map[string]string{},
			}
			files := map[string]string{
				raw.RawLogFile: `{"time":"2001-03-05T09:00:05Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":1}` + "\n" +
					`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}` + "\n" +
					`{"time":"2001-03-05T09:50:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":1}` + "\n",
				raw.RawEventsDir + "/ACME-9.jsonl": strings.ReplaceAll(
					`{"id":1,"seq":1,"issue_key":"ACME-9","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:00:00Z","payload":{"key":"ACME-9","project":"ACME","status":"PARENT_STATUS","rank":"a0","priority":1,"labels":["legion"],"parent":"","blocked_by":[],"changed":["status"]}}`+"\n",
					"PARENT_STATUS", parentStatus),
				raw.RawEventsDir + "/ACME-1.jsonl": `{"id":2,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:40:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-9","blocked_by":[],"changed":["status"]}}` + "\n",
			}
			w := buildNativeHandoverFixture(t, manifest, files)
			for _, admission := range recordedReleases[1:] {
				if _, err := Run(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1}); err != nil {
					t.Errorf("fresh orphan refused under %s: %v", admission, err)
				}
			}
		})
	}
}

// Promotion clears the mark in the first generation. A self-readmission keeps
// that clear even without a later own-tree phase move proving it again.
func TestNativeQueuedRootGrantStaysClearedAcrossSelfReadmission(t *testing.T) {
	t.Parallel()
	manifest := raw.RawManifest{
		Format: raw.RawFormat, Project: "ACME", From: at(t, "10:00"), To: at(t, "12:00"),
		Before: window.Duration(at(t, "10:00").Sub(at(t, "09:00"))),
		Parts: []raw.RawPart{{Start: at(t, "09:00"), Release: "legion-v22.14.1",
			Rule: "legion-v22.14.1", Commit: strings.Repeat("a", 40)}},
		Files: map[string]string{},
	}
	w := buildNativeHandoverFixture(t, manifest, map[string]string{
		raw.RawLogFile: strings.Join([]string{
			`{"time":"2001-03-05T09:00:05Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":1}`,
			`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T09:15:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`,
			`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"admission: a pass moved slots","slots":1,"cap":1,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":null,"passed":null}`,
			`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
			`{"time":"2001-03-05T09:30:01Z","level":"INFO","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":1}`,
			`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`,
			`{"time":"2001-03-05T09:46:00Z","msg":"workflow: a person's decision on a tree waiting for its slot is kept for its architect's start","issue":"ACME-1","root":"ACME-1","ask":"ask-1","decision":"ask-reply","ref":"dispatch://ACME-1/comment/reply-1","actor":"user:person-1"}`,
			`{"time":"2001-03-05T09:47:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":2}`,
			`{"time":"2001-03-05T09:48:00Z","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-architect","generation":2}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":1}`,
			"",
		}, "\n"),
		raw.RawEventsDir + "/ACME-9.jsonl": `{"id":1,"seq":1,"issue_key":"ACME-9","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:00:00Z","payload":{"key":"ACME-9","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":"","blocked_by":[],"changed":["status"]}}` + "\n",
		raw.RawEventsDir + "/ACME-1.jsonl": strings.Join([]string{
			`{"id":2,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:05:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-9","blocked_by":[],"changed":["status"]}}`,
			`{"id":3,"seq":2,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:30:00Z","payload":{"key":"ACME-1","project":"ACME","status":"backlog","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-9","blocked_by":[],"changed":["status"]}}`,
			`{"id":4,"seq":3,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:40:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-9","blocked_by":[],"changed":["status"]}}`,
			"",
		}, "\n"),
	})
	root := w.Issues["ACME-1"]
	// The accepted hand-over at 09:15 runs readmit, which raises generation 1 to 2 (v22.14.1
	// admit/admit.go:1171-1172 and 1336-1358), and the 09:45 orphan's readmit after the 09:30
	// leave raises 2 to 3. The second workflow entry is that third run.
	if root == nil || len(root.Timeline.Entries) != 2 || root.Timeline.Entries[1].Generation != 3 ||
		len(root.Timeline.Handovers) != 1 || !root.Timeline.Handovers[0].RunningBy.IsZero() {
		t.Fatalf("fixture lost its two entries or acquired a phase-move proof: %+v", root)
	}
	slots := root.Timeline.Slots
	if len(slots) != 2 || slots[0].Kind != "queued_root" || !slots[0].Start.Equal(at(t, "09:20")) ||
		!slots[1].Start.Equal(at(t, "10:30")) || !slots[1].End.IsZero() {
		t.Fatalf("fixture lost its first promotion or second-generation slot: %+v", slots)
	}
	for _, input := range w.Unreadable {
		if input.Kind == "queued-root" || input.Kind == "unplaced-queued-root" {
			t.Fatalf("reader forgot the earlier promotion: %+v", input)
		}
	}
	preStart := false
	for _, span := range root.Timeline.Workflow {
		if span.Generation != root.Timeline.Entries[1].Generation {
			continue
		}
		if span.State != window.WorkflowPreStart || !span.From.Equal(root.Timeline.Entries[1].At) ||
			!span.To.Equal(at(t, "10:30")) {
			t.Errorf("cleared handover lost the second generation's pre-start interval or filing anchor: %+v", span)
		}
		preStart = true
	}
	if !preStart {
		t.Fatal("the second generation lost its positive pre-start evidence")
	}
	root.Holds = []window.HoldSpan{{Start: w.From, End: at(t, "11:00")}}
	root.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "10:45")}}
	w.Issues["ACME-2"] = fixtureIssue(t, "ACME-2", "10:45", work(t, phase.Planning, "10:45", "11:00"))
	for _, admission := range recordedReleases[1:] {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			got, err := Run(w, Options{Admission: admission + "+cap=2", Merge: "recorded", Priority: "rank", Seed: 1})
			if err != nil {
				t.Fatalf("reader accepted the cleared mark but the run refused it: %v", err)
			}
			if slots := got.Issues[root.Key].Slots; len(slots) != 1 || !slots[0].Taken.Equal(at(t, "11:00")) {
				t.Errorf("run lost the re-admitted root's first start after its hold: %+v", slots)
			}
			if !got.Issues["ACME-2"].FirstStart.Equal(at(t, "11:15")) {
				t.Errorf("filing lost its 15-minute offset from the second generation's first run: %+v", got.Issues["ACME-2"])
			}
		})
	}
}

func buildNativeHandoverFixture(t *testing.T, manifest raw.RawManifest, files map[string]string) window.Window {
	t.Helper()
	return buildNativeHandoverFixtureWith(t, manifest, files, raw.BuildOptions{})
}

func buildNativeHandoverFixtureWith(t *testing.T, manifest raw.RawManifest, files map[string]string, opts raw.BuildOptions) window.Window {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		manifest.Files[name] = hex.EncodeToString(sum[:])
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, raw.RawManifestFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestNativeCarriedOwnTreePromotionSurvivesWindowRoundTrip(t *testing.T) {
	t.Parallel()
	for _, before := range []time.Duration{time.Hour, 0} {
		for _, carriedSlot := range []bool{false, true} {
			t.Run(fmt.Sprintf("lookback=%s/canonical slot carry=%v", before, carriedSlot), func(t *testing.T) {
				t.Parallel()
				reach := at(t, "10:00").Add(-before)
				built := nativeCarriedPhaseFixture(t, before, carriedSlot,
					`{"time":"2001-03-05T08:50:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)
				path := filepath.Join(t.TempDir(), "window.json.gz")
				sum, _, err := window.Write(path, built)
				if err != nil {
					t.Fatal(err)
				}
				w, _, err := window.Read(path, sum)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(built.Issues["ACME-1"].Timeline, w.Issues["ACME-1"].Timeline) {
					t.Fatal("window write/read changed the carried proof or execution timeline")
				}
				root := w.Issues["ACME-1"]
				wantMove := window.PhaseMove{At: at(t, "08:50"), From: "planning", To: "implementing",
					RecordedFrom: "planning", RecordedTo: "implementing", Trigger: "planner_completed"}
				if !reflect.DeepEqual(root.Timeline.Moves, []window.PhaseMove{wantMove}) ||
					len(root.Timeline.Handovers) != 0 || len(root.Timeline.Turns) != 0 ||
					len(root.Timeline.Ready) != 0 || len(root.Timeline.Workflow) != 0 {
					t.Errorf("promotion proof lost its source observation or invented native history: %+v", root.Timeline)
				}
				// Reader and run must independently accept the proof. Dropping Unreadable is
				// not sufficient: rootHandover reads the serialized source observation again.
				for _, admission := range recordedReleases[1:] {
					r, err := prepare(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
					if err != nil {
						t.Fatal(err)
					}
					if handover, known := r.rootHandover(r.issues[root.Key]); !known || !handover.At.IsZero() {
						t.Errorf("%s lost initial promotion proof after serialization: handover %+v, known %v",
							admission, handover, known)
					}
					if _, err := Run(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1}); err != nil {
						t.Errorf("%s refused the built, serialized carried phase: %v", admission, err)
					}
					// A native mark after the source observation is a different fact,
					// even when it occurs exactly where initial state is seeded.
					putNativeHandover(t, root, reach.Format("15:04"), "ACME-9", "")
					r, err = prepare(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
					if err != nil {
						t.Fatal(err)
					}
					handover, known := r.rootHandover(r.issues[root.Key])
					if !handover.At.Equal(reach) || known != (before == 0) ||
						window.HandoverCleared(root.Key, handover, root.Timeline.Entries, root.Timeline.Slots, w.From) {
						t.Errorf("%s applied old physical proof to a newer mark: %+v, known %v", admission, handover, known)
					}
					if before > 0 {
						got, err := Run(w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
						if err == nil || !strings.Contains(err.Error(), "unknown-initial-handover") || !reflect.DeepEqual(got, Result{}) {
							t.Errorf("%s returned numeric output for the newer unproved mark: result %+v, error %v", admission, got, err)
						}
					}
					putNativeHandover(t, root, "", "", "")
				}
			})
		}
	}
}

func nativeCarriedPhaseFixture(t *testing.T, before time.Duration, carriedSlot bool, initial string, lines ...string) window.Window {
	t.Helper()
	reach := at(t, "10:00").Add(-before)
	manifest := raw.RawManifest{
		Format: raw.RawFormat, Project: "ACME", From: at(t, "10:00"), To: at(t, "12:00"),
		Before: window.Duration(before), TickInterval: window.Duration(5 * time.Minute),
		Parts: []raw.RawPart{{Start: reach, Release: "legion-v22.14.1",
			Rule: "legion-v22.14.1", Commit: strings.Repeat("a", 40)}},
		Files: map[string]string{},
	}
	log := append([]string{fmt.Sprintf(`{"time":%q,"msg":"legion daemon started","project":"ACME","admissionCap":4}`,
		reach.Add(5*time.Second).Format(time.RFC3339))}, lines...)
	files := map[string]string{
		raw.RawLogFile:                     strings.Join(log, "\n") + "\n",
		raw.RawEventsDir + "/ACME-9.jsonl": `{"id":1,"seq":1,"issue_key":"ACME-9","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T08:00:00Z","payload":{"key":"ACME-9","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":"","blocked_by":[],"changed":["status"]}}` + "\n",
		raw.RawEventsDir + "/ACME-1.jsonl": `{"id":2,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T08:10:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-9","blocked_by":[],"changed":["status"]}}` + "\n",
		raw.RawCarriedPhasesFile:           fmt.Sprintf(`{"sourceSha256":"%s","line":%s}`+"\n", strings.Repeat("a", 64), initial),
	}
	if carriedSlot {
		files[raw.RawCarriedSlotsFile] = fmt.Sprintf(`{"sourceSha256":"%s","issues":["ACME-1"],"line":{"time":"2001-03-05T08:30:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}}`+"\n",
			strings.Repeat("a", 64))
	}
	// The reach opens before the part's boot, so the release record names the build in force
	// until it (bafd3618, legion-v22.14.1's tag): the first part is never extended back.
	record := []raw.ReleaseSpan{{From: reach, To: reach.Add(5 * time.Second), Daemon: "running",
		Builds: []raw.ReleaseBuild{{Commit: "bafd3618eb58722419c77f34174c1b77525c891b"}}, Evidence: []string{"synthetic deployment record"}}}
	return buildNativeHandoverFixtureWith(t, manifest, files, raw.BuildOptions{ReleaseRecord: record})
}

func TestNativeCarriedPhaseObservationDoesNotReplaySendBacks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ from, trigger string }{
		{"reviewing", "review_rejected"},
		{"merging", "conflict"},
	} {
		t.Run(row.trigger, func(t *testing.T) {
			t.Parallel()
			initial := fmt.Sprintf(`{"time":"2001-03-05T08:50:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":%q,"to":"implementing","trigger":%q,"status":"in_progress"}`, row.from, row.trigger)
			w := nativeCarriedPhaseFixture(t, time.Hour, false, initial,
				`{"time":"2001-03-05T10:15:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
				`{"time":"2001-03-05T10:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`,
				`{"time":"2001-03-05T10:45:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"implementing","trigger":"review_rejected","status":"in_progress"}`)
			root := w.Issues["ACME-1"]
			loops := recordLoops(root, w.End())
			if len(loops) != 1 || loops[0].Cause != raw.CauseReviewChanges || !loops[0].Start.Equal(at(t, "10:45")) {
				t.Errorf("initial observation created a round or changed the real send-back: %+v", loops)
			}
			if got := WindowLoops(w); len(got) != 0 {
				t.Errorf("pre-reach conflict observation created a fitted conflict loop: %+v", got)
			}
			stages := stagesOf(root, arrivalOf(root), w.End(), nil)
			var sendBacks int
			for _, stage := range stages {
				for _, piece := range stage.pieces {
					if piece.back != "" {
						sendBacks++
						if piece.back != raw.CauseReviewChanges || piece.backMove == nil || !piece.backMove.At.Equal(at(t, "10:45")) {
							t.Errorf("initial observation created rework or changed its real source: %+v", piece)
						}
					}
				}
			}
			if sendBacks != 1 {
				t.Errorf("executable send-backs = %d; want only the real review rejection", sendBacks)
			}
			ends := raw.StretchEnds(root)
			if len(ends) != 1 || !ends[0].Opened.Equal(at(t, "10:15")) || !ends[0].Move.At.Equal(at(t, "10:45")) || ends[0].Conflict {
				t.Errorf("pre-reach observation changed the actual ending read: %+v", ends)
			}
		})
	}
}

// The commits a record names for the slot the reader reads in unknownSlotWindow: 9542c6fb keeps the
// slot through implementing and testing; 9689e2c5 and e9be5bb3 read two slot rules that agree on
// some answers and not on others; and 8298fc71 has no frozen slot rule, so where it is a candidate
// the reader reads no answer.
const (
	keepsTheSlot     = "9542c6fbbecd184ccee73523ab3defa39d6cf23a"
	untagged9689     = "9689e2c547a23abe6d5794ef46c7630a639e5db8"
	tagged19491      = "e9be5bb3107353332a0e10aa504a1638e8be8448"
	noFrozenSlotRule = "8298fc7103233dade49e90a1a2ecc1ac920be64f"
	unreadSlots      = "no frozen slot rule reads build " + noFrozenSlotRule + " in force at 2001-03-05T09:00:00Z"
)

// unknownSlotWindow is a window from 10:00 to 12:00 whose reach opens at 09:00 and whose first part
// boots at 11:00 under legion-v19.57.3. ACME-1 stands in planning at the reach, moves to
// implementing at 09:20 and to testing at 10:30, and no line names a slot, so the slot it holds from
// the reach is read under the slot rule of the commits the release record names in force until the
// boot.
func unknownSlotWindow(t *testing.T, commits ...string) window.Window {
	t.Helper()
	return slotRecordWindow(t, "legion-v19.57.3", "11:00", []string{
		`{"time":"2001-03-05T09:20:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T10:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
	}, commits...)
}

// slotRecordWindow is a window from 10:00 to 12:00 whose reach opens at 09:00 and whose first part
// boots at boot under release, at its tag, with ACME-1's lines and a release record naming commits
// in force from 06:00 to the boot.
func slotRecordWindow(t *testing.T, release, boot string, lines []string, commits ...string) window.Window {
	t.Helper()
	tags := map[string]string{"legion-v19.57.3": keepsTheSlot, "legion-v20.42.5": "958173da0ea4cd03290a1964edf9eb92e6685200"}
	manifest := raw.RawManifest{
		Format: raw.RawFormat, Project: "ACME", From: at(t, "10:00"), To: at(t, "12:00"),
		Before: window.Duration(time.Hour), TickInterval: window.Duration(5 * time.Minute),
		Parts: []raw.RawPart{{Start: at(t, boot), Release: release, Rule: release, Commit: tags[release]}},
		Files: map[string]string{},
	}
	builds := make([]raw.ReleaseBuild, len(commits))
	for i, commit := range commits {
		builds[i] = raw.ReleaseBuild{Commit: commit}
	}
	record := []raw.ReleaseSpan{{From: at(t, "06:00"), To: at(t, boot), Daemon: "running", Builds: builds,
		Evidence: []string{"synthetic deployment record"}}}
	started := fmt.Sprintf(`{"time":"2001-03-05T%s:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`, boot)
	return buildNativeHandoverFixtureWith(t, manifest, map[string]string{
		raw.RawLogFile:                     strings.Join(append(append([]string{started}, lines...), ""), "\n"),
		raw.RawEventsDir + "/ACME-1.jsonl": `{"id":1,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T08:00:00Z","payload":{"status":"todo","parent":"","labels":["legion"],"changed":["status","labels"]}}` + "\n",
	}, raw.BuildOptions{ReleaseRecord: record})
}

// A slot the reader cannot establish ends where a rule it reads gives the slot back: ACME-1's
// unknown slot from the reach goes back at its move into accepting at 09:45, under the first part's
// legion-v20.42.5, before the window's start. So a run enters ACME-1 slotless and refuses nothing.
func TestARunEntersSlotlessAnIssueWhoseUnknownSlotARuleGaveBack(t *testing.T) {
	t.Parallel()
	w := slotRecordWindow(t, "legion-v20.42.5", "09:40", []string{
		`{"time":"2001-03-05T09:20:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"reviewing","trigger":"implementation_ready","status":"in_progress"}`,
		`{"time":"2001-03-05T09:45:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"accepting","trigger":"review_approved","status":"in_progress"}`,
	}, untagged9689, noFrozenSlotRule)
	got, err := Run(w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	if err != nil {
		t.Fatalf("Run: %v; want ACME-1 entered slotless (slots %+v)", err, w.Issues["ACME-1"].Timeline.Slots)
	}
	if slots := got.Issues["ACME-1"].Slots; len(slots) > 0 && slots[0].Taken.Equal(at(t, "10:00")) {
		t.Fatalf("slots = %+v; want ACME-1 entered without a slot at the window's start", slots)
	}
}

// ACME-1's slot is taken back for a link wait at 09:15, a slot no rule the reader reads decides
// stands from there until its move into accepting at 10:35, which the first part's legion-v20.42.5
// gives back, and a slot line takes one again at 10:40, after the window's start. Whether the release
// and that take are one wait in the line, a sample its cards count, depends on that unknown slot, so
// the record withholds the line-wait measure over its time rather than drop the sample.
func TestTheRecordWithholdsTheLineWaitAnUnknownSlotBreaks(t *testing.T) {
	t.Parallel()
	w := slotRecordWindow(t, "legion-v20.42.5", "10:30", []string{
		`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
		`{"time":"2001-03-05T09:15:00Z","msg":"admission: a pass moved slots","slots":0,"cap":4,"given":null,"taken":[{"issue":"ACME-1","reason":"link_wait"}],"passed":null}`,
		`{"time":"2001-03-05T09:20:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T09:30:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
		`{"time":"2001-03-05T10:35:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"accepting","trigger":"implementation_ready","status":"in_progress"}`,
		`{"time":"2001-03-05T10:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
	}, untagged9689, noFrozenSlotRule)
	card := Score(w)
	if !slices.ContainsFunc(card.Incomplete, func(gap ProjectionGap) bool {
		return gap.Input.Kind == "unplaced-slot" && gap.Input.Subject == "ACME-1" && slices.Contains(gap.Measures, "lineWait")
	}) {
		t.Fatalf("incomplete = %+v, slots = %+v; want the line wait withheld over ACME-1's unknown slot", card.Incomplete, w.Issues["ACME-1"].Timeline.Slots)
	}
	encoded, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"lineWait":null`) {
		t.Fatalf("scorecard = %s; want lineWait null", encoded)
	}
}

// ACME-1's slot is taken back for a link wait at 09:15, and the slot inferred at the window's start
// stands from there: a slot held again, taken at an instant the record does not show. That take ends
// the return to the line, and it falls before the implementer's turn at 09:30, so before the window's
// start and every card. So the line wait stays measured, whether 958173da's legion-v20.42.5 decides
// the slot or a candidate build with no frozen slot rule leaves it unknown with no slot line taken
// after it.
func TestTheRecordMeasuresTheLineWaitPastASlotInferredAfterARelease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		commits []string
		unknown bool
	}{
		{name: "a known inferred slot", commits: []string{"958173da0ea4cd03290a1964edf9eb92e6685200"}},
		{name: "an unknown slot with no slot line after it", commits: []string{untagged9689, noFrozenSlotRule}, unknown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := slotRecordWindow(t, "legion-v20.42.5", "10:30", []string{
				`{"time":"2001-03-05T09:05:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				`{"time":"2001-03-05T09:15:00Z","msg":"admission: a pass moved slots","slots":0,"cap":4,"given":null,"taken":[{"issue":"ACME-1","reason":"link_wait"}],"passed":null}`,
				`{"time":"2001-03-05T09:20:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
				`{"time":"2001-03-05T09:30:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
			}, row.commits...)
			slots := w.Issues["ACME-1"].Timeline.Slots
			if len(slots) != 2 || !slots[1].Inferred || slots[1].Unknown != row.unknown {
				t.Fatalf("slots = %+v; want the release and an inferred slot, unknown %t", slots, row.unknown)
			}
			card := Score(w)
			if slices.ContainsFunc(card.Incomplete, func(gap ProjectionGap) bool { return slices.Contains(gap.Measures, "lineWait") }) {
				t.Fatalf("incomplete = %+v; want the line wait measured", card.Incomplete)
			}
			encoded, err := json.Marshal(card)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), `"lineWait":null`) {
				t.Fatalf("scorecard = %s; want lineWait measured", encoded)
			}
		})
	}
}

// ACME-1 stands in implementing at the reach by a carried phase, a link wait begins at 10:01 under
// 958173da's legion-v20.42.5, which gives the slot back for it, and the move into testing at 10:10
// falls where a candidate build has no frozen slot rule. The slot from the reach goes back at the
// wait before that rule is needed, so it is known, and a run enters ACME-1 holding it.
func TestARunEntersAnIssueHoldingASlotWhoseGiveBackPrecedesAnUnreadRule(t *testing.T) {
	t.Parallel()
	manifest := raw.RawManifest{
		Format: raw.RawFormat, Project: "ACME", From: at(t, "10:00"), To: at(t, "12:00"),
		Before: window.Duration(time.Hour), TickInterval: window.Duration(5 * time.Minute),
		Parts: []raw.RawPart{{Start: at(t, "10:30"), Release: "legion-v20.42.5", Rule: "legion-v20.42.5", Commit: "958173da0ea4cd03290a1964edf9eb92e6685200"}},
		Files: map[string]string{},
	}
	record := []raw.ReleaseSpan{
		{From: at(t, "06:00"), To: at(t, "10:05"), Daemon: "running", Builds: []raw.ReleaseBuild{{Commit: "958173da0ea4cd03290a1964edf9eb92e6685200"}},
			Evidence: []string{"synthetic deployment record"}},
		{From: at(t, "10:05"), To: at(t, "10:30"), Daemon: "running", Builds: []raw.ReleaseBuild{{Commit: untagged9689}, {Commit: noFrozenSlotRule}},
			Evidence: []string{"synthetic deployment record"}},
	}
	event := func(key string, seq int, clock, status, blockedBy string) string {
		return fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":%q,"project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T%s:00Z","payload":{"key":%q,"project":"ACME","status":%q,"rank":"a0","priority":1,"labels":["legion"],"parent":"","blocked_by":%s,"changed":["status"]}}`,
			seq, seq, key, clock, key, status, blockedBy) + "\n"
	}
	w := buildNativeHandoverFixtureWith(t, manifest, map[string]string{
		raw.RawLogFile: strings.Join([]string{
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
			`{"time":"2001-03-05T10:10:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
			"",
		}, "\n"),
		raw.RawCarriedPhasesFile: fmt.Sprintf(`{"sourceSha256":"%s","line":{"time":"2001-03-05T08:50:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}}`+"\n",
			strings.Repeat("a", 64)),
		raw.RawEventsDir + "/ACME-1.jsonl": event("ACME-1", 1, "08:00", "todo", "[]") + event("ACME-1", 2, "10:01", "in_progress", `["ACME-2"]`),
		raw.RawEventsDir + "/ACME-2.jsonl": event("ACME-2", 3, "07:00", "todo", "[]"),
	}, raw.BuildOptions{ReleaseRecord: record})
	if slots := w.Issues["ACME-1"].Timeline.Slots; len(slots) != 1 || slots[0].Unknown || !slots[0].End.Equal(at(t, "10:01")) {
		t.Fatalf("slots = %+v; want a known slot from the reach to 10:01", slots)
	}
	got, err := Run(w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	if err != nil {
		t.Fatalf("Run: %v; want ACME-1 entered holding its known slot", err)
	}
	if slots := got.Issues["ACME-1"].Slots; len(slots) == 0 || !slots[0].Taken.Equal(at(t, "10:00")) {
		t.Fatalf("slots = %+v; want ACME-1 holding its slot from the window's start", slots)
	}
}

// ACME-1 stands in planning at the reach and holds the slot inferred from there under 958173da's
// legion-v20.42.5, moves into implementing at 09:20, and waits on its open children from 10:30,
// where the candidate builds are 9689e2c5 and e9be5bb3. Neither build's code has awaiting_children,
// so neither answers whether a slot stays there: the move puts the record's build in doubt, the
// reading stays unread, the slot from the reach is unknown, and a run refuses ACME-1.
func TestARunRefusesAnIssueWhoseSlotMovesIntoAPhaseItsBuildsDoNotHave(t *testing.T) {
	t.Parallel()
	const v20 = "958173da0ea4cd03290a1964edf9eb92e6685200"
	manifest := raw.RawManifest{
		Format: raw.RawFormat, Project: "ACME", From: at(t, "10:00"), To: at(t, "12:00"),
		Before: window.Duration(time.Hour), TickInterval: window.Duration(5 * time.Minute),
		Parts: []raw.RawPart{{Start: at(t, "10:40"), Release: "legion-v20.42.5", Rule: "legion-v20.42.5", Commit: v20}},
		Files: map[string]string{},
	}
	record := []raw.ReleaseSpan{
		{From: at(t, "06:00"), To: at(t, "10:20"), Daemon: "running", Builds: []raw.ReleaseBuild{{Commit: v20}},
			Evidence: []string{"synthetic deployment record"}},
		{From: at(t, "10:20"), To: at(t, "10:40"), Daemon: "running", Builds: []raw.ReleaseBuild{{Commit: untagged9689}, {Commit: tagged19491}},
			Evidence: []string{"synthetic deployment record"}},
	}
	w := buildNativeHandoverFixtureWith(t, manifest, map[string]string{
		raw.RawLogFile: strings.Join([]string{
			`{"time":"2001-03-05T10:40:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
			`{"time":"2001-03-05T09:20:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
			`{"time":"2001-03-05T10:30:00Z","msg":"workflow: a parent waits on its open children","issue":"ACME-1","tree":"ACME-1","from":"implementing","holds":"implementing","children":"ACME-2"}`,
			"",
		}, "\n"),
		raw.RawEventsDir + "/ACME-1.jsonl": `{"id":1,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T08:00:00Z","payload":{"status":"todo","parent":"","labels":["legion"],"changed":["status","labels"]}}` + "\n",
	}, raw.BuildOptions{ReleaseRecord: record})
	const unread = "build " + untagged9689 + " in force at 2001-03-05T10:30:00Z has no awaiting_children phase to answer whether a slot stays in awaiting_children"
	if slots := w.Issues["ACME-1"].Timeline.Slots; len(slots) != 1 || !slots[0].Unknown || !strings.Contains(slots[0].Reason, unread) || !slots[0].End.Equal(at(t, "10:30")) {
		t.Fatalf("slots = %+v; want an unknown slot from the reach to 10:30 for the phase neither build has", slots)
	}
	_, err := Run(w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	if err == nil || !strings.Contains(err.Error(), "incomplete input unplaced-slot ACME-1") || !strings.Contains(err.Error(), unread) {
		t.Fatalf("Run: %v; want a refusal naming ACME-1's unknown slot and why", err)
	}
}

// ACME-1's slot goes back at 09:00, it works in implementing from 09:05, its implementer's turn at
// 09:10 shows a slot taken again, and from 09:15 it waits on the open ACME-2, a wait that stands at
// the window's start. At 10:00 the record's candidate builds, 9542c6fb, which gives no slot back for
// that wait, and 52b3cf5c, which does, answer differently whether the slot goes back for it, so
// whether ACME-1 holds the slot it took again rests on an answer the reader cannot read: the slot is
// unknown, the slot measures are withheld over it, and a run refuses ACME-1.
func TestASlotWhoseWaitAtTheWindowsStartMeetsAnUnreadRuleIsUnknown(t *testing.T) {
	t.Parallel()
	const (
		keepsThroughWaits = "9542c6fbbecd184ccee73523ab3defa39d6cf23a"
		givesBackForWaits = "52b3cf5c002a2ac004ba7563b5004edba05c846e"
	)
	manifest := raw.RawManifest{
		Format: raw.RawFormat, Project: "ACME", From: at(t, "10:00"), To: at(t, "12:00"),
		Before: window.Duration(time.Hour), TickInterval: window.Duration(5 * time.Minute),
		Parts: []raw.RawPart{{Start: at(t, "10:30"), Release: "legion-v20.42.5", Rule: "legion-v20.42.5", Commit: "958173da0ea4cd03290a1964edf9eb92e6685200"}},
		Files: map[string]string{},
	}
	record := []raw.ReleaseSpan{
		{From: at(t, "06:00"), To: at(t, "09:30"), Daemon: "running", Builds: []raw.ReleaseBuild{{Commit: keepsThroughWaits}},
			Evidence: []string{"synthetic deployment record"}},
		{From: at(t, "09:30"), To: at(t, "10:30"), Daemon: "running", Builds: []raw.ReleaseBuild{{Commit: keepsThroughWaits}, {Commit: givesBackForWaits}},
			Evidence: []string{"synthetic deployment record"}},
	}
	event := func(key string, seq int, clock, status, blockedBy string) string {
		return fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":%q,"project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T%s:00Z","payload":{"key":%q,"project":"ACME","status":%q,"rank":"a0","priority":1,"labels":["legion"],"parent":"","blocked_by":%s,"changed":["status"]}}`,
			seq, seq, key, clock, key, status, blockedBy) + "\n"
	}
	w := buildNativeHandoverFixtureWith(t, manifest, map[string]string{
		raw.RawLogFile: strings.Join([]string{
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
			`{"time":"2001-03-05T08:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
			`{"time":"2001-03-05T09:00:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
			`{"time":"2001-03-05T09:05:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
			`{"time":"2001-03-05T09:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
			"",
		}, "\n"),
		raw.RawEventsDir + "/ACME-1.jsonl": event("ACME-1", 1, "08:00", "todo", "[]") + event("ACME-1", 2, "09:15", "in_progress", `["ACME-2"]`),
		raw.RawEventsDir + "/ACME-2.jsonl": event("ACME-2", 3, "07:00", "todo", "[]"),
	}, raw.BuildOptions{ReleaseRecord: record})
	const unread = "candidate builds in force at 2001-03-05T10:00:00Z disagree on whether the slot goes back for a link wait"
	if slots := w.Issues["ACME-1"].Timeline.Slots; !slices.ContainsFunc(slots, func(s window.SlotSpan) bool {
		return s.Inferred && s.Unknown && strings.Contains(s.Reason, unread) && !s.Start.After(at(t, "10:00")) && (s.End.IsZero() || s.End.After(at(t, "10:00")))
	}) {
		t.Fatalf("slots = %+v; want an unknown slot standing at 10:00 for the rule unread there", slots)
	}
	card := Score(w)
	slotMeasures := []string{"waitOnlyForSlot", "startedWithoutSlot", "pastReview", "priorityTaken", "waitingPods", "slotHours"}
	if !slices.ContainsFunc(card.Incomplete, func(gap ProjectionGap) bool {
		return gap.Input.Kind == window.UnplacedSlotInput && gap.Input.Subject == "ACME-1" && strings.Contains(gap.Input.Reason, unread) &&
			gap.From.Equal(at(t, "10:00")) && slices.Equal(gap.Measures, slotMeasures)
	}) {
		t.Fatalf("incomplete = %+v; want the slot measures withheld from 10:00 for ACME-1's unknown slot", card.Incomplete)
	}
	_, err := Run(w, Options{Admission: "legion-v20.42.5", Merge: "recorded", Priority: "rank", Seed: 1})
	if err == nil || !strings.Contains(err.Error(), "incomplete input unplaced-slot ACME-1") || !strings.Contains(err.Error(), unread) {
		t.Fatalf("Run: %v; want a refusal naming ACME-1's unknown slot and why", err)
	}
}

// A slot the reader cannot establish is neither a held slot nor a missing one. Where a candidate
// build of the record has no frozen slot rule, every measure that reads slot holdings is withheld
// over the time that slot covers, naming the reader's reason, and none of them is given as a number;
// the flight is still measured. Under a record whose build keeps the slot, the same window gives
// the slot-hours of the slot held from the reach and no slotless work.
func TestTheRecordWithholdsTheSlotMeasuresOfASlotTheReaderCannotEstablish(t *testing.T) {
	t.Parallel()
	known := Score(unknownSlotWindow(t, keepsTheSlot))
	if known.SlotHoursNoTurn != 2 || known.StartedWithoutSlot.Hours != 0 || known.WaitOnlyForSlot.Hours != 0 || len(known.Incomplete) != 0 {
		t.Fatalf("known slot: slot-hours %v, slotless %v and %v, incomplete %+v; want 2, 0, 0 and none",
			known.SlotHoursNoTurn, known.StartedWithoutSlot.Hours, known.WaitOnlyForSlot.Hours, known.Incomplete)
	}
	disputed := Score(unknownSlotWindow(t, untagged9689, noFrozenSlotRule))
	slotMeasures := []string{"waitOnlyForSlot", "startedWithoutSlot", "pastReview", "priorityTaken", "waitingPods", "slotHours"}
	if !slices.ContainsFunc(disputed.Incomplete, func(gap ProjectionGap) bool {
		return gap.Input.Kind == "unplaced-slot" && gap.Input.Subject == "ACME-1" && strings.Contains(gap.Input.Reason, unreadSlots) &&
			gap.From.Equal(at(t, "10:00")) && gap.To.Equal(at(t, "12:00")) && slices.Equal(gap.Measures, slotMeasures)
	}) {
		t.Fatalf("incomplete = %+v; want the slot measures withheld from 10:00 to 12:00 for ACME-1's unknown slot", disputed.Incomplete)
	}
	for _, measured := range MeasuresOf(disputed) {
		for _, name := range slotMeasures {
			if strings.HasPrefix(measured.Name, name) {
				t.Errorf("measure %s = %v; want it withheld", measured.Name, measured.Value)
			}
		}
	}
	encoded, err := json.Marshal(disputed)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"waitOnlyForSlot", "startedWithoutSlot", "pastReviewHolding", "pastReviewNotHolding",
		"priorityTaken", "waitingPodHours", "slotHoursInTurn", "slotHoursNoTurn"} {
		if !strings.Contains(string(encoded), `"`+field+`":null`) {
			t.Errorf("scorecard = %s; want %s null", encoded, field)
		}
	}
	if strings.Contains(string(encoded), `"inFlight":null`) {
		t.Errorf("scorecard = %s; want the flight measured", encoded)
	}
}

// A run enters ACME-1 in flight at the window's start holding the slot the record shows it holding
// there. Where the reader cannot establish that slot, the run refuses, naming the reader's reason,
// rather than start the issue without one; under the record whose build keeps it, the run enters the
// issue holding it.
func TestARunRefusesAnIssueInFlightWhoseSlotTheReaderCannotEstablish(t *testing.T) {
	t.Parallel()
	opts := Options{Admission: "legion-v19.57.3", Merge: "recorded", Priority: "rank", Seed: 1}
	got, err := Run(unknownSlotWindow(t, keepsTheSlot), opts)
	if err != nil {
		t.Fatalf("Run under the known slot: %v", err)
	}
	if slots := got.Issues["ACME-1"].Slots; len(slots) == 0 || !slots[0].Taken.Equal(at(t, "10:00")) {
		t.Fatalf("slots = %+v; want ACME-1 holding its slot from the window's start", slots)
	}
	_, err = Run(unknownSlotWindow(t, untagged9689, noFrozenSlotRule), opts)
	if err == nil || !strings.Contains(err.Error(), "incomplete input unplaced-slot ACME-1") || !strings.Contains(err.Error(), unreadSlots) {
		t.Fatalf("Run under the unread slot: %v; want a refusal naming ACME-1's unknown slot and why", err)
	}
}

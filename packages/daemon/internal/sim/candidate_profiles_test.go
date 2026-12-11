package sim

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// TestCandidateRecordedPolicyStepAndVerifyingDistinctions proves that legion-v26.39.2
// and legion-v26.108.2 produce distinct admission behavior on step slots and verifying children.
func TestCandidateRecordedPolicyStepAndVerifyingDistinctions(t *testing.T) {
	t.Parallel()

	t.Run("step keeps a slot under legion-v26.108.2 and releases under legion-v26.39.2", func(t *testing.T) {
		t.Parallel()
		stepped := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Step, "11:00", "12:00"))
		behind := fixtureIssue(t, "ACME-2", "10:30", work(t, phase.Planning, "11:00", "12:00"))
		w := fixtureWindow(t, 1, stepped, behind)

		got39 := runFixture(t, w, Options{Admission: "legion-v26.39.2+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, got39, map[string]IssueResult{
			"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "12:00"),
			"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		})

		got108 := runFixture(t, w, Options{Admission: "legion-v26.108.2+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, got108, map[string]IssueResult{
			"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
			"ACME-2": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
		})
	})

	t.Run("verifying child holds parent under legion-v26.39.2 and releases under legion-v26.108.2", func(t *testing.T) {
		t.Parallel()
		makeWindow := func(t *testing.T) window.Window {
			t.Helper()
			parent := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "12:00", "13:00"))
			parent.Gates = openedGate(t, "08:00")
			merged := work(t, phase.Merging, "07:00", "07:30")
			merged.EndedBy, merged.Outcome = "held_merge", "pull_request_merged"
			child := fixtureIssue(t, "ACME-2", "06:30", merged)
			child.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: "done"}}
			child.Status = append(child.Status, window.StatusAt{At: at(t, "12:00"), Status: "done"})
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "06:00")}}
			return fixtureWindow(t, 2, parent, child)
		}

		got39 := runFixture(t, makeWindow(t), Options{Admission: "legion-v26.39.2", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, got39, map[string]IssueResult{
			"ACME-1": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
			"ACME-2": ran(t, "", nil, "12:00"),
		})

		got108 := runFixture(t, makeWindow(t), Options{Admission: "legion-v26.108.2", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, got108, map[string]IssueResult{
			"ACME-1": ran(t, "09:00", []string{"09:00-10:00"}, "10:00"),
			"ACME-2": ran(t, "", nil, "12:00"),
		})
	})
}

// TestCandidateRecordedPolicyBindingAndPerRunRetro proves approval-bound past-review
// slots and per-run retro-beside-merge behavior on legion-v26.112.0 vs legion-v26.108.2.
func TestCandidateRecordedPolicyBindingAndPerRunRetro(t *testing.T) {
	t.Parallel()

	t.Run("approved review keeps slot through accepting and merging under legion-v26.112.0 but not legion-v26.108.2", func(t *testing.T) {
		t.Parallel()
		makeWindow := func(t *testing.T, review window.WorkSegment) window.Window {
			t.Helper()
			first := fixtureIssue(t, "ACME-1", "10:00", review,
				work(t, phase.Accepting, "11:00", "12:00"), mergedWork(t, "12:00", "13:00"))
			return fixtureWindow(t, 1, first, waitingBehind(t, "10:30", "11:30"))
		}

		got108 := runFixture(t, makeWindow(t, approvedReview(t, "10:00", "11:00")),
			Options{Admission: "legion-v26.108.2+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, got108, map[string]IssueResult{
			"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
			"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		})

		got112 := runFixture(t, makeWindow(t, approvedReview(t, "10:00", "11:00")),
			Options{Admission: "legion-v26.112.0+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, got112, map[string]IssueResult{
			"ACME-1": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
			"ACME-2": ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
		})

		// Without approval, legion-v26.112.0 releases the slot at accepting too.
		gotUnbound := runFixture(t, makeWindow(t, work(t, phase.Reviewing, "10:00", "11:00")),
			Options{Admission: "legion-v26.112.0+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, gotUnbound, map[string]IssueResult{
			"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
			"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		})
	})

	t.Run("per-run retro line refuses cross-rule shaping when missing and respects recorded boolean when present", func(t *testing.T) {
		t.Parallel()
		makeWindow := func(t *testing.T, retroLines []window.RunRetroLine) window.Window {
			t.Helper()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, phase.Retro, "11:00", "11:30"),
				work(t, phase.Merging, "11:30", "12:00"))
			iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
			iss.Timeline.RetroLines = retroLines
			return recordedBy(fixtureWindow(t, 2, iss), "legion-v26.112.0")
		}

		// Same-rule replay preserves the recorded run without fabricating a retro line.
		same := runFixture(t, makeWindow(t, nil), Options{Admission: "legion-v26.112.0", Merge: "recorded", Priority: "priority-first", Seed: 1})
		if !same.Issues["ACME-1"].Done.Equal(at(t, "12:00")) {
			t.Fatalf("same-rule done = %s, want 12:00", same.Issues["ACME-1"].Done)
		}

		// Cross-rule replay to main without RunRetroLine refuses instead of assuming release-wide true.
		if _, err := Run(makeWindow(t, nil), Options{Admission: "main", Merge: "recorded", Priority: "priority-first", Seed: 1}); err == nil || !strings.Contains(err.Error(), "missing-run-retro-line") {
			t.Fatalf("cross-rule run without RunRetroLine err = %v; want missing-run-retro-line", err)
		}

		// With explicit RunRetroLine{BesideMerge: false} (legacy/carried run), main moves retro past merging;
		// with RunRetroLine{BesideMerge: true}, main keeps the recorded order.
		legacy := []window.RunRetroLine{{At: at(t, "10:00"), Generation: 1, BesideMerge: false, Evidence: "neutral persisted state"}}
		rLegacy, err := prepare(makeWindow(t, legacy), Options{Admission: "main", Merge: "recorded", Priority: "priority-first", Seed: 1})
		if err != nil {
			t.Fatal(err)
		}
		if pieces := rLegacy.issues["ACME-1"].stages[0].pieces; len(pieces) != 3 || pieces[1].phase != phase.Merging || pieces[2].phase != phase.Retro {
			t.Fatalf("legacy BesideMerge=false under main pieces = %+v; want merging before retro", pieces)
		}
		parallel := []window.RunRetroLine{{At: at(t, "10:00"), Generation: 1, BesideMerge: true, Evidence: "native: workflow: the retro beside the merge opened"}}
		rParallel, err := prepare(makeWindow(t, parallel), Options{Admission: "main", Merge: "recorded", Priority: "priority-first", Seed: 1})
		if err != nil {
			t.Fatal(err)
		}
		if pieces := rParallel.issues["ACME-1"].stages[0].pieces; len(pieces) != 3 || pieces[1].phase != phase.Retro || pieces[2].phase != phase.Merging {
			t.Fatalf("parallel BesideMerge=true under main pieces = %+v; want unchanged order", pieces)
		}
		report, err := RunSeeds(makeWindow(t, nil), Options{Admission: "legion-v26.112.0", Merge: "recorded", Priority: "priority-first", Seeds: []uint64{1}})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(report.RecordedChoices, RecordedChoice{Choice: "retroBesideMerge", Value: "per-run"}) {
			t.Fatalf("RecordedChoices = %+v; want retroBesideMerge=per-run", report.RecordedChoices)
		}
	})
}

// TestCandidateRecordedPolicyRankDecisionAndGating proves legion-v26.134.1 requires
// retained Dispatch rank state, enforces decision order, expiry and unread holds,
// and falls back to frozen lineBeforeRank only on explicit no-route.
func TestCandidateRecordedPolicyRankDecisionAndGating(t *testing.T) {
	t.Parallel()

	twoWaiting := func(t *testing.T, reads []window.RankRead) window.Window {
		t.Helper()
		a := ranked(t, fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00")), "a")
		b := ranked(t, fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00")), "z")
		w := fixtureWindow(t, 1, a, b)
		w.RankReads = reads
		return w
	}

	t.Run("missing rank state refuses instead of falling back to priority-first", func(t *testing.T) {
		t.Parallel()
		_, err := Run(twoWaiting(t, nil), Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		if err == nil || !strings.Contains(err.Error(), "missing-rank-state") {
			t.Fatalf("err = %v; want missing-rank-state refusal", err)
		}
	})

	t.Run("retained Dispatch decision controls line order over board rank", func(t *testing.T) {
		t.Parallel()
		reads := []window.RankRead{
			{
				From:     at(t, "08:00"),
				To:       at(t, "11:00"),
				Evidence: "neutral rank fixture",
				Decision: &window.RankDecision{
					Project:     "ACME",
					Setting:     frozenRankSettingPriorityFirst,
					Bands:       []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-2", "ACME-1"}}},
					First:       "ACME-2",
					Waiting:     []string{"ACME-1", "ACME-2"},
					ReadAt:      at(t, "10:00"),
					RequestedAt: at(t, "10:00"),
				},
			},
			{
				From:     at(t, "11:00"),
				To:       at(t, "20:00"),
				Evidence: "neutral rank fixture after ACME-2 finishes",
				Decision: &window.RankDecision{
					Project:     "ACME",
					Setting:     frozenRankSettingPriorityFirst,
					Bands:       []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-1"}}},
					First:       "ACME-1",
					Waiting:     []string{"ACME-1"},
					ReadAt:      at(t, "11:00"),
					RequestedAt: at(t, "11:00"),
				},
			},
		}
		got := runFixture(t, twoWaiting(t, reads), Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, got, map[string]IssueResult{
			"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
			"ACME-1": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		})
	})

	t.Run("non-no-route unread state and expired hidden-input decision hold promotion", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name string
			read window.RankRead
		}{
			{
				name: "boot unread holds promotion",
				read: window.RankRead{
					From: at(t, "08:00"), To: at(t, "20:00"), Evidence: "neutral unread",
					Unread: "The daemon started and has read no decision since.",
				},
			},
			{
				name: "expired hidden-input decision holds promotion",
				read: window.RankRead{
					From: at(t, "08:00"), To: at(t, "20:00"), Evidence: "neutral expired",
					Decision: &window.RankDecision{
						Project:      "ACME",
						Setting:      frozenRankSettingPriorityFirst,
						Bands:        []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-2", "ACME-1"}}},
						First:        "ACME-2",
						Waiting:      []string{"ACME-1", "ACME-2"},
						HiddenInputs: true,
						ReadAt:       at(t, "09:58"),
						RequestedAt:  at(t, "09:58"),
					},
				},
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, twoWaiting(t, []window.RankRead{row.read}),
					Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
				if !got.Issues["ACME-1"].FirstStart.IsZero() || !got.Issues["ACME-2"].FirstStart.IsZero() {
					t.Fatalf("expected promotion held; got ACME-1=%v ACME-2=%v", got.Issues["ACME-1"], got.Issues["ACME-2"])
				}
			})
		}
	})

	t.Run("explicit no-route unread uses frozen lineBeforeRank fallback", func(t *testing.T) {
		t.Parallel()
		noRoute := []window.RankRead{{
			From: at(t, "08:00"), To: at(t, "20:00"), Evidence: "neutral no-route warning",
			Unread: frozenRankReasonNoRoute,
		}}
		got := runFixture(t, twoWaiting(t, noRoute), Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "rank", Seed: 1})
		requireIssues(t, got, map[string]IssueResult{
			"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
			"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		})

		report, err := RunSeeds(twoWaiting(t, noRoute), Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "rank", Seeds: []uint64{1}})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []RecordedChoice{
			{Choice: "retroBesideMerge", Value: "per-run"},
			{Choice: "conflictDefersRunningChecks", Value: "true"},
			{Choice: "rankSource", Value: "dispatch-decision"},
		} {
			if !slices.Contains(report.RecordedChoices, want) {
				t.Errorf("RecordedChoices = %+v; missing %+v", report.RecordedChoices, want)
			}
		}
	})

	t.Run("unread rank holds promotion while slot releases and stale holder coverage still run", func(t *testing.T) {
		t.Parallel()
		first := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
		second := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00"))
		w := fixtureWindow(t, 1, first, second)
		w.RankReads = []window.RankRead{
			{
				From: at(t, "08:00"), To: at(t, "10:30"), Evidence: "neutral decision covering both candidates",
				Decision: &window.RankDecision{
					Project:     "ACME",
					Setting:     frozenRankSettingPriorityFirst,
					Bands:       []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-1", "ACME-2"}}},
					First:       "ACME-1",
					Waiting:     []string{"ACME-1", "ACME-2"},
					ReadAt:      at(t, "10:00"),
					RequestedAt: at(t, "10:00"),
				},
			},
			{
				From: at(t, "10:30"), To: at(t, "11:30"), Evidence: "neutral unread state over the holder's release",
				Unread: "The daemon started and has read no decision since.",
			},
			{
				From: at(t, "11:30"), Evidence: "neutral decision read after the release",
				Decision: &window.RankDecision{
					Project:     "ACME",
					Setting:     frozenRankSettingPriorityFirst,
					Bands:       []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-2"}}},
					First:       "ACME-2",
					Waiting:     []string{"ACME-2"},
					ReadAt:      at(t, "11:30"),
					RequestedAt: at(t, "11:30"),
				},
			},
		}
		got := runFixture(t, w, Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		requireIssues(t, got, map[string]IssueResult{
			"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
			"ACME-2": ran(t, "11:30", []string{"11:30-12:30"}, "12:30"),
		})

		// A decision read before the release still naming the released holder covers no
		// post-release holder set, so promotion waits for the next decision.
		stale := fixtureWindow(t, 1,
			fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00")),
			fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00")))
		stale.RankReads = []window.RankRead{
			w.RankReads[0],
			{
				From: at(t, "10:30"), Evidence: "neutral decision whose holder set predates the release",
				Decision: &window.RankDecision{
					Project:     "ACME",
					Setting:     frozenRankSettingPriorityFirst,
					Bands:       []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-2"}}},
					First:       "ACME-2",
					Holders:     []window.RankHolder{{Issue: "ACME-1", BelowFirst: true}},
					Waiting:     []string{"ACME-2"},
					ReadAt:      at(t, "10:30"),
					RequestedAt: at(t, "10:30"),
				},
			},
		}
		gotStale := runFixture(t, stale, Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "priority-first", Seed: 1})
		if held := gotStale.Issues["ACME-1"]; !reflect.DeepEqual(held, ran(t, "10:00", []string{"10:00-11:00"}, "11:00")) {
			t.Fatalf("ACME-1 under a stale holder set ran as %+v; want its slot released at 11:00", held)
		}
		if waiting := gotStale.Issues["ACME-2"]; !waiting.FirstStart.IsZero() || len(waiting.Slots) != 0 {
			t.Fatalf("ACME-2 started under a decision whose holder set predates the release: %+v", waiting)
		}
	})
}

func TestCandidateRecordedPolicyRankCoversBlockedReturnedWork(t *testing.T) {
	t.Parallel()
	for _, invalid := range []string{"", "missing returned coverage", "missing band member", "blocked key in waiting"} {
		t.Run(invalid, func(t *testing.T) {
			t.Parallel()
			w := linkWaitFixture(t)
			w.To = at(t, "12:30")
			w.Issues["ACME-1"].BlockedBy[0].To = time.Time{}
			initial := &window.RankDecision{Project: "ACME", Setting: frozenRankSettingPriorityFirst,
				Bands:   []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-1"}}},
				Waiting: []string{"ACME-1"}, ReadAt: at(t, "10:00"), RequestedAt: at(t, "10:00")}
			released := &window.RankDecision{Project: "ACME", Setting: frozenRankSettingPriorityFirst,
				Bands:    []window.RankBand{{Band: frozenBandNone, Returned: []string{"ACME-1"}, Starting: []string{"ACME-3"}}},
				Returned: []string{"ACME-1"}, Waiting: []string{"ACME-3"},
				ReadAt: at(t, "11:00"), RequestedAt: at(t, "11:00")}
			switch invalid {
			case "missing returned coverage":
				released.Returned = nil
			case "missing band member":
				released.Bands[0].Returned = nil
			case "blocked key in waiting":
				released.Waiting = []string{"ACME-1", "ACME-3"}
			}
			w.RankReads = []window.RankRead{
				{From: at(t, "08:00"), To: at(t, "11:00"), Evidence: "neutral decision before release", Decision: initial},
				{From: at(t, "11:00"), Evidence: "neutral complete post-release rank line", Decision: released},
			}
			got := runFixture(t, w, Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "rank", Seed: 1})
			a, c := got.Issues["ACME-1"], got.Issues["ACME-3"]
			if len(a.Slots) != 1 || !a.Slots[0].Given.Equal(at(t, "11:00")) {
				t.Fatalf("rank coverage held a release: %+v", a)
			}
			if invalid == "" {
				if !c.FirstStart.Equal(at(t, "11:00")) || !c.Done.Equal(at(t, "12:00")) {
					t.Fatalf("blocked returned A prevented unrelated C from starting: %+v", c)
				}
			} else if !c.FirstStart.IsZero() {
				t.Fatalf("incomplete/stale native coverage promoted C: %+v", c)
			}
		})
	}
}

func runFrozenRankFixture(t *testing.T, w window.Window) Result {
	t.Helper()
	got := runFixture(t, w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1})
	if len(got.Scorecard.Incomplete) != 0 {
		t.Fatalf("rank replay left incomplete projections: %+v", got.Scorecard.Incomplete)
	}
	return got
}

func frozenRankReadFixture(t *testing.T, from, to string, holders, returned, starting, waiting []string) window.RankRead {
	t.Helper()
	read := window.RankRead{
		From: moment(t, from), To: moment(t, to), Evidence: "neutral retained native waiting line",
		Decision: &window.RankDecision{
			Project: "ACME", Setting: frozenRankSettingPriorityFirst,
			Bands:    []window.RankBand{{Band: frozenBandNone, Returned: returned, Starting: starting}},
			Returned: returned, Waiting: waiting, ReadAt: at(t, from), RequestedAt: at(t, from),
		},
	}
	for _, key := range holders {
		read.Decision.Holders = append(read.Decision.Holders, window.RankHolder{Issue: key})
	}
	return read
}

func TestCandidateRecordedPolicyRankExcludesContinuingHolders(t *testing.T) {
	t.Parallel()
	holder := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "11:00", "12:00"))
	next := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "12:00"))
	w := fixtureWindow(t, 2, holder, next)
	w.RankReads = []window.RankRead{
		frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{"ACME-1"}, []string{"ACME-1"}),
		frozenRankReadFixture(t, "11:00", "", []string{"ACME-1"}, nil, []string{"ACME-2"}, []string{"ACME-2"}),
	}
	got := runFrozenRankFixture(t, w)
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
		"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
	})
}

func TestCandidateRecordedPolicyRankNoRouteSkipsContinuingHolderTies(t *testing.T) {
	t.Parallel()
	var issues []*window.Issue
	for _, key := range []string{"ACME-1", "ACME-2"} {
		issues = append(issues, fixtureIssue(t, key, "10:00",
			work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "11:00", "12:00")))
	}
	w := fixtureWindow(t, 2, issues...)
	w.RankReads = []window.RankRead{
		frozenRankReadFixture(t, "08:00", "10:30", nil, nil, []string{"ACME-1", "ACME-2"}, []string{"ACME-1", "ACME-2"}),
		{From: at(t, "10:30"), To: at(t, "11:01"), Evidence: "neutral rank interval across both boundaries", Unread: "rank read pending"},
		{From: at(t, "11:01"), Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute},
	}
	got := runFrozenRankFixture(t, w)
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
		"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
	})
}

func TestCandidateRecordedPolicyRankCoversLinkBlockedQueuedRoot(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "12:00", "13:00"))
	root.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:00")}}
	blocker := fixtureIssue(t, "ACME-2", "09:00")
	blocker.Status = append(blocker.Status, window.StatusAt{At: at(t, "12:00"), Status: "done"})
	next := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00"))
	w := fixtureWindow(t, 1, root, blocker, next)
	w.RankReads = []window.RankRead{
		frozenRankReadFixture(t, "08:00", "12:00", nil, nil, []string{"ACME-1", "ACME-3"}, []string{"ACME-3"}),
		frozenRankReadFixture(t, "12:00", "", nil, nil, []string{"ACME-1"}, []string{"ACME-1"}),
	}
	got := runFrozenRankFixture(t, w)
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
		"ACME-2": ran(t, "", nil, ""),
		"ACME-3": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
	})
}

func TestCandidateRecordedPolicyRankStartsIndependentMemberInOpeningRound(t *testing.T) {
	t.Parallel()
	w := carriedRootReleaseFixture(t)
	delete(w.Issues, "ACME-3")
	w.TickInterval = 0
	root := w.Issues["ACME-1"]
	root.Gates = openedGate(t, "08:00")
	member := fixtureIssue(t, "ACME-4", "08:00",
		work(t, phase.Planning, "09:00", "10:00"), work(t, phase.Accepting, "10:00", "11:00"))
	member.Timeline.Entries = entered(t, root.Key, "08:00")
	member.Parents = []window.ParentLink{{Parent: root.Key, From: at(t, "08:00")}}
	member.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00"), End: at(t, "10:00")}}
	w.Issues[member.Key] = member
	promote := frozenRankReadFixture(t, "10:15", "", []string{root.Key}, nil, []string{root.Key}, nil)
	promote.Decision.Bands[0].Band = "P1"
	w.RankReads = []window.RankRead{
		{From: w.From, To: at(t, "10:15"), Evidence: "neutral unread state before tree promotion", Unread: "rank read pending"},
		promote,
	}
	got := runFrozenRankFixture(t, w)
	// Its one-hour slotless phase must start in the sole 10:15 opening pass,
	// not wait for the next retained event to retry independent starts.
	if want := ran(t, "", nil, "11:15"); !reflect.DeepEqual(got.Issues[member.Key], want) {
		t.Fatalf("member ran as %s; want %s after same-pass promotion",
			showIssue(got.Issues[member.Key]), showIssue(want))
	}
	if slots := got.Issues[root.Key].Slots; len(slots) != 1 || !slots[0].Taken.Equal(w.From) {
		t.Fatalf("tree promotion duplicated or lost the carried root's row: %+v", slots)
	}
}

func TestCandidateRecordedPolicyRankOmitsBlockedRootBeforeArrival(t *testing.T) {
	t.Parallel()
	blocker := fixtureIssue(t, "ACME-2", "09:00")
	next := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00"))
	// The link stands before Dispatch hands the root to the project's line at 12:00.
	root := fixtureIssue(t, "ACME-4", "12:00", work(t, phase.Planning, "12:00", "13:00"))
	root.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "09:00")}}
	w := fixtureWindow(t, 1, blocker, next, root)
	w.From = at(t, "10:00")
	w.TickInterval = 0
	w.RankReads = []window.RankRead{
		frozenRankReadFixture(t, "08:00", "", nil, nil, []string{"ACME-3"}, []string{"ACME-3"}),
	}
	got := runFrozenRankFixture(t, w)
	requireIssues(t, got, map[string]IssueResult{
		"ACME-2": ran(t, "", nil, ""),
		"ACME-3": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
		"ACME-4": ran(t, "", nil, ""),
	})
}

func TestCandidateRecordedPolicyRankCoversReleasedAdmittedParent(t *testing.T) {
	t.Parallel()
	w := admittedParentFixture(t)
	w.Issues["ACME-3"] = fixtureIssue(t, "ACME-3", "11:30", work(t, phase.Planning, "11:30", "12:30"))
	w.RankReads = []window.RankRead{
		frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{"ACME-1"}, []string{"ACME-1"}),
		frozenRankReadFixture(t, "11:00", "11:30", nil, []string{"ACME-1"}, []string{"ACME-2"}, []string{"ACME-2"}),
		frozenRankReadFixture(t, "11:30", "12:30", []string{"ACME-2"}, []string{"ACME-1"}, []string{"ACME-3"}, []string{"ACME-3"}),
		frozenRankReadFixture(t, "12:30", "", nil, []string{"ACME-1"}, nil, []string{"ACME-1"}),
	}
	got := runFrozenRankFixture(t, w)
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:00", "12:30-13:30"}, "13:30"),
		"ACME-2": ran(t, "11:00", []string{"11:00-12:30"}, "12:30"),
		"ACME-3": ran(t, "11:30", []string{"11:30-12:30"}, "12:30"),
	})
}

func TestCandidateRecordedPolicyRankHoldDoesNotStopHolder(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unread", "expired", "uncovered", "misordered", "unbound slotless phase"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			holder := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "11:00", "12:00"))
			holders := []string{"ACME-1"}
			wantHolder := ran(t, "10:00", []string{"10:00-12:00"}, "12:00")
			if mode == "unbound slotless phase" {
				holder.Timeline.Segments[1].Phase = string(phase.Accepting)
				holders = nil
				wantHolder = ran(t, "10:00", []string{"10:00-11:00"}, "12:00")
			}
			next := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "12:00"))
			w := fixtureWindow(t, 2, holder, next)
			held := frozenRankReadFixture(t, "10:30", "11:30", []string{"ACME-1"}, nil, []string{"ACME-2"}, []string{"ACME-2"})
			switch mode {
			case "unread", "unbound slotless phase":
				held.Unread, held.Decision = "The daemon started and has read no decision since.", nil
			case "expired":
				held.Decision.HiddenInputs = true
				held.Decision.RequestedAt = at(t, "10:00")
			case "uncovered":
				held.Decision.Holders = nil
			case "misordered":
				held.Decision.Bands[0].Starting = []string{"ACME-9"}
			}
			w.RankReads = []window.RankRead{
				frozenRankReadFixture(t, "08:00", "10:30", nil, nil, []string{"ACME-1"}, []string{"ACME-1"}),
				held,
				frozenRankReadFixture(t, "11:30", "", holders, nil, []string{"ACME-2"}, []string{"ACME-2"}),
			}
			got := runFrozenRankFixture(t, w)
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": wantHolder,
				"ACME-2": ran(t, "11:30", []string{"11:30-12:30"}, "12:30"),
			})
		})
	}
}

func TestCandidateRecordedPolicyRankOmitsStoppedStartedParent(t *testing.T) {
	t.Parallel()
	for _, namesParent := range []bool{false, true} {
		name := "native line omits parent"
		if namesParent {
			name = "extra parent fails coverage"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "14:00"))
			parent.Gates = openedGate(t, "10:00")
			child := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "12:00"))
			child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "11:00")}}
			w := fixtureWindow(t, 1, parent, child)
			w.To = at(t, "11:30")
			var returned []string
			if namesParent {
				returned = []string{"ACME-1"}
			}
			w.RankReads = []window.RankRead{
				frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{"ACME-1"}, []string{"ACME-1"}),
				frozenRankReadFixture(t, "11:00", "", nil, returned, []string{"ACME-2"}, []string{"ACME-2"}),
			}
			got := runFrozenRankFixture(t, w)
			childWant := ran(t, "11:00", []string{"11:00-"}, "")
			if namesParent {
				childWant = ran(t, "", nil, "")
			}
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, ""),
				"ACME-2": childWant,
			})
		})
	}
}

func TestCandidateRecordedPolicyChildrenHoldReadsFromPhase(t *testing.T) {
	t.Parallel()
	for _, rule := range []string{"legion-v26.39.2", "legion-v26.108.2"} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
			iss.Repo = conflictRepo
			iss.Timeline.Entries = entered(t, iss.Key, "10:00")
			state := frozenConflictStateFixture(t, phase.Reviewing, nil, "h1")
			state.Ask = &window.ConflictAsk{
				Head: "h1", Base: "main", Role: "implementer", Phase: "implementing", AskedAt: at(t, "10:05"),
			}
			iss.Timeline.Moves = []window.PhaseMove{{
				At: at(t, "10:30"), From: "reviewing", To: "held", Trigger: "children_open",
				ConflictEntry: &window.ConflictEntry{
					Evidence: "neutral held native entry", At: at(t, "10:30"), Phase: "held",
					HeldFrom: "reviewing", HeldForChildren: true,
					Repo: conflictRepo, PullRequest: firstPull, State: state,
				},
			}}
			w := recordedBy(withPulls(conflictWindow(t, 1, iss),
				pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), rule)
			got := runFixture(t, w, Options{Admission: rule, Merge: "recorded", Priority: "rank", Seed: 1})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
			})
		})
	}
}

func frozenConflictStateFixture(t *testing.T, in phase.Phase, line []string, head string) *window.ConflictState {
	t.Helper()
	noLinger := false
	if line == nil {
		line = []string{"implementing", "testing", "reviewing", "accepting", "retro", "merging"}
	}
	var place *window.ConflictPlace
	switch in {
	case phase.Merging:
		place = &window.ConflictPlace{Kind: "merge"}
	case phase.Retro:
		place = &window.ConflictPlace{Kind: "retro"}
	default:
		if at := slices.Index(line, string(in)); at >= 0 {
			place = &window.ConflictPlace{Kind: "step", Position: at + 1}
		}
	}
	return &window.ConflictState{
		Issue:        "ACME-1",
		Generation:   1,
		CurrentHead:  head,
		Base:         "main",
		PullState:    "open",
		ConflictHead: head,
		TaskLine:     line,
		Place:        place,
		Lingers:      &noLinger,
	}
}

func frozenConflictReadFixture(t *testing.T, clock string, number int, task, head string, in phase.Phase) window.MergeStateRead {
	t.Helper()
	checks := "concluded"
	green, results := []string{}, []string{}
	read := stateRead(t, clock, number, head, "c0", true)
	read.Task = task
	state := frozenConflictStateFixture(t, in, nil, head)
	state.Task = task
	read.Conflict = &window.ConflictRead{Evidence: "neutral independently retained native read",
		ReadAt: read.ReadAt, HeadSHA: head, BaseSHA: "c0", HeadChecks: &checks,
		Rules: &window.ConflictRules{Required: []string{"ci"}}, Green: &green, Results: &results, State: state}
	return read
}

func TestCandidateRecordedPolicyConflictReadTiming(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, rule, checks, change, done, wantError string
		in                                          phase.Phase
	}{
		{"C requests while checks run", "legion-v26.112.0", "running", "", "11:15", "", phase.Implementing},
		{"D waits for the next concluded read", "legion-v26.134.1", "running", "", "11:45", "", phase.Implementing},
		{"strict precedes running deferral", "legion-v26.134.1", "running", "strict", "11:15", "", phase.Implementing},
		{"native unread rules precede running deferral", "legion-v26.134.1", "running", "rules unread", "11:15", "", phase.Implementing},
		{"native nil rules precede running deferral", "legion-v26.134.1", "running", "rules nil", "11:15", "", phase.Implementing},
		{"native unread rollup is not running", "legion-v26.134.1", "", "", "11:15", "", phase.Implementing},
		{"green required checks need no merge", "legion-v26.134.1", "running", "green", "12:00", "", phase.Implementing},
		{"C needs no running-check fact", "legion-v26.112.0", "running", "missing rollup", "11:15", "", phase.Implementing},
		{"D does not invent an unread rollup", "legion-v26.134.1", "running", "missing rollup", "", "missing-conflict-input", phase.Implementing},
		{"wrong head is not current evidence", "legion-v26.134.1", "running", "wrong head", "", "missing-conflict-input", phase.Implementing},
		{"wrong base is not current evidence", "legion-v26.134.1", "running", "wrong base", "", "missing-conflict-input", phase.Implementing},
		{"wrong read is not current evidence", "legion-v26.134.1", "running", "wrong read", "", "missing-conflict-input", phase.Implementing},
		{"missing rules history is not native unread", "legion-v26.134.1", "running", "missing inputs", "", "missing-conflict-input", phase.Implementing},
		{"merging needs no rules or check evidence", "legion-v26.134.1", "running", "missing check inputs", "11:15", "", phase.Merging},
		{"merging without conflict state refuses", "legion-v26.134.1", "running", "missing inputs", "", "missing-conflict-input", phase.Merging},
		{"testing adds no round-end rework without check inputs", "legion-v26.134.1", "running", "missing inputs", "12:00", "", phase.Testing},
		{"unfinished reviewing adds no round-end rework", "legion-v26.134.1", "running", "no technical handoff", "12:00", "", phase.Reviewing},
		{"technical review waits for concluded checks", "legion-v26.134.1", "running", "technical missing result", "11:45", "", phase.Reviewing},
		{"technical review ignores strict when all results exist", "legion-v26.134.1", "running", "technical result exists", "12:00", "", phase.Reviewing},
		{"acceptance followed by merge waits", "legion-v26.134.1", "running", "merge next", "12:00", "", phase.Accepting},
		{"earlier nontechnical read then later technical missing result acts", "legion-v26.134.1", "running", "late technical missing result", "11:45", "", phase.Reviewing},
		{"earlier nontechnical read then later technical all results adds no loop", "legion-v26.134.1", "running", "late technical result exists", "12:00", "", phase.Reviewing},
		{"A acceptance without retro is decided by base rules", "legion-v26.39.2", "running", "accepting last", "11:15", "", phase.Accepting},
		{"B non-merging acceptance with missing required result acts", "legion-v26.108.2", "running", "accepting last", "11:15", "", phase.Accepting},
		{"B non-merging acceptance with strict base acts", "legion-v26.108.2", "running", "accepting last strict", "11:15", "", phase.Accepting},
		{"B non-merging acceptance with unread rules acts", "legion-v26.108.2", "running", "accepting last unread", "11:15", "", phase.Accepting},
		{"B acceptance immediately before retro waits", "legion-v26.108.2", "running", "accepting before retro", "12:00", "", phase.Accepting},
		{"C acceptance last step without retro waits", "legion-v26.112.0", "running", "accepting last", "12:00", "", phase.Accepting},
		{"C acceptance beside-merge line waits", "legion-v26.112.0", "running", "merge next", "12:00", "", phase.Accepting},
		{"D acceptance last step without retro waits", "legion-v26.134.1", "running", "accepting last", "12:00", "", phase.Accepting},
		{"C acceptance followed by later step acts", "legion-v26.112.0", "running", "accepting then step", "11:15", "", phase.Accepting},
		{"D acceptance followed by later step waits for concluded", "legion-v26.134.1", "running", "accepting then step", "11:45", "", phase.Accepting},
		{"B reads the first acceptance", "legion-v26.108.2", "running", "first acceptance has later step", "11:15", "", phase.Accepting},
		{"C strips only one trailing retro", "legion-v26.112.0", "running", "two trailing retros", "11:15", "", phase.Accepting},
		{"D strips only one trailing retro", "legion-v26.134.1", "running", "two trailing retros", "11:45", "", phase.Accepting},
		{"missing task line in accepting refuses", "legion-v26.134.1", "running", "missing task line", "", "missing-conflict-input", phase.Accepting},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00", work(t, row.in, "10:00", "12:00"))
			iss.Repo = conflictRepo
			iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
			for _, clock := range []string{"10:15", "10:45"} {
				checks := row.checks
				if clock == "10:45" {
					checks = "concluded"
				}
				green, results := []string{}, []string{}
				state := frozenConflictStateFixture(t, row.in, nil, "h1")
				facts := &window.ConflictRead{Evidence: "neutral independently retained native read",
					ReadAt: at(t, clock), HeadSHA: "h1", BaseSHA: "c0", HeadChecks: &checks,
					Rules: &window.ConflictRules{Required: []string{"ci"}}, Green: &green, Results: &results,
					State: state}
				switch row.change {
				case "strict":
					facts.Rules.Strict = true
				case "rules unread":
					facts.Rules.Unread = "native rules read failed"
				case "rules nil":
					facts.Rules = nil
				case "green":
					green = []string{"ci"}
				case "missing rollup":
					facts.HeadChecks = nil
				case "missing check inputs":
					facts.Rules, facts.HeadChecks, facts.Green, facts.Results = nil, nil, nil, nil
				case "wrong head":
					facts.HeadSHA = "another-head"
				case "wrong base":
					facts.BaseSHA = "another-base"
				case "wrong read":
					facts.ReadAt = at(t, "09:59")
				case "technical missing result", "technical result exists":
					facts.Reviewer = &window.ConflictReviewer{HandoffRecord: "technical handoff", HandoffCommit: "h1"}
					facts.Rules.Strict = true
					if row.change == "technical result exists" {
						results = []string{"ci"} // Presence, not a pass, is the technical branch's question.
					}
				case "no technical handoff":
					facts.Reviewer = nil
				case "merge next":
					facts.State = frozenConflictStateFixture(t, row.in, []string{"implementing", "accepting", "merging"}, "h1")
				case "late technical missing result", "late technical result exists":
					if clock == "10:45" {
						facts.Reviewer = &window.ConflictReviewer{HandoffRecord: "technical handoff", HandoffCommit: "h1"}
						facts.Rules.Strict = true
						if row.change == "late technical result exists" {
							results = []string{"ci"}
						}
					}
				case "accepting last":
					facts.State = frozenConflictStateFixture(t, row.in, []string{"implementing", "accepting"}, "h1")
				case "accepting last strict":
					facts.State = frozenConflictStateFixture(t, row.in, []string{"implementing", "accepting"}, "h1")
					facts.Rules = &window.ConflictRules{Strict: true}
				case "accepting last unread":
					facts.State = frozenConflictStateFixture(t, row.in, []string{"implementing", "accepting"}, "h1")
					facts.Rules = &window.ConflictRules{Unread: "native rules read failed"}
				case "accepting before retro":
					facts.State = frozenConflictStateFixture(t, row.in, []string{"implementing", "accepting", "retro", "merging"}, "h1")
				case "accepting then step":
					facts.State = frozenConflictStateFixture(t, row.in, []string{"implementing", "accepting", "step", "merging"}, "h1")
				case "first acceptance has later step":
					facts.State = frozenConflictStateFixture(t, row.in, []string{"implementing", "accepting", "planning", "accepting", "retro", "merging"}, "h1")
				case "two trailing retros":
					facts.State = frozenConflictStateFixture(t, row.in, []string{"implementing", "accepting", "retro", "retro", "merging"}, "h1")
				case "missing task line":
					facts.State.TaskLine = nil
				}
				read := stateRead(t, clock, firstPull, "h1", "c0", true)
				read.Conflict = facts
				if row.change == "missing inputs" {
					read.Conflict = nil
				}
				reads(iss, read)
			}
			w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), row.rule)
			w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral native no-route state", Unread: frozenRankReasonNoRoute}}
			loops := []ConflictLoop{{Rework: []Duration{Duration(45 * time.Minute)}, Return: Duration(15 * time.Minute)}}
			got, err := Run(w, Options{Admission: row.rule, Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
			if row.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantError) {
					t.Fatalf("Run = %v; want missing per-read prerequisite", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !got.Issues["ACME-1"].Done.Equal(at(t, row.done)) {
				t.Fatalf("conflict loop ran at the wrong native branch/time: %+v; want done %s", got.Issues["ACME-1"], row.done)
			}
		})
	}
}

func TestCandidateRecordedPolicyFrozenConflictConfirmationAndFences(t *testing.T) {
	t.Parallel()
	loops := []ConflictLoop{{Rework: []Duration{Duration(45 * time.Minute)}, Return: Duration(15 * time.Minute)}}
	concluded := "concluded"

	t.Run("testing to reviewing to retro proceeds without premature rework", func(t *testing.T) {
		t.Parallel()
		for _, rule := range []string{"legion-v26.39.2", "legion-v26.134.1"} {
			t.Run(rule, func(t *testing.T) {
				t.Parallel()
				iss := fixtureIssue(t, "ACME-1", "10:00",
					work(t, phase.Testing, "10:00", "10:30"),
					work(t, phase.Reviewing, "10:30", "11:00"),
					work(t, phase.Retro, "11:00", "11:30"))
				iss.Repo = conflictRepo
				iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
				green, results := []string{}, []string{}
				testRead := stateRead(t, "10:15", firstPull, "h1", "c0", true)
				testRead.Conflict = &window.ConflictRead{Evidence: "neutral confirmed testing read",
					ReadAt: at(t, "10:15"), HeadSHA: "h1", BaseSHA: "c0", HeadChecks: &concluded,
					Rules: &window.ConflictRules{Required: []string{"ci"}}, Green: &green, Results: &results,
					State: frozenConflictStateFixture(t, phase.Testing, nil, "h1")}
				revRead := stateRead(t, "10:45", firstPull, "h1", "c0", true)
				revRead.Conflict = &window.ConflictRead{Evidence: "neutral confirmed reviewing read",
					ReadAt: at(t, "10:45"), HeadSHA: "h1", BaseSHA: "c0", HeadChecks: &concluded,
					Rules: &window.ConflictRules{Required: []string{"ci"}}, Green: &green, Results: &results,
					State: frozenConflictStateFixture(t, phase.Reviewing, nil, "h1")}
				reads(iss, testRead, revRead)
				w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), rule)
				w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral native no-route state", Unread: frozenRankReasonNoRoute}}
				got := runFixture(t, w, Options{Admission: rule, Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
				if !got.Issues["ACME-1"].Done.Equal(at(t, "11:30")) {
					t.Fatalf("%s added premature round-end rework: %+v; want done 11:30", rule, got.Issues["ACME-1"])
				}
			})
		}
	})

	t.Run("confirmation requires a second read after one minute on same head and base branch", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			second time.Duration
			first  *window.ConflictFirstRead
			done   time.Time
		}{
			{"single first read does not confirm", 0, nil, at(t, "12:00")},
			{"second read before one minute does not confirm", 30 * time.Second,
				&window.ConflictFirstRead{Head: "h1", Base: "main", At: at(t, "10:15")}, at(t, "12:00")},
			{"second read at one minute confirms and acts", time.Minute,
				&window.ConflictFirstRead{Head: "h1", Base: "main", At: at(t, "10:15")}, at(t, "11:16")},
			{"second read with proven nil first read does not confirm", time.Minute, nil, at(t, "12:00")},
			{"second read with different base branch name does not confirm", time.Minute,
				&window.ConflictFirstRead{Head: "h1", Base: "release", At: at(t, "10:15")}, at(t, "12:00")},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				iss := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "12:00"))
				iss.Repo = conflictRepo
				iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
				green, results := []string{}, []string{}
				firstState := frozenConflictStateFixture(t, phase.Implementing, nil, "h1")
				firstState.ConflictHead = ""
				r1 := stateRead(t, "10:15", firstPull, "h1", "c0", true)
				r1.Conflict = &window.ConflictRead{Evidence: "neutral first conflicting read",
					ReadAt: at(t, "10:15"), HeadSHA: "h1", BaseSHA: "c0", HeadChecks: &concluded,
					Rules: &window.ConflictRules{Required: []string{"ci"}}, Green: &green, Results: &results,
					State: firstState}
				reads(iss, r1)
				if row.second > 0 {
					t2 := at(t, "10:15").Add(row.second)
					secondState := frozenConflictStateFixture(t, phase.Implementing, nil, "h1")
					secondState.ConflictHead = ""
					secondState.First = row.first
					r2 := window.MergeStateRead{At: t2, ReadAt: t2, Repo: conflictRepo, PullRequest: firstPull,
						HeadSHA: "h1", Base: "main", BaseSHA: "c0", Mergeable: window.MergeableConflicting, MergeState: "dirty",
						Conflict: &window.ConflictRead{Evidence: "neutral second conflicting read",
							ReadAt: t2, HeadSHA: "h1", BaseSHA: "c0", HeadChecks: &concluded,
							Rules: &window.ConflictRules{Required: []string{"ci"}}, Green: &green, Results: &results,
							State: secondState}}
					reads(iss, r2)
				}
				w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), "legion-v26.134.1")
				w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral native no-route state", Unread: frozenRankReasonNoRoute}}
				got := runFixture(t, w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
				if !got.Issues["ACME-1"].Done.Equal(row.done) {
					t.Fatalf("done = %s; want %s", got.Issues["ACME-1"].Done, row.done)
				}
			})
		}
	})

	t.Run("identity, ask, linger, stale-head and placement fences hold", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, rule, mode, done, wantErr string
			in                              phase.Phase
		}{
			{"open owed ask is not repeated", "legion-v26.134.1", "owed ask", "12:00", "", phase.Implementing},
			{"stale head read is dropped without error", "legion-v26.134.1", "stale head", "12:00", "", phase.Implementing},
			{"out-of-order read before StateReadAt is dropped", "legion-v26.134.1", "before stateReadAt", "12:00", "", phase.Implementing},
			{"closed PR asks nothing", "legion-v26.134.1", "closed pr", "12:00", "", phase.Implementing},
			{"lingering tree asks nothing", "legion-v26.134.1", "lingering", "12:00", "", phase.Implementing},
			{"missing lingers refuses", "legion-v26.134.1", "missing lingers", "", "missing-conflict-input", phase.Implementing},
			{"wrong generation refuses", "legion-v26.134.1", "wrong generation", "", "missing-conflict-input", phase.Implementing},
			{"wrong task refuses", "legion-v26.134.1", "wrong task", "", "missing-conflict-input", phase.Implementing},
			{"B step before implementing does not act", "legion-v26.108.2", "step before impl", "12:00", "", phase.Step},
			{"B step after implementing acts", "legion-v26.108.2", "step after impl", "11:15", "", phase.Step},
			{"B missing placement refuses", "legion-v26.108.2", "missing place", "", "missing-conflict-input", phase.Step},
			{"B mismatched step placement refuses", "legion-v26.108.2", "wrong place", "", "missing-conflict-input", phase.Step},
			{"A phase standing needs no placement", "legion-v26.39.2", "A no place", "11:15", "", phase.Implementing},
			{"A planning before implementing does not act", "legion-v26.39.2", "A before impl", "12:00", "", phase.Planning},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				iss := fixtureIssue(t, "ACME-1", "10:00", work(t, row.in, "10:00", "12:00"))
				iss.Repo = conflictRepo
				iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
				green, results := []string{}, []string{}
				state := frozenConflictStateFixture(t, row.in, nil, "h1")
				read := stateRead(t, "10:15", firstPull, "h1", "c0", true)
				read.Conflict = &window.ConflictRead{Evidence: "neutral fenced read",
					ReadAt: at(t, "10:15"), HeadSHA: "h1", BaseSHA: "c0", HeadChecks: &concluded,
					Rules: &window.ConflictRules{Required: []string{"ci"}}, Green: &green, Results: &results,
					State: state}
				lingers := true
				switch row.mode {
				case "owed ask":
					state.Ask = &window.ConflictAsk{Head: "h1", Base: "main", Role: "implementer", Phase: "implementing", AskedAt: at(t, "10:10")}
				case "stale head":
					read.RecordedHead = "h2"
					read.Conflict = nil
				case "before stateReadAt":
					state.StateReadAt = at(t, "10:20")
				case "closed pr":
					state.PullState = "closed"
				case "lingering":
					state.Lingers = &lingers
				case "missing lingers":
					state.Lingers = nil
				case "wrong generation":
					state.Generation = 2
				case "wrong task":
					read.Task = "task-a"
					state.Task = "task-b"
				case "step before impl":
					state.TaskLine = []string{"step", "implementing", "step", "retro", "merging"}
					state.Place = &window.ConflictPlace{Kind: "step", Position: 1}
				case "step after impl":
					state.TaskLine = []string{"step", "implementing", "step", "retro", "merging"}
					state.Place = &window.ConflictPlace{Kind: "step", Position: 3}
				case "missing place":
					state.TaskLine = []string{"step", "implementing", "step", "retro", "merging"}
					state.Place = nil
				case "wrong place":
					state.TaskLine = []string{"step", "implementing", "step", "retro", "merging"}
					state.Place = &window.ConflictPlace{Kind: "step", Position: 2}
				case "A no place":
					state.TaskLine = []string{"planning", "implementing", "retro", "merging"}
					state.Place = nil
				case "A before impl":
					state.TaskLine = []string{"planning", "implementing", "retro", "merging"}
					state.Place = nil
				}
				reads(iss, read)
				w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), row.rule)
				w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral native no-route state", Unread: frozenRankReasonNoRoute}}
				got, err := Run(w, Options{Admission: row.rule, Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
				if row.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), row.wantErr) {
						t.Fatalf("Run err = %v; want %q", err, row.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if !got.Issues["ACME-1"].Done.Equal(at(t, row.done)) {
					t.Fatalf("done = %s; want %s", got.Issues["ACME-1"].Done, row.done)
				}
			})
		}
	})
}

func TestCandidateRecordedPolicyFrozenPhaseEntries(t *testing.T) {
	t.Parallel()
	loops := []ConflictLoop{{Rework: []Duration{Duration(45 * time.Minute)}, Return: Duration(15 * time.Minute)}}
	concluded := "concluded"

	for _, row := range []struct {
		name, mode, done, wantErr string
	}{
		{"qualified direct merging entry acts", "direct merge entry", "12:00", ""},
		{"qualified gap merging entry acts before worker start", "gap merge entry", "12:05", ""},
		{"missing merging phase move refuses", "missing move", "", "missing-conflict-input"},
		{"merging move without ConflictEntry refuses", "nil entry", "", "missing-conflict-input"},
		{"mismatched ConflictEntry time refuses", "wrong at", "", "missing-conflict-input"},
		{"mismatched ConflictEntry phase refuses", "wrong phase", "", "missing-conflict-input"},
		{"mismatched ConflictEntry task refuses", "wrong task", "", "missing-conflict-input"},
		{"already owed merger ask does not repeat at merging entry", "owed merger ask", "11:30", ""},
		{"unowed implementer ask from implementing is replaced at merging entry", "unowed impl ask", "12:00", ""},
		{"head change before merging clears old conflict without requiring entry", "head moved", "11:30", ""},
		{"reviewing entry with open implementer ask withdraws without missing-lingers error", "withdraw on reviewing", "11:30", ""},
		{"reviewing entry with open implementer ask and nil lingers refuses", "withdraw nil lingers", "", "missing-conflict-input"},
		{"implementing entry clears earlier ask without adding a loop", "implementing clears ask", "11:30", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			secondPhase := phase.Merging
			secondStart, secondEnd, moveAt := "11:00", "11:30", "11:00"
			switch row.mode {
			case "gap merge entry":
				moveAt, secondStart, secondEnd = "11:05", "11:10", "11:40"
			case "withdraw on reviewing", "withdraw nil lingers":
				secondPhase = phase.Reviewing
			case "implementing clears ask":
				secondPhase = phase.Implementing
			}
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Testing, "10:00", "11:00"),
				work(t, secondPhase, secondStart, secondEnd))
			iss.Repo = conflictRepo
			iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
			green, results := []string{}, []string{}
			testRead := stateRead(t, "10:15", firstPull, "h1", "c0", true)
			testRead.Conflict = &window.ConflictRead{Evidence: "neutral confirmed testing read",
				ReadAt: at(t, "10:15"), HeadSHA: "h1", BaseSHA: "c0", HeadChecks: &concluded,
				Rules: &window.ConflictRules{Required: []string{"ci"}}, Green: &green, Results: &results,
				State: frozenConflictStateFixture(t, phase.Testing, nil, "h1")}
			reads(iss, testRead)

			entryState := frozenConflictStateFixture(t, secondPhase, nil, "h1")
			move := window.PhaseMove{
				At: at(t, moveAt), From: string(phase.Testing), To: string(secondPhase), Trigger: "tester_passed",
				ConflictEntry: &window.ConflictEntry{
					Evidence: "neutral native entry", At: at(t, moveAt), Phase: string(secondPhase),
					Repo: conflictRepo, PullRequest: firstPull, State: entryState,
				},
			}
			heads := []window.PRHead{readHead(t, "h1")}
			switch row.mode {
			case "missing move":
				move = window.PhaseMove{}
			case "nil entry":
				move.ConflictEntry = nil
			case "wrong at":
				move.ConflictEntry.At = at(t, "10:59")
			case "wrong phase":
				move.ConflictEntry.Phase = string(phase.Accepting)
			case "wrong task":
				move.Task = "task-a"
				entryState.Task = "task-b"
			case "owed merger ask":
				entryState.Ask = &window.ConflictAsk{Head: "h1", Base: "main", Role: "merger", Phase: "merging", AskedAt: at(t, "10:50")}
			case "unowed impl ask":
				entryState.Ask = &window.ConflictAsk{Head: "h1", Base: "main", Role: "implementer", Phase: "implementing", AskedAt: at(t, "10:05")}
			case "head moved":
				move.ConflictEntry = nil
				h2 := readHead(t, "h2")
				h2.At = at(t, "10:45")
				heads = append(heads, h2)
			case "withdraw on reviewing":
				entryState.Ask = &window.ConflictAsk{Head: "h1", Base: "main", Role: "implementer", Phase: "accepting", AskedAt: at(t, "10:05")}
			case "withdraw nil lingers":
				entryState.Ask = &window.ConflictAsk{Head: "h1", Base: "main", Role: "implementer", Phase: "accepting", AskedAt: at(t, "10:05")}
				entryState.Lingers = nil
			case "implementing clears ask":
				entryState.Ask = &window.ConflictAsk{Head: "h1", Base: "main", Role: "implementer", Phase: "accepting", AskedAt: at(t, "10:05")}
			}
			if !move.At.IsZero() {
				iss.Timeline.Moves = []window.PhaseMove{move}
			}
			w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, heads)), "legion-v26.134.1")
			w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral native no-route state", Unread: frozenRankReasonNoRoute}}
			got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
			if row.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantErr) {
					t.Fatalf("Run err = %v; want %q", err, row.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !got.Issues["ACME-1"].Done.Equal(at(t, row.done)) {
				t.Fatalf("done = %s; want %s", got.Issues["ACME-1"].Done, row.done)
			}
		})
	}
}

func TestCandidateRecordedPolicyRejectedReadsDoNotMutate(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stale clean head", "newer native state", "same-head native stamp", "qualified entry retains its native stamp"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			st := &stage{entry: &window.Entry{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1},
				pieces: []piece{
					{phase: phase.Testing, back: "conflict", backFrom: phase.Testing, backTo: phase.Implementing, backConflict: true},
					{phase: phase.Implementing}, {phase: phase.Testing},
				}}
			iss := &issueRun{key: "ACME-1", stages: []*stage{st}, running: true}
			key := raw.PullKey{Repo: conflictRepo, Number: firstPull}
			state := frozenConflictStateFixture(t, phase.Testing, nil, "h2")
			state.StateReadAt = at(t, "10:20")
			state.Ask = &window.ConflictAsk{Head: "h2", Base: "main", Role: "implementer", Phase: "accepting"}
			before := iss.rememberFrozenConflict(key, "", "h2", state, at(t, "10:20"))
			workBefore := slices.Clone(st.pieces)
			read := frozenConflictReadFixture(t, "10:30", firstPull, "", "h2", phase.Testing)
			read.ReadAt, read.Conflict.ReadAt = at(t, "10:10"), at(t, "10:10")
			decision := ConflictDecision{Repo: conflictRepo, PullRequest: firstPull, Head: "h2", Base: "c0", Phase: phase.Testing, Conflict: true}
			switch mode {
			case "stale clean head":
				read.RecordedHead, read.HeadSHA, read.Conflict = "h2", "h1", nil
				decision.Head, decision.Conflict = "h1", false
			case "newer native state":
				read.Conflict.State.StateReadAt = at(t, "10:40")
			case "same-head native stamp", "qualified entry retains its native stamp":
				read.Conflict.State.StateReadAt = at(t, "10:20")
			}
			r := &run{now: at(t, "10:30")}
			if mode == "qualified entry retains its native stamp" {
				entryState := frozenConflictStateFixture(t, phase.Implementing, nil, "h2")
				entryState.StateReadAt = at(t, "10:20")
				entry := &window.PhaseMove{At: at(t, "10:25"), To: "implementing",
					ConflictEntry: &window.ConflictEntry{Evidence: "neutral native entry with its own read stamp",
						At: at(t, "10:25"), Phase: "implementing", Repo: conflictRepo, PullRequest: firstPull, State: entryState}}
				r.frozenPhaseEntry(iss, entry)
				before = iss.frozenConflicts[key]
			}
			if r.frozenConflictReadWork(iss, &read, decision, false, nil) || r.incomplete != nil ||
				len(iss.frozenConflicts) != 1 || !reflect.DeepEqual(iss.frozenConflicts[key], before) ||
				!reflect.DeepEqual(st.pieces, workBefore) {
				t.Fatalf("dropped %s changed cached PR/ask or conflict work: state=%+v pieces=%+v incomplete=%+v",
					mode, iss.frozenConflicts[key], st.pieces, r.incomplete)
			}
		})
	}
}

func TestCandidateRecordedPolicyLateReadKeepsEntryObligation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{
		"stale clean head", "stale clean time", "stale conflicting native state", "same-head stale conflicting native stamp",
		"current clean clears conflict", "unstamped clean preserves last read",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			clean := mode == "current clean clears conflict" || mode == "unstamped clean preserves last read"
			next := phase.Accepting
			if clean {
				next = phase.Merging
			}
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Testing, "10:00", "11:00"), work(t, next, "11:00", "12:00"))
			iss.Repo = conflictRepo
			iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: iss.Key, Generation: 1}}
			first := frozenConflictReadFixture(t, "10:15", firstPull, "", "h2", phase.Testing)
			if !clean {
				first.Conflict.State.Ask = &window.ConflictAsk{
					Head: "h2", Base: "main", Role: "implementer", Phase: "accepting", AskedAt: at(t, "10:10")}
			}
			late := frozenConflictReadFixture(t, "10:30", firstPull, "", "h2", phase.Testing)
			switch mode {
			case "stale clean head":
				late = stateRead(t, "10:30", firstPull, "h1", "c0", false)
				late.RecordedHead = "h2"
			case "stale clean time":
				late.Mergeable, late.MergeState = window.MergeableMergeable, "clean"
				late.ReadAt, late.Conflict.ReadAt = at(t, "10:05"), at(t, "10:05")
				late.Conflict.State.StateReadAt = at(t, "10:15")
			case "stale conflicting native state":
				late.Conflict.State.StateReadAt = at(t, "10:40")
			case "same-head stale conflicting native stamp":
				late.ReadAt, late.Conflict.ReadAt = at(t, "10:05"), at(t, "10:05")
				late.Conflict.State.StateReadAt = at(t, "10:15")
			default:
				late.Mergeable, late.MergeState = window.MergeableMergeable, "clean"
			}
			if mode == "unstamped clean preserves last read" {
				late.ReadAt = time.Time{}
				late.Conflict.State.StateReadAt = at(t, "10:40")
			}
			reads(iss, first, late)
			if mode == "unstamped clean preserves last read" {
				older := frozenConflictReadFixture(t, "10:45", firstPull, "", "h2", phase.Testing)
				older.ReadAt, older.Conflict.ReadAt = at(t, "10:05"), at(t, "10:05")
				older.Conflict.State.StateReadAt = at(t, "10:40")
				reads(iss, older)
			}
			iss.Timeline.Moves = []window.PhaseMove{{At: at(t, "11:00"), From: "testing", To: string(next)}}
			w := recordedBy(withPulls(conflictWindow(t, 1, iss),
				pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h2")})), "legion-v26.134.1")
			w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute}}
			got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1})
			if !clean {
				if err == nil || !strings.Contains(err.Error(), "conflict-entry") || !strings.Contains(err.Error(), "missing-conflict-input") {
					t.Fatalf("late read erased the current head's owed ask: %v", err)
				}
				return
			}
			if err != nil || !got.Issues[iss.Key].Done.Equal(at(t, "12:00")) {
				t.Fatalf("accepted current clean read did not clear its conflict: result=%+v error=%v", got, err)
			}
		})
	}
}

func TestCandidateRecordedPolicyReadStateLifetime(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"new head resets stamp", "same-head reopen resets stamp", "same-head stale read is dropped"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "12:00"))
			iss.Repo = conflictRepo
			iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: iss.Key, Generation: 1}}
			first := frozenConflictReadFixture(t, "10:30", firstPull, "", "h1", phase.Implementing)
			first.Conflict.State.ConflictHead = "" // Record the stamp without asking for work.
			head := "h1"
			heads := []window.PRHead{readHead(t, "h1")}
			if mode == "new head resets stamp" {
				head = "h2"
				next := readHead(t, head)
				next.At = at(t, "10:35")
				heads = append(heads, next)
			}
			current := frozenConflictReadFixture(t, "10:50", firstPull, "", head, phase.Implementing)
			current.RecordedHead = head
			current.ReadAt, current.Conflict.ReadAt = at(t, "10:20"), at(t, "10:20")
			if mode == "same-head stale read is dropped" {
				current.Conflict.State.StateReadAt = at(t, "10:30")
			}
			reads(iss, first, current)
			w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, heads)), "legion-v26.134.1")
			w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute}}
			loops := []ConflictLoop{{Rework: []Duration{Duration(45 * time.Minute)}, Return: Duration(15 * time.Minute)}}
			got := runFixture(t, w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
			done := "11:50"
			if mode == "same-head stale read is dropped" {
				done = "12:00"
			}
			if !got.Issues[iss.Key].Done.Equal(at(t, done)) {
				t.Fatalf("native read-state lifetime was replaced by cached history: %+v; want done %s", got.Issues[iss.Key], done)
			}
		})
	}

	for _, clean := range []bool{false, true} {
		name := "qualified reset state owns its stamp"
		if clean {
			name = "qualified clean read replaces the older head's stamp"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &stage{entry: &window.Entry{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
			iss := &issueRun{key: "ACME-1", stages: []*stage{st}}
			key := raw.PullKey{Repo: conflictRepo, Number: firstPull}
			prior := frozenConflictStateFixture(t, phase.Testing, nil, "h1")
			prior.StateReadAt = at(t, "10:30")
			iss.rememberFrozenConflict(key, "", "h1", prior, at(t, "10:30"))
			current := frozenConflictReadFixture(t, "10:50", firstPull, "", "h2", phase.Testing)
			current.RecordedHead = "h2"
			current.ReadAt, current.Conflict.ReadAt = at(t, "10:20"), at(t, "10:20")
			decision := ConflictDecision{Repo: conflictRepo, PullRequest: firstPull, Head: "h2", Base: "c0", Phase: phase.Testing, Conflict: !clean}
			r := &run{now: current.At}
			if r.frozenConflictReadWork(iss, &current, decision, false, nil) || r.incomplete != nil {
				t.Fatalf("qualified new-head read refused or added testing work: %+v", r.incomplete)
			}
			held := iss.frozenConflicts[key]
			if held.head != "h2" || !held.stateReadAt.Equal(at(t, "10:20")) || held.clean != clean ||
				clean && held.state.ConflictHead != "" {
				t.Fatalf("read kept the older head's stamp or conflict: %+v", held)
			}
			reset := *current.Conflict.State
			held = iss.rememberFrozenConflict(key, "", "h2", &reset, at(t, "10:55"))
			if !held.stateReadAt.IsZero() {
				t.Fatalf("qualified zero native stamp inherited cached freshness: %+v", held)
			}
		})
	}

	for _, reset := range []bool{false, true} {
		name := "unobserved same-head reopen refuses without mutation"
		if reset {
			name = "retained head move away and back expires the cached stamp"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &stage{entry: &window.Entry{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
			iss := &issueRun{key: "ACME-1", stages: []*stage{st}}
			key := raw.PullKey{Repo: conflictRepo, Number: firstPull}
			prior := frozenConflictStateFixture(t, phase.Testing, nil, "h1")
			prior.StateReadAt = at(t, "10:30")
			before := iss.rememberFrozenConflict(key, "", "h1", prior, at(t, "10:30"))
			current := stateRead(t, "10:50", firstPull, "h1", "c0", false)
			current.RecordedHead, current.ReadAt = "h1", at(t, "10:20")
			r := &run{now: current.At}
			if reset {
				pr := pull(firstPull, iss.key, []window.PRHead{
					{SHA: "h1", At: at(t, "09:30")}, {SHA: "h2", At: at(t, "10:35")}, {SHA: "h1", At: at(t, "10:40")},
				})
				r.pullsByNumber = map[string]map[int]*window.PullRequest{conflictRepo: {firstPull: &pr}}
			}
			decision := ConflictDecision{Repo: conflictRepo, PullRequest: firstPull, Head: "h1", Base: "c0", Phase: phase.Testing}
			moved := r.frozenConflictReadWork(iss, &current, decision, false, nil)
			if reset {
				held := iss.frozenConflicts[key]
				if moved || r.incomplete != nil || !held.clean || !held.stateReadAt.Equal(at(t, "10:20")) {
					t.Fatalf("head reset left the earlier lifetime's stamp in force: held=%+v incomplete=%+v", held, r.incomplete)
				}
				return
			}
			if moved || r.incomplete == nil || !strings.Contains(r.incomplete.Detail, "same-head PR reopen") ||
				!reflect.DeepEqual(iss.frozenConflicts[key], before) {
				t.Fatalf("missing reopen history was guessed or mutated the cache: held=%+v incomplete=%+v", iss.frozenConflicts[key], r.incomplete)
			}
		})
	}
}

func TestCandidateRecordedPolicyTaskEntryIsolation(t *testing.T) {
	t.Parallel()
	for _, task := range []string{"task-a", "task-b", ""} {
		t.Run("implementing task "+task, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Testing, "10:00", "11:00"), work(t, phase.Accepting, "11:00", "12:00"))
			iss.Repo = conflictRepo
			iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: iss.Key, Generation: 1}}
			a := frozenConflictReadFixture(t, "10:10", firstPull, "task-a", "ha", phase.Testing)
			b := frozenConflictReadFixture(t, "10:15", secondPull, "task-b", "hb", phase.Testing)
			b.Conflict.State.Ask = &window.ConflictAsk{Head: "hb", Base: "main", Role: "implementer", Phase: "accepting"}
			reads(iss, a, b)
			iss.Timeline.Moves = []window.PhaseMove{
				{At: at(t, "10:30"), From: "testing", To: "implementing", Task: task},
				{At: at(t, "11:00"), From: "implementing", To: "accepting", Task: "task-b"},
			}
			w := recordedBy(withPulls(conflictWindow(t, 1, iss),
				pull(firstPull, iss.Key, []window.PRHead{readHead(t, "ha")}),
				pull(secondPull, iss.Key, []window.PRHead{readHead(t, "hb")})), "legion-v26.134.1")
			w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute}}
			got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1})
			if task != "task-b" {
				if err == nil || !strings.Contains(err.Error(), "conflict-entry") || !strings.Contains(err.Error(), "missing-conflict-input") {
					t.Fatalf("another task's implementing entry erased task-b's owed ask: %v", err)
				}
				return
			}
			if err != nil || !got.Issues[iss.Key].Done.Equal(at(t, "12:00")) {
				t.Fatalf("matching task's implementing entry did not clear its own ask: result=%+v error=%v", got, err)
			}
		})
	}
}

func TestCandidateRecordedPolicyTaskEntryPRIdentity(t *testing.T) {
	t.Parallel()
	for _, qualified := range []bool{false, true} {
		name := "ambiguous PR identity refuses without mutation"
		if qualified {
			name = "qualified PR identity clears only that PR"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &stage{entry: &window.Entry{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
			iss := &issueRun{key: "ACME-1", stages: []*stage{st}}
			keys := []raw.PullKey{{Repo: conflictRepo, Number: firstPull}, {Repo: conflictRepo, Number: secondPull}}
			before := make([]frozenConflictState, len(keys))
			for i, key := range keys {
				state := frozenConflictStateFixture(t, phase.Testing, nil, "h1")
				state.Task = "task-a"
				state.Ask = &window.ConflictAsk{Head: "h1", Base: "main", Role: "implementer", Phase: "accepting"}
				before[i] = iss.rememberFrozenConflict(key, state.Task, state.CurrentHead, state, at(t, "10:15"))
			}
			move := &window.PhaseMove{At: at(t, "10:30"), To: "implementing", Task: "task-a"}
			if qualified {
				state := before[0].state
				move.ConflictEntry = &window.ConflictEntry{Evidence: "neutral exact native task PR",
					At: move.At, Phase: move.To, Repo: conflictRepo, PullRequest: firstPull, State: &state}
			}
			r := &run{}
			if r.frozenPhaseEntry(iss, move) {
				t.Fatal("implementing entry added conflict work")
			}
			if qualified {
				if r.incomplete != nil || iss.frozenConflicts[keys[0]].state.Ask != nil ||
					!reflect.DeepEqual(iss.frozenConflicts[keys[1]], before[1]) {
					t.Fatalf("qualified implementing entry changed another PR or retained its own ask: %+v; incomplete=%+v",
						iss.frozenConflicts, r.incomplete)
				}
				return
			}
			if r.incomplete == nil || r.incomplete.Reason != "missing-conflict-input" ||
				!reflect.DeepEqual(iss.frozenConflicts[keys[0]], before[0]) ||
				!reflect.DeepEqual(iss.frozenConflicts[keys[1]], before[1]) {
				t.Fatalf("ambiguous task PR was guessed or an ask was erased: %+v; incomplete=%+v",
					iss.frozenConflicts, r.incomplete)
			}
		})
	}
}

func TestCandidateRecordedPolicyMembershipGeneration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, clock, unknown, done string
		generation, membership     uint64
		delayed                    bool
	}{
		{"pre-adoption generation remains valid", "10:15", "", "11:15", 1, 2, false},
		{"post-adoption generation is valid", "10:45", "", "11:45", 2, 2, false},
		{"old generation after adoption refuses", "10:45", "", "", 1, 2, false},
		{"unanchored membership is not the initial generation", "10:45", "unanchored", "", 1, 0, false},
		{"erroneous membership is not the initial generation", "10:45", "error", "", 1, 0, false},
		{"recorded coordinate precedes adoption even when simulated clock follows it", "10:15", "", "12:15", 1, 2, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			iss := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "12:00"))
			iss.Repo = conflictRepo
			iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: iss.Key, Generation: 1,
				Trees: []window.TreeAt{{At: at(t, "10:30"), Tree: iss.Key, Generation: row.membership, GenerationState: row.unknown}}}}
			read := frozenConflictReadFixture(t, row.clock, firstPull, "", "h1", phase.Implementing)
			read.Conflict.State.Generation = row.generation
			reads(iss, read)
			issues := []*window.Issue{iss}
			if row.delayed {
				issues = append(issues, fixtureIssue(t, "ACME-0", "10:00", work(t, phase.Implementing, "10:00", "11:00")))
			}
			w := recordedBy(withPulls(conflictWindow(t, 1, issues...),
				pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), "legion-v26.134.1")
			// Keep the base fixed so this case isolates the recorded generation coordinate.
			w.Repositories[conflictRepo].BaseCommits = w.Repositories[conflictRepo].BaseCommits[:1]
			w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute}}
			loops := []ConflictLoop{{Rework: []Duration{Duration(45 * time.Minute)}, Return: Duration(15 * time.Minute)}}
			got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
			if row.done == "" {
				if err == nil || !strings.Contains(err.Error(), "missing-conflict-input") {
					t.Fatalf("unknown or stale membership generation was accepted: %v", err)
				}
				return
			}
			if err != nil || !got.Issues[iss.Key].Done.Equal(at(t, row.done)) {
				t.Fatalf("effective generation refused or acted at the wrong time: result=%+v error=%v; want done %s", got, err, row.done)
			}
		})
	}

	for _, mode := range []string{
		"generation-two entry acts", "generation-one entry refuses", "old ask expires", "old conflict expires",
		"unanchored entry refuses", "error entry refuses",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			next := phase.Merging
			if mode == "old ask expires" {
				next = phase.Accepting
			}
			iss := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Testing, "10:00", "11:00"), work(t, next, "11:00", "11:30"))
			iss.Repo = conflictRepo
			iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: iss.Key, Generation: 1,
				Trees: []window.TreeAt{{At: at(t, "10:30"), Tree: iss.Key, Generation: 2}}}}
			if mode == "unanchored entry refuses" || mode == "error entry refuses" {
				membership := &iss.Timeline.Entries[0].Trees[0]
				membership.Generation = 0
				membership.GenerationState = strings.TrimSuffix(mode, " entry refuses")
			}
			read := frozenConflictReadFixture(t, "10:15", firstPull, "", "h1", phase.Testing)
			if mode == "old ask expires" {
				read.Conflict.State.Ask = &window.ConflictAsk{Head: "h1", Base: "main", Role: "implementer", Phase: "accepting"}
			}
			reads(iss, read)
			move := window.PhaseMove{At: at(t, "11:00"), From: "testing", To: string(next)}
			if mode == "generation-two entry acts" || mode == "generation-one entry refuses" {
				state := frozenConflictStateFixture(t, next, nil, "h1")
				if mode == "generation-two entry acts" {
					state.Generation = 2
				}
				move.ConflictEntry = &window.ConflictEntry{Evidence: "neutral native membership-scoped entry",
					At: move.At, Phase: move.To, Repo: conflictRepo, PullRequest: firstPull, State: state}
			}
			// With no move either, the worker-boundary consumer must also expire the old conflict.
			if mode != "old conflict expires" {
				iss.Timeline.Moves = []window.PhaseMove{move}
			}
			w := recordedBy(withPulls(conflictWindow(t, 1, iss),
				pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), "legion-v26.134.1")
			w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute}}
			loops := []ConflictLoop{{Rework: []Duration{Duration(45 * time.Minute)}, Return: Duration(15 * time.Minute)}}
			got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
			if mode == "generation-one entry refuses" || mode == "unanchored entry refuses" || mode == "error entry refuses" {
				if err == nil || !strings.Contains(err.Error(), "missing-conflict-input") {
					t.Fatalf("phase entry borrowed the generation before adoption: %v", err)
				}
				return
			}
			done := "11:30"
			if mode == "generation-two entry acts" {
				done = "12:00"
			}
			if err != nil || !got.Issues[iss.Key].Done.Equal(at(t, done)) {
				t.Fatalf("membership fence did not expire prior state or accept current entry: result=%+v error=%v; want done %s", got, err, done)
			}
		})
	}
}

func TestCandidateRecordedPolicyRankCoversOwedLinkWaiter(t *testing.T) {
	t.Parallel()
	waiter := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "10:30"),
		work(t, phase.Accepting, "10:30", "11:00"),
		work(t, phase.Implementing, "11:00", "12:00"))
	// Unbound acceptance gives the slot back before this link begins, so the
	// implementing start owes a row without carrying a wait-release mark.
	waiter.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "10:45"), To: at(t, "12:00")}}
	next := fixtureIssue(t, "ACME-3", "11:00", work(t, phase.Planning, "11:00", "12:00"))
	w := fixtureWindow(t, 1, waiter, fixtureIssue(t, "ACME-2", "09:00"), next)
	w.RankReads = []window.RankRead{
		frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{"ACME-1"}, []string{"ACME-1"}),
		frozenRankReadFixture(t, "11:00", "12:00", nil, []string{"ACME-1"}, []string{"ACME-3"}, []string{"ACME-3"}),
		frozenRankReadFixture(t, "12:00", "", nil, []string{"ACME-1"}, nil, []string{"ACME-1"}),
	}
	got := runFrozenRankFixture(t, w)
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-10:30", "12:00-13:00"}, "13:00"),
		"ACME-2": ran(t, "", nil, ""),
		"ACME-3": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
	})
}

func TestCandidateRecordedPolicyRankOrdersParentAtChildrenReturn(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"retained decision", "no-route fallback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			w := childrenWaitFixture(t)
			w.Caps[0].Cap = 1
			w.Issues["ACME-3"] = fixtureIssue(t, "ACME-3", "10:00",
				work(t, phase.Accepting, "10:00", "11:30"), work(t, phase.Planning, "11:30", "12:30"))
			w.RankReads = []window.RankRead{
				frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{"ACME-1", "ACME-3"}, []string{"ACME-1", "ACME-3"}),
				frozenRankReadFixture(t, "11:00", "11:30", nil, nil, []string{"ACME-2"}, []string{"ACME-2"}),
				frozenRankReadFixture(t, "11:30", "12:00", []string{"ACME-2"}, []string{"ACME-3"}, nil, []string{"ACME-3"}),
				frozenRankReadFixture(t, "12:00", "13:00", nil, []string{"ACME-3", "ACME-1"}, nil, []string{"ACME-1", "ACME-3"}),
				frozenRankReadFixture(t, "13:00", "", nil, []string{"ACME-1"}, nil, []string{"ACME-1"}),
			}
			if mode == "no-route fallback" {
				w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute}}
			}
			got := runFrozenRankFixture(t, w)
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00", "13:00-16:00"}, "16:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
				"ACME-3": ran(t, "10:00", []string{"12:00-13:00"}, "13:00"),
			})
		})
	}
}

func TestCandidateRecordedPolicyRankDefersQueuedTreeParentReturn(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"retained decision", "no-route fallback", "slotless parent"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			w := childrenWaitFixture(t)
			w.From, w.TickInterval = at(t, "09:30"), 0
			root := fixtureIssue(t, "ACME-5", "08:00",
				work(t, phase.Planning, "09:00", "13:30"), work(t, phase.Accepting, "13:30", "19:00"))
			root.Gates = openedGate(t, "08:00")
			root.Timeline.Entries = []window.Entry{{At: at(t, "08:00"), Tree: root.Key, Generation: 1,
				Trees: []window.TreeAt{
					{At: at(t, "11:15"), Tree: "ACME-9", Generation: 2},
					{At: at(t, "11:30"), Tree: root.Key, Generation: 3},
				}}}
			root.Timeline.Slots = []window.SlotSpan{{Start: at(t, "09:00")}}
			putNativeHandover(t, root, "11:30", "ACME-9", "")
			parent := w.Issues["ACME-1"]
			// Only the root changes membership; its stopped member keeps the
			// same tree and native generation throughout the queued interval.
			parent.Timeline.Entries = entered(t, root.Key, "10:00")
			if mode == "slotless parent" {
				parent.Timeline.Segments = []window.WorkSegment{
					work(t, phase.Planning, "10:00", "10:30"),
					work(t, phase.Accepting, "10:30", "14:30"),
				}
				parent.Timeline.Leaves[0].At = at(t, "14:30")
			}
			w.Issues["ACME-2"].Timeline.Entries = entered(t, "ACME-9", "11:00")
			former := fixtureIssue(t, "ACME-9", "08:00")
			former.Gates = openedGate(t, "08:00")
			other := fixtureIssue(t, "ACME-6", "08:00",
				work(t, phase.Accepting, "09:00", "12:30"), work(t, phase.Planning, "12:30", "13:30"))
			other.Timeline.Entries = entered(t, other.Key, "08:00")
			w.Issues[root.Key], w.Issues[former.Key], w.Issues[other.Key] = root, former, other
			w.Caps = append(w.Caps, window.CapAt{At: at(t, "12:15"), Cap: 1})
			w.RankReads = []window.RankRead{
				frozenRankReadFixture(t, "09:30", "11:00", []string{root.Key}, nil, []string{parent.Key}, []string{parent.Key}),
				frozenRankReadFixture(t, "11:00", "11:30", []string{root.Key}, nil, []string{"ACME-2"}, []string{"ACME-2"}),
				{From: at(t, "11:30"), To: at(t, "13:00"), Evidence: "neutral unread rank while the root is queued", Unread: "rank read pending"},
				frozenRankReadFixture(t, "13:00", "13:30", []string{root.Key}, []string{other.Key}, []string{root.Key}, []string{other.Key}),
				frozenRankReadFixture(t, "13:30", "14:30", nil, []string{other.Key, parent.Key}, nil, []string{parent.Key, other.Key}),
				frozenRankReadFixture(t, "14:30", "", nil, []string{parent.Key}, nil, []string{parent.Key}),
			}
			parentSlot, parentDone, otherSlot, otherDone := "14:30-17:30", "17:30", "13:30-14:30", "14:30"
			if mode == "no-route fallback" {
				// Spare capacity makes an incorrect same-promotion-round start
				// observable, rather than merely hiding it behind the cap.
				w.Caps[1].Cap = 3
				w.RankReads = append(w.RankReads[:3],
					window.RankRead{From: at(t, "13:00"), Evidence: "neutral no-route state after queuing", Unread: frozenRankReasonNoRoute})
				parentSlot, parentDone, otherSlot, otherDone = "13:30-16:30", "16:30", "13:00-14:00", "14:00"
			}
			parentSlots := []string{"10:00-11:00", parentSlot}
			if mode == "slotless parent" {
				// Unbound acceptance needs no slot, so only the independent-start
				// exclusion prevents the promotion round from resuming this parent.
				w.RankReads[4] = frozenRankReadFixture(t, "13:30", "", nil, []string{other.Key}, nil, []string{other.Key})
				w.RankReads = w.RankReads[:5]
				parentSlots, parentDone = []string{"10:00-10:30"}, "17:00"
			}
			got := runFrozenRankFixture(t, w)
			requireIssues(t, got, map[string]IssueResult{
				parent.Key: ran(t, "10:00", parentSlots, parentDone),
				"ACME-2":   ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
				root.Key:   ran(t, "", []string{"09:30-13:30"}, "19:00"),
				other.Key:  ran(t, "", []string{otherSlot}, otherDone),
				former.Key: ran(t, "", nil, ""),
			})
		})
	}
}

func TestCandidateRecordedPolicyRankRefusesUnprovedNativeChildrenReturn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, tree, state, rank, context string
		generation                       uint64
	}{
		{"untied no-route", "ACME-9", "", "no-route", "current native generation 2 tree ACME-9", 2},
		{"retained decision", "ACME-9", "", "decision", "current native generation 2 tree ACME-9", 2},
		{"same-tree generation fence", "ACME-1", "", "no-route", "current native generation 2 tree ACME-1", 2},
		{"tree-only fence", "ACME-9", "", "no-route", "current native generation 1 tree ACME-9", 0},
		{"unanchored fence", "ACME-9", "unanchored", "no-route", "current native generation 0 tree ACME-9", 0},
		{"unread does not read provenance", "ACME-9", "", "unread", "", 2},
		{"expired does not read provenance", "ACME-9", "", "expired", "", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := childrenWaitFixture(t)
			parent := w.Issues["ACME-1"]
			parent.Timeline.Entries = []window.Entry{{
				At: at(t, "10:00"), Tree: parent.Key, Generation: 1,
				Trees: []window.TreeAt{{At: at(t, "12:30"), Tree: row.tree,
					Generation: row.generation, GenerationState: row.state}},
			}}
			parent.Status = append(parent.Status, window.StatusAt{At: at(t, "12:30"), Status: "todo"})
			w.Issues["ACME-2"].Timeline.Entries = entered(t, parent.Key, "11:00")
			root := fixtureIssue(t, "ACME-9", "08:00")
			root.Gates = openedGate(t, "08:00")
			w.Issues[root.Key] = root
			read := window.RankRead{From: at(t, "13:00"), Evidence: "neutral rank after native membership fence",
				Unread: frozenRankReasonNoRoute}
			switch row.rank {
			case "decision", "expired":
				read = frozenRankReadFixture(t, "13:00", "", nil, nil, []string{parent.Key}, []string{parent.Key})
				if row.rank == "expired" {
					read.Decision.HiddenInputs = true
					read.Decision.RequestedAt = at(t, "12:00")
				}
			case "unread":
				read.Unread = "rank read pending"
			}
			w.RankReads = []window.RankRead{
				frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{parent.Key}, []string{parent.Key}),
				frozenRankReadFixture(t, "11:00", "12:00", nil, nil, []string{"ACME-2"}, []string{"ACME-2"}),
				{From: at(t, "12:00"), To: at(t, "13:00"), Evidence: "neutral unread rank across native adoption", Unread: "rank read pending"},
				read,
			}
			got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1})
			if row.context == "" {
				if err != nil {
					t.Fatalf("held rank read irrelevant return provenance: %v", err)
				}
				if want := ran(t, "10:00", []string{"10:00-11:00"}, ""); !reflect.DeepEqual(got.Issues[parent.Key], want) {
					t.Fatalf("held rank promoted a fenced parent: %s", showIssue(got.Issues[parent.Key]))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "rank-decision ACME-1: missing-current-generation-return-provenance") ||
				!strings.Contains(err.Error(), row.context) ||
				!strings.Contains(err.Error(), "admission/owed-start or awaiting_children return") {
				t.Fatalf("native fence did not refuse the specific missing provenance: error=%v parent=%s",
					err, showIssue(got.Issues[parent.Key]))
			}
			if !reflect.DeepEqual(got, Result{}) {
				t.Fatalf("unproved native return produced a numeric result: %+v", got)
			}
		})
	}
	t.Run("qualified current-generation admission and return", func(t *testing.T) {
		t.Parallel()
		w := childrenWaitFixture(t)
		parent := w.Issues["ACME-1"]
		parent.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: parent.Key,
			Generation: 2, Source: "native-next-change"}}
		w.Issues["ACME-2"].Timeline.Entries = entered(t, parent.Key, "11:00")
		w.RankReads = []window.RankRead{
			frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{parent.Key}, []string{parent.Key}),
			frozenRankReadFixture(t, "11:00", "12:00", nil, nil, []string{"ACME-2"}, []string{"ACME-2"}),
			frozenRankReadFixture(t, "12:00", "", nil, []string{parent.Key}, nil, []string{parent.Key}),
		}
		got := runFrozenRankFixture(t, w)
		requireIssues(t, got, map[string]IssueResult{
			parent.Key: ran(t, "10:00", []string{"10:00-11:00", "12:00-15:00"}, "15:00"),
			"ACME-2":   ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		})
	})
}

// fencedParentWindow is the window of the fence-exclusion regressions. ACME-1 plans from
// 10:00, its child ACME-2 stops it at 11:00, and a generation-2 membership fence at fence
// moves ACME-1 into tree, whose root ACME-9 is recorded with an open gate. Unrelated ACME-3
// falls due at 13:00.
func fencedParentWindow(t *testing.T, fence, tree string) window.Window {
	t.Helper()
	w := childrenWaitFixture(t)
	parent := w.Issues["ACME-1"]
	parent.Timeline.Entries = []window.Entry{{
		At: at(t, "10:00"), Tree: parent.Key, Generation: 1,
		Trees: []window.TreeAt{{At: at(t, fence), Tree: tree, Generation: 2}},
	}}
	parent.Status = append(parent.Status, window.StatusAt{At: at(t, fence), Status: "todo"})
	w.Issues["ACME-2"].Timeline.Entries = entered(t, parent.Key, "11:00")
	root := fixtureIssue(t, "ACME-9", "08:00")
	root.Gates = openedGate(t, "08:00")
	w.Issues[root.Key] = root
	w.Issues["ACME-3"] = fixtureIssue(t, "ACME-3", "13:00", work(t, phase.Planning, "13:00", "14:00"))
	return w
}

// fencedParentReads starts ACME-1 and then ACME-2, holds rank unread from unreadFrom to
// 13:00, and ends with the active reads given.
func fencedParentReads(t *testing.T, unreadFrom string, active ...window.RankRead) []window.RankRead {
	t.Helper()
	return append([]window.RankRead{
		frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{"ACME-1"}, []string{"ACME-1"}),
		frozenRankReadFixture(t, "11:00", unreadFrom, nil, nil, []string{"ACME-2"}, []string{"ACME-2"}),
		{From: at(t, unreadFrom), To: at(t, "13:00"), Evidence: "neutral unread rank across native adoption", Unread: "rank read pending"},
	}, active...)
}

// A fenced parent needs its expired return provenance only where native D would keep it
// in the line. Facts that stand after the fence exclude it first: its new tree stopped,
// lingering or queued, or open children holding a member of another tree.
func TestCandidateRecordedPolicyRankExcludesFencedParentBeforeProvenance(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, exclusion, rank string }{
		{"stopped tree under a retained decision", "stopped", "decision"},
		{"stopped tree under no-route", "stopped", "no-route"},
		{"lingering root under a retained decision", "lingering", "decision"},
		{"open children of a member under a retained decision", "children", "decision"},
		{"queued tree under a retained decision", "queued", "decision"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := fencedParentWindow(t, "12:30", "ACME-9")
			root := w.Issues["ACME-9"]
			child := ran(t, "11:00", []string{"11:00-12:00"}, "12:00")
			active := frozenRankReadFixture(t, "13:00", "", nil, nil, []string{"ACME-3"}, []string{"ACME-3"})
			reads := []window.RankRead{active}
			switch row.exclusion {
			case "stopped":
				root.Timeline.Leaves = []window.Leave{{At: at(t, "12:45"), Status: "backlog"}}
				root.Status = append(root.Status, window.StatusAt{At: at(t, "12:45"), Status: "backlog"})
			case "lingering":
				root.Timeline.Lingers = []window.Linger{{At: at(t, "12:45"), Until: at(t, "12:45").Add(72 * time.Hour)}}
			case "children":
				// The child stays open at 13:00. Rank is unread again before it
				// closes, when the parent's missing provenance would be read.
				w.Issues["ACME-2"].Timeline.Segments[0].End = at(t, "13:30")
				w.Issues["ACME-2"].Timeline.Leaves[0].At = at(t, "13:30")
				child = ran(t, "11:00", []string{"11:00-13:30"}, "13:30")
				active = frozenRankReadFixture(t, "13:00", "13:15", []string{"ACME-2"}, nil, []string{"ACME-3"}, []string{"ACME-3"})
				reads = []window.RankRead{active, {From: at(t, "13:15"), Evidence: "neutral unread rank after promotion", Unread: "rank read pending"}}
			case "queued":
				// ACME-9 arrives from ACME-8 at 12:15 and stays a link-blocked
				// queued root, so its tree never opens in the window.
				root = fixtureIssue(t, "ACME-9", "08:00", work(t, phase.Planning, "14:00", "15:00"))
				root.Timeline.Leaves = nil
				root.Timeline.Entries = []window.Entry{{At: at(t, "08:00"), Tree: "ACME-8", Generation: 1,
					Trees: []window.TreeAt{{At: at(t, "12:15"), Tree: root.Key, Generation: 2}}}}
				putNativeHandover(t, root, "12:15", "ACME-8", "")
				root.BlockedBy = []window.BlockLink{{Blocker: "ACME-7", From: at(t, "08:00")}}
				former := fixtureIssue(t, "ACME-8", "08:00")
				former.Gates = openedGate(t, "08:00")
				w.Issues[root.Key], w.Issues[former.Key] = root, former
				w.Issues["ACME-7"] = fixtureIssue(t, "ACME-7", "08:00")
				reads = []window.RankRead{frozenRankReadFixture(t, "13:00", "", nil, nil,
					[]string{"ACME-3", root.Key}, []string{"ACME-3"})}
			}
			if row.rank == "no-route" {
				reads = []window.RankRead{{From: at(t, "13:00"), Evidence: "neutral rank after native membership fence",
					Unread: frozenRankReasonNoRoute}}
			}
			w.RankReads = fencedParentReads(t, "12:00", reads...)
			got := runFrozenRankFixture(t, w)
			if want := ran(t, "13:00", []string{"13:00-14:00"}, "14:00"); !reflect.DeepEqual(got.Issues["ACME-3"], want) {
				t.Fatalf("unrelated work ran as %s; want %s", showIssue(got.Issues["ACME-3"]), showIssue(want))
			}
			if !reflect.DeepEqual(got.Issues["ACME-2"], child) {
				t.Fatalf("child ran as %s; want %s", showIssue(got.Issues["ACME-2"]), showIssue(child))
			}
			// Native D gives the excluded parent no slot. Its later work after the
			// adoption is not modelled, so only its slot history is asserted.
			if want := ran(t, "", []string{"10:00-11:00"}, "").Slots; !reflect.DeepEqual(got.Issues["ACME-1"].Slots, want) {
				t.Fatalf("excluded fenced parent took a slot: %s", showIssue(got.Issues["ACME-1"]))
			}
		})
	}
}

// The fence also expires the simulated phase, so an old slotless phase excludes nothing,
// and open children do not exclude a re-admitted own root. Each such fenced parent stays
// unresolved, and an active rank read refuses rather than omitting it or holding promotion.
func TestCandidateRecordedPolicyRankFenceRefusesExpiredPhaseEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, kind, current string }{
		{"expired slotless phase and a decision that omits the parent", "slotless-omits", "generation 2 tree ACME-9"},
		{"expired slotless phase and a decision that names the parent", "slotless-names", "generation 2 tree ACME-9"},
		{"own-tree root with open children", "own-root", "generation 2 tree ACME-1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fence, tree, unreadFrom := "12:30", "ACME-9", "12:00"
			var holders []string
			starting := []string{"ACME-3"}
			switch row.kind {
			case "slotless-omits", "slotless-names":
				// Unbound acceptance kept no slot before the fence. The fence comes
				// while the child is open, so the parent cannot resume before it.
				fence, unreadFrom = "11:30", "11:30"
				if row.kind == "slotless-names" {
					starting = []string{"ACME-1", "ACME-3"}
				}
			case "own-root":
				tree, holders = "ACME-1", []string{"ACME-2"}
			}
			w := fencedParentWindow(t, fence, tree)
			switch row.kind {
			case "slotless-omits", "slotless-names":
				w.Issues["ACME-1"].Timeline.Segments = []window.WorkSegment{
					work(t, phase.Planning, "10:00", "10:30"), work(t, phase.Accepting, "10:30", "14:00"),
				}
			case "own-root":
				w.Issues["ACME-2"].Timeline.Segments[0].End = at(t, "13:30")
				w.Issues["ACME-2"].Timeline.Leaves[0].At = at(t, "13:30")
			}
			w.RankReads = fencedParentReads(t, unreadFrom,
				frozenRankReadFixture(t, "13:00", "", holders, nil, starting, starting))
			got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1})
			const refusal = "rank-decision ACME-1: missing-current-generation-return-provenance"
			if err == nil || !strings.Contains(err.Error(), refusal) || !strings.Contains(err.Error(), "current native "+row.current) {
				t.Fatalf("Run error = %v; want %s naming current native %s", err, refusal, row.current)
			}
			if !reflect.DeepEqual(got, Result{}) {
				t.Fatalf("an unresolved fenced parent produced a numeric result: %+v", got)
			}
		})
	}
}

func TestCandidateRecordedPolicyRankRefusesTiedChildrenReturns(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"retained decision", "no-route fallback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var issues []*window.Issue
			for _, pair := range [][2]string{{"ACME-1", "ACME-2"}, {"ACME-3", "ACME-4"}} {
				parent := fixtureIssue(t, pair[0], "10:00", work(t, phase.Planning, "10:00", "14:00"))
				parent.Gates = openedGate(t, "10:00")
				child := fixtureIssue(t, pair[1], "11:00", work(t, phase.Planning, "11:00", "12:00"))
				child.Parents = []window.ParentLink{{Parent: parent.Key, From: at(t, "11:00")}}
				issues = append(issues, parent, child)
			}
			w := fixtureWindow(t, 2, issues...)
			w.To = at(t, "12:30")
			readOrder := frozenRankReadFixture(t, "12:01", "", nil,
				[]string{"ACME-1", "ACME-3"}, nil, []string{"ACME-1", "ACME-3"})
			if mode == "no-route fallback" {
				readOrder.Decision, readOrder.Unread = nil, frozenRankReasonNoRoute
			}
			// Hold promotion across both child completions so the next rank
			// read must compare both owed starts created at the same instant.
			w.RankReads = []window.RankRead{
				frozenRankReadFixture(t, "08:00", "11:00", nil, nil, []string{"ACME-1", "ACME-3"}, []string{"ACME-1", "ACME-3"}),
				frozenRankReadFixture(t, "11:00", "12:00", nil, nil, []string{"ACME-2", "ACME-4"}, []string{"ACME-2", "ACME-4"}),
				{From: at(t, "12:00"), To: at(t, "12:01"), Evidence: "neutral unread state across both returns", Unread: "rank read pending"},
				readOrder,
			}
			got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1})
			if err == nil || !strings.Contains(err.Error(), "unknown-returned-tie-order") ||
				!strings.Contains(err.Error(), "ACME-1") || !strings.Contains(err.Error(), "ACME-3") ||
				!strings.Contains(err.Error(), at(t, "12:00").Format(time.RFC3339Nano)) {
				t.Fatalf("missing owed-row order did not refuse with both return keys and time: %v", err)
			}
			if !reflect.DeepEqual(got, Result{}) {
				t.Fatalf("unread owed-row order returned a numeric result: %+v", got)
			}
		})
	}
}

func TestCandidateRecordedPolicyReturnedEntryTieOrder(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"native zero-ID order", "wrong key order", "no-route fallback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			owed := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Accepting, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
			released := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Implementing, "10:00", "14:00"))
			released.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "11:00"), To: at(t, "11:30")}}
			fresh := fixtureIssue(t, "ACME-4", "11:00", work(t, phase.Planning, "11:00", "12:00"))
			rank(t, fresh, "P1", "a")
			w := fixtureWindow(t, 1, owed, fixtureIssue(t, "ACME-2", "09:00"), released, fresh)
			w.To = at(t, "12:30")
			returned := []string{"ACME-3", "ACME-1"}
			if mode == "wrong key order" {
				returned = []string{"ACME-1", "ACME-3"}
			}
			w.RankReads = []window.RankRead{
				{From: w.From, To: at(t, "11:00"), Evidence: "neutral first-phase starts",
					Decision: &window.RankDecision{Project: "ACME", Setting: frozenRankSettingPriorityFirst,
						Bands:   []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-1", "ACME-3"}}},
						Waiting: []string{"ACME-1", "ACME-3"}, ReadAt: at(t, "10:00"), RequestedAt: at(t, "10:00")}},
				{From: at(t, "11:00"), Evidence: "neutral post-release line with equal return times",
					Decision: &window.RankDecision{Project: "ACME", Setting: frozenRankSettingPriorityFirst,
						Bands: []window.RankBand{
							{Band: "P1", Starting: []string{"ACME-4"}},
							{Band: frozenBandNone, Returned: []string{"ACME-3", "ACME-1"}},
						},
						Returned: returned, Waiting: []string{"ACME-1", "ACME-4"},
						ReadAt: at(t, "11:00"), RequestedAt: at(t, "11:00")}},
			}
			if mode == "no-route fallback" {
				w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute}}
			}
			got := runFixture(t, w, Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "rank", Seed: 1})
			if mode == "wrong key order" {
				if !got.Issues["ACME-4"].FirstStart.IsZero() {
					t.Fatalf("decision in key order promoted unrelated starting work: %+v", got.Issues["ACME-4"])
				}
			} else if !got.Issues["ACME-4"].FirstStart.Equal(at(t, "11:00")) {
				t.Fatalf("valid returned order held unrelated starting work: %+v", got.Issues["ACME-4"])
			}
			slots := got.Issues["ACME-3"].Slots
			if len(slots) == 0 || !slots[0].Given.Equal(at(t, "11:00")) {
				t.Fatalf("rank ordering held the link release: %+v", slots)
			}
			if mode == "no-route fallback" &&
				(len(slots) != 2 || !slots[1].Taken.Equal(at(t, "12:00")) || len(got.Issues["ACME-1"].Slots) != 0) {
				t.Fatalf("fallback did not keep zero-ID return ahead of tied owed start: released=%+v owed=%+v",
					slots, got.Issues["ACME-1"].Slots)
			}
		})
	}
	t.Run("root first phase at gate opening also has zero ID", func(t *testing.T) {
		t.Parallel()
		owed := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Accepting, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
		root := fixtureIssue(t, "ACME-3", "10:00",
			work(t, phase.Admitted, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
		root.Gates = gateEvents(t, "10:15", "11:00")
		w := fixtureWindow(t, 1, owed, root)
		w.To = at(t, "12:30")
		w.RankReads = []window.RankRead{
			{From: w.From, To: at(t, "11:00"), Evidence: "neutral initial design and acceptance",
				Decision: &window.RankDecision{Project: "ACME", Setting: frozenRankSettingPriorityFirst,
					Bands:   []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-1", "ACME-3"}}},
					Waiting: []string{"ACME-1", "ACME-3"}, ReadAt: at(t, "10:00"), RequestedAt: at(t, "10:00")}},
			{From: at(t, "11:00"), Evidence: "neutral gate-opening return beside owed start",
				Decision: &window.RankDecision{Project: "ACME", Setting: frozenRankSettingPriorityFirst,
					Bands:    []window.RankBand{{Band: frozenBandNone, Returned: []string{"ACME-3", "ACME-1"}}},
					Holders:  []window.RankHolder{{Issue: "ACME-3"}},
					Returned: []string{"ACME-3", "ACME-1"}, Waiting: []string{"ACME-1"},
					ReadAt: at(t, "11:00"), RequestedAt: at(t, "11:00")}},
		}
		got := runFixture(t, w, Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "rank", Seed: 1})
		if !got.Issues["ACME-3"].Done.Equal(at(t, "12:00")) || len(got.Issues["ACME-1"].Slots) != 0 {
			t.Fatalf("gate-opening root was mistaken for a tied owed start: root=%+v owed=%+v",
				got.Issues["ACME-3"], got.Issues["ACME-1"])
		}
	})
}

func TestCandidateRecordedPolicyUnknownReturnedTieOrder(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"decision", "no-route fallback", "unread state does not read order"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			a := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Accepting, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
			b := fixtureIssue(t, "ACME-3", "10:00",
				work(t, phase.Accepting, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
			fresh := fixtureIssue(t, "ACME-4", "11:00", work(t, phase.Planning, "11:00", "12:00"))
			w := fixtureWindow(t, 1, a, b, fresh)
			w.To = at(t, "12:30")
			w.RankReads = []window.RankRead{
				{From: w.From, To: at(t, "11:00"), Evidence: "neutral initial acceptance starts",
					Decision: &window.RankDecision{Project: "ACME", Setting: frozenRankSettingPriorityFirst,
						Bands:   []window.RankBand{{Band: frozenBandNone, Starting: []string{"ACME-1", "ACME-3"}}},
						Waiting: []string{"ACME-1", "ACME-3"}, ReadAt: at(t, "10:00"), RequestedAt: at(t, "10:00")}},
				{From: at(t, "11:00"), Evidence: "native rank temporarily unread", Unread: "rank read pending"},
			}
			if mode != "unread state does not read order" {
				w.RankReads[1].To = at(t, "11:01")
				next := window.RankRead{From: at(t, "11:01"), Evidence: "neutral rank read over tied owed starts"}
				if mode == "no-route fallback" {
					next.Unread = frozenRankReasonNoRoute
				} else {
					next.Decision = &window.RankDecision{Project: "ACME", Setting: frozenRankSettingPriorityFirst,
						Bands:    []window.RankBand{{Band: frozenBandNone, Returned: []string{"ACME-1", "ACME-3"}, Starting: []string{"ACME-4"}}},
						Returned: []string{"ACME-1", "ACME-3"}, Waiting: []string{"ACME-1", "ACME-3", "ACME-4"},
						ReadAt: at(t, "11:01"), RequestedAt: at(t, "11:01")}
				}
				w.RankReads = append(w.RankReads, next)
			}
			got, err := Run(w, Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "rank", Seed: 1})
			if mode == "unread state does not read order" {
				if err != nil || !got.Issues["ACME-4"].FirstStart.IsZero() {
					t.Fatalf("unread rank asked an irrelevant tie order or promoted work: result=%+v error=%v", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "unknown-returned-tie-order") ||
				!strings.Contains(err.Error(), "ACME-1") || !strings.Contains(err.Error(), "ACME-3") ||
				!strings.Contains(err.Error(), at(t, "11:00").Format(time.RFC3339Nano)) {
				t.Fatalf("missing native row-ID order was guessed or treated as stale: %v", err)
			}
		})
	}
	t.Run("known zero-ID tie orders by key and unknown first-phase category refuses only when tied", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []string{"two zero IDs tie by key", "unknown first-phase tied refuses", "unknown first-phase alone succeeds"} {
			t.Run(mode, func(t *testing.T) {
				t.Parallel()
				root := fixtureIssue(t, "ACME-3", "10:00",
					work(t, phase.Admitted, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
				root.Gates = gateEvents(t, "10:15", "11:00")
				if mode != "two zero IDs tie by key" {
					// The gate must open so the first worker phase reaches Waiting. Moving
					// its retained opening away from Due leaves the ID category unknown.
					root.Gates = gateEvents(t, "10:15", "10:45")
				}
				released := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "14:00"))
				released.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "11:00"), To: at(t, "11:30")}}
				issues := []*window.Issue{root}
				if mode != "unknown first-phase alone succeeds" {
					issues = append(issues, fixtureIssue(t, "ACME-2", "09:00"), released)
				}
				w := fixtureWindow(t, 2, issues...)
				w.To = at(t, "12:30")
				w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral no-route state", Unread: frozenRankReasonNoRoute}}
				got, err := Run(w, Options{Admission: "legion-v26.134.1+cap=2", Merge: "recorded", Priority: "rank", Seed: 1})
				if mode == "unknown first-phase tied refuses" {
					if err == nil || !strings.Contains(err.Error(), "unknown-returned-tie-order") ||
						!strings.Contains(err.Error(), "ACME-1") || !strings.Contains(err.Error(), "ACME-3") {
						t.Fatalf("unknown first-phase category in a tie was not refused: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if !got.Issues["ACME-3"].Done.Equal(at(t, "12:00")) {
					t.Fatalf("ACME-3 done = %s; want 12:00", got.Issues["ACME-3"].Done)
				}
			})
		}
	})
}

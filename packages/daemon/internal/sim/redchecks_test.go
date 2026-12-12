package sim

import (
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The read built from an ambiguous endpoint is no observed conflict. A clean original git
// verdict makes its send-back ordinary rework even when the rule moves the base: neither the
// cause nor the work disappears. A real original conflict, an observed answer and an unanswered
// original question keep R2's existing treatment.
func TestAnAmbiguousBuiltEndpointKeepsItsProvenCleanRework(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		moved    bool
		logged   bool
		verdicts []window.HeadVerdict
		decided  string
		done     string
		loop     LoopRounds
	}{
		{
			name: "clean at the unchanged base", verdicts: []window.HeadVerdict{verdict(1, false)},
			decided: "11:30:00 #10 base c1 clean git-with-the-base", done: "12:30:00",
			loop: LoopRounds{Rounds: 1, Hours: 0.5},
		},
		{
			name: "clean at original and moved bases", moved: true,
			verdicts: []window.HeadVerdict{verdict(1, false), verdict(2, false)},
			decided:  "12:30:00 #10 base c2 clean git-with-the-base", done: "13:30:00",
			loop: LoopRounds{Rounds: 1, Hours: 0.5},
		},
		{
			name: "a real original conflict is removed at a clean moved base", moved: true,
			verdicts: []window.HeadVerdict{verdict(1, true), verdict(2, false)},
			decided:  "12:30:00 #10 base c2 clean git-with-the-base", done: "12:30:00",
		},
		{
			name: "an observed conflict is authoritative at its unchanged base", logged: true,
			verdicts: []window.HeadVerdict{verdict(1, false)},
			decided:  "11:30:00 #10 base c1 conflict kept-as-recorded", done: "12:30:00",
			loop: LoopRounds{Rounds: 1, Hours: 0.5},
		},
		{
			name: "an ambiguous non-built conflict still drops at a clean moved base", logged: true, moved: true,
			verdicts: []window.HeadVerdict{verdict(1, false), verdict(2, false)},
			decided:  "12:30:00 #10 base c2 clean git-with-the-base", done: "12:30:00",
		},
		{
			name:     "an unanswered original question is not proof of clean",
			verdicts: []window.HeadVerdict{verdict(2, false)},
			decided:  "11:30:00 #10 base c1 conflict kept-as-recorded", done: "12:30:00",
			loop: LoopRounds{Rounds: 1, Hours: 0.5},
		},
		{
			name: "an unanswered original question keeps the moved-base fallback", moved: true,
			verdicts: []window.HeadVerdict{verdict(2, false)},
			decided:  "12:30:00 #10 base c2 clean git-with-the-base", done: "12:30:00",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			iss, first := mergeLoop(t, string(raw.TriggerChecksRed), raw.CauseRedChecksOrConflict)
			// Move mergeLoop's four half-hours to an endpoint at 11:30, after c1 landed,
			// and remove its queue obligations so this contrast measures the work alone.
			iss.Timeline.Segments = []window.WorkSegment{
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, phase.Merging, "11:00", "11:30"),
				work(t, phase.Implementing, "11:30", "12:00"),
				work(t, phase.Merging, "12:00", "12:30"),
			}
			iss.Timeline.Leaves = []window.Leave{{At: at(t, "12:30"), Status: "done"}}
			iss.Timeline.Moves[0].At = at(t, "11:30")
			question := builtRead(t, "11:30", "c1", true)
			if row.logged {
				question = stateRead(t, "11:30", firstPull, "h1", "c1", true)
			}
			iss.Timeline.MergeStateReads = []window.MergeStateRead{question}
			first.Heads = []window.PRHead{readHead(t, "h1", row.verdicts...)}
			first.QueueStays = nil
			issues := []*window.Issue{iss}
			if row.moved {
				issues = append(issues, ahead(t, "11:00", false))
			}
			w := withPulls(conflictWindow(t, 1, issues...), first)
			got := runFixture(t, w, Options{
				Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireDecisions(t, got, []string{row.decided})
			requireDone(t, got, iss.Key, row.done)
			requireLoop(t, got, raw.CauseRedChecksOrConflict, row.loop)
			requireLoop(t, got, raw.CauseConflict, LoopRounds{})
			logged, built := 0, 1
			if row.logged {
				logged, built = 1, 0
			}
			if got.Conflicts.ReadsLogged != logged || got.Conflicts.ReadsBuilt != built {
				t.Errorf("read counts = logged %d, built %d; want %d and %d",
					got.Conflicts.ReadsLogged, got.Conflicts.ReadsBuilt, logged, built)
			}
			if !reflect.DeepEqual(iss.Timeline.MergeStateReads, []window.MergeStateRead{question}) {
				t.Errorf("the original question changed: %+v", iss.Timeline.MergeStateReads)
			}
		})
	}
}

// The endpoint label and donor selection use the same original git evidence. A separate
// historical merge-forward conflict inside that stretch survives the clean endpoint.
func TestACleanAmbiguousEndpointKeepsOnlyItsHistoricalConflictEvidence(t *testing.T) {
	t.Parallel()
	var issues []*window.Issue
	var pulls []window.PullRequest
	for place, key := range []string{"ACME-1", "ACME-2"} {
		iss := fixtureIssue(t, key, "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Merging, "11:00", "11:30"),
			work(t, phase.Implementing, "11:30", "12:00"),
			work(t, phase.Merging, "12:00", "12:30"))
		iss.Repo = conflictRepo
		iss.Timeline.Moves = []window.PhaseMove{
			{At: at(t, "11:00"), From: "implementing", To: "merging", Trigger: "implementation_ready"},
			sentBack(t, "11:30", phase.Merging, string(raw.TriggerChecksRed), raw.CauseRedChecksOrConflict),
			{At: at(t, "12:00"), From: "implementing", To: "merging", Trigger: "implementation_ready"},
			{At: at(t, "12:30"), From: "merging", To: "done", Trigger: "pull_request_merged"},
		}
		number := firstPull + place*10
		question := builtRead(t, "11:30", "c1", true)
		question.PullRequest = number
		iss.Timeline.MergeStateReads = []window.MergeStateRead{question}
		if place == 1 {
			iss.Timeline.MergeForwards = []window.MergeForwardRound{{
				Start: at(t, "11:10"), End: at(t, "11:20"), Phase: "merging",
			}}
		}
		issues = append(issues, iss)
		pulls = append(pulls, pull(number, key, []window.PRHead{
			readHead(t, "h1", verdict(1, false), verdict(2, false)),
		}))
	}
	w := withPulls(conflictWindow(t, 2, issues...), pulls...)
	want := []ConflictStretch{
		{Phase: phase.Merging, Merges: 1, Shares: true},
		{Phase: phase.Merging, Merges: 1, Shares: true},
		{Phase: phase.Merging, Merges: 1, Shares: true, Conflict: true},
		{Phase: phase.Merging, Merges: 1, Shares: true},
	}
	stretches := WindowStretches(w)
	if !reflect.DeepEqual(stretches, want) {
		t.Errorf("stretches = %+v; want %+v", stretches, want)
	}
	if model := FitConflicts(stretches); model.Stretches != 4 || model.Conflicts != 1 {
		t.Errorf("fit = %d stretches, %d conflicts; want 4 and 1", model.Stretches, model.Conflicts)
	}
	if loops := WindowLoops(w); len(loops) != 0 {
		t.Errorf("conflict donors = %+v; want none: both endpoints are ordinary rework", loops)
	}
}

// Removing an earlier explicit conflict transfers the later no-worker visit's send-back onto
// the surviving piece. Its proven-clean ambiguous move must keep both its ordinary identity
// and its original read question, even when its offset matches the earlier visit's offset.
func TestADelayedCleanAmbiguousSendBackSurvivesAnEarlierConflictRemoval(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Testing, "10:00", "11:30"),
		work(t, phase.Implementing, "12:00", "12:30"),
		work(t, phase.Reviewing, "12:30", "13:00"),
		work(t, phase.Implementing, "14:00", "14:30"),
		work(t, phase.Accepting, "14:30", "15:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Moves = []window.PhaseMove{
		{At: at(t, "11:30"), From: "testing", To: "reviewing", Trigger: "tester_passed"},
		sentBack(t, "11:30:01", phase.Reviewing, "conflict", "conflict"),
		{At: at(t, "13:00"), From: "reviewing", To: "accepting", Trigger: "review_approved"},
		sentBack(t, "13:00:01", phase.Accepting, string(raw.TriggerChecksRed), raw.CauseRedChecksOrConflict),
	}
	first := stateRead(t, "11:30:01", firstPull, "h1", "c0", true)
	second := builtRead(t, "13:00:01", "c2", true)
	second.HeadSHA = "h2"
	reads(iss, first, second)
	w := withPulls(recordedBy(conflictWindow(t, 2, iss), recordedRule),
		pull(firstPull, iss.Key, []window.PRHead{
			readHead(t, "h1", verdict(1, false)),
			readHead(t, "h2", verdict(1, false), verdict(2, false)),
		}))
	got := runFixture(t, w, Options{
		Admission: recordedRule, Merge: "recorded", Priority: "rank", Seed: 1,
	})
	requireDecisions(t, got, []string{
		"11:30:01 #10 base c1 clean git-with-the-base",
		"11:30:02 #10 base c1 clean git-with-the-base",
	})
	requireDone(t, got, iss.Key, "15:00:00")
	requireLoop(t, got, raw.CauseConflict, LoopRounds{})
	loop := got.Scorecard.Loops[raw.CauseRedChecksOrConflict]
	wantHours := (3*time.Hour - 2*time.Second).Hours()
	if loop.Rounds != 1 || math.Abs(loop.Hours-wantHours) > 1e-12 {
		t.Errorf("ordinary ambiguous loop = %+v; want one round of %g hours", loop, wantHours)
	}
	if got.Conflicts.ReadsLogged != 1 || got.Conflicts.ReadsBuilt != 1 {
		t.Errorf("read counts = logged %d, built %d; want 1 each",
			got.Conflicts.ReadsLogged, got.Conflicts.ReadsBuilt)
	}
	if !reflect.DeepEqual(iss.Timeline.MergeStateReads, []window.MergeStateRead{first, second}) {
		t.Errorf("the original read identities changed: %+v", iss.Timeline.MergeStateReads)
	}
	if decisions := got.Conflicts.Decisions; len(decisions) == 2 {
		if decisions[1].Head != second.HeadSHA || decisions[1].Phase != phase.Accepting ||
			!decisions[1].Recorded.Equal(second.At) {
			t.Errorf("later decision = %+v; want its original head, accepting phase and recorded moment", decisions[1])
		}
	}
}

// Ordinary send-backs retain their identity after a draw even when their reporting cause is
// shared with legacy conflict paths. A clean model answer must not remove that drawn round,
// while a genuine conflict still adds its rework under the same reporting cause.
func TestADrawnAmbiguousCauseRemainsAnOrdinarySendBack(t *testing.T) {
	t.Parallel()
	t.Run("an ordinary draw survives a clean answer", func(t *testing.T) {
		t.Parallel()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "10:30"),
			work(t, phase.Merging, "10:30", "11:00"))
		iss.Repo = conflictRepo
		reads(iss, stateRead(t, "11:00", firstPull, "h1", "c0", false))
		model := neverConflicts
		got := runFixture(t, conflictWindow(t, 2, iss), Options{
			Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			Lengths: &oneAmbiguousSendBack{}, Conflicts: &model,
		})
		requireDecisions(t, got, []string{"11:00:00 #10 base c0 clean the-model (never-ran)"})
		requireDone(t, got, iss.Key, "12:00:00")
		requireLoop(t, got, raw.CauseRedChecksOrConflict, LoopRounds{Rounds: 1, Hours: 0.5})
		requireLoop(t, got, raw.CauseConflict, LoopRounds{})
	})
	t.Run("a real legacy conflict adds its loop", func(t *testing.T) {
		t.Parallel()
		iss := fixtureIssue(t, "ACME-1", "10:00",
			work(t, phase.Implementing, "10:00", "11:00"),
			work(t, phase.Merging, "11:00", "12:00"))
		iss.Repo = conflictRepo
		reads(iss,
			stateRead(t, "11:10", firstPull, "h1", "c0", false),
			stateRead(t, "11:20", firstPull, "h1", "c1", false))
		w := withPulls(recordedBy(conflictWindow(t, 2, iss, loopDonor(t)), "legion-v19.57.3"),
			pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1", verdict(1, true))}))
		got := runFixture(t, w, Options{
			Admission: "legion-v19.57.3", Merge: "recorded", Priority: "test-arrival", Seed: 1,
		})
		// The first read adds the loop. The second read belongs to the work it replaced
		// and is stale, not a reason to erase the genuine conflict's rework.
		requireDecisions(t, got, []string{"11:10:00 #10 base c1 conflict git-with-the-base"})
		requireDone(t, got, iss.Key, "12:10:00")
		requireLoop(t, got, raw.CauseRedChecksOrConflict, LoopRounds{Rounds: 1, Hours: 0.75})
	})
}

// oneAmbiguousSendBack gives the first merging segment one ordinary send-back, and every
// other length and outcome the existing drawn-length fixture gives.
type oneAmbiguousSendBack struct {
	drawnLengths
	sent bool
}

func (l *oneAmbiguousSendBack) SendBack(in phase.Phase, _ *rand.Rand) (string, phase.Phase) {
	if in == phase.Merging && !l.sent {
		l.sent = true
		return raw.CauseRedChecksOrConflict, phase.Implementing
	}
	return "", ""
}

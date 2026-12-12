package sim

import (
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This is the gated-root probe: the architect runs 09-10, the person wait 10-11,
// and planning 11-12. Neither housekeeping piece is the first worker start.
func gatedPersonWindow(t *testing.T) window.Window {
	t.Helper()
	w := gateRowFixture(t, []string{"spec"}, "09:00")
	root := w.Issues["ACME-1"]
	root.Gates[0].Open = false
	root.Gates = append(root.Gates, window.GateEvent{
		At: at(t, "11:00"), Kind: "opened", Artifact: "art-1", Version: 1, Open: true,
	})
	root.Timeline.Segments = []window.WorkSegment{
		work(t, phase.Admitted, "09:00", "10:00"),
		work(t, phase.AwaitingPerson, "10:00", "11:00"),
		work(t, phase.Planning, "11:00", "12:00"),
	}
	root.Timeline.Leaves = []window.Leave{{At: at(t, "12:00"), Status: "done"}}
	root.Timeline.Waits = []window.Wait{{Kind: window.WaitPerson, Start: at(t, "10:00"), End: at(t, "11:00"), Ask: "q1"}}
	root.Asks = []window.Ask{{ID: "q1", Kind: "question", Opened: at(t, "10:00"), Answered: at(t, "11:00")}}
	w.TickInterval = 0
	return w
}

func TestAGatedRootRunsItsPersonWaitBeforeItsFirstWorkerPhase(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"main", "legion-v20.42.5"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			w := gatedPersonWindow(t)
			delete(w.Issues, "ACME-2")
			got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
			slots := []string{"09:00-12:00"}
			if admission == "main" {
				slots = []string{"09:00-10:00", "11:00-12:00"}
			}
			requireIssues(t, got, map[string]IssueResult{"ACME-1": ran(t, "09:00", slots, "12:00")})
		})
	}
}

func TestAClosedTreeGateStillHoldsAMembersFirstWorkerStart(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"main", "legion-v20.42.5"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, gatedPersonWindow(t), Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
			slots := []string{"09:00-12:00"}
			if admission == "main" {
				slots = []string{"09:00-10:00", "11:00-12:00"}
			}
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "09:00", slots, "12:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			})
		})
	}
}

func TestStandingAsksDoNotHoldWorkerReworkOrInventPersonWaits(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "never answered", "closed unanswered"} {
		for _, boundary := range []string{"worker rework", "member", "unslotted root", "open-gate root"} {
			t.Run(state+"/"+boundary, func(t *testing.T) {
				t.Parallel()
				one := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:00"))
				w := fixtureWindow(t, 2, one)
				opened, start, done := "08:30", "09:00", "10:00"
				switch boundary {
				case "worker rework":
					one.Timeline.Segments = []window.WorkSegment{
						work(t, phase.Planning, "09:00", "10:00"),
						work(t, phase.Reviewing, "10:00", "11:00"),
						work(t, phase.Implementing, "11:00", "12:00"),
						work(t, phase.Reviewing, "12:00", "13:00"),
					}
					one.Timeline.Moves = []window.PhaseMove{{At: at(t, "11:00"), From: "reviewing", To: "implementing", Trigger: "review_rejected", Cause: "review_changes"}}
					one.Timeline.Leaves = []window.Leave{{At: at(t, "13:00"), Status: "done"}}
					opened, done = "10:30", "13:00"
				case "member":
					root := fixtureIssue(t, "ACME-9", "08:00")
					root.Timeline.Entries, root.Gates = entered(t, root.Key, "08:00"), openedGate(t, "08:00")
					one.Timeline.Entries = entered(t, root.Key, "09:00")
					w.Issues[root.Key] = root
				case "unslotted root":
					holder := fixtureIssue(t, "ACME-0", "09:00", work(t, phase.Planning, "09:00", "11:00"))
					holder.Rank = []window.RankAt{{At: at(t, "09:00"), Rank: "a"}}
					one.Rank = []window.RankAt{{At: at(t, "09:00"), Rank: "b"}}
					one.Timeline.Segments = []window.WorkSegment{work(t, phase.Admitted, "09:00", "10:00"), work(t, phase.Planning, "10:00", "11:00")}
					one.Timeline.Leaves = []window.Leave{{At: at(t, "11:00"), Status: "done"}}
					one.Timeline.Entries, one.Gates = entered(t, one.Key, "09:00"), openedGate(t, "09:00")
					w = fixtureWindow(t, 1, holder, one)
					start, done = "11:00", "13:00"
				case "open-gate root":
					one.Timeline.Entries, one.Gates = entered(t, one.Key, "09:00"), openedGate(t, "09:00")
				}
				ask := window.Ask{ID: "q1", Kind: "question", Opened: at(t, opened), State: "open"}
				if state == "open" {
					ask.Answered = at(t, "19:00")
				} else if state == "closed unanswered" {
					ask.State = "resolved"
				}
				one.Asks = []window.Ask{ask}
				w.TickInterval = 0
				opts := Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1}
				got := runFixture(t, w, opts).Issues[one.Key]
				want := ran(t, start, []string{start + "-" + done}, done)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s; want %s", showIssue(got), showIssue(want))
				}
				for _, stint := range runTimeline(t, w, opts).Issues[one.Key].States {
					if stint.Blocked {
						t.Errorf("standing ask invented a blocked stint at %s", clock(stint.At))
					}
				}
			})
		}
	}
}

// Only the answer duration varies in the answer rows. A six-hour person Segment is a
// sentinel: a bound wait must never use it, nor the worker turns it contains.
type personClockLengths struct {
	drawnLengths
	answer time.Duration
	lead   time.Duration
	worker time.Duration
	person time.Duration
}

func (m personClockLengths) Segment(p phase.Phase, _ *rand.Rand) Work {
	length := m.worker
	if p == phase.Admitted {
		length = m.lead
	} else if p == phase.AwaitingPerson {
		length = m.person
	}
	return Work{Length: length, Turns: []TurnSpan{{For: Duration(length)}}}
}

func (m personClockLengths) Answer(*rand.Rand) time.Duration { return m.answer }

func personClockWindow(t *testing.T) window.Window {
	t.Helper()
	one := fixtureIssue(t, "ACME-1", "09:00",
		work(t, phase.Admitted, "09:00", "10:00"),
		work(t, phase.AwaitingPerson, "10:00", "11:00"),
		work(t, phase.Planning, "11:00", "12:00"))
	one.Timeline.Entries = entered(t, one.Key, "09:00")
	// The root's recorded planning requires an opened gate in this generation. Keep the
	// gate closed when the recorded person wait starts, then open it by the earliest
	// modeled answer, 10:30, so no independent gate hold changes the asserted timings.
	one.Gates = openedGate(t, "10:30")
	one.Asks = []window.Ask{{ID: "q1", Kind: "question", Opened: at(t, "10:00"), Answered: at(t, "19:00"), State: "answered"}}
	one.Timeline.Waits = []window.Wait{{Kind: window.WaitPerson, Start: at(t, "10:00"), End: at(t, "11:00"), Ask: "q1"}}
	w := fixtureWindow(t, 1, one)
	w.TickInterval = 0
	return w
}

func TestABoundPersonWaitEndsAtItsAbsoluteSampledAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		lead, answer time.Duration
		done         string
	}{
		{"half-hour answer", time.Hour, 30 * time.Minute, "11:30"},
		{"two-hour answer", time.Hour, 2 * time.Hour, "13:00"},
		{"early wait start", 30 * time.Minute, time.Hour, "12:00"},
		{"start after answer", 3 * time.Hour, time.Hour, "13:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opts := Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1,
				Lengths: personClockLengths{answer: row.answer, lead: row.lead, worker: time.Hour, person: 6 * time.Hour}}
			got := runFixture(t, personClockWindow(t), opts)
			requireIssues(t, got, map[string]IssueResult{"ACME-1": ran(t, "09:00", []string{"09:00-" + row.done}, row.done)})
		})
	}
}

func TestReplayKeepsAPersonPiecesRecordedOffsetWhenItsStartMoves(t *testing.T) {
	t.Parallel()
	w := personClockWindow(t)
	one := w.Issues["ACME-1"]
	one.Holds = []window.HoldSpan{{Start: at(t, "09:00"), End: at(t, "11:00")}}
	got := runFixture(t, w, Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1})
	requireIssues(t, got, map[string]IssueResult{"ACME-1": ran(t, "11:00", []string{"11:00-12:00", "13:00-14:00"}, "14:00")})
}

// A second answer draw would be an hour later. Consumer-visible completion and admission
// times below must agree on the first draw, even when both ask representations are present.
type personAnswerSequence struct {
	personClockLengths
	answers int
}

func (m *personAnswerSequence) Answer(*rand.Rand) time.Duration {
	m.answers++
	return time.Duration(m.answers) * time.Hour
}

func TestPersonBindingUsesOnlyRecordedStartsAndUnambiguousIdentity(t *testing.T) {
	t.Parallel()
	for _, identity := range []string{"exact ID", "unique artifact", "future approval", "ambiguous artifact", "missing identity", "missing ask", "wrong artifact"} {
		t.Run(identity, func(t *testing.T) {
			t.Parallel()
			w := personClockWindow(t)
			one := w.Issues["ACME-1"]
			wait := &one.Timeline.Waits[0]
			done := "12:00"
			switch identity {
			case "unique artifact", "future approval", "ambiguous artifact", "wrong artifact":
				wait.Ask, wait.Artifact, wait.Version = "", "art-1", 7
				one.Asks[0].Kind, one.Asks[0].Artifact = "approval", "art-1"
				if identity == "ambiguous artifact" || identity == "future approval" {
					opened := "09:45"
					if identity == "future approval" {
						opened = "10:01"
					}
					one.Asks = append(one.Asks, window.Ask{ID: "q2", Kind: "approval", Artifact: "art-1", Opened: at(t, opened)})
				}
				if identity == "wrong artifact" {
					wait.Artifact = "art-2"
				}
			case "missing identity":
				wait.Ask = ""
			case "missing ask":
				wait.Ask = "absent"
			}
			if identity == "ambiguous artifact" || identity == "missing identity" || identity == "missing ask" || identity == "wrong artifact" {
				done = "17:00"
			}
			opts := Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1,
				Lengths: personClockLengths{answer: time.Hour, lead: time.Hour, worker: time.Hour, person: 6 * time.Hour}}
			before := runFixture(t, w, opts)
			requireIssues(t, before, map[string]IssueResult{"ACME-1": ran(t, "09:00", []string{"09:00-" + done}, done)})
			// Destroy the held-out endpoints, including the test that piece.spans would make.
			for at := range one.Timeline.Segments {
				one.Timeline.Segments[at].End = one.Timeline.Segments[at].Start
			}
			one.Timeline.Waits[0].End = at(t, "19:30")
			for at := range one.Asks {
				one.Asks[at].Answered, one.Asks[at].State = time.Time{}, "resolved"
			}
			after := runFixture(t, w, opts)
			if !reflect.DeepEqual(before.Issues, after.Issues) || !reflect.DeepEqual(before.Scorecard, after.Scorecard) {
				t.Errorf("held-out endpoints or answer/state changed the forecast: before %+v; after %+v", before, after)
			}
		})
	}
}

// A generated person piece deliberately has the original wait's start, 10:00, as its
// recorded anchor. It is still rework, not that original wait, and must take six hours.
type personReworkLengths struct {
	personClockLengths
	sent bool
}

func (m *personReworkLengths) SendBack(p phase.Phase, _ *rand.Rand) (string, phase.Phase) {
	if p == phase.Planning && !m.sent {
		m.sent = true
		return "send_back", phase.AwaitingPerson
	}
	return "", ""
}

func TestGeneratedPersonReworkDoesNotBindToAnOriginalAsk(t *testing.T) {
	t.Parallel()
	w := personClockWindow(t)
	one := w.Issues["ACME-1"]
	one.Timeline.Segments = []window.WorkSegment{
		work(t, phase.Planning, "09:00", "10:00"),
		work(t, phase.AwaitingPerson, "10:00", "11:00"),
		work(t, phase.Implementing, "11:00", "12:00"),
	}
	got := runFixture(t, w, Options{Admission: "main", Merge: "recorded", Priority: "rank", Seed: 1,
		Lengths: &personReworkLengths{personClockLengths: personClockLengths{answer: time.Hour, worker: 30 * time.Minute, person: 6 * time.Hour}}})
	requireIssues(t, got, map[string]IssueResult{"ACME-1": ran(t, "09:00", []string{"09:00-16:30"}, "16:30")})
}

func TestPersonPiecesHaveNoWorkerTurnsOrInFlightSlowdown(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"worker", "recorded person", "modeled unbound person", "modeled bound person"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := inFlightWindow(t, "14:00")
			one := w.Issues["ACME-0"]
			opts := Options{Admission: "main+cap=50", Merge: "recorded", Priority: "rank", Seed: 1, Slowdown: 1.6}
			done := "12:12"
			if kind != "worker" {
				one.Timeline.Segments[0].Phase = string(phase.AwaitingPerson)
				done = "11:00"
			}
			if kind == "modeled unbound person" || kind == "modeled bound person" {
				opts.Lengths = personClockLengths{answer: 2 * time.Hour, worker: 2 * time.Hour, person: 2 * time.Hour}
			}
			if kind == "modeled bound person" {
				one.Asks = []window.Ask{{ID: "q1", Opened: at(t, "09:00"), Answered: at(t, "19:00")}}
				one.Timeline.Waits = []window.Wait{{Kind: window.WaitPerson, Start: at(t, "09:00"), Ask: "q1"}}
			}
			got := runFixture(t, w, opts)
			if !got.Issues[one.Key].Done.Equal(at(t, done)) {
				t.Errorf("done at %s; want %s", clock(got.Issues[one.Key].Done), done)
			}
			if kind != "worker" {
				for _, stint := range runTimeline(t, w, opts).Issues[one.Key].States {
					if stint.InTurn {
						t.Errorf("external person wait has a worker turn at %s", clock(stint.At))
					}
				}
			}
		})
	}
}

func TestApprovalsCloseRunsAnAdmissionPassAtTheSharedAnswerMoment(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"issue and signal", "issue only", "signal only"} {
		for _, answer := range []string{"modeled recorded answer", "modeled unanswered", "modeled closed unanswered", "replay"} {
			t.Run(source+"/"+answer, func(t *testing.T) {
				t.Parallel()
				one := fixtureIssue(t, "ACME-1", "09:00", work(t, phase.Planning, "09:00", "10:00"))
				w := fixtureWindow(t, 1, one)
				w.TickInterval, w.DefaultAssignee = 0, "person-1"
				w.Signals.Recorded = recordedSpans(t, signals.Approvals)
				ask := window.Ask{ID: "q1", Kind: "question", AskedOf: "person-1", Opened: at(t, "08:30"), Answered: at(t, "12:00"), State: "answered"}
				if answer == "modeled unanswered" || answer == "modeled closed unanswered" {
					ask.Answered, ask.State = time.Time{}, "open"
					if answer == "modeled closed unanswered" {
						ask.State = "resolved"
					}
				}
				if source != "signal only" {
					one.Asks = []window.Ask{ask}
				}
				if source != "issue only" {
					w.Signals.Asks = []window.SignalAsk{{Issue: one.Key, ID: ask.ID, Kind: ask.Kind, AskedOf: ask.AskedOf,
						Opened: ask.Opened, Answered: ask.Answered, State: ask.State}}
				}
				opts := Options{Admission: "main+signals=ceiling+limit.approvals=1", Merge: "recorded", Priority: "rank", Seed: 1}
				start, done := "12:00", "13:00"
				if answer != "replay" {
					opts.Lengths = personClockLengths{answer: 90 * time.Minute, worker: 30 * time.Minute, person: 6 * time.Hour}
					start, done = "10:00", "10:30"
				}
				got := runFixture(t, w, opts)
				requireIssues(t, got, map[string]IssueResult{one.Key: ran(t, start, []string{start + "-" + done}, done)})
				if answer != "replay" {
					for _, distribution := range got.Distributions {
						if distribution.Name == string(DrawnAnswer) && distribution.Draws != 1 {
							t.Errorf("one ask produced %d answer draws; want 1", distribution.Draws)
						}
					}
				}
			})
		}
	}
}

func TestAPersonPieceAndApprovalsReleaseUseTheSameAnswer(t *testing.T) {
	t.Parallel()
	w := personClockWindow(t)
	one := w.Issues["ACME-1"]
	one.Priority = []window.PriorityAt{{At: at(t, "09:00"), Priority: "P0"}}
	one.Asks[0].Opened = at(t, "09:30")
	ordinary := fixtureIssue(t, "ACME-2", "09:45", work(t, phase.Planning, "09:45", "10:45"))
	w.Issues[ordinary.Key] = ordinary
	w.DefaultAssignee = "person-1"
	w.Signals.Recorded = recordedSpans(t, signals.Approvals)
	w.Signals.Asks = []window.SignalAsk{{Issue: one.Key, ID: "q1", Opened: at(t, "09:30"), Answered: at(t, "19:00")}}
	got := runFixture(t, w, Options{Admission: "main+cap=2+signals=ceiling+limit.approvals=1", Merge: "recorded", Priority: "rank", Seed: 1,
		Lengths: &personAnswerSequence{personClockLengths: personClockLengths{lead: 30 * time.Minute, worker: 30 * time.Minute, person: 6 * time.Hour}}})
	requireIssues(t, got, map[string]IssueResult{
		one.Key:      ran(t, "09:00", []string{"09:00-09:30", "10:30-11:00"}, "11:00"),
		ordinary.Key: ran(t, "10:30", []string{"10:30-11:00"}, "11:00"),
	})
}

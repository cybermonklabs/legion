package sim

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A run that takes its work from the models takes each segment's turns from them with its
// length (R5), so the slot-hours it holds with a worker in a turn are the drawn turns' and
// neither the whole of each segment nor the record's own turns. ACME-1's record holds an hour
// of implementing and an hour of testing with a worker in a turn throughout; the models give
// every segment an hour with one turn of a quarter of an hour from half an hour in. The run
// runs the two drawn segments back to back from 10:00 and holds its slot for both, two hours,
// with a worker in a turn from 10:30 to 10:45 and from 11:30 to 11:45: half an hour.
func TestARunThatDrawsItsWorkTakesTheTurnsOfTheDrawnSegments(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Testing, "11:00", "12:00"))
	iss.Timeline.Turns = turns(t, "implementer", "10:00", "11:00", "tester", "11:00", "12:00")
	got := runFixture(t, fixtureWindow(t, 1, iss), Options{
		Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival",
		Seed: 1, Lengths: quarterTurns{},
	})
	if done := clock(got.Issues["ACME-1"].Done); done != "12:00:00" {
		t.Errorf("ACME-1 was done at %s, want 12:00:00, after two drawn hours of work", done)
	}
	if hours := got.Scorecard.SlotHoursInTurn; hours != 0.5 {
		t.Errorf("the run held a slot with a worker in a turn for %v hours, want 0.5, the drawn turns'", hours)
	}
	if hours := got.Scorecard.SlotHoursNoTurn; hours != 1.5 {
		t.Errorf("the run held a slot with no worker in a turn for %v hours, want 1.5", hours)
	}
}

// quarterTurns is models that give every work segment an hour, with a worker in a turn for a
// quarter of an hour from half an hour in, and every other length and outcome as drawnLengths
// gives it.
type quarterTurns struct{ drawnLengths }

func (quarterTurns) Segment(phase.Phase, *rand.Rand) Work {
	return Work{Length: time.Hour, Turns: []TurnSpan{{At: Duration(30 * time.Minute), For: Duration(15 * time.Minute)}}}
}

// unknownEndTurn is a recorded turn whose end the record cannot show (window.Turn.EndUnknown):
// the reader leaves one so where a production check closed under a build whose check role it
// cannot read. It is read from JSON, so the test compiles against a window type without the field.
func unknownEndTurn(t *testing.T, role, start string) window.Turn {
	t.Helper()
	var turn window.Turn
	text := fmt.Sprintf(`{"role":%q,"generation":1,"start":%q,"endedBy":"open","endUnknown":true}`, role, at(t, start).Format(time.RFC3339))
	if err := json.Unmarshal([]byte(text), &turn); err != nil {
		t.Fatal(err)
	}
	return turn
}

// unknownEndWindow holds ACME-1, whose record shows an hour of implementing from 10:00 and a
// tester turn from 10:30 with no end the record shows.
func unknownEndWindow(t *testing.T) window.Window {
	t.Helper()
	iss := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00"))
	iss.Timeline.Turns = append(turns(t, "implementer", "10:00", "10:20"), unknownEndTurn(t, "tester", "10:30"))
	return fixtureWindow(t, 1, iss)
}

// A run that takes its work from the record needs the turns of the implementing piece, which the
// turn with no end may reach, so it refuses and names that turn, rather than running the turn to
// the window's end. A run over the same window that draws its work from the models reads no
// recorded turn and runs as it would without that turn.
func TestARunRefusesOnlyWhereItNeedsATurnWithAnUnknownEnd(t *testing.T) {
	t.Parallel()
	opts := Options{Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1}
	t.Run("the record's turns", func(t *testing.T) {
		t.Parallel()
		_, err := Run(unknownEndWindow(t), opts)
		if err == nil || !strings.Contains(err.Error(), "incomplete input turn-end ACME-1") ||
			!strings.Contains(err.Error(), "tester turn from 2001-03-05T10:30:00Z") {
			t.Fatalf("Run: %v; want a refusal naming ACME-1's tester turn from 10:30", err)
		}
	})
	t.Run("the models' turns", func(t *testing.T) {
		t.Parallel()
		drawn := opts
		drawn.Lengths = quarterTurns{}
		got := runFixture(t, unknownEndWindow(t), drawn)
		if done := clock(got.Issues["ACME-1"].Done); done != "11:00:00" {
			t.Errorf("ACME-1 was done at %s, want 11:00:00, after one drawn hour of work", done)
		}
		if hours := got.Scorecard.SlotHoursInTurn; hours != 0.25 {
			t.Errorf("the run held a slot with a worker in a turn for %v hours, want 0.25, the drawn turn's", hours)
		}
	})
}

// The record's own measures that read whether a worker is in a turn are withheld from the
// turn's start while the issue is in flight, with the turn named, and the rest stand.
func TestTheRecordWithholdsTheTurnMeasuresAnUnknownTurnEndReaches(t *testing.T) {
	t.Parallel()
	card := Score(unknownEndWindow(t))
	if !slices.ContainsFunc(card.Incomplete, func(gap ProjectionGap) bool {
		return gap.Input.Kind == "turn-end" && gap.Input.Subject == "ACME-1" && strings.Contains(gap.Input.Detail, "tester turn from 2001-03-05T10:30:00Z") &&
			gap.From.Equal(at(t, "10:30")) && gap.To.Equal(at(t, "11:00")) && slices.Contains(gap.Measures, "slotHours")
	}) {
		t.Fatalf("incomplete = %+v; want the turn measures withheld from 10:30 to 11:00", card.Incomplete)
	}
	encoded, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"slotHoursInTurn":null`) || strings.Contains(string(encoded), `"inFlight":null`) {
		t.Fatalf("scorecard = %s; want the slot-hours in a turn withheld and the flight measured", encoded)
	}
}

// Observed activity keeps the record's own turn lengths in history before the workflow, so a turn
// with no end the record shows has none to keep: it is withheld, with its span a gap that names
// it, and the turn the record ended stays.
func TestObservedActivityWithholdsATurnWithAnUnknownEnd(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "10:00")
	iss.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "09:00"), To: at(t, "12:00"), Generation: 1, State: window.WorkflowPreStart}}
	iss.Timeline.Turns = append(turns(t, "implementer", "09:10", "09:20"), unknownEndTurn(t, "tester", "10:30"))
	card := Score(fixtureWindow(t, 1, iss))
	want := []ObservedActivity{{Issue: "ACME-1", Turns: turns(t, "implementer", "09:10", "09:20")}}
	if !reflect.DeepEqual(card.ObservedActivity, want) || !slices.ContainsFunc(card.Incomplete, func(gap ProjectionGap) bool {
		return gap.Input.Kind == "turn-end" && gap.Input.Subject == "ACME-1" && strings.Contains(gap.Input.Detail, "tester turn from 2001-03-05T10:30:00Z") &&
			gap.From.Equal(at(t, "10:30")) && gap.To.Equal(at(t, "12:00")) && slices.Equal(gap.Measures, []string{"observedActivity"})
	}) {
		t.Fatalf("observed = %+v, incomplete = %+v; want only the ended turn kept and the other withheld from 10:30 to 12:00",
			card.ObservedActivity, card.Incomplete)
	}
}

// An issue the run enters in flight at the window's start keeps its pod for what is left of the
// idle period after its last turn ending by then. A turn begun before then with no end the record
// shows may have ended by then or run on, so even a run that draws its work from the models
// refuses there, naming the turn.
func TestARunEnteringAnIssueInFlightRefusesAnEarlierTurnWithAnUnknownEnd(t *testing.T) {
	t.Parallel()
	iss := fixtureIssue(t, "ACME-1", "07:00", work(t, phase.Implementing, "07:00", "09:00"))
	iss.Timeline.Turns = append(turns(t, "implementer", "07:00", "07:20"), unknownEndTurn(t, "tester", "07:30"))
	_, err := Run(fixtureWindow(t, 1, iss), Options{Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival",
		Seed: 1, Lengths: quarterTurns{}})
	if err == nil || !strings.Contains(err.Error(), "incomplete input turn-end ACME-1") ||
		!strings.Contains(err.Error(), "tester turn from 2001-03-05T07:30:00Z") || !strings.Contains(err.Error(), "idle period") {
		t.Fatalf("Run: %v; want a refusal naming ACME-1's tester turn from 07:30 for its pod's idle period", err)
	}
}

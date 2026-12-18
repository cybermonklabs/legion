package sim

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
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

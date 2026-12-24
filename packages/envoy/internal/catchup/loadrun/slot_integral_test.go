//go:build catchupload

package loadrun

import (
	"math"
	"testing"
	"time"
)

func TestSlotIntegralUsesProducerTransitionsDespiteDelayedDelivery(t *testing.T) {
	start := time.Now()
	report := Report{SlotChanges: []SlotChange{
		{Replica: 0, At: start.Add(20 * time.Second), Held: 72, Order: 3},
		{Replica: 0, At: start, Held: 0, Order: 0},
		{Replica: 0, At: start.Add(16 * time.Second), Held: 0, Order: 2},
		{Replica: 0, At: start.Add(time.Second), Held: 36, Order: 1},
	}}
	integral, maximum := report.slotIntegral(start, start.Add(22*time.Second))
	if math.Abs(integral[0]-9.5) > 1e-9 || maximum[0] != 1 {
		t.Fatalf("slot integral = %.9f at maximum %.9f, want 9.5 fraction-seconds at maximum 1", integral[0], maximum[0])
	}
	quiet, peak := report.slotIntegral(start.Add(16*time.Second), start.Add(20*time.Second))
	if quiet[0] != 0 || peak[0] != 0 {
		t.Fatalf("after cutoff and before the next acquisition, integral %.9f and peak %.9f, want zero", quiet[0], peak[0])
	}
}

func TestSlotIntegralClipsAcquisitionsAndCutoffsToTheMeasuredSpan(t *testing.T) {
	start := time.Now()
	report := Report{SlotChanges: []SlotChange{
		{Replica: 0, At: start.Add(-time.Second), Held: 18, Order: 1},
		{Replica: 0, At: start.Add(2 * time.Second), Held: 0, Order: 2},
		{Replica: 0, At: start.Add(4 * time.Second), Held: 72, Order: 3},
	}}
	integral, maximum := report.slotIntegral(start, start.Add(3*time.Second))
	if integral[0] != .5 || maximum[0] != .25 {
		t.Fatalf("clipped integral %.9f and maximum %.9f, want .5 and .25", integral[0], maximum[0])
	}
}

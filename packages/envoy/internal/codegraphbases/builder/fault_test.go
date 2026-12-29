package builder

import (
	"testing"
	"time"
)

func TestActivatesPublicationHoldUntilItsDeadline(t *testing.T) {
	t.Parallel()
	deadline := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	fault, err := parseFault("hold-publish-until:2027-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if !fault.holds(deadline.Add(-time.Nanosecond)) {
		t.Fatal("publication started before the deadline")
	}
	if fault.holds(deadline) {
		t.Fatal("publication was held at the deadline")
	}
}

func TestPublicationDelayTargetsOneRegion(t *testing.T) {
	t.Parallel()
	fault, err := parseFault("hold-publish:example-west:22")
	if err != nil {
		t.Fatal(err)
	}
	if got := fault.delayFor("example-west"); got != 22*time.Second {
		t.Fatalf("west waited %s, want 22s", got)
	}
	if got := fault.delayFor("example-east"); got != 0 {
		t.Fatalf("east waited %s during a west-only hold", got)
	}
}

func TestPublicationDelayRefusesMoreThanThirtyMinutes(t *testing.T) {
	t.Parallel()
	if _, err := parseFault("hold-publish::1801"); err == nil {
		t.Fatal("delay above the allowed bound would spend the Job deadline")
	}
}

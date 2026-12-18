package cistore

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// Two records of one commit past their bounds each refuse a held run, and the one error RecordHeld
// answers beside the heads it wrote names both, so the route's one counted `github ci record
// refused` line names every record that refused (cybermonklabs/legion#10288 acceptance: the
// joined refusal had no test).
func TestRecordHeldNamesEachRecordPastItsBounds(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	seven := head{"acme", "widgets", "7", heldCommit}
	nine := head{"acme", "widgets", "9", heldCommit}
	other := head{"acme", "widgets", "8", heldCommit}
	name := func(i int) string { return fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i) }
	for _, full := range []head{seven, nine} {
		var refused error
		for i := range 200 {
			if refused = recordCheck(s, full.owner, full.repo, full.number, full.sha, name(i), strconv.Itoa(1000+i),
				"https://example-host/runs/"+strconv.Itoa(1000+i), "completed", "success", "2026-12-17T03:00:00Z"); refused != nil {
				break
			}
		}
		if !errors.Is(refused, bus.ErrTooLarge) {
			t.Fatalf("filling #%s's record answered %v, want a check past its bound refused with bus.ErrTooLarge", full.number, refused)
		}
		waitCached(t, s, full.key(), func(st State) bool { return st.Overflowed })
	}
	settledRecord(t, s, other, fake)
	fake.Advance(time.Second)

	big := heldRun(seven.owner, seven.repo, seven.sha)
	big.CheckName, big.CheckRunID = name(900), 4000
	heads, err := s.RecordHeld(t.Context(), big)
	if !errors.Is(err, bus.ErrTooLarge) || len(heads) != 1 || heads[0].Number != other.number {
		t.Fatalf("RecordHeld past two full records answered %+v, %v, want #8 written and the refusals answered as bus.ErrTooLarge", heads, err)
	}
	for _, full := range []head{seven, nine} {
		if !strings.Contains(err.Error(), full.key()) {
			t.Fatalf("RecordHeld's refusal %q does not name %s, which refused the run", err, full.key())
		}
	}
}

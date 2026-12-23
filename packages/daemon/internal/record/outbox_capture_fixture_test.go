package record

import (
	"encoding/json"
	"testing"
)

func outboxCaptureBoundaryProfile(t *testing.T, rows int) string {
	t.Helper()
	counts := outboxExactCounts{
		At: "2026-01-01T00:00:00Z", Outbox: rows, Claims: 1, Issues: 4,
		LiveClaims: 1, Resumes: 1, Pauses: 1, Slots: 2, Deliveries: 1, Releases: 1,
		PlanTasks: 2, PlanSteps: 3, StepStarts: 1,
	}
	profile := outboxProductionProfile{
		Shape: "linux", Query: "SELECT * FROM public.legion_read_counts() ORDER BY relation_name;",
		CountSource: "synthetic capture boundary", EstimateSource: "synthetic capture boundary",
		Infra: counts, Linux: counts,
	}
	encoded, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestOutboxCaptureKeepsTheExactProfileAtItsSeedMinimum(t *testing.T) {
	// Not parallel: selects the profile for both database captures.
	t.Setenv("LEGION_OUTBOX_PRODUCTION_PROFILE", outboxCaptureBoundaryProfile(t, 8))
	capture := captureProjectOutboxStatements(t)
	if capture == nil || capture.grown == nil {
		t.Fatal("the synthetic profile has no complete growth capture")
	}
	for _, tc := range [2]struct {
		capture *outboxPlanCapture
		rows    int
	}{{capture, 8}, {capture.grown, 80}} {
		if tc.capture.instrumentFailed || tc.capture.rows != tc.rows || tc.capture.generatedRows != tc.rows-5 {
			t.Fatalf("synthetic capture rows=%d generated=%d failed=%t, want %d and %d",
				tc.capture.rows, tc.capture.generatedRows, tc.capture.instrumentFailed, tc.rows, tc.rows-5)
		}
		var actual int64 = -1
		for _, relation := range tc.capture.relations {
			if relation.name == "outbox" {
				actual = relation.count
			}
		}
		if actual != int64(tc.rows) {
			t.Fatalf("synthetic outbox has %d rows, want %d", actual, tc.rows)
		}
		found := false
		for _, c := range tc.capture.cases {
			if c.name != "HeldTodoWake" {
				continue
			}
			found = true
			if c.err != nil {
				t.Fatal(c.err)
			}
			if len(c.statements) != 1 || len(c.statements[0].Measured) != 2 {
				t.Fatalf("synthetic held-todo capture has %d statements, want one with both plan forms", len(c.statements))
			}
		}
		if !found {
			t.Fatal("the synthetic capture did not call HeldTodoWake")
		}
		t.Logf("synthetic capture outbox=%d generated=%d growth=%d", actual, tc.capture.generatedRows, tc.capture.growth)
	}
}

func TestOutboxCaptureRefusesSevenRowsWithoutRaisingTheProfileMinimum(t *testing.T) {
	// Not parallel: selects the profile accepted by the shared reader.
	t.Setenv("LEGION_OUTBOX_PRODUCTION_PROFILE", outboxCaptureBoundaryProfile(t, 7))
	profile := readOutboxProductionProfile(t)
	if profile == nil || profile.selected().Outbox != 7 {
		t.Fatal("the shared profile reader did not retain the seven-row profile")
	}
	generated, err := outboxCaptureGeneratedRows(profile, 1, "")
	if err == nil || generated != 0 {
		t.Fatalf("seven-row capture planned %d generated rows with error %v, want a refusal", generated, err)
	}
	t.Logf("synthetic seven-row capture refused before database creation: %v", err)
}

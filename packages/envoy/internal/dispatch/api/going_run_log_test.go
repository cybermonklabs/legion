package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTheBarsOwnReadsAreLoggedAsThePersonTheyAreMadeFor(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	ctx, w := t.Context(), newHeaderCommandWitnessWithOptions(t, testServerOptions{logger: logger})
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	run := w.claimed(t, w.bob, "when does the pelican sail")
	before := len(accessLines(t, logged))
	for _, path := range []string{"/api/v2/issues/FERRY-1", "/api/v2/search-results?q=pelican", "/api/v2/issues/FERRY-999"} {
		if _, err := run.Get(ctx, "Read", path); err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
	}
	lines := accessLines(t, logged)[before:]
	if len(lines) != 3 {
		t.Fatalf("three reads of the bar write %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, line := range lines {
		carries(t, line, "caller_kind=user", "caller="+commandWitnessBob)
		if strings.Contains(line, "pelican") {
			t.Errorf("the access-log line holds a word of the question: %s", line)
		}
	}
	w.server.detached.Wait()
	record := oneSearchRecord(t, w.db, "words = $1", "pelican")
	if got, err := json.Marshal([]any{record.Source, record.CallerKind, record.CallerID}); err != nil || string(got) != `["answerer","user","`+commandWitnessBob+`"]` {
		t.Errorf("the search of the bar is recorded as %s (%v), want the answerer's for bob", got, err)
	}
}

func TestAChangeParkedForReviewLogsOneBarPlanRecord(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{logger: logger, buildCommit: "3482759d"})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Dock timetable")
	id, _ := w.parkProposal(t, "Rename the dock timetable", e4Rename(t, issue, "Published timetable"))
	got := awaitRunRecord(t, logged, id)
	if got["aid"] != "bar-plan" || got["outcome"] != "waiting" || got["build"] != "3482759d" {
		t.Fatalf("the parked run's record is %v, want one bar-plan record, waiting, on build 3482759d", got)
	}
	if records := runRecords(t, logged, "bar-plan"); len(records) != 1 {
		t.Fatalf("the parked run logged %d bar-plan records, want 1: %v", len(records), records)
	}
}

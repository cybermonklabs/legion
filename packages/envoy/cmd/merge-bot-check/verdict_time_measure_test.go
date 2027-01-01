package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type verdictMeasurements struct {
	Decisions, Met, Missed, Unknown, ClockDependent, HiddenCloser int
	OnlySameSecondApp, OtherSameSecond, UnknownAttempts, Pending  int
	Gaps, NearReadLimit, UnmatchedWritten, Timelines              int
	UnknownByReason                                               map[string]int
}

func TestVerdictTimeLabelMeasurements(t *testing.T) {
	read := func(name string, data []byte) {
		t.Helper()
		var record verdictTimeRecord
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		measurement := measureVerdictLabels(record)
		output, err := json.Marshal(measurement)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s\t%s", name, output)
	}
	for _, name := range verdictFixtureNames(t) {
		read(name, verdictFixtureData(t, name))
	}
	if dir := os.Getenv("VERDICT_TIME_RECORDINGS"); dir != "" {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		measured := 0
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			read(entry.Name(), data)
			measured++
		}
		if measured == 0 {
			t.Fatalf("no recordings found in %s", dir)
		}
	}
}

func measureVerdictLabels(record verdictTimeRecord) verdictMeasurements {
	day, err := time.Parse(time.DateOnly, record.Day)
	if err != nil {
		panic(err)
	}
	end, horizon := day.AddDate(0, 0, 1), day.AddDate(0, 0, 2)
	pulls := make(map[int]*dayPull, len(record.PullRequests))
	for i := range record.PullRequests {
		p := &record.PullRequests[i]
		if p.IssueEvents != nil {
			pulls[p.Number] = p
		}
	}
	bounded, unordered := checkerLabelDecisions(record, true), checkerLabelDecisions(record, false)
	out := verdictMeasurements{Decisions: len(bounded), Timelines: len(pulls), UnknownByReason: map[string]int{}}
	for key, answer := range bounded {
		switch answer.verdict {
		case labelMet:
			out.Met++
		case labelMissed:
			out.Missed++
		default:
			out.Unknown++
			out.UnknownByReason[answer.reason]++
		}
		if answer.verdict != labelUnresolved && unordered[key].verdict == labelUnresolved {
			out.ClockDependent++
		}
		if answer.hiddenOnly {
			out.HiddenCloser++
		}
		if answer.row.inPeerGap() {
			out.Gaps++
		}
		if !key.at.Before(horizon.Add(-15*time.Minute)) && key.at.Before(horizon) {
			out.NearReadLimit++
		}
		p := pulls[key.number]
		if p == nil {
			continue
		}
		want := answer.row.Verdict == "held"
		held, app := 0, 0
		second := key.at.Truncate(time.Second)
		for _, event := range p.IssueEvents {
			if !event.CreatedAt.Truncate(time.Second).Equal(second) || event.Event != "labeled" && event.Event != "unlabeled" ||
				event.Label != nil && event.Label.Name != "" && event.Label.Name != heldLabel {
				continue
			}
			held++
			if event.Label != nil && event.Label.Name == heldLabel && event.App != nil && event.App.ID == record.MergeBotAppID && (event.Event == "labeled") == want {
				app++
			}
		}
		if held == 1 && app == 1 {
			out.OnlySameSecondApp++
		}
		if held > 1 {
			out.OtherSameSecond++
		}
	}
	for _, row := range record.Decisions {
		if row.DecidedAt == nil && within(row.EventAt, day, end) {
			out.Pending++
		}
	}
	for _, write := range record.LabelWrites {
		if write.Outcome == "unknown" && within(write.WrittenAt, day, end) {
			out.UnknownAttempts++
		}
	}
	_, unmatched, _ := labelUnmatchedWrites(record.LabelWrites, pulls, day, end, record.MergeBotAppID)
	out.UnmatchedWritten = len(unmatched)
	return out
}

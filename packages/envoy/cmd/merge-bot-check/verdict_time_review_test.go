package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerdictTimeReviewReplays(t *testing.T) {
	dir := filepath.Join("testdata", "verdict-time", "review")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	baseline := readFixture[verdictSourceManifest](t, "verdict-time", "source-manifest")
	checked, cases, precisionLoss := 0, 0, 0
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".patch.json")
		if entry.IsDir() || !ok {
			continue
		}
		t.Run(name, func(t *testing.T) {
			data := verdictFixtureData(t, filepath.Join("review", name))
			var record verdictTimeRecord
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}
			count, loss := compareLabelReference(t, name, record, checkerLabelDecisions(record, true))
			if count == 0 {
				t.Fatal("no verdict decisions in the replay")
			}
			checked, cases, precisionLoss = checked+count, cases+1, precisionLoss+loss
			want := referenceVerdictTimeExit(record, baseline.Events)
			path := filepath.Join(t.TempDir(), "record.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			got := run(t.Context(), []string{"verdict-time", "--from-file", path}, &stdout, &stderr)
			checkResult(t, fixtureCase{name: name, code: want}, got, stdout.String()+stderr.String())
			t.Logf("reference exit %d", want)
		})
	}
	if cases != 14 || checked == 0 || precisionLoss != 0 {
		t.Fatalf("%d review recordings, %d decisions, %d precision losses", cases, checked, precisionLoss)
	}
	t.Logf("%d review recordings, %d decisions", cases, checked)
}

func TestVerdictTimeReadsUnresolvedLabelEvidence(t *testing.T) {
	t.Parallel()
	at := verdictDayAt("12:00")
	gapEnd := at.Add(30 * time.Second)
	earlierEnd := at.Add(10 * time.Second)
	zero := time.Time{}
	free := journalRow{Number: 12, Head: "head-a", EventAt: at.Add(-time.Second), DecidedAt: &at, Verdict: "free"}
	held, gap := free, free
	held.Verdict = "held"
	gap.Verdict, gap.PeerReadUntil = "unread", &gapEnd
	shortGap := gap
	shortGap.PeerReadUntil = &earlierEnd
	invalid := free
	invalid.DecidedAt = &zero
	nextAt := at.Add(10 * time.Second)
	nextHead := held
	nextHead.Head, nextHead.DecidedAt, nextHead.EventAt = "head-b", &nextAt, nextAt.Add(-time.Second)
	pending := journalRow{Number: 12, EventAt: at.Add(-time.Minute), Kind: "unlabeled", Source: "github"}
	midnight := verdictDayAt("23:59")
	tomorrow := midnight.Add(2 * time.Minute)
	lateGap := gap
	lateGap.EventAt, lateGap.DecidedAt, lateGap.PeerReadUntil = midnight, &midnight, &tomorrow
	event := func(id int64, at time.Time, add bool, appID *int64) issueEvent {
		kind := "unlabeled"
		if add {
			kind = "labeled"
		}
		e := issueEvent{ID: id, Event: kind, CreatedAt: at}
		e.Label = &struct {
			Name string `json:"name"`
		}{heldLabel}
		if appID != nil {
			e.App = &struct {
				ID int64 `json:"id"`
			}{*appID}
		}
		return e
	}
	app, unreadableApp := legionAppID, int64(0)
	reversal := []issueEvent{
		event(1, at.Add(-2*time.Minute), true, &app),
		event(2, at.Add(-time.Minute), false, nil),
		event(3, at.Add(-30*time.Second), true, nil),
	}
	for _, tc := range []struct {
		name       string
		rows       []journalRow
		events     []issueEvent
		want       labelVerdict
		noManifest bool
	}{
		{"zero decision time", []journalRow{invalid}, []issueEvent{}, labelUnresolved, false},
		{"unreadable App identity", []journalRow{gap}, []issueEvent{event(1, at.Add(20*time.Second), true, &unreadableApp)}, labelUnresolved, false},
		{"conflicting peer deadlines", []journalRow{shortGap, gap}, []issueEvent{event(1, at.Add(20*time.Second), true, &app)}, labelUnresolved, false},
		{"reordered conflicting peer deadlines", []journalRow{gap, shortGap}, []issueEvent{event(1, at.Add(20*time.Second), true, &app)}, labelUnresolved, false},
		{"later head with unchanged verdict", []journalRow{held, nextHead}, []issueEvent{
			event(1, at.Add(-time.Minute), false, nil), event(2, at.Add(30*time.Second), true, &app),
		}, labelMissed, false},
		{"at the gap deadline", []journalRow{gap}, []issueEvent{event(1, gapEnd.Add(3*time.Second), true, &app)}, labelMet, false},
		{"creation time supplies no starting state", []journalRow{free}, []issueEvent{}, labelUnresolved, false},
		{"complete history after named anchor", []journalRow{held}, reversal[:1], labelMet, false},
		{"missing manifest despite an anchor", []journalRow{held}, reversal[:1], labelUnresolved, true},
		{"pending trigger before a person's reversal", []journalRow{held, pending}, reversal, labelUnresolved, false},
		{"missing trigger before a person's reversal", []journalRow{held}, reversal, labelUnresolved, false},
		{"next-day event does not cover gap", []journalRow{lateGap}, []issueEvent{event(1, tomorrow.Add(time.Hour), true, &app)}, labelUnresolved, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := verdictTimeRecord{Day: at.Format(time.DateOnly), Decisions: tc.rows,
				verdictTimeTarget: verdictTimeTarget{Branch: "main", MergeBotAppID: app},
				PullRequests:      []dayPull{{Number: 12, CreatedAt: at.Add(-time.Hour), IssueEvents: tc.events}}}
			if !tc.noManifest {
				record.SourceManifest = []verdictManifestEvent{{Source: "github", Kind: "main_push", Head: "main", At: at}}
				for _, event := range tc.events {
					if event.CreatedAt.Format(time.DateOnly) == record.Day {
						record.SourceManifest = append(record.SourceManifest, verdictManifestEvent{
							Source: "github", Kind: event.Event, Number: 12, Head: "head-a", At: event.CreatedAt,
						})
					}
				}
			}
			answers := checkerLabelDecisions(record, true)
			key := labelDecisionKey{12, *tc.rows[0].DecidedAt}
			if got, read := answers[key]; !read || got.verdict != tc.want {
				t.Fatalf("read %t, verdict %v reason %q, want %v", read, got.verdict, got.reason, tc.want)
			}
			_, loss := compareLabelReference(t, tc.name, record, answers)
			if loss != 0 {
				t.Fatalf("checker lost %d definite results", loss)
			}
		})
	}
}

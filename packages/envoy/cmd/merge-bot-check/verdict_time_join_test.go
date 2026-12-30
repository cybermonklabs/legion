package main

import (
	"slices"
	"testing"
	"time"
)

// A journal row is an event's decision only from that event on: a row for the same push ID on an
// earlier day, or one decided before the event, is another event's. So is the row of a later push
// of the same commit, such as the next day's: its event came after this one. The event then has no
// journal row, which verdict-time reads as a failure to read its decision time.
func TestVerdictTimeJoinsNoDecisionBeforeItsEvent(t *testing.T) {
	t.Parallel()
	const noRow = "FAIL: no journal row for github push of #12 at h12b (2026-12-07T10:00:00Z), so its decision time cannot be read"
	push := func(row journalRow) bool { return row.Number == 12 && row.Kind == "push" && row.SourceID == "h12b" }
	for _, tc := range []struct {
		name string
		edit func(rows []journalRow) []journalRow
		code int
		line string
	}{
		{"the push id's row is a day earlier", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			rows[i].EventAt = rows[i].EventAt.Add(-24 * time.Hour)
			rows[i].DecidedAt = new(rows[i].DecidedAt.Add(-24 * time.Hour))
			return rows
		}, 1, noRow},
		{"the push id's row is decided a second before the event", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			rows[i].DecidedAt = new(time.Date(2026, 12, 7, 9, 59, 59, 0, time.UTC))
			return rows
		}, 1, noRow},
		{"the push id's row is the next day's push", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			rows[i].EventAt = rows[i].EventAt.Add(24 * time.Hour)
			rows[i].DecidedAt = new(rows[i].DecidedAt.Add(24 * time.Hour))
			return rows
		}, 1, noRow},
		{"the push id's row came three seconds after the event", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			rows[i].EventAt = time.Date(2026, 12, 7, 10, 0, 3, 0, time.UTC)
			rows[i].DecidedAt = new(time.Date(2026, 12, 7, 10, 0, 4, 0, time.UTC))
			return rows
		}, 1, noRow},
		{"the push id's row is the day before's push, decided after this push", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			rows[i].EventAt = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
			rows[i].DecidedAt = new(time.Date(2026, 12, 7, 10, 0, 5, 0, time.UTC))
			return rows
		}, 1, noRow},
		{"the push id's row came three seconds before the event", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			rows[i].EventAt = time.Date(2026, 12, 7, 9, 59, 57, 0, time.UTC)
			rows[i].DecidedAt = new(time.Date(2026, 12, 7, 10, 0, 4, 0, time.UTC))
			return rows
		}, 1, noRow},
		// The control: a row timed within the join slack of the push is its row.
		{"the push id's row came two seconds after the event", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			rows[i].EventAt = time.Date(2026, 12, 7, 10, 0, 2, 0, time.UTC)
			rows[i].DecidedAt = new(time.Date(2026, 12, 7, 10, 0, 4, 0, time.UTC))
			return rows
		}, 0, "PASS: verdict-time"},
		// The control: the next day's row for the same push id stands before the event's own row,
		// and the event joins its own.
		{"the next day's row for the push id stands first", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			later := rows[i]
			later.EventAt = later.EventAt.Add(24 * time.Hour)
			later.DecidedAt = new(later.DecidedAt.Add(24 * time.Hour))
			return slices.Insert(rows, 0, later)
		}, 0, "PASS: verdict-time"},
		// The control: the earlier day's row for the same push id stands before the event's own
		// row, and the event joins its own.
		{"an earlier day's row for the push id stands first", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, push)
			earlier := rows[i]
			earlier.EventAt = earlier.EventAt.Add(-24 * time.Hour)
			earlier.DecidedAt = new(earlier.DecidedAt.Add(-24 * time.Hour))
			return slices.Insert(rows, 0, earlier)
		}, 0, "PASS: verdict-time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := verdictRecordWithManifest(t, "pass")
			if !slices.ContainsFunc(r.Decisions, push) {
				t.Fatal("the fixture holds no journal row for #12's push h12b, so this case judges nothing")
			}
			r.Decisions = tc.edit(r.Decisions)
			code, text := runVerdict(t, "--from-file", verdictRecordFile(t, r))
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}

// Dispatch journals each write of a workflow node, such as a run's start and its end, with the node
// as source ID and its own time of the write (merge_window_workflow_rows stamps clock_timestamp()
// in the write's transaction). So only a row timed within the join slack of the write, before or
// after, is that write's: the row of a later write, whatever day, is not, and neither is the row of
// an earlier write, such as the start's, even when its decision came after this write.
func TestVerdictTimeJoinsNoLaterWriteOfTheSameNode(t *testing.T) {
	t.Parallel()
	const noRow = "FAIL: no journal row for dispatch result of #12 at h12b (2026-12-07T15:30:00.25Z), so its decision time cannot be read"
	start := func(row journalRow) bool {
		return row.Number == 12 && row.Kind == "result" && row.SourceID == "0193b2c4-0000-7000-8000-00000000a012"
	}
	at := func(hour, minute, second, ms int) time.Time {
		return time.Date(2026, 12, 7, hour, minute, second, ms*int(time.Millisecond), time.UTC)
	}
	for _, tc := range []struct {
		name string
		edit func(rows []journalRow) []journalRow
		code int
		line string
	}{
		{"the run's only row is its end on the next day", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, start)
			rows[i].EventAt = at(15, 30, 0, 261).AddDate(0, 0, 1)
			rows[i].DecidedAt = new(at(15, 30, 2, 0).AddDate(0, 0, 1))
			return rows
		}, 1, noRow},
		{"the run's only row is its end thirty minutes later", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, start)
			rows[i].EventAt = at(16, 0, 0, 261)
			rows[i].DecidedAt = new(at(16, 0, 2, 0))
			return rows
		}, 1, noRow},
		{"the node's only row is an earlier write's, decided after this write", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, start)
			rows[i].EventAt = at(10, 30, 0, 0)
			return rows
		}, 1, noRow},
		{"the node's only row came three seconds before the write", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, start)
			rows[i].EventAt = at(15, 29, 57, 250)
			return rows
		}, 1, noRow},
		// The controls: a row timed within the join slack after the write is its row, and the
		// write joins its own row when the row of the node's earlier write, or of its next-day
		// write, stands first.
		{"the run's row came a second and a half after the start", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, start)
			rows[i].EventAt = at(15, 30, 1, 750)
			rows[i].DecidedAt = new(at(15, 30, 3, 0))
			return rows
		}, 0, "PASS: verdict-time"},
		{"an earlier write's row stands first", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, start)
			earlier := rows[i]
			earlier.EventAt = at(10, 30, 0, 0)
			return slices.Insert(rows, 0, earlier)
		}, 0, "PASS: verdict-time"},
		{"the end's row of the next day stands first", func(rows []journalRow) []journalRow {
			i := slices.IndexFunc(rows, start)
			end := rows[i]
			end.EventAt = at(15, 30, 0, 261).AddDate(0, 0, 1)
			end.DecidedAt = new(at(15, 30, 2, 0).AddDate(0, 0, 1))
			return slices.Insert(rows, 0, end)
		}, 0, "PASS: verdict-time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := verdictRecordWithManifest(t, "pass")
			if !slices.ContainsFunc(r.Decisions, start) {
				t.Fatal("the fixture holds no journal row for #12's acceptance run, so this case judges nothing")
			}
			r.Decisions = tc.edit(r.Decisions)
			code, text := runVerdict(t, "--from-file", verdictRecordFile(t, r))
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}

// An ID that names one event, such as a review's, a check run's or a Dispatch event's, joins its
// row whatever the row's time. Dispatch stamps a review's dismissal, and a check run whose CI record
// it could not read, with the time it received the event (writeWindowEvent), which can come well
// after GitHub's time of the event.
func TestVerdictTimeJoinsALateReceiptOfAnEventItsIDNames(t *testing.T) {
	t.Parallel()
	at := func(hour, minute, second int) time.Time {
		return time.Date(2026, 12, 7, hour, minute, second, 0, time.UTC)
	}
	checkRun := func(row journalRow) bool { return row.Number == 12 && row.Kind == "check_run" && row.SourceID == "901" }
	// dismiss adds GitHub's dismissal of review 501 of #12 at 10:50:00, with its manifest entry.
	dismiss := func(r *verdictTimeRecord) {
		i := slices.IndexFunc(r.PullRequests, func(p dayPull) bool { return p.Number == 12 })
		event := issueEvent{ID: 6201, Event: "review_dismissed", CreatedAt: at(10, 50, 0)}
		event.DismissedReview = &struct {
			ReviewID int64 `json:"review_id"`
		}{ReviewID: 501}
		r.PullRequests[i].IssueEvents = append(r.PullRequests[i].IssueEvents, event)
		r.SourceManifest = append(r.SourceManifest, verdictManifestEvent{Source: "github", Kind: "review_dismissed", SourceID: "501", Number: 12, Head: "h12b", At: at(10, 50, 0)})
	}
	dismissalRow := journalRow{Number: 12, Head: "h12b", Kind: "review_dismissed", Source: "github", SourceID: "501", EventAt: at(10, 50, 40), DecidedAt: new(at(10, 50, 42))}
	for _, tc := range []struct {
		name string
		edit func(r *verdictTimeRecord)
		code int
		line string
	}{
		{"a check run's row stamped when Dispatch received it, forty seconds later", func(r *verdictTimeRecord) {
			i := slices.IndexFunc(r.Decisions, checkRun)
			if i < 0 {
				t.Fatal("the fixture holds no journal row for #12's check run 901, so this case judges nothing")
			}
			r.Decisions[i].EventAt, r.Decisions[i].DecidedAt = at(10, 40, 40), new(at(10, 40, 42))
		}, 0, "PASS: verdict-time"},
		{"a review's dismissal received forty seconds later", func(r *verdictTimeRecord) {
			dismiss(r)
			r.Decisions = append(r.Decisions, dismissalRow)
		}, 0, "PASS: verdict-time"},
		// The control: the dismissal with no row has no decision time.
		{"a review's dismissal with no row", dismiss, 1,
			"FAIL: no journal row for github review_dismissed of #12 at h12b (2026-12-07T10:50:00Z), so its decision time cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := verdictRecordWithManifest(t, "pass")
			tc.edit(&r)
			code, text := runVerdict(t, "--from-file", verdictRecordFile(t, r))
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}

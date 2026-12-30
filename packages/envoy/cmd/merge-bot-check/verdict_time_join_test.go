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

package main

import (
	"slices"
	"strings"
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
		// GitHub gives every push an ID, the commit, and Dispatch journals it (the decisions
		// route's contract), so a push row without one is not this push's.
		{"the push's row carries no source ID", func(rows []journalRow) []journalRow {
			rows[slices.IndexFunc(rows, push)].SourceID = ""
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

// A shared source ID's row is the row of the one event of that ID that may have written it, on any
// day: each write of a workflow node, and each push of a commit to a branch, carries its own time,
// and Dispatch journals the events of an ID in the order they came. So does each event GitHub gives
// no ID, such as a conversion to draft, whose row is that of an event of its kind on its pull
// request. So near midnight an event of the day does not take the row of its ID's write, push or
// event just across midnight, which the record holds: the node's writes of the days before and
// after the day, the branch's activity, read from before the day, and the pull request's issue
// events.
func TestVerdictTimeJoinsTheNearestEventOfASharedIDAcrossMidnight(t *testing.T) {
	t.Parallel()
	const node = "0193b2c4-0000-7000-8000-00000000a012"
	at := func(day, hour, minute, second, ms int) time.Time {
		return time.Date(2026, 12, day, hour, minute, second, ms*int(time.Millisecond), time.UTC)
	}
	isNode := func(row journalRow) bool { return row.Number == 12 && row.Kind == "result" && row.SourceID == node }
	// moveWrite moves the day's write of the node, and its manifest entry, to when, at #12's head then.
	moveWrite := func(t *testing.T, r *verdictTimeRecord, when time.Time, head string) {
		change := slices.IndexFunc(r.WorkflowChanges, func(c workflowChange) bool { return c.Node == node })
		entry := slices.IndexFunc(r.SourceManifest, func(e verdictManifestEvent) bool { return e.SourceID == node })
		if change < 0 || entry < 0 {
			t.Fatal("the fixture holds no write of the node with its manifest entry, so this case judges nothing")
		}
		r.WorkflowChanges[change].ChangedAt = when
		r.SourceManifest[entry].At, r.SourceManifest[entry].Head = when, head
	}
	// moveRow moves the node's only row.
	moveRow := func(t *testing.T, r *verdictTimeRecord, event, decided time.Time) {
		i := slices.IndexFunc(r.Decisions, isNode)
		if i < 0 || slices.ContainsFunc(r.Decisions[i+1:], isNode) {
			t.Fatal("the fixture holds no single journal row for #12's acceptance run, so this case judges nothing")
		}
		r.Decisions[i].EventAt, r.Decisions[i].DecidedAt = event, new(decided)
	}
	write := func(when time.Time) workflowChange {
		return workflowChange{Node: node, Kind: "acceptance", Issue: "ACME-12", ChangedAt: when}
	}
	// lateStart puts the run's start at 23:59:59.5 and its end a second later, on the next day; the
	// node's only row is the end's.
	lateStart := func(t *testing.T, r *verdictTimeRecord) {
		moveWrite(t, r, at(7, 23, 59, 59, 500), "h12b")
		moveRow(t, r, at(8, 0, 0, 0, 500), at(8, 0, 0, 9, 0))
		r.AdjacentWorkflowChanges = []workflowChange{write(at(8, 0, 0, 0, 500))}
	}
	// lateStampedStart starts the run at 23:59:59.55 the day before and ends it at 00:00:00.7, at
	// h12a. The start's row is stamped at 00:00:00.65, after midnight and nearer the end than the
	// start; the end's own row, at 00:00:00.82, has no decision yet. Dispatch journals a node's
	// writes in their order, so the earlier row is the start's.
	lateStampedStart := func(t *testing.T, r *verdictTimeRecord) {
		moveWrite(t, r, at(7, 0, 0, 0, 700), "h12a")
		r.AdjacentWorkflowChanges = []workflowChange{write(at(6, 23, 59, 59, 550))}
		i := slices.IndexFunc(r.Decisions, isNode)
		if i < 0 || slices.ContainsFunc(r.Decisions[i+1:], isNode) {
			t.Fatal("the fixture holds no single journal row for #12's acceptance run, so this case judges nothing")
		}
		r.Decisions[i].Head, r.Decisions[i].EventAt, r.Decisions[i].DecidedAt = "h12a", at(7, 0, 0, 0, 820), nil
		r.Decisions = append(r.Decisions, journalRow{Number: 12, Head: "h12a", Kind: "result", Source: "dispatch", SourceID: node,
			EventAt: at(7, 0, 0, 0, 650), DecidedAt: new(at(7, 0, 0, 0, 750))})
	}
	// latePushes force-pushes #12's branch away from h12b and back at the day's end, and again a
	// second later, on the next day. The next day's push of h12b has its row; the day's has none.
	latePushes := func(_ *testing.T, r *verdictTimeRecord) {
		const ref = "refs/heads/work-12"
		r.Activity = append([]repoActivity{
			{ID: 4015, Before: "h12y", After: "h12b", Ref: ref, Timestamp: at(8, 0, 0, 0, 500), ActivityType: "force_push"},
			{ID: 4014, Before: "h12b", After: "h12y", Ref: ref, Timestamp: at(8, 0, 0, 0, 200), ActivityType: "force_push"},
			{ID: 4013, Before: "h12x", After: "h12b", Ref: ref, Timestamp: at(7, 23, 59, 59, 500), ActivityType: "force_push"},
			{ID: 4012, Before: "h12b", After: "h12x", Ref: ref, Timestamp: at(7, 23, 59, 58, 0), ActivityType: "force_push"},
		}, r.Activity...)
		r.SourceManifest = append(r.SourceManifest,
			verdictManifestEvent{Source: "github", Kind: "push", SourceID: "h12x", Number: 12, Head: "h12x", At: at(7, 23, 59, 58, 0)},
			verdictManifestEvent{Source: "github", Kind: "push", SourceID: "h12b", Number: 12, Head: "h12b", At: at(7, 23, 59, 59, 500)})
		r.Decisions = append(r.Decisions,
			journalRow{Number: 12, Head: "h12x", Kind: "push", Source: "github", SourceID: "h12x", EventAt: at(7, 23, 59, 58, 10), DecidedAt: new(at(7, 23, 59, 58, 500))},
			journalRow{Number: 12, Head: "h12b", Kind: "push", Source: "github", SourceID: "h12b", EventAt: at(8, 0, 0, 0, 510), DecidedAt: new(at(8, 0, 0, 2, 0))})
	}
	// forkPushesThenClose force-pushes fork pull request #14's branch away from h14b and back at the
	// day's end, and again on the next day, closing #14 in the second of that last push. That push
	// has its row; the day's push of h14b has none. A push GitHub reports in the second of the close
	// may have come before it, so it is a push of the branch all the same.
	forkPushesThenClose := func(t *testing.T, r *verdictTimeRecord) {
		const fork, ref = "fork/widgets", "refs/heads/feature"
		i := slices.IndexFunc(r.PullRequests, func(p dayPull) bool { return p.Number == 14 && p.HeadRepo == fork && p.HeadRef == "feature" })
		if i < 0 || len(r.HeadActivity[fork]) == 0 {
			t.Fatal("the fixture holds no fork pull request #14 with its fork's activity, so this case judges nothing")
		}
		p := &r.PullRequests[i]
		p.ClosedAt = new(at(8, 0, 0, 1, 0))
		p.IssueEvents = append(p.IssueEvents, issueEvent{ID: 8100, Event: "closed", CreatedAt: at(8, 0, 0, 1, 0)})
		r.HeadActivity[fork] = append([]repoActivity{
			{ID: 5015, Before: "h14y", After: "h14b", Ref: ref, Timestamp: at(8, 0, 0, 1, 0), ActivityType: "force_push"},
			{ID: 5014, Before: "h14b", After: "h14y", Ref: ref, Timestamp: at(8, 0, 0, 0, 0), ActivityType: "force_push"},
			{ID: 5013, Before: "h14x", After: "h14b", Ref: ref, Timestamp: at(7, 23, 59, 59, 0), ActivityType: "force_push"},
			{ID: 5012, Before: "h14b", After: "h14x", Ref: ref, Timestamp: at(7, 23, 59, 58, 0), ActivityType: "force_push"},
		}, r.HeadActivity[fork]...)
		r.SourceManifest = append(r.SourceManifest,
			verdictManifestEvent{Source: "github", Kind: "push", SourceID: "h14x", Number: 14, Head: "h14x", At: at(7, 23, 59, 58, 0)},
			verdictManifestEvent{Source: "github", Kind: "push", SourceID: "h14b", Number: 14, Head: "h14b", At: at(7, 23, 59, 59, 0)})
		r.Decisions = append(r.Decisions,
			journalRow{Number: 14, Head: "h14x", Kind: "push", Source: "github", SourceID: "h14x", EventAt: at(7, 23, 59, 58, 0), DecidedAt: new(at(7, 23, 59, 59, 0))},
			journalRow{Number: 14, Head: "h14b", Kind: "push", Source: "github", SourceID: "h14b", EventAt: at(8, 0, 0, 1, 0), DecidedAt: new(at(8, 0, 0, 31, 0))},
			journalRow{Number: 14, Head: "h14b", Kind: "closed", Source: "github", EventAt: at(8, 0, 0, 1, 0), DecidedAt: new(at(8, 0, 0, 32, 0))})
	}
	// openedInASyncSecond opens #15 at new-a at 23:59:59 the day before, in the second GitHub
	// reports a push of new-b, and pushes new-a back in the day's first second. Only the opening has
	// a row, of new-a. The push in the opening's second may have come after it, so the opening may
	// be of new-a.
	openedInASyncSecond := func(_ *testing.T, r *verdictTimeRecord) {
		const ref = "refs/heads/new-15"
		r.PullRequests = append(r.PullRequests, dayPull{Number: 15, HeadRef: "new-15", Head: "new-a", CreatedAt: at(6, 23, 59, 59, 0),
			IssueEvents: []issueEvent{}, Reviews: []prReview{}, CheckRuns: []verdictCheckRun{}})
		r.Activity = append([]repoActivity{
			{ID: 5112, Before: "new-b", After: "new-a", Ref: ref, Timestamp: at(7, 0, 0, 0, 0), ActivityType: "push"},
			{ID: 5111, Before: "new-a", After: "new-b", Ref: ref, Timestamp: at(6, 23, 59, 59, 0), ActivityType: "push"},
		}, r.Activity...)
		r.SourceManifest = append(r.SourceManifest,
			verdictManifestEvent{Source: "github", Kind: "push", SourceID: "new-a", Number: 15, Head: "new-a", At: at(7, 0, 0, 0, 0)})
		r.Decisions = append(r.Decisions,
			journalRow{Number: 15, Head: "new-a", Kind: "push", Source: "github", SourceID: "new-a", EventAt: at(6, 23, 59, 59, 0), DecidedAt: new(at(7, 0, 0, 29, 0))})
	}
	// pull15 is a pull request #15 of branch work-15, opened two days before the day.
	pull15 := func(head string, events ...issueEvent) dayPull {
		return dayPull{Number: 15, HeadRef: "work-15", Head: head, CreatedAt: at(5, 11, 0, 0, 0),
			IssueEvents: append([]issueEvent{}, events...), Reviews: []prReview{}, CheckRuns: []verdictCheckRun{}}
	}
	// mergedIntoTheBranch merges another pull request into #15's branch at the day's end, putting
	// merge-head on it, and force-pushes the branch away at midnight and back to merge-head a second
	// later. Only the merge has a row of merge-head. GitHub sends a merge into the branch to Dispatch
	// as a push of it.
	mergedIntoTheBranch := func(_ *testing.T, r *verdictTimeRecord) {
		const ref = "refs/heads/work-15"
		r.PullRequests = append(r.PullRequests, pull15("merge-head"))
		r.Activity = append([]repoActivity{
			{ID: 6013, Before: "other-head", After: "merge-head", Ref: ref, Timestamp: at(7, 0, 0, 1, 0), ActivityType: "force_push"},
			{ID: 6012, Before: "merge-head", After: "other-head", Ref: ref, Timestamp: at(7, 0, 0, 0, 0), ActivityType: "force_push"},
			{ID: 6011, Before: "base-head", After: "merge-head", Ref: ref, Timestamp: at(6, 23, 59, 59, 0), ActivityType: "pr_merge"},
		}, r.Activity...)
		r.SourceManifest = append(r.SourceManifest,
			verdictManifestEvent{Source: "github", Kind: "push", SourceID: "other-head", Number: 15, Head: "other-head", At: at(7, 0, 0, 0, 0)},
			verdictManifestEvent{Source: "github", Kind: "push", SourceID: "merge-head", Number: 15, Head: "merge-head", At: at(7, 0, 0, 1, 0)})
		r.Decisions = append(r.Decisions,
			journalRow{Number: 15, Head: "merge-head", Kind: "push", Source: "github", SourceID: "merge-head", EventAt: at(6, 23, 59, 59, 0), DecidedAt: new(at(7, 0, 0, 27, 0))},
			journalRow{Number: 15, Head: "other-head", Kind: "push", Source: "github", SourceID: "other-head", EventAt: at(7, 0, 0, 0, 0), DecidedAt: new(at(7, 0, 0, 2, 0))})
	}
	// mergedInTheDay merges another pull request into #15's branch in the day, at 10:00, with no row.
	mergedInTheDay := func(_ *testing.T, r *verdictTimeRecord) {
		r.PullRequests = append(r.PullRequests, pull15("merged-head"))
		r.Activity = append([]repoActivity{
			{ID: 6021, Before: "base-head", After: "merged-head", Ref: "refs/heads/work-15", Timestamp: at(7, 10, 0, 0, 0), ActivityType: "pr_merge"},
		}, r.Activity...)
		r.SourceManifest = append(r.SourceManifest,
			verdictManifestEvent{Source: "github", Kind: "push", SourceID: "merged-head", Number: 15, Head: "merged-head", At: at(7, 10, 0, 0, 0)})
	}
	// draftAgain converts #15 to a draft at the day's end, marks it ready at midnight and converts it
	// again a second later, at one head. Only the first conversion has a row. GitHub gives a
	// conversion no ID, so its row is the row of the nearest conversion of that head.
	draftAgain := func(_ *testing.T, r *verdictTimeRecord) {
		r.PullRequests = append(r.PullRequests, pull15("draft-head",
			issueEvent{ID: 7001, Event: "convert_to_draft", CreatedAt: at(6, 23, 59, 59, 0)},
			issueEvent{ID: 7002, Event: "ready_for_review", CreatedAt: at(7, 0, 0, 0, 0)},
			issueEvent{ID: 7003, Event: "convert_to_draft", CreatedAt: at(7, 0, 0, 1, 0)}))
		r.SourceManifest = append(r.SourceManifest,
			verdictManifestEvent{Source: "github", Kind: "ready_for_review", Number: 15, Head: "draft-head", At: at(7, 0, 0, 0, 0)},
			verdictManifestEvent{Source: "github", Kind: "convert_to_draft", Number: 15, Head: "draft-head", At: at(7, 0, 0, 1, 0)})
		r.Decisions = append(r.Decisions,
			journalRow{Number: 15, Head: "draft-head", Kind: "convert_to_draft", Source: "github", EventAt: at(6, 23, 59, 59, 0), DecidedAt: new(at(7, 0, 0, 27, 0))},
			journalRow{Number: 15, Head: "draft-head", Kind: "ready_for_review", Source: "github", EventAt: at(7, 0, 0, 0, 0), DecidedAt: new(at(7, 0, 0, 2, 0))})
	}
	// labelBesideAMerge labels #15 at the day's end and again at midnight, in the second another
	// pull request merges into #15's branch. Only the second label has a row, of the head before
	// the merge: GitHub gives a label and a merge only to the second, so the label may have come
	// first.
	labelBesideAMerge := func(_ *testing.T, r *verdictTimeRecord) {
		r.PullRequests = append(r.PullRequests, pull15("merged-head",
			issueEvent{ID: 7101, Event: "labeled", CreatedAt: at(7, 23, 59, 59, 0)},
			issueEvent{ID: 7102, Event: "labeled", CreatedAt: at(8, 0, 0, 0, 0)}))
		r.Activity = append([]repoActivity{
			{ID: 6031, Before: "label-head", After: "merged-head", Ref: "refs/heads/work-15", Timestamp: at(8, 0, 0, 0, 0), ActivityType: "pr_merge"},
		}, r.Activity...)
		r.SourceManifest = append(r.SourceManifest,
			verdictManifestEvent{Source: "github", Kind: "labeled", Number: 15, Head: "label-head", At: at(7, 23, 59, 59, 0)})
		r.Decisions = append(r.Decisions,
			journalRow{Number: 15, Head: "label-head", Kind: "labeled", Source: "github", EventAt: at(8, 0, 0, 0, 0), DecidedAt: new(at(8, 0, 0, 33, 0))})
	}
	// labelNearAMerge merges another pull request into #15's branch at 10:00:00 and labels #15 at
	// 10:00:<second>. The label's row names the head before the merge, as Dispatch saw it.
	labelNearAMerge := func(second int) func(*testing.T, *verdictTimeRecord) {
		return func(_ *testing.T, r *verdictTimeRecord) {
			r.PullRequests = append(r.PullRequests, pull15("merged-head",
				issueEvent{ID: 7201, Event: "labeled", CreatedAt: at(7, 10, 0, second, 0)}))
			r.Activity = append([]repoActivity{
				{ID: 6041, Before: "label-head", After: "merged-head", Ref: "refs/heads/work-15", Timestamp: at(7, 10, 0, 0, 0), ActivityType: "pr_merge"},
			}, r.Activity...)
			r.SourceManifest = append(r.SourceManifest,
				verdictManifestEvent{Source: "github", Kind: "push", SourceID: "merged-head", Number: 15, Head: "merged-head", At: at(7, 10, 0, 0, 0)},
				verdictManifestEvent{Source: "github", Kind: "labeled", Number: 15, Head: "merged-head", At: at(7, 10, 0, second, 0)})
			r.Decisions = append(r.Decisions,
				journalRow{Number: 15, Head: "merged-head", Kind: "push", Source: "github", SourceID: "merged-head", EventAt: at(7, 10, 0, 0, 0), DecidedAt: new(at(7, 10, 0, 2, 0))},
				journalRow{Number: 15, Head: "label-head", Kind: "labeled", Source: "github", EventAt: at(7, 10, 0, second, 0), DecidedAt: new(at(7, 10, 0, 3, 0))})
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *verdictTimeRecord)
		code int
		line string
	}{
		{"the run's start at the day's end, whose node's only row is its end's a second later", lateStart, 1,
			"FAIL: no journal row for dispatch result of #12 at h12b (2026-12-07T23:59:59.5Z), so its decision time cannot be read"},
		{"the run's end at the day's start, whose node's only row is its start's a second before", func(t *testing.T, r *verdictTimeRecord) {
			moveWrite(t, r, at(7, 0, 0, 0, 500), "h12a")
			moveRow(t, r, at(6, 23, 59, 59, 500), at(7, 0, 0, 5, 0))
			r.AdjacentWorkflowChanges = []workflowChange{write(at(6, 23, 59, 59, 500))}
		}, 1, "FAIL: no journal row for dispatch result of #12 at h12a (2026-12-07T00:00:00.5Z), so its decision time cannot be read"},
		{"the record holds no workflow writes of the days beside the day", func(_ *testing.T, r *verdictTimeRecord) {
			r.AdjacentWorkflowChanges = nil
		}, 1, "FAIL: workflow changes of the day before and the day after unread"},
		{"a push at the day's end, whose only row is the next day's push of its commit a second later", latePushes, 1,
			"FAIL: no journal row for github push of #12 at h12b (2026-12-07T23:59:59.5Z), so its decision time cannot be read"},
		{"a fork push at the day's end, whose only row is its commit's push in the second the pull request closed", forkPushesThenClose, 1,
			"FAIL: no journal row for github push of #14 at h14b (2026-12-07T23:59:59Z), so its decision time cannot be read"},
		{"a push in the day's first second, whose only row is the opening's, which shares its second with a push", openedInASyncSecond, 1,
			"FAIL: no journal row for github push of #15 at new-a (2026-12-07T00:00:00Z), so its decision time cannot be read"},
		{"a push in the day's first seconds, whose only row is a merge's into the branch a second before midnight", mergedIntoTheBranch, 1,
			"FAIL: no journal row for github push of #15 at merge-head (2026-12-07T00:00:01Z), so its decision time cannot be read"},
		{"a merge into a pull request's branch in the day, with no row", mergedInTheDay, 1,
			"FAIL: no journal row for github push of #15 at merged-head (2026-12-07T10:00:00Z), so its decision time cannot be read"},
		{"a second conversion to draft, whose only row is the first conversion's two seconds before", draftAgain, 1,
			"FAIL: no journal row for github convert_to_draft of #15 at draft-head (2026-12-07T00:00:01Z), so its decision time cannot be read"},
		{"a label at the day's end, whose only row is the next label's, in the second of a merge into the branch", labelBesideAMerge, 1,
			"FAIL: no journal row for github labeled of #15 at label-head (2026-12-07T23:59:59Z), so its decision time cannot be read"},
		// A label in the second of a merge into the branch may have come before the merge, so its
		// row may name the head before it.
		{"a label in the second of a merge into the branch, whose row names the head before the merge", labelNearAMerge(0), 0, "PASS: verdict-time"},
		{"a run's end after midnight, whose start's row, stamped after midnight, lies nearer it than its own undecided row", lateStampedStart, 1,
			"FAIL: no decision for dispatch result of #12 at h12a (2026-12-07T00:00:00.7Z), so its decision time cannot be read"},
		// The controls: each event joins its own row when it has one, and with no write of the
		// node beside the day, the row a second after the day's write is that write's.
		{"the run's start at the day's end with its own row", func(t *testing.T, r *verdictTimeRecord) {
			lateStart(t, r)
			r.Decisions = append(r.Decisions, journalRow{Number: 12, Head: "h12b", Kind: "result", Source: "dispatch", SourceID: node,
				EventAt: at(7, 23, 59, 59, 511), DecidedAt: new(at(7, 23, 59, 59, 900))})
		}, 0, "PASS: verdict-time"},
		{"the run's start at the day's end, its row a second later, and no write of the node beside the day", func(t *testing.T, r *verdictTimeRecord) {
			lateStart(t, r)
			r.AdjacentWorkflowChanges = []workflowChange{}
		}, 0, "PASS: verdict-time"},
		{"a push at the day's end with its own row", func(t *testing.T, r *verdictTimeRecord) {
			latePushes(t, r)
			r.Decisions = append(r.Decisions, journalRow{Number: 12, Head: "h12b", Kind: "push", Source: "github", SourceID: "h12b",
				EventAt: at(7, 23, 59, 59, 510), DecidedAt: new(at(7, 23, 59, 59, 900))})
		}, 0, "PASS: verdict-time"},
		{"a fork push at the day's end with its own row, before the close", func(t *testing.T, r *verdictTimeRecord) {
			forkPushesThenClose(t, r)
			r.Decisions = append(r.Decisions, journalRow{Number: 14, Head: "h14b", Kind: "push", Source: "github", SourceID: "h14b",
				EventAt: at(7, 23, 59, 59, 0), DecidedAt: new(at(8, 0, 0, 0, 0))})
		}, 0, "PASS: verdict-time"},
		{"a push in the day's first second with its own row, after an opening in a push's second", func(t *testing.T, r *verdictTimeRecord) {
			openedInASyncSecond(t, r)
			r.Decisions = append(r.Decisions, journalRow{Number: 15, Head: "new-a", Kind: "push", Source: "github", SourceID: "new-a",
				EventAt: at(7, 0, 0, 0, 300), DecidedAt: new(at(7, 0, 0, 2, 0))})
		}, 0, "PASS: verdict-time"},
		{"a push in the day's first seconds with its own row, after a merge into the branch", func(t *testing.T, r *verdictTimeRecord) {
			mergedIntoTheBranch(t, r)
			r.Decisions = append(r.Decisions, journalRow{Number: 15, Head: "merge-head", Kind: "push", Source: "github", SourceID: "merge-head",
				EventAt: at(7, 0, 0, 1, 0), DecidedAt: new(at(7, 0, 0, 3, 0))})
		}, 0, "PASS: verdict-time"},
		{"a merge into a pull request's branch in the day with its row", func(t *testing.T, r *verdictTimeRecord) {
			mergedInTheDay(t, r)
			r.Decisions = append(r.Decisions, journalRow{Number: 15, Head: "merged-head", Kind: "push", Source: "github", SourceID: "merged-head",
				EventAt: at(7, 10, 0, 0, 0), DecidedAt: new(at(7, 10, 0, 2, 0))})
		}, 0, "PASS: verdict-time"},
		{"a second conversion to draft with its own row", func(t *testing.T, r *verdictTimeRecord) {
			draftAgain(t, r)
			r.Decisions = append(r.Decisions, journalRow{Number: 15, Head: "draft-head", Kind: "convert_to_draft", Source: "github",
				EventAt: at(7, 0, 0, 1, 0), DecidedAt: new(at(7, 0, 0, 3, 0))})
		}, 0, "PASS: verdict-time"},
		{"a label at the day's end with its own row, beside a merge into the branch after midnight", func(t *testing.T, r *verdictTimeRecord) {
			labelBesideAMerge(t, r)
			r.Decisions = append(r.Decisions, journalRow{Number: 15, Head: "label-head", Kind: "labeled", Source: "github",
				EventAt: at(7, 23, 59, 59, 0), DecidedAt: new(at(8, 0, 0, 2, 0))})
		}, 0, "PASS: verdict-time"},
		{"a label a second after a merge into the branch, whose row names the head before the merge", labelNearAMerge(1), 1,
			"FAIL: no journal row for github labeled of #15 at merged-head (2026-12-07T10:00:01Z), so its decision time cannot be read"},
		{"a run's end after midnight with its own decided row, after its start's row stamped after midnight", func(t *testing.T, r *verdictTimeRecord) {
			lateStampedStart(t, r)
			i := slices.IndexFunc(r.Decisions, func(row journalRow) bool { return isNode(row) && row.EventAt.Equal(at(7, 0, 0, 0, 820)) })
			r.Decisions[i].DecidedAt = new(at(7, 0, 0, 1, 200))
		}, 0, "PASS: verdict-time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := verdictRecordWithManifest(t, "pass")
			if r.AdjacentWorkflowChanges == nil {
				t.Fatal("the fixture holds no read of the workflow writes beside its day, so this case judges nothing")
			}
			tc.edit(t, &r)
			code, text := runVerdict(t, "--from-file", verdictRecordFile(t, r))
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}

// A push GitHub gives in the second a pull request opened may have come before the opening, as when
// a branch is pushed and its pull request opened at once, or after it. Dispatch's journal of the
// opening says which: an opening at the push's earlier commit came before the push, which is then
// an event of the pull request too.
func TestVerdictTimeReadsAPushInTheOpeningsSecond(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	push := func(head string) verdictManifestEvent {
		return verdictManifestEvent{Source: "github", Kind: "push", SourceID: head, Number: 15, Head: head, At: opened}
	}
	row := func(head string, decided time.Duration) journalRow {
		return journalRow{Number: 15, Head: head, Kind: "push", Source: "github", SourceID: head, EventAt: opened, DecidedAt: new(opened.Add(decided))}
	}
	for _, tc := range []struct {
		name     string
		manifest []verdictManifestEvent
		rows     []journalRow
		code     int
		line     string
	}{
		{"opened at the earlier commit, then pushed, each with its row", []verdictManifestEvent{push("open-head"), push("next-head")},
			[]journalRow{row("open-head", 2*time.Second), row("next-head", 3*time.Second)}, 0, "PASS: verdict-time"},
		{"opened at the earlier commit, then pushed, with no row for the push", []verdictManifestEvent{push("open-head"), push("next-head")},
			[]journalRow{row("open-head", 2*time.Second)}, 1,
			"FAIL: no journal row for github push of #15 at next-head (2026-12-07T10:00:00Z), so its decision time cannot be read"},
		// The control: a branch pushed and its pull request opened at once has one event, the
		// opening at the pushed commit.
		{"pushed, then opened at the pushed commit", []verdictManifestEvent{push("next-head")},
			[]journalRow{row("next-head", 2*time.Second)}, 0, "PASS: verdict-time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := verdictRecordWithManifest(t, "pass")
			r.PullRequests = append(r.PullRequests, dayPull{Number: 15, HeadRef: "work-15", Head: "next-head", CreatedAt: opened,
				IssueEvents: []issueEvent{}, Reviews: []prReview{}, CheckRuns: []verdictCheckRun{}})
			r.Activity = append([]repoActivity{
				{ID: 8081, Before: "open-head", After: "next-head", Ref: "refs/heads/work-15", Timestamp: opened, ActivityType: "push"},
			}, r.Activity...)
			r.SourceManifest = append(r.SourceManifest, tc.manifest...)
			r.Decisions = append(r.Decisions, tc.rows...)
			code, text := runVerdict(t, "--from-file", verdictRecordFile(t, r))
			checkResult(t, fixtureCase{tc.name, tc.code, tc.line}, code, text)
		})
	}
}

// A move of a pull request's branch in a second before the pull request opened is no event of it:
// the pull request did not exist yet, so Dispatch wrote no row of it for that move. So the opening's
// row is the opening's, however soon after the branch's creation the pull request opened.
func TestVerdictTimeLeavesOutAMoveBeforeTheOpening(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	opening := verdictManifestEvent{Source: "github", Kind: "push", SourceID: "new-head", Number: 15, Head: "new-head", At: opened}
	row := journalRow{Number: 15, Head: "new-head", Kind: "push", Source: "github", SourceID: "new-head", EventAt: opened, DecidedAt: new(opened.Add(2 * time.Second))}
	for _, tc := range []struct {
		name string
		gap  time.Duration
		rows []journalRow
		code int
		line string
	}{
		{"the branch created a second before the opening", time.Second, []journalRow{row}, 0, "PASS: verdict-time"},
		{"the branch created two seconds before the opening", 2 * time.Second, []journalRow{row}, 0, "PASS: verdict-time"},
		// The controls: the branch created in the opening's second, or three seconds before it,
		// and an opening with no row, which fails.
		{"the branch created in the opening's second", 0, []journalRow{row}, 0, "PASS: verdict-time"},
		{"the branch created three seconds before the opening", 3 * time.Second, []journalRow{row}, 0, "PASS: verdict-time"},
		{"the branch created a second before the opening, with no row for the opening", time.Second, nil, 1,
			"FAIL: no journal row for github push of #15 at new-head (2026-12-07T10:00:00Z), so its decision time cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := verdictRecordWithManifest(t, "pass")
			r.PullRequests = append(r.PullRequests, dayPull{Number: 15, HeadRef: "work-15", Head: "new-head", CreatedAt: opened,
				IssueEvents: []issueEvent{}, Reviews: []prReview{}, CheckRuns: []verdictCheckRun{}})
			r.Activity = append([]repoActivity{
				{ID: 8082, Before: strings.Repeat("0", 40), After: "new-head", Ref: "refs/heads/work-15", Timestamp: opened.Add(-tc.gap), ActivityType: "branch_creation"},
			}, r.Activity...)
			r.SourceManifest = append(r.SourceManifest, opening)
			r.Decisions = append(r.Decisions, tc.rows...)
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

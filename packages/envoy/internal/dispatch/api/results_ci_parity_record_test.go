package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAHeadTheCopyLacksIsEnrolledByTheRead: The issue's one pull request merged 30 days ago,
// and the copy holds no revision of its final head. A writer-authorized results read answers from
// GitHub, counts head_absent, records the outcome and enrolls the head at any age, with no revision.
// Both read-only token kinds answer as the writer on each route without changing ci_heads.
func TestAHeadTheCopyLacksIsEnrolledByTheRead(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"/api/v1/issues/%s/results", "/api/v2/issues/%s/checks"} {
		t.Run(fmt.Sprintf(route, "{key}"), func(t *testing.T) {
			rig := newCIParityRigWithReadTokens(t, func(*testServerOptions) {})
			standingResultsClock(rig.served)
			callers := rig.readOnlyCallers(t)
			issue := rig.issue(t, "A merged head the copy lacks")
			const sha = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
			rig.merged(t, issue, 9, sha, time.Now().Add(-30*24*time.Hour))
			rig.lists(sha, completedRun(91, ciParityRunName, "success"))
			target := fmt.Sprintf(route, issue)
			rig.served.ciParity.off = true
			today, counted := rig.readAt(t, target)
			if today.Code != http.StatusOK || len(counted) != 0 {
				t.Fatalf("the comparison-off writer answered %d %s and counted %v, want 200 and no comparison",
					today.Code, today.Body.String(), counted)
			}
			rig.served.ciParity.off = false
			before := rig.copyRows(t)
			for _, caller := range callers {
				t.Run(caller.who, func(t *testing.T) {
					readOnly, counted := rig.readRequest(t, caller.request(t, target))
					if readOnly.Code != http.StatusOK || readOnly.Body.String() != today.Body.String() {
						t.Errorf("the read-only read answered %d %s, want the writer's 200 %s",
							readOnly.Code, readOnly.Body.String(), today.Body.String())
					}
					if len(counted) != 0 {
						t.Errorf("the read-only read counted %v, want no outcome", counted)
					}
					if after := rig.copyRows(t); after != before {
						t.Errorf("the read-only read changed CI-copy tables:\nbefore %v\nafter %v", before, after)
					}
				})
			}

			writer, counted := rig.readAt(t, target)
			if writer.Code != http.StatusOK || writer.Body.String() != today.Body.String() {
				t.Fatalf("the writer answered %d %s, want its comparison-off 200 %s",
					writer.Code, writer.Body.String(), today.Body.String())
			}
			if len(counted) != 1 || counted["head_absent"] != 1 {
				t.Fatalf("a merged head 30 days old the copy lacks counted %v, want one head_absent", counted)
			}
			var enrolled, revised bool
			if err := rig.database.Pool.QueryRow(context.Background(),
				`select enrolled_at is not null, revision is not null from ci_heads where repo = $1 and head_sha = $2`,
				ciParityRepo, sha).Scan(&enrolled, &revised); err != nil {
				t.Fatalf("read the row of ci_heads naming %s@%s: %v; want the read to have enrolled it", ciParityRepo, sha, err)
			}
			if !enrolled || revised {
				t.Fatalf("ci_heads names %s@%s enrolled %t with a revision %t, want enrolled and no revision", ciParityRepo, sha, enrolled, revised)
			}
			rig.wantFields(t, "the head the copy lacks", issue, sha, map[string][2]string{
				"head_absent": {"", "91 completed success"},
			})
		})
	}
}

// TestTheMergeBotsGateReadComparesNothing: the merge bot's read of an issue's checks at a pull
// request's head (GateReader.ResultsAt) reads an issue whose check CI proves has a run at one open
// head that the copy holds differing from GitHub's, and a run at another open head that the copy
// lacks. It sends no statement to the four CI-copy tables, counts no outcome and leaves those
// tables as it found them. Control: a writer's read of the same issue on the results route counts
// the mismatch and the head the copy lacks, and records them.
func TestTheMergeBotsGateReadComparesNothing(t *testing.T) {
	t.Parallel()
	trips := &roundTrips{}
	raw := storetest.Open(t)
	rig := newCIParityRigWith(t, func(options *testServerOptions) {
		options.store = &store.Store{Pool: storetest.Traced(t, raw.Pool, trips, nil)}
		options.identity = headerIdentity(raw)
	})
	issue := rig.issue(t, "A gate read of a difference and a head the copy lacks")
	const differs, absent = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7", "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
	rig.open(t, issue, 41, differs)
	rig.open(t, issue, 42, absent)
	rig.lists(differs, completedRun(411, ciParityRunName, "success"))
	rig.lists(absent, completedRun(421, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(differs, 1, ciCopiedRun(411, "failure")))
	gate := NewGateReader(rig.served.deps, nil)
	before, counted := rig.copyRows(t), rig.outcomes(t)
	trips.takeBatched()
	if _, err := gate.ResultsAt(context.WithValue(t.Context(), countedRead{}, true), issue, differs, ciParityRepo, "", 41); err != nil {
		t.Fatalf("the gate's read of %s at %s: %v", issue, differs, err)
	}
	waited := make(chan struct{})
	go func() {
		gate.s.detached.Wait()
		close(waited)
	}()
	testwait.Receive(t, "the gate reader's background work", waited)
	statements, batched := trips.takeBatched()
	ciStatement := statementOf(`\b(ci_heads|ci_head_checks|ci_head_statuses|ci_parity_mismatches)\b`)
	for _, statement := range slices.Concat(statements, batched) {
		if ciStatement.MatchString(statement) {
			t.Errorf("the gate's read sent %q, want no statement to a CI-copy table", statement)
		}
	}
	if after := rig.copyRows(t); after != before {
		t.Errorf("the gate's read changed CI-copy tables:\nbefore %v\nafter %v", before, after)
	}
	if after := rig.outcomes(t); !maps.Equal(after, counted) {
		t.Errorf("the gate's read moved the parity counter from %v to %v, want no outcome", counted, after)
	}

	if writer := rig.read(t, issue); !maps.Equal(writer, map[string]int64{"mismatch": 1, "head_absent": 1}) {
		t.Fatalf("control: the writer's read counted %v, want one mismatch and one head_absent", writer)
	}
	if after := rig.copyRows(t); after == before {
		t.Fatalf("control: the writer's read left the CI-copy tables as they were, want the mismatch recorded and the absent head enrolled")
	}
}

// TestAMismatchIsRecordedWithBothValues: GitHub's run passed and the copy holds it failed. The
// read records one row for each field that differs, each holding the copy's value and GitHub's,
// first and last seen at once and counted once, and logs one line ci_parity_mismatch for each, at
// INFO, naming the issue, the check, the repository, the head, the field and both values. A second
// read of the same difference counts each row again, moves its last time, keeps its first and both
// values, and logs nothing more.
func TestAMismatchIsRecordedWithBothValues(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	issue := rig.issue(t, "A mismatch with both values")
	const sha = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	rig.open(t, issue, 7, sha)
	rig.lists(sha, completedRun(31, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(31, "failure")))
	want := map[string][2]string{
		"ci.state": {"fail", "pass"}, "ci.case": {"failure", "success"}, "result.verdict": {"fail", "pass"},
		"result.observed": {ciParityObserved("failure", "", ciRunURL(31)), ciParityObserved("success", "", ciRunURL(31))},
	}

	rig.wantOutcome(t, "the first read", issue, "mismatch")
	first := rig.wantFields(t, "the first read", issue, sha, want)
	for _, row := range first {
		if row.count != 1 || !row.firstSeen.Equal(row.lastSeen) {
			t.Errorf("the first read's row %+v, want counted once, first seen when last seen", row)
		}
	}
	lines := rig.lines("ci_parity_mismatch")
	if len(lines) != len(want) {
		t.Fatalf("the first read logged %d lines ci_parity_mismatch, want one for each of the %d fields: %v", len(lines), len(want), lines)
	}
	for _, line := range lines {
		field := line["field"].String()
		values, named := want[field]
		if !named || line["level"].String() != "INFO" || line["issue"].String() != issue || line["check"].String() != "c1" ||
			line["repo"].String() != ciParityRepo || line["head"].String() != sha ||
			line["copy"].String() != values[0] || line["github"].String() != values[1] {
			t.Errorf("the line %v, want one at INFO naming %s, c1, %s@%s, a field of %v and both its values", line, issue, ciParityRepo, sha, want)
		}
	}

	rig.wantOutcome(t, "the second read", issue, "mismatch")
	second := rig.wantFields(t, "the second read", issue, sha, want)
	for index, row := range second {
		if row.count != 2 || !row.firstSeen.Equal(first[index].firstSeen) || row.lastSeen.Before(first[index].lastSeen) {
			t.Errorf("the second read's row %+v after %+v, want counted twice, first seen as before, last seen no earlier", row, first[index])
		}
	}
	if again := rig.lines("ci_parity_mismatch"); len(again) != len(want) {
		t.Fatalf("after the second read of the same difference the comparison logged %d lines, want the first read's %d", len(again), len(want))
	}
}

// TestEachComparisonIsCountedByOutcome: Each comparison of one check at one head is counted once on
// envoy_dispatch_ci_parity_total by its outcome, one row for each outcome, the copy that cannot be
// read last, since its table is taken away; and at the end the counter holds each outcome once.
func TestEachComparisonIsCountedByOutcome(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	for index, row := range []struct {
		outcome string
		seed    func(t *testing.T, sha string)
	}{
		{"match", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(91, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(91, "success")))
		}},
		{"mismatch", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(92, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(92, "failure")))
		}},
		{"copy_behind", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(93, ciParityRunName, "failure"), completedRun(94, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(93, "failure")))
		}},
		{"head_absent", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(95, ciParityRunName, "success"))
		}},
		{"incomplete", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(96, ciParityRunName, "success"))
			rev := ciParityRevision(sha, 1)
			rev.Complete = false
			rig.revise(t, rev)
		}},
		{"unresolved", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(97, ciParityRunName, "success"))
			unresolved := ciCopiedRun(97, "success")
			unresolved.Unresolved = true
			rig.revise(t, ciParityRevision(sha, 1, unresolved))
		}},
		{"github_unreadable", func(t *testing.T, sha string) {
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(98, "success")))
		}},
		{"copy_unreadable", func(t *testing.T, sha string) {
			rig.lists(sha, completedRun(99, ciParityRunName, "success"))
			if _, err := rig.database.Pool.Exec(context.Background(), `alter table ci_head_checks rename to ci_head_checks_gone`); err != nil {
				t.Fatalf("take the copy's table of checks away: %v", err)
			}
		}},
	} {
		t.Run(row.outcome, func(t *testing.T) {
			issue := rig.issue(t, "Counted "+row.outcome)
			sha := fmt.Sprintf("%040x", 0xc0de7000+index)
			rig.open(t, issue, 600+index, sha)
			row.seed(t, sha)
			rig.wantOutcome(t, row.outcome, issue, row.outcome)
		})
	}
	counted := rig.outcomes(t)
	for _, outcome := range ciParityEveryOutcome {
		if counted[outcome] != 1 {
			t.Errorf("envoy_dispatch_ci_parity_total counts %s %d times, want once: %v", outcome, counted[outcome], counted)
		}
	}
}

// TestANewOrChangedMismatchLogsOneLine: The copy holds the run with a blank App slug, one field
// that differs. Two reads of that unchanged mismatch log one line ci_parity_mismatch between them,
// the first; a changed value - the copy's slug another App's - logs a second, naming the new value.
// Then two records of one difference with the same values (delivery.RecordCIParity), each on a
// connection of its own, queue behind a transaction of the test's that holds the key's row, and
// run at once when it rolls back. For a key no read has recorded, which the holder holds by an
// insert of the key's row it never commits, exactly one of the two, either one, answers the new
// key, for which its caller logs one line. For a key a read recorded with those values, whose row
// the holder locks, neither answers it, and its caller logs no line. The key's count holds every
// record of it.
func TestANewOrChangedMismatchLogsOneLine(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	issue := rig.issue(t, "One line for each new or changed mismatch")
	const sha = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	rig.open(t, issue, 4, sha)
	rig.lists(sha, completedRun(101, ciParityRunName, "success"))
	blank := ciCopiedRun(101, "success")
	blank.AppSlug = ""
	rig.revise(t, ciParityRevision(sha, 1, blank))

	rig.wantOutcome(t, "the first read", issue, "mismatch")
	rig.wantOutcome(t, "the second read of the same mismatch", issue, "mismatch")
	if lines := rig.lines("ci_parity_mismatch"); len(lines) != 1 || lines[0]["field"].String() != "result.actor_id" || lines[0]["copy"].String() != "" {
		t.Fatalf("two reads of one unchanged mismatch logged %v, want one line, of result.actor_id, the copy's value blank", lines)
	}

	other := ciCopiedRun(101, "success")
	other.AppSlug = "another-app"
	rig.revise(t, ciParityRevision(sha, 2, ciReadAnswerOf(other)))
	rig.wantOutcome(t, "the read of the changed mismatch", issue, "mismatch")
	lines := rig.lines("ci_parity_mismatch")
	if len(lines) != 2 || lines[1]["field"].String() != "result.actor_id" || lines[1]["copy"].String() != "another-app" ||
		lines[1]["github"].String() != "github-actions" {
		t.Fatalf("after the mismatch changed the comparison logged %v, want a second line naming the copy's new value another-app", lines)
	}

	for _, row := range []struct {
		name string
		// recorded is whether a read recorded the difference, with the same values, before the two.
		recorded bool
		// hold is the statement by which the holder's transaction holds the key's row, given the
		// key's issue, check block, repository, head and field: for a new key an insert of its row,
		// which the holder never commits, and for a recorded key a lock of its row.
		hold string
		// answers is how many of the two records answer the difference, and count the key's count
		// once both have recorded it.
		answers int
		count   int64
	}{
		{name: "two records of a new key at once", recorded: false, answers: 1, count: 2,
			hold: `insert into ci_parity_mismatches (issue_key, check_block_id, repo, head_sha, field, first_seen, last_seen)
				values ($1, $2, $3, $4, $5, now(), now())`},
		{name: "two records of an unchanged key at once", recorded: true, answers: 0, count: 3,
			hold: `select 1 from ci_parity_mismatches
				where issue_key = $1 and check_block_id = $2 and repo = $3 and head_sha = $4 and field = $5 for update`},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			key := rig.issue(t, row.name)
			difference := []delivery.CIParityRow{{IssueKey: key, CheckBlockID: "c1", Head: ciParityHead(sha),
				Field: "result.actor_id", CopyValue: "", GitHubValue: "github-actions"}}
			if row.recorded {
				if _, err := delivery.RecordCIParity(ctx, rig.database.Pool, difference, nil, now); err != nil {
					t.Fatalf("record the difference before the two: %v", err)
				}
			}
			type recorded struct {
				answered []delivery.CIParityRow
				err      error
			}
			// Each record's pool is opened before the holder's transaction begins, so its close,
			// which waits for the record's connection, runs after the holder's rollback, registered
			// below, lets the record go: a row that fails releases the holder before it waits on
			// either record.
			var records [2]struct {
				pool   *store.Pool
				pid    uint32
				answer chan recorded
			}
			for index := range records {
				own, pid := oneConnectionStore(t, rig.served.deps)
				records[index].pool, records[index].pid, records[index].answer = own.Pool, pid, make(chan recorded, 1)
			}
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder's transaction: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			held := difference[0]
			tag, err := holder.Exec(ctx, row.hold, held.IssueKey, held.CheckBlockID, held.Head.Repo, held.Head.HeadSHA, held.Field)
			if err != nil {
				t.Fatalf("hold the key's row: %v", err)
			}
			if tag.RowsAffected() != 1 {
				t.Fatalf("the holder holds %d rows of the key, want its one row", tag.RowsAffected())
			}

			for index := range records {
				go func() {
					answered, err := delivery.RecordCIParity(ctx, records[index].pool, difference, nil, now)
					records[index].answer <- recorded{answered, err}
				}()
				if early, answered := storetest.WaitForQueuedBehind(t, holder, records[index].pid, records[index].answer); answered {
					t.Fatalf("record %d answered %v (error %v) before it waited on the holder's row", index+1, early.answered, early.err)
				}
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("roll the holder back: %v", err)
			}
			answering := 0
			for index := range records {
				got := testwait.Receive(t, fmt.Sprintf("record %d's answer, once the holder rolled back", index+1), records[index].answer)
				switch {
				case got.err != nil:
					t.Errorf("record %d, after it waited on the holder's row: %v", index+1, got.err)
				case slices.Equal(got.answered, difference):
					answering++
				case len(got.answered) != 0:
					t.Errorf("record %d answered %v, want the difference %v or nothing", index+1, got.answered, difference)
				}
			}
			if answering != row.answers {
				t.Errorf("%d of the two records answered the difference, want %d", answering, row.answers)
			}
			if rows := rig.mismatches(t, key); len(rows) != 1 || rows[0].count != row.count {
				t.Errorf("the difference's rows are %+v, want one, counted %d times", rows, row.count)
			}
		})
	}
}

// TestEachHourLogsItsCountsByOutcome: The server's hour line runs on a fake clock of the test's
// own. The first hour holds a match, a mismatch and a head the copy lacks: at its end the server logs
// one line ci_parity_hour at INFO, from the hour's start to its end, naming every outcome, each with
// its count, zeros included. The second hour holds no comparison, and its line counts zero of each.
// Half an hour into the third, a read whose ask of GitHub for its check runs is held is still in
// flight when the server's lifetime ends, and answers a match once let go: the line
// ciParityState.flush logs when it runs after that read has answered, from the third hour's start
// to the stop, counts that match.
func TestEachHourLogsItsCountsByOutcome(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 9, 10, 0, 0, 0, time.UTC)
	hours := clocktest.New(start)
	lifetime, stop := context.WithCancel(t.Context())
	rig := newCIParityRigWith(t, func(options *testServerOptions) {
		options.ciParityHourClock = hours
		options.lifetime = lifetime
	})
	for index, outcome := range []string{"match", "mismatch", "head_absent"} {
		issue := rig.issue(t, "The hour's "+outcome)
		sha := fmt.Sprintf("%040x", 0x40e7000+index)
		rig.open(t, issue, 700+index, sha)
		rig.lists(sha, completedRun(int64(110+index), ciParityRunName, "success"))
		switch outcome {
		case "match":
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(int64(110+index), "success")))
		case "mismatch":
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(int64(110+index), "failure")))
		}
		rig.wantOutcome(t, "the hour's "+outcome, issue, outcome)
	}

	// wantLine fails unless the server has logged n lines ci_parity_hour, the last at INFO from from
	// to to, naming every outcome, each with its count in want, zeros included.
	wantLine := func(n int, from, to time.Time, want map[string]int64) {
		t.Helper()
		lines := rig.lines("ci_parity_hour")
		if len(lines) != n {
			t.Fatalf("the server logged %d lines ci_parity_hour, want %d: %v", len(lines), n, lines)
		}
		line := lines[n-1]
		if line["level"].String() != "INFO" || !line["from"].Time().Equal(from) || !line["to"].Time().Equal(to) {
			t.Errorf("line %d %v, want one at INFO from %s to %s", n, line, from, to)
		}
		for _, outcome := range ciParityEveryOutcome {
			count, named := line[outcome]
			if !named || count.Int64() != want[outcome] {
				t.Errorf("line %d counts %s %v (named %t), want %d: %v", n, outcome, count, named, want[outcome], line)
			}
		}
	}
	end := func(hour int, want map[string]int64) {
		t.Helper()
		from, to := start.Add(time.Duration(hour-1)*time.Hour), start.Add(time.Duration(hour)*time.Hour)
		hours.AwaitArmedAt(t, fmt.Sprintf("the end of hour %d", hour), to)
		hours.Set(to)
		hours.AwaitArmedAt(t, fmt.Sprintf("the end of hour %d, armed once hour %d's line is logged", hour+1, hour), to.Add(time.Hour))
		wantLine(hour, from, to, want)
	}
	end(1, map[string]int64{"match": 1, "mismatch": 1, "head_absent": 1})
	end(2, map[string]int64{})

	issue := rig.issue(t, "The read in flight at the stop")
	sha := fmt.Sprintf("%040x", 0x40e7003)
	rig.open(t, issue, 703, sha)
	rig.lists(sha, completedRun(113, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(113, "success")))
	held := rig.github.holdRuns(t)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	}()
	ciAwait(t, "the read's ask of GitHub for its check runs", held.entered)
	stopped := start.Add(2*time.Hour + 30*time.Minute)
	hours.Set(stopped)
	stop()
	held.letGo()
	if response := ciAwait(t, "the read in flight at the stop to answer", answered); response.Code != http.StatusOK {
		t.Fatalf("the read in flight at the stop answered status=%d body=%s", response.Code, response.Body.String())
	}
	waitBackgroundOf(t, rig.served)
	rig.served.ciParity.flush()
	wantLine(3, start.Add(2*time.Hour), stopped, map[string]int64{"match": 1})
}

// TestAStopLogsOneHourLineAfterTheReadInFlightAnswers: a background wait that runs while a results
// read is held at GitHub logs no ci_parity_hour line. The rest of the hour, logged once that read
// has answered, is one line counting both reads' matches and zero of every other outcome, and
// logging the rest again adds no line.
func TestAStopLogsOneHourLineAfterTheReadInFlightAnswers(t *testing.T) {
	t.Parallel()
	hours := clocktest.New(time.Date(2026, time.December, 9, 10, 0, 0, 0, time.UTC))
	lifetime, stop := context.WithCancel(t.Context())
	rig := newCIParityRigWith(t, func(options *testServerOptions) {
		options.ciParityHourClock = hours
		options.lifetime = lifetime
	})
	issue := rig.issue(t, "The read in flight past the HTTP drain")
	sha := fmt.Sprintf("%040x", 0x40e7010)
	rig.open(t, issue, 710, sha)
	rig.lists(sha, completedRun(120, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(120, "success")))
	target := "/api/v1/issues/" + issue + "/results"
	first, counted := rig.readAt(t, target)
	if first.Code != http.StatusOK || len(counted) != 1 || counted["match"] != 1 {
		t.Fatalf("the first read answered status=%d and counted %v, want 200 and one match: body=%s", first.Code, counted, first.Body.String())
	}

	held := rig.github.holdRuns(t)
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		answered <- response
	}()
	ciAwait(t, "the late read's ask of GitHub for its check runs", held.entered)
	stop()
	waitBackgroundOf(t, rig.served)
	select {
	case response := <-answered:
		t.Fatalf("the late read answered status=%d before it was let go: body=%s", response.Code, response.Body.String())
	case <-held.cancelled:
		t.Fatal("the late read's ask of GitHub for its check runs ended before it was let go")
	default:
	}
	if lines := rig.lines("ci_parity_hour"); len(lines) != 0 {
		t.Errorf("the background wait logged %d lines ci_parity_hour with the late read still in flight, want none: the stop's one line waits for every read to answer: %v", len(lines), lines)
	}
	held.letGo()
	late := ciAwait(t, "the late read to answer once let go", answered)
	if late.Code != http.StatusOK || late.Body.String() != first.Body.String() {
		t.Errorf("the late read answered status=%d body=%s, want the first read's 200 unchanged: %s", late.Code, late.Body.String(), first.Body.String())
	}
	rig.served.ciParity.hour.LogTheRest()
	lines := rig.lines("ci_parity_hour")
	if len(lines) != 1 {
		t.Fatalf("the stop logged %d lines ci_parity_hour once every read had answered, want one counting both reads: %v", len(lines), lines)
	}
	if level := lines[0]["level"].String(); level != "INFO" {
		t.Errorf("the line ci_parity_hour is at %s, want INFO: %v", level, lines[0])
	}
	for _, outcome := range ciParityEveryOutcome {
		want := int64(0)
		if outcome == "match" {
			want = 2
		}
		if count, named := lines[0][outcome]; !named || count.Int64() != want {
			t.Errorf("the line ci_parity_hour counts %s %v (named %t), want %d: %v", outcome, count, named, want, lines[0])
		}
	}
	rig.served.ciParity.hour.LogTheRest()
	if lines := rig.lines("ci_parity_hour"); len(lines) != 1 {
		t.Errorf("logging the rest of the hour again, with nothing counted since, left %d lines ci_parity_hour, want the one: %v", len(lines), lines)
	}
}

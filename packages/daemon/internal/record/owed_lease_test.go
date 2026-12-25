package record_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func owedStartRow(t *testing.T, issue string, task string) OutboxRow {
	t.Helper()
	return owedStartRowAt(t, issue, task, 1, nil)
}

func owedStartRowAt(t *testing.T, issue string, task string, generation uint64, at *StartAt) OutboxRow {
	t.Helper()
	row, err := NewOutboxRow(issue, SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: generation, Task: task, NeedsSlot: true, StartAt: at}, time.Now().UTC())
	if err != nil {
		t.Fatalf("build the owed start of %s: %v", issue, err)
	}
	return row
}

func TestALapsedLeaseLeavesTheStartOwedAndItsRowTakenOutByTheNextStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-208"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Implementing)
		must(t, records.Enqueue(ctx, tx, owedStartRow(t, issue, "Implement the change.")))
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'lane', lease_until = now() - interval '1 hour'
			where issue = $1 and kind = 'supervise'`, issue); err != nil {
			t.Fatalf("lapse the lease: %v", err)
		}

		owed, err := records.OwedStarts(ctx, tx, "LEGION")
		if err != nil {
			t.Fatalf("list the owed starts: %v", err)
		}
		if len(owed) != 1 || owed[0].Issue != issue {
			t.Fatalf("the starts owed = %#v, want the one whose lease has lapsed: no lane holds it, so its issue waits in the line", owed)
		}

		must(t, records.EnqueueStart(ctx, tx, owedStartRow(t, issue, "Implement the change again.")))
		var tasks []string
		if err := tx.QueryRow(ctx, `select array_agg(payload->>'task' order by created_at, id) from outbox
			where issue = $1 and kind = 'supervise'`, issue).Scan(&tasks); err != nil {
			t.Fatalf("read the owed tasks: %v", err)
		}
		if want := []string{"Implement the change again."}; !slices.Equal(tasks, want) {
			t.Fatalf("the tasks the issue owes = %q, want %q: EnqueueStart left the lapsed row alone, and a second transition before the slot writes the task the worker will be given in its place",
				tasks, want)
		}
	})
}

func TestEnqueueStartLeavesARowALaneTakesWhileItRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-208"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Implementing)
		must(t, records.Enqueue(ctx, tx, owedStartRow(t, issue, "Implement the change.")))
	})

	lane, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the lane's transaction: %v", err)
	}
	if _, err := lane.Exec(ctx, `update outbox set lease_token = 'lane', lease_until = now() + interval '1 hour'
		where issue = $1 and kind = 'supervise'`, issue); err != nil {
		t.Fatalf("take the lease: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			done <- err
			return
		}
		if err := records.EnqueueStart(ctx, tx, owedStartRow(t, issue, "Implement the change again.")); err != nil {
			_ = tx.Rollback(ctx)
			done <- err
			return
		}
		done <- tx.Commit(ctx)
	}()
	testwait.Eventually(t, "the start to wait on the lane's row lock", func() bool {
		var waiting int
		err := st.Pool().QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting)
		return err == nil && waiting > 0
	})
	if err := lane.Commit(ctx); err != nil {
		t.Fatalf("commit the lane's claim: %v", err)
	}
	if err := testwait.Receive(t, "the start to be written", done); err != nil {
		t.Fatalf("write the start of %s: %v", issue, err)
	}
	var task string
	if err := st.Pool().QueryRow(ctx, `select payload->>'task' from outbox
		where issue = $1 and kind = 'supervise' and lease_token = 'lane'`, issue).Scan(&task); err != nil {
		t.Fatalf("read the leased row's task: %v", err)
	}
	if task != "Implement the change." {
		t.Fatalf("the leased row's task = %q, want the task the lane is delivering", task)
	}
	var tasks []string
	if err := st.Pool().QueryRow(ctx, `select array_agg(payload->>'task' order by created_at, id) from outbox
		where issue = $1 and kind = 'supervise'`, issue).Scan(&tasks); err != nil {
		t.Fatalf("read the issue's starts: %v", err)
	}
	if want := []string{"Implement the change.", "Implement the change again."}; !slices.Equal(tasks, want) {
		t.Fatalf("the issue's starts, oldest first, = %q, want %q: a row a lane holds is left where it is and the caller's row is written beside it",
			tasks, want)
	}
}

func TestEnqueueStartTakesTheOlderOfTwoOwedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-208"
	older := owedStartRow(t, issue, "Implement the change.")
	older.CreatedAt = time.Now().UTC().Add(-time.Hour)
	younger := owedStartRow(t, issue, "Implement what the red asked for.")
	younger.CreatedAt = older.CreatedAt.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Implementing)
		must(t, records.Enqueue(ctx, tx, older))
		must(t, records.Enqueue(ctx, tx, younger))

		must(t, records.EnqueueStart(ctx, tx, owedStartRow(t, issue, "Implement it again.")))

		must(t, records.EnqueueStart(ctx, tx, owedStartRow(t, issue, "Implement it once more.")))

		owed, err := records.OwedStarts(ctx, tx, "LEGION")
		if err != nil {
			t.Fatalf("list the owed starts: %v", err)
		}
		if len(owed) != 2 {
			t.Fatalf("the starts owed = %#v, want the two the issue owes: a start takes out the row it stands in for, never adds one", owed)
		}
		var tasks []string
		if err := tx.QueryRow(ctx, `select array_agg(payload->>'task' order by created_at, id) from outbox
			where issue = $1 and kind = 'supervise'`, issue).Scan(&tasks); err != nil {
			t.Fatalf("read the owed tasks: %v", err)
		}
		if want := []string{"Implement it once more.", "Implement what the red asked for."}; !slices.Equal(tasks, want) {
			t.Fatalf("the tasks the issue owes, oldest first, = %q, want %q: both starts took the oldest row, and the younger one is untouched",
				tasks, want)
		}
	})
}

func TestAStartThatReplacesAnOwedStartKeepsItsStartAtTheBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const generation = 4
	for _, tc := range []struct {
		name           string
		issue          string
		owedGeneration uint64
		owed, start    *StartAt
		want           *StartAt
	}{
		{name: "the start of the same generation names no place", issue: "LEGION-301", owedGeneration: generation,
			owed: &StartAt{Bookmark: "legion/LEGION-301", Base: "main"}, want: &StartAt{Bookmark: "legion/LEGION-301", Base: "main"}},
		{name: "the start names a place of its own", issue: "LEGION-302", owedGeneration: generation,
			owed: &StartAt{Bookmark: "legion/LEGION-302", Base: "main"}, start: &StartAt{Bookmark: "legion/LEGION-302", Base: "release"},
			want: &StartAt{Bookmark: "legion/LEGION-302", Base: "release"}},
		{name: "the owed start is of another generation", issue: "LEGION-303", owedGeneration: generation - 1,
			owed: &StartAt{Bookmark: "legion/LEGION-303", Base: "main"}},
		{name: "the owed start names no place", issue: "LEGION-304", owedGeneration: generation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, issueFixture(tc.issue), phase.Implementing)
				must(t, records.Enqueue(ctx, tx, owedStartRowAt(t, tc.issue, "Implement the change.", tc.owedGeneration, tc.owed)))
				must(t, records.EnqueueStart(ctx, tx, owedStartRowAt(t, tc.issue, "Implement the change again.", generation, tc.start)))

				rows, err := tx.Query(ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise' order by id`, tc.issue)
				if err != nil {
					t.Fatalf("read the starts of %s: %v", tc.issue, err)
				}
				defer rows.Close()
				var starts []SuperviseRequest
				for rows.Next() {
					row := OutboxRow{Kind: OutboxKindSupervise, Issue: tc.issue}
					if err := rows.Scan(&row.ID, &row.Payload); err != nil {
						t.Fatalf("read the starts of %s: %v", tc.issue, err)
					}
					payload, err := DecodeOutboxPayload(row)
					if err != nil {
						t.Fatalf("decode the start %d of %s: %v", row.ID, tc.issue, err)
					}
					starts = append(starts, payload.(SuperviseRequest))
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("read the starts of %s: %v", tc.issue, err)
				}
				if len(starts) != 1 || starts[0].Task != "Implement the change again." {
					t.Fatalf("the starts of %s = %+v, want the one the second start wrote in place of the owed one", tc.issue, starts)
				}
				if got := starts[0].StartAt; (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
					t.Fatalf("the start of %s starts its working copy at %+v, want %+v", tc.issue, got, tc.want)
				}
			})
		})
	}
}

func owedEffectStartRow(t *testing.T, issue, task string, entry, effect int64) OutboxRow {
	t.Helper()
	start := SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 4, Task: task,
		NeedsSlot: true, Entry: entry}
	if effect > 0 {
		start.OwedEffect, start.ObligationGeneration = effect, 4
		start.Obligation = &ObligationRef{Kind: "step", Subject: issue + "/default/2/implementer/" + strconv.FormatInt(entry, 10), Episode: effect}
	}
	row, err := NewOutboxRow(issue, start, time.Now().UTC())
	if err != nil {
		t.Fatalf("build the owed start of %s: %v", issue, err)
	}
	return row
}

func TestAStartThatReplacesAnOwedStartOfTheSameEntryKeepsItsOwedEffect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	for _, tc := range []struct {
		name       string
		issue      string
		entry, own int64
		want       int64
	}{
		{name: "a resend of the same entry carrying no effect", issue: "LEGION-311", entry: 3, want: 17},
		{name: "a start of another entry", issue: "LEGION-312", entry: 4},
		{name: "a start carrying an effect of its own", issue: "LEGION-313", entry: 3, own: 21, want: 21},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				seedAt(t, tx, issueFixture(tc.issue), phase.Implementing)
				must(t, records.Enqueue(ctx, tx, owedEffectStartRow(t, tc.issue, "Implement the change.", 3, 17)))
				must(t, records.EnqueueStart(ctx, tx, owedEffectStartRow(t, tc.issue, "Implement the change again.", tc.entry, tc.own)))

				var body []byte
				var id int64
				if err := tx.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise'`, tc.issue).Scan(&id, &body); err != nil {
					t.Fatalf("read the one start of %s: %v", tc.issue, err)
				}
				payload, err := DecodeOutboxPayload(OutboxRow{ID: id, Kind: OutboxKindSupervise, Issue: tc.issue, Payload: body})
				if err != nil {
					t.Fatalf("decode the start of %s: %v", tc.issue, err)
				}
				start := payload.(SuperviseRequest)
				if start.Task != "Implement the change again." || start.Entry != tc.entry {
					t.Fatalf("the start of %s = %+v, want the one the second start wrote in place of the owed one", tc.issue, start)
				}
				if start.OwedEffect != tc.want || (tc.want == 0) != (start.Obligation == nil) ||
					start.Obligation != nil && (start.Obligation.Episode != tc.want || start.ObligationGeneration != 4) {
					t.Fatalf("the start of %s carries the owed effect %d, obligation %+v of generation %d; want effect %d",
						tc.issue, start.OwedEffect, start.Obligation, start.ObligationGeneration, tc.want)
				}
			})
		})
	}
}

func TestEnqueueStartCopiesNoWaitForThePodToTheRowItWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		next claim.Role
	}{
		{name: "a start of another role", next: claim.RoleImplementer},
		{name: "a start of the same role", next: "checker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			records := NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				queueWaitingChecker(t, records, tx, at)
				if waiting, err := records.StartsWaitingForPodSince(ctx, tx, "LEGION"); err != nil || len(waiting[podWaitIssue]) != 1 || waiting[podWaitIssue][0].Role != "checker" {
					t.Fatalf("the starts of %s that wait for their pod before the write = %+v, %v; want [checker]", podWaitIssue, waiting[podWaitIssue], err)
				}
				must(t, records.EnqueueStart(ctx, tx, podWaitStart(t, tc.next, "Do the next step.", at)))
				var id int64
				var role, lastError string
				if err := tx.QueryRow(ctx, `select id, payload->>'role', coalesce(last_error, '') from outbox
					where issue = $1 and kind = 'supervise'`, podWaitIssue).Scan(&id, &role, &lastError); err != nil {
					t.Fatalf("read the one start of %s: %v", podWaitIssue, err)
				}
				if role != string(tc.next) || lastError != podWaitText {
					t.Fatalf("the start of %s left is of %q with last error %q, want of %q with the replaced row's %q", podWaitIssue, role, lastError, tc.next, podWaitText)
				}
				if since := awaitsPodSince(t, tx, id); since != nil {
					t.Fatalf("the start of %s that EnqueueStart wrote waits for its pod from %s, want no wait", tc.next, since)
				}
				waiting, err := records.StartsWaitingForPodSince(ctx, tx, "LEGION")
				if err != nil {
					t.Fatalf("list the starts that wait for their pod: %v", err)
				}
				if len(waiting[podWaitIssue]) != 0 {
					t.Fatalf("the starts of %s that wait for their pod = %+v, want none", podWaitIssue, waiting[podWaitIssue])
				}
			})
		})
	}
}

func TestOwedStartsProjectsItsRunFenceWithoutLosingStaleRowsOrQueueMetadata(t *testing.T) {
	t.Parallel()
	ctx, st, records := context.Background(), migratedStore(t), NewStore()
	const key = "LEGION-208"
	const tester claim.Token = "legion-legion-legion-208-tester"
	inTx(t, st, func(tx pgx.Tx) {
		issue := seedAt(t, tx, issueFixture(key), phase.Testing)
		base := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
		var ids, marks []int64
		var times []time.Time
		for i, tc := range []struct {
			name       string
			claim      claim.Token
			task       string
			generation uint64
			phase      phase.Phase
			stands     bool
		}{
			{"current", tester, "default", issue.Generation, phase.Testing, true},
			{"stale generation", tester, "default", issue.Generation - 1, phase.Testing, false},
			{"another task", tester, "missing-task", issue.Generation, phase.Testing, false},
			{"an ended run", "legion-legion-legion-208-implementer", "default", issue.Generation, phase.Implementing, false},
		} {
			row, err := NewOutboxRow(key, SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleTester, Claim: tc.claim,
				Generation: tc.generation, Phase: tc.phase, PlanTask: tc.task, Task: tc.name, NeedsSlot: true}, base)
			must(t, err)
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			var mark int64
			var created time.Time
			must(t, tx.QueryRow(ctx, `update outbox set lease_token = 'expired-lane', lease_until = now() - interval '1 hour'
				where id = $1 returning write_mark, created_at`, id).Scan(&mark, &created))
			ids, marks, times = append(ids, id), append(marks, mark), append(times, created)
			owed, err := records.OwedStarts(ctx, tx, "LEGION")
			must(t, err)
			if len(owed) != i+1 {
				t.Fatalf("OwedStarts dropped a stale row: %+v, want all %d queued rows", owed, i+1)
			}
			for j, got := range owed {
				if got.ID != ids[j] || got.WriteMark != marks[j] || !got.CreatedAt.Equal(times[j]) || got.LeaseToken != "expired-lane" {
					t.Fatalf("row %d projects %+v, want FIFO id %d, write mark %d, created %s and its expired lease", j, got, ids[j], marks[j], times[j])
				}
			}
			got := owed[i]
			if got.Claim != tc.claim || got.Stands != tc.stands {
				t.Fatalf("%s projects claim %s, stands %t; want %s, stands %t", tc.name, got.Claim, got.Stands, tc.claim, tc.stands)
			}
		}
	})
}

func TestAStartOverALapsedOwedRowTakesItFromItsLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-910"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Implementing)
		must(t, records.Enqueue(ctx, tx, owedStartRow(t, issue, "Implement the change.")))
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'lane', lease_until = now() - interval '1 hour'
			where issue = $1 and kind = 'supervise'`, issue); err != nil {
			t.Fatalf("lapse the lease: %v", err)
		}
		var lapsed int64
		if err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue).Scan(&lapsed); err != nil {
			t.Fatalf("read the lapsed row: %v", err)
		}
		must(t, records.EnqueueStart(ctx, tx, owedStartRow(t, issue, "Implement the change again.")))
		var id int64
		var token string
		var until *time.Time
		if err := tx.QueryRow(ctx, `select id, lease_token, lease_until from outbox
			where issue = $1 and kind = 'supervise'`, issue).Scan(&id, &token, &until); err != nil {
			t.Fatalf("read the start the issue owes: %v", err)
		}
		if id == lapsed {
			t.Fatalf("the later task is on row %d, the very row the lapsed lane holds: that lane can renew its lease, deliver the earlier task and delete the later one", id)
		}
		if token != "" || until != nil {
			t.Fatalf("the start the issue owes carries lease %q until %v, want none: no lane holds a row nobody has claimed", token, until)
		}
	})
}

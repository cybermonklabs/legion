package record_test

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// owedStartRow is a worker start that waits for its issue's admission slot, as a transition
// writes one (workflow.StartOrOwe): the row the waiting line orders on and the repair finishes.
func owedStartRow(t *testing.T, issue string, task string) OutboxRow {
	t.Helper()
	row, err := NewOutboxRow(issue, SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: 1, Task: task, NeedsSlot: true}, time.Now().UTC())
	if err != nil {
		t.Fatalf("build the owed start of %s: %v", issue, err)
	}
	return row
}

// A lease that has lapsed is not a lane holding the row. The outbox's own due predicate reads it
// that way — a row is due again once lease_until has passed — and only a finished delivery takes
// the row away, so a start whose lane died is still the start its issue is owed.
//
// Both readers of that row have to agree with the outbox about it. record.Store.OwedStarts is
// what puts the issue in the waiting line's first part, and record.Store.EnqueueStart is what
// takes the row out when a second transition before the slot writes its own start in its place;
// a row neither of them can see is a start nothing delivers and nothing takes out: the issue
// stands in no part of the line, and admission's repair (finishFencedStarts) walks the same
// read.
func TestALapsedLeaseLeavesTheStartOwedAndItsRowTakenOutByTheNextStart(t *testing.T) {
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

// The other half of the same rule: a row a lane takes while the start is written must keep the
// task the lane is about to deliver. EnqueueStart picks the row in a sub-select, which reads the
// row as it stood before the lane's claim, and so tests the lease again in the delete's own
// where clause: without that test the delete would land on a row the lane now holds, the lane
// would deliver the earlier task while the phases row already names the later entry, and the
// worker's completion of it would be refused.
func TestEnqueueStartLeavesARowALaneTakesWhileItRuns(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-208"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Implementing)
		must(t, records.Enqueue(ctx, tx, owedStartRow(t, issue, "Implement the change.")))
	})

	// The lane's claim, in a transaction of its own that has not committed yet.
	lane, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the lane's transaction: %v", err)
	}
	if _, err := lane.Exec(ctx, `update outbox set lease_token = 'lane', lease_until = now() + interval '1 hour'
		where issue = $1 and kind = 'supervise'`, issue); err != nil {
		t.Fatalf("take the lease: %v", err)
	}

	// The transition's start, which reads the row before that claim and writes after it.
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
	// The start reaches the lane's row lock and waits there; the lane then commits.
	time.Sleep(500 * time.Millisecond)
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

// An issue owing two starts has the older of the two taken out, however their ids run.
//
// It owes two when a transition met the first under a live lease and wrote its own beside it
// (workflow.StartOrOwe), and that first lease then lapsed. Each start is a row of its own
// carrying the taken-out row's creation time, so an issue's rows no longer run in creation order
// by id: a start written over the older row takes an id above the younger one's. Chosen by id,
// the younger row would be taken out next and the older wait on carrying a task nothing replaces
// again, which is the row the waiting line puts the issue in the line by (Waiting, OwedStarts)
// and the row admission's repair reads first.
func TestEnqueueStartTakesTheOlderOfTwoOwedRows(t *testing.T) {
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

		// The first start takes the older row and leaves an id above the younger's.
		must(t, records.EnqueueStart(ctx, tx, owedStartRow(t, issue, "Implement it again.")))

		// The second must take that row, the oldest row the issue owes, and not the younger one
		// standing below it in id.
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

// A start written in place of an owed start keeps where the owed start's working copy starts
// (SuperviseRequest.StartAt) when it names no place of its own, serves the same generation and
// does not need to keep its existing working copy. The owed row is a next change's first start,
// waiting behind the issue's branch row. The replacement must still start on that branch unless
// it names a place of its own or must leave the existing working copy alone. An owed row of
// another generation or one that names no place gives none.
func TestAStartThatReplacesAnOwedStartKeepsItsStartAtTheBranch(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const generation = 4
	ciFix := &CIFixStart{Repo: "acme/widgets", Head: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Checks: []string{"test"}}
	for _, tc := range []struct {
		name           string
		issue          string
		owedGeneration uint64
		owed, start    *StartAt
		ciFix          *CIFixStart
		noAdopt        bool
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
		// Both rows of the fix have ciFix so the replacement reaches the inheritance decision.
		{name: "a CI fix keeps its existing working copy", issue: "LEGION-305", owedGeneration: generation,
			owed: &StartAt{Bookmark: "legion/LEGION-305", Base: "main"}, ciFix: ciFix, noAdopt: true},
		{name: "a CI recheck keeps its existing working copy", issue: "LEGION-306", owedGeneration: generation,
			owed: &StartAt{Bookmark: "legion/LEGION-306", Base: "main"}, noAdopt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				issue := issueFixture(tc.issue)
				issue.Generation = generation
				seedAt(t, tx, issue, phase.Implementing)
				now := time.Now().UTC()
				start := SuperviseRequest{Op: "start", Tree: tc.issue, Role: claim.RoleImplementer,
					Phase: phase.Implementing, PlanTask: "default", Generation: tc.owedGeneration,
					NeedsSlot: true, Task: "Implement the change.", StartAt: tc.owed, CIFix: tc.ciFix}
				owed, err := NewOutboxRow(tc.issue, start, now)
				must(t, err)
				owedID, err := records.EnqueueID(ctx, tx, owed)
				must(t, err)

				start.Task, start.Generation, start.StartAt, start.NoAdopt = "Implement the change again.", generation, tc.start, tc.noAdopt
				replacement, err := NewOutboxRow(tc.issue, start, now)
				must(t, err)
				must(t, records.EnqueueStart(ctx, tx, replacement))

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
					if row.ID == owedID {
						t.Fatalf("the owed start %d of %s was not replaced", owedID, tc.issue)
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

// owedEffectStartRow is an owed worker start of issue's implementer at generation 4 handing the
// work of entry, which carries the workflow core's owed effect (SuperviseRequest.OwedEffect, with
// its obligation) where effect is above 0.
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

// A start written in place of an owed start of the same task, role, phase, generation and entry,
// which carries no owed effect of its own, keeps the workflow core's owed effect the replaced start
// carried (SuperviseRequest.OwedEffect, Obligation, ObligationGeneration): three writers write a
// start over the one owed while they send the same run's entry again (the engine's restart, the
// boot's resume and the silence repair), and the outbox tells the core a start was delivered only
// by the effect its row carries, so a replacement that dropped it left the core owing a start whose
// delivery no claim would ever report, which the core then reads as the live start of that step.
//
// The controls: a start of another entry keeps no effect of the replaced one, and a start that
// carries an effect of its own keeps its own.
func TestAStartThatReplacesAnOwedStartOfTheSameEntryKeepsItsOwedEffect(t *testing.T) {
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

// A start written over a row whose start waits for its issue's pod carries none of that wait: the
// wait is the row's awaits_pod_since, which the replaced start's try recorded (RetryOutbox) and
// EnqueueStart copies nothing of, so no start of the issue reads as waiting for its pod until a
// try of the new start waits, whichever role it starts. The replaced row's last error rides over
// as every replaced row's does, so the start written carries the text of the checker's wait,
// which no reader decides on (pods.StartWaitsForPodSQL). The control is EnqueueStart copying the
// column.
func TestEnqueueStartCopiesNoWaitForThePodToTheRowItWrites(t *testing.T) {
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

// OwedStarts projects the task/run fence without dropping rows admission must finish.
// The projection must leave each row's FIFO, write mark and expired lease identity intact.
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
			// EnqueueID stamps created_at itself, so the row's stored time is read back here.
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

// A lane whose lease lapsed may be slow rather than dead, and every move it has left is matched
// on the row it holds: it renews by the token alone, and finishes the row by the id and the
// token. So a start written in place of a lapsed row takes that row out from under it. Left in
// place, that lane could renew, deliver the earlier task it had already read, and then finish
// the row now carrying the later one — deleting the later task with nothing to re-place it.
func TestAStartOverALapsedOwedRowTakesItFromItsLane(t *testing.T) {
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

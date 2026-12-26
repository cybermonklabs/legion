package record

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestGoalCheckPersistsAtMicrosecondPrecision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	root := issueFixture("LEGION-801")
	opened := time.Unix(1000, 123456789).UTC()
	goal := GoalCheck{Issue: root.Key, Opening: "LEGION-801:3:1000123456", Generation: root.Generation,
		OpenedAt: opened, DueAt: opened.Add(time.Hour)}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, phase.Admitted)
		got, err := records.GoalCheckOf(ctx, tx, root.Key)
		must(t, err)
		if got != nil {
			t.Fatalf("before put: goal = %+v, want none", got)
		}
		must(t, records.PutGoalCheck(ctx, tx, goal))
	})

	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.GoalCheckOf(ctx, tx, root.Key)
		must(t, err)
		if got == nil || got.Issue != goal.Issue || got.Opening != goal.Opening || got.Generation != goal.Generation ||
			!got.OpenedAt.Equal(time.Unix(1000, 123456000)) || !got.DueAt.Equal(time.Unix(4600, 123456000)) {
			t.Fatalf("stored goal = %+v, want the same opening and generation with microsecond times", got)
		}
		got.DueAt = got.DueAt.Add(time.Hour + 987*time.Nanosecond)
		must(t, records.PutGoalCheck(ctx, tx, *got))
		other := *got
		other.Opening = "different-opening"
		if err := records.PutGoalCheck(ctx, tx, other); err == nil {
			t.Fatal("replaced a standing opening without ending it")
		}
		goals, err := records.GoalChecks(ctx, tx, root.Project)
		must(t, err)
		if read := goals[root.Key]; len(goals) != 1 || read.Opening != goal.Opening || read.Generation != goal.Generation ||
			!read.OpenedAt.Equal(time.Unix(1000, 123456000)) || !read.DueAt.Equal(time.Unix(8200, 123456000)) {
			t.Fatalf("goals after reschedule = %+v, want the same opening due at 8200.123456", goals)
		}
	})
}

func TestGoalCheckLookupFencesALeaseAcrossAPause(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	root := issueFixture("LEGION-804")
	at := time.Now().UTC().Truncate(time.Microsecond)
	goal := GoalCheck{Issue: root.Key, Opening: "LEGION-804:3:1", Generation: root.Generation, OpenedAt: at, DueAt: at.Add(time.Hour)}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, phase.Admitted)
		must(t, records.PutGoalCheck(ctx, tx, goal))
		_, err := tx.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, by_session, reason)
			values ('OTHER', $1, 'operator', '', 'pause')`, at)
		must(t, err)
		available, err := records.GoalCheckOf(ctx, tx, root.Key)
		must(t, err)
		if available == nil || available.Opening != goal.Opening {
			t.Fatalf("another project's pause hid the goal: %+v", available)
		}
		_, err = tx.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, by_session, reason)
			values ($1, $2, 'operator', '', 'pause')`, root.Project, at)
		must(t, err)
		available, err = records.GoalCheckOf(ctx, tx, root.Key)
		must(t, err)
		if available != nil {
			t.Fatalf("the paused opening still passes the delivery fence: %+v", available)
		}
		kept, err := records.GoalChecks(ctx, tx, root.Project)
		must(t, err)
		if kept[root.Key].Opening != goal.Opening {
			t.Fatalf("the pause did not retain the opening for cancellation on resume: %+v", kept)
		}
	})
}

func TestGoalCheckEndRetainsNoticesForTheirOwnFinish(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		a, b, other := issueFixture("LEGION-801"), issueFixture("LEGION-802"), issueFixture("LEGION-803")
		other.Project = "OTHER"
		var now time.Time
		must(t, tx.QueryRow(ctx, `select now()`).Scan(&now))
		due := now.Add(time.Hour)
		const opening, stale = "opening", "stale-opening"
		for _, root := range []Issue{a, b, other} {
			seedAt(t, tx, root, phase.Admitted)
			must(t, records.PutGoalCheck(ctx, tx, GoalCheck{Issue: root.Key, Opening: opening, Generation: root.Generation,
				OpenedAt: now, DueAt: due}))
		}
		timer := GoalCheckDue{Opening: opening, DueAt: due}
		notice := Notice{Kind: GoalCheckNotice, Role: claim.RoleArchitect, GoalCheck: &NoticeGoalCheck{Opening: opening}}
		queue := func(issue string, payload OutboxPayload, lease *time.Time) int64 {
			t.Helper()
			row, err := NewOutboxRow(issue, payload, due)
			must(t, err)
			if lease != nil {
				row.LeaseToken = "lease"
				row.LeaseUntil = lease
			}
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			return id
		}
		later := now.Add(time.Minute)
		enumerate := func(want ...int64) {
			t.Helper()
			rows, err := tx.Query(ctx, `select id from outbox order by id`)
			must(t, err)
			got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
			must(t, err)
			if !slices.Equal(got, want) {
				t.Fatalf("queued ids = %v, want %v", got, want)
			}
		}
		pending := func(key, opening string, want bool) {
			t.Helper()
			got, err := records.GoalCheckNoticePending(ctx, tx, key, opening, 0)
			must(t, err)
			if got != want {
				t.Fatalf("notice pending for %s (%s) = %t, want %t", key, opening, got, want)
			}
		}
		noLease := queue(a.Key, timer, nil)
		lapsed := queue(a.Key, notice, &now)
		leasedTimer := queue(a.Key, timer, &later)
		otherOpeningTimer := queue(a.Key, GoalCheckDue{Opening: stale, DueAt: due}, nil)
		otherOpeningNotice := queue(a.Key, Notice{Kind: GoalCheckNotice, Role: claim.RoleArchitect,
			GoalCheck: &NoticeGoalCheck{Opening: stale}}, nil)
		unrelated := queue(a.Key, Notice{Kind: "task-stopped", Role: claim.RoleArchitect}, nil)
		secondDue := queue(b.Key, timer, &now)
		secondNotice := queue(b.Key, notice, nil)
		leasedNotice := queue(b.Key, notice, &later)
		otherProject := queue(other.Key, timer, nil)
		enumerate(noLease, lapsed, leasedTimer, otherOpeningTimer, otherOpeningNotice, unrelated, secondDue, secondNotice, leasedNotice, otherProject)
		pending(a.Key, opening, true)
		pending(other.Key, opening, false)

		ended := func(want []EndedGoalNotice, notices []EndedGoalNotice, err error) {
			t.Helper()
			must(t, err)
			if !slices.Equal(notices, want) {
				t.Fatalf("ended goal-check notices = %+v, want %+v", notices, want)
			}
		}
		notices, err := records.EndGoalCheck(ctx, tx, a.Key)
		ended([]EndedGoalNotice{{Row: lapsed, Issue: a.Key, Opening: opening}}, notices, err)
		notices, err = records.EndGoalCheck(ctx, tx, a.Key)
		ended(nil, notices, err)
		enumerate(lapsed, leasedTimer, otherOpeningTimer, otherOpeningNotice, unrelated, secondDue, secondNotice, leasedNotice, otherProject)
		pending(a.Key, opening, false)
		pending(a.Key, stale, true)
		goals, err := records.GoalChecks(ctx, tx, a.Project)
		must(t, err)
		if len(goals) != 1 || goals[b.Key].Opening != opening {
			t.Fatalf("goals after ending %s = %+v, want %s alone", a.Key, goals, b.Key)
		}

		notices, err = records.EndGoalChecksOfProject(ctx, tx, a.Project)
		ended([]EndedGoalNotice{{Row: secondNotice, Issue: b.Key, Opening: opening}, {Row: leasedNotice, Issue: b.Key, Opening: opening}}, notices, err)
		enumerate(lapsed, leasedTimer, otherOpeningTimer, otherOpeningNotice, unrelated, secondNotice, leasedNotice, otherProject)
		pending(b.Key, opening, false)
		for _, id := range []int64{lapsed, secondNotice, leasedNotice} {
			state, err := records.OutboxSendState(ctx, tx, id, "lease")
			must(t, err)
			if !state.Ended || state.EndStops(now) == nil {
				t.Fatalf("cancelled notice row %d can still send: %+v", id, state)
			}
		}
		goals, err = records.GoalChecks(ctx, tx, a.Project)
		must(t, err)
		if len(goals) != 0 {
			t.Fatalf("goals after ending project %s = %+v, want none", a.Project, goals)
		}
		goals, err = records.GoalChecks(ctx, tx, other.Project)
		must(t, err)
		if len(goals) != 1 || goals[other.Key].Opening != opening {
			t.Fatalf("goals of untouched project %s = %+v, want %s alone", other.Project, goals, other.Key)
		}
		return nil
	}))
}

func TestAnEndedGoalCheckCopyDoesNotHoldItsOpeningPending(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	root := issueFixture("LEGION-805")
	must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		seedAt(t, tx, root, phase.Implementing)
		now := time.Now().UTC().Truncate(time.Microsecond)
		due := now.Add(time.Hour)
		goal := GoalCheck{Issue: root.Key, Opening: "opening", Generation: root.Generation, OpenedAt: now, DueAt: due}
		must(t, records.PutGoalCheck(ctx, tx, goal))
		notice := Notice{Kind: GoalCheckNotice, Role: claim.RoleArchitect, ResendOf: 7,
			GoalCheck: &NoticeGoalCheck{Opening: goal.Opening}}
		row, err := NewOutboxRow(root.Key, notice, due)
		must(t, err)
		id, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		first := `{"message":"goal-check on LEGION-805","payload":"{\"kind\":\"goal-check\",\"role\":\"architect\",\"goalCheck\":{\"opening\":\"opening\"}}","dedupe_key":"original-key","answer":"sending","sent_at":"` + now.Format(time.RFC3339Nano) + `"}`
		_, err = tx.Exec(ctx, `update outbox set first_publish = $2::jsonb where id = $1`, id, first)
		must(t, err)
		ended, err := records.EndGoalCheck(ctx, tx, root.Key)
		must(t, err)
		if len(ended) != 1 || ended[0].Row != id {
			t.Fatalf("cancelled goal notices = %+v, want copy row %d", ended, id)
		}
		pending, err := records.GoalCheckNoticePending(ctx, tx, root.Key, goal.Opening, 0)
		must(t, err)
		if pending {
			t.Fatal("an ended retained copy holds its opening pending")
		}
		state, err := records.OutboxSendState(ctx, tx, id, "")
		must(t, err)
		var next time.Time
		must(t, tx.QueryRow(ctx, `select next_at from outbox where id = $1`, id).Scan(&next))
		if !state.Ended || state.Answer != AnswerUnknown || state.EndStops(now) != nil || !next.Equal(due) {
			t.Fatalf("cancelled unknown copy state %+v at %s, want recovery on its original schedule %s", state, next, due)
		}
		notice.ResendOf = 0
		fresh, err := NewOutboxRow(root.Key, notice, due)
		must(t, err)
		must(t, records.Enqueue(ctx, tx, fresh))
		pending, err = records.GoalCheckNoticePending(ctx, tx, root.Key, goal.Opening, 0)
		must(t, err)
		if !pending {
			t.Fatal("a live notice of the same opening was hidden with the ended copy")
		}
		return nil
	}))
}

func TestGoalCheckPayloadFencesTheOpening(t *testing.T) {
	t.Parallel()
	due := time.Unix(1000, 123456789).UTC()
	const key, opening = "LEGION-801", "LEGION-801:3:1000123456"
	timer, err := NewOutboxRow(key, GoalCheckDue{Opening: opening, DueAt: due}, due)
	must(t, err)
	decoded, err := DecodeOutboxPayload(timer)
	must(t, err)
	wake, ok := decoded.(GoalCheckDue)
	want := time.Unix(1000, 123456000)
	if !ok || wake.Opening != opening || !wake.DueAt.Equal(want) || !timer.NextAt.Equal(want) {
		t.Fatalf("stored timer = %+v at %s, want %s at %s", decoded, timer.NextAt, opening, want)
	}
	outbox, err := NewOutboxRow(key, Notice{Kind: GoalCheckNotice, Role: claim.RoleArchitect, GoalCheck: &NoticeGoalCheck{Opening: opening}}, due)
	must(t, err)
	decoded, err = DecodeOutboxPayload(outbox)
	must(t, err)
	notice, ok := decoded.(Notice)
	if !ok || notice.Kind != GoalCheckNotice || notice.GoalCheck == nil || notice.GoalCheck.Opening != opening {
		t.Fatalf("stored notice = %+v, want a goal check for %s", decoded, opening)
	}

	for _, tc := range []struct {
		name    string
		payload OutboxPayload
	}{
		{"no timer opening", GoalCheckDue{DueAt: due}},
		{"no due time", GoalCheckDue{Opening: opening}},
		{"no notice opening", Notice{Kind: GoalCheckNotice, Role: claim.RoleArchitect}},
		{"empty notice opening", Notice{Kind: GoalCheckNotice, Role: claim.RoleArchitect, GoalCheck: &NoticeGoalCheck{}}},
		{"another notice kind", Notice{Kind: "task-stopped", Role: claim.RoleArchitect, GoalCheck: &NoticeGoalCheck{Opening: opening}}},
		{"worker notice", Notice{Kind: GoalCheckNotice, Role: claim.RoleImplementer, GoalCheck: &NoticeGoalCheck{Opening: opening}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewOutboxRow(key, tc.payload, due); err == nil {
				t.Fatalf("accepted invalid payload: %+v", tc.payload)
			}
		})
	}

	for _, row := range []OutboxRow{
		{Issue: key, Kind: OutboxKindGoalCheckDue, Payload: []byte(`{"opening":"opening"}`)},
		{Issue: key, Kind: OutboxKindNotice, Payload: []byte(`{"kind":"goal-check","role":"architect"}`)},
		{Issue: key, Kind: OutboxKindControllerNotice, Payload: []byte(`{"kind":"tick","goalCheck":{"opening":"opening"}}`)},
	} {
		if _, err := DecodeOutboxPayload(row); err == nil {
			t.Errorf("accepted invalid stored %s payload: %s", row.Kind, row.Payload)
		}
	}
}

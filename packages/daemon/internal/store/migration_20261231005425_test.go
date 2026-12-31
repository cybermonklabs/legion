package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const intakeReconciledVersion = 20261231005425

const intakeReconciledRelease = "the release that closes a native issue's replayed give-up as reconciled"

// closeGiveUp writes a give-up of stream sequence seq that a replay closed how.
func closeGiveUp(st *Store, seq int, how string) error {
	_, err := st.Pool().Exec(context.Background(), fmt.Sprintf(`insert into intake_failures (project, consumer, subject, stream_seq, stored_at, payload,
		first_failed_at, updated_at, deliveries, given_up_at, give_up_reason, closed_at, closed_how, closed_by)
		values ('LEGION', 'legion-go-LEGION-dispatch', 'notifications.dispatch.issue.LEGION-1.issue.updated', %d,
		'2026-12-31T00:00:00Z', '\x00ff'::bytea, '2026-12-31T00:00:00Z', '2026-12-31T00:00:00Z', 1,
		'2026-12-31T00:00:01Z', 'did not end', '2026-12-31T00:00:02Z', $1, 'operator')`, seq), how)
	return err
}

func refusedByClosedHow(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514" && pgErr.ConstraintName == "intake_failures_closed_how"
}

func TestTheIntakeReconciledMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, intakeReconciledVersion-1)
	if err := closeGiveUp(st, 1, "applied"); err != nil {
		t.Fatalf("the release before closes a give-up as applied: %v", err)
	}
	if err := closeGiveUp(st, 2, "reconciled"); !refusedByClosedHow(err) {
		t.Fatalf("a give-up closed as reconciled before the migration = %v, want intake_failures_closed_how to refuse it (23514)", err)
	}
	wayBack := wayBackOf(t, intakeReconciledVersion, intakeReconciledRelease)

	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, intakeReconciledVersion, wayBack)
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
	if err := closeGiveUp(st, 2, "reconciled"); err != nil {
		t.Fatalf("a give-up closed as reconciled after the migration: %v", err)
	}
	if err := closeGiveUp(st, 3, "replayed"); !refusedByClosedHow(err) {
		t.Fatalf("a give-up closed an unknown way after the migration = %v, want intake_failures_closed_how to refuse it (23514)", err)
	}

	if err := runWayBack(t, st, wayBack); err != nil {
		t.Fatalf("the way back over a give-up closed as reconciled: %v", err)
	}
	if got := rowsAsText(t, st, `select stream_seq || ' ' || closed_how from intake_failures order by stream_seq`); !slices.Equal(got, []string{"1 applied"}) {
		t.Fatalf("intake_failures after the way back = %q, want only the give-up the release before closed", got)
	}
	if err := closeGiveUp(st, 2, "reconciled"); !refusedByClosedHow(err) {
		t.Fatalf("a give-up closed as reconciled after the way back = %v, want intake_failures_closed_how to refuse it (23514)", err)
	}
}

func TestABrokenWayBackOfTheIntakeReconciledMigrationIsSeen(t *testing.T) {
	t.Parallel()
	extra, missing := brokenWayBack(t, intakeReconciledVersion, intakeReconciledRelease,
		"alter table intake_failures drop constraint intake_failures_closed_how;\nalter table intake_failures add constraint intake_failures_closed_how check (\n"+
			"  (closed_at is null and closed_how is null)\n  or (closed_at is not null and closed_how is not null\n"+
			"    and closed_how in ('applied', 'already applied', 'no fact', 'discarded')));\n")
	isClosedHow := func(line string) bool {
		return strings.HasPrefix(line, "constraint intake_failures.intake_failures_closed_how ")
	}
	if !slices.ContainsFunc(extra, isClosedHow) || !slices.ContainsFunc(missing, isClosedHow) {
		t.Fatalf("the broken way back left %q beside the database before it and lacks %q, want intake_failures_closed_how reported both ways", extra, missing)
	}
}

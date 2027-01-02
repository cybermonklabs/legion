package record

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestARowKeepsItsFirstPublishUntilItIsGone(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	const issue = "LEGION-301"
	queue := func(artifact string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue,
				Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: artifact}}}, now))
		})
	}
	var id int64
	claim := func(at time.Time) OutboxRow {
		t.Helper()
		var claimed OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var ok bool
			var err error
			claimed, ok, err = records.ClaimRow(ctx, tx, id, at, time.Minute)
			must(t, err)
			if !ok {
				t.Fatalf("outbox row %d was not claimable at %s", id, at)
			}
		})
		return claimed
	}
	keep := func(lease string, first FirstPublish) (FirstPublish, error) {
		t.Helper()
		var kept FirstPublish
		var err error
		inTx(t, st, func(tx pgx.Tx) { kept, err = records.KeepFirstPublish(ctx, tx, id, lease, first, nil) })
		return kept, err
	}
	read := func() OutboxRow {
		t.Helper()
		row, err := scanOutbox(st.Pool().QueryRow(ctx, `select `+outboxColumns+` from outbox where id = $1`, id))
		must(t, err)
		return row
	}

	queue("artifact-spec-1")
	must(t, st.Pool().QueryRow(ctx, `select id from outbox where issue = $1`, issue).Scan(&id))
	first := FirstPublish{Message: "design gates of LEGION-301 <spec> é", Payload: `{"reason":"a \u003cb\u003e, é and \u2028"}`,
		DedupeKey: OutboxKey(id)}
	later := FirstPublish{Message: "design gates of LEGION-301, read again", Payload: `{"reason":"another text"}`, DedupeKey: OutboxKey(id)}

	run := claim(now)
	if run.FirstPublish != nil {
		t.Fatalf("a row no publish was attempted for keeps %+v, want none", *run.FirstPublish)
	}
	if kept, err := keep(run.LeaseToken, first); err != nil || kept != first {
		t.Fatalf("the first keep = %+v, %v; want %+v", kept, err, first)
	}
	if kept, err := keep(run.LeaseToken, later); err != nil || kept != first {
		t.Fatalf("a second keep under the same lease = %+v, %v; want the first publish %+v kept as it was", kept, err, first)
	}
	if _, err := keep("another-lease", later); !errors.Is(err, ErrOutboxLeaseLost) {
		t.Fatalf("a keep under a lease that does not hold the row = %v, want ErrOutboxLeaseLost", err)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RetryOutbox(ctx, tx, id, run.LeaseToken, now, "the listener answered 503", nil))
	})
	again := claim(now)
	if again.FirstPublish == nil || *again.FirstPublish != first {
		t.Fatalf("the claim after the retry reads the first publish %+v, want %+v byte for byte", again.FirstPublish, first)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.NoteOutboxRefusal(ctx, tx, id, again.LeaseToken, false))
		must(t, records.RetryOutbox(ctx, tx, id, again.LeaseToken, now, "the listener refused the publish", nil))
	})
	counted := claim(now)
	if counted.FirstPublish != nil || counted.Refusals != 1 {
		t.Fatalf("the claim after a counted refusal reads the first publish %+v and %d refusals, want none and 1", counted.FirstPublish, counted.Refusals)
	}
	next := FirstPublish{Message: later.Message, Payload: later.Payload, DedupeKey: AfterRefusals(OutboxPublishKey(id, counted.CreatedAt), 1)}
	if kept, err := keep(counted.LeaseToken, next); err != nil || kept != next {
		t.Fatalf("the keep under the key after the refusal = %+v, %v; want %+v", kept, err, next)
	}

	queue("artifact-spec-2")
	inTx(t, st, func(tx pgx.Tx) { must(t, records.FinishOutbox(ctx, tx, id, counted.LeaseToken)) })
	if freed := read(); freed.LeaseToken != "" || freed.FirstPublish != nil {
		t.Fatalf("the row queued again during its run, after the run's finish, is leased %q and keeps %+v, want it free with no first publish",
			freed.LeaseToken, freed.FirstPublish)
	}

	last := claim(now)
	inTx(t, st, func(tx pgx.Tx) { must(t, records.FinishLeasedOutbox(ctx, tx, id, last.LeaseToken)) })
	if _, err := keep(last.LeaseToken, first); !errors.Is(err, ErrOutboxLeaseLost) {
		t.Fatalf("a keep for a row that is gone = %v, want ErrOutboxLeaseLost", err)
	}
}

func TestAFreshFirstPublishKeepsWhetherItWithholdsTheKeptApproval(t *testing.T) {
	t.Parallel()
	const failMark = `create function fail_withheld_mark() returns trigger language plpgsql as $$
		begin raise exception 'the withheld mark is not written'; end $$;
		create trigger fail_withheld_mark before insert on processed_events for each row
		when (new.source = 'kept-approval-withheld') execute function fail_withheld_mark()`
	candidate := FirstPublish{Message: "a catch-up that names the approval", Payload: `{"decided":"version 9"}`, DedupeKey: "legion-outbox:1:r1"}
	earlier := FirstPublish{Message: "a catch-up that withholds the approval", Payload: `{"decided":"the ask"}`, DedupeKey: "legion-outbox:1"}
	for _, tc := range []struct {
		name     string
		marks    []string
		pinned   *FirstPublish
		stale    bool
		failMark bool
		withheld bool
		wantErr  bool
		wantPin  *FirstPublish
		wantMark bool
	}{
		{name: "a fresh pin that withholds marks it", withheld: true, wantPin: &candidate, wantMark: true},
		{name: "a fresh pin that names the approval forgets the mark of an earlier composition",
			marks: []string{KeptApprovalWithheldSource}, wantPin: &candidate},
		{name: "a fresh pin of a told catch-up keeps the mark its telling read",
			marks: []string{KeptToldSource, KeptApprovalWithheldSource}, wantPin: &candidate, wantMark: true},
		{name: "a fresh pin of a told catch-up marks nothing", marks: []string{KeptToldSource}, withheld: true, wantPin: &candidate},
		{name: "a standing pin wins and keeps its mark", marks: []string{KeptApprovalWithheldSource}, pinned: &earlier,
			wantPin: &earlier, wantMark: true},
		{name: "a standing pin of equal bytes wins and keeps its mark", pinned: &candidate, withheld: true, wantPin: &candidate},
		{name: "a stale lease pins nothing and keeps the mark", marks: []string{KeptApprovalWithheldSource}, stale: true,
			wantErr: true, wantMark: true},
		{name: "a failed mark write keeps no pin", failMark: true, withheld: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: "LEGION-303",
					Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact-spec-1"}}}, now))
			})
			var id int64
			must(t, st.Pool().QueryRow(ctx, `select id from outbox where issue = $1`, "LEGION-303").Scan(&id))
			var run OutboxRow
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				run, _, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
				must(t, err)
			})
			key := OutboxKey(id)
			inTx(t, st, func(tx pgx.Tx) {
				for _, source := range tc.marks {
					_, err := records.MarkProcessed(ctx, tx, source, key)
					must(t, err)
				}
				if tc.pinned != nil {
					_, err := records.KeepFirstPublish(ctx, tx, id, run.LeaseToken, *tc.pinned, nil)
					must(t, err)
				}
			})
			if tc.failMark {
				_, err := st.Pool().Exec(ctx, failMark)
				must(t, err)
			}
			if tc.stale {
				inTx(t, st, func(tx pgx.Tx) {
					_, claimed, err := records.ClaimRow(ctx, tx, id, now.Add(2*time.Minute), time.Minute)
					must(t, err)
					if !claimed {
						t.Fatal("UNKNOWN: the row was not claimed again after its lease lapsed")
					}
				})
			}
			var kept FirstPublish
			err := store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				kept, err = records.KeepFirstPublish(ctx, tx, id, run.LeaseToken, candidate, &Withholding{Key: key, Withheld: tc.withheld})
				return err
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("the keep answered %v, want an error: %t", err, tc.wantErr)
			}
			if err == nil && kept != *tc.wantPin {
				t.Fatalf("the keep answered %+v, want %+v", kept, *tc.wantPin)
			}
			row, err := scanOutbox(st.Pool().QueryRow(ctx, `select `+outboxColumns+` from outbox where id = $1`, id))
			must(t, err)
			if (row.FirstPublish == nil) != (tc.wantPin == nil) || row.FirstPublish != nil && *row.FirstPublish != *tc.wantPin {
				t.Fatalf("the row keeps the first publish %+v, want %+v", row.FirstPublish, tc.wantPin)
			}
			var withheld bool
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				withheld, err = records.Processed(ctx, tx, KeptApprovalWithheldSource, key)
				must(t, err)
			})
			if withheld != tc.wantMark {
				t.Fatalf("the withheld mark of %s stands: %t, want %t", key, withheld, tc.wantMark)
			}
		})
	}
}

// The count of a refused or taken attempt is fenced on the run's lease, as every write of a run is:
// a run whose lease lapsed, after another run claimed the row, counts nothing and leaves the first
// publish the row keeps, since its count would move the next attempt's key and drop the bytes
// another run is sending. Under the lease that holds the row the count rises once and drops them.
func TestACountUnderALeaseThatNoLongerHoldsTheRowCountsNothing(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	const issue = "LEGION-302"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue,
			Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact-spec-1"}}}, now))
	})
	var id int64
	must(t, st.Pool().QueryRow(ctx, `select id from outbox where issue = $1`, issue).Scan(&id))
	claim := func(at time.Time) OutboxRow {
		t.Helper()
		var claimed OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var ok bool
			var err error
			claimed, ok, err = records.ClaimRow(ctx, tx, id, at, time.Minute)
			must(t, err)
			if !ok {
				t.Fatalf("outbox row %d was not claimable at %s", id, at)
			}
		})
		return claimed
	}
	read := func() OutboxRow {
		t.Helper()
		row, err := scanOutbox(st.Pool().QueryRow(ctx, `select `+outboxColumns+` from outbox where id = $1`, id))
		must(t, err)
		return row
	}
	stale := claim(now)
	first := FirstPublish{Message: "design gates of LEGION-302", Payload: `{"reason":"spec"}`, DedupeKey: OutboxPublishKey(id, stale.CreatedAt)}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.KeepFirstPublish(ctx, tx, id, stale.LeaseToken, first, nil)
		must(t, err)
	})
	holding := claim(now.Add(2 * time.Minute))
	if holding.LeaseToken == stale.LeaseToken {
		t.Fatalf("UNKNOWN: the claim after the lease lapsed kept the lease %q", holding.LeaseToken)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.NoteOutboxRefusal(ctx, tx, id, stale.LeaseToken, false)) })
	if row := read(); row.Refusals != 0 || row.FirstPublish == nil || *row.FirstPublish != first {
		t.Fatalf("after a count under the lapsed lease the row counts %d refusals and keeps %+v; want 0 and %+v", row.Refusals, row.FirstPublish, first)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.NoteOutboxRefusal(ctx, tx, id, holding.LeaseToken, false)) })
	if row := read(); row.Refusals != 1 || row.FirstPublish != nil {
		t.Fatalf("after a count under the holding lease the row counts %d refusals and keeps %+v; want 1 and none", row.Refusals, row.FirstPublish)
	}
}

func TestVerificationNoticeRetirementForgetsOnlyADefinitelyUnsentMark(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	const issue, source = "LEGION-301", "production-verification-ended/LEGION-301/acme/widgets/42/merge"
	now := time.Now().UTC()
	for _, tc := range []struct {
		name       string
		wantMark   bool
		wantReplay bool
	}{
		{name: "never attempted"},
		{name: "confirmed refusal"},
		{name: "publication undecided", wantMark: true, wantReplay: true},
		{name: "large publication undecided", wantMark: true, wantReplay: true},
		{name: "publication recorded", wantMark: true},
		{name: "confirmed refusal after an undecided publication", wantMark: true, wantReplay: true},
		{name: "new undecided publication after a refusal", wantMark: true, wantReplay: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			must(t, store.Transact(pg.InClass(t.Context(), pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				mark, older := tc.name+"/current", tc.name+"/older"
				fresh, err := records.MarkProcessed(ctx, tx, source, older)
				must(t, err)
				if !fresh {
					t.Fatal("the preceding mark was already present")
				}
				reason := "check needs a pass"
				if tc.name == "large publication undecided" {
					for range 256 {
						reason += " check-" + uuid.NewString()
					}
				}
				row, err := NewOutboxRow(issue, Notice{Kind: ProductionVerificationEndedNotice, Role: "architect", Reason: reason}, now)
				must(t, err)
				id, err := EnqueueMarkedVerificationNotice(ctx, tx, records, row, source, mark)
				must(t, err)
				run, ok, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
				must(t, err)
				if !ok {
					t.Fatalf("verification notice %d was not claimable", id)
				}
				first := FirstPublish{Message: "check needs a pass", Payload: string(row.Payload), DedupeKey: OutboxKey(id),
					Topic: "notifications.role.legion-legion-legion-301-architect"}
				if tc.name != "never attempted" {
					_, err := records.KeepFirstPublish(ctx, tx, id, run.LeaseToken, first, nil)
					must(t, err)
				}
				wantPublication := first
				switch tc.name {
				case "confirmed refusal", "confirmed refusal after an undecided publication":
					must(t, records.NoteOutboxRefusal(ctx, tx, id, run.LeaseToken, tc.wantMark))
				case "new undecided publication after a refusal":
					must(t, records.NoteOutboxRefusal(ctx, tx, id, run.LeaseToken, true))
					wantPublication.DedupeKey += ":r1"
					_, err := records.KeepFirstPublish(ctx, tx, id, run.LeaseToken, wantPublication, nil)
					must(t, err)
				case "publication recorded":
					recorded, err := AcceptRoleNotice(ctx, tx, run)
					must(t, err)
					if !recorded {
						t.Fatal("the receipt was not recorded")
					}
				}
				must(t, records.FinishOutbox(ctx, tx, id, "wrong-lease"))
				kept, err := records.Processed(ctx, tx, source, mark)
				must(t, err)
				if !kept {
					t.Fatal("the wrong lease removed the mark")
				}
				must(t, records.FinishLeasedOutbox(ctx, tx, id, run.LeaseToken))
				kept, err = records.Processed(ctx, tx, source, mark)
				must(t, err)
				keptOlder, err := records.Processed(ctx, tx, source, older)
				must(t, err)
				if kept != tc.wantMark || !keptOlder {
					t.Fatalf("after finishing row %d the current and older marks stand %t and %t, want %t and true", id, kept, keptOlder, tc.wantMark)
				}
				var linked bool
				must(t, tx.QueryRow(ctx, `select exists(select from processed_events where source = $1 || $2::bigint::text)`,
					verificationNoticeQueueMarkPrefix, id).Scan(&linked))
				if linked {
					t.Fatalf("outbox row %d finished with its link still recorded", id)
				}
				resumed, err := EnqueueMarkedVerificationNotice(ctx, tx, records, row, source, mark)
				must(t, err)
				if tc.wantMark && !tc.wantReplay {
					if resumed != 0 {
						t.Fatalf("a recorded publication queued another row %d", resumed)
					}
					return nil
				}
				if resumed == 0 || resumed == id {
					t.Fatalf("the restored list queued row %d, want a new row after %d", resumed, id)
				}
				again, ok, err := records.ClaimRow(ctx, tx, resumed, now, time.Minute)
				must(t, err)
				if !ok {
					t.Fatalf("the restored notice %d was not claimable", resumed)
				}
				if tc.wantReplay && (again.FirstPublish == nil || *again.FirstPublish != wantPublication) {
					t.Fatalf("the restored notice kept %+v, want the undecided publication %+v", again.FirstPublish, wantPublication)
				}
				if !tc.wantReplay && again.FirstPublish != nil {
					t.Fatalf("the definitely unsent notice already holds a publication: %+v", again.FirstPublish)
				}
				duplicate, err := EnqueueMarkedVerificationNotice(ctx, tx, records, row, source, mark)
				must(t, err)
				if duplicate != 0 {
					t.Fatalf("the restored list queued again as row %d", duplicate)
				}
				return nil
			}))
		})
	}
}

// TestAMarkOfANoticeThatFailsForItselfWaitsForNoOtherTransaction marks a notice row, under a lock
// timeout of a tenth of a second, while another transaction holds the row as the claim of an
// attempt does and holds the mark of a row that is gone. The mark waits for neither: it replaces
// the row's mark of an earlier state and leaves the gone row's locked mark. The next mark, once that
// transaction has ended, finds the row's mark in place and removes the gone row's mark.
func TestAMarkOfANoticeThatFailsForItselfWaitsForNoOtherTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	seedGiveUpIssue(t, st, "LEGION", "LEGION-208")
	row, err := NewOutboxRow("LEGION-208", Notice{Kind: MessageRefusedNotice, Role: "architect", Reason: "a notice refused for its length"}, time.Now())
	must(t, err)
	var id int64
	inTx(t, st, func(tx pgx.Tx) {
		id, err = records.EnqueueID(ctx, tx, row)
		must(t, err)
	})
	current := strconv.FormatInt(id, 10) + ":refusals:0"
	earlier, gone := strconv.FormatInt(id, 10)+":refusals:7", strconv.FormatInt(id+1000, 10)+":refusals:0"
	if _, err := st.Pool().Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2), ($1, $3)`,
		noticeFailsForItselfSource, earlier, gone); err != nil {
		t.Fatal(err)
	}
	held, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = held.Rollback(ctx) }()
	if _, err := held.Exec(ctx, `update outbox set lease_token = 'held' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `select 1 from processed_events where source = $1 and event_id = $2 for update`, noticeFailsForItselfSource, gone); err != nil {
		t.Fatal(err)
	}
	mark := func(stage string) bool {
		t.Helper()
		var marked bool
		inTx(t, st, func(tx pgx.Tx) {
			if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
				t.Fatal(err)
			}
			var err error
			if marked, err = records.MarkNoticeFailsForItself(ctx, tx, id); err != nil {
				t.Fatalf("%s the mark of notice row %d waited or failed: %v", stage, id, err)
			}
		})
		return marked
	}
	marks := func() []string {
		t.Helper()
		rows, err := st.Pool().Query(ctx, `select event_id from processed_events where source = $1 order by event_id`, noticeFailsForItselfSource)
		must(t, err)
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		must(t, err)
		return got
	}
	if !mark("while another transaction holds the row and the gone row's mark") {
		t.Fatalf("the mark of notice row %d is not new, want the mark of its current state %s written", id, current)
	}
	if got, want := marks(), slices.Sorted(slices.Values([]string{current, gone})); !slices.Equal(got, want) {
		t.Fatalf("while another transaction holds the gone row's mark the marks are %q, want %q: the row's earlier mark replaced, the locked one left", got, want)
	}
	must(t, held.Rollback(ctx))
	if mark("once the other transaction ended") {
		t.Fatalf("the second mark of notice row %d in the same state is new, want the mark %s found in place", id, current)
	}
	if got := marks(); !slices.Equal(got, []string{current}) {
		t.Fatalf("once the other transaction ended the marks are %q, want only %q: the gone row's mark goes with the next mark", got, current)
	}
}

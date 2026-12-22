package record

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
)

func TestDropUnfencedCheckWakesLeavesUnreadableOpeningInPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, raw, castState string }{
		{"wrong-json-type", `true`, "22007"},
		{"invalid-timestamp", `"not-a-timestamp"`, "22007"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st, records := t.Context(), migratedStore(t), NewStore()
			opened := time.Now().UTC().Truncate(time.Microsecond)
			check := ProductionCheck{Issue: "LEGION-208", Generation: 3, OpenedAt: opened}
			wake := CheckWakeDue{Look: 1, OpenedAt: opened, Reason: "retry a silent look"}
			row, err := NewOutboxRow(check.Issue, wake, opened)
			must(t, err)

			inTx(t, st, func(tx pgx.Tx) {
				badID, before := plantOutboxCastMutation(t, tx, row, []string{"openedAt"}, tc.raw)
				goodID, err := records.EnqueueID(ctx, tx, row)
				must(t, err)
				wake.WakeAt = opened.Add(time.Minute)
				fenced, err := NewOutboxRow(check.Issue, wake, wake.WakeAt)
				must(t, err)
				fencedID, err := records.EnqueueID(ctx, tx, fenced)
				must(t, err)

				if err := records.DropUnfencedCheckWakes(ctx, tx, check); err != nil {
					t.Fatalf("drop unfenced wakes beside openedAt=%s: %v; want no error (raw timestamp cast: SQLSTATE %s)", tc.raw, err, tc.castState)
				}
				rows, err := tx.Query(ctx, `select id from outbox where issue = $1 and kind = 'check_wake' order by id`, check.Issue)
				must(t, err)
				left, err := pgx.CollectRows(rows, pgx.RowTo[int64])
				must(t, err)
				if !slices.Equal(left, []int64{badID, fencedID}) {
					t.Fatalf("wakes left = %v, want unreadable %d and fenced %d, not unfenced %d", left, badID, fencedID, goodID)
				}
				assertOutboxCastMutationUnchanged(t, tx, badID, before)
			})
		})
	}
}

func TestDropCatchUpsLeavesUnreadableResendInPlace(t *testing.T) {
	t.Parallel()
	for _, site := range []string{"outer", "live"} {
		for _, tc := range []struct{ name, raw, castState string }{
			{"wrong-json-type", `true`, "22P02"},
			{"bigint-overflow", `9223372036854775808`, "22003"},
			{"fractional-number", `1.5`, "22P02"},
		} {
			t.Run(site+"/"+tc.name, func(t *testing.T) {
				const issue = "LEGION-208"
				ctx, st, records := t.Context(), migratedStore(t), NewStore()
				now := time.Now().UTC().Truncate(time.Microsecond)
				catchUp := Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of LEGION-208",
					CatchUp: &CatchUp{Generation: 1, Launch: 1}}
				poisoned := catchUp
				if site == "live" {
					// Only the live subquery reads this other notice kind. The kept decision on
					// the good catch-up makes that subquery relevant to its deletion.
					poisoned = Notice{Kind: "held", Role: claim.RoleArchitect, Reason: "the issue was held"}
					catchUp.CatchUp.Kept = &KeptDecisions{Decisions: []DecisionMark{{
						Ref: "dispatch://LEGION-208/ask/ask-1", At: now, Issue: issue,
					}}}
				}
				bad, err := NewOutboxRow(issue, poisoned, now)
				must(t, err)
				if site == "live" {
					leaseUntil := now.Add(time.Minute)
					bad.LeaseToken, bad.LeaseUntil = "held-by-a-worker", &leaseUntil
				}
				good, err := NewOutboxRow(issue, catchUp, now)
				must(t, err)

				inTx(t, st, func(tx pgx.Tx) {
					badID, before := plantOutboxCastMutation(t, tx, bad, []string{"resend_of"}, tc.raw)
					goodID, err := records.EnqueueID(ctx, tx, good)
					must(t, err)
					if site == "outer" {
						// The processed-event check must compare a key even if the planner
						// chooses to scan events before testing the catch-up's resend.
						_, err := records.MarkProcessed(ctx, tx, KeptToldSource, OutboxKey(goodID+1))
						must(t, err)
					}

					dropped, err := records.DropCatchUps(ctx, tx, issue)
					if err != nil {
						t.Fatalf("drop catch-ups beside %s resend_of=%s: %v; want no error (raw bigint cast: SQLSTATE %s)", site, tc.raw, err, tc.castState)
					}
					if !slices.Equal(dropped, []int64{goodID}) {
						t.Fatalf("dropped catch-ups = %v, want only readable %d and not unreadable %d", dropped, goodID, badID)
					}
					var goodStillQueued bool
					must(t, tx.QueryRow(ctx, `select exists(select 1 from outbox where id = $1)`, goodID).Scan(&goodStillQueued))
					if goodStillQueued {
						t.Errorf("readable catch-up %d still stands after the drop", goodID)
					}
					assertOutboxCastMutationUnchanged(t, tx, badID, before)
				})
			})
		}
	}
}

func TestRefreshMergeReadLeavesUnreadableRefreshCountInPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, raw, castState string
		sqlAdmits            bool
	}{
		{"wrong-json-type", `true`, "22P02", false},
		{"int64-overflow", `9223372036854775808`, "22003", true},
		{"fractional-number", `1.5`, "22P02", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st, records := t.Context(), migratedStore(t), NewStore()
			now := time.Now().UTC().Truncate(time.Microsecond)
			later := now.Add(time.Hour)
			read := MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "read the links",
				Progress: MergeReadProgress{Stage: MergeReadStageLinks, Refreshes: 1}}
			bad, err := NewOutboxRow(read.Issue, read, later)
			must(t, err)
			// Each issue can hold only one merge_read. The good row is another issue's read.
			read.Issue = "LEGION-209"
			good, err := NewOutboxRow(read.Issue, read, later)
			must(t, err)

			inTx(t, st, func(tx pgx.Tx) {
				badID, before := plantOutboxCastMutation(t, tx, bad, []string{"progress", "refreshes"}, tc.raw)
				goodID, err := records.EnqueueID(ctx, tx, good)
				must(t, err)
				if refreshed, err := records.RefreshMergeRead(ctx, tx, bad.Issue, now); err != nil || refreshed {
					t.Fatalf("refresh of unreadable count %s = %t, %v; want false without error (raw int4 cast: SQLSTATE %s)", tc.raw, refreshed, err, tc.castState)
				}
				assertOutboxCastMutationUnchanged(t, tx, badID, before)
				if tc.sqlAdmits {
					locked, err := outboxread.LockReadable(ctx, tx, `outbox.id = $1`, badID)
					must(t, err)
					if len(locked.IDs) != 0 || !slices.Equal(locked.Refused, []int64{badID}) {
						t.Fatalf("lock with refreshes=%s: %+v; want row %d locked by SQL and refused by Go", tc.raw, locked, badID)
					}
				}
				if refreshed, err := records.RefreshMergeRead(ctx, tx, good.Issue, now); err != nil || !refreshed {
					t.Fatalf("refresh of readable row = %t, %v; want true without error", refreshed, err)
				}
				assertOutboxCastRefresh(t, tx, goodID, "2", now)
			})
		})
	}
}

func TestRefreshMergeReadIncrementsReadableCountBeyondInt4(t *testing.T) {
	t.Parallel()
	if strconv.IntSize < 64 {
		t.Skip("this count must fit a Go int and exceed a PostgreSQL int4")
	}
	ctx, st, records := t.Context(), migratedStore(t), NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	count := int64(2147483648)
	read := MergeRead{Issue: "LEGION-208", Generation: 3, Requester: RequesterPerson, Request: "read the links",
		Progress: MergeReadProgress{Stage: MergeReadStageLinks, Refreshes: int(count)}}
	row, err := NewOutboxRow(read.Issue, read, now.Add(time.Hour))
	must(t, err)

	inTx(t, st, func(tx pgx.Tx) {
		id, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		pending, err := records.PendingMergeRead(ctx, tx, read.Issue)
		must(t, err)
		if pending == nil || pending.ID != id || pending.Unreadable != nil || int64(pending.Read.Progress.Refreshes) != count {
			t.Fatalf("pending merge read = %+v; want readable row %d with refreshes=%d", pending, id, count)
		}
		if refreshed, err := records.RefreshMergeRead(ctx, tx, read.Issue, now); err != nil || !refreshed {
			t.Fatalf("refresh of readable count %d = %t, %v; want true without error (raw int4 cast: SQLSTATE 22003)", count, refreshed, err)
		}
		assertOutboxCastRefresh(t, tx, id, "2147483649", now)
	})
}

func plantOutboxCastMutation(t *testing.T, tx pgx.Tx, row OutboxRow, path []string, raw string) (int64, string) {
	t.Helper()
	var id int64
	var before string
	must(t, tx.QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
		values ($1, $2, jsonb_set($3::jsonb, $4, $5::jsonb), 0, $6, '', $7, $8) returning id, to_jsonb(outbox)::text`,
		string(row.Kind), row.Issue, string(row.Payload), path, raw, row.NextAt, row.LeaseToken, row.LeaseUntil).Scan(&id, &before))
	return id, before
}

func assertOutboxCastMutationUnchanged(t *testing.T, tx pgx.Tx, id int64, before string) {
	t.Helper()
	var after string
	if err := tx.QueryRow(t.Context(), `select to_jsonb(outbox)::text from outbox where id = $1`, id).Scan(&after); err != nil {
		t.Fatalf("read retained outbox row %d: %v", id, err)
	}
	if after != before {
		t.Errorf("outbox row %d changed from %s to %s", id, before, after)
	}
}

func assertOutboxCastRefresh(t *testing.T, tx pgx.Tx, id int64, wantCount string, wantAt time.Time) {
	t.Helper()
	var count string
	var nextAt time.Time
	must(t, tx.QueryRow(t.Context(), `select payload #>> '{progress,refreshes}', next_at from outbox where id = $1`, id).Scan(&count, &nextAt))
	if count != wantCount || !nextAt.Equal(wantAt) {
		t.Errorf("row %d refreshes = %s, next_at = %s; want %s and %s", id, count, nextAt, wantCount, wantAt)
	}
}

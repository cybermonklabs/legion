package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestRetiredWritesTrackEachClaimWriter(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateRetired, supervise.StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			c := tmuxClaim("legion-legion-legion-209-implementer")
			c.State, c.Generation = state, 1
			check := func(stage string, recent bool) {
				t.Helper()
				var gotState string
				var equal, isNull, updatedRecently bool
				err := st.pool.QueryRow(ctx, `select c.state, r.written_at is not distinct from c.updated_at,
				r.token is null, c.updated_at >= now() - interval '24 hours'
				from claims c left join claim_retired_writes r on r.token = c.token where c.token = $1`, c.Token).
					Scan(&gotState, &equal, &isNull, &updatedRecently)
				if err != nil {
					t.Fatal(err)
				}
				if gotState != string(state) || updatedRecently != recent || (state == supervise.StateRetired && (!equal || isNull)) || (state != supervise.StateRetired && !isNull) {
					t.Errorf("%s: state=%s equal=%t absent=%t updated recently=%t; want state=%s, equality for retired, no row for live, recent=%t",
						stage, gotState, equal, isNull, updatedRecently, state, recent)
				}
			}
			age := func() {
				t.Helper()
				if _, err := st.pool.Exec(ctx, `update claims set updated_at = now() - interval '8 days' where token = $1`, c.Token); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			check("insert", true)
			age()
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			check("upsert", true)
			age()
			if _, err := st.pool.Exec(ctx, `insert into claims
				(token, project, tree, issue, role, generation, session, session_file, state,
				 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, $2, $3, $4, $5, $6, 'older-release', '', $7, 0, 0, 0, 0)
				on conflict (token) do update set state = excluded.state, session = excluded.session, updated_at = now()`,
				c.Token, c.Project, c.Tree, c.Issue, c.Role, c.Generation, c.State); err != nil {
				t.Fatalf("older-release upsert: %v", err)
			}
			check("older-release upsert", true)
			age()
			if known, err := st.PutClaimActivity(ctx, c.Token, c.Generation, claim.SessionActivity{At: time.Now()}); err != nil || !known {
				t.Fatalf("activity: known=%t err=%v", known, err)
			}
			check("activity", true)
			age()
			if known, err := st.PutClaimStep(ctx, c.Token, supervise.StepRecord{At: time.Now()}); err != nil || !known {
				t.Fatalf("step: known=%t err=%v", known, err)
			}
			check("step", true)
			age()
			mark, err := MarkClaimSignOff(ctx, st.Pool(), c.Token, 42, time.Now(), 1)
			if err != nil || mark.Row != 42 {
				t.Fatalf("sign-off = %+v, err=%v", mark, err)
			}
			check("sign-off", false)
		})
	}
}

func TestRecentClaimIssuesRepublishesARetiredClaimWrittenAfterItsStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	c := tmuxClaim("legion-legion-legion-209-implementer")
	c.State = supervise.StateRetired
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `update claims set updated_at = now() - interval '8 days', stopped_at = now() - interval '8 days' where token = $1`, c.Token); err != nil {
		t.Fatal(err)
	}
	c.Session, c.SessionFile = "", ""
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var issues []string
	err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = record.NewStore().RecentClaimIssues(ctx, tx, "LEGION", time.Now().Add(-24*time.Hour), time.Now())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(issues, c.Issue) {
		t.Fatalf("recent claims = %v, want %s after its retired session was forgotten", issues, c.Issue)
	}
	var stoppedRecently bool
	if err := st.pool.QueryRow(ctx, `select stopped_at >= now() - interval '24 hours' from claims where token = $1`, c.Token).Scan(&stoppedRecently); err != nil {
		t.Fatal(err)
	}
	if stoppedRecently {
		t.Fatalf("%s's stopped_at unexpectedly moved", c.Token)
	}
}

func retiredWriteViolations(t *testing.T, ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, since time.Time) []string {
	t.Helper()
	rows, err := q.Query(ctx, `select c.token from claims c left join claim_retired_writes r on r.token = c.token
		where (not c.retired and r.token is not null)
		or (c.retired and r.token is not null and r.written_at is distinct from c.updated_at)
		or (c.retired and r.token is null and c.updated_at >= $1)
		order by c.token`, since)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var violations []string
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			t.Fatal(err)
		}
		violations = append(violations, token)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return violations
}

func TestRetiredWriteInvariantDetectsAnActiveOrMissingRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	active := tmuxClaim("legion-legion-legion-209-implementer")
	active.State = supervise.StateIdle
	retired := tmuxClaim("legion-legion-legion-210-tester")
	retired.Issue, retired.Role, retired.State = "LEGION-210", "tester", supervise.StateRetired
	for _, c := range []supervise.Claim{active, retired} {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-7 * 24 * time.Hour)
	if failures := retiredWriteViolations(t, ctx, st.pool, since); len(failures) != 0 {
		t.Fatalf("valid claims: %v", failures)
	}
	for _, tc := range []struct {
		name, sql, token string
	}{
		{"active side row", `insert into claim_retired_writes (token, written_at) values ($1, now())`, string(active.Token)},
		{"missing recent retired row", `delete from claim_retired_writes where token = $1`, string(retired.Token)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, tc.sql, tc.token); err != nil {
				t.Fatal(err)
			}
			if got := retiredWriteViolations(t, ctx, tx, since); !slices.Equal(got, []string{tc.token}) {
				t.Errorf("violations = %v, want %s", got, tc.token)
			}
		})
	}
	if _, err := st.pool.Exec(ctx, `update claims set updated_at = now() - interval '9 days' where token = $1`, retired.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `delete from claim_retired_writes where token = $1`, retired.Token); err != nil {
		t.Fatal(err)
	}
	if failures := retiredWriteViolations(t, ctx, st.pool, since); len(failures) != 0 {
		t.Errorf("an old retired claim without a side row is valid, got %v", failures)
	}
}

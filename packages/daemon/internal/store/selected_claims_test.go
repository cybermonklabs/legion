package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func expectMarkedIssues(ctx context.Context, t *testing.T, tx pgx.Tx, project, token string, want ...string) error {
	t.Helper()
	got, err := record.NewStore().SelectedClaimIssues(ctx, tx, project, token)
	if err != nil {
		return err
	}
	if !slices.Equal(got, want) {
		t.Errorf("changed issues of project %s and token %s = %v, want %v", project, token, got, want)
	}
	return nil
}

func TestSelectedClaimMarksFollowSavepointsAndPooledTransactions(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	failed := errors.New("roll back the selector mutation")
	read := func(ctx context.Context, tx pgx.Tx, want ...string) error {
		return expectMarkedIssues(ctx, t, tx, stateProject, "legion", want...)
	}
	write := func(ctx context.Context, tx pgx.Tx, key string) error {
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, state, generation,
			session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $2, 'implementer', 'working', 1, '', '', 0, 0, 0, 0)`, "claim-"+key, key)
		return err
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			if err := write(ctx, tx, "LEGION-501"); err != nil {
				return err
			}
			return failed
		}); !errors.Is(err, failed) {
			return err
		}
		if err := read(ctx, tx); err != nil {
			return err
		}
		if err := write(ctx, tx, "LEGION-502"); err != nil {
			return err
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			if err := write(ctx, tx, "LEGION-503"); err != nil {
				return err
			}
			return failed
		}); !errors.Is(err, failed) {
			return err
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			return write(ctx, tx, "LEGION-504")
		}); err != nil {
			return err
		}
		return read(ctx, tx, "LEGION-502", "LEGION-504")
	}); err != nil {
		t.Fatal(err)
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := read(ctx, tx); err != nil {
			return err
		}
		if err := write(ctx, tx, "LEGION-505"); err != nil {
			return err
		}
		return read(ctx, tx, "LEGION-505")
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectedClaimMarksTakeEveryTextTheirSourcesTake(t *testing.T) {
	t.Parallel()
	project, issue, tree := "PROJECT-"+incompressible(2400), "LEGION-"+incompressible(2400), "LEGION-T"+incompressible(2400)
	for _, test := range []struct {
		name, project, write string
		args                 []any
	}{
		{"a claim's issue and tree", stateProject, `insert into claims (token, project, issue, tree, role, state, generation,
			session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('claim-wide', 'legion', $1, $2, 'implementer', 'working', 1, '', '', 0, 0, 0, 0)`, []any{issue, tree}},
		{"a root issue and its project", project, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, $2, 'a root', 'implementing', 1, 'in_progress', 'A', 1)`, []any{issue, project}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := Transact(t.Context(), migratedStore(t).Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, test.write, test.args...); err != nil {
					return err
				}
				return expectMarkedIssues(ctx, t, tx, test.project, "legion", issue)
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSelectedClaimMarksExpandOnlyInTheLaneWhoseIssueMoved(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-511', 'LEGION-511', 'LEGION', 'a root', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-512', 'LEGION-511', 'LEGION', 'its child', 'implementing', 1, 'in_progress', 'B', 1),
		('OTHER-513', 'OTHER-513', 'OTHER', 'another project''s root', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-514', 'OTHER-513', 'LEGION', 'a child under it', 'implementing', 1, 'in_progress', 'C', 1)`)
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, state, generation,
			session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
			('claim-511', 'legion', 'LEGION-511', 'LEGION-511', 'implementer', 'working', 1, '', '', 0, 0, 0, 0),
			('claim-513', 'legion', 'OTHER-513', 'OTHER-513', 'implementer', 'working', 1, '', '', 0, 0, 0, 0);
			update issues set phase = 'testing' where key = 'OTHER-513'`); err != nil {
			return err
		}
		if err := expectMarkedIssues(ctx, t, tx, "LEGION", "legion", "LEGION-511", "OTHER-513"); err != nil {
			return err
		}
		if err := expectMarkedIssues(ctx, t, tx, "OTHER", "other", "OTHER-513"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set project = 'MOVED' where key = 'LEGION-511'`); err != nil {
			return err
		}
		if err := expectMarkedIssues(ctx, t, tx, "LEGION", "legion", "LEGION-511", "LEGION-512", "OTHER-513"); err != nil {
			return err
		}
		if err := expectMarkedIssues(ctx, t, tx, "MOVED", "moved", "LEGION-511"); err != nil {
			return err
		}
		work, err := record.NewStore().SelectedClaimWork(ctx, tx)
		if err != nil {
			return err
		}
		if want := []string{"legion"}; !slices.Equal(work.Tokens, want) {
			t.Errorf("the marks' claim owners = %v, want %v", work.Tokens, want)
		}
		if want := []string{"LEGION", "MOVED", "OTHER"}; !slices.Equal(work.Projects, want) {
			t.Errorf("the marks' issue owners = %v, want %v", work.Projects, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func expectPendingSelectedClaimWork(ctx context.Context, t *testing.T, tx pgx.Tx, pending bool, projects ...string) error {
	t.Helper()
	var marked, dirty, noMarks bool
	if err := tx.QueryRow(ctx, `select
		coalesce(current_setting('legion.selected_claims_pending', true), '') = 'on',
		coalesce(current_setting('legion.selected_claims_dirty', true), '') = 'on',
		to_regclass('pg_temp.legion_selected_claim_issues') is null`).Scan(&marked, &dirty, &noMarks); err != nil {
		return err
	}
	if marked != pending || dirty || !noMarks {
		t.Errorf("state-only provenance = pending %t, dirty %t, no marks heap %t; want %t, false, true",
			marked, dirty, noMarks, pending)
	}
	work, err := record.NewStore().SelectedClaimWork(ctx, tx)
	if err != nil {
		return err
	}
	if work.Dirty || work.BootRun != "" || work.Disable || !work.At.IsZero() || len(work.Tokens) != 0 ||
		!slices.Equal(work.Projects, projects) || !slices.Equal(work.PendingProjects, projects) {
		t.Errorf("state-only publication work = %+v, want only projects %v", work, projects)
	}
	return nil
}

func TestSelectedClaimPendingStateKindsNeedNoDirtyMarks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		kind    record.OutboxKind
		pending bool
	}{
		{record.OutboxKindStateChange, true},
		{record.OutboxKindStateAdmission, true},
		{record.OutboxKindStateBoot, true},
		{record.OutboxKindSupervise, false},
	} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/raw=%t", test.kind, raw), func(t *testing.T) {
				t.Parallel()
				st := migratedStore(t)
				if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					if raw {
						if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
							values ($1, 'PENDING', '{}', 0, now(), '')`, string(test.kind)); err != nil {
							return err
						}
					} else if err := record.NewStore().Enqueue(ctx, tx, record.OutboxRow{
						Kind: test.kind, Issue: "PENDING", Payload: json.RawMessage(`{}`), NextAt: time.Now(),
					}); err != nil {
						return err
					}
					var projects []string
					if test.pending {
						projects = []string{"PENDING"}
					}
					if err := expectPendingSelectedClaimWork(ctx, t, tx, test.pending, projects...); err != nil {
						return err
					}
					var sequenced, counters int
					if err := tx.QueryRow(ctx, `select
						(select count(*) from outbox where state_seq is not null or state_at is not null or state_tx is not null),
						(select count(*) from state_publication)`).Scan(&sequenced, &counters); err != nil {
						return err
					}
					if sequenced != 0 || counters != 0 {
						t.Errorf("before commit: %d sequenced rows and %d counters, want none", sequenced, counters)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				var sequenced int
				if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox
					where state_seq = 1 and state_at is not null and state_tx is not null`).Scan(&sequenced); err != nil {
					t.Fatal(err)
				}
				want := 0
				if test.pending {
					want = 1
				}
				if sequenced != want {
					t.Errorf("after commit: %d sequenced rows, want %d", sequenced, want)
				}
			})
		}
	}
}

func TestSelectedClaimPendingProjectsStayDistinctFromDirtyOwners(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-617', 'LEGION-617', 'LEGION', 'dirty owner', 'implementing', 1, 'in_progress', 'A', 1);
			insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
				('state_boot', 'PEER', '{}', 0, now(), ''),
				('state_admission', 'LEGION', '{}', 0, now(), ''),
				('state_change', 'PEER', '{}', 0, now(), '')`); err != nil {
			return err
		}
		work, err := record.NewStore().SelectedClaimWork(ctx, tx)
		if err != nil {
			return err
		}
		if !work.Dirty || !slices.Equal(work.Projects, []string{"LEGION", "LEGION", "PEER"}) ||
			!slices.Equal(work.PendingProjects, []string{"LEGION", "PEER"}) || len(work.Tokens) != 0 {
			t.Errorf("dirty and pending work = %+v, want dirty LEGION and distinct pending LEGION, PEER", work)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectedClaimPendingStateFollowsSavepointsAndOnePooledConnection(t *testing.T) {
	t.Parallel()
	base := migratedStore(t)
	st := secondStore(t, base, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns = 1, 0
	})
	failed := errors.New("roll back the state enqueue")
	var backend uint32
	run := func(write func(context.Context, pgx.Tx) error) error {
		return Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			got := tx.Conn().PgConn().PID()
			if backend == 0 {
				backend = got
			} else if got != backend {
				return fmt.Errorf("pooled backend = %d, want the original physical connection %d", got, backend)
			}
			return write(ctx, tx)
		})
	}
	write := func(ctx context.Context, tx pgx.Tx, kind, project string) error {
		_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, '{}', 0, now(), '')`, kind, project)
		return err
	}
	if err := run(func(ctx context.Context, tx pgx.Tx) error {
		if err := expectPendingSelectedClaimWork(ctx, t, tx, false); err != nil {
			return err
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			if err := write(ctx, tx, "state_change", "FIRST"); err != nil {
				return err
			}
			if err := expectPendingSelectedClaimWork(ctx, t, tx, true, "FIRST"); err != nil {
				return err
			}
			return failed
		}); !errors.Is(err, failed) {
			return fmt.Errorf("first enqueue savepoint = %v, want %w", err, failed)
		}
		if err := expectPendingSelectedClaimWork(ctx, t, tx, false); err != nil {
			return err
		}
		if err := func() error {
			holder, err := base.Pool().BeginTx(pg.Worker(ctx, pg.ClassFacts), pgx.TxOptions{})
			if err != nil {
				return err
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
				return err
			}
			if _, err := holder.Exec(ctx, `lock table outbox in access exclusive mode`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
				return err
			}
			return expectPendingSelectedClaimWork(ctx, t, tx, false)
		}(); err != nil {
			return err
		}
		if err := write(ctx, tx, "state_boot", "PARENT"); err != nil {
			return err
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			if err := write(ctx, tx, "state_change", "CHILD"); err != nil {
				return err
			}
			if err := expectPendingSelectedClaimWork(ctx, t, tx, true, "CHILD", "PARENT"); err != nil {
				return err
			}
			return failed
		}); !errors.Is(err, failed) {
			return fmt.Errorf("child enqueue savepoint = %v, want %w", err, failed)
		}
		if err := expectPendingSelectedClaimWork(ctx, t, tx, true, "PARENT"); err != nil {
			return err
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			if err := write(ctx, tx, "state_admission", "RELEASED"); err != nil {
				return err
			}
			return expectPendingSelectedClaimWork(ctx, t, tx, true, "PARENT", "RELEASED")
		}); err != nil {
			return err
		}
		if err := write(ctx, tx, "state_change", "PARENT"); err != nil {
			return err
		}
		return expectPendingSelectedClaimWork(ctx, t, tx, true, "PARENT", "RELEASED")
	}); err != nil {
		t.Fatal(err)
	}
	if err := run(func(ctx context.Context, tx pgx.Tx) error {
		if err := expectPendingSelectedClaimWork(ctx, t, tx, false); err != nil {
			return err
		}
		if err := write(ctx, tx, "state_change", "ROLLED"); err != nil {
			return err
		}
		if err := expectPendingSelectedClaimWork(ctx, t, tx, true, "ROLLED"); err != nil {
			return err
		}
		return failed
	}); !errors.Is(err, failed) {
		t.Fatalf("full transaction rollback = %v, want %v", err, failed)
	}
	if err := run(func(ctx context.Context, tx pgx.Tx) error {
		if err := expectPendingSelectedClaimWork(ctx, t, tx, false); err != nil {
			return err
		}
		if err := write(ctx, tx, "state_change", "DELETED"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from outbox where issue = 'DELETED'`); err != nil {
			return err
		}
		return expectPendingSelectedClaimWork(ctx, t, tx, true)
	}); err != nil {
		t.Fatal(err)
	}
	if err := run(func(ctx context.Context, tx pgx.Tx) error {
		if err := expectPendingSelectedClaimWork(ctx, t, tx, false); err != nil {
			return err
		}
		if err := write(ctx, tx, "state_boot", "IMMEDIATE"); err != nil {
			return err
		}
		if err := expectPendingSelectedClaimWork(ctx, t, tx, true, "IMMEDIATE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
			return err
		}
		if err := expectPendingSelectedClaimWork(ctx, t, tx, true); err != nil {
			return err
		}
		if err := write(ctx, tx, "state_admission", "IMMEDIATE"); err != nil {
			return err
		}
		return expectPendingSelectedClaimWork(ctx, t, tx, true)
	}); err != nil {
		t.Fatal(err)
	}
	if err := run(func(ctx context.Context, tx pgx.Tx) error {
		if err := expectPendingSelectedClaimWork(ctx, t, tx, false); err != nil {
			return err
		}
		if err := write(ctx, tx, "state_change", "ROLLED"); err != nil {
			return err
		}
		return expectPendingSelectedClaimWork(ctx, t, tx, true, "ROLLED")
	}); err != nil {
		t.Fatal(err)
	}
	if err := run(func(ctx context.Context, tx pgx.Tx) error {
		if err := expectPendingSelectedClaimWork(ctx, t, tx, false); err != nil {
			return err
		}
		var rows, counters []string
		if err := tx.QueryRow(ctx, `select
			array(select issue || ':' || state_seq::text from outbox
				where state_seq is not null and state_at is not null and state_tx is not null order by issue, state_seq),
			array(select project || ':' || last_seq::text from state_publication order by project)`).Scan(&rows, &counters); err != nil {
			return err
		}
		if want := []string{"IMMEDIATE:1", "IMMEDIATE:2", "PARENT:1", "PARENT:2", "RELEASED:1", "ROLLED:1"}; !slices.Equal(rows, want) {
			t.Errorf("committed state rows = %v, want %v", rows, want)
		}
		if want := []string{"IMMEDIATE:2", "PARENT:2", "RELEASED:1", "ROLLED:1"}; !slices.Equal(counters, want) {
			t.Errorf("committed state counters = %v, want %v", counters, want)
		}
		var pending int
		if err := tx.QueryRow(ctx, `select count(*) from outbox where state_seq is null`).Scan(&pending); err != nil {
			return err
		}
		if pending != 0 {
			t.Errorf("%d committed outbox rows have no sequence, want none", pending)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSelectedClaimDiscoveryWithoutPendingRowsDoesNotReadTheOutbox(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	holder, err := st.Pool().BeginTx(pg.InClass(t.Context(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(t.Context(), `lock table outbox in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	for _, dirty := range []bool{false, true} {
		t.Run(fmt.Sprintf("dirty=%t", dirty), func(t *testing.T) {
			if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
					return err
				}
				if dirty {
					if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, state, generation,
						session, session_file, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
						values ('claim-without-state', 'legion', 'LEGION-610', 'LEGION-610', 'implementer', 'working', 1, '', '', 0, 0, 0, 0)`); err != nil {
						return err
					}
				}
				work, err := record.NewStore().SelectedClaimWork(ctx, tx)
				if err != nil {
					return err
				}
				if work.Dirty != dirty || len(work.Projects) != 0 || len(work.PendingProjects) != 0 ||
					(dirty && !slices.Equal(work.Tokens, []string{"legion"})) || (!dirty && len(work.Tokens) != 0) {
					t.Errorf("discovery while outbox is locked = %+v, want dirty %t and no pending projects", work, dirty)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSelectedClaimRefreshNeedsAnEligibleFutureRootBeforeReadingTheOutbox(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const seed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until) values
		('LEGION-610', 'LEGION-610', 'LEGION', 'future root', 'done', 1, 'done', 'A', 1, '2026-12-29T01:00:00Z'),
		('LEGION-611', 'LEGION-610', 'LEGION', 'future child', 'done', 1, 'done', 'B', 1, '2026-12-29T01:00:00Z'),
		('OTHER-612', 'OTHER-612', 'OTHER', 'foreign root', 'done', 1, 'done', 'C', 1, '2026-12-29T01:00:00Z'),
		('LEGION-613', 'LEGION-613', 'LEGION', 'uncandidate root', 'done', 1, 'done', 'D', 1, '2026-12-29T01:00:00Z'),
		('LEGION-614', 'LEGION-614', 'LEGION', 'exact deadline', 'done', 1, 'done', 'E', 1, '2026-12-29T00:00:00Z'),
		('LEGION-615', 'LEGION-615', 'LEGION', 'past deadline', 'done', 1, 'done', 'F', 1, '2026-12-28T23:00:00Z'),
		('LEGION-616', 'LEGION-616', 'LEGION', 'no deadline', 'done', 1, 'done', 'G', 1, null)`
	execAll(t, st, seed)
	at := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	holder, err := st.Pool().BeginTx(pg.InClass(t.Context(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(t.Context(), `lock table outbox in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
			return err
		}
		got, err := record.NewStore().ScheduleSelectedClaimRefresh(ctx, tx, "LEGION",
			[]string{"LEGION-611", "OTHER-612", "LEGION-614", "LEGION-615", "LEGION-616"}, at)
		if err == nil && len(got) != 0 {
			t.Errorf("ineligible timer roots = %v, want none", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err = Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
			return err
		}
		_, err := record.NewStore().ScheduleSelectedClaimRefresh(ctx, tx, "LEGION", []string{"LEGION-610"}, at)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("a real future timer beside the outbox lock = %v, want 55P03", err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, update string
		want         []string
	}{
		{"first deadline", "", []string{"LEGION-610"}},
		{"same deadline", "", nil},
		{"later deadline", `update issues set linger_until = '2026-12-29T02:00:00Z' where key = 'LEGION-610'`, []string{"LEGION-610"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if test.update != "" {
					if _, err := tx.Exec(ctx, test.update); err != nil {
						return err
					}
				}
				got, err := record.NewStore().ScheduleSelectedClaimRefresh(ctx, tx, "LEGION",
					[]string{"LEGION-610", "LEGION-611", "OTHER-612", "LEGION-614", "LEGION-615", "LEGION-616"}, at)
				if err == nil && !slices.Equal(got, test.want) {
					t.Errorf("scheduled roots = %v, want %v", got, test.want)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	var timers []string
	if err := st.Pool().QueryRow(t.Context(), `select array(
		select issue || ':' || to_char(next_at at time zone 'UTC', 'HH24:MI')
		from outbox where kind = 'selected_claims_refresh'
		order by issue, next_at)`).Scan(&timers); err != nil {
		t.Fatal(err)
	}
	if want := []string{"LEGION-610:01:00", "LEGION-610:02:00"}; !slices.Equal(timers, want) {
		t.Errorf("exact timer deadlines = %v, want %v", timers, want)
	}
	var mismatched int
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = 'selected_claims_refresh'
		and (payload->>'dueAt')::timestamptz is distinct from next_at`).Scan(&mismatched); err != nil {
		t.Fatal(err)
	}
	if mismatched != 0 {
		t.Errorf("%d refresh payloads differ from their next_at deadline, want none", mismatched)
	}
	err = Transact(pg.InClass(t.Context(), pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		treelock.HeldOf(ctx).MarkRunner()
		if err := treelock.Take(ctx, tx, treelock.ForTrees("LEGION-616")); err != nil {
			return err
		}
		_, err := record.NewStore().ScheduleSelectedClaimRefresh(
			treelock.AllowProjectRead(ctx, "publish each owning lane without deciding tree state"),
			tx, "LEGION", []string{"LEGION-613"}, at)
		return err
	})
	pgErr = nil
	if !errors.As(err, &pgErr) || pgErr.Code != "LGT01" {
		t.Fatalf("a required timer outside its tree = %v, want LGT01", err)
	}
}

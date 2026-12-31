package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/pgplan"
)

const stateClaimsSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select 'LEGION-' || (20001 + k), 'LEGION-' || (20001 + k / 4 * 4), 'LEGION', 'a closed issue', 'done', 0, 'done',
	'y' || lpad(k::text, 6, '0'), 0
from generate_series(40, 499) as k;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-legion-legion-%s-%s', 20001 + n / 5, r.role), 'legion',
	'LEGION-' || (20001 + (n / 5) / 4 * 4), 'LEGION-' || (20001 + n / 5), r.role, 0, '', '',
	case when n < 200 then 'idle' else 'queued' end, 0, 0, 0, 0
from generate_series(0, 2499) as n,
	lateral (select (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-%s-%s-%s-implementer', p.project, p.project, n), p.project, upper(p.project) || '-' || n,
	upper(p.project) || '-' || n, 'implementer', 0, '', '', 'idle', 0, 0, 0, 0
from generate_series(1, 5100) as n, (select case when k = 0 then 'other' when k <= 15 then 'alpha' || k else 'zeta' || k end
	from generate_series(0, 29) as k) as p (project)
on conflict (token) do nothing;
analyze`

func TestTheStateReadsShownClaimsInOneStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newObservedRig(t)
	seedHistory(t, r.claims.Pool(), false)
	if _, err := r.claims.Pool().Exec(ctx, stateClaimsSeed); err != nil {
		t.Fatal(err)
	}
	shown, err := r.claims.ShownClaims(ctx, "legion", r.src.project, observedAt)
	if err != nil {
		t.Fatal(err)
	}
	want := tokensOf(shown)
	for _, tc := range []struct {
		name          string
		read          func(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error)
		answersClaims bool
	}{
		{name: "State", read: r.src.State, answersClaims: true},
		{name: "ObservedState", read: func(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
			observed, err := r.src.ObservedState(ctx, tx)
			return observed, nil, err
		}},
	} {
		meter := pgplan.New(t, "claims")
		var claims []supervise.Claim
		if err := store.TransactWith(ctx, r.claims.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
			func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "set local max_parallel_workers_per_gather = 0"); err != nil {
					return err
				}
				var err error
				_, claims, err = tc.read(ctx, meter.Tx(tx))
				return err
			}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := tokensOf(claims); tc.answersClaims && !slices.Equal(got, want) {
			t.Errorf("%s answered %d claims, want %d shown claims in token order", tc.name, len(got), len(want))
		}
		every := 0
		for _, statement := range meter.Statements() {
			for _, measured := range statement.Measured {
				if seq := pgplan.SeqScans(t, measured.Plan, "claims"); len(seq) > 0 {
					t.Errorf("%s's %s plan of\n%s\nscans claims whole", tc.name, measured.Form, statement.SQL)
				}
			}
			if strings.Contains(statement.SQL, "union all") && strings.Contains(statement.SQL, "c.over") {
				every++
			}
		}
		if every != 1 {
			t.Errorf("%s read shown claims in %d statements, want one", tc.name, every)
		}
	}
}

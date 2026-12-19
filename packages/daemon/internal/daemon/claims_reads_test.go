package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// stateClaimsSeed writes 2,500 claims of project legion on issues no issue row of the observed
// seed names, the over claims of closed trees (queued, of an issue done, whose row it writes)
// among them, beside 153,000 claims of 30 other
// projects, 5,100 each, whose tokens sort before and after legion's, spread as
// pgplan.ProjectFixture spreads its 30,000. It is written after the fixture's history
// (seedHistory), whose 1,000 claims of project other carry the tokens of the first 1,000 this
// writes of that project: those stay as the history wrote them.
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

// Each whole-state view uses one shown-claims statement, not a project history read.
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
	for name, read := range map[string]func(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error){
		"State": r.src.State, "ObservedState": r.src.ObservedState,
	} {
		meter := pgplan.New(t, "claims")
		var claims []supervise.Claim
		if err := store.TransactWith(ctx, r.claims.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
			func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "set local max_parallel_workers_per_gather = 0"); err != nil {
					return err
				}
				var err error
				_, claims, err = read(ctx, meter.Tx(tx))
				return err
			}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := tokensOf(claims); !slices.Equal(got, want) {
			t.Errorf("%s answered %d claims, want %d shown claims in token order", name, len(got), len(want))
		}
		every := 0
		for _, statement := range meter.Statements() {
			for _, measured := range statement.Measured {
				if seq := pgplan.SeqScans(t, measured.Plan, "claims"); len(seq) > 0 {
					t.Errorf("%s's %s plan of\n%s\nscans claims whole", name, measured.Form, statement.SQL)
				}
			}
			if strings.Contains(statement.SQL, "union all") && strings.Contains(statement.SQL, "c.retired") {
				every++
			}
		}
		if every != 1 {
			t.Errorf("%s read shown claims in %d statements, want one", name, every)
		}
	}
}

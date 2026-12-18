package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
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

// The whole state and its view observed read every claim of the project in one statement, an index
// scan of claims_project whose condition names the project, reading no claim of another project,
// in each plan form; no statement either sends reads the whole table, and each answers every claim
// of the project in token order, the retired claims of other issues and trees among them. The
// project's claims are the fixture's history (seedHistory, pgplan.HistoryFixture: 10,000 retired
// claims of other issues and trees), the observed seed's and 2,500 more, retired claims of closed
// trees among them: over 12,500. Beside them stand 153,000 claims of 30 other projects, twelve to
// one, the ratio of internal/store's TestEveryClaimOfAProjectIsOneStatementThroughItsIndex: at four
// to one, PostgreSQL 18.7 reads the project's claims in one sequential scan in both plan forms
// (pgplan.ProjectFixture says so), so with fewer this would test the planner's choice and not the
// read. A table that size gets a plan that launches workers, which the Meter cannot count while
// the rig holds other connections to the database, so each read's transaction sets
// max_parallel_workers_per_gather to 0, as internal/store's measurement of the read of every claim
// does. The control: a state that reads the project's live claims alone (store.LiveClaimsTx in
// source.State) answers none of the retired claims, and reads claims_project in no statement.
func TestTheStateReadsEveryClaimOfTheProjectInOneStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newObservedRig(t)
	seedHistory(t, r.claims.Pool(), false)
	if _, err := r.claims.Pool().Exec(ctx, stateClaimsSeed); err != nil {
		t.Fatal(err)
	}
	var want []claim.Token
	rows, err := r.claims.Pool().Query(ctx, "select token from claims where project = 'legion' order by token")
	if err != nil {
		t.Fatal(err)
	}
	if want, err = pgx.CollectRows(rows, pgx.RowTo[claim.Token]); err != nil {
		t.Fatal(err)
	}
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
			t.Errorf("%s answered %d claims, want every claim of the project, %d, in token order", name, len(got), len(want))
		}
		every := 0
		for _, statement := range meter.Statements() {
			for _, measured := range statement.Measured {
				if seq := pgplan.SeqScans(t, measured.Plan, "claims"); len(seq) > 0 {
					t.Errorf("%s's %s plan of\n%s\nscans claims whole", name, measured.Form, statement.SQL)
				}
			}
			if !strings.Contains(statement.SQL, " where c.project = $1 order by c.token") {
				continue
			}
			every++
			pgplan.Require(t, name, statement, "claims",
				pgplan.Bound{Scans: []pgplan.Scan{{Index: "claims_project", Key: []string{"project"}, Rows: int64(len(want))}}})
		}
		if every != 1 {
			t.Errorf("%s read every claim of the project in %d statements, want one", name, every)
		}
	}
}

package admit

import (
	"errors"
	"math/big"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestFlowEntryCommitsWithItsDecision(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"start", "hold"} {
		t.Run(decision, func(t *testing.T) {
			t.Parallel()
			db := migratedPool(t)
			a := ruledAdmission(t, 8, record.MainRule, silent())
			const waiter = "ACME-200"
			if decision == "hold" {
				flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
			}
			flowQueue(t, db, acmeProject, waiter, flowRepoA, "A")
			flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
			seedFixtureRank(t, db, a)
			var installed bool
			if err := db.QueryRow(t.Context(), `select to_regclass('admission_flow_entries') is not null`).Scan(&installed); err != nil {
				t.Fatal(err)
			}
			if installed {
				if _, err := db.Exec(t.Context(), `create function flow_test_refuse_entry() returns trigger language plpgsql as $$
				begin raise exception using errcode='P9100', message='the test refuses an admission flow entry'; end $$;
				create trigger flow_test_refuse_entry before insert on admission_flow_entries
				for each row execute function flow_test_refuse_entry()`); err != nil {
					t.Fatal(err)
				}
			}
			_, err := intake.ApplyFact(t.Context(), testpg.ForProject(db), "flow-test", decision, intake.ProjectResumed{},
				Handlers(record.NewStore(), acmeProject, a.engine, a)...)
			if got := flowStarts(t, db, waiter); len(got) != 0 {
				t.Fatalf("%s and its entry are atomic: got committed starts %v with no committed entry, want no start", decision, got)
			}
			var applied bool
			if queryErr := db.QueryRow(t.Context(), `select exists (select 1 from processed_events where source='flow-test' and event_id=$1)`, decision).Scan(&applied); queryErr != nil {
				t.Fatal(queryErr)
			}
			var refused *pgconn.PgError
			if applied || !errors.As(err, &refused) || refused.Code != "P9100" {
				t.Fatalf("%s and its entry are atomic: got applied=%t, error=%v, want neither decision nor fact committed after the entry refusal", decision, applied, err)
			}
		})
	}
}

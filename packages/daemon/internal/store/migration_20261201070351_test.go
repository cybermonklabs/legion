package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const designNewsAgentsVersion = 20261201070351

func TestTheDesignNewsMigrationLeavesAMemberThatRunsNoStepOwedWhatItsOneRowOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, designNewsAgentsVersion-1)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	tester, err := claim.NewToken("legion", "LEGION-2", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	exec("seed the issues", `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'in review', 'reviewing', 1, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-1', 'LEGION', 'admitted', 'admitted', 1, 'in_progress', 'B', 1)`)
	exec("seed the tester's claim", `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-1', 'LEGION-2', 'tester', 1, 'ses-tester', '/session.jsonl', 'idle', 0, 0, 0, 0)`, string(tester))
	exec("seed the told row", `insert into design_news_told (issue, audience, versions, opening_owed, opening_seq, told_at)
		values ('LEGION-2', 'holder', '{"spec": 5}', true, 1, now())`)
	const opening = `{"task": "Test it.", "openings": [{"issue": "LEGION-2", "audience": "holder", "seq": 1, "generation": 1,
		"tree_generation": 1}]}`
	exec("seed the tester's confirmed delivery", `insert into pending_task_deliveries
		(claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at, phase, generation, design_news, carried_news)
		values ($1, 'outbox:7', 'Test it.', now(), now(), now(), 'testing', 1, $2, $2)`, string(tester), opening)
	const owedBefore = `select opening_owed::text from design_news_told_in('LEGION-1') where issue = 'LEGION-2' and audience = 'holder'`
	if got := rowsAsText(t, st, owedBefore); !reflect.DeepEqual(got, []string{"false"}) {
		t.Fatalf("the release before reads LEGION-2's row as owing the opening %v, want [false]: the tester's standing credit cleared it", got)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agents of the design news: %v", err)
	}
	records := record.NewStore()
	var news record.TreeNews
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "doc-1",
			LatestVersion: 5, ApprovedVersion: new(5)}); err != nil {
			return err
		}
		facts, err := record.TreeNewsFacts(ctx, records, tx, nil, "LEGION-1")
		news = record.OwedNews(facts)
		return err
	}); err != nil {
		t.Fatalf("open the gate and read the tree's news: %v", err)
	}
	if got := news.Untold["LEGION-2"]; got != record.UntoldTaken {
		t.Fatalf("LEGION-2 after the migration reads %q, want %q: owed nothing, as its one row read before", got, record.UntoldTaken)
	}
	const read = `select agent || '/' || opening_owed::text || '/' || (opening_mark > 0)::text from design_news_told_in('LEGION-1')
		where issue = 'LEGION-2' and audience = 'holder' order by agent`
	if got, want := rowsAsText(t, st, read), []string{"/true/false", "tester/false/true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-2's records after the migration = %q, want %q: the issue's own row owing at 0, and the tester's cleared by its standing credit above 0", got, want)
	}
}

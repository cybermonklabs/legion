package workflowcore_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// secondIssue is a second issue of the rig's project, a root of its own tree.
const secondIssue = "LEGION-209"

// secondPlanned seeds secondIssue at planning with its planner's entry 1 raised, as planned seeds
// the rig's issue, and answers its planner's report: first, the rig's issue's, under its own key
// and its planner's claim.
func (r *rig) secondPlanned(first workflow.Report) workflow.Report {
	r.t.Helper()
	return r.plannedAs(secondIssue, secondIssue, "second-plan", first)
}

// twoConcurrentIssues creates two genuine report obligations on distinct
// issues of one project, using concurrent applies.
func twoConcurrentIssues(t *testing.T) (*rig, string) {
	t.Helper()
	r, first := planned(t)
	secondKey := secondIssue
	second := r.secondPlanned(first)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, entry := range []struct {
		issue  string
		report workflow.Report
	}{{issueKey, first}, {secondKey, second}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := r.runner().Apply(t.Context(), entry.issue, entry.report.Key, workflowcore.Event(entry.issue, workflow.NewReport(0, entry.report)))
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("apply a project event concurrently: %v", err)
		}
	}
	return r, secondKey
}

// Equal per-issue effect numbers must retain their own exact issue, claim,
// table subject and original generation, even under concurrent applies.
func TestConcurrentIssuesKeepDistinctOriginalStartIdentities(t *testing.T) {
	t.Parallel()
	r, secondKey := twoConcurrentIssues(t)
	for _, issue := range []string{issueKey, secondKey} {
		var body []byte
		if err := r.pool.QueryRow(t.Context(), `select payload from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'role' = 'implementer'`, issue).Scan(&body); err != nil {
			t.Fatal(err)
		}
		var start record.SuperviseRequest
		if err := json.Unmarshal(body, &start); err != nil {
			t.Fatal(err)
		}
		want := record.ObligationRef{Kind: "step", Subject: issue + "/default/2/implementer/1", Episode: 1}
		wantClaim, err := claim.NewToken("legion", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		var runClaim string
		if err := r.pool.QueryRow(t.Context(), `select claim from step_starts
			where issue = $1 and kind = 'step' and place = 2 and run = 'open'`, issue).Scan(&runClaim); err != nil {
			t.Fatal(err)
		}
		if runClaim != string(wantClaim) || start.Role != claim.RoleImplementer || start.Obligation == nil || *start.Obligation != want ||
			start.ObligationGeneration != 7 || start.OwedEffect != 1 {
			t.Errorf("issue %s has run claim %s and start %+v; want claim %s and original %+v at generation 7", issue, runClaim, start, wantClaim, want)
		}
	}
}

// An outage row per issue, or a lost update between concurrent applies, splits one project outage
// or loses an obligation. Both issues use episode 1, and each issue's table mints its own point
// ids, the same for both; their subjects distinguish them, each point's key names its obligation,
// and the project's one outage row numbers both joins.
func TestConcurrentIssuesShareOneProjectOutageAcrossRestart(t *testing.T) {
	t.Parallel()
	r, _ := twoConcurrentIssues(t)
	if n := r.count(`select count(*) from core_obligation_tables where core = 'workflow' and project = 'LEGION'`); n != 1 {
		t.Fatalf("project outage rows = %d, want 1", n)
	}
	if n := r.count(`select count(*) from core_issue_tables where core = 'workflow' and project = 'LEGION'`); n != 2 {
		t.Fatalf("issue obligation tables = %d, want one per issue", n)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION'
		and payload->'obligation'->>'kind' = 'step' and payload->'obligation'->>'episode' = '1'`); n != 6 {
		t.Fatalf("points of both independent episode-1 obligations = %d, want 6", n)
	}
	if n := r.count(`select count(distinct payload->'obligation'->>'subject') from outbox where kind = 'core_point' and project = 'LEGION'`); n != 2 {
		t.Fatalf("obligation subjects = %d, want one per issue", n)
	}

	// The work point is at 120s; the outage point is at 2010s under the
	// default limits (120 + 3600/2 + 60 + 3*10 seconds).
	r.clock.Advance(2010 * time.Second)
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 6 {
		t.Fatalf("after restart, Sweep = %d, %v; want six project points", n, err)
	}
	var rows, items, effects int
	if err := r.pool.QueryRow(t.Context(), `select count(*), count(distinct payload->>'item'), count(distinct payload->>'effect') from outbox
		where kind = 'core_outage' and payload->>'project' = $1`, "LEGION").Scan(&rows, &items, &effects); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || items != 1 || effects != 2 {
		t.Fatalf("outage joins = %d across %d items under %d effect ids; want two joins into one project outage, each under its own id", rows, items, effects)
	}
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("second sweep = %d, %v; want no duplicate points", n, err)
	}
}

// The last obligation ends the outage on its original issue, even when that
// issue's own obligation ended earlier. An apply that holds only the last
// obligation's tree must return the scope refusal rather than write to the
// origin or wait on its issue row.
func TestEndingAnOutageRequiresItsOriginsTree(t *testing.T) {
	t.Parallel()
	r, second := twoConcurrentIssues(t)
	ctx := t.Context()
	r.clock.Advance(2010 * time.Second)
	if n, err := r.daemon().Sweep(ctx); err != nil || n != 6 {
		t.Fatalf("deliver both obligations' points = %d, %v; want 6, nil", n, err)
	}
	var origin string
	if err := r.pool.QueryRow(ctx, `select issue from core_outage_origins where core = $1 and project = $2`,
		workflowcore.Name, rigProject).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	last := second
	if origin == second {
		last = issueKey
	} else if origin != issueKey {
		t.Fatalf("the outage origin is %q, want one of the two test issues", origin)
	}

	runner := r.runner()
	delivered := workflow.NewDelivered(0, 1)
	if _, err := runner.Apply(ctx, origin, "deliver-origin", workflowcore.Event(origin, delivered)); err != nil {
		t.Fatal(err)
	}
	table := r.tableOf(last)
	if table.Outage.Item == 0 || len(table.Outage.Members) != 1 || len(table.Entries) != 1 ||
		table.Outage.Members[0] != table.Entries[0].ID {
		t.Fatalf("after delivering the origin, the last issue's table is %+v, want its obligation alone in the outage", table)
	}
	const key = "deliver-last"
	event := workflowcore.Event(last, delivered)
	holder, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	var locked string
	if err := holder.QueryRow(ctx, `select i.key from issues i join core_outage_origins o on o.issue = i.key
		where i.key = $1 and o.core = $2 and o.project = $3 for update of i, o`,
		origin, workflowcore.Name, rigProject).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	abort := errors.New("roll back without retrying to observe the shared attempt")
	var refusal error
	if err := store.TransactScoped(ctx, r.facts, "test an uncovered outage origin", treelock.ForIssues(last), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
			return err
		}
		_, refusal = runner.ApplyIn(ctx, tx, last, key, event)
		return abort
	}); !errors.Is(err, abort) || !errors.Is(refusal, treelock.ErrNeedsExclusive) ||
		!strings.Contains(refusal.Error(), "require the outage origin's tree") {
		t.Fatalf("ending the outage under the last issue's tree answered %v (outer: %v), want the scope refusal", refusal, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`select count(*) from core_events where key = $1`, key); n != 0 {
		t.Fatalf("the refused apply spent %d events, want none", n)
	}
	const ends = `select count(*) from outbox where kind = 'core_outage' and payload->>'action' = 'end'`
	if n := r.count(ends); n != 0 {
		t.Fatalf("the refused apply left %d outage ends, want none", n)
	}
	if _, err := runner.Apply(ctx, last, key, event); err != nil {
		t.Fatal(err)
	}
	if n := r.count(ends+` and issue = $1`, origin); n != 1 {
		t.Fatalf("the standalone apply that can retry queued %d outage ends on the origin, want one", n)
	}
}

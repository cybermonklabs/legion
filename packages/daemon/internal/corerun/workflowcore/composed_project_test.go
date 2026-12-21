package workflowcore_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// twoConcurrentIssues creates two genuine report obligations on distinct
// issues of one project, using concurrent applies.
func twoConcurrentIssues(t *testing.T) (*rig, string) {
	t.Helper()
	r, first := planned(t)
	secondKey := "LEGION-209"
	recordtest.Seed(t, r.pool, record.Issue{Key: secondKey, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: secondKey, Project: "LEGION", Title: "second", Phase: phase.Planning, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Planning)
	var secondClaim claim.Token
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		run, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), secondKey, claim.RolePlanner,
			record.RunEntry{Entry: 1, Task: "plan the work", Given: "plan the work"}, epoch.Add(-time.Hour))
		if err == nil {
			secondClaim = run.Claim
		}
		return err
	})
	second := first
	second.Key, second.Claim = "second-plan", string(secondClaim)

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

// A per-issue table, or a lost update between concurrent applies, splits one
// project outage or loses an obligation. Both issues use episode 1; their
// subjects distinguish them and the project table owns the point identities.
func TestConcurrentIssuesShareOneProjectOutageAcrossRestart(t *testing.T) {
	t.Parallel()
	r, _ := twoConcurrentIssues(t)
	if n := r.count(`select count(*) from core_obligation_tables where core = 'workflow' and project = 'LEGION'`); n != 1 {
		t.Fatalf("project obligation tables = %d, want 1", n)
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
	var rows, items int
	if err := r.pool.QueryRow(t.Context(), `select count(*), count(distinct payload->>'item') from outbox
		where kind = 'core_outage' and payload->>'project' = $1`, "LEGION").Scan(&rows, &items); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || items != 1 {
		t.Fatalf("outage joins = %d across %d items; want two joins into one project outage", rows, items)
	}
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("second sweep = %d, %v; want no duplicate points", n, err)
	}
}

// The composed loader (composedCore.Load) gives the issue's state only the issue's own
// technical-read entries of the project table as TechnicalReads. The issue's ordinary obligations,
// here its review round and an agent wait's start, have the same subject prefix but are not
// technical reads, so they stay out; another issue's technical read stays out by its prefix. The
// Lean normal-effects corollary takes this loader premise. The table is written directly and no
// apply runs before the load, so the obligations stand whatever the loader gives the core.
func TestTheComposedLoaderReadsOnlyTheIssuesTechnicalReadEntries(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	wait := waitOpens(workflow.Owe{Task: "default", Place: 2, Role: "implementer"}).Open
	ordinary := []composed.ID{
		{Kind: workflow.ObligationRound, Subject: workflow.RoundSubject(issueKey, "default"), Episode: 1},
		{Kind: wait.Kind, Subject: wait.Subject, Episode: 2},
	}
	own := composed.ID{Kind: workflow.ObligationTechnicalRead, Subject: workflow.TechnicalReadSubject(issueKey, "default", 4), Episode: 3}
	other := composed.ID{Kind: workflow.ObligationTechnicalRead, Subject: workflow.TechnicalReadSubject("LEGION-209", "default", 4), Episode: 4}
	var table composed.Table
	for _, id := range append(slices.Clone(ordinary), own, other) {
		table.Entries = append(table.Entries, composed.Entry{ID: id, Owner: issueKey + "/architect",
			Created: workflowcore.TimeOf(epoch), WorkPoint: workflowcore.TimeOf(epoch.Add(30 * time.Minute))})
		table.Highest = append(table.Highest, composed.Highest{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode})
	}
	body, err := json.Marshal(composed.WorkflowState{Table: table})
	if err != nil {
		t.Fatal(err)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state) values ($1, 'LEGION', $2)`, workflowcore.Name, body)
		return err
	})

	var loaded composed.WorkflowState
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		loaded, err = workflowcore.Composed(r.adapter()).Load(ctx, tx, issueKey, workflowcore.Event(issueKey, workflow.Event{}),
			corerun.Kept[composed.WorkflowEffect]{})
		return err
	})
	if len(loaded.Issues) != 1 || loaded.Issues[0].Issue != issueKey {
		t.Fatalf("the composed load holds issues %+v, want %s alone", loaded.Issues, issueKey)
	}
	reads := loaded.Issues[0].TechnicalReads
	for _, ref := range ordinary {
		if slices.Contains(reads, workflow.WorkPoint(ref)) {
			t.Errorf("the ordinary obligation %+v of %s loads as a technical read; TechnicalReads = %+v", ref, issueKey, reads)
		}
	}
	if !slices.Contains(reads, workflow.WorkPoint(own)) {
		t.Errorf("the issue's technical read %+v does not load; TechnicalReads = %+v", own, reads)
	}
	if slices.Contains(reads, workflow.WorkPoint(other)) {
		t.Errorf("another issue's technical read %+v loads; TechnicalReads = %+v", other, reads)
	}
}

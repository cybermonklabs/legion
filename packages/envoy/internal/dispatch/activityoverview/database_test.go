package activityoverview

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// These tests run against a database carrying this tree's own migrations (storetest.Open), so the
// statements of this package are executed rather than read. A unit test with no database cannot
// tell a statement that runs from one that Postgres rejects, which is how a read of a relation
// this schema does not have stood in the pass until a reader found it.

// TestMain is what storetest.Open needs to resolve its migrated template: the house form.
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// seeded is a project, its issues and their links, written through the schema's own tables.
type seeded struct {
	database *store.Store
	tables   *Tables
}

func openSeeded(t *testing.T) seeded {
	t.Helper()
	database := storetest.Open(t)
	return seeded{database: database, tables: &Tables{Pool: database.Pool}}
}

// project writes one project and returns its key.
func (s seeded) project(t *testing.T, key string) string {
	t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ($1, $1, 'nobody@example.test')
		 on conflict (key) do nothing`, key); err != nil {
		t.Fatalf("seed the project %s: %v", key, err)
	}
	return key
}

// issue writes one issue of a project with a status, and returns its key.
func (s seeded) issue(t *testing.T, project, key, status string) string {
	t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(),
		`insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
		 values ($1, $2, $3, $1, $4, '{"kind":"user","id":"seed"}'::jsonb, $1, now(), now())
		 on conflict (key) do update set status = excluded.status`,
		key, project, len(key)+int(key[len(key)-1]), status); err != nil {
		t.Fatalf("seed the issue %s: %v", key, err)
	}
	return key
}

// blocks writes a blocked_by link: issue waits on target.
func (s seeded) blocks(t *testing.T, issue, target string) {
	t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(),
		`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)
		 on conflict do nothing`, issue, target); err != nil {
		t.Fatalf("seed the link %s blocked_by %s: %v", issue, target, err)
	}
}

// TestTheFillRunsAgainstTheMigratedSchema is the test whose absence let a read of a relation this
// schema does not have stand: it executes the pass rather than reading it.
func TestTheFillRunsAgainstTheMigratedSchema(t *testing.T) {
	seed := openSeeded(t)
	project := seed.project(t, "OVR")
	seed.issue(t, project, "OVR-1", "open")
	if _, err := seed.tables.fill(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("the pass does not run against this schema: %v", err)
	}
}

// TestBlockedIsALinkWhoseTargetIsStillOpen holds the blocker rule against the real issue_links:
// a prerequisite stops blocking when its own issue is done, and when the link is removed, because
// this schema has no cleared column.
func TestBlockedIsALinkWhoseTargetIsStillOpen(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	project := seed.project(t, "BLK")
	waiting := seed.issue(t, project, "BLK-1", "open")
	openTarget := seed.issue(t, project, "BLK-2", "open")
	doneTarget := seed.issue(t, project, "BLK-3", "done")
	onlyDone := seed.issue(t, project, "BLK-4", "open")
	seed.blocks(t, waiting, openTarget)
	seed.blocks(t, onlyDone, doneTarget)
	if _, err := seed.tables.fill(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("fill: %v", err)
	}
	selection := Selection{Project: project, To: time.Now().UTC().Add(time.Hour), Reads: Access{All: true}}
	counts, err := seed.tables.Counts(ctx, selection)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	// One issue waits on an open prerequisite; the one whose prerequisite is done does not.
	if counts.Blocked != 1 {
		t.Errorf("blocked = %d, want the one issue whose prerequisite is still open", counts.Blocked)
	}
	// Removing the link clears the prerequisite, which is how this schema clears one.
	if _, err := seed.database.Pool.Exec(ctx,
		`delete from issue_links where issue_key = $1 and kind = 'blocked_by'`, waiting); err != nil {
		t.Fatalf("remove the link: %v", err)
	}
	if _, err := seed.tables.fill(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("fill after the link went: %v", err)
	}
	after, err := seed.tables.Counts(ctx, selection)
	if err != nil {
		t.Fatalf("counts after: %v", err)
	}
	if after.Blocked != 0 {
		t.Errorf("blocked = %d after the link was removed, want none: removing the link is how a prerequisite is cleared here", after.Blocked)
	}
}

// TestNoFigureCountsAProjectTheCallerCannotSee is finding 1's proof, executed: the access rule
// stands inside each selection, so a caller who does not read a project receives no count, no
// key and no blocked figure of it — not a filtered answer computed over its rows.
func TestNoFigureCountsAProjectTheCallerCannotSee(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	seen := seed.project(t, "SEEN")
	hidden := seed.project(t, "HIDDEN")
	seed.issue(t, seen, "SEEN-1", "open")
	seed.issue(t, hidden, "HIDDEN-1", "open")
	seed.issue(t, hidden, "HIDDEN-2", "open")
	if _, err := seed.tables.fill(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("fill: %v", err)
	}
	to := time.Now().UTC().Add(time.Hour)
	// A caller who reads only SEEN, asking for HIDDEN: every figure of it reads empty, and no
	// count of its rows reaches the answer.
	narrow := Selection{Project: hidden, To: to, Checkpoint: to.Add(-24 * time.Hour),
		Reads: Access{Sees: []string{seen}}}
	counts, err := seed.tables.Counts(ctx, narrow)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	if counts.Total != 0 || counts.Open != 0 {
		t.Errorf("counts = %+v for a project this caller does not read, want none of its rows counted", counts)
	}
	keys, err := seed.tables.issueKeys(ctx, narrow)
	if err != nil {
		t.Fatalf("issue keys: %v", err)
	}
	if len(keys) != 0 {
		t.Errorf("issue keys = %v, want none: a key of a project the caller does not read is the leak", keys)
	}
	// The control: the same selection for a caller who does read it answers its rows, so the
	// check above is not passing because the seed is empty or the statement is broken.
	wide := narrow
	wide.Reads = Access{All: true}
	readable, err := seed.tables.Counts(ctx, wide)
	if err != nil {
		t.Fatalf("counts for a caller who reads it: %v", err)
	}
	if readable.Total != 2 {
		t.Fatalf("counts = %+v for a caller who reads the project, want its two issues: the check above proves nothing otherwise", readable)
	}
	// And a caller named on the project reads it, which is the same rule by its other arm.
	named := narrow
	named.Reads = Access{Sees: []string{seen, hidden}}
	byName, err := seed.tables.Counts(ctx, named)
	if err != nil {
		t.Fatalf("counts for a named caller: %v", err)
	}
	if byName.Total != 2 {
		t.Errorf("counts = %+v for a caller that names the project, want its two issues", byName)
	}
}

// TestAFailedAttemptNeverMarksAnotherProcessesPass is finding 9, executed. A worker whose pass
// fails records the attempt, and marks the published pass only while that is still the pass it
// read: a pass another process finished in the meantime keeps its own state, because telling
// every reader that current data is stale is the worse fault.
func TestAFailedAttemptNeverMarksAnotherProcessesPass(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	// Before any pass, a failure is the attempt it was, and the surface reads missing with the
	// reason rather than missing with none - there is no pass row to update.
	before, err := seed.tables.LastPass(ctx)
	if err != nil || !before.Missing {
		t.Fatalf("last pass before any fill = %+v, %v; want missing", before, err)
	}
	if err := seed.tables.recordFailure(ctx, before, "its last pass did not finish", time.Now().UTC()); err != nil {
		t.Fatalf("record the first failure: %v", err)
	}
	first, err := seed.tables.LastPass(ctx)
	if err != nil {
		t.Fatalf("last pass: %v", err)
	}
	if !first.Missing || first.Reason != "its last pass did not finish" {
		t.Errorf("after the first failed attempt the surface reads %+v, want missing with its reason", first)
	}
	// One pass finishes; a worker reads it, and while that worker runs another process finishes
	// a later pass. The first worker's failure must not mark the pass it never ran.
	if _, err := seed.tables.fill(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("fill: %v", err)
	}
	stale, err := seed.tables.LastPass(ctx)
	if err != nil || stale.Missing {
		t.Fatalf("the pass a worker reads = %+v, %v; want a pass", stale, err)
	}
	if _, err := seed.tables.fill(ctx, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatalf("the later pass: %v", err)
	}
	published, err := seed.tables.LastPass(ctx)
	if err != nil || published.Observed.Equal(stale.Observed) {
		t.Fatalf("the later pass did not move observed_at (%v), so the fence is not exercised", err)
	}
	if err := seed.tables.recordFailure(ctx, stale, "its last pass did not finish", time.Now().UTC()); err != nil {
		t.Fatalf("record the stale failure: %v", err)
	}
	after, err := seed.tables.LastPass(ctx)
	if err != nil {
		t.Fatalf("last pass after the stale failure: %v", err)
	}
	if after.Behind {
		t.Error("a worker's stale failure marked a pass it did not run: the fence did not hold")
	}
	// The control: a failure that names the published pass does mark it, so the fence is not
	// simply refusing every write.
	if err := seed.tables.recordFailure(ctx, published, "its last pass did not finish", time.Now().UTC()); err != nil {
		t.Fatalf("record the current failure: %v", err)
	}
	marked, err := seed.tables.LastPass(ctx)
	if err != nil {
		t.Fatalf("last pass after the current failure: %v", err)
	}
	if !marked.Behind || marked.Reason == "" {
		t.Errorf("a failure of the published pass left %+v, want it behind with its reason", marked)
	}
}

// headsOf answers the pull request heads a test gives it, by issue, as delivery's read does.
type headsOf map[string][]delivery.AttributedHead

func (h headsOf) HeadsAttributedTo(_ context.Context, _ store.Queryer, issue string,
	_ delivery.HeadAnswers, _ *delivery.ProposedHeadBasis, _ *[2]string) ([]delivery.AttributedHead, error) {
	return h[issue], nil
}

// TestOneOpenPullLinkedToTwoIssuesIsCountedOnce is finding 8, executed through Open.Open rather
// than through a copy of its loop. The owner's read answers the pulls attributed to an issue and
// those linked to it from elsewhere, so a pull linked to two selected issues comes back for
// both: a seen set held per issue counted it twice and let the second issue overwrite the
// association its reason keeps.
func TestOneOpenPullLinkedToTwoIssuesIsCountedOnce(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	project := seed.project(t, "DUP")
	first := seed.issue(t, project, "DUP-1", "open")
	second := seed.issue(t, project, "DUP-2", "open")
	if _, err := seed.tables.fill(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("fill: %v", err)
	}
	shared := delivery.AttributedHead{Repo: "acme/widgets", Number: 7, Open: true}
	// The same pull request as the other issue's row spells its repository.
	alsoShared := delivery.AttributedHead{Repo: "ACME/Widgets", Number: 7, Open: true}
	own := delivery.AttributedHead{Repo: "acme/widgets", Number: 9, Open: true}
	merged := delivery.AttributedHead{Repo: "acme/widgets", Number: 11}
	reader := &Open{
		Pool:   seed.database.Pool,
		Tables: seed.tables,
		Source: headsOf{first: {shared, own, merged}, second: {alsoShared}},
	}
	to := time.Now().UTC().Add(time.Hour)
	open, err := reader.Open(ctx, Selection{Project: project, To: to, Checkpoint: to.Add(-24 * time.Hour),
		Reads: Access{All: true}})
	if err != nil {
		t.Fatalf("read the open pull requests: %v", err)
	}
	if open.Total != 2 {
		t.Errorf("total = %d, want the two distinct open pull requests: #7 is linked to both issues", open.Total)
	}
	rows := 0
	for _, group := range open.Groups {
		rows += len(group.Rows)
	}
	if rows != open.Total {
		t.Errorf("the groups hold %d rows over a total of %d: each open pull lands in exactly one", rows, open.Total)
	}
	// The pull request that is not open is not counted, so the total is not two by accident.
	for _, group := range open.Groups {
		for _, row := range group.Rows {
			if row.Number == 11 {
				t.Error("a pull request that is not open was counted")
			}
		}
	}
}

// moved writes the status-change evidence Dispatch keeps: an issue.updated event whose changed
// names the status, carrying the status it moved to.
func (s seeded) moved(t *testing.T, issue, status string, at time.Time, seq int) {
	t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(),
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		 values ($1, $2, 'issue.updated', '{"kind":"user","id":"seed"}'::jsonb,
		         jsonb_build_object('changed', '["status"]'::jsonb, 'status', $3::text), false, $4)`,
		issue, seq, status, at); err != nil {
		t.Fatalf("seed the status change of %s to %s: %v", issue, status, err)
	}
}

// TestFinishedReadsTheCompletionEvidenceNotTheDoneCount is finding 5, executed. The card counts
// what reached done between the checkpoint and the cut, from the status-change events, not every
// issue that is done now.
func TestFinishedReadsTheCompletionEvidenceNotTheDoneCount(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	project := seed.project(t, "FIN")
	now := time.Now().UTC()
	checkpoint := now.Add(-2 * time.Hour)
	// One finished inside the period, one finished long before it, one still open.
	inPeriod := seed.issue(t, project, "FIN-1", "done")
	earlier := seed.issue(t, project, "FIN-2", "done")
	seed.issue(t, project, "FIN-3", "open")
	seed.moved(t, inPeriod, "done", now.Add(-time.Hour), 1)
	seed.moved(t, earlier, "done", now.Add(-72*time.Hour), 1)
	if _, err := seed.tables.fill(ctx, now); err != nil {
		t.Fatalf("fill: %v", err)
	}
	reader := &Finished{Tables: seed.tables}
	selection := Selection{Project: project, Checkpoint: checkpoint, To: now.Add(time.Minute),
		Reads: Access{All: true}}
	count, rows, err := reader.InPeriod(ctx, selection)
	if err != nil {
		t.Fatalf("read the completions: %v", err)
	}
	if count != 1 || len(rows) != 1 {
		t.Fatalf("finished = %d over %d rows, want the one issue that reached done in the period: the other was done long before it",
			count, len(rows))
	}
	if rows[0].Key != inPeriod {
		t.Errorf("the Done list names %q, want %q", rows[0].Key, inPeriod)
	}
	// The control: counting the issues that are done now answers two, which is the figure this
	// read replaces, so the test is not passing because the seed holds one done issue.
	counts, err := seed.tables.Counts(ctx, selection)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	if counts.Done != 2 {
		t.Fatalf("issues done now = %d, want the two: the period read must differ from the count", counts.Done)
	}
	// A caller who does not read the project receives none of its completions.
	hidden := selection
	hidden.Reads = Access{Sees: []string{"OTHER"}}
	count, rows, err = reader.InPeriod(ctx, hidden)
	if err != nil {
		t.Fatalf("read the completions for a caller who does not see the project: %v", err)
	}
	if count != 0 || len(rows) != 0 {
		t.Errorf("finished = %d over %d rows for a caller who does not read the project, want none", count, len(rows))
	}
}

package activityoverview

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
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
	horizon  *events.Horizon
}

func openSeeded(t *testing.T) seeded {
	t.Helper()
	database := storetest.Open(t)
	return seeded{database: database, tables: &Tables{Pool: database.Pool}, horizon: events.NewHorizon(database.Pool)}
}

func (s seeded) fill(ctx context.Context, now time.Time) (int, bool, error) {
	return s.tables.fill(ctx, func() time.Time { return now }, s.horizon)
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

// nextIssueNumber gives each seeded issue its own number within its database: a number derived
// from the key collides, and the collision reads as a seeding error rather than as the fault a
// test is about.
var nextIssueNumber atomic.Int64

// issue writes one issue of a project with a status, and returns its key.
func (s seeded) issue(t *testing.T, project, key, status string) string {
	t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(),
		`insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
		 values ($1, $2, $3, $1, $4, '{"kind":"user","id":"seed"}'::jsonb, $1, now(), now())
		 on conflict (key) do update set status = excluded.status`,
		key, project, nextIssueNumber.Add(1), status); err != nil {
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
	if _, _, err := seed.fill(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("the pass does not run against this schema: %v", err)
	}
}

func TestOverviewCursorWaitsPastTheRolesDefault(t *testing.T) {
	seed := openSeeded(t)
	if _, _, err := seed.fill(t.Context(), time.Now().UTC()); err != nil {
		t.Fatalf("initialize the production cursor: %v", err)
	}
	lock := func(ctx context.Context, tx pgx.Tx) error {
		_, err := lockCursor(ctx, tx)
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, seed.database, []storetest.LockWait{
		{Name: "the Overview cursor row", Hold: lock, Wait: lock},
	})
}

func TestFirstPassWaitsForAProvenEventSeed(t *testing.T) {
	seed := openSeeded(t)
	ctx := t.Context()
	project := seed.project(t, "SEED")
	older := seed.issue(t, project, "SEED-1", "open")
	newer := seed.issue(t, project, "SEED-2", "open")
	seed.moved(t, newer, "open", time.Now().UTC(), 1)

	tx, err := seed.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	held, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &older, Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "seed"},
		Payload: map[string]any{"status": "open", "changed": []string{"status"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	seed.moved(t, newer, "open", time.Now().UTC(), 2)
	changed, backlog, err := seed.fill(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	proven, newest := seed.horizon.Proven(), seed.horizon.Newest()
	if proven != 0 || newest <= held.ID {
		t.Fatalf("first observation proved %d and saw %d, want an unproven horizon with a visible event above held event %d", proven, newest, held.ID)
	}
	var initialized bool
	if err := seed.database.Pool.QueryRow(ctx, `select exists (
		select from activity_overview_cursor where event_id is not null)`).Scan(&initialized); err != nil {
		t.Fatal(err)
	}
	if changed != 0 || !backlog || initialized {
		t.Errorf("first pass with a held writer changed %d issues, backlog=%v, seeded=%v, want a retry without a seed or scan",
			changed, backlog, initialized)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	changed, backlog, err = seed.fill(ctx, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var cursorID int64
	if err := seed.database.Pool.QueryRow(ctx, `select event_id from activity_overview_cursor`).Scan(&cursorID); err != nil {
		t.Fatal(err)
	}
	if changed != 2 || backlog || cursorID != newest {
		t.Errorf("first pass after release changed %d issues, backlog=%v, cursor=%d, want two scanned issues and seed %d",
			changed, backlog, cursorID, newest)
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
	if _, _, err := seed.fill(ctx, time.Now().UTC()); err != nil {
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
	if _, _, err := seed.fill(ctx, time.Now().UTC()); err != nil {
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
	if _, _, err := seed.fill(ctx, time.Now().UTC()); err != nil {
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
	if _, _, err := seed.fill(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("fill: %v", err)
	}
	stale, err := seed.tables.LastPass(ctx)
	if err != nil || stale.Missing {
		t.Fatalf("the pass a worker reads = %+v, %v; want a pass", stale, err)
	}
	if _, _, err := seed.fill(ctx, time.Now().UTC().Add(time.Minute)); err != nil {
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
	if _, _, err := seed.fill(ctx, time.Now().UTC()); err != nil {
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
	if _, _, err := seed.fill(ctx, now); err != nil {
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

// TestTheAnswerTakesItsDoneCountFromTheEvidence reads the whole answer, not a reader of it: a
// repair that is not reached by the read path repairs nothing, and a test of the reader alone
// cannot tell the two apart. An earlier form of assemble kept counts.Done here while the
// evidence reader stood beside it, unused.
func TestTheAnswerTakesItsDoneCountFromTheEvidence(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	project := seed.project(t, "ANS")
	now := time.Now().UTC()
	inPeriod := seed.issue(t, project, "ANS-1", "done")
	seed.issue(t, project, "ANS-2", "done")
	seed.issue(t, project, "ANS-3", "open")
	seed.moved(t, inPeriod, "done", now.Add(-time.Hour), 1)
	if _, _, err := seed.fill(ctx, now); err != nil {
		t.Fatalf("fill: %v", err)
	}
	reader := &Reader{
		Tables:      seed.tables,
		Completions: &Finished{Tables: seed.tables},
		Merges:      stubMerges{},
	}
	selection := Selection{Project: project, Checkpoint: now.Add(-2 * time.Hour),
		To: now.Add(time.Minute), Reads: Access{All: true}}
	answer, err := reader.Read(ctx, selection)
	if err != nil {
		t.Fatalf("read the overview: %v", err)
	}
	if answer.Done == nil {
		t.Fatal("done = none, want the card its evidence answered")
	}
	// Two issues are done now; one reached done in the period. The answer must carry the one.
	if answer.Done.Finished != 1 {
		t.Errorf("done.finished = %d, want the one issue that reached done in the period; the done-now count is two",
			answer.Done.Finished)
	}
	if answer.DoneByIssue == nil || len(*answer.DoneByIssue) != 1 {
		t.Errorf("doneByIssue = %v, want the one row of the period", answer.DoneByIssue)
	}
}

// stubMerges answers no merges, so the Done card's merge half is answered and the card stands.
type stubMerges struct{}

func (stubMerges) Merged(context.Context, Selection) (int, []IssueRow, error) { return 0, nil, nil }
func (stubMerges) MergedGap() string                                          { return "" }

// TestACutBeforeThePassIsNotAnsweredWithPresentData is finding 4's limit, executed. The rows
// carry one state for each issue, the state the last pass read, and no history, so a cut before
// that pass cannot be answered from them. Answering the present under the earlier asOf would let
// a reader take current data for the state at their cut, so the figures read unknown and asOf
// reports when the data is from.
func TestACutBeforeThePassIsNotAnsweredWithPresentData(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	project := seed.project(t, "CUT")
	seed.issue(t, project, "CUT-1", "open")
	seed.issue(t, project, "CUT-2", "open")
	passAt := time.Now().UTC()
	if _, _, err := seed.fill(ctx, passAt); err != nil {
		t.Fatalf("fill: %v", err)
	}
	reader := &Reader{Tables: seed.tables}
	earlier := passAt.Add(-6 * time.Hour)
	answer, err := reader.Read(ctx, Selection{Project: project, Checkpoint: earlier.Add(-time.Hour),
		To: earlier, Reads: Access{All: true}})
	if err != nil {
		t.Fatalf("read at an earlier cut: %v", err)
	}
	if answer.OpenWork != nil {
		t.Errorf("openWork = %+v at a cut before the pass: present data answered as the state at that cut", answer.OpenWork)
	}
	if answer.Claims.Counts.State != Unknown {
		t.Errorf("claims.counts = %q at a cut before the pass, want unknown", answer.Claims.Counts.State)
	}
	if answer.AsOf.Before(passAt.Add(-time.Second)) {
		t.Errorf("asOf = %v, before the pass at %v: the answer must not claim to be true at a moment its data is not from",
			answer.AsOf, passAt)
	}
	// The control: a cut after the pass is answered, so the test above is not passing because
	// the read is broken.
	current, err := reader.Read(ctx, Selection{Project: project, Checkpoint: passAt.Add(-time.Hour),
		To: passAt.Add(time.Minute), Reads: Access{All: true}})
	if err != nil {
		t.Fatalf("read at a cut after the pass: %v", err)
	}
	if current.OpenWork == nil || current.OpenWork.Open != 2 {
		t.Fatalf("openWork = %+v at a cut after the pass, want the two open issues", current.OpenWork)
	}
}

// TestAFigureStatesTheAgeOfItsRowsRatherThanAssumingFreshness holds the page's time claims to
// what is true when the loop is not succeeding. A pass publishes when it commits, a running pass
// holds the next wake, and where passes keep failing there is no deadline at all, so a figure
// whose rows are older than the cut is partial and names the moment they are from.
func TestAFigureStatesTheAgeOfItsRowsRatherThanAssumingFreshness(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	project := seed.project(t, "AGE")
	seed.issue(t, project, "AGE-1", "open")
	passAt := time.Now().UTC().Add(-90 * time.Minute)
	if _, _, err := seed.fill(ctx, passAt); err != nil {
		t.Fatalf("fill: %v", err)
	}
	reader := &Reader{Tables: seed.tables}
	now := time.Now().UTC()
	answer, err := reader.Read(ctx, Selection{Project: project, Checkpoint: now.Add(-24 * time.Hour),
		To: now, Reads: Access{All: true}})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	claim := answer.Claims.Counts
	if claim.State != Partial {
		t.Errorf("claims.counts = %q over rows 90 minutes old, want partial: complete would claim the loop had just succeeded",
			claim.State)
	}
	if claim.Detail == nil || !strings.Contains(*claim.Detail, "Issues as of "+moment(passAt)) {
		t.Errorf("detail = %v, want the last issue update time %s", claim.Detail, moment(passAt))
	}
	// The figure still carries its numbers: a stated age is not a silence.
	if answer.OpenWork == nil || answer.OpenWork.Open != 1 {
		t.Errorf("openWork = %+v, want the issue the pass read", answer.OpenWork)
	}
	// And the time it is read through is the pass's own, not the cut it was asked for.
	if claim.Through == nil || claim.Through.After(passAt.Add(time.Second)) {
		t.Errorf("through = %v, want the pass at %v: a figure must not claim to be read through a later moment",
			claim.Through, passAt)
	}
}

// TestThePassCarriesTheChangedIssuesAndResumes is finding 3, executed. A pass carries the issues
// that changed since the cursor, bounded to one batch, and the next pass resumes where it
// committed: the cost of a pass follows the changes, not the size of the project. A pass that
// carries nothing writes no rows, which is what makes the liveness pass constant-cost.
func TestThePassCarriesTheChangedIssuesAndResumes(t *testing.T) {
	seed := openSeeded(t)
	ctx := context.Background()
	project := seed.project(t, "CUR")
	for i := range fillBatch + 7 {
		seed.issue(t, project, fmt.Sprintf("CUR-%d", i), "open")
	}
	// The first pass carries one batch and no more, so the catch-up is resumable rather than one
	// unbounded scan.
	first, firstBacklog, err := seed.fill(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if first != fillBatch {
		t.Fatalf("the first pass carried %d issues, want the batch of %d", first, fillBatch)
	}
	if !firstBacklog {
		t.Error("a pass that filled its batch reported no backlog: the loop would wait for the timed tick, and a bound on the batch would become a stall")
	}
	// The next pass resumes at the cursor and carries the rest, not the ones already read.
	second, _, err := seed.fill(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("the second pass: %v", err)
	}
	if second != 7 {
		t.Errorf("the second pass carried %d issues, want the 7 left: it must resume at the cursor rather than re-read",
			second)
	}
	// A pass with nothing changed carries nothing: that is the constant-cost liveness pass.
	third, thirdBacklog, err := seed.fill(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("the third pass: %v", err)
	}
	if third != 0 {
		t.Errorf("a pass with nothing changed carried %d issues, want none: liveness must not rescan", third)
	}
	if thirdBacklog {
		t.Error("a pass with nothing changed reported a backlog")
	}
	// One issue changes; the next pass carries that issue alone.
	tx, err := seed.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	key := "CUR-3"
	if _, err := tx.Exec(ctx, `update issues set status = 'done' where key = $1`, key); err != nil {
		t.Fatalf("change one issue: %v", err)
	}
	if _, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &key, Type: "issue.closed", Actor: model.Actor{Kind: "user", ID: "seed"},
		Payload: map[string]any{"status": "done", "changed": []string{"status"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.horizon.Await(ctx); err != nil {
		t.Fatal(err)
	}
	fourth, _, err := seed.fill(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("the fourth pass: %v", err)
	}
	if fourth != 1 {
		t.Errorf("the pass after one change carried %d issues, want the one that changed", fourth)
	}
}

// TestReadAnswersThePullFiguresWhileTheSnapshotIsHeld is the coverage gap behind the deadlock
// refusal, not only the instance. Reader.Read holds the snapshot's transaction while the merge
// and open-head sources read; a source that takes its own connection from the same pool asks for
// a second one under the same ownership, which the pool refuses by design, and every /overview
// request answered 200 with Unknown for both figures.
//
// It runs the whole read against the migrated database with the snapshot open and real pooled
// sources attached, which is what no unit test did.
func TestReadAnswersThePullFiguresWhileTheSnapshotIsHeld(t *testing.T) {
	seed := openSeeded(t)
	// The request's own context, tracked as this server tracks one: the pool's guard trips only
	// where the context carries that marker, so a test on a bare context cannot reach the
	// refusal at all and goes green over the defect.
	ctx := poolguard.WithTransactionTracking(context.Background())
	project := seed.project(t, "SNAP")
	issue := seed.issue(t, project, "SNAP-1", "open")
	if _, _, err := seed.fill(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("fill: %v", err)
	}
	attributor := delivery.NewAttributor()
	reader := &Reader{
		Tables:      seed.tables,
		Merges:      &Merges{Pool: seed.database.Pool, Source: attributor, Tables: seed.tables},
		Open:        &Open{Pool: seed.database.Pool, Source: attributor, Tables: seed.tables, Held: delivery.HeldReasons},
		Completions: &Finished{Tables: seed.tables},
	}
	now := time.Now().UTC()
	answer, err := reader.Read(ctx, Selection{Project: project, Checkpoint: now.Add(-24 * time.Hour),
		To: now.Add(time.Minute), Reads: Access{All: true}})
	if err != nil {
		t.Fatalf("read the overview: %v", err)
	}
	// The figures must be answered, not refused. A pool refusal reaches the page as Unknown with
	// the refusal's own words, which is how the defect looked in the pod.
	for name, claim := range map[string]Coverage{
		"merged": answer.Claims.Merged, "openPulls": answer.Claims.OpenPulls,
	} {
		if claim.State == Unknown {
			detail := ""
			if claim.Detail != nil {
				detail = *claim.Detail
			}
			t.Errorf("claims.%s is unknown while the snapshot is held: %s", name, detail)
		}
		if claim.Detail != nil && strings.Contains(*claim.Detail, "connection of the pool") {
			t.Errorf("claims.%s carries a pool refusal: %s", name, *claim.Detail)
		}
	}
	if answer.NotMerged == nil {
		t.Error("notMerged = none while the snapshot is held: its read was refused")
	}
	if answer.Done == nil {
		t.Errorf("done = none while the snapshot is held: the merge half was refused for %s", issue)
	}
}

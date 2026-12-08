package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// pullRequestsByTaskVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const pullRequestsByTaskVersion = 20261202072700

// pullRequestsByTaskRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const pullRequestsByTaskRelease = "the pull requests by task"

// settledHeadsKeys is the key and the foreign key of pull_request_settled_heads as the database
// holds them, each as its name and its definition.
const settledHeadsKeys = `select k.conname || ' ' || pg_get_constraintdef(k.oid) from pg_constraint k
	where k.conrelid = 'public.pull_request_settled_heads'::regclass and k.contype in ('p', 'f')
	order by 1`

// releaseBeforesSettledHeadsKeys is settledHeadsKeys as 20261120144241 wrote them: a key of one
// memory for each issue, kind and head, and a foreign key on pull_requests (issue), which depends
// on the key of one row for each issue.
var releaseBeforesSettledHeadsKeys = []string{
	"pull_request_settled_heads_issue_fkey FOREIGN KEY (issue) REFERENCES pull_requests(issue) ON DELETE CASCADE",
	"pull_request_settled_heads_pkey PRIMARY KEY (issue, kind, head)",
}

// 20261202072700 keys pull_requests by the issue and the branch, and the table stores no task. The
// release before kept one row for each issue, with no task column, and ran plans of one task, on a
// database that holds the foreign key of pull_request_settled_heads on pull_requests (issue), which
// the key change would break (SQLSTATE 2BP01) were it not dropped first: each row it wrote, each
// of an open pull request, keeps every field and reads the task of its issue's plan at the issue's
// generation whose branch it is on, so the row of the issue's merge (record.MergePullRequest) is
// that row. At this migration's boundary a row with no current plan reads task ""; the later
// step-run upgrade backfills default for the working issues that have no current plan.
// After the migration the table still has no task column, a second branch of an issue keeps a row
// of its own, and one branch keeps one row. The way back the header gives keeps the row of each
// issue's merge and deletes the others, keys the table by the issue again, and deletes its version
// row, so the roll-forward runs the migration again.
//
// The control: commit 47d478ca32e, the migration that changes the key of pull_requests with the
// foreign key still standing, so Migrate fails with 2BP01.
func TestMigrationPullRequestsByTaskKeysEachRowByItsBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, pullRequestsByTaskVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := store.Pool().Exec(ctx, sql, args...)
		return err
	}
	seed := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("record before the migration: %s: %v", sql, err)
		}
	}
	// LEGION-208's plan holds one task, x; LEGION-209 has no plan rows; LEGION-210's plan is of
	// generation 1, and the issue stands at generation 2.
	for _, issue := range []struct {
		key                string
		generation, number int
	}{{"LEGION-208", 1, 1208}, {"LEGION-209", 1, 1209}, {"LEGION-210", 2, 1210}} {
		seed(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, 'LEGION', 'the issue', 'reviewing', $2, 'needs_review', 'A', 1)`, issue.key, issue.generation)
		seed(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
			failing, cancelled, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, planned_red,
			review_seen, state, checked_head, required_workflows, required_workflows_head, mergeability, merge_state, base, base_moved)
			values ($1, 'acme/widgets', $2, 'legion/' || $1, 'head-' || $1, now(), '[]', '[]', 0, 0,
			 '[]', 3, 'snap-' || $1, '', false, 0, 'open', 'head-' || $1, '[]', '', 'MERGEABLE', 'clean', 'main', '')`,
			issue.key, issue.number)
	}
	seed(`insert into pull_request_settled_heads (issue, kind, position, head, fence)
		values ('LEGION-208', 'pull_request', 0, 'head-LEGION-208', '{"checkRuns": []}'::jsonb)`)
	for _, issue := range []string{"LEGION-208", "LEGION-210"} {
		seed(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`, issue)
		seed(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
			values ($1, 1, 'x', 1, 'Build the widget.', 'running')`, issue)
	}
	if got := rowsAsText(t, store, settledHeadsKeys); !slices.Equal(got, releaseBeforesSettledHeadsKeys) {
		t.Fatalf("the keys of the settled heads before the migration = %q, want %q: the fixture is not the database main wrote", got, releaseBeforesSettledHeadsKeys)
	}
	const pullRequests = `select issue || ' ' || number || ' ' || branch || ' ' || head_sha || ' ' || snapshot || ' ' || mergeability || ' ' || state
		from pull_requests order by issue`
	before := rowsAsText(t, store, pullRequests)

	migrateThrough(t, store, pullRequestsByTaskVersion)
	if after := rowsAsText(t, store, pullRequests); !slices.Equal(after, before) {
		t.Fatalf("the pull requests at the branch-key migration boundary = %q, want each row whole: %q", after, before)
	}
	if got, want := rowsAsText(t, store, `select pr.issue || ':' || coalesce(t.task, '')
		from pull_requests pr join issues i on i.key = pr.issue
		left join plan_tasks t on t.issue = i.key and t.generation = i.generation
			and (t.branch = pr.branch or (t.branch = '' and pr.branch = 'legion/' || i.key))
		order by pr.issue`), []string{"LEGION-208:x", "LEGION-209:", "LEGION-210:"}; !slices.Equal(got, want) {
		t.Fatalf("the task projections at the branch-key migration boundary = %q, want %q: no current plan supplies no task", got, want)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the pull requests by task: %v", err)
	}
	if after := rowsAsText(t, store, pullRequests); !slices.Equal(after, before) {
		t.Fatalf("the pull requests after the migration = %q, want each row whole: %q", after, before)
	}
	read := func(name string, fn func(tx pgx.Tx) (*record.PullRequest, error)) *record.PullRequest {
		t.Helper()
		var pr *record.PullRequest
		if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pr, err = fn(tx)
			return err
		}); err != nil {
			t.Fatalf("read %s after the migration: %v", name, err)
		}
		return pr
	}
	records := record.NewStore()
	for _, want := range []struct {
		issue, task string
		generation  uint64
	}{{"LEGION-208", "x", 1}, {"LEGION-209", "default", 1}, {"LEGION-210", "default", 2}} {
		merge := read("the merge pull request of "+want.issue, func(tx pgx.Tx) (*record.PullRequest, error) {
			return records.MergePullRequest(ctx, tx, want.issue)
		})
		if merge == nil || merge.Issue != want.issue || merge.Task != want.task || merge.HeadSHA != "head-"+want.issue {
			t.Fatalf("the merge pull request of %s after the migration = %+v, want its one row, of task %q", want.issue, merge, want.task)
		}
		own := read("the pull request of task "+want.task+" of "+want.issue, func(tx pgx.Tx) (*record.PullRequest, error) {
			return records.PullRequestOfTask(ctx, tx, storedTaskID(t, tx, records, want.issue, want.generation, want.task))
		})
		if own == nil || own.Number != merge.Number {
			t.Fatalf("the pull request of task %q of %s after the migration = %+v, want #%d", want.task, want.issue, own, merge.Number)
		}
	}

	if err := exec(`update pull_requests set task = 'x'`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update pull_requests set task after the migration = %v, want the column unknown: the table stores no task", err)
	}
	second := `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted)
		values ('LEGION-208', $1, $2, $3, 'head-y', now(), '[]', 0, 0, '[]', 0, '', '')`
	if err := exec(second, "acme/widgets", 2208, "legion/LEGION-208.y"); err != nil {
		t.Fatalf("record the pull request of a second branch of LEGION-208: %v", err)
	}
	// Another spelling of the repository, which 0004's pull_requests_repo_branch keys apart, so only
	// the key (issue, branch) can refuse it.
	if err := exec(second, "ACME/widgets", 3208, "legion/LEGION-208.y"); !refusedBy(err, "23505", "pull_requests_pkey") {
		t.Fatalf("a second row of legion/LEGION-208.y of LEGION-208 = %v, want the key (issue, branch) to refuse it (23505)", err)
	}

	if err := exec(wayBackOf(t, pullRequestsByTaskVersion, pullRequestsByTaskRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || number from pull_requests order by issue`), []string{
		"LEGION-208 1208", "LEGION-209 1209", "LEGION-210 1210",
	}; !slices.Equal(got, want) {
		t.Fatalf("the pull requests after the way back = %q, want %q: each issue's merge row, the second branch's deleted", got, want)
	}
	if err := exec(`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted)
		values ('LEGION-208', 'acme/widgets', 4208, 'legion/LEGION-208.z', 'head-z', now(), '[]', 0, 0, '[]', 0, '', '')`); !refusedBy(err, "23505", "pull_requests_pkey") {
		t.Fatalf("a second row of LEGION-208 after the way back = %v, want the key issue to refuse it (23505)", err)
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, pullRequestsByTaskVersion); got[0] != "0" {
		t.Fatalf("schema_version rows of %d after the way back = %s, want none", pullRequestsByTaskVersion, got[0])
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if merge := read("the merge pull request of LEGION-208 after the roll-forward", func(tx pgx.Tx) (*record.PullRequest, error) {
		return records.MergePullRequest(ctx, tx, "LEGION-208")
	}); merge == nil || merge.Task != "x" {
		t.Fatalf("the merge pull request of LEGION-208 after the roll-forward = %+v, want its row of task x again", merge)
	}
}

// 20261202072700 keys what a pull request remembers of its settled heads by the issue and the
// branch, as it keys pull_requests. A row the release before wrote takes the branch of its issue's
// one pull request and keeps every other field. After the migration a second branch of the issue
// keeps a memory of its own, of the same kind and head as the first branch's, and a memory of a
// branch with no pull request is refused by the foreign key on pull_requests (issue, branch). The
// way back deletes the pull request of the second branch, which takes its memory with it (on
// delete cascade), before it keys the table by (issue, kind, head) again, so that key is written
// over rows that hold each of its values once; and it writes the foreign key on pull_requests
// (issue) again, which refuses a memory of an issue with no pull request. The roll-forward gives
// the row its branch again.
func TestMigrationPullRequestsByTaskKeysEachSettledHeadByItsBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, pullRequestsByTaskVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := store.Pool().Exec(ctx, sql, args...)
		return err
	}
	seed := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// LEGION-208 has no plan rows, so the way back keeps its pull request on legion/LEGION-208.
	seed(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'the issue', 'reviewing', 1, 'needs_review', 'A', 1)`)
	pullRequest := `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted)
		values ('LEGION-208', 'acme/widgets', $1, $2, 'h2', now(), '[]', 0, 0, '[]', 0, '', '')`
	seed(pullRequest, 1208, "legion/LEGION-208")
	seed(`insert into pull_request_settled_heads (issue, kind, position, head, fence)
		values ('LEGION-208', 'pull_request', 0, 'h1', '{"checkRuns": []}'::jsonb),
		('LEGION-208', 'head_run', 0, 'h1', '{"checkRuns": [{"name": "unit", "id": 7}]}'::jsonb)`)
	const memory = `select issue || ' ' || kind || ' ' || position || ' ' || head || ' ' || fence::text
		from pull_request_settled_heads order by kind`
	before := rowsAsText(t, store, memory)
	if len(before) != 2 {
		t.Fatalf("the settled heads before the migration = %q, want the two rows the fixture wrote", before)
	}
	if got := rowsAsText(t, store, settledHeadsKeys); !slices.Equal(got, releaseBeforesSettledHeadsKeys) {
		t.Fatalf("the keys of the settled heads before the migration = %q, want %q: the fixture is not the database main wrote", got, releaseBeforesSettledHeadsKeys)
	}
	const branches = `select distinct issue || ' ' || branch from pull_request_settled_heads order by 1`

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the pull requests by task: %v", err)
	}
	if got := rowsAsText(t, store, memory); !slices.Equal(got, before) {
		t.Fatalf("the settled heads after the migration = %q, want each row whole: %q", got, before)
	}
	if got, want := rowsAsText(t, store, branches), []string{"LEGION-208 legion/LEGION-208"}; !slices.Equal(got, want) {
		t.Fatalf("the branches of the settled heads after the migration = %q, want %q: the branch of the issue's one pull request", got, want)
	}
	if got, want := rowsAsText(t, store, settledHeadsKeys), []string{
		"pull_request_settled_heads_issue_fkey FOREIGN KEY (issue, branch) REFERENCES pull_requests(issue, branch) ON DELETE CASCADE",
		"pull_request_settled_heads_pkey PRIMARY KEY (issue, branch, kind, head)",
	}; !slices.Equal(got, want) {
		t.Fatalf("the keys of the settled heads after the migration = %q, want %q", got, want)
	}
	seed(pullRequest, 2208, "legion/LEGION-208.y")
	other := `insert into pull_request_settled_heads (issue, branch, kind, position, head, fence)
		values ('LEGION-208', $1, 'pull_request', 0, 'h1', '{"checkRuns": []}'::jsonb)`
	if err := exec(other, "legion/LEGION-208.y"); err != nil {
		t.Fatalf("remember h1 for the pull request of legion/LEGION-208.y, which legion/LEGION-208's remembers too: %v", err)
	}
	if err := exec(other, "legion/LEGION-208.z"); !refusedBy(err, "23503", "pull_request_settled_heads_issue_fkey") {
		t.Fatalf("remember h1 for legion/LEGION-208.z, which has no pull request = %v, want the foreign key to refuse it (23503)", err)
	}

	if err := exec(wayBackOf(t, pullRequestsByTaskVersion, pullRequestsByTaskRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := rowsAsText(t, store, memory); !slices.Equal(got, before) {
		t.Fatalf("the settled heads after the way back = %q, want legion/LEGION-208's whole and legion/LEGION-208.y's deleted: %q", got, before)
	}
	if err := exec(`select branch from pull_request_settled_heads`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("select branch from pull_request_settled_heads after the way back = %v, want the column unknown", err)
	}
	if got := rowsAsText(t, store, settledHeadsKeys); !slices.Equal(got, releaseBeforesSettledHeadsKeys) {
		t.Fatalf("the keys of the settled heads after the way back = %q, want %q: the ones 20261120144241 wrote", got, releaseBeforesSettledHeadsKeys)
	}
	if err := exec(`insert into pull_request_settled_heads (issue, kind, position, head, fence)
		values ('LEGION-209', 'pull_request', 0, 'h1', '{"checkRuns": []}'::jsonb)`); !refusedBy(err, "23503", "pull_request_settled_heads_issue_fkey") {
		t.Fatalf("remember h1 for LEGION-209, which has no pull request, after the way back = %v, want the foreign key to refuse it (23503)", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got, want := rowsAsText(t, store, branches), []string{"LEGION-208 legion/LEGION-208"}; !slices.Equal(got, want) {
		t.Fatalf("the branches of the settled heads after the roll-forward = %q, want %q", got, want)
	}
}

// The way back of 20261202072700 keeps, of an issue whose plan holds several tasks, the row of the
// task that merges on the branch that task holds, which is not the issue's own branch. LEGION-208's
// plan holds task a, on legion/LEGION-208, and task b, which needs a and so is the task that
// merges, on legion/LEGION-208.b, each with its pull request and a remembered head; LEGION-209's
// plan holds one task, x, with no branch on its row, whose pull request is on legion/LEGION-209.
// The way back deletes a's row, which takes a's memory with it, keeps b's row and b's memory and
// x's row. The test migrates through pullRequestsByTaskVersion, runs only that migration's way
// back, and checks the restored table keys and deleted version row. It does not undo the
// lower-stamped claim backstop or idle decline migrations. Migrate then applies every missing
// migration, and b's row is LEGION-208's merge again.
//
// The control: a way back that keeps the row on legion/<KEY> of every issue, as an issue of one
// task holds it, where LEGION-208 keeps a's row and loses b's.
func TestThePullRequestsByTaskWayBackKeepsTheRowOfEachIssuesMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, pullRequestsByTaskVersion)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, key := range []string{"LEGION-208", "LEGION-209"} {
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, 'LEGION', 'the issue', 'reviewing', 1, 'needs_review', 'A', 1)`, key)
		exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`, key)
	}
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch)
		values ('LEGION-208', 1, 'a', 1, 'Build the widget.', 'done', 'legion/LEGION-208')`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, branch)
		values ('LEGION-208', 1, 'b', 1, 'Test the widget.', '{a}', 'running', 'legion/LEGION-208.b')`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		values ('LEGION-209', 1, 'x', 1, 'Build the gadget.', 'running')`)
	pullRequest := `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted)
		values ($1, 'acme/widgets', $2::integer, $3, 'head-' || $2::integer, now(), '[]', 0, 0, '[]', 0, '', '')`
	exec(pullRequest, "LEGION-208", 41, "legion/LEGION-208")
	exec(pullRequest, "LEGION-208", 42, "legion/LEGION-208.b")
	exec(pullRequest, "LEGION-209", 43, "legion/LEGION-209")
	exec(`insert into pull_request_settled_heads (issue, branch, kind, position, head, fence)
		values ('LEGION-208', 'legion/LEGION-208', 'pull_request', 0, 'head-41', '{"checkRuns": []}'::jsonb),
		('LEGION-208', 'legion/LEGION-208.b', 'pull_request', 0, 'head-42', '{"checkRuns": []}'::jsonb)`)

	exec(wayBackOf(t, pullRequestsByTaskVersion, pullRequestsByTaskRelease))
	if got, want := rowsAsText(t, store, `select issue || ' ' || number || ' ' || branch from pull_requests order by issue`), []string{
		"LEGION-208 42 legion/LEGION-208.b", "LEGION-209 43 legion/LEGION-209",
	}; !slices.Equal(got, want) {
		t.Fatalf("the pull requests after the way back = %q, want %q: the row of each issue's merge, b's of LEGION-208", got, want)
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || head from pull_request_settled_heads order by issue, head`), []string{
		"LEGION-208 head-42",
	}; !slices.Equal(got, want) {
		t.Fatalf("the settled heads after the way back = %q, want %q: b's kept, a's deleted with its row", got, want)
	}
	if got := rowsAsText(t, store, settledHeadsKeys); !slices.Equal(got, releaseBeforesSettledHeadsKeys) {
		t.Fatalf("the keys of the settled heads after the way back = %q, want %q", got, releaseBeforesSettledHeadsKeys)
	}
	if got, want := rowsAsText(t, store, `select pg_get_constraintdef(oid) from pg_constraint where conname = 'pull_requests_pkey'`), []string{
		"PRIMARY KEY (issue)",
	}; !slices.Equal(got, want) {
		t.Fatalf("the key of pull_requests after the way back = %q, want %q", got, want)
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, pullRequestsByTaskVersion); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	var merge *record.PullRequest
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		merge, err = record.NewStore().MergePullRequest(ctx, tx, "LEGION-208")
		return err
	}); err != nil {
		t.Fatalf("read the merge pull request of LEGION-208 after the roll-forward: %v", err)
	}
	if merge == nil || merge.Number != 42 || merge.Task != "b" {
		t.Fatalf("the merge pull request of LEGION-208 after the roll-forward = %+v, want b's #42", merge)
	}
}

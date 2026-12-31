package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const pullRequestsByRepositoryVersion = 20261204192929

const pullRequestsByRepositoryRelease = "the pull requests by repository and number"

const pullRequestKeys = `select k.conrelid::regclass::text || ' ' || k.conname || ' ' || pg_get_constraintdef(k.oid)
	from pg_constraint k where k.conrelid in ('public.pull_requests'::regclass, 'public.pull_request_settled_heads'::regclass)
	and k.contype in ('p', 'f', 'u')
	union all select i.tablename || ' ' || i.indexname || ' ' || i.indexdef from pg_indexes i
	where i.schemaname = current_schema() and i.tablename in ('pull_requests', 'pull_request_settled_heads')
	order by 1`

func TestTheWayBackOfThePullRequestsMigrationRestoresTheKeyOfTheBase(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := emptyStore(t)
	migrateThrough(t, base, pullRequestsByRepositoryVersion-1)
	baseKeys := rowsAsText(t, base, pullRequestKeys)
	if len(baseKeys) == 0 {
		t.Fatal("the database of the version before holds no key of pull_requests, so the way back has nothing to be held to")
	}

	store := emptyStore(t)
	migrateThrough(t, store, taskWorkflowImportsVersion-1)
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
	seed(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'the issue', 'reviewing', 1, 'needs_review', 'A', 1, 'acme/widgets', 'Acme/Widgets')`)
	seed(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
		values ('LEGION-210', 'LEGION-210', 'LEGION', 'the replayed issue', 'reviewing', 1, 'needs_review', 'C', 1, 'acme/widgets', 'acme/widgets', 'main'),
		('LEGION-211', 'LEGION-211', 'LEGION', 'the planned issue', 'reviewing', 1, 'needs_review', 'D', 1, 'acme/widgets', 'acme/widgets', 'main')`)
	seed(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-211', 1, 1, 'owner', 'artifact-211', 'legion-legion-legion-211-architect', now())`)
	seed(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch)
		values ('LEGION-211', 1, 'a', 1, 'Build the widget.', 'running', 'legion/LEGION-211')`)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	keys := rowsAsText(t, store, pullRequestKeys)
	if strings.Join(keys, "\n") == strings.Join(baseKeys, "\n") {
		t.Fatalf("the keys after the migration = %q, the keys of the version before: the migration keyed nothing", keys)
	}
	if !slices.ContainsFunc(keys, func(key string) bool {
		return strings.HasPrefix(key, "pull_requests pull_requests_issue ") && strings.HasSuffix(key, " (issue)")
	}) {
		t.Fatalf("the keys after the migration = %q, want an index of pull_requests on the issue alone: each read of an issue's pull requests filters on it", keys)
	}
	pullRequest := `insert into pull_requests (issue, repo, number, branch, base, state, head_sha, head_updated_at, failing, fix_attempts,
		blocked_attempts, check_runs, generation, snapshot, head_counted, review_decision)
		values ($1, $2, $3::integer, $4, $5, $6, $7, $8::timestamptz, '[]', 0, 0, '[]', 0, '', '', $9)`
	seed(pullRequest, "LEGION-208", "acme/widgets", 41, "legion/LEGION-208", "", "merged", "h41", "2026-11-26T10:00:00Z", nil)
	seed(pullRequest, "LEGION-208", "acme/widgets", 44, "legion/LEGION-208", "", "open", "h44", "2026-11-26T11:00:00Z", `{"state": "approved", "head": "h44"}`)
	seed(pullRequest, "LEGION-208", "acme/gadgets", 7, "legion/LEGION-208", "", "open", "h7", "2026-11-26T12:00:00Z", nil)
	seed(pullRequest, "LEGION-210", "acme/widgets", 3654, "legion/LEGION-210", "main", "open", "a95b58b7", "2026-11-16T21:50:00Z", nil)
	seed(pullRequest, "LEGION-210", "acme/widgets", 3955, "legion/LEGION-210", "legion/LEGION-210-ci-base", "open", "a95b58b7",
		"2026-11-16T21:54:48Z", nil)
	seed(pullRequest, "LEGION-211", "acme/widgets", 50, "legion/LEGION-211", "legion/LEGION-211-ci-base", "open", "h50", "2026-11-26T12:00:00Z", nil)
	seed(pullRequest, "LEGION-211", "acme/widgets", 52, "legion/LEGION-211", "main", "open", "h52", "2026-11-26T11:00:00Z", nil)
	for _, pr := range []struct {
		repo   string
		number int
	}{{"acme/widgets", 41}, {"acme/widgets", 44}, {"acme/gadgets", 7}} {
		seed(`insert into pull_request_settled_heads (repo, number, kind, position, head, fence)
			values ($1, $2::integer, 'pull_request', 0, 'h' || $2::text, '{"checkRuns": []}'::jsonb)`, pr.repo, pr.number)
	}
	seed(`insert into pull_request_links (issue, repo, number) values ('LEGION-208', 'acme/gadgets', 7)`)
	queue := func(kind, payload string) error {
		return exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, 'LEGION-208', $2::jsonb, 0, now(), '')`,
			kind, payload)
	}
	for _, row := range []struct{ kind, payload string }{
		{"pull_request_link_read", `{"repo": "acme/gadgets", "number": 7}`},
		{"pull_request_branch_read", `{"generation": 1, "repo": "acme/gadgets", "number": 7, "branches": ["legion/LEGION-208"]}`},
		{"notice", `{"kind": "pr-closed-others-open", "role": "architect"}`},
		{"notice", `{"kind": "pr-holds-close", "role": "architect"}`},
		{"notice", `{"kind": "pr-link-refused", "role": "architect"}`},
		{"merge_queue_read", `{"repo": "acme/gadgets", "number": 7, "head": "h7"}`},
		{"merge_queue_read", `{"number": 44, "head": "h44"}`},
		{"notice", `{"kind": "pr-merged", "role": "architect"}`},
	} {
		if err := queue(row.kind, row.payload); err != nil {
			t.Fatalf("queue a %s row %s: %v", row.kind, row.payload, err)
		}
	}

	runTheWaysBack(t, openWayBackConn(t, store), pullRequestsByRepositoryVersion, 0, "LEGION")
	if err := exec(wayBackOf(t, pullRequestsByRepositoryVersion, pullRequestsByRepositoryRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if got := rowsAsText(t, store, pullRequestKeys); strings.Join(got, "\n") != strings.Join(baseKeys, "\n") {
		t.Fatalf("the keys after the way back =\n%s\nwant the keys of the version before:\n%s", strings.Join(got, "\n"), strings.Join(baseKeys, "\n"))
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || repo || '#' || number || ' ' || branch from pull_requests order by 1`), []string{
		"LEGION-208 acme/widgets#44 legion/LEGION-208",
		"LEGION-210 acme/widgets#3654 legion/LEGION-210",
		"LEGION-211 acme/widgets#52 legion/LEGION-211",
	}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the pull requests after the way back = %q, want %q: of each branch the task's own, open before merged, then on the default branch, "+
			"then the lowest number, and not the linked one", got, want)
	}
	if got, want := rowsAsText(t, store, `select issue || ' ' || branch || ' ' || kind || ' ' || head from pull_request_settled_heads order by 1`),
		[]string{"LEGION-208 legion/LEGION-208 pull_request h44"}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the settled heads after the way back = %q, want %q: #44's own, by its issue and its branch", got, want)
	}
	if tableExists(t, store, "pull_request_links") {
		t.Fatal("pull_request_links stands after the way back, want it dropped")
	}
	for _, column := range []string{"review_decision", "merged_as_own"} {
		if shape := columnShape(t, store, "pull_requests", column); shape != "" {
			t.Fatalf("pull_requests.%s after the way back = %s, want it dropped", column, shape)
		}
	}
	if got, want := rowsAsText(t, store, `select kind || ' ' || payload::text from outbox order by id`), []string{
		`merge_queue_read {"head": "h44", "number": 44}`,
		`notice {"kind": "pr-merged", "role": "architect"}`,
	}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the outbox after the way back = %q, want %q: the rows the release before reads alone", got, want)
	}
	var pgErr *pgconn.PgError
	for _, row := range []struct{ kind, payload string }{
		{"pull_request_link_read", `{"repo": "acme/gadgets", "number": 7}`},
		{"pull_request_branch_read", `{"generation": 1, "repo": "acme/gadgets", "number": 7, "branches": ["legion/LEGION-208"]}`},
	} {
		if err := queue(row.kind, row.payload); !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "outbox_kind_fkey" {
			t.Fatalf("queueing a %s row after the way back = %v, want outbox_kind_fkey to refuse it (23503)", row.kind, err)
		}
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, pullRequestsByRepositoryVersion); got[0] != "0" {
		t.Fatalf("schema_version rows of %d after the way back = %s, want none", pullRequestsByRepositoryVersion, got[0])
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	var pr *record.PullRequest
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestByNumber(ctx, tx, "Acme/Widgets", 44)
		return err
	}); err != nil {
		t.Fatalf("read acme/widgets#44 after the roll-forward: %v", err)
	}
	if pr == nil || pr.Issue != "LEGION-208" || pr.Branch != "legion/LEGION-208" || len(pr.SettledHeads) != 1 {
		t.Fatalf("acme/widgets#44 after the roll-forward = %+v, want LEGION-208's row on legion/LEGION-208 with its settled head", pr)
	}
}

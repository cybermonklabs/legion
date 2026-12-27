package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// measuredRows stores a row in each table below pull request <number>, whose head is <commit>. measuredOwnRows are those
// that only a stored pull request can have.
const (
	measuredRows = `
insert into ci_check_maps (repo, commit_sha, blob_sha, apps) values ('acme/gadgets', '<commit>', 'x', '{}');
insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (<id>, 1, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
	values (<id>, 'acme/gadgets', '<commit>', <id>, 1, 'completed', now(), now(), 1, 1, 'x');
insert into ci_check_runs (check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (<id>, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_check_suites (check_suite_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
	values (<id>, 'acme/gadgets', '<commit>', now(), now(), 1, 1, 'x', true);
insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
	values ('acme/gadgets', 1, '<commit>', 'x', true, now(), now(), 1, 1, 'x');
insert into ci_merged_head_runs (repo, head_sha, check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source)
	values ('acme/gadgets', '<commit>', 'x', 'x', <id>, 'completed', 'success', 'x', '1', 'x', <number>, 'x');
insert into branch_commits (repo, branch, sha, on_branch) values ('acme/gadgets', 'main', '<commit>', false);
insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('acme/gadgets', '<commit>', '<commit>', false, now());
insert into commit_pull_reads (repo, sha, not_before) values ('acme/gadgets', '<commit>', now());
insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, url)
	values ('acme/gadgets', <id>, 'pr_checks', <number>, '<commit>', now(), now(), 'x');
insert into delivery_run_jobs (repo, run_id, name) values ('acme/gadgets', <id>, 'x');
insert into delivery_run_warnings (repo, run_id, job_names, apply_step) values ('acme/gadgets', <id>, '{}', 'x');
insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, recorded_by)
	values ('acme/gadgets', 'web', '<commit>', now(), 'delivery_run', <id>, '{}');
insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
	values ('acme/gadgets', '<commit>', 'gh-readonly-queue/main/pr-<number>-aa', 'x');
insert into merge_bot_groups (repo, id, pass_at, judgement, base_sha, members, size, left_out, mode, verdicts)
	values ('acme/gadgets', '<group>', now(), 1, 'x', '[{"number":<number>,"lower":[]}]', 1, '[]', 'x', '[]');
insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits)
	values ('acme/gadgets', '<staging>', '<group>', 'x', '[{"number":<number>,"lower":[]}]', '<commit>', '[]');
insert into merge_bot_merges (repo, staging, action, layers) values ('acme/gadgets', '<staging>', 'merge', '[{"number":<number>}]');
insert into merge_bot_outcomes (repo, number, head, kind, ended_at) values ('acme/gadgets', <number>, '<commit>', 'landed', now());
insert into merge_bot_run_causes (repo, run, attempt, group_sha, at, verdict, named, tests, cancelled)
	values ('acme/gadgets', <id>, 1, '<commit>', now(), 'leaves', '{<number>}', '{}', false);
insert into merge_bot_staging_cancels (repo, staging, n, run, work) values ('acme/gadgets', '<staging>', 1, <id>, 'x');
insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
	values ('acme/gadgets', '<staging>', <number>, '<commit>', '', 'x', <id>, 'x');
insert into merge_bot_staging_pushes (repo, staging, n, ref, reason) values ('acme/gadgets', '<staging>', 1, 'x', 'x');
insert into merge_bot_tells (repo, number, head, staging) values ('acme/gadgets', <number>, '<commit>', '<staging>');
insert into merge_bot_tree_checks (repo, id, kind, head_sha, head_ref, base_sha, members, state)
	values ('acme/gadgets', '<group>', 'x', '<commit>', 'x', 'x', '[{"number":<number>,"lower":[]}]', 'x');
insert into merge_window_events (repo, number, kind, source, event_at) values ('acme/gadgets', <number>, 'x', 'github', now());
insert into merge_window_label_writes (repo, number, head, action, outcome) values ('acme/gadgets', <number>, '<commit>', 'add', 'written');
insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
	values ('acme/gadgets', <number>, 'x', <id>, 'APPROVED', '<commit>', now());
insert into events (issue_key, project_key, seq, type, actor, payload, notify)
select case when copied.on_issue then 'GDGT-48' end, case when not copied.on_issue then 'GDGT' end, 10 * <id> + copied.place, copied.type,
	'{"kind":"system","id":"test"}', '{"repo":"acme/gadgets"}'::jsonb || copied.payload, false
from (values
	(1, 'deploy.written', false, (select jsonb_build_object('id', max(id)::text) from deploys)),
	(2, 'deploy.recorded', true, '{"program":"web","commit":"<commit>"}'),
	(3, 'merge_bot.group_recorded', false, '{"group":"<group>"}'),
	(4, 'merge_window.stack_lending_changed', false, '{"lending":[{"lower":<number>,"lender":<number>}]}'),
	(5, 'issue.deployed', true, '{"number":<number>}'),
	(6, 'issue.pull_request_closed', true, '{"number":<number>}')
) copied(place, type, on_issue, payload);
`
	measuredOwnRows = `
insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo) values ('acme/gadgets', <number>, '<commit>', '', false) on conflict do nothing;
insert into pull_request_former_heads (repo, number, head_sha) values ('acme/gadgets', <number>, md5('former<number>')||'00000000') on conflict do nothing;
insert into pull_request_attribution_moves (repo, number, from_key, to_key, source) values ('acme/gadgets', <number>, 'GDGT-48', 'GDGT-647', 'x') on conflict do nothing;
insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks) values ('acme/gadgets', <number>, '<commit>', '{}', '{}') on conflict do nothing;
insert into pull_request_link_reads (repo, number, generation, due_at) values ('acme/gadgets', <number>, 1, 'infinity') on conflict do nothing;
insert into pull_request_reads_owed (repo, number, reason) values ('acme/gadgets', <number>, 'failure') on conflict do nothing;
insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ('acme/gadgets', <number>, '<commit>', '{}', '{}') on conflict do nothing;
insert into pull_request_window_facts (repo, number, head_sha) values ('acme/gadgets', <number>, '<commit>') on conflict do nothing;
insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
	values ('acme/gadgets', <number>, '<commit>', 'main', '{}', '', now()) on conflict do nothing;
`
)

// measuredWork is what the statements of one write did, as the client sees it.
type measuredWork struct {
	mu         sync.Mutex
	statements int
	copies     int
	began      map[uint32]time.Time
	longest    time.Duration
	backends   map[uint32]bool
}

type measuredStatement struct{}

func (w *measuredWork) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.statements++
	if strings.Contains(data.SQL, "with stale as materialized") {
		w.copies++
	}
	pid := conn.PgConn().PID()
	w.backends[pid] = true
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(data.SQL)), "begin") {
		w.began[pid] = time.Now()
	}
	return context.WithValue(ctx, measuredStatement{}, strings.ToLower(strings.TrimSpace(data.SQL)))
}

func (w *measuredWork) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	w.mu.Lock()
	defer w.mu.Unlock()
	sql, _ := ctx.Value(measuredStatement{}).(string)
	began, open := w.began[conn.PgConn().PID()]
	if open && (strings.HasPrefix(sql, "commit") || strings.HasPrefix(sql, "rollback")) {
		w.longest = max(w.longest, time.Since(began))
		delete(w.began, conn.PgConn().PID())
	}
}

func (w *measuredWork) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (w *measuredWork) TraceBatchQuery(_ context.Context, _ *pgx.Conn, _ pgx.TraceBatchQueryData) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.statements++
}

func (w *measuredWork) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type measurement struct {
	Side, Write                       string
	Round, Use                        int
	HandlerMs, TransactionMs          float64
	Statements, CopyKeys, Connections int
}

// measuredGitHub answers a pull request and its commits as they were last served.
type measuredGitHub struct {
	mu             sync.Mutex
	pulls, commits map[string]any
}

func newMeasuredGitHub(t *testing.T, fake *fakeGitHub) *measuredGitHub {
	t.Helper()
	g := &measuredGitHub{pulls: map[string]any{}, commits: map[string]any{}}
	answer := func(held map[string]any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			mustEncode(t, w, held[r.PathValue("number")])
		}
	}
	fake.handle("GET /repos/acme/gadgets/pulls/{number}", answer(g.pulls))
	fake.handle("GET /repos/acme/gadgets/pulls/{number}/commits", answer(g.commits))
	return g
}

func (g *measuredGitHub) serve(number string, answer map[string]any, commit string, pull firstSourcePull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[number] = answer
	g.commits[number] = []any{map[string]any{"sha": commit, "commit": map[string]any{
		"message": pull.commits[0], "author": map[string]any{"date": pull.updated},
	}}}
}

func measuredCommit(number int, push string) string {
	return fmt.Sprintf("%040x", 0x5e771e<<24+number*16+len(push))
}

// TestMeasureWhatAWriteOfAPullRequestCosts sends each write through the intake of pull request events, round by round in
// turns with the same test of another tree, and appends one line of JSON for each to MEASURE_DIR/<MEASURE_SIDE>.jsonl.
// Each round opens a new pool and does the write twice in it, on two pull requests alike.
//
//nolint:paralleltest // it measures times
func TestMeasureWhatAWriteOfAPullRequestCosts(t *testing.T) {
	side, dir := os.Getenv("MEASURE_SIDE"), os.Getenv("MEASURE_DIR")
	if side == "" || dir == "" {
		t.Skip("MEASURE_SIDE and MEASURE_DIR name no measurement")
	}
	rounds, err := strconv.Atoi(cmp.Or(os.Getenv("MEASURE_ROUNDS"), "24"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	database := storetest.Open(t)
	seedFirstSourceIssues(t, ctx, database.Pool)
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('NEXT', 'Next', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		values ('NEXT-1', 'NEXT', 1, 'The next work', 'todo', '{"kind":"system","id":"test"}', 'NEXT-1', 'acme/gadgets')`)
	exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/gadgets', 'main', 'x', '{}', now())`)

	fake := newFakeGitHub(t)
	github := newMeasuredGitHub(t, fake)
	leases := deliveryTestLeases(t, database.Pool)
	broker := events.NewBroker()
	intakeOn := func(pool *store.Pool) *Intake {
		return newIntake(tuningFor(t), nil, pool, leases, fake.newTestClient(), broker, nil, NewAttributor())
	}
	minute := 0
	send := func(in *Intake, number int, action, title, push string) {
		t.Helper()
		minute++
		commit := measuredCommit(number, push)
		pull := firstSourcePull{title: title, branch: "topic", commits: []string{"Do the work"}}
		pull.updated = time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute).Format(time.RFC3339)
		answer := firstSourcePullJSON(number, pull)
		answer["head"].(map[string]any)["sha"] = commit
		github.serve(strconv.Itoa(number), answer, commit, pull)
		body := map[string]any{"action": action, "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": answer}
		if action == "synchronize" {
			body["before"], body["after"] = measuredCommit(number, ""), commit
		}
		if _, err := in.handlePullRequestEnvelope(ctx, nil, envelopePayload(t, body)); err != nil {
			t.Fatalf("%s #%d: %v", action, number, err)
		}
	}
	rowsOf := func(number int, sql string) string {
		return strings.NewReplacer("<number>", strconv.Itoa(number), "<id>", strconv.Itoa(number), "<commit>", measuredCommit(number, ""),
			"<group>", fmt.Sprintf("00000000-0000-4000-8000-%012d", number), "<staging>", fmt.Sprintf("00000000-0000-4000-9000-%012d", number)).Replace(sql)
	}
	settle := func() {
		t.Helper()
		var settles bool
		if err := database.Pool.QueryRow(ctx, `select to_regprocedure('public.settle_pull_request_item_claim_marks(text,integer,jsonb)') is not null`).Scan(&settles); err != nil {
			t.Fatal(err)
		}
		if settles {
			exec(`select settle_pull_request_item_claim_marks(marked.repo, marked.number) from (select distinct repo, number from pull_request_item_claim_marks) marked`)
		}
	}

	writes := []struct {
		name   string
		stored bool
		send   func(in *Intake, number int)
	}{
		{"1 a new pull request that gets its issue", false, func(in *Intake, number int) { send(in, number, "opened", "GDGT-48: the work", "") }},
		{"2 an ordinary push", true, func(in *Intake, number int) { send(in, number, "synchronize", "GDGT-48: the work", "pushed") }},
		{"3 a move inside a project", true, func(in *Intake, number int) { send(in, number, "edited", "GDGT-647: the work", "") }},
		{"4 a move to another project", true, func(in *Intake, number int) { send(in, number, "edited", "NEXT-1: the work", "") }},
	}
	numberOf := func(write, round, use int) int { return 1000*(write+1) + 2*round + use }
	setup := intakeOn(database.Pool)
	for write, kind := range writes {
		for round := range rounds {
			for use := range 2 {
				number := numberOf(write, round, use)
				if kind.stored {
					send(setup, number, "opened", "GDGT-48: the work", "")
				}
				exec(rowsOf(number, measuredRows))
				if kind.stored {
					exec(rowsOf(number, measuredOwnRows))
				}
			}
		}
		settle()
	}
	exec(`vacuum analyze`)

	turn := func(name string) string { return filepath.Join(dir, name) }
	other, first := "ours", side == "main"
	if side == "ours" {
		other = "main"
	}
	await := func(name string) {
		t.Helper()
		for began := time.Now(); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(turn(name)); err == nil {
				return
			}
			if time.Since(began) > 20*time.Minute {
				t.Fatalf("the other tree has not reached %s", name)
			}
		}
	}
	done := func(name string) {
		t.Helper()
		if err := os.WriteFile(turn(name), nil, fs.FileMode(0o600)); err != nil {
			t.Fatal(err)
		}
	}
	out, err := os.OpenFile(turn(side+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	lines := json.NewEncoder(out)
	done(side + ".ready")
	await(other + ".ready")
	for round := range rounds {
		for write, kind := range writes {
			step := fmt.Sprintf("%d-%d", round, write)
			if !first {
				await(other + ".done." + step)
			} else if last := round*len(writes) + write - 1; last >= 0 {
				await(fmt.Sprintf("%s.done.%d-%d", other, last/len(writes), last%len(writes)))
			}
			work := &measuredWork{began: map[uint32]time.Time{}, backends: map[uint32]bool{}}
			pool := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MinConns, config.MinIdleConns = 0, 0
				config.ConnConfig.Tracer = work
			}).Pool
			in := intakeOn(pool)
			for use := range 2 {
				work.mu.Lock()
				work.statements, work.copies, work.longest = 0, 0, 0
				work.mu.Unlock()
				began := time.Now()
				kind.send(in, numberOf(write, round, use))
				took := time.Since(began)
				work.mu.Lock()
				line := measurement{Side: side, Write: kind.name, Round: round, Use: use + 1, HandlerMs: float64(took.Microseconds()) / 1000,
					TransactionMs: float64(work.longest.Microseconds()) / 1000, Statements: work.statements, CopyKeys: work.copies, Connections: len(work.backends)}
				work.mu.Unlock()
				if err := lines.Encode(line); err != nil {
					t.Fatal(err)
				}
			}
			pool.Close()
			done(side + ".done." + step)
		}
	}
	for write, kind := range writes {
		var wrong int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pull_request_heads where number >= $1 and number < $1 + 1000 and issue_key is distinct from $2`,
			1000*(write+1), []string{"GDGT-48", "GDGT-48", "GDGT-647", "NEXT-1"}[write]).Scan(&wrong); err != nil || wrong != 0 {
			t.Errorf("%s: %d heads hold another issue than the write gave them, %v", kind.name, wrong, err)
		}
	}
}

# overlaps.py <url> [commit|number|key|address ...]: pairs of transactions that overlap on the schema of the form, in each
# order of the first write and of the commit, for each named way of finding a parent, or all. After both, the
# row has to hold the keys that a fresh stamp or settlement gives it. Which one waits is asked of PostgreSQL.
import subprocess, sys, threading, time

URL, WAYS = sys.argv[1], sys.argv[2:] or ['commit', 'number', 'key', 'address']
wrong = compared = 0


class Session:
    def __init__(self):
        self.p = subprocess.Popen(['psql', URL, '-XqAt'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, bufsize=1)
        self.pid = self.do('select pg_backend_pid();')[-1]

    def do(self, sql):
        self.p.stdin.write(sql + '\n\\echo --end\n')
        self.p.stdin.flush()
        said = []
        for line in self.p.stdout:
            if line.strip() == '--end':
                return [l for l in said if l and 'dispatch_item_claim_marks' not in l]
            said.append(line.strip())
        sys.exit(f'psql ended: {said}')


A, B, WATCH = Session(), Session(), Session()
sha = lambda n, k: f'{n:08d}' * 4 + f'{k:08d}'
ITEM = ('pull_request_reviews', 'merge_window_events', 'delivery_pull_requests', 'pull_request_heads', 'pull_request_former_heads', 'pull_request_item_heads', 'pull_request_items', 'pull_request_item_claim_marks')
writer = lambda n: f"""select set_config('dispatch.pull_request_item_writers', '["acme/widgets#{n}"]', true);"""
settle = lambda n: f"select settle_pull_request_item_claim_marks('acme/widgets', {n});"
head = lambda n: ("insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source, attribution_complete, event_at) "
                  f"values ('acme/widgets', {n}, '{sha(n, 1)}', 'work', 'main', 'open', 'GDGT-1: x', 'GDGT-1', 'title_body', true, now());")
push = lambda n: f"update pull_request_heads set head_before_sha = head_sha, head_sha = '{sha(n, 2)}', event_at = clock_timestamp() where repo = 'acme/widgets' and number = {n};"
move = lambda n: f"update pull_request_heads set issue_key = 'HEAD-76', title = 'HEAD-76: x', event_at = clock_timestamp() where repo = 'acme/widgets' and number = {n};"
check = lambda n, k: ("insert into ci_check_runs (stub, check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery) "
                      f"values (true, {n * 10 + k}, 'acme/widgets', '{sha(n, k)}', now(), now(), 1, 1, 'overlap-{n}-{k}');")
unfill = lambda n, k: ("alter table ci_check_runs disable trigger user; update ci_check_runs set target_project_keys = null, source_rule_required = null, words_unread = null "
                       f"where check_run_id = {n * 10 + k}; alter table ci_check_runs enable trigger user; "
                       "insert into key_fills (table_name, started_at) values ('ci_check_runs', now()) on conflict (table_name) do update set started_at = now();")
fill = lambda n, k: f"update ci_check_runs set target_project_keys = target_project_keys where check_run_id = {n * 10 + k};"


stamped = lambda n: f'update ci_check_runs set target_project_keys = target_project_keys where check_run_id / 10 = {n};'
checks = lambda n: f'select check_run_id, target_project_keys, words_unread from ci_check_runs where check_run_id / 10 = {n} order by 1;'

numbered = {
    'a review': ('pull_request_reviews', lambda n: f"insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) values ('acme/widgets', {n}, 'x', {n}, 'APPROVED', 'other', now());"),
    'a window event': ('merge_window_events', lambda n: f"insert into merge_window_events (repo, number, head, kind, source, event_at) values ('acme/widgets', {n}, 'other', 'x', 'github', now());"),
    'a batch that lists it': ('merge_bot_stagings', lambda n: f"insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits, started_at, ended_at) values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'b', '[{{\"number\": {n}}}]', 'other-{n}', '[]', now(), now());"),
}
of = {'merge_bot_stagings': "sha = 'other-{n}'"}
named = lambda table: (lambda n: f"select target_project_keys, words_unread from {table} where {of.get(table, 'number = {n}').format(n=n)};",
                       lambda n: f"update {table} set target_project_keys = target_project_keys where {of.get(table, 'number = {n}').format(n=n)};")
delivery = lambda n: ("insert into delivery_pull_requests (repo, number, title, url, author, issue_key, merged_at) "
                      f"values ('acme/widgets', {n}, 'GDGT-1: x', 'https://github.com/acme/widgets/pull/{n}', 'bob', 'GDGT-1', now());")

WATCH.do("insert into projects (key, name, default_assignee, owner, visibility) values ('HUSH', 'Hush', 'hal', 'hal', 'private') on conflict do nothing;")
hush_head = lambda n: head(n).replace('GDGT-1: x', f'HUSH-{n}: x').replace("'GDGT-1', 'title_body', true", "null, 'none', false")
hush_delivery = lambda n: delivery(n).replace('GDGT-1: x', f'HUSH-{n}: x').replace("'GDGT-1'", 'null')
issue = lambda n: f"insert into issues (key, project_key, number, title, created_by, rank) values ('HUSH-{n}', 'HUSH', {n}, 'x', '{{\"kind\": \"user\", \"id\": \"hal\"}}', 'a{n}');"
# The address is that of another item than the pull request, which the lock of the pull request does not cover.
address = lambda n: f'https://github.com/acme/widgets/issues/{n * 1000}'
link = lambda n: f"insert into issue_external_links (issue_key, url, kind) values ('HUSH-1', '{address(n)}', 'github_issue');"
cites = lambda n: (f"""update pull_request_items set own_inputs = jsonb_build_object('version', 1, 'head_sha', h.head_sha, 'base_ref', h.base_ref,
    'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', 'x', 'inputs', jsonb_build_object('TitleKeys', '[]'::jsonb, 'BranchKeys', '[]'::jsonb, 'CommitKeys', '[]'::jsonb,
    'BodyTrailerKeys', '[]'::jsonb, 'CommitTrailerKeys', '[]'::jsonb, 'TitleOnlyKeys', '[]'::jsonb, 'HeadRepo', 'acme/widgets', 'CitedIssues', jsonb_build_array('{address(n)}')))
    from pull_request_heads h where h.number = {n} and pull_request_items.number = {n}; select refresh_pull_request_item_claims('acme/widgets', {n});""")
claims = lambda table: (lambda n: f'select target_project_keys from {table} where number = {n};', lambda n: f"select settle_pull_request_item_claim_marks('acme/widgets', {n}, '[{{\"head_sha\": \"\"}}]');")


def clean(n):
    WATCH.do(f"delete from ci_check_runs where check_run_id / 10 = {n}; delete from merge_bot_stagings where sha = 'other-{n}'; delete from issue_external_links where url = '{address(n)}';"
             + ''.join(f'delete from {t} where number = {n};' for t in ITEM) + f"delete from issues where key = 'HUSH-{n}';")


def ends(thread, pid):
    """Waits until the statement of thread has ended, and is false where backend pid waits for another before that."""
    while thread.is_alive():
        if WATCH.do(f"select cardinality(pg_blocking_pids({pid})) > 0;") == ['t']:
            return False
        thread.join(0.05)
    return True


def pair(way, name, before, row, other, keys=checks, again=stamped, marks=writer):
    global wrong, compared
    if way not in WAYS:
        return
    for row_first in (True, False):
        for row_commits_first in (True, False):
            n = 9400 + compared
            compared += 1
            clean(n)
            WATCH.do(''.join(sql(n) for sql in before))
            sides = [(A, 'begin;' + row(n)), (B, 'begin;' + marks(n) + other(n))]
            first, second = sides if row_first else reversed(sides)
            said = first[0].do(first[1])
            thread = threading.Thread(target=lambda: said.extend(second[0].do(second[1])))
            thread.start()
            if waited := not ends(thread, second[0].pid):
                said += first[0].do('commit;')
                thread.join()
                said += second[0].do('commit;')
            else:
                for session in (A, B) if row_commits_first else (B, A):
                    said += session.do('commit;')
            WATCH.do(settle(n))
            held = WATCH.do(keys(n))
            WATCH.do(again(n))
            fresh = WATCH.do(keys(n))
            errors = [l for l in said if 'ERROR' in l]
            right = held == fresh and held and all('{}' not in l and '||' not in l for l in held) and not errors
            wrong += not right
            print('ok   ' if right else 'WRONG', name, '| first:', 'the row' if row_first else 'the other', '| commits first:', 'the row' if row_commits_first else 'the other',
                  '| waited' if waited else '| side by side', '| holds', held, '| fresh', fresh, *errors[:1])
            clean(n)


pair('commit', 'a check and the push that brings its commit', [head, settle], lambda n: check(n, 2), push)
pair('commit', 'a check and the push that replaces its commit', [head, settle], lambda n: check(n, 1), push)
pair('commit', 'a check and the first head of its pull request', [], lambda n: check(n, 1), head)
pair('commit', 'a check of a known commit and a move', [head, settle], lambda n: check(n, 1), move)
# A build without the writer's mark leaves its write to the settlement that follows.
unmarked = lambda n: ''
pair('commit', 'a check and the push of an older build that brings its commit', [head, settle], lambda n: check(n, 2), push, marks=unmarked)
pair('commit', 'a check and the first head by an older build', [], lambda n: check(n, 1), head, marks=unmarked)
pair('commit', 'the key fill of a check and the push that brings its commit', [head, settle, lambda n: check(n, 2), lambda n: unfill(n, 2)], lambda n: fill(n, 2), push)
for what, (table, row) in numbered.items():
    pair('number', what + ' and the first head of its pull request', [], row, head, *named(table))
    pair('number', what + ' and the first delivery row', [], row, delivery, *named(table))
pair('key', 'a head and the issue that its title names', [], lambda n: writer(n) + hush_head(n), issue, *claims('pull_request_heads'))
pair('key', 'a delivery row and the issue that its title names', [], lambda n: writer(n) + hush_delivery(n), issue, *claims('delivery_pull_requests'))
if 'address' in WAYS:
    # Only an issue of the pull request's own repository claims it through an address.
    WATCH.do("delete from issues where key = 'HUSH-1';" + issue(1) + "update issues set repo = 'acme/widgets' where key = 'HUSH-1';")
pair('address', 'a read of words that cite an address and the link to it', [hush_head, settle], cites, link, *claims('pull_request_heads'))
print(f'OVERLAPS {compared} compared, {wrong} wrong')
sys.exit(1 if wrong or not compared else 0)

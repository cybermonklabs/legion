# overlaps.py <url>: pairs of transactions that overlap on the schema of the form, in each order of the first write and of
# the commit. After both, the row has to hold the keys that a fresh stamp gives it. Which one waits is asked of PostgreSQL.
import subprocess, sys, threading, time

URL = sys.argv[1]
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
ITEM = ('pull_request_heads', 'pull_request_former_heads', 'pull_request_item_heads', 'pull_request_items', 'pull_request_item_claim_marks')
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


def clean(n):
    WATCH.do(f'delete from ci_check_runs where check_run_id / 10 = {n};' + ''.join(f'delete from {t} where number = {n};' for t in ITEM))


def ends(thread, pid):
    """Waits until the statement of thread has ended, and is false where backend pid waits for another before that."""
    while thread.is_alive():
        if WATCH.do(f"select cardinality(pg_blocking_pids({pid})) > 0;") == ['t']:
            return False
        thread.join(0.05)
    return True


def pair(name, before, row, other):
    global wrong, compared
    for row_first in (True, False):
        for row_commits_first in (True, False):
            n = 9400 + compared
            compared += 1
            clean(n)
            WATCH.do(''.join(sql(n) for sql in before))
            sides = [(A, 'begin;' + row(n)), (B, 'begin;' + writer(n) + other(n))]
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
            keys = f"select check_run_id, target_project_keys, words_unread from ci_check_runs where check_run_id / 10 = {n} order by 1;"
            held = WATCH.do(keys)
            WATCH.do(f'update ci_check_runs set target_project_keys = target_project_keys where check_run_id / 10 = {n};')
            fresh = WATCH.do(keys)
            errors = [l for l in said if 'ERROR' in l]
            right = held == fresh and held and all('|{}|' not in l and '||' not in l for l in held) and not errors
            wrong += not right
            print('ok   ' if right else 'WRONG', name, '| first:', 'the row' if row_first else 'the other', '| commits first:', 'the row' if row_commits_first else 'the other',
                  '| waited' if waited else '| side by side', '| holds', held, '| fresh', fresh, *errors[:1])
            clean(n)


pair('a check and the push that brings its commit', [head, settle], lambda n: check(n, 2), push)
pair('a check and the push that replaces its commit', [head, settle], lambda n: check(n, 1), push)
pair('a check and the first head of its pull request', [], lambda n: check(n, 1), head)
pair('a check of a known commit and a move', [head, settle], lambda n: check(n, 1), move)
pair('the key fill of a check and the push that brings its commit', [head, settle, lambda n: check(n, 2), lambda n: unfill(n, 2)], lambda n: fill(n, 2), push)
print(f'OVERLAPS {compared} compared, {wrong} wrong')
sys.exit(1 if wrong or not compared else 0)

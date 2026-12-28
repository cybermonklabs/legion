# lockcost.py <url of the form> <url of a copy>: what the locks on a commit and on a number cost a CI batch, one check, a
# batch of reviews, and the first item of a pull request with 250 former commits. It takes the locks out of the copy.
# Server time, median of 15 after 3 that warm up. A commit that is locked both shared and alone counts once.
import statistics, subprocess, sys

FORM, COPY = sys.argv[1:3]
NAMESPACE = 1397052244


def psql(url, sql):
    ran = subprocess.run(['psql', url, '-XqAt', '-v', 'ON_ERROR_STOP=1'], input='set client_min_messages = error;\n' + sql, text=True, capture_output=True)
    if ran.returncode:
        sys.exit(ran.stderr[:900])
    return ran.stdout


commit = lambda of: f"lpad(to_hex(700000 + g % {of}), 40, 'e')"
checks = lambda count, of: ("insert into ci_check_runs (stub, check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery) "
                            f"select true, 9000000 + g, 'acme/widgets', {commit(of)}, now(), now(), 1, 1, 'c' || g from generate_series(1, {count}) g;")
STORED = ("insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source, attribution_complete, event_at) "
          "values ('acme/widgets', 9801, lpad(to_hex(700000), 40, 'e'), 'work', 'main', 'open', 'GDGT-1: x', 'GDGT-1', 'title_body', true, now());"
          f"insert into pull_request_former_heads (repo, number, head_sha) select 'acme/widgets', 9801, {commit(251)} from generate_series(1, 250) g;" + checks(250, 251))
reviews = ("insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) "
           "select 'acme/widgets', 97000 + g % 50, 'x' || g, 9000000 + g, 'APPROVED', 'other', now() from generate_series(1, 500) g;")
ITEMS = "insert into pull_request_items (repo, number) select 'acme/widgets', 97000 + g from generate_series(0, 49) g;"
SETTLED = ("insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source, attribution_complete, event_at) "
           "values ('acme/widgets', 9802, lpad(to_hex(700000), 40, 'e'), 'work', 'main', 'open', 'GDGT-1: x', 'GDGT-1', 'title_body', true, now());"
           f"insert into pull_request_former_heads (repo, number, head_sha) select 'acme/widgets', 9802, {commit(50)} from generate_series(1, 49) g;"
           "select settle_pull_request_item_claim_marks('acme/widgets', 9802);")
WORK = [('a batch of 500 checks of 50 commits', '', checks(500, 50), 50),
        ('a batch of 500 checks of 50 commits of a stored pull request', SETTLED, checks(500, 50), 51),
        ('one check', '', checks(1, 50), 1),
        ('a batch of 500 reviews of 50 pull requests that no write has stored', '', reviews, 50),
        ('a batch of 500 reviews of 50 stored pull requests', ITEMS, reviews, 50),
        ('the first item of a pull request with 251 commits, each with a check', STORED, "select settle_pull_request_item_claim_marks('acme/widgets', 9801);", 252)]


def measured(url, label, locked):
    for name, before, work, commits in WORK:
        took = psql(url, 'set plan_cache_mode = force_generic_plan;\n' + f"""begin; {before} select set_config('measure.began', clock_timestamp()::text, true); {work}
            select 'TOOK|' || extract(epoch from clock_timestamp() - current_setting('measure.began')::timestamptz) * 1000 || '|' ||
                (select count(distinct objid) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and classid = {NAMESPACE}); rollback;\n""" * 18)
        rows = [line.split('|') for line in took.splitlines() if line.startswith('TOOK|')][3:]
        times, held = [float(row[1]) for row in rows], {int(row[2]) for row in rows}
        print(f'LOCK {label:22} {name:70} median {statistics.median(times):7.1f} ms, highest {max(times):7.1f}, locks held {held}')
        if held != {commits if locked else 0}:
            sys.exit(f'{name} holds {held} locks {label}')


stamps = [s.replace('\0', '') for s in psql(COPY, f"select pg_get_functiondef(oid) || ';' || chr(1) from pg_proc where proname like '%\\_row\\_security\\_stamp' and prosrc like '%lock_shared({NAMESPACE}%'").split('\1') if s.strip()]
free = [''.join(line for line in stamp.splitlines(True) if f'lock_shared({NAMESPACE}' not in line).replace(' then\n    end if;', ' then\n    null;\n    end if;') for stamp in stamps]
print(f'LOCK {len(stamps)} stamps take one')
psql(COPY, 'begin;' + '\n'.join(free) + ''.join(f'drop trigger {table}_value_lock on {table};' for table in ('pull_request_items', 'pull_request_item_heads', 'issues', 'issue_external_links')) + 'commit;')
measured(FORM, 'with the lock', True)
measured(COPY, 'without the lock', False)
measured(FORM, 'with the lock, again', True)

# guardcost.py <url of a copy>: what a stamp's look for a stored commit without a record costs a CI batch, and which indexes
# it uses, with 20,000 heads and 60,000 former heads. It changes the copy. Server time, median of 15 after 3 that warm up.
import re, statistics, subprocess, sys

COPY = sys.argv[1]
INDEXES = {'pull_request_heads', 'pull_request_former_heads', 'pull_request_item_heads'}


def psql(sql):
    ran = subprocess.run(['psql', COPY, '-XqAt', '-v', 'ON_ERROR_STOP=1'], input='set client_min_messages = error;\n' + sql, text=True, capture_output=True)
    if ran.returncode:
        sys.exit(ran.stderr[:900])
    return ran.stdout


sha = lambda of: f"md5({of}) || '00000000'"
psql(f"""begin; set local session_replication_role = replica;
insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source, attribution_complete, event_at, read_via)
    select 'acme/' || (n % 4), 100000 + n, {sha("'h' || n")}, 'work', 'main', 'merged', 'x', 'none', true, now(), case when n % 20 = 0 then 'acme/widgets' end from generate_series(1, 20000) n;
insert into pull_request_former_heads (repo, number, head_sha) select 'acme/' || (n % 4), 100000 + n, {sha("'f' || n || '-' || k")} from generate_series(1, 20000) n, generate_series(1, 3) k;
insert into pull_request_items (repo, number) select 'acme/' || (n % 4), 100000 + n from generate_series(1, 20000) n;
insert into pull_request_item_heads (repo, number, head_sha, head_ref, read_via) select repo, number, head_sha, '', '' from pull_request_heads where number > 100000
    union all select repo, number, head_sha, '', '' from pull_request_former_heads where number > 100000;
commit; analyze pull_request_heads; analyze pull_request_former_heads; analyze pull_request_item_heads; analyze pull_request_items;""")

checks = lambda repo, of: ("insert into ci_check_runs (stub, check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery) "
                           f"select true, 9000000 + g, '{repo}', {sha(of)}, now(), now(), 1, 1, 'c' || g from generate_series(1, 500) g;")
WORK = [('500 checks of 50 commits of no pull request', checks('acme/1', "'none' || g % 50")),
        ('500 checks of 50 heads', checks('acme/1', "'h' || (g % 50) * 4 + 1")),
        ('500 checks of 50 former heads', checks('acme/1', "'f' || (g % 50) * 4 + 1 || '-2'"))]


def measured(label):
    held = {}
    for name, work in WORK:
        took = psql('set plan_cache_mode = force_generic_plan;\n' + f"""begin; select set_config('measure.began', clock_timestamp()::text, true); {work}
            select 'TOOK|' || extract(epoch from clock_timestamp() - current_setting('measure.began')::timestamptz) * 1000 || '|' || (select count(*) filter (where words_unread) from ci_check_runs where check_run_id > 9000000); rollback;\n""" * 18)
        rows = [line.split('|') for line in took.splitlines() if line.startswith('TOOK|')][3:]
        times = [float(row[1]) for row in rows]
        held[name] = {int(row[2]) for row in rows}
        print(f'LOOK {label:16} {name:46} median {statistics.median(times):7.1f} ms, highest {max(times):7.1f}, unread {held[name]}')
    return held


stamp = psql("select pg_get_functiondef('ci_check_runs_row_security_stamp()'::regprocedure)")
looks = re.findall(r'source_scalar_\d+ := (.*?)::text;', stamp, re.S)
if len(looks) != 1 or 'pull_request_former_heads' not in looks[0]:
    sys.exit(f'the stamp of a check holds {len(looks)} looks')
look = re.sub(r'\bt\.', '$1.', looks[0]).replace('$1.repo', '$1').replace('$1.head_sha', '$2')
plan = psql(f"set plan_cache_mode = force_generic_plan; prepare look (text, text) as select {look}; explain execute look ('acme/1', 'x');")
scans = re.findall(r'(\w+ Only Scan|Index Scan|Bitmap Index Scan|Seq Scan)[^\n]*? on (\w+)', plan)
for scan in scans:
    print('PLAN', *scan)
if any(kind == 'Seq Scan' for kind, _ in scans) or not scans:
    sys.exit(plan)
before = measured('with it')
psql(stamp.replace(looks[0], '(false)'))
measured('without it')
psql(stamp)
if before != measured('with it, again') or any(unread != {0} for unread in before.values()):
    sys.exit('a recorded commit counts as unread')

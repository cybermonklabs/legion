"""countstep.py <dsn> <port> <zzcount> <targets.json or own> <number of requests> <capture file> <reader>: the task counts that a generated database lacks, written by the server's own code, with every request answered as before.
It fails closed: before it writes, the requests are the number wanted, all different and each a 200, and a dry run of the same transaction has passed. After the commit, any error, timeout, signal or other answer takes the counts back,
from the capture of every count and stamp, which was in the file and in this output before anything was written. The step then ends as failed, whatever the way back gives."""
# <reader> is the second counter, zz-task-counts: it only reads, and where it does not agree the counts are taken back too.
import base64, datetime, gzip, hashlib, json, os, signal, subprocess, sys, urllib.parse as u, urllib.request as r
dsn, port, tool, source, wanted, file, reader = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], int(sys.argv[5]), sys.argv[6], sys.argv[7]
def fail(why): print('STEP FAIL:', why, flush=True); sys.exit(1)
def psql(*a):
    d = subprocess.run(['psql', dsn, '-XAtq', '-F', '|', '-v', 'ON_ERROR_STOP=1', *a], capture_output=True, text=True)
    if d.returncode: raise RuntimeError(f'psql ended {d.returncode}: {d.stderr.strip()[:300]}')
    return d.stdout.strip()
def count(act):
    d = subprocess.run([tool, *(["-break", os.environ["ZZ_BREAK"]] if act == "write" and os.environ.get("ZZ_BREAK") else []), "-capture", file, act], capture_output=True, text=True, env=dict(os.environ, ZZ_DSN=dsn)); print('\n'.join('STEP ' + l for l in (d.stdout + d.stderr).strip().splitlines()), flush=True)
    return d.returncode == 0
def read(path):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers={'Z-As': 'alice'}), timeout=float(os.environ.get('ZZ_DEADLINE', 120))) as a: b = a.read(); return a.status, hashlib.sha256(b).hexdigest()
    except Exception as e: return f'{type(e).__name__} {getattr(e, "code", "")}'.strip(), None
def own():
    new, old = (datetime.datetime.fromtimestamp(float(x), datetime.timezone.utc) for x in psql('-c', 'select extract(epoch from max(created_at)), extract(epoch from min(created_at)) from public.events').split('|')); project = psql('-c', 'select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1')
    cuts = [(new - (new - old) * f).strftime('%Y-%m-%dT%H:%M:%S.%fZ') for f in (0.001, 0.03, 0.4, 0.75)]
    asks = [f'/api/v1/issues?{k}&as_of={u.quote(c)}' for c in cuts for k in ('limit=50', 'limit=250', f'project={project}&limit=250', f'project={project}&open=true&limit=250', 'priority=none&limit=250', f'project={project}&status=in_progress')]
    return asks + [f'/api/v1/issues/{k}?as_of={u.quote(c)}' for c in cuts for k in psql('-c', f"select key from public.issues where created_at <= '{c}' order by md5(key) limit 12").splitlines()]
def agrees():
    d = subprocess.run([reader, '-dsn', dsn, '-stored'], capture_output=True, text=True); print('\n'.join('STEP ' + l for l in (d.stdout + d.stderr).strip().splitlines()), flush=True)
    return d.returncode == 0
def bad(held): return [(a[:100], v[0]) for a, v in held.items() if v[0] != 200 or not v[1]]
def stop(n, _): raise RuntimeError(f'signal {n}')
for n in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP): signal.signal(n, stop)
try:
    asks = own() if source == 'own' else [t['target'] for t in json.load(open(source))]
    if len(asks) != wanted or len(set(asks)) != wanted: fail(f'{len(asks)} requests, {len(set(asks))} of them different, not {wanted}')
    if os.path.exists(file): fail('a capture stands already: this step runs once on a database')
    if not count('capture'): fail('no capture; nothing was written')
    held = open(file, 'rb').read(); packed = base64.b64encode(gzip.compress(held, 9)).decode(); parts = [packed[i:i + 330] for i in range(0, len(packed), 330)]
    for i, part in enumerate(parts, 1): print(f'STEP CAPTURED {i}/{len(parts)} {part}', flush=True)
    print(f'STEP CAPTURED sha256 {hashlib.sha256(held).hexdigest()}, {len(held)} bytes, {held.count(10)} issues', flush=True)
    for _ in range(40): print('STEP CAPTURED ' + '-' * 600, flush=True) # pushes the lines above through the buffers of the pipes to the log
    if not count('dry'): fail('the dry run did not pass; nothing was written')
    was = {a: read(a) for a in asks}
    if bad(was): fail(f'{len(bad(was))} requests give no 200, so nothing was written: {bad(was)[:3]}')
except RuntimeError as e: fail(f'{e}; nothing was written')
why = ''
try:
    if not count('write'): why = 'the write did not commit'
    else:
        psql('-c', 'vacuum analyze public.issues', '-c', 'vacuum analyze public.issue_task_progress_rules'); now = {a: read(a) for a in asks}; unlike = [a[:110] for a in asks if was[a] != now[a]]
        if bad(now): why = f'{len(bad(now))} requests give no 200 after it: {bad(now)[:3]}'
        elif unlike: why = f'{len(unlike)} of {wanted} answers differ: {unlike[:3]}'
        elif not count('check'): why = 'the check after the commit failed'
        elif not agrees(): why = 'the second reader does not agree'
except BaseException as e: why = f'{type(e).__name__}: {e}'
if not why: print(f'STEP PASS: {wanted} of {wanted} answers the same bytes, each a 200 before and after', flush=True); sys.exit(0)
for n in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP): signal.signal(n, signal.SIG_IGN)
home = ''
try:
    left = psql('-c', 'begin; lock table public.issues, public.issue_task_progress_rules in share row exclusive mode; select count(*) filter (where tasks_done is not null or tasks_total is not null or tasks_version is not null) + (select count(*) from public.issue_task_progress_rules) from public.issues; commit') # the lock waits for a write that was cut off
    if left == '0': home = 'no count stands, so nothing had to be taken back'
    elif not count('undo'): home = 'THE WAY BACK FAILED: use this database for nothing more'
    else:
        psql('-c', 'vacuum analyze public.issues', '-c', 'vacuum analyze public.issue_task_progress_rules'); again = {a: read(a) for a in asks}; n = sum(was[a] == again[a] for a in asks); home = f'the counts are taken back; {n} of {wanted} answers are as before the step' + ('' if n == wanted else ': USE THIS DATABASE FOR NOTHING MORE')
except BaseException as e: home = f'THE WAY BACK FAILED: {type(e).__name__}: {e}: use this database for nothing more'
fail(f'{why} | {home}')

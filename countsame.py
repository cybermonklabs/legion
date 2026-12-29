"""countsame.py <dsn> <port of main> <counts.sql>: writes the stored task counts, and compares the lists of issues and single issues at four past times and at the present before and after."""
import datetime, hashlib, json, subprocess, sys, urllib.parse as u, urllib.request as r
dsn, port, path = sys.argv[1:4]; q = u.quote
def psql(*a):
    d = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1', *a], capture_output=True, text=True)
    if d.returncode: sys.exit(f'PROVES NOTHING: {d.stderr[:400]}')
    return d.stdout.strip()
def read(p):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{p}', headers={'Z-As': 'alice'}), timeout=300) as a: b = a.read(); return a.status, hashlib.sha256(b).hexdigest(), len(b)
    except r.HTTPError as e: return e.code, '', 0
STATE = "select (select max(updated_at) from public.issues), (select max(id) from public.events), (select count(*) from public.events)"
if psql('-c', 'select count(*) - count(tasks_version) from public.issues') == '0': print('COUNTS stand already'); sys.exit(0)
new, old = (datetime.datetime.fromtimestamp(float(x), datetime.timezone.utc) for x in psql('-c', 'select extract(epoch from max(created_at)), extract(epoch from min(created_at)) from public.events').split('\t')); P = psql('-c', 'select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1'); some = psql('-c', 'select key from public.issues order by md5(key) limit 12').splitlines()
cuts = ['&as_of=' + q((new - (new - old) * f).strftime('%Y-%m-%dT%H:%M:%S.%fZ')) for f in (0.001, 0.03, 0.4, 0.75)] + ['']
asks = [f'/api/v1/issues?{k}{c}' for c in cuts for k in ('limit=50', 'limit=250', f'project={P}&limit=250', f'project={P}&open=true&limit=250', 'priority=none&limit=250', f'project={P}&status=in_progress')] + [f'/api/v1/issues/{k}?' + c[1:] for c in cuts for k in some]
was, before = [read(a) for a in asks], psql('-c', STATE); print(psql('-f', path)); now = [read(a) for a in asks]; unlike = [a[:90] for a, x, y in zip(asks, was, now) if x != y]
print(f"COUNTS: {len(asks) - len(unlike)} of {len(asks)} answers the same bytes, {sum(x[0] == 200 for x in was)} of them 200; unlike {unlike[:4]}; newest event and issue {'as before' if psql('-c', STATE) == before else 'MOVED'}")
sys.exit(1 if unlike or psql('-c', STATE) != before or not any(x[0] == 200 for x in was) else 0)

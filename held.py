"""held.py <rows> <out dir> start|stop db=<database> table=<public table>: holds a table in the shared buffers (its rows, its outside part, all their indexes) while a lane runs.
start: reads the whole table in, then leaves a process that touches each of its pages again and again, so that the server puts out other pages first. It prints how many blocks the table has and how many of them are held.
stop: prints what the shared buffers hold now, for the table and for all the rest, and how many rounds the process made; then ends it. It fails if under 99 in 100 of the table's blocks are held."""
import os, re, signal, subprocess, sys, time, urllib.parse as u
out, what, a = sys.argv[2], sys.argv[3], dict(x.split('=', 1) for x in sys.argv[4:]); db, table = a['db'], a['table']; assert re.fullmatch(r'\w+', db) and re.fullmatch(r'\w+', table)
p = u.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = u.urlunsplit(p._replace(path='/' + db)); home = os.environ.get('HELD_DIR', '/work/tmp'); log = f'{home}/held-{db}.log'; pidfile = f'{home}/held-{db}.pid'
def psql(s, **k):
    r = subprocess.run(['psql', dsn, '-XAtq', '-F', ' ', '-v', 'ON_ERROR_STOP=1'], input=s, capture_output=True, text=True, **k)
    if r.returncode: sys.exit('PROVES NOTHING: ' + r.stderr.strip()[-300:])
    return r.stdout.strip()
PARTS = f"""with t as (select oid, reltoastrelid as o from pg_class where oid = 'public.{table}'::regclass),
parts as (select oid, 'rows' as part from t union all select o, 'outside' from t where o <> 0 union all select indexrelid, case when indrelid = t.oid then 'indexes' else 'index of outside' end from pg_index, t where indrelid in (t.oid, t.o))"""
HELD = PARTS + """, h as (select relfilenode, count(*) as n from pg_buffercache where reldatabase = (select oid from pg_database where datname = current_database()) and relforknumber = 0 group by 1)
select p.part, sum(pg_relation_size(p.oid) / 8192)::bigint, coalesce(sum(h.n), 0)::bigint from parts p left join h on h.relfilenode = pg_relation_filenode(p.oid) group by 1 order by 1;"""
def held():
    all_, in_ = 0, 0
    for l in psql(HELD).splitlines():
        *name, n, h = l.split(' '); all_ += int(n); in_ += int(h); print(f"HELD {table} {' '.join(name)}: {h} of {n} blocks")
    print(f'HELD {table} whole: {in_} of {all_} blocks, {100 * in_ / all_:.2f} %, {all_ * 8 / 1048576:.1f} GiB'); rest = psql("select count(*) filter (where relfilenode is not null), count(*) from pg_buffercache").split(' ')
    print(f'HELD the rest: {int(rest[0]) - in_} blocks in use, {int(rest[1]) - all_} blocks = {(int(rest[1]) - all_) / 128:.0f} MB are left for it of {rest[1]}'); return in_ / all_
touch = PARTS + ' select coalesce(sum(pg_prewarm(p.oid::regclass)), 0) from parts p;'
if what == 'start':
    psql('create extension if not exists pg_prewarm; create extension if not exists pg_buffercache;'); print('READ IN', psql(touch), 'blocks')
    loop = 'import subprocess,sys,time\nn=0\nwhile True:\n    t=time.time(); r=subprocess.run(["psql",sys.argv[1],"-XAtq","-v","ON_ERROR_STOP=1","-c",sys.argv[2]],capture_output=True,text=True)\n    if r.returncode: print("ENDS",r.stderr.strip()[-200:],flush=True); break\n    n+=1; print(n,round(time.time()-t,2),r.stdout.strip(),flush=True); time.sleep(1)\n'
    k = subprocess.Popen([sys.executable, '-I', '-c', loop, dsn, touch], stdin=subprocess.DEVNULL, stdout=open(log, 'w'), stderr=subprocess.STDOUT, start_new_session=True, cwd='/'); open(pidfile, 'w').write(str(k.pid)); time.sleep(float(a.get('wait', 8)))
    if k.poll() is not None: sys.exit('PROVES NOTHING: the process that holds the table has ended: ' + open(log).read()[-200:])
    if held() < .99: os.killpg(k.pid, signal.SIGTERM); sys.exit('PROVES NOTHING: the table is not held')
else:
    pid = int(open(pidfile).read()); alive = os.path.exists(f'/proc/{pid}'); share = held(); L = [l.split() for l in open(log) if l[0].isdigit()]; print(f'ROUNDS {len(L)}, a round takes at the median {sorted(float(l[1]) for l in L)[len(L) // 2]} s, the longest {max(float(l[1]) for l in L)} s; the process still ran: {alive}')
    if alive: os.killpg(pid, signal.SIGTERM)
    os.remove(pidfile)
    if not alive or share < .99: sys.exit('PROVES NOTHING: the table was not held to the end')

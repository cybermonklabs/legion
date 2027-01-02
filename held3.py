"""held3.py <rows> <out dir> start|stop db=<database> table=<public table, partitioned or not> [hands=4] [outside=no]: holds a table in the shared buffers (its rows, its outside part, all their indexes; with outside=no the rows and their indexes alone) while a lane runs.
start: reads the whole table in, then leaves as many processes as it has hands. Each touches all of its pages again and again with no pause, so that the server puts out other pages first. One more process counts every 15 s how much is held. It prints how many blocks the table has and how many of them are held.
stop: prints what the shared buffers hold now, for the table and for all the rest, and how many rounds the process made; then ends it. It fails if at any count under 99 in 100 of the table's blocks were held."""
import os, re, signal, subprocess, sys, time, urllib.parse as u
out, what, a = sys.argv[2], sys.argv[3], dict(x.split('=', 1) for x in sys.argv[4:]); db, table = a['db'], a['table']; assert re.fullmatch(r'\w+', db) and re.fullmatch(r'\w+', table)
p = u.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = u.urlunsplit(p._replace(path='/' + db)); home = os.environ.get('HELD_DIR', '/work/tmp'); log = f'{home}/held-{db}.log'; pidfile = f'{home}/held-{db}.pid'
def psql(s, **k):
    r = subprocess.run(['psql', dsn, '-XAtq', '-F', ' ', '-v', 'ON_ERROR_STOP=1'], input=s, capture_output=True, text=True, **k)
    if r.returncode: sys.exit('PROVES NOTHING: ' + r.stderr.strip()[-300:])
    return r.stdout.strip()
PARTS = f"""with t as (select c.oid, {'0::oid' if a.get('outside') == 'no' else 'c.reltoastrelid'} as o from pg_class c where c.oid in (select relid from pg_partition_tree('public.{table}'::regclass) where isleaf union select oid from pg_class where oid = 'public.{table}'::regclass and relkind = 'r')),
parts as (select oid, 'rows' as part from t union all select o, 'outside' from t where o <> 0 union all select indexrelid, case when indrelid = t.oid then 'indexes' else 'index of outside' end from pg_index, t where indrelid = t.oid or (indrelid = t.o and t.o <> 0))"""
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
    hand = 'import subprocess,sys,time\np=subprocess.Popen(["psql",sys.argv[1],"-XAtq","-v","ON_ERROR_STOP=1"],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.DEVNULL,text=True)\nn=0\nwhile True:\n    t=time.time(); p.stdin.write(sys.argv[2].replace("\\n"," ")+"\\n"); p.stdin.flush(); r=p.stdout.readline()\n    if not r: print("ENDS",flush=True); break\n    n+=1; print("ROUND",n,round(time.time()-t,3),r.strip(),flush=True)\n'
    count = 'import subprocess,sys,time\nwhile True:\n    r=subprocess.run(["psql",sys.argv[1],"-XAtq","-F"," ","-v","ON_ERROR_STOP=1","-c",sys.argv[2]],capture_output=True,text=True)\n    if r.returncode: print("ENDS",flush=True); break\n    L=[l.split(" ") for l in r.stdout.strip().splitlines()]; print("SHARE",time.strftime("%H:%M:%S",time.gmtime()),sum(int(l[-1]) for l in L),sum(int(l[-2]) for l in L),flush=True); time.sleep(15)\n'
    open(log, 'w').close(); f = open(log, 'a'); K = [subprocess.Popen([sys.executable, '-I', '-c', code, dsn, sql], stdin=subprocess.DEVNULL, stdout=f, stderr=subprocess.DEVNULL, start_new_session=True, cwd='/') for code, sql in [(hand, touch)] * int(a.get('hands', 4)) + [(count, HELD)]]; open(pidfile, 'w').write(' '.join(str(k.pid) for k in K)); time.sleep(float(a.get('wait', 8)))
    if any(k.poll() is not None for k in K): sys.exit('PROVES NOTHING: a process that holds the table has ended: ' + open(log).read()[-200:])
    if held() < .99: [os.killpg(k.pid, signal.SIGTERM) for k in K]; sys.exit('PROVES NOTHING: the table is not held')
else:
    pids = [int(x) for x in open(pidfile).read().split()]; alive = [x for x in pids if os.path.exists(f'/proc/{x}') and open(f'/proc/{x}/stat').read().rsplit(')', 1)[1].split()[0] != 'Z']; share = held(); L = [l.split() for l in open(log)]; R = sorted(float(l[2]) for l in L if l[0] == 'ROUND'); H = [(l[1], int(l[2]) / int(l[3])) for l in L if l[0] == 'SHARE']; least = min(H, key=lambda x: x[1])
    print(f'ROUNDS {len(R)}, a round takes at the median {R[len(R) // 2]} s, the longest {R[-1]} s; processes that still ran: {len(alive)} of {len(pids)}'); print(f'HELD at {len(H)} counts from {H[0][0]} to {H[-1][0]}: the least {100 * least[1]:.2f} % at {least[0]}; under 99 % in {sum(h < .99 for _, h in H)}')
    for x in alive: os.killpg(x, signal.SIGTERM)
    os.remove(pidfile)
    if len(alive) < len(pids) or min(share, least[1]) < .99: sys.exit('PROVES NOTHING: the table was not held all the time')

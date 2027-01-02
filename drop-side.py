"""drop-side.py <not read> <out dir> side=<name> is=<commit>: gives back the room of one side's database, where its program is the one named. Refuses the sides that others are made from."""
import os, subprocess, sys
opt = dict(a.split('=', 1) for a in sys.argv[3:]); n = opt['side']; state = f'/work/tmp/state/own-{n}'; dsn = os.environ['DISPATCH_TEST_DATABASE_URL']
def q(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-c', text], capture_output=True, text=True)
    if g.returncode: print('REFUSED:', g.stderr[:300]); sys.exit(2)
    return g.stdout.strip()
if n in ('ends', 'today', 'pairs') or not n.isalpha(): print('REFUSED: this side stays'); sys.exit(2)
held = open(state).read().strip() if os.path.exists(state) else ''
if not held.startswith(opt['is']): print('REFUSED: the side is', held or 'unknown'); sys.exit(2)
print('BEFORE:', q(f"select pg_size_pretty(pg_database_size('z_own_{n}')) || ', sessions ' || (select count(*) from pg_stat_activity where datname = 'z_own_{n}')"), '|', held, flush=True)
q(f'drop database "z_own_{n}"'); os.remove(state); q('checkpoint'); print('GIVEN BACK. Databases that stand:', q("select string_agg(datname || ' ' || pg_size_pretty(pg_database_size(oid)), ', ' order by datname) from pg_database where datname like 'z%'"), flush=True)

"""jitoff.py <list> <folder>: turns JIT off on every database of this server, as Dispatch turns it off on each of its connections (store.go), and reads it back in a new session of each."""
import os, subprocess, sys, urllib.parse as U
p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL'])
def psql(db, text):
    g = subprocess.run(['psql', U.urlunsplit(p._replace(path='/' + db)), '-XAtq', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
    if g.returncode: print('REFUSED', g.stderr[:300], flush=True); sys.exit(2)
    return g.stdout.strip()
names = psql('postgres', "select datname from pg_database where datallowconn and datname <> 'template0' order by 1").split('\n'); told = {}
for n in names: psql('postgres', f'alter database "{n}" set jit = off;')
for n in names: told[n] = psql(n, 'show jit')
print('JIT IN A NEW SESSION:', ', '.join(f'{n} {v}' for n, v in told.items()), flush=True); sys.exit(0 if set(told.values()) == {'off'} else 2)

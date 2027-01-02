"""carry({branch: ({path: bytes}, message)}): commits each change on its own branch of the six, merges
each branch into the next, writes up.out, and puts the top on the loop's scratch head."""
import os, sys, subprocess
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
FORCE = ("references",)
ORDER = ('places', 'checks', 'references', 'excerpts', 'names', 'stored')
def heads(): return dict(l.split() for l in open(S + '/up.out').read().split('\n') if len(l.split()) == 2)
def carry(changes, job=None, loop=True, resolve={}):
    up = heads(); below = None
    for name in ORDER:
        if below and below != up_old or name in FORCE:
            at = merge(up[name], below, f'Merge the branch below into the {name} (INFRA-8402)', {p: f(up[name]) for p, f in resolve.get(name, {}).items()})
        else: at = up[name]
        up_old = up[name]
        if name in changes:
            files, msg = changes[name]
            files = files(at) if callable(files) else files
            for q, v in files.items():
                if q.endswith('.go') and v:
                    d = subprocess.run(['gofmt', '-d'], input=v, capture_output=True)
                    if d.stdout or d.stderr: sys.exit(q + '\n' + d.stdout.decode()[:1500] + d.stderr.decode())
            at = commit(at, files, msg)
        up[name], below = at, at
        print(name, at, flush=True)
    open(S + '/up.out', 'w').write(''.join(f'{n} {up[n]}\n' for n in ORDER))
    if not loop: return up
    L = open(S + '/lp.head').read().strip()
    j = show(L, '.job.sh')
    if job: j = job(j)
    t = tree(up['stored'], {'.job.sh': j})
    N = git('commit-tree', t, '-p', L, '-p', up['stored'], data=('scratch: the top of the six' + TR).encode()).decode().strip()
    open(S + '/lp.head', 'w').write(N); print('loop', N)
    git('push', '-q', 'origin', f'{N}:refs/heads/legion/INFRA-8402.small-texts-loop')

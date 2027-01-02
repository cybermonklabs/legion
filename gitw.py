import os, subprocess, sys, tempfile
G = '/legion/repos/github.com/cybermonklabs/legion/.git'
S = os.environ['TMPDIR'] + '/st'
TR = '\n\nOmp-Session: 01a2d44c-c47c-716b-9a4a-0a04f8fb520c\nLegion-Role: implementer\n'
D = 'packages/envoy/internal/dispatch/'
def git(*a, data=None, index=None, ok=(0,)):
    e = dict(os.environ, GIT_DIR=G)
    if index: e['GIT_INDEX_FILE'] = index
    r = subprocess.run(['git', *a], input=data, capture_output=True, env=e)
    if r.returncode not in ok: sys.exit(f"git {' '.join(a)[:200]}: {r.returncode} {r.stderr.decode()[:600]}")
    return r.stdout
def show(c, p): return git('show', f'{c}:{p}')
def tree(base, files):
    ix = tempfile.mktemp(dir=S); git('read-tree', base, index=ix)
    for p, b in files.items():
        if b is None: git('update-index', '--force-remove', p, index=ix); continue
        h = git('hash-object', '-w', '--stdin', data=b).decode().strip()
        m = git('ls-files', '-s', p, index=ix).decode()[:6] or '100644'
        git('update-index', '--add', '--cacheinfo', f'{m},{h},{p}', index=ix)
    t = git('write-tree', index=ix).decode().strip(); os.remove(ix); return t
def commit(parent, files, msg):
    return git('commit-tree', tree(parent, files), '-p', parent, data=(msg + TR).encode()).decode().strip()
def merge(ours, theirs, msg, resolve={}):
    out = git('merge-tree', '--write-tree', '--name-only', '--no-messages', ours, theirs, ok=(0, 1)).decode().split('\n')
    left = [p for p in out[1:] if p and p not in resolve]
    if left: sys.exit(f'unresolved {ours[:9]} + {theirs[:9]}: {left}')
    return git('commit-tree', tree(out[0], resolve), '-p', ours, '-p', theirs, data=(msg + TR).encode()).decode().strip()
def patched(branch, p, old, new):
    fs = []
    for b in (show(branch, p), show(old, p), show(new, p)):
        f = tempfile.NamedTemporaryFile(dir=S, delete=False); f.write(b); f.close(); fs.append(f.name)
    r = subprocess.run(['git', 'merge-file', '-p', *fs], capture_output=True)
    for f in fs: os.remove(f)
    if r.returncode: sys.exit(f'patch of {p} on {branch[:9]}: {r.returncode}\n' + r.stdout.decode()[:3000])
    return r.stdout
def sub(b, pairs):
    s = b.decode()
    for a, c in pairs:
        if s.count(a) != 1: sys.exit(f'{s.count(a)} times: {a[:90]}')
        s = s.replace(a, c)
    return s.encode()

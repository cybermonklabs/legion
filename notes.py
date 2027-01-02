"""notes.py: pushes the scripts and texts of this directory to the notes branch, as a commit without files of the repository"""
import glob, os, re, sys
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
B = 'legion/INFRA-8402.small-texts-notes'
names = sorted({os.path.basename(p) for g in ('*.py', '*.sh', 'body*.md', '*.head', 'NOTES.md', 'm.bazel', 'up.out', 'q5.run') for p in glob.glob(S + '/' + g)})
names = [n for n in names if os.path.getsize(f'{S}/{n}') < 60000]
bad = [n for n in names if n != 'notes.py' and re.search(rb'(ghs_|ghp_|sk-ant|AKIA|BEGIN [A-Z ]*PRIVATE|password\s*=\s*\S{8})', open(f'{S}/{n}', 'rb').read())]
if bad: sys.exit(f'looks like a secret: {bad}')
lines = [f"100644 blob {git('hash-object', '-w', f'{S}/{n}').decode().strip()}\t{n}" for n in names]
t = git('mktree', data=('\n'.join(lines) + '\n').encode()).decode().strip()
old = git('ls-remote', 'origin', f'refs/heads/{B}').decode().split('\t')[0]
p = ['-p', old] if old else []
c = git('commit-tree', t, *p, data=('notes: scripts and texts of the task small-texts (INFRA-8402)' + TR).encode()).decode().strip()
git('push', '-q', 'origin', f'{c}:refs/heads/{B}')
print(len(names), c)

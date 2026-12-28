import hashlib
import os
from pathlib import Path
import subprocess
import tempfile

here = Path(__file__).parent
source = Path(os.environ['RESTORE_SAVE_PATCH'])
repo = os.environ['RESTORE_SOURCE_CHECKOUT']
old = 'dae505a1218702b4e153f163478571faed8384a1'
expected = 'c8422c3b88e34a191fcdaea7192546fd589ac342'
base = '1b3145e235ee8d07f8bed820fe5630eb332b2ddd'
assert hashlib.sha256(source.read_bytes()).hexdigest() == '0dc7c93b9440cc4e63a43d8449686f713da10b4af7c97bd790f312b6ec5b5777'
root = Path(tempfile.mkdtemp(prefix='restore-edits-save-compare-', dir=here))
print(root, flush=True)


def git(index, *args, check=True):
    env = dict(os.environ, GIT_INDEX_FILE=str(root / index))
    return subprocess.run(['git', '-C', repo, *args], env=env, capture_output=True, check=check)


git('control', 'read-tree', old)
unchanged = git('control', 'write-tree').stdout.decode().strip()
assert unchanged != expected, unchanged
git('old', 'read-tree', old)
git('old', 'apply', '--cached', '--whitespace=nowarn', str(source))
restored = git('old', 'write-tree').stdout.decode().strip()
assert restored == expected, restored
print('Known control', unchanged, 'restored', restored, flush=True)

git('current', 'read-tree', base)
result = git('current', 'apply', '--cached', '--3way', '--whitespace=nowarn', str(source), check=False)
(root / 'apply.log').write_bytes(result.stdout + result.stderr)
changes = git('current', 'diff', '--cached', '--name-status', base).stdout.decode().splitlines()
conflicts = git('current', 'diff', '--cached', '--name-only', '--diff-filter=U', base).stdout.decode().splitlines()
(root / 'paths.txt').write_text('\n'.join(changes) + '\n')
print(f'Comparison against {base}: git apply exit {result.returncode}, {len(changes)} listed paths, {len(conflicts)} unmerged')
if result.returncode == 0:
    assert changes and not conflicts
    print('tree', git('current', 'write-tree').stdout.decode().strip())
else:
    print('\n'.join(conflicts))
    if not conflicts:
        print('No unmerged paths. Read apply.log for the earlier failure.', flush=True)

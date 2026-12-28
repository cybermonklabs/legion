import os
import subprocess
import sys

main, before, after, *holders = sys.argv[1:]

def git(*args, **kwargs):
    return subprocess.run(['git', *args], capture_output=True, **kwargs)

def integrated(tip):
    result = git('merge-tree', '--write-tree', main, tip, check=True)
    tree = result.stdout.decode().splitlines()[0]
    ident = {f'GIT_{role}_{key}': value for role in ('AUTHOR', 'COMMITTER')
             for key, value in (('NAME', 'Fixture merge probe'), ('EMAIL', 'fixture-probe@example.invalid'))}
    return git('commit-tree', tree, '-p', main, '-p', tip, '-m', 'Local fixture merge probe',
               env={**os.environ, **ident}, check=True).stdout.decode().strip()

def conflict_set(tip, holder):
    result = git('merge-tree', '--write-tree', '--name-only', '-z', tip, holder)
    if result.returncode not in (0, 1):
        raise RuntimeError(result.stderr.decode())
    fields = result.stdout.decode().split('\0')
    conflicts = set()
    for path in fields[1:]:
        if not path:
            break
        conflicts.add(path)
    assert bool(conflicts) == bool(result.returncode), (holder, result.returncode, conflicts)
    return conflicts

assert holders
old, new = integrated(before), integrated(after)
for holder in holders:
    prior, current = conflict_set(old, holder), conflict_set(new, holder)
    added = current - prior
    print(f'{holder}: {len(prior)} before, {len(current)} after; new conflict paths: {sorted(added)}', flush=True)
    if added and not (prior and os.environ.get('ALLOW_PREEXISTING_CONFLICTS') == '1'):
        sys.exit(1)

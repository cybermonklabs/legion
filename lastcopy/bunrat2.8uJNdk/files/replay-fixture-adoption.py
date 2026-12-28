import os
import subprocess
import sys
from pathlib import Path
from unittest.mock import patch

from bazel_patterns import RuleGraph
from casecap import bun_timeouts as checker

base, tree, rulefile, scratch = sys.argv[1:]
actual = subprocess.check_output
paths = actual(['git', 'diff', '--name-only', '--no-renames', '-z', base, tree, '--'], text=True)
changed = set(paths.strip('\0').split('\0'))
tracked = checker.tracked_files(tree)
for path in changed & tracked:
    if Path(path).is_file():
        assert actual(['git', 'show', f'{tree}:{path}']) == Path(path).read_bytes(), path
    else:
        assert not checker.SOURCE.search(path) and not path.endswith(('BUILD.bazel', '.json', '.toml', '.tsv')), path
assert 'packages/pi-legion/scripts/skill-scenarios/rig-rpc.test.ts' not in changed
print('Integrated changed paths:', sorted(changed), flush=True)
graph = RuleGraph.load(rulefile)
assert graph.rules
compiler = Path(os.environ['BUN_TIMEOUT_TYPESCRIPT'])

def command(args, **kwargs):
    return paths if args[:2] == ['git', 'diff'] else actual(args, **kwargs)

original_tracked = checker.tracked_files
with (patch.object(subprocess, 'check_output', command),
      patch.object(checker, 'tracked_files', lambda rev=None: original_tracked(rev) if rev else tracked.copy()),
      patch.object(checker, 'timeout_compiler', return_value=compiler)):
    checker.check(graph, Path(scratch), base)

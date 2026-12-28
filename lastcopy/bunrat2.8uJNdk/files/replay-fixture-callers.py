import os
import subprocess
import sys
import time
from pathlib import Path
from unittest.mock import patch

from bazel_patterns import RuleGraph
from casecap import bun_timeouts as checker

base, rulefile, scratch, *only = sys.argv[1:]

graph = RuleGraph.load(rulefile)
assert graph.rules
tracked = checker.tracked_files(base)
compiler = Path(os.environ['BUN_TIMEOUT_TYPESCRIPT'])
actual = subprocess.check_output
callers = (
    'packages/pi-legion/extensions/legion.test.ts',
    'packages/pi-legion/scripts/skill-scenarios/label-features.test.ts',
    'packages/pi-legion/scripts/skill-scenarios/rig-rpc.test.ts',
    'scripts/e2e/lib/own-group.ts',
)
if only:
    callers = tuple(path for path in callers if Path(path).name in only)
    assert len(callers) == len(only), only
assert set(callers) <= tracked
failed = []
for caller in callers:
    assert actual(['git', 'show', f'{base}:{caller}']).decode() == Path(caller).read_text(), caller
    def command(args, **kwargs):
        return caller + '\0' if args[:2] == ['git', 'diff'] else actual(args, **kwargs)
    start = time.monotonic()
    with (patch.object(subprocess, 'check_output', command),
          patch.object(checker, 'tracked_files', lambda rev=None: tracked.copy()),
          patch.object(checker, 'timeout_compiler', return_value=compiler)):
        try:
            checker.check(graph, Path(scratch), base)
        except SystemExit as error:
            failed.append((caller, error.code))
        print(f'{caller}: {time.monotonic()-start:.3f}s; exit {failed[-1][1] if failed and failed[-1][0] == caller else 0}', flush=True)
if failed:
    sys.exit(f'Failed real caller replays: {failed}')

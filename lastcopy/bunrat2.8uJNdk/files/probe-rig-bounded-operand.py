import os
import subprocess
from pathlib import Path
from casecap import bun_timeouts as checker

path = 'packages/pi-legion/scripts/skill-scenarios/rig-rpc.test.ts'
wrapper = 'scripts/e2e/lib/row-waits.ts'
before = subprocess.check_output(['git', 'show', f'HEAD:{path}'], text=True)
after = Path(path).read_text()
shared = Path(wrapper).read_text()
compiler = Path(os.environ['BUN_TIMEOUT_TYPESCRIPT'])
old, new = {path: before, wrapper: shared}, {path: after, wrapper: shared}
inputs, before_ids, after_ids = checker.syntax_inputs(set(old), old, new, set(old))
ids = {'base': before_ids, 'head': after_ids}
trees = {'base': checker.Tree(set(old), lambda keys: {key: old[key] for key in keys}, {}),
         'head': checker.Tree(set(new), lambda keys: {key: new[key] for key in keys}, {})}
parsed = checker.parse_sources(inputs, compiler)
given = checker.wrap_imports(parsed, inputs, ids, trees, compiler)
scanned = checker.reduce_imports(parsed, inputs, ids, trees, compiler, {}, given, {})
for rev, expected in (('base', None), ('head', 60000)):
    calls = [call for call in scanned[ids[rev][path]]['calls'] if call['kind'] == 'default']
    assert len(calls) == 1 and calls[0]['resolved'] == expected, (rev, calls)
    print(f'{rev}: {path}:{calls[0]["line"]} ({calls[0]["raw"]}) -> {calls[0]["resolved"]}', flush=True)

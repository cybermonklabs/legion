from pathlib import Path
import json
import re
import subprocess

from bazel_patterns import RuleGraph
import size_ratchet as s

root = Path('/work/.tmp/tester-13417.6eBC1NYI/src')
legion = '/work/src/legion-wt/cap-stack-13417-sparse-X6LKC1GY'
base = '39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc'
label = '//bazel/go:case_cap_reexec_test'
build = 'bazel/go/BUILD.bazel'


def blob(path):
    return subprocess.check_output(['git', '-C', legion, 'show', f'{base}:{path}'])


def read_size(contents):
    sizes = re.findall(r'name\s*=\s*"case_cap_reexec_test",\s*size\s*=\s*"([a-z]+)"', contents)
    if len(sizes) != 1:
        raise ValueError(f'UNKNOWN: wanted 1 declaration of {label}, found {len(sizes)}')
    return sizes[0]


def rule(size):
    return json.dumps({'type': 'RULE', 'rule': {'name': label, 'ruleClass': 'sh_test', 'attribute': [
        {'name': 'size', 'stringValue': size}, {'name': 'shard_count', 'intValue': 1},
    ]}})


before = s.read_exceptions(blob(s.EXCEPTIONS), f'{base}:{s.EXCEPTIONS}')
head = s.read_exceptions((root / s.EXCEPTIONS).read_bytes(), 'exact head size ledger')
assert before and head, 'UNKNOWN: size list enumerated nothing'
assert before == head and label not in head
caps = s.timeout_caps(s.limits(root / s.RC), s.workflow_timeout_pins(root / s.CI_WORKFLOW))
base_size = read_size(blob(build).decode())
head_size = read_size((root / build).read_text())
base_graph = RuleGraph([rule(base_size)])
earlier = s.earlier_state(base_graph, before, caps)
assert list(earlier.budgets) == [label], 'UNKNOWN: no unique base budget'
print(f'{len(before)} base and {len(head)} head exception rows; one runnable JSON graph fixture for {label}; committed size base={base_size} head={head_size}')

for scenario, size, append, expected in (
    ('new-medium-budget', 'medium', '', 'unlisted test budget (medium, moderate, -)'),
    ('attempt-to-excuse-medium', 'medium', f'{label}\tmedium\tmoderate\t-\n', 'exception added after the change base'),
    ('committed-small-control', head_size, '', None),
):
    graph = RuleGraph([rule(size)])
    problems, warnings = [], []
    budgets = s.graph_budgets(graph, problems)
    if list(budgets) != [label]:
        raise ValueError('UNKNOWN: graph did not enumerate the selected target')
    rows = head if not append else {**head, **s.read_exceptions(append.encode(), scenario)}
    s.ledger(graph, budgets, rows, earlier, problems, warnings)
    s.compare(rows, budgets, before, caps, problems, earlier.budgets)
    print(f'{scenario}: expected {expected or "no findings"}; actual {len(problems)} findings (target count {len(budgets)})')
    for problem in problems:
        print(problem)
    assert not problems if expected is None else len(problems) == 1 and label in problems[0] and expected in problems[0], problems

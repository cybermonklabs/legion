import json
from pathlib import Path
import subprocess
import sys

sys.path.insert(0, str(Path.cwd() / 'bazel'))
from bazel_patterns import RuleGraph, path_of

path = sys.argv[1]
tracked = subprocess.check_output(['git', 'ls-files', '--error-unmatch', '--', path], text=True).splitlines()
assert tracked == [path], tracked
graph = RuleGraph.load(saved=sys.argv[2] if len(sys.argv) == 3 else None)
tests = set(graph.tests())
control = '//packages/envoy-client:bun_test_dispatch_config_shapes'
assert control in tests and any(
    path_of(label) == 'packages/envoy-client/src/__tests__/dispatch-config-shapes.test.ts'
    for label in graph.values(control, 'srcs') + graph.values(control, 'data')
), 'holder census did not see the independent config-shapes owner'
timed = {service for test in tests if graph.rules[test].kind == 'timed_service_test'
         for service in graph.values(test, 'service')}
wrappers = {test for test in tests | timed if test in graph.rules
            and graph.rules[test].kind in ('service_test', 'service_test_binary')}
runners = {name for test in wrappers for name in graph.values(test, 'test')}
shell_runners = {name for name in runners if name in graph.rules and graph.rules[name].kind == 'sh_binary'}
go_binaries = {name for name, rule in graph.rules.items() if rule.kind == 'go_test_binary'
               and graph.listed(name, 'tags', r'\bci-inner\b')}
claims = []
for name, rule in graph.rules.items():
    for attribute in ('srcs', 'data'):
        if any(path_of(label) == path for label in graph.values(name, attribute)):
            counted = name in tests | shell_runners | go_binaries and (
                attribute == 'srcs' or rule.kind in ('sh_test', 'sh_binary')
            )
            claims.append({'label': name, 'kind': rule.kind, 'attribute': attribute, 'counts_for_inventory': counted})
print(json.dumps({'path': path, 'tracked': True, 'test_rules': len(tests), 'direct_claims': sorted(claims, key=lambda x: (x['label'], x['attribute']))}))

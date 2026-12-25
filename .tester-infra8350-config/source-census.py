#!/usr/bin/env python3
import argparse
import ast
import hashlib
import json
from pathlib import Path
import sys

HERE = Path(__file__).resolve().parent
DEFAULT_ORIGINAL = Path('/legion/scratch/tmp/tester-config-dAKi/github-failure-diagnosis/source/.tester-infra8350-config')
DEFAULT_PRIOR = Path('/legion/scratch/tmp/tester-config-dAKi/route-run2-evidence/out/proof')


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def canonical(node):
    return ast.dump(node, include_attributes=False)


def functions(path):
    return {node.name: node for node in ast.parse(path.read_text()).body if isinstance(node, ast.FunctionDef)}


def native_build_call(function):
    return next(node for node in ast.walk(function) if isinstance(node, ast.Call) and isinstance(node.func, ast.Name)
                and node.func.id == 'bazel' and node.args and isinstance(node.args[0], ast.BinOp)
                and isinstance(node.args[0].right, ast.Constant) and node.args[0].right.value == '-native-build')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--original', type=Path, default=DEFAULT_ORIGINAL)
    parser.add_argument('--prior-evidence', type=Path, default=DEFAULT_PRIOR)
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    original = functions(args.original / 'proof.py')
    revised = functions(HERE / 'proof.py')
    changed = ['run', 'store', 'setup', 'baseline', 'apply_case', 'main', 'sample']
    unchanged = {name: canonical(node) == canonical(revised[name]) for name, node in original.items() if name not in changed}
    old_prepare = original['apply_case'].body
    new_prepare = revised['apply_case'].body
    boundary = next(index for index, node in enumerate(old_prepare) if isinstance(node, ast.If) and isinstance(node.test, ast.UnaryOp)
                    and isinstance(node.test.operand, ast.Name) and node.test.operand.id == 'build')
    prefix_equal = [canonical(node) for node in old_prepare[:boundary]] == [canonical(node) for node in new_prepare[:boundary]]
    scenario_loop_equal = [canonical(node) for node in original['main'].body[:3]] == [canonical(node) for node in revised['prepare'].body[:3]]
    old_build = native_build_call(original['apply_case'])
    target_expression = None
    for node in ast.walk(revised['apply_case']):
        if isinstance(node, ast.Dict):
            for key, value in zip(node.keys, node.values):
                if isinstance(key, ast.Constant) and key.value == 'argv':
                    target_expression = value
    targets_equal = canonical(old_build.args[1]) == canonical(target_expression)
    prior = json.loads((args.prior_evidence / 'results.json').read_text())
    census = []
    for label, item in prior['fixtures'].items():
        patterns = ['//' + directory + ':all' for directory in item['affected_dirs']]
        census.append({'fixture': label, 'fault': item['fault'], 'observed_carry_sha': prior['carry_sha'],
                       'observed_fault_sha': prior['fault_sha'], 'observed_input_commit_and_tree': item['input'],
                       'observed_input_tree': item['input_tree'], 'observed_output_tree': item['output_tree'],
                       'build_argv': ['bazel', 'build', '--keep_going', *patterns], 'package_pattern_count': len(patterns),
                       'build_outcome': 'unknown', 'observed_build_exit': item.get('build_exit'),
                       'expected_label_rows': item.get('expected_label_rows'), 'missing_label_rows': len(item.get('missing', [])),
                       'native_diff': item.get('native_diff'), 'second_standalone_diff': item.get('second_standalone_diff')})
    maps = {}
    for name in ('extraction-manifest.json', 'cipherwire-manifest.json'):
        old = args.prior_evidence / 'harness' / name
        maps[name] = {'original_sha256': digest(old), 'repaired_sha256': digest(HERE / name), 'byte_equal': old.read_bytes() == (HERE / name).read_bytes()}
    report = {'original_directory': str(args.original), 'repaired_directory': str(HERE),
              'original_files_sha256': {name: digest(args.original / name) for name in ('run.sh', 'proof.py', 'bazel-wrapper.py')},
              'repaired_files_sha256': {name: digest(HERE / name) for name in ('run.sh', 'proof.py', 'bazel-wrapper.py', 'capture.py', 'tester-infra8350-config.yaml')},
              'unchanged_function_asts': unchanged, 'apply_case_prebuild_prefix_ast_equal': prefix_equal,
              'native_build_argv_expression_ast_equal': targets_equal, 'maps': maps, 'fixture_count': len(census), 'fixtures': census,
              'fixture_scenario_loop_ast_equal': scenario_loop_equal,
              'fault_classification': {'run_id': 51816931003, 'attempt': 1, 'job_id': 160194695216,
                                       'class': 'lost hosted runner', 'outer_exit': 143, 'bazel_exit': None,
                                       'all_six_build_outcomes': 'unknown', 'underlying_runner_loss_cause': 'unknown'},
              'reuse_policy': 'Rebuild full fixture preparation and controls at explicit R; no earlier observation is relabeled or reused as an R result.'}
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(report, indent=2) + '\n')
    passed = all(unchanged.values()) and prefix_equal and scenario_loop_equal and targets_equal and all(item['byte_equal'] for item in maps.values()) and len(census) == 6
    print(json.dumps({'source_census': str(args.output), 'fixture_count': len(census), 'package_patterns': sum(item['package_pattern_count'] for item in census),
                      'unchanged_functions': len(unchanged), 'source_checks_passed': passed}))
    return 0 if passed else 1


if __name__ == '__main__':
    sys.exit(main())

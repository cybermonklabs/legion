"""Replay the production CI selector and measure cached versus executed Bazel tests."""
import hashlib
import json
import os
import shutil
from pathlib import Path
import subprocess
import textwrap

base = '84ba49bc38514c1f5cbf4c41c2215da8c777749c'
candidate_tree = 'd9665767313f2409779b6d38a0db0ed274f5c20c'
workspace = Path.cwd()
probe = Path(__file__).parent
out = Path(os.environ['RUNNER_TEMP']) / 'dispatch-selector-replay'
out.mkdir()
side = os.environ['REPLAY_SIDE']
assert side in ('unsplit', 'split')
package = '//packages/envoy-client:'
cohort = {package + 'bun_test_dispatch_io'}
if side == 'split':
    cohort |= {package + 'bun_test_dispatch_config_cli', package + 'bun_test_dispatch_config_shapes'}
edits = {
    'shapes': 'packages/envoy-client/src/__tests__/dispatch-config-shapes.test.ts',
    'entry': 'packages/envoy-client/bin/dispatch.ts',
}


def git(*args):
    return subprocess.check_output(['git', *args], text=True, cwd=workspace).strip()


def logged(path, argv, *, env=None, input_text=None):
    print(json.dumps({'argv': [str(arg) for arg in argv], 'log': str(path)}), flush=True)
    with path.open('w') as stream:
        return subprocess.run(argv, env=env, input=input_text, text=True, stdout=stream,
                              stderr=subprocess.STDOUT, cwd=workspace, timeout=840).returncode


def ci_selector():
    text = git('show', f'{base}:.github/workflows/ci.yaml')
    block = text.split('      - name: Select affected targets with bazel-diff\n', 1)[1]
    header, after_header = block.split('        run: |\n', 1)
    assert not header.strip(), header
    body = after_header.split('\n      - ', 1)[0]
    assert 'bazel-diff get-impacted-targets' in body and 'LEGION_SELECTION_COMPLETE=' in body
    return textwrap.dedent(body).rstrip() + '\n'


def assert_routed(selected, wanted):
    missing = wanted - selected
    assert not missing, f'affected-target selector omitted {sorted(missing)}'


def replay_selector(edit, baseline, changed, wanted, snapshots):
    run_temp = out / edit
    run_temp.mkdir()
    selector_temp = Path(os.environ['RUNNER_TEMP']) / f'dispatch-selector-temporary-{edit}'
    selector_temp.mkdir()
    step = ci_selector()
    (out / 'selector.sh').write_text(step)
    env = os.environ.copy()
    env.pop('LEGION_SELECT_ALL', None)
    env.update(RUNNER_TEMP=str(selector_temp), GITHUB_WORKSPACE=str(workspace), GITHUB_ENV=str(run_temp / 'github.env'),
               LEGION_BASE_SHA=baseline, LEGION_BASE_KIND='pull-request', LEGION_BASE_SNAPSHOTS=str(snapshots),
               REGISTRY_MODE='head', REGISTRY_BASE_SHA=baseline, REGISTRY_HEAD_SHA=changed, TESTED_SHA=changed)
    assert logged(run_temp / 'selection.log', ['bash', '-s'], env=env, input_text=step) == 0
    assert (run_temp / 'github.env').read_text().strip() == f'LEGION_SELECTION_COMPLETE={changed}'
    patterns = run_temp / 'affected-targets.txt'
    shutil.copyfile(selector_temp / 'affected-targets.txt', patterns)
    selected = {line.lstrip('@') for line in patterns.read_text().splitlines() if line}
    assert selected and '//...' not in selected, 'selector produced an empty or full-repository fallback'
    # A selection missing the execution label must fail this check, even if its other labels exist.
    assert_routed(selected, wanted)
    for required in sorted(wanted):
        try:
            assert_routed(selected - {required}, wanted)
        except AssertionError as error:
            print(str(error), flush=True)
        else:
            raise AssertionError(f'missing-owner control did not fail for {required}')
    print(json.dumps({'edit': edit, 'selected_rules': len(selected), 'selected_dispatch_parts': sorted(selected & cohort)}), flush=True)
    return patterns, selected


def test(pass_name, patterns, baseline, head, snapshots, run_temp):
    bep = run_temp / f'{pass_name}.bep.jsonl'
    env = dict(os.environ, LEGION_BASE_SNAPSHOTS=str(snapshots))
    argv = [os.environ.get('BAZEL', 'bazel'), 'test', '--config=ci', '--remote_download_minimal',
            '--nobuild_runfile_links', '--skip_incompatible_explicit_targets', '--build_tests_only',
            '--test_tag_filters=-manual', '--test_size_filters=small', '--test_timeout=60,300,900,4200',
            f'--target_pattern_file={patterns}', f'--build_event_json_file={bep}', '--jobs=4', '--local_test_jobs=1',
            f'--repo_env=LEGION_BASE_SHA={baseline}', '--repo_env=LEGION_BASE_KIND=pull-request',
            '--repo_env=REGISTRY_MODE=head', f'--repo_env=REGISTRY_BASE_SHA={baseline}', f'--repo_env=REGISTRY_HEAD_SHA={head}',
            f'--build_metadata=COMMIT_SHA={head}', '--build_metadata=REPO_URL=https://github.com/cybermonklabs/legion']
    status = logged(run_temp / f'{pass_name}.log', argv, env=env)
    events = [json.loads(line) for line in bep.read_text().splitlines()]
    assert events and events[-1].get('lastMessage'), (pass_name, 'Bazel did not finish emitting receipts')
    results = []
    for event in events:
        if 'testResult' not in event:
            continue
        result = event['testResult']
        identity = event['id']['testResult']
        results.append({'label': identity['label'], 'attempt': identity['attempt'], 'status': result['status'],
                        'local_cache': result.get('cachedLocally', False),
                        'remote_cache': result.get('executionInfo', {}).get('cachedRemotely', False),
                        'strategy': result.get('executionInfo', {}).get('strategy')})
    assert results, (pass_name, 'Bazel recorded no test actions')
    (run_temp / f'{pass_name}.json').write_text(json.dumps({'exit': status, 'results': results}, indent=2) + '\n')
    return status, results


assert git('rev-parse', 'HEAD') == base and git('status', '--porcelain') == ''
if side == 'split':
    git('apply', '--index', str(probe / 'candidate.patch'))
    assert git('write-tree') == candidate_tree, 'candidate source tree differs from 1bb1c4743c69'
    git('-c', 'user.name=CI replay', '-c', 'user.email=ci@invalid.example', 'commit', '-m', 'Recreate candidate tree')
baseline = git('rev-parse', 'HEAD')
print(json.dumps({'side': side, 'baseline': baseline, 'tree': git('rev-parse', 'HEAD^{tree}')}), flush=True)
snapshots = Path(os.environ['RUNNER_TEMP']) / 'replay-comparison-base'
assert logged(out / 'snapshots.log', ['python3', 'bazel/stage-change-base.py', baseline, snapshots]) == 0

issues = []
for edit, path in edits.items():
    git('switch', '--detach', baseline)
    source = workspace / path
    with source.open('ab') as stream:
        stream.write(b'\n// Affected-target selector replay.\n')
    git('add', '--', path)
    git('-c', 'user.name=CI replay', '-c', 'user.email=ci@invalid.example', 'commit', '-m', f'Replay one {edit} file edit')
    edited = git('rev-parse', 'HEAD')
    assert git('diff', '--name-only', baseline, edited) == path
    wanted = cohort if edit == 'entry' else {package + ('bun_test_dispatch_config_shapes' if side == 'split' else 'bun_test_dispatch_io')}
    patterns, selected = replay_selector(edit, baseline, edited, wanted, snapshots)
    run_temp = patterns.parent
    source_diff = git('diff', '--binary', baseline, edited, '--', path)
    (run_temp / 'one-file.diff').write_text(source_diff + '\n')
    (run_temp / 'identity.json').write_text(json.dumps({'base': baseline, 'edit': edited, 'path': path,
        'one_file_diff_sha256': hashlib.sha256(source_diff.encode()).hexdigest(), 'expected_parts': sorted(wanted)}) + '\n')
    git('switch', '--detach', baseline)
    warm_status, _ = test('warm', patterns, baseline, baseline, snapshots, run_temp)
    control_status, control = test('no-change', patterns, baseline, baseline, snapshots, run_temp)
    git('switch', '--detach', edited)
    status, measured = test('one-file', patterns, baseline, edited, snapshots, run_temp)
    no_change_executed = {row['label'] for row in control if not row['local_cache'] and not row['remote_cache']}
    cached = {row['label'] for row in control if row['local_cache'] or row['remote_cache']} - no_change_executed
    executed = {row['label'] for row in measured if not row['local_cache'] and not row['remote_cache']}
    report = {'edit': edit, 'selected_rules': len(selected), 'selected_dispatch_parts': sorted(selected & cohort),
              'warm_exit': warm_status, 'no_change_exit': control_status, 'one_file_exit': status,
              'eligible_test_results': len({row['label'] for row in measured}), 'actually_executed': sorted(executed),
              'no_change_cached': sorted(cached), 'no_change_executed': sorted(no_change_executed),
              'executed_dispatch_parts': sorted(executed & cohort)}
    (run_temp / 'report.json').write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps(report), flush=True)
    if (warm_status or control_status or status or selected & cohort != wanted or
            executed & cohort != wanted or not wanted <= cached):
        issues.append(report)

git('switch', '--detach', baseline)
assert git('status', '--porcelain') == ''
assert not issues, issues

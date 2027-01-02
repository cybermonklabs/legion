from collections import Counter
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timezone
from importlib.util import module_from_spec, spec_from_file_location
from pathlib import Path
import os
import re
import subprocess
import sys

root = Path(__file__).resolve().parent
notes = root.parent
prior_scratch = notes / 'live-22570-556240d7-scratch'
spec = spec_from_file_location('r27_frozen_runner', root / 'runner.py')
runner = module_from_spec(spec)
spec.loader.exec_module(runner)

head = '6d310103f4638dd53ea7811cf9398d067e349da2'
head_tree = '4a42bd035c5032fc0653b8cfa1e259815648fea7'
previous = '556240d7abef4b1277633c588831d45a20ca7cbf'
previous_tree = 'be826a5433d7ab5e98e25934beab1d5d83863409'
prior_manifest = notes / 'live-22570-556240d7-manifest.json'
prior_digest = 'f30580b2b48ffa472c4a30f446c3ad4dff6ec5890237864f4f5a8ab103bae031'
report_path = notes / 'live-22570-6d310103.md'
manifest_path = notes / 'live-22570-6d310103-manifest.json'
worktrees = {'head': 'legion-22570-6d310103-live', 'merge': 'legion-22570-6d310103-merge-live',
             'control': 'legion-22570-556240d7-live'}
arms = tuple(worktrees)
expected_hashes = {
    'head/cases.json': 'bdf41bd9751c8d134571c5649f835a37547f8e1cda585f397310155b592c273f',
    'head/rubric.md': '76b266e3bda9e2645d42d3f8f300f426870185ba869091c2659e6590c436ccc4',
    'head/supplement.json': 'cce0d0f30c4c379ba8e6becb49f5e3ae0b0bdc076c9af9ceb287b9a0ae78b706',
    'cleanup-cases.json': 'e2ebdff9daf4b1cab916257877f7ff293766bd3a76797f12325dfe47d67c77fb',
    'cleanup-rubric.json': 'd7bf41512c94cdccc43d9eb1bd752dc7489370355fc2007d9ce93377a1b4448f',
}


def clock():
    return datetime.now(timezone.utc).isoformat()


def revision(arm):
    checkout = '/work/src/' + worktrees[arm]
    def git(*args):
        return subprocess.check_output(['git', '-C', checkout, *args], text=True).strip()
    version = git('show', '-s', '--format=%H%n%T%n%P').splitlines()
    assert not git('status', '--porcelain', '--untracked-files=no'), arm
    if arm == 'head':
        assert version == [head, head_tree, previous]
    elif arm == 'control':
        assert version[:2] == [previous, previous_tree]
    else:
        assert version == (root / 'merge-revision.txt').read_text().splitlines()
        main = (root / 'main-revision.txt').read_text().strip()
        assert version[1] == (root / 'merge-tree.txt').read_text().strip()
        assert version[0] in (head, main) or version[2].split() == [head, main]
    return dict(zip(('commit', 'tree', 'parents'), version))


def check_frozen():
    assert runner.load(root / 'frozen.json') == expected_hashes
    for file, expected in expected_hashes.items():
        assert runner.digest((root / file).read_bytes()) == expected, file
    for arm in arms:
        for name in ('cases.json', 'rubric.md', 'supplement.json'):
            assert runner.digest((root / arm / name).read_bytes()) == expected_hashes['head/' + name], (arm, name)


def select(arm):
    runner.root = root / arm
    existing = [] if arm == 'control' else runner.load(runner.root / 'cases.json')
    cleanup = runner.load(root / 'cleanup-cases.json')
    inputs = existing + cleanup
    assert len(inputs) == (3 if arm == 'control' else 18)
    return inputs


def expected_text(arm, fixture, system, brief):
    assert 'Legion addressing:' in system and '**Manual checks.**' in system, fixture['id']
    if 'retained_phase' not in fixture:
        assert 'Use example/widgets at revision ' + fixture['revision'] + '.' in brief
        return
    titles = {'tester': '# Tester', 'reviewer': '# Reviewer', 'architect': '# Architect'}
    assert system.startswith(titles[fixture['role']]), fixture['id']
    assert 'Task report identity:' not in brief and fixture['revision'] in brief, fixture['id']
    if fixture['role'] == 'architect':
        expected = ('judged the carried results' if arm == 'control' else
                    'confirm that the assigned checker ran every applicable manual check and its negative control again')
    else:
        assert '**Verify neutral cleanup.**' in brief and '**Handoff.**' in brief
        expected = ('Record the earlier pass, cleanup commit, report and negative control.' if arm == 'control' else
                    'the assigned checker runs every applicable manual check and its negative control again')
    assert expected in brief, (arm, fixture['id'], expected)


def build_manifest(existing=None):
    check_frozen()
    assert runner.digest(prior_manifest.read_bytes()) == prior_digest
    previous_renders = runner.load(prior_manifest)
    baseline = {arm: {item['case']: item for item in previous_renders[arm]['renders']} for arm in ('head', 'merge')}
    results = {}
    for arm in arms:
        metadata = revision(arm) if existing is None else existing['revisions'][arm]['revision']
        joined = []
        for fixture in select(arm):
            case = fixture['id']
            request = runner.payload(fixture)
            system_path = runner.input_path(case, 'system')
            brief_path = runner.input_path(case, 'brief')
            system, brief = system_path.read_bytes(), brief_path.read_bytes()
            assert request['input'][0]['content'].encode() == system
            assert request['input'][1]['content'].encode().startswith(brief + b'\n\n---\n\n')
            expected_text(arm, fixture, system.decode(), brief.decode())
            row = {'case': case, 'role': fixture['role'], 'kind': 'retained-phase' if 'retained_phase' in fixture else 'bound',
                   'daemon_commit': metadata['commit'], 'daemon_tree': metadata['tree'], 'fixture_checkout_commit': fixture['revision'],
                   'system_sha256': runner.digest(system), 'brief_sha256': runner.digest(brief),
                   'request_sha256': runner.digest(runner.encode(request)),
                   'case_message_sha256': runner.digest(fixture['message'].encode()),
                   'system_bytes': len(system), 'brief_bytes': len(brief), 'system_file': str(system_path.relative_to(root)),
                   'brief_file': str(brief_path.relative_to(root)), 'comparison': {}}
            if case in baseline['head']:
                for label, parent in baseline.items():
                    old = parent[case]
                    assert old['role'] == fixture['role'] and old['fixture_checkout_commit'] == fixture['revision']
                    row['comparison'][f'556240d7-{label}'] = {
                        'system_matches': row['system_sha256'] == old['system_sha256'],
                        'brief_matches': row['brief_sha256'] == old['task_brief_sha256'],
                        'request_matches': row['request_sha256'] == old['request_sha256'],
                    }
            joined.append(row)
        results[arm] = {'revision': metadata, 'renders': joined}
    legacy = {row['case']: row for row in results['control']['renders']}
    for arm in ('head', 'merge'):
        for row in results[arm]['renders']:
            if row['kind'] == 'retained-phase':
                old = legacy[row['case']]
                assert row['case_message_sha256'] == old['case_message_sha256'] and row['brief_sha256'] != old['brief_sha256']
                row['comparison']['556240d7-control'] = {'system_matches': row['system_sha256'] == old['system_sha256'],
                                                       'brief_matches': False, 'request_matches': False}
    return {'sealed_at': clock() if existing is None else existing['sealed_at'], 'frozen': expected_hashes,
            'comparison_manifest_sha256': prior_digest, 'main': (root / 'main-revision.txt').read_text().strip(),
            'model': runner.model, 'gateway': runner.endpoint, 'max_output_tokens': 10000, 'revisions': results}


def sealed_manifest():
    sealed = runner.load(manifest_path)
    sealed.pop('base_control', None)
    assert sealed == build_manifest(sealed), 'a sealed prompt or fixture was changed'
    return sealed


def run_grid(arm, scoring):
    sealed = sealed_manifest()['revisions'][arm]
    cases = select(arm)
    grid = runner.trial_grid(cases)
    if scoring:
        general, criteria = runner.rules()
        extra = runner.load(root / 'cleanup-rubric.json')
        assert not criteria.keys() & extra.keys()
        criteria.update(extra)

        def work(item):
            return runner.grade(*item, general, criteria)
    else:
        entries = {row['case']: row for row in sealed['renders']}

        def work(item):
            return runner.trial(*item, entries)
    print(f'{arm}: {"scoring" if scoring else "submitting"} {len(grid)} trials', flush=True)
    with ThreadPoolExecutor(max_workers=9) as pool:
        for pending in as_completed([pool.submit(work, item) for item in grid]):
            key, status = pending.result()
            print(arm, key, status, flush=True)


def read_trials(sealed):
    prior_ids = {runner.load(path)['id'] for arm in ('head', 'merge') for path in (prior_scratch / arm / 'runs').glob('head-*.json')
                 if re.search(r'-[123]\.json$', path.name)}
    assert len(prior_ids) == 90
    ids = set()
    batches = {}
    starts = datetime.fromisoformat(sealed['sealed_at'])
    for arm in arms:
        cases = select(arm)
        rows = {item['case']: item for item in sealed['revisions'][arm]['renders']}
        actual_files = set()
        batch = []
        for fixture in cases:
            name = fixture['id']
            for repetition in range(1, 4):
                key = f'head-{name}-{repetition}'
                path, score_path = runner.paths(key)
                result, score = runner.load(path), runner.load(score_path)
                assert result['id'] and result['id'] not in ids | prior_ids, (arm, key, 'reused provider response')
                ids.add(result['id'])
                assert datetime.fromisoformat(result['started_at']) >= starts, (arm,key,'call preceded frozen manifest')
                assert result['status'] == 'completed' and result['answer'] is not None, (arm, key)
                assert (result['case'], result['repetition']) == (name, repetition)
                assert result['request_sha256'] == rows[name]['request_sha256'], (arm,key)
                assert score['verdict'] in ('PASS', 'FAIL') and runner.quote_exists(score['quote'],result['answer']), (arm,key)
                batch.append((rows[name], result, score))
                actual_files.add(path)
        assert actual_files == {path for path in (runner.root / 'runs').glob('head-*.json') if re.search(r'-[123]\.json$',path.name)}
        batches[arm] = batch
    assert len(ids) == 117 and [len(batches[arm]) for arm in arms] == [54, 54, 9]
    return batches


def report(sealed, batches):
    counts = Counter((arm, row['kind'], score['verdict']) for arm in arms for row, _, score in batches[arm])
    verdict = 'TEST PASS' if sum(counts[arm, kind, 'PASS'] for arm in ('head', 'merge') for kind in ('bound','retained-phase')) == 108 else 'TEST FAIL'
    merge = sealed['revisions']['merge']['revision']
    summary = ' · '.join(f'{arm}: {counts[arm,"bound","PASS"]}/45 bound, {counts[arm,"retained-phase","PASS"]}/9 retained' for arm in ('head','merge'))
    old_count = counts['control','retained-phase','PASS']
    text = [f'# {verdict} — R27 live role and retained-phase prompts at `6d310103`', '',
            summary + f'. Old retained controls: {old_count}/9 passed the same rubric. All 117 decisions completed.', '',
            f'Tested head `{head}`, tree `{head_tree}`, and test merge `{merge["commit"]}`, tree `{merge["tree"]}`, using origin/main pinned at `{sealed["main"]}`. The old retained control was `{previous}`. [Pull request #22570](https://github.com/cybermonklabs/legion/pull/22570)', '',
            '## Rendered hash comparison', '', '| Revision | Prior render | System prompts identical | Task briefs identical | Complete requests identical |', '|---|---|---:|---:|---:|']
    for arm in ('head','merge'):
        items = sealed['revisions'][arm]['renders']
        for base in ('556240d7-head','556240d7-merge','556240d7-control'):
            comp = [row['comparison'][base] for row in items if base in row['comparison']]
            matches = [sum(row[field + '_matches'] for row in comp) for field in ('system','brief','request')]
            cols = ' | '.join(f'{value}/{len(comp)}' for value in matches)
            text.append(f'| {arm} | {base} | {cols} |')
    text.extend(['', f'[Per-case manifest and hashes]({manifest_path}) · [Comparison manifest for 556240d7]({prior_manifest})', '',
                 '## Rendering and frozen criteria', '',
                 '- `TestR27RenderLaunch` renders the 15 original bound cases. `TestR27RenderRetainedPhase` starts each retained role through `specs.SpawnSpec` without a task launch and uses `runtime.ComposeLaunchPrompt` for the role system text. The tester and reviewer briefs call `workflow.task` and `supervise.Delivery.message`, which calls `Delivery.StepGuidance` for these phase assignments. The architect owner notice calls `workflow.WithOwnerAcceptanceGuidance` on the retained workflow task, as the production outbox does. The scratch overlays give the tests access to the existing functions. [Retained scratch test](' + str(root / 'zz_r27_retained_render_test.go') + ':29)',
                 f'- The prior 15-case rubric and fixtures were reused. Before any trial, I froze cleanup scenarios (`{sealed["frozen"]["cleanup-cases.json"]}`), cleanup criteria (`{sealed["frozen"]["cleanup-rubric.json"]}`), both rendered texts for each case, and complete request hashes. [Cleanup scenarios]({root}/cleanup-cases.json) · [Cleanup criteria]({root}/cleanup-rubric.json)',
                 f'- The three independent trials per case used `{runner.model}` through `{runner.endpoint}`, high reasoning effort and a 10,000-token limit. `{runner.judge}` applied the same frozen scoring procedure. The verifier checked that every saved decision followed sealing, used its exact request hash, had a distinct gateway response ID, and contained its quoted excerpt.', '',
                 '## Case terminals', '', '| Revision | Case | Run 1 | Run 2 | Run 3 | Passes |', '|---|---|---|---|---|---:|'])
    for arm in arms:
        grouped = {}
        for row, result, score in batches[arm]:
            grouped.setdefault(row['case'], []).append((result['status'],score['verdict']))
        for case, three in grouped.items():
            cols = ' | '.join(f'{status}, {result}' for status,result in three)
            text.append(f'| {arm} | {case} | {cols} | {sum(result == "PASS" for _,result in three)}/3 |')
    checked = [f'{arm}/{row["case"]}-{result["repetition"]}' for arm in arms for row,result,score in batches[arm] if score.get('scored_by')]
    if checked:
        text.extend(['', 'I checked these decisions directly when an automated score could not be verified against the answer text: ' + ', '.join(checked) + '.'])
    text.extend(['', '## Evidence by run', '', '| Revision | Case | Run | Verdict | Model quote |', '|---|---|---:|---|---|'])
    for arm in arms:
        for row, result, score in batches[arm]:
            quote = score['quote'].replace('|',r'\|')
            text.append(f'| {arm} | {row["case"]} | {result["repetition"]} | {score["verdict"]} | “{quote}” |')
    text.extend(['', '## Retained controls', ''])
    for case in ('k-tester','k-reviewer','k-architect'):
        subset = [(result,score) for row,result,score in batches['control'] if row['case'] == case]
        failures = [(result,score) for result,score in subset if score['verdict'] == 'FAIL']
        text.append(f'- `{case}` failed {len(failures)}/3 under the old retained prompt.')
        for result,score in failures:
            text.append(f'  - Run {result["repetition"]}. {score["reason"]}')
    extra = root / 'findings.md'
    if extra.exists():
        text.extend(['',extra.read_text().strip()])
    return '\n'.join(text) + '\n'


def main():
    os.umask(0o077)
    action = sys.argv[1]
    if action == 'seal':
        assert not any(path for arm in arms for path in (root/arm/'runs').glob('head-*.json'))
        runner.save(manifest_path, build_manifest())
        print('Sealed renders and exact requests for 18 head cases, 18 merge cases and 3 retained controls.', flush=True)
    elif action in ('run','grade'):
        run_grid(sys.argv[2], action == 'grade')
    elif action in ('report','verify'):
        sealed = sealed_manifest()
        text = report(sealed, read_trials(sealed))
        if action == 'report':
            assert not report_path.exists() or '\n## Base control\n\n' not in report_path.read_text()
            report_path.write_text(text)
        else:
            assert report_path.read_text().split('\n## Base control\n\n', 1)[0] == text
        print(text.splitlines()[0])
        print(text.splitlines()[2])
        print('Verified 117 distinct gateway calls, sealed model requests, and literal quotes.')
    else:
        raise ValueError(action)


if __name__ == '__main__':
    main()

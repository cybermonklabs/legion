import collections
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import traceback
import xml.etree.ElementTree as ET

PRODUCTION = {'packages/envoy/internal/catchup/tail.go', 'packages/envoy/internal/catchup/observed.go',
              'packages/envoy/listenerwire/catchup.go'}


def require(condition, message):
    if not condition:
        raise ValueError(message)


def load(path):
    return json.loads(Path(path).read_text())


def save(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def expected_identity(module):
    source = module.binding()['source_sha']
    orchestration = os.environ['GITHUB_SHA']
    run_id, attempt = os.environ['GITHUB_RUN_ID'], os.environ['GITHUB_RUN_ATTEMPT']
    require(re.fullmatch('[0-9a-f]{40}', source) and re.fullmatch('[0-9a-f]{40}', orchestration)
            and source != orchestration, 'source/orchestration identities are not separate full commits')
    require(run_id.isdigit() and attempt.isdigit() and int(run_id) > 0 and int(attempt) > 0,
            'run identity is invalid')
    require(os.environ['GITHUB_REPOSITORY'] == 'cybermonklabs/legion'
            and os.environ['GITHUB_JOB'] == 'selected-tail-proof', 'repository/job identity differs')
    return dict(tested_source_sha=source, orchestration_sha=orchestration,
                run_id=run_id, run_attempt=attempt,
                control_packet=module.binding()['control_packet'], historical_results_reused=False)


def invocations(module):
    rows = [('baseline', 'baseline', None, None)]
    controls = module.controls()
    for mode in ('named', 'mutant'):
        for index, control in enumerate(controls):
            for ordinal, name in enumerate(control['tests']):
                kind = 'baseline' if mode == 'named' else 'mutant'
                rows.append((f'control-{index}-{kind}-{ordinal}', mode, index, name))
    require(len(rows) == 15, 'retained selection must contain all 15 invocations')
    if module.state().get('reached'):
        rows.insert(1, ('reached', 'reached', None, None))
    return rows


def command_ledger(work):
    return [json.loads(line) for line in (work / 'commands.jsonl').read_text().splitlines() if line.strip()]


def graph_binding(module):
    work, held = module.OUT, module.state()
    identity = expected_identity(module)
    source, orchestration = identity['tested_source_sha'], identity['orchestration_sha']
    row = load(work / 'runs/graph/command.json')
    require(row['exit_code'] == 0 and row['source_sha'] == source and row['orchestration_sha'] == orchestration,
            'graph command source/orchestration binding differs')
    records = [json.loads(line) for line in (work / 'runs/graph/stdout.log').read_text().splitlines() if line.strip()]
    rules = {row['rule']['name']: row['rule'] for row in records if row.get('type') == 'RULE'}

    def attrs(label):
        return {value['name']: value for value in rules[label].get('attribute', [])}

    def strings(label, key):
        return attrs(label).get(key, {}).get('stringListValue', [])
    args = strings(module.INVENTORY, 'args')
    require(len(args) == 2 and args[1].isdigit() and int(args[1]) == held['shards'], 'graph/state shard count differs')
    count = held['shards']
    inner_match = re.fullmatch(r'\$\(rootpath (:[^ )]+|//[^ )]+)\)', args[0])
    require(inner_match is not None, 'compiled inventory does not name its inner binary')
    inner = inner_match[1]
    inner = f'//{module.PACKAGE}{inner}' if inner.startswith(':') else inner
    require(inner in rules and 'natslive' in strings(inner, 'gotags') and not strings(inner, 'embedsrcs'),
            'graph compiled inner or tags differ')
    public = {}
    for index in range(count):
        label = module.BASE if index == 0 else f'{module.BASE}_shard_{index + 1}'
        require(label in rules and rules[label]['ruleClass'] == 'sh_test', 'public graph shard missing')
        args, tags = strings(label, 'args'), strings(label, 'tags')
        require('--shard' in args and args[args.index('--shard') + 1:args.index('--shard') + 3] == [str(index), str(count)],
                'public graph shard deal differs')
        require('--tagged' in args and args[args.index('--tagged') + 2] == 'natslive'
                and args[0] == '60' and 'deadline:60' in tags, 'public graph selector/deadline differs')
        require({'requires-docker', 'requires-network', 'no-remote-exec'} <= set(tags)
                and any('ci_nats_2_15_4_alpine' in tag for tag in tags), 'public graph isolation/image differs')
        require(module.binary_args(args, inner) == module.shard_args(), 'public graph shard filters other cases than the parts own')
        require(attrs(label)['size']['stringValue'] == 'small' and attrs(label)['timeout']['stringValue'] == 'short',
                'public graph budget differs')
        public[str(index + 1)] = label
    require(public == held['public'], 'original graph/state public labels differ')
    require(held['parts'] == module.PARTS, 'graph/state part targets differ')
    for label, name in held['parts'].items():
        require(label in rules and rules[label]['ruleClass'] == 'sh_test', 'part graph target missing')
        args, tags = strings(label, 'args'), strings(label, 'tags')
        require('--shard' not in args and '--tagged' not in args and module.binary_args(args, inner) == module.part_args(name)
                and args[0] == '60' and 'deadline:60' in tags, 'part graph selector/deadline differs')
        require({'requires-docker', 'requires-network', 'no-remote-exec'} <= set(tags)
                and any('ci_nats_2_15_4_alpine' in tag for tag in tags), 'part graph isolation/image differs')
        require(attrs(label)['size']['stringValue'] == 'small' and attrs(label)['timeout']['stringValue'] == 'short', 'part graph budget differs')
    require({label for label in rules if inner in strings(label, 'data')} == {module.INVENTORY, *public.values(), *held['parts']},
            'graph has another target that runs the compiled binary')
    declarations = load(work / 'source-declarations.json')
    require([row['name'] for row in declarations] == held['source_names']
            and len(set(held['source_names'])) == len(held['source_names']), 'source declarations/state names differ')
    listing = load(work / 'source/go-list.stdout.log')
    built = sorted(str(PurePosixPath(listing['Dir']) / name)
                   for field in ('GoFiles', 'CgoFiles', 'TestGoFiles', 'XTestGoFiles') for name in listing.get(field, []))
    require(built == load(work / 'compiled-source-files.json'), 'retained go-list and compiled source files differ')
    built_set = set(built)
    require(all(str(module.RECORDED_ROOT / row['file']) in built_set for row in declarations),
            'source declaration file is not a compiled source input')
    require(set(module.SEEDS) <= set(held['tagged_names']) <= set(held['source_names']), 'tagged/source seed inventory differs')
    return dict(graph_sha256=sha(work / 'runs/graph/stdout.log'), declarations_sha256=sha(work / 'source-declarations.json'),
                compiled_source_files_sha256=sha(work / 'compiled-source-files.json'), shards=count)


def bep_binding(module, identifier, targets, mutant=False):
    directory = module.OUT / 'runs' / identifier
    bound = expected_identity(module)
    source, orchestration = bound['tested_source_sha'], bound['orchestration_sha']
    command = load(directory / 'command.json')
    expected_exit, status = (3, 'FAILED') if mutant else (0, 'PASSED')
    require(command['source_sha'] == source and command['orchestration_sha'] == orchestration,
            'command source/orchestration binding differs')
    require(command['exit_code'] == expected_exit and command['started'] < command['ended'], 'command outcome is incomplete or unexpected')
    text = (directory / 'bep.json').read_text()
    require(text.endswith('\n'), 'BEP has an incomplete final line')
    rows = module.events(directory / 'bep.json')
    require(rows and rows[-1].get('lastMessage') is True and sum(row.get('lastMessage') is True for row in rows) == 1,
            'BEP has no unique final event')
    require(not any('aborted' in row for row in rows), 'BEP contains an aborted/setup event')
    metadata = [row['buildMetadata']['metadata'] for row in rows if 'buildMetadata' in row]
    require(metadata == [dict(COMMIT_SHA=source, ORCHESTRATION_SHA=orchestration, REPO_URL='https://github.com/cybermonklabs/legion')],
            'BEP source/orchestration metadata differs')
    finished = [row['finished'] for row in rows if 'finished' in row]
    require(len(finished) == 1 and finished[0]['exitCode'].get('code', 0) == expected_exit
            and bool(finished[0].get('overallSuccess')) == (not mutant), 'BEP finished outcome disagrees with command')
    lines = [row['structuredCommandLine'] for row in rows
             if row.get('structuredCommandLine', {}).get('commandLineLabel') == 'original']
    require(len(lines) == 1, 'BEP lacks a unique original command record')
    sections = {row['sectionLabel']: row for row in lines[0]['sections']}
    flags = [row['combinedForm'] for row in sections['command options']['optionList']['option']]
    residual = sections['residual']['chunkList']['chunk']
    require(sections['executable']['chunkList']['chunk'] == ['bazel'] and sections['command']['chunkList']['chunk'] == ['test']
            and flags == [arg for arg in command['argv'][2:] if arg.startswith('-')]
            and residual == [arg for arg in command['argv'][2:] if not arg.startswith('-')],
            'BEP original command differs from command.json')
    canonical = [row['structuredCommandLine'] for row in rows
                 if row.get('structuredCommandLine', {}).get('commandLineLabel') == 'canonical']
    require(len(canonical) == 1, 'BEP lacks a unique effective command record')
    effective = [option for section in canonical[0]['sections'] if section['sectionLabel'] == 'command options'
                 for option in section['optionList']['option']]
    effective_args = [row['combinedForm'] for row in effective if row.get('optionName') == 'test_arg']
    require(effective_args == [arg for arg in command['argv'] if arg.startswith('--test_arg=')]
            and not any(row.get('optionName') in ('test_filter', 'flaky_test_attempts', 'runs_per_test', 'test_sharding_strategy')
                        for row in effective)
            and not any(row.get('optionName') == 'test_env'
                        and row.get('optionValue', '').split('=', 1)[0] in
                        ('TESTBRIDGE_TEST_ONLY', 'GO_TEST_DECLARED_TESTS', 'GO_TEST_SHARD_TESTS',
                         'TEST_TOTAL_SHARDS', 'TEST_SHARD_INDEX', 'LEGION_GO_SHARD_FILTER')
                        for row in effective), 'BEP effective command has a competing selector, retry or environment override')
    require(not any('completed' in row and row['completed'].get('success') is not True for row in rows),
            'BEP contains a build failure outside the expected value assertion')
    raw = [(row['id']['testResult'], row['testResult']) for row in rows if 'testResult' in row]
    require(collections.Counter(identity['label'] for identity, _ in raw) == collections.Counter(targets),
            'raw BEP has missing or repeated selected tests')
    summaries = [(row['id']['testSummary'], row['testSummary']) for row in rows if 'testSummary' in row]
    require(collections.Counter(identity['label'] for identity, _ in summaries) == collections.Counter(targets),
            'BEP has missing or repeated summaries')
    for identity, result in raw:
        require(all(identity.get(key, 1) == 1 for key in ('run', 'shard', 'attempt')), 'BEP reports retries or outer Bazel shards')
        require(not result.get('cachedLocally') and not result.get('executionInfo', {}).get('cachedRemotely'), 'BEP contains a cached test result')
        require(result['status'] == status, 'BEP has no completed expected test status')
        require(result.get('testActionOutput') and result.get('executionInfo', {}).get('strategy') == 'linux-sandbox',
                'BEP lacks retained outputs or original sandbox execution')
    for _, summary in summaries:
        require(summary['overallStatus'] == status and summary.get('totalRunCount', 1) == 1
                and summary.get('attemptCount', 1) == 1 and summary.get('runCount', 1) == 1,
                'BEP summary status or attempt count differs')
    attempts = load(directory / 'attempts.json')
    require([(row['identity'], row['result']) for row in attempts] == raw, 'attempts.json differs from raw BEP')
    recorder = load(directory / 'ci-failed-targets.json')
    require(recorder['event_file'] == 'complete' and recorder['termination'] == 'exited'
            and recorder['exit_code'] == expected_exit and recorder['head_sha'] == source
            and recorder['run_id'] == f"cybermonklabs/legion/{bound['run_id']}/{bound['run_attempt']}/selected-tail-proof/{identifier}"
            and not recorder['unjudged_targets'], 'CI recorder has incomplete or conflicting identity/outcome')
    require(not any(row['kind'] == 'build_failure' for row in recorder['failed_targets']),
            'BEP contains a build failure outside the expected value assertion')
    require(collections.Counter(row['label'] for row in recorder['test_attempts']) == collections.Counter(targets)
            and collections.Counter(row['label'] for row in recorder['test_summaries']) == collections.Counter(targets),
            'CI recorder selected attempts/summaries differ')
    by_label = {identity['label']: (identity, result) for identity, result in raw}
    for row in recorder['test_attempts']:
        identity, result = by_label[row['label']]
        require(row['status'] == status and row.get('cached') is False
                and row['configuration'] == identity['configuration']['id']
                and all(row.get(key, 1) == identity.get(key, 1) for key in ('attempt', 'run', 'shard')),
                'CI recorder attempt conflicts with raw BEP')
    require(all(row['status'] == status for row in recorder['test_summaries']), 'CI recorder summary conflicts with raw BEP')
    for row in recorder['test_attempts']:
        attempt = next(attempt for attempt in attempts if attempt['identity']['label'] == row['label'])
        require(row.get('xml_path') == attempt['directory'] + '/test.xml'
                and row.get('outputs', {}).get('test.xml') in
                [output['uri'] for output in attempt['result']['testActionOutput'] if output['name'] == 'test.xml'],
                'CI recorder XML is not bound to the retained attempt')
    expected_failures = collections.Counter(targets) if mutant else collections.Counter()
    require(collections.Counter(row['label'] for row in recorder['failed_targets']) == expected_failures
            and all(row['kind'] == 'test_failure' and row['status'] == 'FAILED' for row in recorder['failed_targets']),
            'CI recorder failed-target set differs from intended test outcome')
    return dict(command_sha256=sha(directory / 'command.json'), bep_sha256=sha(directory / 'bep.json'),
                ci_recorder_sha256=sha(directory / 'ci-failed-targets.json'), attempts_sha256=sha(directory / 'attempts.json'))


def normalized_patch(text):
    result = []
    for line in text.splitlines():
        if line.startswith(('diff --git ', 'index ')):
            continue
        if line.startswith('@@ '):
            match = re.fullmatch(r'@@ -\d+(,\d+)? \+\d+(,\d+)? @@.*', line)
            require(match is not None, 'captured diff has a malformed hunk')
            line = '@@ -N' + (match[1] or ',1') + ' +N' + (match[2] or ',1') + ' @@'
        result.append(line)
    return result


def control_binding(module, index):
    row = module.controls()[index]
    source = expected_identity(module)['tested_source_sha']
    paths = module.patch_paths(row)
    directory = module.OUT / 'controls' / str(index)
    application = load(directory / 'application.json')
    require(application['applied'] is True and application['source_sha'] == source, 'control application is not applied/source-bound')
    require(application['patch'] == row['patch'] and application['patch_sha256'] == sha(module.HOME / row['patch']),
            'application patch identity differs')
    require(set(application['files']) == set(paths) and all(re.fullmatch('[0-9a-f]{64}', digest) for digest in application['files'].values()),
            'application file set/digests differ from original patch paths')
    changed = (directory / 'changed.stdout.log').read_text().splitlines()
    require(collections.Counter(changed) == collections.Counter(paths), 'recorded changed-path set differs')
    captured = (directory / 'diff.stdout.log').read_text()
    captured_paths = re.findall(r'^\+\+\+ b/(\S+)$', captured, re.M)
    require(collections.Counter(captured_paths) == collections.Counter(paths) and set(captured_paths) <= PRODUCTION,
            'captured diff changes a non-production or unexpected path')
    require(normalized_patch(captured) == normalized_patch((module.HOME / row['patch']).read_text()),
            'captured diff does not equal the original patch')
    ledger = command_ledger(module.OUT)
    records = {}
    for step in ('apply-check', 'apply', 'changed', 'diff', 'restore'):
        matches = [r for r in ledger if r.get('artifact') == f'controls/{index}/{step}']
        require(len(matches) == 1 and matches[0]['exit_code'] == 0, f'control {step} did not finish exactly once')
        require((directory / f'{step}.stderr.log').read_text() == '', f'control {step} has unexpected stderr')
        records[step] = matches[0]
    original_patch = str(module.RECORDED_HOME / row['patch'])
    expected_argv = {'apply-check': ['git', 'apply', '--check', original_patch], 'apply': ['git', 'apply', original_patch],
                     'changed': ['git', 'diff', '--name-only'], 'diff': ['git', 'diff', '--binary'],
                     'restore': ['git', 'restore', '--source=' + source, '--worktree', '--', *paths]}
    require(all(records[step]['argv'] == argv for step, argv in expected_argv.items()), 'control application/restore command differs')
    require(all(records[a]['ended'] <= records[b]['started'] for a, b in zip(
        ('apply-check', 'apply', 'changed'), ('apply', 'changed', 'diff'))), 'control application command order differs')
    for ordinal in range(len(row['tests'])):
        baseline = load(module.OUT / f'runs/control-{index}-baseline-{ordinal}/command.json')
        mutant = load(module.OUT / f'runs/control-{index}-mutant-{ordinal}/command.json')
        require(baseline['ended'] < records['apply-check']['started'], 'named baseline follows patch application')
        require(records['diff']['ended'] <= mutant['started'] < mutant['ended'] <= records['restore']['started'],
                'control restore boundary is out of order')
    return dict(patch=row['patch'], patch_sha256=application['patch_sha256'], application=application,
                captured_diff_sha256=sha(directory / 'diff.stdout.log'), paths=paths,
                apply_started=records['apply-check']['started'], restore_ended=records['restore']['ended'])


def lifecycle_binding(module):
    work = module.OUT
    expected = expected_identity(module)
    source, orchestration = expected['tested_source_sha'], expected['orchestration_sha']
    require(load(work / 'identities.json') == expected, 'retained run identity differs')
    checks = [json.loads(line) for line in (work / 'source-checks.jsonl').read_text().splitlines()]
    statuses = [json.loads(line) for line in (work / 'source-status.jsonl').read_text().splitlines()]
    require(checks and all(row['clean'] is True and row['sha'] == source for row in checks), 'source checks are not clean and source-bound')
    require(statuses and all(row['exit_code'] == 0 and row['output'] == '' for row in statuses), 'source status records are not clean')
    require(checks == sorted(checks, key=lambda row: row['at']), 'source check chronology differs')
    ledger = command_ledger(work)
    source_heads = [row for row in ledger if row.get('artifact') == 'source/head']
    source_status = [row for row in ledger if row.get('artifact') == 'source/status']
    commits = [row for row in ledger if row.get('artifact') == 'source/commit']
    require(len(source_heads) == len(source_status) == len(commits) == len(checks), 'source check command coverage differs')
    for head, status, commit, check in zip(source_heads, source_status, commits, checks):
        require(head['exit_code'] == status['exit_code'] == commit['exit_code'] == 0
                and head['ended'] <= status['started'] < status['ended'] <= commit['started'] < commit['ended'] <= check['at']
                and head['argv'] == ['git', 'rev-parse', 'HEAD']
                and status['argv'] == ['git', 'status', '--porcelain=v1', '--untracked-files=all']
                and commit['argv'] == ['git', 'show', '-s', '--format=fuller', 'HEAD']
                and any(row['at'] == status['started'] for row in statuses), 'source check command boundary differs')
    require((work / 'source/head.stdout.log').read_text().strip() == source
            and (work / 'source/status.stdout.log').read_text() == ''
            and (work / 'source/commit.stdout.log').read_text().startswith('commit ' + source), 'final source output is not clean/source-bound')
    require((work / 'orchestration/head.stdout.log').read_text().strip() == orchestration
            and (work / 'orchestration/status.stdout.log').read_text() == '', 'orchestration output identity differs')
    for identifier, mode, _, _ in invocations(module):
        command = load(work / 'runs' / identifier / 'command.json')
        entries = [row for row in ledger if row.get('id') == identifier]
        require(len(entries) == 1 and entries[0]['argv'] == command['argv'] and entries[0]['exit_code'] == command['exit_code']
                and entries[0]['source_sha'] == source and entries[0]['started'] == command['started']
                and command['ended'] <= entries[0]['ended'], 'commands.jsonl disagrees with invocation command metadata')
        if mode != 'mutant':
            require(any(row['at'] <= command['started'] for row in checks), 'unmutated command lacks prior clean-source check')
    start = [row for row in ledger if row.get('artifact') == 'docker/start']
    stop = [row for row in ledger if row.get('artifact') == 'docker/stop']
    cleanup = load(work / 'cleanup.json')
    require(cleanup['ok'] is True and len(start) == len(stop) == 1 and start[0]['exit_code'] == stop[0]['exit_code'] == 0
            and start[0]['argv'] == ['bash', 'bazel/tools/test-docker.sh', 'start']
            and stop[0]['argv'] == ['bash', 'bazel/tools/test-docker.sh', 'stop']
            and (work / 'docker/start-attempted').is_file()
            and checks[-1]['at'] <= stop[0]['started'] < stop[0]['ended'] <= cleanup['at'],
            'final source/Docker cleanup did not succeed')
    controls = [control_binding(module, index) for index in range(6)]
    require(all(load(work / 'runs' / identifier / 'command.json')['ended'] < controls[0]['apply_started']
                for identifier, mode, _, _ in invocations(module) if mode != 'mutant'),
            'an unmutated invocation overlaps a mutation interval')
    inventory_command = load(work / 'runs/inventory/command.json')
    baseline_command = load(work / 'runs/baseline/command.json')
    require(inventory_command['ended'] < controls[0]['apply_started'],
            'compiled inventory overlaps a mutation interval')
    require(inventory_command['ended'] < baseline_command['started']
            and all(baseline_command['ended'] < load(work / 'runs' / identifier / 'command.json')['started']
                    for identifier, mode, _, _ in invocations(module) if mode == 'named'),
            'compiled inventory/complete baseline/named chronology differs')
    for index, control in enumerate(controls):
        next_apply = controls[index + 1]['apply_started'] if index < 5 else stop[0]['started']
        previous_restore = controls[index - 1]['restore_ended'] if index else start[0]['ended']
        require(any(control['restore_ended'] <= row['at'] < next_apply for row in checks),
                'control restore lacks a clean-source check before the next mutation or cleanup')
        require(any(previous_restore <= row['at'] <= control['apply_started'] for row in checks),
                'control apply lacks a clean-source check after the preceding restore')
        if index:
            require(previous_restore < control['apply_started'], 'control mutation intervals overlap')
    require(not (work / 'active-control.json').exists(), 'final active-control record was not cleared')
    return dict(source_checks=len(checks), clean_statuses=len(statuses), controls=controls, cleanup=cleanup)


def codec_subcases(module, identifier):
    directory = module.OUT / 'runs' / identifier
    for attempt in load(directory / 'attempts.json'):
        xml = ET.parse(directory / attempt['directory'] / 'test.xml').getroot()
        for suffix in module.SUBCASES[module.SEEDS[4]]:
            name = module.SEEDS[4] + '/' + suffix
            case = next((case for case in xml.iter('testcase') if case.get('name') == name), None)
            require(case is not None, 'a required subcase is missing')
            text = ''.join(failure.text or '' for failure in case.findall('failure'))
            require(re.search(r'restored_through \d+ is above the tail \d+', text)
                    and ('catch-up answer failed' in text or 'was not taken:' in text)
                    and re.search(r'the restored quiet tail (?:was not answered: context deadline exceeded|.*was not taken:)', text),
                    'codec subcase lacks its explicit diagnostic and failed-answer path')


def qualify(module):
    result = dict(qualified=False, stage='identity', outcomes={})
    code = 1
    try:
        result.update(expected_identity(module))
        result['stage'] = 'controls'
        module.controls()
        rows = invocations(module)
        result['stage'] = 'exact-command-mode'
        module.invocation_mode('inventory', 'inventory')
        for identifier, mode, _, name in rows:
            module.invocation_mode(identifier, mode, name)
        result['stage'] = 'source-and-lifecycle'
        result['lifecycle'] = lifecycle_binding(module)
        result['stage'] = 'compiled-graph'
        result['graph'] = graph_binding(module)
        result['stage'] = 'inventory-bep'
        result['inventory_binding'] = bep_binding(module, 'inventory', [module.INVENTORY])
        result['stage'] = 'inventory'
        compiled_deal = sha(module.OUT / 'compiled-deal.json')
        module.inventory()
        require(sha(module.OUT / 'compiled-deal.json') == compiled_deal,
                'recorded compiled deal differs from freshly inspected partition')
        for identifier, mode, index, name in rows:
            result['stage'] = identifier
            targets = module.state()[mode] if mode in ('baseline', 'reached') else [module.state()['labels'][name]]
            provenance = bep_binding(module, identifier, targets, mutant=mode == 'mutant')
            status = module.inspect(identifier, mode, index, name)
            verdict = load(module.OUT / 'runs' / identifier / 'qualification.json')
            result['outcomes'][identifier] = dict(exit_code=status, qualification=verdict, invocation_binding=provenance)
            require(status == 0, verdict.get('reason', 'inspector refused without a reason'))
            if mode == 'baseline':
                require(set(module.SEEDS) <= set(verdict['cases']), 'complete baseline omits a required seed')
            if mode == 'mutant' and name == module.SEEDS[4]:
                codec_subcases(module, identifier)
        require(len(result['outcomes']) == len(rows), 'not all required invocations were inspected')
        reached_names = module.binding().get('reached_tests')
        if reached_names is not None:
            covered = set(result['outcomes']['baseline']['qualification']['cases'])
            if 'reached' in result['outcomes']:
                covered.update(result['outcomes']['reached']['qualification']['cases'])
            require(set(reached_names) <= covered, 'complete baselines omit a required reached case')
        result.update(qualified=True, stage='complete', invocations=len(rows),
                      inventory_join_provenance={key: row['qualification'].get('inventory_join')
                                                 for key, row in result['outcomes'].items()
                                                 if key not in ('baseline', 'reached')},
                      scope='Selected-tail and separately declared reached cases at the bound source only. No whole-library, model, matrix or acceptance verdict.')
        code = 0
    except (ValueError, OSError, KeyError, IndexError, TypeError, RuntimeError, ET.ParseError) as error:
        result['reason'] = str(error)
        traceback.print_exc()
    result['exit_code'] = code
    save(module.OUT / 'qualification.json', result)
    print(json.dumps(dict(qualified=result['qualified'], exit_code=code,
                          stage=result['stage'], reason=result.get('reason')), sort_keys=True))
    return code

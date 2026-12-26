#!/usr/bin/env python3
import collections
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shlex
import shutil
import subprocess
import sys
import time
from urllib.parse import unquote, urlsplit
import xml.etree.ElementTree as ET
sys.dont_write_bytecode = True

HOME = Path(os.environ['PROOF_HOME']).resolve()
OUT = Path(os.environ['PROOF_OUT']).resolve()
ROOT = Path.cwd().resolve()
RECORDED_HOME = HOME
RECORDED_OUT = OUT
RECORDED_ROOT = ROOT
PACKAGE = 'packages/envoy/internal/catchup'
BASE = f'//{PACKAGE}:catchup_natslive_sharded_test'
INVENTORY = BASE + '_shards_test'
PARTS = {f'//{PACKAGE}:catchup_natslive_collection_cycles_test': 'TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations'}
BRANCH = 'refs/heads/scratch/infra-9024-selected-tail-proof-20261225'
SEEDS = [
    'TestAQuietContextsTailIgnoresOtherSessionsMail',
    'TestAnActivatedTailNamesOnlyItsOwnMailbox',
    'TestAnUnactivatedTailFindsASiblingsCopy',
    'TestAnEmptyMailboxTailIsZeroAndStartsNoRead',
    'TestARestoredQuietTailNamesItsMailboxBelowTheRestoreBoundary',
    'TestARestoredBoundaryAboveTheCapturedTailAnswersUnavailable',
    'TestOldestOwedTakesNoActivationOfAnotherMailboxStream',
    'TestAFramesAnswerKeepsACopyHiddenByAnOlderNewestItem',
    'TestAQuietFramesAnswersGapUsesTheCapturedStreamTail',
    'TestAReadWhoseCapturedTailIsOlderNamesThatTailAndLosesNoCopy',
    'TestAFramesReadRecapturesATailBelowItsStart',
    'TestAFramesReadWithAPersistentlyLowTailReleasesItsQueueReader',
    'TestAFramesReadResetsAReplacedStartBeforeComparingItsCapture',
    'TestAReplayAboveItsCaptureIsRetryable',
]
CONTROL_TESTS = {
    'control-captured-tail.patch': SEEDS[0:1] + SEEDS[3:4],
    'control-all-session-mailboxes.patch': SEEDS[1:2],
    'control-own-mailbox-only.patch': SEEDS[2:3],
    'control-codec-tail-bound.patch': SEEDS[4:5],
    'control-no-restore-bound.patch': SEEDS[5:6],
    'control-old-stream-activation.patch': SEEDS[6:7],
}
SUBCASES = {
    SEEDS[2]: ['not_activated', 'another_mailbox_identity', 'another_registration_sequence', 'another_registration_stream'],
    SEEDS[4]: ['one_kept_marker', 'no_kept_item'],
}
VALUE_ERRORS = {
    SEEDS[0]: r"the quiet context's tail is \d+, want its newest item \d+",
    SEEDS[1]: r'the activated tail is \d+, want its own newest item \d+',
    SEEDS[2]: r"the tail is \d+, want the sibling's newest item \d+",
    SEEDS[3]: r"the empty mailboxes' tail with activated=(?:true|false) is \d+, want 0",
    SEEDS[5]: r'a restore boundary above the captured tail answered .*want unavailable',
    SEEDS[6]: r"the restored context owes \d+ s, want \d+ s from its sibling's older copy \d+, not its own newer copy \d+",
}

REQUALIFIED_INVENTORY = None
REQUALIFIED_BASELINE = None
REQUALIFIED_NAMED = set()


def invocation_mode(identifier, mode, name=None):
    held = state()
    row = load(OUT / 'runs' / identifier / 'command.json')
    source_sha, orchestration_sha = binding()['source_sha'], os.environ['GITHUB_SHA']
    require(row.get('source_sha') == source_sha and row.get('orchestration_sha') == orchestration_sha,
            'command source/orchestration binding differs')
    prefix = [
        'bazel', 'test', '--config=ci', '--remote_download_minimal', '--jobs=64',
        '--nocache_test_results', f'--build_metadata=COMMIT_SHA={source_sha}',
        f'--build_metadata=ORCHESTRATION_SHA={orchestration_sha}',
        '--build_metadata=REPO_URL=https://github.com/cybermonklabs/legion',
        '--build_tests_only', '--test_tag_filters=-manual', '--test_size_filters=small',
        '--test_timeout=60,300,900,4200', '--nozip_undeclared_test_outputs',
        f'--build_event_json_file={RECORDED_OUT}/runs/{identifier}/bep.json',
        f'--execution_log_compact_file={RECORDED_OUT}/runs/{identifier}/exec.binpb.zst',
    ]
    if mode == 'inventory':
        expected, recognized = prefix + [INVENTORY], 'inventory'
    elif mode in ('baseline', 'reached'):
        expected, recognized = prefix + held[mode], 'complete'
    else:
        require(mode in ('named', 'mutant') and name in held['labels'], 'unknown named inspection mode or case')
        expected = prefix + [held['labels'][name], f'--test_arg=-test.run=^{name}$', '--test_arg=-test.count=1']
        recognized = 'filtered'
    require(row['argv'] == expected, 'recorded argv differs from the exact authorized invocation')
    return recognized


def inventory_evidence(identifier, mode, name, label, reports, held, pending):
    recognized = invocation_mode(identifier, mode, name)
    declared = list(reports.rglob('declared-tests.txt'))
    shard = list(reports.rglob('shard-tests.txt'))
    ledgers = list(reports.rglob('casecap/go-*.jsonl'))
    if recognized == 'complete':
        require(len(declared) == len(shard) == len(ledgers) == 1, 'compiled inventories or completed Go case ledger are missing')
        require(declared[0].read_text().splitlines() == held['source_names'], 'actual compiled declarations changed')
        require(shard[0].read_text().splitlines() == held['deal'][label], 'actual compiled shard deal changed')
        pending[label] = dict(
            declared_path=str(declared[0].relative_to(OUT)), declared_sha256=digest(declared[0]),
            shard_path=str(shard[0].relative_to(OUT)), shard_sha256=digest(shard[0]))
    else:
        require(recognized == 'filtered', 'unknown inventory evidence mode')
        require(not declared and not shard, 'filtered invocation unexpectedly has local inventory files')
        require(len(ledgers) == 1, 'completed Go case ledger is missing or repeated')
        joined = REQUALIFIED_BASELINE['inventories'].get(label)
        require(joined is not None, 'qualified complete-baseline inventory for the public label is missing')
        declared_path, shard_path = OUT / joined['declared_path'], OUT / joined['shard_path']
        require(digest(declared_path) == joined['declared_sha256'] and digest(shard_path) == joined['shard_sha256'],
                'qualified complete-baseline inventory changed after qualification')
        declared_names, shard_names = declared_path.read_text().splitlines(), shard_path.read_text().splitlines()
        require(declared_names == held['source_names'] and shard_names == held['deal'][label],
                'joined baseline inventory disagrees with compiled deal')
        require(name in declared_names and name in shard_names,
                'selected test is absent from joined compiled declarations or shard deal')
        pending[label] = joined
    return ledgers


def binary_args(args, inner):
    at = args.index('$(rootpath :' + inner.partition(':')[2] + ')')
    require(not any(word.startswith(('-test.run', '-test.skip')) for word in args[:at]), 'a test filter stands before the compiled binary')
    return args[at + 1:]


def shard_args():
    return ['-test.paniconexit0'] + (['-test.skip', '^(' + '|'.join(PARTS.values()) + ')$$'] if PARTS else [])


def part_args(name):
    return ['-test.paniconexit0', '-test.run', f'^({name})$$']


def target_order(label):
    number = re.search(r'_shard_([0-9]+)$', label)
    return int(number[1]) if number else 1, label


def require(condition, message):
    if not condition:
        raise ValueError(message)


def load(path):
    return json.loads(Path(path).read_text())


def save(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def append(path, value):
    with Path(path).open('a') as stream:
        stream.write(json.dumps(value, sort_keys=True) + '\n')


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def binding():
    return load(HOME / 'binding.json')


def state():
    return load(OUT / 'state.json')


def ledger(argv, code, started, **more):
    append(OUT / 'commands.jsonl', dict(argv=argv, shell=shlex.join(argv), cwd=str(ROOT),
                                      exit_code=code, started=started, ended=time.time()) | more)


def command(argv, stem, check=True, cwd=None, env=None):
    started = time.time()
    result = subprocess.run(argv, cwd=cwd, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    path = OUT / stem
    path.parent.mkdir(parents=True, exist_ok=True)
    path.with_suffix('.stdout.log').write_text(result.stdout)
    path.with_suffix('.stderr.log').write_text(result.stderr)
    ledger(argv, result.returncode, started, artifact=stem, cwd=str(cwd or ROOT))
    if argv[:3] == ['git', 'status', '--porcelain=v1']:
        append(OUT / 'source-status.jsonl', dict(at=started, output=result.stdout, exit_code=result.returncode))
    require(not check or result.returncode == 0, f'{shlex.join(argv)} exited {result.returncode}')
    return result


def source():
    expected = binding()['source_sha']
    head = command(['git', 'rev-parse', 'HEAD'], 'source/head').stdout.strip()
    status = command(['git', 'status', '--porcelain=v1', '--untracked-files=all'], 'source/status').stdout
    require(head == expected, f'tested checkout is {head}, expected {expected}')
    require(not status, 'tested checkout has changed or untracked inputs')
    command(['git', 'show', '-s', '--format=fuller', 'HEAD'], 'source/commit')
    append(OUT / 'source-checks.jsonl', dict(sha=head, clean=True, at=time.time()))


def controls():
    expected = binding()['control_packet']['manifest_sha256']
    require(digest(HOME / 'manifest.json') == expected, 'original manifest digest differs from the binding')
    manifest = load(HOME / 'manifest.json')
    rows = manifest['controls']
    require(len(rows) == 6 and len(manifest['files']) == 19, 'corrected packet must declare six controls and 19 files')
    require([Path(row['patch']).name for row in rows] == list(CONTROL_TESTS), 'manifest control order differs')
    files = {row['path']: row for row in manifest['files']}
    for row in rows:
        path = PurePosixPath(row['patch'])
        require(path.parts == ('controls', path.name) and path.name in CONTROL_TESTS, 'unexpected control patch path')
        require(row['tests'] == CONTROL_TESTS[path.name] and row['expected_exit'] == 1, 'original control selection differs')
        file = HOME / path
        identity = files[row['patch']]
        require(file.stat().st_size == identity['bytes'] and digest(file) == identity['sha256'], f'original patch changed: {path}')
    return rows


def bind():
    OUT.mkdir(parents=True, exist_ok=True)
    require(os.environ.get('GITHUB_EVENT_NAME') == 'push' and os.environ.get('GITHUB_REF') == BRANCH, 'only the authorized scratch push may measure this source')
    event = load(os.environ['GITHUB_EVENT_PATH'])
    sha = os.environ['GITHUB_SHA']
    require(re.fullmatch('[0-9a-f]{40}', sha) and event['after'] == sha and event['ref'] == BRANCH, 'push and orchestration identities differ')
    require(re.fullmatch('[0-9a-f]{40}', binding()['source_sha']), 'source_sha must be a full commit identity')
    require(sha != binding()['source_sha'], 'orchestration and tested source must have separate commit identities')
    require(len(binding()['reached_tests']) == 5, 'five reached service regressions are required')
    require(command(['git', 'rev-parse', 'HEAD'], 'orchestration/head').stdout.strip() == sha, 'orchestration checkout differs from the push')
    require(not command(['git', 'status', '--porcelain=v1', '--untracked-files=all'], 'orchestration/status').stdout, 'orchestration checkout is not clean')
    controls()
    shutil.copytree(HOME, OUT / 'orchestration', dirs_exist_ok=True)
    shutil.copy2(ROOT / '.github/workflows/infra9024-selected-tail-proof.yaml', OUT / 'orchestration/workflow.yaml')
    save(OUT / 'identities.json', dict(orchestration_sha=sha, tested_source_sha=binding()['source_sha'],
                                      run_id=os.environ['GITHUB_RUN_ID'], run_attempt=os.environ['GITHUB_RUN_ATTEMPT'],
                                      control_packet=binding()['control_packet'], historical_results_reused=False))
    print('source-sha=' + binding()['source_sha'])


def docker_start():
    source()
    (OUT / 'docker').mkdir(parents=True, exist_ok=True)
    (OUT / 'docker/start-attempted').touch()
    result = command(['bash', 'bazel/tools/test-docker.sh', 'start'], 'docker/start', check=False)
    require(result.returncode == 0, 'isolated test Docker did not start')
    settings = dict(line.split('=', 1) for line in result.stdout.splitlines() if '=' in line)
    require(set(settings) == {'LEGION_TEST_DOCKER_HOST', 'LEGION_TEST_NET_CGROUP'}, 'isolated Docker returned empty or unexpected settings')
    require(result.stdout.endswith('\n'), 'isolated Docker settings lack a final newline')
    require(settings['LEGION_TEST_DOCKER_HOST'] == f"unix://{os.environ['RUNNER_TEMP']}/legion-test-docker/docker.sock" and settings['LEGION_TEST_NET_CGROUP'].endswith('/legion-test-net/tests'), 'isolated Docker settings differ from the existing isolation')
    with Path(os.environ['GITHUB_ENV']).open('a') as env:
        env.write(result.stdout)
    with (Path.home() / '.bazelrc').open('a') as rc:
        rc.write('build --sandbox_writable_path=/sys/fs/cgroup' + settings['LEGION_TEST_NET_CGROUP'] + '\n')


def command_begin(identifier, argv):
    require(re.fullmatch('[a-z0-9-]+', identifier), 'invalid command identifier')
    directory = OUT / 'runs' / identifier
    directory.mkdir(parents=True)
    save(directory / 'command.json', dict(argv=['bazel', *argv], started=time.time(), exit_code=None,
                                           source_sha=binding()['source_sha'], orchestration_sha=os.environ['GITHUB_SHA']))


def command_end(identifier, code):
    path = OUT / 'runs' / identifier / 'command.json'
    row = load(path)
    row.update(exit_code=int(code), ended=time.time())
    save(path, row)
    ledger(row['argv'], int(code), row['started'], id=identifier, source_sha=row['source_sha'])


def graph():
    require(load(OUT / 'runs/graph/command.json')['exit_code'] == 0, 'Bazel did not resolve the tested source graph')
    records = [json.loads(line) for line in (OUT / 'runs/graph/stdout.log').read_text().splitlines() if line.strip()]
    rules = {row['rule']['name']: row['rule'] for row in records if row.get('type') == 'RULE'}
    require(BASE in rules and INVENTORY in rules, 'public baseline or compiled inventory target is missing')

    def attrs(label):
        return {value['name']: value for value in rules[label].get('attribute', [])}

    def strings(label, key):
        return attrs(label).get(key, {}).get('stringListValue', [])

    inv_args = strings(INVENTORY, 'args')
    require(len(inv_args) == 2 and inv_args[1].isdigit(), 'compiled inventory does not declare one binary and shard count')
    count = int(inv_args[1])
    require(count >= 2, 'compiled inventory shard count is invalid')
    inner = re.fullmatch(r'\$\(rootpath (:[^ )]+|//[^ )]+)\)', inv_args[0])
    require(inner is not None, 'compiled inventory does not name its inner binary')
    inner = inner[1]
    inner = f'//{PACKAGE}{inner}' if inner.startswith(':') else inner
    require(inner in rules, 'compiled inventory inner binary is absent from the tested graph')
    public = {}
    for index in range(count):
        label = BASE if index == 0 else f'{BASE}_shard_{index + 1}'
        require(label in rules and rules[label]['ruleClass'] == 'sh_test', f'public shard is missing: {label}')
        args = strings(label, 'args')
        require('--shard' in args, f'public shard has no wrapper deal: {label}')
        at = args.index('--shard')
        require(args[at + 1:at + 3] == [str(index), str(count)], f'public shard has the wrong deal: {label}')
        require('--tagged' in args and args[args.index('--tagged') + 2] == 'natslive', f'public shard has another tag selector: {label}')
        require(args[0] == '60' and 'deadline:60' in strings(label, 'tags'), f'public shard deadline differs: {label}')
        require({'requires-docker', 'requires-network', 'no-remote-exec'} <= set(strings(label, 'tags')), f'public shard lost Docker isolation: {label}')
        require(any('ci_nats_2_15_4_alpine' in tag for tag in strings(label, 'tags')), f'public shard lost its image input: {label}')
        require(binary_args(args, inner) == shard_args(), f'public shard filters other cases than the parts own: {label}')
        require(attrs(label)['size']['stringValue'] == 'small' and attrs(label)['timeout']['stringValue'] == 'short', f'public shard budget differs: {label}')
        public[str(index + 1)] = label
    for label, name in PARTS.items():
        require(label in rules and rules[label]['ruleClass'] == 'sh_test', f'part target is missing: {label}')
        args, tags = strings(label, 'args'), strings(label, 'tags')
        require('--shard' not in args and '--tagged' not in args and binary_args(args, inner) == part_args(name),
                f'part target runs other cases than its own: {label}')
        require(args[0] == '60' and 'deadline:60' in tags and {'requires-docker', 'requires-network', 'no-remote-exec'} <= set(tags)
                and any('ci_nats_2_15_4_alpine' in tag for tag in tags), f'part target deadline, isolation or image differs: {label}')
        require(attrs(label)['size']['stringValue'] == 'small' and attrs(label)['timeout']['stringValue'] == 'short', f'part target budget differs: {label}')
    runners = {label for label in rules if inner in strings(label, 'data')}
    require(runners == {INVENTORY, *public.values(), *PARTS}, 'a target beside the shards and the parts runs the compiled binary')
    require('natslive' in strings(inner, 'gotags'), 'compiled inner lacks natslive')
    require(not strings(inner, 'embedsrcs'), 'compiled inner unexpectedly embeds data as source')
    sys.path[:0] = [str(ROOT / 'bazel/go'), str(ROOT / 'bazel')]
    import go_name_lists as names
    from go_build_tags import LISTED, decode_stream, go_environment
    module = ROOT / 'packages/envoy'
    listing = command(['go', 'list', '-e', '-find', '-json=Dir,' + ','.join(LISTED),
                       '-tags', ','.join(strings(inner, 'gotags')), './internal/catchup'],
                      'source/go-list', cwd=module,
                      env=go_environment() | dict(GOOS='linux', GOARCH='amd64', CGO_ENABLED='1',
                                                  GOPROXY='off', GOTOOLCHAIN='local'))
    built = {str((Path(package['Dir']) / name).resolve())
             for package in decode_stream(listing.stdout) for field in LISTED for name in package.get(field) or []}
    listed = []
    tagged = []
    seen_labels = set()

    def sources(label):
        require(label not in seen_labels, f'repeated embedded source target: {label}')
        seen_labels.add(label)
        for embedded in strings(label, 'embed'):
            yield from sources(embedded)
        yield from strings(label, 'srcs')

    for label in sources(inner):
        require(label.startswith('//'), f'non-local compiled test source: {label}')
        package, _, name = label[2:].partition(':')
        path = ROOT / package / name
        if str(path.resolve()) not in built:
            continue
        text = path.read_text()
        tests = names.tests_of(names.go_code_only(text))
        header = text.split('package ', 1)[0]
        constraint = names.GO_BUILD_LINE.search(header)
        for offset, name in tests:
            listed.append(dict(name=name, file=str(path.relative_to(ROOT)), line=text[:offset].count('\n') + 1))
            if constraint and constraint[1].strip() == 'natslive':
                tagged.append(name)
    require(listed and len({row['name'] for row in listed}) == len(listed), 'source inventory is empty or has repeated tests')
    require(set(SEEDS) <= set(tagged), 'a required baseline test is missing, renamed or not natslive')
    save(OUT / 'source-declarations.json', listed)
    save(OUT / 'compiled-source-files.json', sorted(built))
    save(OUT / 'state.json', dict(shards=count, public=public, parts=PARTS, source_names=[row['name'] for row in listed], tagged_names=tagged))


def testlogs():
    path = OUT / 'runs/testlogs'
    require(load(path / 'command.json')['exit_code'] == 0, 'Bazel testlogs path is unavailable')
    answer = (path / 'stdout.log').read_text().strip()
    require(Path(answer).is_absolute() and '\n' not in answer, 'Bazel returned no exact testlogs path')
    (OUT / 'testlogs-path').write_text(answer + '\n')


def events(path):
    rows = []
    lines = path.read_text().splitlines(keepends=True)
    for index, line in enumerate(lines):
        try:
            rows.append(json.loads(line))
        except json.JSONDecodeError:
            require(index == len(lines) - 1 and not line.endswith('\n'), 'BEP has an invalid complete event')
    return rows


def copy_report(source, destination):
    destination = Path(destination)
    destination.unlink(missing_ok=True)
    return shutil.copyfile(source, destination)


def collect(identifier):
    directory = OUT / 'runs' / identifier
    if (directory / 'attempts.json').is_file():
        return
    if not (directory / 'bep.json').is_file() or not (OUT / 'testlogs-path').is_file():
        return
    testlogs = Path((OUT / 'testlogs-path').read_text().strip()).resolve()
    xml_index = {}
    attempts = []
    for event in events(directory / 'bep.json'):
        if 'testResult' not in event:
            continue
        identity, result = event['id']['testResult'], event['testResult']
        label = identity['label']
        package, sep, target = label.removeprefix('//').partition(':')
        relative = PurePosixPath(package) / target
        require(label.startswith('//') and sep and target and not relative.is_absolute() and '..' not in relative.parts, 'BEP names an invalid test output path')
        suffix = f"run-{identity.get('run', 1)}-shard-{identity.get('shard', 1)}-attempt-{identity.get('attempt', 1)}"
        destination = directory / 'reports' / relative / suffix
        destination.mkdir(parents=True, exist_ok=True)
        origin = (testlogs / relative).resolve()
        require(origin.is_relative_to(testlogs), 'BEP output escapes Bazel testlogs')
        copied = []
        for output in result.get('testActionOutput', []):
            parsed = urlsplit(output.get('uri', ''))
            if parsed.scheme != 'file' or parsed.netloc:
                continue
            source_path = Path(unquote(parsed.path)).resolve()
            if not source_path.is_relative_to(origin) or not source_path.is_file():
                continue
            target_path = destination / source_path.relative_to(origin)
            target_path.parent.mkdir(parents=True, exist_ok=True)
            copy_report(source_path, target_path)
            copied.append(str(target_path.relative_to(directory)))
            if output.get('name') in ('test.log', 'test.xml') and target_path != destination / output['name']:
                copy_report(source_path, destination / output['name'])
            if output.get('name') == 'test.xml':
                xml_index[output['uri']] = str(target_path.relative_to(directory))
        if (origin / 'test.outputs').is_dir():
            outputs = destination / 'test.outputs'
            shutil.copytree(origin / 'test.outputs', outputs, dirs_exist_ok=True, copy_function=copy_report)
        attempts.append(dict(identity=identity, result=result, reports=copied, directory=str(destination.relative_to(directory))))
    save(directory / 'attempts.json', attempts)
    save(directory / 'test-xml-index.json', xml_index)


def reached_targets(held, names):
    require(names and len(set(names)) == len(names) and set(names) <= set(held['tagged_names']),
            'reached tests are missing, repeated or not natslive')
    selected = set(held['baseline'])
    return sorted({held['labels'][name] for name in names} - selected,
                  key=target_order)


def owned_by_parts(held, labels):
    require(set(held['parts'].values()) <= set(labels) & set(held['tagged_names']), 'a part target names a case the binary lacks')
    return {name: label for label, name in held['parts'].items()}


def owed_cases(held, label):
    if label in held['parts']:
        return {held['parts'][label]}
    return (set(held['deal'][label]) & set(held['tagged_names'])) - set(held['parts'].values())


def inventory():
    global REQUALIFIED_INVENTORY, REQUALIFIED_BASELINE
    REQUALIFIED_INVENTORY = None
    REQUALIFIED_BASELINE = None
    REQUALIFIED_NAMED.clear()
    invocation_mode('inventory', 'inventory')
    directory = OUT / 'runs/inventory'
    row = load(directory / 'command.json')
    require(row['exit_code'] == 0, 'compiled shard inventory failed')
    recorded = load(directory / 'ci-failed-targets.json')
    require(recorded['event_file'] == 'complete' and recorded['termination'] == 'exited', 'compiled inventory BEP did not finish')
    attempts = load(directory / 'attempts.json')
    require(len(attempts) == 1 and attempts[0]['identity']['label'] == INVENTORY and attempts[0]['result']['status'] == 'PASSED', 'compiled inventory did not finish exactly once')
    require(not attempts[0]['result'].get('cachedLocally') and not attempts[0]['result'].get('executionInfo', {}).get('cachedRemotely'), 'compiled inventory reused a cached result')
    log = (directory / attempts[0]['directory'] / 'test.log').read_text()
    held = state()
    count = held['shards']
    deal = {number: [] for number in range(1, count + 1)}
    for shard, name in re.findall(r'^shard-partition-check: deal ([1-9][0-9]*) (\S+)$', log, re.M):
        require(int(shard) in deal, 'compiled inventory lists an unknown shard')
        deal[int(shard)].append(name)
    require(f"each of the {len(held['source_names'])} tests runs in exactly one of the {count} shards" in log, 'compiled inventory lacks its complete partition verdict')
    for number, names in deal.items():
        require(names == held['source_names'][number - 1::count], f'compiled/source declaration deal differs in shard {number}')
    require(sum(map(len, deal.values())) == len(held['source_names']), 'compiled inventory lost a test')
    labels = {}
    for number, names in deal.items():
        for name in names:
            require(name not in labels, f'compiled inventory repeated {name}')
            labels[name] = held['public'][str(number)]
    labels.update(owned_by_parts(held, labels))
    baseline = sorted({labels[name] for name in SEEDS}, key=target_order)
    save(OUT / 'required-baseline-cases.json', [dict(name=name, label=labels[name]) for name in SEEDS])
    held.update(labels=labels, baseline=baseline, deal={held['public'][str(number)]: names for number, names in deal.items()})
    reached_names = binding().get('reached_tests')
    if reached_names is not None:
        held['reached'] = reached_targets(held, reached_names)
        save(OUT / 'required-reached-cases.json',
             [dict(name=name, label=labels[name]) for name in reached_names])
        (OUT / 'reached-targets.txt').write_text(''.join(label + '\n' for label in held['reached']))
    save(OUT / 'state.json', held)
    save(OUT / 'compiled-deal.json', dict(shards=count, declared=held['source_names'], deal=held['deal']))
    (OUT / 'baseline-targets.txt').write_text(''.join(label + '\n' for label in baseline))
    selected = [dict(patch=row['patch'], intended_failure=row['intended_failure'],
        tests=[dict(name=name, label=labels[name], selector=f'^{name}$') for name in row['tests']]) for row in controls()]
    save(OUT / 'control-selections.json', selected)
    for index, row in enumerate(selected):
        (OUT / f'control-{index}-selections.tsv').write_text(''.join(
            f"{ordinal}\t{test['name']}\t{test['label']}\n" for ordinal, test in enumerate(row['tests'])))
    REQUALIFIED_INVENTORY = dict(
        source_sha=binding()['source_sha'], orchestration_sha=os.environ['GITHUB_SHA'],
        state_sha256=digest(OUT / 'state.json'), compiled_deal_sha256=digest(OUT / 'compiled-deal.json'))


def patch_paths(row):
    paths = re.findall(r'^\+\+\+ b/(\S+)$', (HOME / row['patch']).read_text(), re.M)
    allowed = {'packages/envoy/internal/catchup/tail.go', 'packages/envoy/internal/catchup/observed.go', 'packages/envoy/listenerwire/catchup.go'}
    require(paths and set(paths) <= allowed and len(paths) == len(set(paths)), 'control changes an unexpected input')
    return paths


def apply(index):
    source()
    row = controls()[index]
    paths = patch_paths(row)
    directory = OUT / f'controls/{index}'
    directory.mkdir(parents=True, exist_ok=True)
    patch = str(HOME / row['patch'])
    checked = command(['git', 'apply', '--check', patch], f'controls/{index}/apply-check', check=False)
    if checked.returncode:
        save(directory / 'application.json', dict(applied=False, reason='original patch does not apply', source_sha=binding()['source_sha']))
        return 1
    save(OUT / 'active-control.json', dict(index=index, paths=paths, patch=row['patch']))
    applied = command(['git', 'apply', patch], f'controls/{index}/apply', check=False)
    require(applied.returncode == 0, 'original patch application failed after its check')
    changed = command(['git', 'diff', '--name-only'], f'controls/{index}/changed').stdout.splitlines()
    require(set(changed) == set(paths), 'mutation changed inputs outside its original patch')
    command(['git', 'diff', '--binary'], f'controls/{index}/diff')
    save(directory / 'application.json', dict(applied=True, source_sha=binding()['source_sha'], patch=row['patch'],
                                              patch_sha256=digest(patch), files={path: digest(ROOT / path) for path in paths}))
    return 0


def restore():
    active = OUT / 'active-control.json'
    if active.is_file():
        row = load(active)
        command(['git', 'restore', '--source=' + binding()['source_sha'], '--worktree', '--', *row['paths']], f"controls/{row['index']}/restore")
        active.unlink()
    source()


def inspect(identifier, mode, index=None, name=None):
    global REQUALIFIED_BASELINE
    directory = OUT / 'runs' / identifier
    verdict = dict(id=identifier, mode=mode, qualified=False, source_sha=binding()['source_sha'])
    try:
        held = state()
        baseline = mode == 'baseline'
        complete = mode in ('baseline', 'reached')
        require(mode in ('baseline', 'reached', 'named', 'mutant'), 'unknown inspection mode')
        recognized = invocation_mode(identifier, mode, name)
        current = dict(source_sha=binding()['source_sha'], orchestration_sha=os.environ['GITHUB_SHA'],
                       state_sha256=digest(OUT / 'state.json'), compiled_deal_sha256=digest(OUT / 'compiled-deal.json'))
        require(REQUALIFIED_INVENTORY == current, 'compiled partition was not freshly requalified for this source/orchestration')
        if baseline:
            REQUALIFIED_BASELINE = None
            REQUALIFIED_NAMED.clear()
        else:
            require(REQUALIFIED_BASELINE is not None and REQUALIFIED_BASELINE['binding'] == current,
                    'complete baseline was not freshly requalified for this source/orchestration')
            require(digest(OUT / 'runs/baseline/qualification.json') == REQUALIFIED_BASELINE['qualification_sha256'],
                    'fresh complete baseline qualification changed')
        pending_inventories = {}
        if mode == 'mutant':
            ordinal = controls()[index]['tests'].index(name)
            baseline_result = load(OUT / 'runs' / f'control-{index}-baseline-{ordinal}' / 'qualification.json')
            require(baseline_result['qualified'], 'exact named unmutated baseline did not qualify')
            require(f'control-{index}-baseline-{ordinal}' in REQUALIFIED_NAMED,
                    'exact named unmutated baseline was not freshly requalified')
        targets = held[mode] if complete else [held['labels'][name]]
        command_row = load(directory / 'command.json')
        require(command_row['exit_code'] == (3 if mode == 'mutant' else 0), 'Bazel exit is not the expected completed test verdict')
        recorded = load(directory / 'ci-failed-targets.json')
        require(recorded['event_file'] == 'complete' and recorded['termination'] == 'exited'
                and recorded['head_sha'] == binding()['source_sha'] and not recorded['unjudged_targets'],
                'existing CI recorder found incomplete, unbound or unjudged BEP')
        require(not any(row['kind'] == 'build_failure' for row in recorded['failed_targets']),
                'BEP contains a build failure outside the expected value assertion')
        attempts = load(directory / 'attempts.json')
        require(collections.Counter(row['identity']['label'] for row in attempts) == collections.Counter(targets), 'BEP has missing or repeated selected tests')
        bep = events(directory / 'bep.json')
        summaries = {row['id']['testSummary']['label']: row['testSummary'] for row in bep if 'testSummary' in row}
        all_cases = {}
        diagnostics = []
        for attempt in attempts:
            label, result = attempt['identity']['label'], attempt['result']
            require(result.get('testActionOutput'), 'BEP has no retained test outputs')
            require(all(attempt['identity'].get(key, 1) == 1 for key in ('run', 'shard', 'attempt')), 'BEP reports retries or outer Bazel shards')
            wanted_status = 'FAILED' if mode == 'mutant' else 'PASSED'
            require(result['status'] == wanted_status and summaries[label]['overallStatus'] == wanted_status, 'BEP has no completed expected test status')
            require(not result.get('cachedLocally') and not result.get('executionInfo', {}).get('cachedRemotely'), 'behavior run reused a cached result')
            reports = directory / attempt['directory']
            ledgers = inventory_evidence(identifier, mode, name, label, reports, held, pending_inventories)
            records = [json.loads(line) for line in ledgers[0].read_text().splitlines()]
            if mode == 'mutant':
                require(records and not any('complete' in row for row in records), 'failed Go run has no case ledger or an unexpected passing footer')
            else:
                require(records and records[-1] == {'complete': True} and sum('complete' in row for row in records) == 1, 'Go case ledger is incomplete')
                records = records[:-1]
            require(all(set(row) == {'case', 'status', 'seconds'} and isinstance(row['seconds'], (int, float))
                        and 0 <= row['seconds'] <= 60 for row in records), 'Go case ledger has an invalid or over-budget case')
            expected = owed_cases(held, label) if complete else {name}
            require(collections.Counter(row.get('case') for row in records) == collections.Counter(expected), 'Go case ledger names missing or unexpected cases')
            require(all(row['status'] == ('fail' if mode == 'mutant' else 'pass') for row in records), 'Go case ledger has a skipped or unexpected status')
            xml = ET.parse(reports / 'test.xml').getroot()
            require(xml.tag == 'testsuites', 'test.xml is not a Go runner report')
            cases = {}
            for case in xml.iter('testcase'):
                case_name = case.get('name')
                require(case_name and case_name not in cases, 'test.xml has an unnamed or repeated case')
                require(case.find('skipped') is None and case.find('error') is None, 'test.xml has a skip or setup error')
                cases[case_name] = case
            require({case for case in cases if '/' not in case} == expected, 'test.xml omits or adds a selected top-level test')
            require(all(case.split('/', 1)[0] in expected for case in cases), 'test.xml has a case outside the selection')
            if mode != 'mutant':
                require(all(case.find('failure') is None for case in cases.values()), 'baseline XML has a failed assertion')
            else:
                failed_cases = {case_name: case for case_name, case in cases.items() if case.find('failure') is not None}
                leaf_failures = [case for case_name, case in failed_cases.items()
                                 if not any(child.startswith(case_name + '/') for child in failed_cases)]
                failure_texts = [''.join(failure.itertext()) for case in leaf_failures for failure in case.findall('failure')]
                require(failure_texts, 'mutant XML has no assertion diagnostic')
                for failure_text in failure_texts:
                    pattern = (r'the restored quiet tail (?:was not answered: context deadline exceeded|.*was not taken:)'
                               if name == SEEDS[4] else VALUE_ERRORS[name])
                    allowed = re.search(pattern, failure_text) is not None
                    if name == SEEDS[0]:
                        allowed = allowed or 'the ten quiet heartbeats started ' in failure_text or 'the quiet heartbeats moved the position ' in failure_text
                    require(allowed, 'mutant XML contains a failure outside the intended assertion')
                require(cases[name].find('failure') is not None, 'mutant XML has no failure for the exact selected case')
            for selected in expected:
                for suffix in SUBCASES.get(selected, []):
                    require(selected + '/' + suffix in cases, 'a required subcase is missing')
            all_cases.update(cases)
            diagnostics.append((reports / 'test.log').read_text())
        if mode == 'mutant':
            text = '\n'.join(diagnostics)
            if name == SEEDS[4]:
                require(re.search(r'restored_through \d+ is above the tail \d+', text), 'codec mutant has no explicit restored_through codec diagnostic')
                require('catch-up answer failed' in text or 'was not taken:' in text, 'codec failure is not tied to the service answer')
            else:
                require(re.search(VALUE_ERRORS[name], text), 'mutant has no intended value assertion')
            require(not re.search(r'panic:|fatal error:|test timed out|ran past its deadline|testwait: the test binary still runs|no tests to run|with-tools\.sh:.*(?:could not|must start)', text, re.I), 'mutant has a setup, panic or outer timeout diagnostic')
            verdict.update(control=index, test=name, patch=controls()[index]['patch'], patch_sha256=digest(HOME / controls()[index]['patch']))
        if complete:
            verdict['inventory_provenance'] = pending_inventories
        else:
            verdict['inventory_join'] = dict(binding=current, baseline='baseline',
                                             label=held['labels'][name], **pending_inventories[held['labels'][name]])
        verdict['invocation_mode'] = recognized
        verdict.update(qualified=True, cases=sorted(all_cases))
    except (ValueError, OSError, KeyError, ET.ParseError) as error:
        verdict['reason'] = str(error)
    save(directory / 'qualification.json', verdict)
    if verdict['qualified'] and baseline:
        REQUALIFIED_BASELINE = dict(binding=current, inventories=pending_inventories,
                                    qualification_sha256=digest(directory / 'qualification.json'))
    elif verdict['qualified'] and mode == 'named':
        REQUALIFIED_NAMED.add(identifier)
    print(json.dumps(verdict, sort_keys=True))
    return 0 if verdict['qualified'] else 1


def cleanup():
    failed = False
    try:
        restore()
    except (ValueError, OSError) as error:
        save(OUT / 'cleanup-source-error.json', dict(error=str(error)))
        failed = True
    if (OUT / 'docker/start-attempted').is_file():
        log_error = None
        daemon = Path(os.environ['RUNNER_TEMP']) / 'legion-test-docker'
        try:
            for name in ('dockerd.log', 'containerd.log', 'daemon.json', 'containerd.toml'):
                if (daemon / name).is_file():
                    shutil.copy2(daemon / name, OUT / 'docker' / name)
        except OSError as error:
            log_error = str(error)
            save(OUT / 'docker/log-copy-error.json', dict(error=log_error))
        result = command(['bash', 'bazel/tools/test-docker.sh', 'stop'], 'docker/stop', check=False)
        failed = failed or result.returncode != 0 or log_error is not None
    save(OUT / 'cleanup.json', dict(ok=not failed, at=time.time()))
    return int(failed)


def collect_pending():
    for directory in sorted((OUT / 'runs').glob('*')) if (OUT / 'runs').is_dir() else []:
        if directory.is_dir():
            collect(directory.name)
            row = load(directory / 'command.json')
            if row['exit_code'] is None:
                ledger(row['argv'], None, row['started'], id=directory.name, termination='interrupted')
    snapshot = Path(os.environ['RUNNER_TEMP']) / 'ci-build-and-test'
    if snapshot.is_dir():
        shutil.copytree(snapshot, OUT / 'bounded-runner', dirs_exist_ok=True)
    before = Path(os.environ['RUNNER_TEMP']) / 'oom-kills-before'
    if before.is_file():
        command(['bash', '.github/scripts/ci-oom-kills.sh', str(before)], 'oom-kills')
    return result()


def result():
    import evidence
    return evidence.qualify(sys.modules[__name__])


def main():
    action, *args = sys.argv[1:]
    actions = {
        'bind': bind, 'source': source, 'source-sha': lambda: print(binding()['source_sha']),
        'docker-start': docker_start, 'command-begin': lambda: command_begin(args[0], args[1:]),
        'command-end': lambda: command_end(*args), 'graph': graph, 'testlogs': testlogs,
        'inventory-label': lambda: print(INVENTORY), 'inventory': inventory,
        'collect': lambda: collect(args[0]),
        'apply': lambda: apply(int(args[0])), 'restore': restore,
        'cleanup': cleanup, 'collect-pending': collect_pending,
    }
    require(action in actions, 'unknown proof action')
    return actions[action]() or 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except (ValueError, OSError, KeyError, ET.ParseError) as error:
        OUT.mkdir(parents=True, exist_ok=True)
        append(OUT / 'errors.jsonl', dict(action=sys.argv[1:], error=str(error), at=time.time()))
        print('selected-tail proof: ' + str(error), file=sys.stderr)
        sys.exit(1)

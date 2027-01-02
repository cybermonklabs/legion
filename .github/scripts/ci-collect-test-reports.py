import hashlib
import json
import os
import re
import shutil
from pathlib import Path
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from stat import S_ISREG
from urllib.parse import unquote, urlsplit

dest = Path(os.environ['BEP_DIR'])
destination = dest.parent.resolve()
outputs = Path(os.environ['TESTLOGS']).resolve().parents[1]
output_roots = {Path(os.environ['TESTLOGS']).parents[1].parts, outputs.parts}
reports = {'test.log', 'test.xml'}
go_clock = re.compile(r'test[.]outputs/(?:[^/]+[.][^/]+/)?casecap/go-(?:cases|[0-9]+)[.]jsonl')
parity_proof_files = {'test.outputs/record.json', 'test.outputs/logs/dispatch.log'}
DIRECTORY = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


def descend(start, parts, create=False):
    directory = os.dup(start)
    try:
        for part in parts:
            if create:
                try:
                    os.mkdir(part, dir_fd=directory)
                except FileExistsError:
                    pass
            child = os.open(part, DIRECTORY, dir_fd=directory)
            os.close(directory)
            directory = child
    except BaseException:
        os.close(directory)
        raise
    return directory


def discard(name, directory):
    try:
        os.unlink(name, dir_fd=directory)
    except FileNotFoundError:
        pass


def open_directory(start, parts):
    if start is None:
        return None
    try:
        return descend(start, parts)
    except OSError:
        return None


filesystem_root = os.open('/', DIRECTORY)
output_tree = open_directory(filesystem_root, outputs.parts[1:])
artifact_parent = open_directory(filesystem_root, destination.parts[1:])
os.close(filesystem_root)
artifacts = open_directory(artifact_parent, (dest.name,))


def report_key(identity):
    return (identity['label'], *(identity.get(key, 1) for key in ('run', 'shard', 'attempt')))


failed = set()
attempts = []
report_keys = set()
repeated_keys = set()
with (dest / 'bep.json').open() as events:
    for line in events:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            if line.endswith('\n'):
                raise
            print('::warning::Bazel stopped before it wrote the last build event.')
            break
        summary = event.get('testSummary')
        if summary and summary.get('overallStatus') != 'PASSED':
            failed.add(event['id']['testSummary']['label'])
        result = event.get('testResult')
        if result:
            identity = event['id']['testResult']
            key = report_key(identity)
            if key in report_keys:
                repeated_keys.add(key)
            report_keys.add(key)
            attempts.append((identity, result))

retried = {key[:3] for key in report_keys if key[3] != 1}


def parity_source(uri, logs, name, attempt):
    parsed = urlsplit(uri)
    if parsed.scheme != 'file' or parsed.netloc:
        return None
    source = Path(unquote(parsed.path))
    if not source.is_absolute() or '..' in source.parts:
        return None
    relative = next((source.parts[len(root):] for root in output_roots if source.parts[:len(root)] == root), ())
    rest = Path(name).parts[1:]
    if len(relative) < 2 or relative[1:] not in {(*logs, 'test.outputs', *rest),
                                                 (*logs, 'test_attempts', f'attempt_{attempt}.outputs', *rest)}:
        return None
    return relative


def copy_parity_proof(uri, report, logs, name, attempt):
    if not isinstance(uri, str) or output_tree is None or artifacts is None:
        return False
    try:
        relative = parity_source(uri, logs, name, attempt)
        if relative is None:
            return False
        target = report.relative_to(dest).parts
        with ExitStack() as opened:
            directory = descend(output_tree, relative[:-1])
            opened.callback(os.close, directory)
            descriptor = os.open(relative[-1], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
            opened.callback(os.close, descriptor)
            if not S_ISREG(os.fstat(descriptor).st_mode):
                return False
            scratch = f'.parity-proof-{os.urandom(8).hex()}'
            os.mkdir(scratch, 0o700, dir_fd=artifact_parent)
            opened.callback(os.rmdir, scratch, dir_fd=artifact_parent)
            staging = os.open(scratch, DIRECTORY, dir_fd=artifact_parent)
            opened.callback(os.close, staging)
            opened.callback(discard, target[-1], staging)
            staged = os.open(target[-1], os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o666, dir_fd=staging)
            with os.fdopen(staged, 'wb') as sink, os.fdopen(descriptor, 'rb', closefd=False) as proof:
                shutil.copyfileobj(proof, sink)
            published = descend(artifacts, target[:-1], create=True)
            opened.callback(os.close, published)
            os.replace(target[-1], target[-1], src_dir_fd=staging, dst_dir_fd=published)
        return True
    except (OSError, RuntimeError, ValueError):
        return False


def collect(entry):
    identity, result = entry
    label = identity['label']
    package, sep, target = label.removeprefix('//').partition(':')
    relative = Path(package) / target
    if (not label.startswith('//') or not sep or not target
        or relative.is_absolute() or '..' in relative.parts):
        return
    logs = ('testlogs', *relative.parts)
    failed_attempt = label in failed or result.get('status') != 'PASSED'
    root = dest / ('failed-tests' if failed_attempt else 'test-reports')
    key = report_key(identity)
    run, shard, attempt = key[1:]
    if not all(isinstance(n, int) and n >= 1 for n in (run, shard, attempt)):
        return
    suffix = Path()
    if key[:3] in retried or (run, shard, attempt) != (1, 1, 1):
        suffix /= f'run-{run}-shard-{shard}-attempt-{attempt}'
    if key in repeated_keys:
        suffix /= hashlib.sha256(identity.get('configuration', {}).get('id', '').encode()).hexdigest()
    xml = None
    for output in result.get('testActionOutput', []):
        name = output.get('name')
        if name == 'test.log' and not failed_attempt:
            continue
        parity_proof = label == '//scripts:typed_block_parity_test' and name in parity_proof_files
        if name not in reports and not parity_proof and not go_clock.fullmatch(name or ''):
            continue
        uri = output.get('uri', '')
        report = root / relative / suffix / name
        if parity_proof:
            copied = copy_parity_proof(uri, report, logs, name, attempt)
        else:
            parsed = urlsplit(uri)
            copied = False
            if parsed.scheme == 'file' and not parsed.netloc:
                source = Path(unquote(parsed.path)).resolve()
                # A test that sets its own build options has its logs in another configuration's folder.
                if source.is_relative_to(outputs) and source.relative_to(outputs).parts[1:len(logs) + 1] == logs and source.is_file():
                    report.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(source, report)
                    copied = True
        if not copied:
            print(f'::warning::No {name} available for {label} (run {run}, shard {shard}, attempt {attempt})')
            continue
        if name == 'test.xml':
            xml = (uri, report.relative_to(dest).as_posix())
    return xml


with ThreadPoolExecutor(max_workers=12) as workers:
    xml_index = dict(row for row in workers.map(collect, attempts) if row is not None)
for descriptor in (output_tree, artifact_parent, artifacts):
    if descriptor is not None:
        os.close(descriptor)
(dest / 'test-xml-index.json').write_text(json.dumps(xml_index, sort_keys=True) + '\n')

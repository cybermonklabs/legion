#!/usr/bin/env python3
"""Write the diagnostic failed-target record for one Bazel invocation."""

import argparse
from base64 import b32encode
from collections import Counter
from dataclasses import dataclass, field
from hashlib import sha256
import json
from pathlib import Path
import re
from urllib.parse import unquote, urlsplit
import xml.etree.ElementTree as ET


TEST_FAILURES = {'FAILED', 'TIMEOUT'}
JUDGED_TESTS = TEST_FAILURES | {'PASSED', 'FLAKY'}
BUILD_STATUS = 'FAILED_TO_BUILD'
RETRY_TAGS = {'flakyFailure', 'flakyError', 'rerunFailure', 'rerunError'}
CASE_TAGS = RETRY_TAGS | {'failure', 'error', 'skipped'}
MAX_XML_BYTES = 16 << 20
CAS_KEY = r'([0-9a-f]{64})/([0-9]{1,18})'
CAS_XML = re.compile(r'bytestream://[^/?#]+/(?:[^?#]+/)?blobs/' + CAS_KEY)
HOSTED_CACHE_PREFIX = r'bytestream://127\.0\.0\.1:9092/blobs/'
HOSTED_CAS_XML = re.compile(HOSTED_CACHE_PREFIX + CAS_KEY)
HOSTED_CACHE_OUTPUT = re.compile(HOSTED_CACHE_PREFIX + r'[0-9a-f]{64}/[0-9]+')
LOCAL_RUN_SHARD = re.compile(r'shard_(?P<shard>\d+)_of_\d+(?:_run_(?P<run>\d+)_of_\d+)?'
                            r'|run_(?P<run_only>\d+)_of_\d+')
HOSTED_REPORT_LAYOUT = 'test-report-layout'
HOSTED_REPORT_LAYOUT_VERSION = b'1\n'
REPORT_NAMESPACE = 'by-label'
LEGACY_REPORT_COMPONENT = re.compile(
    r'test\.(?:xml|log|part|outputs)|attempt_\d+\.(?:xml|log)|run-\d+-shard-\d+-attempt-\d+'
    r'|[0-9a-f]{64}|shard_\d+_of_\d+|run_\d+_of_\d+|test_attempts')

# One error that Bazel printed, up to its next line of another kind. The errors left out say only that a command ended.
CONSOLE_ERROR = re.compile(
    r'^ERROR: (?!build interrupted|Build did NOT complete|No test targets were found).*?'
    r'(?=^(?:(?:ERROR|WARNING|INFO|DEBUG|FAILED|Target|Loading|Analyzing)\b|\[[\d,]+ / [\d,]+\])|\Z)', re.M | re.S)
MAX_CONSOLE = 64 << 10
MAX_ERROR = 4000


@dataclass
class Evidence:
    state: str = 'incomplete'
    tests: dict = field(default_factory=dict)
    failures: set = field(default_factory=set)
    unjudged: set = field(default_factory=set)
    attempts: dict = field(default_factory=dict)
    failure_markers: set = field(default_factory=set)
    failed_report_labels: set = field(default_factory=set)
    read: bool = False
    error: str = ''
    error_output: str = ''
    error_ended: bool = False

    def printed(self, stderr, stdout):
        # A long error comes in several events. What the failed action wrote to its standard output is apart.
        found = None if self.error_ended else CONSOLE_ERROR.search(self.error + stderr)
        if found:
            self.error = found[0]
            self.error_output += stdout
            self.error_ended = found.end() < len(found.string) or len(self.error) > MAX_CONSOLE

    def first_error(self):
        if not self.error:
            return None
        text = f'{self.error.rstrip()}\n{self.error_output}'.rstrip()
        # Bazel prints the failed command first, which can be long, and the action's own message last.
        return text if len(text) <= MAX_ERROR else f'{text[:MAX_ERROR // 4]}\n[...]\n{text[-MAX_ERROR * 3 // 4:]}'

    def target(self, kind, identity, event):
        label = identity.get('label')
        if not isinstance(label, str) or not label or identity.get('aspect'):
            return
        report_label = label
        label = label[2:] if label.startswith('@@//') else label
        target = label, identity.get('configuration', {}).get('id') or ''
        if 'aborted' in event and kind != 'testResult':
            self.unjudged.add((*target, 'ABORTED:' + event['aborted'].get('reason', 'UNKNOWN')))
        elif kind == 'targetCompleted' and 'completed' in event:
            if event['completed'].get('success', False) is False:
                self.failures.add((*target, 'build_failure', BUILD_STATUS))
        elif kind == 'testSummary' and 'testSummary' in event:
            status = event['testSummary'].get('overallStatus') or 'NO_STATUS'
            if event['testSummary'] and status != 'PASSED':
                self.failed_report_labels.add(report_label)
            if status in JUDGED_TESTS:
                self.tests[target] = status
                if status in TEST_FAILURES:
                    self.failures.add((*target, 'test_failure', status))
            elif status == BUILD_STATUS:
                self.failures.add((*target, 'build_failure', status))
            else:
                self.unjudged.add((*target, status))
        elif kind == 'testResult' and 'testResult' in event:
            coordinate = tuple(identity.get(key, 1) for key in ('run', 'shard', 'attempt'))
            if any(type(n) is not int or n < 1 for n in coordinate):
                raise ValueError('invalid test attempt coordinate')
            attempt = (*target, *coordinate)
            if attempt in self.attempts:
                original_label, result = self.attempts[attempt]
                status = result.get('status')
                if (attempt not in self.failure_markers and original_label == report_label
                        and status in TEST_FAILURES and self.tests.get(target) == status
                        and result.get('testActionOutput')
                        and event['testResult'] == {'status': BUILD_STATUS, 'executionInfo': {}}):
                    self.failure_markers.add(attempt)
                    return
                raise ValueError('duplicate test attempt')
            self.attempts[attempt] = (report_label, event['testResult'])


def read_events(path, command, exit_code, head_sha, stopped_at=None):
    """Read the event file of a command that exited, or the first stopped_at bytes of one that was stopped."""
    evidence = Evidence()
    started = finished = last = False
    size = 0
    try:
        with path.open('rb') as source:
            for line in source:
                size += len(line)
                if stopped_at is not None and size > stopped_at:
                    return evidence
                event = json.loads(line)
                if last or not isinstance(event, dict) or not isinstance(event.get('id'), dict):
                    return evidence
                ids = event['id']
                if 'started' in ids:
                    if started or event.get('started', {}).get('command') != command:
                        return Evidence()
                    started = True
                if 'buildMetadata' in ids:
                    commit = event.get('buildMetadata', {}).get('metadata', {}).get('COMMIT_SHA')
                    if commit is not None and commit != head_sha:
                        return Evidence()
                if 'buildFinished' in ids:
                    code = event.get('finished', {}).get('exitCode', {})
                    if finished or not code.get('name') or stopped_at is None and code.get('code', 0) != exit_code:
                        return Evidence()
                    finished = True
                last = event.get('lastMessage') is True
                if not started:
                    continue
                evidence.read = True
                if 'progress' in ids:
                    progress = event.get('progress', {})
                    evidence.printed(progress.get('stderr', ''), progress.get('stdout', ''))
                for kind in ('targetConfigured', 'targetCompleted', 'targetSummary', 'testSummary', 'testResult'):
                    if kind in ids and (command == 'test' or kind.startswith('target')):
                        evidence.target(kind, ids[kind], event)
                        break
    except FileNotFoundError:
        return Evidence(state='missing')
    except (OSError, ValueError, AttributeError, TypeError):
        return evidence
    if started and finished and last and stopped_at is None:
        evidence.state = 'complete'
    return evidence


class ReportTree(ET.TreeBuilder):
    def doctype(self, name, pubid, system):
        raise ValueError('test reports cannot declare a document type')


def case_evidence(xml):
    try:
        root = ET.fromstring(xml, parser=ET.XMLParser(target=ReportTree()))
    except (ET.ParseError, ValueError, LookupError):
        return 'unreadable_xml', []
    if root.tag not in ('testsuites', 'testsuite'):
        return 'unreadable_xml', []
    count = skipped = 0
    signals = []
    marks = set()
    for case in root.iter('testcase'):
        count += 1
        for tag in sorted({child.tag for child in case} & CASE_TAGS):
            marks.add(tag)
            if tag == 'skipped':
                skipped += 1
            else:
                signal = dict(kind=tag, **{key: case.get(key) for key in ('name', 'classname', 'file', 'line') if key in case.attrib})
                signals.append(signal)
    if not count:
        return 'no_cases', signals
    if marks & RETRY_TAGS:
        return 'framework_retry', signals
    if marks & {'failure', 'error'}:
        return 'case_failure', signals
    if skipped == count:
        return 'all_cases_skipped', signals
    return 'reported_cases', signals


def report_target(label):
    package, colon, target = label.removeprefix('//').partition(':')
    relative = Path(package) / target
    if (label.startswith('//') and colon and target and relative.parts
            and not relative.is_absolute() and '..' not in relative.parts):
        return relative
    return None


def namespaced_report_directory(label, target, configuration, run, shard, attempt):
    # A label component can also be an attempt directory or report filename.
    # Encode the whole label so those components and the package boundary cannot alias.
    if (target.parts[0] != REPORT_NAMESPACE and '/' not in label.split(':', 1)[1]
            and not any(LEGACY_REPORT_COMPONENT.fullmatch(part) for part in target.parts)):
        return None
    encoded = b32encode(label.encode()).decode('ascii').rstrip('=')
    components = [encoded[i:i + 200] for i in range(0, len(encoded), 200)]
    return Path(REPORT_NAMESPACE, *components, f'run-{run}-shard-{shard}-attempt-{attempt}',
                sha256(configuration.encode()).hexdigest())


def read_hosted_report_layout(archive_root):
    marker = archive_root / HOSTED_REPORT_LAYOUT
    try:
        if marker.is_symlink():
            return b''
        with marker.open('rb') as source:
            return source.read(len(HOSTED_REPORT_LAYOUT_VERSION) + 1)
    except FileNotFoundError:
        return None
    except OSError:
        return b''


def hosted_xml_uris(result):
    outputs = result.get('testActionOutput') if isinstance(result, dict) else None
    if not isinstance(outputs, list):
        return ()
    return tuple(output['uri'] for output in outputs
                 if isinstance(output, dict) and output.get('name') == 'test.xml'
                 and isinstance(output.get('uri'), str) and hosted_xml_source(output['uri']))


def hosted_xml_source(uri):
    if HOSTED_CACHE_OUTPUT.fullmatch(uri):
        return True
    try:
        parsed = urlsplit(uri)
    except ValueError:
        return False
    return parsed.scheme == 'file' and not parsed.netloc


def attempt_report_directories(target, run, shard, attempt, retried_at):
    """Return each compatible directory and the earliest event offset that can select it."""
    explicit = target / f'run-{run}-shard-{shard}-attempt-{attempt}'
    if (run, shard, attempt) != (1, 1, 1):
        return ((explicit, 0),)
    historical = ((target, 0),)
    return ((explicit, retried_at), *historical) if retried_at is not None else historical


def hosted_report_candidates(evidence, namespaced, retried_at):
    """Find report paths the stopped evidence can suggest."""
    try_alternates = evidence.state != 'complete'
    repeated = Counter((raw_label, *key[2:]) for key, (raw_label, _) in evidence.attempts.items())
    paths = {}
    for key, (raw_label, result) in evidence.attempts.items():
        if not hosted_xml_uris(result):
            continue
        target = report_target(raw_label)
        if target is None:
            continue
        configuration, run, shard, attempt = key[1:]
        if not isinstance(configuration, str):
            continue
        failed = raw_label in evidence.failed_report_labels or result.get('status') != 'PASSED'
        folders = ('failed-tests',) if failed else ('test-reports',)
        if not failed and try_alternates:
            folders += ('failed-tests',)
        if namespaced:
            directory = namespaced_report_directory(raw_label, target, configuration, run, shard, attempt)
            if directory is not None:
                paths[key] = tuple((folder / directory / 'test.xml').as_posix() for folder in folders)
                continue
        directories = tuple(directory for directory, _ in attempt_report_directories(
            target, run, shard, attempt, retried_at.get((raw_label, run, shard))))
        repeated_attempt = key in evidence.failure_markers or repeated[(raw_label, run, shard, attempt)] > 1
        destinations = () if repeated_attempt else directories
        if repeated_attempt or try_alternates:
            digest = sha256(configuration.encode()).hexdigest()
            destinations += tuple(directory / digest for directory in directories)
        paths[key] = tuple((folder / destination / 'test.xml').as_posix()
                           for destination in destinations for folder in folders)
    return paths


def report_path_owners(paths):
    owners = {}
    for key, candidates in paths.items():
        for path in candidates:
            owners.setdefault(path, set()).add(key)
    return owners


@dataclass(frozen=True)
class ReportClaim:
    attempt: tuple
    uris: tuple
    start: int
    end: int | float


def collector_report_claims(bep, stopped_at, namespaced):
    # An exited invocation has one collector snapshot. After a stop, the
    # collector may also see events that Bazel wrote while finishing shutdown.
    failed_at, repeated_at, retried_at = {}, {}, {}
    seen = set()
    attempts = []
    position = 0
    try:
        with bep.open('rb') as source:
            for line in source:
                position += len(line)
                event = json.loads(line)
                summary = event.get('testSummary')
                if summary and summary.get('overallStatus') != 'PASSED':
                    failed_at.setdefault(event['id']['testSummary']['label'], position)
                result = event.get('testResult')
                if not result:
                    continue
                identity = event['id']['testResult']
                label = identity['label']
                coordinate = tuple(identity.get(key, 1) for key in ('run', 'shard', 'attempt'))
                group = (label, *coordinate)
                if group in seen:
                    repeated_at.setdefault(group, position)
                seen.add(group)
                if not isinstance(label, str) or not all(isinstance(n, int) and n >= 1 for n in coordinate):
                    continue
                if coordinate[-1] > 1:
                    retried_at.setdefault(group[:-1], position)
                uris = hosted_xml_uris(result)
                if uris:
                    configuration = identity.get('configuration', {})
                    if namespaced and not isinstance(configuration, dict):
                        continue
                    configuration = configuration.get('id', '') if isinstance(configuration, dict) else None
                    if namespaced:
                        configuration = configuration or ''
                    attempts.append((position, group, configuration, result.get('status') != 'PASSED', uris))
    except OSError:
        return None
    except (KeyError, ValueError, AttributeError, TypeError):
        # The collector might have read a valid prefix before this tail was written.
        pass
    collection_start = position if stopped_at is None else stopped_at
    if position < collection_start:
        return None

    claims = {}
    for position, group, configuration, failed, uris in attempts:
        label, run, shard, attempt = group
        target = report_target(label)
        if target is None:
            continue
        # An unqualified legacy path needs no configuration ID. Match the
        # saved attempt's empty key even when the collector cannot hash its ID.
        configuration_key = configuration or ''
        if not isinstance(configuration_key, str):
            configuration_key = None
        configuration = configuration if isinstance(configuration, str) else None
        qualified = (namespaced_report_directory(label, target, configuration or '', run, shard, attempt)
                     if namespaced else None)
        directories = (((qualified, 0),) if qualified is not None else
                       attempt_report_directories(target, run, shard, attempt, retried_at.get(group[:-1])))
        failure = position if failed else failed_at.get(label)
        repetition = repeated_at.get(group)
        start = max(position, collection_start)
        boundaries = sorted({start, *(p for p in (failure, repetition) if p is not None and p > start)})
        for boundary, end in zip(boundaries, [*boundaries[1:], float('inf')]):
            folder = 'failed-tests' if failure is not None and failure <= boundary else 'test-reports'
            hashed = qualified is None and repetition is not None and repetition <= boundary
            if (qualified is not None or hashed) and configuration is None:
                continue
            identity = (label, configuration_key, run, shard, attempt)
            for directory, available_at in directories:
                claim_start = max(boundary, available_at)
                if claim_start < end:
                    if hashed:
                        directory /= sha256(configuration.encode()).hexdigest()
                    path = (folder / directory / 'test.xml').as_posix()
                    claims.setdefault(path, []).append(ReportClaim(identity, uris, claim_start, end))
    return claims, collection_start, retried_at


def intersect_windows(windows, candidates):
    merged = []
    for start, end in sorted(candidates):
        if merged and start <= merged[-1][1]:
            merged[-1] = (merged[-1][0], max(end, merged[-1][1]))
        else:
            merged.append((start, end))
    result = []
    left = right = 0
    while left < len(windows) and right < len(merged):
        start = max(windows[left][0], merged[right][0])
        end = min(windows[left][1], merged[right][1])
        if start < end:
            result.append((start, end))
        if windows[left][1] <= merged[right][1]:
            left += 1
        else:
            right += 1
    return result


def archive_collection_windows(root, claims, index, stopped_at):
    all_windows = [(stopped_at, float('inf'))]
    windows = all_windows
    for path, entries in claims.items():
        by_uri = {}
        for entry in entries:
            for uri in entry.uris:
                by_uri.setdefault(uri, []).append((entry.start, entry.end))
        blobs = {uri: match for uri in by_uri if (match := HOSTED_CAS_XML.fullmatch(uri))}
        indexed = [uri for uri in blobs if index.get(uri) == path]
        # Every URI that can write throughout the remaining window gives the
        # same timing evidence. When writers change, the bytes can distinguish them.
        if not blobs or all(intersect_windows(windows, spans) == windows for spans in by_uri.values()):
            continue
        xml, error = read_report(root, path, None, True)
        if error:
            continue
        digest = sha256(xml).hexdigest()
        matching = {uri for uri, blob in blobs.items() if digest == blob[1] and len(xml) == int(blob[2])}
        if not matching:
            continue
        # A local writer may have produced the same bytes. Only a verified CAS index
        # entry proves that its own URI also wrote this path at the collection boundary.
        possible = [window for uri, spans in by_uri.items() if uri in matching or uri not in blobs for window in spans]
        windows = intersect_windows(windows, possible)
        for uri in matching.intersection(indexed):
            windows = intersect_windows(windows, by_uri[uri])
        if not windows:
            return all_windows
    return windows


def collector_output_root(archive_root):
    """Find the original Bazel output directory while its runner files still exist."""
    try:
        location = (archive_root.parent / 'testlogs-path').read_text(encoding='utf-8').rstrip('\n')
        testlogs = Path(location)
        return testlogs.resolve(strict=True).parents[1] if testlogs.is_absolute() else None
    except (OSError, RuntimeError, ValueError, IndexError):
        return None


def wrong_local_report_label(uri, label, outputs):
    try:
        source = Path(unquote(urlsplit(uri).path))
        if not source.is_absolute():
            return False
        source = source.resolve(strict=True)
        if not source.is_file():
            return False
    except (OSError, RuntimeError, ValueError):
        return False
    logs = ('testlogs', *report_target(label).parts)
    return not source.is_relative_to(outputs) or source.relative_to(outputs).parts[1:len(logs) + 1] != logs


def discard_rejected_local_claims(root, claims, files):
    outputs = None
    for path, entries in claims.items():
        if len(entries) < 2:
            continue
        # One copyable XML URI would be in the producer's index if copied. Its
        # absence alone says nothing when the index or source may be unavailable.
        local = [entry for entry in entries if len(entry.uris) == 1
                 and entry.uris[0].lower().startswith('file:') and entry.uris[0] not in files]
        if not local:
            continue
        indexed_blobs = [blob for entry in entries for uri in entry.uris
                         if files.get(uri) == path and (blob := HOSTED_CAS_XML.fullmatch(uri))]
        if not indexed_blobs:
            continue
        if outputs is None:
            outputs = collector_output_root(root)
            if outputs is None:
                return
        rejected = {entry for entry in local if wrong_local_report_label(entry.uris[0], entry.attempt[0], outputs)}
        if rejected and any(read_report(root, path, blob, True)[1] is None for blob in indexed_blobs):
            claims[path] = [entry for entry in entries if entry not in rejected]


def hosted_report_paths(evidence, namespaced, archive_bep, stopped_at, files):
    scan = collector_report_claims(archive_bep, stopped_at, namespaced)
    if scan is None:
        return {}
    claims, collection_start, retried_at = scan
    paths = hosted_report_candidates(evidence, namespaced, retried_at)
    owners = report_path_owners(paths)
    try:
        root = archive_bep.parent.resolve()
    except (OSError, RuntimeError):
        return {}
    discard_rejected_local_claims(root, claims, files)
    windows = archive_collection_windows(root, claims, files, collection_start)
    for path, entries in claims.items():
        owners[path] = {entry.attempt for entry in entries
                        if any(start < entry.end and entry.start < end for start, end in windows)}
    return {key: tuple(path for path in candidates if owners[path] == {key}) for key, candidates in paths.items()}


def local_source_matches(uri, target, coordinate, final_attempt):
    """Check the coordinates named by Bazel's mutable local report path."""
    try:
        source = urlsplit(uri)
    except ValueError:
        return False
    path = Path(unquote(source.path))
    if source.scheme != 'file' or source.netloc or not path.is_absolute() or '..' in path.parts:
        return False
    prefix = ('testlogs', *target.parts)
    tails = [path.parts[i + 2 + len(prefix):] for i, part in enumerate(path.parts)
             if part == 'bazel-out' and path.parts[i + 2:i + 2 + len(prefix)] == prefix]
    if len(tails) != 1:
        return False
    tail, = tails
    run_name = shard_name = '1'
    if tail and (match := LOCAL_RUN_SHARD.fullmatch(tail[0])):
        run_name = match['run'] or match['run_only'] or '1'
        shard_name = match['shard'] or '1'
        tail = tail[1:]
    run, shard, attempt = coordinate
    if (run_name, shard_name) != (str(run), str(shard)):
        return False
    return tail == ('test_attempts', f'attempt_{attempt}.xml') or (final_attempt and tail == ('test.xml',))


def read_report(root, filename, blob, hosted):
    try:
        relative = Path(filename)
        expected = root / relative
        path = expected.resolve()
        if relative.is_absolute() or not path.is_relative_to(root) or (hosted and path != expected):
            return None, 'unreadable_xml'
        if not path.is_file():
            return None, 'missing_xml'
        with path.open('rb') as source:
            xml = source.read(MAX_XML_BYTES + 1)
    except (OSError, TypeError, RuntimeError, ValueError):
        return None, 'unreadable_xml'
    if len(xml) > MAX_XML_BYTES or (blob and (len(xml) != int(blob[2]) or sha256(xml).hexdigest() != blob[1])):
        return None, 'unreadable_xml'
    return xml, None


def test_attempts(evidence, xml_index, archive_bep, stopped_at):
    """Record an attempt's own file path and share only verified CAS case evidence."""
    if not evidence.attempts:
        return
    files = {}
    bad_index = False
    hosted = archive_bep is not None
    root = archive_bep.parent.resolve() if hosted else xml_index.parent.resolve() if xml_index else None
    if xml_index:
        try:
            files = json.loads(xml_index.read_text(encoding='utf-8'))
            if not isinstance(files, dict) or (hosted and xml_index.parent.resolve() != root):
                raise ValueError('XML index is outside the report directory or is not an object')
        except (OSError, ValueError, RuntimeError):
            files, bad_index = {}, True

    layout = read_hosted_report_layout(root) if hosted else None
    bad_layout = layout not in (None, HOSTED_REPORT_LAYOUT_VERSION)
    paths = (hosted_report_paths(evidence, layout is not None, archive_bep, stopped_at, files)
             if hosted and not bad_layout else {})
    last_attempt = {}
    outputs_by_attempt = {}
    for key, (_, result) in evidence.attempts.items():
        last_attempt[key[:-1]] = max(last_attempt.get(key[:-1], 0), key[-1])
        outputs_by_attempt[key] = {item['name']: item['uri'] for item in result.get('testActionOutput', ())
                                   if item.get('name') in ('test.log', 'test.xml')
                                   and isinstance(item.get('uri'), str) and item['uri']}
    occurrences = Counter(outputs.get('test.xml') for outputs in outputs_by_attempt.values())
    cas_pattern = HOSTED_CAS_XML if hosted else CAS_XML
    verified = {}
    rows = []
    for key, (raw_label, result) in sorted(evidence.attempts.items()):
        label, configuration, run, shard, attempt = key
        outputs = outputs_by_attempt[key]
        uri = outputs.get('test.xml')
        blob = cas_pattern.fullmatch(uri) if uri else None
        indexed = files.get(uri) if uri else None
        if hosted:
            candidates = paths.get(key, ())
            if blob:
                if indexed in candidates:
                    candidates = (indexed, *(path for path in candidates if path != indexed))
            elif (not uri or indexed not in candidates
                  or not local_source_matches(uri, report_target(raw_label), key[2:], attempt == last_attempt[key[:-1]])):
                candidates = ()
            else:
                candidates = (indexed,)
        else:
            candidates = (indexed,) if indexed is not None and (blob or occurrences[uri] == 1) else ()

        xml_path = None
        index_needed = not (hosted and blob)
        unreadable = uri and (bad_layout or bad_index and index_needed)
        state, signals = ('unreadable_xml' if unreadable else 'missing_xml'), []
        for filename in candidates:
            if uri.startswith('bytestream://') and not blob:
                state = 'unreadable_xml'
                break
            xml, error = read_report(root, filename, blob, hosted)
            if error:
                if error == 'unreadable_xml':
                    state = error
                continue
            state, signals = case_evidence(xml)
            if hosted or occurrences[uri] == 1:
                xml_path = filename
            if blob:
                verified[uri] = (state, signals)
            break
        rows.append((uri if blob else None, dict(
            label=label, configuration=configuration or None, run=run, shard=shard, attempt=attempt,
            status=result.get('status') or 'NO_STATUS', case_evidence=state, case_signals=signals,
            cached=bool(result.get('cachedLocally') or result.get('executionInfo', {}).get('cachedRemotely')),
            outputs=outputs, xml_path=xml_path)))
    for uri, row in rows:
        if row['case_evidence'] == 'missing_xml' and uri in verified:
            row['case_evidence'], row['case_signals'] = verified[uri]
        yield row


def revision(text):
    if not re.fullmatch('[a-f0-9]{40}', text):
        raise argparse.ArgumentTypeError('expected a full 40-hex commit')
    return text


def saved_failures(path, args, phase):
    """The failed targets of this phase, and its first error, in the record this job wrote earlier for this command."""
    try:
        saved = json.loads(path.read_text(encoding='utf-8'))
    except (OSError, ValueError):
        return [], None
    same = dict(version=1, producer=args.producer, run_id=args.run_id, head_sha=args.head_sha, command=args.command)
    if args.command is None or not isinstance(saved, dict) or any(saved.get(key) != value for key, value in same.items()):
        return [], None
    rows = saved.get('failed_targets')
    rows = [row for row in rows if isinstance(row, dict) and row.get('phase') == phase] if isinstance(rows, list) else []
    error = saved.get('first_error')
    return rows, error if isinstance(error, dict) and error.get('phase') == phase else None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('bep', type=Path)
    parser.add_argument('output', type=Path)
    parser.add_argument('--command', choices=('build', 'test'))
    parser.add_argument('--termination', required=True, choices=('exited', 'timed_out', 'interrupted', 'not_started'))
    parser.add_argument('--phase', help='name of the command in its CI step, if that is not the command')
    parser.add_argument('--exit-code', type=int)
    parser.add_argument('--stopped-at', type=int, metavar='BYTES',
                        help='size of the event file when the command was stopped; without it no event of a stopped command counts')
    parser.add_argument('--earlier', type=Path, help='record of the build before these tests, whose other failures this record also names')
    parser.add_argument('--later', type=Path, help='record of a test command after these tests, whose failures this record also names')
    parser.add_argument('--head-sha', required=True, type=revision)
    parser.add_argument('--base-sha', type=revision)
    parser.add_argument('--producer', required=True)
    parser.add_argument('--run-id', required=True)
    parser.add_argument('--xml-index', type=Path, help='JSON object mapping BEP XML URIs to paths relative to this index')
    parser.add_argument('--saved', type=Path,
                        help='record this job wrote earlier for this command, whose failed targets and first error of this phase '
                             'this record keeps if it cannot read the whole event file')
    args = parser.parse_args()
    if args.termination == 'exited' and (args.command is None or args.exit_code is None or not 0 <= args.exit_code < 124 or args.exit_code == 8):
        parser.error('exited requires the Bazel command and its non-interrupted exit code')
    if args.termination == 'exited' or args.stopped_at is not None:
        evidence = read_events(args.bep, args.command, args.exit_code, args.head_sha, args.stopped_at)
    else:
        evidence = Evidence(state='incomplete' if args.bep.exists() else 'missing')
    archive_bep = args.bep if args.producer == 'github-actions' else None
    tests = len(evidence.tests)
    if args.command == 'test' and evidence.state != 'complete' and not tests:
        tests = None
    phase = args.phase or args.command
    failed = [dict(label=label, configuration=config or None, kind=kind, status=status, phase=phase)
              for label, config, kind, status in sorted(evidence.failures)]
    error = evidence.first_error()
    first_error = error and dict(phase=phase, text=error)
    if args.saved and evidence.state != 'complete':
        rows, saved_error = saved_failures(args.saved, args, phase)
        named = {(row['label'], row['configuration'], row['kind']) for row in failed}
        failed += [row for row in rows if (row.get('label'), row.get('configuration'), row.get('kind')) not in named]
        first_error = saved_error or first_error
    if args.earlier:
        earlier = json.loads(args.earlier.read_text(encoding='utf-8'))
        # Bazel gives one target different configurations in a build and in a test.
        named = {(row['label'], row['kind']) for row in failed}
        failed[:0] = [row for row in earlier['failed_targets'] if (row['label'], row['kind']) not in named]
        first_error = earlier['first_error'] or first_error
    if args.later:
        later = json.loads(args.later.read_text(encoding='utf-8'))
        failed += later['failed_targets']
        first_error = first_error or later['first_error']
    record = {
        'version': 1,
        'producer': args.producer,
        'run_id': args.run_id,
        'head_sha': args.head_sha,
        'base_sha': args.base_sha,
        'command': args.command,
        'termination': args.termination,
        'exit_code': args.exit_code,
        'event_file': evidence.state,
        'events_read': evidence.read,
        # The length the stream had when the workflow took its snapshot, before its cleanup, and the
        # bound this record counts to. A reader of the uploaded stream needs it to read the same events.
        'stopped_at': args.stopped_at,
        'tests_judged': tests,
        'test_summaries': [dict(label=label, configuration=config or None, status=status)
                           for (label, config), status in sorted(evidence.tests.items())],
        'failed_targets': failed,
        'first_error': first_error,
        'unjudged_targets': [dict(label=label, configuration=config or None, status=status)
                             for label, config, status in sorted(evidence.unjudged)],
        'test_attempts': list(test_attempts(evidence, args.xml_index, archive_bep, args.stopped_at)),
    }
    # A full disk must not cut a record that an earlier call wrote.
    partial = args.output.with_suffix('.part')
    partial.write_text(json.dumps(record, indent=2, sort_keys=True) + '\n', encoding='utf-8')
    partial.replace(args.output)


if __name__ == '__main__':
    main()

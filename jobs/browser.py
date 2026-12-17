"""The browser check, in a Job that jobs/launch.sh starts with --kind browser (the runner's
--browser image, with its Node, Playwright browsers and PostgreSQL binaries).

JOB_SHARD, I/N (default 1/1, every row), names the rows the run takes: shard I of N of the groups,
probe groups and control rows (`shard`), with each SAME_RUNNER group whole in one shard; JOB_ROWS,
where set, keeps of those only the rows whose label its regex finds. Before step 1 the run prints
`BROWSER_SHARD {"shard": "I/N", "rows": <JOB_ROWS or null>, "manifest_rows": <rows of the three
manifests>, "labels": [...]}`, the label of each row it selected. At the checkout under test
(/work/src, JOB_HEAD merged with JOB_MERGE_WITH where that is set):

1. the install and Dispatch's contracts;
2. of twenty control clients, each that a row of the shard runs against: nopaste and
   nodrop omit their respective input paths; blank and r14 use an earlier helper;
   marker-padding, new-item-marker, reader-boundaries, kept-task-state,
   pre-v90, v87-rule, pre-indented-code, pre-same-line-quote, pre-reader-operation,
   pre-raw-baseline, pre-chain-lift and pre-intent-contract use complete historical helper sets;
   overbroad-indented-code refuses an empty marker after code without reading it;
   prior-absorption disables the current reader check's validated absorption predicate;
   slow-key spins 250 ms at the start of the list key handlers; no-link-preview draws no GitHub
   line link's preview in the document editor. Restore helper bytes and file
   presence after each build. Where a row runs against dist-main, build main's whole client from
   a checkout of JOB_BASE. Then build the checkout's own client and dispatch-e2e server;
3. a PostgreSQL of the run's own, its data and socket under $RUNNER_TEMP/pg, at 127.0.0.1:5433;
4. the probe files of browser-probes/ copied into packages/dispatch/e2e/;
5. each group of browser-groups.json and of browser-probe-groups.json in the shard (the tester's
   kept-task cases, marker-padding cases, new-item-marker cases, container-boundary cases, the
   key-response rows at 20, 40 and 80 topics, on the 40-copy alternating outline and on paragraphs
   of 20,000 and 32,000 characters, each head row at 40 topics, 40 copies or a paragraph followed
   by its row on main's client, the nest rows on the five deepest mark nests within 32,000
   characters, the quoted-chain observation rows and the four parts of the
   headless editor's browser sample) against the checkout's own client, or main's where the group
   names dist-main: each must pass;
6. each control row of browser-controls.json in the shard against its control client: `expect` 0
   must pass and 1 must fail, including the three timing observations with no latency limit;
7. where the shard holds a row on main's client, the key-response verdict of each head reading at
   40 and on each paragraph against main's reading of the same Job (`key_response`), and of each
   slow-key reading, which must be `fail`.

Each group and control row is one spec file run by Playwright alone (--workers=1, --retries=0), on
a database of its own, with the line and JSON reporters. The application's own browser-rows
verdict, row_verdict of scripts/e2e/lib/dispatch-browser-rows-job.py in the tools checkout, checks
the exit and line report. A row that must pass also needs Playwright's JSON report to hold exactly
the row's frozen `titles`, each once, each passed: no title missing, skipped, failed, run twice
or not listed. A fail is exit 1 with each failed test's report naming an assertion's error and no
test interrupted or unrun. Steps 1-4 end the run at the first failure; steps 5 and 6 run every row
of the shard, and the run fails when any of them did not hold or a verdict of step 7 is not the one
it must be, so its verdict covers the shard's rows alone. After a row that did not hold, the run
prints `ROW_ERRORS <label> [...]`, each failed test with each error's spec line and the start of
its message. The run prints `BROWSER_RESULT {"failed": [...], "wrong_controls": [...],
"key_response": [...]}` and writes each row's exit, totals, failed tests and verdict to
results.json (`rows`), and Playwright's output to /work/out/browser/test-results/. lib/job.py
says what else the run writes and how it exits.
"""

import base64
import hashlib
import importlib.util
import json
import os
import re
import shutil
import statistics
import subprocess
import sys
from collections import Counter
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE / 'lib'))
import job as jobs  # noqa: E402

GROUPS = json.loads((HERE / 'browser-groups.json').read_text())
PROBE_GROUPS = json.loads((HERE / 'browser-probe-groups.json').read_text())
CONTROL_ROWS = json.loads((HERE / 'browser-controls.json').read_text())
SAME_RUNNER = {
    # The head's key-response readings are judged against main's client, and read beside the old
    # clients', measured on one machine, so these rows run in one Job under every N.
    'key-response-timing': ['outline-key-response-observation',
                            'outline-key-response-40-enter', 'main-outline-key-response-40-enter',
                            'outline-key-response-40-tab', 'main-outline-key-response-40-tab',
                            'alternating-key-response-enter', 'main-alternating-key-response-enter',
                            'alternating-key-response-tab', 'main-alternating-key-response-tab',
                            'quoted-key-response',
                            'paragraph-key-response-20000-plain', 'main-paragraph-key-response-20000-plain',
                            'paragraph-key-response-20000-marks', 'main-paragraph-key-response-20000-marks',
                            'paragraph-key-response-32000-plain', 'main-paragraph-key-response-32000-plain',
                            'paragraph-key-response-32000-marks', 'main-paragraph-key-response-32000-marks',
                            'observe-outline-key-response-85c61a7c', 'observe-outline-key-response-e8f39140',
                            'observe-alternating-key-response-3b38c073',
                            'control-slow-key-outline-40-enter', 'control-slow-key-outline-40-tab'],
}
# The workloads and keys whose head reading is judged against main's client, and those the
# slow-key control client's rows read.
KEY_RESPONSE_PAIRS = [('topic', 40, 'Enter'), ('topic', 40, 'Tab'), ('alternating', 40, 'Enter'), ('alternating', 40, 'Tab'),
                      ('paragraph', 20000, 'Enter'), ('marked paragraph', 20000, 'Enter'),
                      ('paragraph', 32000, 'Enter'), ('marked paragraph', 32000, 'Enter')]
SLOW_KEY_PAIRS = [('topic', 40, 'Enter'), ('topic', 40, 'Tab')]
KEY_RESPONSE_LIMIT_MS = 200
KEY_RESPONSE_VOID_RATIO = 1.25
KEY_RESPONSE_REFERENCE = json.loads((HERE / 'key-response-reference.json').read_text())
EDITOR_SAMPLE = HERE.parent / 'zz-compare/browser-sample.json'
HELPER = 'packages/dispatch/web/src/features/conversation/textarea-list-keys.ts'
CONTROL_FILE = 'packages/dispatch/web/src/features/conversation/textarea-list-tab.ts'
HELPER_DIR = 'packages/dispatch/web/src/features/conversation'
MARKER_PADDING_CONTROL = '634779c1727272e71e6ad8b5a02d2ace7c88df21'


def slow_key_passage(name):
    """HELPER's declaration of `name`, renamed and preceded by an exported `name` that spins until
    `performance.now()` has moved 250 ms and then calls it: busy work at the start of the list key
    handler, whatever the handler's own parameters."""
    return ('export function ' + name + '(',
            'export function ' + name + '(...args: Parameters<typeof ' + name + 'AfterSpin>): boolean {\n'
            '  for (const start = performance.now(); performance.now() - start < 250; );\n'
            '  return ' + name + 'AfterSpin(...args);\n'
            '}\n'
            'function ' + name + 'AfterSpin(')


CONTROL_CLIENTS = [
    ('nopaste', 'without', '  "insertFromPaste",\n  "insertFromPasteAsQuotation",\n'),
    ('nodrop', 'without', '        if (data && !leftAlone(event, field)) dropping = { data, dragged, value: field.value };\n'),
    ('blank', 'commit', '50d32843f4c13983c0836f815f4b9cf5de7b706f'),
    ('r14', 'commit', '16fbb6d4e759aac7ab7208ad640914d0c5a5217a'),
    ('marker-padding', 'helpers', MARKER_PADDING_CONTROL),
    ('new-item-marker', 'helpers', 'aa58e87cdbede464772719b1f6bdccf4abcc6dda'),
    ('reader-boundaries', 'helpers', '6d686219bead33453530945ed76be5d76e3c0cca'),
    ('kept-task-state', 'helpers', '2aa6ba1b1fde735f976fa5e33136a8a43d04e726'),
    ('pre-v90', 'helpers', '18d74b3b32fbbb185761de95f6cf22b45928caa1'),
    ('v87-rule', 'helpers', '163b964a324cea0e8d973e6c631b14ab6877e8ea'),
    ('pre-indented-code', 'helpers', '8c7ffe1002e448c3f0050447a8c52f8da7c16fad'),
    ('pre-same-line-quote', 'helpers', '807dc7b5de8a8a2c993a08cbf612975b9200be82'),
    ('pre-reader-operation', 'helpers', '85c61a7c9833495eb41e67d04e479c1321df1c30'),
    ('pre-raw-baseline', 'helpers', 'e8f39140b364326075a801a3c4406358cf9fbea8'),
    ('pre-chain-lift', 'helpers', '3b38c0733bad81450ac7569ea781d99db5e4c17a'),
    ('pre-intent-contract', 'helpers', 'f3a772b6c0cd2e134b48e6dfd58373627e10c05b'),
    ('overbroad-indented-code', 'helpers-replace', (
        '807dc7b5de8a8a2c993a08cbf612975b9200be82',
        'packages/dispatch/web/src/features/conversation/textarea-list-newline.ts',
        ((
            '    if (afterCode) {\n'
            '      const written = `${text.slice(0, edit.start)}${edit.text}${text.slice(edit.end)}`;\n'
            '      const at = head.at + blank.length;\n'
            '      const left = caretLineItem(written, lineStart(written, at), at + head.token.length);\n'
            '      if (left?.head.at !== at) return { caret, end: caret, start: caret, text: "" };\n'
            '    }\n',
            '    if (afterCode) return { caret, end: caret, start: caret, text: "" };\n',
        ),),
    )),
    ('prior-absorption', 'replace', (
        'packages/dispatch/web/src/features/conversation/textarea-list-newline-reader-check.ts',
        ((
            '  return (\n'
            '    kept.words === `${wordsBeforeBreak(written, own) ?? ""}${wasWords.slice(wasOwnWords.length)}`\n'
            '  );\n',
            '  return false;\n',
        ),),
    )),
    ('slow-key', 'replace', (HELPER, (slow_key_passage('textareaListKey'), slow_key_passage('textareaListNewline')))),
    ('no-link-preview', 'replace', (
        'packages/dispatch/web/src/features/doc/editor.ts',
        (('    drawLinkPreview: gitHubSnippetPreviews,\n', ''),),
    )),
]
PG_BIN = Path('/usr/lib/postgresql/18/bin')
PG_URL = 'postgres://legion_test@127.0.0.1:5433/'
ROWS_PROGRAM = jobs.TOOLS / 'scripts/e2e/lib/dispatch-browser-rows-job.py'


def rows_program():
    spec = importlib.util.spec_from_file_location('dispatch_browser_rows_job', ROWS_PROGRAM)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def shard(name):
    """The groups and the control rows of shard `name`, `I/N` as lib/job.py checked it. Each row of
    the three manifests has one position in the order 1/1 runs them (the groups, the probe groups,
    then the controls), and the row at position p goes to shard p mod N + 1, except that each row of
    a SAME_RUNNER group goes to the shard of the group's first row. The groups come first in that
    order and hold most of the run's tests: dealt round-robin they spread over every shard, where
    contiguous slices would leave them all to the first."""
    index, count = (int(part) for part in name.split('/'))
    rows = GROUPS + PROBE_GROUPS + CONTROL_ROWS
    positions = {row['label']: position for position, row in enumerate(rows)}
    placed = {}
    for group, labels in SAME_RUNNER.items():
        unknown = [label for label in labels if label not in positions]
        if unknown:
            raise jobs.Failure('same-runner group ' + group + ' names no row ' + ', '.join(unknown))
        placed.update(dict.fromkeys(labels, min(positions[label] for label in labels)))
    chosen = [position for position, row in enumerate(rows) if placed.get(row['label'], position) % count == index - 1]
    first_control = len(GROUPS) + len(PROBE_GROUPS)
    return ([rows[position] for position in chosen if position < first_control],
            [rows[position] for position in chosen if position >= first_control])


def control_clients(rows):
    """The entries of CONTROL_CLIENTS, in their order, that one of `rows` runs against."""
    dists = {row.get('dist') for row in rows}
    return [client for client in CONTROL_CLIENTS if 'dist-' + client[0] in dists]


def helper_modules(paths):
    """Selects direct textarea-list source modules, leaving tests and fixtures out."""
    return sorted(path for path in paths if Path(path).parent.as_posix() == HELPER_DIR
                  and Path(path).match('textarea-list-*.ts') and not path.endswith(('.test.ts', '-fixture.ts')))


def build_control_clients(job, dispatch, clients):
    modules = helper_modules(path.relative_to(jobs.SRC).as_posix() for path in (jobs.SRC / HELPER_DIR).iterdir())
    for name, how, what in clients:
        full_helpers = how in ('helpers', 'helpers-replace')
        if how == 'commit':
            controls = {HELPER: job.file_at('fetch-control-' + name, what, CONTROL_FILE)}
        elif full_helpers:
            if how == 'helpers-replace':
                commit, path, passages = what
            else:
                commit = what
            historical = job.files_at('fetch-control-' + name, commit, HELPER_DIR)
            controls = {path: historical[path] for path in helper_modules(historical)}
            if HELPER not in controls:
                raise jobs.Failure('control client ' + name + ': its helper bundle has no ' + HELPER)
        elif how == 'replace':
            path, passages = what
            controls = {path: (jobs.SRC / path).read_bytes()}
        else:
            original = (jobs.SRC / HELPER).read_bytes()
            passage = what.encode()
            if original.count(passage) != 1:
                raise jobs.Failure('control client ' + name + ': its passage is not in ' + HELPER + ' exactly once')
            controls = {HELPER: original.replace(passage, b'')}
        if how in ('replace', 'helpers-replace'):
            for before, after in passages:
                passage = before.encode()
                if path not in controls or controls[path].count(passage) != 1:
                    raise jobs.Failure('control client ' + name + ': its passage is not in ' + path + ' exactly once')
                controls[path] = controls[path].replace(passage, after.encode())
        affected = sorted(set(modules) | set(controls)) if full_helpers else controls
        originals = {path: (jobs.SRC / path).read_bytes() if (jobs.SRC / path).exists() else None for path in affected}
        try:
            if full_helpers:
                for path in modules:
                    if path not in controls:
                        (jobs.SRC / path).unlink()
            for path, control in controls.items():
                (jobs.SRC / path).write_bytes(control)
            job.run('web-build-' + name, ['bun', 'run', 'build:web'], dispatch)
        finally:
            for path, original in originals.items():
                if original is None:
                    (jobs.SRC / path).unlink(missing_ok=True)
                else:
                    (jobs.SRC / path).write_bytes(original)
        shutil.move(str(dispatch / 'web/dist'), str(dispatch / ('web/dist-' + name)))
    job.run('helper-restored', ['git', 'diff', '--exit-code', '--', *modules], jobs.SRC)


def build_main_client(job, dispatch):
    """`main`'s whole client, a web build of a checkout of JOB_BASE, served as web/dist-main."""
    base = job.inputs['base']
    checkout = jobs.WORK / 'tmp/checkouts/main'
    job.checkout('checkout-main', base, checkout)
    job.run('install-main', ['bun', 'install', '--frozen-lockfile'], checkout)
    job.run('contracts-main', ['bun', 'run', 'build:contracts'], checkout / 'packages/dispatch')
    job.run('web-build-main', ['bun', 'run', 'build:web'], checkout / 'packages/dispatch')
    shutil.move(str(checkout / 'packages/dispatch/web/dist'), str(dispatch / 'web/dist-main'))
    job.state['main_client'] = {'commit': base, 'dist': 'web/dist-main'}
    print('MAIN_CLIENT ' + json.dumps(job.state['main_client']), flush=True)
    job.persist()


def copy_probes(job, dispatch):
    probes = {}
    for probe in sorted((HERE / 'browser-probes').glob('*.e2e.ts')):
        target = dispatch / 'e2e' / probe.name
        if target.exists():
            raise jobs.Failure('the checkout already has ' + str(target) + '; a probe of the same name would replace it')
        shutil.copyfile(probe, target)
        probes[probe.name] = hashlib.sha256(probe.read_bytes()).hexdigest()
    probes[EDITOR_SAMPLE.name] = hashlib.sha256(EDITOR_SAMPLE.read_bytes()).hexdigest()
    job.state['probes'] = probes
    print('PROBES ' + json.dumps(probes), flush=True)
    job.persist()


def report_tests(suites):
    """Each test of a Playwright JSON report's `suites`, with its spec's title."""
    for suite in suites:
        for spec in suite.get('specs', []):
            for test in spec['tests']:
                yield spec['title'], test
        yield from report_tests(suite.get('suites', []))


def failed_errors(report):
    """Each test of `report` with a result that did not pass, with each error's spec line and the
    start of its message, colour codes removed, cut to 800 characters."""
    failed = []
    for title, test in report_tests(report['suites']):
        results = [result for result in test['results'] if result['status'] != 'passed']
        errors = [{'line': (error.get('location') or {}).get('line'),
                   'message': re.sub(r'\x1b\[[0-9;]*m', '', error.get('message', ''))[:800]}
                  for result in results for error in result.get('errors', [])]
        if results:
            failed.append({'title': title, 'errors': errors})
    return failed


def row_verdict(verdicts, row, code, log_text, report):
    """The application's row verdict, with a pass also held to Playwright's JSON report.

    The line reporter prints a title as its test starts and lists only failed, interrupted and
    flaky titles, so only the JSON report's per-test outcome says which tests ran and passed. The
    row's `titles` are frozen in its manifest, never read from the tests that ran, so a deleted,
    renamed, skipped or repeated test stays visible as a missing, unexpected or duplicate title."""
    verdict = verdicts.row_verdict(row, code, log_text)
    if row['expect'] != 'pass':
        return verdict

    ran, passed, skipped = Counter(), Counter(), []
    if report is not None:
        for title, test in report_tests(report['suites']):
            ran[title] += 1
            results = test['results']
            if test['status'] == 'skipped':
                skipped.append(title)
            if (test['status'] == 'expected' and test['expectedStatus'] == 'passed'
                    and results and all(result['status'] == 'passed' for result in results)):
                passed[title] += 1
    expected = ran if row.get('titles') is None else Counter(row.get('titles', []))
    missing = sorted((expected - passed).elements())
    unexpected = sorted((ran - expected).elements())
    duplicates = sorted(title for title, count in ran.items() if count > 1)
    held = verdict['held'] and bool(expected) and passed == expected and ran == expected and not skipped
    return {**verdict, 'held': held, 'expected_titles': sum(expected.values()), 'passed_tests': sorted(passed.elements()),
            'skipped_tests': skipped, 'missing_titles': missing, 'unexpected_titles': unexpected, 'duplicate_titles': duplicates}


def key_response_references(entries):
    """The reference of each pair of KEY_RESPONSE_PAIRS, from `entries` (key-response-reference.json):
    the median of main's ninth-fastest over the runs the entry names, or None while it names none."""
    references = {}
    for entry in entries:
        pair = (entry.get('workload'), entry.get('count'), entry.get('key'))
        runs = entry.get('runs')
        if pair not in KEY_RESPONSE_PAIRS or pair in references or not isinstance(runs, list) or not all(
                isinstance(run, dict) and isinstance(run.get('run'), str)
                and isinstance(run.get('ninth'), (int, float)) for run in runs):
            raise jobs.Failure('key-response-reference.json: ' + json.dumps(entry) + ' is no entry of a workload and key, '
                               'each pair once, with runs of a run id and a ninth-fastest reading')
        references[pair] = statistics.median(run['ninth'] for run in runs) if runs else None
    if set(references) != set(KEY_RESPONSE_PAIRS):
        raise jobs.Failure('key-response-reference.json names no entry for '
                           + json.dumps(sorted(set(KEY_RESPONSE_PAIRS) - set(references))))
    return references


def key_response_verdict(head, main, reference):
    """`pass` where the head's ninth-fastest is at most KEY_RESPONSE_LIMIT_MS; else `void` where
    main's ninth-fastest is more than KEY_RESPONSE_VOID_RATIO times its reference, a runner too slow
    to judge the head on, and `fail` where it is not or no run names a reference."""
    if head <= KEY_RESPONSE_LIMIT_MS:
        return 'pass'
    if reference is not None and main > KEY_RESPONSE_VOID_RATIO * reference:
        return 'void'
    return 'fail'


def ninth_fastest(report):
    """The ninth-fastest of the ten times of each `OUTLINE_KEY_P90` record that the tests of a
    Playwright JSON report printed, by its workload, count and key."""
    readings = {}
    prefix = 'OUTLINE_KEY_P90 '
    for _, test in report_tests(report['suites']):
        for result in test['results']:
            for chunk in result.get('stdout', []):
                text = chunk['text'] if 'text' in chunk else base64.b64decode(chunk['buffer']).decode('utf-8', 'replace')
                for line in text.splitlines():
                    if line.startswith(prefix):
                        record = json.loads(line[len(prefix):])
                        if len(record['times']) != 10:
                            raise jobs.Failure('an OUTLINE_KEY_P90 record holds no ten times: ' + line)
                        readings[(record['workload'], record['count'], record['key'])] = sorted(record['times'])[8]
    return readings


def key_response(rows):
    """The verdict of each head reading of KEY_RESPONSE_PAIRS and each slow-key reading of
    SLOW_KEY_PAIRS among `rows`, the shard's rows, against main's client's reading of the same Job,
    read from the rows' Playwright reports; none where the shard holds no row on main's client.
    Answers the verdicts and each failure: a head verdict other than `pass`, and a slow-key verdict
    other than `fail`. A pair with a reading missing is `missing`."""
    dists = {row.get('dist') for row in rows}
    if 'dist-main' not in dists:
        return [], []
    references = key_response_references(KEY_RESPONSE_REFERENCE)
    readings = {}
    for row in rows:
        if row['label'] not in SAME_RUNNER['key-response-timing']:
            continue
        try:
            report = json.loads((jobs.OUT / 'browser/reports' / (row['label'] + '.json')).read_text())
        except (OSError, ValueError):
            continue
        for pair, ninth in ninth_fastest(report).items():
            readings[(row.get('dist', 'dist'), pair)] = ninth

    def ms(reading):
        return 'none' if reading is None else f'{reading:.1f} ms'

    judged, failures = [], []
    for client, name, pairs, must in (('dist', 'head', KEY_RESPONSE_PAIRS, 'pass'),
                                      ('dist-slow-key', 'slow-key', SLOW_KEY_PAIRS, 'fail')):
        if client == 'dist-slow-key' and client not in dists:
            continue
        for pair in pairs:
            workload, count, key = pair
            head, main, reference = readings.get((client, pair)), readings.get(('dist-main', pair)), references[pair]
            verdict = 'missing' if head is None or main is None else key_response_verdict(head, main, reference)
            ratio = None if verdict == 'missing' or main == 0 else head / main
            judged.append({'client': client, 'workload': workload, 'count': count, 'key': key, 'head': head, 'main': main,
                           'ratio': ratio, 'reference': reference, 'verdict': verdict, 'must': must})
            print(f'KEY_RESPONSE {workload} {count} {key}: {name} {ms(head)}, main {ms(main)}, ratio '
                  + ('none' if ratio is None else f'{ratio:.2f}') + f', reference: {ms(reference)}, verdict: {verdict}'
                  + ('' if client == 'dist' else f' (control, must be {must})'), flush=True)
            if verdict != must:
                failures.append(f'{workload} {count} {key}: {verdict}' if client == 'dist'
                                else f'{workload} {count} {key} on {client}: {verdict}, must be {must}')
    return judged, failures


def run_row(job, verdicts, server, dispatch, label, entry, expect, dist=None, titles=(), fail_at=None):
    """One spec file, with its grep where `entry` is `<spec>::<grep>`, as row `label`; returns
    whether it held. `titles` of None holds the row to every test it ran passing, where no title
    list is frozen for it."""
    spec, _, grep = entry.partition('::')
    row = {'label': label, 'entry': entry, 'expect': expect, 'grep': grep or None, 'client': dist or 'dist',
           'titles': None if titles is None else list(titles), 'fail_at': fail_at}
    database = 'rows_' + re.sub(r'[^a-z0-9]', '_', label.lower())
    pg = dict(os.environ, PGHOST='127.0.0.1', PGPORT='5433', PGUSER='legion_test', PGDATABASE='postgres')
    subprocess.run([str(PG_BIN / 'createdb'), database], env=pg, check=True)
    report_path = jobs.OUT / 'browser/reports' / (label + '.json')
    report_path.unlink(missing_ok=True)
    env = dict(os.environ, DATABASE_URL=PG_URL + database, LEGION_TEST_PG_DSN=PG_URL + 'postgres', DISPATCH_E2E_SERVER_BIN=str(server),
               GOFLAGS='-p=2', GOMAXPROCS='2', NODE_OPTIONS='--max-old-space-size=1536',
               PLAYWRIGHT_JSON_OUTPUT_FILE=str(report_path), DISPATCH_EDITOR_SAMPLE=str(EDITOR_SAMPLE))
    if dist:
        env['DISPATCH_E2E_SERVER_WEB_DIST'] = str(dispatch / 'web' / dist)
    command = ['bunx', 'playwright', 'test', '--config', 'e2e/playwright.config.ts', '--project=' + ('stub' if '.stub.' in spec else 'chromium'),
               '--workers=1', '--retries=0', spec, '--reporter=line,json',
               '--output=' + str(jobs.OUT / 'browser/test-results' / label / spec.replace('/', '_'))]
    if grep:
        command += ['--grep', grep]
    try:
        code = job.run('row-' + label, command, dispatch, env, ok=None, quiet=True)
    finally:
        subprocess.run([str(PG_BIN / 'dropdb'), '--if-exists', database], env=pg)
        subprocess.run([str(PG_BIN / 'dropdb'), '--if-exists', database + '_broker'], env=pg)
    report, report_error = None, None
    try:
        report = json.loads(report_path.read_text())
    except (OSError, ValueError) as error:
        report_error = str(error)
    verdict = row_verdict(verdicts, row, code, (jobs.LOGS / ('row-' + label + '.log')).read_text(errors='replace'), report)
    if report_error:
        verdict['report_error'] = report_error
    job.state['rows'][label] = {**row, 'exit': code, **verdict}
    job.persist()
    print('ROW ' + label + ' exit=' + str(code) + ' expect=' + expect + ' held=' + str(verdict['held']).lower() + ' '
          + json.dumps(verdict['totals']) + ' failed: ' + json.dumps(verdict['failed_tests'])
          + ' missing: ' + json.dumps(verdict.get('missing_titles', []))
          + ' unexpected: ' + json.dumps(verdict.get('unexpected_titles', []))
          + ' duplicate: ' + json.dumps(verdict.get('duplicate_titles', []))
          + ' skipped: ' + json.dumps(verdict.get('skipped_tests', [])), flush=True)
    if not verdict['held'] and report is not None:
        # The row's own log and report reach the run's artifacts only when the Job ends, so a run
        # cut off by its deadline would keep no cause of a failed test anywhere.
        print('ROW_ERRORS ' + label + ' ' + json.dumps(failed_errors(report)), flush=True)
    return verdict['held']


def body(job):
    groups, controls = shard(job.inputs['shard'])
    if job.inputs['rows']:
        chosen = re.compile(job.inputs['rows'])
        groups = [row for row in groups if chosen.search(row['label'])]
        controls = [row for row in controls if chosen.search(row['label'])]
        if not groups and not controls:
            raise jobs.Failure('JOB_ROWS ' + repr(job.inputs['rows']) + ' finds no row of shard ' + job.inputs['shard'])
    clients = control_clients(groups + controls)
    main_client = any(row.get('dist') == 'dist-main' for row in groups + controls)
    if main_client:
        key_response_references(KEY_RESPONSE_REFERENCE)
    job.state['shard'] = {'shard': job.inputs['shard'], 'rows': job.inputs['rows'] or None,
                          'manifest_rows': len(GROUPS) + len(PROBE_GROUPS) + len(CONTROL_ROWS),
                          'labels': [row['label'] for row in groups + controls]}
    print('BROWSER_SHARD ' + json.dumps(job.state['shard']), flush=True)
    job.persist()
    verdicts = rows_program()
    src = jobs.SRC
    dispatch = src / 'packages/dispatch'
    job.run('install-head', ['bun', 'install', '--frozen-lockfile'], src)
    job.run('contracts', ['bun', 'run', 'build:contracts'], dispatch)
    build_control_clients(job, dispatch, clients)
    if main_client:
        build_main_client(job, dispatch)
    job.run('web-build', ['bun', 'run', 'build:web'], dispatch)
    job.run('harness-server', ['go', 'build', '-o', './dispatch-e2e', './cmd/dispatch'], src / 'packages/envoy')
    server = src / 'packages/envoy/dispatch-e2e'
    job.state['entries'] = {name: verdicts.entry_bundle(dispatch / 'web' / name)
                            for name in ['dist'] + ['dist-' + client[0] for client in clients] + (['dist-main'] if main_client else [])}
    print('ENTRIES ' + json.dumps(job.state['entries']), flush=True)
    pg_dir = Path(job.inputs['runner_temp']) / 'pg'
    pg_dir.mkdir()
    job.run('initdb', [PG_BIN / 'initdb', '-D', pg_dir / 'data', '--auth=trust', '-U', 'legion_test'], pg_dir)
    job.run('pg-start', [PG_BIN / 'pg_ctl', '-D', pg_dir / 'data', '-l', jobs.LOGS / 'postgres.log', '-w', '-o',
                         '-p 5433 -k ' + str(pg_dir) + ' -c listen_addresses=127.0.0.1 -c shared_preload_libraries=pg_textsearch',
                         'start'], pg_dir)
    copy_probes(job, dispatch)
    job.state['rows'] = {}
    failed = [group['label'] for group in groups
              if not run_row(job, verdicts, server, dispatch, group['label'], group['entry'], 'pass', group.get('dist'), group['titles'])]
    wrong = [row['label'] for row in controls
             if not run_row(job, verdicts, server, dispatch, row['label'], row['entry'], 'pass' if row['expect'] == 0 else 'fail', row['dist'],
                            row.get('titles', []), row.get('fail_at'))]
    job.state['key_response'], timing = key_response(groups + controls)
    job.state['verdicts'] = {'failed_groups': failed, 'wrong_controls': wrong, 'key_response': timing}
    job.persist()
    print('BROWSER_RESULT ' + json.dumps({'failed': failed, 'wrong_controls': wrong, 'key_response': timing}), flush=True)
    if failed or wrong or timing:
        raise jobs.Failure('browser rows failed: ' + json.dumps({'failed': failed, 'wrong_controls': wrong, 'key_response': timing}))


def collect(job):
    server = jobs.SRC / 'packages/envoy/dispatch-e2e'
    client = jobs.SRC / 'packages/dispatch/web/dist'
    contracts = jobs.SRC / 'packages/contracts/dist'
    tested = job.state.get('tested')
    if tested is None or not server.is_file() or not client.is_dir() or not contracts.is_dir():
        return
    built = jobs.OUT / 'browser/build'
    built.mkdir(parents=True, exist_ok=True)
    shutil.copy2(server, built / 'dispatch-e2e')
    shutil.copytree(client, built / 'web-dist')
    shutil.copytree(contracts, built / 'contracts-dist')
    (built / 'tested.json').write_text(json.dumps(tested, indent=2) + '\n')
    print('BROWSER_BUILD ' + json.dumps({'directory': 'browser/build', 'tested': tested}), flush=True)


if __name__ == '__main__':
    jobs.main('browser', body, collect)

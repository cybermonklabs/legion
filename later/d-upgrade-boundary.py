#!/usr/bin/env python3
"""The halves of the four upgrade schedules of Claude Code before and after the upgrade. See d-upgrade-boundary.md.

  wire LIB_DIR                       adds the end of the first half to a copy of the driver
  first --build SHA --role ROLE      matrix and commands of the first halves alone on one build
  paired --d SHA --e SHA             matrix and commands of whole schedules from D to E
  read-control DIR... --build SHA   qualify only the records-on failure after ordinary handling
  read DIR... --d SHA [--e SHA]      what saved evidence says of each half
"""
import argparse
import json
from pathlib import Path
import re
import subprocess

T = Path('/legion/scratch/tmp/tester')
W = '/legion/workspaces/cybermonklabs/legion/infra-8612'
DECIDING, DIAGNOSTIC = '2.1.311', '2.1.358'
CASES = ('legacy-takeover', 'return-and-back', 'cut-command', 'pasted-card')
OLD = {
    'dec5ec719e74cee2dbc16d58b82b62f3326f426a': 'an old D',
    '9b8f8ab8d255a1d9dadb06c56495328647d7953a': 'an old D',
    'd1d5492c11b52fb200b1bd7d100c5d04a46c37f2': 'an old D',
    'ca10871684dcb8448c7228ff380c0e92161795f7': 'an old E',
    '8c04f6111e940c17d88174172462044face9995f': 'an old E',
    '08394e736b1d4e21239b85be11ba9ced19acf5f8': 'an old E',
    '90f6f1b36ec8bf9f25826f6edd9b7a0be7daef6f': 'an old whole branch',
    '988ba57919610cf47144b3caa79e7ba6a484cac6': 'an old whole branch',
    'e0809d5af782e1853c1962006a1bbb566ff384d3': 'an old whole branch',
    '849cd13508d56453563e63e6e5b2517e5057de7c': 'an old C',
    '6c694e78fbb74b9db36e2f85e72ce183a75e03e1': 'an old C',
}


def git(*args):
    return subprocess.run(['git', '-C', W, *args], capture_output=True, text=True)


def ancestor(old, new):
    return git('merge-base', '--is-ancestor', old, new).returncode == 0


def build(value):
    if not re.fullmatch('[0-9a-f]{40}', value):
        raise SystemExit(f'{value} is not a full commit id')
    if git('cat-file', '-e', f'{value}^{{commit}}').returncode:
        raise SystemExit(f'{value} is not a commit in {W}; fetch it first')
    return value


def final(name, value):
    build(value)
    for old, what in OLD.items():
        if value == old or ancestor(value, old):
            raise SystemExit(f'{name} {value} is {what}, or older than it ({old[:8]})')
    return value


def wire(lib):
    lib = Path(lib)

    def replace(name, *changes):
        path = lib / name
        text = path.read_text()
        for old, new in changes:
            if text.count(old) != 1:
                raise SystemExit(f'{name} holds {text.count(old)} times, not once: {old!r}')
            text = text.replace(old, new)
        path.write_text(text)

    helper = 'import { firstHalf } from "./host-records-upgrade-boundary";\n'
    replace('../host-records-relay.ts',
            ('import { Scenarios } from "./lib/host-records-scenarios";\n',
             'import { Scenarios } from "./lib/host-records-scenarios";\n'
             'import {\n  checkHalf,\n  endsAtTheUpgrade,\n  halves,\n  requireFirstHalf,\n'
             '} from "./lib/host-records-upgrade-boundary";\n'),
            ('  const selected = await selectedSchedules(selection);\n',
             '  const selected = await selectedSchedules(selection);\n  checkHalf(selection, selected);\n'),
            ('        await scenarios.run(schedule, dir);\n',
             '        await scenarios.run(schedule, dir);\n        requireFirstHalf(schedule, dir);\n'),
            ('      const outcome: { verdict: "pass" | "refused" | "fail"; reason?: string } =\n'
             '        problem === undefined ? { verdict: "pass" } : failure(problem);\n',
             '      const outcome: { verdict: "pass" | "first-half" | "refused" | "fail"; reason?: string } =\n'
             '        problem === undefined\n'
             '          ? { verdict: endsAtTheUpgrade() ? "first-half" : "pass" }\n'
             '          : failure(problem);\n'
             '      const half = halves(schedule, dir);\n'),
            ('        ...outcome,\n', '        ...outcome,\n        ...half,\n'),
            ('${schedule.case}/${schedule.name}`;\n      if (problem === undefined)',
             '${schedule.case}/${schedule.name}${half.firstHalf === undefined ? "" : ` (first half ${half.firstHalf})`}`;\n'
             '      if (problem === undefined)'),
            ('          complete,\n',
             '          complete: complete && !endsAtTheUpgrade(),\n'
             '          onlyFirstHalf: endsAtTheUpgrade(),\n'),
            ('          verdict: failed ? "fail" : refused ? "refused" : "pass",\n',
             '          verdict: failed\n            ? "fail"\n            : refused\n              ? "refused"\n'
             '              : endsAtTheUpgrade()\n                ? "first-half"\n                : "pass",\n'))
    replace('host-records-return.ts',
            ('  readonly losesFiles?: boolean;\n',
             '  readonly losesFiles?: boolean;\n'
             '  /** Runs before the head first starts; the schedule ends there if it returns true. */\n'
             '  readonly boundary?: (sent: readonly ReturnedMessage[]) => Promise<boolean>;\n'),
            ('  const sent = await both("base");\n  await changeBuild("head");\n',
             '  const sent = await both("base");\n  if (await options.boundary?.(sent)) return;\n'
             '  await changeBuild("head");\n'))
    replace('host-records-cut-command.ts',
            ('  readonly mayShow: boolean;\n',
             '  readonly mayShow: boolean;\n'
             '  /** Runs before the head first starts; the schedule ends there if it returns true. */\n'
             '  readonly boundary?: () => Promise<boolean>;\n'),
            ('  await handle("before-the-upgrade");\n  await changeBuild("head");\n',
             '  await handle("before-the-upgrade");\n  if (await options.boundary?.()) return;\n'
             '  await changeBuild("head");\n'))
    replace('host-records-transitions.ts',
            ('import { forgeNextEvent } from "./host-records-terminal";\n',
             'import { forgeNextEvent } from "./host-records-terminal";\n' + helper),
            ('  await host.capture("base-plugin-before-upgrade");\n  await host.kill();\n',
             '  await host.capture("base-plugin-before-upgrade");\n  await host.kill();\n'
             '  const forged = scenarios.relay.deliveries.find(\n'
             '    ({ session, data }) => session === host.id && data.includes(`"${forgedEventId}"`)\n  );\n'
             '  assert(forged, "The session got no message under the forged id");\n'
             '  const endsHere = await firstHalf(scenarios, host, [\n'
             '    { words: oldCardWords, delivery: oldCardDelivery },\n'
             '    { words: oldPersonWords, delivery: oldPersonDelivery },\n'
             '    { words: JSON.parse(forged.data).payload_summary, delivery: forged },\n  ]);\n'
             '  if (endsHere) return;\n'))
    replace('host-records-pasted-cards.ts',
            ('import { startBusyTurn } from "./host-records-terminal";\n',
             'import { startBusyTurn } from "./host-records-terminal";\n' + helper),
            ('  turns.rows = turns.rows.filter((row: Json) => row.message_id !== second.id);\n',
             '  const read = await Promise.all(\n'
             '    [listed, unlisted].map(async ({ words }) => ({\n'
             '      words,\n      delivery: await relay.delivery(reader.id, words),\n    }))\n  );\n'
             '  const posted = [\n'
             '    { words: listed.words, delivery: first.delivery },\n'
             '    { words: unlisted.words, delivery: second.delivery },\n  ];\n'
             '  if (await firstHalf(scenarios, host, posted, [{ host: reader, messages: read }])) return;\n'
             '  turns.rows = turns.rows.filter((row: Json) => row.message_id !== second.id);\n'))
    replace('host-records-scenarios.ts',
            ('import { unreadLosses } from "./host-records-unread-losses";\n',
             'import { unreadLosses } from "./host-records-unread-losses";\n'
             'import { type BaseMessage, firstHalf } from "./host-records-upgrade-boundary";\n'),
            ('    await host.capture(`before-${build}-${host.generation}`);\n    await host.kill();\n'
             '    await between?.();\n',
             '    if (host.active) {\n      await host.capture(`before-${build}-${host.generation}`);\n'
             '      await host.kill();\n    }\n    await between?.();\n'),
            ('  private async commandCut(host: Host): Promise<void> {\n',
             '  private async commandCut(host: Host): Promise<void> {\n    const sent: BaseMessage[] = [];\n'),
            ('      handle: (label) => this.take(host, marker(label)),\n',
             '      handle: async (label) => {\n        const words = marker(label);\n'
             '        sent.push({ words, delivery: await this.take(host, words) });\n      },\n'),
            ('      mayShow: host.placement === "pod",\n',
             '      mayShow: host.placement === "pod",\n'
             '      boundary: host.placement === "pod" ? undefined : () => firstHalf(this, host, sent),\n'),
            ('    await returnAndBack({\n      losesFiles,\n',
             '    await returnAndBack({\n      losesFiles,\n'
             '      boundary: losesFiles ? undefined : (sent) => firstHalf(this, host, sent),\n'),
            ('    await host.capture("returned-and-back");\n',
             '    if (host.active) await host.capture("returned-and-back");\n'))
    print('upgrade boundary wired: 4 schedules')


def emit(kind, product, base, half):
    env = 'HOST_RECORDS_UPGRADE_HALF=first' if half else ''
    groups = (CASES[1:2],) if kind == 'records-on' else (CASES[:2], CASES[2:])
    rows = []
    for version in (DECIDING, DIAGNOSTIC):
        for number, pair in enumerate(groups, 1):
            rows.append('|'.join((f'{kind}-{version}-{number}', 'claude', base, version, env,
                                  ' '.join(f'upgrade/{name}' for name in pair), '')))
    stem = f'd-boundary-{kind}-{base[:8]}' + ('' if product == base else f'-{product[:8]}')
    matrix, commit = T / 'later' / f'{stem}.txt', T / 'later' / f'{stem}.commit'
    matrix.write_text('\n'.join(rows) + '\n')
    print(f'matrix {matrix}\n' + '\n'.join(rows))
    print('\nRun:\n' + ' && \\\n'.join((
        f'grep -q d-upgrade-boundary.py {T}/later/driver.sh',
        f'bash {T}/later/driver.sh {product} {matrix} {commit}',
        f'suffix={stem}-$(cut -c1-8 {commit})',
        f'test ! -e {T}/sched-$suffix',
        f'bash {T}/sched.sh $suffix {product} $(cat {commit}) {matrix}')))


def first(args):
    sha = final('D', args.build) if args.role == 'd' else build(args.build)
    if args.role != 'records-on' and ancestor(sha, 'origin/main') != (args.role == 'reference'):
        raise SystemExit(f'{sha} is {"not " if args.role == "reference" else ""}on origin/main, so its role is not {args.role}')
    emit(args.role, sha if args.rig is None else build(args.rig), sha, True)


def paired(args):
    d, e = final('D', args.d), final('E', args.e)
    if d == e or ancestor(e, d):
        raise SystemExit('E is D, or older than D')
    if not ancestor(d, e) and not git('branch', '-r', '--contains', d).stdout.strip():
        raise SystemExit(f'D {d} is neither in E nor on a branch of origin, so a machine cannot fetch it')
    emit('paired', e, d, False)


def report_metadata(file, report, tested_shas, rig=None):
    tested = report.get('testedCommit')
    if not isinstance(tested, str):
        raise SystemExit(f'{file}: missing testedCommit')
    build(tested)
    if tested not in tested_shas:
        raise SystemExit(f'{file}: testedCommit {tested} is not a reviewed --tested commit')
    parents = git('rev-list', '--parents', '-n', '1', tested)
    if parents.returncode:
        raise SystemExit(f'{file}: cannot read testedCommit parents: {parents.stderr.strip()}')
    if not isinstance(report.get('onlyFirstHalf'), bool):
        raise SystemExit(f'{file}: missing onlyFirstHalf')
    if not isinstance(report.get('results'), list):
        raise SystemExit(f'{file}: missing results')
    return tested, parents.stdout.split() == [tested, rig or report['selection']['base']]


def boundary(file, result, base, half_only):
    proof = file.parent / 'claude/upgrade' / result['name'] / 'first-half.json'
    half = json.loads(proof.read_text()) if proof.is_file() else {}
    matches = (half.get('base') == base and half.get('claude') == result['hostPins']['version']
               and half.get('endsHere') is half_only
               and isinstance(half.get('basePlugin'), str)
               and half['basePlugin'].endswith('/stack/base/plugin')
               and isinstance(half.get('basePluginSHA256'), str)
               and re.fullmatch('[0-9a-f]{64}', half['basePluginSHA256']) is not None
               and half['basePluginSHA256'] != '0' * 64
               and half.get('setupComplete') is True
               and isinstance(half.get('sessions'), list) and bool(half['sessions'])
               and all(session.get('generation') == 1
                       and session.get('plugin') == half['basePlugin'] + '/dist/envoy-channel.js'
                       for session in half['sessions']))
    return half, matches


def read_control(args):
    product = build(args.build)
    rig = product if args.rig is None else build(args.rig)
    found = {}
    for file in sorted(path for root in args.dirs for path in Path(root).rglob('report.json')):
        report = json.loads(file.read_text())
        if report.get('selection', {}).get('base') != product:
            raise SystemExit(f'{file}: records-on base is not {product}')
        tested, exact_rig = report_metadata(file, report, args.tested, rig)
        if not exact_rig:
            raise SystemExit(f'{file}: records-on testedCommit is not one driver commit on rig {rig}')
        if len(report['results']) != 1:
            raise SystemExit(f'{file}: records-on must run only upgrade/return-and-back')
        result = report['results'][0]
        if (result.get('host'), result.get('case'), result.get('name')) != ('claude', 'upgrade', 'return-and-back'):
            raise SystemExit(f'{file}: records-on ran another schedule')
        version = result.get('hostPins', {}).get('version')
        if version not in (DECIDING, DIAGNOSTIC):
            raise SystemExit(f'{file}: missing or unsupported Claude version {version}')
        half, matches = boundary(file, result, product, True)
        reason = (result.get('reason') or '').split('\n')[0]
        expected = 'The base release kept host records for Claude Code'
        qualified = (matches and report['onlyFirstHalf'] is True
                     and report.get('verdict') == 'fail' and report.get('stackExit') == 0
                     and report.get('notRun') == [] and result.get('verdict') == 'fail'
                     and half.get('complete') is False and result.get('firstHalf') == 'not complete'
                     and reason in (expected, f'AssertionError [ERR_ASSERTION]: {expected}')
                     and any(session.get('recordFiles') for session in half.get('sessions', [])))
        found.setdefault(version, []).append(qualified)
        print(f'records-on {version}: {"expected failure" if qualified else "unqualified"}: {file}: {reason}')
    if any(not found.get(version) or not all(found[version]) for version in (DECIDING, DIAGNOSTIC)):
        raise SystemExit('The records-on control is not qualified on both Claude versions')
    print('Only the no-host-records assertion has a qualified control; this gives no D credit.')


def read(args):
    d = build(args.d)
    e = None if args.e is None else build(args.e)
    rig = None if args.rig is None else build(args.rig)
    firsts, seconds, ignored = {}, {}, []
    for file in sorted(path for root in args.dirs for path in Path(root).rglob('report.json')):
        report = json.loads(file.read_text())
        if not isinstance(report.get('selection'), dict) or not isinstance(report['selection'].get('base'), str):
            raise SystemExit(f'{file}: missing selection.base')
        if report['selection']['base'] != d:
            ignored.append(f'{file}: base {report["selection"]["base"]}')
            continue
        tested, exact_d = report_metadata(file, report, args.tested, rig)
        if not report['results']:
            ignored.append(f'{file}: no schedule ran')
        for result in report['results']:
            if (result['host'], result['case']) != ('claude', 'upgrade') or result['name'] not in CASES:
                continue
            version = result.get('hostPins', {}).get('version')
            if version not in (DECIDING, DIAGNOSTIC):
                raise SystemExit(f'{file}: missing or unsupported Claude version {version}')
            key = (result['name'], version)
            half, matches = boundary(file, result, d, report['onlyFirstHalf'])
            holds = (matches and result.get('firstHalf') == 'complete' and half.get('complete') is True
                     and (report['onlyFirstHalf'] is False
                          or (result['verdict'] == 'first-half' and report.get('verdict') == 'first-half'
                              and report.get('stackExit') == 0 and report.get('notRun') == [])))
            reason = (result.get('reason') or 'no complete first-half.json with the required base, version and setup metadata').split('\n')[0]
            if not holds:
                firsts.setdefault(key, []).append((False, f'{result["verdict"]}: {reason}'))
            elif exact_d and report['onlyFirstHalf']:
                firsts.setdefault(key, []).append((True, 'complete on the requested base and reviewed rig'))
            else:
                ignored.append(f'{file}: {result["name"]} first half is complete, but this is a paired run '
                               f'or testedCommit {tested} is not one driver commit on rig {rig or d}')
            if report['onlyFirstHalf'] or not holds:
                continue
            if e is None or not (tested == e or ancestor(e, tested)):
                ignored.append(f'{file}: second half on {tested}, which does not hold --e')
                continue
            green = result['verdict'] == 'pass'
            seconds.setdefault(key, []).append((green, 'pass' if green else f'{result["verdict"]}: {reason}'))
    say = lambda found: ' / '.join(text for _, text in found) if found else 'not run'
    held = []
    for version in (DECIDING, DIAGNOSTIC):
        for name in CASES:
            key = (name, version)
            found = firsts.get(key, [])
            if not found or not all(holds for holds, _ in found):
                held.append(f'{name} {version}')
            weight = 'decides E' if version == DECIDING else 'diagnostic for E'
            print(f'{name} {version}\n  first half (decides D): {say(found)}\n'
                  f'  second half ({weight}): {say(seconds.get(key))}')
    for line in ignored:
        print(f'not counted: {line}')
    if held:
        raise SystemExit(f'D is not shown yet: {", ".join(held)}')
    print('Each first half is complete on the requested base and reviewed rig. That says nothing of E.')


parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
commands = parser.add_subparsers(dest='command', required=True)
command = commands.add_parser('wire')
command.add_argument('lib')
command = commands.add_parser('first')
command.add_argument('--build', required=True)
command.add_argument('--role', required=True, choices=('d', 'reference', 'records-on'))
command.add_argument('--rig', help='Driver runtime commit when it differs from the packed base plugin')
command = commands.add_parser('paired')
command.add_argument('--d', required=True)
command.add_argument('--e', required=True)
command = commands.add_parser('read')
command.add_argument('dirs', nargs='+')
command.add_argument('--d', required=True)
command.add_argument('--e')
command.add_argument('--rig', help='Driver runtime parent when it differs from the packed base plugin')
command.add_argument('--tested', required=True, action='append', type=build, help='Exact reviewed driver commit; repeat for each permitted commit')
command = commands.add_parser('read-control')
command.add_argument('dirs', nargs='+')
command.add_argument('--build', required=True)
command.add_argument('--rig', help='Driver runtime parent, when the packed base plugin is from another commit')
command.add_argument('--tested', required=True, action='append', type=build, help='Exact reviewed driver commit; repeat for each permitted commit')
args = parser.parse_args()
if args.command == 'wire':
    wire(args.lib)
else:
    {'first': first, 'paired': paired, 'read': read, 'read-control': read_control}[args.command](args)

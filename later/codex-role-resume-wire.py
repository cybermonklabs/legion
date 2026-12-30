import json
from pathlib import Path
import sys

root = Path(sys.argv[1]).resolve()
fixture = root / 'host-records-codex-role-resume.ts'
if fixture.read_text().count('export async function codexLoadedRoleResume(') != 1:
    raise SystemExit(f'REFUSED {fixture}: no unique implementation')


def once(text, before, after, path):
    if text.count(before) != 1:
        raise SystemExit(f'REFUSED {path}: expected one anchor {before!r}, got {text.count(before)}')
    return text.replace(before, after)


def exported(path, declarations):
    text = path.read_text()
    for declaration in declarations:
        plain = f'\n{declaration}'
        public = f'\nexport {declaration}'
        if text.count(public) == 1 and plain not in text:
            continue
        text = once(text, plain, public, path)
    return text


changes = {}
for filename, declarations in (
    ('host-records-codex-fork-topics.ts', ('function ownFollows(', 'async function nativeFork(', 'async function nativeResume(')),
    ('host-records-codex-role-new.ts', ('type Message = ', 'function find(', 'function engineOf(', 'function stopped(')),
):
    path = root / filename
    changes[path] = exported(path, declarations)

pod = (root / 'host-records-codex-pod.ts').read_text()
for declaration in ('const AFTER_THE_RUN_SECS = ', 'function unloadThreadsAfter(', 'const QUEUE_LOOK_MS = ',
                    'function threadsThatShow(', 'async function shownOnce(', 'function isQueued('):
    if pod.count(f'\nexport {declaration}') != 1:
        raise SystemExit(f'REFUSED pod helper was not already exported: {declaration}')

schedules_path = root / 'host-records-codex-schedules.ts'
scenarios_path = root / 'host-records-codex-scenarios.ts'
schedules = schedules_path.read_text()
scenarios = scenarios_path.read_text()
if 'name: "loaded-role-resume"' in schedules or 'codexLoadedRoleResume' in scenarios:
    raise SystemExit('REFUSED held-role resume is already registered')
table = 'export const codexSchedules: readonly CodexSchedule[] = [\n'
schedules = once(schedules, table, table +
    '  { host: "codex", case: "handled", name: "loaded-role-resume", placement: ["local"] },\n', schedules_path)
anchor = 'import { CodexModel } from "./host-records-codex-model";'
scenarios = once(scenarios, anchor,
    'import { codexLoadedRoleResume } from "./host-records-codex-role-resume";\n' + anchor, scenarios_path)
anchor = '      switch (`${schedule.case}/${schedule.name}`) {\n'
scenarios = once(scenarios, anchor, anchor +
    '        case "handled/loaded-role-resume":\n          await codexLoadedRoleResume(this, dir);\n          break;\n', scenarios_path)
changes[schedules_path] = schedules
changes[scenarios_path] = scenarios
for path, text in changes.items():
    path.write_text(text)
print(json.dumps({'selector': 'handled/loaded-role-resume', 'host': 'codex', 'placement': 'local',
                  'store': 'file', 'startsHosts': False, 'exportsOnlyForHelpers': True}, indent=2))

"""code-mode-controls-extra.py FINAL_D_SHA PATCH_DIR

Writes two product-only controls against the named commit. Starts no process of the host, build or test.
Exit 2 means an anchor did not fit; none of the generated patches then counts as prepared.
"""
import difflib
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys

W = '/legion/workspaces/cybermonklabs/legion/infra-8612'
TAKES = 'packages/claude-envoy/src/codex/codex-takes.ts'
ROWS = 'packages/claude-envoy/src/codex/codex-record-rows.ts'
RULES = {
    'hook-no-finished-recovery': {
        TAKES: [(
            '    if (finishedAt === undefined || (await hasProcessEnded(codex))) return true\n',
            '    if (finishedAt === undefined) return false\n'
            '    if (await hasProcessEnded(codex)) return true\n',
        )],
    },
    'hook-ended-after-step': {
        TAKES: [(
            '    if (!(await hasProcessEnded(hook))) return false\n',
            '    if (!(await hasProcessEnded(hook))) {\n'
            '      if (turnId === null) return false\n'
            '      const ended = await ask(sessionId, () => records.of(sessionId).endedTurnCalls(thread, turnId))\n'
            '      return ended.value !== undefined\n'
            '    }\n',
        )],
        ROWS: [(
            '        const call = callId(row)\n'
            '        if (call !== undefined) calls.add(call)\n',
            '        const call = callId(row)\n'
            '        if (call !== undefined) calls.add(call)\n'
            '        const payload = jsonObject(row["payload"])\n'
            '        if (row["type"] === "response_item" && String(payload?.["type"]).endsWith("_output")) {\n'
            '          const outputCall = payload?.["call_id"]\n'
            '          if (typeof outputCall === "string") calls.add(`control-output:${outputCall}`)\n'
            '        }\n',
        ), (
            '      if (endedTurns.has(turnId)) return calls\n',
            '      if (endedTurns.has(turnId) || [...calls].filter((call) => call.startsWith("control-output:")).length >= 2)\n'
            '        return calls\n',
        )],
    },
}

AFTER_STEP_RED = (r'After the misleading step: (The plugin [^\n]*(its hook had|from its hook while the hook still ran)'
                  r'|The message was given while the process of the hook that took it still ran)'
                  r'[\s\S]*\n\s+at (async )?requireHeldAfterStep\b')
NO_FINISHED_RED = (r'DeadlineError: Timed out waiting for autonomous no-note recovery after the hook was proven dead, '
                   r'before any next prompt \(4000 ms\); last observed: hookDead=true, finished=false, turnLive=(true|false), returnedToWaiting=false')
CONTROL_ENTRIES = [
    (f'codex-after-step-{name}', 'codex', '', extra, f'handled/code-mode-{name}',
     'codex-host-records-proof+hook-ended-after-step', AFTER_STEP_RED)
    for name, extra in (
        ('first-output', 'HOST_RECORDS_CODE_MODE=1'),
        ('turn-end', 'HOST_RECORDS_CODE_MODE=1'),
        ('escape', 'HOST_RECORDS_CODE_MODE=1 HOST_RECORDS_CODE_MODE_INTERRUPT=0'),
    )
] + [
    (f'codex-no-finished-recovery-{ending}', 'codex', '', extra, 'handled/dropped-hook',
     'codex-host-records-proof+hook-no-finished-recovery', NO_FINISHED_RED)
    for ending, extra in (
        ('escape', 'HOST_RECORDS_CODE_MODE=1'),
        ('kill', 'HOST_RECORDS_CODE_MODE=1 HOST_RECORDS_DROPPED_HOOK_END=kill'),
    )
]


def main():
    if len(sys.argv) != 3 or re.fullmatch('[0-9a-f]{40}', sys.argv[1]) is None:
        raise SystemExit(__doc__)
    product, directory = sys.argv[1], Path(sys.argv[2])
    sources = {}
    for file in {file for edits in RULES.values() for file in edits}:
        read = subprocess.run(['git', '-C', W, 'show', f'{product}:{file}'], text=True, capture_output=True)
        if read.returncode != 0:
            raise SystemExit(f'REFUSED {file}: {read.stderr.strip()}')
        sources[file] = read.stdout
    prepared = {}
    for name, edits in RULES.items():
        pieces = []
        for file, replacements in edits.items():
            original = sources[file]
            changed = original
            for before, after in replacements:
                if changed.count(before) != 1:
                    raise SystemExit(f'REFUSED {name}: {file} has {changed.count(before)} exact anchors')
                changed = changed.replace(before, after)
            diff = ''.join(difflib.unified_diff(original.splitlines(True), changed.splitlines(True),
                                                f'a/{file}', f'b/{file}'))
            pieces.append(f'diff --git a/{file} b/{file}\n{diff}')
        prepared[name] = ''.join(pieces)
    for entry in CONTROL_ENTRIES:
        re.compile(entry[-1])
    directory.mkdir(parents=True, exist_ok=True)
    manifest = {'product': product, 'controls': CONTROL_ENTRIES, 'patches': {}}
    for name, patch in prepared.items():
        file = directory / f'{name}.patch'
        file.write_text(patch)
        manifest['patches'][name] = {'path': str(file), 'sha256': hashlib.sha256(patch.encode()).hexdigest()}
        print(f'prepared {name}: {manifest["patches"][name]["sha256"]}')
    (directory / 'code-mode-extra-entries.json').write_text(json.dumps(manifest, indent=2) + '\n')


if __name__ == '__main__':
    main()

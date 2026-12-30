"""cutoff-controls.py codex|claude|pi FINAL_PRODUCT_SHA PATCH_DIR [CONTROL]...

Writes the controls that no older fitter writes, for exactly that product: the cut-off turn, Codex's live hook and the start limit of a command.
With CONTROL it fits only those, touches no other patch, and its exit says nothing about the rest.
Exit 1: the rule of a control that was asked for is not in the product exactly once. Then that control has no patch. It starts nothing.
"""
import difflib
import hashlib
from pathlib import Path
import subprocess
import sys

W = '/legion/workspaces/cybermonklabs/legion/infra-8612'
# A command that waited two minutes for its start still runs.
START_LIMIT = ('command-start-limit', 'packages/envoy-client/src/host/record-delivery.ts',
               'export const COMMAND_START_LIMIT_MS = 60_000;\n',
               'export const COMMAND_START_LIMIT_MS = 600_000;\n')
CONTROLS = {
    'codex': [
        # Mail that waited in the turn leaves the plugin's inbox at the turn's end, and Codex's queue never gets it.
        ('cut-off-mail-not-queued', 'packages/claude-envoy/src/codex/codex-delivery.ts',
         '          await options.queue(item, undefined, handoff)\n',
         '          if (Date.now() < 0) await options.queue(item, undefined, handoff)\n'),
        # A process that still runs counts as ended, also while the original hook stands still before its output.
        ('hook-process-ended', 'packages/claude-envoy/src/codex/codex-process-reads.ts',
         'export async function hasProcessEnded({ pid, started }: ProcessIdentity): Promise<boolean> {\n'
         '  if (!processExists(pid)) return true\n',
         'export async function hasProcessEnded({ pid, started }: ProcessIdentity): Promise<boolean> {\n'
         '  if (pid > 0 || !processExists(pid)) return true\n'),
    ],
    'claude': [
        # Each row of a cut-off turn counts as standing in the conversation, so the mod does not write it again.
        ('cut-off-row-counts-as-standing', 'packages/claude-envoy/hooks/mod-writer.ts',
         '        if (stands ?? (responded || row.isStored)) {\n',
         '        if (Date.now() > 0 || (stands ?? (responded || row.isStored))) {\n'),
        START_LIMIT,
    ],
    'pi': [START_LIMIT],
}

if len(sys.argv) < 4 or sys.argv[1] not in CONTROLS:
    raise SystemExit(__doc__)
host, product, out, *chosen = sys.argv[1:]
unknown = set(chosen) - {name for name, *_ in CONTROLS[host]}
if unknown:
    raise SystemExit(f'{host} has no control {", ".join(sorted(unknown))}\n\n{__doc__}')
Path(out).mkdir(parents=True, exist_ok=True)
unfitted = False
for name, path, rule, without in CONTROLS[host]:
    if chosen and name not in chosen:
        continue
    file = Path(out) / f'{name}.patch'
    file.unlink(missing_ok=True)
    source = subprocess.run(['git', '-C', W, 'show', f'{product}:{path}'], text=True, capture_output=True)
    if source.returncode != 0 or source.stdout.count(rule) != 1:
        print(f'UNFITTED {name}: {source.stderr.strip() or f"{path} holds the rule {source.stdout.count(rule)} times"}')
        unfitted = True
        continue
    changed = source.stdout.replace(rule, without)
    diff = ''.join(difflib.unified_diff(source.stdout.splitlines(True), changed.splitlines(True), f'a/{path}', f'b/{path}'))
    file.write_text(f'diff --git a/{path} b/{path}\n{diff}')
    print('fitted', file, hashlib.sha256(file.read_bytes()).hexdigest())
raise SystemExit(unfitted)

#!/usr/bin/env python3
from pathlib import Path
import shutil
import sys

source = Path(__file__).resolve().parent
root = Path(sys.argv[1]).resolve()
library = root / 'scripts/e2e/lib'
owned = (
    'host-records-envoy-only-stop.ts',
    'host-records-pi-fork.ts',
    'host-records-pi-old-host-fence.ts',
    'host-records-pi-old-pod-controller.ts',
    'host-records-pi-old-pod-stage.ts',
    'host-records-pi-sql-row-watch.ts',
    'host-records-pi-sql-row-freeze.ts',
    'host-records-codex-cut-off.ts',
    'host-records-codex-code-mode-cases.ts',
    'host-records-codex-dropped-hook.ts',
    'host-records-upgrade-boundary.ts',
    'host-records-pi-child-save.ts',
    'host-records-pi-child-save-hold.ts',
    'host-records-pi-deadline-edge.ts',
    'host-records-pi-takeover-regressions.ts',
    'host-records-pi-own-picture-stop.ts',
    'host-records-pi-late-card-cut.ts',
    'host-records-codex-fork-topics.ts',
    'host-records-codex-role-new.ts',
    'host-records-codex-role-resume.ts',
    'host-records-claude-fork-topics.ts',
    'host-records-claude-main-stop.ts',
    'host-records-claude-accepted-before-note.ts',
    'host-records-claude-accepted-command.ts',
    'host-records-pi-accepted-upgrade.ts',
    'host-records-codex-lost-lane.ts',
    'host-records-codex-torn-sent-upgrade.ts',
    'host-records-codex-container-stage.ts',
    'host-records-codex-container-orchestrator.ts',
    'host-records-codex-container-cuts.ts',
)
for name in owned:
    shutil.copy2(source / name, library / name)
for name in ('codex-new-pod.sh', 'codex-container.Dockerfile', 'main-claude-compatibility.sh',
             'pi-old-pod-fence.sh', 'pi-old-pod-fence.Dockerfile', 'pi-old-pod-wire.py'):
    shutil.copy2(source / name, library / name)
stack = library / 'host-records-stack.sh'
text = stack.read_text()
text = text.replace(' --reads "$dest/build-reads.json"', '')
stack.write_text(text)
print(f'integrated {len(owned)} owned fixture sources; repaired shared answer/gate/Retry/role files retained')

#!/usr/bin/env python3
"""Build Go overlays that introduce the three specified notice faults."""
import json
import pathlib

repo = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-s1-jj')
out = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/final-controls')
out.mkdir(exist_ok=False)
items = {
    'drop-handoff': ('packages/daemon/internal/workflow/engine.go', 'startReport(issue, handoff, pr)', 'startReport(issue, record.PhaseRow{}, pr)'),
    'extra-notice': ('packages/daemon/internal/workflow/owner_acceptance.go', '\treturn e.tellOwner(ctx, tx, issue, step, start.Starts, told(at)+pulls)', '\tif err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "held", Role: claim.RoleArchitect, Phase: phase.Accepting, Reason: "mutation control"}); err != nil {\n\t\treturn err\n\t}\n\treturn e.tellOwner(ctx, tx, issue, step, start.Starts, told(at)+pulls)'),
    'delete-standin': ('packages/daemon/internal/workflow/no_phase_finished_test.go', '\t\tif step.rejected {', '\t\tif i == 0 {\n\t\t\tmu.Lock()\n\t\t\tdelete(stored, step.word)\n\t\t\tmu.Unlock()\n\t\t}\n\t\tif step.rejected {'),
}
for name, (path, old, new) in items.items():
    source = (repo / path).read_text()
    if source.count(old) != 1:
        raise SystemExit(f'UNKNOWN: {name} anchor matched {source.count(old)} times')
    replacement = out / (name + '.go')
    replacement.write_text(source.replace(old, new))
    (out / (name + '.json')).write_text(json.dumps({'Replace': {str(repo / path): str(replacement)}}))
    print(f'{name}: one mutation')

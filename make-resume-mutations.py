#!/usr/bin/env python3
"""Write two mutated copies of the tested patch; each changes one decision of the fix."""
import pathlib

root = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size')
source = (root / 'resume-treatment-3.patch').read_text()
mutations = {
    'resume-mutation-guard.patch': [
        ('+\t\tif task != nil && payload.RuleResume && payload.ResumeTask && payload.ResendEntry &&\n',
         '+\t\tif false && task != nil && payload.RuleResume && payload.ResumeTask && payload.ResendEntry &&\n'),
        ('+\tif held.CompletedPhase.Matches(held.Session, issue.GenerationOf("start", role), issue.Phase, scope.pullRequestTask(), row.Entry) {\n',
         '+\tif false && held.CompletedPhase.Matches(held.Session, issue.GenerationOf("start", role), issue.Phase, scope.pullRequestTask(), row.Entry) {\n'),
    ],
    'resume-mutation-status.patch': [
        ('+\tif r.Status == "completed" && r.Error == "" {\n', '+\tif r.Error == "" {\n'),
    ],
}
for name, edits in mutations.items():
    text = source
    for old, new in edits:
        if text.count(old) != 1:
            raise SystemExit(f'UNKNOWN: {name} anchor matched {text.count(old)} times')
        text = text.replace(old, new)
    target = root / name
    if target.exists():
        raise SystemExit(f'refuse to replace {target}')
    target.write_text(text)
    print(name, len(edits), 'edit(s)')

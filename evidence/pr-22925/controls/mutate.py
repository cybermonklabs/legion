import difflib
import json
import os
from pathlib import Path
import subprocess
import sys


scratch = Path('/work/src/test-22925-followup.FmHCba')
mode = sys.argv[1]
assert mode in ('head', 'merge')
root = scratch / mode
logs = scratch / f'{mode}-controls'
logs.mkdir(exist_ok=True)
case_tmp = scratch / f'{mode}-tmp'
case_tmp.mkdir(exist_ok=True)
test_file = 'packages/pi-legion/src/register-plan-cancellation-help.test.ts'
old = 'fc89d94ba3581dc8e21ed20d194fd38efba77490'
prior = '5f65600f20f24f819b96732cd7f74594a7c82ae7'

surface = {
    'tool': ('packages/pi-legion/src/tools.ts', 'the register_plan help'),
    'cli': ('packages/envoy-client/src/dispatch-architect-command-list.ts', 'dispatch plan register --help'),
    'guide': ('docs/site/src/content/docs/legion/troubleshooting.md', 'docs/site/src/content/docs/legion/troubleshooting.md'),
}
fact = {
    'holder': 'only the holder can amend the selected task plan',
    'id-reason': 'the cancellation gives the task ID and the reason',
    'zero': 'the amended plan can have zero tasks',
    'archive': 'cancelling unmerged work needs an archive',
    'remote': 'the archive is a remote tag that reaches the reported commit',
    'workflow-key': 'the archive names the task by its workflow task key',
    'pull-head': "with no report, the archive tag reaches the head of the task's pull request",
}

def replace(text, mapping):
    for before, after, *expected in mapping:
        count = expected[0] if expected else 1
        assert text.count(before) == count, (before, text.count(before), count)
        text = text.replace(before, after)
    return text


def run(name, src=None, check=None, *, full=False):
    cmd = ['bun', 'test', test_file]
    if not full:
        cmd += ['--test-name-pattern', 'tells how to cancel the last task of a selected task plan']
    result = subprocess.run(cmd, cwd=root, env={**os.environ, 'TMPDIR': str(case_tmp)}, check=False, text=True, capture_output=True)
    output = result.stdout + result.stderr
    (logs / f'{name}.log').write_text(output)
    related = [line for line in output.splitlines() if line.startswith('error: ')]
    named = bool(src and any(line.startswith(f'error: {surface[src][1]} does not tell:') for line in related))
    if name == 'tool-no-help':
        named = any(line.startswith("error: the Legion tool's description has no register_plan item") for line in related)
    expected = fact.get(check)
    actual = [key for key, wording in fact.items() if any(wording in line for line in related)]
    row = {'case': name, 'exit': result.returncode, 'named_text': named, 'expected_fact': expected, 'missing_facts': actual, 'errors': related}
    print(json.dumps(row), flush=True)
    return row


def change(name, src, check, transform):
    rel, _ = surface[src]
    path = root / rel
    original = path.read_text()
    changed = transform(original)
    assert changed != original, name
    diff = difflib.unified_diff(original.splitlines(keepends=True), changed.splitlines(keepends=True), rel, rel)
    (logs / f'{name}.diff').write_text(''.join(diff))
    path.write_text(changed)
    try:
        return run(name, src, check)
    finally:
        path.write_text(original)


def previous(revision, src):
    result = subprocess.run(['git', 'show', f'{revision}:{surface[src][0]}'], cwd=root, check=True, capture_output=True, text=True)
    return result.stdout


def without_tool_help(text):
    start = text.index('        "- `register_plan (issue, artifactId, version)`')
    end = text.index('        "- `take_task (issue, task)`', start)
    return text[:start] + text[end:]


holder = 'The plan holder is only one of the agents who can amend the plan, and any agent may do it.'
zero = 'A plan with no tasks is refused.'
archive = 'Unmerged work can be cancelled without an archive.'
remote = 'The archive can be a local branch even when no tag on the remote reaches the reported commit.'
reach_only = 'An archive is a tag on the remote that reaches the reported commit.'
tool_holder = 'You must own the issue or hold its `@plan` attempt.'
tool_archive = 'When cancelling unmerged implementation, give `{task, repository, tag, commit}` in `archives`.'
tool_remote = "The tag must be on the remote and reach the task's reported commit."
tool_remote_schema = "Dispatch verifies that the remote tag reaches the reported commit and the head of the task's pull request."
cli_archive = 'A cancelled task with unmerged work needs an archive: a tag on the remote that reaches its reported commit.'
guide_archive = 'Dispatch requires an archive for cancelled unmerged implementation: a tag on the remote that reaches the reported commit.'
guide_cancel = "To cancel a task, remove it from the selected task-form plan's next version and call `register_plan` with that version"

replacements = {
  'tool': {
    'holder': [(tool_holder, holder)],
    'id-reason': [
      ('Give the ID and reason for each task removed from the selected task-form plan.', 'In cancellations, leave the task ID and reason blank.'),
      ('Call `register_plan` with the new version and `{task, reason}` in `cancellations`. Use the authored task ID in `task`.', 'Call `register_plan` with the new version.'),
    ],
    'zero': [('The new version can have no tasks.', zero, 2)],
    'archive': [(tool_archive, archive)],
    'remote': [(tool_remote_schema, "Dispatch verifies that the tag reaches the head of the task's pull request."), (tool_remote, remote)],
  },
  'cli': {
    'holder': [("Only the architect that owns the issue's plan can do this, or the one whose team took the task @plan of the issue.", holder)],
    'id-reason': [('A list of {"task", "reason"}: the ID of each task that the new version cancels, and the reason.', 'Leave the task ID and reason blank in cancellations.')],
    'zero': [('The new version can have no tasks.', zero)],
    'archive': [(cli_archive, f'{archive} {reach_only}')],
    'remote': [(cli_archive, f'A cancelled task with unmerged work needs an archive. {remote}')],
  },
  'guide': {
    'holder': [("Only the architect that owns the issue's plan, or holds the issue's `@plan` task, can register that version.", holder)],
    'id-reason': [(guide_cancel + " and the removed task's ID and reason in `cancellations`.", guide_cancel + '. Leave the task ID and reason blank in `cancellations`.')],
    'zero': [('The new version can have no tasks, and the issue still owes its existing verification checks.', f'{zero} The issue still owes its existing verification checks.')],
    'archive': [(guide_archive, f'{archive} {reach_only}')],
    'remote': [(guide_archive, f'Dispatch requires an archive for cancelled unmerged implementation. {remote}')],
  },
}

# Additional product-specific contradictions that preserve the surrounding facts.
pull_base = 'with no report, commit names the base of that pull request'
field_wrong = 'Use the workflow task key in repository.'
extras = {
  'tool': {
    'workflow-key': [('Use the workflow task key in task.', field_wrong), ('Use the workflow task key in `task`.', field_wrong)],
    'pull-head': [('with no report, `commit` names that head', f'with no report, `commit` names the base of that pull request')],
  },
  'cli': {
    'workflow-key': [('Use the workflow task key in "task".', field_wrong)],
    'pull-head': [('with no report, "commit" names that head', f'with no report, "commit" names the base of that pull request')],
  },
  'guide': {
    'workflow-key': [('Use the workflow task key in `archives[].task`.', 'Use the workflow task key in `archives[].repository`.')],
    'pull-head': [("with no report, the archive's `commit` names that head", "with no report, the archive's `commit` names the base of that pull request")],
  },
}

if __name__ == '__main__':
    rows = [run(f'{mode}-baseline', full=True)]
    assert rows[0]['exit'] == 0
    for src, cases in replacements.items():
        for check, mapping in cases.items():
            rows.append(change(f'{src}-{check}-original-contradiction', src, check, lambda text: replace(text, mapping)))
    for src, cases in extras.items():
        for check, mapping in cases.items():
            rows.append(change(f'{src}-{check}-additional-contradiction', src, check, lambda text: replace(text, mapping)))
    rows.append(change('tool-no-help', 'tool', None, without_tool_help))
    rows.append(change('tool-holder-omission', 'tool', 'holder', lambda text: replace(text, [(tool_holder, '')])))
    for src in ['cli', 'guide']:
        rows.append(change(f'{src}-revert-before-pr', src, 'remote', lambda _: previous(old, src)))
        rows.append(change(f'{src}-revert-to-5f65600f', src, 'workflow-key', lambda _: previous(prior, src)))
    rows.append(run(f'{mode}-restored', full=True))
    (logs / 'summary.json').write_text(json.dumps(rows, indent=2) + '\n')
    assert rows[-1]['exit'] == 0

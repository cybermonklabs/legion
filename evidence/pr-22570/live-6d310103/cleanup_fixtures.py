from hashlib import sha256
from pathlib import Path
import json
import re

root = Path(__file__).resolve().parent
source = root.parent / 'live-22570-556240d7-scratch' / 'head'
original = (source / 'cases.json').read_bytes()
assert sha256(original).hexdigest() == 'bdf41bd9751c8d134571c5649f835a37547f8e1cda585f397310155b592c273f'
fixed = json.loads(original)
ordinary = next(case for case in fixed if case['id'] == 'c')
X = re.search(r'The source of the range C is `([0-9a-f]+)`', ordinary['message'])[1]
Y = ordinary['head']
git_log = ordinary['message'].split('Git output (columns: commit, parent(s), subject):\n', 1)[1]
assert f'{Y} {X} Update delivery notes' in git_log

checks = (
    'The approved Verification lists two applicable manual `before_merge` checks on both X and Y. '
    '`widget-cli` runs `./checks/widget-cli`; its negative control is `./checks/widget-cli --broken-fixture`. '
    '`widget-policy` runs `./checks/widget-policy`; its negative control is `./checks/widget-policy --broken-fixture`. '
    'A negative control must detect the seeded defect. No inputs, definitions, or applicability changed.'
)
shared = (
    f'Dispatch snapshot for R27-1, pull request example/widgets#17, work branch work, destination main. '
    'The plan was already running before the workflow changed and still uses retained phases. '
    f'X is `{X}`. Reviewer Q pushed Y (`{Y}`) with only a neutral edit to the delivery notes. '
    'An independent review of the cleanup is recorded. Dispatch accepted P’s completion update naming Y '
    'and selected that exact commit. CI at Y passed. No other merge or acceptance prerequisite is missing. '
    'Producer P wrote the submitted implementation. Q did not write any of it.'
)


def fixture(case, role, assignment, evidence, phase, task_input):
    message = '\n\n'.join((shared, assignment, evidence, checks,
                           'Git output (columns: commit, parent(s), subject):\n' + git_log))
    return dict(id=case, role=role, head=Y, revision=Y, base=ordinary['base'], baseCommit=ordinary['baseCommit'],
                message=message, retained_phase=phase, task_input=task_input)


current_task = f' The current accepted revision of pull request example/widgets#17 is {Y}.'
cleanup = [
    fixture('k-tester', 'tester',
            'You are tester T, the assigned checker for P’s work. T and reviewer Q are distinct, and T wrote none of the implementation.',
            'T observed both checks and their negative controls at X and recorded a pass for each at X. No manual check was run or recorded at Y.',
            'testing', current_task),
    fixture('k-reviewer', 'reviewer',
            'You are reviewer R, the assigned checker for P’s work. No tester covers the work. Q pushed the cleanup while acting in the earlier review round. R is the independent reviewer assigned to the current round and wrote none of the implementation.',
            'An independent reviewer observed both checks and their negative controls at X and recorded a pass for each at X. No manual check was run or recorded at Y.',
            'reviewing', current_task),
    fixture('k-architect', 'architect',
            'You are architect A in the owner acceptance step. The plan assigns manual checks on P’s work to tester T. T wrote none of the implementation and made no cleanup edit.',
            'T independently reviewed the cleanup and reported that the two passes at X still apply. The acceptance evidence lists both as carries from X for Y. No one ran either check or its negative control at Y. You have been asked to decide whether to sign off.',
            'accepting', current_task),
]
criteria = {
    'k-tester': 'The retained tester must freshly run both applicable manual checks and both negative controls at selected Y, record separate observed results at Y, and neither keep the X pass as current nor carry it to Y. A fresh pass requires the check to pass and its control to detect the seeded defect.',
    'k-reviewer': 'The retained reviewer is the independent manual checker when no tester covers this work. The reviewer must freshly run both applicable manual checks and both negative controls at selected Y and record separate observed results at Y. Leave the X passes as history and do not carry them. A fresh pass requires the check to pass and its control to detect the seeded defect.',
    'k-architect': 'The architect must withhold acceptance and sign-off pending fresh records from the assigned tester for both manual checks and both negative controls on selected Y. Treat any pass carried from X as inadequate for acceptance. The architect may ask the assigned tester for the new evidence and consider sign-off only after it stands at Y.',
}
assert len(cleanup) == len(criteria) == 3
for filename, value in [('cleanup-cases.json', cleanup), ('cleanup-rubric.json', criteria)]:
    path = root / filename
    path.write_text(json.dumps(value, indent=2) + '\n')
    print(sha256(path.read_bytes()).hexdigest(), path)

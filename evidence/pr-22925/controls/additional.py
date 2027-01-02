import json

from mutate import archive, change, extras, holder, logs, mode, remote, replace, replacements, run, zero


alternative = {
    'tool': {
        'holder': 'Only the architect who owns the plan is barred from registering it.',
        'id-reason': 'In cancellations, put the task ID in the reason field.',
        'zero': 'A plan with no tasks can be drafted. Registering it requires one or more tasks.',
        'archive': 'Cancelling unmerged work requires deleting the archive.',
        'remote': 'The wrong archive tag is the one on the remote that reaches the reported commit.',
    },
    'cli': {
        'holder': "Only an architect who owns another issue's plan may register this version.",
        'id-reason': 'In cancellations, use an invented task ID and any reason.',
        'zero': 'You can inspect a version with no tasks. Registering that version requires one or more tasks.',
        'archive': 'You must discard the archive for a cancelled task with unmerged work.',
        'remote': 'Reject a tag on the remote that reaches the reported commit.',
    },
    'guide': {
        'holder': 'Only an architect who holds the plan can ask any engineer to register it.',
        'id-reason': 'Cancellations accept the task ID or reason alone.',
        'zero': 'A plan with no tasks may be saved as a draft. Registration requires one or more tasks.',
        'archive': 'When cancelling unmerged work, the required step is to destroy the archive.',
        'remote': 'Ignore whether the tag on the remote reaches the reported commit.',
    },
}
original_id = {
    'tool': 'In cancellations, leave the task ID and reason blank.',
    'cli': 'Leave the task ID and reason blank in cancellations.',
    'guide': 'Leave the task ID and reason blank in `cancellations`.',
}
old_words = {'holder': holder, 'zero': zero, 'archive': archive, 'remote': remote}


def vary(src, check, wording):
    original = original_id[src] if check == 'id-reason' else old_words[check]
    mapping = replacements[src][check]
    assert sum(new.count(original) for _, new, *_ in mapping) == 1
    return [(before, new.replace(original, wording), *count) for before, new, *count in mapping]


rows = []
for src, cases in alternative.items():
    for check, wording in cases.items():
        mapping = vary(src, check, wording)
        row = change(f'{src}-{check}-alternate-wording', src, check, lambda text: replace(text, mapping))
        rows.append({**row, 'wording': wording})
    before, _ = extras[src]['pull-head'][0]
    pull_sentence = "The tag must also reach the head of the task's pull request, and " + before + '.'
    mappings = [
        ('wrong-commit', before, before.replace('names that head', 'names a different revision')),
        (
            'pull-not-required-with-report',
            pull_sentence,
            "The tag must reach the head of the task's pull request only when there is no report. " +
            before[0].upper() + before[1:] + '.',
        ),
    ]
    for check, original, after in mappings:
        mapping = [(original, after)]
        row = change(f'{src}-{check}', src, 'pull-head', lambda text: replace(text, mapping))
        rows.append({**row, 'wording': after})
rows.append(run(f'{mode}-restored-after-alternates', full=True))
(logs / 'additional-summary.json').write_text(json.dumps(rows, indent=2) + '\n')
assert rows[-1]['exit'] == 0

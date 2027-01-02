import json

from mutate import change, guide_cancel, logs, replace, replacements, run


before, _ = replacements['guide']['id-reason'][0]
wording = 'The cancellations list accepts the task ID or reason alone.'
text = guide_cancel + '. ' + wording
row = change('guide-id-reason-preserve-paragraph', 'guide', 'id-reason', lambda value: replace(value, [(before, text)]))
(logs / 'guide-id-reason-retry.json').write_text(json.dumps({**row, 'wording': wording}, indent=2) + '\n')
assert run('restored-after-guide-retry', full=True)['exit'] == 0

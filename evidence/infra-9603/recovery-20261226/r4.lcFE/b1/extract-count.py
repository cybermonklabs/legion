import json
import pathlib
import re
import shlex
import subprocess
import sys

VALUE_FLAGS = {
    '--issue', '--project', '--artifact', '--ref', '--question', '--option',
    '--options-json', '--urgency', '--anchor-json', '--image', '--summary',
    '--question-file', '--summary-file',
}

def visible(draft, case):
    text = re.sub(r'^```\w*\n', '', draft.strip())
    text = re.sub(r'\n```$', '', text)
    if case == 5:
        return text
    tokens = shlex.split(text.replace('\\\n', ' '))
    assert tokens[:2] in (['dispatch', 'ask'], ['dispatch', 'request-approval'])
    question, options, summary = [], [], []
    i = 2
    while i < len(tokens):
        token = tokens[i]
        if '=' in token and token.split('=', 1)[0] in VALUE_FLAGS:
            tokens[i:i + 1] = token.split('=', 1)
            token = tokens[i]
        if token in ('--question', '--option', '--summary'):
            target = {'--question': question, '--option': options, '--summary': summary}[token]
            target.append(tokens[i + 1])
            i += 2
        elif token == '--options-json':
            for option in json.loads(tokens[i + 1]):
                options.append(option['label'] + (': ' + option['description'] if option.get('description') else ''))
            i += 2
        elif token in VALUE_FLAGS:
            i += 2
        elif token.startswith('--'):
            i += 1
        else:
            # Some offline writers omit --question. Count their intended visible
            # text without repairing the original draft or treating it as runnable.
            question.append(token)
            i += 1
    if case == 4:
        return 'Approve spec.md (version 4)?\n' + '\n'.join(summary) + '\nApprove\nRequest changes\n'
    return '\n'.join(question + options) + '\n'

root = pathlib.Path(__file__).parent
for path in sorted((root / 'drafts').glob('*.json')):
    draft = json.loads(path.read_text())
    shown = visible(draft['text'], draft['case'])
    result = subprocess.run(['bun', str(root / 'count.ts')], input=shown, text=True, capture_output=True, check=True)
    actual = int(result.stdout.strip())
    if 'count' in draft:
        assert actual == draft['count'], (draft['id'], actual, draft['count'])
    print(json.dumps({'id': draft['id'], 'case': draft['case'], 'arm': draft['arm'], 'count': actual}))

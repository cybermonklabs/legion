from difflib import SequenceMatcher
import json
import os
from pathlib import Path
import re
import subprocess

root = Path(os.environ['RESTORE_CONFLICT_SCRATCH'])
repo = os.environ['RESTORE_SOURCE_CHECKOUT']
base = '1b3145e235ee8d07f8bed820fe5630eb332b2ddd'
index = dict(os.environ, GIT_INDEX_FILE=str(root / 'current'))


def git(*args, input=None):
    return subprocess.check_output(['git', '-C', repo, *args], env=index, input=input)


def replace(text, old, new):
    assert text.count(old) == 1, old
    return text.replace(old, new)


markers = re.compile(r'(?ms)^<<<<<<< main\n(.*?)^\|\|\|\|\|\|\| base\n(.*?)^=======\n(.*?)^>>>>>>> save\n')
paths = git('diff', '--cached', '--name-only', '--diff-filter=U').decode().splitlines()
assert len(paths) == 9
changes = {}
resolution = []
for number, path in enumerate(paths, 1):
    text = (root / 'conflicts' / f'{number}.diff3').read_text()

    def pick(match):
        main, prior, save = match.groups()
        if number == 1:
            return replace(main, 'indexes the versions of more than 2,000 blocks that an upload or a settlement leaves to it', 'indexes versions an upload or a settlement defers')
        if number in (2, 3):
            rows = [json.loads('{' + line.strip().removesuffix(',') + '}')['description'] for line in (main, prior, save)]
            diff = [item for item in SequenceMatcher(None, rows[1], rows[0], autojunk=False).get_opcodes() if item[0] != 'equal']
            assert len(diff) == 1 and diff[0][0] == 'insert'
            _, start, stop, pos, end = diff[0]
            anchor = rows[1][start - 52:stop + 52]
            inserted = anchor[:52] + rows[0][pos:end] + anchor[52:]
            combined = replace(rows[2], anchor, inserted)
            encoded = json.dumps(combined, ensure_ascii=False).replace('<', r'\u003c').replace('>', r'\u003e').replace('&', r'\u0026')
            return '    "description": ' + encoded + ',\n'
        if number == 4:
            return replace(main, 'who.Reader(), address, wholeChain)', 'who.Reader(), address, wholeChain, &s.owedVersionTexts)')
        if number == 5:
            return replace(main, 'chain[0].Address, true)', 'chain[0].Address, true, nil)')
        if number == 6:
            return save[:save.index('\t"document_block_texts"')] + main
        if number == 7:
            return main
        if number == 8:
            return save + main
        if number == 9:
            return main + save.splitlines(keepends=True)[1]
        raise AssertionError(path)

    resolved, count = markers.subn(pick, text)
    assert count in (1, 2, 7), (path, count)
    assert not markers.search(resolved), path
    changes[path] = resolved
    resolution.append(f'{count}\t{path}')

edit_path = 'packages/envoy/internal/dispatch/docs/edits.go'
changes[edit_path] = replace(changes[edit_path],
    'return invalidSchemaOp(field, pmdoc.RefuseMisreadWrite(t.node, out))',
    'return invalidSchemaOp(field, markdownReadBackAdvice(pmdoc.RefuseMisreadWrite(t.node, out), markdownRetryAdvice))')
tree_path = 'packages/envoy/internal/dispatch/docs/tree.go'
tree = git('show', ':' + tree_path).decode()
for name, call in (('ParseFragmentReferring', 'markdown, opensDocument, footnotes, budget, live'),
                   ('ParseFragmentIntoReferring', 'markdown, parent, footnotes, budget, live')):
    tree = replace(tree, f'return uploadedInput(pmdoc.{name}({call}))',
        f'parsed, err := pmdoc.{name}({call})\n\treturn uploadedInput(parsed, markdownReadBackAdvice(err, markdownRetryAdvice))')
changes[tree_path] = tree

for path, text in changes.items():
    blob = git('hash-object', '-w', '--stdin', input=text.encode()).decode().strip()
    git('update-index', '--cacheinfo', f'100644,{blob},{path}')
assert not git('ls-files', '--unmerged')
correction = git('write-tree').decode().strip()
(root / 'resolution.tsv').write_text('\n'.join(resolution) + '\n')
(root / 'resolved.patch').write_bytes(git('diff', '--full-index', '--binary', base, correction))
print(correction)
print(git('diff', '--shortstat', base, correction).decode(), end='')

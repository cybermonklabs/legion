import re
import sys

base = '/legion/scratch/tmp/infra9352.r17/'
body = open(base + 'pr12513-body-live10.md').read()
lines_src = open(base + 'r10-bodylines.md').read().split('\n')
merge_sha = sys.argv[1]
merged_checks = sys.argv[2]


def quoted_block(start_marker):
    i = next(k for k, l in enumerate(lines_src) if l.startswith('> ' + start_marker))
    out = []
    for l in lines_src[i:]:
        if not l.startswith('> '):
            break
        out.append(l[2:])
    return out


def replace_once(text, old, new):
    assert text.count(old) == 1, (old[:80], text.count(old))
    return text.replace(old, new, 1)


new_proven = quoted_block('**Proven by:**')
new_proven.append(merged_checks)
old_first = '**Proven by:** in the pod, at this head (round 9'
body = replace_once(body, old_first, '\n'.join(new_proven) + '\n- Earlier, in the pod, at `c9e37145` (round 9')

body = replace_once(body, 'takes the scope, title and capabilities from the standing entry and the topics from the row',
                    'takes the title and capabilities from the standing entry and the topics from the row')
body = replace_once(body, 'TestAnInterestChangeOverADamagedRecordKeepsItsRegistrationKeyAndPrincipalUnderTheEntrysScope',
                    'TestAnInterestChangeOverADamagedRecordKeepsItsRegistrationKeyAndPrincipalAndRecordsNoScopeFromTheEntry')
body = replace_once(body, " Its third case, the entry's projects recorded under the head's principal, passes here and fails on main, which kept the head's scope, as ea208ec1 decides.", '')
body = replace_once(body, 'Inside the 10-minute refresh age the interest change skips its write only where this listener\'s copy holds the revision the leader holds and the write would change no field, nil and empty capabilities counting as different:',
                    'Inside the 10-minute refresh age the interest change writes over a registration that omitted its capabilities and over a copy at an earlier revision:')

lines = body.split('\n')
fence = [k for k, l in enumerate(lines) if l.startswith('- An unsubscribe over a record whose scope covers the registration, of a topic that record lacks')]
assert len(fence) == 1, fence
lines[fence[0]] = quoted_block('- An unsubscribe over a record whose scope covers')[0]
skip = [k for k, l in enumerate(lines) if l.startswith("- The refresh skip compares the record's topics with the row's by content and order")]
assert len(skip) == 1, skip
del lines[skip[0]]
body = '\n'.join(lines)

line18 = next(l for l in body.split('\n') if l.startswith('- A known-session record holds one registration'))
i = line18.find('Over no record the interest write')
j = line18.find('. ', i)
old_sentence = line18[i:j + 1]
assert old_sentence.endswith('nil and empty capabilities counting as different.'), old_sentence[-80:]
new_sentence = quoted_block('Over no record the interest write')[0]
body = replace_once(body, old_sentence, new_sentence)

body = body.rstrip('\n') + '\n\n## Merge of main `9a9789d8`\n\n' + (
    f'`{merge_sha[:11]}` merges main `9a9789d87c4ddc89c337d49e9a85ef66b85f521d` into `c9e37145` with no conflict and an empty remerge diff, '
    'so the change commit on top of it is the round alone. `ci.yaml` now checks out the pull request\'s head and runs `bazel/check-inventory.sh`, '
    'which main gained after this branch\'s last merge, so at `c9e37145` `ci` stopped at that step with exit 127 (run 51732769666).\n'
)
open(base + 'pr12513-body-r10.md', 'w').write(body)
print('ok')

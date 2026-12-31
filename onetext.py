"""onetext.py pick <pairs.jsonl> | told <pairs.jsonl> <after.jsonl> <comment>: the control of the comparison. One stored comment is changed between two reads, and exactly answers that show it may differ."""
import collections, json, re, sys
key = lambda x: (x['at'], x['shape'], x['words'], x['query'])
held = list(map(json.loads, open(sys.argv[2])))
if sys.argv[1] == 'pick':
    seen = collections.Counter(c for x in held for c in x['comments'])
    if not seen: sys.exit('PROVES NOTHING: no answer shows a comment')
    print(*seen.most_common(1)[0]); sys.exit()
before, after, comment = {key(x): x for x in held}, {key(x): x for x in map(json.loads, open(sys.argv[3]))}, sys.argv[4]
if set(before) != set(after) or len(after) != len(held): sys.exit(f'PROVES NOTHING: {len(before)} searches before, {len(after)} after')
moved = [k for k in before if before[k]['sha']['head'] != after[k]['sha']['head']]; first = [k for k in before if comment in before[k]['comments']]
print(f"CONTROL one stored comment changed: {len(moved)} of {len(before)} answers differ; {len(first)} showed it as their first comment, {len([k for k in first if k in moved])} of those differ")
if not moved or len(moved) == len(before) or any(k not in moved for k in first): sys.exit('PROVES NOTHING: the control does not behave')

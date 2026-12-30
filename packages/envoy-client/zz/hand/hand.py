# hand.py <log of job3> <tree>: writes the table and the faults
import base64, gzip, json, re, sys
from collections import defaultdict
# hand.py <directory with list.txt and out/> <sweep.json> <tree>
W, data, tree = sys.argv[1] + '/', json.load(open(sys.argv[2])), sys.argv[3]
P = tree + '/'
rows = {}
for line in open(W + 'list.txt'):
    n, rest = line.rstrip('\n').split(' ', 1)
    at, what = rest.split(' | ', 1)
    rows[int(n)] = (at, what)
ways = {}
for line in open(W + 'res/ways.txt'):
    if line.strip():
        n, way, why = line.rstrip('\n').split('|', 2)
        assert int(n) not in ways, n
        ways[int(n)] = (int(way), why)
seen = {d['n']: list(dict.fromkeys(f['name'] for f in d['fails'])) for d in data}
moved = json.load(open(W + 'res/moved.json'))  # listed line -> edit of the changed code that stands for it
bad = []
out = ['| # | Line | Condition | Way | Reason or test |', '| --- | --- | --- | --- | --- |']
count = defaultdict(int)
for n in range(1, 298):
    at, what = rows[n]
    if n in ways:
        way, why = ways[n]
        if way != 2 and seen.get(n):
            bad.append(f'#{n} way {way} but seen by {seen[n][:2]}')
    else:
        way = 1
        names = seen.get(n) or next((seen[d['n']] for d in data if str(n) in moved and moved[str(n)] == d['what'] and seen[d['n']]), None)
        if not names:
            bad.append(f'#{n} {at} {what[:100]}: no way and no test')
            names = ['?']
        why = '; '.join(names[:2])
    count[way] += 1
    cell = what.replace('|', '\\|')
    out.append(f'| {n} | `{at}` | {cell} | {way} | {why.replace("|", chr(92) + "|")} |')
print(dict(count), sum(count.values()))
print('\n'.join(bad))
open(W + 'res/table.md', 'w').write('\n'.join(out) + '\n')

def planted(d):
    path = P + d['file']
    s = open(path).read()
    at, end, to = d['at'], d['end'], d['to']
    tail = s[end:]
    if to == '' and not d['what'].startswith('no if'):
        m = re.match(r'\s*,', tail)
        if m:
            end += m.end()
    a, b = at, end
    while s.count(s[a:b]) != 1:
        a0 = s.rfind('\n', 0, a - 1) + 1 if a > 0 else 0
        b0 = s.find('\n', b + 1)
        a, b = (a0 if a != s.rfind('\n', 0, a) + 1 else a0), (len(s) if b0 == -1 else b0)
    return {'file': 'packages/envoy-client/' + d['file'], 'from': s[a:b], 'to': s[a:at] + to + s[end:b]}

names = json.load(open(W + 'res/tests.json'))
faults, left = [], []
OWN = {
    'a value that comes back with the number 2 takes its place by it': {
        'case': 'row', 'build': 'a value that comes back with its old number goes to the end (row.ts)',
        'edits': [{'file': 'packages/envoy-client/src/native/row.ts', 'from': '      entries[gone] = entry;\n', 'to': '      entries.splice(gone, 1);\n      entries.push(entry);\n'}],
        'expects': 'expect(keys(put(left, [numbered("b", n)], byNumber))).toEqual(order);'},
}
used = set()
by = defaultdict(list)
for d in data:
    for f in d['fails']:
        if f.get('expects'):
            by[f['name']].append((len(d['fails']), d['n'] in used, d['n'], d, f['expects']))
for name in names:
    if name in OWN:
        faults.append({**OWN[name], 'test': name})
        continue
    options = sorted((o for o in by.get(name, [])), key=lambda o: (o[4].rstrip().endswith('('), o[3]['end'] - o[3]['at'] > 220, o[2] in used, o[2] > 1000, o[0], o[2]))
    if not options:
        left.append(name)
        continue
    _, _, n, d, expects = options[0]
    used.add(n)
    case = re.match(r'([A-Z]{1,2}\d+|rule \d+|section \d+)', name)
    e = re.sub(r'^.*?(expect\()', r'\1', expects)
    if name.startswith('C7:'):
        e = ').toBe("word");'
    faults.append({'case': case.group(1) if case else 'row', 'build': d['what'].split(': ')[0] + f" ({d['file'].split('/')[-1]}, list line {n})" if n < 1000 else d['what'].split(': ')[0] + f" ({d['file'].split('/')[-1]})", 'edits': [planted(d)], 'test': name, 'expects': e})
json.dump(faults, open(W + 'res/faults.json', 'w'), indent=2, ensure_ascii=False)
print(len(faults), 'faults;', 'without one:', *left, sep='\n  ')

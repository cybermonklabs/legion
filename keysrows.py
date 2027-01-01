"""keysrows.py make <replay.json> <out.json> <keys.tsv> <trial in> <trial out>: the recorded searches and, beside them, searches that name an issue. Each is made from a recorded one and keeps its time, kinds, project and meaning; only its words change, so each has a vector of its own.
keys.tsv: project, key and creation of issues. Each made search says what its first page must show: the named issues in front, or none of them.
keysrows.py check <made.json> <out.jsonl of one.py>: whether the pages showed that, at each program and in each round."""
import collections, json, re, sys, urllib.parse as u
def check(made, lane):
    rows = {x['n']: x for x in json.load(open(made)) if 'named' in x}; bad, seen = collections.Counter(), collections.Counter()
    for a in map(json.loads, open(lane)):
        x = rows.get(a['n'])
        if not x or a['status'] != 200 or a['degraded']: continue
        top = a['top']; good = top[:len(x['named'])] == ['issue ' + k for k in x['named']] if x['leads'] else not any('issue ' + k in top for k in x['named']) if x['leads'] is False else None
        if good is not None: seen[a['server'], x['leads']] += 1; bad[a['server'], a['n'], x['what']] += not good
    for (server, leads), n in sorted(seen.items()): print(f"KEYS CHECK {server}: {n} answers that must {'show the named issue first' if leads else 'not show the named issue'}")
    wrong = [f'{s} {n} {w}' for (s, n, w), c in bad.items() if c]; print(f"KEYS CHECK: {'HOLDS' if seen and not wrong else 'DOES NOT HOLD'} {wrong[:12] or ''}"); sys.exit(bool(wrong) or not seen)
if sys.argv[1] == 'check': check(*sys.argv[2:])
rows = sorted((x for x in json.load(open(sys.argv[2])) if int(x['n']) <= 1000), key=lambda x: int(x['n'])); every = json.load(open(sys.argv[2])); keys = [l.rstrip('\n').split('\t') for l in open(sys.argv[4])]; trial = open(sys.argv[5]).read().splitlines(); made, used = [], set()
ask = lambda x: dict(u.parse_qsl(x['target'].partition('?')[2])); plain = lambda x: not re.search(r'["|!]|\bOR\b|(^|\s)-', ask(x).get('q', '-'))
def base(mode, kinds, one, skip=0, good=plain, old=False):
    held = [x for x in rows if x['mode'] == mode and x['kinds'] == kinds and ('project' in ask(x)) == one and good(x) and x['as_of'] > '2020']
    if old: held.sort(key=lambda x: x['as_of'])
    if len(held) <= skip: sys.exit(f'PROVES NOTHING: no recorded search by {mode} of {kinds}, one project {one}')
    return held[skip]
def issue(x, after=False, other=False):
    p = ask(x).get('project'); held = [k for project, k, at in keys if (p is None or (project == p) != other) and (at > x['as_of']) == after and k not in used]
    if not held: sys.exit(f"PROVES NOTHING: no issue {'made after' if after else 'there at'} {x['as_of']} in {p or 'any project'}")
    used.add(held[0]); return held[0]
def add(x, what, words, named=(), leads=None, **more):
    p = {**ask(x), 'q': words, **more}; n = str(2001 + len(made)); by = 'words' if 'keywords_only' in p else x['mode']
    if x['mode'] == 'meaning' and x['query'] != ask(x)['q']: sys.exit(f"PROVES NOTHING: row {x['n']} sends other words to the embedder than it asks for")
    made.append(dict(x, n=n, query=words, target=x['target'].partition('?')[0] + '?' + u.urlencode(p), mode=by, named=list(named), leads=leads, what=what)); print(f"KEYS {n}: {what}, from row {x['n']}: by {by}, {x['kinds']}, {'one project' if 'project' in p else 'every project'}{'' if leads is None else ', the issue must be first' if leads else ', the issue must not show'}")
def four(x, **more):
    k = issue(x); t = ask(x)['q'] + ' ' + k; add(x, 'key alone', k, [k], True, **more); add(x, 'key in a text', t, [k], True, **more); add(x, 'key alone, second page', k, [k], False, limit=25, offset=25, **more); add(x, 'key in a text, second page', t, [k], False, limit=25, offset=25, **more)
for one in (False, True):
    for i in (0, 1): four(base('meaning', 'all', one, i))
    four(base('meaning', 'all', one, 2), keywords_only='true')
four(base('meaning', 'issue', True))
for mode, kinds, one in (('meaning', 'ask', False), ('meaning', 'ask', True), ('words', 'comment', False), ('words', 'comment', True)): x = base(mode, kinds, one); k = issue(x); add(x, 'key alone, kinds without issues', k, [k], False); add(x, 'key in a text, kinds without issues', ask(x)['q'] + ' ' + k, [k], False)
for one in (False, True):
    x = base('meaning', 'all', one, 3); t = ask(x)['q']; k = issue(x); no = k.split('-')[0] + '-99999999'; add(x, 'a key that no issue has, alone', no, [no], False); add(x, 'a key that no issue has, in a text', t + ' ' + no, [no], False)
    a, b = issue(x), issue(x); add(x, 'two keys in a text', f'{a} {t} {b}', [a, b], True)
    x = base('meaning', 'all', one, 0, old=True); k = issue(x, after=True); add(x, 'an issue made after the time, alone', k, [k], False); add(x, 'an issue made after the time, in a text', ask(x)['q'] + ' ' + k, [k], False)
x = base('meaning', 'all', True, 4); k = issue(x, other=True); add(x, 'the key of another project', ask(x)['q'] + ' ' + k, [k], None); x = base('meaning', 'all', False, 0, good=lambda x: '"' in ask(x)['q']); k = issue(x); add(x, 'a key beside quoted words', ask(x)['q'] + ' ' + k, [k], None)
both = [x for x in rows if x['mode'] == 'meaning' and set(x['kinds'].split(',')) == {'ask', 'comment'} and 'project' not in ask(x) and plain(x)][:1]; both += [base('meaning', 'all', False, i) for i in range(4, 12 - len(both))]
for i, x in enumerate(both):  # the shape that production asks most: a key inside a text, over asks and comments of every project. Two kinds are two parameters of one name
    k = issue(x); t = ask(x)['q']; words = f'{k} {t}' if i % 2 else f'{t} {k}'; p = [(a, b) for a, b in u.parse_qsl(x['target'].partition('?')[2]) if a not in ('q', 'kind')] + [('kind', 'ask'), ('kind', 'comment'), ('q', words)]; n = str(2001 + len(made)); what = f"asks and comments, a key {'in front of' if i % 2 else 'after'} a text"
    made.append(dict(x, n=n, query=words, target=x['target'].partition('?')[0] + '?' + u.urlencode(p), kinds='ask,comment', named=[k], leads=False, what=what)); print(f"KEYS {n}: {what}, from row {x['n']}: by meaning, ask,comment, every project, the issue must not show")
# production's mix of 21 to 31 December without the 25th, the day of the burst: 36 of 800 past-time searches name an issue, so 8 beside the 166
for one, i, inside, kinds in ((False, 12, False, ()), (False, 13, False, ()), (False, 14, True, ()), (True, 5, True, ()), (True, 6, True, ()), (True, 7, False, ()), (True, 8, True, ('document',)), (True, 9, True, ('comment',))):
    x = base('meaning', 'all', one, i); k = issue(x); words = ask(x)['q'] + ' ' + k if inside else k; p = [(a, b) for a, b in u.parse_qsl(x['target'].partition('?')[2]) if a not in ('q', 'kind')] + [('kind', a) for a in kinds] + [('q', words)]; n = str(2001 + len(made)); what = f"as production asks, {'a key in a text' if inside else 'a key alone'}"
    made.append(dict(x, n=n, query=words, target=x['target'].partition('?')[0] + '?' + u.urlencode(p), kinds=','.join(kinds) or 'all', named=[k], leads=not kinds, mix=True, what=what)); print(f"KEYS {n}: {what}, from row {x['n']}: by meaning, {','.join(kinds) or 'all'}, {'one project' if one else 'every project'}, the issue must {'not show' if kinds else 'be first'}")
# at a past time comments and documents are found by their words alone, and no text of the load holds a key: so words that some hold, or else a key
for kinds in ('comment', 'document'):
    held = [x for x in rows if x['kinds'] == kinds and 'project' in ask(x) and plain(x) and x['by_words']]; x = max(held, key=lambda x: (x['by_words'], -int(x['n'])), default=None)
    if x is None: sys.exit(f'PROVES NOTHING: no recorded search finds a {kinds} by its words')
    k = issue(x); words = f"{ask(x)['q']} OR {k}"; p = [(a, b) for a, b in u.parse_qsl(x['target'].partition('?')[2]) if a not in ('q', 'keywords_only')] + [('q', words)]; n = str(2001 + len(made)); what = f'with a hit, words or a key over {kinds}s'
    made.append(dict(x, n=n, query=words, mode='meaning', embedding_ms=0, target=x['target'].partition('?')[0] + '?' + u.urlencode(p), named=[k], leads=False, what=what)); print(f"KEYS {n}: {what}, from row {x['n']}: {kinds}, one project, the issue must not show")
json.dump(every + made, open(sys.argv[3], 'w')); some = next((l[5:] for l in trial if l.startswith('keys ')), ''); single = bool(re.fullmatch(r'\d{4}(,\d{4})*', some)); asked = [x for x in made if (x['n'] in some.split(',') if single else x['what'].startswith(some))]; given = [n for l in trial if single and l.startswith('rows ') for n in l[5:].split(',')]
if not asked or single and len(asked) != len(set(some.split(','))): sys.exit(f'PROVES NOTHING: no search is called {some}')
open(sys.argv[6], 'w').write('\n'.join([l for l in trial if not l.startswith('rows ') and l.split(' ')[0] != 'keys'] + ['rows ' + ','.join(given + [x['n'] for x in asked])]) + '\n'); print(f'KEYS {len(asked)} searches that name an issue are asked, of {len(made)} made')

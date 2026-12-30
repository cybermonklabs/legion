"""askall.py <places.json> <out.json> <port> <queries.json>: the 368 searches of turns3.py, each answer whole."""
import json, os, re, sys, urllib.parse as u
places, out, port, kept = sys.argv[1:5]; os.environ['AT'] = 'early,middle,recent,8 minutes'
code = open(os.path.join(os.path.dirname(os.path.abspath(__file__)), 'turns3.py')).read(); code = code[:code.index('\ndef report(')]
sys.argv = ['turns3.py', 'same', places, '/dev/null', f'exact={port}']; exec(code)
if not os.path.exists(kept): json.dump(json.loads(get(port, '/_queries')[1])[:2], open(kept, 'w'))
queries = json.load(open(kept)); held = {}
for at_name, at in times:
    for shape, more in shapes(at).items():
        for words in ('', '&keywords_only=true'):
            for query in queries:
                path = '/api/v1/search?' + u.urlencode({'q': query}) + more + words + '&' + u.urlencode({'as_of': at}); status, body, _ = get(port, path)
                held[' | '.join((at_name, shape, words, query))] = [status, re.sub(r'"took_ms":[0-9]+,?|"search_id":"[^"]*",?', '', body)]
json.dump(held, open(out, 'w')); print('ASKED', len(held), 'searches, of status', sorted({v[0] for v in held.values()}), 'queries', queries)

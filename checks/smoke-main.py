"""smoke-main.py <main.test> <db> <cut> <scratch dir>: serves the build on the small database and holds the ported probe to what the kit relies on. Ends 0 only if each line is ok."""
import json, os, pathlib, re, subprocess, sys, time, urllib.parse as u, urllib.request as r
binary, db, cut, scratch = sys.argv[1:5]; port = 18377; S = pathlib.Path(scratch); S.mkdir(exist_ok=True); bad = 0
dsn = os.environ['DISPATCH_TEST_DATABASE_URL']; own = u.urlunsplit(u.urlsplit(dsn)._replace(path='/' + db))
def sql(q): return subprocess.run(['psql', own, '-v', 'ON_ERROR_STOP=1', '-Atc', q], capture_output=True, text=True, check=True).stdout.strip()
def get(path, headers={}, wait=60):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers=headers), timeout=wait) as a: return a.status, a.read().decode(), a.headers
    except r.HTTPError as e: return e.code, e.read().decode(), e.headers
def say(name, ok, seen):
    global bad; bad += not ok; print('ok  ' if ok else 'BAD ', name, '|', str(seen)[:230])
word = sql("select w from (select lower(regexp_split_to_table(body, '[^a-zA-Z]+')) w from comments limit 20000) x where length(w) > 4 group by 1 order by count(*) desc offset 3 limit 1")
vector = json.loads(sql('select embedding::text from embeddings where embedding is not null order by id limit 1'))
(S / 'replay.json').write_text(json.dumps([dict(n='1', mode='meaning', query=word, vector=vector, as_of='2026-01-01T00:00:00Z')]))
stop = S / 'stop'; stop.unlink(missing_ok=True); log = open(S / 'serve.txt', 'w')
env = dict(os.environ, Z_DB=db, Z_PORT=str(port), Z_STOP=str(stop), Z_REPLAY=str(S / 'replay.json'), GOMEMLIMIT='2GiB')
served = subprocess.Popen([binary, '-test.v', '-test.timeout', '0', '-test.run', '^TestTesterServe$'], env=env, stdout=log, stderr=log, cwd=os.environ['Z_HOME'])
try:
    for _ in range(120):
        try: get('/_count', wait=2); break
        except OSError: time.sleep(.5)
        if served.poll() is not None: break
    base = f'/api/v1/search/results?q={u.quote(word)}&' + u.urlencode(dict(as_of=cut))
    warm = get(base, {'Z-Embed': '0'}); say('a past-time search by meaning answers whole', warm[0] == 200 and '"degraded"' not in warm[1] and len(warm[1]) > 300, (warm[0], len(warm[1]), warm[1][:160]))
    plans = json.loads(get('/_explain')[1]); say('its plan is captured', 'page' in plans and plans['page'][0]['Execution Time'] >= 0, {k: round(p[0]['Execution Time']) for k, p in plans.items()})
    held = {k: p[0].get('Settings') or {} for k, p in plans.items()}; want = dict(x.split('=') for x in os.environ.get('WORDS_SETTINGS', '').split(',') if x)
    say('the words are planned under the settings of the commit, and the page is not', all(held['words'].get(k) == v and held['page'].get(k) != v for k, v in want.items()), held)
    want = os.environ.get('EXPECT_ROLE'); status, text, _ = get('/_role'); roles = json.loads(text) if status == 200 else {}
    say(f"the plans run as {want or 'the owner'}", bool(roles) and all(x['row_security'] == bool(want) and (not want or x['role'] == want and x['open'] is not None) for x in roles.values()), {k: {a: str(b)[:40] for a, b in x.items()} for k, x in roles.items()} or text)
    def nodes(n):
        yield n
        for c in n.get('Plans', []): yield from nodes(c)
    reads = [str(n.get('Filter')) for n in nodes(plans['page'][0]['Plan']) if n.get('Relation Name') == 'issues']; under = [f for f in reads if re.search(r'project_key = \(?(hashed )?SubPlan \d+', f)]
    say(f"{'each' if want else 'no'} read of issues in the plan of the page is under the policy", bool(reads) and len(under) == (len(reads) if want else 0), (len(under), 'of', len(reads)))
    tried = get('/_nested?name=page'); say('the statements inside its functions are read, or refused only for auto_explain', tried[0] == 200 or 'auto_explain' in tried[1], (tried[0], tried[1][:140]))
    plans = json.loads(get('/_explain')[1]); say('a second reading holds no plan of an earlier search', not plans, list(plans))
    alone = get(base + '&keywords_only=true'); say('a past-time search by words alone answers', alone[0] == 200 and len(alone[1]) > 300, (alone[0], len(alone[1])))
    plans = json.loads(get('/_explain')[1]); say('its one statement is captured', list(plans) == ['alone'], {k: round(p[0]['Execution Time']) for k, p in plans.items()})
    say('by meaning and by words alone are two answers', warm[1] != alone[1], '')
    a, b = (get(base, {'Z-Embed': str(ms)}) for ms in (0, 700)); held = [float(x[2].get('Z-Embedded') or -1) for x in (a, b)]; took = [float(x[2]['Z-Elapsed']) for x in (a, b)]
    say('each search keeps its own embedding time', 0 <= held[0] < 90 and 700 <= held[1] < 800 and took[1] >= 700, (held, took))
    x, y = json.loads(a[1]), json.loads(b[1]); keys = [k for k in sorted(set(x) | set(y)) if x.get(k) != y.get(k)]; say('the wait changes nothing in the answer but its duration and its own id', keys == ['search_id', 'took_ms'], keys)
    now = get(f'/api/v1/search/results?q={u.quote(word)}', {'Z-Embed': '0'}); say('a search of now answers', now[0] == 200, (now[0], len(now[1])))
    get('/_sent'); get(base, {'Z-Embed': '0'}); sent = json.loads(get('/_sent')[1]); say('the statements of a request are counted', len(sent) > 1, len(sent))
    get('/_empty'); issue = sql('select key from issues order by md5(key) limit 1'); one = get(f'/api/v1/issues/{issue}?' + u.urlencode(dict(as_of=cut))); say('an issue at the past time answers', one[0] == 200 and issue in one[1], (one[0], len(one[1])))
    early = get(base.replace(u.quote(cut, safe=''), u.quote('2001-01-01T00:00:00Z', safe='')), {'Z-Embed': '0'}); say('control: a time before all data finds nothing', early[1] != warm[1] and len(early[1]) < len(warm[1]), (early[0], early[1][:120]))
finally:
    stop.touch(); code = served.wait(60); say('the probe ends 0', code == 0, code)
print('SMOKE', 'PASS' if not bad else f'{bad} BAD'); sys.exit(bool(bad))

"""errors.py <port> <log of its server> <matrix.jsonl> <dsn>: the first read of each route that gave no 200, once more, with what the server logs about it, and what the database holds of that document."""
import json, os, re, subprocess, sys, time, urllib.request as r
port, log, rows, dsn = sys.argv[1], sys.argv[2], [json.loads(l) for l in open(sys.argv[3])], sys.argv[4]; seen = set()
one = subprocess.run(['psql', dsn, '-qXAt', '-c', "select id from public.artifacts where project_key = 'PADDOC' order by id limit 1"], capture_output=True, text=True).stdout.strip(); cut = next(x['target'].split('as_of=')[1].split('&')[0] for x in rows if 'as_of=' in x['target'])
if one: rows += [dict(kind='route', route=f'a document that fills the table, {w}', size='one', at='', status=['?'], target=f'/api/v1/artifacts/{one}/text' + t) for w, t in (('at a past time', f'?as_of={cut}'), ('now', ''))]
for x in rows:
    if x['kind'] != 'route' or x['status'] == ['200'] or (x['route'], x['size'].split()[0]) in seen: continue
    seen.add((x['route'], x['size'].split()[0])); at = os.path.getsize(log)
    try:
        with r.urlopen(r.Request(f"http://127.0.0.1:{port}{x['target']}", headers={'Z-As': 'alice'}), timeout=60) as a: got = f'{a.status} {a.read()[:80]}'
    except r.HTTPError as e: got = f'{e.code} {e.read()[:200]}'
    time.sleep(.4); f = open(log, errors='replace'); f.seek(at); said = [l.strip()[:700] for l in f if re.search(r'rror|panic|fail', l)][:3]; print(f"ERROR {x['route']} | {x['size']} | {x['at']} | {got} | {x['target']}"); [print('ERROR   log:', l) for l in said]
    id = re.search(r'[0-9a-f]{8}-[0-9a-f-]{27}', x['target'])
    if id: print('ERROR   held:', subprocess.run(['psql', dsn, '-qXAt', '-F', ' ', '-c', f"select to_jsonb(v) - 'markdown' - 'search' - 'blocks' - 'authors' || jsonb_build_object('markdown', left(v.markdown, 30), 'length', length(v.markdown)) from public.artifact_versions v where v.artifact_id = '{id[0]}' order by number desc limit 3"], capture_output=True, text=True).stdout[:1500])

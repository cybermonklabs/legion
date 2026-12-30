"""errors.py <port> <log of its server> <matrix.jsonl> <dsn>: the first read of each route that gave no 200, once more, with what the server logs about it, and what the database holds of that document."""
import json, os, re, subprocess, sys, time, urllib.request as r
port, log, rows, dsn = sys.argv[1], sys.argv[2], [x for x in map(json.loads, open(sys.argv[3])) if 'target' in x], sys.argv[4]; seen = set()
ask = lambda text: subprocess.run(['psql', dsn, '-qXAt', '-F', ' ', '-v', 'ON_ERROR_STOP=1', '-c', text], capture_output=True, text=True, check=True).stdout.strip()
RULE = "coalesce(issue_key, project_key, 'agent/' || session_id) || '/' || slug"; empty, other, every = map(int, ask(f"select count(*) filter (where ref_key is null), count(*) filter (where ref_key is distinct from {RULE}), count(*) from public.artifacts").split()); print(f'REF_KEY of {every} documents and files: {empty} empty, {other} other than the server writes it')
cut = next(x['target'].split('as_of=')[1].split('&')[0] for x in rows if 'as_of=' in x['target']); added = [l.split() for l in ask("select id, slug from public.artifacts where project_key = 'PADDOC' order by id limit 3").splitlines()]
for id, slug in added:
    for path in (f'/api/v1/artifacts/{id}/text', f'/api/v1/artifacts/{id}/versions/1', f'/api/v1/projects/PADDOC/artifacts/{slug}'):
        for t in (f'?as_of={cut}', ''): rows.append(dict(kind='route', route=f'an added document{" now" if not t else ""}: {path}', size='one', at='', status=['?'], target=path + t))
bad = []
for x in rows:
    if x['kind'] != 'route' or x['status'] == ['200'] or (x['route'], x['size'].split()[0]) in seen: continue
    seen.add((x['route'], x['size'].split()[0])); at = os.path.getsize(log)
    try:
        with r.urlopen(r.Request(f"http://127.0.0.1:{port}{x['target']}", headers={'Z-As': 'alice'}), timeout=60) as a: got = f'{a.status} {a.read()[:80]}'
    except r.HTTPError as e: got = f'{e.code} {e.read()[:200]}'
    time.sleep(.4); f = open(log, errors='replace'); f.seek(at); said = [l.strip()[:700] for l in f if re.search(r'rror|panic|fail', l)][:3]; good = got.startswith('200 '); bad += [x['target']] * (not good); print(f"{'READ' if good else 'ERROR'} {x['route']} | {x['size']} | {x['at']} | {got} | {x['target']}"); [print('ERROR   log:', l) for l in said]
    id = re.search(r'[0-9a-f]{8}-[0-9a-f-]{27}', x['target'])
    if id and not good: print('ERROR   held:', subprocess.run(['psql', dsn, '-qXAt', '-F', ' ', '-c', f"select to_jsonb(v) - 'markdown' - 'search' - 'blocks' - 'authors' || jsonb_build_object('markdown', left(v.markdown, 30), 'length', length(v.markdown)) from public.artifact_versions v where v.artifact_id = '{id[0]}' order by number desc limit 3"], capture_output=True, text=True).stdout[:1500])
print(f'ERRORS: {len(bad)} reads of {len(seen)} gave no 200, {other} documents have another ref_key than the server writes'); sys.exit(1 if bad or other else 0)

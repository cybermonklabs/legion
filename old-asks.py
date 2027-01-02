"""old-asks.py <the list of recorded searches> <out dir> do=put|back [db=<database>]: a list of its own for the lanes of one trial: asks alone at a time more than 7 days back, within one project, as 650 of production's 2,419 past-time searches of a week were.
put: it keeps the list as <list>.kept and writes the new one in its place. Each search is made from a recorded one of 2 to 8 words: it keeps the words (planted ones), their meaning and the embedder's time, and gets asks alone, a project and a time 8, 14, 30 or 45 days before the newest recorded time. Two of three are in the project with the most asks, the third in the one with the fourth most.
The first 16 rows are others (901 to 916, messages alone, at the newest time): the kit asks the first 16 before a lane to open its connections, and those must not read the asks' pages in. They count in no figure.
It also counts, for each project and time, the asks that stood then and those of them that changed since. back: it puts the kept list back; where nothing is kept it does nothing."""
import collections, datetime as dt, json, os, re, shutil, subprocess, sys, urllib.parse as u
opt = dict(x.split('=', 1) for x in sys.argv[3:]); RP = sys.argv[1]; KEPT = RP + '.kept'
if opt['do'] == 'back':
    if os.path.exists(KEPT): os.replace(KEPT, RP); print('THE LIST IS BACK:', len(json.load(open(RP))), 'searches')
    else: print('NOTHING WAS KEPT: the list is the recorded one,', len(json.load(open(RP))), 'searches')
    sys.exit(0)
dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']
def refuse(why): print('REFUSED, the list is as it was:', why); sys.exit(1)
def psql(text):
    r = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
    if r.returncode: refuse(re.sub(r"'[^']{24,}'", "'…'", r.stderr)[:200])
    return [l.split('\t') for l in r.stdout.splitlines() if l]
if os.path.exists(KEPT): os.replace(KEPT, RP)
rows = json.load(open(RP)); T = lambda s: dt.datetime.fromisoformat(re.sub(r'(\.\d{6})\d*', r'\1', s).replace('Z', '+00:00')); real = [x for x in rows if int(x['n']) <= 1000]; newest = max(T(x['as_of']) for x in real)
base = {}
for x in real:
    if x['mode'] == 'meaning' and 2 <= len(x['query'].split()) <= 8 and '"' not in x['query'] and x.get('vector'): base.setdefault(x['query'], x)
base = list(base.values())
if len(base) < 20: refuse(f'only {len(base)} recorded searches of 2 to 8 words')
many = psql("select project_key, count(*) from public.search_text_versions where kind = 'ask' and ended_at = 'infinity' and project_key is not null group by 1 order by 2 desc, 1 limit 6")
if len(many) < 2: refuse('asks in fewer than two projects')
P1, P2 = many[0][0], many[min(3, len(many) - 1)][0]; AGES = [int(a) for a in opt.get('days', '8,14,30,45').split(',')]; made = []
seen = {k: (v, d) for k, v, d in psql(f"select key, visibility, created_at::date::text from public.projects where key in ('{P1}', '{P2}')")}
def like(x, n, kind, project, at):
    a = u.urlsplit(x['target']); q = [(k, v) for k, v in u.parse_qsl(a.query) if k not in ('kind', 'project', 'as_of')] + [('kind', kind), ('project', project)]
    return dict(x, n=str(n), kinds=kind, project='largest' if project == P1 else 'other', target=a.path + '?' + u.urlencode(q), as_of=at.strftime('%Y-%m-%dT%H:%M:%S.%fZ'), age_seconds=(newest - at).total_seconds())
for i in range(16): made.append(like(base[i % len(base)], 901 + i, 'message', P2, newest))
for i, x in enumerate(base * 2): made.append(like(x, 501 + i, 'ask', P2 if i % 3 == 2 else P1, newest - dt.timedelta(days=AGES[(i + i // len(base)) % len(AGES)])))
shutil.copyfile(RP, KEPT); open(RP + '.new', 'w').write(json.dumps(made)); os.replace(RP + '.new', RP); own = [x for x in made if x['kinds'] == 'ask']
open(os.path.join(sys.argv[2], 'near.jsonl'), 'w').write(''.join(json.dumps({k: v for k, v in x.items() if k not in ('vector', 'query', 'target')}) + '\n' for x in made))
print(f"THE LIST: {len(own)} searches of {len(base)} different texts, asks alone, words {sorted(collections.Counter(len(x['query'].split()) for x in own).items())}; the project with the most asks {sum(x['project'] == 'largest' for x in own)}, the other {sum(x['project'] == 'other' for x in own)}; and 16 that only open connections", flush=True)
print('ASKS THAT STAND NOW, by project, the six with the most:', ', '.join(f'{int(n):,}' for _, n in many), '| in all', f"{int(psql('select count(*) from public.search_text_versions where kind = $$ask$$ and ended_at = $$infinity$$')[0][0]):,}", '| versions of asks', f"{int(psql('select count(*) from public.search_text_versions where kind = $$ask$$')[0][0]):,}", flush=True)
for name, p in (('the most asks', P1), ('the other', P2)):
    print(f"THE PROJECT, {name}: {seen[p][0] if p in seen else 'NOT KNOWN'}, {(newest.date() - dt.date.fromisoformat(seen[p][1])).days if p in seen else '?'} days old at the newest recorded time", flush=True)
    for d in AGES:
        at = f"'{(newest - dt.timedelta(days=d)).isoformat()}'::timestamptz"; a, b, c = psql(f"select count(*) filter (where started_at <= {at} and ended_at > {at}), count(*) filter (where started_at <= {at} and ended_at > {at} and ended_at < 'infinity'), count(*) filter (where started_at > {at}) from public.search_text_versions where kind = 'ask' and project_key = '{p}'")[0]
        print(f'ASKS, {name}, {d} days back: {int(a):,} stood then, {int(b):,} of them changed since ({100 * int(b) / max(1, int(a)):.1f} %), {int(c):,} versions are newer', flush=True)

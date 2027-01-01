"""loadcheck.py <dsn> <rows.json> <shares.tsv> <out.tsv> [<scale>]: the limits of the check on a load of the full-size database. It counts, for each search, the texts that its words find in the whole table with the statement that counted production's, and holds standing and replaced ones to production's shares. It judges by counts alone."""
import collections, concurrent.futures, json, os, re, subprocess, sys
dsn, rows, shares, out = sys.argv[1:5]; SCALE = float(sys.argv[5]) if len(sys.argv) > 5 else 1; K = os.path.dirname(os.path.abspath(__file__)); web = open(f'{K}/websearch-text.sql').read().strip(); KS = ('comment', 'issue', 'ask', 'message'); V = 'public.search_text_versions'
P = {(l[0], l[1]): tuple(int(x) for x in l[2:6]) for l in (l.rstrip('\n').split('\t') for l in open(shares)) if l[0] != 'search'}; R = {r['n']: r for r in json.load(open(rows)) if r['n'] not in ('1001', '1002')}
far = {l[1]: [int(x) for x in l[6:12]] for l in (l.rstrip('\n').split('\t') for l in open(f'{K}/postings.tsv')) if l[0] == 'POSTINGS'}
def count(n):
    r = R[n]; m = re.search(r'project=([^&]+)', r['target']); kinds = ','.join(f"'{k}'" for k in KS if r['kinds'] == 'all' or k in r['kinds'].split(',')) or "'none'"
    each = ', '.join(f"count(*) filter (where v.kind = '{k}'), count(*) filter (where v.kind = '{k}' and st.stood), count(*) filter (where v.kind = '{k}' and v.started_at <= w.cut and not st.stood), count(*) filter (where v.kind = '{k}' and st.stood and v.search @@ w.tsq and v.kind in ({kinds}) {f'and v.project_key = {chr(39)}{m[1]}{chr(39)}' if m else ''})" for k in KS); q = r['query'].replace("'", "''")
    text = f"""set statement_timeout = 0; with t as materialized (select websearch_to_tsquery('english', {web.replace('$1', 'r.words')}) as tsq, '{r['as_of']}'::timestamptz as cut from (select '{q}'::text as words) r), w as materialized (select tsq, regexp_replace(querytree(tsq), '<[0-9]*-?>', '&', 'g')::tsquery as words, cut from t)
        select {each} from w cross join {V} v cross join lateral (select v.started_at <= w.cut and not exists (select from {V} l where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq and l.started_at <= w.cut) as stood offset 0) st where v.search @@ w.words"""
    done = subprocess.run(['psql', dsn, '-XAtq', '-F', ' ', '-v', 'ON_ERROR_STOP=1'], input=text, capture_output=True, text=True)
    if done.returncode or len(done.stdout.split()) != 16: sys.exit(f'PROVES NOTHING: the count of search {n}: {done.stderr[:300]}{done.stdout[:100]}')
    x = [int(v) for v in done.stdout.split()]; return n, {k: x[4 * i:4 * i + 4] for i, k in enumerate(KS)}
with concurrent.futures.ThreadPoolExecutor(int(os.environ.get('TOGETHER', 4))) as pool: got = dict(pool.map(count, R))
if set(n for n, _ in P) != set(R) or len(R) != 166: sys.exit(f'PROVES NOTHING: {len(R)} searches, {len(P) // 4} with a share')
want, bad, file = {}, [], open(out, 'w'); file.write('search\tkind\treached\tstanding_wanted\tstanding\treplaced_wanted\treplaced\tmatching_in_scope\tproduction_reached\tproduction_standing\tproduction_replaced\n')
for n in sorted(R, key=int):
    for k in KS:
        reached, stood, ended, right = got[n][k]; base, s, e, before = P[n, k]; s_, e_ = (s / base * reached, e / base * reached) if base else (0, 0); want[n, k] = (max(s_, right), e_); file.write('\t'.join(str(x) for x in (n, k, reached, round(want[n, k][0]), stood, round(e_), ended, right, base, s, e)) + '\n')
        if SCALE == 1 and reached < before: bad.append(f'search {n} reaches {reached} {k} texts, the earlier database {before}')
file.close(); total = lambda i, k: sum(want[n, k][i] for n in R); held = lambda i, k: sum(got[n][k][1 + i] for n in R); say = lambda ok, text: (print(('HOLDS ' if ok else 'MISSES ') + text), ok or bad.append(text))
for k in KS: w, h = total(0, k), held(0, k); say(abs(h - w) <= 0.05 * w, f'standing {k}: wanted {w:,.0f}, counted {h:,}, {100 * (h - w) / w:+.1f}%, limit 5% either way')
for k in ('comment', 'ask'): w, h = total(1, k), held(1, k); say(abs(h - w) <= 0.05 * w, f'replaced {k}: wanted {w:,.0f}, counted {h:,}, {100 * (h - w) / w:+.1f}%, limit 5% either way')
w, h = total(1, 'issue'), held(1, 'issue'); say(h >= 0.95 * w, f'replaced issue: wanted {w:,.0f}, counted {h:,}, {100 * (h - w) / w:+.1f}%, limit 5% below')
print(f"STATED replaced message: production's share asks for {total(1, 'message'):,.0f}, counted {held(1, 'message'):,}")
sums = {n: sum(want[n, k][0] for k in KS) for n in R}; stood = {n: sum(got[n][k][1] for k in KS) for n in R}; most = sorted(R, key=lambda n: -sums[n])[:20]; api = [n for n in R if R[n]['route'] == '/api/v1/search']
if len(api) != 6: sys.exit(f'PROVES NOTHING: {len(api)} rows of /api/v1/search')
low = [n for n in most + api if stood[n] < 0.9 * sums[n]]; say(not low, f'standing texts of the twenty heaviest and the 6 of /api/v1/search, no more than a tenth below: {[(n, round(sums[n]), stood[n]) for n in low] or "all"}')
low = [n for n in most if got[n]['comment'][2] < 0.9 * want[n, 'comment'][1]]; say(not low, f'replaced comments of the twenty heaviest, no more than a tenth below: {[(n, round(want[n, "comment"][1]), got[n]["comment"][2]) for n in low] or "all"}')
less = [(n, k, got[n][k][0], round(far[n][2 + i] * SCALE)) for n in R for i, k in enumerate(KS) if got[n][k][0] < round(far[n][2 + i] * SCALE)]; say(not less, f'reach of each kind, at least production\'s: {less[:12] or "all"}{f" and {len(less) - 12} more" if len(less) > 12 else ""}')
print('NAMED off by more than a tenth in standing texts, wanted and counted:', [(n, round(sums[n]), stood[n]) for n in sorted(R, key=lambda n: -sums[n]) if abs(stood[n] - sums[n]) > max(0.1 * sums[n], 1)])
for n in most: print(f'HEAVY {n}: standing wanted {sums[n]:,.0f}, counted {stood[n]:,}, {100 * (stood[n] - sums[n]) / sums[n]:+.1f}% | replaced ' + ', '.join(f'{k} {want[n, k][1]:,.0f} {got[n][k][2]:,}' for k in KS))
print(f'LOAD {"VALID" if not bad else "NOT VALID"} by the limits counted here{f": {len(bad)} missed" if bad else ""}; the word-match and union targets are counted by countback4.py and replay.py'); sys.exit(1 if bad else 0)

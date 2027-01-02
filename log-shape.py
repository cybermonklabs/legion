"""log-shape.py <list> <folder> db= number=kept|new [rate=<1857 versions an hour>] [lead=<5 minutes>] [minutes=<30>] [idle=<60 seconds>] [checkpoint=<300>] [alone=<0.79>]: the log of the rows of words at production's own load, over the table that was filled document by document.
It is log-today.py with another writer. SHAPE, counted in production on 2 January 2027 in a sample of 400 versions of a week: 1,857 versions in the busiest hour, of 1,094 different documents; 18 of 100 are the first version of a document, with 443 words on average; the others have 3,833 different words on average and 2,182 in the middle, and change 602 words on average, 251 in the middle, 2,294 at 95 of 100, none at all in 3 of 100. A document that is saved is often saved again at once: of the 1,857 versions 1,467, so 79 of 100, had no further one within 300 seconds, and the order of the versions here is made so (alone=). Here each later version moves the places of exactly so many words: everything behind one place moves by one, as an inserted word does it.
number=kept: a document keeps its number; the rows of the words that differ go, and the new ones come. number=new: each version gets a new number; all its rows come, then all rows of the old number go.
Two checkpoints are 300 seconds apart, as production's log shows them since 1 January 18:00Z (107 of 113 by the timer); its counters, never reset since October, gave one each 160 on average.
words= and docs=: another pair of tables with the same columns, for another index (z_places.words_filled and z_places.documents_filled otherwise). step=<file>: the SQL that makes z_places.step_rows_filled(number, old words, new words) for it; otherwise it is the step of the load test. Rows of words that a trial made (zqk...) stay where they are: no version here touches them.
RULE, for number=kept: what the step writes and the share of the vacuum of its table, at most 0.6 MB a second. Beside both: how much larger the index is after the vacuum than before the run."""
import json, math, os, random, re, statistics as S, subprocess, sys, threading, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True)
    if g.returncode: print('REFUSED', g.stderr[:400], flush=True); sys.exit(1)
    return g.stdout.strip()
RATE, LEAD, MINUTES, TURN, IDLE = (float(opt.get(k, v)) for k, v in (('rate', 1857), ('lead', 5), ('minutes', 30), ('turn', 1), ('idle', 60))); FILLED = True; NUMBER = opt['number']; assert NUMBER in ('kept', 'new'); every = 3600 / RATE
WORDS, DOCS = opt.get('words', 'z_places.words_filled'), opt.get('docs', 'z_places.documents_filled'); HERE = os.path.dirname(os.path.abspath(__file__)); assert re.fullmatch(r'z_places\.\w+', WORDS) and re.fullmatch(r'z_places\.\w+', DOCS)
PROD = dict(checkpoint_timeout=opt.get('checkpoint', '300'), max_wal_size='8192', full_page_writes='on', wal_compression='lz4', data_checksums='on', synchronous_commit='on'); have = dict(l.split('\t') for l in psql("select name, setting from pg_settings where name in (" + ', '.join(f"'{k}'" for k in PROD) + ')').splitlines())
print('SETTINGS', have, flush=True)
if have != PROD and opt.get('small') != 'yes': print('PROVES NOTHING: these settings are not those of production'); sys.exit(2)
if FILLED:
    t = time.time(); there = psql(f"select to_regclass('{DOCS}') is not null")
    if there != 't': print('PROVES NOTHING: documents-filled.sql was not run before'); sys.exit(2)
    if 'step' in opt: step_sql = open(os.path.join(HERE, opt['step'])).read(); assert 'z_places.step_rows_filled' in step_sql and WORDS in step_sql, 'the step file does not name its table'; psql(step_sql)
    else:
        step_sql = psql("select pg_get_functiondef('z_places.step_rows'::regproc)")
        for a, b in (('z_places.step_rows', 'z_places.step_rows_filled'), ('z_places.document_words', WORDS)): assert a in step_sql; step_sql = re.sub(re.escape(a) + r'\b', b, step_sql)
        psql(step_sql + ';')
    psql(r"""create or replace function z_places.moved(v_words tsvector, k int) returns tsvector language sql immutable as $$
  with p as materialized (select u.lexeme, a.at, a.w, max(a.at) over (partition by u.lexeme) as top from unnest(v_words) u left join lateral unnest(u.positions, u.weights) a(at, w) on true),
   c as materialized (select coalesce((select top from (select distinct lexeme, top from p where top < 16383) x order by top desc offset greatest(k - 1, 0) limit 1), 1) as cut)
  select case when k < 1 then v_words else (select string_agg('''' || replace(replace(lexeme, '\', '\\'), '''', '''''') || '''' || places, ' ')::tsvector from (select lexeme, coalesce(':' || string_agg(distinct (case when at >= cut and at < 16383 then at + 1 else at end)::text || case w when 'D' then '' else w end, ','), '') as places from p, c group by lexeme) x) end $$;""" + """
create or replace procedure z_places.shape_version(doc uuid, first boolean, k int, fresh_number boolean) language plpgsql as $$
declare old z_places.documents_filled; fresh tsvector; r record; g record; v_no int; v_id uuid := doc; t timestamptz[]; l pg_lsn[]; n int; gone int; log_in bigint; log_out bigint; begin
  select * into old from z_places.documents_filled where artifact_id = doc; if old.words_version is distinct from old.number then raise exception 'a document without its rows'; end if; commit;
  t[1] := clock_timestamp(); l[1] := pg_current_wal_insert_lsn();
  if first then v_id := gen_random_uuid(); fresh := old.search; insert into z_places.documents_filled (artifact_id, number, created_at, search, project_key, owner, parties) values (v_id, 1, old.created_at, fresh, old.project_key, old.owner, old.parties); old.number := 1;
  else fresh := z_places.moved(old.search, k); update z_places.documents_filled set search = fresh, number = number + 1 where artifact_id = doc; old.number := old.number + 1; end if; commit;
  t[2] := clock_timestamp(); l[2] := pg_current_wal_insert_lsn();
  if first then v_no := nextval('z_places.next_words_no'); r := z_places.step_rows_filled(v_no, ''::tsvector, fresh); n := r.n; gone := 0; log_out := 0; log_in := pg_current_wal_insert_lsn() - l[2];
  elsif fresh_number then v_no := nextval('z_places.next_words_no'); r := z_places.step_rows_filled(v_no, ''::tsvector, fresh); n := r.n; l[3] := pg_current_wal_insert_lsn(); log_in := l[3] - l[2]; g := z_places.step_rows_filled(old.words_no, old.search, ''::tsvector); gone := g.gone; log_out := pg_current_wal_insert_lsn() - l[3];
  else v_no := old.words_no; r := z_places.step_rows_filled(v_no, old.search, fresh); n := r.n; gone := r.gone; log_out := r.midlog - l[2]; log_in := pg_current_wal_insert_lsn() - r.midlog; end if;
  t[4] := clock_timestamp(); l[4] := pg_current_wal_insert_lsn();
  update z_places.documents_filled set words_version = old.number, words_no = v_no where artifact_id = v_id; t[5] := clock_timestamp(); l[5] := pg_current_wal_insert_lsn(); commit; t[6] := clock_timestamp();
  insert into z_places.writes (at, artifact_id, process, words, wrote, gone, save_ms, insert_ms, delete_ms, last_ms, commit_ms, save_log, insert_log, delete_log, last_log, kind) values (t[2], v_id, 7, length(fresh), n, gone, extract(epoch from t[2] - t[1]) * 1000, extract(epoch from t[4] - t[2]) * 1000, 0, extract(epoch from t[5] - t[4]) * 1000, extract(epoch from t[6] - t[5]) * 1000, l[2] - l[1], log_in, log_out, l[5] - l[4], case when first then 'first' when fresh_number then 'new' else 'kept' end); commit; end $$;""".replace('z_places.documents_filled', DOCS))
    print(f'THE WRITER FOR THE FILLED TABLE is made in {time.time() - t:.0f} s', flush=True)
psql(f"alter table {WORDS} set (autovacuum_enabled = off);"); until_ = time.time() + 900
while time.time() < until_ and int(psql(f"select count(*) from pg_stat_progress_vacuum where relid = '{WORDS}'::regclass")): time.sleep(2)
t = time.time(); psql(f"set vacuum_cost_delay = 0; vacuum {WORDS};"); print(f'THE ROWS WERE VACUUMED before it in {time.time() - t:.0f} s', flush=True)
most = int((IDLE + (LEAD + 6 + MINUTES + 15) * 60) / every) + 10; small_ = opt.get('small') == 'yes'
# THE SHAPE: as many versions as the run needs, hour by hour
draw = random.Random(int(opt.get('seed', 20270102))); geo = lambda lo, hi, x: lo * (hi / lo) ** x
def words_of(q): return geo(100, 2182, q / .5) if q < .5 else geo(2182, 11500, (q - .5) / .45) if q < .95 else geo(11500, 24000, (q - .95) / .05)
def moved_of(q): return 0 if q < .03 else 251 * ((q - .03) / .47) ** 1.65 if q < .5 else geo(251, 2294, (q - .5) / .45) if q < .95 else geo(2294, 3480, (q - .95) / .05)
t = time.time(); have_ = sorted((int(n), d) for d, n in (l.split('\t') for l in psql(f"set max_parallel_workers_per_gather = 8; select artifact_id, length(search) from {DOCS} where words_version = number and length(search) > 20").splitlines())); import bisect
NS = [n for n, _ in have_]; taken = set(); cap = NS[-1]
def near(n):  # a document of about n words that the run has not taken yet
    i = bisect.bisect_left(NS, n); lo, hi = i - 1, i
    while lo >= 0 or hi < len(NS):
        side = hi if lo < 0 or (hi < len(NS) and NS[hi] - n <= n - NS[lo]) else lo
        if side not in taken or small_ and draw.random() < .05: taken.add(side); return have_[side][1], NS[side]
        if side == hi: hi += 1
        else: lo -= 1
    print('TOO FEW DOCUMENTS'); sys.exit(2)
docs = []; SOON = []; HOUR = round(RATE); DIFFERENT = round(HOUR * 1094 / 1857)
while len(docs) < most:
    firsts = round(.18 * HOUR); later = HOUR - firsts; of = DIFFERENT - firsts; pool = [near(words_of((i + draw.random()) / of)) for i in range(of)]; each = pool + [draw.choice(pool) for _ in range(later - of)]
    ks = sorted((moved_of((i + draw.random()) / later) for i in range(later)), reverse=True); free = sorted(each, key=lambda d: d[1]); plan = []
    for k in ks:  # the largest change first, each in a document that has as many words
        i = bisect.bisect_left([d[1] for d in free], k); d = free.pop(draw.randrange(i, len(free)) if i < len(free) else len(free) - 1); plan.append((d[0], False, round(min(k, d[1])), d[1]))
    for i in range(firsts): d = near(min(3000, max(21, draw.expovariate(1 / 443)))); plan.append((d[0], True, 0, d[1]))
    # THE ORDER: each version at a moment of the hour; of the further versions of a document a share q comes within 300 s of the one before it
    of_ = {}; [of_.setdefault(d[0], []).append(d) for d in plan]; lone = lambda o: sum(not any(o[j][0] == d[0] for j in range(i + 1, min(len(o), i + 1 + round(300 / every)))) for i, d in enumerate(o)) / len(o); best = None
    for step in range(21):
        at = []
        for v in of_.values():
            now_ = draw.random() * 3600; at.append((now_, draw.random(), v[0]))
            for d in v[1:]: now_ = (now_ + draw.random() * 280) % 3600 if draw.random() < step / 20 else draw.random() * 3600; at.append((now_, draw.random(), d))
        o = [d for *_, d in sorted(at, key=lambda x: x[:2])]; far = abs(lone(o) - float(opt.get('alone', .79)))
        if best is None or far < best[0]: best = (far, step / 20, lone(o), o)
    SOON.append((best[1], best[2])); docs += best[3]
docs = docs[:most]; old_ = [d for d in docs if not d[1]]; at_ = lambda v, q: sorted(v)[max(0, math.ceil(len(v) * q - 1e-9) - 1)]
print(f"NUMBER={NUMBER}. THE SHAPE, made in {time.time() - t:.0f} s: {len(docs)} versions, one each {every:.2f} s; the first hour has {len({d[0] for d in docs[:HOUR]})} different documents of {HOUR} versions; of {SOON[0][1]:.0%} no further version comes within 300 s (share q {[q for q, _ in SOON]}), different documents in each 300 s of it {[len({d[0] for d in docs[i:i + round(300 / every)]}) for i in range(0, HOUR - round(300 / every) + 1, round(300 / every))]}; first versions {sum(d[1] for d in docs) / len(docs):.1%} with {S.mean(d[3] for d in docs if d[1]):.0f} words; the others have {S.mean(d[3] for d in old_):.0f} words on average, {at_([d[3] for d in old_], .5)} in the middle, and change {S.mean(d[2] for d in old_):.0f} on average, {at_([d[2] for d in old_], .5)} in the middle, {at_([d[2] for d in old_], .95)} at 95 of 100", flush=True)
INDEX = psql(f"select indexrelid::regclass::text from pg_index where indrelid = '{WORDS}'::regclass order by pg_relation_size(indexrelid) desc limit 1"); pages = lambda: [int(x) for x in psql(f"select pg_relation_size('{INDEX}') / 8192, pg_relation_size('{WORDS}') / 8192").split('\t')]; size0 = pages(); print(f'BEFORE: the index has {size0[0]:,} pages, the table {size0[1]:,}', flush=True)
marks, halt, done = [], threading.Event(), [0]; before = psql('select clock_timestamp()'); T0 = time.time()
def mark():
    v = psql(f"select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0'), (select wal_fpi from pg_stat_wal), (select num_timed + num_requested from pg_stat_checkpointer), (select n_dead_tup from pg_stat_all_tables where relid = '{WORDS}'::regclass), (select count(*) from pg_stat_progress_vacuum where relid <> '{WORDS}'::regclass)").split('\t')
    m = dict(step='mark', at=time.time() - T0, wal=int(v[0]), whole=int(v[1]), checkpoints=int(v[2]), dead=int(v[3]), others=int(v[4]), versions=done[0]); marks.append(m); out.write(json.dumps(m) + '\n'); return m
def look():
    while not halt.wait(10): mark()
w = subprocess.Popen(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, bufsize=1); late = [0]; quit_ = threading.Event(); failed = []
def write():
    try:
        for j, d in enumerate(docs):
            due = G0 + j * every
            if quit_.wait(max(0, due - time.time())): return
            w.stdin.write(f"call z_places.shape_version('{d[0]}', {'true' if d[1] else 'false'}, {d[2]}, {'true' if NUMBER == 'new' else 'false'});\nselect 'done';\n"); got = w.stdout.readline().strip()
            if got != 'done': failed.append(got[:200]); return
            done[0] = j + 1; late[0] = max(late[0], time.time() - due)
    except Exception as e: failed.append(f'{type(e).__name__} {e}'[:200])
psql('checkpoint;'); a0 = mark(); th = threading.Thread(target=look, daemon=True); th.start(); time.sleep(IDLE); a1 = mark(); G0 = time.time(); wr = threading.Thread(target=write, daemon=True); wr.start()
EVERY = int(have['checkpoint_timeout']); begun = lambda: int(psql('select num_timed + num_requested from pg_stat_checkpointer'))
def next_begin(limit):
    n, t = begun(), time.time()
    while time.time() < t + limit and not failed:
        time.sleep(1)
        if begun() > n: return True
    return False
time.sleep(LEAD * 60)
if opt.get('small') == 'yes': psql('checkpoint;')
elif not next_begin(2 * EVERY + 60): print('NO CHECKPOINT BEGAN, or the writer failed:', failed[:1]); sys.exit(2)
b0 = mark(); print('THE COUNTED TIME BEGINS', flush=True); t = time.time()
WHOLE = max(1, round(MINUTES * 60 / EVERY)); begins = [b0]
for k in range(WHOLE):
    if opt.get('small') == 'yes': time.sleep(MINUTES * 60 / WHOLE); psql('checkpoint;')
    elif not next_begin(2 * EVERY + 60): failed.append('no checkpoint began')
    if failed: break
    m = mark(); begins.append(m); print(f"  minute {(time.time() - t) / 60:.0f}: {m['versions'] - b0['versions']} versions, {(m['wal'] - b0['wal']) / 1048576 / (m['at'] - b0['at']):.2f} MB a second, checkpoints {m['checkpoints'] - b0['checkpoints']}, dead rows {m['dead']:,}", flush=True)
b1 = mark(); v0 = time.time(); psql(f"set maintenance_work_mem = '64MB'; set vacuum_cost_delay = 2; set vacuum_cost_limit = 200; vacuum {WORDS};"); c1 = mark(); took = time.time() - v0; size1 = pages()
quit_.set(); wr.join(60); halt.set(); th.join(20); w.stdin.close(); w.wait(60); psql(f"alter table {WORDS} reset (autovacuum_enabled);")
rows = [json.loads(x) for x in psql(f"select to_jsonb(x) from (select extract(epoch from at - '{before}'::timestamptz) as at, kind, words, wrote, gone, save_log, insert_log, delete_log, last_log, insert_ms + delete_ms + last_ms + commit_ms as ms from z_places.writes where process = 7 and at >= '{before}' order by writes.at) x").splitlines()]
for r in rows: out.write(json.dumps(dict(r, step='version')) + '\n')
out.flush(); MB = 1048576; owed = psql(f"select count(*) from {DOCS} where words_version is distinct from number")
def told(name, a, b):
    n, s, l = b['versions'] - a['versions'], b['at'] - a['at'], (b['wal'] - a['wal']) / MB; print(f"{name}: {l / s:.3f} MB a second | {n} versions in {s:.0f} s, {n / s * 3600:.0f} an hour | {l / max(1, n):.2f} MB a version | whole pages {(b['whole'] - a['whole']) / max(1, n):.0f} a version, {b['whole'] - a['whole']} | checkpoints {b['checkpoints'] - a['checkpoints']}", flush=True); return l / s, n / s
if failed: print('THE WRITER FAILED:', failed[0]); sys.exit(2)
idle = told('IDLE, no version', a0, a1)[0]; plain, per = told('WITHOUT A VACUUM', b0, b1); along = told('WHILE THE VACUUM RAN', b1, c1)[0]
mine = [r for r in rows if b0['at'] <= r['at'] < b1['at']]; part = lambda *k: sum(sum(r[x] or 0 for x in k) for r in mine) / MB / (b1['at'] - b0['at']); print(f"OF THESE, seen from inside the writer: the save as today {part('save_log'):.3f} MB a second, the step {part('insert_log', 'delete_log', 'last_log'):.3f} (rows go {part('delete_log'):.3f}, rows come {part('insert_log'):.3f}, switch {part('last_log'):.3f}) | the step a version, middle {S.median((r['insert_log'] + r['delete_log'] + r['last_log']) for r in mine) / MB:.2f} MB | rows written {S.mean(r['wrote'] for r in mine):.0f}, gone {S.mean(r['gone'] for r in mine):.0f}, different words {S.mean(r['words'] for r in mine):.0f} | the step's time, middle {S.median(r['ms'] for r in mine):.0f} ms")
n_rows = float(psql(f"select reltuples from pg_class where oid = '{WORDS}'::regclass")); dead = S.mean(r['gone'] for r in mine) * per; again = (50 + .01 * n_rows) / dead; seen = sorted(marks, key=lambda m: m['at'])
def log_at(t):  # the log at a moment, between the two marks around it
    i = next((k for k, m in enumerate(seen) if m['at'] >= t), len(seen) - 1); a, b = seen[max(0, i - 1)], seen[i]; return b['wal'] if b['at'] == a['at'] else a['wal'] + (b['wal'] - a['wal']) * min(1, (t - a['at']) / (b['at'] - a['at']))
beside = S.mean((log_at(m['at'] + took) - log_at(m['at'])) / MB for m in begins[:-1]); extra = (along * (c1['at'] - b1['at'])) - beside * (c1['at'] - b1['at']) / took; whole = plain + extra / max(again, took)
print(f"THE VACUUM took {took:.0f} s and wrote {extra:.0f} MB more than the versions write in as long a time after a checkpoint ({beside:.0f} MB, mean of {len(begins) - 1}) | production's server would begin one after {again / 60:.1f} minutes at this rate, {b1['dead']:,} rows were dead when this one began")
step_ = part('insert_log', 'delete_log', 'last_log'); share = step_ + extra / max(again, took); print(f"WITH THE VACUUM, spread over that time: all the server writes {whole:.3f} MB a second = {whole / per:.2f} MB a version | OUR SHARE, the step and the vacuum: {step_:.3f} + {extra / max(again, took):.3f} = {share:.3f} MB a second = {share / per:.2f} MB a version")
n_ = c1['versions']; print(f"THE INDEX: {size0[0]:,} pages before, {size1[0]:,} after {n_} versions and the vacuum: {(size1[0] - size0[0]) * 8 / 1024:.0f} MB more, {(size1[0] - size0[0]) / size0[0]:.2%} | at {RATE:.0f} versions an hour {(size1[0] - size0[0]) * 8 / 1024 / max(1, n_) * RATE:.0f} MB an hour | the table {(size1[1] - size0[1]) * 8 / 1024:.0f} MB more")
kinds = sorted({r['kind'] for r in mine}); print('BY KIND: ' + ' | '.join(f"{k}: {len(v)} versions, log of the step {S.mean((r['insert_log'] + r['delete_log'] + r['last_log']) for r in v) / MB:.2f} MB on average, {S.median((r['insert_log'] + r['delete_log'] + r['last_log']) for r in v) / MB:.2f} in the middle, rows {S.mean(r['wrote'] for r in v):.0f} written and {S.mean(r['gone'] for r in v):.0f} gone, time {S.median(r['ms'] for r in v):.0f} ms in the middle" for k in kinds for v in [[r for r in mine if r['kind'] == k]]))
print(f"NUMBER={NUMBER}, PRODUCTION'S SHAPE, OUR SHARE AT MOST 0.6 MB A SECOND: {'YES' if share <= .6 else 'NO'} ({share:.3f}) | whole intervals between checkpoints {b1['checkpoints'] - b0['checkpoints']} of {WHOLE} | the latest version came {late[0]:.1f} s late | other vacuums seen in {sum(m['others'] > 0 for m in marks if b0['at'] <= m['at'] <= b1['at'])} marks | documents behind afterwards {owed}")
sys.exit(0 if owed == '0' else 2)

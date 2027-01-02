"""log-today.py <list> <folder> db= [rate=<3785 versions an hour>] [lead=<5 minutes>] [minutes=<30>] [table=built|filled] [turn=<33101>] [idle=<120 seconds>]: the log of the server at today's load, one tenth of the load test's.
The documents are those of the load test, drawn at random with its turns, and each version is one of its kinds by its chances: the writer is its own procedure z_places.write_version. One writer, each version at its due time. Whole pages, compression of pages and checksums are production's, and the script refuses others. checkpoint=<300>: the seconds between two checkpoints. Production's setting is 300, but its counters since October show one each 160 on average, so the deciding table runs with 160.
IDLE: first <idle> seconds without a version, as a control. Then <lead> minutes that are not counted, and the wait for the begin of a checkpoint. From there whole intervals between two begins of checkpoints are counted, <minutes> minutes in all, without a vacuum of the rows' table. Then one vacuum of it with production's pace, while the versions go on. What is written from the vacuum's begin to its end, less what the versions write in as long a time after each of the counted checkpoints, is spread over the time in which so many rows die that production's server would begin one.
table=filled: the same over z_places.words_filled, whose index was filled document by document, with a copy of the documents of its own, so that the other tables stay as they are.
RULE, on the table that production will have: what the step writes and the share of the vacuum of its table, times 1.16 (for about 1,800 versions an hour of production's length, its busiest hour), at most 0.6 MB a second. If only the plain number keeps it, the run is made again at about 4,400 an hour, and that one decides. The save as it is today stands beside it and is not in it. near.jsonl has each mark (every 10 seconds) and each version."""
import json, os, re, statistics as S, subprocess, sys, threading, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True)
    if g.returncode: print('REFUSED', g.stderr[:400], flush=True); sys.exit(1)
    return g.stdout.strip()
RATE, LEAD, MINUTES, TURN, IDLE = (float(opt.get(k, v)) for k, v in (('rate', 3785), ('lead', 5), ('minutes', 30), ('turn', 33101), ('idle', 120))); FILLED = opt.get('table') == 'filled'; every = 3600 / RATE
WORDS, DOCS, CALL = ('z_places.words_filled', 'z_places.documents_filled', 'z_places.write_version_filled') if FILLED else ('z_places.document_words', 'z_places.documents', 'z_places.write_version')
PROD = dict(checkpoint_timeout=opt.get('checkpoint', '300'), max_wal_size='8192', full_page_writes='on', wal_compression='lz4', data_checksums='on', synchronous_commit='on'); have = dict(l.split('\t') for l in psql("select name, setting from pg_settings where name in (" + ', '.join(f"'{k}'" for k in PROD) + ')').splitlines())
print('SETTINGS', have, flush=True)
if have != PROD and opt.get('small') != 'yes': print('PROVES NOTHING: these settings are not those of production'); sys.exit(2)
if FILLED:
    t = time.time(); there = psql(f"select to_regclass('{DOCS}') is not null")
    if there != 't': print('PROVES NOTHING: documents-filled.sql was not run before'); sys.exit(2)
    for name in ('z_places.step_rows', 'z_places.write_kind', 'z_places.write_version'):
        text = psql(f"select pg_get_functiondef('{name}'::regproc)")
        for a, b in (('z_places.step_rows', 'z_places.step_rows_filled'), ('z_places.write_kind', 'z_places.write_kind_filled'), ('z_places.write_version', 'z_places.write_version_filled'), ('z_places.document_words', WORDS), ('z_places.documents', DOCS)): text = re.sub(re.escape(a) + r'\b', b, text)
        assert 'z_places.documents ' not in text and 'z_places.document_words ' not in text, name; psql(text + ';')
    print(f'THE WRITER FOR THE FILLED TABLE is made in {time.time() - t:.0f} s', flush=True)
psql(f"alter table {WORDS} set (autovacuum_enabled = off);"); until_ = time.time() + 900
while time.time() < until_ and int(psql(f"select count(*) from pg_stat_progress_vacuum where relid = '{WORDS}'::regclass")): time.sleep(2)
t = time.time(); psql(f"set vacuum_cost_delay = 0; vacuum {WORDS};"); print(f'THE ROWS WERE VACUUMED before it in {time.time() - t:.0f} s', flush=True)
most = int((IDLE + (LEAD + 6 + MINUTES + 15) * 60) / every) + 10; docs = [l for l in psql(f"select artifact_id from z_places.turns where turn >= {int(TURN)} order by turn limit {most}").split()]; print(f'{len(docs)} turns, {len(set(docs))} different documents | one version each {every:.2f} s', flush=True)
if len(docs) < most and opt.get('small') != 'yes': print('TOO FEW TURNS'); sys.exit(2)
marks, halt, done = [], threading.Event(), [0]; before = psql('select clock_timestamp()'); T0 = time.time()
def mark():
    v = psql(f"select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0'), (select wal_fpi from pg_stat_wal), (select num_timed + num_requested from pg_stat_checkpointer), (select n_dead_tup from pg_stat_all_tables where relid = '{WORDS}'::regclass), (select count(*) from pg_stat_progress_vacuum where relid <> '{WORDS}'::regclass)").split('\t')
    m = dict(step='mark', at=time.time() - T0, wal=int(v[0]), whole=int(v[1]), checkpoints=int(v[2]), dead=int(v[3]), others=int(v[4]), versions=done[0]); marks.append(m); out.write(json.dumps(m) + '\n'); return m
def look():
    while not halt.wait(10): mark()
w = subprocess.Popen(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, bufsize=1); late = [0]; quit_ = threading.Event(); failed = []
def write():
    try:
        for j, d in enumerate(docs * (1 + most // max(1, len(docs)))):
            due = G0 + j * every
            if quit_.wait(max(0, due - time.time())): return
            w.stdin.write(f"call {CALL}('{d}', {9800000 + j}, null, 7);\nselect 'done';\n"); got = w.stdout.readline().strip()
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
b1 = mark(); v0 = time.time(); psql(f"set maintenance_work_mem = '64MB'; set vacuum_cost_delay = 2; set vacuum_cost_limit = 200; vacuum {WORDS};"); c1 = mark(); took = time.time() - v0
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
print(f"{'FILLED INDEX' if FILLED else 'BUILT INDEX'}, OUR SHARE TIMES 1.16 AT MOST 0.6 MB A SECOND: {'yes' if share * 1.16 <= .6 else 'ONLY WITHOUT THE 1.16, run it at 4,400' if share <= .6 else 'NO'} ({share * 1.16:.3f}; plain {share:.3f}) | whole intervals between checkpoints {b1['checkpoints'] - b0['checkpoints']} of {WHOLE} | the latest version came {late[0]:.1f} s late | other vacuums seen in {sum(m['others'] > 0 for m in marks if b0['at'] <= m['at'] <= b1['at'])} marks | documents behind afterwards {owed}")
sys.exit(0 if owed == '0' else 2)

"""fixture.py <dsn> <port of a server of the database> <scale>: what the generated database lacks for the reads of the matrix, each once:
an agent with many deliveries among many other agents, documents of no issue with asks, three Verification documents with checks
and results, the Inbox of one person, and one ask as production's slow ones, whose answer
has 429,000 to 444,000 bytes on an issue with 329,061 events. All of it is older than the oldest past time that is read."""
import time, datetime, json, re, subprocess, sys, urllib.parse as u, urllib.request as r
dsn, port, scale = sys.argv[1], sys.argv[2], sys.argv[3]; small = scale != '1'; events = 9_000 if small else 329_061; LOW, HIGH = 429_000, 444_000; SPAN, OLDEST = 74 * 86_400, 2_462_568
def sql(*texts, tries=3):
    done = subprocess.run(['psql', dsn, '-X', '-v', 'ON_ERROR_STOP=1', '-At', '-F', '\t'], input='\n;\n'.join(texts) + '\n;\n', capture_output=True, text=True)  # on standard input: an argument holds 128 KiB at most
    if done.returncode and tries and done.stderr.startswith('psql: error: connection to server'): time.sleep(1); return sql(*texts, tries=tries - 1)  # refused before any statement ran
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:400]} in {texts[-1][:160]}')
    return [line.split('\t') for line in done.stdout.splitlines()]
newest, oldest = sql("select extract(epoch from max(created_at)), extract(epoch from min(created_at)) from public.events")[0]
cut = float(newest) - (float(newest) - float(oldest)) * OLDEST / SPAN; stamp = lambda t: datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')
old = f'to_timestamp({cut})'; sql("create table if not exists corpus.thread_was (id uuid primary key, issue_key text)", "create table if not exists corpus.fixture (name text primary key, made timestamptz not null default now())")
have = {n[0] for n in sql("select name from corpus.fixture")}; done = lambda name: sql(f"insert into corpus.fixture (name) values ('{name}') on conflict do nothing")
quote = lambda s: "'" + s.replace("'", "''") + "'"
many, others, issues = (300, 600, 10) if small else (3_000, 20_000, 60)
if 'agents' not in have:
    for name, n in (("'fixture-agent'", many), ("'fixture-other-' || (g % 400)", others)):
        sql("begin", "set local session_replication_role = replica", f"""with place as (select array_agg(key order by created_at) as keys from (select key, created_at from public.issues where created_at < to_timestamp({float(oldest) + (cut - float(oldest)) / 2}) order by created_at limit {issues}) i),
            post as (select gen_random_uuid() as id, gen_random_uuid() as message_id, g, {name} as session, place.keys[1 + g % cardinality(place.keys)] as issue, to_timestamp({cut - 86_400}) - g * interval '3 seconds' as at, '{{"kind":"user","id":"alice"}}'::jsonb as author from place, generate_series(1, {n}) g),
            commented as (insert into public.comments (id, issue_key, author, body, created_at) select id, issue, author, 'A mention of an agent.', at from post),
            mentioned as (insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at) select id, 'session:' || session, 1, 'btw', session, 'sent', at from post),
            sent as (insert into public.messages (id, issue_key, author, body, target, created_at) select message_id, issue, author, 'A message to an agent.', 'session:' || session, at from post),
            attempted as (insert into public.message_deliveries (message_id, attempt, delivery, session_id, state, created_at) select message_id, 1, 'btw', session, 'sent', at from post)
            insert into public.events (id, issue_key, seq, type, actor, payload, notify, created_at, published_at)
            select (select max(id) from public.events) + row_number() over (order by at, g, e.n), issue, coalesce((select max(seq) from public.events x where x.issue_key = issue), 0) + row_number() over (partition by issue order by at, g, e.n), e.type, author, e.payload, false, at, at
            from post cross join lateral (values (1, 'comment.created', jsonb_build_object('id', id, 'issue_key', issue, 'author', author, 'body', 'A mention of an agent.', 'created_at', at)),
                (2, 'comment.delivery', jsonb_build_object('comment_id', id, 'target', 'session:' || session, 'attempt', 1, 'delivery', 'btw', 'session_id', session, 'state', 'sent')),
                (3, 'message.created', jsonb_build_object('id', message_id, 'issue_key', issue, 'author', author, 'body', 'A message to an agent.', 'target', 'session:' || session, 'created_at', at)),
                (4, 'message.delivery', jsonb_build_object('message_id', message_id, 'target', 'session:' || session, 'attempt', 1, 'delivery', 'btw', 'session_id', session, 'state', 'sent'))) e(n, type, payload)""", "commit")
    done('agents'); print(f'FIXTURE agents: one with {many} mentions and {many} messages, 400 others with {others} of each, on {issues} issues')
if 'documents' not in have:
    sql("begin", "set local session_replication_role = replica", f"""with doc as (select id, row_number() over (order by created_at, id) as n from public.artifacts where kind = 'doc' and issue_key is null and session_id is null and project_key is not null and created_at < {old} order by created_at, id limit 50),
        ask as (select gen_random_uuid() as id, doc.id as artifact_id, g, to_timestamp({cut - 43_200}) + g * interval '1 second' as at, '{{"kind":"session","id":"fixture-agent"}}'::jsonb as author from doc cross join lateral generate_series(1, case when doc.n = 1 then 60 else 1 end) g),
        opened as (insert into public.asks (id, artifact_id, author, question, created_at, state) select id, artifact_id, author, 'Does this document say it right?', at, 'open' from ask)
        insert into public.events (id, artifact_id, seq, type, actor, payload, notify, created_at, published_at)
        select (select max(id) from public.events) + row_number() over (order by at, artifact_id, g), artifact_id, coalesce((select max(seq) from public.events x where x.artifact_id = ask.artifact_id), 0) + row_number() over (partition by artifact_id order by g), 'ask.opened', author,
            jsonb_build_object('id', id, 'artifact_id', artifact_id, 'author', author, 'question', 'Does this document say it right?', 'options', '[]'::jsonb, 'created_at', at, 'state', 'open'), false, at, at from ask""", "commit")
    done('documents'); print('FIXTURE documents of no issue with asks:', *sql(f"select count(distinct artifact_id), count(*), max(n) from (select artifact_id, count(*) over (partition by artifact_id) as n from public.asks where artifact_id is not null) a")[0])
times = {'an hour': stamp(float(newest) - 3600), 'the oldest of production': stamp(cut)}
def fetched(path, at, who='alice'):
    with r.urlopen(r.Request(f"http://127.0.0.1:{port}{path}{'&' if '?' in path else '?'}{u.urlencode({'as_of': at})}", headers={'Z-As': who}), timeout=900) as a: return a.read()
words = lambda seed, n: "(select substr(string_agg(md5(" + seed + " || w::text), ' '), 1, " + str(n) + ") from generate_series(1, " + str(n // 33 + 1) + ") w)"
if 'checks' not in have:
    # production's answers of results: 6,526 bytes at the least, 51,648 at the median, 904,302 at the most; of blocks 30,773 and 240,311
    for size_, (blocks, long, results, each) in {'small': (3, 700, 1, 500), 'median': (14, 1_600, 1, 700), 'largest': (45, 4_000, 9, 500)}.items():
        found = sql(f"""select a.id::text, a.issue_key from public.artifacts a where a.kind = 'doc' and a.issue_key is not null and a.role is null and a.created_at < {old} and exists (select from public.artifact_versions v where v.artifact_id = a.id and v.created_at < {old} and v.markdown is not null)
            and not exists (select from public.artifacts o where o.issue_key = a.issue_key and o.role is not null) order by md5(a.id::text) limit 1""")
        if not found: sys.exit('PROVES NOTHING: no document of an issue to hold checks')
        doc, issue = found[0]; text = ['# Verification', '']
        for n in range(1, blocks + 1):
            filler = lambda what, much: ' '.join(f'{what} {n} step {k} reads the server' for k in range(much // 30))
            text += [f':::check{{#c-fixture-{n} surface="cli" run="{filler("run", long // 2)}" when="before_merge" negative_control="{filler("control", long // 4)}"}}', filler('claim', long // 4) + '.', ':::', '']
        body = quote('\n'.join(text))
        sql("begin", "set local session_replication_role = replica", f"update public.artifacts set role = 'verification' where id = '{doc}'", f"update public.artifact_versions set markdown = {body} where artifact_id = '{doc}' and markdown is not null",
            f"""insert into public.check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, surface, run, observed, commit_sha, negative_control, verdict, session, actor, created_at)
                select '{issue}', '{issue}', '{doc}', 'c-fixture-' || n, 1, repeat('0', 64), 'tester', 'cli', {words("'run' || n || '.' || k", each)}, {words("'seen' || n || '.' || k", each)}, md5(k::text) || '01234567', 'The control fails.', 'pass', 'fixture-agent', '{{"kind":"session","id":"fixture-agent"}}', {old} - interval '2 days' + (n * 100 + k) * interval '1 second'
                from generate_series(1, {blocks}) n, generate_series(1, {results}) k""", "commit")
        slug = sql(f"select slug from public.artifacts where id = '{doc}'")[0][0]; seen = {}
        for name, at in times.items():
            answer = fetched(f'/api/v1/issues/{issue}/results', at); checks = json.loads(answer)['checks']; seen[name] = (len(answer), len(checks), sum(len(c['results']) for c in checks), len(fetched(f'/api/v1/issues/{issue}/artifacts/{slug}/blocks', at)))
        print(f'FIXTURE checks, {size_}: {issue}, bytes of its results, checks, results, bytes of its blocks: {seen}')
        if any(v[1:3] != (blocks, blocks * results) or v[3] < 1_000 for v in seen.values()): sys.exit('PROVES NOTHING: the checks are not all read')
    for table in ('artifact_versions', 'check_results', 'artifacts'): sql(f'vacuum analyze public.{table}')
    done('checks')
if 'inbox' not in have:
    # production's one read of an Inbox at a past time had 60,588 bytes
    who = 'fixture-inbox-2@example.test'; asker = '{"kind":"session","id":"fixture-agent"}'
    sql("begin", "set local session_replication_role = replica", f"""with stays as (select key, project_key, created_at from public.issues i where closed_at is null and created_at < {old} - interval '3 days' and not exists (select from public.events e where e.issue_key = i.key and e.payload->>'closed_at' is not null)), least as (select project_key from stays group by 1 order by count(*), 1 limit 1), place as (select array_agg(key order by created_at) as keys from (select key, created_at from stays where project_key = (select project_key from least) order by created_at limit 40) i),
        ask as (select gen_random_uuid() as id, gen_random_uuid() as reply, g, place.keys[1 + g % cardinality(place.keys)] as issue, {old} - interval '1 day' + g * interval '1 minute' as at, '{asker}'::jsonb as author, {words("'question' || g", 600)} as question, {words("'reply' || g", 500)} as body from place, generate_series(1, 21) g),
        opened as (insert into public.asks (id, issue_key, author, question, created_at, state, asked_of) select id, issue, author, question, at, 'open', '{who}' from ask),
        replied as (insert into public.comments (id, issue_key, author, body, created_at, ask_id) select reply, issue, author, body, at + interval '1 second', id from ask)
        insert into public.events (id, issue_key, seq, type, actor, payload, notify, created_at, published_at)
        select (select max(id) from public.events) + row_number() over (order by at, g, e.n), issue, coalesce((select max(seq) from public.events x where x.issue_key = issue), 0) + row_number() over (partition by issue order by at, g, e.n), e.type, author, e.payload, false, at + e.n * interval '1 second', at + e.n * interval '1 second'
        from ask cross join lateral (values (0, 'ask.opened', jsonb_build_object('id', id, 'issue_key', issue, 'author', author, 'question', question, 'options', '[]'::jsonb, 'created_at', at, 'state', 'open', 'asked_of', '{who}')),
            (1, 'comment.created', jsonb_build_object('id', reply, 'issue_key', issue, 'author', author, 'body', body, 'ask_id', id, 'created_at', at + interval '1 second'))) e(n, type, payload)""", "commit")
    for table in ('asks', 'comments', 'events'): sql(f'vacuum analyze public.{table}')
    seen = {}
    for name, at in times.items():
        answer = fetched('/api/v2/me/inbox', at, who); held = json.loads(answer).get('items', []); seen[name] = (len(answer), len(held), sum(len((i['ask'].get('thread') or {}).get('replies') or []) for i in held))
    print(f'FIXTURE inbox of {who}: bytes, asks, replies {seen}')
    if any(v[1:] != (21, 21) for v in seen.values()): sys.exit('PROVES NOTHING: the Inbox is not whole')
    done('inbox')
held = [int(n) for n in sql('select count(*), count(*) filter (where exists (select from public.comment_deliveries d where d.comment_id = w.id)) from corpus.thread_was w')[0]]
if held[0] > 100 and held[1] >= 28: print(f'FIXTURE the slow ask stands already, with {held[0]} replies, {held[1]} of them with an attempt'); sys.exit(0)
asks = sql(f"""select a.issue_key, a.id::text, a.created_at::text from public.asks a where a.issue_key is not null and a.created_at < to_timestamp({cut})
    order by exists (select from public.comments c where c.ask_id = a.id), a.created_at limit 1""")
if held[0]: asks = sql("select distinct a.issue_key, a.id::text, a.created_at::text from corpus.thread_was w join public.comments c on c.id = w.id join public.asks a on a.id = c.ask_id")  # an ask made before is made anew, not a second one
if not asks: sys.exit('PROVES NOTHING: no ask before the oldest past time')
key, ask, opened = asks[0]
print(f'ASK {ask} of {key}, asked {opened}; asks before the oldest past time and all', *sql(f"select count(*) filter (where created_at < to_timestamp({cut})), count(*), min(created_at) from public.asks")[0])
free = f"""from public.comments c where c.ask_id is null and c.artifact_id is null and c.anchor is null and c.reply_to is null and c.answers is null and c.deleted_at is null and c.issue_key is not null
    and c.created_at > '{opened}' and c.created_at < to_timestamp({cut}) and not exists (select from public.comments o where o.reply_to = c.id)"""
print('FREE', *sql(f"select count(*), percentile_disc(0.5) within group (order by length(body)), percentile_disc(0.95) within group (order by length(body)), max(length(body)), count(*) filter (where exists (select from public.comment_deliveries d where d.comment_id = c.id)) {free}")[0])
def size(at):
    with r.urlopen(f"http://127.0.0.1:{port}/api/v1/asks/{ask}?{u.urlencode({'as_of': at})}", timeout=900) as a: return len(a.read())
each, replies, last = (430_000 - 206 * 700) / 206, 206, None
for turn in range(12):
    sql("begin", "set local session_replication_role = replica", "update public.comments c set ask_id = null, issue_key = w.issue_key from corpus.thread_was w where w.id = c.id", "delete from corpus.thread_was",
        f"""insert into corpus.thread_was with sent as (select c.id, c.issue_key, length(c.body) as size, exists (select from public.comment_deliveries d where d.comment_id = c.id) as has {free}),
            near as (select *, row_number() over (partition by has order by abs(size - {each}), md5(id::text)) as n from sent), chosen as (select * from near where has and n <= 28)
            select id, issue_key from chosen union all (select id, issue_key from near where not has and n <= {replies} - (select count(*) from chosen))""",
        f"update public.comments c set ask_id = '{ask}', issue_key = '{key}' from corpus.thread_was w where w.id = c.id", "commit")
    got = {name: size(at) for name, at in times.items()}; n, sent, body = sql("select count(*), count(*) filter (where exists (select from public.comment_deliveries d where d.comment_id = c.id)), sum(length(body)) from public.comments c join corpus.thread_was w using (id)")[0]
    print(f'TRY {turn + 1}: {n} replies, {sent} of them with an attempt, {body} characters, answers of {got} bytes')
    if all(LOW <= b <= HIGH for b in got.values()): break
    if last == got['an hour']: replies = round(replies * 436_500 / got['an hour'])
    last = got['an hour']; each = max(20, each + (436_500 - last) / replies)
held = int(sql(f"select count(*) from public.events where issue_key = '{key}'")[0][0])
if held < events:
    sql(f"""with span as (select min(created_at) as first, max(created_at) as last from public.events where issue_key = '{key}'), held as (select count(*) as n, max(seq) as seq from public.events where issue_key = '{key}'), top as (select max(id) as id from public.events)
        insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
        select top.id + g, '{key}', held.seq + g, 'check.state_changed', '{{"kind": "user", "id": "alice"}}', jsonb_build_object('check', md5(g::text), 'state', 'pass', 'detail', repeat(md5(g::text), 12)), false,
            span.first + (span.last - span.first) * (g::float8 / ({events} - held.n)), span.first + (span.last - span.first) * (g::float8 / ({events} - held.n)) from span, held, top, generate_series(1, {events} - held.n) g""")
for table in ('events', 'comments'): sql(f'vacuum analyze public.{table}')
got = {name: size(at) for name, at in times.items()}; print(f"FIXTURE ask {ask}: answers of {got} bytes, {sql(f'''select count(*) from public.events where issue_key = '{key}' ''')[0][0]} events of {key}")
if not small and not all(LOW <= b <= HIGH for b in got.values()): sys.exit('PROVES NOTHING: no answer of 429,000 to 444,000 bytes')
done('slow ask')

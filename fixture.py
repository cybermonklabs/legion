"""fixture.py <dsn> <port of a server of the database> <scale>: what the generated database lacks for the reads of the matrix, each once:
an agent with many deliveries among many other agents, documents of no issue with asks, and one ask as production's slow ones, whose answer
has 429,000 to 444,000 bytes on an issue with 329,061 events. All of it is older than the oldest past time that is read."""
import datetime, json, re, subprocess, sys, urllib.parse as u, urllib.request as r
dsn, port, scale = sys.argv[1], sys.argv[2], sys.argv[3]; small = scale != '1'; events = 9_000 if small else 329_061; LOW, HIGH = 429_000, 444_000; SPAN, OLDEST = 74 * 86_400, 2_462_568
def sql(*texts):
    done = subprocess.run(['psql', dsn, '-v', 'ON_ERROR_STOP=1', '-At', '-F', '\t', *[a for t in texts for a in ('-c', t)]], capture_output=True, text=True)
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:400]} in {texts[-1][:160]}')
    return [line.split('\t') for line in done.stdout.splitlines()]
newest, oldest = sql("select extract(epoch from max(created_at)), extract(epoch from min(created_at)) from public.events")[0]
cut = float(newest) - (float(newest) - float(oldest)) * OLDEST / SPAN; stamp = lambda t: datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')
old = f'to_timestamp({cut})'; sql("create table if not exists corpus.thread_was (id uuid primary key, issue_key text)", "create table if not exists corpus.fixture (name text primary key, made timestamptz not null default now())")
have = {n[0] for n in sql("select name from corpus.fixture")}; done = lambda name: sql(f"insert into corpus.fixture (name) values ('{name}')")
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
if 'slow ask' in have or int(sql('select count(*) from corpus.thread_was')[0][0]) > 100: print('FIXTURE the slow ask stands already'); sys.exit(0)
asks = sql(f"""select a.issue_key, a.id::text, a.created_at::text from public.asks a where a.issue_key is not null and a.created_at < to_timestamp({cut})
    order by exists (select from public.comments c where c.ask_id = a.id), a.created_at limit 1""")
if not asks: sys.exit('PROVES NOTHING: no ask before the oldest past time')
key, ask, opened = asks[0]
print(f'ASK {ask} of {key}, asked {opened}; asks before the oldest past time and all', *sql(f"select count(*) filter (where created_at < to_timestamp({cut})), count(*), min(created_at) from public.asks")[0])
free = f"""from public.comments c where c.ask_id is null and c.artifact_id is null and c.anchor is null and c.reply_to is null and c.answers is null and c.deleted_at is null and c.issue_key is not null
    and c.created_at > '{opened}' and c.created_at < to_timestamp({cut}) and not exists (select from public.comments o where o.reply_to = c.id)"""
print('FREE', *sql(f"select count(*), percentile_disc(0.5) within group (order by length(body)), percentile_disc(0.95) within group (order by length(body)), max(length(body)), count(*) filter (where exists (select from public.comment_deliveries d where d.comment_id = c.id)) {free}")[0])
def size(at):
    with r.urlopen(f"http://127.0.0.1:{port}/api/v1/asks/{ask}?{u.urlencode({'as_of': at})}", timeout=900) as a: return len(a.read())
each, replies, last = (430_000 - 206 * 700) / 206, 206, None
times = {'an hour': stamp(float(newest) - 3600), 'the oldest of production': stamp(cut)}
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

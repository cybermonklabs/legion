"""askfix.py <dsn> <port> <events>: gives the database one ask as production's slow ones: an answer of 429,000 to 444,000 bytes, on an issue with so many events.
Comments that belong to no thread become replies of the ask, at past times too, since a reply's ask never changes."""
import datetime, json, re, subprocess, sys, urllib.parse as u, urllib.request as r
dsn, port, events = sys.argv[1], sys.argv[2], int(sys.argv[3]); LOW, HIGH = 429_000, 444_000; SPAN, OLDEST = 74 * 86_400, 2_462_568
def sql(*texts):
    done = subprocess.run(['psql', dsn, '-v', 'ON_ERROR_STOP=1', '-At', '-F', '\t', *[a for t in texts for a in ('-c', t)]], capture_output=True, text=True)
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:400]} in {texts[-1][:160]}')
    return [line.split('\t') for line in done.stdout.splitlines()]
newest, oldest = sql("select extract(epoch from max(created_at)), extract(epoch from min(created_at)) from public.events")[0]
cut = float(newest) - (float(newest) - float(oldest)) * OLDEST / SPAN; stamp = lambda t: datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.%fZ')
asks = sql(f"""select a.issue_key, a.id::text, a.created_at::text from public.asks a where a.issue_key is not null and a.created_at < to_timestamp({cut})
    order by exists (select from public.comments c where c.ask_id = a.id), a.created_at limit 1""")
if not asks: sys.exit('PROVES NOTHING: no ask before the oldest past time')
key, ask, opened = asks[0]
print(f'ASK {ask} of {key}, asked {opened}; asks before the oldest past time and all', *sql(f"select count(*) filter (where created_at < to_timestamp({cut})), count(*), min(created_at) from public.asks")[0])
free = f"""from public.comments c where c.ask_id is null and c.artifact_id is null and c.anchor is null and c.reply_to is null and c.answers is null and c.deleted_at is null and c.issue_key is not null
    and c.created_at > '{opened}' and c.created_at < to_timestamp({cut}) and not exists (select from public.comments o where o.reply_to = c.id)"""
print('FREE', *sql(f"select count(*), percentile_disc(0.5) within group (order by length(body)), percentile_disc(0.95) within group (order by length(body)), max(length(body)), count(*) filter (where exists (select from public.comment_deliveries d where d.comment_id = c.id)) {free}")[0])
sql("create table if not exists corpus.thread_was (id uuid primary key, issue_key text)")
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
if not all(LOW <= b <= HIGH for b in got.values()): sys.exit('PROVES NOTHING: no answer of 429,000 to 444,000 bytes')

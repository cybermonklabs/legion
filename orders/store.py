# The statements of one build, cut out of its Go source, as functions on a real schema whose clock the search sets.
import re, psycopg, datetime as dt
T0 = dt.datetime(2027, 1, 1, tzinfo=dt.timezone.utc)
def real(t):
    if t is None: return None
    if t[0] < 0: return dt.datetime(1970, 1, 1, tzinfo=dt.timezone.utc)
    return T0 + dt.timedelta(seconds=t[0]*100 + t[1], milliseconds=t[2])
def back(x):
    if x is None: return None
    ms = round((x - T0).total_seconds()*1000)
    if ms < 0: return (-1, 0, 0)
    return (ms//100000, ms % 100000//1000, ms % 1000)
def texts(path, func):
    s = open(path).read(); i = s.index('func ' + func + '('); body = s[i:s.index('\n}\n', i)]
    reach = re.search(r'const pushesReach = `([^`]*)`', s)
    if reach: body = body.replace('`+pushesReach+`', reach.group(1))
    return [x for x in re.findall(r'`([^`]*)`', body) if re.search(r'\b(insert|update|select)\b', x)]
def window_push(path, commit):
    return [x for x in texts(path, 'recordWindowPush') if f'set {commit} = $3' in x][0]
def setup(db, build):
    db.execute('drop schema if exists t cascade; create schema t; set search_path = t, pg_catalog, public')
    for f, v in (('clock_timestamp', 'clock'), ('statement_timestamp', 'stmt')):
        db.execute(f"create function t.{f}() returns timestamptz language sql volatile as $$ select current_setting('t.{v}')::timestamptz $$")
    def fn(name, args, returns, body): db.execute(f'create function t.{name}({args}) returns {returns} language sql as $fn${body}$fn$')
    for who, src, branch, commit in (('n', build, 'followed_branch', 'followed_commit'), ('o', 'main', 'default_branch', 'base_sha')):
        f = f'{src}-window_task_readiness.go'
        push = texts(f, 'advanceWindowTaskBase')[0]; fn(who + '_push', 'text,text,text,text,timestamptz,boolean', 'void', push)
        tip = texts(f, 'recordBaseTip' if who == 'n' else 'RecordTaskBaseTip'); assert len(tip) == 2
        fn(who + '_tip', 'text,text,text,timestamptz' + (',text,interval,boolean' if who == 'n' else ''), 'boolean', ';'.join(tip))
        fn(who + '_wpush', 'text,text,text,text', 'void', window_push(f'{src}-window_facts.go', commit))
        w = open(f'{src}-window_reconcile.go').read(); w = re.search(commit + r' = case when not \$10.*?end,', w, re.S).group(0).rstrip(',')
        fn(who + '_wpass', 'text,text,text,timestamptz,text,boolean,timestamptz', 'void', f"""insert into merge_window_repositories (repo, {branch}, {commit}, required_checks, read_at) values ($1, $2, $3, '{{}}', $4)
            on conflict (repo) do update set {branch} = excluded.{branch}, {w.replace('$10', '$6').replace('$11', '$7')}, read_at = excluded.read_at""")
    fn('dflt', 'text,text,timestamptz', 'void', """insert into repository_default_branches (repo, default_branch, read_at) values (lower($1), $2, $3)
        on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at where repository_default_branches.read_at < excluded.read_at""")
    db.execute("""create table t.todo (id int primary key, op text, branch text, a text, b text, compared text, lagging boolean, moved timestamptz, at timestamptz, stmt timestamptz, clock timestamptz);
      create function t.run() returns void language plpgsql as $$ declare r record; n text; begin
        for r in select * from t.todo order by id loop
          n := 'r/' || r.id; perform set_config('t.stmt', r.stmt::text, true), set_config('t.clock', r.clock::text, true);
          if r.op = 'ND' then perform t.n_wpush(n, 'refs/heads/' || r.branch, r.b, r.a); perform t.n_push(n, r.branch, r.a, r.b, r.at, r.lagging);
          elsif r.op = 'OD' then perform t.o_wpush(n, 'refs/heads/' || r.branch, r.b, r.a); perform t.o_push(n, r.branch, r.a, r.b, r.at, r.lagging);
          elsif r.op = 'NT' then perform t.n_tip(n, r.branch, r.b, r.at, '', '1 minute', false);
          elsif r.op = 'OT' then perform t.o_tip(n, r.branch, r.b, r.at);
          elsif r.op = 'NPt' then if not r.lagging then perform t.n_tip(n, r.branch, r.b, r.at, nullif(r.compared, 'back'), '1 minute', r.compared = 'back'); end if;
          elsif r.op = 'NPw' then perform t.dflt(n, r.branch, r.at); perform t.n_wpass(n, r.branch, r.b, r.at, r.a, r.lagging, r.moved);
          elsif r.op = 'OP' then perform t.dflt(n, r.branch, r.at); perform t.o_wpass(n, r.branch, r.b, r.at, r.a, r.lagging, r.moved);
          elsif r.op = 'NB' then perform t.dflt(n, r.branch, r.at);
          else raise exception 'no such write: %', r.op; end if;
        end loop; end $$""")
TIPS, WIN, DEF, WATCH = ('workflow_task_readiness_base_tips', 'merge_window_repositories', 'repository_default_branches', 'workflow_task_readiness_repositories')
OUTSIDE = [False]
def transitions(db, rows):
    """rows: [(tips, window, default, op)]; op = (name, branch, a, b, compared, lagging, moved, at, stmt, clock). Answers the rows after each write."""
    with db.transaction():
        for t in (TIPS, WIN, DEF): db.execute(f'alter table {t} disable trigger user')
        db.execute(f'truncate {WATCH}, {TIPS}, {WIN}, {DEF}, t.todo')
        c = db.cursor()
        with c.copy(f'copy {TIPS} (repo, base_ref, sha, observed_at, pushed_sha, pushed_at) from stdin') as out:
            for i, r in enumerate(rows):
                for b, x in zip(('main', 'trunk'), r[0]):
                    if x: out.write_row((f'r/{i}', b, x[0], real(x[1]), x[2], real(x[3])))
        with c.copy(f"copy {WIN} (repo, default_branch, base_sha, followed_branch, followed_commit, required_checks, base_moved_at, read_at) from stdin") as out:
            for i, r in enumerate(rows if not OUTSIDE[0] else []): w = r[1]; out.write_row((f'r/{i}', w[0], w[1], w[0], w[1], '{}', real(w[2]), real(w[3])))
        with c.copy(f'copy {DEF} (repo, default_branch, read_at) from stdin') as out:
            for i, r in enumerate(rows): out.write_row((f'r/{i}', r[2][0], real(r[2][1])))
        with c.copy(f'copy {WATCH} (repo) from stdin') as out:
            for i in range(len(rows) if not OUTSIDE[0] else 0): out.write_row((f'r/{i}',))
        with c.copy('copy t.todo from stdin') as out:
            for i, r in enumerate(rows): o = r[3]; out.write_row((i, *o[:6], *map(real, o[6:])))
        for t in (TIPS, WIN, DEF): db.execute(f'alter table {t} enable trigger user')
    with db.transaction(): db.execute('select t.run()')
    tips = [[None, None] for _ in rows]; win = [None]*len(rows) if not OUTSIDE[0] else [r[1] for r in rows]; de = [None]*len(rows)
    for repo, b, sha, obs, ps, pa in db.execute(f'select repo, base_ref, sha, observed_at, pushed_sha, pushed_at from {TIPS}'): tips[int(repo[2:])][b != 'main'] = (sha, back(obs), ps, back(pa))
    for repo, db_, bs, fb, fc, mv, rd in db.execute(f'select repo, default_branch, base_sha, followed_branch, followed_commit, base_moved_at, read_at from {WIN}'):
        assert (db_, bs) == (fb, fc); win[int(repo[2:])] = (fb, fc, back(mv), back(rd))
    for repo, b, rd in db.execute(f'select repo, default_branch, read_at from {DEF}'): de[int(repo[2:])] = (b, back(rd))
    return [(tuple(t), w, d) for t, w, d in zip(tips, win, de)]
def connect(dsn):
    return psycopg.connect(dsn, autocommit=True)

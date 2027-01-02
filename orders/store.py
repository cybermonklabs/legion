# The statements of one build, cut out of its Go source, as functions on a real schema whose clock the search sets.
import os, re, psycopg, datetime as dt
T0 = dt.datetime(2027, 1, 1, tzinfo=dt.timezone.utc)
def real(t): return t and T0 + dt.timedelta(seconds=t[0], milliseconds=t[1])
def back(x):
    if x is None: return None
    ms = round((x - T0).total_seconds()*1000); return (ms//1000, ms % 1000)
def texts(path, func):
    s = open(path).read(); i = s.index('func ' + func + '('); body = s[i:s.index('\n}\n', i)]
    for name, text in re.findall(r'const (\w+) = `([^`]*)`', s): body = body.replace(f'`+{name}+`', text)
    return [x for x in re.findall(r'`([^`]*)`', body) if re.search(r'\b(insert|update|select)\b', x)]
def window_push(path, commit):
    return [x for x in texts(path, 'recordWindowPush') if f'set {commit} = $3' in x][0]
ZERO = '0'*40
def early(path):
    """The push that the window recorded already: its question, and the commit that it passes on for a deleted branch."""
    if not os.path.exists(path): path = 'prev-window_github_readiness_events.go'
    s = open(path).read(); q = [x for x in texts(path, 'invalidateWindowReadiness') if x.startswith('select exists(select from merge_window_repositories')][0]
    block = s[s.index('if recorded {'):]; passes = re.search(r'advanceWindowTaskBase\(ctx, tx, source\.repo, branch, p\["before"\], ([^,]*),', block).group(1)
    return q, 'raw' if passes == 'p["after"]' else 'r.b'
def setup(db, build):
    db.execute('drop schema if exists t cascade; create schema t; set search_path = t, pg_catalog, public')
    for f, v in (('clock_timestamp', 'clock'), ('statement_timestamp', 'stmt')):
        db.execute(f"create function t.{f}() returns timestamptz language sql volatile as $$ select current_setting('t.{v}')::timestamptz $$")
    for name, in db.execute("select oid::regprocedure::text from pg_proc where pronamespace = 'public'::regnamespace and proname = 'repository_base_from_window'").fetchall():
        db.execute(f'alter function {name} set search_path to t, pg_catalog, public, pg_temp')
    passes, skips = {}, {}; db.execute('create unlogged table t.owed (id int, base text)')
    def fn(name, args, returns, body): db.execute(f'create function t.{name}({args}) returns {returns} language sql as $fn${body}$fn$')
    for who, src, branch, commit in (('n', build, 'followed_branch', 'followed_commit'), ('o', 'main', 'default_branch', 'base_sha')):
        f = f'{src}-window_task_readiness.go'
        push = texts(f, 'advanceWindowTaskBase')[0]; fn(who + '_push', 'text,text,text,text,timestamptz,boolean', 'void', push)
        tip = texts(f, 'recordBaseTip' if who == 'n' else 'RecordTaskBaseTip'); assert len(tip) == 2
        fn(who + '_tip', 'text,text,text,timestamptz' + ((',text,interval,boolean' if '$7' in tip[1] else ',text,interval') if who == 'n' else ''), 'boolean', ';'.join(tip))
        fn(who + '_wpush', 'text,text,text,text', 'void', window_push(f'{src}-window_facts.go', commit))
        question, passes[who] = early(f'{src}-window_github_readiness_events.go'); fn(who + '_recorded', 'text,text,text', 'boolean', question)
        facts = open(f'{src}-window_facts.go').read(); facts = facts[facts.index('func recordWindowPush('):]; skips[who] = 'if raw = r.b then ' if 'commitid.Zero(after)' in facts[:facts.index('\n}\n')] else 'if true then '
        w = open(f'{src}-window_reconcile.go').read(); w = re.search(commit + r' = case when not \$10.*?end,', w, re.S).group(0).rstrip(',')
        fn(who + '_wpass', 'text,text,text,timestamptz,text,boolean,timestamptz', 'void', f"""insert into merge_window_repositories (repo, {branch}, {commit}, required_checks, read_at) values ($1, $2, $3, '{{}}', $4)
            on conflict (repo) do update set {branch} = excluded.{branch}, {w.replace('$10', '$6').replace('$11', '$7')}, read_at = excluded.read_at""")
    fn('dflt', 'text,text,timestamptz', 'void', """insert into repository_default_branches (repo, default_branch, read_at) values (lower($1), $2, $3)
        on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at where repository_default_branches.read_at < excluded.read_at""")
    went = ', false' if '$7' in texts(f'{build}-window_task_readiness.go', 'recordBaseTip')[1] else ''; back_ = ", r.compared = 'back'" if went else ''
    db.execute("""create table t.todo (id int primary key, op text, branch text, a text, b text, compared text, lagging boolean, moved timestamptz, at timestamptz, stmt timestamptz, clock timestamptz);
      create function t.run() returns void language plpgsql as $$ declare r record; n text; raw text; begin
        for r in select * from t.todo order by id loop
          n := 'r/' || r.id; perform set_config('t.stmt', r.stmt::text, true), set_config('t.clock', r.clock::text, true);
          raw := case when r.b = '' then '""" + ZERO + """' else r.b end;
""" + ''.join(f"""          {'if' if w == 'n' else 'elsif'} r.op = '{w.upper()}D' then {skips[w]} perform t.{w}_wpush(n, 'refs/heads/' || r.branch, raw, r.a); end if;
            if t.{w}_recorded(n, r.branch, raw) then perform t.{w}_push(n, r.branch, r.a, {passes[w]}, r.at, r.lagging);
            else perform t.{w}_push(n, r.branch, r.a, r.b, r.at, r.lagging); insert into t.owed values (r.id, r.branch); end if;
""" for w in 'no') + """          elsif r.op = 'NT' then perform t.n_tip(n, r.branch, r.b, r.at, '', '1 minute'""" + went + """);
          elsif r.op = 'OT' then perform t.o_tip(n, r.branch, r.b, r.at);
          elsif r.op = 'NPt' then if not r.lagging then perform t.n_tip(n, r.branch, r.b, r.at, coalesce(nullif(r.compared, 'back'), ''), '1 minute'""" + back_ + """); end if;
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
        db.execute(f'truncate {WATCH}, {TIPS}, {WIN}, {DEF}, t.todo, t.owed')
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
    owed = [set() for _ in rows]
    for i, b in db.execute('select id, base from t.owed'): owed[i].add(b)
    return [(tuple(t), w, d, tuple(sorted(o))) for t, w, d, o in zip(tips, win, de, owed)]
def connect(dsn):
    return psycopg.connect(dsn, autocommit=True)

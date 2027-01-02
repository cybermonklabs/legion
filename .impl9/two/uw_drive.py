"""c-values-kept for the writes that unused-writes stops.
usage: python3 -I uw_drive.py <older binary> <head binary> <work dir> <label>
The admin DSN is in ADMIN_DSN. The servers connect as a login that is no superuser and owns the database."""
import collections, concurrent.futures as cf, json, os, re, signal, socket, subprocess, sys, threading, time, urllib.error, urllib.parse, urllib.request, uuid

older, new, work, tag = sys.argv[1:5]
os.makedirs(work + "/web/assets")
open(work + "/web/assets/index-proof.js", "w").write("export {};\n")
open(work + "/web/index.html", "w").write('<!doctype html><html><head><script type="module" crossorigin src="/assets/index-proof.js"></script></head><body></body></html>')
admin = os.environ["ADMIN_DSN"]
run = uuid.uuid4().hex[:8]
name, login = "uw_" + run, "uw_login_" + run
parts = urllib.parse.urlsplit(admin)
where = parts.netloc.rsplit("@", 1)[-1]
at = lambda who, db: urllib.parse.urlunsplit(parts._replace(netloc=(f"{who}:pw@{where}" if who else parts.netloc), path="/" + db))
root, dsn = at(None, name), at(login, name)
fails = []

def check(ok, what, got=""):
    print(("PASS " if ok else "FAIL ") + what + (f"  [{got}]" if got != "" else ""), flush=True)
    if not ok: fails.append(what)
def head(text): print("== " + text, flush=True)
def sql(q, db=None):
    r = subprocess.run(["psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-At", db or root, "-c", q], capture_output=True, text=True)
    if r.returncode: raise RuntimeError(r.stderr)
    return r.stdout.strip()
def until(what, limit=30):
    end = time.time() + limit
    while time.time() < end:
        if what(): return True
        time.sleep(0.1)
    return False

def port():
    s = socket.socket(); s.bind(("127.0.0.1", 0)); p = s.getsockname()[1]; s.close(); return p
servers = []
class Server:
    def __init__(self, label, binary, url=None):
        self.label, self.port, self.log = label, port(), f"{work}/{label}.log"
        home = f"{work}/home-{label}"; os.makedirs(home, exist_ok=True)
        env = {"HOME": home, "PATH": os.environ["PATH"], "TMPDIR": os.environ.get("TMPDIR", "/tmp"), "DATABASE_URL": url or dsn, "DISPATCH_AGENT_TOKEN": "proof-agent-token-not-a-secret",
            "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": str(self.port),
            "DISPATCH_WEB_DIST": work + "/web", "DISPATCH_NATS_DISABLED": "1", "DISPATCH_SIGNING_KEY": "proof-signing-key-not-a-secret-0123456789abcdef"}
        self.p = subprocess.Popen([binary], env=env, cwd=home, stdout=open(self.log, "ab"), stderr=subprocess.STDOUT); servers.append(self)
    def text(self): return open(self.log, errors="replace").read()
    def ready(self, limit=900):
        end = time.time() + limit
        while time.time() < end:
            if self.p.poll() is not None: raise RuntimeError(f"{self.label} exited {self.p.returncode}: " + self.text()[-3000:])
            try:
                with urllib.request.urlopen(f"http://127.0.0.1:{self.port}/readyz", timeout=5) as r:
                    if r.status == 200: return self
            except Exception: pass
            time.sleep(0.2)
        raise RuntimeError(f"{self.label} not ready: " + self.text()[-3000:])
    def call(self, method, path, body=None, headers=None):
        r = urllib.request.Request(f"http://127.0.0.1:{self.port}{path}", method=method, data=None if body is None else json.dumps(body).encode(),
            headers={k: v for k, v in {"X-Dispatch-User": "alice", "Content-Type": "application/json", **(headers or {})}.items() if v})
        try:
            with urllib.request.urlopen(r, timeout=60) as a: return a.status, json.loads(a.read() or b"null")
        except urllib.error.HTTPError as e:
            raw = e.read()
            try: return e.code, json.loads(raw)
            except ValueError: return e.code, raw.decode(errors="replace")
        except Exception as e: return 0, repr(e)
    def mark(self, key, seq, wid, status="todo"):
        return self.call("POST", f"/api/v2/issues/{key}/status-writes", {"status": status, "expected_sequence": seq, "write_id": wid, "actor": {"kind": "session", "id": "legion-daemon:PROOF"}},
            {"X-Dispatch-User": "", "Authorization": "Bearer proof-agent-token-not-a-secret", "Idempotency-Key": f"legion:status-write:{wid}:{seq}:{uuid.uuid4()}"})
    def act(self, key, session):
        return self.call("PATCH", f"/api/v1/issues/{key}", {"status": "todo", "actor": {"kind": "session", "id": session}}, {"X-Dispatch-User": "", "Authorization": "Bearer proof-agent-token-not-a-secret"})
    def known(self, who, sessions):
        s, a = self.call("GET", "/api/v2/known-sessions?" + urllib.parse.urlencode([("id", x) for x in sessions]), headers={"X-Dispatch-User": who})
        if s != 200: return f"{s} {a}"
        return sorted(row.get("session_id") or row.get("id") for row in a["items"])
    def events(self, key): return self.call("GET", f"/api/v1/issues/{key}/events")
    def stop(self, limit=90):
        if self.p.poll() is None: self.p.send_signal(signal.SIGTERM)
        try: self.p.wait(limit)
        except subprocess.TimeoutExpired: print("slow stop of", self.label); self.p.kill(); self.p.wait()

def code(a): return a[1].get("code", "") if isinstance(a[1], dict) else str(a[1])[:80]
def told(a): return (a[0], code(a))
def together(*calls):
    bar = threading.Barrier(len(calls))
    def go(c): bar.wait(); return c()
    with cf.ThreadPoolExecutor(len(calls)) as ex: return [f.result() for f in [ex.submit(go, c) for c in calls]]

taken, TAKEN = {}, (409, "WRITE_ID_TAKEN")
def issue(by, title, project="PROOF", who="alice"):
    s, i = by.call("POST", "/api/v1/issues", {"project": project, "title": title, "force": True}, {"X-Dispatch-User": who}); assert s == 201, (by.label, s, i)
    return i["key"], int(sql(f"select last_seq from issues where key = '{i['key']}'"))
def write(by):
    w = str(uuid.uuid4()); k, s = issue(by, f"{by.label} {w}"); r = by.mark(k, s, w)
    if r[0] == 200: taken[w] = (k, by.label)
    return r
KEY_FILL = """select count(*) from public.server_processes p
    where not exists (select from public.server_process_session_recording r where r.instance = p.instance and r.session_recording = 1)"""
UPKEEP = "select count(*) from server_processes p where not exists (select from server_process_search_upkeep s where s.instance = p.instance)"
def facts(): return sql("select (select count(*) from server_processes) || ' processes, ' || (select count(*) from server_process_session_recording) || ' record sessions, ' || (select count(*) from server_process_search_upkeep) || ' do upkeep'")
def asked(): return sql(KEY_FILL), sql(UPKEEP)

try:
    sql(f"create role {login} login password 'pw' nosuperuser nocreatedb nocreaterole", admin)
    for r, how in (("dispatch_reader", "nologin"), ("dispatch_app", "nologin nobypassrls noinherit"), ("dispatch_row_limited", "nologin"), ("dispatch_open", "nologin nobypassrls noinherit")):
        if sql(f"select count(*) from pg_roles where rolname = '{r}'", admin) == "0": sql(f"create role {r} {how}", admin)
    if sql("select rolsuper from pg_roles where rolname = current_user", admin) != "t": sql(f"grant {login} to current_user with set true, inherit true", admin)
    for r in ("dispatch_app", "dispatch_open"): sql(f"grant {r} to {login} with set true, inherit false", admin)
    for d in (name, name + "_first"):
        sql(f"create database {d} owner {login}", admin)
        for e in ("vector", "pg_textsearch"):
            try: sql(f"create extension if not exists {e}", at(None, d))
            except RuntimeError as x: print("extension", e, x)

    head(f"{tag}: the older build alone")
    o = Server("older", older).ready()
    print("schema", sql("select max(version) from schema_migrations"), "login superuser:", sql(f"select rolsuper from pg_roles where rolname='{login}'"), flush=True)
    s, p = o.call("POST", "/api/v1/projects", {"key": "PROOF", "name": "Proof"}); assert s == 201, p
    s, p = o.call("POST", "/api/v1/projects", {"key": "HIDE", "name": "Hide"}, {"X-Dispatch-User": "bob"}); assert s == 201, p
    sql("update projects set visibility = 'private', owner = 'bob' where key = 'HIDE'")
    first = [write(o) for _ in range(3)]; check(all(r[0] == 200 for r in first), "the older build takes marked writes alone", [told(r) for r in first])
    seen_by = {}
    def hide(on): sql("update projects set visibility = " + ("'private', owner = 'bob'" if on else "'public'") + " where key = 'HIDE'")
    def sessions(by, n):
        hide(False)
        for i in range(n):
            a, b = f"open-{by.label}-{i}", f"hidden-{by.label}-{i}"
            k, _ = issue(by, "a session acts here"); r = by.act(k, a); assert r[0] == 200, (by.label, r)
            k, _ = issue(by, "a session acts in private", "HIDE", "bob"); r = by.act(k, b)
            assert r[0] == 200, ("the act in the project that turns private", by.label, r)
            seen_by[a], seen_by[b] = True, False
        hide(True)
    sessions(o, 3); none = ["no-trace-1", "no-trace-2"]
    print("alice sees", o.known("alice", list(seen_by) + none), "bob sees", o.known("bob", list(seen_by) + none))

    steps = "'artifact_versions', 'artifacts', 'asks', 'answer_agreements', 'decision_keeps'"
    t0 = time.time(); ended = until(lambda: sql(f"select count(*) from key_fills where done_at is not null and table_name in ({steps})") == "5", 420)
    check(ended, "the older build ends the key fill that main's migration 20270101135900 waits for", f"{time.time() - t0:.0f} s")

    head("the new build migrates and starts while the older one takes writes")
    halt, seen = threading.Event(), []
    before = sql("select max(version) from schema_migrations")
    def load():
        while not halt.is_set():
            t = time.time()
            try: r = write(o)
            except AssertionError as e: r = e.args[0][1:]
            seen.append((r[0], time.time() - t))
    ts = [threading.Thread(target=load) for _ in range(3)]; [t.start() for t in ts]
    n1 = Server("new1", new).ready(); n2 = Server("new2", new).ready(); time.sleep(3); halt.set(); [t.join() for t in ts]
    fresh = sql(f"select string_agg(version::text, ' ' order by version) from schema_migrations where version > {before}")
    print("migrations that this start ran:", fresh or "none", "- slowest write meanwhile:", round(max(r[1] for r in seen), 2), "s")
    check(all(r[0] == 200 for r in seen), f"{len(seen)} writes of the older build during the start are answered 200", collections.Counter(r[0] for r in seen))

    head("what the older build asks of each process")
    got = facts(); check(got == "3 processes, 3 record sessions, 3 do upkeep", "the database keeps both rows of each process", got)
    check(asked() == ("0", "0"), "the older build's two questions find no process of an earlier kind", asked())
    time.sleep(20)
    check(sql("select older_seen_at is null from search_upkeep_state") == "t", "the older build's upkeep saw no process of an earlier kind")
    check("does not record a session's use" not in o.text(), "the older build's key fill saw none either")
    n2.stop(); got = facts(); check(got == "2 processes, 2 record sessions, 2 do upkeep", "the rows of a process that stops go with it", got)
    n2 = Server("new3", new).ready()

    head("the UUID of a marked status write, each build against the other")
    got = [told(write(b)) for b in (n1, n2, o)]; check(set(got) == {(200, "")}, "each build takes a new UUID", got)
    for _ in range(4): write(n1); write(n2)
    check(sql("select indisvalid and indisunique from pg_index where indexrelid = 'public.events_write_id'::regclass") == "t", "the unique index is valid")
    for by, whose in ((n1, "older"), (o, "new1"), (o, "new3")):
        out = collections.Counter()
        for n, (w, (k, label)) in enumerate([x for x in taken.items() if x[1][1] == whose][:40]):
            k2, s2 = issue(by, "again " + w); r = by.mark(k2, s2, w.upper() if n % 2 else w); out[told(r)] += 1
            if sql(f"select last_seq from issues where key = '{k2}'") != str(s2): out["moved the issue"] += 1
            st, ev = by.events(k); out["reads its event" if st == 200 and w in json.dumps(ev) else f"does not show its event {st}"] += 1
        check(set(out) == {TAKEN, "reads its event"}, f"{by.label} refuses each UUID that {whose} wrote, moves no issue and reads the event", dict(out))
    tally, slow = collections.Counter(), 0
    for _ in range(60):
        w = str(uuid.uuid4()); who = (o, n1, o, n2); ks = [issue(o, f"race {i} {w}") for i in range(4)]; t = time.time()
        rs = together(*[(lambda b=b, k=k, s=s, i=i: b.mark(k, s, w.upper() if i % 2 else w)) for i, (b, (k, s)) in enumerate(zip(who, ks))]); slow = max(slow, time.time() - t)
        tally[tuple(sorted(collections.Counter(told(r) for r in rs).items()))] += 1
        for r, (k, s), b in zip(rs, ks, who):
            if r[0] == 200: taken[w] = (k, b.label)
    check(set(tally) == {tuple(sorted({(200, ""): 1, TAKEN: 3}.items()))}, "60 races of four writes of one UUID, two in each build: one is taken, three refused", dict(tally))
    check(slow < 3, "no race waits 3 seconds", f"{slow:.2f} s")
    wrote = lambda who: [w for w, (_, l) in taken.items() if l in who]
    rows = lambda ws: int(sql("select count(*) from event_write_ids where write_id in (" + ",".join(f"'{w}'" for w in ws) + ")"))
    check(rows(wrote(("new1", "new2", "new3"))) == 0, "the new build writes no row of event_write_ids", len(wrote(("new1", "new2", "new3"))))
    check(rows(wrote(("older",))) == len(wrote(("older",))), "the older build still writes one for each of its own", len(wrote(("older",))))

    head("who sees an agent session")
    sessions(n1, 3); sessions(o, 1); everyone = list(seen_by) + none; want = sorted(s for s, v in seen_by.items() if v)
    for b in (o, n1, n2):
        got = b.known("alice", everyone); check(got == want, f"{b.label}: a full member sees the sessions of the open project alone, also those that the other build recorded", len(got) if got == want else got)
        got = b.known("bob", everyone); check(got == sorted(seen_by), f"{b.label}: the private project's owner sees each session with a record, and none without", len(got) if got == sorted(seen_by) else got)
    check(sql("select count(*) from session_projects_filled") == "1", "the mark of the ended fill stays for the older build")

    head("a read-only token")
    def token(by, name_, scopes):
        st, r = by.call("POST", "/api/v1/me/agent-tokens", {"name": name_, "scopes": scopes}); assert st == 201, (by.label, st, r); return r["token"]
    for maker, user in ((o, n1), (n1, o)):
        ro = token(maker, "ro " + uuid.uuid4().hex[:6], ["read"]); k, s = issue(user, "token"); w = str(uuid.uuid4())
        m = user.call("POST", f"/api/v2/issues/{k}/status-writes", {"status": "todo", "expected_sequence": s, "write_id": w, "actor": {"kind": "session", "id": "legion-daemon:PROOF"}}, {"X-Dispatch-User": "", "Authorization": "Bearer " + ro, "Idempotency-Key": f"legion:status-write:{w}:{s}:x"})
        check(told(m) == (403, "READ_ONLY_TOKEN") and sql(f"select last_seq from issues where key = '{k}'") == str(s), f"{user.label} refuses a write with a read-only token that {maker.label} made, and stores nothing", told(m))

    head("the tables that nobody writes any more")
    got = sql("select (select count(*) from comment_fallback_copies) || ' ' || (select count(*) from outbox_role_undelivered_notes)"); check(got == "0 0", "neither build wrote a copy of a comment or a note to a role", got)
    print("finished jobs:", sql("select (select done from anchor_artifact_spelling_fill) || ' ' || (select done from workflow_step_fill)"))

    head("the older build alone again")
    for x in (o, n1, n2): x.stop()
    check(facts() == "0 processes, 0 record sessions, 0 do upkeep", "no row of a process is left", facts())
    b = Server("older-again", older).ready(); out = collections.Counter(); k2, s2 = issue(b, "every UUID")
    for w in taken: out[told(b.mark(k2, s2, w))] += 1
    check(set(out) == {TAKEN}, f"it finds every one of the {len(taken)} UUIDs", dict(out))
    wrong = [k for w, (k, _) in taken.items() if w not in json.dumps(b.events(k)[1]).lower()]; check(not wrong, "it reads every write's event", wrong[:3])
    check(b.known("alice", everyone) == want, "a full member sees the same sessions as before"); check(write(b)[0] == 200, "it takes a new write")
    check(facts() == "1 processes, 1 record sessions, 1 do upkeep", "its own rows stand once", facts())

    head("a database that the new build made, then the older build")
    f1 = Server("new-first", new, at(login, name + "_first")).ready(); f1.stop(); f2 = Server("older-after", older, at(login, name + "_first")).ready(); check(True, "the older build is ready on it"); f2.stop()

    head("negative controls")
    sql("drop index events_write_id"); t = Server("new-no-index", new).ready()
    valid = lambda: sql("select count(*) from pg_index where indexrelid = to_regclass('public.events_write_id') and indisvalid") == "1"
    check(until(valid, 90), "a server that starts without the index builds it again"); sql("drop index events_write_id"); w = str(uuid.uuid4()); k, s = issue(t, "no index"); r1 = t.mark(k, s, w); k2, s2 = issue(b, "misses it"); r2 = b.mark(k2, s2, w)
    check(r1[0] == 200 and r2[0] == 200 and sql(f"select count(*) from events where payload->>'write_id' = '{w}'") == "2", "without the index, the older build misses the write and stores its UUID a second time", (told(r1), told(r2), "the index stands" if valid() else "no index"))
    t.stop(); sql("drop trigger server_process_last_facts_kept on server_processes"); t = Server("new-no-trigger", new).ready()
    check(asked() == ("1", "1"), "without the trigger, the older build takes the new process for one of an earlier kind", asked())
    print("the older build's own word of it within 60 s:", until(lambda: sql("select older_seen_at is not null from search_upkeep_state") == "t", 60), [l[:220] for l in b.text().splitlines() if "does not record a session's use" in l or "earlier" in l.lower()][:3])

    head("the logs")
    MAINS = ("ci_merged_head_runs", "graph_copies_run", "task_run_starts_fill_unreadable", "merge_window_code_owners", "merge_window_file_bootstrap_budget", "merge_window_file_failures", "approval_history", "approval_check_", "dispatch_started_at", "dispatch_refusal", "dispatch_intent", "tree_heads_recorded_at", "mergeable_unknown_", "mergeability_owed_at", "attribution_refused_at", "attribution_absent_at")
    for x in {s.log: s for s in servers}.values():
        odd = collections.Counter()
        for l in x.text().splitlines():
            if re.search(r"does not exist|permission denied|row-level security|deadlock|panic|(?<!\d)(42P01|42703|42883|42501|40P01)(?!\d)", l): odd[next((f"KNOWN: main drops it itself, {m}" for m in MAINS if m in l), "BAD " + l.strip()[:300])] += 1
            elif re.search(r'level=ERROR|"(severity|level)":"ERROR"', l): odd[(re.search(r'msg="[^"]*"|"(?:msg|message)":"[^"]*"', l) or [l[:160]])[0]] += 1
        bad = [k for k in odd if k.startswith("BAD")]; check(not bad, f"{x.label}.log names no missing object, refused right or deadlock", bad[:2] or "")
        if odd: print("  errors:", dict(odd))
finally:
    for s_ in servers:
        if s_.p.poll() is None: s_.stop(30)
    try:
        for d in (name, name + "_first"): sql(f"drop database if exists {d} with (force)", admin)
        sql(f"drop owned by {login}", admin); sql(f"drop role {login}", admin)
    except Exception as e: print("drop:", e)
print(f"RESULT {tag}", "fail: " + "; ".join(fails) if fails else "pass", flush=True)
sys.exit(1 if fails else 0)

#!/usr/bin/env python3
"""INFRA-10513, checks c-follow and c-values-kept for release 1.

Each server has a database and a NATS server of its own. Every step goes through the API. SQL only holds a lock, copies a
database and reads back what was stored.
Run: python3 -I follow-check.py --check follow|values --before <dispatch> --head <dispatch> --natsd <natsd> --pg postgres://... --work <dir> [--compare compare-follows.sql]
"""
import argparse, json, os, re, socket, subprocess, sys, tempfile, threading, time, urllib.error, urllib.request

parser = argparse.ArgumentParser()
for name in ("before", "head", "natsd", "pg", "work"):
    parser.add_argument("--" + name, required=True)
parser.add_argument("--check", choices=("follow", "values"), default="follow")
parser.add_argument("--compare")
args = parser.parse_args()
TOKEN = "follow-check-token"
faults = []
started = []


def say(text):
    print(text, flush=True)


def fault(text):
    faults.append(text)
    say("  DIFFERS: " + text)


def port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def sql(db, text):
    out = subprocess.run(["psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", database_url(db), "-c", text], capture_output=True, text=True)
    if out.returncode:
        raise SystemExit(f"{text}\n{out.stderr}")
    return out.stdout.strip()


def database_url(db):
    head, _, tail = args.pg.partition("://")
    host, _, rest = tail.partition("/")
    query = rest.partition("?")[2]
    return f"{head}://{host}/{db}" + ("?" + query if query else "")


class Bus:
    """A NATS server, and every message that it carries to an agent's own topic."""

    def __init__(self, name):
        self.port = port()
        store = os.path.join(args.work, name + "-nats")
        self.process = subprocess.Popen([args.natsd, "-a", "127.0.0.1", "-p", str(self.port), "-store_dir", store, "-envoy-stream"],
                                        stdout=open(store + ".log", "w"), stderr=subprocess.STDOUT)
        started.append(self.process)
        for _ in range(300):
            try:
                self.socket = socket.create_connection(("127.0.0.1", self.port))
                break
            except OSError:
                time.sleep(0.1)
        self.socket.sendall(b'CONNECT {"verbose":false,"headers":false}\r\nSUB notifications.> 1\r\nPING\r\n')
        self.messages = []
        threading.Thread(target=self.read, daemon=True).start()

    def read(self):
        stream = self.socket.makefile("rb")
        for line in stream:
            if line.startswith(b"PING"):
                self.socket.sendall(b"PONG\r\n")
            elif line.startswith(b"MSG "):
                parts = line.split()
                body = stream.read(int(parts[-1]))
                stream.read(2)
                self.messages.append((parts[1].decode(), body.decode("utf-8", "replace")))

    def reached(self, text):
        return sorted({subject.rsplit("notifications.agent.", 1)[1] for subject, body in self.messages
                       if "notifications.agent." in subject and text in body})


class Server:
    def __init__(self, name, binary, db):
        self.name, self.db, self.port = name, db, port()
        self.bus = Bus(name)
        home = os.path.join(args.work, name)
        os.makedirs(os.path.join(home, "assets"), exist_ok=True)
        open(os.path.join(home, "assets", "entry-1.js"), "w").write("// page\n")
        open(os.path.join(home, "index.html"), "w").write('<!doctype html><script type="module" src="/assets/entry-1.js"></script>\n')
        self.env = {"HOME": home, "PATH": os.environ["PATH"], "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home, "DATABASE_URL": database_url(db),
                    "DISPATCH_AGENT_TOKEN": TOKEN, "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
                    "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": str(self.port), "DISPATCH_WEB_DIST": home,
                    "NATS_URLS": f"nats://127.0.0.1:{self.port_of_bus()}", "GOMAXPROCS": "4"}
        self.log = os.path.join(args.work, name + ".log")
        self.process = subprocess.Popen([binary], env=self.env, cwd=home, stdout=open(self.log, "w"), stderr=subprocess.STDOUT)
        started.append(self.process)
        for _ in range(3000):
            if self.process.poll() is not None:
                raise SystemExit(f"{name} exited {self.process.returncode}:\n" + "".join(open(self.log).readlines()[-15:]))
            try:
                with urllib.request.urlopen(f"http://127.0.0.1:{self.port}/readyz", timeout=5) as answer:
                    if answer.status == 200:
                        return
            except OSError:
                time.sleep(0.2)
        raise SystemExit(f"{name} did not get ready")

    def port_of_bus(self):
        return self.bus.port

    def call(self, method, path, body=None, *, person=None, run=None, want=(200, 201, 204)):
        headers = {"Content-Type": "application/json"}
        if person:
            headers["X-Dispatch-User"] = person
        else:
            headers["Authorization"] = "Bearer " + TOKEN
        if run:
            headers["Dispatch-Going-Run"] = run
        request = urllib.request.Request(f"http://127.0.0.1:{self.port}{path}", method=method, headers=headers,
                                         data=None if body is None else json.dumps(body).encode())
        try:
            with urllib.request.urlopen(request, timeout=60) as answer:
                status, text = answer.status, answer.read().decode()
        except urllib.error.HTTPError as refusal:
            status, text = refusal.code, refusal.read().decode()
        if want and status not in want:
            raise SystemExit(f"{self.name}: {method} {path}: {status} {text[:600]}")
        if want is None:
            return status, text
        return json.loads(text) if text.strip() else None

    def comment(self, where, text, *, session=None, person=None, reply_to=None):
        body = {"body": text}
        if reply_to:
            body["reply_to"] = reply_to
        if session:
            body["actor"] = actor(session)
        return self.call("POST", where + "/comments", body, person=person)

    def follow(self, method, comment, session, version="/api/v2", person=None, run=None, want=(200, 204)):
        body = None if person else {"actor": actor(session)}
        return self.call(method, f"{version}/comments/{comment}/followers/{session}", body, person=person, run=run, want=want)

    def followers(self, comment):
        return sorted((f["session_id"], f["how"]) for f in self.call("GET", f"/api/v2/comments/{comment}/followers")["followers"])

    def published(self):
        for _ in range(600):
            if sql(self.db, "select count(*) from events where notify and published_at is null") == "0":
                time.sleep(0.5)
                return
            time.sleep(0.2)
        raise SystemExit(f"{self.name}: events stay unpublished")


def actor(session):
    return {"kind": "session", "id": session}


SESSIONS = ("only-wrote", "only-followed", "wrote-then-left", "left-then-wrote", "left-then-followed", "left-wrote-left")


def drive(server, where, prefix, root, quiet=None, leaver=None):
    """Brings each session into its state in the thread of root. quiet does nothing, and leaver leaves."""
    name = lambda session: f"{prefix}-{session}"
    write = lambda session, text: server.comment(where, text, session=name(session), reply_to=root)
    write("only-wrote", "I wrote.")
    answer = server.follow("PUT", root, name("only-followed"))
    say(f"  {server.name}: PUT .../followers/{name('only-followed')} answers {answer}")
    if (answer["session_id"], answer["how"]) != (name("only-followed"), "explicit"):
        fault(f"{server.name}: the PUT answers {answer}")
    write("wrote-then-left", "I wrote, and I leave.")
    server.follow("DELETE", root, name("wrote-then-left"))
    server.follow("DELETE", root, name("left-then-wrote"))
    write("left-then-wrote", "I am back.")
    server.follow("DELETE", root, name("left-then-followed"))
    server.follow("PUT", root, name("left-then-followed"))
    server.follow("DELETE", root, name("left-wrote-left"))
    write("left-wrote-left", "One more word.")
    server.follow("DELETE", root, name("left-wrote-left"))
    if leaver:
        server.follow("DELETE", root, leaver)
    return [(server.name, prefix, root, where)]


def world(server):
    """Three threads: on an issue, on a document of two authors, and on an issue that nobody claims and whose spec has two authors."""
    server.call("POST", "/api/v1/projects", {"key": "FOL", "name": "Follows"}, person="alice")
    issue = server.call("POST", "/api/v1/issues", {"project": "FOL", "title": "A thread of an issue", "spec": "Words.\n", "force": True}, person="alice")
    spec = server.call("POST", "/api/v1/issues", {"project": "FOL", "title": "A spec of two authors", "spec": "Words.\n", "force": True,
                                                  "actor": actor("spec-quiet")})
    server.call("POST", f"/api/v1/artifacts/{spec['primary_artifact_id']}/edits",
                {"ops": [{"op": "insert", "after": "end", "markdown": "More words.\n"}], "actor": actor("spec-leaver")})
    document = server.call("POST", "/api/v1/projects/FOL/artifacts", {"name": "guide.md", "content": "Words.\n", "actor": actor("doc-quiet")})["artifact"]["id"]
    server.call("POST", f"/api/v1/artifacts/{document}/edits",
                {"ops": [{"op": "insert", "after": "end", "markdown": "More words.\n"}], "actor": actor("doc-leaver")})
    for _ in range(300):
        authors = sql(server.db, f"select count(distinct author->>'id') from artifact_versions v, jsonb_array_elements(v.authors) author where v.artifact_id in ('{document}', '{spec['primary_artifact_id']}')")
        if authors == "4":
            break
        time.sleep(0.2)
    else:
        raise SystemExit(f"{server.name}: the two documents have {authors} authors, want 4")
    threads = []
    for where, prefix, leaver in ((f"/api/v1/issues/{issue['key']}", "issue", None), (f"/api/v1/artifacts/{document}", "document", "doc-leaver"),
                                  (f"/api/v1/issues/{spec['key']}", "spec", "spec-leaver")):
        root = server.comment(where, f"The thread of the {prefix}.", person="alice")["id"]
        drive(server, where, prefix, root, leaver=leaver)
        threads.append((prefix, where, root))
    return threads


def reply(server, threads, text):
    answers = {}
    for prefix, where, root in threads:
        made = server.comment(where, text, person="bob", reply_to=root)
        server.published()
        told = sorted(item["id"] for item in (made.get("write_recipients") or {}).get("items", []) if item["kind"] == "session")
        links = []
        for address in ("dispatch://session/", "session:"):
            status, body = server.call("GET", f"/api/v1/references?to={address}{prefix}-only-followed", person="alice", want=None)
            links.append((status, sorted(edge["kind"] for edge in json.loads(body).get("edges", []))))
        status, body = server.call("GET", f"/api/v1/references?from=dispatch://{'FOL' if 'artifacts' in where else where.rsplit('/', 1)[1]}/comment/{root}", person="alice", want=None)
        links.append((status, sorted(edge["kind"] for edge in json.loads(body).get("edges", []))))
        answers[prefix] = {"followers": server.followers(root), "reply went to": server.bus.reached(made["id"]), "the answer names": told,
                           "references to the session that only followed, and from the comment": links}
    return answers


def compare(what, before, now):
    say(f"\n{what}")
    for prefix, was in before.items():
        for part, want in was.items():
            got = now[prefix][part]
            say(f"  {prefix}: {part}: {len(want)}: {want}")
            if got != want:
                fault(f"{prefix}: {part}: {got}")
            if not want:
                fault(f"{prefix}: {part}: nobody, so the comparison proves nothing")


def main():
    suffix = str(os.getpid())
    databases = [f"follow_before_{suffix}", f"follow_head_{suffix}", f"follow_copy_{suffix}"]
    for db in databases[:2]:
        sql("postgres", f"create database {db}")
    before, head = Server("before", args.before, databases[0]), Server("head", args.head, databases[1])
    say("(1) the same commands on both builds")
    threads_before, threads_head = world(before), world(head)
    was = reply(before, threads_before, "Who reads this?")
    compare("(1) the build before, and the head beside it", was, reply(head, threads_head, "Who reads this?"))

    before.process.terminate()
    before.process.wait()
    rows = sql(databases[0], "select count(*) from comment_thread_follows")
    sql("postgres", f"create database {databases[2]} template {databases[0]}")
    copy = Server("copy", args.head, databases[2])
    links = sql(databases[2], "select count(*) from graph_tuples where from_kind = 'comment' and kind = 'followed_by'")
    say(f"\nthe copy had {rows} rows of follows, and the head's migrations left {links} links")
    if rows != links:
        fault(f"{rows} rows and {links} links")
    compare("(2) the head on a migrated copy of the first database", was, reply(copy, threads_before, "And this?"))

    say("\n(3) the head alone")
    issue_where, root = threads_head[0][1], head.comment(threads_head[0][1], "A thread for the lock.", person="alice")["id"]
    key = issue_where.rsplit("/", 1)[1]
    late = "late-leaver"
    head.comment(issue_where, "I wrote.", session=late, reply_to=root)
    holder = subprocess.Popen(["psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", database_url(head.db)], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
    holder.stdin.write(f"begin;\nselect pg_advisory_xact_lock({0x4F574E52}, hashtext('issue:{key}'));\nselect 'held';\n")
    holder.stdin.flush()
    holder.stdout.readline()
    answer = {}
    leave = threading.Thread(target=lambda: answer.update(made=head.follow("DELETE", root, late, want=None)))
    leave.start()
    for _ in range(200):
        waiting = sql(head.db, "select left(regexp_replace(query, '\\s+', ' ', 'g'), 110) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'")
        if waiting:
            break
        time.sleep(0.1)
    say(f"  the leave waits in PostgreSQL: {waiting!r}, answered: {bool(answer)}")
    if not waiting or answer:
        fault("the leave did not wait for the lock of the issue")
    holder.stdin.write(f"insert into comments (issue_key, author, body, reply_to, created_at) values ('{key}', '{json.dumps(actor(late))}', 'While it waited.', '{root}', clock_timestamp());\ncommit;\n")
    holder.stdin.close()
    holder.wait()
    leave.join()
    say("  the comment's time, the leave's time and the link's: " + sql(head.db, f"select (select max(created_at) from comments where author->>'id' = '{late}'), (select since from comment_thread_follows where session_id = '{late}'), (select string_agg(at::text || ' ' || asserted, ', ' order by seq) from graph_tuples where kind = 'followed_by' and to_id = '{late}')"))
    say(f"  the leave answers {answer['made'][0]}; followers: {head.followers(root)}")
    if answer["made"][0] != 204 or any(session == late for session, _ in head.followers(root)):
        fault("the leave that waited does not stand")

    above = head.comment(issue_where, "Above.", person="alice")["id"]
    moved = head.comment(issue_where, "A comment to move.", person="alice")["id"]
    move = lambda under, revision=None: head.call("POST", f"/api/v2/issues/{key}/node-operations", {"ops": [dict(
        {"op": "move", "node": f"dispatch://{key}/comment/{moved}", "under": under}, **({"revision": revision} if revision else {}))]}, person="alice", want=None)
    status, text = move(f"dispatch://{key}/comment/{above}")
    revision = json.loads(text)["nodes"][0]["revision"]
    head.follow("PUT", moved, "follower-of-the-moved")
    status, text = move(f"dispatch://{key}", revision)
    say(f"  a move, a follow, and a move with the revision from before the follow: {status}")
    if status != 200:
        fault(f"the move with the earlier revision answers {status} {text}")

    run = head.call("POST", "/api/v2/going-requests", {"words": "Follow the thread for me.", "project": "FOL"}, person="alice", want=None)
    say(f"  a run of the command bar: {run[0]} {run[1][:160]}")
    run_id = json.loads(run[1]).get("id") if run[0] in (200, 201, 202) else None
    if run_id is None:
        run_id = sql(head.db, "insert into going_requests (author, project, words, state) values ('{\"kind\":\"user\",\"id\":\"alice\"}', 'FOL', 'Follow the thread for me.', 'running') returning id")
    head.follow("PUT", root, "followed-by-the-run", person="alice", run=run_id)
    changed = head.comment(issue_where, "Written for nobody's run.", person="alice")["id"]
    head.call("PATCH", f"/api/v1/comments/{changed}", {"body": "Edited for the run."}, person="alice", run=run_id)
    marks = sql(head.db, f"select from_kind || ' ' || from_id from graph_tuples where kind = 'changed_by_run' and to_id = '{run_id}' order by seq").splitlines()
    say(f"  the run's changes in the graph: {marks}")
    references = head.call("GET", f"/api/v1/references?to=dispatch://interaction/{run_id}", person="alice", want=None)
    say(f"  the references to the run: {references[0]}, name the edited comment: {changed in references[1]}, name the followed one: {root in references[1]}")
    if f"comment {root}" in marks or root in references[1]:
        fault("the run's changes name the comment whose thread it followed")
    if f"comment {changed}" not in marks:
        fault("the run's changes do not name the comment that it edited, so the line above proves nothing")

    for method, asserted in (("PUT", "t"), ("DELETE", "f")):
        head.follow(method, root, "named-by-a-person", person="alice")
        newest = sql(head.db, f"select asserted, who->>'kind', who->>'id' from graph_tuples where from_kind = 'comment' and from_id = '{root}' and kind = 'followed_by' and to_id = 'named-by-a-person' order by seq desc limit 1")
        say(f"  a person's {method} for a session: the newest link is {newest}")
        if newest != f"{asserted}|user|alice":
            fault(f"the newest link after a person's {method} is {newest}")
    say("")
    return databases


def migrate(db):
    home = os.path.join(args.work, "before")
    done = subprocess.run([args.head, "migrate"], capture_output=True, text=True, cwd=home, env={
        "HOME": home, "PATH": os.environ["PATH"], "DATABASE_URL": database_url(db), "DISPATCH_AGENT_TOKEN": TOKEN, "DISPATCH_WEB_DIST": home,
        "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_NATS_DISABLED": "1"})
    return done.returncode, done.stdout + done.stderr


def compared(db):
    done = subprocess.run(["psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", database_url(db), "-f", args.compare], capture_output=True, text=True)
    lines = done.stdout.strip().splitlines()
    if done.returncode or not lines or not lines[-1].startswith("compared "):
        raise SystemExit(f"the comparison failed: {done.stderr}")
    return lines[:-1], int(lines[-1].split()[1])


def values():
    """Rows that an API of the build before wrote, the head's migrations, and the query of another author."""
    name = lambda part: f"follow_{part}_{os.getpid()}"
    sql("postgres", f"create database {name('before')}")
    before = Server("before", args.before, name("before"))
    threads = world(before)
    for prefix, where, root in threads:
        person = lambda method, session: before.follow(method, root, session, person="alice")
        for session in ("person-made-follow", "person-made-leave", "person-changed-mind"):
            person("PUT", f"{prefix}-{session}")
        person("DELETE", f"{prefix}-person-made-leave")
        person("DELETE", f"{prefix}-person-changed-mind")
        person("PUT", f"{prefix}-person-changed-mind")
    long = "s" * 1100
    before.follow("DELETE", threads[0][2], long, person="alice")
    before.published()
    before.process.terminate()
    before.process.wait()
    say("the rows that the build before wrote: " + sql(name("before"), """
        select string_agg(format('%s %s by a %s in threads of %s', n, state, kind, place), '; ' order by place, state, kind) from (
          select count(*) n, case when f.follows then 'follow' else 'left' end state, e.actor->>'kind' kind, case when c.issue_key is null then 'documents' else 'issues' end place
          from comment_thread_follows f join comments c on c.id = f.comment_id
          join lateral (select actor from events where type in ('thread.follower_added', 'thread.follower_removed')
            and payload->>'comment_id' = f.comment_id::text and payload->>'session_id' = f.session_id order by id desc limit 1) e on true group by 2, 3, 4) x"""))
    rows = int(sql(name("before"), "select count(*) from comment_thread_follows"))
    copy = lambda part: sql("postgres", f"create database {name(part)} template {name('before')}")

    copy("copy")
    saved = sql(name("copy"), "create table rows_before as table comment_thread_follows; select count(*) from rows_before")
    began = time.time()
    code, text = migrate(name("copy"))
    say(f"\n(2) the head's migrations exit {code} in {time.time() - began:.1f} s")
    if code:
        raise SystemExit(text[-3000:])
    lines, count = compared(name("copy"))
    changed = sql(name("copy"), "select count(*) from (table rows_before except table comment_thread_follows) x") + " " + sql(name("copy"), "select count(*) from (table comment_thread_follows except table rows_before) x")
    say(f"  rows saved before: {saved}; compared: {count}; faults: {lines or 'none'}; rows that the migration changed: {changed}")
    if lines or count != rows or changed != "0 0" or not count:
        fault("the comparison after the migrations")
    nodes = sql(name("copy"), f"select count(*) filter (where id like 'ssss%'), count(*) from graph_nodes where kind = 'session'")
    links = sql(name("copy"), "select count(*), max(octet_length(to_id)) from graph_tuples where from_kind = 'comment' and kind = 'followed_by'")
    say(f"  links and the longest session id in bytes: {links}; nodes of that id, and of all sessions: {nodes}")
    if not links.endswith("|1100"):
        fault("no link holds the session id of 1,100 bytes")

    victim = sql(name("before"), "select comment_id || ' ' || session_id from comment_thread_follows where follows order by session_id limit 1")
    comment, session = victim.split(" ", 1)
    say(f"\n(3) copies with a wrong row: {comment} {session}")
    wrong = {"without an event": f"insert into comment_thread_follows (comment_id, session_id, follows) values ('{comment}', 'nobody-commanded-this', true)",
             "opposite": f"update comment_thread_follows set follows = not follows where comment_id = '{comment}' and session_id = '{session}'"}
    for part, statement in wrong.items():
        db = part.split()[0]
        copy(db)
        sql(name(db), statement)
        code, text = migrate(name(db))
        words = [line for line in text.splitlines() if "comment_thread" in line or "session" in line] or text.splitlines()[-3:]
        say(f"  a row {part}: the migrations exit {code}: {words[-1][:900]}")
        who = "nobody-commanded-this" if db == "without" else session
        if code == 0 or comment not in text or who not in text:
            fault(f"a row {part} does not stop the migration with its name")

    say("\nthe controls: a copy that leaves a row out, changes a time, and turns a state around")
    for part, body in {"leftout": "return null;", "time": "new.at := new.at + interval '1 second'; return new;", "state": "new.asserted := not new.asserted; return new;"}.items():
        copy(part)
        sql(name(part), f"""create function spoil() returns trigger language plpgsql as $$ begin
            if new.from_kind = 'comment' and new.kind = 'followed_by' and new.from_id = '{comment}' and new.to_id = '{session}' then {body} end if; return new; end $$;
            create trigger spoil before insert on graph_tuples for each row execute function spoil()""")
        code, text = migrate(name(part))
        if code:
            say(f"  {part}: the migrations stop: {[line for line in text.splitlines() if 'ERROR' in line][-1][:900]}")
            named = True
        else:
            lines, _ = compared(name(part))
            say(f"  {part}: the query prints: {lines}")
            named = bool(lines) and all(session in line for line in lines)
        if not named:
            fault(f"the control {part} passes")
    say("")


databases = []
code = 1
try:
    databases = main() if args.check == "follow" else values()
    code = 1 if faults else 0
    say(f"{len(faults)} faults" if faults else "no fault")
finally:
    for process in started:
        process.kill()
    for process in started:
        process.wait()
    for db in (f"follow_{part}_{os.getpid()}" for part in ("before", "head", "copy", "without", "opposite", "leftout", "time", "state")):
        subprocess.run(["psql", "-X", "-q", database_url("postgres"), "-c", f"drop database if exists {db} with (force)"], capture_output=True)
sys.exit(code)

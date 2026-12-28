#!/usr/bin/env python3
"""Compares kinds of saves between two builds, as whole requests in turns, on a PostgreSQL 18.7 that writes to its disk.

usage: drive.py <folder>, which holds base.test and ours.test. EIGHT_SAVES_BASE_TREE and EIGHT_SAVES_OURS_TREE name their trees.
       drive.py <folder> server: only starts the server, checks it and ends it.
PG_BIN names the server's programs, and PG_LIBRARIES and PG_LOCALES the folders of its libraries and locales, where they are not the
system's.

The sides are main (the older commit), theirs (a third commit, where EIGHT_SAVES_THEIRS_TREE names its tree), before (ours, the key
fill paused, as after a release), after (ours, the key fill done) and off (after, without the row-security triggers). main writes the
data. The others are copies of that database, so all hold the same rows.
"""
import json
import math
import os
import pathlib
import queue
import re
import shutil
import signal
import socket
import subprocess
import sys
import threading
import time

WORK = pathlib.Path(sys.argv[1])
HERE = pathlib.Path(__file__).resolve().parent
BIN = pathlib.Path(os.environ.get("PG_BIN", "/usr/lib/postgresql/18/bin"))
OUT = pathlib.Path(os.environ.get("EIGHT_SAVES_OUT", WORK))
LARGE, SMALL, COPIES = (int(os.environ.get(f"EIGHT_SAVES_{name}", least)) for name, least in (("LARGE", 40), ("SMALL", 100), ("COPIES", 300)))
COUNTED = int(os.environ.get("EIGHT_SAVES_COUNTED", 10))
SECONDS, FILL_SECONDS = int(os.environ.get("EIGHT_SAVES_SECONDS", 12000)), int(os.environ.get("EIGHT_SAVES_FILL_SECONDS", 2700))
SIDES = [side for side in os.environ.get("EIGHT_SAVES_SIDES", "main theirs before after off").split() if side != "theirs" or os.environ.get("EIGHT_SAVES_THEIRS_TREE")]
CHOSEN = [name for name in os.environ.get("EIGHT_SAVES_KINDS", "").split(";") if name]
BUILD = {"main": "base", "theirs": "theirs", "before": "ours", "after": "ours", "off": "ours"}
MEANS = {"main": "main", "theirs": "the third commit", "before": "ours, before the key fill", "after": "ours, after the key fill", "off": "ours, its triggers off"}
# The kinds whose time is counted by function and by statement, after the timed rounds.
COUNTED_KINDS = [name for name in os.environ.get("EIGHT_SAVES_COUNTED_KINDS", "a comment without links;a comment;a session's first use;a session's first use, 200 graph rows name it;a session's first use, 1,000 graph rows name it").split(";") if name]
COUNTING = {"track_functions": "all", "pg_stat_statements.track": "all", "pg_stat_statements.track_planning": "on"}
# What this measurement itself asks the server beside the request.
OWN = re.compile(r"pg_current_wal_insert_lsn|pg_stat_activity|pg_locks|^select count\(\*\)|^select key from projects order by key$", re.I)
# Kinds with a document of 1,000 blocks get fewer rounds.
FEW_ROUNDS = ("1,000 blocks", "block of 1,000", "2,000 links")
# In production 99 % of the saves with links write 80 or fewer, so these two decide nothing.
NUMBERS = ("a new document with 300 links to another project", "a new document with 2,000 links to another project")
P95, P99 = 500, 2000
# This kind is above the limit on main too, so it is judged beside main: how far its middle and its slowest may be above main's.
BESIDE = {"a change of all 1,000 blocks": {"theirs": (1250, 1500), "before": (1250, 1500), "after": (500, 500)}}
WRITES = ("fsync", "full_page_writes", "synchronous_commit")
began = time.monotonic()


def say(text):
    print(f"[{time.monotonic() - began:6.0f}s] {text}", flush=True)


def stop(text):
    print(f"NOT MEASURED {text}", flush=True)
    sys.exit(1)


class Server:
    """A PostgreSQL of its own: the settings of the job's server stand on its command line, where nothing changes them."""

    def __init__(self):
        for program in ("initdb", "postgres"):
            if not (BIN / program).exists():
                stop(f"server: {BIN / program} is missing")
        self.data, self.log = WORK / "data", WORK / "server.log"
        given = {"LD_LIBRARY_PATH": os.environ.get("PG_LIBRARIES"), "LOCPATH": os.environ.get("PG_LOCALES")}
        surroundings = {**os.environ, **{name: folder for name, folder in given.items() if folder}}
        done = subprocess.run([BIN / "initdb", "-D", self.data, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--locale=en_US.utf8", "--no-sync"], capture_output=True, text=True, env=surroundings)
        if done.returncode:
            stop(f"server: initdb: {done.stderr[-1500:]}")
        with socket.socket() as probe:
            probe.bind(("127.0.0.1", 0))
            self.port = probe.getsockname()[1]
        settings = {name: "on" for name in WRITES} | {
            "listen_addresses": "127.0.0.1", "port": self.port, "unix_socket_directories": "", "max_connections": 400, "max_prepared_transactions": 10,
            "shared_buffers": os.environ.get("SHARED_BUFFERS") or "2GB", "maintenance_work_mem": "64MB", "max_wal_size": "1504MB", "wal_compression": "off", "checkpoint_timeout": "1h",
            "deadlock_timeout": "1s", "dynamic_shared_memory_type": "mmap", "shared_preload_libraries": "pg_textsearch,pg_stat_statements",
            # Its work would be counted into the log of the save beside it. Each database is vacuumed before the clock starts.
            "autovacuum": "off",
        }
        command = [str(BIN / "postgres"), "-D", str(self.data)]
        for name, value in settings.items():
            command += ["-c", f"{name}={value}"]
        with open(self.log, "w") as out:
            self.process = subprocess.Popen(command, stdout=out, stderr=out, start_new_session=True, env=surroundings)
        for _ in range(300):
            if subprocess.run(["psql", self.url("postgres"), "-XAtqc", "select 1"], capture_output=True).returncode == 0:
                return
            if self.process.poll() is not None:
                break
            time.sleep(0.2)
        stop(f"server: it did not start: {self.log.read_text()[-2000:]}")

    def url(self, database):
        return f"postgres://postgres@127.0.0.1:{self.port}/{database}?sslmode=disable"

    def sql(self, database, *statements, file=None, variables=()):
        command = ["psql", self.url(database), "-X", "-v", "ON_ERROR_STOP=1", "-Atq"]
        for variable in variables:
            command += ["-v", variable]
        for statement in statements:
            command += ["-c", statement]
        if file:
            command += ["-f", str(file)]
        done = subprocess.run(command, capture_output=True, text=True)
        if done.returncode:
            stop(f"psql on {database}: {done.stderr[-1500:]}")
        return done.stdout.strip()

    def end(self):
        self.process.send_signal(signal.SIGINT)
        try:
            self.process.wait(60)
        except subprocess.TimeoutExpired:
            self.process.kill()


def check(server):
    version = server.sql("postgres", "select version()")
    shown = {name: server.sql("postgres", f"show {name}") for name in (*WRITES, "wal_compression", "autovacuum", "shared_buffers", "max_wal_size", "checkpoint_timeout", "wal_sync_method", "data_checksums")}
    print(f"SERVER {version}\nSETTINGS {' '.join(f'{name}={value}' for name, value in shown.items())}", flush=True)
    if not version.startswith("PostgreSQL 18.7 ") or any(shown[name] != "on" for name in WRITES):
        stop("server: it is not a PostgreSQL 18.7 that writes to its disk")


def check_only():
    """What the migrations and the counting need of the server, before anything is built."""
    server = Server()
    try:
        check(server)
        server.sql("postgres", *(f"create extension {name}" for name in ("btree_gin", "pg_textsearch", "vector", "pg_stat_statements")), "select now() at time zone 'Europe/Berlin'")
        say("the server starts and has its extensions")
    finally:
        server.end()
        shutil.rmtree(server.data, ignore_errors=True)


def tree(side):
    return pathlib.Path(os.environ[f"EIGHT_SAVES_{BUILD[side].upper()}_TREE"]) / "packages/envoy/internal/dispatch/api"


def environment(server, side, extra=()):
    return {**os.environ, "EIGHT_SAVES_DATABASE": server.url(f"saves_{side}"), "DISPATCH_TEST_DATABASE_URL": server.url("postgres"),
            "EIGHT_SAVES_LARGE": str(LARGE), "EIGHT_SAVES_SMALL": str(SMALL), "EIGHT_SAVES_COUNTED": str(max(COUNTED, 1)), "GOMAXPROCS": "6", **dict(extra)}


def step(server, side, test, seconds, extra=()):
    """Runs one test that prepares a database. It answers whether it passed."""
    log, started = WORK / f"{side}-{test}.log", time.monotonic()
    with open(log, "w") as out:
        process = subprocess.Popen([str(WORK / f"{BUILD[side]}.test"), f"-test.run=^{test}$", "-test.v", "-test.count=1", f"-test.timeout={seconds + 60}s"],
                                   cwd=tree(side), env=environment(server, side, extra), stdout=out, stderr=out)
        shown = 0
        while process.poll() is None and time.monotonic() - started < seconds:
            time.sleep(1)
            progress = [line for line in log.read_text().splitlines() if line.startswith("PROGRESS ")]
            for line in progress[shown:]:
                say(f"{side}: {line[9:]}")
            shown = len(progress)
        if process.poll() is None:
            process.kill()
            process.wait()
            say(f"{side}: {test} did not end within {seconds}s")
            return False
    if f"--- PASS: {test} " not in log.read_text():
        lines = [line[:700] for line in log.read_text().splitlines() if "level=INFO" not in line]
        print("\n".join(lines[-40:]), flush=True)
        say(f"{side}: {test} FAILED")
        return False
    say(f"{side}: {test} took {time.monotonic() - started:.0f}s")
    return True


def tidy(server, side):
    server.sql(f"saves_{side}", "vacuum analyze")
    say(f"{side}: the database holds {server.sql('postgres', f'select pg_size_pretty(pg_database_size({chr(39)}saves_{side}{chr(39)}))')}")


def prepare(server):
    """Makes the databases and answers the sides that can be measured."""
    server.sql("postgres", "create database saves_main")
    if not step(server, "main", "TestEightSavesData", 3600):
        stop("the data of main")
    say(server.sql("saves_main", file=HERE / "background.sql", variables=[f"copies={COPIES}"]))
    tidy(server, "main")
    ready = ["main"]
    if "theirs" in SIDES:
        server.sql("postgres", "create database saves_theirs template saves_main strategy file_copy")
        if step(server, "theirs", "TestEightSavesRelease", 3600):
            tidy(server, "theirs")
            ready.append("theirs")
    if {"before", "after", "off"} & set(SIDES):
        server.sql("postgres", "create database saves_before template saves_main strategy file_copy")
        if not step(server, "before", "TestEightSavesRelease", 3600):
            stop("the migration of main's data")
        tidy(server, "before")
        ready.append("before")
    if {"after", "off"} & set(SIDES):
        server.sql("postgres", "create database saves_after template saves_before strategy file_copy")
        if step(server, "after", "TestEightSavesRelease", FILL_SECONDS, {"EIGHT_SAVES_FILL": "1"}.items()):
            tidy(server, "after")
            ready.append("after")
        else:
            say(f"the state after the key fill is NOT MEASURED. Run it with a smaller EIGHT_SAVES_COPIES (now {COPIES}) or more EIGHT_SAVES_FILL_SECONDS (now {FILL_SECONDS})")
    if "off" in SIDES and "after" in ready:
        server.sql("postgres", "create database saves_off template saves_after strategy file_copy")
        ours = "from pg_trigger t join pg_class c on c.oid = t.tgrelid where starts_with(t.tgname::text, 'zz_row_security_')"
        server.sql("saves_off", f"do $$ declare one record; begin for one in select c.relname, t.tgname {ours} loop execute format('alter table only public.%I disable trigger %I', one.relname, one.tgname); end loop; end $$")
        off, on = (int(server.sql("saves_off", f"select count(*) {ours} and t.tgenabled {how} 'D'")) for how in ("=", "<>"))
        if on or not off:
            stop(f"the side without triggers: {off} of ours are off and {on} are on")
        say(f"off: {off} triggers are off")
        ready.append("off")
    return [side for side in SIDES if side in ready]


class Process:
    """A server of one side, which sends one request for each order."""

    def __init__(self, server, side):
        self.side, self.lines, self.other = side, queue.Queue(), []
        self.process = subprocess.Popen([str(WORK / f"{BUILD[side]}.test"), "-test.run=^TestEightSaves$", "-test.v", "-test.count=1", "-test.timeout=10h"],
                                        cwd=tree(side), env=environment(server, side), stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        threading.Thread(target=self.read, daemon=True).start()
        self.ready = self.answer()

    def read(self):
        for line in self.process.stdout:
            if line.startswith("@"):
                self.lines.put(json.loads(line[1:]))
            elif "level=INFO" not in line:
                self.other = [*self.other[-60:], line.rstrip()[:700]]
        self.lines.put(None)

    def answer(self):
        line = self.lines.get()
        if line is None:
            print("\n".join(self.other), flush=True)
            stop(f"the server of {self.side} ended")
        return line

    def save(self, kind, run):
        self.process.stdin.write(json.dumps({"kind": kind, "run": run}) + "\n")
        self.process.stdin.flush()
        return self.answer()

    def end(self):
        self.process.stdin.close()
        try:
            self.process.wait(120)
        except subprocess.TimeoutExpired:
            self.process.kill()


def rank(values, share):
    return sorted(values)[max(0, math.ceil(share * len(values)) - 1)]


def rounds_of(kind):
    return LARGE if any(part in kind for part in FEW_ROUNDS) else SMALL


def measure(server, processes, kind, raw):
    """One request of each side in each round, each after a checkpoint. Run 0 is the first of its kind on a server and is apart."""
    taken = {process.side: [] for process in processes}
    for run in range(rounds_of(kind) + 1):
        if time.monotonic() - began > SECONDS:
            return taken, f"{kind}: the time of {SECONDS}s ended after {run} rounds"
        turn = run % len(processes)
        for place, process in enumerate(processes[turn:] + processes[:turn]):
            server.sql("postgres", "checkpoint")
            answer = process.save(kind, run)
            raw.write(json.dumps({"kind": kind, "side": process.side, "run": run, "place": place, **answer}) + "\n")
            if "error" in answer:
                return taken, f"{kind}, {process.side}, run {run}: {answer['error']}"
            taken[process.side].append(answer)
        raw.flush()
    return taken, None


def report(kind, taken):
    """Prints a kind and answers which of our sides are above the limit."""
    print(f"\n{kind}\n{'side':<30}{'runs':>5}{'p50':>9}{'p95':>9}{'p99':>9}{'most':>9}{'of five':>9}{'first':>9}{'to main':>9}{'log kB':>10}{'of five':>10}{'to main':>9}{'to third':>9}  limit", flush=True)
    late, times, logs = [], {}, {}
    for side, answers in taken.items():
        times[side], logs[side] = [a["ms"] for a in answers[1:]], [a["log"] / 1000 for a in answers[1:]]
        if not times[side]:
            continue
        p50, p95, p99 = (rank(times[side], share) for share in (0.5, 0.95, 0.99))
        written = rank(logs[side], 0.5)
        five, five_written = rank(times[side][:5], 0.5), rank(logs[side][:5], 0.5)
        above = p95 > P95 or p99 > P99
        beside_main = BESIDE.get(kind, {}).get(side)
        verdict = f"p95 {P95}, p99 {P99}: {'ABOVE' if above else 'held'}"
        if side != "main" and times.get("main"):
            if beside_main:
                middle, most = p50 - rank(times["main"], 0.5), max(times[side]) - max(times["main"])
                above = middle > beside_main[0] or most > beside_main[1]
                verdict = f"beside main {beside_main[0]} and {beside_main[1]}: {middle:+.0f} and {most:+.0f}, {'ABOVE' if above else 'held'}"
            if above and kind not in NUMBERS and side in ("before", "after"):
                late.append(side)
        if kind in NUMBERS:
            verdict += ", a number that does not decide"
        beside = lambda mine, of, other="main": f"{mine / rank(of[other], 0.5):.2f}" if side not in ("main", other) and of.get(other) else ""
        print(f"{MEANS[side]:<30}{len(times[side]):>5}{p50:>9.0f}{p95:>9.0f}{p99:>9.0f}{max(times[side]):>9.0f}{five:>9.0f}{answers[0]['ms']:>9.0f}{beside(p50, times):>9}{written:>10.0f}{five_written:>10.0f}{beside(written, logs):>9}{beside(written, logs, 'theirs'):>9}  {verdict}", flush=True)
    if "an upload" in kind:
        print("  all uploads together: " + "; ".join(f"{MEANS[side]} {sum(times[side]):.0f} ms, {sum(logs[side]):.0f} kB of log" for side in taken if times[side]), flush=True)
    return late


def counted(server, processes, kind):
    """Sends COUNTED more requests of a kind on each side with the server's counting on, and prints which functions and statements took
    the time. The counting slows a request, so none of these times is one of the measurement."""
    found = {}
    server.sql("postgres", *(f"alter system set {name} = '{value}'" for name, value in COUNTING.items()), "select pg_reload_conf()")
    time.sleep(2)
    try:
        for process in processes:
            database = f"saves_{process.side}"
            server.sql(database, "select pg_stat_reset()")
            server.sql("postgres", f"select pg_stat_statements_reset(0, oid, 0) from pg_database where datname = '{database}'")
            answers = []
            for run in range(rounds_of(kind) + 1, rounds_of(kind) + 1 + COUNTED):
                answers.append(process.save(kind, run))
                if "error" in answers[-1]:
                    return found, f"the counting of {kind}, {process.side}, run {run}: {answers[-1]['error']}"
            # A backend hands its counts over within 10 s of its last statement.
            time.sleep(12)
            # The statements first: reading the functions is itself a statement on this database.
            statements = json.loads(server.sql("postgres", f"""select coalesce(json_agg(s), '[]') from (select toplevel, calls, total_plan_time as plan, total_exec_time as exec, regexp_replace(query, '\\s+', ' ', 'g') as text
                from pg_stat_statements where dbid = (select oid from pg_database where datname = '{database}')) s"""))
            functions = json.loads(server.sql(database, """select coalesce(json_agg(f), '[]') from (select funcname as name, calls, total_time as total, self_time as self,
                (select string_agg(distinct c.relname, ' ') from pg_trigger t join pg_class c on c.oid = t.tgrelid where t.tgfoid = funcid and t.tgparentid = 0) as tables
                from pg_stat_user_functions where calls > 0) f"""))
            found[process.side] = {"requests": [answer["ms"] for answer in answers], "functions": functions, "statements": [one for one in statements if not OWN.search(one["text"])]}
    finally:
        server.sql("postgres", *(f"alter system reset {name}" for name in COUNTING), "select pg_reload_conf()")
        time.sleep(2)
    tell(kind, found)
    return found, None


def tell(kind, found):
    sides = list(found)
    print(f"\n{kind}: where the time goes, in ms for one request, the mean of {COUNTED} with the counting on")
    for side in sides:
        top = [one for one in found[side]["statements"] if one["toplevel"]]
        plan, run = (sum(one[part] for one in top) / COUNTED for part in ("plan", "exec"))
        inside = sum(one["self"] for one in found[side]["functions"]) / COUNTED
        whole = sum(found[side]["requests"]) / COUNTED
        print(f"  {MEANS[side]:<28} request {whole:7.2f}, its statements {plan + run:7.2f} (planning {plan:.2f}), of that in functions {inside:7.2f}, outside statements {whole - plan - run:7.2f}")
    head = "".join(f" |{side:^23}" for side in sides)
    print(f"  {'function (tables of its triggers)':<78}{head}\n  {'':<78}" + " |  calls  total   self  " * len(sides))
    rows = {}
    for side in sides:
        for one in found[side]["functions"]:
            rows.setdefault((one["name"], one["tables"] or "called"), {})[side] = [one[part] / COUNTED for part in ("calls", "total", "self")]
    for (name, tables), values in sorted(rows.items(), key=lambda row: -max(value[2] for value in row[1].values()))[:16]:
        print(f"  {f'{name} ({tables})'[:78]:<78}" + "".join(" |" + ("{:7.1f}{:7.2f}{:7.2f}  ".format(*values[side]) if side in values else " " * 23) for side in sides))
    rows = {}
    for side in sides:
        for one in found[side]["statements"]:
            row = rows.setdefault((one["toplevel"], one["text"]), {}).setdefault(side, [0, 0, 0])
            for at, part in enumerate(("calls", "plan", "exec")):
                row[at] += one[part] / COUNTED
    for level, title in ((True, "statement of the request"), (False, "statement inside a function")):
        print(f"  {title:<78}{head}\n  {'':<78}" + " |  calls   plan    run  " * len(sides))
        chosen = [row for row in rows.items() if row[0][0] == level]
        for (_, text), values in sorted(chosen, key=lambda row: -max(value[1] + value[2] for value in row[1].values()))[:10]:
            print(f"  {text[:78]:<78}" + "".join(" |" + ("{:7.1f}{:7.2f}{:7.2f}  ".format(*values[side]) if side in values else " " * 23) for side in sides))
    sys.stdout.flush()


def main():
    server = Server()
    processes = []
    try:
        check(server)
        server.sql("postgres", "create extension pg_stat_statements")
        sides = prepare(server)
        processes = [Process(server, side) for side in sides]
        for process in processes:
            say(f"{process.side}: key fill {process.ready['key_fill']}, projects that are not public: {process.ready['not_public']}, role of a request: {process.ready['role']}")
            if process.ready["role"] != "none":
                stop(f"{process.side}: a request does not run as the owner of the tables, so its times would hold the cost of the policies")
            want = {"before": "not done", "after": "done"}.get(process.side, process.ready["key_fill"])
            if process.ready["key_fill"] != want or process.ready["not_public"] != 0:
                stop(f"{process.side} is not in the state that it is named for: the key fill has to be {want}, and every project public")
        idle = server.sql("postgres", "select pg_current_wal_insert_lsn()")
        time.sleep(5)
        say(f"in 5 s without a request the log grew by {server.sql('postgres', f'select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), {chr(39)}{idle}{chr(39)})::bigint')} bytes")
        print(f"Times are ms of the whole request, over a connection to the server. The log is what the server wrote for it, in 1,000 bytes, the middle of all runs. "
              f"One checkpoint comes before each save, so it changes each page for the first time after one. of five is the middle of the first five runs. first is the first request of its kind, and is in no other number.", flush=True)
        known = processes[0].ready["kinds"]
        for name in CHOSEN:
            if name not in known:
                stop(f"there is no kind {name!r}, only {'; '.join(known)}")
        faults, late, broken, whole, counts = [], [], set(), {}, {}
        OUT.mkdir(parents=True, exist_ok=True)
        with open(OUT / "eight-saves.jsonl", "w") as raw:
            for kind in CHOSEN or known:
                started = time.monotonic()
                whole[kind], fault = measure(server, processes, kind, raw)
                late += [f"{kind}, {MEANS[side]}" for side in report(kind, whole[kind])]
                say(f"{rounds_of(kind) + 1} rounds were ordered and took {time.monotonic() - started:.0f}s")
                if fault:
                    broken.add(kind)
                    faults.append(fault)
                    say(f"FAILED {fault}")
        for kind in COUNTED_KINDS if COUNTED else ():
            if kind in whole and kind not in broken:
                counts[kind], fault = counted(server, processes, kind)
                if fault:
                    faults.append(fault)
                    say(f"FAILED {fault}")
        (OUT / "eight-saves-counted.json").write_text(json.dumps(counts))
        for process in processes:
            if process.side not in ("main", "theirs") and server.sql(f"saves_{process.side}", "select public.dispatch_role_for_build(1)") != "none":
                faults.append(f"{process.side}: at the end a request no longer runs as the owner of the tables")
        print("\nALL KINDS", flush=True)
        for kind, taken in whole.items():
            report(kind, taken)
        faults += [f"{kind}, {MEANS[side]}: not measured" for kind in CHOSEN or known for side in SIDES if side not in sides]
        for line in late:
            print(f"ABOVE {line}")
        for line in faults:
            print(f"FAILED {line}")
        say(f"DONE: {len(late)} above the limit, {len(faults)} not measured")
        return 1 if faults else 3 if late else 0
    finally:
        for process in processes:
            process.end()
        server.end()


# Without this the end of the job's script would leave the server running.
signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
sys.exit(check_only() if sys.argv[2:] == ["server"] else main())

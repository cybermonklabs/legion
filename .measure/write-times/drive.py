#!/usr/bin/env python3
"""Times each write on main and on this tree in turns, on databases of production's size, and judges the times.

usage: drive.py <directory of the binaries> <percent of production> <runs of an ordinary write> <runs of a large one> <seconds>

The sides are main, ours on rows with keys, and ours on the rows that main wrote, whose key fill stands paused, as in the
minutes after the release. DATABASE_URL names the server; LEGION_E2E_CASE_RECEIPTS gets the names of the parts that hold.
WRITE_TIMES_SIDES and WRITE_TIMES_PACKAGES take a part of the sides and of the packages, with semicolons between them.
"""
import json
import math
import os
import queue
import re
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor, wait

binaries, percent, ordinary_runs, largest_runs, seconds = sys.argv[1], *map(int, sys.argv[2:6])
began = time.monotonic()
server = os.environ["DATABASE_URL"]
base, _, options = server.partition("?")
base = base.rsplit("/", 1)[0]
full = percent == 100
everything = os.environ.get("WRITE_TIMES_LIST") == "all"
SIDES = os.environ.get("WRITE_TIMES_SIDES", "main;ours;ours, old rows").split(";")
DATABASES = {"main": f"write_times_main_{percent}", "ours": f"write_times_ours_{percent}", "ours, old rows": f"write_times_old_{percent}"}
BUILDS = {"main": "main", "ours": "ours", "ours, old rows": "ours"}
PACKAGES = {name: path for name, path in {"events": "packages/envoy/internal/dispatch/delivery", "api": "packages/envoy/internal/dispatch/api"}.items() if name in os.environ.get("WRITE_TIMES_PACKAGES", "events;api").split(";")}
TREES = {"main": os.environ["WRITE_TIMES_MAIN"], "ours": os.environ["WRITE_TIMES_OURS"]}
# The writes that the check names. One without its measurements fails by name.
REQUIRED = {
    "ordinary": [
        ("events", "push that changes no key, largest pull request"),
        ("events", "push that changes no key, usual pull request"),
        ("events", "words that name nothing new, largest pull request"),
        ("events", "words that name nothing new, usual pull request"),
        ("events", "new pull request"),
        ("events", "merge-window event: a review, largest pull request"),
        ("events", "the checks of a commit settle, largest pull request"),
        ("events", "a check run of a commit"),
        ("events", "merge-bot event: a pass over 103 pull requests"),
        ("events", "merge-bot event: a pull request landed"),
        ("events", "push that changes no key, largest pull request with a delivery row"),
        ("events", "the reconcile reads words that name nothing new, usual pull request"),
        ("api", "save of an issue that has a pull request"),
        ("api", "save of an issue that links a pull request"),
        ("api", "a deploy"),
        ("api", "a new priority"),
        ("api", "a mark of a person on an issue"),
        ("api", "a mark of a person on an agent"),
        ("api", "a workflow step begins"),
        ("api", "a workflow step ends"),
        ("api", "a comment with links"),
        ("api", "a question with links"),
        ("api", "a message with links"),
    ],
    "largest": [
        ("events", "move to an issue of another project, largest pull request"),
        ("events", "move to an issue of another project, largest pull request with a delivery row"),
        ("events", "first whole read of the largest pull request"),
        ("api", "first version of a document of 1,000 blocks"),
        ("api", "edit of a document of 1,000 blocks"),
    ],
}
# main has no such read: its events alone store the words of a pull request.
OURS_ALONE = ("first whole read of the largest pull request", "the reconcile reads words that name nothing new, usual pull request")


def say(text):
    print(f"[{time.monotonic() - began:6.0f}s] {text}", flush=True)


def url(database):
    return f"{base}/{database}" + (f"?{options}" if options else "")


def sql(database, *statements):
    command = ["psql", url(database), "-v", "ON_ERROR_STOP=1", "-Atq"]
    for statement in statements:
        command += ["-c", statement]
    done = subprocess.run(command, capture_output=True, text=True)
    if done.returncode:
        sys.exit(f"FAILED psql on {database}: {done.stderr[:1500]}")
    return done.stdout.strip()


def left():
    return seconds - (time.monotonic() - began)


def environment(side, extra=()):
    return {**os.environ, "WRITE_TIMES_DATABASE": url(DATABASES[side]), "WRITE_TIMES_PERCENT": str(percent), "DISPATCH_TEST_DATABASE_URL": server, "GOMAXPROCS": "6", **dict(extra)}


seeding = []


def seed(side):
    sql("postgres", f"drop database if exists {DATABASES[side]} with (force)", f"create database {DATABASES[side]}")
    process = subprocess.Popen([f"{binaries}/{BUILDS[side]}-events.test", "-test.run", "^TestWriteTimesSeed$", "-test.v", "-test.count=1", "-test.timeout=40m"],
                               cwd=f"{TREES[BUILDS[side]]}/{PACKAGES['events']}", env=environment(side), stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    seeding.append(process)
    lines = []
    for line in process.stdout:
        lines.append(line)
        if found := re.search(r"_test\.go:\d+: ((SEEDED|SHAPE|KEYED) .*)", line):
            say(f"{side}: {found[1]}")
    process.wait()
    if "--- PASS: TestWriteTimesSeed" not in "".join(lines):
        # A seed takes many minutes, and nothing is measured without both.
        for other in seeding:
            other.terminate()
        print("".join(lines)[-6000:], flush=True)
        sys.exit(f"FAILED the seed of {side}")


# The keys that an old row lacks, and the claims of a pull request.
FILLED = """select coalesce(string_agg(format('%s %s', name, filled), ', ' order by name), 'none') from (
  select c.relname as name, (xpath('/row/n/text()', query_to_xml(format('select count(*) as n from public.%I where %I is not null', c.relname, a.attname), false, true, '')))[1]::text::bigint as filled
  from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attname = 'target_project_keys' where c.relkind = 'r' and c.relnamespace = 'public'::regnamespace) counted where filled <> 0"""


def serve(side, work):
    port = 18700 + percent % 90
    log = open(f"{binaries}/server-{percent}.log", "w+")
    home = f"{binaries}/home"
    os.makedirs(home, exist_ok=True)
    env = {"PATH": os.environ["PATH"], "HOME": home, "DATABASE_URL": url(DATABASES[side]), "DISPATCH_AGENT_TOKEN": "write-times-agent-token-0123456789", "DISPATCH_SIGNING_KEY": "write-times-signing-key-0123456789abcdef",
           "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_NATS_DISABLED": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": str(port),
           "DISPATCH_WEB_DIST": home, "DISPATCH_SERVER_URL": f"http://127.0.0.1:{port}"}
    if not work:
        done = subprocess.run([f"{binaries}/dispatch", "migrate"], env=env, stdout=log, stderr=log)
        if done.returncode:
            log.seek(0)
            print(log.read()[-6000:])
            sys.exit("FAILED the migration of main's database")
        return None
    process = subprocess.Popen([f"{binaries}/dispatch"], env=env, stdout=log, stderr=log)
    try:
        for _ in range(240):
            if process.poll() is not None:
                break
            if subprocess.run(["curl", "-fsS", "-o", os.devnull, f"http://127.0.0.1:{port}/healthz"], capture_output=True).returncode == 0:
                return work()
            time.sleep(0.5)
        log.seek(0)
        print(log.read()[-6000:])
        sys.exit("FAILED: the server on main's rows did not answer /healthz")
    finally:
        process.terminate()
        process.wait(60)


def paused(side, pause):
    """Part 3: a server that starts on main's rows leaves the fill paused and gives no old row a key."""
    serve(side, None)
    before = sql(DATABASES[side], FILLED)
    serve(side, lambda: time.sleep(pause))
    after = sql(DATABASES[side], FILLED)
    stands = sql(DATABASES[side], "select paused from key_fill_control")
    log = open(f"{binaries}/server-{percent}.log").read()
    held = stands == "t" and before == after and "the key fill is paused" in log
    say(f"PAUSED {'held' if held else 'BROKEN'}: key_fill_control.paused is {stands}; rows with keys before the start: {before}; after {pause}s of the server: {after}; "
        f"the server says that the fill is paused: {'the key fill is paused' in log}")
    return held


def fills_when_started(side):
    """The control of part 3: with the pause off, the same server gives an old row a key."""
    before = sql(DATABASES[side], FILLED)
    sql(DATABASES[side], "update key_fill_control set paused = false")

    def filled():
        for _ in range(90):
            if sql(DATABASES[side], FILLED) != before:
                return True
            time.sleep(1)
        return False
    works = serve(side, filled)
    say(f"CONTROL with the pause off an old row {'gets a key, so the check can fail' if works else 'gets NO key within 90s, so the check proves nothing'}")
    return works


class Process:
    def __init__(self, side, package):
        self.side, self.package, self.lines, self.other, self.ended = side, package, queue.Queue(), [], False
        self.process = subprocess.Popen([f"{binaries}/{BUILDS[side]}-{package}.test", "-test.run", "^TestWriteTimes$", "-test.v", "-test.count=1", "-test.timeout=60m"],
                                        cwd=f"{TREES[BUILDS[side]]}/{PACKAGES[package]}", env=environment(side), stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        threading.Thread(target=self.read, daemon=True).start()
        self.writes = {write["name"]: write["kind"] for write in self.answer()["writes"]}

    def read(self):
        for line in self.process.stdout:
            if line.startswith("@"):
                self.lines.put(json.loads(line[1:]))
            elif "level=INFO" not in line:
                self.other = [*self.other[-80:], line.rstrip()[:900]]
        self.lines.put(None)

    def answer(self):
        line = self.lines.get()
        if line is None:
            self.ended = True
            print("\n".join(self.other))
            raise RuntimeError(f"the process of {self.package} on {self.side} ended")
        return line

    def order(self, do, write, runs):
        self.process.stdin.write(json.dumps({"do": do, "write": write, "runs": runs}) + "\n")
        self.process.stdin.flush()
        lines = []
        while "done" not in (line := self.answer()):
            lines.append(line)
        return lines


def rank(values, share):
    ordered = sorted(values)
    return ordered[max(0, math.ceil(share * len(ordered)) - 1)]


def seen(count, slow, allowed):
    """How likely more than allowed of count runs are slow, where a share slow of all is."""
    return 1 - sum(math.comb(count, k) * slow**k * (1 - slow)**(count - k) for k in range(allowed + 1))


def judge(kind, firsts, others):
    if kind == "recorded":
        return "recorded"
    if kind == "largest":
        return "held" if max(firsts + others) <= 2000 else "BROKEN"
    return "held" if rank(others, 0.95) <= 500 and rank(others, 0.99) <= 2000 and (not firsts or max(firsts) <= 2000) else "BROKEN"


# With WRITE_TIMES_LIST=all the list is what the processes offer: each write that our tree sees write a row with a stamp.
keyed, unkeyed = [], []


def probe(name, having):
    """The tables with a stamp that name writes on our tree, or why a side cannot send it."""
    tables = []
    for process in having:
        for line in process.order("probe", name, 2):
            if "error" in line:
                return [], f"on {process.side}: {line['error']}"
            if process.side == "ours":
                tables = line["tables"]
    return tables, None


def measure(processes):
    results, faults, names = {}, [], []
    # The writes that only our tree has read or fill what later ones need. The longest list has them, in their places.
    for package in PACKAGES:
        for process in sorted((process for process in processes if process.package == package), key=lambda process: -len(process.writes)):
            names += [(package, name, kind) for name, kind in process.writes.items() if (package, name, kind) not in names]
    with ThreadPoolExecutor(len(SIDES)) as pool:
        for package, name, kind in names:
            if left() < 60:
                faults.append(f"{name}: not measured, because the {seconds}s of this run are spent")
                continue
            having = [process for process in processes if process.package == package and name in process.writes]
            if everything:
                tables, fault = probe(name, having)
                if fault:
                    faults.append(f"{name}: {fault}")
                    say(f"FAILED {name}: {fault}")
                    continue
                if not tables:
                    unkeyed.append(name)
                    continue
                keyed.append((package, name))
            want, block = (ordinary_runs, 11) if kind == "ordinary" else (largest_runs, 2)
            turns = math.ceil(want / (block - 1 if kind == "ordinary" else block))
            started = time.monotonic()
            try:
                prepared = [pool.submit(process.order, "prepare", name, turns * block + 5 * block) for process in having]
                wait(prepared)
                for each in prepared:
                    each.result()
                for turn in range(turns + 5):
                    for process in having[turn % len(having):] + having[:turn % len(having)]:
                        firsts, others, statements = results.setdefault((name, kind, process.side), ([], [], []))
                        if (len(others) if kind == "ordinary" else len(firsts) + len(others)) >= want:
                            continue
                        for line in process.order("run", name, block):
                            if "error" in line:
                                raise ValueError(f"on {process.side}: {line['error']}")
                            (firsts if line["first"] else others).append(line["ms"])
                            statements.append(line["statements"])
            except ValueError as fault:
                faults.append(f"{name}: {fault}")
                say(f"FAILED {name}: {fault}")
                continue
            except (RuntimeError, BrokenPipeError) as fault:
                faults.append(f"{name}: {fault}")
                say(f"FAILED {name}: {fault}; its process starts again")
                for at, process in enumerate(processes):
                    if process.ended:
                        processes[at] = Process(process.side, process.package)
                continue
            say(f"timed {name} in {time.monotonic() - started:.0f}s, load {os.getloadavg()[0]:.1f}: " + "; ".join(f"{p.side} p50 {rank(sum(results[name, kind, p.side][:2], []), 0.5):.0f} ms" for p in having))
    return results, faults


def report(results, faults):
    rows = []
    for (name, kind, side), (firsts, others, statements) in results.items():
        values = others if kind == "ordinary" else firsts + others
        if values:
            judged = "" if side == "main" else judge(kind, firsts, others)
            rows.append((judged != "BROKEN", name, SIDES.index(side), side, kind, values, firsts, statements, judged))
    broken = {name for held, name, *_ in rows if not held}
    print(f"\n{'write':<82}{'side':<16}{'runs':>5}{'p50':>8}{'p95':>8}{'p99':>8}{'most':>8}{'first use':>11}{'sent':>6}  {'bound':<31}verdict")
    for _, name, _, side, kind, values, firsts, statements, judged in sorted(rows, key=lambda row: (row[1] not in broken, row[4], row[1], row[2])):
        bound = {"ordinary": "p95 500, p99 2000, first 2000", "largest": "each 2000", "recorded": "none, holds the switch"}[kind]
        print(f"{name:<82}{side:<16}{len(values):>5}{rank(values, 0.5):>8.0f}{rank(values, 0.95):>8.0f}{rank(values, 0.99):>8.0f}{max(values):>8.0f}{f'{max(firsts):.0f} ({len(firsts)})' if firsts else '-':>11}"
              f"{rank(statements, 0.5):>6}  {bound if side != 'main' else '':<31}{judged}")
    above = ordinary_runs - math.ceil(0.99 * ordinary_runs)
    print(f"\nTimes are milliseconds of the whole request or event. Of {ordinary_runs} runs the 99th percentile leaves out the {above} slowest. A write that is slow in 2 % of all cases breaks its bound with a chance of "
          f"{100 * seen(ordinary_runs, 0.02, above):.0f} %, and one that is slow in 1 % with {100 * seen(ordinary_runs, 0.01, above):.0f} %. Of {largest_runs} runs of a large write every one counts.")
    print("first use is the slowest first use of a connection, with their number. They are apart for the ordinary writes and among the runs of the large ones. sent is the median number of statements.")
    print("Not part of it: ten times the load, events with 5.9 million rows, delivery_changes with 4.4 million, and writes beside each other.")
    missing = []
    if everything:
        print(f"{len(keyed)} writes of this part write a row with a stamp and are measured. {len(unkeyed)} write none: {'; '.join(sorted(unkeyed)) or '-'}")
    for kind, wanted in ({"ordinary": keyed} if everything else REQUIRED).items():
        for package, name in wanted:
            want = ordinary_runs if kind == "ordinary" else largest_runs
            counts = {}
            for side in SIDES:
                firsts, others, _ = results.get((name, kind, side), ([], [], []))
                counts[side] = len(others if kind == "ordinary" else firsts + others)
            short = [f"{count} of {want} on {side}" for side, count in counts.items() if count < want and not (side == "main" and name in OURS_ALONE)]
            if package in PACKAGES and short:
                missing.append(f"{name}: {', '.join(short)}")
    for name in sorted(broken):
        print(f"BROKEN {name}")
    for fault in faults:
        print(f"FAILED {fault}")
    for gap in missing:
        print(f"MISSING {gap}")
    return not missing and not faults, {kind: not any(name in broken for (name, k, _) in results if k == kind) for kind in ("ordinary", "largest")}


def receipt(name, holds):
    if holds and full:
        with open(os.environ.get("LEGION_E2E_CASE_RECEIPTS", os.devnull), "a") as receipts:
            receipts.write(name + "\n")
    return holds


def main():
    say(f"{percent}% of production's counts, {ordinary_runs} runs of an ordinary write and {largest_runs} of a large one, at most {seconds}s")
    switch = sql("postgres", "select count(*) from pg_roles where rolname = 'dispatch_open'")
    with ThreadPoolExecutor(2) as pool:
        list(pool.map(seed, [side for side in SIDES if side != "ours, old rows"]))
    stands = False
    if "ours, old rows" in SIDES:
        old = DATABASES["ours, old rows"]
        sql("postgres", f"drop database if exists {old} with (force)", f"create database {old} template {DATABASES['main']}")
        stands = receipt("paused", paused("ours, old rows", 40 if full else 15))
    say("SWITCH " + ("this server has the role dispatch_open: a request runs with the policies off" if switch != "0" else "this tree has no switch of the policies yet, so our requests run as dispatch_app, under the policies"))
    with ThreadPoolExecutor(6) as pool:
        processes = list(pool.map(lambda pair: Process(*pair), [(side, package) for side in SIDES for package in PACKAGES]))
    offered = {(process.package, name) for process in processes for name in process.writes}
    part = ", ".join(filter(None, [os.environ.get("WRITE_TIMES_LIST"), os.environ.get("WRITE_TIMES_FAMILY")])) or "the writes that the check names"
    say(f"LIST {' and '.join(PACKAGES)}, {part}: {len(offered)} writes")
    results, faults = measure(processes)
    complete, held = report(results, faults)
    for process in processes:
        process.process.stdin.close()
    for process in processes:
        process.process.wait(120)
    good = complete and stands
    for kind in ("ordinary", "largest"):
        good = receipt(kind, complete and held[kind]) and good
    if not full:
        good = stands and fills_when_started("ours, old rows") and complete
        for side in SIDES:
            sql("postgres", f"drop database {DATABASES[side]} with (force)")
    say("DONE: " + ("every part holds" if good else "NOT every part holds"))
    return 0 if good else 1


sys.exit(main())

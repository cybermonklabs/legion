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
import signal
import statistics
import subprocess
import sys
import threading
import time
import traceback
from concurrent.futures import ThreadPoolExecutor, wait

binaries, percent, ordinary_runs, largest_runs, seconds = sys.argv[1], *map(int, sys.argv[2:6])
# The rounds of an event of the whole repository. Where the spread reaches over the bound, they go on up to the second number.
rounds, most_rounds = (11, 31) if percent == 100 else (2, 2)
beside_runs = 3 if percent == 100 else 1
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
        ("events", "push of 250 commits, largest pull request"),
        ("events", "push that makes the item, largest pull request"),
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
    "repository": [
        ("events", "a push to the default branch: every window row with readiness on it"),
        ("events", "a ruleset changes: every window row"),
    ],
    "beside": [
        ("events", "a ruleset changes while the fill gives the window rows their keys"),
        ("events", "the same event, cut half way and delivered again"),
    ],
    "tenfold": [("events", "a ruleset changes: ten times the window rows, main alone")],
}
# The role that a request has to run as: dispatch_open with the policies off, as production starts, dispatch_app with them on.
ROLE = os.environ.get("WRITE_TIMES_ROLE", "dispatch_app")
REQUEST_ROLES = {"dispatch_app", "dispatch_open"}
# The whole event on old rows. The intake gives an event a minute (intakeMessageTimeout): a longer one rolls back, and so
# does each retry of it.
EVENT_LIMIT = 30000
# What an event of the whole repository may take longer than main's in the same round.
MORE = {"ours": 500, "ours, old rows": 2000}
WINDOW_ROWS = 20337
# main has no such read: its events alone store the words of a pull request.
OURS_ALONE = ("first whole read of the largest pull request", "the reconcile reads words that name nothing new, usual pull request")
# On rows with keys every pull request has its item.
OLD_ALONE = ("push that makes the item, largest pull request",)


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
    return {**os.environ, "WRITE_TIMES_DATABASE": url(DATABASES[side]), "WRITE_TIMES_PERCENT": str(percent), "DISPATCH_TEST_DATABASE_URL": server, "GOMAXPROCS": "6",
            # Each process holds some for its whole life, so on a small server the last one would wait for ever.
            "DISPATCH_TEST_SLOTS": "64", **dict(extra)}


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


# The rows of each table without keys. An old row that gets a key leaves them. A new row comes with its keys and does not
# count: a server's start writes some of its own, such as check.state_changed events.
UNFILLED = """select coalesce(json_object_agg(name, unfilled), '{}') from (
  select c.relname as name, (xpath('/row/n/text()', query_to_xml(format('select count(*) as n from public.%I where %I is null', c.relname, a.attname), false, true, '')))[1]::text::bigint as unfilled
  from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attname = 'target_project_keys' where c.relkind = 'r' and c.relnamespace = 'public'::regnamespace) counted where unfilled <> 0"""


def unfilled(side):
    return json.loads(sql(DATABASES[side], UNFILLED))


def got_keys(before, after):
    return {table: count - after.get(table, 0) for table, count in before.items() if after.get(table, 0) < count}


def serve(side, work, build="ours"):
    """Runs dispatch migrate of a build on the database of side, or with work the server while work runs."""
    port = 18700 + percent % 90
    log = open(f"{binaries}/server-{percent}-{side.split(',')[0]}-{build}.log", "w+")
    home = f"{binaries}/home"
    os.makedirs(home, exist_ok=True)
    env = {"PATH": os.environ["PATH"], "HOME": home, "DATABASE_URL": url(DATABASES[side]), "DISPATCH_AGENT_TOKEN": "write-times-agent-token-0123456789", "DISPATCH_SIGNING_KEY": "write-times-signing-key-0123456789abcdef",
           "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_NATS_DISABLED": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": str(port),
           "DISPATCH_WEB_DIST": home, "DISPATCH_SERVER_URL": f"http://127.0.0.1:{port}"}
    if not work:
        done = subprocess.run([f"{binaries}/dispatch-{build}", "migrate"], env=env, stdout=log, stderr=log)
        if done.returncode:
            log.seek(0)
            print(log.read()[-6000:])
            sys.exit(f"FAILED dispatch migrate of {build} on the database of {side}")
        return None
    process = subprocess.Popen([f"{binaries}/dispatch-{build}"], env=env, stdout=log, stderr=log)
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
    before = unfilled(side)
    serve(side, lambda: time.sleep(pause))
    filled = got_keys(before, unfilled(side))
    stands = sql(DATABASES[side], "select paused from key_fill_control")
    log = open(f"{binaries}/server-{percent}-{side.split(',')[0]}-ours.log").read()
    held = stands == "t" and before and not filled and "the key fill is paused" in log
    say(f"PAUSED {'held' if held else 'BROKEN'}: key_fill_control.paused is {stands}; {sum(before.values())} old rows of {len(before)} tables have no keys, and in {pause}s of the server these got some: {filled or 'none'}; "
        f"the server says that the fill is paused: {'the key fill is paused' in log}")
    return held


def fills_when_started(side):
    """The control of part 3: with the pause off, the same server gives an old row a key."""
    before = unfilled(side)
    sql(DATABASES[side], "update key_fill_control set paused = false")

    def filled():
        for _ in range(90):
            if got_keys(before, unfilled(side)):
                return True
            time.sleep(1)
        return False
    works = serve(side, filled)
    say(f"CONTROL with the pause off an old row {'gets a key, so the check can fail' if works else 'gets NO key within 90s, so the check proves nothing'}")
    return works


# Who waits in a database, and for whom.
WAITS = """select format('%s %s for %ss, waits for %s%s: %s', pid, state, round(extract(epoch from now() - state_change)), coalesce(wait_event_type || ' ' || wait_event, 'nothing'),
  case when pg_blocking_pids(pid) = '{}' then '' else ', blocked by ' || array_to_string(pg_blocking_pids(pid), ' ') end, left(regexp_replace(query, '\\s+', ' ', 'g'), 200))
from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() order by state_change limit 12"""


class Process:
    def __init__(self, side, package):
        self.side, self.package, self.lines, self.other, self.ended, self.dump = side, package, queue.Queue(), [], False, None
        # The driver ends a process that hangs, so the test's own limit only has to be longer than the run.
        self.process = subprocess.Popen([f"{binaries}/{BUILDS[side]}-{package}.test", "-test.run", "^TestWriteTimes$", "-test.v", "-test.count=1", f"-test.timeout={seconds + 3600}s"],
                                        cwd=f"{TREES[BUILDS[side]]}/{PACKAGES[package]}", env=environment(side), stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        threading.Thread(target=self.read, daemon=True).start()
        self.writes = {write["name"]: write["kind"] for write in self.answer(900)["writes"]}

    def read(self):
        for line in self.process.stdout:
            if line.startswith("@"):
                self.lines.put(json.loads(line[1:]))
            elif self.dump is not None:
                self.dump.append(line)
            elif "level=INFO" not in line:
                self.other = [*self.other[-80:], line.rstrip()[:900]]
        self.lines.put(None)

    def answer(self, limit=1800):
        try:
            line = self.lines.get(timeout=limit)
            fault = "ended"
        except queue.Empty:
            line, fault = None, f"answered nothing for {limit}s"
            self.stop(limit)
        if line is None:
            self.ended = True
            print("\n".join(self.other), flush=True)
            raise RuntimeError(f"the process of {self.package} on {self.side} {fault}")
        return line

    def stop(self, limit):
        """Ends a process that hangs, and prints where it stands and what its database waits for."""
        print(f"WAITS after {limit}s of {self.package} on {self.side}, in the database:\n  " + sql(DATABASES[self.side], WAITS).replace("\n", "\n  "), flush=True)
        self.dump = []
        self.process.send_signal(signal.SIGQUIT)
        try:
            self.process.wait(30)
        except subprocess.TimeoutExpired:
            self.process.kill()
        time.sleep(1)
        stacks = "".join(self.dump).split("\n\n")
        for stack in stacks:
            if "writeTimes" in stack:
                # A library's frames say how it waits, and only this repository's say for what.
                places = re.findall(r"^(github\.com/sjawhar/envoy/\S+)\([^\n]*\n\s+\S*?/packages/envoy/(\S+)", stack, re.M)
                print(f"STANDS, of {len(stacks)} goroutines: {stack.splitlines()[0]}\n  " + "\n  ".join(f"{name.rsplit('/', 1)[-1]} at {place}" for name, place in places), flush=True)

    def order(self, do, write, runs, limit=1800):
        self.process.stdin.write(json.dumps({"do": do, "write": write, "runs": runs}) + "\n")
        self.process.stdin.flush()
        lines = []
        while "done" not in (line := self.answer(limit)):
            lines.append(line)
        return lines


def rank(values, share):
    ordered = sorted(values)
    return ordered[max(0, math.ceil(share * len(ordered)) - 1)]


def seen(count, slow, allowed):
    """How likely more than allowed of count runs are slow, where a share slow of all is."""
    return 1 - sum(math.comb(count, k) * slow**k * (1 - slow)**(count - k) for k in range(allowed + 1))


def prove(process, name):
    """Sends name once: its transactions run as the role that the state names, in a world where nothing is private and nobody limited."""
    line = process.order("prove", name, 1, 300)[0]
    if "error" in line:
        raise ValueError(f"on {process.side}: {line['error']}")
    # An event can do without a transaction, and then it has no role to show. A request never does.
    roles, wanted = set(line["roles"] or ()), {ROLE} if process.package == "api" and process.side != "main" else set()
    if roles & REQUEST_ROLES != wanted or any(role.startswith("unread") for role in roles):
        raise ValueError(f"on {process.side}: its transactions ran as {sorted(roles)}, want {'a request as ' + ROLE if wanted else 'the owner alone'}")
    if line["private"] or line["limited"]:
        raise ValueError(f"on {process.side}: the database holds {line['private']} private projects and {line['limited']} limited members, want none")
    proven.setdefault((process.package, process.side), set()).update(roles)


proven = {}


def runs_of(kind):
    # A recorded write fills one of the 20 untouched pull requests for good, and the probes take three of them.
    return {"ordinary": ordinary_runs, "tenfold": 2, "recorded": min(largest_runs, 14)}.get(kind, largest_runs)


def judge(kind, firsts, others):
    if kind in ("recorded", "tenfold"):
        return "recorded"
    if kind == "largest":
        return "held" if max(firsts + others) <= 2000 else "BROKEN"
    return "held" if rank(others, 0.95) <= 500 and rank(others, 0.99) <= 2000 and (not firsts or max(firsts) <= 2000) else "BROKEN"


def interval(values):
    """The narrowest pair of ordered values that holds the median with 95 %, or the ends where there are too few for that."""
    ordered, out = sorted(values), 0
    while 2 * sum(math.comb(len(ordered), k) for k in range(out + 1)) <= 0.05 * 2 ** len(ordered):
        out += 1
    out = max(out - 1, 0)
    return ordered[out], ordered[len(ordered) - 1 - out]


def judge_whole(side, ours, main):
    """ours and main are the times by round. The median decides on the bound beside main, and each run on the limit of an
    event. The answer: the verdict, how much more the median is than main's, and the 95 % interval of the difference by round."""
    more = [ours[turn] - main[turn] for turn in ours if turn in main]
    if not more:
        return "not measured", 0, 0, 0
    middle = statistics.median(ours.values()) - statistics.median(main.values())
    low, high = interval(more)
    return "BROKEN" if max(ours.values()) > EVENT_LIMIT or middle > MORE[side] else "held", middle, low, high


def measure_whole(name, having, whole):
    """Both states of our rows in turns with main, which runs between them."""
    process = {each.side: each for each in having}
    sides = [side for side in ("ours", "ours, old rows") if side in process]
    times = whole[name] = {side: {} for side in ["main", *sides]}
    for each in having:
        each.order("prepare", name, most_rounds)
    for turn in range(most_rounds):
        if turn >= rounds:
            sides = [side for side in sides if (judged := judge_whole(side, times[side], times["main"])) and judged[2] <= MORE[side] < judged[3]]
        if not sides or left() < 180:
            break
        # Each other round goes backwards, so that neither side always comes after main.
        for side in [*sides[:1], "main", *sides[1:]][::1 if turn % 2 == 0 else -1]:
            line = process[side].order("run", name, 1)[0]
            if "error" in line:
                raise ValueError(f"on {side}: {line['error']}")
            times[side][turn] = line["ms"]


def report_whole(whole):
    good = True
    for name, times in whole.items():
        main = times["main"]
        print(f"\n{name}, in {len(main)} rounds; main p50 {statistics.median(main.values() or [0]):.0f} ms, most {max(main.values(), default=0):.0f}")
        print(f"  {'rows':<16}{'rounds':>7}{'p50':>8}{'most':>8}{'more than main':>16}{'95 % interval':>20}{'spread':>8}{'bound':>7}  verdict")
        facts = []
        for side, ours in times.items():
            if side == "main":
                continue
            verdict, middle, low, high = judge_whole(side, ours, main)
            good = good and verdict == "held"
            print(f"  {side:<16}{len(ours):>7}{statistics.median(ours.values() or [0]):>8.0f}{max(ours.values(), default=0):>8.0f}{middle:>16.0f}{f'{low:.0f} to {high:.0f}':>20}{high - low:>8.0f}{MORE[side]:>7}  {verdict}")
            if low <= MORE[side] < high:
                facts.append(f"{side}: the bound of {MORE[side]} ms lies within the interval, {abs(middle - MORE[side]):.0f} ms from the median's {middle:.0f}")
        for fact in facts:
            print(f"  FACT {fact}")
    return good


def measure_beside(name, having, beside):
    process = {each.side: each for each in having}
    for each in having:
        each.order("prepare", name, beside_runs)
    for _ in range(beside_runs):
        pair = {}
        for side in ("main", "ours"):
            pair[side] = process[side].order("run", name, 1)[0]
            if "error" in pair[side]:
                raise ValueError(f"on {side}: {pair[side]['error']}")
        beside.setdefault(name, []).append((pair["main"], pair["ours"]))


def beside_faults(main, ours):
    """What is wrong after an event beside the fill, against the same event on main."""
    facts = ours["facts"]
    faults = [f"{facts[key]} {words}" for key, words in {"unfilled": "rows have no keys", "differ": "rows differ from their right keys or in what the event does not write", "deadlocks": "deadlocks"}.items() if facts[key]]
    if facts["fill_seconds"] is None:
        faults.append("the fill has no end")
    if facts["digest"] != main["facts"]["digest"]:
        faults.append(f"the event left other readiness than on main: {facts['example'][:400]} against {main['facts']['example'][:400]}")
    for side, line in (("main", main), ("ours", ours)):
        if line["facts"].get("left_by_the_cut"):
            faults.append(f"the cut event left {line['facts']['left_by_the_cut']} rows changed on {side}")
    if ours["ms"] > EVENT_LIMIT:
        faults.append(f"the event took {ours['ms']:.0f} ms, over {EVENT_LIMIT}")
    return faults


def report_beside(beside):
    good = True
    for name, pairs in beside.items():
        print(f"\n{name}")
        for main, ours in pairs:
            facts, faults = ours["facts"], beside_faults(main, ours)
            good = good and not faults
            seconds = facts["fill_seconds"] or 0
            cut = f"; cut after {facts['cut_after_ms']} ms ({facts['cut_error'][:90]})" if "cut_after_ms" in facts else ""
            print(f"  event {ours['ms']:.0f} ms, main {main['ms']:.0f}; {facts['old_rows']} rows were old when it came{cut}. The fill of the table took {seconds:.0f} s at the server's pace for {facts['filled']} of its rows"
                  f"{f', that is {seconds / facts['filled'] * WINDOW_ROWS:.0f} s for {WINDOW_ROWS}' if facts['filled'] else ''}, and stopped {len(facts['fill_stops'])} times on an error, after which the server waits five minutes: {sorted(set(facts['fill_stops']))[:3]}. "
                  f"{'BROKEN: ' + '; '.join(faults) if faults else 'held: every row has its right keys, and the readiness is that of main'}")
            if seconds > 600:
                print("  TELL THE ARCHITECT: the fill of this table took more than ten minutes")
    return good


# With WRITE_TIMES_LIST=all the list is what the processes offer: each write that our tree sees write a row with a stamp.
keyed, unkeyed, unmeasured = [], [], []


# Two requests with what they need take seconds. A probe that hangs costs this much, and not the run.
PROBE_LIMIT = 120


def probe(name, having):
    """The tables with a stamp that name writes on our tree, or why a side cannot send it."""
    tables = []
    for process in having:
        for line in process.order("probe", name, 2, PROBE_LIMIT):
            if "error" in line:
                return [], f"on {process.side}: {line['error']}"
            if process.side == "ours":
                tables = line["tables"]
    return tables, None


lost = []


def start_again(processes):
    """Without one of its processes a run measures nothing more, and still reports what it has."""
    for at, process in enumerate(processes):
        if process.ended:
            try:
                processes[at] = Process(process.side, process.package)
            except (RuntimeError, BrokenPipeError) as fault:
                lost.append(f"{fault} and did not start again")
                say(f"FAILED {lost[-1]}")
                return


def measure(processes):
    results, faults, names, whole, beside = {}, [], [], {}, {}
    # The writes that only our tree has read or fill what later ones need. The longest list has them, in their places.
    for package in PACKAGES:
        for process in sorted((process for process in processes if process.package == package), key=lambda process: -len(process.writes)):
            names += [(package, name, kind) for name, kind in process.writes.items() if (package, name, kind) not in names]
    with ThreadPoolExecutor(len(SIDES)) as pool:
        for package, name, kind in names:
            if left() < 60 or lost:
                unmeasured.append(name)
                faults.append(f"{name}: not measured, because {lost[0] if lost else f'the {seconds}s of this run are spent'}")
                continue
            having = [process for process in processes if process.package == package and name in process.writes]
            if kind in ("repository", "beside"):
                started = time.monotonic()
                try:
                    measure_whole(name, having, whole) if kind == "repository" else measure_beside(name, having, beside)
                    say(f"timed {name} in {time.monotonic() - started:.0f}s, load {os.getloadavg()[0]:.1f}")
                except (ValueError, RuntimeError, BrokenPipeError) as fault:
                    faults.append(f"{name}: {fault}")
                    say(f"FAILED {name}: {fault}")
                    start_again(processes)
                except Exception as fault:
                    faults.append(f"{name}: a fault of this driver, {fault!r}")
                    say(f"FAILED {name}: a fault of this driver\n{traceback.format_exc()}")
                continue
            if everything:
                try:
                    tables, fault = probe(name, having)
                except (RuntimeError, BrokenPipeError) as hang:
                    fault = f"{hang}; its process starts again"
                if fault:
                    unmeasured.append(name)
                    faults.append(f"{name}: {fault}")
                    say(f"FAILED {name}: {fault}")
                    start_again(processes)
                    continue
                if not tables:
                    unkeyed.append(name)
                    continue
                keyed.append((package, name))
            want, block = runs_of(kind), {"ordinary": 11, "tenfold": 1}.get(kind, 2)
            turns = math.ceil(want / (block - 1 if kind == "ordinary" else block))
            started = time.monotonic()
            try:
                # The other two kinds are the server's own and too few or too long for one more.
                if kind in ("ordinary", "largest"):
                    for process in having:
                        prove(process, name)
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
                start_again(processes)
                continue
            # The run takes hours, and a slip in the handling of one write must not lose the times of the others.
            except Exception as fault:
                faults.append(f"{name}: a fault of this driver, {fault!r}")
                say(f"FAILED {name}: a fault of this driver\n{traceback.format_exc()}")
                continue
            say(f"timed {name} in {time.monotonic() - started:.0f}s, load {os.getloadavg()[0]:.1f}: " + "; ".join(f"{p.side} p50 {rank(sum(results[name, kind, p.side][:2], []), 0.5):.0f} ms" for p in having))
    return results, faults, whole, beside


def report(results, faults, whole, beside):
    rows = []
    for (name, kind, side), (firsts, others, statements) in results.items():
        values = others if kind == "ordinary" else firsts + others
        if values:
            judged = "" if side == "main" else judge(kind, firsts, others)
            rows.append((judged != "BROKEN", name, SIDES.index(side), side, kind, values, firsts, statements, judged))
    broken = {name for held, name, *_ in rows if not held}
    print(f"\n{'write':<82}{'side':<16}{'runs':>5}{'p50':>8}{'p95':>8}{'p99':>8}{'most':>8}{'first use':>11}{'sent':>6}  {'bound':<31}verdict")
    for _, name, _, side, kind, values, firsts, statements, judged in sorted(rows, key=lambda row: (row[1] not in broken, row[4], row[1], row[2])):
        bound = {"ordinary": "p95 500, p99 2000, first 2000", "largest": "each 2000", "tenfold": "", "recorded": "none, holds the switch"}[kind]
        print(f"{name:<82}{side:<16}{len(values):>5}{rank(values, 0.5):>8.0f}{rank(values, 0.95):>8.0f}{rank(values, 0.99):>8.0f}{max(values):>8.0f}{f'{max(firsts):.0f} ({len(firsts)})' if firsts else '-':>11}"
              f"{rank(statements, 0.5):>6}  {bound if side != 'main' else '':<31}{judged}")
    above = ordinary_runs - math.ceil(0.99 * ordinary_runs)
    print(f"\nTimes are milliseconds of the whole request or event. Of {ordinary_runs} runs the 99th percentile leaves out the {above} slowest. A write that is slow in 2 % of all cases breaks its bound with a chance of "
          f"{100 * seen(ordinary_runs, 0.02, above):.0f} %, and one that is slow in 1 % with {100 * seen(ordinary_runs, 0.01, above):.0f} %. Of {largest_runs} runs of a large write every one counts.")
    print("first use is the slowest first use of a connection, with their number. They are apart for the ordinary writes and among the runs of the large ones. sent is the median number of statements.")
    print("Not part of it: ten times the load, events with 5.9 million rows, delivery_changes with 4.4 million, and writes beside each other.")
    missing = []
    held = {"repository": report_whole(whole), "beside": report_beside(beside)}
    if everything:
        print(f"{len(keyed)} writes of this part write a row with a stamp and are measured. {len(unkeyed)} write none: {'; '.join(sorted(unkeyed)) or '-'}")
        print(f"{len(unmeasured)} are NOT MEASURED, because a side cannot send them: {'; '.join(sorted(unmeasured)) or '-'}")
    for kind, wanted in ({"ordinary": keyed} if everything else REQUIRED).items():
        for package, name in wanted:
            if kind in ("repository", "beside"):
                got = min((len(times) for times in whole.get(name, {"": ()}).values()), default=0) if kind == "repository" else len(beside.get(name, ()))
                want = rounds if kind == "repository" else beside_runs
                if package in PACKAGES and got < want:
                    missing.append(f"{name}: {got} of {want} rounds")
                continue
            want = runs_of(kind)
            counts = {}
            for side in SIDES:
                firsts, others, _ = results.get((name, kind, side), ([], [], []))
                counts[side] = len(others if kind == "ordinary" else firsts + others)
            short = [f"{count} of {want} on {side}" for side, count in counts.items() if count < want and not (side == "main" and name in OURS_ALONE or side == "ours" and name in OLD_ALONE or side != "main" and kind == "tenfold")]
            if package in PACKAGES and short:
                missing.append(f"{name}: {', '.join(short)}")
    for name in sorted(broken):
        print(f"BROKEN {name}")
    for fault in faults:
        print(f"FAILED {fault}")
    for gap in missing:
        print(f"MISSING {gap}")
    return not missing and not faults, {kind: not any(name in broken for (name, k, _) in results if k == kind) for kind in ("ordinary", "largest")} | held


# What the functions of a database took since its counts were reset. A trigger's time is its function's.
FUNCTIONS = """select format('%s calls, %s ms of its own, %s ms with what it calls: %s', calls, round(self_time::numeric), round(total_time::numeric), funcid::regprocedure)
from pg_stat_user_functions where self_time >= 1 order by self_time desc limit 15"""
WRITTEN = """select coalesce(string_agg(format('%s %s', relname, n), ', ' order by n desc), 'none') from (
select relname, n_tup_ins + n_tup_upd + n_tup_del as n from pg_stat_user_tables where n_tup_ins + n_tup_upd + n_tup_del > 0 order by 2 desc limit 15) most"""


def split(processes, results, whole):
    """Sends each write that broke a bound twice more while the server counts its functions, and prints which took the time."""
    slow = [(name, side) for (name, kind, side), (firsts, others, _) in results.items() if side != "main" and firsts + others and judge(kind, firsts, others) == "BROKEN"]
    slow += [(name, side) for name, times in whole.items() for side, ours in times.items() if side != "main" and judge_whole(side, ours, times["main"])[0] == "BROKEN"]
    if slow:
        print("\nThe writes that broke a bound, by function. This comes after every write, so each of the largest pull requests has a delivery row by now.")
    for name, side in slow:
        title = f"{name}, {side}"
        if left() < 120:
            print(f"\nNOT SPLIT {title}: the time of this run is spent")
            continue
        process, database = next(process for process in processes if process.side == side and name in process.writes), DATABASES[side]
        try:
            process.order("prepare", name, 2)
            # A run begins on new connections, which take the setting.
            sql(database, f"alter database {database} set track_functions = 'all'", "select pg_stat_reset()")
            lines = process.order("run", name, 2)
        except (Exception, SystemExit) as fault:
            print(f"\nNOT SPLIT {title}: {fault!r}")
            continue
        finally:
            sql(database, f"alter database {database} reset track_functions")
        # An idle connection keeps its counts for up to ten seconds.
        time.sleep(11)
        print(f"\nSPLIT {title}: two runs of {' and '.join(line.get('error') or f'{line['ms']:.0f} ms' for line in lines)}\n  " + sql(database, FUNCTIONS).replace("\n", "\n  ") + f"\n  rows written: {sql(database, WRITTEN)}")


def receipt(name, holds):
    if holds and full:
        with open(os.environ.get("LEGION_E2E_CASE_RECEIPTS", os.devnull), "a") as receipts:
            receipts.write(name + "\n")
    return holds


def main():
    say(f"{percent}% of production's counts, {ordinary_runs} runs of an ordinary write and {largest_runs} of a large one, at most {seconds}s")
    with ThreadPoolExecutor(2) as pool:
        list(pool.map(seed, [side for side in SIDES if side != "ours, old rows"]))
    # A release ends with passes that write what an earlier release left out, such as the node of an issue. The seed leaves
    # it out too, and production's rows have been through main's passes.
    for side in SIDES:
        if side != "ours, old rows":
            serve(side, None, BUILDS[side])
            say(f"PASSES of {side} ran on its own database")
    stands = False
    if "ours, old rows" in SIDES:
        old = DATABASES["ours, old rows"]
        sql("postgres", f"drop database if exists {old} with (force)", f"create database {old} template {DATABASES['main']}")
        stands = receipt("paused", paused("ours, old rows", 40 if full else 15))
    state = f"STATE every project is public and nobody is limited; requests run as {ROLE}, with the policies {'off, as production starts' if ROLE == 'dispatch_open' else 'on, as after the switch'}"
    say(state)
    with ThreadPoolExecutor(6) as pool:
        processes = list(pool.map(lambda pair: Process(*pair), [(side, package) for side in SIDES for package in PACKAGES]))
    offered = {(process.package, name) for process in processes for name in process.writes}
    part = ", ".join(filter(None, [os.environ.get("WRITE_TIMES_LIST"), os.environ.get("WRITE_TIMES_FAMILY")])) or "the writes that the check names"
    say(f"LIST {' and '.join(PACKAGES)}, {part}: {len(offered)} writes")
    results, faults, whole, beside = measure(processes)
    complete, held = report(results, faults, whole, beside)
    if full:
        split(processes, results, whole)
    for process in processes:
        process.process.stdin.close()
    for process in processes:
        process.process.wait(120)
    unproven = [f"{process.package} on {process.side}" for process in processes if not proven.get((process.package, process.side))]
    if unproven:
        print(f"FAILED no write of {', '.join(unproven)} showed the role of its transactions")
    good = complete and stands and not unproven
    print(state + ". Seen in their transactions: " + "; ".join(f"{package} on {side} {', '.join(sorted(roles))}" for (package, side), roles in sorted(proven.items())))
    for kind in ("ordinary", "largest") + (("repository", "beside") if "events" in PACKAGES else ()):
        good = receipt(kind, complete and held[kind]) and good
    if not full:
        good = stands and fills_when_started("ours, old rows") and complete
        for side in SIDES:
            sql("postgres", f"drop database {DATABASES[side]} with (force)")
    say("DONE: " + ("every part holds" if good else "NOT every part holds"))
    return 0 if good else 1


sys.exit(main())
